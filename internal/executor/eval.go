package executor

import (
	"math"
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// evalContext is the entire environment of an expression: a schema, one
// transient row, optional aggregate results, and the clock. There is no session
// cache, no buffer pool, and no chance that any of this is written anywhere.
type evalContext struct {
	run    *execRun
	fields []types.Field
	row    *row
}

func (r *execRun) eval(e ast.Expr, c *evalContext) (types.Value, error) {
	if e == nil {
		return types.Null, errs.New(errs.CodeInternal, "XX000", "cannot evaluate a nil expression")
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		return x.Value, nil

	case *ast.ColumnRef:
		idx, _, err := types.ResolveColumn(c.fields, x.Table, x.Name)
		if err != nil {
			return types.Null, err
		}
		if c.row == nil || idx >= len(c.row.Values) {
			return types.Null, errs.Newf(errs.CodeInternal, "XX000", "column %q has no value in the current transient row", x.Name)
		}
		return c.row.Values[idx], nil

	case *ast.AggRefExpr:
		if c.row == nil || c.row.Aggs == nil {
			return types.Null, errs.Newf(errs.CodeInternal, "XX000", "aggregate %s was requested outside an aggregate row", x.Name)
		}
		v, ok := c.row.Aggs[x.ID]
		if !ok {
			return types.Null, errs.Newf(errs.CodeInternal, "XX000", "aggregate %s (id %d) was never computed", x.Name, x.ID)
		}
		return v, nil

	case *ast.StarExpr:
		return types.Null, errs.New(errs.CodeSyntax, "42601", "'*' is not valid in this expression context")

	case *ast.DefaultExpr:
		return types.Null, errs.New(errs.CodeSyntax, "42601", "DEFAULT is not allowed in this context")

	case *ast.UnaryExpr:
		v, err := r.eval(x.Expr, c)
		if err != nil {
			return types.Null, err
		}
		switch x.Op {
		case "not":
			if v.IsNull() {
				return types.Null, nil
			}
			if v.Kind != types.BoolKind {
				return types.Null, errs.TypeMismatch("argument of NOT must be type boolean, not type %s", v.TypeName())
			}
			return types.BoolValue(!v.Bool), nil
		case "+":
			if v.IsNull() {
				return types.Null, nil
			}
			if v.Kind != types.IntKind && v.Kind != types.FloatKind {
				return types.Null, errs.TypeMismatch("operator does not exist: + %s", v.TypeName())
			}
			return v, nil
		case "-":
			if v.IsNull() {
				return types.Null, nil
			}
			if v.Kind == types.IntKind {
				return types.IntValue(-v.Int), nil
			}
			if v.Kind == types.FloatKind {
				return types.FloatValue(-v.Float), nil
			}
			return types.Null, errs.TypeMismatch("operator does not exist: - %s", v.TypeName())
		}
		return types.Null, errs.Newf(errs.CodeInternal, "XX000", "unknown unary operator %q", x.Op)

	case *ast.BinaryExpr:
		return r.evalBinary(x, c)

	case *ast.CastExpr:
		v, err := r.eval(x.Expr, c)
		if err != nil {
			return types.Null, err
		}
		out, cerr := types.Cast(v, x.Type)
		if cerr != nil {
			return types.Null, errs.New(errs.CodeInvalidArgument, "22P02", cerr.Error())
		}
		return out, nil

	case *ast.FuncCall:
		return r.evalFunc(x, c)

	case *ast.CaseExpr:
		return r.evalCase(x, c)

	case *ast.IsExpr:
		return r.evalIs(x, c)

	case *ast.BetweenExpr:
		return r.evalBetween(x, c)

	case *ast.InExpr:
		return r.evalIn(x, c)

	case *ast.LikeExpr:
		return r.evalLike(x, c)

	case *ast.ExistsExpr:
		return types.Null, errs.NotSupported("EXISTS (subquery)")
	case *ast.SubqueryExpr:
		return types.Null, errs.NotSupported("scalar subqueries")
	}
	return types.Null, errs.Newf(errs.CodeInternal, "XX000", "cannot evaluate expression %T", e)
}

func (r *execRun) evalBinary(x *ast.BinaryExpr, c *evalContext) (types.Value, error) {
	if x.Op == "and" || x.Op == "or" {
		return r.evalAndOr(x, c)
	}
	left, err := r.eval(x.Left, c)
	if err != nil {
		return types.Null, err
	}
	right, err := r.eval(x.Right, c)
	if err != nil {
		return types.Null, err
	}
	switch x.Op {
	case "is distinct from", "is not distinct from":
		distinct := true
		if left.IsNull() && right.IsNull() {
			distinct = false
		} else if left.IsNull() || right.IsNull() {
			distinct = true
		} else {
			cmp, err := types.Compare(left, right)
			if err != nil {
				return types.Null, errs.TypeMismatch("%v", err)
			}
			distinct = cmp != 0
		}
		if x.Op == "is not distinct from" {
			distinct = !distinct
		}
		return types.BoolValue(distinct), nil

	case "=", "<>", "<", "<=", ">", ">=":
		if left.IsNull() || right.IsNull() {
			return types.Null, nil
		}
		cmp, err := types.Compare(left, right)
		if err != nil {
			return types.Null, errs.TypeMismatch("%v", err)
		}
		var b bool
		switch x.Op {
		case "=":
			b = cmp == 0
		case "<>":
			b = cmp != 0
		case "<":
			b = cmp < 0
		case "<=":
			b = cmp <= 0
		case ">":
			b = cmp > 0
		case ">=":
			b = cmp >= 0
		}
		return types.BoolValue(b), nil

	case "||":
		if left.IsNull() || right.IsNull() {
			return types.Null, nil
		}
		return types.StringValue(valueText(left) + valueText(right)), nil

	case "+", "-", "*", "/", "%":
		return evalArithmetic(x.Op, left, right)
	}
	return types.Null, errs.Newf(errs.CodeSyntax, "42883", "operator does not exist: %s", x.Op)
}

func (r *execRun) evalAndOr(x *ast.BinaryExpr, c *evalContext) (types.Value, error) {
	left, err := r.eval(x.Left, c)
	if err != nil {
		return types.Null, err
	}
	lb, lnull, err := bool3(left, strings.ToUpper(x.Op))
	if err != nil {
		return types.Null, err
	}
	// Short-circuit on absorbing values. SQL does not promise evaluation order,
	// so eliding a division by zero in an already-determined expression is both
	// legal and kind.
	if !lnull {
		if x.Op == "and" && !lb {
			return types.BoolValue(false), nil
		}
		if x.Op == "or" && lb {
			return types.BoolValue(true), nil
		}
	}
	right, err := r.eval(x.Right, c)
	if err != nil {
		return types.Null, err
	}
	rb, rnull, err := bool3(right, strings.ToUpper(x.Op))
	if err != nil {
		return types.Null, err
	}
	if x.Op == "and" {
		if (!lnull && !lb) || (!rnull && !rb) {
			return types.BoolValue(false), nil
		}
		if lnull || rnull {
			return types.Null, nil
		}
		return types.BoolValue(true), nil
	}
	if (!lnull && lb) || (!rnull && rb) {
		return types.BoolValue(true), nil
	}
	if lnull || rnull {
		return types.Null, nil
	}
	return types.BoolValue(false), nil
}

func bool3(v types.Value, op string) (b bool, isNull bool, err error) {
	if v.IsNull() {
		return false, true, nil
	}
	if v.Kind != types.BoolKind {
		return false, false, errs.TypeMismatch("argument of %s must be type boolean, not type %s", op, v.TypeName())
	}
	return v.Bool, false, nil
}

func evalArithmetic(op string, a, b types.Value) (types.Value, error) {
	if a.IsNull() || b.IsNull() {
		return types.Null, nil
	}
	if a.Kind == types.IntKind && b.Kind == types.IntKind {
		switch op {
		case "+":
			return types.IntValue(a.Int + b.Int), nil
		case "-":
			return types.IntValue(a.Int - b.Int), nil
		case "*":
			return types.IntValue(a.Int * b.Int), nil
		case "/":
			if b.Int == 0 {
				return types.Null, errs.New(errs.CodeDivisionByZero, "22012", "division by zero")
			}
			return types.IntValue(a.Int / b.Int), nil
		case "%":
			if b.Int == 0 {
				return types.Null, errs.New(errs.CodeDivisionByZero, "22012", "division by zero")
			}
			return types.IntValue(a.Int % b.Int), nil
		}
	}
	af, aok := a.AsFloat()
	bf, bok := b.AsFloat()
	if !aok || !bok {
		return types.Null, errs.TypeMismatch("operator does not exist: %s %s", a.TypeName(), b.TypeName())
	}
	switch op {
	case "+":
		return types.FloatValue(af + bf), nil
	case "-":
		return types.FloatValue(af - bf), nil
	case "*":
		return types.FloatValue(af * bf), nil
	case "/":
		if bf == 0 {
			return types.Null, errs.New(errs.CodeDivisionByZero, "22012", "division by zero")
		}
		return types.FloatValue(af / bf), nil
	case "%":
		if bf == 0 {
			return types.Null, errs.New(errs.CodeDivisionByZero, "22012", "division by zero")
		}
		return types.FloatValue(math.Mod(af, bf)), nil
	}
	return types.Null, errs.Newf(errs.CodeInternal, "XX000", "unknown arithmetic operator %q", op)
}

func valueText(v types.Value) string {
	switch v.Kind {
	case types.BoolKind:
		if v.Bool {
			return "true"
		}
		return "false"
	}
	return v.Format()
}

func (r *execRun) evalCase(x *ast.CaseExpr, c *evalContext) (types.Value, error) {
	var operand types.Value
	hasOperand := x.Operand != nil
	if hasOperand {
		v, err := r.eval(x.Operand, c)
		if err != nil {
			return types.Null, err
		}
		operand = v
	}
	for _, w := range x.Whens {
		wv, err := r.eval(w.When, c)
		if err != nil {
			return types.Null, err
		}
		match := false
		if hasOperand {
			if !operand.IsNull() && !wv.IsNull() {
				cmp, cerr := types.Compare(operand, wv)
				if cerr != nil {
					return types.Null, errs.TypeMismatch("%v", cerr)
				}
				match = cmp == 0
			}
		} else {
			if !wv.IsNull() {
				if wv.Kind != types.BoolKind {
					return types.Null, errs.TypeMismatch("argument of CASE/WHEN must be type boolean, not type %s", wv.TypeName())
				}
				match = wv.Bool
			}
		}
		if match {
			return r.eval(w.Then, c)
		}
	}
	if x.Else != nil {
		return r.eval(x.Else, c)
	}
	return types.Null, nil
}

func (r *execRun) evalIs(x *ast.IsExpr, c *evalContext) (types.Value, error) {
	v, err := r.eval(x.Expr, c)
	if err != nil {
		return types.Null, err
	}
	var b bool
	switch x.Test {
	case "null":
		b = v.IsNull()
	case "true", "false", "unknown":
		if !v.IsNull() && v.Kind != types.BoolKind {
			return types.Null, errs.TypeMismatch("argument of IS %s must be type boolean, not type %s", strings.ToUpper(x.Test), v.TypeName())
		}
		switch x.Test {
		case "true":
			b = v.Kind == types.BoolKind && v.Bool
		case "false":
			b = v.Kind == types.BoolKind && !v.Bool
		case "unknown":
			b = v.IsNull()
		}
	default:
		return types.Null, errs.New(errs.CodeInternal, "XX000", "unknown IS test")
	}
	if x.Not {
		b = !b
	}
	return types.BoolValue(b), nil
}

func (r *execRun) evalBetween(x *ast.BetweenExpr, c *evalContext) (types.Value, error) {
	v, err := r.eval(x.Expr, c)
	if err != nil {
		return types.Null, err
	}
	low, err := r.eval(x.Low, c)
	if err != nil {
		return types.Null, err
	}
	high, err := r.eval(x.High, c)
	if err != nil {
		return types.Null, err
	}
	if v.IsNull() || low.IsNull() || high.IsNull() {
		return types.Null, nil
	}
	if x.Symmetric {
		if cmp, cerr := types.Compare(low, high); cerr == nil && cmp > 0 {
			low, high = high, low
		}
	}
	c1, err := types.Compare(v, low)
	if err != nil {
		return types.Null, errs.TypeMismatch("%v", err)
	}
	c2, err := types.Compare(v, high)
	if err != nil {
		return types.Null, errs.TypeMismatch("%v", err)
	}
	b := c1 >= 0 && c2 <= 0
	if x.Not {
		b = !b
	}
	return types.BoolValue(b), nil
}

func (r *execRun) evalIn(x *ast.InExpr, c *evalContext) (types.Value, error) {
	v, err := r.eval(x.Expr, c)
	if err != nil {
		return types.Null, err
	}
	if len(x.List) == 0 {
		b := false
		if x.Not {
			b = true
		}
		return types.BoolValue(b), nil
	}
	if v.IsNull() {
		return types.Null, nil
	}
	sawNull := false
	for _, item := range x.List {
		iv, err := r.eval(item, c)
		if err != nil {
			return types.Null, err
		}
		if iv.IsNull() {
			sawNull = true
			continue
		}
		cmp, cerr := types.Compare(v, iv)
		if cerr != nil {
			return types.Null, errs.TypeMismatch("%v", cerr)
		}
		if cmp == 0 {
			if x.Not {
				return types.BoolValue(false), nil
			}
			return types.BoolValue(true), nil
		}
	}
	if sawNull {
		return types.Null, nil
	}
	return types.BoolValue(x.Not), nil
}

func (r *execRun) evalLike(x *ast.LikeExpr, c *evalContext) (types.Value, error) {
	v, err := r.eval(x.Expr, c)
	if err != nil {
		return types.Null, err
	}
	p, err := r.eval(x.Pattern, c)
	if err != nil {
		return types.Null, err
	}
	esc := "\\"
	if x.Escape != nil {
		ev, err := r.eval(x.Escape, c)
		if err != nil {
			return types.Null, err
		}
		if ev.IsNull() {
			return types.Null, nil
		}
		esc = valueText(ev)
	}
	if v.IsNull() || p.IsNull() {
		return types.Null, nil
	}
	if v.Kind != types.StringKind || p.Kind != types.StringKind {
		return types.Null, errs.TypeMismatch("operator does not exist: %s LIKE %s", v.TypeName(), p.TypeName())
	}
	if len([]rune(esc)) > 1 {
		return types.Null, errs.New(errs.CodeInvalidArgument, "22019", "invalid escape string")
	}
	escRune := rune(0)
	hasEsc := false
	if len([]rune(esc)) == 1 {
		escRune = []rune(esc)[0]
		hasEsc = true
	}
	b := likeMatch([]rune(v.Str), []rune(p.Str), escRune, hasEsc, x.ILike)
	if x.Not {
		b = !b
	}
	return types.BoolValue(b), nil
}
