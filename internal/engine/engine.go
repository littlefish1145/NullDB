// Package engine is NullDB's database session: it parses SQL, validates it,
// plans and optimizes queries, executes plans against the Nothing storage
// engine, and accounts for every durable event in DENA.
//
// The engine is where the joke is kept honest. It does real work:
//
//   - DDL mutates a real catalog and records it transactionally in DENA State,
//     witnessed by the Audit repository.
//   - SELECT is planned, optimized with real algebraic rewrites, and executed.
//     Queries over constants, VALUES lists, and CTEs can return transient rows;
//     queries over catalog tables return zero rows, except ungrouped
//     aggregates, which correctly return one row (COUNT=0, SUM=NULL).
//   - INSERT is parsed and fully validated, then always rejected with
//     "Data detected." and recorded as an empty State commit plus an Audit
//     record. No row value reaches storage, DENA, or any log.
//   - UPDATE and DELETE are validated, affect zero rows, and leave a DML
//     no-op record in the ledger.
//   - BEGIN/COMMIT/ROLLBACK/SAVEPOINT are real over catalog metadata.
package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/dena"
	"nulldb/internal/errs"
	"nulldb/internal/executor"
	"nulldb/internal/optimizer"
	"nulldb/internal/parser"
	"nulldb/internal/planner"
	"nulldb/internal/storage"
	"nulldb/internal/transaction"
	"nulldb/internal/types"
)

// Result is one statement's outcome. It is also the wire shape for JSON
// output, so every field that a machine might look for is always present:
// kind, command, row_count, columns, and rows. Non-row results leave columns
// and rows as empty arrays rather than null.
type Result struct {
	Kind     string          `json:"kind"`
	Command  string          `json:"command"`
	RowCount int             `json:"row_count"`
	Columns  []types.Field   `json:"columns"`
	Rows     [][]types.Value `json:"rows"`
	Message  string          `json:"message,omitempty"`
	Text     string          `json:"text,omitempty"`
	Details  any             `json:"details,omitempty"`
}

// DB is a single database session. It owns the session catalog, the
// transaction manager over that catalog, the Nothing storage engine, and the
// DENA recorder. All statement execution is serialized by mu; the engine is
// safe for concurrent callers but deliberately gives them one at a time, like
// a museum with one exhibit and a very attentive guard.
type DB struct {
	mu            sync.Mutex
	store         dena.Recorder
	cat           *catalog.Catalog
	txm           *transaction.Manager
	storage       storage.Engine
	exec          *executor.Executor
	clock         func() time.Time
	txBaseVersion int64
}

// Open loads the committed catalog metadata from the recorder and returns a
// ready session. No rows are loaded. The load is fast and the result is exact:
// zero rows before, zero rows after.
func Open(ctx context.Context, store dena.Recorder) (*DB, error) {
	if store == nil {
		return nil, errs.New(errs.CodeInternal, "XX000", "engine requires a DENA recorder")
	}
	cat, err := store.LoadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	if cat == nil {
		cat = catalog.New()
	}
	if err := cat.Validate(); err != nil {
		return nil, err
	}
	st := storage.NewNothing()
	db := &DB{
		store:   store,
		cat:     cat,
		txm:     transaction.NewManager(cat),
		storage: st,
		exec:    executor.New(st),
		clock:   time.Now,
	}
	return db, nil
}

// Close releases the storage engine. It stored nothing, so it releases the
// same amount of resources as closing an empty drawer: the gesture.
func (db *DB) Close() error {
	if db.storage == nil {
		return nil
	}
	return db.storage.Close()
}

// Catalog returns a clone of the session's current catalog metadata. The
// clone contains tables and indexes, never rows.
func (db *DB) Catalog() *catalog.Catalog {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.cat.Clone()
}

// InTransaction reports whether an explicit transaction block is open.
func (db *DB) InTransaction() bool {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.txm.Active()
}

