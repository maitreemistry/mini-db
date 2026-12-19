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
	indexes, err := db.openIndexes(s)
	if err != nil {
		return nil, err
	}
	pk := row[s.PK].Int
	// The table first: it rejects a duplicate primary key before any index
	// changes. An index key can't be a duplicate itself, because it
	// contains the (now known to be new) primary key.
	if err := tree.Insert(keyOf(pk), buf); err != nil {
		if errors.Is(err, btree.ErrDuplicateKey) {
			return nil, fmt.Errorf("primary key %d in %s: %w", pk, s.Name, err)
		}
		return nil, err
	}
	for _, ix := range indexes {
		if err := ix.tree.Insert(ix.key(s, row), nil); err != nil {
			return nil, fmt.Errorf("index %s: %w", ix.schema.Name, err)
		}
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

// explainResult is what EXPLAIN returns: the plan, without running it.
func explainResult(p *Plan) (*Result, error) {
	return &Result{Message: p.String(), Plan: p}, nil
}

// selectRows runs a SELECT, or with explain set, checks it and returns its
// plan without reading any row. The same goes for update and delete.
func (db *DB) selectRows(st *ast.Select, explain bool) (*Result, error) {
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
	p := db.choosePlan(s, st.Where)
	if explain {
		return explainResult(p)
	}

	res := &Result{Columns: make([]string, len(proj)), Rows: []Row{}, Plan: p}
	for i, ci := range proj {
		res.Columns[i] = s.Columns[ci].Name
	}
	err = db.scan(s, p, match, func(_ uint64, row Row) {
		out := make(Row, len(proj))
		for i, ci := range proj {
			out[i] = row[ci]
		}
		res.Rows = append(res.Rows, out)
	})
	return res, err
}

func (db *DB) update(st *ast.Update, explain bool) (*Result, error) {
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
	p := db.choosePlan(s, st.Where)
	if explain {
		return explainResult(p)
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	// Only indexes on a column the SET changes need new keys.
	all, err := db.openIndexes(s)
	if err != nil {
		return nil, err
	}
	var indexes []openIndex
	for _, ix := range all {
		if seen[ix.schema.Column] {
			indexes = append(indexes, ix)
		}
	}

	// Collect first, change afterwards: an Update during the scan would
	// invalidate the cursor walking the same tree (and the scan may be
	// walking an index this UPDATE changes).
	type change struct {
		key              uint64
		row              []byte
		oldKeys, newKeys []uint64 // per entry of indexes
	}
	var changes []change
	var encErr error
	err = db.scan(s, p, match, func(key uint64, row Row) {
		c := change{key: key}
		for _, ix := range indexes {
			c.oldKeys = append(c.oldKeys, ix.key(s, row))
		}
		for _, a := range sets {
			row[a.col] = a.val
		}
		for _, ix := range indexes {
			c.newKeys = append(c.newKeys, ix.key(s, row))
		}
		c.row = make([]byte, s.RowSize())
		if err := encodeRow(s, row, c.row); err != nil && encErr == nil {
			encErr = err
		}
		changes = append(changes, c)
	})
	if err == nil {
		err = encErr
	}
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
		for j, ix := range indexes {
			if c.oldKeys[j] == c.newKeys[j] {
				continue // same value (or a TEXT with the same hash): key unchanged
			}
			if err := ix.tree.Delete(c.oldKeys[j]); err != nil {
				return nil, fmt.Errorf("index %s: remove old key of row %d: %w", ix.schema.Name, pkOf(c.key), err)
			}
			if err := ix.tree.Insert(c.newKeys[j], nil); err != nil {
				return nil, fmt.Errorf("index %s: add new key of row %d: %w", ix.schema.Name, pkOf(c.key), err)
			}
		}
	}
	return &Result{Message: fmt.Sprintf("Updated %s.", rowCount(len(changes))), Plan: p}, nil
}

func (db *DB) delete(st *ast.Delete, explain bool) (*Result, error) {
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	match, err := compileWhere(s, st.Where)
	if err != nil {
		return nil, err
	}
	p := db.choosePlan(s, st.Where)
	if explain {
		return explainResult(p)
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	indexes, err := db.openIndexes(s)
	if err != nil {
		return nil, err
	}
	// Collect the keys first, delete afterwards (see update): the row's
	// key, then its key in each index.
	type victim struct {
		key       uint64
		indexKeys []uint64
	}
	var victims []victim
	err = db.scan(s, p, match, func(key uint64, row Row) {
		v := victim{key: key}
		for _, ix := range indexes {
			v.indexKeys = append(v.indexKeys, ix.key(s, row))
		}
		victims = append(victims, v)
	})
	if err != nil {
		return nil, err
	}
	for i, v := range victims {
		if err := db.beforeChange(i); err != nil {
			return nil, err
		}
		if err := tree.Delete(v.key); err != nil {
			return nil, fmt.Errorf("delete from %s: %w", s.Name, err)
		}
		for j, ix := range indexes {
			if err := ix.tree.Delete(v.indexKeys[j]); err != nil {
				return nil, fmt.Errorf("index %s: remove row %d: %w", ix.schema.Name, pkOf(v.key), err)
			}
		}
	}
	return &Result{Message: fmt.Sprintf("Deleted %s.", rowCount(len(victims))), Plan: p}, nil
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

// choosePlan picks the plan for a WHERE on table s (see plan).
func (db *DB) choosePlan(s *catalog.TableSchema, where ast.Expr) *Plan {
	if db.forceFullScan {
		return &Plan{Kind: FullScan, Table: s.Name}
	}
	return plan(s, db.catalog.Indexes(s.Name), where)
}

// scan reads the rows of s that plan p selects, in primary key order, and
// calls visit for each one that match (the compiled WHERE) accepts. visit
// gets the row's tree key and a row it may modify.
//
// The WHERE is re-checked on every row the plan reads, whatever the plan:
// the plan only decides which rows are read, never which rows match.
func (db *DB) scan(s *catalog.TableSchema, p *Plan, match func(Row) bool, visit func(uint64, Row)) error {
	tree, err := db.openTree(s)
	if err != nil {
		return err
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
			return nil
		}
		if err != nil {
			return err
		}
		return check(key, value)
	case IndexLookup:
		// Every row whose value has this colKey lies in one key range of
		// the index, sorted by pk. A TEXT colKey is a hash, so rows with a
		// different value that hashes the same are in the range too: the
		// WHERE re-check in check drops them.
		itree, err := db.openIndexTree(p.index)
		if err != nil {
			return err
		}
		lo, hi := btree.IndexRange(p.ColKey)
		c := itree.Cursor()
		for err := c.Seek(lo); c.Valid() || err != nil; err = c.Next() {
			if err != nil {
				return err
			}
			if c.Key() > hi {
				break
			}
			// Reading the table tree doesn't change the index tree, so the
			// cursor stays valid.
			key := keyOf(btree.IndexPK(c.Key()))
			value, err := tree.Get(key)
			if err != nil {
				return fmt.Errorf("index %s lists row %d: %w", p.Index, pkOf(key), err)
			}
			if err := check(key, value); err != nil {
				return err
			}
		}
		return nil
	case RangeScan:
		if p.Lo > p.Hi {
			return nil
		}
		c := tree.Cursor()
		for err := c.Seek(p.Lo); c.Valid() || err != nil; err = c.Next() {
			if err != nil {
				return err
			}
			if c.Key() > p.Hi {
				break // keys come in order: nothing further can be in range
			}
			if err := check(c.Key(), c.Value()); err != nil {
				return err
			}
		}
		return nil
	default:
		c := tree.Cursor()
		for err := c.First(); c.Valid() || err != nil; err = c.Next() {
			if err != nil {
				return err
			}
			if err := check(c.Key(), c.Value()); err != nil {
				return err
			}
		}
		return nil
	}
}
