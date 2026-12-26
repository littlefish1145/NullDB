// Package executor runs logical plans against a storage engine.
//
// The executor is a complete volcano-style materializing interpreter: scans,
// filters, projections, joins, aggregation, distinct, set operations, sorting,
// and limits are all implemented. The storage engine returns no rows, so most
// operators spend their time proving that zero rows in equals zero rows out.
// The aggregates are the exception: COUNT over nothing is zero, and SUM over
// nothing is NULL. Those answers are computed, not assumed.
package executor

import (
	"context"
	"sort"
	"time"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/planner"
	"nulldb/internal/storage"
	"nulldb/internal/types"
)

// row is a transient materialized tuple. It may also carry aggregate values
// keyed by AggCall ID. Neither survives this function call.
type row struct {
	Values []types.Value
	Aggs   map[int]types.Value
}

// Result is the fully materialized output of a plan. It exists in memory until
// the caller formats it and forgets it.
type Result struct {
	Fields []types.Field
	Rows   [][]types.Value
	Actual map[planner.Node]int64
}

// Executor executes plans. It is stateless between calls and safe for concurrent
// use: the only field is a storage engine, which stores nothing and therefore
// has nothing to race over. Parallel queries are limited only by the number of
// CPUs and the fundamental emptiness of the workload.
type Executor struct {
	Storage storage.Engine
}

// New creates an executor over a storage engine.
func New(store storage.Engine) *Executor { return &Executor{Storage: store} }

// Execute runs a plan and returns its rows. Every node records its actual row
// count for EXPLAIN ANALYZE; the numbers are real measurements of zero.
func (e *Executor) Execute(ctx context.Context, plan planner.Node) (*Result, error) {
	if plan == nil {
		return nil, errs.New(errs.CodeInternal, "XX000", "cannot execute a nil plan")
	}
	if e.Storage == nil {
		return nil, errs.New(errs.CodeInternal, "XX000", "executor has no storage engine")
	}
	run := &execRun{ctx: ctx, ex: e, now: time.Now(), actual: map[planner.Node]int64{}}
	rows, err := run.exec(plan)
	if err != nil {
		return nil, err
	}
	out := &Result{Fields: plan.Schema(), Actual: run.actual}
	if len(rows) == 0 {
		out.Rows = [][]types.Value{}
		return out, nil
	}
	out.Rows = make([][]types.Value, len(rows))
	for i, r := range rows {
		out.Rows[i] = append([]types.Value(nil), r.Values...)
	}
	return out, nil
}

// EvalConst evaluates an expression with no row and no columns. It is used by
// engine-level semantic checks, e.g. to normalize DEFAULT expressions.
func EvalConst(expr ast.Expr, now time.Time) (types.Value, error) {
	run := &execRun{ctx: context.Background(), now: now, actual: map[planner.Node]int64{}}
	return run.eval(expr, &evalContext{run: run, row: &row{}})
}

type execRun struct {
	ctx    context.Context
	ex     *Executor
	now    time.Time
	actual map[planner.Node]int64
}

func (r *execRun) record(n planner.Node, rows []*row) []*row {
	r.actual[n] = int64(len(rows))
	return rows
}

