-- The shortest NullDB demonstration: create a table, try to put a row in it.
--
-- Run:  nulldb --home /tmp/nulldb-reject-home -f examples/rejected_insert.sql
--
-- Expected: the CREATE TABLE succeeds, then the INSERT is validated and
-- refused with "Data detected." The script exits with status 1.
CREATE TABLE users (
    id integer PRIMARY KEY,
    name text NOT NULL,
    email text UNIQUE
);

INSERT INTO users (id, name, email)
VALUES (1, 'Ada Lovelace', 'ada@example.invalid');
