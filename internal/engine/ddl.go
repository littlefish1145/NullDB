package engine

import (
	"context"
	"fmt"

	"nulldb/internal/ast"
	"nulldb/internal/catalog"
	"nulldb/internal/dena"
	"nulldb/internal/errs"
)

// This file implements DDL. DDL is the only part of NullDB that changes
// anything durable, and it changes only metadata: table shapes, column types,
// constraints, and indexes over nothing. The catalog is a real, versioned
// object recorded in DENA State and witnessed by Audit. Row data is not
// involved, cannot be involved, and has retained counsel.

// commitDDL installs a candidate catalog if it differs from the session's
// current catalog. The order of operations depends on the transaction mode:
//
//   - Autocommit: DENA State records the new catalog and the Audit ledger
//     records the State commit's hash first. Only after both succeed is the
//     in-memory catalog swapped, so a storage failure cannot leave the session
//     claiming metadata that never became durable.
//   - Explicit transaction: the candidate is staged in memory only. It will be
//     recorded as one State commit when the transaction commits, if the final
//     catalog version differs from the version at BEGIN. Rollback restores
//     the snapshot, including its version number.
//
// The session catalog pointer is updated in place (*db.cat = *work) so the
// transaction manager, which holds the same pointer, continues to see the same
// catalog object. It returns true when the catalog actually changed.
func (db *DB) commitDDL(ctx context.Context, work *catalog.Catalog, command, object string) (bool, error) {
	if work == nil || work.Version == db.cat.Version {
		return false, nil
	}
	if db.txm.Active() {
		*db.cat = *work
		return true, nil
	}
	ev := dena.Event{Kind: dena.EventCommit, Command: command, Object: object, Catalog: work.Clone()}
	if err := db.store.Record(ctx, ev); err != nil {
		return false, storageErr(err)
	}
	*db.cat = *work
	return true, nil
}

func noopDDL(command, message string) Result {
	return Result{Kind: "ddl", Command: command, Message: message}
}

func ddlResult(command, message string) Result {
	return Result{Kind: "ddl", Command: command, Message: message}
}

// execCreateTable creates an empty table. It is created empty and stays empty;
// the only question is how many columns of emptiness it will have.
func (db *DB) execCreateTable(ctx context.Context, s *ast.CreateTableStmt) (Result, error) {
	name, err := qualifiedName(s.Name)
	if err != nil {
		return Result{}, err
	}
	if db.cat.FindTable(name) != nil {
		if s.IfNotExists {
			return noopDDL("CREATE TABLE", fmt.Sprintf("relation %q already exists, skipped (still 0 rows)", name)), nil
		}
		return Result{}, errs.Newf(errs.CodeDuplicateTable, "42P07", "relation %q already exists", name)
	}
	cols, pk, uniques, err := buildColumns(s)
	if err != nil {
		return Result{}, err
	}
	work := db.cat.Clone()
	if err := work.CreateTable(name, cols, pk, uniques); err != nil {
		return Result{}, err
	}
	if _, err := db.commitDDL(ctx, work, "CREATE TABLE", name); err != nil {
		return Result{}, err
	}
	return ddlResult("CREATE TABLE", fmt.Sprintf("CREATE TABLE: relation %q created with %d column(s); 0 rows", name, len(cols))), nil
}

// execDropTable drops one or more tables atomically with respect to metadata:
// all names are resolved and removed on a clone before anything is recorded.
// Dropping a table loses no rows, only the metadata describing where rows
// would have gone if NullDB had allowed any.
func (db *DB) execDropTable(ctx context.Context, s *ast.DropTableStmt) (Result, error) {
	if len(s.Names) == 0 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "DROP TABLE requires at least one relation name")
	}
	work := db.cat.Clone()
	dropped := 0
	for _, obj := range s.Names {
		name, err := qualifiedName(obj)
		if err != nil {
			return Result{}, err
		}
		if work.FindTable(name) == nil {
			if s.IfExists {
				continue
			}
			return Result{}, errs.UndefinedTable(name)
		}
		if err := work.DropTable(name); err != nil {
			return Result{}, err
		}
		dropped++
	}
	if dropped == 0 {
		return noopDDL("DROP TABLE", "DROP TABLE: nothing to drop (IF EXISTS); 0 rows lost"), nil
	}
	if _, err := db.commitDDL(ctx, work, "DROP TABLE", "tables"); err != nil {
		return Result{}, err
	}
	return ddlResult("DROP TABLE", fmt.Sprintf("DROP TABLE: %d table(s) dropped; 0 rows lost", dropped)), nil
}

