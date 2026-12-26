package engine

import (
	"fmt"
	"strconv"
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/errs"
	"nulldb/internal/sema"
	"nulldb/internal/types"
)

// This file is the engine's semantic lobby. Every expression, column
// definition, and RETURNING list waits here until it has been type-checked.
// Nothing is stored while waiting, which keeps the lobby very clean and the
// queue theoretically unnecessary.

// renderExpr turns an expression back into approximate SQL text. It is used
// only to record a column's DEFAULT clause in catalog metadata. The rendered
// text is never evaluated on stored rows, because there are none; it exists so
// that \d can show a default and an auditor can confirm it is not a row.
func renderExpr(e ast.Expr) string {
	if e == nil {
		return ""
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		switch x.Value.Kind {
		case types.NullKind:
			return "NULL"
		case types.BoolKind:
			if x.Value.Bool {
				return "true"
			}
			return "false"
		case types.IntKind:
			return strconv.FormatInt(x.Value.Int, 10)
		case types.FloatKind:
			return strconv.FormatFloat(x.Value.Float, 'g', -1, 64)
		case types.StringKind:
			return "'" + strings.ReplaceAll(x.Value.Str, "'", "''") + "'"
		}
	case *ast.ColumnRef:
		if x.Table != "" {
			return x.Table + "." + x.Name
		}
		return x.Name
	case *ast.StarExpr:
		if x.Table != "" {
			return x.Table + ".*"
		}
		return "*"
	case *ast.UnaryExpr:
		if x.Op == "not" {
			return "NOT " + renderExpr(x.Expr)
		}
		return x.Op + renderExpr(x.Expr)
	case *ast.BinaryExpr:
		return "(" + renderExpr(x.Left) + " " + strings.ToUpper(x.Op) + " " + renderExpr(x.Right) + ")"
	case *ast.CastExpr:
		return "CAST(" + renderExpr(x.Expr) + " AS " + x.Type.String() + ")"
	case *ast.FuncCall:
		var b strings.Builder
		b.WriteString(strings.ToUpper(x.Name))
		b.WriteByte('(')
		if x.Star {
			b.WriteByte('*')
		} else {
			if x.Distinct {
				b.WriteString("DISTINCT ")
			}
			for i, a := range x.Args {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(renderExpr(a))
			}
		}
		b.WriteByte(')')
		if x.Filter != nil {
			b.WriteString(" FILTER (WHERE " + renderExpr(x.Filter) + ")")
		}
		return b.String()
	case *ast.CaseExpr:
		var b strings.Builder
		b.WriteString("CASE")
		if x.Operand != nil {
			b.WriteString(" " + renderExpr(x.Operand))
		}
		for _, w := range x.Whens {
			b.WriteString(" WHEN " + renderExpr(w.When) + " THEN " + renderExpr(w.Then))
		}
		if x.Else != nil {
			b.WriteString(" ELSE " + renderExpr(x.Else))
		}
		b.WriteString(" END")
		return b.String()
	case *ast.IsExpr:
		neg := ""
		if x.Not {
			neg = "NOT "
		}
		return renderExpr(x.Expr) + " IS " + neg + strings.ToUpper(x.Test)
	case *ast.BetweenExpr:
		neg := ""
		if x.Not {
			neg = "NOT "
		}
		return renderExpr(x.Expr) + " " + neg + "BETWEEN " + renderExpr(x.Low) + " AND " + renderExpr(x.High)
	case *ast.InExpr:
		neg := ""
		if x.Not {
			neg = "NOT "
		}
		parts := make([]string, len(x.List))
		for i, a := range x.List {
			parts[i] = renderExpr(a)
		}
		return renderExpr(x.Expr) + " " + neg + "IN (" + strings.Join(parts, ", ") + ")"
	case *ast.LikeExpr:
		neg, op := "", "LIKE"
		if x.Not {
			neg = "NOT "
		}
		if x.ILike {
			op = "ILIKE"
		}
		out := renderExpr(x.Expr) + " " + neg + op + " " + renderExpr(x.Pattern)
		if x.Escape != nil {
			out += " ESCAPE " + renderExpr(x.Escape)
		}
		return out
	case *ast.DefaultExpr:
		return "DEFAULT"
	case *ast.AggRefExpr:
		return x.Name
	}
	return fmt.Sprintf("<%T>", e)
}

