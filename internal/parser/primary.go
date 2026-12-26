package parser

import (
	"strconv"
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/lexer"
	"nulldb/internal/types"
)

func (p *Parser) parsePrimary() (ast.Expr, error) {
	t := p.cur()
	switch t.Type {
	case lexer.Number:
		return p.parseNumber()
	case lexer.String:
		p.advance()
		return &ast.LiteralExpr{Value: types.StringValue(t.Lit)}, nil
	case lexer.Param:
		return nil, p.errorHere("positional parameters are not supported; all parameters are absent by design")
	case lexer.Punct:
		if p.matchPunct("(") {
			// A parenthesised query is a scalar subquery expression. The parser
			// records it faithfully; the planner and executor refuse it later
			// with a feature-not-supported error, because a scalar is just a
			// row with self-esteem.
			if p.isKw("select") || p.isKw("with") || p.isKw("values") {
				q, err := p.parseSelectStmt()
				if err != nil {
					return nil, err
				}
				if err := p.expectPunct(")"); err != nil {
					return nil, err
				}
				return &ast.SubqueryExpr{Query: q}, nil
			}
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			return e, nil
		}
	case lexer.Operator:
		if p.matchOp("*") {
			return &ast.StarExpr{}, nil
		}
	case lexer.Ident:
		switch strings.ToLower(t.Lit) {
		case "null":
			p.advance()
			return &ast.LiteralExpr{Value: types.Null}, nil
		case "true":
			p.advance()
			return &ast.LiteralExpr{Value: types.BoolValue(true)}, nil
		case "false":
			p.advance()
			return &ast.LiteralExpr{Value: types.BoolValue(false)}, nil
		case "default":
			p.advance()
			return &ast.DefaultExpr{}, nil
		case "case":
			return p.parseCase()
		case "cast":
			if p.peek(1).Type == lexer.Punct && p.peek(1).Lit == "(" {
				p.advance()
				p.advance()
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				if err := p.expectKw("as"); err != nil {
					return nil, err
				}
				typ, err := p.parseTypeName()
				if err != nil {
					return nil, err
				}
				if err := p.expectPunct(")"); err != nil {
					return nil, err
				}
				return &ast.CastExpr{Expr: e, Type: typ}, nil
			}
		case "exists":
			p.advance()
			if err := p.expectPunct("("); err != nil {
				return nil, err
			}
			q, err := p.parseSelectStmt()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			return &ast.ExistsExpr{Query: q}, nil
		case "array":
			if p.peek(1).Type == lexer.Punct && p.peek(1).Lit == "[" {
				return nil, p.errorHere("array literals are not supported; use one row per element, which is also zero rows")
			}
		case "date", "time", "timestamp", "timestamptz":
			if e, ok, err := p.tryTypedLiteral(); ok || err != nil {
				return e, err
			}
		case "current_date", "current_time", "current_timestamp", "localtime", "localtimestamp", "current_user", "session_user", "current_role":
			p.advance()
			return &ast.FuncCall{Name: strings.ToLower(t.Lit)}, nil
		}
	}
	if t.Type == lexer.Ident || t.Type == lexer.QIdent {
		return p.parseNameOrCall()
	}
	return nil, p.errorHere("syntax error at or near %q", p.nearText())
}

func (p *Parser) parseNumber() (ast.Expr, error) {
	lit := p.advance().Lit
	if !strings.ContainsAny(lit, ".eE") {
		if n, err := strconv.ParseInt(lit, 10, 64); err == nil {
			return &ast.LiteralExpr{Value: types.IntValue(n)}, nil
		}
	}
	f, err := strconv.ParseFloat(lit, 64)
	if err != nil {
		return nil, p.errorHere("invalid numeric literal %q", lit)
	}
	return &ast.LiteralExpr{Value: types.FloatValue(f)}, nil
}

