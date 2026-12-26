package dena

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"nulldb/internal/catalog"
)

// This file contains the audit department. It reads Git history the way an
// auditor reads a receipt: suspiciously, line by line, assuming nothing.
//
// Two questions are answered here:
//
//	Verify  - does every committed object, every ledger line, and every
//	          cross-repository trailer agree that nothing was ever stored?
//	Recover - if a crash interrupted the two-repository dance, can we rebuild
//	          the audit ledger from State history without ever laundering a
//	          row into legitimacy?
//
// The second question is only ever answered after the first finds a problem,
// and it refuses to answer at all if State history itself contains anything
// beyond catalog metadata.

// splitRecords splits git log output produced with a %x1e record separator.
// Git appends a newline after each formatted commit, which is trimmed here.
func splitRecords(out string) []string {
	var res []string
	for _, chunk := range strings.Split(out, "\x1e") {
		chunk = strings.Trim(chunk, "\r\n")
		if chunk == "" {
			continue
		}
		res = append(res, chunk)
	}
	return res
}

func nonEmptyLines(out string) []string {
	var res []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) != "" {
			res = append(res, line)
		}
	}
	return res
}

// checkCatalogOnlyTree enforces the structural half of "no row data": a State
// commit's tree must contain exactly one regular file, catalog.json. A stray
// rows.csv, a data.dump, or a cleverly named "definitely-not-data.bin" is a
// hard verification failure. The catalog codec's DisallowUnknownFields check
// enforces the other half: even inside catalog.json, a "rows" key cannot hide.
func checkCatalogOnlyTree(listing, hash string) error {
	entries := nonEmptyLines(listing)
	if len(entries) != 1 {
		return fmt.Errorf("state commit %s tree must contain exactly one file %q and nothing else; found %d entries: %s",
			hash, catalogFile, len(entries), strings.Join(entries, "; "))
	}
	meta, path, ok := strings.Cut(entries[0], "\t")
	if !ok || path != catalogFile {
		return fmt.Errorf("state commit %s tree contains %q, expected only %q", hash, path, catalogFile)
	}
	fields := strings.Fields(meta)
	if len(fields) != 3 || fields[0] != "100644" || fields[1] != "blob" {
		return fmt.Errorf("state commit %s entry %q has unexpected mode/type (%s); expected a regular blob", hash, path, meta)
	}
	return nil
}

