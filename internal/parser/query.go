package parser

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/lexer"
)

func (p *Parser) matchOp(s string) bool {
	if p.cur().Type == lexer.Operator && p.cur().Lit == s {
		p.advance()
		return true
	}
	return false
}

func (p *Parser) expectOp(s string) error {
	if !p.matchOp(s) {
		return p.errorHere("syntax error at or near %q", p.nearText())
	}
	return nil
}

// parseSelectStmt parses WITH ... body ORDER BY ... LIMIT .... Set operations
// are left-associative except INTERSECT, which binds tighter, like every
// middle manager.
func (p *Parser) parseSelectStmt() (*ast.SelectStmt, error) {
	s := &ast.SelectStmt{}
	if p.matchKw("with") {
		if p.matchKw("recursive") {
			return nil, p.errorHere("recursive CTEs are not supported: recursion requires a base case, and a base case would be a row")
		}
		for {
			name, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			cte := ast.CTE{Name: name}
			if p.matchPunct("(") {
				for {
					col, err := p.parseIdent()
					if err != nil {
						return nil, err
					}
					cte.Columns = append(cte.Columns, col)
					if !p.matchPunct(",") {
						break
					}
				}
				if err := p.expectPunct(")"); err != nil {
					return nil, err
				}
			}
			if err := p.expectKw("as"); err != nil {
				return nil, err
			}
			if p.matchKw("not") {
				if err := p.expectKw("materialized"); err != nil {
					return nil, err
				}
			} else {
				p.matchKw("materialized")
			}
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
			cte.Query = q
			s.With = append(s.With, cte)
			if !p.matchPunct(",") {
				break
			}
		}
	}
	body, err := p.parseSetOps()
	if err != nil {
		return nil, err
	}
	s.Body = body
	if err := p.parseOrderLimit(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *Parser) parseSetOps() (ast.QueryBody, error) {
	left, err := p.parseSetIntersect()
	if err != nil {
		return nil, err
	}
	for p.isKw("union") || p.isKw("except") {
		op := strings.ToUpper(p.cur().Lit)
		p.advance()
		all := p.matchKw("all")
		if !all {
			p.matchKw("distinct")
		}
		right, err := p.parseSetIntersect()
		if err != nil {
			return nil, err
		}
		left = &ast.SetOpBody{Op: op, All: all, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseSetIntersect() (ast.QueryBody, error) {
	left, err := p.parseQueryPrimary()
	if err != nil {
		return nil, err
	}
	for p.matchKw("intersect") {
		all := p.matchKw("all")
		if !all {
			p.matchKw("distinct")
		}
		right, err := p.parseQueryPrimary()
		if err != nil {
			return nil, err
		}
		left = &ast.SetOpBody{Op: "INTERSECT", All: all, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseQueryPrimary() (ast.QueryBody, error) {
	if p.matchPunct("(") {
		q, err := p.parseSelectStmt()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		return q, nil
	}
	switch {
	case p.matchKw("values"):
		return p.parseValuesBody()
	case p.matchKw("select"):
		return p.parseSelectCore()
	case p.isKw("table"):
		return nil, p.errorHere("TABLE command is not supported; use SELECT * FROM instead")
	}
	return nil, p.errorHere("syntax error at or near %q", p.nearText())
}

func (p *Parser) parseValuesBody() (ast.QueryBody, error) {
	v := &ast.ValuesBody{}
	for {
		if err := p.expectPunct("("); err != nil {
			return nil, err
		}
		var row []ast.Expr
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			row = append(row, e)
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		v.Rows = append(v.Rows, row)
		if !p.matchPunct(",") {
			break
		}
	}
	return v, nil
}

func (p *Parser) parseSelectCore() (ast.QueryBody, error) {
	core := &ast.SelectCore{}
	if p.matchKw("distinct") {
		core.Distinct = true
		if p.matchKw("on") {
			if err := p.expectPunct("("); err != nil {
				return nil, err
			}
			for {
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				core.DistinctOn = append(core.DistinctOn, e)
				if !p.matchPunct(",") {
					break
				}
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
		}
	} else {
		p.matchKw("all")
	}
	for {
		item, err := p.parseSelectItem()
		if err != nil {
			return nil, err
		}
		core.Targets = append(core.Targets, item)
		if !p.matchPunct(",") {
			break
		}
	}
	if p.matchKw("from") {
		from, err := p.parseFromList()
		if err != nil {
			return nil, err
		}
		core.From = from
	}
	if p.matchKw("where") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		core.Where = e
	}
	if p.matchKw("group") {
		if err := p.expectKw("by"); err != nil {
			return nil, err
		}
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			core.GroupBy = append(core.GroupBy, e)
			if !p.matchPunct(",") {
				break
			}
		}
	}
	if p.matchKw("having") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		core.Having = e
	}
	if p.isKw("window") {
		return nil, p.errorHere("WINDOW clauses are not supported")
	}
	return core, nil
}

func (p *Parser) parseSelectItem() (ast.SelectItem, error) {
	if p.matchOp("*") {
		return ast.SelectItem{Star: true}, nil
	}
	// Look ahead for a qualified star: ident . *
	if (p.cur().Type == lexer.Ident || p.cur().Type == lexer.QIdent) &&
		p.peek(1).Type == lexer.Punct && p.peek(1).Lit == "." &&
		p.peek(2).Type == lexer.Operator && p.peek(2).Lit == "*" {
		name, _ := p.parseIdent()
		p.advance()
		p.advance()
		return ast.SelectItem{Star: true, StarTable: name}, nil
	}
	e, err := p.parseExpr()
	if err != nil {
		return ast.SelectItem{}, err
	}
	item := ast.SelectItem{Expr: e}
	if p.matchKw("as") {
		alias, err := p.parseAliasIdent()
		if err != nil {
			return ast.SelectItem{}, err
		}
		item.Alias = alias
	} else if t := p.cur(); t.Type == lexer.QIdent || (t.Type == lexer.Ident && !reservedAliasWords[strings.ToLower(t.Lit)]) {
		alias, _ := p.parseIdent()
		item.Alias = alias
	}
	return item, nil
}

func (p *Parser) parseOrderLimit(s *ast.SelectStmt) error {
	if p.matchKw("order") {
		if err := p.expectKw("by"); err != nil {
			return err
		}
		for {
			e, err := p.parseExpr()
			if err != nil {
				return err
			}
			item := ast.OrderByItem{Expr: e}
			if p.matchKw("desc") {
				item.Desc = true
			} else {
				p.matchKw("asc")
			}
			if p.matchKw("nulls") {
				if p.matchKw("first") {
					v := true
					item.NullsFirst = &v
				} else if p.matchKw("last") {
					v := false
					item.NullsFirst = &v
				} else {
					return p.errorHere("syntax error at or near %q", p.nearText())
				}
			}
			s.OrderBy = append(s.OrderBy, item)
			if !p.matchPunct(",") {
				break
			}
		}
	}
	for {
		if p.matchKw("limit") {
			if p.matchKw("all") {
				s.Limit = nil
			} else {
				e, err := p.parseExpr()
				if err != nil {
					return err
				}
				s.Limit = e
			}
			continue
		}
		if p.matchKw("offset") {
			e, err := p.parseExpr()
			if err != nil {
				return err
			}
			p.matchKw("row", "rows")
			s.Offset = e
			continue
		}
		if p.matchKw("fetch") {
			if !p.matchKw("first", "next") {
				return p.errorHere("syntax error at or near %q", p.nearText())
			}
			e, err := p.parseExpr()
			if err != nil {
				return err
			}
			p.matchKw("row", "rows")
			if p.matchKw("with") {
				if !p.matchKw("ties") {
					return p.errorHere("syntax error at or near %q", p.nearText())
				}
			} else {
				p.matchKw("only")
			}
			s.Limit = e
			continue
		}
		break
	}
	return nil
}
