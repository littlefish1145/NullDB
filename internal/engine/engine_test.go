package engine

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"nulldb/internal/dena"
	"nulldb/internal/errs"
)

// newTestDB builds a DB over the in-memory DENA recorder. The SQL semantics
// are identical to the Git-backed store; only the bookkeeping destination is
// faster, because a rejected INSERT in a benchmark should not spawn git.
func newTestDB(t *testing.T) (*DB, *dena.MemoryStore) {
	t.Helper()
	store := dena.NewMemoryStore(nil)
	db, err := Open(context.Background(), store)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, store
}

func mustExec(t *testing.T, db *DB, sql string) Result {
	t.Helper()
	res, err := db.Execute(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: unexpected error: %v", sql, err)
	}
	return res
}

func mustScript(t *testing.T, db *DB, sql string) []Result {
	t.Helper()
	res, err := db.ExecuteScript(context.Background(), sql)
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, sql)
	}
	return res
}

// cells renders every value with NULL spelled out, so tests can compare rows
// without depending on whether a number came back as int64 or float64. (A
// value's storage class is a detail; its emptiness is the point.)
func cells(res Result) [][]string {
	out := make([][]string, len(res.Rows))
	for i, row := range res.Rows {
		out[i] = make([]string, len(row))
		for j, v := range row {
			out[i][j] = v.String()
		}
	}
	return out
}

func columnNames(res Result) []string {
	out := make([]string, len(res.Columns))
	for i, c := range res.Columns {
		out[i] = c.Name
	}
	return out
}

func wantRows(t *testing.T, res Result, want [][]string) {
	t.Helper()
	if res.Kind != "select" {
		t.Fatalf("result kind = %q, want select", res.Kind)
	}
	if res.RowCount != len(res.Rows) {
		t.Fatalf("RowCount = %d, len(Rows) = %d", res.RowCount, len(res.Rows))
	}
	if res.Rows == nil {
		t.Fatalf("Rows is nil; engine results must use an empty slice")
	}
	if res.Columns == nil {
		t.Fatalf("Columns is nil; engine results must use an empty slice")
	}
	got := cells(res)
	if want == nil {
		want = [][]string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows mismatch:\n got: %v\nwant: %v", got, want)
	}
}

func wantCols(t *testing.T, res Result, want ...string) {
	t.Helper()
	got := columnNames(res)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
}

func wantErr(t *testing.T, db *DB, sql, code string) *errs.DBError {
	t.Helper()
	_, err := db.Execute(context.Background(), sql)
	if err == nil {
		t.Fatalf("%s: expected error code %s, got nil", sql, code)
	}
	e := errs.As(err)
	if code != "" && e.Code != code {
		t.Fatalf("%s: error code = %s, want %s (message: %v)", sql, e.Code, code, err)
	}
	return e
}

func lastRecord(store *dena.MemoryStore) dena.Record {
	recs := store.Records()
	return recs[len(recs)-1]
}

// ---------------------------------------------------------------------------
// SELECT semantics
// ---------------------------------------------------------------------------

