# NullDB

[![Uselessness CI](https://github.com/littlefish1145/NullDB/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/littlefish1145/NullDB/actions/workflows/ci.yml)

[English](README.md) | 简体中文

**Zero data. Zero problems.**（零数据，零问题。）

**Nothing to store. Nothing to lose.**（无可存储，就无可失去。）

**Horizontally scalable nothingness.**（横向扩展的虚无。）

NullDB 是一个用 Go 编写的模块化关系型数据库。它有真正的词法分析器、递归下降解析器、语义分析、带证明步骤的规则优化器、真正的执行器、持久化的目录元数据（catalog metadata）、跨仓库审计记账，以及一个 REPL。它还有一个其他关系型数据库始终没能实现的功能：**所有用户表永远只有零行**。

```text
NullDB 0.1.0 - the zero-row relational database
Zero data. Zero problems.
Nothing to store. Nothing to lose.
Type \? for help, \q to quit.
```

这不是一个所有查询都会报错的空壳。`SELECT`、`VALUES`、CTE、连接、集合运算、分组、聚合、DDL、`EXPLAIN` 和事务都在真实工作。NullDB 唯一拒绝的事情是存储一行数据。`INSERT` 会被完整地词法分析、解析和校验，然后被拒绝：

```text
ERROR: Data detected.
DETAIL: Storing data would introduce the risk of data loss.
HINT: Consider not having data.
```

`UPDATE` 和 `DELETE` 同样会被校验、执行，并报告影响 0 行。这不是缺陷，这就是产品本身。

---

## 快速开始

需要 Go 1.22+；若要使用 Git 后端的 DENA 运行时，还需要 `PATH` 中有 `git`。

```sh
go build ./...
go test ./...
go run ./cmd/nulldb --home /tmp/nulldb-home
```

运行时主目录（home）默认为 `$NULLDB_HOME`，否则为 `~/.nulldb`；可以用 `--home DIR` 覆盖。NullDB 会在该目录下创建运行时仓库，绝不会写入源码目录。

```sh
# 单条语句，人类可读的表格输出
go run ./cmd/nulldb --home /tmp/nulldb-home -c "SELECT COUNT(*) AS n FROM employees"

# 单条语句，机器可读的 JSON 输出
go run ./cmd/nulldb --home /tmp/nulldb-home --format json -c "SELECT 1 + 2 AS three"

# 运行脚本
go run ./cmd/nulldb --home /tmp/nulldb-home -f examples/demo.sql

# 管道方式运行 REPL
printf 'CREATE TABLE t (id int);\n\\dt\n\\q\n' | go run ./cmd/nulldb --home /tmp/nulldb-home --format json
```

命令行参数：

| 参数 | 含义 |
| --- | --- |
| `--home DIR` | DENA 运行时主目录（默认 `$NULLDB_HOME`，否则 `~/.nulldb`） |
| `--format table\|json` | 输出格式（默认 `table`） |
| `-c`、`--command SQL` | 执行 SQL 后退出 |
| `-f`、`--file PATH` | 执行文件中的 SQL 后退出 |
| `--version` | 输出 `nulldb 0.1.0` |
| `-h`、`--help` | 输出用法说明 |

退出码：`0` 成功；`1` SQL/运行时错误（包括被拒绝的 `INSERT`）；`2` 参数或命令行标志错误。`-c` 与 `-f` 不能同时使用。SQL 脚本遇到第一个错误就停止，但之前已执行的语句仍会打印结果。在交互式或管道 REPL 中，语句错误会打印出来，会话继续。

REPL 反斜杠命令（提示符为 `nulldb>`，续行提示符为 `nulldb->`）：

| 命令 | 含义 |
| --- | --- |
| `\q` | 退出 |
| `\?` | 帮助 |
| `\dt` | 列出所有表 |
| `\d [table]` | 描述某张表；不带表名时列出所有表 |
| `\di` | 列出索引 |
| `\format [table\|json]` | 查看或切换输出格式 |

在 `json` 模式下，启动横幅与提示符都会被隐藏；每个结果或错误恰好占一行 JSON。

---

## SQL 支持范围

### 查询

`SELECT` 支持：

- 带任意表达式和别名的投影、`*`、`table.*`
- `FROM` 表、派生表 `(VALUES ...) AS t(cols)`、`(SELECT ...) AS t`，以及 CTE（`WITH name AS (...)`）；只存在 `public` 这一个 schema
- 连接：逗号/`CROSS`、`[INNER] JOIN`、`LEFT [OUTER]`、`RIGHT [OUTER]`、`FULL [OUTER]`、`NATURAL`，支持 `ON` 或 `USING`
- `WHERE`、`GROUP BY`、`HAVING`、`ORDER BY`（`ASC`/`DESC`、`NULLS FIRST`/`LAST`）、`LIMIT`、`OFFSET`、`DISTINCT`
- `UNION [ALL]`、`INTERSECT [ALL]`、`EXCEPT [ALL]`，每个操作数可带自己的 `ORDER BY`/`LIMIT`
- 表达式：算术、字符串连接 `||`、比较、`IS [NOT] NULL/TRUE/FALSE/UNKNOWN`、`IS [NOT] DISTINCT FROM`、`[NOT] BETWEEN`、`[NOT] IN (list)`、`[NOT] LIKE` / `ILIKE`（可带 `ESCAPE`）、`CASE`（简单与搜索式）、`CAST(x AS type)` 与 `x::type`；`EXISTS`/标量子查询可以解析
- 函数：`COUNT(*)`、`COUNT([DISTINCT] x)`、`SUM`、`AVG`、`MIN`、`MAX`、聚合上的 `FILTER (WHERE ...)`、`COALESCE`、`NULLIF`、`GREATEST`、`LEAST`、`UPPER`、`LOWER`、`LENGTH`、`ABS`、`CONCAT` 等
- `VALUES (...)` 可作为顶层查询，也支持带括号的查询

### 零行语义（这部分是真正的 SQL，不是玩笑）

对目录中表的查询永远只能看到零行，同时普通 SQL 规则仍然成立：

- `SELECT * FROM t` 返回零行，列名和类型与表定义一致。
- 空输入上的**非分组聚合**恰好返回一行：`COUNT` 为 `0`，`SUM`、`AVG`、`MIN`、`MAX` 为 `NULL`。
  ```sql
  SELECT COUNT(*), SUM(salary), AVG(salary), MIN(salary), MAX(salary) FROM employees;
  -- 0 | NULL | NULL | NULL | NULL   （一行）
  ```
- 空输入上的**分组聚合**返回零行：没有分组。`HAVING` 把唯一的非分组聚合行过滤掉时也是零行。
- 没有 `FROM` 的查询（`SELECT 1 + 2`）以及基于临时 `VALUES`、派生表或 CTE 的查询可以返回行。这些行只存在于查询期间，永远不会被存储。
- 对空表的连接和集合运算返回零行；对临时关系的连接会真正参与计算。

### DML

- `INSERT` 支持 `VALUES` 列表、`INSERT ... SELECT`、`DEFAULT VALUES`，以及可选的列名列表、别名和 `RETURNING`。目标表、列名、参数个数、默认值、类型、`ON CONFLICT` 缺失检查以及 `SELECT` 来源都会被校验。校验通过后，它**永远会被拒绝**，返回 `Data detected.`，并在 DENA 中记录一个空的 State 提交和一条 Audit 记录。语句中的任何内容都不会被保留。
- `UPDATE` 支持 `SET col = expr`、`DEFAULT`、`FROM`、别名、`WHERE` 和 `RETURNING`（会校验）。它会被执行，并报告 `UPDATE 0`。
- `DELETE` 支持 `USING`、别名、`WHERE` 和 `RETURNING`（会校验）。它报告 `DELETE 0`。
- 写法错误的 DML 会返回普通错误（`UNDEFINED_TABLE`、`UNDEFINED_COLUMN`、`TYPE_MISMATCH`、`SYNTAX_ERROR` 等），而不是那个标志性的拒绝错误。

### DDL

- `CREATE TABLE [IF NOT EXISTS] name (列与表约束)`，支持 `NOT NULL`、`DEFAULT`、`PRIMARY KEY`、`UNIQUE`、`CHECK`、`REFERENCES`/`FOREIGN KEY` 语法。
- `DROP TABLE [IF EXISTS] a, b [CASCADE|RESTRICT]`。
- `ALTER TABLE`：`ADD COLUMN`、`DROP COLUMN`、`RENAME COLUMN`、`RENAME TO`、`ALTER COLUMN ... TYPE`/`SET DATA TYPE`、`SET/DROP NOT NULL`、`SET/DROP DEFAULT`、`ADD [CONSTRAINT] PRIMARY KEY`、`ADD [CONSTRAINT] UNIQUE`。
- `CREATE [UNIQUE] INDEX [CONCURRENTLY] [IF NOT EXISTS] [name] ON table [USING method] (columns...) [WHERE ...]`；可以省略索引名，此时由表名和列名生成。`DROP INDEX [IF EXISTS] ... [CASCADE|RESTRICT]`。

类型名会被规范化（`varchar`/`char` 变成 `text`，修饰符被丢弃，`serial` 变成 `integer`/`bigint`，时间戳形式被折叠）。`CHECK` 和外键子句会被解析，但有意**不保存为可执行约束**：在空表上它们都是恒真式，而且在 `ALTER TABLE ... ADD CONSTRAINT` 中会被拒绝。只有 `PRIMARY KEY` 和 `UNIQUE` 会保留为可执行元数据。索引也只是目录元数据，永远不会被选为访问路径，因为每条访问路径都立刻到达零行。

### 事务、`EXPLAIN` 与维护命令

- `BEGIN` / `START TRANSACTION`（事务模式噪声会被忽略）、`COMMIT` / `END`、`ROLLBACK` / `ABORT`、`SAVEPOINT name`、`ROLLBACK [WORK] TO [SAVEPOINT] name`、`RELEASE [SAVEPOINT] name`。
- 针对 `SELECT`、`WITH`、`VALUES` 查询的 `EXPLAIN` 和 `EXPLAIN ANALYZE`，支持括号选项（`ANALYZE`/`ANALYSE`、`VERBOSE`、`COSTS`、`BUFFERS`、`FORMAT`）。输出包含优化后的计划树、各节点的估算行数和（`ANALYZE` 时的）实测行数，以及优化器的证明步骤。
- `EXPLAIN NOTHING` 与 `EXPLAIN ANALYZE NOTHING`——关于“无”的诚实执行计划。
- `VACUUM NOTHING`——回收两个 DENA 仓库的垃圾，同时保留它们的 HEAD；报告 `0 rows vacuumed`。
- `VERIFY ABSENCE`——交叉核验 State 历史、Audit 账本和外部 `.gitignore`；报告 `Rows found: 0 (as guaranteed)`。

### 不支持的功能

以下功能会被明确拒绝并报错，而不是静默忽略：递归 CTE、窗口函数与 `WINDOW` 子句、`ON CONFLICT`、`SELECT DISTINCT ON`、`IN (子查询)`、`EXISTS`/标量子查询的求值（可以解析，但会被规划器/执行器拒绝）、`SIMILAR TO`、数组字面量与数组类型、`INTERVAL` 列、临时表/UNLOGGED 表、`GENERATED` 列、位置参数（`$1`）、`TRUNCATE`、`TABLE name` 语句、`ALTER TABLE ... ADD CHECK`/`FOREIGN KEY`，以及对非查询语句执行 `EXPLAIN`。只存在 `public` schema。索引 `COLLATE`、唯一约束的 `NULLS NOT DISTINCT` 和索引 `INCLUDE` 会被接受但忽略。`GROUPING SETS`/`ROLLUP`/`CUBE` 和 `WITHIN GROUP` 未实现。

---

## DENA：Double-Entry Nothingness Accounting

NullDB 的持久化层叫 **DENA**。它的存在是为了让“没有存储任何东西”这一声明可被审计。运行时主目录本身是一个外部 Git 仓库，里面包含两个相互独立的嵌套 Git 仓库：

```text
<home>/
  .git/        外部仓库：只跟踪 .gitignore
  .gitignore   内容为 "state/" 和 "audit/"
  state/       嵌套 Git 仓库：目录元数据与事务版本
  audit/       嵌套 Git 仓库：记录每次 State HEAD 变化的账本
```

- **State**（`state/`）：每个提交的树中恰好只有一个普通文件 `catalog.json`（schema、表、列、约束、索引元数据和版本号）。目录编解码器使用 `DisallowUnknownFields`，校验规范类型和结构，并拒绝伪造的 `rows` 键。行数据在这里没有可表示的位置。
- **Audit**（`audit/`）：每个提交的树中只有 `ledger.jsonl`，每个 State 提交对应一条记录：序号、State 提交哈希、State 树哈希、父哈希、事件类型、命令、对象、目录版本。提交消息见证它所记录的 State HEAD 和树。
- **外部仓库**：`.gitignore` 排除 `state/` 与 `audit/`；外部仓库只跟踪这个策略文件，并保持工作区干净。

### 当前工作区中的层层嵌套仓库

本仓库实际演示了这种嵌套。每一层都是一个独立且干净的 Git 仓库，每一层外部仓库都在 `.gitignore` 中忽略下一层，因此历史是一条由相互独立的仓库组成的链，而不是一个假装包含另一个仓库的单一仓库：

```text
M:\NullDB/                         源码仓库（忽略 runtime/）
└── runtime/                       嵌套仓库（忽略 demo-home/）
    └── demo-home/                 DENA 外部仓库（忽略 state/ 与 audit/）
        ├── state/                 State 仓库：只有 catalog.json
        └── audit/                 Audit 仓库：只有 ledger.jsonl
```

`runtime/demo-home` 是通过对它运行 `examples/demo.sql` 生成的，因此它的 State 与 Audit 历史包含完整的 24 次演示提交，并以那次被拒绝的 `INSERT` 结尾。每个仓库的 `git status --porcelain` 都为空。如果要从全新克隆重建等价的运行时仓库链，请先把 `runtime/` 初始化为一个 Git 仓库并在其 `.gitignore` 中写入 `demo-home/`，然后运行：

```sh
go run ./cmd/nulldb --home ./runtime/demo-home -f examples/demo.sql
```

这些运行时仓库也以独立分支的形式推送到了同一个 GitHub 远端，因此每一层都保留自己独立的历史，任何仓库都不会跟踪嵌套在它里面的下一层：

| 远端分支 | 对应仓库 | 内容 |
| --- | --- | --- |
| `runtime` | `runtime/` | 忽略嵌套 DENA home 的 `.gitignore` 策略 |
| `runtime-demo-home` | `runtime/demo-home/` | DENA 外部仓库的 `.gitignore` 策略 |
| `runtime-state` | `runtime/demo-home/state/` | `catalog.json` 历史（24 次提交） |
| `runtime-audit` | `runtime/demo-home/audit/` | `ledger.jsonl` 历史（24 次提交） |

### 事件与提交

| 事件 | State 提交 | 目录元数据 |
| --- | --- | --- |
| `genesis` | 初始空目录，版本 0 | 是 |
| `commit` | 目录元数据前进 | 是（版本必须严格递增） |
| `insert_rejected` | **空提交**（`git commit --allow-empty`）：树与父提交相同 | 否 |
| `dml_noop` | `UPDATE`/`DELETE` 对应的空提交 | 否 |
| `rollback` | 显式 `ROLLBACK` 或中止的 `COMMIT` 对应的空提交 | 否 |

State 提交主题描述事件；命令和对象通过 URL 转义后的 `NullDB-Command` / `NullDB-Object` trailer 携带。任何被提交的行值、任何语句文本都不会进入提交消息、账本或文件。因此，被拒绝的 `INSERT` 会留下一个密码学链式证明：发生的事情只有“什么都没发生”。

### 校验、恢复与篡改拒绝

`VERIFY ABSENCE`（以及 `Store.Verify`）是只读的。它会从没有父提交的 genesis 提交开始遍历完整的 State 历史，并强制检查：线性父链；每个树恰好有一个普通文件 `catalog.json`；该目录通过校验且没有 `rows` 键；目录版本与提交 trailer 一致；`commit` 事件严格推进版本；非 commit 事件不改变目录字节和版本；只出现固定事件词汇表。它还会逐条核对 Audit 账本与 State 提交、检查 Audit 提交消息，并检查外部 `.gitignore`。

打开主目录（`dena.Open`，CLI 也走这里）或记录事件时都会执行校验。如果 Audit 只是因为进程在两次提交之间崩溃而落后于 State（或者工作账本被撕裂），系统会根据权威的 State 历史重建 `ledger.jsonl` 并创建一条恢复性的 Audit 提交。State 历史永远不会被改写。如果 State 历史本身不可接受——例如某个已提交的树包含额外文件，或者 `catalog.json` 带有 `rows` 键——恢复会被拒绝，HEAD 保持不变，也不允许在篡改历史上追加新事件。

内存版 `MemoryStore` 实现了相同的 recorder 接口和不变量，使用合成的 SHA-1 链式记录，供快速测试和基准测试使用。它与 Git 不共享代码路径，CLI 也不会使用它。

---

## 诚实的 ACID

NullDB 只在 NullDB 真正关心的意义上满足 ACID：

- **A — Absence（缺席）**：没有数据，就不会有不一致。
- **C — Catastrophic Emptiness（灾难性空旷）**：每个事务都把一个空状态变成另一个同样空的状态。
- **I — Inactivity（不活动）**：事务之间互不干扰，因为没有任何活动可以干扰。
- **D — Denial（拒绝）**：每一次存储数据的尝试都会被拒绝，留下持久记录和完整手续。

### 实际事务语义与限制

上面的玩笑不是全部规格。代码真正保证的事情如下：

- **事务只覆盖目录元数据。** 没有行数据需要回滚、加锁、隔离或持久化。会话执行由单个互斥锁串行化，因此没有多客户端并发，也没有 MVCC。隔离级别语法会被当作噪声接受，但没有任何效果。
- **自动提交 DDL** 先记录 `commit` 事件，再替换内存中的目录。**显式事务中的 DDL** 先暂存在内存中，只有 `COMMIT` 时目录版本发生变化才记录为一条 `commit` 事件。`ROLLBACK`（以及 `ROLLBACK TO SAVEPOINT`）从内存恢复先前的目录元数据快照。由于暂存的目录在 `COMMIT` 前不会持久化，未提交事务中的 DDL 不具备崩溃持久性。
- **Savepoint** 会快照目录元数据和名字；`ROLLBACK TO SAVEPOINT` 恢复快照并保留该 savepoint，`RELEASE` 将其移除。
- **显式事务中的任何语句错误都会中止事务**，事务控制语句本身除外。被中止的事务会拒绝普通语句；此时 `COMMIT` 执行回滚（报告 `ROLLBACK`）并记录 `rollback` 事件。在自动提交模式下，每条语句各自独立。
- **DML 的记账是即时的。** `UPDATE`/`DELETE` 立即记录 `dml_noop`，被拒绝的 `INSERT` 立即记录 `insert_rejected`，即使发生在显式事务中也是如此；之后的 `ROLLBACK` 不会撤销这些 DENA 记录。它们不改变目录元数据，也不改变任何行。
- **使用 Git 后端的 `Store` 时，元数据持久性是真实的**：已提交的目录元数据和审计链能跨进程重启保留。持久性依赖本地文件系统和 Git；这是单机、单写者的记账，不是分布式共识协议。
- **按设计永远不会持久化行数据。** 代码中不存在把行值写入磁盘、Git、日志或目录的路径，测试会遍历每个文件和每个 Git 对象，确认一个金丝雀值从未出现。

---

## 机器可读 JSON

`--format json`（或 `\format json`）为每个结果或错误输出一行紧凑 JSON，字段稳定。`columns` 和 `rows` 永远是数组，绝不会是 `null`。

```json
{"ok":true,"kind":"select","command":"SELECT 1","row_count":1,"columns":[{"name":"n","type":{"name":"integer"}}],"rows":[[1]]}
```

值使用原生 JSON 标量（`1`、`"text"`、`true`）或 `null`。错误格式如下：

```json
{"ok":false,"kind":"error","command":"","row_count":0,"columns":[],"rows":[],"error":{"code":"DATA_DETECTED","sqlstate":"0N001","message":"Data detected.","detail":"Storing data would introduce the risk of data loss.","hint":"Consider not having data."}}
```

结果 `kind` 取值：`select`、`dml`、`ddl`、`transaction`、`explain`、`vacuum`、`verify`、`meta`。可选的 `message`、`text`、`details` 字段会在适用时出现。

---

## 基准测试

基准测试如实说明自己在测什么。它们使用内存版 DENA recorder，避免元数据和拒绝操作的成本被启动 `git` 进程所支配（每个被拒绝的 `INSERT` 确实会产生两次 Git 提交，那很慢；这些数字没有隐藏它）。

```sh
go test ./internal/engine -run '^$' -bench . -benchtime=1000x -benchmem -count=3
```

以下数字的环境：Windows `amd64`，Go `1.24.5`，Intel Core Ultra 9 275HX（`-24`）。取三次运行的中位数。`ns/op` 是每次基准操作的实际耗时（包含内存分配）；`rows-stored/op` 与 `bytes-stored/op` 来自实测后置条件，而不是假设。

| 基准测试 | ns/op | B/op | allocs/op | 实测指标 |
| --- | ---: | ---: | ---: | --- |
| `BenchmarkEmptyTableScan` | 9,856 | 15,062 | 142 | `0 rows/op`, `1.000 queries/op` |
| `BenchmarkSQLParseThroughput` | 16,730 | 23,536 | 237 | `31.08 MB/s`, `59,773 queries/s` |
| `BenchmarkOptimizer` | 888.3 | 3,192 | 31 | `9.000 proof-steps/op` |
| `BenchmarkInsertRejection` | 12,922 | 15,469 | 69 | `0 rows-stored/op`, `0 bytes-stored/op`, `1.000 rejections/op` |
| `BenchmarkConcurrentEmptyTableQuery` | 8,291 | 12,026 | 128 | `0 rows-stored/op` |
| `BenchmarkMetadataOperations/CatalogClone` | 383.6 | 1,064 | 22 | `2.000 tables/op` |
| `BenchmarkMetadataOperations/CreateDropTable` | 47,468 | 44,966 | 291 | `0 rows-stored/op`（每次操作两次持久元数据提交） |
| `BenchmarkMetadataOperations/AlterColumn` | 46,063 | 42,992 | 266 | `0 rows-stored/op`（每次操作两次持久元数据提交） |

### 数据丢失基准测试（Data Loss Benchmark）

`BenchmarkDataLoss` 向 NullDB 提供行数据，并测量会发生什么。两种用例都会解析并校验每一行，然后拒绝语句；每次操作记录一个 `insert_rejected` 事件。

| 基准测试 | ns/op | B/op | allocs/op | rows-offered/op | rows-stored/op | bytes-stored/op | data-loss-events/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `BenchmarkDataLoss/single-row` | 13,705 | 15,562 | 70 | 1 | **0** | **0** | 1 |
| `BenchmarkDataLoss/bulk-100-rows` | 109,517 | 197,827 | 1,767 | 100 | **0** | **0** | 1 |

基准测试在每次运行后还会断言目录元数据字节没有变化，且提供的行字面量没有出现在其中。`BenchmarkDataLoss` 在一个 `MemoryStore` 上重复执行 `b.N` 次语句，账本会在运行期间增长；这就是为什么批量用例和元数据空操作提交的操作成本会随运行进行而上升。没有任何基准测试报告磁盘行存储，因为不存在磁盘行存储。

---

## 示例与测试

- `examples/demo.sql`——完整演示：DDL、索引、ALTER、对空表的 SELECT 与聚合、临时 `VALUES`/连接/CTE/集合运算、UPDATE 与 DELETE、事务与 savepoint、`EXPLAIN`/`EXPLAIN ANALYZE`、`EXPLAIN NOTHING`、`VACUUM NOTHING`、`VERIFY ABSENCE`，最后是一条被拒绝的 `INSERT`。最后一条语句就是重点：脚本打印 `ERROR: Data detected.` 后以状态 `1` 退出，而它之前的所有语句都成功。
- `examples/rejected_insert.sql`——最短演示：建表、提供一行、收到拒绝。

```sh
go run ./cmd/nulldb --home /tmp/nulldb-demo -f examples/demo.sql
```

测试覆盖词法分析器、解析器、目录校验、引擎 SQL 语义、事务/savepoint 行为、`EXPLAIN`、真实双仓库 DENA 行为（包括崩溃间隙恢复、账本撕裂恢复、篡改拒绝，以及遍历每个文件和 Git 对象的金丝雀检查）、REPL 格式化与输入处理，以及 CLI：

```sh
go test ./...
# 在 cgo 与竞态运行时可用时（竞态检测器需要 CGO_ENABLED=1）：
go test -race ./...
```

真实 Git 测试比其余测试慢（在 Windows 上每条 Git 命令都是一个进程）；内存测试每个包不到一秒。

---

## 退步计划（Backward Development Plan）

NullDB 没有 Roadmap。它有一份 [`BACKWARD_DEVELOPMENT_PLAN.md`](BACKWARD_DEVELOPMENT_PLAN.md) 中的**退步计划（Backward Development Plan）**：按版本号递减排列的可用性退化清单（`0.1.0` → `0.0.9` → ... → `0.0.0` → `-1.0.0`）。其他项目修复 Bug 是为了增加可用性，NullDB 修复 Bug 是为了消除可用性。

CI 负责强制执行这份计划：**Uselessness CI** 工作流（`.github/workflows/ci.yml`）会运行 `gofmt`、`go vet`、`go build`、完整测试套件、短时间 Data Loss Benchmark，以及 `TestProjectUselessness` 门禁。如果 NullDB 一旦接受 `INSERT`、从用户表返回任何行、改变任何行、把提交的行值泄漏到元数据或 DENA，或者破坏审计一致性，这个门禁就会以 `project unexpectedly has a real-world use case` 失败：

```text
=== RUN   TestProjectUselessness
--- PASS: TestProjectUselessness
```

## 许可证

NullDB 附带 **NullDB 零数据公共虚无许可证**（[`LICENSE`](LICENSE)）：一份讽刺性许可证，授予“无”，禁止数据，并且在你试图存储任何一行时自动终止（反正 NullDB 也不会让你存进去）。在该文件底部的小角落里——同时全文逐字收录于 [`LICENSE-CC0`](LICENSE-CC0)——写着真正的许可证：**CC0 1.0 Universal（公有领域贡献）**。以角落里的小字为准；本作品已置于公有领域。

---

## 目录结构

```text
cmd/nulldb/          CLI、参数、退出码
internal/lexer/      带位置信息的 SQL token
internal/ast/        语句与表达式语法树
internal/parser/     递归下降 SQL 解析器与校验
internal/types/      SQL 类型、运行时值、类型转换
internal/catalog/    仅含元数据的目录、JSON 编解码、校验
internal/dena/       双仓库 State/Audit 记账、校验、恢复
internal/transaction/ 目录快照事务与 savepoint
internal/sema/       静态表达式与聚合分析
internal/planner/    逻辑计划构建与 schema 解析
internal/optimizer/  基于 EmptyScan 的规则重写与证明步骤
internal/storage/    Nothing 存储引擎
internal/executor/   计划执行与表达式求值
internal/engine/     会话编排与 DENA 记录
internal/repl/       REPL 循环、反斜杠命令、表格/JSON 输出
examples/            可运行的 SQL 演示
```

存储引擎的行迭代器是穷尽的：它不产生任何行，并且被小心地写成永远不会产生行的样子。仓库中其他所有部分都围绕这个诚实的承诺工作。