func (p *Parser) tryTypedLiteral() (ast.Expr, bool, error) {
	save := p.pos
	name := strings.ToLower(p.advance().Lit)
	typ := types.NormalizeType(name)
	if name == "timestamp" || name == "time" || name == "timestamptz" {
		if p.cur().Type == lexer.Punct && p.cur().Lit == "(" {
			p.skipParenDigits()
		}
		if p.matchKw("with") {
			if err := p.expectKw("time"); err != nil {
				return nil, true, err
			}
			if err := p.expectKw("zone"); err != nil {
				return nil, true, err
			}
			typ = types.TypeTimestampTZ
		} else if p.matchKw("without") {
			if err := p.expectKw("time"); err != nil {
				return nil, true, err
			}
			if err := p.expectKw("zone"); err != nil {
				return nil, true, err
			}
			if name == "timestamp" {
				typ = types.TypeTimestamp
			} else {
				typ = types.TypeTime
			}
		}
	}
	if p.cur().Type != lexer.String {
		p.pos = save
		return nil, false, nil
	}
	lit := p.advance().Lit
	return &ast.CastExpr{Expr: &ast.LiteralExpr{Value: types.StringValue(lit)}, Type: typ}, true, nil
}

func (p *Parser) skipParenDigits() {
	if !p.matchPunct("(") {
		return
	}
	depth := 1
	for depth > 0 && !p.isEOF() {
		t := p.advance()
		if t.Type == lexer.Punct && t.Lit == "(" {
			depth++
		} else if t.Type == lexer.Punct && t.Lit == ")" {
			depth--
		}
	}
}

func (p *Parser) parseCase() (ast.Expr, error) {
	p.advance() // CASE
	c := &ast.CaseExpr{}
	if !p.isKw("when") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Operand = e
	}
	for p.matchKw("when") {
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("then"); err != nil {
			return nil, err
		}
		th, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Whens = append(c.Whens, ast.WhenClause{When: w, Then: th})
	}
	if len(c.Whens) == 0 {
		return nil, p.errorHere("CASE requires at least one WHEN clause")
	}
	if p.matchKw("else") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Else = e
	}
	if err := p.expectKw("end"); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *Parser) parseNameOrCall() (ast.Expr, error) {
	firstIsQuoted := p.cur().Type == lexer.QIdent
	first, err := p.parseIdent()
	if err != nil {
		return nil, err
	}
	if p.matchPunct("(") {
		return p.parseFuncArgs(strings.ToLower(first))
	}
	if p.matchPunct(".") {
		second, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		if p.matchPunct("(") {
			if firstIsQuoted {
				return nil, p.errorHere("quoted schema-qualified function names are not supported")
			}
			return p.parseFuncArgs(strings.ToLower(second))
		}
		if p.matchPunct(".") {
			third, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			return &ast.ColumnRef{Table: second, Name: third}, nil
		}
		return &ast.ColumnRef{Table: first, Name: second}, nil
	}
	return &ast.ColumnRef{Name: first}, nil
}

func (p *Parser) parseFuncArgs(name string) (ast.Expr, error) {
	fn := &ast.FuncCall{Name: name}
	if p.matchOp("*") {
		fn.Star = true
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
	} else if p.matchPunct(")") {
		// zero-argument function
	} else {
		if p.matchKw("distinct") {
			fn.Distinct = true
		} else {
			p.matchKw("all")
		}
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			fn.Args = append(fn.Args, e)
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
	}
	if p.matchKw("filter") {
		if err := p.expectPunct("("); err != nil {
			return nil, err
		}
		if err := p.expectKw("where"); err != nil {
			return nil, err
		}
		f, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		fn.Filter = f
	}
	if p.isKw("over") {
		return nil, p.errorHere("window functions are not supported; every window in NullDB opens onto an empty room")
	}
	if p.isKw("within") {
		return nil, p.errorHere("WITHIN GROUP is not supported")
	}
	return fn, nil
}
