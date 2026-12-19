package sql

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/sql/ast"
)

// AST shorthands for expected values.
func col(name string) *ast.ColumnRef { return &ast.ColumnRef{Name: name} }
func num(v int64) *ast.Literal       { return &ast.Literal{Kind: ast.LitInt, Int: v} }
func str(s string) *ast.Literal      { return &ast.Literal{Kind: ast.LitText, Text: s} }
func bin(op ast.Op, l, r ast.Expr) *ast.BinaryExpr {
	return &ast.BinaryExpr{Op: op, Left: l, Right: r}
}
func not(x ast.Expr) *ast.UnaryExpr { return &ast.UnaryExpr{Op: ast.OpNot, X: x} }

func mustParse(t *testing.T, src string) ast.Statement {
	t.Helper()
	stmt, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return stmt
}

var statementTests = []struct {
	name string
	src  string
	want ast.Statement
}{
	{"create index", "CREATE INDEX idx_email ON users (email)",
		&ast.CreateIndex{Name: "idx_email", Table: "users", Column: "email"}},
	{"create index, lower case and semicolon", "create index IX on T (Col);",
		&ast.CreateIndex{Name: "ix", Table: "t", Column: "col"}},
	{"explain select", "EXPLAIN SELECT name FROM users WHERE id = 5",
		&ast.Explain{Stmt: &ast.Select{Columns: []string{"name"}, Table: "users", Where: bin(ast.OpEq, col("id"), num(5))}}},
	{"explain update", "EXPLAIN UPDATE users SET name = 'x' WHERE email = 'a'",
		&ast.Explain{Stmt: &ast.Update{Table: "users", Set: []ast.Assignment{{Column: "name", Value: str("x")}}, Where: bin(ast.OpEq, col("email"), str("a"))}}},
	{"explain delete", "EXPLAIN DELETE FROM users",
		&ast.Explain{Stmt: &ast.Delete{Table: "users"}}},
	{"create table", "CREATE TABLE users (id INT, name TEXT(32), email TEXT, PRIMARY KEY (id))",
		&ast.CreateTable{Name: "users", PrimaryKey: "id", Columns: []ast.ColumnDef{
			{Name: "id", Type: ast.TypeInt},
			{Name: "name", Type: ast.TypeText, Size: 32},
			{Name: "email", Type: ast.TypeText, Size: 255}, // default size
		}}},
	{"create table, primary key first", "create table t (primary key (b), a text(1), b int);",
		&ast.CreateTable{Name: "t", PrimaryKey: "b", Columns: []ast.ColumnDef{
			{Name: "a", Type: ast.TypeText, Size: 1},
			{Name: "b", Type: ast.TypeInt},
		}}},
	{"create table without primary key (executor rejects it)", "CREATE TABLE t (a INT)",
		&ast.CreateTable{Name: "t", Columns: []ast.ColumnDef{{Name: "a", Type: ast.TypeInt}}}},
	{"insert with columns", "INSERT INTO users (id, name) VALUES (1, 'bob')",
		&ast.Insert{Table: "users", Columns: []string{"id", "name"}, Values: []*ast.Literal{num(1), str("bob")}}},
	{"insert without columns", "INSERT INTO users VALUES (-7, 'it''s', 0);",
		&ast.Insert{Table: "users", Values: []*ast.Literal{num(-7), str("it's"), num(0)}}},
	{"select star", "SELECT * FROM users",
		&ast.Select{Star: true, Table: "users"}},
	{"select columns where", "SELECT id, name FROM users WHERE id = 5",
		&ast.Select{Columns: []string{"id", "name"}, Table: "users", Where: bin(ast.OpEq, col("id"), num(5))}},
	{"select literal on the left", "SELECT * FROM t WHERE 3 < id",
		&ast.Select{Star: true, Table: "t", Where: bin(ast.OpLt, num(3), col("id"))}},
	{"update", "UPDATE users SET name = 'x', age = -1 WHERE id >= 10",
		&ast.Update{Table: "users",
			Set:   []ast.Assignment{{Column: "name", Value: str("x")}, {Column: "age", Value: num(-1)}},
			Where: bin(ast.OpGe, col("id"), num(10))}},
	{"update without where", "UPDATE t SET a = 1",
		&ast.Update{Table: "t", Set: []ast.Assignment{{Column: "a", Value: num(1)}}}},
	{"delete where", "DELETE FROM users WHERE name != 'bob'",
		&ast.Delete{Table: "users", Where: bin(ast.OpNe, col("name"), str("bob"))}},
	{"delete all", "DELETE FROM users;", &ast.Delete{Table: "users"}},
	{"drop table", "DROP TABLE users", &ast.DropTable{Name: "users"}},
	{"begin", "BEGIN", &ast.Begin{}},
	{"commit", "commit;", &ast.Commit{}},
	{"rollback", "Rollback", &ast.Rollback{}},
	{"all comparison operators", "SELECT * FROM t WHERE a = 1 OR a != 2 OR a < 3 OR a <= 4 OR a > 5 OR a >= 6",
		&ast.Select{Star: true, Table: "t", Where: bin(ast.OpOr, bin(ast.OpOr, bin(ast.OpOr, bin(ast.OpOr, bin(ast.OpOr,
			bin(ast.OpEq, col("a"), num(1)),
			bin(ast.OpNe, col("a"), num(2))),
			bin(ast.OpLt, col("a"), num(3))),
			bin(ast.OpLe, col("a"), num(4))),
			bin(ast.OpGt, col("a"), num(5))),
			bin(ast.OpGe, col("a"), num(6)))}},
	{"multi-line with CRLF", "SELECT *\r\n  FROM t\r\n  WHERE a = 1;\r\n",
		&ast.Select{Star: true, Table: "t", Where: bin(ast.OpEq, col("a"), num(1))}},
}

