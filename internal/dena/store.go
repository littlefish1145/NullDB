package dena

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"nulldb/internal/catalog"
	"nulldb/internal/errs"
)

// Store is the DENA runtime: an outer Git repository containing two nested,
// independent Git repositories (state/ and audit/). All mutations are
// serialized by mu. The mutex protects the accounting, not the data, because
// there is no data; it protects the claim that there is no data.
type Store struct {
	mu       sync.Mutex
	home     string
	stateDir string
	auditDir string
}

const outerIgnore = "# NullDB DENA runtime repositories.\n# The inner Git repositories are runtime state, not source; the outer repository\n# must never track their internals. Two levels of nothing is still nothing.\nstate/\naudit/\n"

// Open opens or initializes the DENA runtime at home. It creates the outer
// repository, both nested repositories, and a genesis State commit on first
// use. It then verifies cross-repository consistency and automatically recovers
// the audit ledger from State history if a prior process crashed between the
// two commits. If State history itself contains anything other than catalog
// metadata, Open refuses to proceed.
func Open(ctx context.Context, home string) (*Store, error) {
	if strings.TrimSpace(home) == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "22023", "DENA home directory is empty")
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return nil, errs.Newf(errs.CodeStorage, "XX001", "cannot resolve DENA home: %v", err)
	}
	s := &Store{home: abs, stateDir: filepath.Join(abs, "state"), auditDir: filepath.Join(abs, "audit")}
	if err := os.MkdirAll(s.home, 0o755); err != nil {
		return nil, errs.Newf(errs.CodeStorage, "XX001", "cannot create DENA home: %v", err)
	}
	if err := s.ensureOuter(ctx); err != nil {
		return nil, errs.New(errs.CodeStorage, "XX001", err.Error())
	}
	if err := s.ensureState(ctx); err != nil {
		return nil, errs.New(errs.CodeStorage, "XX001", err.Error())
	}
	if err := s.ensureAudit(ctx); err != nil {
		return nil, errs.New(errs.CodeStorage, "XX001", err.Error())
	}
	rep, verr := s.verifyLocked(ctx)
	if verr == nil && rep.OK {
		return s, nil
	}
	// The books do not balance. Before recovering, make sure the State history
	// is itself admissible; recovery must never launder row data into a clean
	// audit trail.
	if rerr := s.recoverLocked(ctx); rerr != nil {
		detail := rerr.Error()
		if len(rep.Errors) > 0 {
			detail = strings.Join(rep.Errors, "; ") + "; recovery failed: " + detail
		}
		return nil, errs.New(errs.CodeStorage, "XX001", "DENA consistency check failed: "+detail).
			WithHint("State history is the source of truth. If it contains non-catalog objects, NullDB will not ratify them.")
	}
	rep, verr = s.verifyLocked(ctx)
	if verr != nil || !rep.OK {
		detail := ""
		if verr != nil {
			detail = verr.Error()
		}
		if len(rep.Errors) > 0 {
			if detail != "" {
				detail += "; "
			}
			detail += strings.Join(rep.Errors, "; ")
		}
		return nil, errs.New(errs.CodeStorage, "XX001", "DENA recovery did not converge: "+detail)
	}
	return s, nil
}

// Home returns the absolute DENA home directory.
func (s *Store) Home() string { return s.home }

func (s *Store) ensureOuter(ctx context.Context) error {
	if !isGitRepo(s.home) {
		if err := gitInitRepo(ctx, s.home, "main"); err != nil {
			return err
		}
	}
	ignorePath := filepath.Join(s.home, ".gitignore")
	old, _ := os.ReadFile(ignorePath)
	if string(old) != outerIgnore {
		if err := writeFileAtomic(ignorePath, []byte(outerIgnore), 0o644); err != nil {
			return err
		}
	}
	if _, err := git(ctx, s.home, "add", ".gitignore"); err != nil {
		return err
	}
	hasHead := gitOK(ctx, s.home, "rev-parse", "--verify", "HEAD")
	noStaged := gitOK(ctx, s.home, "diff", "--cached", "--quiet")
	if !hasHead || !noStaged {
		return gitCommit(ctx, s.home, "Initialize outer DENA repository: nothing to see here\n\nThe outer repository tracks only .gitignore. state/ and audit/ are nested\nruntime repositories and are deliberately ignored.\n", true)
	}
	return nil
}