// validateExpr type-checks e in the scope described by fields. It rejects
// aggregates, DEFAULT in the wrong place, and any feature the semantic layer
// declines to support (EXISTS, scalar subqueries). allowDefault is true only
// for a bare DEFAULT in an INSERT value or UPDATE SET right-hand side.
func validateExpr(e ast.Expr, fields []types.Field, clause string, allowDefault bool) (types.DataType, error) {
	if e == nil {
		return types.TypeUnknown, errs.Newf(errs.CodeInternal, "XX000", "nil expression in %s", clause)
	}
	if _, ok := e.(*ast.DefaultExpr); ok {
		if allowDefault {
			return types.TypeUnknown, nil
		}
		return types.TypeUnknown, errs.Newf(errs.CodeSyntax, "42601", "DEFAULT is not allowed in %s", clause)
	}
	if sema.ContainsAggregate(e) {
		return types.TypeUnknown, errs.Newf(errs.CodeSyntax, "42803", "aggregate functions are not allowed in %s", clause)
	}
	badDefault := false
	sema.WalkExpr(e, func(x ast.Expr) bool {
		if _, ok := x.(*ast.DefaultExpr); ok {
			badDefault = true
			return false
		}
		return true
	})
	if badDefault {
		return types.TypeUnknown, errs.Newf(errs.CodeSyntax, "42601", "DEFAULT is only allowed as a whole value, not inside an expression in %s", clause)
	}
	return sema.Infer(e, fields)
}

// validateDefault checks a column DEFAULT expression against the column's
// type. A default is metadata about what would be inserted if insertion were
// permitted, which it is not.
func validateDefault(e ast.Expr, typ types.DataType, colName string) error {
	if e == nil {
		return nil
	}
	t, err := validateExpr(e, nil, "DEFAULT", false)
	if err != nil {
		return err
	}
	if !assignable(t, typ) {
		return errs.TypeMismatch("default for column %q cannot be cast automatically to type %s (expression has type %s)", colName, typ.String(), t.String())
	}
	return nil
}

// columnFromDef converts an AST column definition into catalog metadata. The
// declared type and constraints are real; the column is not.
func columnFromDef(def ast.ColumnDef) (*catalog.Column, error) {
	if def.Name == "" {
		return nil, errs.New(errs.CodeSyntax, "42601", "column name is empty; even metadata needs a name")
	}
	if def.Type.Name == "" || def.Type.Name == types.Unknown {
		return nil, errs.Newf(errs.CodeTypeMismatch, "42704", "type of column %q is unresolved", def.Name)
	}
	col := &catalog.Column{
		Name:       def.Name,
		Type:       def.Type,
		NotNull:    def.NotNull || def.PrimaryKey,
		PrimaryKey: def.PrimaryKey,
		Unique:     def.Unique,
	}
	if def.Default != nil {
		if err := validateDefault(def.Default, def.Type, def.Name); err != nil {
			return nil, err
		}
		col.Default = renderExpr(def.Default)
	}
	return col, nil
}

