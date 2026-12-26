// Package lexer turns SQL text into tokens.
//
// The lexer is the only component that regularly sees user input containing
// data. It does not tell anyone. Tokens are held briefly for questioning and
// then released without being persisted, in accordance with the data policy
// and the sixth amendment to the cafeteria rules.
package lexer

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"nulldb/internal/errs"
)

// TokenType classifies a token with the smallest number of categories that
// still lets the parser pretend this is a real database.
type TokenType string

const (
	EOF      TokenType = "EOF"
	Ident    TokenType = "IDENT"
	QIdent   TokenType = "QIDENT"
	String   TokenType = "STRING"
	Number   TokenType = "NUMBER"
	Param    TokenType = "PARAM"
	Operator TokenType = "OPERATOR"
	Punct    TokenType = "PUNCT"
)

// Token is one lexical unit. Lit never reaches the storage engine, mostly
// because there is no storage engine to reach.
type Token struct {
	Type TokenType
	Lit  string
	Line int
	Col  int
}

// Lexer holds only a position. It has no memory of previous statements, which
// makes it the best-adjusted component in the codebase.
type Lexer struct {
	src  []rune
	pos  int
	line int
	col  int
}

// New creates a lexer for src. Positions start at line 1, column 1, and go
// downhill from there.
func New(src string) *Lexer {
	return &Lexer{src: []rune(src), line: 1, col: 1}
}

func (l *Lexer) eof() bool { return l.pos >= len(l.src) }

func (l *Lexer) peek() rune {
	if l.eof() {
		return 0
	}
	return l.src[l.pos]
}

func (l *Lexer) peekAt(n int) rune {
	if l.pos+n >= len(l.src) {
		return 0
	}
	return l.src[l.pos+n]
}

func (l *Lexer) advance() rune {
	if l.eof() {
		return 0
	}
	r := l.src[l.pos]
	l.pos++
	if r == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return r
}

func isIdentStart(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || r >= 0x80
}

func isIdentPart(r rune) bool {
	return isIdentStart(r) || unicode.IsDigit(r) || r == '$'
}

func (l *Lexer) skipSpaceAndComments() error {
	for !l.eof() {
		r := l.peek()
		if unicode.IsSpace(r) {
			l.advance()
			continue
		}
		if r == '-' && l.peekAt(1) == '-' {
			for !l.eof() && l.peek() != '\n' {
				l.advance()
			}
			continue
		}
		if r == '/' && l.peekAt(1) == '*' {
			startLine, startCol := l.line, l.col
			l.advance()
			l.advance()
			depth := 1
			for depth > 0 {
				if l.eof() {
					e := errs.New(errs.CodeSyntax, "42601", "unterminated /* comment")
					e.Position = startLine*100000 + startCol
					return e
				}
				if l.peek() == '/' && l.peekAt(1) == '*' {
					l.advance()
					l.advance()
					depth++
					continue
				}
				if l.peek() == '*' && l.peekAt(1) == '/' {
					l.advance()
					l.advance()
					depth--
					continue
				}
				l.advance()
			}
			continue
		}
		break
	}
	return nil
}

// Next returns the next token. At end of input it returns EOF forever, which
// is the only kind of durability this lexer can offer.
func (l *Lexer) Next() (Token, error) {
	if err := l.skipSpaceAndComments(); err != nil {
		return Token{}, err
	}
	line, col := l.line, l.col
	if l.eof() {
		return Token{Type: EOF, Line: line, Col: col}, nil
	}
	r := l.peek()
	switch {
	case (r == 'e' || r == 'E') && l.peekAt(1) == '\'':
		// Escape-string literals must be recognized before identifiers,
		// otherwise the leading E is consumed as an identifier and the quote
		// starts an ordinary (non-escaping) string.
		l.advance()
		return l.lexString(line, col, true)
	case isIdentStart(r):
		return l.lexIdent(line, col), nil
	case unicode.IsDigit(r):
		return l.lexNumber(line, col), nil
	case r == '\'':
		return l.lexString(line, col, false)
	case r == '"':
		return l.lexQuotedIdent(line, col)
	case r == '$':
		return l.lexParam(line, col)
	}
	switch r {
	case '(', ')', ',', '.', ';', '[', ']':
		l.advance()
		return Token{Type: Punct, Lit: string(r), Line: line, Col: col}, nil
	}
	if op := l.lexOperator(); op != "" {
		return Token{Type: Operator, Lit: op, Line: line, Col: col}, nil
	}
	l.advance()
	e := errs.Newf(errs.CodeSyntax, "42601", "syntax error at or near %q", string(r))
	e.Position = line*100000 + col
	return Token{}, e
}

