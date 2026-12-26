// Package parser is a hand-written recursive-descent parser for a deliberately
// generous subset of PostgreSQL. "Generous" here means it accepts your syntax
// before refusing your data. This is called user-centred rejection.
package parser

import (
	"strings"

	"nulldb/internal/ast"
	"nulldb/internal/errs"
	"nulldb/internal/lexer"
)

// Parser is a cursor over tokens. The cursor is the only pointer in the
// package, and like every pointer in NullDB it points at nothing durable.
type Parser struct {
	toks []lexer.Token
	pos  int
	anon int
}

// Parse parses one statement. Trailing semicolons are allowed. It is used by
// callers that want exactly one statement, such as EXPLAIN.
func Parse(sql string) (ast.Stmt, error) {
	stmts, err := ParseScript(sql)
	if err != nil {
		return nil, err
	}
	if len(stmts) != 1 {
		if len(stmts) == 0 {
			return nil, errs.New(errs.CodeSyntax, "42601", "empty query")
		}
		return nil, errs.New(errs.CodeSyntax, "42601", "multiple statements are not allowed here")
	}
	return stmts[0], nil
}

// ParseScript parses zero or more semicolon-separated statements. An empty
// script is valid and produces nothing, which is the ideal query.
func ParseScript(sql string) ([]ast.Stmt, error) {
	toks, err := lexer.Tokenize(sql)
	if err != nil {
		return nil, err
	}
	p := &Parser{toks: toks}
	var out []ast.Stmt
	for {
		for p.matchPunct(";") {
		}
		if p.isEOF() {
			return out, nil
		}
		stmt, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		out = append(out, stmt)
		if p.isEOF() {
			return out, nil
		}
		if !p.matchPunct(";") {
			return nil, p.errorHere("syntax error at or near %q", p.cur().Lit)
		}
	}
}

func (p *Parser) cur() lexer.Token {
	if p.pos >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.pos]
}

func (p *Parser) peek(n int) lexer.Token {
	i := p.pos + n
	if i >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[i]
}

func (p *Parser) isEOF() bool { return p.cur().Type == lexer.EOF }

func (p *Parser) advance() lexer.Token {
	t := p.cur()
	if p.pos < len(p.toks)-1 {
		p.pos++
	}
	return t
}

func (p *Parser) errorHere(format string, args ...any) *errs.DBError {
	t := p.cur()
	near := t.Lit
	if t.Type == lexer.EOF {
		near = "end of input"
	}
	e := errs.Newf(errs.CodeSyntax, "42601", format, args...)
	e.Position = t.Line*100000 + t.Col
	if near != "" && !strings.Contains(format, "%q") {
		e.Message += " at or near \"" + near + "\""
	}
	return e
}

func (p *Parser) matchPunct(s string) bool {
	if p.cur().Type == lexer.Punct && p.cur().Lit == s {
		p.advance()
		return true
	}
	return false
}

func (p *Parser) expectPunct(s string) error {
	if !p.matchPunct(s) {
		return p.errorHere("syntax error at or near %q", p.nearText())
	}
	return nil
}

func (p *Parser) nearText() string {
	t := p.cur()
	if t.Type == lexer.EOF {
		return "end of input"
	}
	return t.Lit
}

// isKw performs case-insensitive keyword matching on unquoted identifiers only.
// "select" is a keyword; "select" is a perfectly good column name.
func (p *Parser) isKw(kw string) bool {
	t := p.cur()
	return t.Type == lexer.Ident && strings.EqualFold(t.Lit, kw)
}

func (p *Parser) peekKw(n int, kw string) bool {
	t := p.peek(n)
	return t.Type == lexer.Ident && strings.EqualFold(t.Lit, kw)
}

func (p *Parser) matchKw(kws ...string) bool {
	if p.cur().Type != lexer.Ident {
		return false
	}
	for _, kw := range kws {
		if strings.EqualFold(p.cur().Lit, kw) {
			p.advance()
			return true
		}
	}
	return false
}

func (p *Parser) expectKw(kw string) error {
	if !p.matchKw(kw) {
		return p.errorHere("syntax error at or near %q", p.nearText())
	}
	return nil
}

// parseIdent returns an identifier. Unquoted identifiers fold to lower case,
// as PostgreSQL does and as this project does to most expectations.
func (p *Parser) parseIdent() (string, error) {
	t := p.cur()
	switch t.Type {
	case lexer.Ident:
		p.advance()
		return strings.ToLower(t.Lit), nil
	case lexer.QIdent:
		p.advance()
		return t.Lit, nil
	}
	return "", p.errorHere("syntax error at or near %q", p.nearText())
}

// parseAliasIdent is parseIdent for aliases; it accepts quoted identifiers too.
func (p *Parser) parseAliasIdent() (string, error) { return p.parseIdent() }

func (p *Parser) parseObjectName() (ast.ObjectName, error) {
	first, err := p.parseIdent()
	if err != nil {
		return ast.ObjectName{}, err
	}
	if p.matchPunct(".") {
		second, err := p.parseIdent()
		if err != nil {
			return ast.ObjectName{}, err
		}
		return ast.ObjectName{Schema: first, Name: second}, nil
	}
	return ast.ObjectName{Name: first}, nil
}

