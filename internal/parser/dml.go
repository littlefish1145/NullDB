package parser

import (
	"nulldb/internal/ast"
)

func (p *Parser) parseInsert() (ast.Stmt, error) {
	p.advance() // INSERT
	if err := p.expectKw("into"); err != nil {
		return nil, err
	}
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt := &ast.InsertStmt{Table: name}
	if p.matchKw("as") {
		if _, err := p.parseIdent(); err != nil {
			return nil, err
		}
	}
	if p.matchPunct("(") {
		for {
			col, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			stmt.Columns = append(stmt.Columns, col)
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
	}
	switch {
	case p.matchKw("default"):
		if err := p.expectKw("values"); err != nil {
			return nil, err
		}
		stmt.Source = &ast.DefaultValuesSource{}
	case p.matchKw("values"):
		src := &ast.ValuesSource{}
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
			src.Rows = append(src.Rows, row)
			if !p.matchPunct(",") {
				break
			}
		}
		stmt.Source = src
	default:
		q, err := p.parseSelectStmt()
		if err != nil {
			return nil, err
		}
		stmt.Source = &ast.QuerySource{Query: q}
	}
	if p.isKw("on") {
		return nil, p.errorHere("ON CONFLICT is not supported: there are no conflicts when there are no rows")
	}
	if p.matchKw("returning") {
		ret, err := p.parseReturningList()
		if err != nil {
			return nil, err
		}
		stmt.Returning = ret
	}
	return stmt, nil
}

func (p *Parser) parseReturningList() ([]ast.SelectItem, error) {
	var out []ast.SelectItem
	for {
		item, err := p.parseSelectItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		if !p.matchPunct(",") {
			break
		}
	}
	return out, nil
}

func (p *Parser) parseUpdate() (ast.Stmt, error) {
	p.advance() // UPDATE
	p.matchKw("only")
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt := &ast.UpdateStmt{Table: name}
	alias, hasAlias, err := p.parseOptionalAlias()
	if err != nil {
		return nil, err
	}
	if hasAlias {
		stmt.Alias = alias
	}
	if err := p.expectKw("set"); err != nil {
		return nil, err
	}
	for {
		col, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		if p.matchPunct(".") {
			col, err = p.parseIdent()
			if err != nil {
				return nil, err
			}
		}
		if err := p.expectOp("="); err != nil {
			return nil, err
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmt.Assignments = append(stmt.Assignments, ast.Assignment{Column: col, Value: e})
		if !p.matchPunct(",") {
			break
		}
	}
	if p.matchKw("from") {
		from, err := p.parseFromList()
		if err != nil {
			return nil, err
		}
		stmt.From = from
	}
	if p.matchKw("where") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmt.Where = e
	}
	if p.matchKw("returning") {
		ret, err := p.parseReturningList()
		if err != nil {
			return nil, err
		}
		stmt.Returning = ret
	}
	return stmt, nil
}

func (p *Parser) parseDelete() (ast.Stmt, error) {
	p.advance() // DELETE
	if err := p.expectKw("from"); err != nil {
		return nil, err
	}
	p.matchKw("only")
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt := &ast.DeleteStmt{Table: name}
	alias, hasAlias, err := p.parseOptionalAlias()
	if err != nil {
		return nil, err
	}
	if hasAlias {
		stmt.Alias = alias
	}
	if p.matchKw("using") {
		using, err := p.parseFromList()
		if err != nil {
			return nil, err
		}
		stmt.Using = using
	}
	if p.matchKw("where") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmt.Where = e
	}
	if p.matchKw("returning") {
		ret, err := p.parseReturningList()
		if err != nil {
			return nil, err
		}
		stmt.Returning = ret
	}
	return stmt, nil
}
