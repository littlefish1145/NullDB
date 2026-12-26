package dena

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"sync"

	"nulldb/internal/catalog"
)

// Recorder is the engine-facing half of DENA. Both the real Git-backed Store
// and the in-memory MemoryStore implement it, so the SQL engine can be tested
// and benchmarked without spawning `git` once per rejected INSERT.
type Recorder interface {
	LoadCatalog(ctx context.Context) (*catalog.Catalog, error)
	Record(ctx context.Context, ev Event) error
	Vacuum(ctx context.Context) (VacuumReport, error)
	Verify(ctx context.Context) (VerifyReport, error)
}

// Compile-time proofs of employment.
var (
	_ Recorder = (*Store)(nil)
	_ Recorder = (*MemoryStore)(nil)
)

// MemoryStore is an in-memory DENA recorder. It maintains the same invariants
// as the Git-backed Store in a much smaller building: one catalog (metadata
// only), an append-only ledger of Records, and chains of synthetic content
// hashes. It is used by tests and benchmarks, which need to reject a million
// INSERTs without asking Git to create two million commits.
//
// The hashes are real SHA-1 digests of the record fields and catalog metadata;
// they are not Git object hashes, because there is no Git. The ledger shape is
// identical, which is what the engine and its tests care about. Like the real
// Store, every MemoryStore history starts with a genesis record.
type MemoryStore struct {
	mu      sync.Mutex
	cat     *catalog.Catalog
	records []Record
}

// NewMemoryStore creates a MemoryStore. When initial is nil the store starts
// with the usual empty genesis catalog. A non-nil initial catalog is recorded
// as one seeding commit after genesis, so callers can start from a schema
// without hand-building the history. The seed is cloned.
func NewMemoryStore(initial *catalog.Catalog) *MemoryStore {
	m := &MemoryStore{cat: catalog.New()}
	ctx := context.Background()
	// Genesis is always the first record: empty catalog, version 0.
	_ = m.Record(ctx, Event{Kind: EventGenesis, Command: "INIT", Catalog: catalog.New()})
	if initial != nil {
		seed := initial.Clone()
		if seed.Version < 1 {
			seed.Version = 1
		}
		_ = m.Record(ctx, Event{Kind: EventCommit, Command: "SEED", Catalog: seed})
	}
	return m
}

// LoadCatalog returns a clone of the current catalog metadata. No rows are
// loaded, for the same reason a fishing net is not loaded with fish when the
// lake is dry.
func (m *MemoryStore) LoadCatalog(context.Context) (*catalog.Catalog, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cat == nil {
		m.cat = catalog.New()
	}
	return m.cat.Clone(), nil
}

// Record appends one event's worth of accounting. Like the real Store, only
// commit and genesis events may carry a catalog, and events that do not carry
// one must leave the committed catalog byte-for-byte unchanged.
func (m *MemoryStore) Record(_ context.Context, ev Event) error {
	if err := validateEvent(ev); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cat == nil {
		m.cat = catalog.New()
	}
	prevRaw, err := m.cat.Marshal()
	if err != nil {
		return err
	}
	version := m.cat.Version
	raw := prevRaw
	var next *catalog.Catalog
	if ev.Catalog != nil {
		next = ev.Catalog.Clone()
		raw, err = next.Marshal()
		if err != nil {
			return err
		}
		version = next.Version
	}

	parent := ""
	if n := len(m.records); n > 0 {
		parent = m.records[n-1].StateCommit
	}
	seq := len(m.records)
	if len(m.records) == 0 && (ev.Kind != EventGenesis || version != 0 || len(m.cat.Tables) != 0 || len(m.cat.Indexes) != 0) {
		return fmt.Errorf("memory DENA: first event must be genesis with an empty catalog at version 0")
	}
	if len(m.records) > 0 {
		prev := m.records[len(m.records)-1]
		switch ev.Kind {
		case EventGenesis:
			return fmt.Errorf("memory DENA: genesis may only appear once")
		case EventCommit:
			if version <= prev.CatalogVersion {
				return fmt.Errorf("memory DENA: commit event must advance catalog version")
			}
		default:
			if version != prev.CatalogVersion || string(raw) != string(prevRaw) {
				return fmt.Errorf("memory DENA: event %q may not change catalog metadata", ev.Kind)
			}
		}
	}

	// Only now, after every invariant has passed, may the catalog pointer move.
	// A refused event must leave the store byte-for-byte as it was.
	if next != nil {
		m.cat = next
	}

	treeSum := sha1.Sum(append([]byte("nulldb-memory-tree\x00"), raw...))
	tree := hex.EncodeToString(treeSum[:])
	commitSum := sha1.Sum([]byte(fmt.Sprintf("nulldb-memory-commit\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%s",
		seq, tree, parent, ev.Kind, ev.Command, ev.Object, version, raw)))
	hash := hex.EncodeToString(commitSum[:])
	m.records = append(m.records, Record{
		Seq:            seq,
		StateCommit:    hash,
		StateTree:      tree,
		ParentState:    parent,
		Event:          ev.Kind,
		Command:        ev.Command,
		Object:         ev.Object,
		CatalogVersion: version,
	})
	return nil
}

// Vacuum is a no-op with a straight face: the in-memory store holds no
// unreachable objects because Go's garbage collector handles that department.
func (m *MemoryStore) Vacuum(context.Context) (VacuumReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	head := ""
	if n := len(m.records); n > 0 {
		head = m.records[n-1].StateCommit
	}
	return VacuumReport{
		StateHead: head,
		AuditHead: head,
		Message:   "VACUUM NOTHING (memory): nothing to collect; the Go runtime will collect the nothing later",
	}, nil
}

// Verify recomputes the MemoryStore's invariants. It is honest within its
// world: every record is checked to have a valid parent link and the final
// record must describe the current catalog metadata.
func (m *MemoryStore) Verify(context.Context) (VerifyReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rep := VerifyReport{OuterIgnoring: true}
	rep.StateCommits = len(m.records)
	rep.AuditRecords = len(m.records)
	rep.AuditCommits = len(m.records)
	rep.CheckedTrees = len(m.records)
	if len(m.records) == 0 {
		rep.Errors = append(rep.Errors, "memory DENA has no genesis record")
		return rep.finish(), nil
	}
	for i, rec := range m.records {
		if rec.Seq != i {
			rep.Errors = append(rep.Errors, fmt.Sprintf("record %d has sequence %d", i, rec.Seq))
		}
		wantParent := ""
		if i > 0 {
			wantParent = m.records[i-1].StateCommit
		}
		if rec.ParentState != wantParent {
			rep.Errors = append(rep.Errors, fmt.Sprintf("record %d does not link to its predecessor", i))
		}
	}
	last := m.records[len(m.records)-1]
	rep.StateHead = last.StateCommit
	rep.AuditHead = last.StateCommit
	rep.StateTree = last.StateTree
	if m.cat == nil || last.CatalogVersion != m.cat.Version {
		rep.Errors = append(rep.Errors, "ledger head does not describe the current catalog version")
	}
	return rep.finish(), nil
}

// Records returns a copy of the ledger for tests and benchmarks that want to
// inspect the accounting trail. The records are metadata; there is nothing
// else they could be.
func (m *MemoryStore) Records() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Record(nil), m.records...)
}

// Catalog returns a clone of the committed catalog for tests.
func (m *MemoryStore) Catalog() *catalog.Catalog {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cat == nil {
		return catalog.New()
	}
	return m.cat.Clone()
}
