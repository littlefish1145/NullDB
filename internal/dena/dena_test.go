package dena

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nulldb/internal/catalog"
	"nulldb/internal/types"
)

// helpers ------------------------------------------------------------------

func mustOpen(t *testing.T, home string) *Store {
	t.Helper()
	s, err := Open(context.Background(), home)
	if err != nil {
		t.Fatalf("Open(%s): %v", home, err)
	}
	return s
}

func mustVerify(t *testing.T, s *Store) VerifyReport {
	t.Helper()
	rep, err := s.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !rep.OK || len(rep.Errors) != 0 {
		t.Fatalf("Verify failed: %+v", rep)
	}
	return rep
}

func gitHeadOf(t *testing.T, dir string) string {
	t.Helper()
	h, err := gitHead(context.Background(), dir)
	if err != nil {
		t.Fatalf("gitHead(%s): %v", dir, err)
	}
	return h
}

func gitLogBodies(t *testing.T, dir string) string {
	t.Helper()
	out, err := git(context.Background(), dir, "log", "--format=%B%x1e")
	if err != nil {
		t.Fatalf("git log %s: %v", dir, err)
	}
	return out
}

func gitCommitCount(t *testing.T, dir string) int {
	t.Helper()
	out, err := git(context.Background(), dir, "rev-list", "--count", "HEAD")
	if err != nil {
		t.Fatalf("rev-list %s: %v", dir, err)
	}
	n := 0
	for _, c := range strings.TrimSpace(out) {
		if c < '0' || c > '9' {
			t.Fatalf("unexpected rev-list output %q", out)
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func sampleCatalog() *catalog.Catalog {
	cat := catalog.New()
	err := cat.CreateTable("widgets", []*catalog.Column{
		{Name: "id", Type: types.TypeInteger, NotNull: true, PrimaryKey: true},
		{Name: "label", Type: types.TypeText},
	}, []string{"id"}, nil)
	if err != nil {
		panic(err)
	}
	return cat
}

// ---------------------------------------------------------------------------
// Real two-repository DENA runtime
// ---------------------------------------------------------------------------

func TestOpenGenesisAndCrossRepoVerification(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)

	rep := mustVerify(t, s)
	if rep.StateCommits != 1 || rep.AuditRecords != 1 || rep.AuditCommits != 1 || rep.CheckedTrees != 1 {
		t.Fatalf("fresh report = %+v, want exactly one genesis commit/record", rep)
	}
	if !rep.OuterIgnoring {
		t.Fatal("fresh report says outer repository does not ignore nested repos")
	}

	// The outer repository records only policy.
	outerFiles, err := git(ctx, home, "ls-files")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(outerFiles); len(got) != 1 || got[0] != ".gitignore" {
		t.Fatalf("outer tracked files = %v, want [.gitignore]", got)
	}
	ignore, err := os.ReadFile(filepath.Join(home, ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !ignoreLine(string(ignore), "state/") || !ignoreLine(string(ignore), "audit/") {
		t.Fatalf("outer .gitignore = %q, want state/ and audit/", ignore)
	}

	// State's genesis commit has an empty catalog at version 0, and its tree
	// holds only catalog.json.
	if listing, err := git(ctx, s.stateDir, "ls-tree", "-r", "--name-only", "HEAD"); err != nil || strings.TrimSpace(listing) != "catalog.json" {
		t.Fatalf("state tree listing = %q err=%v", listing, err)
	}
	cat, err := s.LoadCatalog(ctx)
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	if cat.Version != 0 || len(cat.Tables) != 0 || len(cat.Indexes) != 0 {
		t.Fatalf("genesis catalog = %+v, want empty version 0", cat)
	}

	// The Audit repository has one commit whose message witnesses genesis and
	// whose tree holds only the ledger.
	if listing, err := git(ctx, s.auditDir, "ls-tree", "-r", "--name-only", "HEAD"); err != nil || strings.TrimSpace(listing) != "ledger.jsonl" {
		t.Fatalf("audit tree listing = %q err=%v", listing, err)
	}
	recs, err := s.readLedger()
	if err != nil {
		t.Fatalf("readLedger: %v", err)
	}
	if len(recs) != 1 || recs[0].Event != EventGenesis || recs[0].CatalogVersion != 0 || recs[0].StateCommit != rep.StateHead {
		t.Fatalf("ledger = %+v, want one genesis record for state HEAD %s", recs, rep.StateHead)
	}
	body := gitLogBodies(t, s.auditDir)
	if !strings.Contains(body, "NullDB-State: "+rep.StateHead) || !strings.Contains(body, "NullDB-State-Tree: "+rep.StateTree) {
		t.Fatalf("audit genesis commit does not witness state genesis:\n%s", body)
	}
	if strings.Contains(body, "rebuild ledger from state history") {
		t.Fatalf("fresh genesis was mislabelled as a crash recovery:\n%s", body)
	}

	// Reopening an already consistent home records nothing new: verification
	// is read-only and genesis is not repeated.
	stateHead := gitHeadOf(t, s.stateDir)
	auditHead := gitHeadOf(t, s.auditDir)
	s2 := mustOpen(t, home)
	rep2 := mustVerify(t, s2)
	if rep2.StateCommits != 1 || rep2.AuditRecords != 1 || rep2.AuditHead != auditHead || rep2.StateHead != stateHead {
		t.Fatalf("reopen changed accounting: %+v (want state=%s audit=%s)", rep2, stateHead, auditHead)
	}

	// Empty homes are not silently defaulted by the store layer.
	if _, err := Open(ctx, "   "); err == nil {
		t.Fatal("Open accepted a blank home")
	}
}

func TestRecordCommitRejectedInsertAndVacuum(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)
	genesisHead := gitHeadOf(t, s.stateDir)

	// A commit event carries catalog metadata and advances the catalog.
	cat := sampleCatalog()
	if cat.Version != 1 {
		t.Fatalf("sampleCatalog version = %d, want 1", cat.Version)
	}
	if err := s.Record(ctx, Event{Kind: EventCommit, Command: "CREATE TABLE", Object: "widgets", Catalog: cat}); err != nil {
		t.Fatalf("Record commit: %v", err)
	}
	commitHead := gitHeadOf(t, s.stateDir)
	if commitHead == genesisHead {
		t.Fatal("commit event did not create a new state commit")
	}
	if loaded, err := s.LoadCatalog(ctx); err != nil || loaded.Version != 1 || loaded.FindTable("widgets") == nil {
		t.Fatalf("LoadCatalog after commit = %+v err=%v", loaded, err)
	}

	// A rejected INSERT carries no catalog and must become an empty State
	// commit: same tree as its parent, new commit hash.
	if err := s.Record(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "widgets"}); err != nil {
		t.Fatalf("Record insert_rejected: %v", err)
	}
	rejectHead := gitHeadOf(t, s.stateDir)
	if rejectHead == commitHead {
		t.Fatal("insert_rejected did not create a state commit")
	}
	tree, _ := gitTree(ctx, s.stateDir, rejectHead)
	parentTree, _ := gitTree(ctx, s.stateDir, commitHead)
	if tree != parentTree {
		t.Fatalf("insert_rejected tree = %s, parent tree = %s; must be empty commit", tree, parentTree)
	}
	body, err := git(ctx, s.stateDir, "log", "-1", "--format=%B")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NullDB-Event: insert_rejected", "NullDB-Command: INSERT", "NullDB-Object: widgets", "NullDB-Catalog-Version: 1", "0 rows changed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("rejected insert message missing %q:\n%s", want, body)
		}
	}

	// Audit has one ledger record per State commit and each record mirrors its
	// State commit exactly.
	recs, err := s.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("ledger has %d records, want 3", len(recs))
	}
	if recs[0].Event != EventGenesis || recs[1].Event != EventCommit || recs[2].Event != EventInsertRejected {
		t.Fatalf("ledger events = %s, %s, %s", recs[0].Event, recs[1].Event, recs[2].Event)
	}
	if recs[2].ParentState != recs[1].StateCommit || recs[1].ParentState != recs[0].StateCommit || recs[2].CatalogVersion != 1 {
		t.Fatalf("ledger chain/version = %+v", recs)
	}
	if recs[2].StateCommit != rejectHead || recs[2].StateTree != tree {
		t.Fatalf("last ledger record does not mirror state HEAD: %+v", recs[2])
	}
	auditBody, err := git(ctx, s.auditDir, "log", "-1", "--format=%B")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(auditBody, "NullDB-State: "+rejectHead) || !strings.Contains(auditBody, "insert_rejected") {
		t.Fatalf("audit HEAD message = %q, want witness of %s", auditBody, rejectHead)
	}

	rep := mustVerify(t, s)
	if rep.StateCommits != 3 || rep.AuditRecords != 3 || rep.AuditCommits != 3 || rep.StateHead != rejectHead {
		t.Fatalf("report after events = %+v", rep)
	}

	// Vacuum succeeds, preserves both heads, and leaves verification passing.
	vrep, err := s.Vacuum(ctx)
	if err != nil {
		t.Fatalf("Vacuum: %v", err)
	}
	if vrep.StateHead != rejectHead || vrep.AuditHead != gitHeadOf(t, s.auditDir) || vrep.StateHead == "" || vrep.AuditHead == "" {
		t.Fatalf("Vacuum report = %+v", vrep)
	}
	if !strings.Contains(vrep.Message, "0 rows vacuumed") {
		t.Fatalf("Vacuum message = %q", vrep.Message)
	}
	mustVerify(t, s)
}

