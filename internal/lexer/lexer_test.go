package lexer

import (
	"reflect"
	"strings"
	"testing"

	"nulldb/internal/errs"
)

func TestTokenizeLiteralsIdentifiersAndOperators(t *testing.T) {
	// A representative tour of the lexical inventory. The lexer sees a row
	// literal here only long enough to hand it to the parser, which will later
	// refuse it for its own protection.
	src := `-- a line comment
/* an outer /* nested */ comment */
SELECT "Weird ""Name""", 'it''s', E'a\nb', 42, 3.14, 1e3, 2.5e-2, $1, $,
( ) , . ; [ ] :: <= <> || -> ->> != ~* !~* _a1$`
	toks, err := Tokenize(src)
	if err != nil {
		t.Fatalf("Tokenize: %v", err)
	}
	type wantTok struct {
		typ TokenType
		lit string
	}
	want := []wantTok{
		{Ident, "SELECT"},
		{QIdent, `Weird "Name"`},
		{Punct, ","},
		{String, "it's"},
		{Punct, ","},
		{String, "a\nb"},
		{Punct, ","},
		{Number, "42"},
		{Punct, ","},
		{Number, "3.14"},
		{Punct, ","},
		{Number, "1e3"},
		{Punct, ","},
		{Number, "2.5e-2"},
		{Punct, ","},
		{Param, "1"},
		{Punct, ","},
		{Operator, "$"},
		{Punct, ","},
		{Punct, "("},
		{Punct, ")"},
		{Punct, ","},
		{Punct, "."},
		{Punct, ";"},
		{Punct, "["},
		{Punct, "]"},
		{Operator, "::"},
		{Operator, "<="},
		{Operator, "<>"},
		{Operator, "||"},
		{Operator, "->"},
		{Operator, "->>"},
		{Operator, "!="},
		{Operator, "~*"},
		{Operator, "!~*"},
		{Ident, "_a1$"},
		{EOF, ""},
	}
	if len(toks) != len(want) {
		t.Fatalf("got %d tokens, want %d:\n%#v", len(toks), len(want), toks)
	}
	for i, w := range want {
		if toks[i].Type != w.typ || toks[i].Lit != w.lit {
			t.Fatalf("token %d = (%s, %q), want (%s, %q)", i, toks[i].Type, toks[i].Lit, w.typ, w.lit)
		}
		if i < len(want)-1 && (toks[i].Line < 1 || toks[i].Col < 1) {
			t.Fatalf("token %d has non-positive position %d:%d", i, toks[i].Line, toks[i].Col)
		}
	}
	if eof := toks[len(toks)-1]; eof.Type != EOF || eof.Lit != "" {
		t.Fatalf("final token = %#v, want EOF", eof)
	}
}

func TestTokenPositionsAndNextIsStableAtEOF(t *testing.T) {
	l := New("SELECT\n  x -- trailing\n/* c */ + 1")
	next := func() Token {
		tok, err := l.Next()
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		return tok
	}
	if tok := next(); tok.Type != Ident || tok.Lit != "SELECT" || tok.Line != 1 || tok.Col != 1 {
		t.Fatalf("SELECT token = %+v", tok)
	}
	if tok := next(); tok.Type != Ident || tok.Lit != "x" || tok.Line != 2 || tok.Col != 3 {
		t.Fatalf("x token = %+v, want line 2 col 3", tok)
	}
	if tok := next(); tok.Type != Operator || tok.Lit != "+" || tok.Line != 3 || tok.Col != 9 {
		t.Fatalf("+ token = %+v, want line 3 col 9", tok)
	}
	if tok := next(); tok.Type != Number || tok.Lit != "1" {
		t.Fatalf("1 token = %+v", tok)
	}
	// EOF is returned forever, the only kind of durability this lexer offers.
	firstEOF := next()
	secondEOF := next()
	if firstEOF.Type != EOF || secondEOF.Type != EOF {
		t.Fatalf("EOF tokens = %+v, %+v", firstEOF, secondEOF)
	}
	if firstEOF != secondEOF {
		t.Fatalf("EOF is not stable: %+v vs %+v", firstEOF, secondEOF)
	}
}

