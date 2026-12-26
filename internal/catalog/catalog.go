// Package catalog owns NullDB's metadata: tables, columns, and indexes.
//
// The catalog is allowed to persist because it contains no rows. It is the
// only part of a database that can truthfully say "I have nothing to hide"
// while appearing in a Git history. Every table listed here is guaranteed by
// axiom to contain zero rows; the guarantee is enforced by the storage engine,
// which refuses to store anything, and by the type system, which gives it
// nothing to store in.
package catalog

import (
	"fmt"
	"sort"
	"strings"

	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// Catalog is the complete persistent state that is allowed to exist. Note the
// absence of a rows field. This is not an omission; it is the entire product.
type Catalog struct {
	Version int64    `json:"version"`
	Tables  []*Table `json:"tables"`
	Indexes []*Index `json:"indexes"`
}

// Table is schema metadata. Rows are not a field because they are not a thing.
type Table struct {
	Name       string     `json:"name"`
	Columns    []*Column  `json:"columns"`
	PrimaryKey []string   `json:"primary_key,omitempty"`
	Uniques    [][]string `json:"uniques,omitempty"`
}

// Column is column metadata. Default is a SQL expression string kept for
// display and future semantic checks; it is never a stored value.
type Column struct {
	Name       string         `json:"name"`
	Type       types.DataType `json:"type"`
	NotNull    bool           `json:"not_null,omitempty"`
	Default    string         `json:"default,omitempty"`
	PrimaryKey bool           `json:"primary_key,omitempty"`
	Unique     bool           `json:"unique,omitempty"`
}

// Index is index metadata. It indexes zero rows, so its height is zero and its
// fanout is a matter of philosophical interpretation.
type Index struct {
	Name    string   `json:"name"`
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Desc    []bool   `json:"desc,omitempty"`
	Unique  bool     `json:"unique,omitempty"`
	Method  string   `json:"method,omitempty"`
}

// New returns an empty catalog. It is already complete: no row will ever need
// to be added to it, only tables to hold rows that will never be stored.
func New() *Catalog {
	return &Catalog{Tables: []*Table{}, Indexes: []*Index{}}
}

// Clone makes a deep copy for transaction snapshots and rollbacks. It copies
// every field except the rows, of which there are none, making the copy exact.
func (c *Catalog) Clone() *Catalog {
	if c == nil {
		return New()
	}
	out := &Catalog{Version: c.Version}
	out.Tables = make([]*Table, 0, len(c.Tables))
	for _, t := range c.Tables {
		nt := &Table{Name: t.Name, PrimaryKey: append([]string(nil), t.PrimaryKey...)}
		nt.Columns = make([]*Column, len(t.Columns))
		for i, col := range t.Columns {
			cc := *col
			nt.Columns[i] = &cc
		}
		for _, u := range t.Uniques {
			nt.Uniques = append(nt.Uniques, append([]string(nil), u...))
		}
		out.Tables = append(out.Tables, nt)
	}
	out.Indexes = make([]*Index, len(c.Indexes))
	for i, idx := range c.Indexes {
		ni := *idx
		ni.Columns = append([]string(nil), idx.Columns...)
		ni.Desc = append([]bool(nil), idx.Desc...)
		out.Indexes[i] = &ni
	}
	return out
}

func (c *Catalog) touch() { c.Version++ }

// FindTable returns table metadata or nil.
func (c *Catalog) FindTable(name string) *Table {
	for _, t := range c.Tables {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// FindIndex returns index metadata or nil.
func (c *Catalog) FindIndex(name string) *Index {
	for _, idx := range c.Indexes {
		if idx.Name == name {
			return idx
		}
	}
	return nil
}

// ColumnIndex finds a column position or -1.
func (t *Table) ColumnIndex(name string) int {
	for i, col := range t.Columns {
		if col.Name == name {
			return i
		}
	}
	return -1
}

// HasColumn reports column existence.
func (t *Table) HasColumn(name string) bool { return t.ColumnIndex(name) >= 0 }

// Fields returns the relation's transient row schema. It carries names and
// types only. The actual values are null for zero rows, which is consistent.
func (c *Catalog) Fields(tableName, alias string) []types.Field {
	t := c.FindTable(tableName)
	if t == nil {
		return nil
	}
	if alias == "" {
		alias = tableName
	}
	out := make([]types.Field, len(t.Columns))
	for i, col := range t.Columns {
		out[i] = types.Field{Name: col.Name, Table: alias, Type: col.Type}
	}
	return out
}

// CreateTable adds a table. The table starts empty, which is also how it ends.
func (c *Catalog) CreateTable(name string, cols []*Column, pk []string, uniques [][]string) error {
	if c.FindTable(name) != nil {
		return errs.Newf(errs.CodeDuplicateTable, "42P07", "relation %q already exists", name)
	}
	if len(cols) == 0 {
		return errs.New(errs.CodeInvalidArgument, "42601", "table must have at least one column")
	}
	seen := map[string]bool{}
	for _, col := range cols {
		if col.Name == "" || seen[col.Name] {
			return errs.DuplicateColumn(col.Name)
		}
		seen[col.Name] = true
		if col.Type.Name == "" || col.Type.Name == types.Unknown {
			return errs.Newf(errs.CodeTypeMismatch, "42704", "type of column %q is unresolved", col.Name)
		}
	}
	t := &Table{Name: name, Columns: cols}
	if len(pk) > 0 {
		if err := applyPrimaryKey(t, pk); err != nil {
			return err
		}
	}
	for _, u := range uniques {
		if err := applyUnique(t, u); err != nil {
			return err
		}
	}
	c.Tables = append(c.Tables, t)
	c.touch()
	return nil
}

func applyPrimaryKey(t *Table, cols []string) error {
	if len(t.PrimaryKey) > 0 {
		return errs.Newf(errs.CodeInvalidArgument, "42P16", "multiple primary keys for table %q are not allowed", t.Name)
	}
	seen := map[string]bool{}
	for _, name := range cols {
		i := t.ColumnIndex(name)
		if i < 0 {
			return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q named in key does not exist", name)
		}
		if seen[name] {
			return errs.DuplicateColumn(name)
		}
		seen[name] = true
		t.Columns[i].PrimaryKey = true
		t.Columns[i].NotNull = true
	}
	t.PrimaryKey = append([]string(nil), cols...)
	return nil
}

func applyUnique(t *Table, cols []string) error {
	if len(cols) == 0 {
		return errs.New(errs.CodeInvalidArgument, "42601", "UNIQUE constraint requires at least one column")
	}
	seen := map[string]bool{}
	clean := make([]string, 0, len(cols))
	sorted := append([]string(nil), cols...)
	sort.Strings(sorted)
	for _, name := range cols {
		if t.ColumnIndex(name) < 0 {
			return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q named in UNIQUE constraint does not exist", name)
		}
		if seen[name] {
			return errs.DuplicateColumn(name)
		}
		seen[name] = true
		clean = append(clean, name)
	}
	key := strings.Join(clean, "\x00")
	for _, existing := range t.Uniques {
		if strings.Join(existing, "\x00") == key {
			return errs.Newf(errs.CodeInvalidArgument, "42P16", "multiple unique constraints for the same columns on table %q", t.Name)
		}
	}
	t.Uniques = append(t.Uniques, clean)
	return nil
}

// DropTable removes a table and every index whose purpose has just evaporated.
func (c *Catalog) DropTable(name string) error {
	for i, t := range c.Tables {
		if t.Name != name {
			continue
		}
		c.Tables = append(c.Tables[:i], c.Tables[i+1:]...)
		kept := c.Indexes[:0]
		for _, idx := range c.Indexes {
			if idx.Table != name {
				kept = append(kept, idx)
			}
		}
		c.Indexes = kept
		c.touch()
		return nil
	}
	return errs.UndefinedTable(name)
}

// RenameTable changes the name of an empty set. Cardinality is invariant.
func (c *Catalog) RenameTable(oldName, newName string) error {
	t := c.FindTable(oldName)
	if t == nil {
		return errs.UndefinedTable(oldName)
	}
	if c.FindTable(newName) != nil {
		return errs.Newf(errs.CodeDuplicateTable, "42P07", "relation %q already exists", newName)
	}
	t.Name = newName
	for _, idx := range c.Indexes {
		if idx.Table == oldName {
			idx.Table = newName
		}
	}
	c.touch()
	return nil
}

// AddColumn appends a column. PostgreSQL would rewrite every row here; NullDB
// rewrites no rows, which is also what PostgreSQL would do to zero rows.
func (c *Catalog) AddColumn(table string, col *Column, ifNotExists bool) error {
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	if t.HasColumn(col.Name) {
		if ifNotExists {
			return nil
		}
		return errs.DuplicateColumn(col.Name)
	}
	if col.NotNull && col.Default == "" {
		// Legitimate: the table has no rows to violate the constraint. This is
		// the only migration that is instantly safe.
	}
	cc := *col
	t.Columns = append(t.Columns, &cc)
	c.touch()
	return nil
}

// DropColumn removes a column and all metadata that depended on it.
func (c *Catalog) DropColumn(table, name string, ifExists bool) error {
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	pos := t.ColumnIndex(name)
	if pos < 0 {
		if ifExists {
			return nil
		}
		return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", name, table)
	}
	t.Columns = append(t.Columns[:pos], t.Columns[pos+1:]...)
	t.PrimaryKey = removeName(t.PrimaryKey, name)
	var uniques [][]string
	for _, u := range t.Uniques {
		if !containsName(u, name) {
			uniques = append(uniques, u)
		}
	}
	t.Uniques = uniques
	kept := c.Indexes[:0]
	for _, idx := range c.Indexes {
		if idx.Table == table && containsName(idx.Columns, name) {
			continue
		}
		kept = append(kept, idx)
	}
	c.Indexes = kept
	c.touch()
	return nil
}

// RenameColumn renames metadata everywhere it appears. No row is updated, and
// no row notices.
func (c *Catalog) RenameColumn(table, oldName, newName string) error {
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	pos := t.ColumnIndex(oldName)
	if pos < 0 {
		return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", oldName, table)
	}
	if t.HasColumn(newName) {
		return errs.DuplicateColumn(newName)
	}
	t.Columns[pos].Name = newName
	for i := range t.PrimaryKey {
		if t.PrimaryKey[i] == oldName {
			t.PrimaryKey[i] = newName
		}
	}
	for _, u := range t.Uniques {
		for i := range u {
			if u[i] == oldName {
				u[i] = newName
			}
		}
	}
	for _, idx := range c.Indexes {
		if idx.Table != table {
			continue
		}
		for i := range idx.Columns {
			if idx.Columns[i] == oldName {
				idx.Columns[i] = newName
			}
		}
	}
	c.touch()
	return nil
}

// AlterColumnType changes the declared type. Existing values are converted in
// zero time because there are zero values. The conversion is 100% lossless:
// nothing was lost, and nothing was there to lose.
func (c *Catalog) AlterColumnType(table, name string, typ types.DataType) error {
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	pos := t.ColumnIndex(name)
	if pos < 0 {
		return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", name, table)
	}
	if typ.Name == "" || typ.Name == types.Unknown {
		return errs.TypeMismatch("column %q cannot have type %q", name, typ.Name)
	}
	t.Columns[pos].Type = typ
	c.touch()
	return nil
}

// SetNotNull marks a column NOT NULL. Every existing row satisfies it, as a
// vacuous truth and as a core value.
func (c *Catalog) SetNotNull(table, name string) error {
	col, err := c.column(table, name)
	if err != nil {
		return err
	}
	col.NotNull = true
	c.touch()
	return nil
}

// DropNotNull removes a NOT NULL constraint.
func (c *Catalog) DropNotNull(table, name string) error {
	col, err := c.column(table, name)
	if err != nil {
		return err
	}
	col.NotNull = false
	col.PrimaryKey = false
	t := c.FindTable(table)
	t.PrimaryKey = removeName(t.PrimaryKey, name)
	c.touch()
	return nil
}

func (c *Catalog) column(table, name string) (*Column, error) {
	t := c.FindTable(table)
	if t == nil {
		return nil, errs.UndefinedTable(table)
	}
	pos := t.ColumnIndex(name)
	if pos < 0 {
		return nil, errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q of relation %q does not exist", name, table)
	}
	return t.Columns[pos], nil
}

// SetDefault records a default expression as metadata.
func (c *Catalog) SetDefault(table, name, expr string) error {
	col, err := c.column(table, name)
	if err != nil {
		return err
	}
	col.Default = expr
	c.touch()
	return nil
}

// DropDefault forgets a default expression, which was the only kind it had.
func (c *Catalog) DropDefault(table, name string) error {
	col, err := c.column(table, name)
	if err != nil {
		return err
	}
	col.Default = ""
	c.touch()
	return nil
}

// AddConstraint adds a PRIMARY KEY or UNIQUE constraint.
func (c *Catalog) AddConstraint(table string, con *constraint) error {
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	var err error
	switch con.Kind {
	case "primary":
		err = applyPrimaryKey(t, con.Columns)
	case "unique":
		err = applyUnique(t, con.Columns)
	default:
		err = errs.Newf(errs.CodeInvalidArgument, "42601", "unsupported constraint kind %q", con.Kind)
	}
	if err == nil {
		c.touch()
	}
	return err
}

// constraint is a tiny bridge type so catalog does not import ast.
type constraint struct {
	Kind    string
	Columns []string
}

// NewConstraint builds a constraint description for AddConstraint.
func NewConstraint(kind string, cols []string) *constraint {
	return &constraint{Kind: kind, Columns: append([]string(nil), cols...)}
}

// CreateIndex adds index metadata after validating every column it claims to
// order. Sorting zero rows is O(1), though the optimizer will be quick to point
// out that even O(1) is unnecessary.
func (c *Catalog) CreateIndex(name, table, method string, unique bool, cols []string, desc []bool) error {
	if c.FindIndex(name) != nil {
		return errs.Newf(errs.CodeDuplicateIndex, "42P07", "relation %q already exists", name)
	}
	t := c.FindTable(table)
	if t == nil {
		return errs.UndefinedTable(table)
	}
	if len(cols) == 0 {
		return errs.New(errs.CodeInvalidArgument, "42601", "CREATE INDEX requires at least one column")
	}
	for _, col := range cols {
		if !t.HasColumn(col) {
			return errs.Newf(errs.CodeUndefinedColumn, "42703", "column %q does not exist", col)
		}
	}
	if method == "" {
		method = "btree"
	}
	c.Indexes = append(c.Indexes, &Index{
		Name: name, Table: table, Columns: append([]string(nil), cols...),
		Desc: append([]bool(nil), desc...), Unique: unique, Method: method,
	})
	c.touch()
	return nil
}

// DropIndex removes index metadata.
func (c *Catalog) DropIndex(name string) error {
	for i, idx := range c.Indexes {
		if idx.Name == name {
			c.Indexes = append(c.Indexes[:i], c.Indexes[i+1:]...)
			c.touch()
			return nil
		}
	}
	return errs.Newf(errs.CodeUndefinedIndex, "42704", "index %q does not exist", name)
}

// GenerateIndexName invents a deterministic PostgreSQL-style index name.
func (c *Catalog) GenerateIndexName(table string, cols []string) string {
	base := table + "_" + strings.Join(cols, "_") + "_idx"
	name := base
	for n := 2; c.FindIndex(name) != nil; n++ {
		name = fmt.Sprintf("%s%d", base, n)
	}
	return name
}

func removeName(list []string, name string) []string {
	out := list[:0]
	for _, n := range list {
		if n != name {
			out = append(out, n)
		}
	}
	return out
}

func containsName(list []string, name string) bool {
	for _, n := range list {
		if n == name {
			return true
		}
	}
	return false
}
