package planner

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/sema"
	"nulldb/internal/types"
)

type expandedTarget struct {
	expr ast.Expr
	name string
}

// planCore plans a SELECT core plus the query-level ORDER BY/LIMIT/OFFSET that
// belong to it. The pipeline follows SQL's logical order:
//
//	FROM -> WHERE -> GROUP BY -> HAVING -> SELECT -> DISTINCT -> ORDER BY -> LIMIT
//
// Every arrow is implemented. Every row that would flow through them is
// ephemeral, and every row from a catalog table is absent before the first
// arrow and after the last.
func (p *Planner) planCore(core *ast.SelectCore, order []ast.OrderByItem, limit, offset ast.Expr) (Node, error) {
	if len(core.DistinctOn) > 0 {
		return nil, errs.NotSupported("SELECT DISTINCT ON")
	}
	if err := p.validateLimit(limit, "LIMIT"); err != nil {
		return nil, err
	}
	if err := p.validateLimit(offset, "OFFSET"); err != nil {
		return nil, err
	}

	node, fields, err := p.planFromList(core.From)
	if err != nil {
		return nil, err
	}
	if core.Where != nil {
		if sema.ContainsAggregate(core.Where) {
			return nil, errs.New(errs.CodeSyntax, "42803", "aggregate functions are not allowed in WHERE")
		}
		if err := sema.RequireBool(core.Where, fields, "WHERE"); err != nil {
			return nil, err
		}
		node = &Filter{Input: node, Predicate: core.Where}
	}

	targets, err := expandTargets(core.Targets, fields)
	if err != nil {
		return nil, err
	}

	groups := make([]ast.Expr, 0, len(core.GroupBy))
	for _, g := range core.GroupBy {
		rg, err := p.resolveGroupExpr(g, targets, fields)
		if err != nil {
			return nil, err
		}
		if sema.ContainsAggregate(rg) {
			return nil, errs.New(errs.CodeSyntax, "42803", "aggregate functions are not allowed in GROUP BY")
		}
		if _, err := sema.Infer(rg, fields); err != nil {
			return nil, err
		}
		groups = append(groups, rg)
	}

	aggCtx := len(groups) > 0 || core.Having != nil
	if !aggCtx {
		for _, t := range targets {
			if sema.ContainsAggregate(t.expr) {
				aggCtx = true
				break
			}
		}
	}
	if !aggCtx {
		for _, item := range order {
			if sema.ContainsAggregate(item.Expr) {
				aggCtx = true
				break
			}
		}
	}

	collector := &aggCollector{}
	var having ast.Expr
	if aggCtx {
		for i := range targets {
			rewritten, err := collector.rewrite(targets[i].expr, fields)
			if err != nil {
				return nil, err
			}
			targets[i].expr = rewritten
			if err := checkGrouped(rewritten, groups, "SELECT"); err != nil {
				return nil, err
			}
		}
		if core.Having != nil {
			rewritten, err := collector.rewrite(core.Having, fields)
			if err != nil {
				return nil, err
			}
			if err := sema.RequireBool(rewritten, fields, "HAVING"); err != nil {
				return nil, err
			}
			if err := checkGrouped(rewritten, groups, "HAVING"); err != nil {
				return nil, err
			}
			having = rewritten
		}
	}

	// Resolve ORDER BY before building the Aggregate node: an ORDER BY
	// aggregate that is absent from the select list still has to be added to
	// the same aggregate computation.
	visible := len(targets)
	var keys []SortKey
	var hiddenTargets []ProjectTarget
	for i, item := range order {
		slot := -1
		if n, ok := ordinal(item.Expr); ok {
			if n < 1 || n > visible {
				return nil, errs.Newf(errs.CodeInvalidArgument, "42P10", "ORDER BY position %d is not in select list", n)
			}
			slot = n - 1
		} else if cr, ok := item.Expr.(*ast.ColumnRef); ok && cr.Table == "" {
			s, ok, err := bareOutputSlot(expandedFields(targets), cr.Name)
			if err != nil {
				return nil, err
			}
			if ok {
				slot = s
			}
		}
		if slot < 0 {
			oe := item.Expr
			if aggCtx {
				rw, err := collector.rewrite(oe, fields)
				if err != nil {
					return nil, err
				}
				oe = rw
				if err := checkGrouped(oe, groups, "ORDER BY"); err != nil {
					return nil, err
				}
			}
			if _, err := sema.Infer(oe, fields); err != nil {
				return nil, err
			}
			for j, t := range targets {
				if sema.ExprEqual(oe, t.expr) {
					slot = j
					break
				}
			}
			if slot < 0 {
				if core.Distinct {
					return nil, errs.New(errs.CodeInvalidArgument, "42P10", "for SELECT DISTINCT, ORDER BY expressions must appear in select list")
				}
				typ, err := sema.Infer(oe, fields)
				if err != nil {
					return nil, err
				}
				hiddenTargets = append(hiddenTargets, ProjectTarget{
					Expr:  oe,
					Field: types.Field{Name: "__order_" + itoa(i), Type: types.OutputType(typ)},
					Label: "__order",
				})
				slot = visible + len(hiddenTargets) - 1
			}
		}
		keys = append(keys, SortKey{Slot: slot, Desc: item.Desc, NullsFirst: defaultNullsFirst(item)})
	}

	// Output schema of the visible select list.
	visibleFields := make([]types.Field, visible)
	allTargets := make([]ProjectTarget, 0, visible+len(hiddenTargets))
	for i, t := range targets {
		typ, err := sema.Infer(t.expr, fields)
		if err != nil {
			return nil, err
		}
		f := types.Field{Name: t.name, Type: types.OutputType(typ)}
		visibleFields[i] = f
		allTargets = append(allTargets, ProjectTarget{Expr: t.expr, Field: f, Label: t.name})
	}
	allTargets = append(allTargets, hiddenTargets...)

	if aggCtx {
		node = &Aggregate{Input: node, GroupBy: groups, Aggs: collector.calls, Fields: fields}
		if having != nil {
			node = &Filter{Input: node, Predicate: having}
		}
	}

	node = &Project{Input: node, Targets: allTargets, Visible: visible, Fields: visibleFields}
	if core.Distinct {
		node = &Distinct{Input: node, Fields: visibleFields}
	}
	if len(keys) > 0 {
		node = &Sort{Input: node, Keys: keys, Fields: visibleFields}
	}
	if limit != nil || offset != nil {
		node = &Limit{Input: node, LimitExpr: limit, Offset: offset, Fields: visibleFields}
	}
	if len(hiddenTargets) > 0 {
		node = &Trim{Input: node, Visible: visible, Fields: visibleFields}
	}
	return node, nil
}

