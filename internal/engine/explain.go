package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/optimizer"
	"nulldb/internal/planner"
)

// This file implements EXPLAIN and EXPLAIN ANALYZE.
//
// EXPLAIN is where NullDB's optimizer shows its work: every table scan is
// rewritten to an EmptyScan by Axiom 1, joins over empty inputs collapse, and
// filters over zero rows are discarded with a proof. EXPLAIN ANALYZE really
// executes the optimized plan and reports measured per-node actual row counts.
// The measurements are honest: they are zero because the tables are empty.
//
// EXPLAIN NOTHING is the only statement whose plan is shorter than its output.

// PlanNodeInfo is a machine-readable plan tree node for JSON output.
type PlanNodeInfo struct {
	Node          string         `json:"node"`
	Detail        string         `json:"detail,omitempty"`
	EstimatedRows float64        `json:"estimated_rows"`
	ActualRows    *int64         `json:"actual_rows,omitempty"`
	Children      []PlanNodeInfo `json:"children,omitempty"`
}

// ExplainDetails is the structured payload attached to an EXPLAIN result.
type ExplainDetails struct {
	Analyze                        bool           `json:"analyze"`
	Plan                           string         `json:"plan"`
	Tree                           []PlanNodeInfo `json:"tree,omitempty"`
	Proof                          []string       `json:"proof"`
	Axiom                          string         `json:"axiom,omitempty"`
	EstimatedRows                  float64        `json:"estimated_rows"`
	ActualRows                     *int64         `json:"actual_rows,omitempty"`
	RowsEmotionallyPreparedToExist float64        `json:"rows_emotionally_prepared_to_exist"`
	PlanningTimeMicros             int64          `json:"planning_time_us"`
	ExecutionTimeMicros            int64          `json:"execution_time_us,omitempty"`
}

// nodeDetail returns the human-readable parenthetical for a plan node. It
// includes only schema and plan structure, never values.
func nodeDetail(n planner.Node) string {
	switch x := n.(type) {
	case *planner.TableScan:
		if x.Alias != "" && x.Alias != x.Table {
			return fmt.Sprintf("table=%s alias=%s", x.Table, x.Alias)
		}
		return "table=" + x.Table
	case *planner.EmptyScan:
		if x.Source != "" {
			return "source=" + x.Source
		}
		return ""
	case *planner.ValuesScan:
		return fmt.Sprintf("constant rows=%d columns=%d (transient)", len(x.Rows), len(x.Fields))
	case *planner.AliasNode:
		return "alias=" + x.Alias
	case *planner.Filter:
		return "predicate evaluated on 0 rows at most"
	case *planner.Project:
		return fmt.Sprintf("targets=%d visible=%d", len(x.Targets), x.Visible)
	case *planner.Trim:
		return fmt.Sprintf("visible=%d", x.Visible)
	case *planner.Join:
		return "type=" + x.Type
	case *planner.Aggregate:
		if len(x.GroupBy) == 0 {
			return fmt.Sprintf("ungrouped aggregates=%d (emits 1 row on empty input)", len(x.Aggs))
		}
		return fmt.Sprintf("group_by=%d aggregates=%d", len(x.GroupBy), len(x.Aggs))
	case *planner.Distinct:
		return "deduplicate transient rows"
	case *planner.Sort:
		return fmt.Sprintf("keys=%d", len(x.Keys))
	case *planner.Limit:
		return "limit/offset"
	case *planner.SetOpNode:
		all := ""
		if x.All {
			all = " all"
		}
		return "op=" + x.Op + all
	}
	return ""
}

func planNodeInfo(n planner.Node, actual map[planner.Node]int64, analyze bool) PlanNodeInfo {
	info := PlanNodeInfo{
		Node:          planner.Kind(n),
		Detail:        nodeDetail(n),
		EstimatedRows: planner.EstimateRows(n),
	}
	if analyze {
		v := int64(0)
		if actual != nil {
			v = actual[n]
		}
		info.ActualRows = &v
	}
	for _, c := range n.Children() {
		info.Children = append(info.Children, planNodeInfo(c, actual, analyze))
	}
	return info
}

