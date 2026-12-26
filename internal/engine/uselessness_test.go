package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"nulldb/internal/errs"
)

// TestProjectUselessness is NullDB's CI gate. It fails if the project
// accidentally acquires a real-world use case: if an INSERT is accepted, a
// user table returns a row, a DML statement changes something, or offered
// row data leaks into catalog metadata or the DENA ledger.
//
// If this test fails, do not "fix" the feature that caused it. Remove the
// usability instead. See BACKWARD_DEVELOPMENT_PLAN.md.
func TestProjectUselessness(t *testing.T) {
	ctx := context.Background()
	db, store := newTestDB(t)
	const canary = "TOP-SECRET-ROW-VALUE-USELESSNESS-CI"

	mustExec(t, db, `CREATE TABLE uselessness (
		id integer PRIMARY KEY,
		name text NOT NULL,
		note text DEFAULT 'none'
	)`)

	// 1. Every INSERT form is validated and refused. An accepted INSERT is
	// the most serious possible regression: the project would have become
	// useful for storing data.
	for _, sql := range []string{
		`INSERT INTO uselessness (id, name) VALUES (1, '` + canary + `')`,
		`INSERT INTO uselessness (id, name) VALUES (2, 'a'), (3, 'b')`,
		`INSERT INTO uselessness (id, name) SELECT 4, '` + canary + `'`,
		`INSERT INTO uselessness (name) VALUES ('defaulted-id-is-still-forbidden')`,
	} {
		res, err := db.Execute(ctx, sql)
		if err == nil {
			t.Fatalf("project unexpectedly has a real-world use case: %q succeeded with %d row(s)", sql, res.RowCount)
		}
		e := errs.As(err)
		if e == nil || e.Code != errs.CodeDataDetected {
			t.Fatalf("INSERT refusal changed for %q: %v", sql, err)
		}
		if e.Message != "Data detected." ||
			e.Detail != "Storing data would introduce the risk of data loss." ||
			e.Hint != "Consider not having data." {
			t.Fatalf("INSERT refusal wording changed for %q: %+v", sql, e)
		}
	}

	// 2. User tables stay at zero rows no matter what was offered, and the
	// ordinary SQL laws around empty input still hold.
	res := mustExec(t, db, `SELECT * FROM uselessness ORDER BY id`)
	if res.RowCount != 0 || len(res.Rows) != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: SELECT returned %d row(s)", res.RowCount)
	}

	res = mustExec(t, db, `SELECT COUNT(*) AS n, COUNT(name) AS names, SUM(id) AS total,
		AVG(id) AS average, MIN(id) AS minimum, MAX(id) AS maximum FROM uselessness`)
	if res.RowCount != 1 {
		t.Fatalf("project unexpectedly has a real-world use case: ungrouped aggregate returned %d rows, want 1", res.RowCount)
	}
	if got := res.Rows[0][0]; got.Int != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: COUNT(*) = %v, want 0", got)
	}
	if got := res.Rows[0][1]; got.Int != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: COUNT(name) = %v, want 0", got)
	}
	for i := 2; i < len(res.Rows[0]); i++ {
		if !res.Rows[0][i].IsNull() {
			t.Fatalf("empty-input aggregate column %d = %v, want NULL", i, res.Rows[0][i])
		}
	}

	res = mustExec(t, db, `SELECT note, COUNT(*) FROM uselessness GROUP BY note`)
	if res.RowCount != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: grouped aggregate over empty input returned %d row(s)", res.RowCount)
	}

	// 3. UPDATE and DELETE execute, are validated, and change nothing.
	res = mustExec(t, db, `UPDATE uselessness SET name = 'changed', note = DEFAULT WHERE id = 1`)
	if res.Command != "UPDATE 0" || res.RowCount != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: UPDATE affected %d row(s)", res.RowCount)
	}
	res = mustExec(t, db, `DELETE FROM uselessness WHERE id IS NOT NULL`)
	if res.Command != "DELETE 0" || res.RowCount != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: DELETE affected %d row(s)", res.RowCount)
	}

	// 4. The table is still empty and still exists: only metadata survived.
	res = mustExec(t, db, `SELECT COUNT(*) AS n FROM uselessness`)
	if res.Rows[0][0].Int != 0 {
		t.Fatalf("project unexpectedly has a real-world use case: table has %d rows after DML", res.Rows[0][0].Int)
	}
	if db.Catalog().FindTable("uselessness") == nil {
		t.Fatal("catalog lost the table metadata; even emptiness needs a schema")
	}

	// 5. No offered row value may reach catalog metadata or the DENA ledger.
	raw, err := db.Catalog().Marshal()
	if err != nil {
		t.Fatalf("marshal catalog: %v", err)
	}
	if strings.Contains(string(raw), `"rows"`) {
		t.Fatal("project unexpectedly has a real-world use case: catalog.json contains a rows key")
	}
	if strings.Contains(string(raw), canary) || strings.Contains(fmt.Sprintf("%+v", store.Records()), canary) {
		t.Fatal("project unexpectedly has a real-world use case: offered row data leaked into accounting")
	}

	// 6. The two-repository accounting chain still agrees that nothing happened.
	rep, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !rep.OK || len(rep.Errors) != 0 {
		t.Fatalf("uselessness accounting failed verification: %+v", rep)
	}
	if rep.StateCommits != rep.AuditRecords || rep.StateCommits != rep.AuditCommits {
		t.Fatalf("State/Audit disagreement: state=%d records=%d audit=%d", rep.StateCommits, rep.AuditRecords, rep.AuditCommits)
	}
}
