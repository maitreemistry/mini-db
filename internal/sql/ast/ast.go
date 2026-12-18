package ast

import (
	"strconv"
	"strings"
)

// Statement is one parsed SQL statement. The executor handles each kind
// with a type switch:
//
//	switch s := stmt.(type) {
//	case *ast.Select: ...
//	case *ast.Insert: ...
//	}
//
// String returns the statement as SQL that parses back to the same AST.
type Statement interface {
	String() string
	statementNode() // unexported: only this package's types are Statements
}

// Expr is an expression in a WHERE clause. String returns it with every
// operation in parentheses, so the tree's shape is visible:
// "a = 1 OR b = 2 AND c = 3" prints as "((a = 1) OR ((b = 2) AND (c = 3)))".
// Format prints it as ordinary SQL, with only the parentheses it needs.
type Expr interface {
	String() string
	exprNode()
}

// --- statements ---

// ColumnType is the declared type of a column.
type ColumnType int

const (
	TypeInt ColumnType = iota + 1
	TypeText
)

// DefaultTextSize is the size of a TEXT column declared without (n).
const DefaultTextSize = 255

// ColumnDef is one column in CREATE TABLE.
type ColumnDef struct {
	Name string
	Type ColumnType
	Size int64 // TEXT(n) size in bytes; 0 for INT. Checked by the executor.
}

// CreateTable is CREATE TABLE name (col type, ..., PRIMARY KEY (col)).
type CreateTable struct {
	Name       string
	Columns    []ColumnDef
	PrimaryKey string // "" if there was no PRIMARY KEY clause
}

// Insert is INSERT INTO table [(cols)] VALUES (values).
type Insert struct {
	Table   string
	Columns []string // nil when no column list was given
	Values  []*Literal
}

// Select is SELECT * | cols FROM table [WHERE expr].
type Select struct {
	Star    bool     // SELECT *
	Columns []string // the named columns when Star is false
	Table   string
	Where   Expr // nil when there is no WHERE
}

// Assignment is one col = value in UPDATE ... SET.
type Assignment struct {
	Column string
	Value  *Literal
}

// Update is UPDATE table SET col = literal, ... [WHERE expr].
type Update struct {
	Table string
	Set   []Assignment
	Where Expr
}

// Delete is DELETE FROM table [WHERE expr].
type Delete struct {
	Table string
	Where Expr
}

// CreateIndex is CREATE INDEX name ON table (column).
type CreateIndex struct {
	Name   string
	Table  string
	Column string
}

// Explain is EXPLAIN followed by a SELECT, UPDATE or DELETE: it shows how
// the statement would read the table, without running it.
type Explain struct {
	Stmt Statement // a *Select, *Update or *Delete
}

// DropTable is DROP TABLE name.
type DropTable struct {
	Name string
}

// Begin, Commit and Rollback are the transaction statements.
type (
	Begin    struct{}
	Commit   struct{}
	Rollback struct{}
)

func (*CreateTable) statementNode() {}
func (*Insert) statementNode()      {}
func (*Select) statementNode()      {}
func (*Update) statementNode()      {}
func (*Delete) statementNode()      {}
func (*DropTable) statementNode()   {}
func (*CreateIndex) statementNode() {}
func (*Explain) statementNode()     {}
func (*Begin) statementNode()       {}
func (*Commit) statementNode()      {}
func (*Rollback) statementNode()    {}

func (s *CreateTable) String() string {
	var parts []string
	for _, c := range s.Columns {
		if c.Type == TypeInt {
			parts = append(parts, c.Name+" INT")
		} else {
			parts = append(parts, c.Name+" TEXT("+strconv.FormatInt(c.Size, 10)+")")
		}
	}
	if s.PrimaryKey != "" {
		parts = append(parts, "PRIMARY KEY ("+s.PrimaryKey+")")
	}
	return "CREATE TABLE " + s.Name + " (" + strings.Join(parts, ", ") + ")"
}

func (s *Insert) String() string {
	var b strings.Builder
	b.WriteString("INSERT INTO " + s.Table)
	if s.Columns != nil {
		b.WriteString(" (" + strings.Join(s.Columns, ", ") + ")")
	}
	vals := make([]string, len(s.Values))
	for i, v := range s.Values {
		vals[i] = v.String()
	}
	b.WriteString(" VALUES (" + strings.Join(vals, ", ") + ")")
	return b.String()
}

func (s *Select) String() string {
	cols := "*"
	if !s.Star {
		cols = strings.Join(s.Columns, ", ")
	}
	return "SELECT " + cols + " FROM " + s.Table + whereString(s.Where)
}

func (s *Update) String() string {
	sets := make([]string, len(s.Set))
	for i, a := range s.Set {
		sets[i] = a.Column + " = " + a.Value.String()
	}
	return "UPDATE " + s.Table + " SET " + strings.Join(sets, ", ") + whereString(s.Where)
}

