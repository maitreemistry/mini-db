package sql

import (
	"strconv"

	"minidb/internal/sql/ast"
)

// maxDepth limits how deeply parentheses and NOTs may nest. Each level is
// a recursive call, so without a limit an input like "((((...." could use
// unbounded stack. No real query comes close.
const maxDepth = 1000

// parser is a recursive-descent parser: one method per grammar rule, each
// consuming the tokens of its rule and calling the methods of the rules
// inside it. The tokens always end with TokEOF, so peek never runs out.
type parser struct {
	toks  []Token
	pos   int
	depth int
}

// Parse parses one SQL statement, with an optional trailing semicolon.
// Errors are always *ParseError.
//
// Grammar (keywords in upper case, [x] optional, {x} repeated):
//
//	statement  = create | insert | select | update | delete | drop
//	           | BEGIN | COMMIT | ROLLBACK
//	create     = CREATE TABLE name "(" element {"," element} ")"
//	element    = PRIMARY KEY "(" name ")" | name (INT | TEXT ["(" int ")"])
//	insert     = INSERT INTO name ["(" name {"," name} ")"]
//	             VALUES "(" literal {"," literal} ")"
//	select     = SELECT ("*" | name {"," name}) FROM name [WHERE expr]
//	update     = UPDATE name SET name "=" literal {"," name "=" literal} [WHERE expr]
//	delete     = DELETE FROM name [WHERE expr]
//	drop       = DROP TABLE name
//
//	expr       = and {OR and}                        lowest precedence
//	and        = not {AND not}
//	not        = NOT not | comparison
//	comparison = primary [("="|"!="|"<"|"<="|">"|">=") primary]   no chaining
//	primary    = name | literal | "(" expr ")"       highest precedence
//	literal    = int | "-" int | string
func Parse(src string) (ast.Statement, error) {
	toks, err := Tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	stmt, err := p.statement()
	if err != nil {
		return nil, err
	}
	p.accept(TokSemicolon)
	if tok := p.peek(); tok.Kind != TokEOF {
		return nil, p.errorAt(tok, "the end of the statement")
	}
	return stmt, nil
}

// --- token helpers ---

func (p *parser) peek() Token { return p.toks[p.pos] }

func (p *parser) advance() Token {
	tok := p.toks[p.pos]
	if tok.Kind != TokEOF { // stay on EOF forever
		p.pos++
	}
	return tok
}

func (p *parser) errorAt(tok Token, expected string) *ParseError {
	return &ParseError{Line: tok.Line, Col: tok.Col, Expected: expected, Found: tok.describe()}
}

// accept consumes the next token if it has the given kind.
func (p *parser) accept(kind TokenKind) bool {
	if p.peek().Kind == kind {
		p.advance()
		return true
	}
	return false
}

func (p *parser) isKeyword(kw string) bool {
	tok := p.peek()
	return tok.Kind == TokKeyword && tok.Text == kw
}

func (p *parser) acceptKeyword(kw string) bool {
	if p.isKeyword(kw) {
		p.advance()
		return true
	}
	return false
}

func (p *parser) expectKeyword(kw string) error {
	if !p.acceptKeyword(kw) {
		return p.errorAt(p.peek(), kw)
	}
	return nil
}

// expect consumes a token of the given kind; what names it in the error.
func (p *parser) expect(kind TokenKind, what string) (Token, error) {
	tok := p.peek()
	if tok.Kind != kind {
		return tok, p.errorAt(tok, what)
	}
	return p.advance(), nil
}

// name reads an identifier; what says which kind ("a table name").
func (p *parser) name(what string) (string, error) {
	tok, err := p.expect(TokIdent, what)
	return tok.Text, err
}

// nameList reads name {"," name}.
func (p *parser) nameList(what string) ([]string, error) {
	var names []string
	for {
		n, err := p.name(what)
		if err != nil {
			return nil, err
		}
		names = append(names, n)
		if !p.accept(TokComma) {
			return names, nil
		}
	}
}

// --- statements ---

