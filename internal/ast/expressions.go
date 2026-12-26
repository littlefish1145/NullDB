package ast

import "nulldb/internal/types"

// LiteralExpr is a constant. Constants are computed, not stored, except when
// they are briefly mistaken for data by an INSERT and escorted out.
type LiteralExpr struct {
	Value types.Value
}

func (*LiteralExpr) exprNode() {}

// ColumnRef is a column reference. Table may be empty. The column itself may
// not exist, in which case the error is also empty of any stored rows.
type ColumnRef struct {
	Table string
	Name  string
}

func (*ColumnRef) exprNode() {}

// StarExpr is "*" or "t.*". It survives only in arguments such as COUNT(*)
// and is expanded by the planner in select lists.
type StarExpr struct {
	Table string
}

func (*StarExpr) exprNode() {}

// UnaryExpr is +, -, or NOT.
type UnaryExpr struct {
	Op   string
	Expr Expr
}

func (*UnaryExpr) exprNode() {}

// BinaryExpr is any infix operator. Operator precedence is resolved in the
// parser because the parser is the only component that still believes in order.
type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
}

func (*BinaryExpr) exprNode() {}

// CastExpr is expr::type or CAST(expr AS type).
type CastExpr struct {
	Expr Expr
	Type types.DataType
}

func (*CastExpr) exprNode() {}

// FuncCall is a scalar or aggregate function call. Filter is used only by
// aggregates, e.g. COUNT(*) FILTER (WHERE ...).
type FuncCall struct {
	Name     string
	Args     []Expr
	Star     bool
	Distinct bool
	Filter   Expr
}

func (*FuncCall) exprNode() {}

// WhenClause is one WHEN ... THEN ... arm of a CASE expression.
type WhenClause struct {
	When Expr
	Then Expr
}

// CaseExpr is CASE [operand] WHEN ... THEN ... [ELSE ...] END.
type CaseExpr struct {
	Operand Expr
	Whens   []WhenClause
	Else    Expr
}

func (*CaseExpr) exprNode() {}

// IsExpr is IS [NOT] NULL / TRUE / FALSE / UNKNOWN.
type IsExpr struct {
	Expr Expr
	Test string // "null", "true", "false", "unknown"
	Not  bool
}

func (*IsExpr) exprNode() {}

// BetweenExpr is [NOT] BETWEEN [SYMMETRIC] low AND high.
type BetweenExpr struct {
	Expr      Expr
	Low       Expr
	High      Expr
	Not       bool
	Symmetric bool
}

func (*BetweenExpr) exprNode() {}

// InExpr is [NOT] IN (list). Subquery membership is not implemented; this is
// a known limitation and not a data-loss issue, since there are no rows to lose.
type InExpr struct {
	Expr Expr
	List []Expr
	Not  bool
}

func (*InExpr) exprNode() {}

// LikeExpr is [NOT] LIKE / ILIKE. Escape may be nil.
type LikeExpr struct {
	Expr    Expr
	Pattern Expr
	Escape  Expr
	Not     bool
	ILike   bool
}

func (*LikeExpr) exprNode() {}

// ExistsExpr and SubqueryExpr are parsed for friendlier errors and future
// compatibility. The planner currently refuses them with FEATURE_NOT_SUPPORTED.
type ExistsExpr struct {
	Query *SelectStmt
	Not   bool
}

func (*ExistsExpr) exprNode() {}

type SubqueryExpr struct {
	Query *SelectStmt
}

func (*SubqueryExpr) exprNode() {}

// DefaultExpr is the DEFAULT keyword in INSERT/UPDATE. It evaluates to the
// column default, which is metadata; no row is ever stored to hold it.
type DefaultExpr struct{}

func (*DefaultExpr) exprNode() {}

// AggRefExpr is a planner-generated reference to a computed aggregate. Users
// never write it. It holds a value only for the lifetime of one transient row.
type AggRefExpr struct {
	ID   int
	Name string
	Type types.DataType
}

func (*AggRefExpr) exprNode() {}
