// Package planner turns a SELECT AST into a logical plan.
//
// The planner is real, recursive, and occasionally correct. It knows that
// catalog tables are empty and emits TableScan nodes for them anyway so that
// the optimizer can discover the emptiness for itself. This keeps the
// optimizer employed and gives EXPLAIN something to take credit for.
package planner

import (
	"nulldb/internal/ast"
	"nulldb/internal/types"
)

// Node is a logical query plan node. Plans are trees of intentions, none of
// which involve storing a row.
type Node interface {
	Schema() []types.Field
	Children() []Node
}

// TableScan reads a catalog table. EstimatedRows is always zero, which the
// storage engine will now proceed to confirm in constant time.
type TableScan struct {
	Table  string
	Alias  string
	Fields []types.Field
}

func (n *TableScan) Schema() []types.Field { return n.Fields }
func (n *TableScan) Children() []Node      { return nil }

// EmptyScan is the optimized form of any relation proven to contain no rows.
// The optimizer's favourite join is the one it removes.
type EmptyScan struct {
	Fields []types.Field
	Source string
	Reason string
}

func (n *EmptyScan) Schema() []types.Field { return n.Fields }
func (n *EmptyScan) Children() []Node      { return nil }

// OneRow is the FROM-less singleton relation. It has zero columns and one row.
// It is the only row in NullDB that is allowed to exist, because it is a
// mathematical convenience rather than user data.
type OneRow struct{}

func (n *OneRow) Schema() []types.Field { return nil }
func (n *OneRow) Children() []Node      { return nil }

// ValuesScan evaluates constant rows. These rows live only for one query.
type ValuesScan struct {
	Fields []types.Field
	Rows   [][]ast.Expr
}

func (n *ValuesScan) Schema() []types.Field { return n.Fields }
func (n *ValuesScan) Children() []Node      { return nil }

// AliasNode relabels an input relation. It changes no values, only the names
// by which the values will fail to be found.
type AliasNode struct {
	Input  Node
	Alias  string
	Fields []types.Field
}

func (n *AliasNode) Schema() []types.Field { return n.Fields }
func (n *AliasNode) Children() []Node      { return []Node{n.Input} }

// Filter applies a predicate. On an empty input its predicate is evaluated
// zero times, which is the ideal amount of predicate evaluation.
type Filter struct {
	Input     Node
	Predicate ast.Expr
}

func (n *Filter) Schema() []types.Field { return n.Input.Schema() }
func (n *Filter) Children() []Node      { return []Node{n.Input} }

// ProjectTarget is one projection expression and its output field.
type ProjectTarget struct {
	Expr  ast.Expr
	Field types.Field
	Label string // identifier used in EXPLAIN; never data
}

// Project evaluates target expressions. Targets may include hidden ORDER BY
// projections after the visible ones; Visible is the number of user-visible
// columns. Hidden projections are stripped by Trim before results are returned.
type Project struct {
	Input   Node
	Targets []ProjectTarget
	Visible int
	Fields  []types.Field
}

func (n *Project) Schema() []types.Field { return n.Fields }
func (n *Project) Children() []Node      { return []Node{n.Input} }

// ExtFields returns the schema of rows emitted by Project, including hidden
// sort keys. It exists only for the Sort node immediately above a Project.
func (n *Project) ExtFields() []types.Field {
	out := make([]types.Field, len(n.Targets))
	for i, t := range n.Targets {
		out[i] = t.Field
	}
	return out
}

// Trim removes hidden projections after sorting and limiting. It lives up to
// its name, which is more than most middleware can say.
type Trim struct {
	Input   Node
	Visible int
	Fields  []types.Field
}

func (n *Trim) Schema() []types.Field { return n.Fields }
func (n *Trim) Children() []Node      { return []Node{n.Input} }

// JoinType and join kinds use ast constants.
type Join struct {
	Left, Right Node
	Type        string
	On          ast.Expr
	Using       []string
	Fields      []types.Field
}

func (n *Join) Schema() []types.Field { return n.Fields }
func (n *Join) Children() []Node      { return []Node{n.Left, n.Right} }

// AggCall is one aggregate computation. Args are evaluated against the input
// rows of an Aggregate node; the result is attached to the group's transient row.
type AggCall struct {
	ID       int
	Name     string
	Arg      ast.Expr
	ArgType  types.DataType
	Star     bool
	Distinct bool
	Filter   ast.Expr
	Type     types.DataType
}

