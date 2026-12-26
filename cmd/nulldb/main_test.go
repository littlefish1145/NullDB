package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nulldb/internal/repl"
)

func runCLI(t *testing.T, home string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	full := append([]string{"--home", home}, args...)
	var out, errb bytes.Buffer
	code = run(full, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersionHelpAndFlagErrors(t *testing.T) {
	home := t.TempDir()

	code, out, errOut := runCLI(t, home, "", "--version")
	if code != 0 || out != "nulldb 0.1.0\n" || errOut != "" {
		t.Fatalf("--version = code %d out %q err %q", code, out, errOut)
	}
	// --version must not create or open the DENA home.
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("--version touched the home directory: %v", entries)
	}

	code, out, _ = runCLI(t, home, "", "--help")
	if code != 0 || !strings.Contains(out, "Usage:") || !strings.Contains(out, "-c, --command SQL") || !strings.Contains(out, "--format FORMAT") {
		t.Fatalf("--help = code %d out %q", code, out)
	}
	// -h is the same help, on stdout.
	code, out2, _ := runCLI(t, home, "", "-h")
	if code != 0 || out2 != out {
		t.Fatalf("-h = code %d, output differs from --help", code)
	}

	bad := []struct {
		name string
		args []string
	}{
		{"invalid format", []string{"--format", "yaml", "-c", "SELECT 1"}},
		{"unexpected positional arg", []string{"-c", "SELECT 1", "extra"}},
		{"command and file combined", []string{"-c", "SELECT 1", "-f", "whatever.sql"}},
		{"unknown flag", []string{"--frobnicate"}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errOut := runCLI(t, home, "", tc.args...)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr: %s)", code, errOut)
			}
			if errOut == "" {
				t.Fatal("flag error produced no diagnostic on stderr")
			}
		})
	}
	// None of those should have created a DENA runtime.
	if _, err := os.Stat(filepath.Join(home, "state")); !os.IsNotExist(err) {
		t.Fatalf("flag-error runs created a DENA runtime: %v", err)
	}
}

func TestCommandModeTableAndJSON(t *testing.T) {
	home := t.TempDir()

	// Table mode with a single statement: no banner or prompt, just result.
	code, out, errOut := runCLI(t, home, "", "-c", "SELECT 1 AS n, 'x' AS s")
	if code != 0 || errOut != "" {
		t.Fatalf("table -c = code %d err %q out %q", code, errOut, out)
	}
	if strings.Contains(out, repl.Banner) || strings.Contains(out, repl.Prompt) {
		t.Fatalf("command mode printed the REPL banner/prompt:\n%s", out)
	}
	want := "n | s\n---+---\n1 | x\n(1 row)\n"
	if out != want {
		t.Fatalf("table -c output =\n%s\nwant\n%s", out, want)
	}

	// JSON mode with several statements: one parseable object per line, no
	// human text anywhere.
	code, out, errOut = runCLI(t, home, "", "--format", "json", "-c",
		"SELECT 1 AS n; CREATE TABLE t (id integer PRIMARY KEY, label text); SELECT COUNT(*) AS c FROM t;")
	if code != 0 || errOut != "" {
		t.Fatalf("json -c = code %d err %q out %q", code, errOut, out)
	}
	if strings.Contains(out, "NullDB") || strings.Contains(out, "null") || strings.Contains(out, repl.Prompt) {
		t.Fatalf("json output contains human text or null:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("json -c produced %d lines, want 3:\n%s", len(lines), out)
	}
	var objs []map[string]any
	for _, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line is not JSON: %v: %s", err, line)
		}
		objs = append(objs, obj)
		for _, key := range []string{"ok", "kind", "command", "row_count", "columns", "rows"} {
			if _, ok := obj[key]; !ok {
				t.Fatalf("object missing %q: %s", key, line)
			}
		}
	}
	if objs[0]["command"] != "SELECT 1" || objs[1]["command"] != "CREATE TABLE" || objs[1]["kind"] != "ddl" {
		t.Fatalf("json commands = %v", objs)
	}
	rows := objs[2]["rows"].([]any)
	if rows[0].([]any)[0] != float64(0) {
		t.Fatalf("COUNT over empty table = %v, want 0", rows)
	}

	// The metadata committed by the previous invocation is visible to a new
	// process using the same home.
	code, out, errOut = runCLI(t, home, "", "--format", "json", "-c", "SELECT * FROM t")
	if code != 0 || errOut != "" {
		t.Fatalf("reopen -c = code %d err %q out %q", code, errOut, out)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
		t.Fatalf("reopen json: %v: %s", err, out)
	}
	if obj["ok"] != true || obj["row_count"] != float64(0) {
		t.Fatalf("reopen SELECT * = %v, want ok with 0 rows", obj)
	}
	cols := obj["columns"].([]any)
	if len(cols) != 2 || cols[0].(map[string]any)["name"] != "id" {
		t.Fatalf("reopen columns = %v, want id and label", cols)
	}
}