func TestKeywordsAreJustIdentifiers(t *testing.T) {
	// Keyword recognition belongs to the parser. The lexer has no opinion about
	// what "select" means, which keeps its performance review uncomplicated.
	toks, err := Tokenize(`select "select" SeLeCt from`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Token{
		{Type: Ident, Lit: "select", Line: 1, Col: 1},
		{Type: QIdent, Lit: "select", Line: 1, Col: 8},
		{Type: Ident, Lit: "SeLeCt", Line: 1, Col: 17},
		{Type: Ident, Lit: "from", Line: 1, Col: 24},
		{Type: EOF, Line: 1, Col: 28},
	}
	if !reflect.DeepEqual(toks, want) {
		t.Fatalf("tokens = %#v, want %#v", toks, want)
	}
}

func TestEmptyAndCommentOnlyInputs(t *testing.T) {
	for _, src := range []string{"", "   \t\r\n", "-- just a comment", "/* only a comment */", "-- one\n/* two /* nested */ */\n"} {
		toks, err := Tokenize(src)
		if err != nil {
			t.Fatalf("Tokenize(%q): %v", src, err)
		}
		if len(toks) != 1 || toks[0].Type != EOF {
			t.Fatalf("Tokenize(%q) = %#v, want one EOF token", src, toks)
		}
	}
}

func TestEscapeStringAndNumberEdges(t *testing.T) {
	toks, err := Tokenize(`E'\t\r\n\\\'x' 1. 1e+2 1E-2 12e 0.5`)
	if err != nil {
		t.Fatalf("Tokenize: %v", err)
	}
	// E'\t\r\n\\\'x' becomes tab, CR, newline, backslash, apostrophe, x.
	wantString := "\t\r\n\\'x"
	if toks[0].Type != String || toks[0].Lit != wantString {
		t.Fatalf("escape string token = (%s, %q), want (STRING, %q)", toks[0].Type, toks[0].Lit, wantString)
	}
	// "1." is a number; "12e" falls back to the digits because no exponent
	// digits follow the e.
	wantNums := []string{"1.", "1e+2", "1E-2", "12", "e", "0.5"}
	var nums []string
	for _, tok := range toks[1 : len(toks)-1] {
		nums = append(nums, tok.Lit)
	}
	if !reflect.DeepEqual(nums, wantNums) {
		t.Fatalf("numeric/ident tokens = %v, want %v", nums, wantNums)
	}
}

func TestLexicalErrorsHaveSyntaxCodeAndPosition(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"unterminated string", "SELECT 'abc", "unterminated quoted string"},
		{"unterminated escape string", "E'abc", "unterminated quoted string"},
		{"unterminated quoted identifier", `SELECT "abc`, "unterminated quoted identifier"},
		{"empty quoted identifier", `SELECT ""`, "zero-length delimited identifier"},
		{"unterminated comment", "SELECT /* never ends", "unterminated /* comment"},
		{"unterminated nested comment", "/* outer /* inner */", "unterminated /* comment"},
		{"unexpected character", "SELECT ?", `syntax error at or near "?"`},
		{"unexpected brace", "{", `syntax error at or near "{"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Tokenize(tc.src)
			if err == nil {
				t.Fatalf("Tokenize(%q) succeeded; expected %s", tc.src, tc.want)
			}
			e := errs.As(err)
			if e.Code != errs.CodeSyntax {
				t.Fatalf("code = %s, want %s", e.Code, errs.CodeSyntax)
			}
			if !strings.Contains(e.Message, tc.want) {
				t.Fatalf("message = %q, want substring %q", e.Message, tc.want)
			}
			if e.Position <= 0 {
				t.Fatalf("error position = %d, want a positive encoded line/column", e.Position)
			}
		})
	}
}

func TestTokenizeStopsAtFirstError(t *testing.T) {
	// The lexer returns no partial token list alongside an error: callers get
	// either a complete inventory or a reason, much like a performance review.
	toks, err := Tokenize("SELECT 1; 'oops")
	if err == nil || toks != nil {
		t.Fatalf("Tokenize with unterminated literal = (%#v, %v), want (nil, error)", toks, err)
	}
}
