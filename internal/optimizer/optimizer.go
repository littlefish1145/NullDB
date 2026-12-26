// Package optimizer contains NullDB's query optimizer, a genuine rule-based
// optimizer with a mathematically boring goal: prove that the answer is empty
// and stop working.
//
// NullDB's core axiom says every user table contains zero rows. A relational
// algebra in which every base relation is empty is unusually pleasant. The
// optimizer knows the following identities (Filter = filter, Project = project, JOIN = join,
// Aggregate = aggregate, Sort = sort, Limit = limit, Distinct = distinct):
//
//	Filter_p(EMPTY) = EMPTY                     Project_L(EMPTY) = EMPTY
//	EMPTY JOIN R = R JOIN EMPTY = EMPTY              EMPTY x R = R x EMPTY = EMPTY
//	Sort(EMPTY) = EMPTY                       Limit_k(EMPTY) = EMPTY
//	Distinct(EMPTY) = EMPTY                       EMPTY UNION EMPTY = EMPTY
//	EMPTY INTERSECT R = R INTERSECT EMPTY = EMPTY              EMPTY - R = EMPTY
//	Aggregate_{G,agg}(EMPTY) = EMPTY  when G != EMPTY   (Aggregate_{EMPTY,agg}(EMPTY) = one row, NOT empty)
//
// The last line is why aggregation without GROUP BY is never replaced by
// EmptyScan: COUNT must return 0, SUM must return NULL. The optimizer is lazy
// but it is not dishonest.
package optimizer

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

// Step is one rewrite with its justification. Steps are kept for EXPLAIN and
// for the auditors, who enjoy reading about work that was not done.
type Step struct {
	Rule   string `json:"rule"`
	Before string `json:"before"`
	After  string `json:"after"`
	Proof  string `json:"proof"`
}

// Report is the optimizer's output: the rewritten plan, the original plan, and
// the paper trail proving that less is more and zero is best.
type Report struct {
	Original  planner.Node
	Optimized planner.Node
	Steps     []Step
	Axiom     string
}

// Optimize rewrites plan into an equivalent plan with fewer operations over
// provably empty relations. It is confluent in the only sense that matters:
// once a relation is EmptyScan, no rule ever makes it less empty.
func Optimize(plan planner.Node) *Report {
	r := &Report{
		Original: plan,
		Axiom:    "Axiom 1: every user table contains zero rows. NullDB's storage engine never stores rows, so no user table can ever contain one.",
	}
	r.Optimized = r.optimize(plan)
	return r
}

func (r *Report) add(rule string, n planner.Node, after planner.Node, proof string) {
	r.Steps = append(r.Steps, Step{
		Rule:   rule,
		Before: Summary(n),
		After:  Summary(after),
		Proof:  proof,
	})
}