// parseStateHistory walks every State commit from genesis to HEAD and returns
// the decoded commit metadata alongside the validated catalog at each commit.
//
// Invariants enforced, in order of increasing pedantry:
//
//  1. History is linear and begins with a parentless genesis commit at
//     catalog version 0 with an empty catalog.
//  2. Every commit's tree contains only catalog.json, and that file decodes
//     under DisallowUnknownFields into a valid catalog (no rows representable).
//  3. The catalog version in catalog.json equals the NullDB-Catalog-Version
//     trailer.
//  4. Every event is from the fixed vocabulary; only a "commit" event may
//     advance the catalog version or change catalog metadata. Rejected
//     INSERTs, DML no-ops, and rollbacks are therefore provably empty State
//     commits (`git commit --allow-empty`).
func parseStateHistory(ctx context.Context, dir string) ([]*stateCommitInfo, []*catalog.Catalog, error) {
	if !isGitRepo(dir) {
		return nil, nil, fmt.Errorf("state directory is not a git repository")
	}
	if !gitOK(ctx, dir, "rev-parse", "--verify", "HEAD") {
		return nil, nil, fmt.Errorf("state repository has no commits (genesis is missing)")
	}
	out, err := git(ctx, dir, "log", "--reverse", "--format=%H%x1f%T%x1f%P%x1f%B%x1e")
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read state history: %w", err)
	}
	chunks := splitRecords(out)
	if len(chunks) == 0 {
		return nil, nil, fmt.Errorf("state history is empty")
	}

	var infos []*stateCommitInfo
	var cats []*catalog.Catalog
	var prev *stateCommitInfo
	var prevRaw []byte

	for i, chunk := range chunks {
		parts := strings.SplitN(chunk, "\x1f", 4)
		if len(parts) != 4 {
			return nil, nil, fmt.Errorf("state history record %d is malformed", i)
		}
		hash, tree, parents, body := parts[0], parts[1], parts[2], parts[3]
		info, err := parseStateBody(hash, tree, parents, body)
		if err != nil {
			return nil, nil, err
		}
		switch info.Event {
		case EventGenesis, EventCommit, EventInsertRejected, EventDMLNoop, EventRollback:
		default:
			return nil, nil, fmt.Errorf("state commit %s has unknown event %q", hash, info.Event)
		}

		listing, err := git(ctx, dir, "ls-tree", "-r", "--full-tree", hash)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot list tree of state commit %s: %w", hash, err)
		}
		if err := checkCatalogOnlyTree(listing, hash); err != nil {
			return nil, nil, err
		}

		raw, err := git(ctx, dir, "show", hash+":"+catalogFile)
		if err != nil {
			return nil, nil, fmt.Errorf("state commit %s has no readable %s: %w", hash, catalogFile, err)
		}
		cat, err := catalog.DecodeValidated([]byte(raw))
		if err != nil {
			return nil, nil, fmt.Errorf("state commit %s catalog is not admissible DENA metadata: %w", hash, err)
		}
		curRaw := []byte(raw)
		if cat.Version != info.CatalogVersion {
			return nil, nil, fmt.Errorf("state commit %s trailer says catalog version %d but catalog.json says %d", hash, info.CatalogVersion, cat.Version)
		}

		if i == 0 {
			if info.Parent != "" {
				return nil, nil, fmt.Errorf("genesis commit %s must not have a parent", hash)
			}
			if info.Event != EventGenesis {
				return nil, nil, fmt.Errorf("first state commit %s must be genesis, found event %q", hash, info.Event)
			}
			if cat.Version != 0 || len(cat.Tables) != 0 || len(cat.Indexes) != 0 {
				return nil, nil, fmt.Errorf("genesis commit %s must carry an empty catalog at version 0", hash)
			}
		} else {
			if info.Parent != prev.Hash {
				return nil, nil, fmt.Errorf("state commit %s does not continue linear history (parent %q, expected %q)", hash, info.Parent, prev.Hash)
			}
			if info.Event == EventGenesis {
				return nil, nil, fmt.Errorf("state commit %s repeats genesis inside state history", hash)
			}
			if info.Event == EventCommit {
				if cat.Version <= prev.CatalogVersion {
					return nil, nil, fmt.Errorf("state commit %s (commit) must advance the catalog version past %d, found %d", hash, prev.CatalogVersion, cat.Version)
				}
			} else if cat.Version != prev.CatalogVersion || string(curRaw) != string(prevRaw) {
				return nil, nil, fmt.Errorf("state commit %s (%s) changed catalog metadata; only a commit event may do that", hash, info.Event)
			}
		}

		infos = append(infos, info)
		cats = append(cats, cat)
		prev, prevRaw = info, curRaw
	}
	return infos, cats, nil
}

// gitStatusPorcelain returns uncommitted/untracked worktree state. An empty
// string means the worktree is exactly what was committed.
func gitStatusPorcelain(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func ignoreLine(content, want string) bool {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == want {
			return true
		}
	}
	return false
}

func recordsEqual(a, b Record) bool { return a == b }

// finish computes OK and a human summary. The summary is written by a human,
// about a database with none inside it.
func (r *VerifyReport) finish() VerifyReport {
	r.OK = len(r.Errors) == 0
	if r.OK {
		r.Summary = fmt.Sprintf("verified %d state commits and %d audit records; 0 rows found (as guaranteed)", r.StateCommits, r.AuditRecords)
	} else {
		r.Summary = fmt.Sprintf("verification failed with %d error(s); absence is not proven", len(r.Errors))
	}
	return *r
}