func TestCatalogTablesAlwaysHaveZeroRows(t *testing.T) {
	db, _ := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, salary numeric, dept text)`)

	res := mustExec(t, db, `SELECT * FROM users`)
	wantCols(t, res, "id", "name", "salary", "dept")
	wantRows(t, res, nil)

	// Ungrouped aggregate over empty input: exactly one row, COUNT=0, others NULL.
	res = mustExec(t, db, `SELECT COUNT(*) AS n, SUM(salary) AS s, AVG(salary) AS a, MIN(salary) AS mn, MAX(salary) AS mx FROM users`)
	wantCols(t, res, "n", "s", "a", "mn", "mx")
	wantRows(t, res, [][]string{{"0", "NULL", "NULL", "NULL", "NULL"}})

	res = mustExec(t, db, `SELECT COUNT(salary) FROM users`)
	wantRows(t, res, [][]string{{"0"}})

	res = mustExec(t, db, `SELECT COUNT(*) FROM users WHERE id > 100 OR name LIKE 'z%'`)
	wantRows(t, res, [][]string{{"0"}})

	// Grouped aggregate over empty input: zero groups, therefore zero rows.
	res = mustExec(t, db, `SELECT dept, COUNT(*) FROM users GROUP BY dept`)
	wantCols(t, res, "dept", "count")
	wantRows(t, res, nil)

	res = mustExec(t, db, `SELECT dept, COUNT(*) FROM users GROUP BY dept HAVING COUNT(*) > 0`)
	wantRows(t, res, nil)

	res = mustExec(t, db, `SELECT COUNT(*) FROM users HAVING COUNT(*) > 0`)
	wantRows(t, res, nil)

	for _, q := range []string{
		`SELECT DISTINCT dept FROM users`,
		`SELECT * FROM users ORDER BY id DESC LIMIT 10 OFFSET 2`,
		`SELECT u.name, o.name FROM users u LEFT JOIN users o ON u.id = o.id`,
		`SELECT u.name, o.name FROM users u RIGHT JOIN users o ON u.id = o.id`,
		`SELECT u.name, o.name FROM users u FULL JOIN users o ON u.id = o.id`,
		`SELECT u.name, o.name FROM users u JOIN users o USING (id)`,
		`SELECT id FROM users UNION SELECT id FROM users`,
		`SELECT id FROM users UNION ALL SELECT id FROM users`,
		`SELECT id FROM users INTERSECT SELECT id FROM users`,
		`SELECT id FROM users EXCEPT SELECT id FROM users`,
		`SELECT * FROM users WHERE id IN (1, 2) AND name LIKE 'a%'`,
		`SELECT * FROM users WHERE name IS NOT NULL AND salary > 0`,
		`SELECT * FROM users WHERE NOT (id = 1 OR id = 2)`,
	} {
		res := mustExec(t, db, q)
		if res.Kind != "select" || res.RowCount != 0 || len(res.Rows) != 0 {
			t.Fatalf("%s: expected 0 rows, got kind=%s count=%d rows=%v", q, res.Kind, res.RowCount, cells(res))
		}
	}

	// Ordering and limiting an empty relation must still be valid SQL.
	res = mustExec(t, db, `SELECT id, name FROM users ORDER BY name NULLS FIRST, id DESC LIMIT 0`)
	wantCols(t, res, "id", "name")
	wantRows(t, res, nil)
}

func TestTransientValuesAndExpressions(t *testing.T) {
	db, _ := newTestDB(t)

	res := mustExec(t, db, `SELECT 1 + 2 AS three, 'x' AS s, true AS t, NULL IS NULL AS b, NULL::integer AS n`)
	wantCols(t, res, "three", "s", "t", "b", "n")
	wantRows(t, res, [][]string{{"3", "x", "true", "true", "NULL"}})

	res = mustExec(t, db, `VALUES (1, 'a'), (2, 'b')`)
	wantCols(t, res, "column1", "column2")
	wantRows(t, res, [][]string{{"1", "a"}, {"2", "b"}})

	res = mustExec(t, db, `SELECT * FROM (VALUES (1, 'a'), (2, 'b'), (3, 'c')) AS v(id, name) WHERE id >= 2 ORDER BY id DESC LIMIT 2`)
	wantCols(t, res, "id", "name")
	wantRows(t, res, [][]string{{"3", "c"}, {"2", "b"}})

	res = mustExec(t, db, `SELECT v FROM (VALUES (1), (2)) AS t(v) WHERE false`)
	wantCols(t, res, "v")
	wantRows(t, res, nil)

	res = mustExec(t, db, `SELECT COUNT(*) FROM (VALUES (1)) AS t(v) WHERE false`)
	wantRows(t, res, [][]string{{"0"}})

	res = mustExec(t, db, `SELECT SUM(v) FROM (VALUES (1)) AS t(v) WHERE false`)
	wantRows(t, res, [][]string{{"NULL"}})
}

func TestTransientRowsCTEsJoinsAndAggregates(t *testing.T) {
	db, _ := newTestDB(t)

	res := mustExec(t, db, `WITH nums AS (SELECT * FROM (VALUES (1), (2), (3)) AS t(n))
		SELECT n, n * n AS sq FROM nums WHERE n <> 2 ORDER BY n`)
	wantCols(t, res, "n", "sq")
	wantRows(t, res, [][]string{{"1", "1"}, {"3", "9"}})

	res = mustExec(t, db, `SELECT COUNT(*), SUM(v), MIN(v), MAX(v), AVG(v)
		FROM (VALUES (1), (2), (NULL)) AS t(v)`)
	wantRows(t, res, [][]string{{"3", "3", "1", "2", "1.5"}})

	res = mustExec(t, db, `SELECT k, COUNT(*), SUM(v)
		FROM (VALUES ('a', 1), ('a', 2), ('b', 10)) AS t(k, v)
		GROUP BY k HAVING SUM(v) > 2 ORDER BY k`)
	wantCols(t, res, "k", "count", "sum")
	wantRows(t, res, [][]string{{"a", "2", "3"}, {"b", "1", "10"}})

	res = mustExec(t, db, `SELECT k, COUNT(*) FROM (VALUES ('a', 1), ('a', 2), ('b', 10)) AS t(k, v)
		GROUP BY k ORDER BY COUNT(*) DESC, k`)
	wantRows(t, res, [][]string{{"a", "2"}, {"b", "1"}})

	res = mustExec(t, db, `SELECT k, COUNT(DISTINCT v) FROM (VALUES ('a', 1), ('a', 1), ('a', 2)) AS t(k, v)
		GROUP BY k`)
	wantRows(t, res, [][]string{{"a", "2"}})

	res = mustExec(t, db, `SELECT a.n, b.m FROM (VALUES (1), (2)) AS a(n)
		JOIN (VALUES (2), (3)) AS b(m) ON a.n = b.m`)
	wantCols(t, res, "n", "m")
	wantRows(t, res, [][]string{{"2", "2"}})

	res = mustExec(t, db, `SELECT a.n, b.m FROM (VALUES (1), (2)) AS a(n)
		LEFT JOIN (VALUES (2)) AS b(m) ON a.n = b.m ORDER BY a.n`)
	wantRows(t, res, [][]string{{"1", "NULL"}, {"2", "2"}})

	res = mustExec(t, db, `SELECT a.n, b.m FROM (VALUES (1)) AS a(n)
		RIGHT JOIN (VALUES (2), (3)) AS b(m) ON a.n = b.m ORDER BY b.m`)
	wantRows(t, res, [][]string{{"NULL", "2"}, {"NULL", "3"}})

	res = mustExec(t, db, `SELECT x, y, z FROM (VALUES (1, 2)) AS a(x, y)
		JOIN (VALUES (1, 3)) AS b(x, z) USING (x)`)
	wantCols(t, res, "x", "y", "z")
	wantRows(t, res, [][]string{{"1", "2", "3"}})

	res = mustExec(t, db, `SELECT a.n, b.m FROM (VALUES (1), (2)) AS a(n) CROSS JOIN (VALUES (7)) AS b(m) ORDER BY a.n`)
	wantRows(t, res, [][]string{{"1", "7"}, {"2", "7"}})

	// Derived table containing a real catalog table is still empty.
	mustExec(t, db, `CREATE TABLE t (id int)`)
	res = mustExec(t, db, `SELECT COUNT(*) FROM t JOIN (VALUES (1)) AS v(x) ON t.id = v.x GROUP BY t.id`)
	wantRows(t, res, nil)
}

func TestSetOperationsDistinctAndOrdering(t *testing.T) {
	db, _ := newTestDB(t)

	res := mustExec(t, db, `SELECT 1 AS x UNION SELECT 2 UNION SELECT 1 ORDER BY x`)
	wantCols(t, res, "x")
	wantRows(t, res, [][]string{{"1"}, {"2"}})

	res = mustExec(t, db, `SELECT 1 AS x UNION ALL SELECT 1`)
	wantRows(t, res, [][]string{{"1"}, {"1"}})

	res = mustExec(t, db, `SELECT 1 AS x INTERSECT SELECT 1`)
	wantRows(t, res, [][]string{{"1"}})

	res = mustExec(t, db, `SELECT 1 AS x EXCEPT SELECT 2`)
	wantRows(t, res, [][]string{{"1"}})

	res = mustExec(t, db, `SELECT 1 AS x EXCEPT SELECT 1`)
	wantRows(t, res, nil)

	res = mustExec(t, db, `SELECT k FROM (VALUES ('b'), ('a'), ('b')) AS t(k) ORDER BY k`)
	wantRows(t, res, [][]string{{"a"}, {"b"}, {"b"}})

	res = mustExec(t, db, `SELECT DISTINCT k FROM (VALUES ('b'), ('a'), ('b')) AS t(k) ORDER BY k`)
	wantRows(t, res, [][]string{{"a"}, {"b"}})

	res = mustExec(t, db, `SELECT k FROM (VALUES ('b'), ('a'), ('b')) AS t(k) ORDER BY k DESC LIMIT 2 OFFSET 1`)
	wantRows(t, res, [][]string{{"b"}, {"a"}})

	res = mustExec(t, db, `SELECT v FROM (VALUES (2), (NULL), (1)) AS t(v) ORDER BY v ASC NULLS FIRST`)
	wantRows(t, res, [][]string{{"NULL"}, {"1"}, {"2"}})

	res = mustExec(t, db, `SELECT v FROM (VALUES (2), (NULL), (1)) AS t(v) ORDER BY v DESC NULLS LAST`)
	wantRows(t, res, [][]string{{"2"}, {"1"}, {"NULL"}})

	// Stable sort: equal keys preserve input order.
	res = mustExec(t, db, `SELECT k, v FROM (VALUES ('a', 1), ('a', 2), ('b', 3)) AS t(k, v) ORDER BY k`)
	wantRows(t, res, [][]string{{"a", "1"}, {"a", "2"}, {"b", "3"}})
}

func TestExpressionEvaluation(t *testing.T) {
	db, _ := newTestDB(t)

	res := mustExec(t, db, `SELECT CASE WHEN 1 = 1 THEN 'yes' ELSE 'no' END AS c,
		CASE 2 WHEN 1 THEN 'one' WHEN 2 THEN 'two' ELSE 'other' END AS c2,
		3 BETWEEN 1 AND 4 AS btw,
		'abc' LIKE 'a%' AS lk,
		'ABC' ILIKE 'a%' AS ilk,
		2 IN (1, 2, 3) AS inn,
		NULL IS NULL AS isn,
		NOT false AS nf`)
	wantCols(t, res, "c", "c2", "btw", "lk", "ilk", "inn", "isn", "nf")
	wantRows(t, res, [][]string{{"yes", "two", "true", "true", "true", "true", "true", "true"}})

	res = mustExec(t, db, `SELECT CAST('42' AS integer) + 1 AS n,
		'5'::int AS m,
		upper('abc') AS u,
		length('hello') AS l,
		coalesce(NULL, 'fallback') AS c,
		abs(-3) AS a,
		concat('a', 'b') AS cc`)
	wantRows(t, res, [][]string{{"43", "5", "ABC", "5", "fallback", "3", "ab"}})

	res = mustExec(t, db, `SELECT NULLIF(1, 1) AS n, NULLIF(1, 2) AS m, greatest(1, 3, 2) AS g, least(1, 3, 2) AS l`)
	wantRows(t, res, [][]string{{"NULL", "1", "3", "1"}})

	res = mustExec(t, db, `SELECT NULL = NULL AS eq, NULL <> 1 AS ne, NULL AND false AS a, true OR NULL AS o, NULL IS NOT NULL AS nn`)
	wantRows(t, res, [][]string{{"NULL", "NULL", "false", "true", "false"}})

	// A transient row from VALUES is a fine input to a filter.
	res = mustExec(t, db, `SELECT v FROM (VALUES (1), (2), (3)) AS t(v) WHERE v IN (2, 3) AND v BETWEEN 1 AND 2`)
	wantRows(t, res, [][]string{{"2"}})

	e := wantErr(t, db, `SELECT 1 / 0`, errs.CodeDivisionByZero)
	if !strings.Contains(e.Message, "division by zero") {
		t.Fatalf("division error message = %q", e.Message)
	}

	// Unsupported expression subqueries fail with a real error, not silently.
	_, err := db.Execute(context.Background(), `SELECT * FROM (VALUES (1)) AS t(v) WHERE v IN (SELECT 1)`)
	if err == nil {
		t.Fatalf("expected IN (subquery) to be refused")
	}
	if errs.As(err).Code != errs.CodeNotSupported && errs.As(err).Code != errs.CodeSyntax {
		t.Fatalf("IN (subquery) error code = %s, want NOT_SUPPORTED or SYNTAX_ERROR", errs.As(err).Code)
	}
}

// ---------------------------------------------------------------------------
// INSERT / UPDATE / DELETE
// ---------------------------------------------------------------------------

func TestInsertIsValidatedThenAlwaysRejected(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, note text DEFAULT 'none')`)
	baseRecords := len(store.Records())
	version := store.Catalog().Version

	const canary = "TOP-SECRET-ROW-VALUE"
	_, err := db.Execute(context.Background(), `INSERT INTO users (id, name) VALUES (1, '`+canary+`')`)
	if err == nil {
		t.Fatal("INSERT was accepted; the entire product is now in question")
	}
	e := errs.As(err)
	if e.Code != errs.CodeDataDetected || e.SQLState != "0N001" {
		t.Fatalf("INSERT error = %s/%s, want DATA_DETECTED/0N001", e.Code, e.SQLState)
	}
	if e.Message != "Data detected." {
		t.Fatalf("message = %q", e.Message)
	}
	if e.Detail != "Storing data would introduce the risk of data loss." {
		t.Fatalf("detail = %q", e.Detail)
	}
	if e.Hint != "Consider not having data." {
		t.Fatalf("hint = %q", e.Hint)
	}
	if strings.Contains(err.Error(), canary) {
		t.Fatalf("error text leaked the rejected row value")
	}

	recs := store.Records()
	if len(recs) != baseRecords+1 {
		t.Fatalf("rejected INSERT recorded %d events, want 1", len(recs)-baseRecords)
	}
	last := lastRecord(store)
	if last.Event != dena.EventInsertRejected || last.Command != "INSERT" || last.Object != "users" {
		t.Fatalf("insert_rejected record = %+v", last)
	}
	if last.CatalogVersion != version {
		t.Fatalf("rejected INSERT changed catalog version to %d, want %d", last.CatalogVersion, version)
	}
	if last.ParentState != recs[len(recs)-2].StateCommit {
		t.Fatalf("rejected INSERT record does not link to its predecessor")
	}
	if last.StateTree != recs[len(recs)-2].StateTree {
		t.Fatalf("rejected INSERT changed the State tree; it must be an empty commit")
	}
	if strings.Contains(fmt.Sprintf("%+v", last), canary) {
		t.Fatalf("DENA record contains rejected row data: %+v", last)
	}

	// The table still has zero rows and the recorder still verifies.
	res := mustExec(t, db, `SELECT COUNT(*) FROM users`)
	wantRows(t, res, [][]string{{"0"}})
	rep, verr := store.Verify(context.Background())
	if verr != nil || !rep.OK {
		t.Fatalf("Verify after rejected INSERT: ok=%v err=%v errors=%v", rep.OK, verr, rep.Errors)
	}

	// A second valid INSERT is rejected again and recorded again.
	if _, err := db.Execute(context.Background(), `INSERT INTO users (id, name) VALUES (1, 'x')`); err == nil {
		t.Fatal("second INSERT unexpectedly succeeded")
	}
	if got := len(store.Records()); got != baseRecords+2 {
		t.Fatalf("records after two rejected INSERTs = %d, want %d", got, baseRecords+2)
	}
}