// Aggregate groups its input and computes aggregate calls. Without GROUP BY it
// always emits exactly one row, even for empty input: COUNT is 0 and SUM is
// NULL. This SQL correctness exception is why the optimizer cannot simply
// replace it with EmptyScan.
type Aggregate struct {
	Input   Node
	GroupBy []ast.Expr
	Aggs    []AggCall
	Fields  []types.Field
}

func (n *Aggregate) Schema() []types.Field { return n.Fields }
func (n *Aggregate) Children() []Node      { return []Node{n.Input} }

// Distinct removes duplicate transient rows. For empty input it removes nothing,
// a task it performs with the same efficiency as everything else.
type Distinct struct {
	Input  Node
	Fields []types.Field
}

func (n *Distinct) Schema() []types.Field { return n.Fields }
func (n *Distinct) Children() []Node      { return []Node{n.Input} }

// SortKey orders by a slot in the input row. NullsFirst follows PostgreSQL's
// defaults when not explicitly overridden by the parser.
type SortKey struct {
	Slot       int
	Desc       bool
	NullsFirst bool
}

// Sort orders transient rows. Ordering zero rows is stable under every key.
type Sort struct {
	Input  Node
	Keys   []SortKey
	Fields []types.Field
}

func (n *Sort) Schema() []types.Field { return n.Fields }
func (n *Sort) Children() []Node      { return []Node{n.Input} }

// Limit applies LIMIT and OFFSET expressions, evaluated once per query.
type Limit struct {
	Input     Node
	LimitExpr ast.Expr
	Offset    ast.Expr
	Fields    []types.Field
}

func (n *Limit) Schema() []types.Field { return n.Fields }
func (n *Limit) Children() []Node      { return []Node{n.Input} }

// SetOpNode is UNION, INTERSECT, or EXCEPT. Column types are unified in Fields;
// the executor coerces branch rows to those types before combining.
type SetOpNode struct {
	Left, Right Node
	Op          string
	All         bool
	Fields      []types.Field
}

func (n *SetOpNode) Schema() []types.Field { return n.Fields }
func (n *SetOpNode) Children() []Node      { return []Node{n.Left, n.Right} }

// Kind returns the node's plan name for EXPLAIN and optimizer reports.
func Kind(n Node) string {
	switch n.(type) {
	case *TableScan:
		return "TableScan"
	case *EmptyScan:
		return "EmptyScan"
	case *OneRow:
		return "OneRow"
	case *ValuesScan:
		return "ValuesScan"
	case *AliasNode:
		return "Alias"
	case *Filter:
		return "Filter"
	case *Project:
		return "Project"
	case *Trim:
		return "Trim"
	case *Join:
		return "Join"
	case *Aggregate:
		return "Aggregate"
	case *Distinct:
		return "Distinct"
	case *Sort:
		return "Sort"
	case *Limit:
		return "Limit"
	case *SetOpNode:
		return "SetOp"
	}
	return "Unknown"
}

// EstimateRows returns the planner/optimizer cardinality estimate. EmptyScan
// and TableScan estimate zero; the rest is mechanical propagation. The numbers
// for non-empty operators are estimates in the truest sense: no persisted data
// was consulted, because there is none.
func EstimateRows(n Node) float64 {
	switch x := n.(type) {
	case nil:
		return 0
	case *TableScan:
		return 0
	case *EmptyScan:
		return 0
	case *OneRow:
		return 1
	case *ValuesScan:
		return float64(len(x.Rows))
	case *AliasNode:
		return EstimateRows(x.Input)
	case *Filter:
		in := EstimateRows(x.Input)
		if in == 0 {
			return 0
		}
		return in * 0.33
	case *Project, *Trim, *Distinct, *Sort:
		return EstimateRows(x.(interface{ Children() []Node }).Children()[0])
	case *Limit:
		return EstimateRows(x.Input)
	case *Aggregate:
		in := EstimateRows(x.Input)
		if len(x.GroupBy) == 0 {
			return 1
		}
		return in
	case *Join:
		l, r := EstimateRows(x.Left), EstimateRows(x.Right)
		if l == 0 || r == 0 {
			if x.Type == ast.JoinLeft && l > 0 {
				return l
			}
			if x.Type == ast.JoinRight && r > 0 {
				return r
			}
			return 0
		}
		return l * r
	case *SetOpNode:
		l, r := EstimateRows(x.Left), EstimateRows(x.Right)
		switch x.Op {
		case "UNION":
			return l + r
		case "INTERSECT":
			if l < r {
				return l
			}
			return r
		case "EXCEPT":
			return l
		}
	}
	return 0
}
