package executor

import (
	"crypto/md5"
	"encoding/hex"
	"math"
	"math/rand"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/types"
)

func (r *execRun) evalFunc(fc *ast.FuncCall, c *evalContext) (types.Value, error) {
	name := strings.ToLower(fc.Name)
	if fc.Filter != nil {
		return types.Null, errs.New(errs.CodeSyntax, "42601", "FILTER specified, but function is not an aggregate")
	}
	if fc.Star {
		return types.Null, errs.Newf(errs.CodeSyntax, "42601", "%s(*) is not valid here", strings.ToUpper(name))
	}
	if isAggregateName(name) {
		return types.Null, errs.Newf(errs.CodeInternal, "XX000", "aggregate %s was not rewritten by the planner", name)
	}

	// Functions with lazy or special argument handling.
	switch name {
	case "coalesce":
		if len(fc.Args) == 0 {
			return types.Null, errs.New(errs.CodeSyntax, "42601", "COALESCE requires at least one argument")
		}
		for _, a := range fc.Args {
			v, err := r.eval(a, c)
			if err != nil {
				return types.Null, err
			}
			if !v.IsNull() {
				return v, nil
			}
		}
		return types.Null, nil
	case "nullif":
		if len(fc.Args) != 2 {
			return types.Null, errs.New(errs.CodeSyntax, "42601", "NULLIF requires exactly two arguments")
		}
		a, err := r.eval(fc.Args[0], c)
		if err != nil {
			return types.Null, err
		}
		b, err := r.eval(fc.Args[1], c)
		if err != nil {
			return types.Null, err
		}
		if a.IsNull() {
			return types.Null, nil
		}
		if b.IsNull() {
			return a, nil
		}
		cmp, err := types.Compare(a, b)
		if err != nil {
			return types.Null, errs.TypeMismatch("%v", err)
		}
		if cmp == 0 {
			return types.Null, nil
		}
		return a, nil
	case "greatest", "least":
		if len(fc.Args) == 0 {
			return types.Null, errs.Newf(errs.CodeSyntax, "42601", "%s requires at least one argument", strings.ToUpper(name))
		}
		best := types.Null
		has := false
		for _, a := range fc.Args {
			v, err := r.eval(a, c)
			if err != nil {
				return types.Null, err
			}
			if v.IsNull() {
				continue
			}
			if !has {
				best, has = v, true
				continue
			}
			cmp, err := types.Compare(v, best)
			if err != nil {
				return types.Null, errs.TypeMismatch("%v", err)
			}
			if (name == "greatest" && cmp > 0) || (name == "least" && cmp < 0) {
				best = v
			}
		}
		if !has {
			return types.Null, nil
		}
		return best, nil
	}

	args, err := r.evalArgs(fc.Args, c)
	if err != nil {
		return types.Null, err
	}
	argc := func(min, max int) error {
		if len(args) < min || (max >= 0 && len(args) > max) {
			return errs.Newf(errs.CodeUndefinedObject, "42883", "function %s does not exist with %d argument(s)", name, len(args))
		}
		return nil
	}
	anyNull := func() bool {
		for _, a := range args {
			if a.IsNull() {
				return true
			}
		}
		return false
	}

	switch name {
	case "concat":
		var b strings.Builder
		for _, a := range args {
			if a.IsNull() {
				continue
			}
			b.WriteString(valueText(a))
		}
		return types.StringValue(b.String()), nil

	case "concat_ws":
		if err := argc(1, -1); err != nil {
			return types.Null, err
		}
		if args[0].IsNull() {
			return types.Null, nil
		}
		sep, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		var parts []string
		for _, a := range args[1:] {
			if a.IsNull() {
				continue
			}
			parts = append(parts, valueText(a))
		}
		return types.StringValue(strings.Join(parts, sep)), nil

	case "lower", "upper", "initcap", "reverse":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		switch name {
		case "lower":
			s = strings.ToLower(s)
		case "upper":
			s = strings.ToUpper(s)
		case "reverse":
			rs := []rune(s)
			for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
				rs[i], rs[j] = rs[j], rs[i]
			}
			s = string(rs)
		case "initcap":
			s = initcap(s)
		}
		return types.StringValue(s), nil

	case "length", "char_length", "character_length":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		return types.IntValue(int64(utf8.RuneCountInString(s))), nil

	case "octet_length", "bit_length":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		if name == "bit_length" {
			return types.IntValue(int64(len(s) * 8)), nil
		}
		return types.IntValue(int64(len(s))), nil

	case "substr", "substring":
		if err := argc(2, 3); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		start, err := asInt(args[1])
		if err != nil {
			return types.Null, err
		}
		rs := []rune(s)
		if len(args) == 2 {
			if start <= 1 {
				return types.StringValue(s), nil
			}
			if start > int64(len(rs)) {
				return types.StringValue(""), nil
			}
			return types.StringValue(string(rs[start-1:])), nil
		}
		length, err := asInt(args[2])
		if err != nil {
			return types.Null, err
		}
		if length < 0 {
			return types.Null, errs.New(errs.CodeInvalidArgument, "22011", "negative substring length not allowed")
		}
		begin := start - 1
		if begin < 0 {
			length += begin
			begin = 0
		}
		if begin >= int64(len(rs)) || length <= 0 {
			return types.StringValue(""), nil
		}
		end := begin + length
		if end > int64(len(rs)) {
			end = int64(len(rs))
		}
		return types.StringValue(string(rs[begin:end])), nil

	case "trim", "btrim", "ltrim", "rtrim":
		if err := argc(1, 2); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		cut := " "
		if len(args) == 2 {
			cut, err = asText(args[1])
			if err != nil {
				return types.Null, err
			}
		}
		switch name {
		case "ltrim":
			s = strings.TrimLeft(s, cut)
		case "rtrim":
			s = strings.TrimRight(s, cut)
		default:
			s = strings.Trim(s, cut)
		}
		return types.StringValue(s), nil

	case "replace":
		if err := argc(3, 3); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err1 := asText(args[0])
		from, err2 := asText(args[1])
		to, err3 := asText(args[2])
		if err1 != nil {
			return types.Null, err1
		}
		if err2 != nil {
			return types.Null, err2
		}
		if err3 != nil {
			return types.Null, err3
		}
		return types.StringValue(strings.ReplaceAll(s, from, to)), nil

	case "repeat":
		if err := argc(2, 2); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		n, err := asInt(args[1])
		if err != nil {
			return types.Null, err
		}
		if n <= 0 {
			return types.StringValue(""), nil
		}
		if n > 1_000_000 || int64(len(s))*n > 16_000_000 {
			return types.Null, errs.New(errs.CodeInvalidArgument, "54000", "requested repeat() result is too large for a database that stores nothing")
		}
		return types.StringValue(strings.Repeat(s, int(n))), nil

	case "left", "right":
		if err := argc(2, 2); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		n, err := asInt(args[1])
		if err != nil {
			return types.Null, err
		}
		rs := []rune(s)
		if n < 0 {
			n = int64(len(rs)) + n
		}
		if n < 0 {
			n = 0
		}
		if n > int64(len(rs)) {
			n = int64(len(rs))
		}
		if name == "left" {
			return types.StringValue(string(rs[:n])), nil
		}
		return types.StringValue(string(rs[int64(len(rs))-n:])), nil

	case "md5":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		sum := md5.Sum([]byte(s))
		return types.StringValue(hex.EncodeToString(sum[:])), nil

	case "chr":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		n, err := asInt(args[0])
		if err != nil {
			return types.Null, err
		}
		if n <= 0 || n > unicode.MaxRune {
			return types.Null, errs.New(errs.CodeInvalidArgument, "22023", "requested character is not valid")
		}
		return types.StringValue(string(rune(n))), nil

	case "ascii":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		if s == "" {
			return types.IntValue(0), nil
		}
		r, _ := utf8.DecodeRuneInString(s)
		return types.IntValue(int64(r)), nil

	case "strpos", "position":
		if err := argc(2, 2); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		s, err := asText(args[0])
		if err != nil {
			return types.Null, err
		}
		sub, err := asText(args[1])
		if err != nil {
			return types.Null, err
		}
		idx := strings.Index(s, sub)
		if idx < 0 {
			return types.IntValue(0), nil
		}
		return types.IntValue(int64(utf8.RuneCountInString(s[:idx]) + 1)), nil

	case "to_char":
		if err := argc(1, 2); err != nil {
			return types.Null, err
		}
		if args[0].IsNull() {
			return types.Null, nil
		}
		return types.StringValue(valueText(args[0])), nil

	case "abs":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		if args[0].Kind == types.IntKind {
			if args[0].Int < 0 {
				return types.IntValue(-args[0].Int), nil
			}
			return args[0], nil
		}
		f, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		return types.FloatValue(math.Abs(f)), nil

	case "sign":
		if err := argc(1, 1); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		f, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		switch {
		case f > 0:
			return types.FloatValue(1), nil
		case f < 0:
			return types.FloatValue(-1), nil
		}
		return types.FloatValue(0), nil

	case "round", "trunc":
		if err := argc(1, 2); err != nil {
			return types.Null, err
		}
		if anyNull() {
			return types.Null, nil
		}
		f, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		scale := int64(0)
		if len(args) == 2 {
			scale, err = asInt(args[1])
			if err != nil {
				return types.Null, err
			}
		}
		factor := math.Pow(10, float64(scale))
		if name == "round" {
			f = math.Round(f*factor) / factor
		} else {
			f = math.Trunc(f*factor) / factor
		}
		return types.FloatValue(f), nil
	}

	switch name {
	case "ceil", "ceiling", "floor", "sqrt", "exp", "ln", "sin", "cos", "tan":
		if len(args) != 1 {
			return types.Null, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s requires one argument", name)
		}
		if anyNull() {
			return types.Null, nil
		}
		f, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		switch name {
		case "ceil", "ceiling":
			return types.FloatValue(math.Ceil(f)), nil
		case "floor":
			return types.FloatValue(math.Floor(f)), nil
		case "sqrt":
			if f < 0 {
				return types.Null, errs.New(errs.CodeInvalidArgument, "2201F", "cannot take square root of a negative number")
			}
			return types.FloatValue(math.Sqrt(f)), nil
		case "exp":
			return types.FloatValue(math.Exp(f)), nil
		case "ln":
			if f <= 0 {
				return types.Null, errs.New(errs.CodeInvalidArgument, "2201E", "cannot take logarithm of zero or a negative number")
			}
			return types.FloatValue(math.Log(f)), nil
		case "sin":
			return types.FloatValue(math.Sin(f)), nil
		case "cos":
			return types.FloatValue(math.Cos(f)), nil
		case "tan":
			return types.FloatValue(math.Tan(f)), nil
		}

	case "log":
		if len(args) < 1 || len(args) > 2 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "function log requires one or two arguments")
		}
		if anyNull() {
			return types.Null, nil
		}
		if len(args) == 2 {
			base, err := asFloat(args[0])
			if err != nil {
				return types.Null, err
			}
			v, err := asFloat(args[1])
			if err != nil {
				return types.Null, err
			}
			if base <= 0 || base == 1 || v <= 0 {
				return types.Null, errs.New(errs.CodeInvalidArgument, "2201E", "invalid argument for logarithm")
			}
			return types.FloatValue(math.Log(v) / math.Log(base)), nil
		}
		f, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		if f <= 0 {
			return types.Null, errs.New(errs.CodeInvalidArgument, "2201E", "cannot take logarithm of zero or a negative number")
		}
		return types.FloatValue(math.Log10(f)), nil

	case "power", "pow", "mod":
		if len(args) != 2 {
			return types.Null, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s requires two arguments", name)
		}
		if anyNull() {
			return types.Null, nil
		}
		a, err := asFloat(args[0])
		if err != nil {
			return types.Null, err
		}
		b, err := asFloat(args[1])
		if err != nil {
			return types.Null, err
		}
		if name == "mod" {
			if b == 0 {
				return types.Null, errs.New(errs.CodeDivisionByZero, "22012", "division by zero")
			}
			return types.FloatValue(math.Mod(a, b)), nil
		}
		return types.FloatValue(math.Pow(a, b)), nil
	}

	// Functions that are meaningful with zero arguments.
	switch name {
	case "now", "current_timestamp", "transaction_timestamp", "statement_timestamp", "clock_timestamp":
		if len(args) != 0 {
			return types.Null, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s takes no arguments", name)
		}
		return types.StringValue(r.now.Format(time.RFC3339Nano)), nil
	case "current_date":
		if len(args) != 0 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "function current_date takes no arguments")
		}
		return types.StringValue(r.now.Format("2006-01-02")), nil
	case "current_time", "localtime":
		if len(args) != 0 {
			return types.Null, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s takes no arguments", name)
		}
		return types.StringValue(r.now.Format("15:04:05.999999999Z07:00")), nil
	case "localtimestamp":
		if len(args) != 0 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "function localtimestamp takes no arguments")
		}
		return types.StringValue(r.now.Format("2006-01-02 15:04:05.999999999")), nil
	case "current_user", "session_user", "current_role":
		return types.StringValue("nulldb"), nil
	case "version":
		return types.StringValue("NullDB 0.1.0 (nothing stored; nothing lost)"), nil
	case "random":
		if len(args) != 0 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "function random takes no arguments")
		}
		return types.FloatValue(rand.Float64()), nil
	case "pi":
		if len(args) != 0 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "function pi takes no arguments")
		}
		return types.FloatValue(math.Pi), nil
	case "pg_typeof":
		if len(args) != 1 {
			return types.Null, errs.New(errs.CodeUndefinedObject, "42883", "pg_typeof requires one argument")
		}
		return types.StringValue(args[0].TypeName()), nil
	}
	return types.Null, errs.Newf(errs.CodeUndefinedObject, "42883", "function %s does not exist", name)
}

