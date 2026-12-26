-- NullDB demo: a tour of everything the zero-row relational database does.
--
-- Every statement here is real SQL that is lexed, parsed, validated, planned,
-- optimized, and executed by NullDB. The catalog metadata is committed to
-- DENA State and witnessed in DENA Audit. User tables remain empty.
--
-- The final statement deliberately offers one row to the database. NullDB
-- refuses it with "Data detected." and this script therefore exits with status
-- 1 and prints the refusal. Statements before it all succeed.
--
-- Run:  nulldb --home /tmp/nulldb-demo-home -f examples/demo.sql

-- ---------------------------------------------------------------------------
-- 1. DDL: tables, keys, defaults, indexes, ALTER, DROP
-- ---------------------------------------------------------------------------
CREATE TABLE departments (
    id integer PRIMARY KEY,
    name text NOT NULL UNIQUE,
    budget numeric DEFAULT 0,
    created_at timestamp
);

CREATE TABLE employees (
    id integer PRIMARY KEY,
    name text NOT NULL,
    email varchar(255) UNIQUE,
    dept_id integer REFERENCES departments(id),
    salary numeric CHECK (salary >= 0),
    active boolean DEFAULT true
);

-- A named btree index, an unnamed index (NullDB generates the name), and a
-- unique index on the same table. All of them cover zero rows.
CREATE INDEX idx_employees_dept ON employees (dept_id);
CREATE INDEX ON employees (name);
CREATE UNIQUE INDEX idx_employees_email ON employees (email);

-- ALTER TABLE across its supported actions.
ALTER TABLE employees ADD COLUMN note text;
ALTER TABLE employees ALTER COLUMN note SET DEFAULT 'none';
ALTER TABLE employees ALTER COLUMN note SET NOT NULL;
ALTER TABLE employees ALTER COLUMN note DROP NOT NULL;
ALTER TABLE employees ALTER COLUMN note DROP DEFAULT;
ALTER TABLE employees RENAME COLUMN note TO notes;
ALTER TABLE employees ALTER COLUMN salary TYPE double precision;
ALTER TABLE employees RENAME TO staff;
ALTER TABLE staff RENAME TO employees;
ALTER TABLE employees DROP COLUMN notes;

-- IF EXISTS / IF NOT EXISTS are honest no-ops where appropriate.
CREATE TABLE IF NOT EXISTS departments (id integer);
CREATE TABLE scratch (id integer, body text);
DROP TABLE IF EXISTS scratch;
DROP INDEX IF EXISTS idx_employees_email;
DROP INDEX IF EXISTS does_not_exist;

-- ---------------------------------------------------------------------------
-- 2. SELECT from empty catalog tables: zero rows, honest aggregates
-- ---------------------------------------------------------------------------
SELECT * FROM departments;

SELECT id, name, salary FROM employees ORDER BY salary DESC NULLS LAST, id LIMIT 10;

-- Ungrouped aggregate over empty input: exactly one row, COUNT = 0, others NULL.
SELECT COUNT(*) AS headcount,
       COUNT(salary) AS paid_employees,
       SUM(salary) AS payroll,
       AVG(salary) AS average_salary,
       MIN(salary) AS minimum_salary,
       MAX(salary) AS maximum_salary
FROM employees;

-- Grouped aggregate over empty input: zero groups, therefore zero rows.
SELECT dept_id, COUNT(*) AS headcount, AVG(salary) AS average_salary
FROM employees
GROUP BY dept_id
HAVING COUNT(*) > 0
ORDER BY dept_id;

-- Joins over empty tables are still validated and planned.
SELECT e.name AS employee, d.name AS department
FROM employees e
LEFT JOIN departments d ON e.dept_id = d.id
WHERE e.active = true AND d.budget > 1000
ORDER BY employee;

-- ---------------------------------------------------------------------------
-- 3. Transient rows: VALUES, derived tables, joins, CTEs, set operations
-- ---------------------------------------------------------------------------
SELECT * FROM (VALUES (1, 'ada', 98), (2, 'grace', 95), (3, 'linus', 91))
    AS scores(id, name, score)
ORDER BY score DESC;

