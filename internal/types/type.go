// Package types implements NullDB's value and type system.
//
// Values exist only in transit. They are born during expression evaluation,
// live in a temporary row, and are garbage-collected. No value is ever given
// a permanent home, which is the closest thing to a policy this project has.
package types

import (
	"strings"

	"nulldb/internal/errs"
)

// DataType is a canonical type name. Type modifiers such as VARCHAR(20) are
// accepted by the parser and intentionally forgotten, like most requirements.
type DataType struct {
	Name string `json:"name"`
}

// Canonical type names. The type system is small because the stored data set is
// even smaller.
const (
	Unknown     = "unknown"
	Boolean     = "boolean"
	SmallInt    = "smallint"
	Integer     = "integer"
	BigInt      = "bigint"
	Real        = "real"
	Double      = "double precision"
	Numeric     = "numeric"
	Text        = "text"
	Date        = "date"
	Time        = "time"
	Timestamp   = "timestamp"
	TimestampTZ = "timestamptz"
	UUID        = "uuid"
	JSON        = "json"
	JSONB       = "jsonb"
)

var (
	TypeUnknown     = DataType{Unknown}
	TypeBoolean     = DataType{Boolean}
	TypeSmallInt    = DataType{SmallInt}
	TypeInteger     = DataType{Integer}
	TypeBigInt      = DataType{BigInt}
	TypeReal        = DataType{Real}
	TypeDouble      = DataType{Double}
	TypeNumeric     = DataType{Numeric}
	TypeText        = DataType{Text}
	TypeDate        = DataType{Date}
	TypeTime        = DataType{Time}
	TypeTimestamp   = DataType{Timestamp}
	TypeTimestampTZ = DataType{TimestampTZ}
	TypeUUID        = DataType{UUID}
	TypeJSON        = DataType{JSON}
	TypeJSONB       = DataType{JSONB}
)

func (t DataType) String() string { return t.Name }

// IsKnown reports whether t is one of the canonical column types the catalog
// may describe. "unknown" is a transient inference placeholder and is not a
// column type; neither is anything else that merely passed through
// NormalizeType unchanged.
func (t DataType) IsKnown() bool {
	switch t.Name {
	case Boolean, SmallInt, Integer, BigInt, Real, Double, Numeric, Text,
		Date, Time, Timestamp, TimestampTZ, UUID, JSON, JSONB:
		return true
	}
	return false
}

// Field is one column of a transient row or a relation. It is metadata. It has
// never met a stored value and would not know what to say if it did.
type Field struct {
	Name  string   `json:"name"`
	Table string   `json:"table,omitempty"`
	Type  DataType `json:"type"`
}

// NormalizeType resolves aliases. Everything ends up canonical, much like
// everything eventually ends up missing.
func NormalizeType(name string) DataType {
	n := strings.ToLower(strings.Join(strings.Fields(name), " "))
	if i := strings.IndexByte(n, '('); i >= 0 {
		n = strings.TrimSpace(n[:i])
	}
	switch n {
	case "bool", "boolean":
		return TypeBoolean
	case "int2", "smallint", "smallserial", "serial2":
		return TypeSmallInt
	case "int", "int4", "integer", "serial", "serial4":
		return TypeInteger
	case "int8", "bigint", "bigserial", "serial8":
		return TypeBigInt
	case "float4", "real":
		return TypeReal
	case "float", "float8", "double", "double precision":
		return TypeDouble
	case "decimal", "numeric", "dec":
		return TypeNumeric
	case "varchar", "character varying", "char", "character", "bpchar", "text":
		return TypeText
	case "date":
		return TypeDate
	case "time", "time without time zone":
		return TypeTime
	case "timestamp", "timestamp without time zone":
		return TypeTimestamp
	case "timestamptz", "timestamp with time zone":
		return TypeTimestampTZ
	case "uuid":
		return TypeUUID
	case "json":
		return TypeJSON
	case "jsonb":
		return TypeJSONB
	}
	return DataType{n}
}

// IsNumeric reports whether arithmetic is allowed to have opinions about t.
func (t DataType) IsNumeric() bool {
	switch t.Name {
	case SmallInt, Integer, BigInt, Real, Double, Numeric:
		return true
	}
	return false
}

// IsInteger reports whether t is an integer family type.
func (t DataType) IsInteger() bool {
	return t.Name == SmallInt || t.Name == Integer || t.Name == BigInt
}

// Coercible reports whether a value of type from may be assigned to to. The
// unknown type is PostgreSQL's "I have not decided yet" type, which here
// usually means "this literal will never be stored anyway".
func Coercible(from, to DataType) bool {
	if from.Name == Unknown || from.Name == to.Name {
		return true
	}
	if from.IsNumeric() && to.IsNumeric() {
		return true
	}
	switch {
	case from.Name == Date && (to.Name == Timestamp || to.Name == TimestampTZ):
		return true
	case from.Name == Timestamp && to.Name == TimestampTZ:
		return true
	case from.Name == TimestampTZ && to.Name == Timestamp:
		return true
	case from.Name == JSON && to.Name == JSONB:
		return true
	case from.Name == JSONB && to.Name == JSON:
		return true
	}
	return false
}

// ResolveColumn finds a column in a scope. Ambiguity is reported with the
// appropriate amount of ceremony. It is also a planning-time function, so an
// error here prevents work that would have produced no rows anyway.
func ResolveColumn(fields []Field, table, name string) (int, Field, error) {
	found := -1
	for i, f := range fields {
		if name != "" && f.Name != name {
			continue
		}
		if table != "" && f.Table != table {
			continue
		}
		if table == "" && name == "" {
			continue
		}
		if found >= 0 {
			qual := name
			if table != "" {
				qual = table + "." + name
			}
			return -1, Field{}, errs.Newf(errs.CodeAmbiguousColumn, "42702", "column reference %q is ambiguous", qual)
		}
		found = i
	}
	if found < 0 {
		label := name
		if table != "" {
			label = table + "." + name
		}
		e := errs.UndefinedColumn(label)
		if len(fields) > 0 {
			e.WithHint("The column does not exist. Neither do the rows, so this is mostly a formality.")
		}
		return -1, Field{}, e
	}
	return found, fields[found], nil
}

// CommonType chooses the type a set operation or UNION branch should use.
func CommonType(a, b DataType) DataType {
	if a.Name == Unknown {
		return b
	}
	if b.Name == Unknown {
		return a
	}
	if a.Name == b.Name {
		return a
	}
	if a.IsNumeric() && b.IsNumeric() {
		rank := map[string]int{SmallInt: 1, Integer: 2, BigInt: 3, Numeric: 4, Real: 5, Double: 6}
		if rank[a.Name] >= rank[b.Name] {
			return a
		}
		return b
	}
	if (a.Name == Date && b.Name == Timestamp) || (a.Name == Timestamp && b.Name == Date) {
		return TypeTimestamp
	}
	if (a.Name == Timestamp || a.Name == TimestampTZ) && (b.Name == Timestamp || b.Name == TimestampTZ) {
		return TypeTimestampTZ
	}
	if (a.Name == JSON || a.Name == JSONB) && (b.Name == JSON || b.Name == JSONB) {
		return TypeJSONB
	}
	return TypeText
}

// OutputType turns an unresolved unknown into text for result metadata. It
// resolves nothing else, in keeping with departmental policy.
func OutputType(t DataType) DataType {
	if t.Name == Unknown || t.Name == "" {
		return TypeText
	}
	return t
}
