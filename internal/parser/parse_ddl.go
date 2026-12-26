package parser

import (
	"strings"

	"nulldb/internal/ast"
)

func (p *Parser) parseCreate() (ast.Stmt, error) {
	p.advance() // CREATE
	if p.matchKw("table") {
		return p.parseCreateTable()
	}
	if p.matchKw("unique") {
		if err := p.expectKw("index"); err != nil {
			return nil, err
		}
		return p.parseCreateIndex(true)
	}
	if p.matchKw("index") {
		return p.parseCreateIndex(false)
	}
	if p.isKw("temp") || p.isKw("temporary") || p.isKw("unlogged") {
		return nil, p.errorHere("temporary and unlogged tables are not supported; every NullDB table is already as temporary as it gets")
	}
	return nil, p.errorHere("syntax error at or near %q", p.nearText())
}

func (p *Parser) parseIfNotExists() (bool, error) {
	if !p.matchKw("if") {
		return false, nil
	}
	if err := p.expectKw("not"); err != nil {
		return false, err
	}
	if err := p.expectKw("exists"); err != nil {
		return false, err
	}
	return true, nil
}

func (p *Parser) parseIfExists() (bool, error) {
	if !p.matchKw("if") {
		return false, nil
	}
	if err := p.expectKw("exists"); err != nil {
		return false, err
	}
	return true, nil
}

func (p *Parser) parseCreateTable() (ast.Stmt, error) {
	stmt := &ast.CreateTableStmt{}
	ine, err := p.parseIfNotExists()
	if err != nil {
		return nil, err
	}
	stmt.IfNotExists = ine
	name, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt.Name = name
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	if p.matchPunct(")") {
		return nil, p.errorHere("table must have at least one column; an empty table definition would make the emptiness official")
	}
	for {
		if p.isKw("constraint") || p.isKw("primary") || p.isKw("unique") || p.isKw("check") || p.isKw("foreign") || p.isKw("exclude") {
			c, err := p.parseTableConstraint()
			if err != nil {
				return nil, err
			}
			if c != nil {
				stmt.Constraints = append(stmt.Constraints, *c)
			}
		} else {
			c, err := p.parseColumnDef()
			if err != nil {
				return nil, err
			}
			stmt.Columns = append(stmt.Columns, c)
		}
		if !p.matchPunct(",") {
			break
		}
		if p.cur().Type == "PUNCT" && p.cur().Lit == ")" {
			return nil, p.errorHere("syntax error at or near %q", p.nearText())
		}
	}
	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}
	// PostgreSQL allows trailing storage parameters and inheritance clauses.
	// NullDB allows them to remain unparsed, which is cheaper.
	return stmt, nil
}

func (p *Parser) parseColumnDef() (ast.ColumnDef, error) {
	name, err := p.parseIdent()
	if err != nil {
		return ast.ColumnDef{}, err
	}
	typ, err := p.parseTypeName()
	if err != nil {
		return ast.ColumnDef{}, err
	}
	col := ast.ColumnDef{Name: name, Type: typ}
	for {
		if p.matchKw("constraint") {
			if _, err := p.parseIdent(); err != nil {
				return ast.ColumnDef{}, err
			}
		}
		switch {
		case p.matchKw("not"):
			if err := p.expectKw("null"); err != nil {
				return ast.ColumnDef{}, err
			}
			col.NotNull = true
		case p.matchKw("null"):
			col.NotNull = false
		case p.matchKw("primary"):
			if err := p.expectKw("key"); err != nil {
				return ast.ColumnDef{}, err
			}
			col.PrimaryKey = true
			col.NotNull = true
		case p.matchKw("unique"):
			col.Unique = true
		case p.matchKw("default"):
			e, err := p.parseExpr()
			if err != nil {
				return ast.ColumnDef{}, err
			}
			col.Default = e
		case p.matchKw("check"):
			if err := p.expectPunct("("); err != nil {
				return ast.ColumnDef{}, err
			}
			if _, err := p.parseExpr(); err != nil {
				return ast.ColumnDef{}, err
			}
			if err := p.expectPunct(")"); err != nil {
				return ast.ColumnDef{}, err
			}
			// CHECK constraints are tautologies over an empty table. The
			// constraint text is not retained; neither is its satisfaction.
		case p.matchKw("references"):
			if err := p.parseReferences(); err != nil {
				return ast.ColumnDef{}, err
			}
		case p.matchKw("collate"):
			if _, err := p.parseIdent(); err != nil {
				return ast.ColumnDef{}, err
			}
		case p.matchKw("generated"):
			return ast.ColumnDef{}, p.errorHere("GENERATED columns are not supported; no value is generated, stored, or missed")
		default:
			return col, nil
		}
	}
}

