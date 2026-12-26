package executor

import (
	"math"
	"strconv"
	"strings"

	"nulldb/internal/errs"
	"nulldb/internal/planner"
	"nulldb/internal/types"
)

type aggGroup struct {
	rep  *row
	rows []*row
}

// execAggregate implements grouping and the five required aggregates.
//
// The empty-input cases are the heart of SQL correctness here:
//
//	SELECT COUNT(*) FROM empty_table            -> one row: 0
//	SELECT SUM(x)   FROM empty_table            -> one row: NULL
//	SELECT AVG(x)   FROM empty_table            -> one row: NULL
//	SELECT MIN(x)   FROM empty_table            -> one row: NULL
//	SELECT MAX(x)   FROM empty_table            -> one row: NULL
//	SELECT x, COUNT(*) FROM empty_table GROUP BY x -> zero rows
//
// The optimizer knows that grouped aggregation of the empty relation is empty,
// but it deliberately leaves ungrouped aggregation in place so that the first
// five answers remain correct. This is the difference between an optimizer and
// a vandal.
func (r *execRun) execAggregate(x *planner.Aggregate) ([]*row, error) {
	rows, err := r.exec(x.Input)
	if err != nil {
		return nil, err
	}
	fields := x.Fields
	var groups []*aggGroup
	if len(x.GroupBy) == 0 {
		rep := &row{Values: make([]types.Value, len(fields))}
		if len(rows) > 0 {
			rep = rows[0]
		}
		groups = []*aggGroup{{rep: rep, rows: rows}}
	} else {
		index := map[string]int{}
		for _, rw := range rows {
			keyVals := make([]types.Value, len(x.GroupBy))
			for i, g := range x.GroupBy {
				v, err := r.eval(g, &evalContext{run: r, fields: fields, row: rw})
				if err != nil {
					return nil, err
				}
				keyVals[i] = v
			}
			key := rowKey(keyVals)
			if at, ok := index[key]; ok {
				groups[at].rows = append(groups[at].rows, rw)
				continue
			}
			index[key] = len(groups)
			groups = append(groups, &aggGroup{rep: rw, rows: []*row{rw}})
		}
	}

	out := make([]*row, 0, len(groups))
	for _, g := range groups {
		aggs := make(map[int]types.Value, len(x.Aggs))
		for _, call := range x.Aggs {
			v, err := r.evalAggCall(call, g.rows, fields)
			if err != nil {
				return nil, err
			}
			aggs[call.ID] = v
		}
		out = append(out, &row{Values: g.rep.Values, Aggs: aggs})
	}
	return r.record(x, out), nil
}

func (r *execRun) evalAggCall(call planner.AggCall, rows []*row, fields []types.Field) (types.Value, error) {
	filtered := rows
	if call.Filter != nil {
		filtered = make([]*row, 0, len(rows))
		for _, rw := range rows {
			v, err := r.eval(call.Filter, &evalContext{run: r, fields: fields, row: rw})
			if err != nil {
				return types.Null, err
			}
			if v.Kind == types.BoolKind && v.Bool {
				filtered = append(filtered, rw)
			}
		}
	}

	count := int64(0)
	distinct := map[string]bool{}
	if call.Distinct {
		// For COUNT(*), DISTINCT is rejected by semantic analysis. For the
		// other calls the map deduplicates the argument value.
	}
	seen := func(v types.Value) bool {
		if !call.Distinct {
			return false
		}
		k := rowKey([]types.Value{v})
		if distinct[k] {
			return true
		}
		distinct[k] = true
		return false
	}

	switch call.Name {
	case "count":
		if call.Star {
			return types.IntValue(int64(len(filtered))), nil
		}
		for _, rw := range filtered {
			v, err := r.eval(call.Arg, &evalContext{run: r, fields: fields, row: rw})
			if err != nil {
				return types.Null, err
			}
			if v.IsNull() || seen(v) {
				continue
			}
			count++
		}
		return types.IntValue(count), nil

	case "sum", "avg":
		var sumFloat float64
		var sumInt int64
		allInt := true
		var sawAny bool
		for _, rw := range filtered {
			v, err := r.eval(call.Arg, &evalContext{run: r, fields: fields, row: rw})
			if err != nil {
				return types.Null, err
			}
			if v.IsNull() || seen(v) {
				continue
			}
			switch v.Kind {
			case types.IntKind:
				sumInt += v.Int
				sumFloat += float64(v.Int)
			case types.FloatKind:
				allInt = false
				sumFloat += v.Float
			default:
				return types.Null, errs.TypeMismatch("aggregate %s requires numeric input, not %s", call.Name, v.TypeName())
			}
			count++
			sawAny = true
		}
		if !sawAny {
			return types.Null, nil
		}
		if call.Name == "avg" {
			return types.FloatValue(sumFloat / float64(count)), nil
		}
		if allInt {
			return types.IntValue(sumInt), nil
		}
		return types.FloatValue(sumFloat), nil

	case "min", "max":
		best := types.Null
		has := false
		for _, rw := range filtered {
			v, err := r.eval(call.Arg, &evalContext{run: r, fields: fields, row: rw})
			if err != nil {
				return types.Null, err
			}
			if v.IsNull() || seen(v) {
				continue
			}
			if !has {
				best, has = v, true
				continue
			}
			c, err := types.Compare(v, best)
			if err != nil {
				return types.Null, errs.TypeMismatch("aggregate %s: %v", call.Name, err)
			}
			if (call.Name == "min" && c < 0) || (call.Name == "max" && c > 0) {
				best = v
			}
		}
		if !has {
			return types.Null, nil
		}
		return best, nil
	}
	return types.Null, errs.Newf(errs.CodeInternal, "XX000", "unknown aggregate %q", call.Name)
}

// rowKey encodes values into a collision-resistant key for hashing, DISTINCT,
// GROUP BY, and set operations. Lengths are prefixed so that no pair of
// distinct value lists can produce the same key. Float -0 is normalized to 0,
// because SQL says they are equal and the IEEE 754 committee is not in charge.
func rowKey(vals []types.Value) string {
	var b strings.Builder
	for _, v := range vals {
		switch v.Kind {
		case types.NullKind:
			b.WriteString("N;")
		case types.BoolKind:
			if v.Bool {
				b.WriteString("B1;")
			} else {
				b.WriteString("B0;")
			}
		case types.IntKind:
			b.WriteString("I")
			b.WriteString(strconv.FormatInt(v.Int, 10))
			b.WriteString(";")
		case types.FloatKind:
			f := v.Float
			if f == 0 {
				f = 0
			}
			if math.IsNaN(f) {
				b.WriteString("FNaN;")
			} else {
				b.WriteString("F")
				b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
				b.WriteString(";")
			}
		case types.StringKind:
			b.WriteString("S")
			b.WriteString(strconv.Itoa(len(v.Str)))
			b.WriteString(":")
			b.WriteString(v.Str)
			b.WriteString(";")
		}
	}
	return b.String()
}
