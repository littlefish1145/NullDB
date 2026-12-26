package types

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Kind is a value's runtime type. It is deliberately smaller than the SQL type
// system: values have enough to worry about without also being persistent.
type Kind uint8

const (
	NullKind Kind = iota
	BoolKind
	IntKind
	FloatKind
	StringKind
)

// Value is an ephemeral SQL value. There is no Store method, no Save method,
// and no Serialize-to-disk method. This is not an oversight; it is the product.
type Value struct {
	Kind  Kind
	Bool  bool
	Int   int64
	Float float64
	Str   string
}

var Null = Value{Kind: NullKind}

func BoolValue(b bool) Value     { return Value{Kind: BoolKind, Bool: b} }
func IntValue(i int64) Value     { return Value{Kind: IntKind, Int: i} }
func FloatValue(f float64) Value { return Value{Kind: FloatKind, Float: f} }
func StringValue(s string) Value { return Value{Kind: StringKind, Str: s} }
func (v Value) IsNull() bool     { return v.Kind == NullKind }
func (v Value) IsNumeric() bool  { return v.Kind == IntKind || v.Kind == FloatKind }

// TypeName returns the runtime type as a SQL-flavoured name.
func (v Value) TypeName() string {
	switch v.Kind {
	case BoolKind:
		return Boolean
	case IntKind:
		return BigInt
	case FloatKind:
		return Numeric
	case StringKind:
		return Text
	}
	return Unknown
}

// AsFloat widens any number. It is the only promotion policy in the company
// that has never been blocked by finance.
func (v Value) AsFloat() (float64, bool) {
	switch v.Kind {
	case IntKind:
		return float64(v.Int), true
	case FloatKind:
		return v.Float, true
	}
	return 0, false
}

// Format renders a value for human consumption. NULL is rendered as an empty
// string, matching psql's default, because emptiness is our brand.
func (v Value) Format() string {
	switch v.Kind {
	case BoolKind:
		if v.Bool {
			return "true"
		}
		return "false"
	case IntKind:
		return strconv.FormatInt(v.Int, 10)
	case FloatKind:
		if v.Float == math.Trunc(v.Float) && math.Abs(v.Float) < 1e15 {
			return strconv.FormatFloat(v.Float, 'f', 1, 64)
		}
		return strconv.FormatFloat(v.Float, 'g', -1, 64)
	case StringKind:
		return v.Str
	}
	return ""
}

// Native returns a JSON-friendly Go value. null is represented by nil, which
// is the only employee of the representation department.
func (v Value) Native() any {
	switch v.Kind {
	case BoolKind:
		return v.Bool
	case IntKind:
		return v.Int
	case FloatKind:
		return v.Float
	case StringKind:
		return v.Str
	}
	return nil
}

// MarshalJSON emits the native JSON form, so machine clients never have to read
// a joke. The jokes are reserved for humans, who have time.
func (v Value) MarshalJSON() ([]byte, error) { return json.Marshal(v.Native()) }

// String is Format with a NULL label for debugging.
func (v Value) String() string {
	if v.Kind == NullKind {
		return "NULL"
	}
	return v.Format()
}

// Truth returns SQL three-valued truth. The boolean and the error both mean
// "not true"; callers that care about errors check separately.
func (v Value) Truth() (bool, bool) {
	switch v.Kind {
	case BoolKind:
		return v.Bool, true
	case NullKind:
		return false, false
	case IntKind:
		return v.Int != 0, true
	case FloatKind:
		return v.Float != 0, true
	case StringKind:
		switch strings.ToLower(strings.TrimSpace(v.Str)) {
		case "t", "true", "yes", "on", "1":
			return true, true
		case "f", "false", "no", "off", "0":
			return false, true
		}
	}
	return false, false
}

// Compare orders two non-null values. It returns -1, 0, or 1. Strings and
// numbers are coerced toward each other when it helps them communicate.
func Compare(a, b Value) (int, error) {
	if a.Kind == NullKind || b.Kind == NullKind {
		return 0, fmt.Errorf("NULL cannot be compared here")
	}
	if a.Kind == StringKind && b.Kind != StringKind {
		conv, err := Cast(a, DataType{b.TypeName()})
		if err == nil {
			a = conv
		}
	} else if b.Kind == StringKind && a.Kind != StringKind {
		conv, err := Cast(b, DataType{a.TypeName()})
		if err == nil {
			b = conv
		}
	}
	if a.IsNumeric() && b.IsNumeric() {
		if a.Kind == IntKind && b.Kind == IntKind {
			switch {
			case a.Int < b.Int:
				return -1, nil
			case a.Int > b.Int:
				return 1, nil
			}
			return 0, nil
		}
		af, _ := a.AsFloat()
		bf, _ := b.AsFloat()
		switch {
		case af < bf:
			return -1, nil
		case af > bf:
			return 1, nil
		case math.IsNaN(af) && math.IsNaN(bf):
			return 0, nil
		case math.IsNaN(af):
			return 1, nil
		case math.IsNaN(bf):
			return -1, nil
		}
		return 0, nil
	}
	if a.Kind != b.Kind {
		return 0, fmt.Errorf("cannot compare %s with %s", a.TypeName(), b.TypeName())
	}
	switch a.Kind {
	case BoolKind:
		if a.Bool == b.Bool {
			return 0, nil
		}
		if !a.Bool {
			return -1, nil
		}
		return 1, nil
	case StringKind:
		return strings.Compare(a.Str, b.Str), nil
	}
	return 0, fmt.Errorf("values of type %s cannot be ordered", a.TypeName())
}

// Cast converts a value to a SQL type. Explicit casts are permissive; the
// result is never stored, so mistakes have a very short half-life.
func Cast(v Value, to DataType) (Value, error) {
	if v.Kind == NullKind {
		return Null, nil
	}
	switch NormalizeType(to.Name).Name {
	case Boolean:
		if b, ok := v.Truth(); ok {
			return BoolValue(b), nil
		}
		return Null, fmt.Errorf("cannot cast %q to boolean", v.Format())
	case SmallInt, Integer, BigInt:
		var i int64
		switch v.Kind {
		case IntKind:
			i = v.Int
		case FloatKind:
			i = int64(math.Round(v.Float))
		case BoolKind:
			if v.Bool {
				i = 1
			}
		case StringKind:
			n, err := strconv.ParseInt(strings.TrimSpace(v.Str), 10, 64)
			if err != nil {
				f, ferr := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
				if ferr != nil {
					return Null, fmt.Errorf("invalid input syntax for integer: %q", v.Str)
				}
				n = int64(math.Round(f))
			}
			i = n
		default:
			return Null, fmt.Errorf("cannot cast %s to %s", v.TypeName(), to.Name)
		}
		return IntValue(i), nil
	case Real, Double, Numeric:
		switch v.Kind {
		case FloatKind:
			return v, nil
		case IntKind:
			return FloatValue(float64(v.Int)), nil
		case StringKind:
			f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
			if err != nil {
				return Null, fmt.Errorf("invalid input syntax for type %s: %q", to.Name, v.Str)
			}
			return FloatValue(f), nil
		case BoolKind:
			if v.Bool {
				return FloatValue(1), nil
			}
			return FloatValue(0), nil
		}
	case Text, Date, Time, Timestamp, TimestampTZ, UUID, JSON, JSONB:
		switch v.Kind {
		case StringKind:
			return v, nil
		case BoolKind, IntKind, FloatKind:
			return StringValue(v.Format()), nil
		}
	}
	if v.TypeName() == to.Name {
		return v, nil
	}
	return Null, fmt.Errorf("cannot cast %s to %s", v.TypeName(), to.Name)
}