func TestCrashBetweenStateAndAuditAutoRecovers(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)

	// Simulate the exact crash window: State commit succeeds, process dies
	// before Audit records the new hash.
	parent := gitHeadOf(t, s.stateDir)
	info, err := s.commitState(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "widgets"}, parent)
	if err != nil {
		t.Fatalf("commitState: %v", err)
	}
	if info.Hash == parent {
		t.Fatal("commitState did not create a new commit")
	}

	// Verification notices the missing audit record and does not repair it.
	before, err := s.Verify(ctx)
	if err != nil {
		t.Fatalf("Verify after simulated crash: %v", err)
	}
	if before.OK {
		t.Fatal("Verify reported OK despite audit ledger lagging State history")
	}
	if len(before.Errors) == 0 || !strings.Contains(strings.Join(before.Errors, "; "), "ledger") {
		t.Fatalf("crash verification errors = %v, want ledger mismatch", before.Errors)
	}
	// Verify is read-only: Audit is still one commit behind.
	if got := gitCommitCount(t, s.auditDir); got != 1 {
		t.Fatalf("Verify mutated audit history: %d commits, want 1", got)
	}

	// Opening the same home repairs Audit from State history.
	recovered := mustOpen(t, home)
	rep := mustVerify(t, recovered)
	if rep.StateCommits != 2 || rep.AuditRecords != 2 || rep.AuditCommits != 2 || rep.StateHead != info.Hash {
		t.Fatalf("recovered report = %+v", rep)
	}
	recs, err := recovered.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[1].StateCommit != info.Hash || recs[1].Event != EventInsertRejected || recs[1].ParentState != parent {
		t.Fatalf("rebuilt ledger = %+v, want 2 records ending in %s", recs, info.Hash)
	}
	body := gitLogBodies(t, recovered.auditDir)
	if !strings.Contains(body, "rebuild ledger from state history (recovered 2 records)") {
		t.Fatalf("audit history was not labelled as recovery:\n%s", body)
	}
	if !strings.Contains(body, "NullDB-Recovered-Records: 2") || !strings.Contains(body, "NullDB-State: "+info.Hash) {
		t.Fatalf("recovery audit commit missing trailers:\n%s", body)
	}
	// State history was never rewritten by recovery.
	if gitHeadOf(t, recovered.stateDir) != info.Hash {
		t.Fatal("recovery changed State HEAD")
	}
}