// One test per statement type, checking the exact AST.
func TestParseStatements(t *testing.T) {

	for _, tt := range statementTests {
		t.Run(tt.name, func(t *testing.T) {
			got := mustParse(t, tt.src)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse(%q)\n got %s\nwant %s", tt.src, got, tt.want)
			}
		})
	}
}

// whereOf parses "SELECT * FROM t WHERE <cond>" and returns the WHERE
// expression printed with full parentheses.
func whereOf(t *testing.T, cond string) string {
	t.Helper()
	src := "SELECT * FROM t WHERE " + cond
	return mustParse(t, src).(*ast.Select).Where.String()
}

var precedenceTests = []struct{ cond, want string }{
	// The two cases from the plan.
	{"a = 1 OR b = 2 AND c = 3", "((a = 1) OR ((b = 2) AND (c = 3)))"},
	{"NOT a = 1 AND b = 2", "((NOT (a = 1)) AND (b = 2))"},
	// AND before OR on either side.
	{"a = 1 AND b = 2 OR c = 3", "(((a = 1) AND (b = 2)) OR (c = 3))"},
	// Left-associative chains.
	{"a = 1 OR b = 2 OR c = 3", "(((a = 1) OR (b = 2)) OR (c = 3))"},
	{"a = 1 AND b = 2 AND c = 3", "(((a = 1) AND (b = 2)) AND (c = 3))"},
	// Parentheses override precedence.
	{"(a = 1 OR b = 2) AND c = 3", "(((a = 1) OR (b = 2)) AND (c = 3))"},
	{"NOT (a = 1 AND b = 2)", "(NOT ((a = 1) AND (b = 2)))"},
	// NOT is looser than comparison, tighter than AND/OR.
	{"NOT a = 1 OR b = 2", "((NOT (a = 1)) OR (b = 2))"},
	{"NOT NOT a = 1", "(NOT (NOT (a = 1)))"},
	{"a = 1 AND NOT b = 2", "((a = 1) AND (NOT (b = 2)))"},
	// Redundant parentheses vanish from the tree.
	{"((a = 1))", "(a = 1)"},
	// A bare column or literal is an expression (the executor rejects a
	// non-boolean WHERE; the parser doesn't).
	{"a", "a"},
	{"1 AND a", "(1 AND a)"},
}

func TestPrecedence(t *testing.T) {

	for _, tt := range precedenceTests {
		t.Run(tt.cond, func(t *testing.T) {
			if got := whereOf(t, tt.cond); got != tt.want {
				t.Errorf("WHERE %s\n got %s\nwant %s", tt.cond, got, tt.want)
			}
		})
	}
	// The exact tree for the first case, not just its printed form.
	got := mustParse(t, "SELECT * FROM t WHERE a = 1 OR b = 2 AND c = 3").(*ast.Select).Where
	want := bin(ast.OpOr,
		bin(ast.OpEq, col("a"), num(1)),
		bin(ast.OpAnd, bin(ast.OpEq, col("b"), num(2)), bin(ast.OpEq, col("c"), num(3))))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tree = %s, want %s", got, want)
	}
}

