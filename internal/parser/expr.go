package parser

import (
	"strings"

	"nulldb/internal/ast"
)

// parseExpr is the entry point for expressions. Precedence, from loosest to
// tightest: OR, AND, NOT, comparison, concatenation, addition, multiplication,
// unary, cast, primary. This ordering is load-bearing, unlike most of the
// company's organisational chart.
func (p *Parser) parseExpr() (ast.Expr, error) { return p.parseOr() }

func (p *Parser) parseOr() (ast.Expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.matchKw("or") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: "or", Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseAnd() (ast.Expr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.matchKw("and") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: "and", Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseNot() (ast.Expr, error) {
	if p.matchKw("not") {
		e, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &ast.UnaryExpr{Op: "not", Expr: e}, nil
	}
	return p.parseComparison()
}

func (p *Parser) parseComparison() (ast.Expr, error) {
	left, err := p.parseConcat()
	if err != nil {
		return nil, err
	}
	for {
		if p.matchKw("is") {
			not := p.matchKw("not")
			if p.matchKw("distinct") {
				if err := p.expectKw("from"); err != nil {
					return nil, err
				}
				right, err := p.parseConcat()
				if err != nil {
					return nil, err
				}
				op := "is distinct from"
				if not {
					op = "is not distinct from"
				}
				left = &ast.BinaryExpr{Op: op, Left: left, Right: right}
				continue
			}
			test := ""
			switch {
			case p.matchKw("null"):
				test = "null"
			case p.matchKw("true"):
				test = "true"
			case p.matchKw("false"):
				test = "false"
			case p.matchKw("unknown"):
				test = "unknown"
			default:
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
			left = &ast.IsExpr{Expr: left, Test: test, Not: not}
			continue
		}
		if p.matchKw("isnull") {
			left = &ast.IsExpr{Expr: left, Test: "null"}
			continue
		}
		if p.matchKw("notnull") {
			left = &ast.IsExpr{Expr: left, Test: "null", Not: true}
			continue
		}
		negate := false
		if p.isKw("not") && (p.peekKw(1, "between") || p.peekKw(1, "in") || p.peekKw(1, "like") || p.peekKw(1, "ilike") || p.peekKw(1, "similar")) {
			p.advance()
			negate = true
		}
		switch {
		case p.matchKw("between"):
			sym := p.matchKw("symmetric")
			p.matchKw("asymmetric")
			low, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			if err := p.expectKw("and"); err != nil {
				return nil, err
			}
			high, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			left = &ast.BetweenExpr{Expr: left, Low: low, High: high, Not: negate, Symmetric: sym}
			continue
		case p.matchKw("in"):
			if err := p.expectPunct("("); err != nil {
				return nil, err
			}
			if p.isKw("select") || p.isKw("with") || p.isKw("values") {
				return nil, p.errorHere("IN (subquery) is not supported; use a constant list")
			}
			in := &ast.InExpr{Expr: left, Not: negate}
			for {
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				in.List = append(in.List, e)
				if !p.matchPunct(",") {
					break
				}
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			left = in
			continue
		case p.matchKw("like", "ilike"):
			ilike := strings.EqualFold(p.toks[p.pos-1].Lit, "ilike")
			pat, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			like := &ast.LikeExpr{Expr: left, Pattern: pat, Not: negate, ILike: ilike}
			if p.matchKw("escape") {
				esc, err := p.parseConcat()
				if err != nil {
					return nil, err
				}
				like.Escape = esc
			}
			left = like
			continue
		case p.isKw("similar"):
			return nil, p.errorHere("SIMILAR TO is not supported")
		}
		if negate {
			return nil, p.errorHere("syntax error at or near %q", p.nearText())
		}
		op := ""
		if p.cur().Type == "OPERATOR" {
			switch p.cur().Lit {
			case "=", "<>", "!=", "<", "<=", ">", ">=":
				op = p.cur().Lit
			}
		}
		if op == "" {
			return left, nil
		}
		p.advance()
		right, err := p.parseConcat()
		if err != nil {
			return nil, err
		}
		if op == "!=" {
			op = "<>"
		}
		left = &ast.BinaryExpr{Op: op, Left: left, Right: right}
	}
}

func (p *Parser) parseConcat() (ast.Expr, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	for p.matchOp("||") {
		right, err := p.parseAdditive()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: "||", Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseAdditive() (ast.Expr, error) {
	left, err := p.parseMultiplicative()
	if err != nil {
		return nil, err
	}
	for p.cur().Type == "OPERATOR" && (p.cur().Lit == "+" || p.cur().Lit == "-") {
		op := p.advance().Lit
		right, err := p.parseMultiplicative()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseMultiplicative() (ast.Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.cur().Type == "OPERATOR" && (p.cur().Lit == "*" || p.cur().Lit == "/" || p.cur().Lit == "%") {
		op := p.advance().Lit
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseUnary() (ast.Expr, error) {
	if p.cur().Type == "OPERATOR" && (p.cur().Lit == "+" || p.cur().Lit == "-") {
		op := p.advance().Lit
		e, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.UnaryExpr{Op: op, Expr: e}, nil
	}
	return p.parsePostfix()
}

func (p *Parser) parsePostfix() (ast.Expr, error) {
	e, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for p.matchOp("::") {
		t, err := p.parseTypeName()
		if err != nil {
			return nil, err
		}
		e = &ast.CastExpr{Expr: e, Type: t}
	}
	return e, nil
}