func TestTornAuditLedgerRecoveredFromState(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)
	if err := s.Record(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "widgets"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	good, err := s.readLedger()
	if err != nil || len(good) != 2 {
		t.Fatalf("pre-crash ledger = %+v err=%v", good, err)
	}

	// A crash while rewriting ledger.jsonl leaves an uncommitted, torn file in
	// the Audit worktree. The committed ledger is still intact.
	ledgerPath := filepath.Join(s.auditDir, "ledger.jsonl")
	if err := os.WriteFile(ledgerPath, []byte("{\"seq\": 0, \"event\": \"gen"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("Verify accepted a torn working ledger")
	}
	joined := strings.Join(rep.Errors, "; ")
	if !strings.Contains(joined, "working ledger differs") && !strings.Contains(joined, "ledger") {
		t.Fatalf("torn ledger errors = %v", rep.Errors)
	}

	// Recover resets the Audit worktree to its committed ledger and re-derives
	// an authoritative copy from State history.
	rep, err = s.Recover(ctx)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if !rep.OK || rep.StateCommits != 2 || rep.AuditRecords != 2 {
		t.Fatalf("report after Recover = %+v", rep)
	}
	data, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := parseLedger(data)
	if err != nil {
		t.Fatalf("recovered ledger unparsable: %v\n%s", err, data)
	}
	if len(recs) != 2 {
		t.Fatalf("recovered ledger has %d records, want 2", len(recs))
	}
	body := gitLogBodies(t, s.auditDir)
	if !strings.Contains(body, "rebuild ledger from state history (recovered 2 records)") {
		t.Fatalf("recovery commit missing rebuild label:\n%s", body)
	}
	// Clean worktrees afterwards.
	if dirty, _ := gitStatusPorcelain(ctx, s.auditDir); dirty != "" {
		t.Fatalf("audit worktree dirty after recovery: %q", dirty)
	}
	if dirty, _ := gitStatusPorcelain(ctx, s.stateDir); dirty != "" {
		t.Fatalf("state worktree dirty after recovery: %q", dirty)
	}
}

func TestTamperedStateTreeIsNeverLaundered(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)
	origState := gitHeadOf(t, s.stateDir)
	origAudit := gitHeadOf(t, s.auditDir)

	// A commit with valid DENA trailers and catalog.json, but also an extra
	// file. Even a metadata-looking filename must be refused: the State tree
	// contract is exactly one regular file, catalog.json.
	stray := filepath.Join(s.stateDir, "definitely-not-rows.txt")
	if err := os.WriteFile(stray, []byte("nothing to see"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, s.stateDir, "add", "definitely-not-rows.txt"); err != nil {
		t.Fatal(err)
	}
	msg := stateMessage(Event{Kind: EventInsertRejected, Command: "INSERT", Object: "users"}, 0, "INSERT", "users")
	if err := gitCommit(ctx, s.stateDir, msg, true); err != nil {
		t.Fatalf("commit tampered tree: %v", err)
	}
	tamperedHead := gitHeadOf(t, s.stateDir)
	if tamperedHead == origState {
		t.Fatal("tampered commit was not created")
	}

	// Verify reports the tree violation.
	rep, err := s.Verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("Verify accepted a State tree containing an extra file")
	}
	joined := strings.Join(rep.Errors, "; ")
	if !strings.Contains(joined, "exactly one file") || !strings.Contains(joined, "definitely-not-rows.txt") {
		t.Fatalf("tamper errors = %v", rep.Errors)
	}

	// Open refuses and must not rewrite State or bless the tampered commit in
	// Audit. Recovery is forbidden because State history itself is inadmissible.
	if _, err := Open(ctx, home); err == nil {
		t.Fatal("Open recovered a tampered State tree")
	}
	if got := gitHeadOf(t, s.stateDir); got != tamperedHead {
		t.Fatalf("failed Open moved State HEAD: %s -> %s", tamperedHead, got)
	}
	if got := gitHeadOf(t, s.auditDir); got != origAudit {
		t.Fatalf("failed Open moved Audit HEAD: %s -> %s", origAudit, got)
	}
	if _, err := s.Recover(ctx); err == nil {
		t.Fatal("Recover ratified a tampered State tree")
	}
	if got := gitHeadOf(t, s.auditDir); got != origAudit {
		t.Fatalf("failed Recover moved Audit HEAD: %s -> %s", origAudit, got)
	}
	// A new event on the store is also refused instead of building on tamper.
	if err := s.Record(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "users"}); err == nil {
		t.Fatal("Record appended to a tampered State history")
	}
	if got := gitHeadOf(t, s.stateDir); got != tamperedHead {
		t.Fatalf("failed Record moved State HEAD: %s -> %s", tamperedHead, got)
	}
}