func isAggregateName(name string) bool {
	switch name {
	case "count", "sum", "avg", "min", "max":
		return true
	}
	return false
}

func isZeroArgFunc(name string) bool {
	switch name {
	case "now", "current_timestamp", "transaction_timestamp", "statement_timestamp", "clock_timestamp",
		"current_date", "current_time", "localtime", "localtimestamp", "current_user", "session_user",
		"current_role", "version", "random", "pi":
		return true
	}
	return false
}

func (r *execRun) evalArgs(exprs []ast.Expr, c *evalContext) ([]types.Value, error) {
	out := make([]types.Value, len(exprs))
	for i, e := range exprs {
		v, err := r.eval(e, c)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func asText(v types.Value) (string, error) {
	if v.Kind != types.StringKind {
		return "", errs.TypeMismatch("expected text, not %s", v.TypeName())
	}
	return v.Str, nil
}

func asInt(v types.Value) (int64, error) {
	if v.Kind != types.IntKind {
		return 0, errs.TypeMismatch("expected integer, not %s", v.TypeName())
	}
	return v.Int, nil
}

func asFloat(v types.Value) (float64, error) {
	f, ok := v.AsFloat()
	if !ok {
		return 0, errs.TypeMismatch("expected numeric, not %s", v.TypeName())
	}
	return f, nil
}

func initcap(s string) string {
	var b strings.Builder
	newWord := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if newWord {
				b.WriteRune(unicode.ToUpper(r))
				newWord = false
			} else {
				b.WriteRune(unicode.ToLower(r))
			}
		} else {
			b.WriteRune(r)
			newWord = true
		}
	}
	return b.String()
}
