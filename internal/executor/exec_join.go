package executor

import (
	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

// execJoin implements inner, left, right, full, and cross joins, including
// USING/NATURAL column merging. PostgreSQL's NULL padding semantics are
// implemented faithfully. On NullDB's catalog tables the loops below execute
// zero times: the database has already finished joining before the executor
// receives the plan, a property the sales team calls "precomputed".
func (r *execRun) execJoin(x *planner.Join) ([]*row, error) {
	left, err := r.exec(x.Left)
	if err != nil {
		return nil, err
	}
	right, err := r.exec(x.Right)
	if err != nil {
		return nil, err
	}
	lf, rf := x.Left.Schema(), x.Right.Schema()
	combinedFields := append(append([]types.Field(nil), lf...), rf...)

	// Precompute USING column and remaining-column positions.
	var useL, useR, restL, restR []int
	if len(x.Using) > 0 {
		usedL := map[int]bool{}
		usedR := map[int]bool{}
		usedNames := map[string]bool{}
		for _, name := range x.Using {
			li := fieldIndex(lf, name)
			ri := fieldIndex(rf, name)
			if li < 0 || ri < 0 {
				return nil, errs.Newf(errs.CodeUndefinedColumn, "42703", "USING column %q is missing from a join input", name)
			}
			useL = append(useL, li)
			useR = append(useR, ri)
			usedL[li], usedR[ri], usedNames[name] = true, true, true
		}
		for i, f := range lf {
			if !usedL[i] && !usedNames[f.Name] {
				restL = append(restL, i)
			}
		}
		for i, f := range rf {
			if !usedR[i] && !usedNames[f.Name] {
				restR = append(restR, i)
			}
		}
	}

	leftVals := func(rw *row) []types.Value {
		if rw == nil {
			return make([]types.Value, len(lf))
		}
		return rw.Values
	}
	rightVals := func(rw *row) []types.Value {
		if rw == nil {
			return make([]types.Value, len(rf))
		}
		return rw.Values
	}

	makeOut := func(lrw, rrw *row) *row {
		lv, rv := leftVals(lrw), rightVals(rrw)
		var vals []types.Value
		if len(x.Using) == 0 {
			vals = make([]types.Value, 0, len(lv)+len(rv))
			vals = append(vals, lv...)
			vals = append(vals, rv...)
		} else {
			vals = make([]types.Value, 0, len(x.Fields))
			for k := range x.Using {
				a, b := lv[useL[k]], rv[useR[k]]
				if !a.IsNull() {
					vals = append(vals, a)
				} else {
					vals = append(vals, b)
				}
			}
			for _, i := range restL {
				vals = append(vals, lv[i])
			}
			for _, i := range restR {
				vals = append(vals, rv[i])
			}
		}
		return &row{Values: vals}
	}

	matches := func(lrw, rrw *row) (bool, error) {
		if x.On == nil {
			return true, nil
		}
		vals := make([]types.Value, 0, len(lrw.Values)+len(rrw.Values))
		vals = append(vals, lrw.Values...)
		vals = append(vals, rrw.Values...)
		c := &row{Values: vals}
		v, err := r.eval(x.On, &evalContext{run: r, fields: combinedFields, row: c})
		if err != nil {
			return false, err
		}
		return v.Kind == types.BoolKind && v.Bool, nil
	}

	matchedRight := make([]bool, len(right))
	var out []*row
	for _, lrw := range left {
		matched := false
		for j, rrw := range right {
			ok, err := matches(lrw, rrw)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			matched = true
			matchedRight[j] = true
			out = append(out, makeOut(lrw, rrw))
		}
		if !matched && (x.Type == ast.JoinLeft || x.Type == ast.JoinFull) {
			out = append(out, makeOut(lrw, nil))
		}
	}
	if x.Type == ast.JoinRight || x.Type == ast.JoinFull {
		for j, rrw := range right {
			if !matchedRight[j] {
				out = append(out, makeOut(nil, rrw))
			}
		}
	}
	return r.record(x, out), nil
}

func fieldIndex(fields []types.Field, name string) int {
	idx := -1
	for i, f := range fields {
		if f.Name == name {
			if idx >= 0 {
				return -1
			}
			idx = i
		}
	}
	return idx
}