func TestCatalogWithRowsKeyIsRefused(t *testing.T) {
	ctx := context.Background()
	home := filepath.Join(t.TempDir(), "home")
	s := mustOpen(t, home)

	// Inject a "rows" key into catalog.json while keeping every trailer and
	// the tree shape valid. The codec, not convention, must reject it.
	catPath := filepath.Join(s.stateDir, "catalog.json")
	raw, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	obj["rows"] = []any{}
	bad, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, s.stateDir, "add", "catalog.json"); err != nil {
		t.Fatal(err)
	}
	msg := stateMessage(Event{Kind: EventInsertRejected, Command: "INSERT", Object: "users"}, 0, "INSERT", "users")
	if err := gitCommit(ctx, s.stateDir, msg, true); err != nil {
		t.Fatalf("commit catalog with rows: %v", err)
	}
	auditBefore := gitHeadOf(t, s.auditDir)

	rep, err := s.Verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("Verify accepted a catalog carrying a rows key")
	}
	if joined := strings.Join(rep.Errors, "; "); !strings.Contains(joined, "not admissible") || !strings.Contains(joined, "rows") {
		t.Fatalf("rows-key errors = %v", rep.Errors)
	}
	if _, err := Open(ctx, home); err == nil {
		t.Fatal("Open accepted a catalog carrying a rows key")
	}
	if _, err := s.Recover(ctx); err == nil {
		t.Fatal("Recover accepted a catalog carrying a rows key")
	}
	if got := gitHeadOf(t, s.auditDir); got != auditBefore {
		t.Fatalf("refused audit changed Audit HEAD: %s -> %s", auditBefore, got)
	}
}