var literalTests = []struct {
	name string
	lit  string
	want *ast.Literal
}{
	{"string keeps its case", "'Hello World'", str("Hello World")},
	{"doubled quote", "'it''s'", str("it's")},
	{"only a quote", "''''", str("'")},
	{"empty string", "''", str("")},
	{"keywords inside a string", "'SELECT * FROM t'", str("SELECT * FROM t")},
	{"negative number is a literal", "-5", num(-5)},
	{"minus with a space", "- 5", num(-5)},
	{"zero", "0", num(0)},
	{"minus zero", "-0", num(0)},
	{"leading zeros", "007", num(7)},
	{"max int64", "9223372036854775807", num(math.MaxInt64)},
	{"min int64", "-9223372036854775808", num(math.MinInt64)},
	{"beyond int32 is fine here", "3000000000", num(3000000000)},
}

func TestCaseAndLiterals(t *testing.T) {
	// Keywords and identifiers are case-insensitive...
	a := mustParse(t, "select NAME from USERS where ID = 1")
	b := mustParse(t, "SELECT name FROM users WHERE id = 1")
	if !reflect.DeepEqual(a, b) {
		t.Errorf("case changed the AST:\n%s\n%s", a, b)
	}

	for _, tt := range literalTests {
		t.Run(tt.name, func(t *testing.T) {
			src := "INSERT INTO t VALUES (" + tt.lit + ")"
			got := mustParse(t, src).(*ast.Insert).Values[0]
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s parsed as %#v, want %#v", tt.lit, got, tt.want)
			}
		})
	}
	// -5 in a WHERE is a literal too, not an operator.
	if got := whereOf(t, "a > -5"); got != "(a > -5)" {
		t.Errorf("a > -5 parsed as %s", got)
	}
	where := mustParse(t, "SELECT * FROM t WHERE a > -5").(*ast.Select).Where.(*ast.BinaryExpr)
	if !reflect.DeepEqual(where.Right, num(-5)) {
		t.Errorf("right side = %#v, want literal -5", where.Right)
	}
}

