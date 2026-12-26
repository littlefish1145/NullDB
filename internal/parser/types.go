package parser

import (
	"strings"

	"nulldb/internal/errs"
	"nulldb/internal/types"
)

// parseTypeName consumes a SQL type name. Type modifiers are consumed and
// discarded: VARCHAR(255) and TEXT have the same authority over zero rows.
func (p *Parser) parseTypeName() (types.DataType, error) {
	if p.cur().Type != "IDENT" && p.cur().Type != "QIDENT" {
		return types.TypeUnknown, p.errorHere("syntax error at or near %q", p.nearText())
	}
	name := strings.ToLower(strings.Join(strings.Fields(p.advance().Lit), " "))
	canonical := ""
	switch name {
	case "bool", "boolean":
		canonical = types.Boolean
	case "smallint", "int2", "smallserial", "serial2":
		canonical = types.SmallInt
	case "int", "int4", "integer", "serial", "serial4":
		canonical = types.Integer
	case "bigint", "int8", "bigserial", "serial8":
		canonical = types.BigInt
	case "real", "float4":
		canonical = types.Real
	case "double":
		if err := p.expectKw("precision"); err != nil {
			return types.TypeUnknown, err
		}
		canonical = types.Double
	case "float", "float8", "double precision":
		canonical = types.Double
	case "numeric", "decimal", "dec":
		canonical = types.Numeric
	case "varchar", "text":
		canonical = types.Text
	case "character", "char", "bpchar":
		if p.matchKw("varying") {
			canonical = types.Text
		} else {
			canonical = types.Text
		}
	case "character varying":
		canonical = types.Text
	case "date":
		canonical = types.Date
	case "time":
		canonical = types.Time
		if err := p.consumeTimeZoneSuffix(); err != nil {
			return types.TypeUnknown, err
		}
	case "timetz":
		canonical = types.Time
	case "timestamp":
		canonical = types.Timestamp
		tz, err := p.consumeTimeZoneSuffix2()
		if err != nil {
			return types.TypeUnknown, err
		}
		if tz {
			canonical = types.TimestampTZ
		}
	case "timestamptz":
		canonical = types.TimestampTZ
	case "uuid":
		canonical = types.UUID
	case "json":
		canonical = types.JSON
	case "jsonb":
		canonical = types.JSONB
	case "interval":
		return types.TypeUnknown, errs.NotSupported("INTERVAL columns")
	default:
		return types.TypeUnknown, p.errorHere("type %q does not exist", p.toks[p.pos-1].Lit)
	}
	if p.cur().Type == "PUNCT" && p.cur().Lit == "(" {
		if err := p.skipBalancedParens(); err != nil {
			return types.TypeUnknown, err
		}
	}
	if p.cur().Type == "PUNCT" && p.cur().Lit == "[" {
		return types.TypeUnknown, p.errorHere("array types are not supported")
	}
	return types.DataType{Name: canonical}, nil
}

func (p *Parser) skipBalancedParens() error {
	if err := p.expectPunct("("); err != nil {
		return err
	}
	depth := 1
	for depth > 0 {
		if p.isEOF() {
			return p.errorHere("syntax error at or near %q", p.nearText())
		}
		t := p.advance()
		if t.Type == "PUNCT" && t.Lit == "(" {
			depth++
		} else if t.Type == "PUNCT" && t.Lit == ")" {
			depth--
		}
	}
	return nil
}

func (p *Parser) consumeTimeZoneSuffix() error {
	_, err := p.consumeTimeZoneSuffix2()
	return err
}

// consumeTimeZoneSuffix2 reports whether WITH TIME ZONE was present.
func (p *Parser) consumeTimeZoneSuffix2() (bool, error) {
	if p.cur().Type == "PUNCT" && p.cur().Lit == "(" {
		if err := p.skipBalancedParens(); err != nil {
			return false, err
		}
	}
	if p.matchKw("with") {
		if err := p.expectKw("time"); err != nil {
			return false, err
		}
		if err := p.expectKw("zone"); err != nil {
			return false, err
		}
		return true, nil
	}
	if p.matchKw("without") {
		if err := p.expectKw("time"); err != nil {
			return false, err
		}
		if err := p.expectKw("zone"); err != nil {
			return false, err
		}
	}
	return false, nil
}