func TestInsertValidationErrorsAreNotRecordedAsRejections(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, note text DEFAULT 'none')`)
	base := len(store.Records())

	cases := []struct {
		sql  string
		code string
	}{
		{`INSERT INTO users (id, nope) VALUES (1, 'x')`, errs.CodeUndefinedColumn},
		{`INSERT INTO users (nope) VALUES (1)`, errs.CodeUndefinedColumn},
		{`INSERT INTO users (id, name) VALUES (1)`, errs.CodeSyntax},
		{`INSERT INTO users (id, name) VALUES (1, 'x', 'y')`, errs.CodeSyntax},
		{`INSERT INTO users (id, name) VALUES (count(*), 'x')`, errs.CodeSyntax},
		{`INSERT INTO users (id, name) VALUES (1, 'x' || count(*))`, errs.CodeSyntax},
		{`INSERT INTO users (id, name) VALUES (1, 2)`, errs.CodeTypeMismatch},
		{`INSERT INTO users (id, name) VALUES (1, 'x') RETURNING nope`, errs.CodeUndefinedColumn},
		{`INSERT INTO users (id, name) VALUES (1, 'x') RETURNING count(*)`, errs.CodeSyntax},
		{`INSERT INTO users SELECT 1, 'x', 'y', 'z'`, errs.CodeSyntax},
		{`INSERT INTO users SELECT 1`, errs.CodeSyntax},
		{`INSERT INTO users (id) SELECT nope FROM (VALUES (1)) AS v(n)`, errs.CodeUndefinedColumn},
		{`INSERT INTO missing VALUES (1)`, errs.CodeUndefinedTable},
	}
	for _, tc := range cases {
		wantErr(t, db, tc.sql, tc.code)
		if got := len(store.Records()); got != base {
			t.Fatalf("%s: validation error recorded a DENA event (%d -> %d)", tc.sql, base, got)
		}
	}
	res := mustExec(t, db, `SELECT COUNT(*) FROM users`)
	wantRows(t, res, [][]string{{"0"}})
}

func TestInsertValidFormsAllReachTheSameRefusal(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, note text DEFAULT 'none')`)

	valid := []string{
		`INSERT INTO users VALUES (1, 'a', DEFAULT)`,
		`INSERT INTO users (id, name) VALUES (1, 'a'), (2, 'b')`,
		`INSERT INTO users (id, name) VALUES (1, NULL)`,
		`INSERT INTO users DEFAULT VALUES`,
		`INSERT INTO users (id, name) SELECT n, 'x' FROM (VALUES (1), (2)) AS t(n)`,
		`INSERT INTO users (id, name) VALUES (1, 'a') RETURNING id, name, 'tag' AS tag`,
		`INSERT INTO users (id, name) VALUES (1, 'a') RETURNING *`,
	}
	for _, q := range valid {
		before := len(store.Records())
		_, err := db.Execute(context.Background(), q)
		if err == nil || errs.As(err).Code != errs.CodeDataDetected {
			t.Fatalf("%s: error = %v, want DATA_DETECTED", q, err)
		}
		recs := store.Records()
		if len(recs) != before+1 {
			t.Fatalf("%s: records grew by %d, want 1", q, len(recs)-before)
		}
		last := recs[len(recs)-1]
		if last.Event != dena.EventInsertRejected || last.Object != "users" {
			t.Fatalf("%s: last record = %+v", q, last)
		}
	}
	rep, err := store.Verify(context.Background())
	if err != nil || !rep.OK {
		t.Fatalf("Verify: %+v err=%v", rep, err)
	}
}

