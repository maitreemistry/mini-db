package exec

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"strings"

	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
)

// Errors found while checking a statement, before any row is read.
var (
	ErrIntOutOfRange = errors.New("integer out of range")
	ErrNotBoolean    = errors.New("not a boolean condition")
	ErrUnknownColumn = errors.New("no such column")
)

// exprType is the type of an expression: a column type, or boolean for
// comparisons and AND/OR/NOT.
type exprType int

const (
	typeInt exprType = iota + 1
	typeText
	typeBool
)

func (t exprType) String() string {
	switch t {
	case typeInt:
		return "INT"
	case typeText:
		return "TEXT"
	}
	return "boolean"
}

// compiled is a type-checked expression turned into a Go function: value
// for INT and TEXT expressions, cond for boolean ones. Compiling once per
// statement means evaluating a row is just function calls, with column
// names already resolved to positions.
type compiled struct {
	typ   exprType
	value func(Row) Value
	cond  func(Row) bool
}

// checkIntLiteral rejects an integer literal that doesn't fit int32. Every
// column is int32 and every key is built from an int32, so a literal
// outside that range can never be stored or compared correctly as a key.
func checkIntLiteral(lit *ast.Literal) error {
	if lit.Kind == ast.LitInt && (lit.Int < math.MinInt32 || lit.Int > math.MaxInt32) {
		return fmt.Errorf("%w: %d", ErrIntOutOfRange, lit.Int)
	}
	return nil
}

// compileWhere type-checks a WHERE clause and compiles it. It must be
// boolean: WHERE id, WHERE 1 or WHERE a AND 2 are errors. A nil WHERE
// matches every row.
func compileWhere(s *catalog.TableSchema, where ast.Expr) (func(Row) bool, error) {
	if where == nil {
		return func(Row) bool { return true }, nil
	}
	c, err := compileExpr(s, where)
	if err != nil {
		return nil, err
	}
	if c.typ != typeBool {
		return nil, fmt.Errorf("%w: WHERE %s is %s", ErrNotBoolean, ast.Format(where), c.typ)
	}
	return c.cond, nil
}

func compileExpr(s *catalog.TableSchema, e ast.Expr) (compiled, error) {
	switch e := e.(type) {
	case *ast.ColumnRef:
		i := s.ColumnIndex(e.Name)
		if i < 0 {
			return compiled{}, fmt.Errorf("%w: %s in table %s", ErrUnknownColumn, e.Name, s.Name)
		}
		t := typeInt
		if s.Columns[i].Type == catalog.TypeText {
			t = typeText
		}
		return compiled{typ: t, value: func(r Row) Value { return r[i] }}, nil

	case *ast.Literal:
		if err := checkIntLiteral(e); err != nil {
			return compiled{}, err
		}
		if e.Kind == ast.LitInt {
			v := IntValue(int32(e.Int))
			return compiled{typ: typeInt, value: func(Row) Value { return v }}, nil
		}
		v := TextValue(e.Text)
		return compiled{typ: typeText, value: func(Row) Value { return v }}, nil

	case *ast.UnaryExpr: // NOT
		x, err := compileExpr(s, e.X)
		if err != nil {
			return compiled{}, err
		}
		if x.typ != typeBool {
			return compiled{}, fmt.Errorf("%w: NOT needs a condition, %s is %s", ErrNotBoolean, ast.Format(e.X), x.typ)
		}
		return compiled{typ: typeBool, cond: func(r Row) bool { return !x.cond(r) }}, nil

	case *ast.BinaryExpr:
		l, err := compileExpr(s, e.Left)
		if err != nil {
			return compiled{}, err
		}
		r, err := compileExpr(s, e.Right)
		if err != nil {
			return compiled{}, err
		}
		switch e.Op {
		case ast.OpAnd, ast.OpOr:
			for _, side := range []struct {
				c compiled
				e ast.Expr
			}{{l, e.Left}, {r, e.Right}} {
				if side.c.typ != typeBool {
					return compiled{}, fmt.Errorf("%w: %s needs conditions on both sides, %s is %s",
						ErrNotBoolean, e.Op, ast.Format(side.e), side.c.typ)
				}
			}
			if e.Op == ast.OpAnd {
				return compiled{typ: typeBool, cond: func(row Row) bool { return l.cond(row) && r.cond(row) }}, nil
			}
			return compiled{typ: typeBool, cond: func(row Row) bool { return l.cond(row) || r.cond(row) }}, nil
		}
		// A comparison: both sides INT or both TEXT.
		if l.typ == typeBool || r.typ == typeBool || l.typ != r.typ {
			return compiled{}, fmt.Errorf("%w: %s compares %s with %s", ErrTypeMismatch, ast.Format(e), l.typ, r.typ)
		}
		test := comparisonTest(e.Op)
		return compiled{typ: typeBool, cond: func(row Row) bool {
			return test(compareValues(l.value(row), r.value(row)))
		}}, nil
	}
	return compiled{}, fmt.Errorf("unknown expression %T", e)
}

// compareValues returns -1, 0 or +1. TEXT compares by bytes (Go string
// comparison is byte-wise), INT numerically. The type checker guarantees
// both values have the same type.
func compareValues(a, b Value) int {
	if a.Type == catalog.TypeInt {
		return cmp.Compare(a.Int, b.Int)
	}
	return strings.Compare(a.Text, b.Text)
}

// comparisonTest turns a comparison operator into a test on the result of
// compareValues.
func comparisonTest(op ast.Op) func(int) bool {
	switch op {
	case ast.OpEq:
		return func(c int) bool { return c == 0 }
	case ast.OpNe:
		return func(c int) bool { return c != 0 }
	case ast.OpLt:
		return func(c int) bool { return c < 0 }
	case ast.OpLe:
		return func(c int) bool { return c <= 0 }
	case ast.OpGt:
		return func(c int) bool { return c > 0 }
	default: // ast.OpGe
		return func(c int) bool { return c >= 0 }
	}
}
