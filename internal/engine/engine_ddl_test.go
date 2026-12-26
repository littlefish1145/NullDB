package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"nulldb/internal/catalog"
	"nulldb/internal/dena"
	"nulldb/internal/errs"
)

func mustTable(t *testing.T, db *DB, name string) *catalog.Table {
	t.Helper()
	tbl := db.Catalog().FindTable(name)
	if tbl == nil {
		t.Fatalf("table %q not found in catalog", name)
	}
	return tbl
}

func mustIndex(t *testing.T, db *DB, name string) *catalog.Index {
	t.Helper()
	idx := db.Catalog().FindIndex(name)
	if idx == nil {
		t.Fatalf("index %q not found in catalog", name)
	}
	return idx
}

// checkLastCommit asserts that the newest DENA record is a commit event for
// the given command/object and that its catalog version matches the committed
// metadata. Every durable DDL change must end with one of these.
func checkLastCommit(t *testing.T, store *dena.MemoryStore, command, object string) dena.Record {
	t.Helper()
	rec := lastRecord(store)
	if rec.Event != dena.EventCommit || rec.Command != command || rec.Object != object {
		t.Fatalf("last record = %+v, want commit %s/%s", rec, command, object)
	}
	if rec.CatalogVersion != store.Catalog().Version {
		t.Fatalf("last record catalog version = %d, store catalog = %d", rec.CatalogVersion, store.Catalog().Version)
	}
	return rec
}

