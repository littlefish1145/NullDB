package parser

import (
	"reflect"
	"strings"
	"testing"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/lexer"
)

func mustParse(t *testing.T, sql string) ast.Stmt {
	t.Helper()
	stmt, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	if stmt == nil {
		t.Fatalf("Parse(%q) returned a nil statement", sql)
	}
	return stmt
}

func mustParseScript(t *testing.T, sql string) []ast.Stmt {
	t.Helper()
	stmts, err := ParseScript(sql)
	if err != nil {
		t.Fatalf("ParseScript(%q): %v", sql, err)
	}
	return stmts
}

func eqFold(a, b string) bool { return strings.EqualFold(a, b) }

func wantParseError(t *testing.T, sql, code, substr string) {
	t.Helper()
	stmt, err := Parse(sql)
	if err == nil {
		t.Fatalf("Parse(%q) unexpectedly succeeded: %#v", sql, stmt)
	}
	e := errs.As(err)
	if code != "" && e.Code != code {
		t.Fatalf("Parse(%q) code = %s, want %s (message: %s)", sql, e.Code, code, e.Message)
	}
	if substr != "" && !strings.Contains(strings.ToLower(e.Message), strings.ToLower(substr)) {
		t.Fatalf("Parse(%q) message = %q, want substring %q", sql, e.Message, substr)
	}
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

func TestParseSelectFullClauseSet(t *testing.T) {
	sql := `WITH recent(id, amt) AS (
		SELECT id, amount FROM orders WHERE created_at >= '2024-01-01'
	)
	SELECT DISTINCT o.id, COALESCE(o.amount, 0) AS amt,
	       COUNT(*) FILTER (WHERE o.amount > 10) AS big
	FROM orders o LEFT JOIN customers c ON o.customer_id = c.id
	WHERE o.id IN (1, 2, 3) AND c.name LIKE 'A%'
	GROUP BY o.id, o.amount
	HAVING COUNT(*) > 0
	ORDER BY amt DESC NULLS LAST, o.id ASC NULLS FIRST
	LIMIT 10 OFFSET 5`
	stmt := mustParse(t, sql)
	sel, ok := stmt.(*ast.SelectStmt)
	if !ok {
		t.Fatalf("statement type = %T, want *ast.SelectStmt", stmt)
	}
	if len(sel.With) != 1 {
		t.Fatalf("WITH count = %d, want 1", len(sel.With))
	}
	cte := sel.With[0]
	if cte.Name != "recent" || !reflect.DeepEqual(cte.Columns, []string{"id", "amt"}) || cte.Query == nil {
		t.Fatalf("CTE = %+v", cte)
	}
	if len(cte.Query.OrderBy) != 0 || cte.Query.Body == nil {
		t.Fatalf("CTE query = %+v", cte.Query)
	}

	core, ok := sel.Body.(*ast.SelectCore)
	if !ok {
		t.Fatalf("body type = %T, want *ast.SelectCore", sel.Body)
	}
	if !core.Distinct {
		t.Fatal("DISTINCT was not recorded")
	}
	if len(core.Targets) != 3 {
		t.Fatalf("targets = %d, want 3", len(core.Targets))
	}
	if core.Targets[0].Star || core.Targets[0].Alias != "" {
		t.Fatalf("target 0 = %+v", core.Targets[0])
	}
	if cr, ok := core.Targets[0].Expr.(*ast.ColumnRef); !ok || cr.Table != "o" || cr.Name != "id" {
		t.Fatalf("target 0 expr = %#v, want o.id", core.Targets[0].Expr)
	}
	if core.Targets[1].Alias != "amt" {
		t.Fatalf("target 1 alias = %q, want amt", core.Targets[1].Alias)
	}
	if _, ok := core.Targets[1].Expr.(*ast.FuncCall); !ok {
		t.Fatalf("target 1 expr = %T, want FuncCall", core.Targets[1].Expr)
	}
	big, ok := core.Targets[2].Expr.(*ast.FuncCall)
	if !ok {
		t.Fatalf("target 2 expr = %T, want FuncCall", core.Targets[2].Expr)
	}
	if !eqFold(big.Name, "count") || !big.Star || big.Filter == nil || core.Targets[2].Alias != "big" {
		t.Fatalf("FILTER aggregate = %+v alias=%q", big, core.Targets[2].Alias)
	}

	if len(core.From) != 1 {
		t.Fatalf("FROM items = %d, want 1 join", len(core.From))
	}
	join, ok := core.From[0].(*ast.JoinRef)
	if !ok {
		t.Fatalf("FROM item = %T, want *ast.JoinRef", core.From[0])
	}
	if join.Type != ast.JoinLeft || join.Natural {
		t.Fatalf("join type/natural = %q/%v, want left/false", join.Type, join.Natural)
	}
	left, ok := join.Left.(*ast.TableRef)
	if !ok || left.Name.Name != "orders" || left.Alias != "o" {
		t.Fatalf("join left = %#v", join.Left)
	}
	right, ok := join.Right.(*ast.TableRef)
	if !ok || right.Name.Name != "customers" || right.Alias != "c" {
		t.Fatalf("join right = %#v", join.Right)
	}
	if join.On == nil {
		t.Fatal("join ON predicate missing")
	}

	if core.Where == nil {
		t.Fatal("WHERE missing")
	}
	wb, ok := core.Where.(*ast.BinaryExpr)
	if !ok || wb.Op != "and" && !eqFold(wb.Op, "and") {
		t.Fatalf("WHERE root = %#v", core.Where)
	}
	if len(core.GroupBy) != 2 {
		t.Fatalf("GROUP BY items = %d, want 2", len(core.GroupBy))
	}
	if core.Having == nil {
		t.Fatal("HAVING missing")
	}

	if len(sel.OrderBy) != 2 {
		t.Fatalf("ORDER BY items = %d, want 2", len(sel.OrderBy))
	}
	first := sel.OrderBy[0]
	if !first.Desc || first.NullsFirst == nil || *first.NullsFirst {
		t.Fatalf("ORDER BY first = %+v, want DESC NULLS LAST", first)
	}
	if cr, ok := first.Expr.(*ast.ColumnRef); !ok || cr.Name != "amt" {
		t.Fatalf("ORDER BY first expr = %#v, want amt", first.Expr)
	}
	second := sel.OrderBy[1]
	if second.Desc || second.NullsFirst == nil || !*second.NullsFirst {
		t.Fatalf("ORDER BY second = %+v, want ASC NULLS FIRST", second)
	}
	if sel.Limit == nil || sel.Offset == nil {
		t.Fatalf("LIMIT/OFFSET = %v/%v, want both present", sel.Limit, sel.Offset)
	}
}

func TestParseQueryBodiesAndAliases(t *testing.T) {
	// VALUES with two rows.
	sel := mustParse(t, `VALUES (1, 'a'), (2, 'b')`).(*ast.SelectStmt)
	vb, ok := sel.Body.(*ast.ValuesBody)
	if !ok || len(vb.Rows) != 2 || len(vb.Rows[0]) != 2 || len(vb.Rows[1]) != 2 {
		t.Fatalf("VALUES body = %#v", sel.Body)
	}

	// Set operations and modifiers.
	for _, tc := range []struct {
		sql string
		op  string
		all bool
	}{
		{`SELECT 1 UNION SELECT 2`, "UNION", false},
		{`SELECT 1 UNION ALL SELECT 2`, "UNION", true},
		{`SELECT 1 INTERSECT SELECT 2`, "INTERSECT", false},
		{`SELECT 1 INTERSECT ALL SELECT 2`, "INTERSECT", true},
		{`SELECT 1 EXCEPT SELECT 2`, "EXCEPT", false},
		{`SELECT 1 EXCEPT ALL SELECT 2`, "EXCEPT", true},
	} {
		s := mustParse(t, tc.sql).(*ast.SelectStmt)
		op, ok := s.Body.(*ast.SetOpBody)
		if !ok {
			t.Fatalf("%s: body = %T, want *ast.SetOpBody", tc.sql, s.Body)
		}
		if !eqFold(op.Op, tc.op) || op.All != tc.all || op.Left == nil || op.Right == nil {
			t.Fatalf("%s: set op = %+v", tc.sql, op)
		}
	}

	// Parenthesised set operand with its own ORDER BY/LIMIT.
	s := mustParse(t, `(SELECT 1 ORDER BY 1 LIMIT 1) UNION (SELECT 2)`).(*ast.SelectStmt)
	op, ok := s.Body.(*ast.SetOpBody)
	if !ok {
		t.Fatalf("parenthesised set op body = %T", s.Body)
	}
	left, ok := op.Left.(*ast.SelectStmt)
	if !ok || left.Limit == nil || len(left.OrderBy) != 1 {
		t.Fatalf("left parenthesised operand = %#v", op.Left)
	}

	// Aliases and derived-table column aliases.
	sel = mustParse(t, `SELECT * FROM (VALUES (1, 'a')) AS v(id, name)`).(*ast.SelectStmt)
	core := sel.Body.(*ast.SelectCore)
	sub, ok := core.From[0].(*ast.SubqueryRef)
	if !ok || sub.Alias != "v" || !reflect.DeepEqual(sub.ColAliases, []string{"id", "name"}) || sub.Query == nil {
		t.Fatalf("derived table = %#v", core.From[0])
	}
	item := core.Targets[0]
	if !item.Star || item.StarTable != "" {
		t.Fatalf("star target = %+v", item)
	}

	// Qualified star.
	sel = mustParse(t, `SELECT u.* FROM users u`).(*ast.SelectStmt)
	core = sel.Body.(*ast.SelectCore)
	item = core.Targets[0]
	if !item.Star || item.StarTable != "u" {
		t.Fatalf("qualified star target = %+v", item)
	}
	ref := core.From[0].(*ast.TableRef)
	if ref.Name.Name != "users" || ref.Alias != "u" {
		t.Fatalf("table ref = %+v", ref)
	}

	// Join spellings: comma, INNER, CROSS, NATURAL, USING, RIGHT/FULL.
	joins := []struct {
		sql       string
		ty        string
		natural   bool
		using     []string
		hasOn     bool
		wantItems int
	}{
		{`SELECT * FROM a, b`, "", false, nil, false, 2},
		{`SELECT * FROM a JOIN b ON a.id = b.id`, ast.JoinInner, false, nil, true, 1},
		{`SELECT * FROM a INNER JOIN b ON a.id = b.id`, ast.JoinInner, false, nil, true, 1},
		{`SELECT * FROM a CROSS JOIN b`, ast.JoinCross, false, nil, false, 1},
		{`SELECT * FROM a NATURAL JOIN b`, ast.JoinInner, true, nil, false, 1},
		{`SELECT * FROM a LEFT OUTER JOIN b USING (id, k)`, ast.JoinLeft, false, []string{"id", "k"}, false, 1},
		{`SELECT * FROM a RIGHT JOIN b ON true`, ast.JoinRight, false, nil, true, 1},
		{`SELECT * FROM a FULL OUTER JOIN b ON true`, ast.JoinFull, false, nil, true, 1},
	}
	for _, tc := range joins {
		sel := mustParse(t, tc.sql).(*ast.SelectStmt)
		core := sel.Body.(*ast.SelectCore)
		if len(core.From) != tc.wantItems {
			t.Fatalf("%s: FROM items = %d, want %d", tc.sql, len(core.From), tc.wantItems)
		}
		if tc.wantItems == 2 {
			if _, ok := core.From[1].(*ast.TableRef); !ok {
				t.Fatalf("%s: second FROM item = %T", tc.sql, core.From[1])
			}
			continue
		}
		j, ok := core.From[0].(*ast.JoinRef)
		if !ok {
			t.Fatalf("%s: FROM item = %T, want join", tc.sql, core.From[0])
		}
		if !eqFold(j.Type, tc.ty) || j.Natural != tc.natural || (j.On != nil) != tc.hasOn || !reflect.DeepEqual(j.Using, tc.using) {
			t.Fatalf("%s: join = %+v", tc.sql, j)
		}
	}
}

func TestParseExpressionForms(t *testing.T) {
	sql := `SELECT -1, NOT true, 1 + 2 * 3, 'a' || 'b', 1 = 2, 1 <> 2,
		NULL IS NOT NULL, 2 BETWEEN 1 AND 3, 4 NOT IN (1, 2),
		'abc' NOT LIKE 'a%' ESCAPE '\', '5'::int, CAST('6' AS bigint),
		CASE WHEN true THEN 1 ELSE 2 END, CASE 1 WHEN 1 THEN 'a' END,
		count(DISTINCT x), upper('a'), EXISTS (SELECT 1), (SELECT 1)`
	sel := mustParse(t, sql).(*ast.SelectStmt)
	core := sel.Body.(*ast.SelectCore)
	exprs := make([]ast.Expr, len(core.Targets))
	for i, it := range core.Targets {
		exprs[i] = it.Expr
	}
	if len(exprs) != 18 {
		t.Fatalf("targets = %d, want 18", len(exprs))
	}

	if u, ok := exprs[0].(*ast.UnaryExpr); !ok || u.Op != "-" {
		t.Fatalf("unary minus = %#v", exprs[0])
	}
	if u, ok := exprs[1].(*ast.UnaryExpr); !ok || !eqFold(u.Op, "not") {
		t.Fatalf("NOT = %#v", exprs[1])
	}
	// Multiplication binds tighter than addition.
	add, ok := exprs[2].(*ast.BinaryExpr)
	if !ok || add.Op != "+" {
		t.Fatalf("addition = %#v", exprs[2])
	}
	if mul, ok := add.Right.(*ast.BinaryExpr); !ok || mul.Op != "*" {
		t.Fatalf("multiplication = %#v (right of +)", add.Right)
	}
	if b, ok := exprs[3].(*ast.BinaryExpr); !ok || b.Op != "||" {
		t.Fatalf("concatenation = %#v", exprs[3])
	}
	if b, ok := exprs[4].(*ast.BinaryExpr); !ok || b.Op != "=" {
		t.Fatalf("equality = %#v", exprs[4])
	}
	if b, ok := exprs[5].(*ast.BinaryExpr); !ok || b.Op != "<>" {
		t.Fatalf("inequality = %#v", exprs[5])
	}
	if is, ok := exprs[6].(*ast.IsExpr); !ok || !is.Not || !eqFold(is.Test, "null") || is.Expr == nil {
		t.Fatalf("IS NOT NULL = %#v", exprs[6])
	}
	if bt, ok := exprs[7].(*ast.BetweenExpr); !ok || bt.Not || bt.Low == nil || bt.High == nil {
		t.Fatalf("BETWEEN = %#v", exprs[7])
	}
	if in, ok := exprs[8].(*ast.InExpr); !ok || !in.Not || len(in.List) != 2 {
		t.Fatalf("NOT IN = %#v", exprs[8])
	}
	if lk, ok := exprs[9].(*ast.LikeExpr); !ok || !lk.Not || lk.ILike || lk.Escape == nil {
		t.Fatalf("NOT LIKE ... ESCAPE = %#v", exprs[9])
	}
	if c, ok := exprs[10].(*ast.CastExpr); !ok || c.Type.Name != "integer" {
		t.Fatalf("::int cast = %#v", exprs[10])
	}
	if c, ok := exprs[11].(*ast.CastExpr); !ok || c.Type.Name != "bigint" {
		t.Fatalf("CAST AS bigint = %#v", exprs[11])
	}
	ce, ok := exprs[12].(*ast.CaseExpr)
	if !ok || ce.Operand != nil || len(ce.Whens) != 1 || ce.Else == nil {
		t.Fatalf("searched CASE = %#v", exprs[12])
	}
	if ce, ok := exprs[13].(*ast.CaseExpr); !ok || ce.Operand == nil || len(ce.Whens) != 1 || ce.Else != nil {
		t.Fatalf("simple CASE = %#v", exprs[13])
	}
	fc, ok := exprs[14].(*ast.FuncCall)
	if !ok || !eqFold(fc.Name, "count") || !fc.Distinct || len(fc.Args) != 1 {
		t.Fatalf("count(DISTINCT x) = %#v", exprs[14])
	}
	if fc, ok := exprs[15].(*ast.FuncCall); !ok || !eqFold(fc.Name, "upper") || len(fc.Args) != 1 {
		t.Fatalf("upper() = %#v", exprs[15])
	}
	if ex, ok := exprs[16].(*ast.ExistsExpr); !ok || ex.Query == nil || ex.Not {
		t.Fatalf("EXISTS = %#v", exprs[16])
	}
	if sq, ok := exprs[17].(*ast.SubqueryExpr); !ok || sq.Query == nil {
		t.Fatalf("scalar subquery = %#v", exprs[17])
	}

	// Operator precedence: AND binds tighter than OR; NOT binds tighter than AND.
	sel = mustParse(t, `SELECT true OR false AND NOT true`).(*ast.SelectStmt)
	or, ok := sel.Body.(*ast.SelectCore).Targets[0].Expr.(*ast.BinaryExpr)
	if !ok || !eqFold(or.Op, "or") {
		t.Fatalf("OR root = %#v", sel.Body.(*ast.SelectCore).Targets[0].Expr)
	}
	and, ok := or.Right.(*ast.BinaryExpr)
	if !ok || !eqFold(and.Op, "and") {
		t.Fatalf("AND right of OR = %#v", or.Right)
	}
	if _, ok := and.Right.(*ast.UnaryExpr); !ok {
		t.Fatalf("NOT right of AND = %#v", and.Right)
	}

	// COUNT(*), DISTINCT ON, and all aggregate spellings parse.
	for _, q := range []string{
		`SELECT COUNT(*) FROM t`,
		`SELECT COUNT(DISTINCT x), SUM(x), AVG(x), MIN(x), MAX(x) FROM t`,
		`SELECT DISTINCT ON (a, b) a, b, c FROM t ORDER BY a, b`,
		`SELECT a, COUNT(*) FROM t GROUP BY a HAVING COUNT(*) FILTER (WHERE a > 0) > 1`,
	} {
		if _, err := Parse(q); err != nil {
			t.Fatalf("Parse(%q): %v", q, err)
		}
	}
}

// ---------------------------------------------------------------------------
// DML
// ---------------------------------------------------------------------------

func TestParseInsertForms(t *testing.T) {
	// VALUES with column list and RETURNING.
	ins := mustParse(t, `INSERT INTO public.users (id, name) VALUES (1, 'a'), (2, 'b') RETURNING id, name AS n`).(*ast.InsertStmt)
	if ins.Table.Schema != "public" || ins.Table.Name != "users" || !reflect.DeepEqual(ins.Columns, []string{"id", "name"}) {
		t.Fatalf("INSERT target = %+v cols=%v", ins.Table, ins.Columns)
	}
	vs, ok := ins.Source.(*ast.ValuesSource)
	if !ok || len(vs.Rows) != 2 || len(vs.Rows[0]) != 2 || len(vs.Rows[1]) != 2 {
		t.Fatalf("INSERT VALUES source = %#v", ins.Source)
	}
	if len(ins.Returning) != 2 || ins.Returning[1].Alias != "n" {
		t.Fatalf("RETURNING = %+v", ins.Returning)
	}

	// INSERT ... SELECT.
	ins = mustParse(t, `INSERT INTO users SELECT * FROM staging WHERE id > 0`).(*ast.InsertStmt)
	qs, ok := ins.Source.(*ast.QuerySource)
	if !ok || qs.Query == nil || len(ins.Columns) != 0 {
		t.Fatalf("INSERT SELECT source = %#v cols=%v", ins.Source, ins.Columns)
	}

	// INSERT ... DEFAULT VALUES.
	ins = mustParse(t, `INSERT INTO users DEFAULT VALUES`).(*ast.InsertStmt)
	if _, ok := ins.Source.(*ast.DefaultValuesSource); !ok {
		t.Fatalf("DEFAULT VALUES source = %T", ins.Source)
	}
	if len(ins.Columns) != 0 || len(ins.Returning) != 0 {
		t.Fatalf("DEFAULT VALUES extra fields = %+v", ins)
	}

	// INSERT ... AS alias.
	ins = mustParse(t, `INSERT INTO users AS u (id) VALUES (1)`).(*ast.InsertStmt)
	if ins.Table.Name != "users" || len(ins.Columns) != 1 {
		t.Fatalf("INSERT AS alias = %+v", ins)
	}
}

func TestParseUpdateForms(t *testing.T) {
	u := mustParse(t, `UPDATE users u
		SET name = 'changed', note = DEFAULT,
		    score = score + 1
		FROM (VALUES (1, 'x')) AS v(id, tag)
		WHERE u.id = v.id AND u.name IS NOT NULL
		RETURNING u.id, v.tag AS tag`).(*ast.UpdateStmt)
	if u.Table.Name != "users" || u.Alias != "u" {
		t.Fatalf("UPDATE target = %+v alias=%q", u.Table, u.Alias)
	}
	if len(u.Assignments) != 3 {
		t.Fatalf("assignments = %d, want 3", len(u.Assignments))
	}
	if u.Assignments[0].Column != "name" || u.Assignments[1].Column != "note" || u.Assignments[2].Column != "score" {
		t.Fatalf("assignment columns = %+v", u.Assignments)
	}
	if _, ok := u.Assignments[1].Value.(*ast.DefaultExpr); !ok {
		t.Fatalf("DEFAULT assignment value = %T", u.Assignments[1].Value)
	}
	if len(u.From) != 1 || u.Where == nil || len(u.Returning) != 2 || u.Returning[1].Alias != "tag" {
		t.Fatalf("UPDATE clauses = %+v", u)
	}

	// Multiple comma-separated FROM items.
	u = mustParse(t, `UPDATE t SET a = 1 FROM a, b WHERE a.id = b.id`).(*ast.UpdateStmt)
	if len(u.From) != 2 || u.Alias != "" || len(u.Returning) != 0 {
		t.Fatalf("UPDATE FROM list = %+v", u)
	}
}

func TestParseDeleteForms(t *testing.T) {
	d := mustParse(t, `DELETE FROM users u
		USING (VALUES (1)) AS v(id), other o
		WHERE u.id = v.id AND o.id = u.id
		RETURNING u.id, u.name`).(*ast.DeleteStmt)
	if d.Table.Name != "users" || d.Alias != "u" {
		t.Fatalf("DELETE target = %+v alias=%q", d.Table, d.Alias)
	}
	if len(d.Using) != 2 || d.Where == nil || len(d.Returning) != 2 {
		t.Fatalf("DELETE clauses = %+v", d)
	}
	d = mustParse(t, `DELETE FROM users WHERE id = 1`).(*ast.DeleteStmt)
	if d.Alias != "" || len(d.Using) != 0 || d.Where == nil || len(d.Returning) != 0 {
		t.Fatalf("plain DELETE = %+v", d)
	}
}

// ---------------------------------------------------------------------------
// DDL
// ---------------------------------------------------------------------------

func TestParseCreateTable(t *testing.T) {
	sql := `CREATE TABLE IF NOT EXISTS public.users (
		id integer PRIMARY KEY,
		email varchar(255) NOT NULL UNIQUE,
		name text DEFAULT 'anon',
		age int CHECK (age >= 0),
		dept text REFERENCES departments(id) ON DELETE SET NULL,
		note text NULL,
		CONSTRAINT uq_name_dept UNIQUE (name, dept),
		CHECK (age < 200),
		FOREIGN KEY (dept) REFERENCES departments (code)
	)`
	stmt := mustParse(t, sql)
	ct, ok := stmt.(*ast.CreateTableStmt)
	if !ok {
		t.Fatalf("statement type = %T, want *ast.CreateTableStmt", stmt)
	}
	if ct.Name.Schema != "public" || ct.Name.Name != "users" || !ct.IfNotExists {
		t.Fatalf("CREATE TABLE header = %+v", ct)
	}
	if len(ct.Columns) != 6 {
		t.Fatalf("columns = %d, want 6: %+v", len(ct.Columns), ct.Columns)
	}
	id := ct.Columns[0]
	if id.Name != "id" || id.Type.Name != "integer" || !id.PrimaryKey || !id.NotNull {
		t.Fatalf("id column = %+v", id)
	}
	email := ct.Columns[1]
	if email.Name != "email" || email.Type.Name != "text" || !email.NotNull || !email.Unique {
		t.Fatalf("email column = %+v (varchar must canonicalize to text)", email)
	}
	name := ct.Columns[2]
	if name.Name != "name" || name.Default == nil || name.NotNull {
		t.Fatalf("name column = %+v", name)
	}
	if age := ct.Columns[3]; age.Name != "age" || age.Type.Name != "integer" {
		t.Fatalf("age column = %+v", age)
	}
	dept := ct.Columns[4]
	if dept.Name != "dept" || dept.Type.Name != "text" || dept.PrimaryKey {
		t.Fatalf("dept column = %+v", dept)
	}
	// CHECK and FOREIGN KEY constraints are parsed and consumed; only PRIMARY
	// KEY and UNIQUE survive as enforceable metadata.
	if len(ct.Constraints) != 1 {
		t.Fatalf("constraints = %+v, want only the named UNIQUE", ct.Constraints)
	}
	c := ct.Constraints[0]
	if c.Name != "uq_name_dept" || c.Kind != "unique" || !reflect.DeepEqual(c.Columns, []string{"name", "dept"}) {
		t.Fatalf("constraint = %+v", c)
	}

	// Column-level uniques and a composite table primary key.
	ct = mustParse(t, `CREATE TABLE pk2 (a int UNIQUE, b bigint, c text, PRIMARY KEY (a, b), UNIQUE (b, c))`).(*ast.CreateTableStmt)
	if !ct.Columns[0].Unique || ct.Columns[0].PrimaryKey || ct.Columns[1].Type.Name != "bigint" {
		t.Fatalf("pk2 columns = %+v", ct.Columns)
	}
	if len(ct.Constraints) != 2 || ct.Constraints[0].Kind != "primary" || !reflect.DeepEqual(ct.Constraints[0].Columns, []string{"a", "b"}) || ct.Constraints[1].Kind != "unique" {
		t.Fatalf("pk2 constraints = %+v", ct.Constraints)
	}

	// Type canonicalization table.
	typesSQL := `CREATE TABLE types (
		a boolean, b smallint, c integer, d bigint, e real, f double precision,
		g numeric(10, 2), h text, i char(3), j character varying(9),
		k date, l time, m timestamp(3), n timestamptz, o uuid, p json, q jsonb,
		r serial, s bigserial, t int2, u int4, v int8, w float4, x float8,
		y bool, z timestamptz(6))`
	ct = mustParse(t, typesSQL).(*ast.CreateTableStmt)
	wantTypes := []string{
		"boolean", "smallint", "integer", "bigint", "real", "double precision",
		"numeric", "text", "text", "text",
		"date", "time", "timestamp", "timestamptz", "uuid", "json", "jsonb",
		"integer", "bigint", "smallint", "integer", "bigint", "real", "double precision",
		"boolean", "timestamptz",
	}
	if len(ct.Columns) != len(wantTypes) {
		t.Fatalf("type table columns = %d, want %d", len(ct.Columns), len(wantTypes))
	}
	for i, want := range wantTypes {
		if got := ct.Columns[i].Type.Name; got != want {
			t.Fatalf("column %q type = %q, want %q", ct.Columns[i].Name, got, want)
		}
	}
}

func TestParseIndexAndDropStatements(t *testing.T) {
	// Omitted index name is syntactically legal; the engine generates the name.
	ci := mustParse(t, `CREATE INDEX ON users (name, email DESC)`).(*ast.CreateIndexStmt)
	if ci.Name != "" || ci.Table.Name != "users" || ci.Unique || ci.Method != "" {
		t.Fatalf("unnamed CREATE INDEX = %+v", ci)
	}
	if len(ci.Columns) != 2 || ci.Columns[0].Name != "name" || ci.Columns[0].Desc || ci.Columns[1].Name != "email" || !ci.Columns[1].Desc {
		t.Fatalf("index columns = %+v", ci.Columns)
	}
	if ci.Where != nil || ci.IfNotExists {
		t.Fatalf("unnamed index extra flags = %+v", ci)
	}

	ci = mustParse(t, `CREATE UNIQUE INDEX IF NOT EXISTS idx_email ON public.users USING btree (email) WHERE email IS NOT NULL`).(*ast.CreateIndexStmt)
	if ci.Name != "idx_email" || !ci.Unique || !ci.IfNotExists || ci.Table.Schema != "public" || ci.Table.Name != "users" || ci.Method != "btree" {
		t.Fatalf("named CREATE INDEX = %+v", ci)
	}
	if _, ok := ci.Where.(*ast.IsExpr); !ok {
		t.Fatalf("index WHERE = %#v, want IsExpr", ci.Where)
	}

	// CONCURRENTLY is accepted and ignored.
	ci = mustParse(t, `CREATE INDEX CONCURRENTLY idx ON users (id)`).(*ast.CreateIndexStmt)
	if ci.Name != "idx" {
		t.Fatalf("CONCURRENTLY index = %+v", ci)
	}

	dt := mustParse(t, `DROP TABLE IF EXISTS a, public.b CASCADE`).(*ast.DropTableStmt)
	if !dt.IfExists || !dt.Cascade || dt.Restrict || len(dt.Names) != 2 || dt.Names[0].Name != "a" || dt.Names[1].Schema != "public" || dt.Names[1].Name != "b" {
		t.Fatalf("DROP TABLE = %+v", dt)
	}
	dt = mustParse(t, `DROP TABLE a RESTRICT`).(*ast.DropTableStmt)
	if dt.IfExists || dt.Cascade || !dt.Restrict || len(dt.Names) != 1 {
		t.Fatalf("DROP TABLE RESTRICT = %+v", dt)
	}

	di := mustParse(t, `DROP INDEX IF EXISTS i1, public.i2 RESTRICT`).(*ast.DropIndexStmt)
	if !di.IfExists || !di.Restrict || di.Cascade || len(di.Names) != 2 || di.Names[1].Schema != "public" {
		t.Fatalf("DROP INDEX = %+v", di)
	}
	di = mustParse(t, `DROP INDEX i CASCADE`).(*ast.DropIndexStmt)
	if di.IfExists || !di.Cascade || len(di.Names) != 1 {
		t.Fatalf("DROP INDEX CASCADE = %+v", di)
	}
}

func TestParseAlterTableActions(t *testing.T) {
	cases := []struct {
		sql    string
		kind   string
		check  func(t *testing.T, a *ast.AlterTableStmt)
		noName bool
	}{
		{
			sql:  `ALTER TABLE IF EXISTS users ADD COLUMN IF NOT EXISTS age int NOT NULL DEFAULT 0`,
			kind: ast.AlterAddColumn,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if !a.IfExists || !a.Action.IfNotExists || a.Action.Column == nil {
					t.Fatalf("ADD COLUMN flags/column = %+v", a)
				}
				c := a.Action.Column
				if c.Name != "age" || c.Type.Name != "integer" || !c.NotNull || c.Default == nil {
					t.Fatalf("ADD COLUMN definition = %+v", c)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ADD COLUMN tag text UNIQUE`,
			kind: ast.AlterAddColumn,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Column == nil || a.Action.Column.Name != "tag" || !a.Action.Column.Unique || a.Action.Column.NotNull {
					t.Fatalf("ADD COLUMN UNIQUE = %+v", a.Action.Column)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ADD age int`,
			kind: ast.AlterAddColumn,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Column == nil || a.Action.Column.Name != "age" {
					t.Fatalf("ADD column (COLUMN keyword omitted) = %+v", a.Action.Column)
				}
			},
		},
		{
			sql:  `ALTER TABLE users DROP COLUMN IF EXISTS old CASCADE`,
			kind: ast.AlterDropColumn,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "old" || !a.Action.IfExists || !a.Action.Cascade {
					t.Fatalf("DROP COLUMN = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users DROP old RESTRICT`,
			kind: ast.AlterDropColumn,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "old" || !a.Action.Restrict || a.Action.IfExists {
					t.Fatalf("DROP column RESTRICT = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users RENAME COLUMN a TO b`,
			kind: ast.AlterRenameCol,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "a" || a.Action.NewName != "b" {
					t.Fatalf("RENAME COLUMN = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users RENAME a TO b`,
			kind: ast.AlterRenameCol,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "a" || a.Action.NewName != "b" {
					t.Fatalf("RENAME column = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users RENAME TO members`,
			kind: ast.AlterRenameTbl,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.NewName != "members" {
					t.Fatalf("RENAME TABLE = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name TYPE varchar(100)`,
			kind: ast.AlterType,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "name" || a.Action.Type.Name != "text" {
					t.Fatalf("ALTER TYPE = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name SET DATA TYPE text USING name::text`,
			kind: ast.AlterType,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "name" || a.Action.Type.Name != "text" {
					t.Fatalf("SET DATA TYPE = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name SET NOT NULL`,
			kind: ast.AlterSetNotNull,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "name" {
					t.Fatalf("SET NOT NULL = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name DROP NOT NULL`,
			kind: ast.AlterDropNotNull,
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name SET DEFAULT 'x'`,
			kind: ast.AlterSetDefault,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "name" || a.Action.Expr == nil {
					t.Fatalf("SET DEFAULT = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ALTER COLUMN name DROP DEFAULT`,
			kind: ast.AlterDropDefault,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				if a.Action.Name != "name" {
					t.Fatalf("DROP DEFAULT = %+v", a.Action)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ADD CONSTRAINT uq_name UNIQUE (a, b)`,
			kind: ast.AlterAddConstraint,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				c := a.Action.Constraint
				if c == nil || c.Name != "uq_name" || c.Kind != "unique" || !reflect.DeepEqual(c.Columns, []string{"a", "b"}) {
					t.Fatalf("ADD CONSTRAINT = %+v", c)
				}
			},
		},
		{
			sql:  `ALTER TABLE users ADD PRIMARY KEY (id)`,
			kind: ast.AlterAddConstraint,
			check: func(t *testing.T, a *ast.AlterTableStmt) {
				c := a.Action.Constraint
				if c == nil || c.Kind != "primary" || !reflect.DeepEqual(c.Columns, []string{"id"}) {
					t.Fatalf("ADD PRIMARY KEY = %+v", c)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			stmt := mustParse(t, tc.sql)
			a, ok := stmt.(*ast.AlterTableStmt)
			if !ok {
				t.Fatalf("statement type = %T, want *ast.AlterTableStmt", stmt)
			}
			if a.Name.Name != "users" {
				t.Fatalf("ALTER TABLE name = %+v, want users", a.Name)
			}
			if a.Action.Kind != tc.kind {
				t.Fatalf("action kind = %q, want %q", a.Action.Kind, tc.kind)
			}
			if tc.check != nil {
				tc.check(t, a)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Transactions, utilities, EXPLAIN
// ---------------------------------------------------------------------------

func TestParseTransactionAndUtilityStatements(t *testing.T) {
	for _, sql := range []string{
		`BEGIN`,
		`BEGIN WORK`,
		`BEGIN TRANSACTION`,
		`BEGIN TRANSACTION ISOLATION LEVEL SERIALIZABLE READ ONLY`,
		`START TRANSACTION READ WRITE`,
	} {
		if _, ok := mustParse(t, sql).(*ast.BeginStmt); !ok {
			t.Fatalf("%s did not parse as *ast.BeginStmt", sql)
		}
	}
	for _, sql := range []string{`COMMIT`, `COMMIT WORK`, `END`, `END TRANSACTION`} {
		if _, ok := mustParse(t, sql).(*ast.CommitStmt); !ok {
			t.Fatalf("%s did not parse as *ast.CommitStmt", sql)
		}
	}
	for _, sql := range []string{`ROLLBACK`, `ROLLBACK WORK`, `ABORT`} {
		rb := mustParse(t, sql).(*ast.RollbackStmt)
		if rb.ToSavepoint != "" {
			t.Fatalf("%s parsed as ROLLBACK TO %q", sql, rb.ToSavepoint)
		}
	}
	for _, sql := range []string{`ROLLBACK TO SAVEPOINT sp`, `ROLLBACK TO sp`, `ROLLBACK WORK TO SAVEPOINT sp`} {
		rb := mustParse(t, sql).(*ast.RollbackStmt)
		if rb.ToSavepoint != "sp" {
			t.Fatalf("%s ToSavepoint = %q, want sp", sql, rb.ToSavepoint)
		}
	}
	if sp := mustParse(t, `SAVEPOINT sp`).(*ast.SavepointStmt); sp.Name != "sp" {
		t.Fatalf("SAVEPOINT = %+v", sp)
	}
	if rel := mustParse(t, `RELEASE SAVEPOINT sp`).(*ast.ReleaseStmt); rel.Name != "sp" {
		t.Fatalf("RELEASE = %+v", rel)
	}
	if rel := mustParse(t, `RELEASE sp`).(*ast.ReleaseStmt); rel.Name != "sp" {
		t.Fatalf("RELEASE (no SAVEPOINT keyword) = %+v", rel)
	}

	if _, ok := mustParse(t, `VACUUM NOTHING`).(*ast.VacuumNothingStmt); !ok {
		t.Fatal("VACUUM NOTHING did not parse as *ast.VacuumNothingStmt")
	}
	if _, ok := mustParse(t, `VERIFY ABSENCE`).(*ast.VerifyAbsenceStmt); !ok {
		t.Fatal("VERIFY ABSENCE did not parse as *ast.VerifyAbsenceStmt")
	}
}

func TestParseExplainForms(t *testing.T) {
	ex := mustParse(t, `EXPLAIN SELECT 1`).(*ast.ExplainStmt)
	if ex.Analyze || ex.Nothing || ex.Statement == nil {
		t.Fatalf("plain EXPLAIN = %+v", ex)
	}
	if _, ok := ex.Statement.(*ast.SelectStmt); !ok {
		t.Fatalf("EXPLAIN statement = %T, want *ast.SelectStmt", ex.Statement)
	}

	ex = mustParse(t, `EXPLAIN ANALYZE SELECT * FROM users`).(*ast.ExplainStmt)
	if !ex.Analyze || ex.Nothing || ex.Statement == nil {
		t.Fatalf("EXPLAIN ANALYZE = %+v", ex)
	}

	ex = mustParse(t, `EXPLAIN (ANALYZE, VERBOSE, FORMAT JSON) SELECT 1`).(*ast.ExplainStmt)
	if !ex.Analyze || !ex.Verbose || ex.Statement == nil {
		t.Fatalf("EXPLAIN (options) = %+v", ex)
	}

	ex = mustParse(t, `EXPLAIN (ANALYSE true, COSTS off, BUFFERS false) SELECT 1`).(*ast.ExplainStmt)
	if !ex.Analyze || ex.Statement == nil {
		t.Fatalf("EXPLAIN (ANALYSE true) = %+v", ex)
	}

	ex = mustParse(t, `EXPLAIN NOTHING`).(*ast.ExplainStmt)
	if ex.Nothing != true || ex.Analyze || ex.Statement != nil {
		t.Fatalf("EXPLAIN NOTHING = %+v", ex)
	}
	ex = mustParse(t, `EXPLAIN ANALYZE NOTHING`).(*ast.ExplainStmt)
	if !ex.Nothing || !ex.Analyze || ex.Statement != nil {
		t.Fatalf("EXPLAIN ANALYZE NOTHING = %+v", ex)
	}

	// EXPLAIN parses non-query statements too; the engine rejects them later
	// with a clear feature-not-supported error rather than a syntax error.
	for _, tc := range []struct {
		sql  string
		want any
	}{
		{`EXPLAIN INSERT INTO users VALUES (1)`, (*ast.InsertStmt)(nil)},
		{`EXPLAIN UPDATE users SET x = 1`, (*ast.UpdateStmt)(nil)},
		{`EXPLAIN DELETE FROM users`, (*ast.DeleteStmt)(nil)},
		{`EXPLAIN CREATE TABLE x (a int)`, (*ast.CreateTableStmt)(nil)},
	} {
		ex := mustParse(t, tc.sql).(*ast.ExplainStmt)
		if reflect.TypeOf(ex.Statement) != reflect.TypeOf(tc.want) {
			t.Fatalf("%s statement = %T, want %T", tc.sql, ex.Statement, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Scripts, separators, and errors
// ---------------------------------------------------------------------------

func TestParseScriptsAndSeparators(t *testing.T) {
	for _, sql := range []string{
		"",
		"   \n\t ",
		";;;",
		"-- only a comment",
		"/* block */ ; -- trailing\n;",
	} {
		stmts, err := ParseScript(sql)
		if err != nil {
			t.Fatalf("ParseScript(%q): %v", sql, err)
		}
		if len(stmts) != 0 {
			t.Fatalf("ParseScript(%q) = %d statements, want 0", sql, len(stmts))
		}
	}

	for _, sql := range []string{
		"SELECT 1; SELECT 2",
		"SELECT 1; SELECT 2;",
		"; SELECT 1 ;; SELECT 2 ;",
		"SELECT 1 -- one\n; /* between */ SELECT ';' ;",
	} {
		stmts := mustParseScript(t, sql)
		if len(stmts) != 2 {
			t.Fatalf("ParseScript(%q) = %d statements, want 2", sql, len(stmts))
		}
		for i, s := range stmts {
			if _, ok := s.(*ast.SelectStmt); !ok {
				t.Fatalf("ParseScript(%q) statement %d = %T", sql, i, s)
			}
		}
	}

	// Parse() accepts exactly one statement with optional trailing semicolons.
	if _, err := Parse("SELECT 1;"); err != nil {
		t.Fatalf("Parse single with semicolon: %v", err)
	}
	if _, err := Parse("SELECT 1;;"); err != nil {
		t.Fatalf("Parse single with extra semicolon: %v", err)
	}
	if _, err := Parse(""); err == nil || !strings.Contains(errs.As(err).Message, "empty query") {
		t.Fatalf("Parse empty error = %v, want empty query", err)
	}
	if _, err := Parse("SELECT 1; SELECT 2"); err == nil || !strings.Contains(errs.As(err).Message, "multiple statements") {
		t.Fatalf("Parse multiple error = %v, want multiple statements", err)
	}
}

func TestParseErrorsReportSyntaxAndPosition(t *testing.T) {
	cases := []string{
		`SELECT * FROM`,
		`SELECT 1 SELECT 2`,
		`SELECT FROM WHERE`,
		`SELECT 'unterminated`,
		`insert into`,
		`CREATE TABLE ()`,
		`CREATE INDEX idx ON`,
		`DROP TABLE`,
		`ALTER TABLE`,
		`ALTER TABLE users FROB NICATE`,
		`BEGIN; SELECT $1;`,
		`VACUUM`,
		`VACUUM FULL`,
		`VACUUM NOTHING EXTRA`,
		`VERIFY`,
		`VERIFY EVERYTHING`,
		`\dt`,
		`FROBNICATE users`,
	}
	for _, sql := range cases {
		stmt, err := Parse(sql)
		if err == nil {
			t.Fatalf("Parse(%q) unexpectedly succeeded as %#v", sql, stmt)
		}
		e := errs.As(err)
		if e.Code != errs.CodeSyntax {
			t.Fatalf("Parse(%q) code = %s, want %s (message: %s)", sql, e.Code, errs.CodeSyntax, e.Message)
		}
		if e.Position <= 0 {
			t.Fatalf("Parse(%q) error position = %d, want positive (message: %s)", sql, e.Position, e.Message)
		}
		if !strings.Contains(e.Message, "syntax error") && !strings.Contains(e.Message, "does not exist") && !strings.Contains(e.Message, "not supported") && !strings.Contains(e.Message, "unterminated") {
			t.Fatalf("Parse(%q) message = %q, want a syntax diagnostic", sql, e.Message)
		}
	}

	// A script with a parse error reports it before returning any statements,
	// even when earlier statements were valid.
	stmts, err := ParseScript("SELECT 1; SELECT * FROM ; SELECT 2;")
	if err == nil {
		t.Fatal("ParseScript with bad middle statement succeeded")
	}
	if len(stmts) != 0 {
		t.Fatalf("ParseScript returned %d statements alongside parse error %v", len(stmts), err)
	}
	if e := errs.As(err); e.Code != errs.CodeSyntax || e.Position <= 0 {
		t.Fatalf("script parse error = %+v, want syntax with position", e)
	}

	// Lexical errors propagate through Parse unchanged.
	if _, err := Parse("SELECT 'oops"); err == nil || errs.As(err).Code != errs.CodeSyntax {
		t.Fatalf("lexical error via Parse = %v", err)
	}
	if toks, err := lexer.Tokenize(""); err != nil || len(toks) != 1 || toks[0].Type != lexer.EOF {
		t.Fatalf("sanity lexer check failed: %v %v", toks, err)
	}
}

func TestUnsupportedSyntaxIsRefusedClearly(t *testing.T) {
	cases := []struct {
		sql  string
		code string
		want string
	}{
		{`INSERT INTO users VALUES (1) ON CONFLICT DO NOTHING`, errs.CodeSyntax, "ON CONFLICT is not supported"},
		{`SELECT row_number() OVER () FROM users`, errs.CodeSyntax, "window functions are not supported"},
		{`SELECT sum(x) OVER (PARTITION BY y) FROM t`, errs.CodeSyntax, "window functions are not supported"},
		{`SELECT * FROM users WINDOW w AS ()`, errs.CodeSyntax, "WINDOW clauses are not supported"},
		{`CREATE TABLE t (a int GENERATED ALWAYS AS (1) STORED)`, errs.CodeSyntax, "GENERATED columns are not supported"},
		{`CREATE TEMP TABLE t (a int)`, errs.CodeSyntax, "temporary and unlogged tables are not supported"},
		{`CREATE UNLOGGED TABLE t (a int)`, errs.CodeSyntax, "temporary and unlogged tables are not supported"},
		{`WITH RECURSIVE t(n) AS (SELECT 1) SELECT * FROM t`, errs.CodeSyntax, "recursive CTEs are not supported"},
		{`SELECT * FROM t WHERE x IN (SELECT y FROM u)`, errs.CodeSyntax, "IN (subquery) is not supported"},
		{`SELECT ARRAY[1, 2]`, errs.CodeSyntax, "array literals are not supported"},
		{`CREATE TABLE t (a int[])`, errs.CodeSyntax, "array types are not supported"},
		{`CREATE TABLE t (a interval)`, errs.CodeNotSupported, "INTERVAL columns is not supported"},
		{`SELECT $1`, errs.CodeSyntax, "positional parameters are not supported"},
		{`SELECT 'a' SIMILAR TO 'b'`, errs.CodeSyntax, "SIMILAR TO is not supported"},
		{`TRUNCATE users`, errs.CodeSyntax, "TRUNCATE is unnecessary"},
		{`TABLE users`, errs.CodeSyntax, "TABLE command is not supported"},
		{`ALTER TABLE users ADD CHECK (x > 0)`, errs.CodeSyntax, "only PRIMARY KEY and UNIQUE constraints can be added"},
		{`ALTER TABLE users ADD FOREIGN KEY (x) REFERENCES other(id)`, errs.CodeSyntax, "only PRIMARY KEY and UNIQUE constraints can be added"},
	}
	for _, tc := range cases {
		t.Run(tc.sql, func(t *testing.T) {
			wantParseError(t, tc.sql, tc.code, tc.want)
		})
	}
}

func TestPositionalParameterTokenReachesParser(t *testing.T) {
	// The lexer recognizes $1 as a parameter; the parser refuses it with a
	// message that explains the parameters are absent by design.
	_, err := Parse(`SELECT $1 + 1`)
	if err == nil {
		t.Fatal("parameter query parsed")
	}
	e := errs.As(err)
	if e.Code != errs.CodeSyntax || !strings.Contains(e.Message, "positional parameters are not supported") {
		t.Fatalf("parameter error = %+v", e)
	}
}