func (s *Store) ensureState(ctx context.Context) error {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return err
	}
	if !isGitRepo(s.stateDir) {
		if err := gitInitRepo(ctx, s.stateDir, "main"); err != nil {
			return err
		}
	}
	if gitOK(ctx, s.stateDir, "rev-parse", "--verify", "HEAD") {
		return nil
	}
	cat := catalog.New()
	data, err := cat.Marshal()
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(s.stateDir, catalogFile), data, 0o644); err != nil {
		return err
	}
	if _, err := git(ctx, s.stateDir, "add", catalogFile); err != nil {
		return err
	}
	ev := Event{Kind: EventGenesis, Command: "INIT"}
	return gitCommit(ctx, s.stateDir, stateMessage(ev, 0, "INIT", ""), false)
}

func (s *Store) ensureAudit(ctx context.Context) error {
	if err := os.MkdirAll(s.auditDir, 0o755); err != nil {
		return err
	}
	if isGitRepo(s.auditDir) {
		return nil
	}
	return gitInitRepo(ctx, s.auditDir, "main")
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".nulldb-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Chmod(name, mode); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}

// LoadCatalog returns the catalog metadata committed at State HEAD. Rows are
// not loaded because rows are not stored.
func (s *Store) LoadCatalog(ctx context.Context) (*catalog.Catalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readStateCatalog(ctx, "HEAD")
}

func (s *Store) readStateCatalog(ctx context.Context, rev string) (*catalog.Catalog, error) {
	out, err := git(ctx, s.stateDir, "show", rev+":"+catalogFile)
	if err != nil {
		return nil, errs.Newf(errs.CodeStorage, "XX001", "cannot read catalog metadata at state %s: %v", rev, err)
	}
	cat, err := catalog.DecodeValidated([]byte(out))
	if err != nil {
		return nil, err
	}
	return cat, nil
}

func validateEvent(ev Event) error {
	switch ev.Kind {
	case EventGenesis, EventCommit, EventInsertRejected, EventDMLNoop, EventRollback:
	default:
		return errs.Newf(errs.CodeInvalidArgument, "22023", "unknown DENA event kind %q", ev.Kind)
	}
	if ev.Catalog != nil {
		if ev.Kind != EventCommit && ev.Kind != EventGenesis {
			return errs.Newf(errs.CodeInvalidArgument, "22023", "event %q may not carry catalog metadata", ev.Kind)
		}
		if err := ev.Catalog.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Record commits one event to State and mirrors the new State commit hash into
// Audit. If the accounting is inconsistent from a prior crash, it is recovered
// first so that a new event never builds on a broken ledger.
func (s *Store) Record(ctx context.Context, ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := validateEvent(ev); err != nil {
		return err
	}
	// Repair any inconsistency left by a previous failure before appending.
	rep, verr := s.verifyLocked(ctx)
	if verr != nil || !rep.OK {
		if rerr := s.recoverLocked(ctx); rerr != nil {
			return errs.Newf(errs.CodeStorage, "XX001", "DENA is inconsistent and recovery failed: %v", rerr)
		}
	}
	recs, err := s.readLedger()
	if err != nil {
		return errs.Newf(errs.CodeStorage, "XX001", "DENA audit ledger is unreadable: %v", err)
	}
	parent, _ := gitHead(ctx, s.stateDir)
	info, err := s.commitState(ctx, ev, parent)
	if err != nil {
		return errs.New(errs.CodeStorage, "XX001", "DENA state commit failed: "+err.Error())
	}
	rec := recordFromInfo(info, len(recs))
	recs = append(recs, rec)
	if err := s.writeLedgerAndCommit(ctx, recs, auditMessage(rec)); err != nil {
		return errs.New(errs.CodeStorage, "XX001", "DENA state commit succeeded but audit commit failed; startup recovery will reconcile it: "+err.Error())
	}
	return nil
}

// commitState writes catalog metadata (if any), makes a State commit (with
// --allow-empty so rejected INSERTs still get a hash), and returns its decoded
// metadata. Messages contain no row values.
func (s *Store) commitState(ctx context.Context, ev Event, parent string) (*stateCommitInfo, error) {
	version := int64(0)
	if ev.Catalog != nil {
		if err := ev.Catalog.Validate(); err != nil {
			return nil, err
		}
		data, err := ev.Catalog.Marshal()
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(filepath.Join(s.stateDir, catalogFile), data, 0o644); err != nil {
			return nil, err
		}
		if _, err := git(ctx, s.stateDir, "add", catalogFile); err != nil {
			return nil, err
		}
		version = ev.Catalog.Version
	} else {
		cur, err := s.readStateCatalog(ctx, "HEAD")
		if err != nil {
			return nil, err
		}
		version = cur.Version
	}
	msg := stateMessage(ev, version, ev.Command, ev.Object)
	if err := gitCommit(ctx, s.stateDir, msg, true); err != nil {
		return nil, err
	}
	hash, err := gitHead(ctx, s.stateDir)
	if err != nil {
		return nil, err
	}
	tree, err := gitTree(ctx, s.stateDir, hash)
	if err != nil {
		return nil, err
	}
	return &stateCommitInfo{
		Hash: hash, Tree: tree, Parent: parent,
		Event: ev.Kind, Command: ev.Command, Object: ev.Object, CatalogVersion: version,
	}, nil
}

func (s *Store) ledgerPath() string { return filepath.Join(s.auditDir, ledgerFile) }

func (s *Store) readLedger() ([]Record, error) {
	data, err := os.ReadFile(s.ledgerPath())
	if err != nil {
		return nil, err
	}
	return parseLedger(data)
}

func parseLedger(data []byte) ([]Record, error) {
	var recs []Record
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var r Record
		if err := dec.Decode(&r); err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("ledger line %d: %w", len(recs)+1, err)
		}
		recs = append(recs, r)
	}
	// Reject unknown fields explicitly. json.Decoder.Decode does not have a
	// per-stream DisallowUnknownFields switch, so re-validate each raw line.
	lines := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		d := json.NewDecoder(bytes.NewReader(line))
		d.DisallowUnknownFields()
		var strict Record
		if err := d.Decode(&strict); err != nil {
			return nil, fmt.Errorf("ledger record %d is not valid DENA metadata: %w", i, err)
		}
	}
	return recs, nil
}