func (p *Parser) parseReferences() error {
	if _, err := p.parseObjectName(); err != nil {
		return err
	}
	if p.matchPunct("(") {
		for {
			if _, err := p.parseIdent(); err != nil {
				return err
			}
			if !p.matchPunct(",") {
				break
			}
		}
		if err := p.expectPunct(")"); err != nil {
			return err
		}
	}
	for {
		if p.matchKw("match") {
			p.matchKw("full", "partial", "simple")
			continue
		}
		if p.matchKw("on") {
			if !p.matchKw("delete", "update") {
				return p.errorHere("syntax error at or near %q", p.nearText())
			}
			if p.matchKw("no") {
				if err := p.expectKw("action"); err != nil {
					return err
				}
			} else if p.matchKw("set") {
				p.matchKw("null", "default")
			} else {
				p.matchKw("cascade", "restrict")
			}
			continue
		}
		if p.matchKw("deferrable") || p.matchKw("initially") {
			p.matchKw("deferred", "immediate")
			continue
		}
		if p.matchKw("not") {
			if err := p.expectKw("deferrable"); err != nil {
				return err
			}
			continue
		}
		break
	}
	return nil
}

func (p *Parser) parseTableConstraint() (*ast.TableConstraint, error) {
	c := &ast.TableConstraint{}
	if p.matchKw("constraint") {
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		c.Name = name
	}
	switch {
	case p.matchKw("primary"):
		if err := p.expectKw("key"); err != nil {
			return nil, err
		}
		c.Kind = "primary"
		cols, err := p.parseColumnNameList()
		if err != nil {
			return nil, err
		}
		c.Columns = cols
	case p.matchKw("unique"):
		c.Kind = "unique"
		cols, err := p.parseColumnNameList()
		if err != nil {
			return nil, err
		}
		c.Columns = cols
	case p.matchKw("check"):
		if err := p.expectPunct("("); err != nil {
			return nil, err
		}
		if _, err := p.parseExpr(); err != nil {
			return nil, err
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		return nil, nil
	case p.matchKw("foreign"):
		if err := p.expectKw("key"); err != nil {
			return nil, err
		}
		if _, err := p.parseColumnNameList(); err != nil {
			return nil, err
		}
		if err := p.expectKw("references"); err != nil {
			return nil, err
		}
		if err := p.parseReferences(); err != nil {
			return nil, err
		}
		return nil, nil
	default:
		return nil, p.errorHere("syntax error at or near %q", p.nearText())
	}
	if p.matchKw("nulls") {
		p.matchKw("not")
		if err := p.expectKw("distinct"); err != nil {
			return nil, err
		}
	}
	if p.matchKw("deferrable") {
	} else if p.matchKw("not") {
		p.matchKw("deferrable")
	}
	return c, nil
}

func (p *Parser) parseColumnNameList() ([]string, error) {
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	var cols []string
	for {
		col, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		cols = append(cols, col)
		if !p.matchPunct(",") {
			break
		}
	}
	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}
	return cols, nil
}

func (p *Parser) parseCreateIndex(unique bool) (ast.Stmt, error) {
	stmt := &ast.CreateIndexStmt{Unique: unique}
	p.matchKw("concurrently") // accepted and ignored; concurrency is a state of mind
	ine, err := p.parseIfNotExists()
	if err != nil {
		return nil, err
	}
	stmt.IfNotExists = ine
	// PostgreSQL allows the index name to be omitted, in which case the system
	// invents one from the table and columns. NullDB supports that too: the
	// index covers nothing either way, but the name is at least pronounceable.
	if !p.isKw("on") {
		name, err := p.parseObjectName()
		if err != nil {
			return nil, err
		}
		if name.Schema != "" && name.Schema != "public" {
			return nil, p.errorHere("schema %q does not exist", name.Schema)
		}
		stmt.Name = name.Name
	}
	if err := p.expectKw("on"); err != nil {
		return nil, err
	}
	p.matchKw("only") // accepted and ignored; every table is only itself
	table, err := p.parseObjectName()
	if err != nil {
		return nil, err
	}
	stmt.Table = table
	if p.matchKw("using") {
		method, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		stmt.Method = strings.ToLower(method)
	}
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	for {
		col, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		ic := ast.IndexColumn{Name: col}
		if p.matchKw("desc") {
			ic.Desc = true
		} else {
			p.matchKw("asc")
		}
		if p.matchKw("nulls") {
			if !p.matchKw("first", "last") {
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
		}
		if p.matchKw("collate") {
			if _, err := p.parseIdent(); err != nil {
				return nil, err
			}
		}
		stmt.Columns = append(stmt.Columns, ic)
		if !p.matchPunct(",") {
			break
		}
	}
	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}
	if p.matchKw("include") {
		if _, err := p.parseColumnNameList(); err != nil {
			return nil, err
		}
	}
	if p.matchKw("with") {
		if err := p.skipBalancedParens(); err != nil {
			return nil, err
		}
	}
	if p.matchKw("where") {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmt.Where = e
	}
	return stmt, nil
}