func TestCreateTableValidationAndMetadata(t *testing.T) {
	db, store := newTestDB(t)
	if n := len(store.Records()); n != 1 {
		t.Fatalf("fresh memory store has %d records, want genesis only", n)
	}

	mustExec(t, db, `CREATE TABLE users (
		id integer PRIMARY KEY,
		email text UNIQUE,
		name text NOT NULL DEFAULT 'anon',
		score numeric DEFAULT 0,
		dept text,
		CONSTRAINT uq_name_dept UNIQUE (name, dept)
	)`)
	tbl := mustTable(t, db, "users")
	if len(tbl.Columns) != 5 {
		t.Fatalf("users has %d columns, want 5", len(tbl.Columns))
	}
	if !reflect.DeepEqual(tbl.PrimaryKey, []string{"id"}) {
		t.Fatalf("primary key = %v", tbl.PrimaryKey)
	}
	id := tbl.Columns[tbl.ColumnIndex("id")]
	if !id.PrimaryKey || !id.NotNull || id.Type.Name != "integer" {
		t.Fatalf("id column metadata = %+v", id)
	}
	email := tbl.Columns[tbl.ColumnIndex("email")]
	if !email.Unique || email.Type.Name != "text" || email.NotNull {
		t.Fatalf("email column metadata = %+v", email)
	}
	name := tbl.Columns[tbl.ColumnIndex("name")]
	if !name.NotNull || name.Default != "'anon'" {
		t.Fatalf("name column metadata = %+v", name)
	}
	score := tbl.Columns[tbl.ColumnIndex("score")]
	if score.Default != "0" || score.Type.Name != "numeric" {
		t.Fatalf("score column metadata = %+v", score)
	}
	wantUniques := [][]string{{"email"}, {"name", "dept"}}
	if !reflect.DeepEqual(tbl.Uniques, wantUniques) {
		t.Fatalf("uniques = %v, want %v", tbl.Uniques, wantUniques)
	}
	if tbl.HasColumn("rows") {
		t.Fatal("catalog table somehow has a rows column")
	}
	rec := checkLastCommit(t, store, "CREATE TABLE", "users")
	if rec.CatalogVersion != 1 {
		t.Fatalf("first commit catalog version = %d, want 1", rec.CatalogVersion)
	}

	// IF NOT EXISTS is a true no-op: no version bump, no DENA event.
	before := len(store.Records())
	res := mustExec(t, db, `CREATE TABLE IF NOT EXISTS users (x int)`)
	if !strings.Contains(res.Message, "already exists") {
		t.Fatalf("IF NOT EXISTS message = %q", res.Message)
	}
	if len(store.Records()) != before || store.Catalog().Version != 1 {
		t.Fatalf("CREATE TABLE IF NOT EXISTS changed state: records=%d version=%d", len(store.Records()), store.Catalog().Version)
	}

	// Composite primary key.
	mustExec(t, db, `CREATE TABLE pk2 (a int, b int, PRIMARY KEY (a, b))`)
	tbl = mustTable(t, db, "pk2")
	if !reflect.DeepEqual(tbl.PrimaryKey, []string{"a", "b"}) {
		t.Fatalf("composite primary key = %v", tbl.PrimaryKey)
	}
	for _, c := range tbl.Columns {
		if !c.PrimaryKey || !c.NotNull {
			t.Fatalf("primary key column %q metadata = %+v", c.Name, c)
		}
	}

	// References and CHECK are parsed; they are metadata-free tautologies over
	// an empty table and do not prevent creation.
	mustExec(t, db, `CREATE TABLE refs (a int REFERENCES pk2(a), b int CHECK (b > 0))`)
	if !mustTable(t, db, "refs").HasColumn("a") {
		t.Fatal("table with REFERENCES was not created correctly")
	}

	// Schema qualification: public is the only schema.
	mustExec(t, db, `CREATE TABLE public.ok (a int)`)
	if db.Catalog().FindTable("ok") == nil {
		t.Fatal("public.ok was not created")
	}
	if e := wantErr(t, db, `CREATE TABLE private.no (a int)`, errs.CodeUndefinedTable); e.SQLState != "3F000" {
		t.Fatalf("unknown schema sqlstate = %s, want 3F000", e.SQLState)
	}

	version := store.Catalog().Version
	count := len(store.Records())
	bad := []struct {
		sql   string
		code  string
		state string
	}{
		{`CREATE TABLE users (x int)`, errs.CodeDuplicateTable, "42P07"},
		{`CREATE TABLE bad (a int, a text)`, errs.CodeDuplicateColumn, "42701"},
		{`CREATE TABLE bad (a int PRIMARY KEY, b int PRIMARY KEY)`, errs.CodeInvalidArgument, "42P16"},
		{`CREATE TABLE bad (a int PRIMARY KEY, b int, PRIMARY KEY (b))`, errs.CodeInvalidArgument, "42P16"},
		{`CREATE TABLE bad (a int, PRIMARY KEY (nope))`, errs.CodeUndefinedColumn, "42703"},
		{`CREATE TABLE bad (a int, UNIQUE (nope))`, errs.CodeUndefinedColumn, "42703"},
		{`CREATE TABLE bad (a int UNIQUE, b int, UNIQUE (a))`, errs.CodeInvalidArgument, "42P16"},
		{`CREATE TABLE bad (a int, UNIQUE (a, a))`, errs.CodeDuplicateColumn, "42701"},
		{`CREATE TABLE bad (a integer DEFAULT true)`, errs.CodeTypeMismatch, "42804"},
		{`CREATE TABLE bad (a integer DEFAULT missing_column)`, errs.CodeUndefinedColumn, "42703"},
		{`CREATE TABLE bad ()`, errs.CodeSyntax, "42601"},
		{`CREATE TEMP TABLE bad (a int)`, errs.CodeSyntax, "42601"},
	}
	for _, tc := range bad {
		e := wantErr(t, db, tc.sql, tc.code)
		if tc.state != "" && e.SQLState != tc.state {
			t.Fatalf("%s: sqlstate = %s, want %s", tc.sql, e.SQLState, tc.state)
		}
	}
	if store.Catalog().Version != version || len(store.Records()) != count {
		t.Fatalf("failed CREATE TABLE mutated state: version %d -> %d, records %d -> %d",
			version, store.Catalog().Version, count, len(store.Records()))
	}
}