// reservedAliasWords are words that cannot begin an implicit alias. They are
// reserved by grammar, not by ambition.
var reservedAliasWords = map[string]bool{
	"from": true, "where": true, "group": true, "having": true, "order": true,
	"limit": true, "offset": true, "union": true, "intersect": true, "except": true,
	"join": true, "inner": true, "left": true, "right": true, "full": true,
	"cross": true, "natural": true, "on": true, "using": true, "set": true,
	"values": true, "returning": true, "into": true, "fetch": true, "for": true,
	"window": true, "when": true, "then": true, "else": true, "end": true,
}

func (p *Parser) parseOptionalAlias() (string, bool, error) {
	if p.matchKw("as") {
		name, err := p.parseAliasIdent()
		return name, true, err
	}
	t := p.cur()
	if t.Type == lexer.QIdent {
		name, err := p.parseIdent()
		return name, true, err
	}
	if t.Type == lexer.Ident && !reservedAliasWords[strings.ToLower(t.Lit)] {
		name, _ := p.parseIdent()
		return name, true, nil
	}
	return "", false, nil
}

func (p *Parser) parseStmt() (ast.Stmt, error) {
	// A parenthesised query is a legal top-level query, as in PostgreSQL.
	// parseQueryPrimary handles the parentheses and any set operations that
	// follow them.
	if p.cur().Type == lexer.Punct && p.cur().Lit == "(" {
		return p.parseSelectStmt()
	}
	if p.cur().Type != lexer.Ident {
		return nil, p.errorHere("syntax error at or near %q", p.nearText())
	}
	switch strings.ToLower(p.cur().Lit) {
	case "select", "with", "values":
		return p.parseSelectStmt()
	case "table":
		return nil, p.errorHere("TABLE command is not supported; use SELECT * FROM instead")
	case "insert":
		return p.parseInsert()
	case "update":
		return p.parseUpdate()
	case "delete":
		return p.parseDelete()
	case "create":
		return p.parseCreate()
	case "drop":
		return p.parseDrop()
	case "alter":
		return p.parseAlter()
	case "begin", "start":
		return p.parseBegin()
	case "commit", "end":
		p.advance()
		p.consumeTransactionNoise()
		return &ast.CommitStmt{}, nil
	case "rollback", "abort":
		return p.parseRollback()
	case "savepoint":
		p.advance()
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		return &ast.SavepointStmt{Name: name}, nil
	case "release":
		p.advance()
		p.matchKw("savepoint")
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		return &ast.ReleaseStmt{Name: name}, nil
	case "explain":
		return p.parseExplain()
	case "vacuum":
		p.advance()
		if err := p.expectKw("nothing"); err != nil {
			return nil, p.errorHere("syntax error at or near %q; NullDB only supports VACUUM NOTHING", p.nearText())
		}
		return &ast.VacuumNothingStmt{}, nil
	case "verify":
		p.advance()
		if err := p.expectKw("absence"); err != nil {
			return nil, p.errorHere("syntax error at or near %q; expected ABSENCE", p.nearText())
		}
		return &ast.VerifyAbsenceStmt{}, nil
	case "truncate":
		return nil, p.errorHere("TRUNCATE is unnecessary: every user table already contains zero rows")
	default:
		return nil, p.errorHere("syntax error at or near %q", p.cur().Lit)
	}
}

// consumeTransactionNoise accepts harmless transaction modes and discards them
// with the same care with which they were specified.
func (p *Parser) consumeTransactionNoise() {
	for !p.isEOF() && !(p.cur().Type == lexer.Punct && p.cur().Lit == ";") {
		p.advance()
	}
}

func (p *Parser) parseBegin() (ast.Stmt, error) {
	p.advance()
	p.matchKw("work", "transaction")
	p.consumeTransactionNoise()
	return &ast.BeginStmt{}, nil
}

func (p *Parser) parseRollback() (ast.Stmt, error) {
	p.advance()
	p.matchKw("work", "transaction")
	if p.matchKw("to") {
		p.matchKw("savepoint")
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		return &ast.RollbackStmt{ToSavepoint: name}, nil
	}
	p.consumeTransactionNoise()
	return &ast.RollbackStmt{}, nil
}

func (p *Parser) parseExplain() (ast.Stmt, error) {
	p.advance()
	e := &ast.ExplainStmt{}
	if p.matchPunct("(") {
		for {
			switch {
			case p.matchKw("analyze", "analyse"):
				e.Analyze = true
				if p.matchKw("true", "on") {
				} else {
					p.matchKw("false", "off")
				}
			case p.matchKw("verbose"):
				e.Verbose = true
				p.matchKw("true", "on", "false", "off")
			case p.matchKw("format"):
				if _, err := p.parseIdent(); err != nil {
					return nil, err
				}
			case p.matchKw("costs", "buffers", "timing", "summary", "settings", "wal", "generic_plan"):
				p.matchKw("true", "on", "false", "off")
			default:
				return nil, p.errorHere("syntax error at or near %q", p.nearText())
			}
			if p.matchPunct(")") {
				break
			}
			if err := p.expectPunct(","); err != nil {
				return nil, err
			}
		}
	} else {
		for {
			if p.matchKw("analyze", "analyse") {
				e.Analyze = true
				continue
			}
			if p.matchKw("verbose") {
				e.Verbose = true
				continue
			}
			break
		}
	}
	if p.matchKw("nothing") {
		e.Nothing = true
		return e, nil
	}
	stmt, err := p.parseStmt()
	if err != nil {
		return nil, err
	}
	e.Statement = stmt
	return e, nil
}
