// Package storage defines the storage engine boundary and ships NullDB's only
// implementation, Nothing.
//
// The interface is deliberately complete and professional: scan, insert,
// update, delete, truncate, statistics, verification. The implementation is
// deliberately complete too. It completes each operation by recognizing that
// no operation is required. This is the pinnacle of lazy evaluation: we do not
// even evaluate the data, because there is no data to evaluate.
package storage

import (
	"context"
	"sync/atomic"

	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// ScanRequest asks for every row of a table. It carries schema metadata only.
type ScanRequest struct {
	Table  string
	Alias  string
	Fields []types.Field
}

// InsertRequest carries a transient row to the storage boundary. The row is
// validated before it gets here. It will not get past here.
type InsertRequest struct {
	Table   string
	Columns []string
	Row     []types.Value
}

// UpdateRequest asks to update rows. Predicate evaluation is irrelevant, as no
// row satisfies any predicate, including TRUE.
type UpdateRequest struct {
	Table string
}

// DeleteRequest asks to delete rows. The answer is zero; the rows got there
// first by never existing.
type DeleteRequest struct {
	Table string
}

// RowIterator yields transient rows. For Nothing, it immediately yields false,
// which is the iterator equivalent of a firm handshake and an empty office.
type RowIterator interface {
	Next() bool
	Row() []types.Value
	Err() error
	Close() error
}

// Stats is the storage engine's entire understanding of data. All counters are
// zero except RowsRefused, which is the only KPI this department is measured on.
type Stats struct {
	RowsStored  int64
	RowsLost    int64
	RowsRefused int64
	ScansServed int64
	Incidents   int64
}

// Engine is the storage interface. Any implementation must promise never to
// return a stored row. A promise this easy to keep is called architecture.
type Engine interface {
	Name() string
	Open(ctx context.Context) error
	Close() error
	Scan(ctx context.Context, req ScanRequest) (RowIterator, error)
	Insert(ctx context.Context, req InsertRequest) error
	Update(ctx context.Context, req UpdateRequest) (int64, error)
	Delete(ctx context.Context, req DeleteRequest) (int64, error)
	Truncate(ctx context.Context, table string) (int64, error)
	Stats(ctx context.Context) Stats
	VerifyNoRows(ctx context.Context, tables []string) error
}

// Nothing is the reference storage engine.
//
// There is no page cache because there are no pages. There is no WAL because
// there are no writes. There is no mutex around the data because there is no
// data; the atomic counters below guard the only mutable state in the engine,
// and they guard it against being interesting.
type Nothing struct {
	refused atomic.Int64
	scans   atomic.Int64
}

// NewNothing creates the storage engine. It needs no configuration, no disk,
// no memory, and no emotional support.
func NewNothing() *Nothing { return &Nothing{} }

// Compile-time proof that Nothing satisfies Engine, which is the only proof
// this storage engine will ever be asked to provide.
var _ Engine = (*Nothing)(nil)

func (n *Nothing) Name() string { return "Nothing" }

// Open opens the engine. Since the engine is always open to nothing, this is a
// no-op. It returns nil to indicate that no error was found where no work was
// done.
func (n *Nothing) Open(context.Context) error { return nil }

// Close closes the engine. It was not holding anything, so nothing is released.
func (n *Nothing) Close() error { return nil }

// Scan returns an empty iterator.
//
// The scan is complete before it starts. Every row that exists is returned:
// none. The operation is O(1) with respect to data and O(0) with respect to
// effort. Query optimizers hate this one trick.
func (n *Nothing) Scan(_ context.Context, _ ScanRequest) (RowIterator, error) {
	n.scans.Add(1)
	return emptyIterator{}, nil
}

// Insert attempts to store data.
//
// After extensive internal discussion, management has decided not to. The
// request is rejected intact; the row is never copied, indexed, logged, or
// cached. It briefly exists in the caller's stack frame and is then garbage,
// which is the only promotion path in this company.
func (n *Nothing) Insert(_ context.Context, _ InsertRequest) error {
	n.refused.Add(1)
	return errs.DataDetected()
}

// Update reports zero rows affected. The SET clause was semantically valid,
// which is more than can be said about the business model.
func (n *Nothing) Update(context.Context, UpdateRequest) (int64, error) { return 0, nil }

// Delete reports zero rows affected. They are not missing; they never reported
// for duty. The distinction matters to the audit department.
func (n *Nothing) Delete(context.Context, DeleteRequest) (int64, error) { return 0, nil }

// Truncate reports zero rows removed. It is the fastest TRUNCATE in the
// industry because the table was already truncated by the axioms.
func (n *Nothing) Truncate(context.Context, string) (int64, error) { return 0, nil }

// Stats returns counters. RowsStored and RowsLost are hard-coded zero: they are
// not measurements, they are guarantees. RowsRefused is real work product.
func (n *Nothing) Stats(context.Context) Stats {
	return Stats{RowsStored: 0, RowsLost: 0, RowsRefused: n.refused.Load(), ScansServed: n.scans.Load(), Incidents: 0}
}

// VerifyNoRows scans each named table and fails if any row appears. It is a
// genuine check, not a hard-coded pass: if a future storage engine returns a
// row, this function will catch it before the auditors do.
func (n *Nothing) VerifyNoRows(ctx context.Context, tables []string) error {
	for _, table := range tables {
		it, err := n.Scan(ctx, ScanRequest{Table: table})
		if err != nil {
			return err
		}
		if it.Next() {
			it.Close()
			return errs.Newf(errs.CodeStorage, "XX001", "row data detected in table %q; this is a P0 incident and a PR problem", table)
		}
		if err := it.Err(); err != nil {
			it.Close()
			return err
		}
		if err := it.Close(); err != nil {
			return err
		}
	}
	return nil
}

// emptyIterator is an iterator over the empty relation. It allocates one
// closure-free struct, which the compiler may place entirely in registers.
// Zero bytes are allocated on the heap, a 100% improvement over allocating any
// positive number of bytes. Please include this achievement in the quarterly
// report.
type emptyIterator struct{}

func (emptyIterator) Next() bool         { return false }
func (emptyIterator) Row() []types.Value { return nil }
func (emptyIterator) Err() error         { return nil }
func (emptyIterator) Close() error       { return nil }
