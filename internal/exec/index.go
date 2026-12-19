package exec

import (
	"fmt"

	"minidb/internal/btree"
	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
)

// textKey is the colKey of a TEXT value. It is a variable so tests can
// replace the hash with one that collides on purpose.
var textKey = btree.TextKey

// colKey is the high half of an index key for value v: the order-keeping
// int encoding for INT, a hash for TEXT.
func colKey(v Value) uint32 {
	if v.Type == catalog.TypeInt {
		return btree.EncodeInt(v.Int)
	}
	return textKey(v.Text)
}

// openIndex is one index of a table, with its tree open.
type openIndex struct {
	schema *catalog.IndexSchema
	tree   *btree.BTree
}

// key is the index key of row (a row of table s).
func (ix openIndex) key(s *catalog.TableSchema, row Row) uint64 {
	return btree.IndexKey(colKey(row[ix.schema.Column]), row[s.PK].Int)
}

func (db *DB) openIndexTree(ix *catalog.IndexSchema) (*btree.BTree, error) {
	// valueSize 0: an index cell is only its key.
	tree, err := btree.Open(db.pager, ix.Root, 0)
	if err != nil {
		return nil, fmt.Errorf("index %s: %w", ix.Name, err)
	}
	return tree, nil
}

// openIndexes opens every index of table s.
func (db *DB) openIndexes(s *catalog.TableSchema) ([]openIndex, error) {
	var out []openIndex
	for _, ix := range db.catalog.Indexes(s.Name) {
		tree, err := db.openIndexTree(ix)
		if err != nil {
			return nil, err
		}
		out = append(out, openIndex{ix, tree})
	}
	return out, nil
}

// createIndex records the index, then fills it with one key per existing
// row. If anything fails, the statement's transaction rolls back the
// catalog row and every page written, so no half-built index is left.
func (db *DB) createIndex(st *ast.CreateIndex) (*Result, error) {
	ix, err := db.catalog.CreateIndex(st.Name, st.Table, st.Column)
	if err != nil {
		return nil, err
	}
	s, err := db.catalog.Table(st.Table)
	if err != nil {
		return nil, err
	}
	tree, err := db.openTree(s)
	if err != nil {
		return nil, err
	}
	itree, err := db.openIndexTree(ix)
	if err != nil {
		return nil, err
	}
	idx := openIndex{ix, itree}
	// Inserting while the cursor walks is safe here: the inserts go to the
	// index tree, and the cursor walks the table tree, which doesn't change.
	n := 0
	c := tree.Cursor()
	for err := c.First(); c.Valid() || err != nil; err = c.Next() {
		if err != nil {
			return nil, err
		}
		row, err := decodeRow(s, c.Value())
		if err != nil {
			return nil, err
		}
		if err := itree.Insert(idx.key(s, row), nil); err != nil {
			return nil, fmt.Errorf("build index %s: %w", ix.Name, err)
		}
		n++
	}
	return &Result{Message: fmt.Sprintf("Created index %s on %s (%s).", ix.Name, s.Name, rowCount(n))}, nil
}
