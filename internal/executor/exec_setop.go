package executor

import (
	"nulldb/internal/errs"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

// execSetOp implements UNION, INTERSECT, and EXCEPT with both DISTINCT and ALL
// semantics. Branch rows are coerced to the unified output types first, so
// duplicate detection uses the same values a client would see.
func (r *execRun) execSetOp(x *planner.SetOpNode) ([]*row, error) {
	left, err := r.exec(x.Left)
	if err != nil {
		return nil, err
	}
	right, err := r.exec(x.Right)
	if err != nil {
		return nil, err
	}
	lf, rf := x.Left.Schema(), x.Right.Schema()
	if len(lf) != len(x.Fields) || len(rf) != len(x.Fields) {
		return nil, errs.New(errs.CodeInternal, "XX000", "set operation branch arity mismatch")
	}
	leftVals, err := coerceBranch(left, x.Fields)
	if err != nil {
		return nil, err
	}
	rightVals, err := coerceBranch(right, x.Fields)
	if err != nil {
		return nil, err
	}
	toRow := func(v []types.Value) *row { return &row{Values: v} }
	var out []*row

	switch x.Op {
	case "UNION":
		if x.All {
			for _, v := range leftVals {
				out = append(out, toRow(v))
			}
			for _, v := range rightVals {
				out = append(out, toRow(v))
			}
		} else {
			seen := map[string]bool{}
			for _, list := range [][][]types.Value{leftVals, rightVals} {
				for _, v := range list {
					k := rowKey(v)
					if seen[k] {
						continue
					}
					seen[k] = true
					out = append(out, toRow(v))
				}
			}
		}

	case "INTERSECT":
		if x.All {
			counts := map[string]int{}
			for _, v := range rightVals {
				counts[rowKey(v)]++
			}
			for _, v := range leftVals {
				k := rowKey(v)
				if counts[k] > 0 {
					counts[k]--
					out = append(out, toRow(v))
				}
			}
		} else {
			rightSet := map[string]bool{}
			for _, v := range rightVals {
				rightSet[rowKey(v)] = true
			}
			seen := map[string]bool{}
			for _, v := range leftVals {
				k := rowKey(v)
				if rightSet[k] && !seen[k] {
					seen[k] = true
					out = append(out, toRow(v))
				}
			}
		}

	case "EXCEPT":
		if x.All {
			counts := map[string]int{}
			for _, v := range rightVals {
				counts[rowKey(v)]++
			}
			for _, v := range leftVals {
				k := rowKey(v)
				if counts[k] > 0 {
					counts[k]--
					continue
				}
				out = append(out, toRow(v))
			}
		} else {
			rightSet := map[string]bool{}
			for _, v := range rightVals {
				rightSet[rowKey(v)] = true
			}
			seen := map[string]bool{}
			for _, v := range leftVals {
				k := rowKey(v)
				if rightSet[k] || seen[k] {
					continue
				}
				seen[k] = true
				out = append(out, toRow(v))
			}
		}
	default:
		return nil, errs.Newf(errs.CodeInternal, "XX000", "unknown set operation %q", x.Op)
	}
	return r.record(x, out), nil
}

func coerceBranch(rows []*row, fields []types.Field) ([][]types.Value, error) {
	out := make([][]types.Value, len(rows))
	for i, rw := range rows {
		if len(rw.Values) != len(fields) {
			return nil, errs.New(errs.CodeInternal, "XX000", "set operation branch row width mismatch")
		}
		vals := make([]types.Value, len(fields))
		for j, v := range rw.Values {
			c, err := castForOutput(v, fields[j].Type)
			if err != nil {
				return nil, err
			}
			vals[j] = c
		}
		out[i] = vals
	}
	return out, nil
}