func (p *parser) statement() (ast.Statement, error) {
	tok := p.peek()
	if tok.Kind == TokKeyword {
		switch tok.Text {
		case "CREATE":
			p.advance()
			if p.isKeyword("INDEX") {
				return p.createIndex()
			}
			return p.createTable()
		case "EXPLAIN":
			return p.explain()
		case "INSERT":
			return p.insert()
		case "SELECT":
			return p.selectStmt()
		case "UPDATE":
			return p.update()
		case "DELETE":
			return p.delete()
		case "DROP":
			return p.dropTable()
		case "BEGIN":
			p.advance()
			return &ast.Begin{}, nil
		case "COMMIT":
			p.advance()
			return &ast.Commit{}, nil
		case "ROLLBACK":
			p.advance()
			return &ast.Rollback{}, nil
		}
	}
	return nil, p.errorAt(tok, "a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK)")
}

// explain parses EXPLAIN <SELECT | UPDATE | DELETE>. Only statements that
// read rows through a plan can be explained.
func (p *parser) explain() (*ast.Explain, error) {
	p.advance() // EXPLAIN
	var stmt ast.Statement
	var err error
	switch {
	case p.isKeyword("SELECT"):
		stmt, err = p.selectStmt()
	case p.isKeyword("UPDATE"):
		stmt, err = p.update()
	case p.isKeyword("DELETE"):
		stmt, err = p.delete()
	default:
		return nil, p.errorAt(p.peek(), "SELECT, UPDATE or DELETE after EXPLAIN")
	}
	if err != nil {
		return nil, err
	}
	return &ast.Explain{Stmt: stmt}, nil
}

// createIndex parses INDEX name ON table (column); CREATE is consumed.
func (p *parser) createIndex() (*ast.CreateIndex, error) {
	p.advance() // INDEX
	name, err := p.name("an index name")
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	table, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokLParen, `"("`); err != nil {
		return nil, err
	}
	column, err := p.name("a column name")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(TokRParen, `")"`); err != nil {
		return nil, err
	}
	return &ast.CreateIndex{Name: name, Table: table, Column: column}, nil
}

// createTable parses TABLE name (...); CREATE is consumed.
func (p *parser) createTable() (*ast.CreateTable, error) {
	if !p.acceptKeyword("TABLE") {
		return nil, p.errorAt(p.peek(), "TABLE or INDEX")
	}
	name, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	stmt := &ast.CreateTable{Name: name}
	if _, err := p.expect(TokLParen, `"("`); err != nil {
		return nil, err
	}
	for {
		if p.isKeyword("PRIMARY") {
			pkTok := p.advance()
			if stmt.PrimaryKey != "" {
				return nil, &ParseError{Line: pkTok.Line, Col: pkTok.Col,
					Expected: "only one PRIMARY KEY clause", Found: "a second PRIMARY KEY"}
			}
			if err := p.expectKeyword("KEY"); err != nil {
				return nil, err
			}
			if _, err := p.expect(TokLParen, `"("`); err != nil {
				return nil, err
			}
			if stmt.PrimaryKey, err = p.name("a column name"); err != nil {
				return nil, err
			}
			if _, err := p.expect(TokRParen, `")"`); err != nil {
				return nil, err
			}
		} else {
			col, err := p.columnDef()
			if err != nil {
				return nil, err
			}
			stmt.Columns = append(stmt.Columns, col)
		}
		if !p.accept(TokComma) {
			break
		}
	}
	if _, err := p.expect(TokRParen, `"," or ")"`); err != nil {
		return nil, err
	}
	return stmt, nil
}

func (p *parser) columnDef() (ast.ColumnDef, error) {
	name, err := p.name("a column name or PRIMARY KEY")
	if err != nil {
		return ast.ColumnDef{}, err
	}
	switch {
	case p.acceptKeyword("INT"):
		return ast.ColumnDef{Name: name, Type: ast.TypeInt}, nil
	case p.acceptKeyword("TEXT"):
		col := ast.ColumnDef{Name: name, Type: ast.TypeText, Size: ast.DefaultTextSize}
		if p.accept(TokLParen) {
			tok, err := p.expect(TokInt, "a TEXT size")
			if err != nil {
				return col, err
			}
			if col.Size, err = p.parseInt(tok, "", tok); err != nil {
				return col, err
			}
			if _, err := p.expect(TokRParen, `")"`); err != nil {
				return col, err
			}
		}
		return col, nil
	}
	return ast.ColumnDef{}, p.errorAt(p.peek(), "a column type (INT or TEXT)")
}