// execAlterTable applies one ALTER TABLE action to a clone of the catalog. The
// original is untouched until the clone validates and (in autocommit mode) is
// recorded in DENA. Skeleton edits to empty tables are the safest migrations
// in the industry, which is a low bar and also our entire business model.
func (db *DB) execAlterTable(ctx context.Context, s *ast.AlterTableStmt) (Result, error) {
	name, err := qualifiedName(s.Name)
	if err != nil {
		return Result{}, err
	}
	work := db.cat.Clone()
	if work.FindTable(name) == nil && s.IfExists {
		return noopDDL("ALTER TABLE", fmt.Sprintf("relation %q does not exist, skipped", name)), nil
	}
	if work.FindTable(name) == nil {
		return Result{}, errs.UndefinedTable(name)
	}
	act := s.Action
	object := name
	summary := ""

	switch act.Kind {
	case ast.AlterAddColumn:
		if act.Column == nil {
			return Result{}, errs.New(errs.CodeInternal, "XX000", "ALTER TABLE ADD COLUMN has no column definition")
		}
		col, err := columnFromDef(*act.Column)
		if err != nil {
			return Result{}, err
		}
		t := work.FindTable(name)
		existed := t.HasColumn(col.Name)
		if err := work.AddColumn(name, col, act.IfNotExists); err != nil {
			return Result{}, err
		}
		if !existed {
			if col.PrimaryKey {
				if err := work.AddConstraint(name, catalog.NewConstraint("primary", []string{col.Name})); err != nil {
					return Result{}, err
				}
			}
			if col.Unique {
				if err := work.AddConstraint(name, catalog.NewConstraint("unique", []string{col.Name})); err != nil {
					return Result{}, err
				}
			}
		}
		summary = fmt.Sprintf("column %q added (constraints already satisfied by 0 rows)", col.Name)

	case ast.AlterDropColumn:
		t := work.FindTable(name)
		pos := t.ColumnIndex(act.Name)
		if pos < 0 {
			if !act.IfExists {
				return Result{}, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", act.Name, name)
			}
			summary = fmt.Sprintf("column %q does not exist, skipped", act.Name)
			break
		}
		if len(t.Columns) == 1 {
			return Result{}, errs.Newf(errs.CodeInvalidArgument, "42P16", "cannot drop column %q of relation %q because it is the only column", act.Name, name)
		}
		if err := work.DropColumn(name, act.Name, act.IfExists); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("column %q dropped along with dependent index metadata; 0 values discarded", act.Name)

	case ast.AlterRenameCol:
		if err := work.RenameColumn(name, act.Name, act.NewName); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("column %q renamed to %q", act.Name, act.NewName)

	case ast.AlterRenameTbl:
		if act.NewName == "" {
			return Result{}, errs.New(errs.CodeSyntax, "42601", "ALTER TABLE RENAME requires a new name")
		}
		if err := work.RenameTable(name, act.NewName); err != nil {
			return Result{}, err
		}
		object = act.NewName
		summary = fmt.Sprintf("relation %q renamed to %q", name, act.NewName)

	case ast.AlterType:
		if err := work.AlterColumnType(name, act.Name, act.Type); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("column %q type changed to %s; zero values converted losslessly", act.Name, act.Type.String())

	case ast.AlterSetNotNull:
		if err := work.SetNotNull(name, act.Name); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("column %q set NOT NULL; every existing row complies vacuously", act.Name)

	case ast.AlterDropNotNull:
		if err := work.DropNotNull(name, act.Name); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("column %q dropped NOT NULL", act.Name)

	case ast.AlterSetDefault:
		t := work.FindTable(name)
		pos := t.ColumnIndex(act.Name)
		if pos < 0 {
			return Result{}, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", act.Name, name)
		}
		if err := validateDefault(act.Expr, t.Columns[pos].Type, act.Name); err != nil {
			return Result{}, err
		}
		if err := work.SetDefault(name, act.Name, renderExpr(act.Expr)); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("default for column %q recorded as metadata", act.Name)

	case ast.AlterDropDefault:
		if err := work.DropDefault(name, act.Name); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("default for column %q dropped", act.Name)

	case ast.AlterAddConstraint:
		if act.Constraint == nil {
			return Result{}, errs.New(errs.CodeInvalidArgument, "42601", "ALTER TABLE ADD CONSTRAINT requires a constraint")
		}
		if act.Constraint.Kind != "primary" && act.Constraint.Kind != "unique" {
			return Result{}, errs.NotSupported("constraint kind " + act.Constraint.Kind)
		}
		if err := work.AddConstraint(name, catalog.NewConstraint(act.Constraint.Kind, act.Constraint.Columns)); err != nil {
			return Result{}, err
		}
		summary = fmt.Sprintf("%s constraint added; trivially satisfied by 0 rows", act.Constraint.Kind)

	default:
		return Result{}, errs.Newf(errs.CodeNotSupported, "0A000", "ALTER TABLE action %q is not supported", act.Kind)
	}

	changed, err := db.commitDDL(ctx, work, "ALTER TABLE", object)
	if err != nil {
		return Result{}, err
	}
	if !changed {
		return noopDDL("ALTER TABLE", fmt.Sprintf("ALTER TABLE: %s; catalog unchanged", summary)), nil
	}
	return ddlResult("ALTER TABLE", "ALTER TABLE: "+summary), nil
}