func TestCreateAndDropIndex(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id int PRIMARY KEY, name text, email text)`)

	// Omitted index name is generated deterministically.
	mustExec(t, db, `CREATE INDEX ON users (name, email DESC)`)
	idx := mustIndex(t, db, "users_name_email_idx")
	if !reflect.DeepEqual(idx.Columns, []string{"name", "email"}) || !reflect.DeepEqual(idx.Desc, []bool{false, true}) {
		t.Fatalf("generated index metadata = %+v", idx)
	}
	if idx.Table != "users" || idx.Method != "btree" || idx.Unique {
		t.Fatalf("generated index metadata = %+v", idx)
	}
	checkLastCommit(t, store, "CREATE INDEX", "users_name_email_idx")

	mustExec(t, db, `CREATE INDEX ON users (name, email DESC)`)
	mustIndex(t, db, "users_name_email_idx2")

	mustExec(t, db, `CREATE UNIQUE INDEX idx_email ON users (email) WHERE email IS NOT NULL`)
	if idx := mustIndex(t, db, "idx_email"); !idx.Unique || idx.Table != "users" {
		t.Fatalf("unique index metadata = %+v", idx)
	}
	checkLastCommit(t, store, "CREATE INDEX", "idx_email")

	// IF NOT EXISTS duplicate is a no-op.
	version, count := store.Catalog().Version, len(store.Records())
	res := mustExec(t, db, `CREATE INDEX IF NOT EXISTS idx_email ON users (email)`)
	if !strings.Contains(res.Message, "already exists") {
		t.Fatalf("IF NOT EXISTS index message = %q", res.Message)
	}
	if store.Catalog().Version != version || len(store.Records()) != count {
		t.Fatal("CREATE INDEX IF NOT EXISTS recorded a change")
	}
	if e := wantErr(t, db, `CREATE INDEX idx_email ON users (email)`, errs.CodeDuplicateIndex); e.SQLState != "42P07" {
		t.Fatalf("duplicate index sqlstate = %s", e.SQLState)
	}

	// Invalid index definitions are not recorded.
	bad := []struct {
		sql  string
		code string
	}{
		{`CREATE INDEX bad ON users (nope)`, errs.CodeUndefinedColumn},
		{`CREATE INDEX bad ON missing (a)`, errs.CodeUndefinedTable},
		{`CREATE INDEX bad ON users (name) WHERE name`, errs.CodeTypeMismatch},
		{`CREATE INDEX bad ON users (name) WHERE count(*) > 0`, errs.CodeSyntax},
		{`CREATE INDEX bad ON private.users (name)`, errs.CodeUndefinedTable},
	}
	for _, tc := range bad {
		wantErr(t, db, tc.sql, tc.code)
		if store.Catalog().Version != version || len(store.Records()) != count {
			t.Fatalf("%s: failed CREATE INDEX mutated state", tc.sql)
		}
	}

	// Drop multiple indexes atomically.
	mustExec(t, db, `DROP INDEX users_name_email_idx, idx_email`)
	if db.Catalog().FindIndex("users_name_email_idx") != nil || db.Catalog().FindIndex("idx_email") != nil {
		t.Fatal("DROP INDEX left index metadata behind")
	}
	checkLastCommit(t, store, "DROP INDEX", "indexes")

	// Missing index, with and without IF EXISTS.
	count = len(store.Records())
	mustExec(t, db, `DROP INDEX IF EXISTS ghost`)
	if len(store.Records()) != count {
		t.Fatal("DROP INDEX IF EXISTS ghost recorded an event")
	}
	if e := wantErr(t, db, `DROP INDEX ghost`, errs.CodeUndefinedIndex); e.SQLState != "42704" {
		t.Fatalf("missing index sqlstate = %s", e.SQLState)
	}

	// Atomic failure: a batch containing a missing index drops nothing.
	before := store.Catalog().Version
	if _, err := db.Execute(context.Background(), `DROP INDEX users_name_email_idx2, ghost`); err == nil {
		t.Fatal("DROP INDEX with a missing name unexpectedly succeeded")
	}
	if db.Catalog().Version != before || db.Catalog().FindIndex("users_name_email_idx2") == nil {
		t.Fatal("failed multi-name DROP INDEX was not atomic")
	}
}

func TestAlterTableMetadata(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, email text)`)
	mustExec(t, db, `CREATE INDEX idx_name ON users (name)`)

	// ADD COLUMN and IF NOT EXISTS.
	mustExec(t, db, `ALTER TABLE users ADD COLUMN age int NOT NULL DEFAULT 0`)
	mustTable(t, db, "users")
	tbl := mustTable(t, db, "users")
	age := tbl.Columns[tbl.ColumnIndex("age")]
	if age == nil || !age.NotNull || age.Default != "0" || age.Type.Name != "integer" {
		t.Fatalf("added column metadata = %+v", age)
	}
	checkLastCommit(t, store, "ALTER TABLE", "users")

	version, count := store.Catalog().Version, len(store.Records())
	mustExec(t, db, `ALTER TABLE users ADD COLUMN IF NOT EXISTS age bigint`)
	if store.Catalog().Version != version || len(store.Records()) != count {
		t.Fatal("ADD COLUMN IF NOT EXISTS of an existing column changed state")
	}
	if got := mustTable(t, db, "users").Columns[3].Type.Name; got != "integer" {
		t.Fatalf("age type = %s, want unchanged integer", got)
	}
	before := store.Catalog().Version
	wantErr(t, db, `ALTER TABLE users ADD COLUMN age int`, errs.CodeDuplicateColumn)
	wantErr(t, db, `ALTER TABLE users ADD COLUMN id2 int PRIMARY KEY`, errs.CodeInvalidArgument)
	wantErr(t, db, `ALTER TABLE users ADD COLUMN bad int DEFAULT true`, errs.CodeTypeMismatch)
	if store.Catalog().Version != before {
		t.Fatal("failed ADD COLUMN changed the catalog")
	}

	// Column-level UNIQUE on ADD COLUMN becomes a unique constraint.
	mustExec(t, db, `ALTER TABLE users ADD COLUMN tag text UNIQUE`)
	if tag := mustTable(t, db, "users").Columns[4]; !tag.Unique || !mustTable(t, db, "users").HasColumn("tag") {
		t.Fatalf("added UNIQUE column metadata = %+v", tag)
	}
	found := false
	for _, u := range mustTable(t, db, "users").Uniques {
		if reflect.DeepEqual(u, []string{"tag"}) {
			found = true
		}
	}
	if !found {
		t.Fatalf("UNIQUE constraint for tag missing from %v", mustTable(t, db, "users").Uniques)
	}

	// RENAME COLUMN updates primary key and index metadata.
	mustExec(t, db, `ALTER TABLE users RENAME COLUMN name TO full_name`)
	if idx := mustIndex(t, db, "idx_name"); !reflect.DeepEqual(idx.Columns, []string{"full_name"}) {
		t.Fatalf("index columns after rename = %v", idx.Columns)
	}
	mustExec(t, db, `ALTER TABLE users RENAME COLUMN id TO uid`)
	tbl = mustTable(t, db, "users")
	if !reflect.DeepEqual(tbl.PrimaryKey, []string{"uid"}) || !tbl.Columns[tbl.ColumnIndex("uid")].PrimaryKey {
		t.Fatalf("primary key after rename = %v", tbl.PrimaryKey)
	}
	wantErr(t, db, `ALTER TABLE users RENAME COLUMN nope TO x`, errs.CodeUndefinedColumn)

	// ALTER TYPE.
	mustExec(t, db, `ALTER TABLE users ALTER COLUMN full_name TYPE varchar(100)`)
	if got := mustTable(t, db, "users").Columns[1].Type.Name; got != "text" {
		t.Fatalf("type after ALTER TYPE = %s, want text (varchar canonicalised)", got)
	}

	// SET/DROP NOT NULL and DEFAULT.
	mustExec(t, db, `ALTER TABLE users ALTER COLUMN email SET NOT NULL`)
	if !mustTable(t, db, "users").Columns[2].NotNull {
		t.Fatal("email should be NOT NULL")
	}
	mustExec(t, db, `ALTER TABLE users ALTER COLUMN email DROP NOT NULL`)
	if mustTable(t, db, "users").Columns[2].NotNull {
		t.Fatal("email should no longer be NOT NULL")
	}
	mustExec(t, db, `ALTER TABLE users ALTER COLUMN email SET DEFAULT 'none@example.com'`)
	if got := mustTable(t, db, "users").Columns[2].Default; got != "'none@example.com'" {
		t.Fatalf("default = %q", got)
	}
	v := store.Catalog().Version
	wantErr(t, db, `ALTER TABLE users ALTER COLUMN email SET DEFAULT 123`, errs.CodeTypeMismatch)
	if store.Catalog().Version != v {
		t.Fatal("failed SET DEFAULT changed catalog")
	}
	mustExec(t, db, `ALTER TABLE users ALTER COLUMN email DROP DEFAULT`)
	if got := mustTable(t, db, "users").Columns[2].Default; got != "" {
		t.Fatalf("default after DROP DEFAULT = %q", got)
	}

	// ADD CONSTRAINT.
	mustExec(t, db, `ALTER TABLE users ADD CONSTRAINT uq_email UNIQUE (email)`)
	found = false
	for _, u := range mustTable(t, db, "users").Uniques {
		if reflect.DeepEqual(u, []string{"email"}) {
			found = true
		}
	}
	if !found {
		t.Fatalf("ALTER TABLE ADD CONSTRAINT UNIQUE did not register email: %v", mustTable(t, db, "users").Uniques)
	}
	wantErr(t, db, `ALTER TABLE users ADD PRIMARY KEY (email)`, errs.CodeInvalidArgument)
	wantErr(t, db, `ALTER TABLE users ADD CONSTRAINT uq_bad UNIQUE (nope)`, errs.CodeUndefinedColumn)

	// RENAME TABLE updates the table name and every index's table reference.
	mustExec(t, db, `ALTER TABLE users RENAME TO members`)
	if db.Catalog().FindTable("users") != nil || db.Catalog().FindTable("members") == nil {
		t.Fatal("table rename did not update catalog")
	}
	if idx := mustIndex(t, db, "idx_name"); idx.Table != "members" {
		t.Fatalf("index table after rename = %q, want members", idx.Table)
	}
	checkLastCommit(t, store, "ALTER TABLE", "members")
	wantErr(t, db, `ALTER TABLE missing RENAME TO x`, errs.CodeUndefinedTable)
	mustExec(t, db, `ALTER TABLE IF EXISTS missing ADD COLUMN x int`)

	// DROP COLUMN updates constraints and dependent indexes.
	mustExec(t, db, `CREATE INDEX idx_full ON members (full_name)`)
	mustExec(t, db, `ALTER TABLE members DROP COLUMN full_name`)
	if mustTable(t, db, "members").HasColumn("full_name") {
		t.Fatal("dropped column still present")
	}
	if db.Catalog().FindIndex("idx_full") != nil {
		t.Fatal("index depending on dropped column was not dropped")
	}
	checkLastCommit(t, store, "ALTER TABLE", "members")
	before = store.Catalog().Version
	mustExec(t, db, `ALTER TABLE members DROP COLUMN IF EXISTS full_name`)
	if store.Catalog().Version != before {
		t.Fatal("DROP COLUMN IF EXISTS on absent column changed catalog")
	}
	wantErr(t, db, `ALTER TABLE members DROP COLUMN nope`, errs.CodeUndefinedColumn)

	// The last column cannot be dropped; PostgreSQL treats a zero-column table
	// as an error, and even our emptiness needs a container.
	mustExec(t, db, `CREATE TABLE solo (x int)`)
	if e := wantErr(t, db, `ALTER TABLE solo DROP COLUMN x`, errs.CodeInvalidArgument); e.SQLState != "42P16" {
		t.Fatalf("drop last column sqlstate = %s", e.SQLState)
	}
	if !mustTable(t, db, "solo").HasColumn("x") {
		t.Fatal("solo.x was dropped despite the refusal")
	}

	rep, err := store.Verify(context.Background())
	if err != nil || !rep.OK {
		t.Fatalf("Verify: ok=%v err=%v errors=%v", rep.OK, err, rep.Errors)
	}
}