func TestEventValidation(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		ev   Event
	}{
		{"unknown kind", Event{Kind: "store_rows", Command: "INSERT", Object: "users"}},
		{"empty kind", Event{Command: "INSERT"}},
		{"catalog on insert_rejected", Event{Kind: EventInsertRejected, Catalog: catalog.New()}},
		{"catalog on dml_noop", Event{Kind: EventDMLNoop, Catalog: catalog.New()}},
		{"catalog on rollback", Event{Kind: EventRollback, Catalog: catalog.New()}},
		{"invalid catalog on commit", Event{Kind: EventCommit, Catalog: &catalog.Catalog{Version: 1, Tables: []*catalog.Table{{Name: "t", Columns: []*catalog.Column{{Name: "x", Type: types.DataType{Name: "bogus"}}}}}}}},
	}
	for _, tc := range cases {
		if err := validateEvent(tc.ev); err == nil {
			t.Fatalf("%s: validateEvent accepted %+v", tc.name, tc.ev)
		}
	}
	// A valid commit event with a valid catalog passes validation.
	if err := validateEvent(Event{Kind: EventCommit, Command: "COMMIT", Catalog: sampleCatalog()}); err != nil {
		t.Fatalf("valid commit rejected: %v", err)
	}
	// MemoryStore enforces the same rules without Git.
	m := NewMemoryStore(nil)
	before := len(m.Records())
	if err := m.Record(ctx, Event{Kind: EventInsertRejected, Catalog: catalog.New()}); err == nil {
		t.Fatal("MemoryStore accepted catalog on insert_rejected")
	}
	if err := m.Record(ctx, Event{Kind: "bogus"}); err == nil {
		t.Fatal("MemoryStore accepted unknown event kind")
	}
	if len(m.Records()) != before {
		t.Fatal("rejected events entered the memory ledger")
	}
}

