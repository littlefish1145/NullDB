package catalog

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// Validate checks catalog invariants. Its most important invariant is the one
// it cannot even express: no row data. The JSON decoder uses DisallowUnknownFields
// so a rogue "rows" key is a hard error, not an ignored field. The catalog is
// structurally incapable of carrying the thing it is not allowed to carry.
func (c *Catalog) Validate() error {
	if c == nil {
		return errs.New(errs.CodeStorage, "XX001", "catalog is missing, like the rows")
	}
	if c.Version < 0 {
		return errs.New(errs.CodeStorage, "XX001", "catalog version cannot be negative")
	}
	tableNames := map[string]bool{}
	for _, t := range c.Tables {
		if t == nil || t.Name == "" || tableNames[t.Name] {
			return errs.New(errs.CodeStorage, "XX001", "invalid or duplicate table name in catalog")
		}
		tableNames[t.Name] = true
		colNames := map[string]bool{}
		for _, col := range t.Columns {
			if col == nil || col.Name == "" || colNames[col.Name] {
				return errs.Newf(errs.CodeStorage, "XX001", "invalid or duplicate column in table %q", t.Name)
			}
			colNames[col.Name] = true
			if col.Type.Name == "" {
				return errs.Newf(errs.CodeStorage, "XX001", "column %q has no type", col.Name)
			}
			if types.NormalizeType(col.Type.Name).Name != col.Type.Name {
				return errs.Newf(errs.CodeStorage, "XX001", "column %q has non-canonical type %q", col.Name, col.Type.Name)
			}
			if !col.Type.IsKnown() {
				return errs.Newf(errs.CodeStorage, "XX001", "column %q has unknown type %q", col.Name, col.Type.Name)
			}
		}
		for _, pk := range t.PrimaryKey {
			if !colNames[pk] {
				return errs.Newf(errs.CodeStorage, "XX001", "primary key references missing column %q", pk)
			}
		}
		for _, u := range t.Uniques {
			for _, name := range u {
				if !colNames[name] {
					return errs.Newf(errs.CodeStorage, "XX001", "unique constraint references missing column %q", name)
				}
			}
		}
	}
	indexNames := map[string]bool{}
	for _, idx := range c.Indexes {
		if idx == nil || idx.Name == "" || indexNames[idx.Name] {
			return errs.New(errs.CodeStorage, "XX001", "invalid or duplicate index name in catalog")
		}
		indexNames[idx.Name] = true
		t := c.FindTable(idx.Table)
		if t == nil {
			return errs.Newf(errs.CodeStorage, "XX001", "index %q references missing table %q", idx.Name, idx.Table)
		}
		for _, name := range idx.Columns {
			if !t.HasColumn(name) {
				return errs.Newf(errs.CodeStorage, "XX001", "index %q references missing column %q", idx.Name, name)
			}
		}
	}
	return nil
}

// DecodeValidated parses catalog JSON with unknown fields forbidden. This is
// the no-row-data gate used by the DENA verifier on every state commit.
func DecodeValidated(data []byte) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	c := &Catalog{}
	if err := dec.Decode(c); err != nil {
		return nil, errs.Newf(errs.CodeStorage, "XX001", "catalog metadata is invalid (no row data is representable here): %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errs.New(errs.CodeStorage, "XX001", "catalog metadata has trailing content")
	}
	if c.Tables == nil {
		c.Tables = []*Table{}
	}
	if c.Indexes == nil {
		c.Indexes = []*Index{}
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Marshal renders the catalog deterministically. Encoding/json sorts map keys,
// and there are no maps here, so the output is stable across runs and moods.
func (c *Catalog) Marshal() ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, errs.Newf(errs.CodeStorage, "XX001", "cannot encode catalog metadata: %v", err)
	}
	return append(data, '\n'), nil
}

// CountColumns is used in summaries. It counts metadata, never rows.
func (c *Catalog) CountColumns() int {
	n := 0
	for _, t := range c.Tables {
		n += len(t.Columns)
	}
	return n
}

// Describe renders a tiny deterministic summary for logs and audit records.
func (c *Catalog) Describe() string {
	var b strings.Builder
	b.WriteString("tables=")
	b.WriteString(itoa(len(c.Tables)))
	b.WriteString(" indexes=")
	b.WriteString(itoa(len(c.Indexes)))
	b.WriteString(" rows=0")
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