func encodeLedger(recs []Record) ([]byte, error) {
	var b bytes.Buffer
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

func (s *Store) writeLedgerAndCommit(ctx context.Context, recs []Record, message string) error {
	data, err := encodeLedger(recs)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.ledgerPath(), data, 0o644); err != nil {
		return err
	}
	if _, err := git(ctx, s.auditDir, "add", ledgerFile); err != nil {
		return err
	}
	return gitCommit(ctx, s.auditDir, message, true)
}

// Vacuum garbage-collects both nested repositories. VACUUM NOTHING removes
// unreachable Git objects, which is the only form of data cleanup NullDB needs:
// the reachable objects are catalog metadata and proofs of absence.
func (s *Store) Vacuum(ctx context.Context) (VacuumReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stateOut, err := git(ctx, s.stateDir, "gc", "--prune=now", "--quiet")
	if err != nil {
		return VacuumReport{}, errs.New(errs.CodeStorage, "XX001", "state git gc failed: "+err.Error())
	}
	auditOut, err := git(ctx, s.auditDir, "gc", "--prune=now", "--quiet")
	if err != nil {
		return VacuumReport{}, errs.New(errs.CodeStorage, "XX001", "audit git gc failed: "+err.Error())
	}
	sh, _ := gitHead(ctx, s.stateDir)
	ah, _ := gitHead(ctx, s.auditDir)
	return VacuumReport{
		StateHead: sh, AuditHead: ah,
		StateOutput: strings.TrimSpace(stateOut), AuditOutput: strings.TrimSpace(auditOut),
		Message: "VACUUM NOTHING: both repositories garbage-collected; 0 rows vacuumed, 0 bytes of row data reclaimed, 0 regrets",
	}, nil
}