// verifyLocked checks outer, State, and Audit repositories against each other.
// The caller must hold s.mu. It returns a report rather than an error for
// audit findings, so VERIFY ABSENCE can display every discrepancy at once
// instead of making the operator rerun it once per problem.
func (s *Store) verifyLocked(ctx context.Context) (VerifyReport, error) {
	rep := VerifyReport{}
	fail := func(format string, args ...any) {
		rep.Errors = append(rep.Errors, fmt.Sprintf(format, args...))
	}

	// ---- Outer repository: policy ----
	if !isGitRepo(s.home) {
		fail("outer DENA home is not a git repository")
	} else {
		if data, err := os.ReadFile(filepath.Join(s.home, ".gitignore")); err != nil {
			fail("outer .gitignore is unreadable: %v", err)
		} else if ignoreLine(string(data), "state/") && ignoreLine(string(data), "audit/") {
			rep.OuterIgnoring = true
		} else {
			fail("outer .gitignore must ignore both state/ and audit/")
		}
		if out, err := git(ctx, s.home, "ls-files", "-z"); err != nil {
			fail("cannot list outer repository files: %v", err)
		} else {
			for _, p := range strings.Split(out, "\x00") {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				if p == "state" || strings.HasPrefix(p, "state/") || p == "audit" || strings.HasPrefix(p, "audit/") {
					fail("outer repository tracks nested runtime path %q", p)
				}
			}
		}
	}

	// ---- State repository: metadata history ----
	infos, _, herr := parseStateHistory(ctx, s.stateDir)
	if herr != nil {
		fail("state history: %v", herr)
	} else {
		rep.StateCommits = len(infos)
		rep.CheckedTrees = len(infos)
		last := infos[len(infos)-1]
		rep.StateHead = last.Hash
		rep.StateTree = last.Tree
		if dirty, err := gitStatusPorcelain(ctx, s.stateDir); err != nil {
			fail("cannot inspect state worktree: %v", err)
		} else if dirty != "" {
			fail("state worktree has uncommitted or untracked changes")
		}
	}

	// ---- Audit repository: the bookkeeping about the bookkeeping ----
	if !isGitRepo(s.auditDir) {
		fail("audit directory is not a git repository")
		return rep.finish(), nil
	}
	if !gitOK(ctx, s.auditDir, "rev-parse", "--verify", "HEAD") {
		fail("audit repository has no commits")
		return rep.finish(), nil
	}
	if head, err := gitHead(ctx, s.auditDir); err != nil {
		fail("cannot resolve audit HEAD: %v", err)
	} else {
		rep.AuditHead = head
	}
	if dirty, err := gitStatusPorcelain(ctx, s.auditDir); err != nil {
		fail("cannot inspect audit worktree: %v", err)
	} else if dirty != "" {
		fail("audit worktree has uncommitted or untracked changes")
	}

	working, werr := os.ReadFile(s.ledgerPath())
	if werr != nil {
		fail("audit ledger %s is unreadable: %v", ledgerFile, werr)
	} else {
		blob, gerr := git(ctx, s.auditDir, "show", "HEAD:"+ledgerFile)
		if gerr != nil {
			fail("audit HEAD has no committed %s: %v", ledgerFile, gerr)
		} else if blob != string(working) {
			fail("audit working ledger differs from the ledger committed at audit HEAD")
		}
		recs, perr := parseLedger(working)
		if perr != nil {
			fail("audit ledger: %v", perr)
		} else {
			rep.AuditRecords = len(recs)
			if herr == nil {
				if len(recs) != len(infos) {
					fail("audit ledger has %d records but state history has %d commits", len(recs), len(infos))
				}
				n := len(recs)
				if len(infos) < n {
					n = len(infos)
				}
				for i := 0; i < n; i++ {
					want := recordFromInfo(infos[i], i)
					if !recordsEqual(recs[i], want) {
						fail("audit ledger record %d does not match state commit %s", i, infos[i].Hash)
					}
				}
			}
		}
	}

	// Audit commit messages are independent witnesses. Each must name a real
	// State commit and the correct State tree, and the newest Audit commit
	// must name the current State HEAD.
	treeByState := map[string]string{}
	if herr == nil {
		for _, info := range infos {
			treeByState[info.Hash] = info.Tree
		}
	}
	alog, aerr := git(ctx, s.auditDir, "log", "--format=%H%x1f%P%x1f%B%x1e")
	if aerr != nil {
		fail("cannot read audit history: %v", aerr)
	} else {
		chunks := splitRecords(alog)
		rep.AuditCommits = len(chunks)
		if len(chunks) == 0 {
			fail("audit history is empty")
		}
		for i, chunk := range chunks {
			parts := strings.SplitN(chunk, "\x1f", 3)
			if len(parts) != 3 {
				fail("audit history record %d is malformed", i)
				continue
			}
			ahash, aparents, abody := parts[0], parts[1], parts[2]
			if len(strings.Fields(aparents)) > 1 {
				fail("audit commit %s has multiple parents; audit history must be linear", ahash)
			}
			st, ok := trailerValue(abody, "NullDB-State")
			if !ok || st == "" {
				fail("audit commit %s has no NullDB-State trailer", ahash)
				continue
			}
			atree, hasTree := trailerValue(abody, "NullDB-State-Tree")
			knownTree, known := treeByState[st]
			if !known {
				fail("audit commit %s references state commit %s, which is not in the verified state history", ahash, st)
				continue
			}
			if hasTree && atree != "" && atree != knownTree {
				fail("audit commit %s records state tree %s but state commit %s has tree %s", ahash, atree, st, knownTree)
			}
			if i == 0 && herr == nil && st != rep.StateHead {
				fail("audit HEAD references state commit %s but State HEAD is %s", st, rep.StateHead)
			}
		}
	}

	return rep.finish(), nil
}