func TestDropTableAtomicityAndIndexCleanup(t *testing.T) {
	db, store := newTestDB(t)
	mustExec(t, db, `CREATE TABLE a (id int)`)
	mustExec(t, db, `CREATE TABLE b (id int)`)
	mustExec(t, db, `CREATE INDEX idx_a ON a (id)`)

	// A batch with a missing table removes nothing.
	beforeVersion, beforeCount := store.Catalog().Version, len(store.Records())
	if _, err := db.Execute(context.Background(), `DROP TABLE a, ghost`); err == nil {
		t.Fatal("DROP TABLE a, ghost unexpectedly succeeded")
	}
	if db.Catalog().FindTable("a") == nil || db.Catalog().FindIndex("idx_a") == nil || store.Catalog().Version != beforeVersion || len(store.Records()) != beforeCount {
		t.Fatal("failed DROP TABLE was not atomic")
	}

	// IF EXISTS skips missing names and still drops present ones.
	mustExec(t, db, `DROP TABLE IF EXISTS a, ghost`)
	if db.Catalog().FindTable("a") != nil {
		t.Fatal("table a still exists")
	}
	if db.Catalog().FindIndex("idx_a") != nil {
		t.Fatal("index on dropped table a still exists")
	}
	checkLastCommit(t, store, "DROP TABLE", "tables")

	// Pure no-op: nothing dropped, no event.
	count := len(store.Records())
	res := mustExec(t, db, `DROP TABLE IF EXISTS ghost1, ghost2`)
	if !strings.Contains(res.Message, "nothing to drop") {
		t.Fatalf("no-op DROP TABLE message = %q", res.Message)
	}
	if len(store.Records()) != count {
		t.Fatal("DROP TABLE IF EXISTS with no existing tables recorded an event")
	}
	wantErr(t, db, `DROP TABLE ghost`, errs.CodeUndefinedTable)

	// Dropping b succeeds; b's catalog entry is gone.
	mustExec(t, db, `DROP TABLE b`)
	if db.Catalog().FindTable("b") != nil {
		t.Fatal("table b still exists")
	}
}

