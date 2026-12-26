package parser

import (
	"fmt"

	"nulldb/internal/ast"
)

func (p *Parser) parseFromList() ([]ast.FromItem, error) {
	var items []ast.FromItem
	for {
		item, err := p.parseFromItem()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if !p.matchPunct(",") {
			return items, nil
		}
	}
}

func (p *Parser) parseFromItem() (ast.FromItem, error) {
	left, err := p.parseFromPrimary()
	if err != nil {
		return nil, err
	}
	for {
		natural := p.matchKw("natural")
		typ := ""
		switch {
		case p.matchKw("cross"):
			typ = ast.JoinCross
		case p.matchKw("inner"):
			typ = ast.JoinInner
		case p.matchKw("left"):
			typ = ast.JoinLeft
			p.matchKw("outer")
		case p.matchKw("right"):
			typ = ast.JoinRight
			p.matchKw("outer")
		case p.matchKw("full"):
			typ = ast.JoinFull
			p.matchKw("outer")
		case p.isKw("join"):
			typ = ast.JoinInner
		}
		if typ == "" {
			if natural {
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
			return left, nil
		}
		if err := p.expectKw("join"); err != nil {
			return nil, err
		}
		if typ == ast.JoinCross && natural {
			return nil, p.errorHere("CROSS JOIN cannot be NATURAL")
		}
		right, err := p.parseFromPrimary()
		if err != nil {
			return nil, err
		}
		j := &ast.JoinRef{Left: left, Right: right, Type: typ, Natural: natural}
		if typ == ast.JoinCross {
			if p.isKw("on") || p.isKw("using") {
				return nil, p.errorHere("CROSS JOIN cannot have a join condition")
			}
		} else if !natural {
			if p.matchKw("on") {
				on, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				j.On = on
			} else if p.matchKw("using") {
				if err := p.expectPunct("("); err != nil {
					return nil, err
				}
				for {
					col, err := p.parseIdent()
					if err != nil {
						return nil, err
					}
					j.Using = append(j.Using, col)
					if !p.matchPunct(",") {
						break
					}
				}
				if err := p.expectPunct(")"); err != nil {
					return nil, err
				}
			} else {
				return nil, p.errorHere("syntax error at or near %q; JOIN requires ON or USING", p.nearText())
			}
		} else if p.isKw("on") || p.isKw("using") {
			return nil, p.errorHere("NATURAL JOIN cannot have ON or USING")
		}
		left = j
	}
}

func (p *Parser) parseFromPrimary() (ast.FromItem, error) {
	if p.matchPunct("(") {
		if p.isKw("select") || p.isKw("with") || p.isKw("values") {
			q, err := p.parseSelectStmt()
			if err != nil {
				return nil, err
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			return p.finishSubqueryRef(q)
		}
		inner, err := p.parseFromItem()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		return inner, nil
	}
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	ref := &ast.TableRef{Name: name}
	alias, hasAlias, err := p.parseOptionalAlias()
	if err != nil {
		return nil, err
	}
	if hasAlias {
		ref.Alias = alias
	}
	if hasAlias && p.matchPunct("(") {
		for {
			col, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			ref.ColAliases = append(ref.ColAliases, col)
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
	}
	return ref, nil
}

func (p *Parser) finishSubqueryRef(q *ast.SelectStmt) (ast.FromItem, error) {
	ref := &ast.SubqueryRef{Query: q}
	alias, hasAlias, err := p.parseOptionalAlias()
	if err != nil {
		return nil, err
	}
	if hasAlias {
		ref.Alias = alias
	} else {
		p.anon++
		ref.Alias = fmt.Sprintf("__subquery_%d", p.anon)
	}
	if hasAlias && p.matchPunct("(") {
		for {
			col, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			ref.ColAliases = append(ref.ColAliases, col)
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
	}
	return ref, nil
}