func (p *parser) insert() (*ast.Insert, error) {
	p.advance() // INSERT
	if err := p.expectKeyword("INTO"); err != nil {
		return nil, err
	}
	table, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	stmt := &ast.Insert{Table: table}
	if p.accept(TokLParen) {
		if stmt.Columns, err = p.nameList("a column name"); err != nil {
			return nil, err
		}
		if _, err := p.expect(TokRParen, `"," or ")"`); err != nil {
			return nil, err
		}
	}
	if err := p.expectKeyword("VALUES"); err != nil {
		return nil, err
	}
	if _, err := p.expect(TokLParen, `"("`); err != nil {
		return nil, err
	}
	for {
		lit, err := p.literal()
		if err != nil {
			return nil, err
		}
		stmt.Values = append(stmt.Values, lit)
		if !p.accept(TokComma) {
			break
		}
	}
	if _, err := p.expect(TokRParen, `"," or ")"`); err != nil {
		return nil, err
	}
	return stmt, nil
}

func (p *parser) selectStmt() (*ast.Select, error) {
	p.advance() // SELECT
	stmt := &ast.Select{}
	if p.accept(TokStar) {
		stmt.Star = true
	} else {
		var err error
		if stmt.Columns, err = p.nameList(`a column name or "*"`); err != nil {
			return nil, err
		}
	}
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	var err error
	if stmt.Table, err = p.name("a table name"); err != nil {
		return nil, err
	}
	stmt.Where, err = p.optionalWhere()
	return stmt, err
}

func (p *parser) update() (*ast.Update, error) {
	p.advance() // UPDATE
	table, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	stmt := &ast.Update{Table: table}
	if err := p.expectKeyword("SET"); err != nil {
		return nil, err
	}
	for {
		col, err := p.name("a column name")
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokEq, `"="`); err != nil {
			return nil, err
		}
		val, err := p.literal()
		if err != nil {
			return nil, err
		}
		stmt.Set = append(stmt.Set, ast.Assignment{Column: col, Value: val})
		if !p.accept(TokComma) {
			break
		}
	}
	stmt.Where, err = p.optionalWhere()
	return stmt, err
}

func (p *parser) delete() (*ast.Delete, error) {
	p.advance() // DELETE
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	table, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	stmt := &ast.Delete{Table: table}
	stmt.Where, err = p.optionalWhere()
	return stmt, err
}

func (p *parser) dropTable() (*ast.DropTable, error) {
	p.advance() // DROP
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	name, err := p.name("a table name")
	if err != nil {
		return nil, err
	}
	return &ast.DropTable{Name: name}, nil
}

func (p *parser) optionalWhere() (ast.Expr, error) {
	if !p.acceptKeyword("WHERE") {
		return nil, nil
	}
	return p.expr()
}

// --- literals ---

// literal reads an integer, a minus sign followed by an integer, or a
// string.
func (p *parser) literal() (*ast.Literal, error) {
	tok := p.peek()
	switch tok.Kind {
	case TokString:
		p.advance()
		return &ast.Literal{Kind: ast.LitText, Text: tok.Text}, nil
	case TokInt:
		p.advance()
		v, err := p.parseInt(tok, "", tok)
		return &ast.Literal{Kind: ast.LitInt, Int: v}, err
	case TokMinus:
		p.advance()
		digits, err := p.expect(TokInt, `a number after "-"`)
		if err != nil {
			return nil, err
		}
		// Parse sign and digits together: -9223372036854775808 fits in an
		// int64 but 9223372036854775808 alone doesn't. Errors point at the
		// minus sign, where the number starts.
		v, err := p.parseInt(digits, "-", tok)
		return &ast.Literal{Kind: ast.LitInt, Int: v}, err
	}
	return nil, p.errorAt(tok, "a value (a number or a 'string')")
}

