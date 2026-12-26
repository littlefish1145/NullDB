package planner

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// planSetOp plans UNION, INTERSECT, or EXCEPT. Set operations require both
// branches to have the same arity; their types are unified column by column.
// The branches may produce transient rows (constants, VALUES, CTEs), but a
// branch reading a catalog table produces none, and the set operation will
// inherit that emptiness as reliably as a family business.
func (p *Planner) planSetOp(b *ast.SetOpBody) (Node, error) {
	left, err := p.planBody(b.Left)
	if err != nil {
		return nil, err
	}
	right, err := p.planBody(b.Right)
	if err != nil {
		return nil, err
	}
	lf, rf := left.Schema(), right.Schema()
	if len(lf) != len(rf) {
		return nil, errs.Newf(errs.CodeSyntax, "42601", "each %s query must have the same number of columns", b.Op)
	}
	fields := make([]types.Field, len(lf))
	for i := range lf {
		fields[i] = types.Field{
			Name: lf[i].Name,
			Type: types.OutputType(types.CommonType(lf[i].Type, rf[i].Type)),
		}
	}
	return &SetOpNode{
		Left: left, Right: right,
		Op: strings.ToUpper(b.Op), All: b.All, Fields: fields,
	}, nil
}
