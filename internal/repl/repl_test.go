package repl

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"nulldb/internal/dena"
	"nulldb/internal/engine"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// newTestDB builds an engine on the in-memory DENA recorder. REPL tests have
// no opinion about Git; they are about what a human or a script sees.
func newTestDB(t *testing.T) *engine.DB {
	t.Helper()
	db, err := engine.Open(context.Background(), dena.NewMemoryStore(nil))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func textField(name string) types.Field {
	return types.Field{Name: name, Type: types.TypeText}
}

func TestFormatTableAlignmentNullAndTrailingTrim(t *testing.T) {
	cols := []types.Field{textField("id"), textField("name")}
	rows := [][]types.Value{
		{types.IntValue(1), types.StringValue("ada")},
		{types.Null, types.StringValue("bob")},
	}
	got := FormatTable(cols, rows)
	// The human table format renders NULL as the empty string (psql's
	// default, and on-brand). Numeric values are right-aligned, everything
	// else left-aligned, and no line keeps trailing spaces.
	want := "" +
		"id | name\n" +
		"----+------\n" +
		" 1 | ada\n" +
		"   | bob\n" +
		"(2 rows)\n"
	if got != want {
		t.Fatalf("FormatTable =\n%s\nwant\n%s", got, want)
	}

	// Empty result: only header, separator, and the honest count.
	got = FormatTable([]types.Field{textField("x"), textField("long_name")}, nil)
	want = "" +
		"x | long_name\n" +
		"---+-----------\n" +
		"(0 rows)\n"
	if got != want {
		t.Fatalf("empty FormatTable =\n%s\nwant\n%s", got, want)
	}

	// One row uses the singular caption.
	got = FormatTable([]types.Field{textField("n")}, [][]types.Value{{types.IntValue(42)}})
	if !strings.HasSuffix(got, "(1 row)\n") {
		t.Fatalf("one-row table caption = %q, want (1 row)", got)
	}
	if !strings.Contains(got, "n\n----\n42\n(1 row)\n") {
		t.Fatalf("one-row table =\n%s", got)
	}

	// A missing trailing cell simply prints as the empty string.
	short := FormatTable([]types.Field{textField("a"), textField("b")}, [][]types.Value{{types.StringValue("x")}})
	if !strings.Contains(short, "x |\n") {
		t.Fatalf("short row should trim to %q, got:\n%s", "x |", short)
	}
}

func TestFormatErrorAndEnvelopes(t *testing.T) {
	// FormatError is the PostgreSQL-style text a human sees.
	txt := FormatError(errs.DataDetected())
	for _, want := range []string{
		"ERROR: Data detected.\n",
		"DETAIL: Storing data would introduce the risk of data loss.\n",
		"HINT: Consider not having data.\n",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("FormatError missing %q:\n%s", want, txt)
		}
	}
	if FormatError(nil) != "" {
		t.Fatal("FormatError(nil) is not empty")
	}

	// A Result with nil slices still has JSON arrays, never null.
	env := Envelope(engine.Result{Command: "SELECT"})
	if !env.OK || env.Kind != "result" || env.Command != "SELECT" {
		t.Fatalf("envelope header = %+v", env)
	}
	line := marshalLine(env)
	if strings.Contains(line, `"columns":null`) || strings.Contains(line, `"rows":null`) {
		t.Fatalf("envelope leaked a null array: %s", line)
	}
	for _, key := range []string{`"ok":true`, `"kind":"result"`, `"command":"SELECT"`, `"row_count":0`, `"columns":[]`, `"rows":[]`} {
		if !strings.Contains(line, key) {
			t.Fatalf("envelope missing %s: %s", key, line)
		}
	}
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("marshalLine must produce exactly one line, got %q", line)
	}

	// Errors use ok=false, kind="error", and an error object, and still have
	// array fields rather than null.
	eerr := marshalLine(ErrorEnvelope(errs.DataDetected()))
	for _, key := range []string{`"ok":false`, `"kind":"error"`, `"row_count":0`, `"columns":[]`, `"rows":[]`, `"error":{`, `"code":"DATA_DETECTED"`, `"sqlstate":"0N001"`, `"message":"Data detected."`, `"detail":"Storing data would introduce the risk of data loss."`, `"hint":"Consider not having data."`} {
		if !strings.Contains(eerr, key) {
			t.Fatalf("error envelope missing %s: %s", key, eerr)
		}
	}
	if strings.Contains(eerr, `"ok":true`) {
		t.Fatalf("error envelope claims ok=true: %s", eerr)
	}
}