var errorTests = []struct {
	name      string
	src       string
	line, col int
	expected  string
	found     string
}{
	{"missing FROM", "SELECT * users", 1, 10, "FROM", `identifier "users"`},
	{"misspelled FROM", "SELECT id FORM users", 1, 11, "FROM", `identifier "form"`},
	{"unterminated string", "SELECT * FROM t WHERE name = 'bob", 1, 30, "a closing ' for the string starting here", "end of input"},
	{"missing )", "INSERT INTO t VALUES (1, 'a'", 1, 29, `"," or ")"`, "end of input"},
	{"missing ) in WHERE", "SELECT * FROM t WHERE (a = 1", 1, 29, `")"`, "end of input"},
	{"bad token", "SELECT * FROM t WHERE a = $1", 1, 27, "a keyword, name, number, string or symbol", `character '$'`},
	{"chained comparison", "SELECT * FROM t WHERE a = 1 = 2", 1, 29,
		"AND, OR or the end of the condition (comparisons can't be chained)", `"="`},
	{"chained, different ops", "SELECT * FROM t WHERE 1 < a <= 5", 1, 29,
		"AND, OR or the end of the condition (comparisons can't be chained)", `"<="`},
	{"empty input", "", 1, 1, "a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK)", "end of input"},
	{"only a semicolon", ";", 1, 1, "a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK)", `";"`},
	{"unknown statement", "SHOW TABLES", 1, 1, "a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK)", `identifier "show"`},
	{"CREATE without TABLE or INDEX", "CREATE VIEW v", 1, 8, "TABLE or INDEX", `identifier "view"`},
	{"index without ON", "CREATE INDEX ix users (email)", 1, 17, "ON", `identifier "users"`},
	{"index without a name", "CREATE INDEX ON users (email)", 1, 14, "an index name", "keyword ON"},
	{"index on two columns", "CREATE INDEX ix ON users (a, b)", 1, 28, `")"`, `","`},
	{"index without parentheses", "CREATE INDEX ix ON users email", 1, 26, `"("`, `identifier "email"`},
	{"explain an insert", "EXPLAIN INSERT INTO t VALUES (1)", 1, 9, "SELECT, UPDATE or DELETE after EXPLAIN", "keyword INSERT"},
	{"explain alone", "EXPLAIN", 1, 8, "SELECT, UPDATE or DELETE after EXPLAIN", "end of input"},
	{"explain twice", "EXPLAIN EXPLAIN SELECT * FROM t", 1, 9, "SELECT, UPDATE or DELETE after EXPLAIN", "keyword EXPLAIN"},
	{"error inside an explained statement", "EXPLAIN SELECT * FORM t", 1, 18, "FROM", `identifier "form"`},
	{"trailing garbage", "SELECT * FROM t extra", 1, 17, "the end of the statement", `identifier "extra"`},
	{"two statements", "BEGIN; COMMIT", 1, 8, "the end of the statement", "keyword COMMIT"},
	{"keyword as a table name", "SELECT * FROM select", 1, 15, "a table name", "keyword SELECT"},
	{"keyword as a column name", "CREATE TABLE t (key INT)", 1, 17, "a column name or PRIMARY KEY", "keyword KEY"},
	{"missing WHERE condition", "DELETE FROM t WHERE", 1, 20, `an expression (a column, a value or "(")`, "end of input"},
	{"dangling AND", "SELECT * FROM t WHERE a = 1 AND", 1, 32, `an expression (a column, a value or "(")`, "end of input"},
	{"missing column type", "CREATE TABLE t (a, b INT)", 1, 18, "a column type (INT or TEXT)", `","`},
	{"unknown column type", "CREATE TABLE t (a VARCHAR)", 1, 19, "a column type (INT or TEXT)", `identifier "varchar"`},
	{"TEXT size not a number", "CREATE TABLE t (a TEXT(n))", 1, 24, "a TEXT size", `identifier "n"`},
	{"empty column list", "CREATE TABLE t ()", 1, 17, "a column name or PRIMARY KEY", `")"`},
	{"two primary keys", "CREATE TABLE t (a INT, PRIMARY KEY (a), PRIMARY KEY (a))", 1, 41, "only one PRIMARY KEY clause", "a second PRIMARY KEY"},
	{"expression in VALUES", "INSERT INTO t VALUES (a)", 1, 23, "a value (a number or a 'string')", `identifier "a"`},
	{"expression in SET", "UPDATE t SET a = b", 1, 18, "a value (a number or a 'string')", `identifier "b"`},
	{"minus before a column", "SELECT * FROM t WHERE a = -b", 1, 28, `a number after "-"`, `identifier "b"`},
	{"double minus", "INSERT INTO t VALUES (--5)", 1, 24, `a number after "-"`, `"-"`},
	{"integer too big", "INSERT INTO t VALUES (9223372036854775808)", 1, 23, "an integer that fits in 64 bits", "integer 9223372036854775808"},
	{"negative too big", "INSERT INTO t VALUES (-9223372036854775809)", 1, 23, "an integer that fits in 64 bits", "integer -9223372036854775809"},
	{"TEXT size too big", "CREATE TABLE t (a TEXT(99999999999999999999))", 1, 24, "an integer that fits in 64 bits", "integer 99999999999999999999"},
	{"select without columns", "SELECT FROM t", 1, 8, `a column name or "*"`, "keyword FROM"},
	{"trailing comma", "SELECT a, FROM t", 1, 11, `a column name or "*"`, "keyword FROM"},
	{"error on line 3", "SELECT *\nFROM t\nWHERE a = = 1", 3, 11, `an expression (a column, a value or "(")`, `"="`},
	{"column counts characters", "SELECT * FROM t WHERE a = 'é' b", 1, 31, "the end of the statement", `identifier "b"`},
}

func TestParseErrors(t *testing.T) {

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			stmt, err := Parse(tt.src)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded: %s", tt.src, stmt)
			}
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("error %v (%T) is not a *ParseError", err, err)
			}
			if stmt != nil {
				t.Errorf("Parse returned a statement along with the error")
			}
			if pe.Line != tt.line || pe.Col != tt.col || pe.Expected != tt.expected || pe.Found != tt.found {
				t.Errorf("Parse(%q)\n got %d:%d expected %q found %q\nwant %d:%d expected %q found %q",
					tt.src, pe.Line, pe.Col, pe.Expected, pe.Found, tt.line, tt.col, tt.expected, tt.found)
			}
		})
	}
}

func TestParseErrorMessage(t *testing.T) {
	_, err := Parse("SELECT id FORM users")
	want := `line 1, column 11: expected FROM, found identifier "form"`
	if err == nil || err.Error() != want {
		t.Errorf("message = %v\nwant      %s", err, want)
	}
}

func TestNestingLimit(t *testing.T) {
	ok := "SELECT * FROM t WHERE " + strings.Repeat("(", maxDepth) + "a = 1" + strings.Repeat(")", maxDepth)
	if _, err := Parse(ok); err != nil {
		t.Errorf("%d levels of parentheses: %v", maxDepth, err)
	}
	for name, src := range map[string]string{
		"parentheses": "SELECT * FROM t WHERE " + strings.Repeat("(", maxDepth+1) + "a = 1" + strings.Repeat(")", maxDepth+1),
		"NOTs":        "SELECT * FROM t WHERE " + strings.Repeat("NOT ", maxDepth+1) + "a = 1",
	} {
		var pe *ParseError
		if _, err := Parse(src); !errors.As(err, &pe) || !strings.Contains(pe.Expected, "levels of nesting") {
			t.Errorf("%s nested %d deep: %v, want a nesting ParseError", name, maxDepth+1, err)
		}
	}
}

