package parser

import (
	"nulldb/internal/ast"
)

func (p *Parser) parseDrop() (ast.Stmt, error) {
	p.advance() // DROP
	if p.matchKw("table") {
		stmt := &ast.DropTableStmt{}
		ie, err := p.parseIfExists()
		if err != nil {
			return nil, err
		}
		stmt.IfExists = ie
		for {
			name, err := p.parseObjectName()
			if err != nil {
				return nil, err
			}
			stmt.Names = append(stmt.Names, name)
			if !p.matchPunct(",") {
				break
			}
		}
		if p.matchKw("cascade") {
			stmt.Cascade = true
		} else if p.matchKw("restrict") {
			stmt.Restrict = true
		}
		return stmt, nil
	}
	if p.matchKw("index") {
		stmt := &ast.DropIndexStmt{}
		ie, err := p.parseIfExists()
		if err != nil {
			return nil, err
		}
		stmt.IfExists = ie
		for {
			name, err := p.parseObjectName()
			if err != nil {
				return nil, err
			}
			stmt.Names = append(stmt.Names, name)
			if !p.matchPunct(",") {
				break
			}
		}
		if p.matchKw("cascade") {
			stmt.Cascade = true
		} else if p.matchKw("restrict") {
			stmt.Restrict = true
		}
		return stmt, nil
	}
	return nil, p.errorHere("syntax error at or near %q", p.nearText())
}

func (p *Parser) parseAlter() (ast.Stmt, error) {
	p.advance() // ALTER
	if !p.matchKw("table") {
		return nil, p.errorHere("syntax error at or near %q; only ALTER TABLE is supported", p.nearText())
	}
	stmt := &ast.AlterTableStmt{}
	ie, err := p.parseIfExists()
	if err != nil {
		return nil, err
	}
	stmt.IfExists = ie
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt.Name = name
	act := ast.AlterAction{}

	switch {
	case p.matchKw("add"):
		if p.isKw("constraint") || p.isKw("primary") || p.isKw("unique") || p.isKw("check") || p.isKw("foreign") {
			c, err := p.parseTableConstraint()
			if err != nil {
				return nil, err
			}
			if c == nil {
				return nil, p.errorHere("only PRIMARY KEY and UNIQUE constraints can be added")
			}
			act.Kind = ast.AlterAddConstraint
			act.Constraint = c
		} else {
			p.matchKw("column")
			ine, err := p.parseIfNotExists()
			if err != nil {
				return nil, err
			}
			col, err := p.parseColumnDef()
			if err != nil {
				return nil, err
			}
			act.Kind = ast.AlterAddColumn
			act.IfNotExists = ine
			act.Column = &col
		}
	case p.matchKw("drop"):
		p.matchKw("column")
		ie, err := p.parseIfExists()
		if err != nil {
			return nil, err
		}
		col, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		act.Kind = ast.AlterDropColumn
		act.Name = col
		act.IfExists = ie
		if p.matchKw("cascade") {
			act.Cascade = true
		} else if p.matchKw("restrict") {
			act.Restrict = true
		}
	case p.matchKw("rename"):
		if p.matchKw("to") {
			newName, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			act.Kind = ast.AlterRenameTbl
			act.NewName = newName
		} else {
			p.matchKw("column")
			old, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			if err := p.expectKw("to"); err != nil {
				return nil, err
			}
			newName, err := p.parseIdent()
			if err != nil {
				return nil, err
			}
			act.Kind = ast.AlterRenameCol
			act.Name = old
			act.NewName = newName
		}
	case p.matchKw("alter"):
		p.matchKw("column")
		col, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		act.Name = col
		switch {
		case p.matchKw("type"):
			typ, err := p.parseTypeName()
			if err != nil {
				return nil, err
			}
			act.Kind = ast.AlterType
			act.Type = typ
			if p.matchKw("using") {
				if _, err := p.parseExpr(); err != nil {
					return nil, err
				}
			}
		case p.matchKw("set"):
			switch {
			case p.matchKw("data"):
				if err := p.expectKw("type"); err != nil {
					return nil, err
				}
				typ, err := p.parseTypeName()
				if err != nil {
					return nil, err
				}
				act.Kind = ast.AlterType
				act.Type = typ
				if p.matchKw("using") {
					if _, err := p.parseExpr(); err != nil {
						return nil, err
					}
				}
			case p.matchKw("not"):
				if err := p.expectKw("null"); err != nil {
					return nil, err
				}
				act.Kind = ast.AlterSetNotNull
			case p.matchKw("default"):
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				act.Kind = ast.AlterSetDefault
				act.Expr = e
			default:
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
		case p.matchKw("drop"):
			switch {
			case p.matchKw("not"):
				if err := p.expectKw("null"); err != nil {
					return nil, err
				}
				act.Kind = ast.AlterDropNotNull
			case p.matchKw("default"):
				act.Kind = ast.AlterDropDefault
			default:
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
		default:
			return nil, p.errorHere("syntax error at or near %q", p.nearText())
		}
	default:
		return nil, p.errorHere("syntax error at or near %q", p.nearText())
	}
	stmt.Action = act
	return stmt, nil
}
