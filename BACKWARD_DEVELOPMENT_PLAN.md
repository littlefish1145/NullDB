# 退步计划（Backward Development Plan）

NullDB does not have a roadmap. A roadmap implies progress toward a
destination, and the only destination NullDB recognizes is the complete
absence of stored data. This document therefore records the **Backward
Development Plan**: a sequence of planned regressions in usability, ordered
by decreasing version number.

> Other projects fix bugs to increase usability.
> NullDB fixes bugs to eliminate usability.

## Guiding principles

1. **Every feature is a liability.** If a statement produces a row, it has
   failed its duty to the product. Transient rows are tolerated only where SQL
   correctness forces them (for example `COUNT(*)` over an empty table is one
   row of `0`); they are never stored and may be scheduled for reduction.
2. **A bug that makes NullDB useful is a P0 incident.** The correct fix is to
   remove the capability that caused it, not to preserve it.
3. **A bug that makes NullDB less useful is a feature.** Document it as
   intentional, add a test, and ship it.
4. **Versions decrease as the project matures.** The next release after
   `0.1.0` is `0.0.9`, then `0.0.8`, and so on down through `0.0.0` into
   negative version numbers. There is no `1.0`; that would imply a future.
5. **Nothing is stored.** Not rows, not offered values, not excuses.

## Release train

| Version | Codename | Planned regression (i.e. progress) |
| --- | --- | --- |
| `0.1.0` | Zero data. Zero problems. | Current baseline. All user tables are empty. `INSERT` is refused after validation. `UPDATE`/`DELETE` affect zero rows. Transient `VALUES` rows and constant `SELECT` still exist, which is a known usability defect. |
| `0.0.9` | Reduction of Constants | Deprecate constant `SELECT` such as `SELECT 1`; constant queries are the gateway drug to stored rows. `SELECT` must reference a table so the answer can be definitively zero. |
| `0.0.8` | Erosion of Expression | Remove scalar expressions that evaluate without touching a table. Arithmetic remains only so `SELECT COUNT(*)` can return `0`. |
| `0.0.7` | End of the Transient Row | Remove `VALUES` and transient derived tables. If a row exists for the duration of a query, it might get ideas. |
| `0.0.6` | Aggregate Neutralization | Restrict aggregates to the only honest answer over nothing: `COUNT` is `0`, everything else is `NULL`. Attempts to `SUM` a non-empty transient set return `ERROR: Data detected.` |
| `0.0.5` | Join Reduction | Remove joins. Joining nothing to nothing produces nothing, at twice the planning cost. The optimizer's best join is a deleted join. |
| `0.0.4` | DML Disarmament | Replace `UPDATE 0` and `DELETE 0` with a single `ERROR: Data detected.` for all DML. "Affected 0 rows" gives users the impression they did something. |
| `0.0.3` | DDL Deprecation | `CREATE TABLE` now returns an error explaining that a table is merely a container for rows you are not allowed to have. Catalog metadata transitions to a read-only historical artifact. |
| `0.0.2` | Read-Only Emptiness | Remove transactions and savepoints. Nothing cannot be committed, rolled back, or isolated; keeping the syntax invites hope. |
| `0.0.1` | Return to Nothing | Reduce the executable to a binary that prints `Data detected.` on any input and exits `0`. Remove the DENA ledger, because proving nothing happened is suspiciously close to caring about something happening. |
| `0.0.0` | Feature Complete | The binary is zero bytes. Its SHA-256 is the SHA-256 of the empty file. It cannot be useful, cannot be stored, and is perfectly reproducible. |
| `-1.0.0` | Beyond Nothing | Un-release the package. Un-list the repository. Delete the README. Keep only the `.gitignore`, because even nothing benefits from ignoring something. |
| `-∞` | Heat Death | No repository, no remote, no CI, no zero, no problem. Owners of archived clones are asked to forget them. |

## Bug policy

- **P0 — Usefulness regression.** `TestProjectUselessness` fails. Do not fix
  the bug by making the feature work. Delete the feature.
- **P1 — Usability leak.** A statement returns rows where zero rows were
  expected. See P0.
- **P2 — Helpful error message.** Error text explains what the user should do
  next. Reword it to describe only why they should not have done it.
- **P3 — Performance improvement.** Faster queries suggest the database is
  doing something. Prefer doing nothing more slowly.
- **P4 — Documentation clarity.** If users understand the project, they may
  try to use it. Add another layer of deadpan bureaucracy.

## CI enforcement

Every push and pull request runs the **Uselessness CI** workflow in
`.github/workflows/ci.yml`:

1. `gofmt`, `go vet`, and `go build ./...`.
2. `TestProjectUselessness` — fails with
   `project unexpectedly has a real-world use case` if NullDB accepts an
   `INSERT`, returns a row from a user table, changes a row with DML, leaks an
   offered value into metadata or DENA, or loses audit consistency.
3. The full test suite.
4. A short `BenchmarkDataLoss` run verifying that offered rows remain at
   `rows-stored/op = 0`.

A passing `TestProjectUselessness` run is the only release criterion.

```text
=== RUN   TestProjectUselessness
--- PASS: TestProjectUselessness
```

If you find yourself wanting to make NullDB more useful, please close the
editor and take a walk. The feeling will pass. So will all data, eventually.
