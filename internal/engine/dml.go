package engine

import (
	"context"
	"fmt"

	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/dena"
	"nulldb/internal/errs"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

// This file implements INSERT, UPDATE, and DELETE.
//
// INSERT is the most thoroughly implemented statement in NullDB: every column
// is resolved, every expression is type-checked against its target, every row
// shape is verified, INSERT ... SELECT is planned, and RETURNING is validated.
// Then the statement is refused with "Data detected." and an empty commit is
// written to DENA State and witnessed in Audit. The validation exists so that
// a malformed INSERT gets the error it deserves, not the one our storage
// policy gives everything.
//
// UPDATE and DELETE are validated with the same care, execute normally, and
// affect zero rows. They are recorded as DML no-ops so the audit trail shows
// that the database considered changing data and declined to find any.

// rejectInsert accounts for a validated INSERT that has been refused. The
// event carries only the command tag and the table name, never a column value
// or the SQL text. State gets an empty commit (git commit --allow-empty); the
// Audit ledger records that commit's hash. The rejection error is returned
// separately by the caller so this function's job is pure bookkeeping.
func (db *DB) rejectInsert(ctx context.Context, table string) error {
	ev := dena.Event{Kind: dena.EventInsertRejected, Command: "INSERT", Object: table}
	if err := db.store.Record(ctx, ev); err != nil {
		return storageErr(err)
	}
	return errs.DataDetected()
}

// validateInsertValue checks one VALUES expression against one target column.
// DEFAULT is permitted as a whole expression; aggregates and nested DEFAULT
// are not. Unknown-typed literals are assignable to anything.
func validateInsertValue(e ast.Expr, cow *catalog.Column, scope []types.Field) error {
	t, err := validateExpr(e, scope, "VALUES", true)
	if err != nil {
		return err
	}
	if _, ok := e.(*ast.DefaultExpr); ok {
		return nil
	}
	if !assignable(t, cow.Type) {
		return errs.TypeMismatchDetail("column %q is of type %s but expression is of type %s", cow.Name, cow.Type.String(), t.String())
	}
	return nil
}

// execInsert validates an INSERT completely, records its rejection, and
// returns the flagship Data detected error. No value from the statement is
// retained in the catalog, the DENA event, or the audit ledger.
func (db *DB) execInsert(ctx context.Context, s *ast.InsertStmt) (Result, error) {
	table, err := qualifiedName(s.Table)
	if err != nil {
		return Result{}, err
	}
	t := db.cat.FindTable(table)
	if t == nil {
		return Result{}, errs.UndefinedTable(table)
	}
	targets, err := insertTargets(t, s.Columns)
	if err != nil {
		return Result{}, err
	}
	targetFields := fieldsOfColumns(t.Name, targets)

	switch src := s.Source.(type) {
	case *ast.ValuesSource:
		if src == nil || len(src.Rows) == 0 {
			return Result{}, errs.New(errs.CodeSyntax, "42601", "VALUES requires at least one row expression list")
		}
		for _, row := range src.Rows {
			if len(row) > len(targets) {
				return Result{}, errs.New(errs.CodeSyntax, "42601", "INSERT has more expressions than target columns")
			}
			if len(row) < len(targets) {
				return Result{}, errs.New(errs.CodeSyntax, "42601", "INSERT has fewer expressions than target columns")
			}
			for i, e := range row {
				if err := validateInsertValue(e, targets[i], targetFields); err != nil {
					return Result{}, err
				}
			}
		}

	case *ast.DefaultValuesSource:
		// Nothing to type-check. The syntax is honest: no values were even
		// offered. The refusal is therefore ceremonial, but firmly observed.

	case *ast.QuerySource:
		if src == nil || src.Query == nil {
			return Result{}, errs.New(errs.CodeInternal, "XX000", "INSERT query source has no query")
		}
		node, err := planner.Build(db.cat, src.Query)
		if err != nil {
			return Result{}, err
		}
		fields := node.Schema()
		if len(fields) > len(targets) {
			return Result{}, errs.New(errs.CodeSyntax, "42601", "INSERT has more expressions than target columns")
		}
		if len(fields) < len(targets) {
			return Result{}, errs.New(errs.CodeSyntax, "42601", "INSERT has fewer expressions than target columns")
		}
		// The planner resolves untyped output columns to text, so a text-typed
		// SELECT output is accepted for any target. The cast that PostgreSQL
		// would apply here would happen at storage time, which never arrives.
		for i, f := range fields {
			if !assignable(f.Type, targets[i].Type) {
				return Result{}, errs.TypeMismatchDetail("column %q is of type %s but expression is of type %s", targets[i].Name, targets[i].Type.String(), f.Type.String())
			}
		}

	default:
		return Result{}, errs.Newf(errs.CodeInternal, "XX000", "unknown INSERT source %T", s.Source)
	}

	if len(s.Returning) > 0 {
		if _, err := returnFields(s.Returning, db.cat.Fields(t.Name, "")); err != nil {
			return Result{}, err
		}
	}

	// The statement is impeccable and would have been accepted by any lesser
	// database with fewer principles and a place to put the rows.
	if err := db.rejectInsert(ctx, t.Name); err != nil {
		return Result{}, err
	}
	// Unreachable: rejectInsert only returns the Data detected error on
	// success. Kept as an explicit guard so a future refactor cannot silently
	// turn a refused INSERT into an accepted one.
	return Result{}, errs.DataDetected()
}

// dmlScope computes the fields visible to an UPDATE or DELETE predicate and
// RETURNING list. The target table is joined with any FROM/USING items using a
// synthetic SELECT * so that aliasing, duplicate names, and ambiguous
// references are diagnosed by the same planner that handles real queries.
func (db *DB) dmlScope(table ast.ObjectName, alias string, extra []ast.FromItem, where ast.Expr, clause string) ([]types.Field, error) {
	from := make([]ast.FromItem, 0, 1+len(extra))
	from = append(from, &ast.TableRef{Name: table, Alias: alias})
	from = append(from, extra...)
	// FromFields runs the planner's own FROM analysis and keeps table
	// qualifiers, so aliases, joins, derived tables, and ambiguity are handled
	// identically to a SELECT. The predicate is then type-checked with the
	// engine's stricter lobby, which also rejects aggregates.
	fields, err := planner.FromFields(db.cat, from)
	if err != nil {
		return nil, err
	}
	if err := checkBoolExpr(where, fields, clause); err != nil {
		return nil, err
	}
	return fields, nil
}

// execUpdate validates UPDATE and reports that zero rows were affected. Every
// assignment target is resolved, its expression type-checked, FROM/USING and
// WHERE analyzed by the planner, and RETURNING validated. Then the DML no-op
// is recorded and UPDATE 0 is returned. It is the most rigorous possible
// update of nothing.
func (db *DB) execUpdate(ctx context.Context, s *ast.UpdateStmt) (Result, error) {
	table, err := qualifiedName(s.Table)
	if err != nil {
		return Result{}, err
	}
	t := db.cat.FindTable(table)
	if t == nil {
		return Result{}, errs.UndefinedTable(table)
	}
	if len(s.Assignments) == 0 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "UPDATE requires at least one assignment")
	}

	// Resolve the target table and the optional FROM list first so that SET
	// expressions may reference columns from either side, as PostgreSQL allows.
	scope, err := db.dmlScope(s.Table, s.Alias, s.From, s.Where, "WHERE")
	if err != nil {
		return Result{}, err
	}

	assigned := map[string]bool{}
	for _, a := range s.Assignments {
		if assigned[a.Column] {
			return Result{}, errs.Newf(errs.CodeDuplicateColumn, "42601", "multiple assignments to same column %q", a.Column)
		}
		assigned[a.Column] = true
		pos := t.ColumnIndex(a.Column)
		if pos < 0 {
			return Result{}, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", a.Column, table)
		}
		vt, terr := validateExpr(a.Value, scope, "UPDATE", true)
		if terr != nil {
			return Result{}, terr
		}
		if _, isDefault := a.Value.(*ast.DefaultExpr); isDefault {
			continue
		}
		if !assignable(vt, t.Columns[pos].Type) {
			return Result{}, errs.TypeMismatchDetail("column %q is of type %s but expression is of type %s", a.Column, t.Columns[pos].Type.String(), vt.String())
		}
	}

	if len(s.Returning) > 0 {
		if _, err := returnFields(s.Returning, scope); err != nil {
			return Result{}, err
		}
	}

	if err := db.store.Record(ctx, dena.Event{Kind: dena.EventDMLNoop, Command: "UPDATE", Object: t.Name}); err != nil {
		return Result{}, storageErr(err)
	}
	return Result{
		Kind:     "dml",
		Command:  "UPDATE 0",
		RowCount: 0,
		Columns:  []types.Field{},
		Rows:     [][]types.Value{},
		Message:  "UPDATE 0: 0 rows matched and 0 rows changed (rows are never present)",
	}, nil
}