// formatRows prints an estimated row count without a trailing .0 on integers.
func formatRows(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// renderPlanTree writes the indented plan with estimates and, when measured,
// actual row counts. The measurements come from the executor's per-node map.
func renderPlanTree(b *strings.Builder, n planner.Node, actual map[planner.Node]int64, analyze bool, depth int) {
	if depth > 0 {
		b.WriteString(strings.Repeat("  ", depth-1))
		b.WriteString("->  ")
	}
	b.WriteString(planner.Kind(n))
	if d := nodeDetail(n); d != "" {
		b.WriteString("  (")
		b.WriteString(d)
		b.WriteString(")")
	}
	fmt.Fprintf(b, "  [estimated rows=%s]", formatRows(planner.EstimateRows(n)))
	if analyze {
		v := int64(0)
		if actual != nil {
			v = actual[n]
		}
		fmt.Fprintf(b, "  [actual rows=%d]", v)
	}
	b.WriteByte('\n')
	for _, c := range n.Children() {
		renderPlanTree(b, c, actual, analyze, depth+1)
	}
}

// proofLines converts optimizer steps into one proof line per rule. With no
// rewrites, the absence of steps is itself reported honestly.
func proofLines(rep *optimizer.Report) []string {
	if rep == nil || len(rep.Steps) == 0 {
		return []string{"No rewrite was necessary; the plan was already as empty as it could be."}
	}
	out := make([]string, 0, len(rep.Steps))
	for _, s := range rep.Steps {
		out = append(out, fmt.Sprintf("%s: %s => %s -- %s", s.Rule, s.Before, s.After, s.Proof))
	}
	return out
}

// execExplain handles EXPLAIN and EXPLAIN ANALYZE. Only SELECT (including WITH
// and VALUES) can be explained; explaining DDL or DML would require describing
// an absence of a query plan, which is what EXPLAIN NOTHING is for.
func (db *DB) execExplain(ctx context.Context, s *ast.ExplainStmt) (Result, error) {
	if s.Nothing {
		return explainNothing(s), nil
	}
	if s.Statement == nil {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "EXPLAIN requires a statement or NOTHING")
	}
	sel, ok := s.Statement.(*ast.SelectStmt)
	if !ok {
		return Result{}, errs.Newf(errs.CodeNotSupported, "0A000", "EXPLAIN is only supported for SELECT, WITH, and VALUES (got %T); try EXPLAIN NOTHING", s.Statement)
	}

	planStart := time.Now()
	plan, err := planner.Build(db.cat, sel)
	if err != nil {
		return Result{}, err
	}
	rep := optimizer.Optimize(plan)
	planningMicros := time.Since(planStart).Microseconds()

	details := ExplainDetails{
		Analyze:            s.Analyze,
		Tree:               []PlanNodeInfo{planNodeInfo(rep.Optimized, nil, false)},
		Proof:              proofLines(rep),
		Axiom:              rep.Axiom,
		EstimatedRows:      planner.EstimateRows(rep.Optimized),
		PlanningTimeMicros: planningMicros,
	}
	details.RowsEmotionallyPreparedToExist = details.EstimatedRows

	var actual map[planner.Node]int64
	actualRows := int64(0)
	if s.Analyze {
		execStart := time.Now()
		res, err := db.exec.Execute(ctx, rep.Optimized)
		if err != nil {
			return Result{}, err
		}
		details.ExecutionTimeMicros = time.Since(execStart).Microseconds()
		actual = res.Actual
		actualRows = int64(len(res.Rows))
		details.ActualRows = &actualRows
		details.Tree = []PlanNodeInfo{planNodeInfo(rep.Optimized, actual, true)}
	}

	var b strings.Builder
	if s.Analyze {
		b.WriteString("EXPLAIN ANALYZE\n")
	} else {
		b.WriteString("EXPLAIN\n")
	}
	renderPlanTree(&b, rep.Optimized, actual, s.Analyze, 0)
	b.WriteString("Proof:\n")
	for _, p := range details.Proof {
		b.WriteString("  - " + p + "\n")
	}
	if details.Axiom != "" {
		b.WriteString("Axiom: " + details.Axiom + "\n")
	}
	fmt.Fprintf(&b, "Estimated rows: %s\n", formatRows(details.EstimatedRows))
	if s.Analyze {
		fmt.Fprintf(&b, "Actual rows: %d (measured by executing the plan; all transient)\n", actualRows)
	}
	fmt.Fprintf(&b, "Rows emotionally prepared to exist: %s\n", formatRows(details.RowsEmotionallyPreparedToExist))
	fmt.Fprintf(&b, "Planning time: %d us\n", details.PlanningTimeMicros)
	if s.Analyze {
		fmt.Fprintf(&b, "Execution time: %d us\n", details.ExecutionTimeMicros)
	}
	details.Plan = b.String()

	command := "EXPLAIN"
	message := "plan produced; no rows were read"
	if s.Analyze {
		command = "EXPLAIN ANALYZE"
		message = fmt.Sprintf("plan executed; %d transient row(s) produced, 0 stored", actualRows)
	}
	return Result{
		Kind:    "explain",
		Command: command,
		Message: message,
		Text:    details.Plan,
		Details: details,
	}, nil
}

// explainNothing answers EXPLAIN NOTHING. There is no plan, no rewrite, and no
// execution, which makes it the fastest query in the database and the only one
// with a proof that fits in one sentence.
func explainNothing(s *ast.ExplainStmt) Result {
	details := ExplainDetails{
		Analyze:                        s.Analyze,
		Plan:                           "",
		Tree:                           []PlanNodeInfo{{Node: "Nothing", Detail: "no input, no operators, no output", EstimatedRows: 0}},
		Proof:                          []string{"EXPLAIN NOTHING has no input, no plan, no execution, and no rows."},
		Axiom:                          "Axiom 0: nothing is already optimized.",
		EstimatedRows:                  0,
		RowsEmotionallyPreparedToExist: 0,
	}
	var b strings.Builder
	if s.Analyze {
		b.WriteString("EXPLAIN ANALYZE NOTHING\n")
	} else {
		b.WriteString("EXPLAIN NOTHING\n")
	}
	b.WriteString("  Nothing  [estimated rows=0]")
	if s.Analyze {
		b.WriteString("  [actual rows=0]")
	}
	b.WriteString("\n")
	b.WriteString("Proof:\n  - EXPLAIN NOTHING has no input, no plan, no execution, and no rows.\n")
	b.WriteString("Axiom: Axiom 0: nothing is already optimized.\n")
	b.WriteString("Estimated rows: 0\n")
	if s.Analyze {
		b.WriteString("Actual rows: 0 (nothing was executed, and nothing was measured)\n")
	}
	b.WriteString("Rows emotionally prepared to exist: 0\n")
	details.Plan = b.String()
	command := "EXPLAIN"
	if s.Analyze {
		command = "EXPLAIN ANALYZE"
	}
	return Result{
		Kind:    "explain",
		Command: command,
		Message: "Nothing to explain.",
		Text:    details.Plan,
		Details: details,
	}
}