func TestTransactionsAndSavepoints(t *testing.T) {
	db, store := newTestDB(t)
	ctx := context.Background()
	base := len(store.Records())

	// Plain begin/commit with a staged table.
	res := mustExec(t, db, `BEGIN`)
	if res.Kind != "transaction" || res.Command != "BEGIN" || !db.InTransaction() {
		t.Fatalf("BEGIN result = %+v inTx=%v", res, db.InTransaction())
	}
	mustExec(t, db, `CREATE TABLE a (id int)`)
	if db.Catalog().FindTable("a") == nil {
		t.Fatal("staged table a is not visible inside its transaction")
	}
	if len(store.Records()) != base {
		t.Fatal("uncommitted DDL was recorded in DENA before COMMIT")
	}
	if store.Catalog().FindTable("a") != nil {
		t.Fatal("uncommitted DDL reached the DENA store before COMMIT")
	}
	res = mustExec(t, db, `COMMIT`)
	if res.Command != "COMMIT" || db.InTransaction() {
		t.Fatalf("COMMIT result = %+v inTx=%v", res, db.InTransaction())
	}
	if len(store.Records()) != base+1 {
		t.Fatalf("COMMIT recorded %d events, want 1", len(store.Records())-base)
	}
	rec := checkLastCommit(t, store, "COMMIT", "")
	if store.Catalog().FindTable("a") == nil || rec.CatalogVersion != store.Catalog().Version {
		t.Fatal("committed catalog not recorded in DENA")
	}

	// Rollback restores the snapshot and records a rollback event.
	base = len(store.Records())
	mustExec(t, db, `BEGIN`)
	mustExec(t, db, `CREATE TABLE b (id int)`)
	mustExec(t, db, `CREATE TABLE c (id int)`)
	mustExec(t, db, `ROLLBACK`)
	if db.InTransaction() || db.Catalog().FindTable("b") != nil || db.Catalog().FindTable("c") != nil {
		t.Fatal("ROLLBACK did not restore catalog metadata")
	}
	if store.Catalog().FindTable("b") != nil {
		t.Fatal("rolled-back table reached DENA")
	}
	if len(store.Records()) != base+1 {
		t.Fatalf("ROLLBACK recorded %d events, want 1", len(store.Records())-base)
	}
	if rec := lastRecord(store); rec.Event != dena.EventRollback || rec.Command != "ROLLBACK" {
		t.Fatalf("rollback record = %+v", rec)
	}

	// Savepoints: ROLLBACK TO restores metadata and keeps earlier work.
	mustExec(t, db, `BEGIN`)
	mustExec(t, db, `CREATE TABLE s0 (x int)`)
	mustExec(t, db, `SAVEPOINT one`)
	mustExec(t, db, `CREATE TABLE s1 (x int)`)
	mustExec(t, db, `SAVEPOINT two`)
	mustExec(t, db, `CREATE TABLE s2 (x int)`)
	mustExec(t, db, `ROLLBACK TO SAVEPOINT one`)
	if db.Catalog().FindTable("s0") == nil || db.Catalog().FindTable("s1") != nil || db.Catalog().FindTable("s2") != nil {
		t.Fatal("ROLLBACK TO SAVEPOINT one produced the wrong catalog")
	}
	mustExec(t, db, `CREATE TABLE s1b (x int)`)
	mustExec(t, db, `RELEASE SAVEPOINT one`)
	mustExec(t, db, `COMMIT`)
	if db.Catalog().FindTable("s0") == nil || db.Catalog().FindTable("s1b") == nil || db.Catalog().FindTable("s1") != nil {
		t.Fatal("committed catalog after savepoint work is wrong")
	}
	checkLastCommit(t, store, "COMMIT", "")

	// A released savepoint is gone; rolling back to it is an error and, like
	// any statement error in a transaction, aborts the transaction.
	mustExec(t, db, `BEGIN`)
	mustExec(t, db, `SAVEPOINT gone`)
	mustExec(t, db, `RELEASE SAVEPOINT gone`)
	if e := wantErr(t, db, `ROLLBACK TO SAVEPOINT gone`, errs.CodeSavepoint); e.SQLState != "3B001" {
		t.Fatalf("released savepoint sqlstate = %s", e.SQLState)
	}
	if !db.txm.Aborted() {
		t.Fatal("failed ROLLBACK TO SAVEPOINT did not abort the transaction")
	}
	mustExec(t, db, `ROLLBACK`)

	// A transaction that changes no metadata records no commit event.
	before := len(store.Records())
	rs := mustScript(t, db, `BEGIN; SELECT 1; COMMIT`)
	res = rs[len(rs)-1]
	if res.Command != "COMMIT" {
		t.Fatalf("script result = %+v", res)
	}
	if len(store.Records()) != before {
		t.Fatalf("no-change transaction recorded %d events, want 0", len(store.Records())-before)
	}

	// Transaction control outside a transaction.
	wantErr(t, db, `COMMIT`, errs.CodeNoTransaction)
	wantErr(t, db, `ROLLBACK`, errs.CodeNoTransaction)
	wantErr(t, db, `SAVEPOINT x`, errs.CodeNoTransaction)
	if e := wantErr(t, db, `RELEASE SAVEPOINT x`, errs.CodeNoTransaction); e.SQLState != "25P01" {
		t.Fatalf("RELEASE outside transaction sqlstate = %s", e.SQLState)
	}
	mustExec(t, db, `BEGIN`)
	wantErr(t, db, `BEGIN`, errs.CodeTransaction)

	// A rejected INSERT aborts an explicit transaction. COMMIT of an aborted
	// transaction behaves like ROLLBACK and records a rollback event.
	mustExec(t, db, `ROLLBACK`) // close the transaction opened above
	mustExec(t, db, `BEGIN`)
	mustExec(t, db, `CREATE TABLE doomed (x int)`)
	base = len(store.Records())
	_, err := db.Execute(ctx, `INSERT INTO doomed VALUES (1)`)
	if err == nil || errs.As(err).Code != errs.CodeDataDetected {
		t.Fatalf("INSERT in transaction: %v", err)
	}
	if len(store.Records()) != base+1 || lastRecord(store).Event != dena.EventInsertRejected {
		t.Fatal("rejected INSERT inside transaction was not recorded immediately")
	}
	if !db.InTransaction() {
		t.Fatal("aborted transaction should still be open")
	}
	if e := wantErr(t, db, `SELECT 1`, errs.CodeAborted); e.SQLState != "25P02" {
		t.Fatalf("aborted transaction sqlstate = %s", e.SQLState)
	}
	if e := wantErr(t, db, `CREATE TABLE nope (x int)`, errs.CodeAborted); e.SQLState != "25P02" {
		t.Fatalf("DDL in aborted transaction sqlstate = %s", e.SQLState)
	}
	res = mustExec(t, db, `COMMIT`)
	if res.Command != "ROLLBACK" {
		t.Fatalf("COMMIT of aborted transaction = %+v, want Command ROLLBACK", res)
	}
	if db.InTransaction() || db.Catalog().FindTable("doomed") != nil {
		t.Fatal("aborted transaction was not rolled back")
	}
	if store.Catalog().FindTable("doomed") != nil {
		t.Fatal("aborted transaction's table reached DENA")
	}
	if rec := lastRecord(store); rec.Event != dena.EventRollback || rec.Command != "COMMIT" {
		t.Fatalf("record for COMMIT of aborted tx = %+v", rec)
	}

	// A regular error aborts the transaction; ROLLBACK TO SAVEPOINT clears the
	// aborted state and allows the transaction to continue and commit.
	mustExec(t, db, `BEGIN`)
	mustExec(t, db, `SAVEPOINT sp`)
	mustExec(t, db, `CREATE TABLE keep (x int)`)
	wantErr(t, db, `SELECT 1 / 0`, errs.CodeDivisionByZero)
	wantErr(t, db, `SELECT 1`, errs.CodeAborted)
	mustExec(t, db, `ROLLBACK TO SAVEPOINT sp`)
	mustExec(t, db, `CREATE TABLE kept (x int)`)
	mustExec(t, db, `COMMIT`)
	if db.Catalog().FindTable("keep") != nil || db.Catalog().FindTable("kept") == nil {
		t.Fatal("ROLLBACK TO SAVEPOINT after error produced the wrong catalog")
	}
	checkLastCommit(t, store, "COMMIT", "")

	// DML no-op events inside a transaction are recorded immediately with the
	// currently committed catalog version, not the staged one.
	mustExec(t, db, `BEGIN`)
	stagedBaseVersion := store.Catalog().Version
	mustExec(t, db, `CREATE TABLE txlog (x int)`)
	mustExec(t, db, `DELETE FROM txlog`)
	rec = lastRecord(store)
	if rec.Event != dena.EventDMLNoop || rec.CatalogVersion != stagedBaseVersion {
		t.Fatalf("in-transaction dml_noop record = %+v, want catalog version %d", rec, stagedBaseVersion)
	}
	mustExec(t, db, `COMMIT`)
	if rec = lastRecord(store); rec.Event != dena.EventCommit || rec.CatalogVersion <= stagedBaseVersion {
		t.Fatalf("commit record after staged DDL = %+v", rec)
	}

	// A new session sharing the recorder sees committed metadata, not staged.
	db2, err := Open(ctx, store)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if db2.Catalog().FindTable("txlog") == nil {
		t.Fatal("reopened session does not see committed table")
	}
	rep, err := store.Verify(ctx)
	if err != nil || !rep.OK {
		t.Fatalf("Verify after transactions: ok=%v err=%v errors=%v", rep.OK, err, rep.Errors)
	}
}