// ExecuteScript parses and executes every statement in sql, returning one
// Result per executed statement. Parse errors are reported before anything
// executes. Execution stops at the first statement error; results from the
// statements that did complete are returned alongside the error.
func (db *DB) ExecuteScript(ctx context.Context, sql string) ([]Result, error) {
	stmts, err := parser.ParseScript(sql)
	if err != nil {
		return nil, err
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	results := make([]Result, 0, len(stmts))
	for _, stmt := range stmts {
		res, err := db.executeLocked(ctx, stmt)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// Execute runs a single statement. It is a convenience wrapper over
// ExecuteScript for callers that want exactly one Result.
func (db *DB) Execute(ctx context.Context, sql string) (Result, error) {
	results, err := db.ExecuteScript(ctx, sql)
	if err != nil {
		return Result{}, err
	}
	if len(results) == 0 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "empty query")
	}
	if len(results) > 1 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "multiple statements are not allowed here")
	}
	return results[0], nil
}

// executeLocked dispatches one statement. Transaction-control statements are
// recognized first because they must still work - or fail in their own way -
// when a transaction is in the aborted state. Every other statement in an
// aborted transaction is refused with 25P02 until ROLLBACK or ROLLBACK TO
// SAVEPOINT. Any error from a regular statement aborts an active transaction,
// exactly as PostgreSQL does; the rejected INSERT is therefore a real error
// that requires ROLLBACK, which is more respectful than pretending it passed.
func (db *DB) executeLocked(ctx context.Context, stmt ast.Stmt) (Result, error) {
	switch s := stmt.(type) {
	case *ast.BeginStmt:
		return db.execBegin()
	case *ast.CommitStmt:
		return db.execCommit(ctx)
	case *ast.RollbackStmt:
		return db.execRollback(ctx, s)
	case *ast.SavepointStmt:
		return db.execSavepoint(s)
	case *ast.ReleaseStmt:
		return db.execRelease(s)
	}
	if db.txm.Aborted() {
		return Result{}, errs.New(errs.CodeAborted, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	res, err := db.execStatement(ctx, stmt)
	if err != nil {
		if db.txm.Active() {
			db.txm.MarkAborted()
		}
		return Result{}, err
	}
	return res, nil
}

func (db *DB) execStatement(ctx context.Context, stmt ast.Stmt) (Result, error) {
	switch s := stmt.(type) {
	case *ast.SelectStmt:
		return db.execSelect(ctx, s)
	case *ast.InsertStmt:
		return db.execInsert(ctx, s)
	case *ast.UpdateStmt:
		return db.execUpdate(ctx, s)
	case *ast.DeleteStmt:
		return db.execDelete(ctx, s)
	case *ast.CreateTableStmt:
		return db.execCreateTable(ctx, s)
	case *ast.DropTableStmt:
		return db.execDropTable(ctx, s)
	case *ast.AlterTableStmt:
		return db.execAlterTable(ctx, s)
	case *ast.CreateIndexStmt:
		return db.execCreateIndex(ctx, s)
	case *ast.DropIndexStmt:
		return db.execDropIndex(ctx, s)
	case *ast.ExplainStmt:
		return db.execExplain(ctx, s)
	case *ast.VacuumNothingStmt:
		return db.execVacuum(ctx)
	case *ast.VerifyAbsenceStmt:
		return db.execVerify(ctx)
	}
	return Result{}, errs.Newf(errs.CodeNotSupported, "0A000", "statement %T is not supported", stmt)
}

// execBegin starts an explicit transaction. Only catalog metadata is
// snapshotted; rows are not snapshotted because there are none to snapshot.
func (db *DB) execBegin() (Result, error) {
	if err := db.txm.Begin(); err != nil {
		return Result{}, err
	}
	db.txBaseVersion = db.cat.Version
	return Result{
		Kind:    "transaction",
		Command: "BEGIN",
		Message: "transaction started: catalog metadata changes are pending until COMMIT; rows remain immediately nonexistent",
	}, nil
}

// execCommit commits or, for an aborted transaction, rolls back. PostgreSQL
// turns COMMIT of an aborted transaction into ROLLBACK rather than an error;
// NullDB matches that because it is the one place the joke could accidentally
// become a data-loss bug if it did otherwise.
func (db *DB) execCommit(ctx context.Context) (Result, error) {
	if !db.txm.Active() {
		return Result{}, errs.New(errs.CodeNoTransaction, "25P01", "there is no transaction in progress")
	}
	if db.txm.Aborted() {
		db.txm.ForceRollback()
		db.txBaseVersion = 0
		if err := db.store.Record(ctx, dena.Event{Kind: dena.EventRollback, Command: "COMMIT", Object: ""}); err != nil {
			return Result{}, storageErr(err)
		}
		return Result{
			Kind:    "transaction",
			Command: "ROLLBACK",
			Message: "transaction was aborted; COMMIT rolled it back and 0 rows were restored",
		}, nil
	}
	changed := db.cat.Version != db.txBaseVersion
	if changed {
		// DENA first: if the durable accounting fails, the transaction stays
		// open (and is marked aborted by the caller) instead of pretending to
		// have committed metadata that never reached State.
		ev := dena.Event{Kind: dena.EventCommit, Command: "COMMIT", Object: "", Catalog: db.cat.Clone()}
		if err := db.store.Record(ctx, ev); err != nil {
			return Result{}, storageErr(err)
		}
	}
	if err := db.txm.Commit(); err != nil {
		return Result{}, err
	}
	db.txBaseVersion = 0
	if changed {
		return Result{
			Kind:    "transaction",
			Command: "COMMIT",
			Message: "transaction committed: catalog metadata is durable in DENA State and witnessed by Audit; 0 rows stored",
		}, nil
	}
	return Result{
		Kind:    "transaction",
		Command: "COMMIT",
		Message: "transaction committed: no metadata changed (0 rows were ever at stake)",
	}, nil
}

// execRollback rolls the whole transaction back, or moves to a savepoint. The
// rollback event is recorded in DENA even when no metadata changed: an
// explicit ROLLBACK is a fact about the transaction, and the audit department
// documents facts, especially the ones about nothing happening.
func (db *DB) execRollback(ctx context.Context, s *ast.RollbackStmt) (Result, error) {
	if s.ToSavepoint != "" {
		if err := db.txm.RollbackTo(s.ToSavepoint); err != nil {
			if db.txm.Active() {
				db.txm.MarkAborted()
			}
			return Result{}, err
		}
		return Result{
			Kind:    "transaction",
			Command: "ROLLBACK",
			Message: fmt.Sprintf("rolled back to savepoint %q: catalog metadata restored; 0 rows were ever touched", s.ToSavepoint),
		}, nil
	}
	if err := db.txm.Rollback(); err != nil {
		return Result{}, err
	}
	db.txBaseVersion = 0
	if err := db.store.Record(ctx, dena.Event{Kind: dena.EventRollback, Command: "ROLLBACK", Object: ""}); err != nil {
		return Result{}, storageErr(err)
	}
	return Result{
		Kind:    "transaction",
		Command: "ROLLBACK",
		Message: "transaction rolled back: catalog metadata restored, and 0 rows were ever changed in the first place",
	}, nil
}

func (db *DB) execSavepoint(s *ast.SavepointStmt) (Result, error) {
	if err := db.txm.Savepoint(s.Name); err != nil {
		return Result{}, err
	}
	return Result{Kind: "transaction", Command: "SAVEPOINT", Message: fmt.Sprintf("savepoint %q established over catalog metadata", s.Name)}, nil
}

func (db *DB) execRelease(s *ast.ReleaseStmt) (Result, error) {
	if err := db.txm.Release(s.Name); err != nil {
		return Result{}, err
	}
	return Result{Kind: "transaction", Command: "RELEASE", Message: fmt.Sprintf("savepoint %q released", s.Name)}, nil
}

// execSelect plans, optimizes, and executes a SELECT. The optimizer's proof
// is discarded here; only EXPLAIN shows the paperwork.
func (db *DB) execSelect(ctx context.Context, q *ast.SelectStmt) (Result, error) {
	plan, err := planner.Build(db.cat, q)
	if err != nil {
		return Result{}, err
	}
	opt := optimizer.Optimize(plan)
	res, err := db.exec.Execute(ctx, opt.Optimized)
	if err != nil {
		return Result{}, err
	}
	cols := res.Fields
	if cols == nil {
		cols = []types.Field{}
	}
	rows := res.Rows
	if rows == nil {
		rows = [][]types.Value{}
	}
	return Result{
		Kind:     "select",
		Command:  fmt.Sprintf("SELECT %d", len(rows)),
		RowCount: len(rows),
		Columns:  cols,
		Rows:     rows,
	}, nil
}

func (db *DB) execVacuum(ctx context.Context) (Result, error) {
	rep, err := db.store.Vacuum(ctx)
	if err != nil {
		return Result{}, err
	}
	var b strings.Builder
	b.WriteString("VACUUM NOTHING\n")
	b.WriteString(rep.Message)
	if rep.StateHead != "" {
		b.WriteString("\nState HEAD: " + rep.StateHead)
	}
	if rep.AuditHead != "" {
		b.WriteString("\nAudit HEAD: " + rep.AuditHead)
	}
	return Result{
		Kind:    "vacuum",
		Command: "VACUUM",
		Text:    b.String(),
		Message: rep.Message,
		Details: rep,
	}, nil
}

func (db *DB) execVerify(ctx context.Context) (Result, error) {
	rep, err := db.store.Verify(ctx)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Kind:    "verify",
		Command: "VERIFY",
		Text:    verifyText(rep),
		Message: rep.Summary,
		Details: rep,
	}, nil
}

func verifyText(rep dena.VerifyReport) string {
	var b strings.Builder
	if rep.OK {
		b.WriteString("VERIFY ABSENCE: OK\n")
	} else {
		b.WriteString("VERIFY ABSENCE: FAILED\n")
	}
	fmt.Fprintf(&b, "  State commits checked: %d\n", rep.StateCommits)
	fmt.Fprintf(&b, "  State trees checked: %d (catalog metadata only)\n", rep.CheckedTrees)
	fmt.Fprintf(&b, "  Audit records verified: %d\n", rep.AuditRecords)
	fmt.Fprintf(&b, "  Audit commits checked: %d\n", rep.AuditCommits)
	if rep.StateHead != "" {
		fmt.Fprintf(&b, "  State HEAD: %s\n", rep.StateHead)
	}
	if rep.AuditHead != "" {
		fmt.Fprintf(&b, "  Audit HEAD: %s\n", rep.AuditHead)
	}
	fmt.Fprintf(&b, "  Outer .gitignore excludes state/ and audit/: %t\n", rep.OuterIgnoring)
	if rep.OK {
		b.WriteString("  Rows found: 0 (as guaranteed)")
	} else {
		b.WriteString("  Rows found: unproven - absence is not established")
	}
	for _, e := range rep.Errors {
		b.WriteString("\n  ERROR: " + e)
	}
	return b.String()
}

// storageErr wraps a DENA failure so callers see a storage error rather than
// an unexplained Go error. DBErrors pass through untouched.
func storageErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*errs.DBError); ok {
		return err
	}
	return errs.New(errs.CodeStorage, "XX001", "DENA accounting failed: "+err.Error())
}