func (s *Delete) String() string    { return "DELETE FROM " + s.Table + whereString(s.Where) }
func (s *DropTable) String() string { return "DROP TABLE " + s.Name }
func (s *CreateIndex) String() string {
	return "CREATE INDEX " + s.Name + " ON " + s.Table + " (" + s.Column + ")"
}
func (s *Explain) String() string { return "EXPLAIN " + s.Stmt.String() }
func (*Begin) String() string     { return "BEGIN" }
func (*Commit) String() string    { return "COMMIT" }
func (*Rollback) String() string  { return "ROLLBACK" }

func whereString(e Expr) string {
	if e == nil {
		return ""
	}
	return " WHERE " + Format(e)
}

// --- expressions ---

// Op is a binary or unary operator.
type Op int

const (
	OpEq Op = iota + 1 // =
	OpNe               // !=
	OpLt               // <
	OpLe               // <=
	OpGt               // >
	OpGe               // >=
	OpAnd
	OpOr
	OpNot
)

var opText = map[Op]string{
	OpEq: "=", OpNe: "!=", OpLt: "<", OpLe: "<=", OpGt: ">", OpGe: ">=",
	OpAnd: "AND", OpOr: "OR", OpNot: "NOT",
}

func (o Op) String() string { return opText[o] }

// IsComparison reports whether o is one of = != < <= > >=.
func (o Op) IsComparison() bool { return o >= OpEq && o <= OpGe }

// BinaryExpr is Left Op Right, for a comparison, AND or OR.
type BinaryExpr struct {
	Op          Op
	Left, Right Expr
}

// UnaryExpr is Op X. The only unary operator is NOT: a minus sign before
// a number is part of the number (see Literal).
type UnaryExpr struct {
	Op Op
	X  Expr
}

// LiteralKind says which field of a Literal holds its value.
type LiteralKind int

const (
	LitInt LiteralKind = iota + 1
	LitText
)

// Literal is an integer or string constant. Integers are int64 here; the
// executor checks that they fit the int32 columns. A leading minus is part
// of the literal: -5 is Literal{Int: -5}, not an operator applied to 5.
type Literal struct {
	Kind LiteralKind
	Int  int64
	Text string
}

// ColumnRef names a column.
type ColumnRef struct {
	Name string
}

func (*BinaryExpr) exprNode() {}
func (*UnaryExpr) exprNode()  {}
func (*Literal) exprNode()    {}
func (*ColumnRef) exprNode()  {}

func (e *BinaryExpr) String() string {
	return "(" + e.Left.String() + " " + e.Op.String() + " " + e.Right.String() + ")"
}

func (e *UnaryExpr) String() string { return "(" + e.Op.String() + " " + e.X.String() + ")" }

func (e *Literal) String() string {
	if e.Kind == LitInt {
		return strconv.FormatInt(e.Int, 10)
	}
	return "'" + strings.ReplaceAll(e.Text, "'", "''") + "'"
}

func (e *ColumnRef) String() string { return e.Name }

// Precedence levels, lowest first: the order in which the parser's grammar
// rules nest.
const (
	precOr = iota + 1
	precAnd
	precNot
	precComparison
	precPrimary
)

// Format prints e as SQL with only the parentheses needed to keep its tree
// shape, so it parses back to the same tree. Statements print their WHERE
// with it.
//
// Why not String's full parentheses: a long AND chain parses with a loop,
// but fully parenthesized it would nest once per term and hit the parser's
// nesting limit. Format never nests deeper than the input it came from
// did, because each parenthesis it keeps was needed to write that tree.
func Format(e Expr) string {
	s, _ := format(e)
	return s
}

// format returns e's text and its precedence level.
func format(e Expr) (string, int) {
	switch e := e.(type) {
	case *BinaryExpr:
		switch e.Op {
		case OpOr:
			// Left-associative: a OR b OR c is (a OR b) OR c, so a left
			// operand at the same level needs no parentheses but a right
			// one does: a OR (b OR c) is a different tree.
			return operand(e.Left, precOr) + " OR " + operand(e.Right, precAnd), precOr
		case OpAnd:
			return operand(e.Left, precAnd) + " AND " + operand(e.Right, precNot), precAnd
		default:
			// Comparisons don't chain: both sides must be primaries.
			return operand(e.Left, precPrimary) + " " + e.Op.String() + " " + operand(e.Right, precPrimary), precComparison
		}
	case *UnaryExpr:
		return "NOT " + operand(e.X, precNot), precNot
	default:
		return e.String(), precPrimary
	}
}

// operand formats e, in parentheses if its level is below min.
func operand(e Expr, min int) string {
	s, prec := format(e)
	if prec < min {
		return "(" + s + ")"
	}
	return s
}