// parseInt converts the digits of an integer token, with an optional sign
// prefix, to int64; errors are reported at the position of token at. A
// number too big for 64 bits is a parse error; the int32 check for column
// values happens later, in the executor.
func (p *parser) parseInt(digits Token, sign string, at Token) (int64, error) {
	v, err := strconv.ParseInt(sign+digits.Text, 10, 64)
	if err != nil {
		return 0, &ParseError{Line: at.Line, Col: at.Col,
			Expected: "an integer that fits in 64 bits", Found: "integer " + sign + digits.Text}
	}
	return v, nil
}

// --- expressions, lowest precedence first ---
//
// Each level parses the next-higher level for its operands, so operators
// on higher levels group first: in "a OR b AND c", or() asks and() for an
// operand, and and() takes "b AND c" as a whole before or() sees it.

func (p *parser) expr() (ast.Expr, error) {
	return p.or()
}

// or = and {OR and}. The loop makes OR left-associative:
// a OR b OR c is (a OR b) OR c.
func (p *parser) or() (ast.Expr, error) {
	left, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.acceptKeyword("OR") {
		right, err := p.and()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: ast.OpOr, Left: left, Right: right}
	}
	return left, nil
}

// and = not {AND not}
func (p *parser) and() (ast.Expr, error) {
	left, err := p.not()
	if err != nil {
		return nil, err
	}
	for p.acceptKeyword("AND") {
		right, err := p.not()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Op: ast.OpAnd, Left: left, Right: right}
	}
	return left, nil
}

// not = NOT not | comparison. NOT binds tighter than AND but looser than
// a comparison, so NOT a = 1 AND b = 2 is (NOT (a = 1)) AND (b = 2).
func (p *parser) not() (ast.Expr, error) {
	tok := p.peek()
	if !p.acceptKeyword("NOT") {
		return p.comparison()
	}
	if err := p.enter(tok); err != nil {
		return nil, err
	}
	defer p.leave()
	x, err := p.not()
	if err != nil {
		return nil, err
	}
	return &ast.UnaryExpr{Op: ast.OpNot, X: x}, nil
}

var comparisonOps = map[TokenKind]ast.Op{
	TokEq: ast.OpEq, TokNe: ast.OpNe, TokLt: ast.OpLt,
	TokLe: ast.OpLe, TokGt: ast.OpGt, TokGe: ast.OpGe,
}

// comparison = primary [op primary]. At most one operator: a = 1 = 2 is an
// error rather than (a = 1) = 2, which would compare a boolean with an int.
func (p *parser) comparison() (ast.Expr, error) {
	left, err := p.primary()
	if err != nil {
		return nil, err
	}
	op, ok := comparisonOps[p.peek().Kind]
	if !ok {
		return left, nil
	}
	p.advance()
	right, err := p.primary()
	if err != nil {
		return nil, err
	}
	if tok := p.peek(); comparisonOps[tok.Kind] != 0 {
		return nil, p.errorAt(tok, "AND, OR or the end of the condition (comparisons can't be chained)")
	}
	return &ast.BinaryExpr{Op: op, Left: left, Right: right}, nil
}

// primary = name | literal | "(" expr ")"
func (p *parser) primary() (ast.Expr, error) {
	tok := p.peek()
	switch tok.Kind {
	case TokIdent:
		p.advance()
		return &ast.ColumnRef{Name: tok.Text}, nil
	case TokInt, TokMinus, TokString:
		return p.literal()
	case TokLParen:
		p.advance()
		if err := p.enter(tok); err != nil {
			return nil, err
		}
		defer p.leave()
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(TokRParen, `")"`); err != nil {
			return nil, err
		}
		return e, nil
	}
	return nil, p.errorAt(tok, "an expression (a column, a value or \"(\")")
}

// enter and leave track nesting depth around a recursive call.
func (p *parser) enter(tok Token) error {
	p.depth++
	if p.depth > maxDepth {
		return &ParseError{Line: tok.Line, Col: tok.Col,
			Expected: "at most " + strconv.Itoa(maxDepth) + " levels of nesting", Found: "deeper nesting"}
	}
	return nil
}

func (p *parser) leave() { p.depth-- }