// recoverLocked rebuilds the Audit ledger from validated State history. It is
// the only recovery procedure NullDB has, and it is deliberately paranoid:
//
//   - State history is parsed and validated first. If any commit's tree holds
//     anything but catalog.json, or the catalog codec sees an unexpected key,
//     recovery refuses. Row data cannot be "recovered" into respectability.
//   - State's worktree is hard-reset to HEAD and cleaned of untracked files,
//     so an interrupted write or an uncommitted stray file is discarded, not
//     committed by accident.
//   - Audit's worktree is treated the same way (its commits are disposable
//     bookkeeping; the ledger is derived, not authoritative).
//   - A fresh ledger is derived from State history alone and committed with a
//     recovery message pointing at the State HEAD it accounts for.
//
// The caller must hold s.mu.
func (s *Store) recoverLocked(ctx context.Context) error {
	infos, _, err := parseStateHistory(ctx, s.stateDir)
	if err != nil {
		return fmt.Errorf("state history cannot be ratified; recovery refused: %w", err)
	}
	if len(infos) == 0 {
		return fmt.Errorf("state history is empty; nothing to ratify")
	}

	if _, err := git(ctx, s.stateDir, "reset", "--hard", "--quiet", "HEAD"); err != nil {
		return fmt.Errorf("cannot reset state worktree to HEAD: %w", err)
	}
	if _, err := git(ctx, s.stateDir, "clean", "-fdxq"); err != nil {
		return fmt.Errorf("cannot clean state worktree: %w", err)
	}

	if !isGitRepo(s.auditDir) {
		if err := s.ensureAudit(ctx); err != nil {
			return fmt.Errorf("cannot initialize audit repository for recovery: %w", err)
		}
	}
	if gitOK(ctx, s.auditDir, "rev-parse", "--verify", "HEAD") {
		if _, err := git(ctx, s.auditDir, "reset", "--hard", "--quiet", "HEAD"); err != nil {
			return fmt.Errorf("cannot reset audit worktree to HEAD: %w", err)
		}
	}
	if _, err := git(ctx, s.auditDir, "clean", "-fdxq"); err != nil {
		return fmt.Errorf("cannot clean audit worktree: %w", err)
	}

	recs := make([]Record, len(infos))
	for i, info := range infos {
		recs[i] = recordFromInfo(info, i)
	}
	msg := auditMessage(recs[len(recs)-1])
	if len(recs) != 1 || recs[0].Event != EventGenesis {
		// A genuine rebuild after a crash or unreadable ledger is labelled as
		// such. A fresh runtime whose only State commit is genesis is simply
		// witnessing that genesis for the first time, not recovering a crash.
		msg = recoveryMessage(recs)
	}
	if err := s.writeLedgerAndCommit(ctx, recs, msg); err != nil {
		return fmt.Errorf("cannot commit rebuilt audit ledger: %w", err)
	}
	return nil
}

// Verify audits the outer, State, and Audit repositories without changing
// anything. An empty Errors slice and OK=true mean every commit, tree, ledger
// line, and cross-repository trailer agrees that no row was ever stored.
func (s *Store) Verify(ctx context.Context) (VerifyReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.verifyLocked(ctx)
}

// Recover rebuilds the Audit ledger from State history if needed, then returns
// a fresh verification report. It refuses outright if State history is not a
// clean DENA catalog history. Recovery is never automatic inside Verify; it is
// automatic on Open and before Record so that a crash between the State commit
// and the Audit commit cannot wedge the database.
func (s *Store) Recover(ctx context.Context) (VerifyReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.recoverLocked(ctx); err != nil {
		return VerifyReport{OK: false, Errors: []string{err.Error()}, Summary: "recovery refused"}, err
	}
	rep, err := s.verifyLocked(ctx)
	if err != nil {
		return rep, err
	}
	if !rep.OK {
		return rep, fmt.Errorf("recovery completed but verification still reports: %s", strings.Join(rep.Errors, "; "))
	}
	return rep, nil
}