func TestInputComplete(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"   \n\t", false},
		{"SELECT 1\n", false},
		{"SELECT 1;\n", true},
		{"SELECT 1;   \n", true},
		{"SELECT 1; SELECT 2;", true},
		{"SELECT 1; SELECT 2", false},
		{"SELECT 1; SELECT 2;", true},
		{"SELECT ';'", false},
		{"SELECT ';';\n", true},
		{"SELECT 'it''s;';\n", true},
		{"SELECT 'unterminated;\n", false},
		{`SELECT "ident;name"`, false},
		{`SELECT "a""b;" ;`, true},
		{"SELECT 1 -- ;\n", false},
		{"SELECT 1 -- ;\n;\n", true},
		{"SELECT /* ; */ 1", false},
		{"SELECT /* ; */ 1;", true},
		{"SELECT /* outer /* ; */ still comment */ 1", false},
		{"SELECT /* outer /* ; */ still comment */ 1;", true},
		{`\dt` + "\n", true},
		{`\q` + "\n", true},
		{`\dt`, false},
		{";", true},
		{"-- only a comment\n", false},
		{"/* ; */", false},
	}
	for _, tc := range cases {
		if got := InputComplete(tc.in); got != tc.want {
			t.Errorf("InputComplete(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRunTableModeBannerPromptsAndResults(t *testing.T) {
	db := newTestDB(t)
	var out bytes.Buffer
	// A multi-line statement exercises the continuation prompt; the backslash
	// commands exercise table metadata; \q ends the session.
	in := "SELECT\n1 AS n;\n\\dt\n\\di\n\\d users\n\\d missing\n\\?\n\\x\n\\q\n"
	if err := Run(context.Background(), db, strings.NewReader(in), &out, "table"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := out.String()

	for _, want := range []string{
		Banner,
		Prompt + " ",
		ContinuationPrompt + " ",
		"n\n---\n1\n(1 row)\n",
		"table(s); 0 rows total (guaranteed)",
		"index(es); each indexes 0 rows (height 0)",
		HelpText,
		`ERROR: relation "missing" does not exist`,
		`ERROR: invalid command \x`,
		`HINT: Try \? for help.`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("table-mode output missing %q:\n%s", want, got)
		}
	}
	// \d users on an empty catalog is an error, not a phantom description.
	if strings.Contains(got, `Table "users"`) {
		t.Fatalf("described a table that does not exist:\n%s", got)
	}
	// Output stops at \q: nothing after the quit command is consumed.
	if strings.Contains(got, "unexpected-after-quit") {
		t.Fatal("Run read past \\q")
	}
}

func TestRunTableModeMetaAfterDDLAndFormatSwitch(t *testing.T) {
	db := newTestDB(t)
	var out bytes.Buffer
	in := strings.Join([]string{
		"CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL UNIQUE, score numeric DEFAULT 0);",
		"CREATE INDEX idx_users_name ON users (name);",
		`\dt`,
		`\d public.users`,
		`\di`,
		`\d nope`,
		`\d other.users`,
		`\format`,
		`\format yaml`,
		`\format json`,
		`\format`,
		`SELECT 1 AS n;`,
		`\format table`,
		"SELECT 'after' AS back;",
		`\q`,
	}, "\n") + "\n"
	if err := Run(context.Background(), db, strings.NewReader(in), &out, "table"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"users",
		`Table "users" - 3 column(s), 0 rows (guaranteed by NullDB); primary key (id); unique (name)`,
		"idx_users_name",
		"output format: table",
		`unknown output format "yaml"`,
		`{"ok":true,"kind":"meta","command":"\\format","row_count":0,"columns":[],"rows":[],"message":"output format: json"}`,
		`{"ok":true,"kind":"select","command":"SELECT 1","row_count":1,"columns":[{"name":"n","type":{"name":"integer"}}],"rows":[[1]]}`,
		"back\n-------\nafter\n(1 row)\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `"message":"output format: table"`) {
		// The "output format: table" confirmation after switching back is
		// printed in table mode, not JSON mode.
		t.Fatalf("switching back to table unexpectedly emitted JSON:\n%s", got)
	}
}

func TestRunJSONModeSuppressesBannerPromptsAndEmitsOneObjectPerLine(t *testing.T) {
	db := newTestDB(t)
	var out bytes.Buffer
	// Every line is one complete statement or meta command. In JSON mode the
	// banner and prompts are suppressed, so the whole output parses line by
	// line without any filtering.
	in := strings.Join([]string{
		"SELECT 1 AS n;",
		"CREATE TABLE users (id integer PRIMARY KEY, name text);",
		"INSERT INTO users (id, name) VALUES (1, 'hidden');",
		"SELECT COUNT(*) AS c FROM users;",
		`\dt`,
		`\d users`,
		`\di`,
		`\format`,
		`\?`,
		`\q`,
	}, "\n") + "\n"
	if err := Run(context.Background(), db, strings.NewReader(in), &out, "json"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := out.String()
	for _, forbidden := range []string{Banner, Prompt, ContinuationPrompt, "Zero data", "Data detected.\nDETAIL"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("json-mode output contains human text %q:\n%s", forbidden, got)
		}
	}
	if strings.Contains(got, "hidden") {
		t.Fatalf("rejected row literal appeared in JSON output:\n%s", got)
	}

	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if len(lines) != 9 {
		t.Fatalf("json output has %d lines, want 9:\n%s", len(lines), got)
	}
	objs := make([]map[string]any, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &objs[i]); err != nil {
			t.Fatalf("line %d is not JSON: %v\n%s", i, err, line)
		}
		// Stable fields are present on every object, and columns/rows are
		// arrays even when there is nothing to report.
		for _, key := range []string{"ok", "kind", "command", "row_count", "columns", "rows"} {
			if _, ok := objs[i][key]; !ok {
				t.Fatalf("line %d missing stable field %q: %s", i, key, line)
			}
		}
		if _, ok := objs[i]["columns"].([]any); !ok {
			t.Fatalf("line %d columns is not an array: %s", i, line)
		}
		if _, ok := objs[i]["rows"].([]any); !ok {
			t.Fatalf("line %d rows is not an array: %s", i, line)
		}
	}

	// 0: SELECT 1 AS n
	if objs[0]["ok"] != true || objs[0]["command"] != "SELECT 1" || objs[0]["row_count"] != float64(1) {
		t.Fatalf("select object = %v", objs[0])
	}
	// JSON values are native JSON scalars: the single row holds the number 1.
	rows0 := objs[0]["rows"].([]any)
	if cell, ok := rows0[0].([]any)[0].(float64); !ok || cell != 1 {
		t.Fatalf("select cell = %#v, want native number 1", rows0[0].([]any)[0])
	}

	// 1: CREATE TABLE
	if objs[1]["ok"] != true || objs[1]["kind"] != "ddl" || objs[1]["command"] != "CREATE TABLE" {
		t.Fatalf("create object = %v", objs[1])
	}

	// 2: rejected INSERT: ok=false, kind=error, command empty, DATA_DETECTED.
	if objs[2]["ok"] != false || objs[2]["kind"] != "error" || objs[2]["command"] != "" || objs[2]["row_count"] != float64(0) {
		t.Fatalf("insert error object = %v", objs[2])
	}
	eobj := objs[2]["error"].(map[string]any)
	if eobj["code"] != errs.CodeDataDetected || eobj["sqlstate"] != "0N001" || eobj["message"] != "Data detected." ||
		eobj["detail"] != "Storing data would introduce the risk of data loss." || eobj["hint"] != "Consider not having data." {
		t.Fatalf("insert error detail = %v", eobj)
	}

	// 3: COUNT over the empty table is an honest zero.
	rows3 := objs[3]["rows"].([]any)
	if c := rows3[0].([]any)[0]; c != float64(0) {
		t.Fatalf("count cell = %#v, want 0", c)
	}

	// 4-8: metadata and format commands are meta results.
	for i := 4; i <= 8; i++ {
		if objs[i]["kind"] != "meta" || objs[i]["ok"] != true {
			t.Fatalf("meta object %d = %v", i, objs[i])
		}
	}
	// \dt has one transient metadata row for users; metadata rows are computed
	// on demand and never stored.
	dtRows := objs[4]["rows"].([]any)
	if len(dtRows) != 1 || objs[4]["row_count"] != float64(1) {
		t.Fatalf("\\dt rows = %v", dtRows)
	}
	if name := dtRows[0].([]any)[0]; name != "users" {
		t.Fatalf("\\dt first cell = %#v, want users", name)
	}
	// \d users has one row per column.
	if got := len(objs[5]["rows"].([]any)); got != 2 {
		t.Fatalf("\\d users has %d rows, want 2 columns", got)
	}
	// \di has no rows because no index was created.
	if got := len(objs[6]["rows"].([]any)); got != 0 || objs[6]["message"] != "0 index(es); each indexes 0 rows (height 0)" {
		t.Fatalf("\\di object = %v", objs[6])
	}
	if objs[7]["message"] != "output format: json" {
		t.Fatalf("\\format object = %v", objs[7])
	}
	if objs[8]["text"] != HelpText {
		t.Fatalf("\\? object text = %v", objs[8]["text"])
	}
}

func TestRunEOFExecutesPendingStatementAndErrorsDoNotStopSession(t *testing.T) {
	db := newTestDB(t)
	var out bytes.Buffer
	// The first statement errors (bad SELECT), the session keeps going, and
	// the final unterminated statement is executed at EOF.
	in := "SELECT * FROM missing;\nSELECT 'kept' AS v\n"
	if err := Run(context.Background(), db, strings.NewReader(in), &out, "table"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `ERROR: relation "missing" does not exist`) {
		t.Fatalf("missing-table error not printed:\n%s", got)
	}
	if !strings.Contains(got, "kept") {
		t.Fatalf("pending statement at EOF was not executed:\n%s", got)
	}
	// The error did not abort the REPL: both input lines were prompted, and
	// EOF was met while still collecting the second statement, so the final
	// prompt is the continuation prompt.
	if n, m := strings.Count(got, Prompt+" "), strings.Count(got, ContinuationPrompt+" "); n != 2 || m != 1 {
		t.Fatalf("prompt counts = %d/%d, want 2/1:\n%s", n, m, got)
	}
}

func TestRunEmptyInputAndQuit(t *testing.T) {
	db := newTestDB(t)
	var out bytes.Buffer
	if err := Run(context.Background(), db, strings.NewReader(""), &out, "json"); err != nil {
		t.Fatalf("Run empty json: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("json Run on empty input printed %q", out.String())
	}

	out.Reset()
	if err := Run(context.Background(), db, strings.NewReader("\\q\nSELECT 1;\n"), &out, "table"); err != nil {
		t.Fatalf("Run quit: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, Banner) {
		t.Fatal("table Run did not print the banner")
	}
	if strings.Contains(got, "SELECT") || strings.Contains(got, "(1 row)") {
		t.Fatalf("Run kept reading after \\q:\n%s", got)
	}
}

func TestNewOutputDefaultsUnknownFormatToTable(t *testing.T) {
	var b bytes.Buffer
	o := NewOutput(&b, "yaml")
	if o.Format != "table" {
		t.Fatalf("unknown format became %q, want table", o.Format)
	}
	o.PrintResult(engine.Result{Command: "X", Message: "hello"})
	if b.String() != "hello\n" {
		t.Fatalf("message result = %q", b.String())
	}
	b.Reset()
	o.PrintError(nil)
	if b.Len() != 0 {
		t.Fatalf("PrintError(nil) wrote %q", b.String())
	}
}
