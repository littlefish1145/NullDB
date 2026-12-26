package planner

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/sema"
	"nulldb/internal/types"
)

// aggCollector gathers aggregate calls while rewriting an expression to use
// AggRefExpr placeholders. Each call gets an ID; the executor fills a map from
// ID to value for every transient output row. The map is not persisted, which
// is why it is a map and not a career.
type aggCollector struct {
	calls []AggCall
}

func (c *aggCollector) rewrite(e ast.Expr, fields []types.Field) (ast.Expr, error) {
	if e == nil {
		return nil, nil
	}
	if fc, ok := e.(*ast.FuncCall); ok && sema.IsAggregate(fc.Name) {
		name := strings.ToLower(fc.Name)
		if sema.ContainsAggregate(fc.Filter) {
			return nil, errs.New(errs.CodeSyntax, "42803", "aggregate function calls cannot be nested")
		}
		t, err := sema.Infer(fc, fields)
		if err != nil {
			return nil, err
		}
		call := AggCall{ID: len(c.calls), Name: name, Star: fc.Star, Distinct: fc.Distinct, Filter: fc.Filter, Type: t, ArgType: types.TypeUnknown}
		if !fc.Star {
			call.Arg = fc.Args[0]
			at, err := sema.Infer(call.Arg, fields)
			if err != nil {
				return nil, err
			}
			call.ArgType = at
		}
		c.calls = append(c.calls, call)
		return &ast.AggRefExpr{ID: call.ID, Name: call.Name, Type: t}, nil
	}
	if !sema.ContainsAggregate(e) {
		if _, err := sema.Infer(e, fields); err != nil {
			return nil, err
		}
		return e, nil
	}
	var out ast.Expr
	switch x := e.(type) {
	case *ast.UnaryExpr:
		inner, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		out = &ast.UnaryExpr{Op: x.Op, Expr: inner}
	case *ast.BinaryExpr:
		l, err := c.rewrite(x.Left, fields)
		if err != nil {
			return nil, err
		}
		r, err := c.rewrite(x.Right, fields)
		if err != nil {
			return nil, err
		}
		out = &ast.BinaryExpr{Op: x.Op, Left: l, Right: r}
	case *ast.CastExpr:
		inner, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		out = &ast.CastExpr{Expr: inner, Type: x.Type}
	case *ast.FuncCall:
		if x.Filter != nil {
			return nil, errs.Newf(errs.CodeSyntax, "42601", "FILTER specified, but %s is not an aggregate function", x.Name)
		}
		args := make([]ast.Expr, len(x.Args))
		for i, a := range x.Args {
			ra, err := c.rewrite(a, fields)
			if err != nil {
				return nil, err
			}
			args[i] = ra
		}
		out = &ast.FuncCall{Name: x.Name, Args: args, Distinct: x.Distinct}
	case *ast.CaseExpr:
		ce := &ast.CaseExpr{}
		if x.Operand != nil {
			op, err := c.rewrite(x.Operand, fields)
			if err != nil {
				return nil, err
			}
			ce.Operand = op
		}
		for _, w := range x.Whens {
			ww, err := c.rewrite(w.When, fields)
			if err != nil {
				return nil, err
			}
			tt, err := c.rewrite(w.Then, fields)
			if err != nil {
				return nil, err
			}
			ce.Whens = append(ce.Whens, ast.WhenClause{When: ww, Then: tt})
		}
		if x.Else != nil {
			el, err := c.rewrite(x.Else, fields)
			if err != nil {
				return nil, err
			}
			ce.Else = el
		}
		out = ce
	case *ast.IsExpr:
		inner, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		out = &ast.IsExpr{Expr: inner, Test: x.Test, Not: x.Not}
	case *ast.BetweenExpr:
		v, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		lo, err := c.rewrite(x.Low, fields)
		if err != nil {
			return nil, err
		}
		hi, err := c.rewrite(x.High, fields)
		if err != nil {
			return nil, err
		}
		out = &ast.BetweenExpr{Expr: v, Low: lo, High: hi, Not: x.Not, Symmetric: x.Symmetric}
	case *ast.InExpr:
		v, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		in := &ast.InExpr{Expr: v, Not: x.Not}
		for _, item := range x.List {
			ri, err := c.rewrite(item, fields)
			if err != nil {
				return nil, err
			}
			in.List = append(in.List, ri)
		}
		out = in
	case *ast.LikeExpr:
		v, err := c.rewrite(x.Expr, fields)
		if err != nil {
			return nil, err
		}
		p, err := c.rewrite(x.Pattern, fields)
		if err != nil {
			return nil, err
		}
		var esc ast.Expr
		if x.Escape != nil {
			esc, err = c.rewrite(x.Escape, fields)
			if err != nil {
				return nil, err
			}
		}
		out = &ast.LikeExpr{Expr: v, Pattern: p, Escape: esc, Not: x.Not, ILike: x.ILike}
	default:
		return nil, errs.Newf(errs.CodeInternal, "XX000", "cannot rewrite aggregates in %T", e)
	}
	if _, err := sema.Infer(out, fields); err != nil {
		return nil, err
	}
	return out, nil
}