func TestSQLErrorsExitOneInBothFormats(t *testing.T) {
	home := t.TempDir()

	// Table mode: PostgreSQL-shaped error, exit 1.
	code, out, errOut := runCLI(t, home, "", "-c", "SELECT * FROM missing")
	if code != 1 || errOut != "" {
		t.Fatalf("missing table = code %d err %q", code, errOut)
	}
	if !strings.Contains(out, `ERROR: relation "missing" does not exist`) {
		t.Fatalf("missing-table output = %q", out)
	}

	// JSON mode: one error object per line, exit 1.
	code, out, _ = runCLI(t, home, "", "--format", "json", "-c", "SELECT * FROM missing")
	if code != 1 {
		t.Fatalf("missing table json exit = %d, want 1", code)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("error json lines = %d: %s", len(lines), out)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &obj); err != nil {
		t.Fatalf("error line not JSON: %v: %s", err, lines[0])
	}
	e := obj["error"].(map[string]any)
	if obj["ok"] != false || obj["kind"] != "error" || e["code"] != "UNDEFINED_TABLE" || e["sqlstate"] != "42P01" {
		t.Fatalf("error object = %v", obj)
	}

	// Rejected INSERT: Data detected, exit 1, and earlier statements in the
	// same script still printed their results.
	code, out, _ = runCLI(t, home, "", "--format", "json", "-c",
		"CREATE TABLE users (id integer PRIMARY KEY, name text); INSERT INTO users (id, name) VALUES (1, 'do-not-store-me'); SELECT 42 AS after;")
	if code != 1 {
		t.Fatalf("rejected INSERT exit = %d, want 1", code)
	}
	if strings.Contains(out, "do-not-store-me") {
		t.Fatalf("row literal leaked to CLI output:\n%s", out)
	}
	lines = strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("rejected-INSERT script lines = %d, want 2 (CREATE and error; SELECT after must not run):\n%s", len(lines), out)
	}
	var errObj map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &errObj); err != nil {
		t.Fatalf("second line not JSON: %v: %s", err, lines[1])
	}
	if errObj["ok"] != false || errObj["kind"] != "error" {
		t.Fatalf("rejected insert object = %v", errObj)
	}
	ed := errObj["error"].(map[string]any)
	if ed["code"] != "DATA_DETECTED" || ed["sqlstate"] != "0N001" ||
		ed["message"] != "Data detected." ||
		ed["detail"] != "Storing data would introduce the risk of data loss." ||
		ed["hint"] != "Consider not having data." {
		t.Fatalf("rejected insert detail = %v", ed)
	}
	if strings.Contains(out, `"after"`) {
		t.Fatalf("statement after rejection was executed:\n%s", out)
	}

	// Parse errors are reported before any statement runs, with exit 1.
	code, out, _ = runCLI(t, home, "", "-c", "SELECT 1; SELECT * FROM ; SELECT 2")
	if code != 1 || strings.Contains(out, "(1 row)") || !strings.Contains(out, "ERROR: syntax error") || strings.Contains(out, "SELECT 2") {
		t.Fatalf("parse-error run = code %d out %q", code, out)
	}
}

