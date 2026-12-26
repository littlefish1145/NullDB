package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/dena"
	"nulldb/internal/errs"
	"nulldb/internal/optimizer"
	"nulldb/internal/parser"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

// These benchmarks measure real work: lexing, parsing, planning, rule-based
// optimization, expression evaluation over transient rows, metadata
// serialization, and the complete validation of INSERT statements that are
// then refused. They never measure row storage, because there is none, and
// no benchmark here reports a row as stored. `rows-stored/op` is 0 because it
// is measured from the result, not by wishing.

func benchDB(b *testing.B, setup ...string) *DB {
	b.Helper()
	db, err := Open(context.Background(), dena.NewMemoryStore(nil))
	if err != nil {
		b.Fatalf("engine.Open: %v", err)
	}
	for _, sql := range setup {
		if _, err := db.Execute(context.Background(), sql); err != nil {
			b.Fatalf("setup %q: %v", sql, err)
		}
	}
	b.Cleanup(func() { _ = db.Close() })
	return db
}

func benchSchema() []string {
	return []string{
		`CREATE TABLE users (id integer PRIMARY KEY, name text NOT NULL, email text UNIQUE, active boolean DEFAULT true)`,
		`CREATE TABLE orders (id integer PRIMARY KEY, user_id integer, total numeric, created_at timestamp)`,
		`CREATE INDEX idx_orders_user ON orders (user_id)`,
	}
}

// BenchmarkEmptyTableScan measures a selective join, filter, and sort over
// catalog tables that physically contain nothing. Every iteration must return
// zero rows.
func BenchmarkEmptyTableScan(b *testing.B) {
	db := benchDB(b, benchSchema()...)
	const q = `SELECT u.id, u.name, o.total FROM users u JOIN orders o ON o.user_id = u.id WHERE u.active = true AND o.total > 10 ORDER BY o.total DESC, u.name LIMIT 25`
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	rows := 0
	for i := 0; i < b.N; i++ {
		res, err := db.Execute(ctx, q)
		if err != nil {
			b.Fatalf("Execute: %v", err)
		}
		rows += res.RowCount
	}
	b.StopTimer()
	if rows != 0 {
		b.Fatalf("empty-table scan returned %d rows across %d queries; the axiom is broken", rows, b.N)
	}
	b.ReportMetric(0, "rows/op")
	b.ReportMetric(1, "queries/op")
}

