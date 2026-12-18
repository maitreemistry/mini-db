package exec

import (
	"errors"
	"fmt"
	"strings"

	"minidb/internal/btree"
	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
)

// ErrPKUpdate is returned by an UPDATE that sets the primary key.
var ErrPKUpdate = errors.New("cannot update primary key")

// Every statement below checks everything it can before reading or writing
// any row: table and column names, int32 range of every integer literal,
// types, a boolean WHERE, the primary key rule, text lengths. So a
// statement either fails before touching the table or runs to the end
// (barring I/O errors).

func (db *DB) insert(st *ast.Insert) (*Result, error) {
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	for _, lit := range st.Values {
		if err := checkIntLiteral(lit); err != nil {
			return nil, err
		}
	}

	// Which column each value goes to. Without a column list, schema order.
	cols := make([]int, len(s.Columns))
	if st.Columns == nil {
		for i := range cols {
			cols[i] = i
		}
	} else {
		cols = cols[:0]
		seen := map[int]bool{}
		for _, name := range st.Columns {
			i := s.ColumnIndex(name)
			if i < 0 {
				return nil, fmt.Errorf("%w: %s in table %s", ErrUnknownColumn, name, s.Name)
			}
			if seen[i] {
				return nil, fmt.Errorf("column %s listed twice", name)
			}
			seen[i] = true
			cols = append(cols, i)
		}
		// minidb has no NULLs or defaults, so every column needs a value.
		var missing []string
		for i, c := range s.Columns {
			if !seen[i] {
				missing = append(missing, c.Name)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("INSERT into %s must give every column; missing %s", s.Name, strings.Join(missing, ", "))
		}
	}
	if len(st.Values) != len(cols) {
		return nil, fmt.Errorf("INSERT into %s: %d columns but %d values", s.Name, len(cols), len(st.Values))
	}

	row := make(Row, len(s.Columns))
	for vi, ci := range cols {
		v, err := literalValue(s.Columns[ci], st.Values[vi])
		if err != nil {
			return nil, err
		}
		row[ci] = v
	}
	buf := make([]byte, s.RowSize())
	if err := encodeRow(s, row, buf); err != nil {
		return nil, err
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	pk := row[s.PK].Int
	if err := tree.Insert(keyOf(pk), buf); err != nil {
		if errors.Is(err, btree.ErrDuplicateKey) {
			return nil, fmt.Errorf("primary key %d in %s: %w", pk, s.Name, err)
		}
		return nil, err
	}
	return &Result{Message: "Inserted 1 row."}, nil
}

// literalValue converts a literal for column c, checking its type and, for
// TEXT, its length.
func literalValue(c catalog.Column, lit *ast.Literal) (Value, error) {
	switch {
	case c.Type == catalog.TypeInt && lit.Kind == ast.LitInt:
		return IntValue(int32(lit.Int)), nil // range already checked
	case c.Type == catalog.TypeText && lit.Kind == ast.LitText:
		if len(lit.Text) > c.Size {
			return Value{}, fmt.Errorf("column %s: text is %d bytes, max %d: %w", c.Name, len(lit.Text), c.Size, ErrTextTooLong)
		}
		return TextValue(lit.Text), nil
	}
	return Value{}, fmt.Errorf("%w: column %s is %s, got %s", ErrTypeMismatch, c.Name, c.Type, lit)
}

func (db *DB) selectRows(st *ast.Select) (*Result, error) {
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	var proj []int // positions of the selected columns
	if st.Star {
		for i := range s.Columns {
			proj = append(proj, i)
		}
	} else {
		for _, name := range st.Columns {
			i := s.ColumnIndex(name)
			if i < 0 {
				return nil, fmt.Errorf("%w: %s in table %s", ErrUnknownColumn, name, s.Name)
			}
			proj = append(proj, i)
		}
	}
	match, err := compileWhere(s, st.Where)
	if err != nil {
		return nil, err
	}

	res := &Result{Columns: make([]string, len(proj)), Rows: []Row{}}
	for i, ci := range proj {
		res.Columns[i] = s.Columns[ci].Name
	}
	res.Plan, err = db.scan(s, st.Where, match, func(_ uint64, row Row) {
		out := make(Row, len(proj))
		for i, ci := range proj {
			out[i] = row[ci]
		}
		res.Rows = append(res.Rows, out)
	})
	return res, err
}

func (db *DB) update(st *ast.Update) (*Result, error) {
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	type set struct {
		col int
		val Value
	}
	var sets []set
	seen := map[int]bool{}
	for _, a := range st.Set {
		if err := checkIntLiteral(a.Value); err != nil {
			return nil, err
		}
		i := s.ColumnIndex(a.Column)
		if i < 0 {
			return nil, fmt.Errorf("%w: %s in table %s", ErrUnknownColumn, a.Column, s.Name)
		}
		// The primary key is the row's tree key: changing it would mean
		// moving the row, not updating it in place.
		if i == s.PK {
			return nil, fmt.Errorf("%w: %s", ErrPKUpdate, a.Column)
		}
		if seen[i] {
			return nil, fmt.Errorf("column %s set twice", a.Column)
		}
		seen[i] = true
		v, err := literalValue(s.Columns[i], a.Value)
		if err != nil {
			return nil, err
		}
		sets = append(sets, set{i, v})
	}
	match, err := compileWhere(s, st.Where)
	if err != nil {
		return nil, err
	}

	// Collect first, change afterwards: an Update during the scan would
	// invalidate the cursor walking the same tree.
	type change struct {
		key uint64
		row []byte
	}
	var changes []change
	var encErr error
	p, err := db.scan(s, st.Where, match, func(key uint64, row Row) {
		for _, a := range sets {
			row[a.col] = a.val
		}
		buf := make([]byte, s.RowSize())
		if err := encodeRow(s, row, buf); err != nil && encErr == nil {
			encErr = err
		}
		changes = append(changes, change{key, buf})
	})
	if err == nil {
		err = encErr
	}
	if err != nil {
		return nil, err
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	for i, c := range changes {
		if err := db.beforeChange(i); err != nil {
			return nil, err
		}
		if err := tree.Update(c.key, c.row); err != nil {
			return nil, fmt.Errorf("update %s: %w", s.Name, err)
		}
	}
	return &Result{Message: fmt.Sprintf("Updated %s.", rowCount(len(changes))), Plan: p}, nil
}

func (db *DB) delete(st *ast.Delete) (*Result, error) {
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	match, err := compileWhere(s, st.Where)
	if err != nil {
		return nil, err
	}
	// Collect the keys first, delete afterwards (see update).
	var keys []uint64
	p, err := db.scan(s, st.Where, match, func(key uint64, _ Row) { keys = append(keys, key) })
	if err != nil {
		return nil, err
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	for i, k := range keys {
		if err := db.beforeChange(i); err != nil {
			return nil, err
		}
		if err := tree.Delete(k); err != nil {
			return nil, fmt.Errorf("delete from %s: %w", s.Name, err)
		}
	}
	return &Result{Message: fmt.Sprintf("Deleted %s.", rowCount(len(keys))), Plan: p}, nil
}

// beforeChange runs the test hook, if any, before UPDATE or DELETE
// changes its i-th row (counting from 0).
func (db *DB) beforeChange(i int) error {
	if db.changeHook == nil {
		return nil
	}
	return db.changeHook(i)
}

func rowCount(n int) string {
	if n == 1 {
		return "1 row"
	}
	return fmt.Sprintf("%d rows", n)
}

// scan reads the rows of s that the plan for where selects, in key order,
// and calls visit for each one that match (the compiled WHERE) accepts.
// visit gets the row's tree key and a row it may modify.
//
// The WHERE is re-checked on every row the plan reads, whatever the plan:
// the plan only decides which rows are read, never which rows match.
func (db *DB) scan(s *catalog.TableSchema, where ast.Expr, match func(Row) bool, visit func(uint64, Row)) (*Plan, error) {
	p := plan(s, where)
	if db.forceFullScan {
		p = &Plan{Kind: FullScan, Table: s.Name}
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	check := func(key uint64, value []byte) error {
		row, err := decodeRow(s, value)
		if err != nil {
			return err
		}
		if row[s.PK].Int != pkOf(key) {
			return fmt.Errorf("table %s: row under key %d has primary key %d: %w", s.Name, pkOf(key), row[s.PK].Int, ErrCorruptRow)
		}
		if match(row) {
			visit(key, row)
		}
		return nil
	}

	switch p.Kind {
	case PointLookup:
		key := keyOf(p.Key)
		value, err := tree.Get(key)
		if errors.Is(err, btree.ErrKeyNotFound) {
			return p, nil
		}
		if err != nil {
			return nil, err
		}
		return p, check(key, value)
	case RangeScan:
		if p.Lo > p.Hi {
			return p, nil
		}
		c := tree.Cursor()
		for err := c.Seek(p.Lo); c.Valid() || err != nil; err = c.Next() {
			if err != nil {
				return nil, err
			}
			if c.Key() > p.Hi {
				break // keys come in order: nothing further can be in range
			}
			if err := check(c.Key(), c.Value()); err != nil {
				return nil, err
			}
		}
		return p, nil
	default:
		c := tree.Cursor()
		for err := c.First(); c.Valid() || err != nil; err = c.Next() {
			if err != nil {
				return nil, err
			}
			if err := check(c.Key(), c.Value()); err != nil {
				return nil, err
			}
		}
		return p, nil
	}
}