// execDelete validates DELETE and reports that zero rows were affected. USING
// items are planned, WHERE is type-checked, and RETURNING is validated before
// the DML no-op is recorded. DELETE is the only statement that could not
// possibly change the row count, and yet it still checks the row count twice.
func (db *DB) execDelete(ctx context.Context, s *ast.DeleteStmt) (Result, error) {
	table, err := qualifiedName(s.Table)
	if err != nil {
		return Result{}, err
	}
	t := db.cat.FindTable(table)
	if t == nil {
		return Result{}, errs.UndefinedTable(table)
	}
	scope, err := db.dmlScope(s.Table, s.Alias, s.Using, s.Where, "WHERE")
	if err != nil {
		return Result{}, err
	}
	if len(s.Returning) > 0 {
		if _, err := returnFields(s.Returning, scope); err != nil {
			return Result{}, err
		}
	}
	if err := db.store.Record(ctx, dena.Event{Kind: dena.EventDMLNoop, Command: "DELETE", Object: t.Name}); err != nil {
		return Result{}, storageErr(err)
	}
	return Result{
		Kind:     "dml",
		Command:  "DELETE 0",
		RowCount: 0,
		Columns:  []types.Field{},
		Rows:     [][]types.Value{},
		Message:  fmt.Sprintf("DELETE 0: 0 rows matched and 0 rows deleted from %q", t.Name),
	}, nil
}