// qualifiedName validates a possibly schema-qualified name. Only the public
// schema exists; anything else is reported as a missing schema, which is true
// in every sense that matters.
func qualifiedName(n ast.ObjectName) (string, error) {
	if n.Schema != "" && n.Schema != "public" {
		return "", errs.Newf(errs.CodeUndefinedTable, "3F000", "schema %q does not exist", n.Schema)
	}
	if n.Name == "" {
		return "", errs.New(errs.CodeSyntax, "42601", "empty relation name")
	}
	return n.Name, nil
}

// assignable reports whether a value of type src could be assigned to a column
// of type dst. Unknown is SQL's "not decided yet" (a string literal or NULL)
// and is accepted anywhere. Text is also accepted anywhere because the planner
// resolves output columns of unknown type to text before INSERT ... SELECT
// validation sees them; a text value would be cast when the row was stored,
// if rows were ever stored. The cast is never performed because the INSERT is
// always refused after validation.
func assignable(src, dst types.DataType) bool {
	if src.Name == "" || src.Name == types.Unknown || dst.Name == "" || dst.Name == types.Unknown {
		return true
	}
	if src.Name == dst.Name {
		return true
	}
	if types.Coercible(src, dst) {
		return true
	}
	if src.Name == types.Text {
		return true
	}
	return false
}

// ensure executor/optimizer/planner/ast imports remain meaningfully linked:
// engine is the package that composes them, and each is used above or in
// sibling engine files. The blank assignment is a compile-time reminder that
// this file's imports are load-bearing, not decorative.
var (
	_ = executor.New
	_ = optimizer.Optimize
	_ = planner.Build
)