// ---------------------------------------------------------------------------
// In-memory DENA recorder
// ---------------------------------------------------------------------------

func TestMemoryStoreInvariants(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryStore(nil)

	recs := m.Records()
	if len(recs) != 1 || recs[0].Seq != 0 || recs[0].Event != EventGenesis || recs[0].ParentState != "" || recs[0].CatalogVersion != 0 {
		t.Fatalf("fresh memory records = %+v", recs)
	}
	if m.Catalog().Version != 0 || len(m.Catalog().Tables) != 0 {
		t.Fatalf("fresh memory catalog = %+v", m.Catalog())
	}
	rep, err := m.Verify(ctx)
	if err != nil || !rep.OK || rep.StateCommits != 1 || rep.AuditRecords != 1 || !rep.OuterIgnoring {
		t.Fatalf("fresh memory verify = %+v err=%v", rep, err)
	}

	// A commit must advance the catalog version; zero or backward is refused.
	zeroVersion := m.Catalog().Clone()
	if err := m.Record(ctx, Event{Kind: EventCommit, Command: "COMMIT", Catalog: zeroVersion}); err == nil {
		t.Fatal("MemoryStore accepted a commit that did not advance catalog version")
	}

	// A valid commit advances version and appends one linked record.
	cat := sampleCatalog()
	if err := m.Record(ctx, Event{Kind: EventCommit, Command: "CREATE TABLE", Object: "widgets", Catalog: cat}); err != nil {
		t.Fatalf("memory commit: %v", err)
	}
	recs = m.Records()
	if len(recs) != 2 || recs[1].Seq != 1 || recs[1].Event != EventCommit || recs[1].CatalogVersion != 1 || recs[1].ParentState != recs[0].StateCommit {
		t.Fatalf("memory records after commit = %+v", recs)
	}
	if m.Catalog().Version != 1 || m.Catalog().FindTable("widgets") == nil {
		t.Fatalf("memory catalog after commit = %+v", m.Catalog())
	}

	// A commit with an older version relative to the head is refused, and an
	// equal version is refused too.
	old := m.Catalog().Clone()
	old.Version = 0
	if err := m.Record(ctx, Event{Kind: EventCommit, Catalog: old}); err == nil {
		t.Fatal("MemoryStore accepted a backward catalog version")
	}
	beforeRaw, _ := m.Catalog().Marshal()
	if err := m.Record(ctx, Event{Kind: EventCommit, Catalog: m.Catalog()}); err == nil {
		t.Fatal("MemoryStore accepted a commit with an unchanged version")
	}
	afterRaw, _ := m.Catalog().Marshal()
	if string(beforeRaw) != string(afterRaw) {
		t.Fatal("failed commit mutated the memory catalog")
	}

	// Non-commit events without a catalog are accepted and leave the catalog
	// exactly as it was.
	if err := m.Record(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "widgets"}); err != nil {
		t.Fatalf("memory insert_rejected: %v", err)
	}
	recs = m.Records()
	if len(recs) != 3 || recs[2].Event != EventInsertRejected || recs[2].CatalogVersion != 1 || recs[2].ParentState != recs[1].StateCommit || recs[2].StateTree != recs[1].StateTree {
		t.Fatalf("memory record after rejected insert = %+v", recs)
	}
	gotRaw, _ := m.Catalog().Marshal()
	if string(gotRaw) != string(afterRaw) {
		t.Fatal("rejected INSERT changed memory catalog bytes")
	}

	// Genesis repeats and non-commit catalog changes are refused.
	if err := m.Record(ctx, Event{Kind: EventGenesis, Catalog: catalog.New()}); err == nil {
		t.Fatal("MemoryStore accepted a second genesis")
	}
	cat2 := m.Catalog().Clone()
	cat2.Version = 2
	if err := m.Record(ctx, Event{Kind: EventDMLNoop, Command: "UPDATE", Catalog: cat2}); err == nil {
		t.Fatal("MemoryStore accepted catalog metadata on dml_noop")
	}

	// Records and Catalog return defensive copies.
	recs[0].Event = "mutated"
	if m.Records()[0].Event != EventGenesis {
		t.Fatal("mutating Records() result changed the ledger")
	}
	c := m.Catalog()
	c.Version = 99
	c.Tables = nil
	if m.Catalog().Version != 1 || len(m.Catalog().Tables) != 1 {
		t.Fatal("mutating Catalog() result changed the store")
	}

	// Verify passes and Vacuum is a consistent no-op.
	rep, err = m.Verify(ctx)
	if err != nil || !rep.OK || rep.StateCommits != 3 || rep.AuditRecords != 3 || rep.StateHead != recs[len(recs)-1].StateCommit {
		t.Fatalf("memory verify = %+v err=%v", rep, err)
	}
	vr, err := m.Vacuum(ctx)
	if err != nil {
		t.Fatalf("memory vacuum: %v", err)
	}
	if vr.StateHead != recs[len(recs)-1].StateCommit || vr.AuditHead != vr.StateHead || vr.Message == "" {
		t.Fatalf("memory vacuum report = %+v", vr)
	}

	// Seeded store: genesis plus one seed commit, with the seed forced to at
	// least version 1 if the caller handed over an unversioned catalog.
	seed := catalog.New()
	seed.CreateTable("seeded", []*catalog.Column{{Name: "x", Type: types.TypeInteger}}, nil, nil)
	ms := NewMemoryStore(seed)
	srecs := ms.Records()
	if len(srecs) != 2 || srecs[0].Event != EventGenesis || srecs[1].Event != EventCommit || srecs[1].Command != "SEED" || srecs[1].CatalogVersion != 1 {
		t.Fatalf("seeded records = %+v", srecs)
	}
	if ms.Catalog().FindTable("seeded") == nil || ms.Catalog().Version != 1 {
		t.Fatalf("seeded catalog = %+v", ms.Catalog())
	}
	// The seed catalog was cloned, not adopted.
	seed.Version = 77
	if ms.Catalog().Version != 1 {
		t.Fatal("MemoryStore adopted the caller's catalog pointer")
	}
	if rep, err := ms.Verify(ctx); err != nil || !rep.OK || rep.StateCommits != 2 {
		t.Fatalf("seeded verify = %+v err=%v", rep, err)
	}

	// A zero-value store without genesis refuses any first event other than a
	// valid genesis.
	empty := &MemoryStore{}
	if err := empty.Record(ctx, Event{Kind: EventInsertRejected, Command: "INSERT", Object: "x"}); err == nil {
		t.Fatal("zero MemoryStore accepted a non-genesis first event")
	}
	if err := empty.Record(ctx, Event{Kind: EventCommit, Catalog: sampleCatalog()}); err == nil {
		t.Fatal("zero MemoryStore accepted a commit as its first event")
	}
	if err := empty.Record(ctx, Event{Kind: EventGenesis, Command: "INIT", Catalog: catalog.New()}); err != nil {
		t.Fatalf("zero MemoryStore rejected valid genesis: %v", err)
	}
	// A zero store carrying a versioned genesis catalog cannot sneak in data
	// or non-genesis metadata as the first event.
	badGenesis := &MemoryStore{}
	if err := badGenesis.Record(ctx, Event{Kind: EventGenesis, Catalog: sampleCatalog()}); err == nil {
		t.Fatal("MemoryStore accepted genesis with non-empty versioned catalog")
	}
}
