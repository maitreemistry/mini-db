package exec

import (
	"strconv"
	"strings"

	"minidb/internal/btree"
	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
)

// PlanKind is how a statement reads its table.
type PlanKind int

const (
	FullScan    PlanKind = iota + 1 // every row
	PointLookup                     // one key
	RangeScan                       // the keys between two bounds
)

// Plan says which rows of a table a SELECT, UPDATE or DELETE reads.
//
// A plan only narrows which rows are read; the full WHERE is re-checked on
// every row read. So the one thing a plan must never do is skip a row the
// WHERE could match. Reading extra rows is only slower.
type Plan struct {
	Kind   PlanKind
	Table  string
	Column string // the primary key column (point lookup and range scan)
	Key    int32  // point lookup: the primary key value
	// Range scan: tree keys from Lo to Hi, both inclusive; Lo > Hi means no
	// row can match. They are uint64 so the bound arithmetic is exact:
	// "id > 2147483647" becomes Lo = 0x100000000, above every real key. In
	// 32 bits it would wrap to 0 and read the whole table: still correct
	// (the WHERE re-check drops every row), just slow. The dangerous kind
	// of wraparound, a literal too big for int32 turning into a small
	// number, is ruled out earlier: such literals are rejected.
	Lo, Hi uint64
}

// maxTableKey is the largest key a table tree can hold: EncodeInt(MaxInt32).
const maxTableKey = uint64(0xFFFFFFFF)

// String describes the plan, e.g. "POINT LOOKUP users (id = 5)",
// "RANGE SCAN users (id >= 4 AND id <= 9)" or "FULL SCAN users". Range
// bounds are shown inclusive: "id > 3" appears as "id >= 4".
func (p *Plan) String() string {
	switch p.Kind {
	case PointLookup:
		return "POINT LOOKUP " + p.Table + " (" + p.Column + " = " + strconv.Itoa(int(p.Key)) + ")"
	case RangeScan:
		if p.Lo > p.Hi {
			return "RANGE SCAN " + p.Table + " (no rows can match)"
		}
		var bounds []string
		if p.Lo > 0 {
			bounds = append(bounds, p.Column+" >= "+strconv.Itoa(int(pkOf(p.Lo))))
		}
		if p.Hi < maxTableKey {
			bounds = append(bounds, p.Column+" <= "+strconv.Itoa(int(pkOf(p.Hi))))
		}
		return "RANGE SCAN " + p.Table + " (" + strings.Join(bounds, " AND ") + ")"
	}
	return "FULL SCAN " + p.Table
}

// plan chooses how to read table s for a WHERE that has already been type
// checked, so every integer literal fits in int32.
//
// It looks only at the top-level AND terms. Each of them must be true for
// a row to match, so any one of them alone is a safe filter:
//
//   - a term pk = v gives a point lookup of v;
//   - terms pk < <= > >= v narrow a key range, all combined;
//   - anything else (other columns, !=, NOT, an OR at the top) doesn't
//     narrow anything, and with no usable term it's a full scan.
//
// A term under an OR is never used: in "id = 1 OR id = 2" neither side has
// to be true, so using one would skip the rows of the other.
func plan(s *catalog.TableSchema, where ast.Expr) *Plan {
	p := &Plan{Kind: FullScan, Table: s.Name}
	pk := s.Columns[s.PK].Name
	lo, hi := uint64(0), maxTableKey
	hasRange := false

	for _, term := range andTerms(where) {
		op, v, ok := pkComparison(term, pk)
		if !ok {
			continue
		}
		k := uint64(btree.EncodeInt(v))
		switch op {
		case ast.OpEq:
			// The first equality wins; a contradicting term (id = 5 AND
			// id = 6) is caught by the WHERE re-check, which drops row 5.
			return &Plan{Kind: PointLookup, Table: s.Name, Column: pk, Key: v}
		case ast.OpGe: // id >= v
			lo = max(lo, k)
		case ast.OpGt: // id > v  ->  key >= k+1 (can't overflow a uint64)
			lo = max(lo, k+1)
		case ast.OpLe: // id <= v
			hi = min(hi, k)
		case ast.OpLt: // id < v  ->  key <= k-1, but k = 0 means nothing fits
			if k == 0 {
				lo, hi = 1, 0 // empty: Lo > Hi
			} else {
				hi = min(hi, k-1)
			}
		default: // != narrows nothing useful
			continue
		}
		hasRange = true
	}
	if hasRange {
		p.Kind, p.Column, p.Lo, p.Hi = RangeScan, pk, lo, hi
	}
	return p
}

// andTerms splits an expression into its top-level AND terms: a AND (b
// AND c) gives [a, b, c]. Anything that isn't an AND is a single term.
func andTerms(e ast.Expr) []ast.Expr {
	if e == nil {
		return nil
	}
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == ast.OpAnd {
		return append(andTerms(b.Left), andTerms(b.Right)...)
	}
	return []ast.Expr{e}
}

// pkComparison recognizes "pk op literal" and "literal op pk", returning
// the operator as if pk were on the left: 5 < id is id > 5.
func pkComparison(e ast.Expr, pk string) (ast.Op, int32, bool) {
	b, ok := e.(*ast.BinaryExpr)
	if !ok || !b.Op.IsComparison() {
		return 0, 0, false
	}
	if col, ok := b.Left.(*ast.ColumnRef); ok && col.Name == pk {
		if lit, ok := b.Right.(*ast.Literal); ok && lit.Kind == ast.LitInt {
			return b.Op, int32(lit.Int), true
		}
	}
	if col, ok := b.Right.(*ast.ColumnRef); ok && col.Name == pk {
		if lit, ok := b.Left.(*ast.Literal); ok && lit.Kind == ast.LitInt {
			return flip(b.Op), int32(lit.Int), true
		}
	}
	return 0, 0, false
}

// flip mirrors a comparison for swapped operands: a < b is b > a.
func flip(op ast.Op) ast.Op {
	switch op {
	case ast.OpLt:
		return ast.OpGt
	case ast.OpLe:
		return ast.OpGe
	case ast.OpGt:
		return ast.OpLt
	case ast.OpGe:
		return ast.OpLe
	}
	return op // = and != are symmetric
}