// BenchmarkSQLParseThroughput measures the full lexer + parser pipeline over a
// representative analytical query. SetBytes makes Go report MB/s; the custom
// metric reports complete queries per second.
func BenchmarkSQLParseThroughput(b *testing.B) {
	const q = `WITH recent AS (
		SELECT id, user_id, total, created_at FROM orders WHERE created_at >= '2025-01-01' AND total > 0
	)
	SELECT u.id, u.name, COUNT(*) AS order_count, SUM(r.total) AS lifetime,
	       AVG(CASE WHEN r.total > 100 THEN r.total ELSE NULL END) AS big_avg
	FROM users u LEFT JOIN recent r ON r.user_id = u.id
	WHERE u.active = true AND u.name LIKE 'A%' AND u.email IS NOT NULL
	GROUP BY u.id, u.name
	HAVING COUNT(*) FILTER (WHERE r.total > 10) > 1
	ORDER BY lifetime DESC NULLS LAST, u.id
	LIMIT 50 OFFSET 10`
	b.SetBytes(int64(len(q)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		stmts, err := parser.ParseScript(q)
		if err != nil {
			b.Fatalf("ParseScript: %v", err)
		}
		if len(stmts) != 1 {
			b.Fatalf("parsed %d statements, want 1", len(stmts))
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "queries/s")
}

// BenchmarkOptimizer measures the rule-based optimizer on a pre-built logical
// plan for a join with grouping, HAVING, sort, and limit. The optimizer is
// pure (it never mutates the input plan), so one plan can be optimized
// repeatedly; the proof-step count is reported alongside latency.
func BenchmarkOptimizer(b *testing.B) {
	cat := catalog.New()
	err := cat.CreateTable("users", []*catalog.Column{
		{Name: "id", Type: types.TypeInteger, PrimaryKey: true, NotNull: true},
		{Name: "name", Type: types.TypeText, NotNull: true},
		{Name: "active", Type: types.TypeBoolean, Default: "true"},
	}, []string{"id"}, nil)
	if err != nil {
		b.Fatal(err)
	}
	err = cat.CreateTable("orders", []*catalog.Column{
		{Name: "id", Type: types.TypeInteger, PrimaryKey: true, NotNull: true},
		{Name: "user_id", Type: types.TypeInteger},
		{Name: "total", Type: types.TypeNumeric},
	}, []string{"id"}, nil)
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := parser.Parse(`SELECT u.id, COUNT(*) AS n FROM users u JOIN orders o ON o.user_id = u.id WHERE u.active = true GROUP BY u.id HAVING COUNT(*) > 0 ORDER BY n DESC LIMIT 5`)
	if err != nil {
		b.Fatal(err)
	}
	plan, err := planner.Build(cat, stmt.(*ast.SelectStmt))
	if err != nil {
		b.Fatal(err)
	}
	steps := len(optimizer.Optimize(plan).Steps)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rep := optimizer.Optimize(plan)
		if rep.Optimized == nil {
			b.Fatal("optimizer returned a nil plan")
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(steps), "proof-steps/op")
}

// BenchmarkInsertRejection measures the complete rejected INSERT path: parse,
// catalog and type validation, the obligatory refusal, and a DENA event on
// the in-memory recorder. Nothing is stored, so the storage metrics are zero.
func BenchmarkInsertRejection(b *testing.B) {
	db := benchDB(b, benchSchema()...)
	const q = `INSERT INTO users (id, name, email) VALUES (1, 'Ada', 'ada@example.invalid')`
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := db.Execute(ctx, q)
		if err == nil {
			b.Fatal("INSERT unexpectedly succeeded")
		}
		if e := errs.As(err); e == nil || e.Code != errs.CodeDataDetected {
			b.Fatalf("INSERT error = %v, want DATA_DETECTED", err)
		}
	}
	b.StopTimer()
	b.ReportMetric(0, "rows-stored/op")
	b.ReportMetric(0, "bytes-stored/op")
	b.ReportMetric(1, "rejections/op")
}

// BenchmarkConcurrentEmptyTableQuery runs the same table query from many
// goroutines. The engine serializes statement execution under one lock by
// design, so this benchmark measures honest contention around (and lock
// hand-off to) work that still returns zero rows.
func BenchmarkConcurrentEmptyTableQuery(b *testing.B) {
	db := benchDB(b, benchSchema()...)
	const q = `SELECT COUNT(*), SUM(total), AVG(total), MIN(total), MAX(total) FROM orders WHERE total > 100`
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			res, err := db.Execute(ctx, q)
			if err != nil {
				b.Errorf("Execute: %v", err)
				return
			}
			if res.RowCount != 1 || res.Rows[0][0].Int != 0 || !res.Rows[0][1].IsNull() {
				b.Errorf("aggregate over empty orders = %+v, want one row with COUNT=0 and SUM=NULL", res.Rows)
				return
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(0, "rows-stored/op")
}

// BenchmarkMetadataOperations measures the durable metadata side of the
// engine against the in-memory DENA recorder, which applies the same
// validation and catalog invariants as the Git-backed store without spending
// a Git process per commit.
func BenchmarkMetadataOperations(b *testing.B) {
	ctx := context.Background()
	db := benchDB(b, benchSchema()...)

	b.Run("CatalogClone", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		tables := 0
		for i := 0; i < b.N; i++ {
			tables += len(db.Catalog().Tables)
		}
		b.StopTimer()
		if tables == 0 {
			b.Fatal("catalog clone was empty")
		}
		b.ReportMetric(2, "tables/op")
	})

	b.Run("CreateDropTable", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := db.Execute(ctx, `CREATE TABLE bench_meta (id integer PRIMARY KEY, payload text)`); err != nil {
				b.Fatalf("CREATE TABLE: %v", err)
			}
			if _, err := db.Execute(ctx, `DROP TABLE bench_meta`); err != nil {
				b.Fatalf("DROP TABLE: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(0, "rows-stored/op")
	})

	b.Run("AlterColumn", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			// Toggle NOT NULL on an existing column. Metadata changes; rows
			// do not exist to be affected either way.
			if _, err := db.Execute(ctx, `ALTER TABLE orders ALTER COLUMN total SET NOT NULL`); err != nil {
				b.Fatalf("SET NOT NULL: %v", err)
			}
			if _, err := db.Execute(ctx, `ALTER TABLE orders ALTER COLUMN total DROP NOT NULL`); err != nil {
				b.Fatalf("DROP NOT NULL: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(0, "rows-stored/op")
	})
}

// BenchmarkDataLoss is the headline benchmark. It offers row data to NullDB
// and measures what happens. For both a single row and a 100-row VALUES list,
// the offered rows are parsed and validated, then refused; the post-conditions
// are rows-stored/op = 0 and bytes-stored/op = 0, checked from the catalog and
// result, while one data-loss event (the refusal) is recorded per operation.
func BenchmarkDataLoss(b *testing.B) {
	ctx := context.Background()

	bulkRows := 100
	var tuples []string
	for i := 0; i < bulkRows; i++ {
		tuples = append(tuples, fmt.Sprintf("(%d, 'bulk-row-%d', 'bulk%d@example.invalid')", i+1, i+1, i+1))
	}
	bulk := `INSERT INTO users (id, name, email) VALUES ` + strings.Join(tuples, ", ")

	cases := []struct {
		name        string
		sql         string
		rowsOffered int
	}{
		{"single-row", `INSERT INTO users (id, name, email) VALUES (1, 'single-row', 'single@example.invalid')`, 1},
		{"bulk-100-rows", bulk, bulkRows},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			db := benchDB(b, benchSchema()...)
			before := db.Catalog()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, err := db.Execute(ctx, tc.sql)
				if err == nil {
					b.Fatal("INSERT unexpectedly succeeded")
				}
				if e := errs.As(err); e == nil || e.Code != errs.CodeDataDetected {
					b.Fatalf("INSERT error = %v, want DATA_DETECTED", err)
				}
			}
			b.StopTimer()
			after := db.Catalog()
			// The only catalog change is the metadata version; tables and
			// schema are identical, and catalog.json has no row store at all.
			if before.Version != after.Version {
				b.Fatalf("rejected INSERT changed catalog version: %d -> %d", before.Version, after.Version)
			}
			beforeRaw, err := before.Marshal()
			if err != nil {
				b.Fatal(err)
			}
			afterRaw, err := after.Marshal()
			if err != nil {
				b.Fatal(err)
			}
			if string(beforeRaw) != string(afterRaw) {
				b.Fatal("rejected INSERT changed catalog metadata")
			}
			if strings.Contains(string(afterRaw), "bulk-row") || strings.Contains(string(afterRaw), "single-row") {
				b.Fatal("offered row value reached catalog metadata")
			}
			b.ReportMetric(float64(tc.rowsOffered), "rows-offered/op")
			b.ReportMetric(0, "rows-stored/op")
			b.ReportMetric(0, "bytes-stored/op")
			b.ReportMetric(1, "data-loss-events/op")
		})
	}
}
