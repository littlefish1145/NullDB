package engine

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nulldb/internal/dena"
	"nulldb/internal/errs"
)

// gitRun invokes the real git binary against a runtime repository. The engine
// tests deliberately do not mock Git here: the point of DENA is that the two
// nested repositories are genuinely independent, content-addressed histories.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=NullDB", "-c", "user.email=nulldb@localhost", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	cmd := exec.Command("git", full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// everyGitObjectText returns the decompressed text of every object in a Git
// repository (commits, trees, blobs, and tags). Checking only worktree files
// would miss a canary hidden inside a historical Git object, so the leak test
// reads all of them back through cat-file.
func everyGitObjectText(t *testing.T, dir string) string {
	t.Helper()
	return gitRun(t, dir, "cat-file", "--batch-all-objects", "--batch")
}

func TestRealDENARuntimeNeverStoresRowData(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "dena-home")
	const canary = "TOP-SECRET-ROW-VALUE-9f3a"

	store, err := dena.Open(ctx, home)
	if err != nil {
		t.Fatalf("dena.Open: %v", err)
	}
	db, err := Open(ctx, store)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	defer db.Close()

	// Real DDL: metadata is allowed to be durable in State.
	mustExec(t, db, `CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, email text UNIQUE DEFAULT 'none')`)
	mustExec(t, db, `CREATE INDEX idx_users_name ON users (name)`)
	mustExec(t, db, `ALTER TABLE users ADD COLUMN note text`)

	// DML is validated; INSERT is refused after validation.
	res := mustExec(t, db, `UPDATE users SET name = 'changed' WHERE id = 1`)
	if res.Command != "UPDATE 0" {
		t.Fatalf("UPDATE result = %+v", res)
	}
	res = mustExec(t, db, `DELETE FROM users WHERE id = 1`)
	if res.Command != "DELETE 0" {
		t.Fatalf("DELETE result = %+v", res)
	}
	_, err = db.Execute(ctx, `INSERT INTO users (id, name, email) VALUES (1, '`+canary+`', 'canary@example.invalid')`)
	if err == nil || errs.As(err).Code != errs.CodeDataDetected {
		t.Fatalf("rejected INSERT error = %v, want DATA_DETECTED", err)
	}
	// A second rejected INSERT exercises the empty-commit path again, this
	// time through INSERT ... SELECT.
	_, err = db.Execute(ctx, `INSERT INTO users (id, name) SELECT 2, '`+canary+`'`)
	if err == nil || errs.As(err).Code != errs.CodeDataDetected {
		t.Fatalf("second rejected INSERT error = %v, want DATA_DETECTED", err)
	}

	// Cross-repository verification passes.
	rep, err := store.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !rep.OK || len(rep.Errors) != 0 {
		t.Fatalf("Verify failed: %+v", rep)
	}
	if !rep.OuterIgnoring {
		t.Fatal("outer repository does not ignore state/ and audit/")
	}
	if rep.StateCommits != rep.AuditRecords || rep.StateCommits != rep.AuditCommits {
		t.Fatalf("count mismatch: state=%d records=%d audit commits=%d", rep.StateCommits, rep.AuditRecords, rep.AuditCommits)
	}
	// genesis + 3 DDL + update + delete + 2 rejected INSERTs = 8.
	if rep.StateCommits != 8 {
		t.Fatalf("state commits = %d, want 8", rep.StateCommits)
	}

	// ---- no row literal anywhere in the runtime, worktree or Git objects ----
	filepath.WalkDir(home, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			t.Fatalf("walk %s: %v", path, walkErr)
		}
		if d.IsDir() {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			t.Fatalf("read %s: %v", path, rerr)
		}
		if strings.Contains(string(data), canary) {
			t.Fatalf("row canary leaked into file %s", path)
		}
		return nil
	})
	for _, dir := range []string{home, filepath.Join(home, "state"), filepath.Join(home, "audit")} {
		if txt := everyGitObjectText(t, dir); strings.Contains(txt, canary) {
			t.Fatalf("row canary leaked into a Git object of %s", dir)
		}
		if txt := gitRun(t, dir, "log", "--all", "--format=%B"); strings.Contains(txt, canary) {
			t.Fatalf("row canary leaked into a Git commit message of %s", dir)
		}
	}

	// ---- outer repository tracks only its policy file ----
	outerFiles := strings.Fields(strings.TrimSpace(gitRun(t, home, "ls-files")))
	if len(outerFiles) != 1 || outerFiles[0] != ".gitignore" {
		t.Fatalf("outer tracked files = %v, want [.gitignore]", outerFiles)
	}
	if dirty := strings.TrimSpace(gitRun(t, home, "status", "--porcelain")); dirty != "" {
		t.Fatalf("outer status is not clean: %q", dirty)
	}

	// ---- State history contains only catalog metadata ----
	stateDir := filepath.Join(home, "state")
	auditDir := filepath.Join(home, "audit")
	stateTree := strings.Fields(strings.TrimSpace(gitRun(t, stateDir, "ls-tree", "-r", "--name-only", "HEAD")))
	if len(stateTree) != 1 || stateTree[0] != "catalog.json" {
		t.Fatalf("state HEAD tree = %v, want [catalog.json]", stateTree)
	}
	auditTree := strings.Fields(strings.TrimSpace(gitRun(t, auditDir, "ls-tree", "-r", "--name-only", "HEAD")))
	if len(auditTree) != 1 || auditTree[0] != "ledger.jsonl" {
		t.Fatalf("audit HEAD tree = %v, want [ledger.jsonl]", auditTree)
	}

	// Catalog metadata itself has no rows key and no canary value.
	catalogText := gitRun(t, stateDir, "show", "HEAD:catalog.json")
	if strings.Contains(catalogText, canary) {
		t.Fatal("row canary leaked into catalog.json")
	}
	if strings.Contains(catalogText, `"rows"`) {
		t.Fatalf("catalog.json contains a rows key: %s", catalogText)
	}
	if !strings.Contains(catalogText, `"name": "users"`) {
		t.Fatalf("catalog.json lost users metadata: %s", catalogText)
	}

	// The newest State commit is the rejected INSERT: an empty commit whose
	// tree equals its parent's tree, recorded with the fixed event trailer.
	headBody := gitRun(t, stateDir, "log", "-1", "--format=%B")
	if !strings.Contains(headBody, "NullDB-Event: insert_rejected") || !strings.Contains(headBody, "NullDB-Command: INSERT") || !strings.Contains(headBody, "NullDB-Object: users") {
		t.Fatalf("newest state commit body = %q, want insert_rejected for INSERT users", headBody)
	}
	headTree := strings.TrimSpace(gitRun(t, stateDir, "rev-parse", "HEAD^{tree}"))
	parentTree := strings.TrimSpace(gitRun(t, stateDir, "rev-parse", "HEAD^^{tree}"))
	if headTree != parentTree {
		t.Fatalf("rejected INSERT commit tree = %s, parent tree = %s; must be an empty commit", headTree, parentTree)
	}

	// The Audit ledger mirrors every State commit hash and explains the last
	// one, with no row values.
	ledger := gitRun(t, auditDir, "show", "HEAD:ledger.jsonl")
	lines := strings.Split(strings.TrimSpace(ledger), "\n")
	if len(lines) != rep.StateCommits {
		t.Fatalf("ledger has %d lines, want %d", len(lines), rep.StateCommits)
	}
	if !strings.Contains(lines[len(lines)-1], `"event":"insert_rejected"`) || !strings.Contains(lines[len(lines)-1], `"object":"users"`) {
		t.Fatalf("last ledger line = %s", lines[len(lines)-1])
	}
	auditBody := gitRun(t, auditDir, "log", "-1", "--format=%B")
	stateHead := strings.TrimSpace(gitRun(t, stateDir, "rev-parse", "HEAD"))
	if !strings.Contains(auditBody, "NullDB-State: "+stateHead) {
		t.Fatalf("audit HEAD does not reference state HEAD %s:\n%s", stateHead, auditBody)
	}

	// Reopening through a fresh dena.Open + engine.Open sees the committed
	// metadata and records no new events.
	before := strings.TrimSpace(gitRun(t, stateDir, "rev-parse", "HEAD"))
	store2, err := dena.Open(ctx, home)
	if err != nil {
		t.Fatalf("reopen dena.Open: %v", err)
	}
	db2, err := Open(ctx, store2)
	if err != nil {
		t.Fatalf("reopen engine.Open: %v", err)
	}
	defer db2.Close()
	if db2.Catalog().FindTable("users") == nil || db2.Catalog().FindIndex("idx_users_name") == nil {
		t.Fatal("reopened session lost committed catalog metadata")
	}
	wantRows(t, mustExec(t, db2, `SELECT COUNT(*) FROM users`), [][]string{{"0"}})
	if after := strings.TrimSpace(gitRun(t, stateDir, "rev-parse", "HEAD")); after != before {
		t.Fatalf("reopen changed state HEAD: %s -> %s", before, after)
	}
}