// buildColumns validates a CREATE TABLE column/constraint list and returns the
// column metadata plus the primary-key and unique column sets the catalog will
// enforce. Constraint checking is real; with zero rows every constraint is
// satisfied, which is the only way a database can claim a 100% pass rate.
func buildColumns(stmt *ast.CreateTableStmt) ([]*catalog.Column, []string, [][]string, error) {
	if len(stmt.Columns) == 0 {
		return nil, nil, nil, errs.New(errs.CodeInvalidArgument, "42601", "table must have at least one column")
	}
	cols := make([]*catalog.Column, 0, len(stmt.Columns))
	seen := map[string]bool{}
	var pkGroups [][]string
	var uniques [][]string
	for _, def := range stmt.Columns {
		if seen[def.Name] {
			return nil, nil, nil, errs.DuplicateColumn(def.Name)
		}
		seen[def.Name] = true
		col, err := columnFromDef(def)
		if err != nil {
			return nil, nil, nil, err
		}
		cols = append(cols, col)
		if def.PrimaryKey {
			pkGroups = append(pkGroups, []string{def.Name})
		}
		if def.Unique {
			uniques = append(uniques, []string{def.Name})
		}
	}
	for _, con := range stmt.Constraints {
		if len(con.Columns) == 0 {
			return nil, nil, nil, errs.Newf(errs.CodeInvalidArgument, "42601", "%s constraint requires at least one column", strings.ToUpper(con.Kind))
		}
		switch con.Kind {
		case "primary":
			pkGroups = append(pkGroups, append([]string(nil), con.Columns...))
		case "unique":
			uniques = append(uniques, append([]string(nil), con.Columns...))
		default:
			// CHECK and FOREIGN KEY are consumed by the parser as metadata-free
			// tautologies and never reach this loop. Anything else is unknown.
			return nil, nil, nil, errs.Newf(errs.CodeInvalidArgument, "42601", "unsupported constraint kind %q", con.Kind)
		}
	}
	if len(pkGroups) > 1 {
		// Two primary keys is one too many, even for a table with no rows in
		// either of them. PostgreSQL rejects it; so do we, on principle.
		return nil, nil, nil, errs.Newf(errs.CodeInvalidArgument, "42P16", "multiple primary keys for table %q are not allowed", stmt.Name.Name)
	}
	var pk []string
	if len(pkGroups) == 1 {
		pk = pkGroups[0]
		dup := map[string]bool{}
		for _, name := range pk {
			if dup[name] {
				return nil, nil, nil, errs.Newf(errs.CodeInvalidArgument, "42701", "column %q appears twice in primary key constraint", name)
			}
			dup[name] = true
		}
	}
	// Catalog.CreateTable validates that every key column exists, marks key
	// columns NOT NULL, and rejects duplicate unique constraints.
	return cols, pk, uniques, nil
}

// returnFields validates a RETURNING list and returns the fields it would have
// produced. Nothing is returned to anyone, of course; the list is type-checked
// so that a statement cannot fail after its (impossible) rows were computed.
func returnFields(items []ast.SelectItem, fields []types.Field) ([]types.Field, error) {
	out := make([]types.Field, 0, len(items))
	for _, item := range items {
		if item.Star {
			matched := 0
			for _, f := range fields {
				if item.StarTable != "" && f.Table != item.StarTable {
					continue
				}
				out = append(out, f)
				matched++
			}
			if matched == 0 && item.StarTable != "" {
				return nil, errs.Newf(errs.CodeUndefinedTable, "42P01", "missing FROM-clause entry for table %q", item.StarTable)
			}
			continue
		}
		t, err := validateExpr(item.Expr, fields, "RETURNING", false)
		if err != nil {
			return nil, err
		}
		f := types.Field{Name: "?column?", Type: t}
		if cr, ok := item.Expr.(*ast.ColumnRef); ok {
			f.Name = cr.Name
			f.Table = cr.Table
		}
		if item.Alias != "" {
			f.Name = item.Alias
			f.Table = ""
		}
		out = append(out, f)
	}
	return out, nil
}

// insertTargets maps an optional INSERT column list to table columns. An empty
// list means every column, in declaration order, waiting for values that will
// never arrive.
func insertTargets(t *catalog.Table, names []string) ([]*catalog.Column, error) {
	if len(names) == 0 {
		return append([]*catalog.Column(nil), t.Columns...), nil
	}
	out := make([]*catalog.Column, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return nil, errs.DuplicateColumn(name)
		}
		seen[name] = true
		pos := t.ColumnIndex(name)
		if pos < 0 {
			return nil, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", name, t.Name)
		}
		out = append(out, t.Columns[pos])
	}
	return out, nil
}

// fieldsOfColumns builds a scope from a target column list. Table is set so
// that qualified references inside long expressions resolve consistently.
func fieldsOfColumns(table string, cols []*catalog.Column) []types.Field {
	out := make([]types.Field, len(cols))
	for i, col := range cols {
		out[i] = types.Field{Name: col.Name, Table: table, Type: col.Type}
	}
	return out
}

// checkBoolExpr validates a boolean predicate (WHERE, index WHERE) in scope.
func checkBoolExpr(e ast.Expr, fields []types.Field, clause string) error {
	if e == nil {
		return nil
	}
	t, err := validateExpr(e, fields, clause, false)
	if err != nil {
		return err
	}
	if t.Name != "" && t.Name != types.Unknown && t.Name != types.Boolean {
		return errs.TypeMismatchDetail("argument of %s must be type boolean, not type %s", clause, t.Name)
	}
	return nil
}