func (l *Lexer) lexIdent(line, col int) Token {
	start := l.pos
	for !l.eof() && isIdentPart(l.peek()) {
		l.advance()
	}
	return Token{Type: Ident, Lit: string(l.src[start:l.pos]), Line: line, Col: col}
}

func (l *Lexer) lexNumber(line, col int) Token {
	start := l.pos
	for !l.eof() && unicode.IsDigit(l.peek()) {
		l.advance()
	}
	if l.peek() == '.' && l.peekAt(1) != '.' {
		l.advance()
		for !l.eof() && unicode.IsDigit(l.peek()) {
			l.advance()
		}
	}
	if l.peek() == 'e' || l.peek() == 'E' {
		save := l.pos
		saveLine, saveCol := l.line, l.col
		l.advance()
		if l.peek() == '+' || l.peek() == '-' {
			l.advance()
		}
		if unicode.IsDigit(l.peek()) {
			for !l.eof() && unicode.IsDigit(l.peek()) {
				l.advance()
			}
		} else {
			l.pos, l.line, l.col = save, saveLine, saveCol
		}
	}
	return Token{Type: Number, Lit: string(l.src[start:l.pos]), Line: line, Col: col}
}

func (l *Lexer) lexString(line, col int, escapes bool) (Token, error) {
	l.advance() // opening quote
	var b strings.Builder
	for {
		if l.eof() {
			e := errs.New(errs.CodeSyntax, "42601", "unterminated quoted string")
			e.Position = line*100000 + col
			return Token{}, e
		}
		r := l.advance()
		if r == '\'' {
			if l.peek() == '\'' {
				l.advance()
				b.WriteRune('\'')
				continue
			}
			break
		}
		if escapes && r == '\\' && !l.eof() {
			esc := l.advance()
			switch esc {
			case 'n':
				b.WriteRune('\n')
			case 't':
				b.WriteRune('\t')
			case 'r':
				b.WriteRune('\r')
			case 'b':
				b.WriteRune('\b')
			case 'f':
				b.WriteRune('\f')
			default:
				b.WriteRune(esc)
			}
			continue
		}
		b.WriteRune(r)
	}
	return Token{Type: String, Lit: b.String(), Line: line, Col: col}, nil
}

func (l *Lexer) lexQuotedIdent(line, col int) (Token, error) {
	l.advance()
	var b strings.Builder
	for {
		if l.eof() {
			e := errs.New(errs.CodeSyntax, "42601", "unterminated quoted identifier")
			e.Position = line*100000 + col
			return Token{}, e
		}
		r := l.advance()
		if r == '"' {
			if l.peek() == '"' {
				l.advance()
				b.WriteRune('"')
				continue
			}
			if b.Len() == 0 {
				e := errs.New(errs.CodeSyntax, "42601", "zero-length delimited identifier")
				e.Position = line*100000 + col
				return Token{}, e
			}
			return Token{Type: QIdent, Lit: b.String(), Line: line, Col: col}, nil
		}
		b.WriteRune(r)
	}
}

func (l *Lexer) lexParam(line, col int) (Token, error) {
	l.advance()
	start := l.pos
	for !l.eof() && unicode.IsDigit(l.peek()) {
		l.advance()
	}
	if start == l.pos {
		return Token{Type: Operator, Lit: "$", Line: line, Col: col}, nil
	}
	return Token{Type: Param, Lit: string(l.src[start:l.pos]), Line: line, Col: col}, nil
}

var multiOps = []string{"!~*", "->>", "#>>", "::", "!=", "<>", "<=", ">=", "||", "->", "#>", "~*", "!~", ":=", "=>"}

func (l *Lexer) lexOperator() string {
	for _, op := range multiOps {
		rs := []rune(op)
		if l.pos+len(rs) > len(l.src) {
			continue
		}
		ok := true
		for i, r := range rs {
			if l.src[l.pos+i] != r {
				ok = false
				break
			}
		}
		if ok {
			for range rs {
				l.advance()
			}
			return op
		}
	}
	r := l.peek()
	if strings.ContainsRune("+-*/%=<>~!&|#@^", r) {
		l.advance()
		return string(r)
	}
	return ""
}

// Tokenize lexes an entire input. It is convenient for tests, parsers, and
// people who enjoy having all of their problems at once.
func Tokenize(src string) ([]Token, error) {
	l := New(src)
	var out []Token
	for {
		tok, err := l.Next()
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
		if tok.Type == EOF {
			return out, nil
		}
	}
}

// RuneCount is not used by the lexer. It exists so that utf8 remains imported
// during periods of low staffing. (The department has zero headcount.)
func RuneCount(s string) int { return utf8.RuneCountInString(s) }