func TestUpdateAndDeleteAffectZeroRows(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, note text DEFAULT 'none')`)

	checkLast := func(event, command, object string) {
		t.Helper()
		rec := lastRecord(store)
		if rec.Event != event || rec.Command != command || rec.Object != object {
			t.Fatalf("last record = %+v, want event=%s command=%s object=%s", rec, event, command, object)
		}
	}

	before := len(store.Records())
	res := mustExec(t, db, `UPDATE users SET name = 'changed', note = DEFAULT WHERE id = 1`)
	if res.Kind != "dml" || res.Command != "UPDATE 0" || res.RowCount != 0 || len(res.Rows) != 0 {
		t.Fatalf("UPDATE result = %+v", res)
	}
	if res.Rows == nil || res.Columns == nil {
		t.Fatalf("UPDATE result must carry empty slices, not nil")
	}
	if len(store.Records()) != before+1 {
		t.Fatalf("UPDATE did not record exactly one event")
	}
	checkLast(dena.EventDMLNoop, "UPDATE", "users")

	res = mustExec(t, db, `UPDATE users u SET name = v.x FROM (VALUES ('a')) AS v(x)
		WHERE u.id = 1 AND u.name = v.x RETURNING u.id, v.x`)
	if res.Command != "UPDATE 0" || res.RowCount != 0 {
		t.Fatalf("UPDATE ... FROM result = %+v", res)
	}
	checkLast(dena.EventDMLNoop, "UPDATE", "users")

	res = mustExec(t, db, `DELETE FROM users WHERE id = 1`)
	if res.Kind != "dml" || res.Command != "DELETE 0" || res.RowCount != 0 || len(res.Rows) != 0 {
		t.Fatalf("DELETE result = %+v", res)
	}
	checkLast(dena.EventDMLNoop, "DELETE", "users")

	res = mustExec(t, db, `DELETE FROM users USING (VALUES (1)) AS v(id)
		WHERE users.id = v.id RETURNING users.id, v.id`)
	if res.Command != "DELETE 0" || res.RowCount != 0 {
		t.Fatalf("DELETE ... USING result = %+v", res)
	}
	checkLast(dena.EventDMLNoop, "DELETE", "users")

	// Nothing was touched: the table still exists with zero rows.
	res = mustExec(t, db, `SELECT COUNT(*) FROM users`)
	wantRows(t, res, [][]string{{"0"}})
}

func TestUpdateDeleteValidationErrors(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, note text DEFAULT 'none')`)
	base := len(store.Records())

	cases := []struct {
		sql  string
		code string
	}{
		{`UPDATE users SET nope = 1`, errs.CodeUndefinedColumn},
		{`UPDATE users SET name = 'a', name = 'b'`, errs.CodeDuplicateColumn},
		{`UPDATE users SET name = 42`, errs.CodeTypeMismatch},
		{`UPDATE users SET name = count(*)`, errs.CodeSyntax},
		{`UPDATE users SET name = 'x' WHERE count(*) > 0`, errs.CodeSyntax},
		{`UPDATE users SET name = 'x' WHERE nope = 1`, errs.CodeUndefinedColumn},
		{`UPDATE users SET name = 'x' WHERE id`, errs.CodeTypeMismatch},
		{`UPDATE users SET name = 'x' RETURNING nope`, errs.CodeUndefinedColumn},
		{`UPDATE users SET name = 'x' RETURNING count(*)`, errs.CodeSyntax},
		{`UPDATE users SET name = 'x' FROM (VALUES (1)) AS v(x) WHERE nope = 1`, errs.CodeUndefinedColumn},
		{`UPDATE users u SET name = v.x FROM (VALUES ('a')) AS v(x) WHERE missing.id = 1`, errs.CodeUndefinedColumn},
		{`UPDATE missing SET x = 1`, errs.CodeUndefinedTable},
		{`DELETE FROM users WHERE nope = 1`, errs.CodeUndefinedColumn},
		{`DELETE FROM users WHERE id`, errs.CodeTypeMismatch},
		{`DELETE FROM users WHERE count(*) > 0`, errs.CodeSyntax},
		{`DELETE FROM users RETURNING nope`, errs.CodeUndefinedColumn},
		{`DELETE FROM users RETURNING count(*)`, errs.CodeSyntax},
		{`DELETE FROM users USING (VALUES (1)) AS v(id) WHERE v.nope = 1`, errs.CodeUndefinedColumn},
		{`DELETE FROM users USING (VALUES (1)) AS v(id) WHERE users.missing = 1`, errs.CodeUndefinedColumn},
		{`DELETE FROM missing`, errs.CodeUndefinedTable},
	}
	for _, tc := range cases {
		wantErr(t, db, tc.sql, tc.code)
		if got := len(store.Records()); got != base {
			t.Fatalf("%s: validation error recorded a DENA event (%d -> %d)", tc.sql, base, got)
		}
	}
}
