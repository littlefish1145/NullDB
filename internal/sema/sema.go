// Package sema performs semantic analysis and type inference over the AST.
//
// Semantic analysis is where NullDB checks that an expression would have made
// sense if its result were allowed to exist. Most databases do this to protect
// data. NullDB does it out of self-respect.
package sema

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// IsAggregate reports whether name is one of the supported aggregate functions.
func IsAggregate(name string) bool {
	switch strings.ToLower(name) {
	case "count", "sum", "avg", "min", "max":
		return true
	}
	return false
}

// Infer returns the type of e in the scope described by fields. It also validates
// column references and function calls. An unknown result usually means a NULL
// or an untyped string literal, both of which are perfectly safe here because
// none of them will be stored.
func Infer(e ast.Expr, fields []types.Field) (types.DataType, error) {
	if e == nil {
		return types.TypeUnknown, errs.New(errs.CodeInternal, "XX000", "nil expression in semantic analysis")
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		switch x.Value.Kind {
		case types.NullKind:
			return types.TypeUnknown, nil
		case types.BoolKind:
			return types.TypeBoolean, nil
		case types.IntKind:
			if x.Value.Int >= -2147483648 && x.Value.Int <= 2147483647 {
				return types.TypeInteger, nil
			}
			return types.TypeBigInt, nil
		case types.FloatKind:
			return types.TypeNumeric, nil
		case types.StringKind:
			return types.TypeUnknown, nil
		}
	case *ast.ColumnRef:
		_, f, err := types.ResolveColumn(fields, x.Table, x.Name)
		if err != nil {
			return types.TypeUnknown, err
		}
		return f.Type, nil
	case *ast.AggRefExpr:
		return x.Type, nil
	case *ast.StarExpr:
		return types.TypeUnknown, errs.New(errs.CodeSyntax, "42601", "'*' is only valid as COUNT(*) or in a select list")
	case *ast.DefaultExpr:
		return types.TypeUnknown, nil
	case *ast.UnaryExpr:
		t, err := Infer(x.Expr, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		switch x.Op {
		case "not":
			return types.TypeBoolean, requireBoolOrUnknown(t, "NOT")
		case "+", "-":
			if t.Name != types.Unknown && !t.IsNumeric() {
				return types.TypeUnknown, errs.TypeMismatch("operator does not exist: %s %s", x.Op, t.Name)
			}
			if t.Name == types.Unknown {
				return types.TypeNumeric, nil
			}
			return t, nil
		}
	case *ast.BinaryExpr:
		return inferBinary(x, fields)
	case *ast.CastExpr:
		if _, err := Infer(x.Expr, fields); err != nil {
			return types.TypeUnknown, err
		}
		return x.Type, nil
	case *ast.FuncCall:
		return inferFunc(x, fields)
	case *ast.CaseExpr:
		return inferCase(x, fields)
	case *ast.IsExpr:
		if _, err := Infer(x.Expr, fields); err != nil {
			return types.TypeUnknown, err
		}
		return types.TypeBoolean, nil
	case *ast.BetweenExpr:
		t, err := Infer(x.Expr, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		for _, bound := range []ast.Expr{x.Low, x.High} {
			bt, err := Infer(bound, fields)
			if err != nil {
				return types.TypeUnknown, err
			}
			if err := checkComparable(t, bt, "BETWEEN"); err != nil {
				return types.TypeUnknown, err
			}
		}
		return types.TypeBoolean, nil
	case *ast.InExpr:
		t, err := Infer(x.Expr, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		for _, item := range x.List {
			it, err := Infer(item, fields)
			if err != nil {
				return types.TypeUnknown, err
			}
			if err := checkComparable(t, it, "IN"); err != nil {
				return types.TypeUnknown, err
			}
		}
		return types.TypeBoolean, nil
	case *ast.LikeExpr:
		t, err := Infer(x.Expr, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		pt, err := Infer(x.Pattern, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		if err := checkComparable(t, pt, "LIKE"); err != nil {
			return types.TypeUnknown, err
		}
		if x.Escape != nil {
			if _, err := Infer(x.Escape, fields); err != nil {
				return types.TypeUnknown, err
			}
		}
		return types.TypeBoolean, nil
	case *ast.ExistsExpr:
		return types.TypeUnknown, errs.NotSupported("EXISTS (subquery)")
	case *ast.SubqueryExpr:
		return types.TypeUnknown, errs.NotSupported("scalar subqueries")
	}
	return types.TypeUnknown, errs.Newf(errs.CodeInternal, "XX000", "cannot infer type of %T", e)
}

func requireBoolOrUnknown(t types.DataType, what string) error {
	if t.Name != types.Boolean && t.Name != types.Unknown {
		return errs.TypeMismatch("argument of %s must be type boolean, not type %s", what, t.Name)
	}
	return nil
}

// RequireBool validates a WHERE/HAVING/ON predicate. NULL is accepted because
// NULL is a boolean value in SQL, albeit a deeply uncommitted one.
func RequireBool(e ast.Expr, fields []types.Field, clause string) error {
	t, err := Infer(e, fields)
	if err != nil {
		return err
	}
	if t.Name != types.Boolean && t.Name != types.Unknown {
		return errs.TypeMismatch("argument of %s must be type boolean, not type %s", clause, t.Name)
	}
	return nil
}

func numericRank(t types.DataType) int {
	switch t.Name {
	case types.SmallInt:
		return 1
	case types.Integer:
		return 2
	case types.BigInt:
		return 3
	case types.Numeric:
		return 4
	case types.Real:
		return 5
	case types.Double:
		return 6
	}
	return 0
}

func rankNumeric(rank int) types.DataType {
	switch rank {
	case 1:
		return types.TypeSmallInt
	case 2:
		return types.TypeInteger
	case 3:
		return types.TypeBigInt
	case 4:
		return types.TypeNumeric
	case 5:
		return types.TypeReal
	case 6:
		return types.TypeDouble
	}
	return types.TypeUnknown
}

func combineNumeric(a, b types.DataType) (types.DataType, error) {
	if a.Name != types.Unknown && !a.IsNumeric() {
		return types.TypeUnknown, errs.TypeMismatch("operator requires numeric input, not %s", a.Name)
	}
	if b.Name != types.Unknown && !b.IsNumeric() {
		return types.TypeUnknown, errs.TypeMismatch("operator requires numeric input, not %s", b.Name)
	}
	if a.Name == types.Unknown && b.Name == types.Unknown {
		return types.TypeNumeric, nil
	}
	return rankNumeric(max(numericRank(a), numericRank(b))), nil
}

func checkComparable(a, b types.DataType, what string) error {
	if a.Name == types.Unknown || b.Name == types.Unknown || a.Name == b.Name {
		return nil
	}
	if a.IsNumeric() && b.IsNumeric() {
		return nil
	}
	if (a.Name == types.Date && (b.Name == types.Timestamp || b.Name == types.TimestampTZ)) ||
		(b.Name == types.Date && (a.Name == types.Timestamp || a.Name == types.TimestampTZ)) {
		return nil
	}
	if (a.Name == types.Timestamp || a.Name == types.TimestampTZ) && (b.Name == types.Timestamp || b.Name == types.TimestampTZ) {
		return nil
	}
	if (a.Name == types.JSON || a.Name == types.JSONB) && (b.Name == types.JSON || b.Name == types.JSONB) {
		return nil
	}
	return errs.TypeMismatch("operator does not exist: %s %s", a.Name, b.Name).WithDetail(what + " operands have incompatible types.")
}

func inferBinary(x *ast.BinaryExpr, fields []types.Field) (types.DataType, error) {
	lt, err := Infer(x.Left, fields)
	if err != nil {
		return types.TypeUnknown, err
	}
	rt, err := Infer(x.Right, fields)
	if err != nil {
		return types.TypeUnknown, err
	}
	switch x.Op {
	case "and", "or":
		if err := requireBoolOrUnknown(lt, strings.ToUpper(x.Op)); err != nil {
			return types.TypeUnknown, err
		}
		if err := requireBoolOrUnknown(rt, strings.ToUpper(x.Op)); err != nil {
			return types.TypeUnknown, err
		}
		return types.TypeBoolean, nil
	case "=", "<>", "!=", "<", "<=", ">", ">=", "is distinct from", "is not distinct from":
		if err := checkComparable(lt, rt, x.Op); err != nil {
			return types.TypeUnknown, err
		}
		return types.TypeBoolean, nil
	case "||":
		return types.TypeText, nil
	case "+", "-", "*", "/", "%":
		return combineNumeric(lt, rt)
	}
	return types.TypeUnknown, errs.Newf(errs.CodeSyntax, "42883", "operator does not exist: %s", x.Op)
}

func inferFunc(x *ast.FuncCall, fields []types.Field) (types.DataType, error) {
	name := strings.ToLower(x.Name)
	if IsAggregate(name) {
		return inferAggregate(x, fields)
	}
	argTypes := make([]types.DataType, 0, len(x.Args))
	for _, a := range x.Args {
		t, err := Infer(a, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		argTypes = append(argTypes, t)
	}
	need := func(min, max int) error {
		n := len(x.Args)
		if n < min || (max >= 0 && n > max) {
			return errs.Newf(errs.CodeUndefinedObject, "42883", "function %s does not exist with %d argument(s)", name, n)
		}
		return nil
	}
	switch name {
	case "coalesce":
		if err := need(1, -1); err != nil {
			return types.TypeUnknown, err
		}
		out := types.TypeUnknown
		for _, t := range argTypes {
			out = types.CommonType(out, t)
		}
		return out, nil
	case "nullif":
		if err := need(2, 2); err != nil {
			return types.TypeUnknown, err
		}
		if err := checkComparable(argTypes[0], argTypes[1], "NULLIF"); err != nil {
			return types.TypeUnknown, err
		}
		return argTypes[0], nil
	case "greatest", "least":
		if err := need(1, -1); err != nil {
			return types.TypeUnknown, err
		}
		out := argTypes[0]
		for _, t := range argTypes[1:] {
			if err := checkComparable(out, t, strings.ToUpper(name)); err != nil {
				return types.TypeUnknown, err
			}
			out = types.CommonType(out, t)
		}
		return out, nil
	case "lower", "upper", "substr", "substring", "trim", "btrim", "ltrim", "rtrim", "replace", "concat", "concat_ws", "repeat", "reverse", "left", "right", "md5", "to_char", "chr", "initcap":
		return types.TypeText, nil
	case "length", "char_length", "character_length", "octet_length", "bit_length", "strpos", "position", "ascii":
		return types.TypeInteger, nil
	case "abs", "sign":
		if err := need(1, 1); err != nil {
			return types.TypeUnknown, err
		}
		return argTypes[0], nil
	case "round", "trunc":
		if len(argTypes) == 0 || len(argTypes) > 2 {
			return types.TypeUnknown, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s does not exist with %d argument(s)", name, len(argTypes))
		}
		if argTypes[0].Name == types.Double || argTypes[0].Name == types.Real {
			return types.TypeDouble, nil
		}
		return types.TypeNumeric, nil
	case "ceil", "ceiling", "floor", "sqrt", "power", "pow", "exp", "ln", "log", "mod", "sin", "cos", "tan":
		return types.TypeDouble, nil
	case "random", "pi":
		return types.TypeDouble, nil
	case "now", "current_timestamp", "transaction_timestamp", "statement_timestamp", "clock_timestamp":
		return types.TypeTimestampTZ, nil
	case "current_date":
		return types.TypeDate, nil
	case "current_time", "localtime", "localtimestamp":
		return types.TypeTime, nil
	case "current_user", "session_user", "current_role", "version", "pg_typeof":
		return types.TypeText, nil
	case "null":
		return types.TypeUnknown, nil
	}
	return types.TypeUnknown, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s does not exist", name).
		WithHint("Supported scalar functions include lower, upper, length, abs, round, coalesce, and nullif.")
}

func inferAggregate(x *ast.FuncCall, fields []types.Field) (types.DataType, error) {
	name := strings.ToLower(x.Name)
	if x.Star && name != "count" {
		return types.TypeUnknown, errs.Newf(errs.CodeSyntax, "42809", "%s(*) is not supported; only COUNT(*) accepts *", strings.ToUpper(name))
	}
	if x.Star && x.Distinct {
		return types.TypeUnknown, errs.New(errs.CodeSyntax, "42601", "COUNT(DISTINCT *) is not allowed")
	}
	if !x.Star && len(x.Args) != 1 {
		return types.TypeUnknown, errs.Newf(errs.CodeUndefinedObject, "42883", "aggregate %s requires exactly one argument", strings.ToUpper(name))
	}
	if x.Filter != nil {
		if err := RequireBool(x.Filter, fields, "FILTER"); err != nil {
			return types.TypeUnknown, err
		}
	}
	if x.Star {
		return types.TypeBigInt, nil
	}
	arg := x.Args[0]
	if hasAggregate(arg) {
		return types.TypeUnknown, errs.New(errs.CodeSyntax, "42803", "aggregate function calls cannot be nested")
	}
	t, err := Infer(arg, fields)
	if err != nil {
		return types.TypeUnknown, err
	}
	switch name {
	case "count":
		return types.TypeBigInt, nil
	case "sum":
		if t.Name != types.Unknown && !t.IsNumeric() {
			return types.TypeUnknown, errs.TypeMismatch("function sum(%s) does not exist", t.Name)
		}
		switch t.Name {
		case types.Real:
			return types.TypeReal, nil
		case types.Double:
			return types.TypeDouble, nil
		case types.SmallInt, types.Integer, types.BigInt:
			return types.TypeBigInt, nil
		}
		return types.TypeNumeric, nil
	case "avg":
		if t.Name != types.Unknown && !t.IsNumeric() {
			return types.TypeUnknown, errs.TypeMismatch("function avg(%s) does not exist", t.Name)
		}
		if t.Name == types.Real || t.Name == types.Double {
			return types.TypeDouble, nil
		}
		return types.TypeNumeric, nil
	case "min", "max":
		if err := checkComparable(t, t, strings.ToUpper(name)); err != nil {
			return types.TypeUnknown, err
		}
		return t, nil
	}
	return types.TypeUnknown, errs.Newf(errs.CodeInternal, "XX000", "unhandled aggregate %s", name)
}

func inferCase(x *ast.CaseExpr, fields []types.Field) (types.DataType, error) {
	var operandType types.DataType
	if x.Operand != nil {
		t, err := Infer(x.Operand, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		operandType = t
	}
	out := types.TypeUnknown
	for _, w := range x.Whens {
		wt, err := Infer(w.When, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		if x.Operand != nil {
			if err := checkComparable(operandType, wt, "CASE"); err != nil {
				return types.TypeUnknown, err
			}
		} else if wt.Name != types.Boolean && wt.Name != types.Unknown {
			return types.TypeUnknown, errs.TypeMismatch("argument of CASE/WHEN must be type boolean, not type %s", wt.Name)
		}
		tt, err := Infer(w.Then, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		out = types.CommonType(out, tt)
	}
	if x.Else != nil {
		et, err := Infer(x.Else, fields)
		if err != nil {
			return types.TypeUnknown, err
		}
		out = types.CommonType(out, et)
	}
	return out, nil
}

func hasAggregate(e ast.Expr) bool {
	found := false
	walkExpr(e, func(x ast.Expr) bool {
		if fc, ok := x.(*ast.FuncCall); ok && IsAggregate(strings.ToLower(fc.Name)) {
			found = true
			return false
		}
		return true
	})
	return found
}

// walkExpr visits e and every subexpression, including aggregates' arguments.
// If fn returns false for a node, its children are not visited.
func walkExpr(e ast.Expr, fn func(ast.Expr) bool) {
	if e == nil || !fn(e) {
		return
	}
	switch x := e.(type) {
	case *ast.UnaryExpr:
		walkExpr(x.Expr, fn)
	case *ast.BinaryExpr:
		walkExpr(x.Left, fn)
		walkExpr(x.Right, fn)
	case *ast.CastExpr:
		walkExpr(x.Expr, fn)
	case *ast.FuncCall:
		for _, a := range x.Args {
			walkExpr(a, fn)
		}
		walkExpr(x.Filter, fn)
	case *ast.CaseExpr:
		walkExpr(x.Operand, fn)
		for _, w := range x.Whens {
			walkExpr(w.When, fn)
			walkExpr(w.Then, fn)
		}
		walkExpr(x.Else, fn)
	case *ast.IsExpr:
		walkExpr(x.Expr, fn)
	case *ast.BetweenExpr:
		walkExpr(x.Expr, fn)
		walkExpr(x.Low, fn)
		walkExpr(x.High, fn)
	case *ast.InExpr:
		walkExpr(x.Expr, fn)
		for _, a := range x.List {
			walkExpr(a, fn)
		}
	case *ast.LikeExpr:
		walkExpr(x.Expr, fn)
		walkExpr(x.Pattern, fn)
		walkExpr(x.Escape, fn)
	}
}

// ContainsAggregate reports whether e contains an aggregate call.
func ContainsAggregate(e ast.Expr) bool { return hasAggregate(e) }

// WalkExpr exposes expression traversal to the planner. Returning false from fn
// stops descent into that node's children.
func WalkExpr(e ast.Expr, fn func(ast.Expr) bool) { walkExpr(e, fn) }

// ExprEqual compares two AST expressions structurally. Parentheses were dropped
// by the parser, so (a+b) and a+b are already equal. This is used for GROUP BY
// and DISTINCT ON matching, where syntactic equality is the SQL standard's
// favourite kind of equality.
func ExprEqual(a, b ast.Expr) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case *ast.LiteralExpr:
		y, ok := b.(*ast.LiteralExpr)
		return ok && x.Value == y.Value
	case *ast.ColumnRef:
		y, ok := b.(*ast.ColumnRef)
		return ok && x.Table == y.Table && x.Name == y.Name
	case *ast.StarExpr:
		y, ok := b.(*ast.StarExpr)
		return ok && x.Table == y.Table
	case *ast.DefaultExpr:
		_, ok := b.(*ast.DefaultExpr)
		return ok
	case *ast.AggRefExpr:
		y, ok := b.(*ast.AggRefExpr)
		return ok && x.ID == y.ID
	case *ast.UnaryExpr:
		y, ok := b.(*ast.UnaryExpr)
		return ok && x.Op == y.Op && ExprEqual(x.Expr, y.Expr)
	case *ast.BinaryExpr:
		y, ok := b.(*ast.BinaryExpr)
		return ok && x.Op == y.Op && ExprEqual(x.Left, y.Left) && ExprEqual(x.Right, y.Right)
	case *ast.CastExpr:
		y, ok := b.(*ast.CastExpr)
		return ok && x.Type == y.Type && ExprEqual(x.Expr, y.Expr)
	case *ast.FuncCall:
		y, ok := b.(*ast.FuncCall)
		if !ok || strings.ToLower(x.Name) != strings.ToLower(y.Name) || x.Star != y.Star || x.Distinct != y.Distinct || len(x.Args) != len(y.Args) || !ExprEqual(x.Filter, y.Filter) {
			return false
		}
		for i := range x.Args {
			if !ExprEqual(x.Args[i], y.Args[i]) {
				return false
			}
		}
		return true
	case *ast.CaseExpr:
		y, ok := b.(*ast.CaseExpr)
		if !ok || !ExprEqual(x.Operand, y.Operand) || !ExprEqual(x.Else, y.Else) || len(x.Whens) != len(y.Whens) {
			return false
		}
		for i := range x.Whens {
			if !ExprEqual(x.Whens[i].When, y.Whens[i].When) || !ExprEqual(x.Whens[i].Then, y.Whens[i].Then) {
				return false
			}
		}
		return true
	case *ast.IsExpr:
		y, ok := b.(*ast.IsExpr)
		return ok && x.Test == y.Test && x.Not == y.Not && ExprEqual(x.Expr, y.Expr)
	case *ast.BetweenExpr:
		y, ok := b.(*ast.BetweenExpr)
		return ok && x.Not == y.Not && x.Symmetric == y.Symmetric && ExprEqual(x.Expr, y.Expr) && ExprEqual(x.Low, y.Low) && ExprEqual(x.High, y.High)
	case *ast.InExpr:
		y, ok := b.(*ast.InExpr)
		if !ok || x.Not != y.Not || !ExprEqual(x.Expr, y.Expr) || len(x.List) != len(y.List) {
			return false
		}
		for i := range x.List {
			if !ExprEqual(x.List[i], y.List[i]) {
				return false
			}
		}
		return true
	case *ast.LikeExpr:
		y, ok := b.(*ast.LikeExpr)
		return ok && x.Not == y.Not && x.ILike == y.ILike && ExprEqual(x.Expr, y.Expr) && ExprEqual(x.Pattern, y.Pattern) && ExprEqual(x.Escape, y.Escape)
	}
	return false
}