// execCreateIndex records index metadata over an empty table. Building the
// index visits zero rows, so it takes constant time and produces an index of
// height zero, the minimum permitted by the laws of indexing and physics.
func (db *DB) execCreateIndex(ctx context.Context, s *ast.CreateIndexStmt) (Result, error) {
	table, err := qualifiedName(s.Table)
	if err != nil {
		return Result{}, err
	}
	work := db.cat.Clone()
	t := work.FindTable(table)
	if t == nil {
		return Result{}, errs.UndefinedTable(table)
	}
	if len(s.Columns) == 0 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "CREATE INDEX requires at least one column")
	}
	cols := make([]string, len(s.Columns))
	desc := make([]bool, len(s.Columns))
	for i, c := range s.Columns {
		cols[i] = c.Name
		desc[i] = c.Desc
		if !t.HasColumn(c.Name) {
			return Result{}, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", c.Name, table)
		}
	}
	name := s.Name
	if name == "" {
		name = work.GenerateIndexName(table, cols)
	}
	if work.FindIndex(name) != nil {
		if s.IfNotExists {
			return noopDDL("CREATE INDEX", fmt.Sprintf("index %q already exists, skipped", name)), nil
		}
		return Result{}, errs.Newf(errs.CodeDuplicateIndex, "42P07", "relation %q already exists", name)
	}
	if s.Where != nil {
		if err := checkBoolExpr(s.Where, work.Fields(table, ""), "WHERE"); err != nil {
			return Result{}, err
		}
	}
	if err := work.CreateIndex(name, table, s.Method, s.Unique, cols, desc); err != nil {
		return Result{}, err
	}
	if _, err := db.commitDDL(ctx, work, "CREATE INDEX", name); err != nil {
		return Result{}, err
	}
	qual := ""
	if s.Unique {
		qual = "unique "
	}
	return ddlResult("CREATE INDEX", fmt.Sprintf("CREATE %sINDEX: index %q on %q created over 0 rows (height 0, perfectly balanced)", qual, name, table)), nil
}

// execDropIndex removes index metadata atomically.
func (db *DB) execDropIndex(ctx context.Context, s *ast.DropIndexStmt) (Result, error) {
	if len(s.Names) == 0 {
		return Result{}, errs.New(errs.CodeSyntax, "42601", "DROP INDEX requires at least one index name")
	}
	work := db.cat.Clone()
	dropped := 0
	for _, obj := range s.Names {
		name, err := qualifiedName(obj)
		if err != nil {
			return Result{}, err
		}
		if work.FindIndex(name) == nil {
			if s.IfExists {
				continue
			}
			return Result{}, errs.Newf(errs.CodeUndefinedIndex, "42704", "index %q does not exist", name)
		}
		if err := work.DropIndex(name); err != nil {
			return Result{}, err
		}
		dropped++
	}
	if dropped == 0 {
		return noopDDL("DROP INDEX", "DROP INDEX: nothing to drop (IF EXISTS)"), nil
	}
	if _, err := db.commitDDL(ctx, work, "DROP INDEX", "indexes"); err != nil {
		return Result{}, err
	}
	return ddlResult("DROP INDEX", fmt.Sprintf("DROP INDEX: %d index(es) dropped; 0 indexed rows discarded", dropped)), nil
}
