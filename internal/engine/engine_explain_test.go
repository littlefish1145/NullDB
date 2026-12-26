package engine

import (
	"context"
	"strings"
	"testing"

	"nulldb/internal/dena"
	"nulldb/internal/errs"
)

func findPlanNode(nodes []PlanNodeInfo, name string) *PlanNodeInfo {
	for i := range nodes {
		if nodes[i].Node == name {
			return &nodes[i]
		}
		if found := findPlanNode(nodes[i].Children, name); found != nil {
			return found
		}
	}
	return nil
}

func TestExplainPlansProofsAndAnalyze(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text, dept text)`)
	before := len(store.Records())

	res := mustExec(t, db, `EXPLAIN SELECT * FROM users WHERE id = 1 ORDER BY id LIMIT 5`)
	if res.Kind != "explain" || res.Command != "EXPLAIN" {
		t.Fatalf("EXPLAIN result kind/command = %s/%s", res.Kind, res.Command)
	}
	for _, want := range []string{
		"EXPLAIN", "EmptyScan", "[estimated rows=0]", "Proof:",
		"TableScanToEmptyScan", "FilterOverEmpty", "Axiom 1",
		"Estimated rows: 0", "Rows emotionally prepared to exist: 0", "Planning time:",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("EXPLAIN text missing %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "Actual rows:") || strings.Contains(res.Text, "[actual rows=") {
		t.Fatalf("plain EXPLAIN reported actual rows:\n%s", res.Text)
	}
	details, ok := res.Details.(ExplainDetails)
	if !ok {
		t.Fatalf("EXPLAIN details type = %T", res.Details)
	}
	if details.Analyze || details.EstimatedRows != 0 || details.RowsEmotionallyPreparedToExist != 0 || details.ActualRows != nil {
		t.Fatalf("EXPLAIN details = %+v", details)
	}
	if details.Plan != res.Text || details.Axiom == "" || len(details.Tree) != 1 || details.Tree[0].Node != "EmptyScan" {
		t.Fatalf("EXPLAIN details tree/plan = %+v", details)
	}
	if details.PlanningTimeMicros < 0 {
		t.Fatalf("negative planning time: %d", details.PlanningTimeMicros)
	}
	proof := strings.Join(details.Proof, "\n")
	if !strings.Contains(proof, "TableScanToEmptyScan") || !strings.Contains(proof, "ProjectOverEmpty") {
		t.Fatalf("EXPLAIN proof = %v", details.Proof)
	}

	// EXPLAIN ANALYZE really executes the optimized plan and reports measured
	// per-node row counts. Ungrouped aggregation legitimately produces 1 row.
	res = mustExec(t, db, `EXPLAIN ANALYZE SELECT COUNT(*) FROM users`)
	if res.Command != "EXPLAIN ANALYZE" {
		t.Fatalf("command = %q", res.Command)
	}
	for _, want := range []string{
		"Project", "Aggregate", "EmptyScan", "[estimated rows=1]", "[actual rows=1]",
		"[actual rows=0]", "Actual rows: 1", "Execution time:", "Planning time:",
	} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("EXPLAIN ANALYZE text missing %q:\n%s", want, res.Text)
		}
	}
	details, ok = res.Details.(ExplainDetails)
	if !ok || !details.Analyze {
		t.Fatalf("EXPLAIN ANALYZE details = %#v", res.Details)
	}
	if details.ActualRows == nil || *details.ActualRows != 1 {
		t.Fatalf("ANALYZE ActualRows = %v, want 1", details.ActualRows)
	}
	if details.EstimatedRows != 1 || details.RowsEmotionallyPreparedToExist != 1 {
		t.Fatalf("ANALYZE estimates = %+v", details)
	}
	agg := findPlanNode(details.Tree, "Aggregate")
	if agg == nil || agg.ActualRows == nil || *agg.ActualRows != 1 {
		t.Fatalf("Aggregate node in tree = %+v", agg)
	}
	scan := findPlanNode(details.Tree, "EmptyScan")
	if scan == nil || scan.ActualRows == nil || *scan.ActualRows != 0 {
		t.Fatalf("EmptyScan node in tree = %+v", scan)
	}

	// The measured query's semantics are unchanged.
	wantRows(t, mustExec(t, db, `SELECT COUNT(*) FROM users`), [][]string{{"0"}})

	// EXPLAIN ANALYZE of a plain empty scan measures zero rows end to end.
	res = mustExec(t, db, `EXPLAIN ANALYZE SELECT * FROM users`)
	details = res.Details.(ExplainDetails)
	if details.ActualRows == nil || *details.ActualRows != 0 || !strings.Contains(res.Text, "Actual rows: 0") {
		t.Fatalf("ANALYZE empty scan = %+v\n%s", details, res.Text)
	}

	// Grouped aggregation over an empty table is collapsed to EmptyScan and
	// still returns zero rows when executed.
	res = mustExec(t, db, `EXPLAIN SELECT dept, COUNT(*) FROM users GROUP BY dept`)
	if !strings.Contains(res.Text, "EmptyScan") || !strings.Contains(res.Text, "GroupedAggregateOverEmpty") {
		t.Fatalf("grouped aggregate EXPLAIN:\n%s", res.Text)
	}
	if d := res.Details.(ExplainDetails); d.EstimatedRows != 0 {
		t.Fatalf("grouped aggregate estimate = %v, want 0", d.EstimatedRows)
	}
	res = mustExec(t, db, `SELECT dept, COUNT(*) FROM users GROUP BY dept`)
	wantRows(t, res, nil)

	// Constants do not come from a catalog table; they are planned from
	// OneRow/ValuesScan and survive optimization.
	res = mustExec(t, db, `EXPLAIN SELECT 1 AS one`)
	if !strings.Contains(res.Text, "OneRow") || !strings.Contains(res.Text, "Estimated rows: 1") {
		t.Fatalf("constant EXPLAIN:\n%s", res.Text)
	}
	if res = mustExec(t, db, `EXPLAIN ANALYZE SELECT 1 AS one`); !strings.Contains(res.Text, "Actual rows: 1") {
		t.Fatalf("constant EXPLAIN ANALYZE:\n%s", res.Text)
	}

	// EXPLAIN and EXPLAIN ANALYZE are bookkeeping-only: no DENA events.
	if len(store.Records()) != before {
		t.Fatalf("EXPLAIN recorded DENA events: %d -> %d", before, len(store.Records()))
	}

	// EXPLAIN ANALYZE surfaces execution errors.
	wantErr(t, db, `EXPLAIN ANALYZE SELECT 1 / 0`, errs.CodeDivisionByZero)

	// Only queries can be explained.
	for _, q := range []string{
		`EXPLAIN INSERT INTO users VALUES (1, 'a', 'b')`,
		`EXPLAIN UPDATE users SET name = 'a'`,
		`EXPLAIN DELETE FROM users`,
		`EXPLAIN CREATE TABLE x (a int)`,
		`EXPLAIN VACUUM NOTHING`,
	} {
		e := wantErr(t, db, q, errs.CodeNotSupported)
		if e.SQLState != "0A000" {
			t.Fatalf("%s: sqlstate = %s, want 0A000", q, e.SQLState)
		}
	}
	wantErr(t, db, `EXPLAIN SELECT * FROM missing`, errs.CodeUndefinedTable)
}

func TestExplainNothing(t *testing.T) {
	db, store := newTestDB(t)
	before := len(store.Records())

	res := mustExec(t, db, `EXPLAIN NOTHING`)
	if res.Kind != "explain" || res.Command != "EXPLAIN" {
		t.Fatalf("EXPLAIN NOTHING kind/command = %s/%s", res.Kind, res.Command)
	}
	for _, want := range []string{"EXPLAIN NOTHING", "Nothing", "[estimated rows=0]", "Axiom 0", "Estimated rows: 0", "Rows emotionally prepared to exist: 0"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("EXPLAIN NOTHING missing %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, "[actual rows=") {
		t.Fatalf("plain EXPLAIN NOTHING should not report actual rows:\n%s", res.Text)
	}
	d, ok := res.Details.(ExplainDetails)
	if !ok || d.Analyze || d.EstimatedRows != 0 || d.ActualRows != nil || d.Axiom == "" || len(d.Proof) != 1 || len(d.Tree) != 1 || d.Tree[0].Node != "Nothing" {
		t.Fatalf("EXPLAIN NOTHING details = %+v", res.Details)
	}
	if res.Message != "Nothing to explain." {
		t.Fatalf("EXPLAIN NOTHING message = %q", res.Message)
	}

	res = mustExec(t, db, `EXPLAIN ANALYZE NOTHING`)
	if res.Command != "EXPLAIN ANALYZE" {
		t.Fatalf("EXPLAIN ANALYZE NOTHING command = %q", res.Command)
	}
	for _, want := range []string{"EXPLAIN ANALYZE NOTHING", "[actual rows=0]", "Actual rows: 0"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("EXPLAIN ANALYZE NOTHING missing %q:\n%s", want, res.Text)
		}
	}
	if len(store.Records()) != before {
		t.Fatal("EXPLAIN NOTHING recorded a DENA event")
	}
}

func TestVacuumVerifyPersistenceAndSession(t *testing.T) {
	db, store := newTestDB(t)
	ctx := context.Background()

	// Empty script is valid; Execute requires exactly one statement.
	if results, err := db.ExecuteScript(ctx, "  ;  -- nothing here\n"); err != nil || len(results) != 0 {
		t.Fatalf("empty script = %v, %v", results, err)
	}
	if _, err := db.Execute(ctx, ""); err == nil || errs.As(err).Code != errs.CodeSyntax {
		t.Fatalf("empty Execute error = %v", err)
	}
	if _, err := db.Execute(ctx, `SELECT 1; SELECT 2`); err == nil {
		t.Fatal("Execute accepted multiple statements")
	}
	results := mustScript(t, db, `SELECT 1 AS a; SELECT 2 AS b;`)
	if len(results) != 2 {
		t.Fatalf("script results = %d, want 2", len(results))
	}
	wantRows(t, results[0], [][]string{{"1"}})
	wantRows(t, results[1], [][]string{{"2"}})

	// Execution stops at the first runtime error, returning earlier results.
	results, err := db.ExecuteScript(ctx, `SELECT 10 AS a; SELECT 1 / 0 AS b; SELECT 20 AS c;`)
	if err == nil || errs.As(err).Code != errs.CodeDivisionByZero {
		t.Fatalf("script error = %v, want division by zero", err)
	}
	if len(results) != 1 {
		t.Fatalf("script returned %d results before error, want 1", len(results))
	}
	wantRows(t, results[0], [][]string{{"10"}})

	// Parse errors are reported before any statement runs.
	results, err = db.ExecuteScript(ctx, `SELECT 1; SELECT * FROM ;`)
	if err == nil || len(results) != 0 {
		t.Fatalf("parse error script = %v, %v", results, err)
	}

	// VERIFY ABSENCE.
	res := mustExec(t, db, `VERIFY ABSENCE`)
	if res.Kind != "verify" || res.Command != "VERIFY" {
		t.Fatalf("VERIFY result kind/command = %s/%s", res.Kind, res.Command)
	}
	for _, want := range []string{"VERIFY ABSENCE: OK", "Rows found: 0 (as guaranteed)", "Outer .gitignore excludes state/ and audit/: true"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("VERIFY text missing %q:\n%s", want, res.Text)
		}
	}
	vr, ok := res.Details.(dena.VerifyReport)
	if !ok || !vr.OK || vr.StateCommits != 1 || vr.AuditRecords != 1 || len(vr.Errors) != 0 {
		t.Fatalf("VERIFY details = %+v", res.Details)
	}

	// VACUUM NOTHING.
	res = mustExec(t, db, `VACUUM NOTHING`)
	if res.Kind != "vacuum" || res.Command != "VACUUM" || !strings.Contains(res.Text, "VACUUM NOTHING") {
		t.Fatalf("VACUUM result = %+v", res)
	}
	if _, ok := res.Details.(dena.VacuumReport); !ok {
		t.Fatalf("VACUUM details type = %T", res.Details)
	}

	// DDL, a rejected INSERT, and DML no-ops; then reopen over the same store.
	mustExec(t, db, `CREATE TABLE items (id integer PRIMARY KEY, name text)`)
	if _, err := db.Execute(ctx, `INSERT INTO items VALUES (1, 'x')`); err == nil {
		t.Fatal("INSERT was accepted")
	}
	mustExec(t, db, `UPDATE items SET name = 'y' WHERE id = 1`)
	mustExec(t, db, `DELETE FROM items WHERE id = 1`)
	if db.InTransaction() {
		t.Fatal("autocommit statements left a transaction open")
	}
	recsBefore := len(store.Records())

	// Catalog() returns a defensive clone.
	clone := db.Catalog()
	clone.FindTable("items").Name = "mutated"
	clone.Tables = append(clone.Tables, nil)
	if db.Catalog().FindTable("items") == nil || db.Catalog().FindTable("mutated") != nil || len(db.Catalog().Tables) != 1 {
		t.Fatal("mutating Catalog() result affected the session catalog")
	}

	db2, err := Open(ctx, store)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if db2.Catalog().FindTable("items") == nil {
		t.Fatal("reopened session lost committed catalog metadata")
	}
	wantRows(t, mustExec(t, db2, `SELECT COUNT(*) FROM items`), [][]string{{"0"}})
	wantRows(t, mustExec(t, db2, `SELECT name FROM items`), nil)
	if len(store.Records()) != recsBefore {
		t.Fatalf("reopening recorded DENA events: %d -> %d", recsBefore, len(store.Records()))
	}

	// Open rejects a nil recorder.
	if _, err := Open(ctx, nil); err == nil {
		t.Fatal("Open accepted a nil recorder")
	}
}
