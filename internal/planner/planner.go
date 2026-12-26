package planner

import (
	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/errs"
	"nulldb/internal/sema"
	"nulldb/internal/types"
)

type cteDef struct {
	node Node
}

// Planner builds logical plans against a catalog snapshot. It is single-use
// per statement; the engine creates one for each SELECT.
type Planner struct {
	cat  *catalog.Catalog
	ctes map[string]cteDef
}

// Build plans a SELECT statement. It never stores anything, but it thinks very
// hard about all the rows that will not be produced.
func Build(cat *catalog.Catalog, q *ast.SelectStmt) (Node, error) {
	if cat == nil {
		return nil, errs.New(errs.CodeInternal, "XX000", "planner has no catalog")
	}
	p := &Planner{cat: cat, ctes: map[string]cteDef{}}
	return p.planSelectStmt(q)
}

// FromFields plans a FROM list and returns the fields it exposes, including
// table qualifiers. The engine uses it to validate UPDATE ... FROM, DELETE ...
// USING, SET, WHERE, and RETURNING against exactly the scope the planner would
// use, without building a throwaway projection (whose output schema drops
// table labels because result columns do not carry them).
func FromFields(cat *catalog.Catalog, from []ast.FromItem) ([]types.Field, error) {
	if cat == nil {
		return nil, errs.New(errs.CodeInternal, "XX000", "planner has no catalog")
	}
	if len(from) == 0 {
		return nil, nil
	}
	p := &Planner{cat: cat, ctes: map[string]cteDef{}}
	_, fields, err := p.planFromList(from)
	if err != nil {
		return nil, err
	}
	return fields, nil
}