-- Joining two transient relations really evaluates.
SELECT s.name, b.label
FROM (VALUES (1, 'ada'), (2, 'grace'), (3, 'linus')) AS s(id, name)
JOIN (VALUES (2, 'distributed'), (3, 'kernel')) AS b(id, label) ON s.id = b.id
ORDER BY s.name;

-- A CTE over transient rows, grouped, filtered with HAVING, ordered, limited.
WITH sales(person, region, amount) AS (
    VALUES ('ada', 'north', 10), ('ada', 'north', 25), ('grace', 'south', 40), ('grace', 'north', 5)
)
SELECT person, SUM(amount) AS total, COUNT(*) AS entries
FROM sales
GROUP BY person
HAVING SUM(amount) > 10
ORDER BY total DESC
LIMIT 5;

-- Set operations: UNION (deduplicating), UNION ALL, INTERSECT, EXCEPT.
SELECT 1 AS x UNION SELECT 2 UNION SELECT 2 ORDER BY x;
SELECT 1 AS x UNION ALL SELECT 1;
SELECT 1 AS x INTERSECT SELECT 1;
SELECT 1 AS x EXCEPT SELECT 1;

-- Expressions, CASE, casts, NULL logic, LIKE, BETWEEN, IN, COALESCE.
SELECT 1 + 2 * 3 AS arithmetic,
       'Null' || 'DB' AS concatenated,
       CAST('42' AS integer) AS casted,
       CASE WHEN 2 > 1 THEN 'yes' ELSE 'no' END AS case_result,
       NULL IS NULL AS null_test,
       5 BETWEEN 1 AND 10 AS between_test,
       'nulldb' LIKE 'null%' AS like_test,
       COALESCE(NULL, 'fallback') AS coalesced,
       upper('loud') AS shouted;

-- ---------------------------------------------------------------------------
-- 4. DML on empty tables: validated, executed, zero rows affected
-- ---------------------------------------------------------------------------
UPDATE employees SET salary = salary * 1.10 WHERE dept_id = 1;

UPDATE employees e
SET name = v.replacement
FROM (VALUES (1, 'Ada')) AS v(id, replacement)
WHERE e.id = v.id AND e.active = true;

DELETE FROM employees WHERE active = false;

-- DML statements in a script with no data to change still return a result.
SELECT 'Still zero rows.' AS status, COUNT(*) AS rows_in_employees FROM employees;

-- ---------------------------------------------------------------------------
-- 5. Transactions and savepoints over catalog metadata
-- ---------------------------------------------------------------------------
BEGIN;
CREATE TABLE audit_log (id integer PRIMARY KEY, message text NOT NULL);
SAVEPOINT before_discard;
CREATE TABLE discarded (id integer);
ROLLBACK TO SAVEPOINT before_discard;
CREATE TABLE kept (id integer);
RELEASE SAVEPOINT before_discard;
COMMIT;

-- A transaction that rolls back leaves no metadata behind.
BEGIN;
DROP TABLE kept;
ROLLBACK;

SELECT 'kept' AS table_name, COUNT(*) AS row_count FROM kept;

-- ---------------------------------------------------------------------------
-- 6. EXPLAIN, EXPLAIN ANALYZE, EXPLAIN NOTHING
-- ---------------------------------------------------------------------------
EXPLAIN SELECT * FROM employees WHERE dept_id = 1 ORDER BY salary DESC LIMIT 5;
EXPLAIN SELECT COUNT(*) FROM employees;
EXPLAIN ANALYZE SELECT dept_id, COUNT(*) FROM employees GROUP BY dept_id;
EXPLAIN NOTHING;
EXPLAIN ANALYZE NOTHING;

-- ---------------------------------------------------------------------------
-- 7. Maintenance: VACUUM NOTHING and VERIFY ABSENCE
-- ---------------------------------------------------------------------------
VACUUM NOTHING;
VERIFY ABSENCE;

-- ---------------------------------------------------------------------------
-- 8. The defining moment: offering row data
-- ---------------------------------------------------------------------------
-- Everything above succeeds. This INSERT is parsed and fully validated, then
-- refused. DENA records an empty State commit and an Audit entry proving that
-- nothing was stored. The script exits 1 here, by design.
INSERT INTO employees (id, name, email, dept_id, salary)
VALUES (1, 'Ada Lovelace', 'ada@example.invalid', 1, 100);