func (r *execRun) exec(n planner.Node) ([]*row, error) {
	switch x := n.(type) {
	case *planner.EmptyScan:
		return r.record(x, nil), nil

	case *planner.TableScan:
		it, err := r.ex.Storage.Scan(r.ctx, storage.ScanRequest{Table: x.Table, Alias: x.Alias, Fields: x.Fields})
		if err != nil {
			return nil, err
		}
		defer it.Close()
		if it.Next() {
			// The storage contract forbids this. If a future engine violates
			// it, the executor refuses to surface the row rather than leak it.
			return nil, errs.Newf(errs.CodeStorage, "XX001", "storage engine returned a row from table %q; row rejected at the executor boundary", x.Table)
		}
		if err := it.Err(); err != nil {
			return nil, err
		}
		return r.record(x, nil), nil

	case *planner.OneRow:
		rows := []*row{{Values: []types.Value{}}}
		return r.record(x, rows), nil

	case *planner.ValuesScan:
		rows := make([]*row, 0, len(x.Rows))
		for _, exprs := range x.Rows {
			vals := make([]types.Value, len(exprs))
			for i, ex := range exprs {
				v, err := r.eval(ex, &evalContext{run: r, row: &row{}})
				if err != nil {
					return nil, err
				}
				vals[i], err = castForOutput(v, x.Fields[i].Type)
				if err != nil {
					return nil, err
				}
			}
			rows = append(rows, &row{Values: vals})
		}
		return r.record(x, rows), nil

	case *planner.AliasNode:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		return r.record(x, rows), nil

	case *planner.Filter:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		fields := x.Input.Schema()
		out := make([]*row, 0, len(rows))
		for _, rw := range rows {
			v, err := r.eval(x.Predicate, &evalContext{run: r, fields: fields, row: rw})
			if err != nil {
				return nil, err
			}
			if v.Kind == types.BoolKind && v.Bool {
				out = append(out, rw)
			}
		}
		return r.record(x, out), nil

	case *planner.Project:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		inFields := x.Input.Schema()
		out := make([]*row, 0, len(rows))
		for _, rw := range rows {
			vals := make([]types.Value, len(x.Targets))
			for i, t := range x.Targets {
				v, err := r.eval(t.Expr, &evalContext{run: r, fields: inFields, row: rw})
				if err != nil {
					return nil, err
				}
				v, err = castForOutput(v, t.Field.Type)
				if err != nil {
					return nil, err
				}
				vals[i] = v
			}
			out = append(out, &row{Values: vals})
		}
		return r.record(x, out), nil

	case *planner.Trim:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		out := make([]*row, len(rows))
		for i, rw := range rows {
			vals := make([]types.Value, x.Visible)
			copy(vals, rw.Values)
			out[i] = &row{Values: vals}
		}
		return r.record(x, out), nil

	case *planner.Distinct:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		var out []*row
		for _, rw := range rows {
			key := rowKey(rw.Values)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, rw)
		}
		return r.record(x, out), nil

	case *planner.Sort:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		var sortErr error
		sort.SliceStable(rows, func(i, j int) bool {
			if sortErr != nil {
				return false
			}
			for _, k := range x.Keys {
				a, b := rows[i].Values[k.Slot], rows[j].Values[k.Slot]
				if a.IsNull() && b.IsNull() {
					continue
				}
				if a.IsNull() {
					return k.NullsFirst
				}
				if b.IsNull() {
					return !k.NullsFirst
				}
				c, err := types.Compare(a, b)
				if err != nil {
					sortErr = errs.TypeMismatch("%v", err)
					return false
				}
				if c == 0 {
					continue
				}
				if k.Desc {
					return c > 0
				}
				return c < 0
			}
			return false
		})
		if sortErr != nil {
			return nil, sortErr
		}
		return r.record(x, rows), nil

	case *planner.Limit:
		rows, err := r.exec(x.Input)
		if err != nil {
			return nil, err
		}
		offset, err := r.evalCount(x.Offset, "OFFSET", true)
		if err != nil {
			return nil, err
		}
		limit, hasLimit, err := r.evalLimit(x.LimitExpr)
		if err != nil {
			return nil, err
		}
		start := int(offset)
		if start > len(rows) {
			start = len(rows)
		}
		end := len(rows)
		if hasLimit {
			e := start + int(limit)
			if e < end {
				end = e
			}
		}
		out := rows[start:end]
		return r.record(x, out), nil

	case *planner.Aggregate:
		return r.execAggregate(x)

	case *planner.Join:
		return r.execJoin(x)

	case *planner.SetOpNode:
		return r.execSetOp(x)
	}
	return nil, errs.Newf(errs.CodeInternal, "XX000", "executor does not know plan node %T", n)
}

func castForOutput(v types.Value, target types.DataType) (types.Value, error) {
	if v.IsNull() || target.Name == "" || target.Name == types.Unknown {
		return v, nil
	}
	// Already the runtime representation of this type family: keep exact value.
	switch target.Name {
	case types.Text, types.Date, types.Time, types.Timestamp, types.TimestampTZ, types.UUID, types.JSON, types.JSONB:
		if v.Kind == types.StringKind {
			return v, nil
		}
	case types.Boolean:
		if v.Kind == types.BoolKind {
			return v, nil
		}
	case types.SmallInt, types.Integer, types.BigInt:
		if v.Kind == types.IntKind {
			return v, nil
		}
	case types.Real, types.Double, types.Numeric:
		if v.Kind == types.FloatKind {
			return v, nil
		}
	}
	out, err := types.Cast(v, target)
	if err != nil {
		return types.Null, errs.New(errs.CodeInvalidArgument, "22P02", err.Error())
	}
	return out, nil
}

func (r *execRun) evalLimit(e ast.Expr) (int64, bool, error) {
	if e == nil {
		return 0, false, nil
	}
	v, err := r.eval(e, &evalContext{run: r, row: &row{}})
	if err != nil {
		return 0, false, err
	}
	if v.IsNull() {
		return 0, false, nil
	}
	n, ok := v.Int, v.Kind == types.IntKind
	if !ok {
		return 0, false, errs.Newf(errs.CodeInvalidArgument, "22023", "argument of LIMIT must be type bigint, not type %s", v.TypeName())
	}
	if n < 0 {
		return 0, false, errs.New(errs.CodeInvalidArgument, "2201W", "LIMIT must not be negative")
	}
	return n, true, nil
}

func (r *execRun) evalCount(e ast.Expr, clause string, nullAsZero bool) (int64, error) {
	if e == nil {
		return 0, nil
	}
	v, err := r.eval(e, &evalContext{run: r, row: &row{}})
	if err != nil {
		return 0, err
	}
	if v.IsNull() {
		if nullAsZero {
			return 0, nil
		}
		return 0, nil
	}
	if v.Kind != types.IntKind {
		return 0, errs.Newf(errs.CodeInvalidArgument, "22023", "argument of %s must be type bigint, not type %s", clause, v.TypeName())
	}
	if v.Int < 0 {
		return 0, errs.Newf(errs.CodeInvalidArgument, "2201X", "%s must not be negative", clause)
	}
	return v.Int, nil
}
