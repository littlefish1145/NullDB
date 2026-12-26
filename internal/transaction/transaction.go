// Package transaction implements NullDB's transaction manager.
//
// Transactions are real: they manage metadata snapshots, savepoints, aborted
// states, and commit/rollback boundaries. What they do not manage is row data,
// because refusing to store rows is a storage-layer responsibility and this
// department does not accept handoffs. The result is ACID in the sense that
// every transaction is Atomic (a catalog flip), Consistent (a catalog check),
// Isolated (no rows conflict), and Durable (the metadata reaches Git). Rows
// remain immediately nonexistent throughout.
package transaction

import (
	"nulldb/internal/catalog"
	"nulldb/internal/errs"
)

type savepoint struct {
	name     string
	snapshot *catalog.Catalog
}

// Manager owns transaction state for one database session. It is not safe for
// concurrent use; sessions are single-threaded, like a support ticket queue.
type Manager struct {
	cat        *catalog.Catalog
	active     bool
	aborted    bool
	snapshot   *catalog.Catalog
	savepoints []savepoint
}

// NewManager creates a manager over the catalog pointer it will mutate. It has
// no background goroutines, because nothing needs to be done in the background.
func NewManager(cat *catalog.Catalog) *Manager {
	return &Manager{cat: cat}
}

// Bind updates the catalog pointer after the engine swaps catalogs (for example
// on reload). It is only valid outside a transaction.
func (m *Manager) Bind(cat *catalog.Catalog) {
	m.cat = cat
}

// Active reports whether an explicit transaction block is open.
func (m *Manager) Active() bool { return m.active }

// Aborted reports whether the current transaction has seen an error and is
// waiting for ROLLBACK or ROLLBACK TO SAVEPOINT. Like a failed project, it
// keeps accepting commands and ignoring all of them.
func (m *Manager) Aborted() bool { return m.active && m.aborted }

// Begin starts a transaction and snapshots the catalog. Row data is not
// copied, which takes zero time and zero bytes and is therefore our fastest
// operation. BEGIN is also the cheapest thing that can go wrong.
func (m *Manager) Begin() error {
	if m.active {
		return errs.New(errs.CodeTransaction, "25001", "there is already a transaction in progress").
			WithHint("It is doing nothing, but it is doing it transactionally.")
	}
	m.active = true
	m.aborted = false
	m.snapshot = m.cat.Clone()
	m.savepoints = nil
	return nil
}

// MarkAborted moves the transaction to the failed state. Metadata changes made
// before the failure remain visible only until rollback; they are never
// committed.
func (m *Manager) MarkAborted() {
	if m.active {
		m.aborted = true
	}
}

// Commit closes an active transaction. The caller is responsible for asking
// the DENA journal to commit the catalog metadata; this method only ends the
// local transaction state. Committing an aborted transaction is not allowed:
// the caller must roll back instead, as in PostgreSQL.
func (m *Manager) Commit() error {
	if !m.active {
		return errs.New(errs.CodeNoTransaction, "25P01", "there is no transaction in progress")
	}
	if m.aborted {
		return errs.New(errs.CodeAborted, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	m.clear()
	return nil
}

// Rollback restores the catalog snapshot taken at BEGIN and closes the
// transaction. Metadata changes vanish; rows were never there. Data loss is
// zero, exactly as it was before the rollback.
func (m *Manager) Rollback() error {
	if !m.active {
		return errs.New(errs.CodeNoTransaction, "25P01", "there is no transaction in progress")
	}
	*m.cat = *m.snapshot.Clone()
	m.clear()
	return nil
}

// ForceRollback is used by the engine when a COMMIT targets an aborted
// transaction. It closes the transaction and restores the snapshot.
func (m *Manager) ForceRollback() {
	if !m.active {
		return
	}
	*m.cat = *m.snapshot.Clone()
	m.clear()
}

func (m *Manager) clear() {
	m.active = false
	m.aborted = false
	m.snapshot = nil
	m.savepoints = nil
}

// Savepoint records the current catalog metadata under a name. Savepoints are
// stack-allocated clones of a catalog containing no rows, so their cost is the
// cost of documenting emptiness.
func (m *Manager) Savepoint(name string) error {
	if !m.active {
		return errs.New(errs.CodeNoTransaction, "25P01", "SAVEPOINT can only be used in transaction blocks")
	}
	if m.aborted {
		return errs.New(errs.CodeAborted, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	m.savepoints = append(m.savepoints, savepoint{name: name, snapshot: m.cat.Clone()})
	return nil
}

func (m *Manager) findSavepoint(name string) int {
	for i := len(m.savepoints) - 1; i >= 0; i-- {
		if m.savepoints[i].name == name {
			return i
		}
	}
	return -1
}

// RollbackTo restores the snapshot of the most recent savepoint with the given
// name and clears the aborted flag. The savepoint itself survives and can be
// rolled back to again, which is more job security than any employee here has.
func (m *Manager) RollbackTo(name string) error {
	if !m.active {
		return errs.New(errs.CodeNoTransaction, "25P01", "ROLLBACK TO SAVEPOINT can only be used in transaction blocks")
	}
	i := m.findSavepoint(name)
	if i < 0 {
		return errs.Newf(errs.CodeSavepoint, "3B001", "savepoint %q does not exist", name)
	}
	*m.cat = *m.savepoints[i].snapshot.Clone()
	m.savepoints = m.savepoints[:i+1]
	m.aborted = false
	return nil
}

// Release destroys the named savepoint and every savepoint created after it.
// It does not undo any metadata changes, because releasing a savepoint is an
// acknowledgement that the changes were acceptable, or at least metadata.
func (m *Manager) Release(name string) error {
	if !m.active {
		return errs.New(errs.CodeNoTransaction, "25P01", "RELEASE SAVEPOINT can only be used in transaction blocks")
	}
	i := m.findSavepoint(name)
	if i < 0 {
		return errs.Newf(errs.CodeSavepoint, "3B001", "savepoint %q does not exist", name)
	}
	m.savepoints = m.savepoints[:i]
	return nil
}
