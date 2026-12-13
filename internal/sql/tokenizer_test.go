package sql

import (
	"errors"
	"reflect"
	"testing"
)

// tok is shorthand for an expected token without its position.
type tok struct {
	kind TokenKind
	text string
}

func kinds(t *testing.T, src string) []tok {
	t.Helper()
	toks, err := Tokenize(src)
	if err != nil {
		t.Fatalf("Tokenize(%q): %v", src, err)
	}
	var out []tok
	for _, tk := range toks {
		out = append(out, tok{tk.Kind, tk.Text})
	}
	return out
}

func TestTokenize(t *testing.T) {
	eof := tok{TokEOF, ""}
	tests := []struct {
		name string
		src  string
		want []tok
	}{
		{"empty", "", []tok{eof}},
		{"only whitespace", " \t\r\n ", []tok{eof}},
		{"keywords any case", "select SeLeCt SELECT", []tok{
			{TokKeyword, "SELECT"}, {TokKeyword, "SELECT"}, {TokKeyword, "SELECT"}, eof}},
		{"all keywords", "select from where insert into values create table primary key int text update set delete drop and or not begin commit rollback",
			[]tok{
				{TokKeyword, "SELECT"}, {TokKeyword, "FROM"}, {TokKeyword, "WHERE"}, {TokKeyword, "INSERT"},
				{TokKeyword, "INTO"}, {TokKeyword, "VALUES"}, {TokKeyword, "CREATE"}, {TokKeyword, "TABLE"},
				{TokKeyword, "PRIMARY"}, {TokKeyword, "KEY"}, {TokKeyword, "INT"}, {TokKeyword, "TEXT"},
				{TokKeyword, "UPDATE"}, {TokKeyword, "SET"}, {TokKeyword, "DELETE"}, {TokKeyword, "DROP"},
				{TokKeyword, "AND"}, {TokKeyword, "OR"}, {TokKeyword, "NOT"}, {TokKeyword, "BEGIN"},
				{TokKeyword, "COMMIT"}, {TokKeyword, "ROLLBACK"}, eof}},
		{"identifiers fold to lower case", "Users user_Name _x a1b2", []tok{
			{TokIdent, "users"}, {TokIdent, "user_name"}, {TokIdent, "_x"}, {TokIdent, "a1b2"}, eof}},
		{"keyword prefix is an identifier", "selected intx", []tok{
			{TokIdent, "selected"}, {TokIdent, "intx"}, eof}},
		{"integers", "0 42 007 99999999999999999999", []tok{
			{TokInt, "0"}, {TokInt, "42"}, {TokInt, "007"}, {TokInt, "99999999999999999999"}, eof}},
		{"minus is its own token", "-5 - 5", []tok{
			{TokMinus, "-"}, {TokInt, "5"}, {TokMinus, "-"}, {TokInt, "5"}, eof}},
		{"strings keep case", "'Hello World' ''", []tok{
			{TokString, "Hello World"}, {TokString, ""}, eof}},
		{"doubled quote", "'it''s' ''''", []tok{
			{TokString, "it's"}, {TokString, "'"}, eof}},
		{"string with keywords and symbols", "'select * from t; --'", []tok{
			{TokString, "select * from t; --"}, eof}},
		{"unicode string", "'héllo 日本'", []tok{{TokString, "héllo 日本"}, eof}},
		{"symbols", "( ) , ; * = != < <= > >= -", []tok{
			{TokLParen, "("}, {TokRParen, ")"}, {TokComma, ","}, {TokSemicolon, ";"},
			{TokStar, "*"}, {TokEq, "="}, {TokNe, "!="}, {TokLt, "<"}, {TokLe, "<="},
			{TokGt, ">"}, {TokGe, ">="}, {TokMinus, "-"}, eof}},
		{"no spaces needed", "a<=1,b>=2;c!=3", []tok{
			{TokIdent, "a"}, {TokLe, "<="}, {TokInt, "1"}, {TokComma, ","},
			{TokIdent, "b"}, {TokGe, ">="}, {TokInt, "2"}, {TokSemicolon, ";"},
			{TokIdent, "c"}, {TokNe, "!="}, {TokInt, "3"}, eof}},
		{"< then > is two tokens", "<>", []tok{{TokLt, "<"}, {TokGt, ">"}, eof}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := kinds(t, tt.src); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Tokenize(%q)\n got %v\nwant %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestTokenPositions(t *testing.T) {
	src := "SELECT a,\r\n  'x\ny' FROM\tt\n;"
	toks, err := Tokenize(src)
	if err != nil {
		t.Fatal(err)
	}
	type pos struct{ line, col int }
	want := []pos{
		{1, 1}, // SELECT
		{1, 8}, // a
		{1, 9}, // ,
		{2, 3}, // 'x\ny' starts on line 2 ("\r" counted on line 1)
		{3, 4}, // FROM: after the newline inside the string, "y' " is 3 chars
		{3, 9}, // t (tab counts as one column)
		{4, 1}, // ;
		{4, 2}, // EOF
	}
	if len(toks) != len(want) {
		t.Fatalf("%d tokens, want %d: %v", len(toks), len(want), toks)
	}
	for i, w := range want {
		if toks[i].Line != w.line || toks[i].Col != w.col {
			t.Errorf("token %d (%s) at %d:%d, want %d:%d", i, toks[i].describe(), toks[i].Line, toks[i].Col, w.line, w.col)
		}
	}
}

func TestColumnsCountCharactersNotBytes(t *testing.T) {
	toks, err := Tokenize("'日本' x")
	if err != nil {
		t.Fatal(err)
	}
	if toks[1].Col != 6 { // ' 日 本 ' space x  -> x is the 6th character
		t.Errorf("x at column %d, want 6", toks[1].Col)
	}
}

func TestTokenizeErrors(t *testing.T) {
	tests := []struct {
		name            string
		src             string
		line, col       int
		expected, found string
	}{
		{"unterminated string", "SELECT 'abc", 1, 8, "a closing ' for the string starting here", "end of input"},
		{"unterminated after doubled quote", "'it''", 1, 1, "a closing ' for the string starting here", "end of input"},
		{"unterminated on line 2", "SELECT *\nFROM t WHERE a = 'x", 2, 18, "a closing ' for the string starting here", "end of input"},
		{"bad character", "SELECT @", 1, 8, "a keyword, name, number, string or symbol", `character '@'`},
		{"double quote", `"abc"`, 1, 1, "a keyword, name, number, string or symbol", `character '"'`},
		{"lone bang", "a ! b", 1, 3, `"!="`, `"!"`},
		{"number glued to letters", "SELECT 12abc", 1, 8, "a number", `"12abc"`},
		{"non-ASCII identifier", "SELECT é", 1, 8, "a keyword, name, number, string or symbol", `character 'é'`},
		{"invalid UTF-8 outside a string", "a \xff", 1, 3, "a keyword, name, number, string or symbol", "byte 0xff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Tokenize(tt.src)
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("Tokenize(%q) error = %v, want *ParseError", tt.src, err)
			}
			if pe.Line != tt.line || pe.Col != tt.col || pe.Expected != tt.expected || pe.Found != tt.found {
				t.Errorf("got %d:%d expected %q found %q\nwant %d:%d expected %q found %q",
					pe.Line, pe.Col, pe.Expected, pe.Found, tt.line, tt.col, tt.expected, tt.found)
			}
		})
	}
}

func TestInvalidUTF8InsideStringIsKept(t *testing.T) {
	toks, err := Tokenize("'a\xffb'")
	if err != nil {
		t.Fatal(err)
	}
	if toks[0].Text != "a\xffb" {
		t.Errorf("string value %q, want %q", toks[0].Text, "a\xffb")
	}
}