func cloneCTEs(in map[string]cteDef) map[string]cteDef {
	out := make(map[string]cteDef, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (p *Planner) planSelectStmt(q *ast.SelectStmt) (Node, error) {
	if q == nil || q.Body == nil {
		return nil, errs.New(errs.CodeSyntax, "42601", "empty query")
	}
	saved := p.ctes
	p.ctes = cloneCTEs(saved)
	defer func() { p.ctes = saved }()

	for _, cte := range q.With {
		if _, exists := p.ctes[cte.Name]; exists {
			return nil, errs.Newf(errs.CodeDuplicateTable, "42712", "WITH query name %q specified more than once", cte.Name)
		}
		n, err := p.planSelectStmt(cte.Query)
		if err != nil {
			return nil, err
		}
		fields, err := relabelFields(n.Schema(), cte.Name, cte.Columns)
		if err != nil {
			return nil, err
		}
		p.ctes[cte.Name] = cteDef{node: &AliasNode{Input: n, Alias: cte.Name, Fields: fields}}
	}

	if core, ok := q.Body.(*ast.SelectCore); ok {
		return p.planCore(core, q.OrderBy, q.Limit, q.Offset)
	}
	node, err := p.planBody(q.Body)
	if err != nil {
		return nil, err
	}
	return p.applyQueryTail(node, q.OrderBy, q.Limit, q.Offset)
}

func (p *Planner) planBody(body ast.QueryBody) (Node, error) {
	switch b := body.(type) {
	case *ast.SelectCore:
		return p.planCore(b, nil, nil, nil)
	case *ast.SetOpBody:
		return p.planSetOp(b)
	case *ast.ValuesBody:
		return p.planValues(b.Rows)
	case *ast.SelectStmt:
		return p.planSelectStmt(b)
	}
	return nil, errs.Newf(errs.CodeInternal, "XX000", "unsupported query body %T", body)
}

func (p *Planner) planFromList(items []ast.FromItem) (Node, []types.Field, error) {
	var node Node
	var fields []types.Field
	for _, item := range items {
		n, f, err := p.planFromItem(item)
		if err != nil {
			return nil, nil, err
		}
		if node == nil {
			node, fields = n, f
			continue
		}
		fields = append(append([]types.Field(nil), fields...), f...)
		node = &Join{Left: node, Right: n, Type: ast.JoinCross, Fields: fields}
	}
	if node == nil {
		return &OneRow{}, nil, nil
	}
	return node, fields, nil
}

func (p *Planner) planFromItem(item ast.FromItem) (Node, []types.Field, error) {
	switch x := item.(type) {
	case *ast.TableRef:
		return p.planTableRef(x)
	case *ast.SubqueryRef:
		n, err := p.planSelectStmt(x.Query)
		if err != nil {
			return nil, nil, err
		}
		alias := x.Alias
		if alias == "" {
			alias = "?subquery?"
		}
		fields, err := relabelFields(n.Schema(), alias, x.ColAliases)
		if err != nil {
			return nil, nil, err
		}
		return &AliasNode{Input: n, Alias: alias, Fields: fields}, fields, nil
	case *ast.JoinRef:
		return p.planJoin(x)
	}
	return nil, nil, errs.Newf(errs.CodeInternal, "XX000", "unsupported FROM item %T", item)
}

func (p *Planner) planTableRef(x *ast.TableRef) (Node, []types.Field, error) {
	if x.Name.Schema != "" && x.Name.Schema != "public" {
		return nil, nil, errs.Newf(errs.CodeUndefinedTable, "3F000", "schema %q does not exist", x.Name.Schema)
	}
	alias := x.Alias
	if alias == "" {
		alias = x.Name.Name
	}
	if cte, ok := p.ctes[x.Name.Name]; ok && x.Name.Schema == "" {
		fields, err := relabelFields(cte.node.Schema(), alias, x.ColAliases)
		if err != nil {
			return nil, nil, err
		}
		return &AliasNode{Input: cte.node, Alias: alias, Fields: fields}, fields, nil
	}
	t := p.cat.FindTable(x.Name.Name)
	if t == nil {
		return nil, nil, errs.UndefinedTable(x.Name.String())
	}
	fields, err := relabelFields(p.cat.Fields(t.Name, alias), alias, x.ColAliases)
	if err != nil {
		return nil, nil, err
	}
	return &TableScan{Table: t.Name, Alias: alias, Fields: fields}, fields, nil
}

func (p *Planner) planJoin(j *ast.JoinRef) (Node, []types.Field, error) {
	left, lf, err := p.planFromItem(j.Left)
	if err != nil {
		return nil, nil, err
	}
	right, rf, err := p.planFromItem(j.Right)
	if err != nil {
		return nil, nil, err
	}
	join := &Join{Left: left, Right: right, Type: j.Type}

	using := append([]string(nil), j.Using...)
	if j.Natural {
		using = naturalColumns(lf, rf)
		if len(using) == 0 {
			join.Type = ast.JoinCross
		}
	}
	join.Using = using
	combined := append(append([]types.Field(nil), lf...), rf...)

	if len(using) > 0 {
		var conds []ast.Expr
		seen := map[string]bool{}
		for _, name := range using {
			if seen[name] {
				return nil, nil, errs.Newf(errs.CodeDuplicateColumn, "42701", "column %q appears more than once in USING", name)
			}
			seen[name] = true
			lcol, err := uniqueFieldByName(lf, name)
			if err != nil {
				return nil, nil, err
			}
			rcol, err := uniqueFieldByName(rf, name)
			if err != nil {
				return nil, nil, err
			}
			eq := &ast.BinaryExpr{Op: "=",
				Left:  &ast.ColumnRef{Table: lcol.Table, Name: lcol.Name},
				Right: &ast.ColumnRef{Table: rcol.Table, Name: rcol.Name},
			}
			conds = append(conds, eq)
		}
		var on ast.Expr
		for _, c := range conds {
			if on == nil {
				on = c
			} else {
				on = &ast.BinaryExpr{Op: "and", Left: on, Right: c}
			}
		}
		join.On = on
		// Output schema: USING columns once (in USING order), then remaining
		// left columns, then remaining right columns.
		var fields []types.Field
		for _, name := range using {
			lfld, _ := uniqueFieldByName(lf, name)
			fields = append(fields, lfld)
		}
		for _, f := range lf {
			if !seen[f.Name] {
				fields = append(fields, f)
			}
		}
		for _, f := range rf {
			if !seen[f.Name] {
				fields = append(fields, f)
			}
		}
		join.Fields = fields
	} else {
		join.Fields = combined
	}

	switch {
	case j.On != nil:
		if sema.ContainsAggregate(j.On) {
			return nil, nil, errs.New(errs.CodeSyntax, "42803", "aggregate functions are not allowed in JOIN conditions")
		}
		if err := sema.RequireBool(j.On, combined, "JOIN/ON"); err != nil {
			return nil, nil, err
		}
		join.On = j.On
	case j.Type != ast.JoinCross && len(using) == 0:
		// A JOIN without ON/USING is a syntax error in PostgreSQL. The parser
		// always demands one, so this is only reachable through a malformed AST.
		return nil, nil, errs.New(errs.CodeSyntax, "42601", "JOIN requires ON or USING")
	}
	return join, join.Fields, nil
}

func naturalColumns(lf, rf []types.Field) []string {
	lc := map[string]int{}
	rc := map[string]int{}
	for _, f := range lf {
		lc[f.Name]++
	}
	for _, f := range rf {
		rc[f.Name]++
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range lf {
		if lc[f.Name] == 1 && rc[f.Name] == 1 && !seen[f.Name] {
			seen[f.Name] = true
			out = append(out, f.Name)
		}
	}
	return out
}

func uniqueFieldByName(fields []types.Field, name string) (types.Field, error) {
	found := -1
	for i, f := range fields {
		if f.Name == name {
			if found >= 0 {
				return types.Field{}, errs.Newf(errs.CodeAmbiguousColumn, "42702", "column reference %q is ambiguous", name)
			}
			found = i
		}
	}
	if found < 0 {
		return types.Field{}, errs.UndefinedColumn(name)
	}
	return fields[found], nil
}

func relabelFields(fields []types.Field, table string, aliases []string) ([]types.Field, error) {
	if len(aliases) > len(fields) {
		return nil, errs.Newf(errs.CodeInvalidArgument, "42601", "table %q has %d columns available but %d column aliases specified", table, len(fields), len(aliases))
	}
	out := make([]types.Field, len(fields))
	for i, f := range fields {
		f.Table = table
		if i < len(aliases) {
			f.Name = aliases[i]
		}
		out[i] = f
	}
	return out, nil
}

// planValues plans a VALUES relation. Each row may be empty? At least one
// expression is required by the parser. All rows must have equal arity.
func (p *Planner) planValues(rows [][]ast.Expr) (Node, error) {
	if len(rows) == 0 {
		fields := []types.Field{}
		return &ValuesScan{Fields: fields, Rows: rows}, nil
	}
	width := len(rows[0])
	fieldTypes := make([]types.DataType, width)
	for i := 0; i < width; i++ {
		fieldTypes[i] = types.TypeUnknown
	}
	for r, row := range rows {
		if len(row) != width {
			return nil, errs.Newf(errs.CodeSyntax, "42601", "VALUES lists must all be the same length (row 1 has %d, row %d has %d)", width, r+1, len(row))
		}
		for i, e := range row {
			if sema.ContainsAggregate(e) {
				return nil, errs.New(errs.CodeSyntax, "42803", "aggregate functions are not allowed in VALUES")
			}
			t, err := sema.Infer(e, nil)
			if err != nil {
				return nil, err
			}
			fieldTypes[i] = types.CommonType(fieldTypes[i], t)
		}
	}
	fields := make([]types.Field, width)
	for i := 0; i < width; i++ {
		fields[i] = types.Field{Name: "column" + itoa(i+1), Type: types.OutputType(fieldTypes[i])}
	}
	return &ValuesScan{Fields: fields, Rows: rows}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// applyQueryTail applies ORDER BY/LIMIT/OFFSET to a set-operation or VALUES
// result. ORDER BY here may only reference output columns, ordinals, or
// expressions over output columns, as in PostgreSQL. Hidden sort expressions
// are added by a Project and removed by a Trim.
func (p *Planner) applyQueryTail(node Node, order []ast.OrderByItem, limit, offset ast.Expr) (Node, error) {
	fields := node.Schema()
	if err := p.validateLimit(limit, "LIMIT"); err != nil {
		return nil, err
	}
	if err := p.validateLimit(offset, "OFFSET"); err != nil {
		return nil, err
	}
	var keys []SortKey
	var hiddenTargets []ProjectTarget
	visible := len(fields)
	if len(order) > 0 {
		for i, item := range order {
			slot := -1
			if n, ok := ordinal(item.Expr); ok {
				if n < 1 || n > visible {
					return nil, errs.Newf(errs.CodeInvalidArgument, "42P10", "ORDER BY position %d is not in select list", n)
				}
				slot = n - 1
			} else if cr, ok := item.Expr.(*ast.ColumnRef); ok {
				if cr.Table == "" {
					s, ok, err := bareOutputSlot(fields, cr.Name)
					if err != nil {
						return nil, err
					}
					if ok {
						slot = s
					} else {
						idx, _, err := types.ResolveColumn(fields, "", cr.Name)
						if err != nil {
							return nil, err
						}
						slot = idx
					}
				} else {
					idx, _, err := types.ResolveColumn(fields, cr.Table, cr.Name)
					if err != nil {
						return nil, err
					}
					slot = idx
				}
			} else {
				t, err := sema.Infer(item.Expr, fields)
				if err != nil {
					return nil, err
				}
				hiddenTargets = append(hiddenTargets, ProjectTarget{
					Expr: item.Expr, Field: types.Field{Name: "__order_" + itoa(i), Type: types.OutputType(t)}, Label: "__order",
				})
				slot = visible + len(hiddenTargets) - 1
			}
			keys = append(keys, SortKey{Slot: slot, Desc: item.Desc, NullsFirst: defaultNullsFirst(item)})
		}
		if len(hiddenTargets) > 0 {
			project := &Project{Input: node, Visible: visible, Fields: fields}
			for _, f := range fields {
				project.Targets = append(project.Targets, ProjectTarget{
					Expr: &ast.ColumnRef{Table: f.Table, Name: f.Name}, Field: f, Label: f.Name,
				})
			}
			project.Targets = append(project.Targets, hiddenTargets...)
			node = &Sort{Input: project, Keys: keys, Fields: fields}
			node = &Limit{Input: node, LimitExpr: limit, Offset: offset, Fields: fields}
			return &Trim{Input: node, Visible: visible, Fields: fields}, nil
		}
		node = &Sort{Input: node, Keys: keys, Fields: fields}
	}
	node = &Limit{Input: node, LimitExpr: limit, Offset: offset, Fields: fields}
	return node, nil
}

// bareOutputSlot implements ORDER BY's preference for an output column name
// over an input column of the same name. It returns ok=false when no output
// column has the given name and an error when more than one does.
func bareOutputSlot(fields []types.Field, name string) (int, bool, error) {
	idx := -1
	for i, f := range fields {
		if f.Name != name {
			continue
		}
		if idx >= 0 {
			return 0, false, errs.Newf(errs.CodeAmbiguousColumn, "42702", "ORDER BY %q is ambiguous", name)
		}
		idx = i
	}
	if idx < 0 {
		return 0, false, nil
	}
	return idx, true, nil
}

func ordinal(e ast.Expr) (int, bool) {
	lit, ok := e.(*ast.LiteralExpr)
	if !ok || lit.Value.Kind != types.IntKind {
		return 0, false
	}
	return int(lit.Value.Int), true
}

func defaultNullsFirst(item ast.OrderByItem) bool {
	if item.NullsFirst != nil {
		return *item.NullsFirst
	}
	return item.Desc
}

func (p *Planner) validateLimit(e ast.Expr, clause string) error {
	if e == nil {
		return nil
	}
	bad := false
	sema.WalkExpr(e, func(x ast.Expr) bool {
		switch x.(type) {
		case *ast.ColumnRef, *ast.AggRefExpr, *ast.StarExpr, *ast.ExistsExpr, *ast.SubqueryExpr:
			bad = true
			return false
		}
		return true
	})
	if bad {
		return errs.Newf(errs.CodeInvalidArgument, "42601", "argument of %s must not contain variables", clause)
	}
	if sema.ContainsAggregate(e) {
		return errs.Newf(errs.CodeSyntax, "42803", "aggregate functions are not allowed in %s", clause)
	}
	t, err := sema.Infer(e, nil)
	if err != nil {
		return err
	}
	if t.Name != types.Unknown && !t.IsNumeric() {
		return errs.TypeMismatch("argument of %s must be type bigint, not type %s", clause, t.Name)
	}
	return nil
}