func TestFileMode(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	good := filepath.Join(dir, "good.sql")
	script := "-- a tiny script\nCREATE TABLE IF NOT EXISTS notes (id integer PRIMARY KEY, body text);\nSELECT COUNT(*) AS n FROM notes;\n"
	if err := os.WriteFile(good, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, home, "", "-f", good)
	if code != 0 || errOut != "" {
		t.Fatalf("-f good = code %d err %q out %q", code, errOut, out)
	}
	for _, want := range []string{"CREATE TABLE:", "n\n---\n0\n(1 row)\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("-f good output missing %q:\n%s", want, out)
		}
	}

	// JSON from file.
	code, out, _ = runCLI(t, home, "", "--format", "json", "-f", good)
	if code != 0 {
		t.Fatalf("-f good json exit = %d", code)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("-f good json lines = %d: %s", len(lines), out)
	}
	for _, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("file json line invalid: %v: %s", err, line)
		}
	}

	// A script that fails partway exits 1 and prints results up to the error.
	bad := filepath.Join(dir, "bad.sql")
	if err := os.WriteFile(bad, []byte("VACUUM NOTHING;\nSELECT * FROM nowhere;\nSELECT 99;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runCLI(t, home, "", "-f", bad)
	if code != 1 {
		t.Fatalf("-f bad exit = %d, want 1", code)
	}
	if !strings.Contains(out, `relation "nowhere" does not exist`) {
		t.Fatalf("-f bad output = %q", out)
	}
	if strings.Contains(out, "99") {
		t.Fatalf("statement after error ran:\n%s", out)
	}

	// Missing file: exit 1 and a readable error.
	code, out, _ = runCLI(t, home, "", "-f", filepath.Join(dir, "absent.sql"))
	if code != 1 || !strings.Contains(out, "ERROR:") || !strings.Contains(out, "absent.sql") {
		t.Fatalf("-f missing = code %d out %q", code, out)
	}
}

func TestPipedREPL(t *testing.T) {
	home := t.TempDir()

	// Table format piped input still shows the banner and prompts.
	stdin := "CREATE TABLE gadgets (id integer PRIMARY KEY);\n\\dt\nSELECT COUNT(*) AS n FROM gadgets;\n-- a comment across\nSELECT 'two' AS word;\n\\q\n"
	code, out, errOut := runCLI(t, home, stdin)
	if code != 0 || errOut != "" {
		t.Fatalf("piped table REPL = code %d err %q", code, errOut)
	}
	for _, want := range []string{
		repl.Banner,
		"nulldb> ",
		"nulldb-> ",
		"gadgets",
		"n\n---\n0\n(1 row)\n",
		"word\n------\ntwo\n(1 row)\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("piped table output missing %q:\n%s", want, out)
		}
	}

	// JSON format piped input: no banner, no prompts, one JSON object per
	// line, ready for `nulldb --format json | jq`.
	stdin = "\\dt\nSELECT 7 AS lucky;\nINSERT INTO gadgets (id) VALUES (1);\nSELECT 'never' AS skipped;\n\\q\n"
	code, out, errOut = runCLI(t, home, stdin, "--format", "json")
	if code != 0 || errOut != "" {
		t.Fatalf("piped json REPL = code %d err %q out %q", code, errOut, out)
	}
	if strings.Contains(out, repl.Banner) || strings.Contains(out, "nulldb>") || strings.Contains(out, "nulldb->") {
		t.Fatalf("piped json output contains banner/prompt:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("piped json lines = %d, want 4:\n%s", len(lines), out)
	}
	var meta, sel, ins, skipped map[string]any
	for i, dst := range []*map[string]any{&meta, &sel, &ins, &skipped} {
		if err := json.Unmarshal([]byte(lines[i]), dst); err != nil {
			t.Fatalf("piped json line %d invalid: %v: %s", i, err, lines[i])
		}
	}
	if meta["kind"] != "meta" || meta["row_count"] != float64(1) {
		t.Fatalf("piped json \\dt = %v", meta)
	}
	if sel["rows"].([]any)[0].([]any)[0] != float64(7) {
		t.Fatalf("piped json SELECT = %v", sel)
	}
	if ins["ok"] != false || ins["error"].(map[string]any)["code"] != "DATA_DETECTED" {
		t.Fatalf("piped json INSERT = %v", ins)
	}
	if skipped["ok"] != true {
		t.Fatalf("piped REPL did not continue after a statement error: %v", skipped)
	}
	if got := skipped["rows"].([]any)[0].([]any)[0]; got != "never" {
		t.Fatalf("piped REPL post-error row = %v, want never", got)
	}

	// An empty piped session just prints the banner in table format and
	// nothing in JSON format.
	code, out, _ = runCLI(t, home, "")
	if code != 0 || !strings.Contains(out, repl.Banner) {
		t.Fatalf("empty piped table = code %d out %q", code, out)
	}
	code, out, _ = runCLI(t, home, "", "--format", "json")
	if code != 0 || out != "" {
		t.Fatalf("empty piped json = code %d out %q, want empty", code, out)
	}
}

func TestExpandHome(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil || userHome == "" {
		t.Skip("no user home directory")
	}
	if got := expandHome("~"); got != userHome {
		t.Fatalf("expandHome(~) = %q, want %q", got, userHome)
	}
	if got, want := expandHome("~/x/y"), filepath.Join(userHome, "x", "y"); got != want {
		t.Fatalf("expandHome(~/x/y) = %q, want %q", got, want)
	}
	// Backslash form is accepted for Windows users.
	if got, want := expandHome(`~\x\y`), filepath.Join(userHome, "x", "y"); got != want && filepath.Separator == '\\' {
		t.Fatalf("expandHome(~\\x\\y) = %q, want %q", got, want)
	}
	if got := expandHome("/absolute/path"); got != "/absolute/path" {
		t.Fatalf("expandHome(absolute) = %q", got)
	}
	if got := expandHome("relative/path"); got != "relative/path" {
		t.Fatalf("expandHome(relative) = %q", got)
	}
}