// String must print SQL that parses back to the same AST. The fuzz test
// checks the same property on random input.
func TestStringRoundTrip(t *testing.T) {
	srcs := validStatements()
	if len(srcs) < 40 {
		t.Fatalf("only %d statements to check", len(srcs))
	}
	for _, src := range srcs {
		stmt := mustParse(t, src)
		again, err := Parse(stmt.String())
		if err != nil {
			t.Errorf("reparse of %q (printed %q): %v", src, stmt.String(), err)
			continue
		}
		if !reflect.DeepEqual(stmt, again) {
			t.Errorf("round trip of %q changed the AST:\n%s\n%s", src, stmt, again)
		}
	}
}

// validStatements returns every statement the tests parse successfully,
// built from the package-level tables so it doesn't depend on which tests
// have run. The round-trip and fuzz tests use it.
func validStatements() []string {
	var out []string
	for _, tt := range statementTests {
		out = append(out, tt.src)
	}
	for _, tt := range precedenceTests {
		out = append(out, "SELECT * FROM t WHERE "+tt.cond)
	}
	for _, tt := range literalTests {
		out = append(out, "INSERT INTO t VALUES ("+tt.lit+")")
	}
	return append(out, "select NAME from USERS where ID = 1", "SELECT * FROM t WHERE a > -5")
}

func invalidStatements() []string {
	var out []string
	for _, tt := range errorTests {
		out = append(out, tt.src)
	}
	return out
}

// A long AND chain parses with a loop, not recursion, so it is under the
// nesting limit however long it is. Its printed form must parse too.
func TestLongChainRoundTrip(t *testing.T) {
	for _, op := range []string{" AND ", " OR "} {
		src := "SELECT * FROM t WHERE " + strings.Repeat("a = 1"+op, maxDepth+50) + "a = 1"
		stmt := mustParse(t, src)
		again, err := Parse(stmt.String())
		if err != nil {
			t.Fatalf("%s chain of %d terms: printed form doesn't parse: %v", strings.TrimSpace(op), maxDepth+51, err)
		}
		if !reflect.DeepEqual(stmt, again) {
			t.Fatalf("%s chain: round trip changed the AST", strings.TrimSpace(op))
		}
	}
}

func TestFormatMinimalParentheses(t *testing.T) {
	tests := []struct{ cond, want string }{
		{"a = 1 OR b = 2 AND c = 3", "a = 1 OR b = 2 AND c = 3"},
		{"(a = 1 OR b = 2) AND c = 3", "(a = 1 OR b = 2) AND c = 3"},
		{"a = 1 OR (b = 2 OR c = 3)", "a = 1 OR (b = 2 OR c = 3)"},
		{"(a = 1 OR b = 2) OR c = 3", "a = 1 OR b = 2 OR c = 3"},
		{"a = 1 AND (b = 2 AND c = 3)", "a = 1 AND (b = 2 AND c = 3)"},
		{"NOT a = 1 AND b = 2", "NOT a = 1 AND b = 2"},
		{"NOT (a = 1 AND b = 2)", "NOT (a = 1 AND b = 2)"},
		{"a = 1 AND NOT b = 2", "a = 1 AND NOT b = 2"},
		{"NOT NOT a", "NOT NOT a"},
		{"((a = (1)))", "a = 1"},
		{"(a = 1) = 2", "(a = 1) = 2"},
		{"a = (b = 1)", "a = (b = 1)"},
		{"a > -5", "a > -5"},
		{"(NOT a) = 1", "(NOT a) = 1"},
	}
	for _, tt := range tests {
		t.Run(tt.cond, func(t *testing.T) {
			where := mustParse(t, "SELECT * FROM t WHERE "+tt.cond).(*ast.Select).Where
			got := ast.Format(where)
			if got != tt.want {
				t.Errorf("Format = %q, want %q", got, tt.want)
			}
			again := mustParse(t, "SELECT * FROM t WHERE "+got).(*ast.Select).Where
			if !reflect.DeepEqual(where, again) {
				t.Errorf("%q reparses to a different tree: %s vs %s", got, where, again)
			}
		})
	}
}