// checkGrouped verifies that every column reference outside an aggregate is
// covered by a GROUP BY expression. PostgreSQL enforces this rule because an
// ungrouped column would need a value chosen from an arbitrary row. NullDB has
// no rows to choose from, so the rule is vacuous in practice. It is enforced
// anyway, out of respect for PostgreSQL and for the principle that correctness
// should not depend on the absence of input.
func checkGrouped(e ast.Expr, groups []ast.Expr, clause string) error {
	if e == nil {
		return nil
	}
	for _, g := range groups {
		if sema.ExprEqual(e, g) {
			return nil
		}
	}
	switch x := e.(type) {
	case *ast.ColumnRef:
		name := x.Name
		if x.Table != "" {
			name = x.Table + "." + x.Name
		}
		return errs.Newf(errs.CodeSyntax, "42803", "column %q must appear in the GROUP BY clause or be used in an aggregate function", name)
	case *ast.AggRefExpr, *ast.LiteralExpr, *ast.DefaultExpr:
		return nil
	case *ast.StarExpr:
		return errs.New(errs.CodeSyntax, "42803", "column reference \"*\" is not allowed here")
	case *ast.UnaryExpr:
		return checkGrouped(x.Expr, groups, clause)
	case *ast.BinaryExpr:
		if err := checkGrouped(x.Left, groups, clause); err != nil {
			return err
		}
		return checkGrouped(x.Right, groups, clause)
	case *ast.CastExpr:
		return checkGrouped(x.Expr, groups, clause)
	case *ast.FuncCall:
		for _, a := range x.Args {
			if err := checkGrouped(a, groups, clause); err != nil {
				return err
			}
		}
		return nil
	case *ast.CaseExpr:
		if err := checkGrouped(x.Operand, groups, clause); err != nil {
			return err
		}
		for _, w := range x.Whens {
			if err := checkGrouped(w.When, groups, clause); err != nil {
				return err
			}
			if err := checkGrouped(w.Then, groups, clause); err != nil {
				return err
			}
		}
		return checkGrouped(x.Else, groups, clause)
	case *ast.IsExpr:
		return checkGrouped(x.Expr, groups, clause)
	case *ast.BetweenExpr:
		if err := checkGrouped(x.Expr, groups, clause); err != nil {
			return err
		}
		if err := checkGrouped(x.Low, groups, clause); err != nil {
			return err
		}
		return checkGrouped(x.High, groups, clause)
	case *ast.InExpr:
		if err := checkGrouped(x.Expr, groups, clause); err != nil {
			return err
		}
		for _, item := range x.List {
			if err := checkGrouped(item, groups, clause); err != nil {
				return err
			}
		}
		return nil
	case *ast.LikeExpr:
		if err := checkGrouped(x.Expr, groups, clause); err != nil {
			return err
		}
		if err := checkGrouped(x.Pattern, groups, clause); err != nil {
			return err
		}
		return checkGrouped(x.Escape, groups, clause)
	}
	return nil
}