func expandedFields(targets []expandedTarget) []types.Field {
	out := make([]types.Field, len(targets))
	for i, t := range targets {
		out[i] = types.Field{Name: t.name}
	}
	return out
}

func expandTargets(items []ast.SelectItem, fields []types.Field) ([]expandedTarget, error) {
	var out []expandedTarget
	for _, item := range items {
		if item.Star {
			if len(fields) == 0 {
				return nil, errs.New(errs.CodeSyntax, "42601", "SELECT * with no tables specified is not valid")
			}
			matched := false
			for _, f := range fields {
				if item.StarTable != "" && f.Table != item.StarTable {
					continue
				}
				matched = true
				out = append(out, expandedTarget{
					expr: &ast.ColumnRef{Table: f.Table, Name: f.Name},
					name: f.Name,
				})
			}
			if !matched {
				return nil, errs.Newf(errs.CodeUndefinedTable, "42P01", "missing FROM-clause entry for table %q", item.StarTable)
			}
			continue
		}
		name := item.Alias
		if name == "" {
			name = deriveName(item.Expr)
		}
		out = append(out, expandedTarget{expr: item.Expr, name: name})
	}
	if len(out) == 0 {
		return nil, errs.New(errs.CodeSyntax, "42601", "SELECT requires at least one target")
	}
	return out, nil
}

func deriveName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.ColumnRef:
		return x.Name
	case *ast.FuncCall:
		return strings.ToLower(x.Name)
	case *ast.CastExpr:
		return x.Type.String()
	case *ast.CaseExpr:
		return "case"
	case *ast.LiteralExpr:
		return "?column?"
	case *ast.AggRefExpr:
		return x.Name
	}
	return "?column?"
}

func (p *Planner) resolveGroupExpr(g ast.Expr, targets []expandedTarget, fields []types.Field) (ast.Expr, error) {
	if n, ok := ordinal(g); ok {
		if n < 1 || n > len(targets) {
			return nil, errs.Newf(errs.CodeInvalidArgument, "42P10", "GROUP BY position %d is not in select list", n)
		}
		return targets[n-1].expr, nil
	}
	cr, bare := g.(*ast.ColumnRef)
	if !bare || cr.Table != "" {
		return g, nil
	}
	// A bare name resolves to an input column first, exactly as in PostgreSQL.
	if _, _, err := types.ResolveColumn(fields, "", cr.Name); err == nil {
		return g, nil
	} else if de, ok := err.(*errs.DBError); !ok || de.Code != errs.CodeUndefinedColumn {
		return nil, err
	}
	match := -1
	for i, t := range targets {
		if t.name == cr.Name {
			if match >= 0 {
				return nil, errs.Newf(errs.CodeAmbiguousColumn, "42702", "GROUP BY %q is ambiguous", cr.Name)
			}
			match = i
		}
	}
	if match < 0 {
		return nil, errs.UndefinedColumn(cr.Name)
	}
	return targets[match].expr, nil
}