func (r *Report) optimize(n planner.Node) planner.Node {
	switch x := n.(type) {
	case *planner.TableScan:
		e := &planner.EmptyScan{
			Fields: x.Fields,
			Source: x.Table,
			Reason: "TableScan eliminated: every user table is provably empty (Axiom 1)",
		}
		r.add("TableScanToEmptyScan", x, e, "Axiom 1: table "+x.Table+" contains zero rows, so scanning it returns EMPTY.")
		return e

	case *planner.EmptyScan:
		return x

	case *planner.OneRow:
		return x

	case *planner.ValuesScan:
		if len(x.Rows) == 0 {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "VALUES", Reason: "VALUES with zero rows is the empty relation"}
			r.add("EmptyValuesToEmptyScan", x, e, "A VALUES list with no rows denotes EMPTY.")
			return e
		}
		return x

	case *planner.AliasNode:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: x.Alias, Reason: "relabelling an empty relation leaves it empty"}
			r.add("AliasOverEmpty", x, e, "Renaming the attributes of EMPTY yields EMPTY; column names are metadata, rows are absent.")
			return e
		}
		return &planner.AliasNode{Input: in, Alias: x.Alias, Fields: x.Fields}

	case *planner.Filter:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Schema(), Source: "Filter", Reason: "selection over an empty relation is empty"}
			r.add("FilterOverEmpty", x, e, "Filter_p(EMPTY) = EMPTY for every predicate p, including p = TRUE and p = NULL.")
			return e
		}
		if v, known := constPredicate(x.Predicate); known {
			if !v {
				e := &planner.EmptyScan{Fields: x.Schema(), Source: "Filter", Reason: "constant false predicate"}
				r.add("FoldFalseFilter", &planner.Filter{Input: in, Predicate: x.Predicate}, e, "Filter_FALSE(R) = EMPTY for every relation R.")
				return e
			}
			r.add("RemoveTrueFilter", &planner.Filter{Input: in, Predicate: x.Predicate}, in, "Filter_TRUE(R) = R; the predicate cannot reject a tuple.")
			return in
		}
		return &planner.Filter{Input: in, Predicate: x.Predicate}

	case *planner.Project:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Project", Reason: "projection of an empty relation is empty"}
			r.add("ProjectOverEmpty", x, e, "Project_L(EMPTY) = EMPTY; there are no tuples to extend or discard.")
			return e
		}
		return &planner.Project{Input: in, Targets: x.Targets, Visible: x.Visible, Fields: x.Fields}

	case *planner.Trim:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Trim", Reason: "removing hidden columns from an empty relation leaves it empty"}
			r.add("TrimOverEmpty", x, e, "Trim only removes columns; it cannot create a tuple, so Trim(EMPTY) = EMPTY.")
			return e
		}
		return &planner.Trim{Input: in, Visible: x.Visible, Fields: x.Fields}

	case *planner.Distinct:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Distinct", Reason: "duplicate elimination on an empty relation is empty"}
			r.add("DistinctOverEmpty", x, e, "Distinct(EMPTY) = EMPTY; all zero rows are already distinct in the only way that matters.")
			return e
		}
		return &planner.Distinct{Input: in, Fields: x.Fields}

	case *planner.Sort:
		in := r.optimize(x.Input)
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Sort", Reason: "sorting an empty relation is empty"}
			r.add("SortOverEmpty", x, e, "Sort(EMPTY) = EMPTY; the empty sequence is sorted under every key, so no comparisons are needed.")
			return e
		}
		return &planner.Sort{Input: in, Keys: x.Keys, Fields: x.Fields}

	case *planner.Limit:
		in := r.optimize(x.Input)
		if k, ok := constNonNegInt(x.LimitExpr); ok && k == 0 {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Limit", Reason: "LIMIT 0 returns no rows regardless of its input"}
			r.add("LimitZeroToEmpty", &planner.Limit{Input: in, LimitExpr: x.LimitExpr, Offset: x.Offset, Fields: x.Fields}, e, "Limit_0(R) = EMPTY for every relation R; OFFSET cannot resurrect a tuple.")
			return e
		}
		if isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Limit", Reason: "limit or offset of an empty relation is empty"}
			r.add("LimitOverEmpty", x, e, "Limit_k(EMPTY) = EMPTY for every k >= 0; skipping rows that do not exist changes nothing.")
			return e
		}
		return &planner.Limit{Input: in, LimitExpr: x.LimitExpr, Offset: x.Offset, Fields: x.Fields}

	case *planner.Aggregate:
		in := r.optimize(x.Input)
		if len(x.GroupBy) > 0 && isEmpty(in) {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Aggregate", Reason: "grouped aggregation over an empty relation produces no groups"}
			r.add("GroupedAggregateOverEmpty", &planner.Aggregate{Input: in, GroupBy: x.GroupBy, Aggs: x.Aggs, Fields: x.Fields}, e, "Aggregate_{G,agg}(EMPTY) = EMPTY when G is non-empty: there is no group key to emit.")
			return e
		}
		// Ungrouped aggregation of EMPTY is one row (COUNT=0, SUM=NULL). It is
		// deliberately NOT rewritten to EmptyScan.
		return &planner.Aggregate{Input: in, GroupBy: x.GroupBy, Aggs: x.Aggs, Fields: x.Fields}

	case *planner.Join:
		left := r.optimize(x.Left)
		right := r.optimize(x.Right)
		le, re := isEmpty(left), isEmpty(right)
		collapse := false
		reason := ""
		proof := ""
		switch x.Type {
		case ast.JoinInner, ast.JoinCross:
			if le || re {
				collapse = true
				reason = "inner/cross join with an empty input is empty"
				proof = "For inner and cross joins, EMPTY JOIN R = R JOIN EMPTY = EMPTY: no pair can contain a tuple from the empty side."
			}
		case ast.JoinLeft:
			if le {
				collapse = true
				reason = "left outer join with an empty left input is empty"
				proof = "R LEFT JOIN S = EMPTY when R = EMPTY; outer padding adds NULLs to rows, and there are no rows to pad."
			}
		case ast.JoinRight:
			if re {
				collapse = true
				reason = "right outer join with an empty right input is empty"
				proof = "R RIGHT JOIN S = EMPTY when S = EMPTY; outer padding adds NULLs to rows, and there are no rows to pad."
			}
		case ast.JoinFull:
			if le && re {
				collapse = true
				reason = "full outer join of two empty inputs is empty"
				proof = "EMPTY FULL JOIN EMPTY = EMPTY; neither side has a row to preserve or pad."
			}
		}
		if !collapse && (x.Type == ast.JoinInner || x.Type == ast.JoinCross) && x.On != nil {
			if v, known := constPredicate(x.On); known && !v {
				collapse = true
				reason = "join condition is constantly false"
				proof = "Filter_FALSE(L x R) = EMPTY; no pair of tuples can satisfy the join condition."
			}
		}
		if collapse {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "Join", Reason: reason}
			r.add("JoinWithEmptyToEmpty", &planner.Join{Left: left, Right: right, Type: x.Type, On: x.On, Using: x.Using, Fields: x.Fields}, e, proof)
			return e
		}
		return &planner.Join{Left: left, Right: right, Type: x.Type, On: x.On, Using: x.Using, Fields: x.Fields}

	case *planner.SetOpNode:
		left := r.optimize(x.Left)
		right := r.optimize(x.Right)
		le, re := isEmpty(left), isEmpty(right)
		collapse := false
		proof := ""
		switch x.Op {
		case "UNION":
			collapse = le && re
			proof = "EMPTY UNION EMPTY = EMPTY; both branches are empty."
		case "INTERSECT":
			collapse = le || re
			proof = "EMPTY INTERSECT R = R INTERSECT EMPTY = EMPTY; a row would have to belong to the empty branch."
		case "EXCEPT":
			collapse = le
			proof = "EMPTY - R = EMPTY; set difference removes rows from the left input, and there are none."
		}
		if collapse {
			e := &planner.EmptyScan{Fields: x.Fields, Source: "SetOp", Reason: x.Op + " over empty input is empty"}
			r.add("SetOpOverEmpty", &planner.SetOpNode{Left: left, Right: right, Op: x.Op, All: x.All, Fields: x.Fields}, e, proof)
			return e
		}
		return &planner.SetOpNode{Left: left, Right: right, Op: x.Op, All: x.All, Fields: x.Fields}
	}
	// Unknown node types are returned untouched. This branch is unreachable for
	// plans produced by the planner, like every deadline in this company.
	return n
}

