# NullDB

[![Uselessness CI](https://github.com/littlefish1145/NullDB/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/littlefish1145/NullDB/actions/workflows/ci.yml)

English | [简体中文](README.zh-CN.md)

**Zero data. Zero problems.**

**Nothing to store. Nothing to lose.**

**Horizontally scalable nothingness.**

NullDB is a modular relational database written in Go. It has a real lexer, a real
parser, a real semantic analyzer, a rule-based query optimizer with proofs, a real
executor, durable catalog metadata, real cross-repository audit accounting, and a
REPL. It has exactly one feature no other relational database has managed to ship:
every user table always contains **zero rows**.

```text
NullDB 0.1.0 - the zero-row relational database
Zero data. Zero problems.
Nothing to store. Nothing to lose.
Type \? for help, \q to quit.
```

This is not a stub that fails every query. `SELECT`, `VALUES`, CTEs, joins, set
operations, grouping, aggregates, DDL, `EXPLAIN`, and transactions all do real
work. What NullDB refuses to do is store a row. `INSERT` is lexed, parsed, and
fully validated, then rejected with:

```text
ERROR: Data detected.
DETAIL: Storing data would introduce the risk of data loss.
HINT: Consider not having data.
```

`UPDATE` and `DELETE` are also validated, executed, and reported as affecting
zero rows. That is not a limitation; it is the product.

---

## Quick start

Requires Go 1.22+ and, for the Git-backed DENA runtime, `git` on `PATH`.

```sh
go build ./...
go test ./...
go run ./cmd/nulldb --home /tmp/nulldb-home
```

The runtime home defaults to `$NULLDB_HOME` or `~/.nulldb`; `--home DIR` overrides
it. NullDB creates its runtime repositories there, never in the source tree.

```sh
# One statement, human table format
go run ./cmd/nulldb --home /tmp/nulldb-home -c "SELECT COUNT(*) AS n FROM employees"

# One statement, machine-readable JSON
go run ./cmd/nulldb --home /tmp/nulldb-home --format json -c "SELECT 1 + 2 AS three"

# Run a script
go run ./cmd/nulldb --home /tmp/nulldb-home -f examples/demo.sql

# Piped REPL
printf 'CREATE TABLE t (id int);\n\\dt\n\\q\n' | go run ./cmd/nulldb --home /tmp/nulldb-home --format json
```

Flags:

| Flag | Meaning |
| --- | --- |
| `--home DIR` | DENA runtime home (default `$NULLDB_HOME`, else `~/.nulldb`) |
| `--format table\|json` | Output format (default `table`) |
| `-c`, `--command SQL` | Execute SQL and exit |
| `-f`, `--file PATH` | Execute SQL from a file and exit |
| `--version` | Print `nulldb 0.1.0` |
| `-h`, `--help` | Print usage |

Exit codes: `0` success, `1` SQL/runtime error (including a rejected `INSERT`),
`2` bad flags or arguments. `-c` and `-f` cannot be combined. SQL scripts stop at
the first error; statements before it still print their results. In an
interactive or piped REPL, statement errors are printed and the session
continues.

REPL backslash commands (prompts `nulldb>` and continuation `nulldb->`):

| Command | Meaning |
| --- | --- |
| `\q` | Quit |
| `\?` | Help |
| `\dt` | List tables |
| `\d [table]` | Describe a table, or list tables when no name is given |
| `\di` | List indexes |
| `\format [table\|json]` | Show or change output format |

In `json` mode the banner and prompts are suppressed, and every result or error
is exactly one JSON object on its own line.

---

## What SQL does

### Queries

`SELECT` supports:

- projections with arbitrary expressions and aliases, `*`, and `table.*`
- `FROM` tables, derived tables `(VALUES ...) AS t(cols)`, `(SELECT ...) AS t`,
  and CTEs (`WITH name AS (...)`); only `public` schema exists
- joins: comma/`CROSS`, `[INNER] JOIN`, `LEFT [OUTER]`, `RIGHT [OUTER]`,
  `FULL [OUTER]`, `NATURAL`, with `ON` or `USING`
- `WHERE`, `GROUP BY`, `HAVING`, `ORDER BY` (`ASC`/`DESC`, `NULLS FIRST`/`LAST`),
  `LIMIT`, `OFFSET`, `DISTINCT`
- `UNION [ALL]`, `INTERSECT [ALL]`, `EXCEPT [ALL]`, with per-operand `ORDER BY`/`LIMIT`
- expressions: arithmetic, string concatenation `||`, comparisons, `IS [NOT]
  NULL/TRUE/FALSE/UNKNOWN`, `IS [NOT] DISTINCT FROM`, `[NOT] BETWEEN`, `[NOT] IN
  (list)`, `[NOT] LIKE` / `ILIKE` with optional `ESCAPE`, `CASE` (simple and
  searched), `CAST(x AS type)` and `x::type`, `EXISTS`/scalar subqueries parse
- functions including `COUNT(*)`, `COUNT([DISTINCT] x)`, `SUM`, `AVG`, `MIN`,
  `MAX`, `FILTER (WHERE ...)` on aggregates, `COALESCE`, `NULLIF`, `GREATEST`,
  `LEAST`, `UPPER`, `LOWER`, `LENGTH`, `ABS`, `CONCAT`, and more
- `VALUES (...)` as a top-level query, plus parenthesised queries

### The zero-row semantics (this part is real SQL, not a trick)

Queries over catalog tables always see zero rows, and the ordinary SQL rules are
kept intact around that fact:

- `SELECT * FROM t` returns zero rows with the table's column names and types.
- An **ungrouped** aggregate over empty input returns exactly one row:
  `COUNT` is `0`; `SUM`, `AVG`, `MIN`, `MAX` are `NULL`.
  ```sql
  SELECT COUNT(*), SUM(salary), AVG(salary), MIN(salary), MAX(salary) FROM employees;
  -- 0 | NULL | NULL | NULL | NULL   (one row)
  ```
- A **grouped** aggregate over empty input returns zero rows: there are no groups.
  The same is true when `HAVING` filters the single ungrouped row away.
- Queries with no `FROM` (`SELECT 1 + 2`) and queries over transient `VALUES`,
  derived tables, or CTEs can return rows. Those rows exist only for the
  lifetime of the query and are never stored.
- Joins and set operations over empty tables return no rows; joins over
  transient relations really evaluate.

### DML

- `INSERT` accepts `VALUES` lists, `INSERT ... SELECT`, and `DEFAULT VALUES`,
  with optional column lists, aliases, and `RETURNING`. The target table, column
  names, arity, defaults, types, `ON CONFLICT` absence, and the `SELECT` source
  are all validated. On success of validation it is **always refused** with
  `Data detected.` and recorded in DENA as an empty State commit plus an Audit
  record. Nothing from the statement is retained.
- `UPDATE` supports `SET col = expr`, `DEFAULT`, `FROM`, aliases, `WHERE`, and
  `RETURNING` (validated). It is executed and reports `UPDATE 0`.
- `DELETE` supports `USING`, aliases, `WHERE`, and `RETURNING` (validated). It
  reports `DELETE 0`.
- Malformed DML fails with ordinary errors (`UNDEFINED_TABLE`,
  `UNDEFINED_COLUMN`, `TYPE_MISMATCH`, `SYNTAX_ERROR`, ...) rather than the
  flagship refusal.

### DDL

- `CREATE TABLE [IF NOT EXISTS] name (columns and table constraints)` with `NOT
  NULL`, `DEFAULT`, `PRIMARY KEY`, `UNIQUE`, `CHECK`, and `REFERENCES`/`FOREIGN
  KEY` syntax.
- `DROP TABLE [IF EXISTS] a, b [CASCADE|RESTRICT]`.
- `ALTER TABLE`: `ADD COLUMN`, `DROP COLUMN`, `RENAME COLUMN`, `RENAME TO`,
  `ALTER COLUMN ... TYPE`/`SET DATA TYPE`, `SET/DROP NOT NULL`,
  `SET/DROP DEFAULT`, `ADD [CONSTRAINT] PRIMARY KEY`, `ADD [CONSTRAINT] UNIQUE`.
- `CREATE [UNIQUE] INDEX [CONCURRENTLY] [IF NOT EXISTS] [name] ON table [USING
  method] (columns...) [WHERE ...]`; the index name may be omitted and is then
  generated from the table and columns. `DROP INDEX [IF EXISTS] ... [CASCADE|RESTRICT]`.

Type names are canonicalised (`varchar`/`char` become `text`, modifiers are
discarded, `serial` becomes `integer`/`bigint`, timestamp forms collapse).
`CHECK` and foreign-key clauses are parsed but deliberately **not stored as
enforceable constraints**: over an empty table they are tautologies, and they
are refused in `ALTER TABLE ... ADD CONSTRAINT`. Only `PRIMARY KEY` and `UNIQUE`
survive as enforceable metadata. Indexes are catalogued metadata only; they are
never chosen as access paths because every access path reaches zero rows
immediately.

### Transactions, `EXPLAIN`, maintenance

- `BEGIN` / `START TRANSACTION` (mode noise accepted), `COMMIT` / `END`,
  `ROLLBACK` / `ABORT`, `SAVEPOINT name`, `ROLLBACK [WORK] TO [SAVEPOINT] name`,
  `RELEASE [SAVEPOINT] name`.
- `EXPLAIN` and `EXPLAIN ANALYZE` for `SELECT`, `WITH`, and `VALUES` queries, with
  parenthesised options (`ANALYZE`/`ANALYSE`, `VERBOSE`, `COSTS`, `BUFFERS`,
  `FORMAT`). Output includes the optimized plan tree, per-node estimated and (for
  `ANALYZE`) measured row counts, and the optimizer's proof steps.
- `EXPLAIN NOTHING` and `EXPLAIN ANALYZE NOTHING` — the honest plan of nothing.
- `VACUUM NOTHING` — garbage-collects both DENA repositories while preserving
  their heads; reports `0 rows vacuumed`.
- `VERIFY ABSENCE` — cross-checks State history, the Audit ledger, and the outer
  `.gitignore`; reports `Rows found: 0 (as guaranteed)`.

### Not supported

These are refused with clear errors, not silently ignored: recursive CTEs,
window functions and `WINDOW` clauses, `ON CONFLICT`, `SELECT DISTINCT ON`,
`IN (subquery)`, evaluation of `EXISTS`/scalar subqueries (they parse, then the
planner/executor refuses them), `SIMILAR TO`, array literals and array types,
`INTERVAL` columns, temporary/unlogged tables, `GENERATED` columns, positional
parameters (`$1`), `TRUNCATE`, `TABLE name` as a statement, `ALTER TABLE ... ADD
CHECK`/`FOREIGN KEY`, and `EXPLAIN` of non-query statements. Only the `public`
schema exists. Index `COLLATE`, unique-constraint `NULLS NOT DISTINCT`, and
index `INCLUDE` clauses are accepted and ignored. `GROUPING SETS`/`ROLLUP`/`CUBE`
and `WITHIN GROUP` are not implemented.

---

## DENA: Double-Entry Nothingness Accounting

NullDB's durability layer is **DENA**. It exists so the claim "nothing was
stored" is auditable. At runtime the home directory is an outer Git repository
containing two independent nested Git repositories:

```text
<home>/
  .git/        outer repository: tracks only .gitignore
  .gitignore   contains "state/" and "audit/"
  state/       nested Git repository: catalog metadata and transaction versions
  audit/       nested Git repository: ledger witnessing every State HEAD change
```

- **State** (`state/`): every commit's tree contains exactly one regular file,
  `catalog.json` (schema, table, column, constraint, index metadata, and a
  version number). The catalog codec uses `DisallowUnknownFields`, validates
  canonical types and structure, and rejects a rogue `rows` key. No row data can
  be represented.
- **Audit** (`audit/`): every commit's tree contains `ledger.jsonl`, one record
  per State commit: sequence, State commit hash, State tree hash, parent hash,
  event kind, command, object, and catalog version. The commit message witnesses
  the State HEAD and tree it records.
- **Outer repo**: `.gitignore` excludes `state/` and `audit/`; the outer repo
  tracks only that policy file and stays clean.

### Nested repositories in this checkout

This checkout demonstrates the nesting in practice. Every level is a separate,
clean Git repository and every outer level ignores the next one, so the full
history is a chain of independent repositories rather than one repository
pretending to contain another:

```text
M:\NullDB/                         source repository (ignores runtime/)
└── runtime/                       nested repository (ignores demo-home/)
    └── demo-home/                 DENA outer repository (ignores state/ and audit/)
        ├── state/                 State repository: catalog.json only
        └── audit/                 Audit repository: ledger.jsonl only
```

`runtime/demo-home` was produced by running `examples/demo.sql` against it, so
its State and Audit histories contain the full 24-commit demo trail ending in
the refused `INSERT`. Each repository's `git status --porcelain` is empty. To
rebuild an equivalent runtime chain from a fresh clone, create `runtime/` as a
Git repository with `demo-home/` in its `.gitignore`, then run:

```sh
go run ./cmd/nulldb --home ./runtime/demo-home -f examples/demo.sql
```

The runtime repositories are published to the same GitHub remote as separate
branches, so each layer keeps its own independent history and no repository
tracks the one nested inside it:

| Remote branch | Repository | Contents |
| --- | --- | --- |
| `runtime` | `runtime/` | `.gitignore` policy for the nested DENA home |
| `runtime-demo-home` | `runtime/demo-home/` | DENA outer repository `.gitignore` policy |
| `runtime-state` | `runtime/demo-home/state/` | `catalog.json` history (24 commits) |
| `runtime-audit` | `runtime/demo-home/audit/` | `ledger.jsonl` history (24 commits) |

### Events and commits

| Event | State commit | Catalog metadata |
| --- | --- | --- |
| `genesis` | initial empty catalog, version 0 | yes |
| `commit` | catalog metadata advanced | yes (version must advance) |
| `insert_rejected` | **empty commit** (`git commit --allow-empty`): tree equals parent tree | no |
| `dml_noop` | empty commit for `UPDATE`/`DELETE` | no |
| `rollback` | empty commit for an explicit `ROLLBACK` or aborted `COMMIT` | no |

State commit subjects describe the event; command and object are carried as
URL-escaped `NullDB-Command` / `NullDB-Object` trailers. No offered row value,
and no statement text, ever enters a commit message, the ledger, or a file. A
rejected `INSERT` therefore leaves a cryptographically chained proof that the
only thing which happened was nothing.

### Verification, recovery, and tamper refusal

`VERIFY ABSENCE` (and `Store.Verify`) is read-only. It walks the full State
history from the parentless genesis commit and enforces: linear parent chain;
each tree has exactly one regular file, `catalog.json`; that catalog validates
and has no `rows` key; catalog version matches the commit trailer; `commit`
events strictly advance the version; non-commit events leave catalog bytes and
version identical; only the fixed event vocabulary appears. It checks the Audit
ledger against every State commit, checks Audit commit messages, and checks the
outer `.gitignore`.

Opening a home (`dena.Open`, and therefore the CLI) or recording an event runs
verification and, if Audit merely lags State because a process crashed between
the two commits (or a torn working ledger exists), rebuilds `ledger.jsonl` and a
recovery Audit commit from the authoritative State history. State history is
never rewritten. If State history itself is inadmissible — for example a
committed tree contains an extra file, or `catalog.json` carries a `rows` key —
recovery refuses, heads are left untouched, and no new event is allowed to build
on the tampered history.

The in-memory `MemoryStore` implements the same recorder interface and
invariants with synthetic SHA-1 chained records, for fast tests and benchmarks.
It shares no code path with Git and is not used by the CLI.

---

## ACID, honestly

NullDB is ACID-compliant in the only sense that matters to NullDB:

- **A — Absence.** There is no data, so there is nothing to be inconsistent.
- **C — Catastrophic Emptiness.** Every transaction moves the database from one
  empty state to another equally empty state.
- **I — Inactivity.** Transactions do not interfere with one another, because
  there is no activity to interfere with.
- **D — Denial.** Every attempt to store data is denied, durably and with
  paperwork.

### Actual transaction semantics and limitations

The joke above is not the whole specification. Here is what the code actually
guarantees:

- **Transactions cover catalog metadata only.** There are no rows to roll back,
  lock, isolate, or make durable. Session execution is serialized by one mutex,
  so there is no multi-client concurrency or MVCC. Isolation-level syntax is
  accepted as noise and has no effect.
- **Autocommit DDL** records a `commit` event before swapping the in-memory
  catalog. **DDL inside an explicit transaction** is staged in memory and
  recorded as a single `commit` event at `COMMIT` only if the catalog version
  changed; `ROLLBACK` (and `ROLLBACK TO SAVEPOINT`) restores the earlier catalog
  metadata snapshot from memory. Because the staged catalog is not persisted
  until `COMMIT`, an uncommitted transaction's DDL is not crash-durable.
- **Savepoints** snapshot catalog metadata and names; `ROLLBACK TO SAVEPOINT`
  restores that snapshot while keeping the savepoint, and `RELEASE` removes it.
- **Any statement error inside an explicit transaction aborts it**, except
  transaction-control statements themselves. An aborted transaction refuses
  ordinary statements and `COMMIT` performs a rollback (reporting `ROLLBACK`)
  and records a `rollback` event. In autocommit mode each statement stands alone.
- **DML bookkeeping is immediate.** `UPDATE`/`DELETE` record `dml_noop` and a
  rejected `INSERT` records `insert_rejected` as soon as the statement is
  processed, even inside an explicit transaction; those DENA records are not
  undone by a later `ROLLBACK`. They change no catalog metadata and no rows.
- **Metadata durability is real when a Git-backed `Store` is used**: committed
  catalog metadata and the audit chain survive process restarts. Durability
  depends on the local filesystem and Git; this is single-machine, single-writer
  accounting, not a distributed consensus protocol.
- **No row data is ever persisted by design.** There is no code path that writes
  row values to disk, Git, logs, or the catalog, and tests walk every file and
  every Git object to check a canary value never appears.

---

## Machine-readable JSON

`--format json` (or `\format json`) emits one compact JSON object per result or
error, with stable fields. `columns` and `rows` are always arrays, never `null`.

```json
{"ok":true,"kind":"select","command":"SELECT 1","row_count":1,"columns":[{"name":"n","type":{"name":"integer"}}],"rows":[[1]]}
```

Values are native JSON scalars (`1`, `"text"`, `true`) or `null`. Errors use:

```json
{"ok":false,"kind":"error","command":"","row_count":0,"columns":[],"rows":[],"error":{"code":"DATA_DETECTED","sqlstate":"0N001","message":"Data detected.","detail":"Storing data would introduce the risk of data loss.","hint":"Consider not having data."}}
```

Result `kind` values: `select`, `dml`, `ddl`, `transaction`, `explain`,
`vacuum`, `verify`, `meta`. Optional `message`, `text`, and `details` fields
appear when applicable.

---

## Benchmarks

Benchmarks are honest about what is being measured. They use the in-memory DENA
recorder so metadata and rejection cost is not dominated by spawning `git`
(two Git commits per rejected `INSERT` is real and much slower; that cost is not
hidden in these numbers).

```sh
go test ./internal/engine -run '^$' -bench . -benchtime=1000x -benchmem -count=3
```

Environment for the numbers below: Windows `amd64`, Go `1.24.5`, Intel Core
Ultra 9 275HX (`-24`). Medians of three runs. `ns/op` is wall time per
benchmark operation (allocation-heavy work included); `rows-stored/op` and
`bytes-stored/op` are reported from measured post-conditions, not assumed.

| Benchmark | ns/op | B/op | allocs/op | Measured metrics |
| --- | ---: | ---: | ---: | --- |
| `BenchmarkEmptyTableScan` | 9,856 | 15,062 | 142 | `0 rows/op`, `1.000 queries/op` |
| `BenchmarkSQLParseThroughput` | 16,730 | 23,536 | 237 | `31.08 MB/s`, `59,773 queries/s` |
| `BenchmarkOptimizer` | 888.3 | 3,192 | 31 | `9.000 proof-steps/op` |
| `BenchmarkInsertRejection` | 12,922 | 15,469 | 69 | `0 rows-stored/op`, `0 bytes-stored/op`, `1.000 rejections/op` |
| `BenchmarkConcurrentEmptyTableQuery` | 8,291 | 12,026 | 128 | `0 rows-stored/op` |
| `BenchmarkMetadataOperations/CatalogClone` | 383.6 | 1,064 | 22 | `2.000 tables/op` |
| `BenchmarkMetadataOperations/CreateDropTable` | 47,468 | 44,966 | 291 | `0 rows-stored/op` (two durable metadata commits per op) |
| `BenchmarkMetadataOperations/AlterColumn` | 46,063 | 42,992 | 266 | `0 rows-stored/op` (two durable metadata commits per op) |

### The Data Loss Benchmark

`BenchmarkDataLoss` offers row data to NullDB and measures what happens. Both
cases parse and validate every offered row, then refuse the statement; one
`insert_rejected` event is recorded per operation.

| Benchmark | ns/op | B/op | allocs/op | rows-offered/op | rows-stored/op | bytes-stored/op | data-loss-events/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `BenchmarkDataLoss/single-row` | 13,705 | 15,562 | 70 | 1 | **0** | **0** | 1 |
| `BenchmarkDataLoss/bulk-100-rows` | 109,517 | 197,827 | 1,767 | 100 | **0** | **0** | 1 |

The benchmark also asserts after each run that the catalog metadata bytes did
not change and that no offered row literal appears in them. `BenchmarkDataLoss`
uses `b.N` repeated statements against a `MemoryStore`, whose ledger grows for
the duration of the run; that is why the bulk case and no-op metadata commits
cost more per operation as the run proceeds. No benchmark reports disk row
storage because there is no disk row storage.

---

## Examples and tests

- `examples/demo.sql` — a full tour: DDL, indexes, ALTER, SELECT over empty
  tables and aggregates, transient `VALUES`/joins/CTEs/set operations, UPDATE and
  DELETE, transactions and savepoints, `EXPLAIN`/`EXPLAIN ANALYZE`, `EXPLAIN
  NOTHING`, `VACUUM NOTHING`, `VERIFY ABSENCE`, and finally a rejected `INSERT`.
  The last statement is the point: the script exits with status `1` after
  printing `ERROR: Data detected.` Everything before it succeeds.
- `examples/rejected_insert.sql` — the shortest demonstration: create a table,
  offer one row, receive the refusal.

```sh
go run ./cmd/nulldb --home /tmp/nulldb-demo -f examples/demo.sql
```

Tests cover the lexer, parser, catalog validation, engine SQL semantics,
transaction/savepoint behavior, `EXPLAIN`, real two-repository DENA behavior
(including crash gap recovery, torn ledger recovery, tamper refusal, and a
canary check that walks every file and Git object), the REPL formatter and
input handling, and the CLI:

```sh
go test ./...
# Where cgo and the race runtime are available (the race detector needs CGO_ENABLED=1):
go test -race ./...
```

The real-Git tests are slower than the rest (each Git command is a process on
Windows); the in-memory tests run in under a second per package.

---

## Backward Development Plan

NullDB does not have a roadmap. It has a **退步计划 (Backward Development
Plan)** in [`BACKWARD_DEVELOPMENT_PLAN.md`](BACKWARD_DEVELOPMENT_PLAN.md):
planned regressions in usability, ordered by decreasing version number
(`0.1.0` → `0.0.9` → ... → `0.0.0` → `-1.0.0`). Other projects fix bugs to
increase usability; NullDB fixes bugs to eliminate usability.

CI enforces the plan: the **Uselessness CI** workflow
(`.github/workflows/ci.yml`) runs `gofmt`, `go vet`, `go build`, the full test
suite, a short Data Loss Benchmark, and the `TestProjectUselessness` gate. That
gate fails with `project unexpectedly has a real-world use case` if NullDB ever
accepts an `INSERT`, returns a row from a user table, changes a row, leaks an
offered value into metadata or DENA, or loses audit consistency:

```text
=== RUN   TestProjectUselessness
--- PASS: TestProjectUselessness
```

## License

NullDB ships with the **NullDB Zero-Data Public Emptiness License** in
[`LICENSE`](LICENSE): a satirical license that grants nothing, prohibits data,
and terminates if you ever store a row (which NullDB will not let you do).
Tucked into the small corner at the bottom of that file—and included in full,
verbatim, in [`LICENSE-CC0`](LICENSE-CC0)—is the actual license: **CC0 1.0
Universal (Public Domain Dedication)**. The corner controls; the work is in the
public domain.

---

## Layout

```text
cmd/nulldb/          CLI, flags, exit codes
internal/lexer/      SQL tokens with positions
internal/ast/        statement and expression syntax tree
internal/parser/     recursive-descent SQL parser and validator
internal/types/      SQL types, runtime values, coercion
internal/catalog/    metadata-only catalog, JSON codec, validation
internal/dena/       two-repository State/Audit accounting, verification, recovery
internal/transaction/ catalog snapshot transactions and savepoints
internal/sema/       static expression and aggregate analysis
internal/planner/    logical plan construction and schema resolution
internal/optimizer/  rule-based rewrites over EmptyScan with proof steps
internal/storage/    the Nothing storage engine
internal/executor/   plan execution and expression evaluation
internal/engine/     session orchestration and DENA recording
internal/repl/       REPL loop, backslash commands, table/JSON output
examples/            runnable SQL tours
```

The storage engine's row iterator is exhaustive: it yields no rows, and it is
carefully written so it never will. Everything else in the repository works
around that one honest commitment.