func isEmpty(n planner.Node) bool {
	_, ok := n.(*planner.EmptyScan)
	return ok
}

// constPredicate recognizes constant boolean predicates in the tiny grammar
// the planner emits for constants. It is a global optimizer in miniature: it
// knows FALSE and NULL are not TRUE.
func constPredicate(e ast.Expr) (value bool, known bool) {
	if e == nil {
		return false, false
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		switch x.Value.Kind {
		case types.NullKind:
			return false, true
		case types.BoolKind:
			return x.Value.Bool, true
		}
	case *ast.UnaryExpr:
		if x.Op == "not" {
			if v, ok := constPredicate(x.Expr); ok {
				return !v, true
			}
		}
	case *ast.BinaryExpr:
		if x.Op == "and" || x.Op == "or" {
			lv, lok := constPredicate(x.Left)
			rv, rok := constPredicate(x.Right)
			if lok && rok {
				if x.Op == "and" {
					return lv && rv, true
				}
				return lv || rv, true
			}
			if x.Op == "and" && ((lok && !lv) || (rok && !rv)) {
				return false, true
			}
			if x.Op == "or" && ((lok && lv) || (rok && rv)) {
				return true, true
			}
		}
	}
	return false, false
}

func constNonNegInt(e ast.Expr) (int64, bool) {
	if e == nil {
		return 0, false
	}
	lit, ok := e.(*ast.LiteralExpr)
	if !ok || lit.Value.Kind != types.IntKind || lit.Value.Int < 0 {
		return 0, false
	}
	return lit.Value.Int, true
}

// Summary returns a compact one-line description of a node for reports.
func Summary(n planner.Node) string {
	if n == nil {
		return "<nil>"
	}
	switch x := n.(type) {
	case *planner.TableScan:
		return "TableScan(" + x.Table + ")"
	case *planner.EmptyScan:
		if x.Source != "" {
			return "EmptyScan(source=" + x.Source + ")"
		}
		return "EmptyScan"
	case *planner.AliasNode:
		return "Alias(" + x.Alias + ")"
	case *planner.Join:
		return "Join(" + x.Type + ")"
	case *planner.SetOpNode:
		return "SetOp(" + x.Op + ")"
	case *planner.Aggregate:
		return "Aggregate(groups=" + itoa(len(x.GroupBy)) + ")"
	case *planner.Project:
		return "Project(cols=" + itoa(x.Visible) + ")"
	case *planner.Limit:
		return "Limit"
	case *planner.Sort:
		return "Sort(keys=" + itoa(len(x.Keys)) + ")"
	}
	return planner.Kind(n)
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

// ProofSummary joins the proof justifications for textual EXPLAIN output.
func (r *Report) ProofSummary() string {
	if r == nil || len(r.Steps) == 0 {
		return "No rewrite was necessary; the plan was already as empty as it could be."
	}
	var b strings.Builder
	for i, s := range r.Steps {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(s.Proof)
	}
	return b.String()
}
