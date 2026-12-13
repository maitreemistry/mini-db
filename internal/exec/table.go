package exec

import (
	"errors"
	"fmt"
	"io"
	"strconv"

	"minidb/internal/btree"
	"minidb/internal/storage"
)

// usersRoot is the root page of the users table's B+ tree. It is created
// as the first allocated page of a new file and, because a root never
// moves, it stays page 1 for the life of the file.
const usersRoot = 1

// Table is the users table: a B+ tree keyed by the encoded id, whose
// values are serialized rows.
type Table struct {
	pager *storage.Pager
	tree  *btree.BTree
}

// Open opens (or creates) the database file at path.
func Open(path string) (*Table, error) {
	p, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	t, err := newTable(p)
	if err != nil {
		// Close the file before failing (Windows can't delete open files).
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), p.Close())
	}
	return t, nil
}

func newTable(p *storage.Pager) (*Table, error) {
	if p.PageCount() == 1 { // new file: only the header exists
		root, err := btree.Create(p)
		if err != nil {
			return nil, err
		}
		if root != usersRoot {
			return nil, fmt.Errorf("users tree created at page %d, want %d", root, usersRoot)
		}
	}
	tree, err := btree.Open(p, usersRoot, RowSize)
	if err != nil {
		return nil, err
	}
	return &Table{pager: p, tree: tree}, nil
}

// Close saves every change to disk and closes the file.
func (t *Table) Close() error {
	return t.pager.Close()
}

// keyOf returns the tree key for an id. EncodeInt makes the tree's
// unsigned key order equal to signed id order.
func keyOf(id int32) uint64 {
	return uint64(btree.EncodeInt(id))
}

// idOf reverses keyOf.
func idOf(k uint64) int32 {
	return btree.DecodeInt(uint32(k))
}

// Insert validates r and stores it under its id. A duplicate id returns an
// error wrapping btree.ErrDuplicateKey; an invalid row leaves the table
// unchanged.
func (t *Table) Insert(r Row) error {
	var buf [RowSize]byte
	if err := r.Serialize(buf[:]); err != nil {
		return err
	}
	if err := t.tree.Insert(keyOf(r.ID), buf[:]); err != nil {
		return fmt.Errorf("id %d: %w", r.ID, err)
	}
	return nil
}

// Rows returns every row, sorted by id (the tree's key order).
func (t *Table) Rows() ([]Row, error) {
	var rows []Row
	c := t.tree.Cursor()
	for err := c.First(); c.Valid() || err != nil; err = c.Next() {
		if err != nil {
			return nil, err
		}
		r, err := DeserializeRow(c.Value())
		if err != nil {
			return nil, err
		}
		// The id is stored twice: in the key and in the row. If they
		// disagree the data is damaged.
		if id := idOf(c.Key()); r.ID != id {
			return nil, fmt.Errorf("row under key %d has id %d: %w", id, r.ID, ErrCorruptRow)
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// DumpTree writes the users tree's structure to w, with keys shown as ids.
func (t *Table) DumpTree(w io.Writer) error {
	return t.tree.Dump(w, func(k uint64) string {
		return strconv.Itoa(int(idOf(k)))
	})
}

// Constants describes the users table's storage layout.
type Constants struct {
	RowSize        int // value size: one serialized row
	LeafHeaderSize int
	LeafCellSize   int // key + value
	MaxLeafCells   int
}

// Constants returns the storage constants of the users tree.
func (t *Table) Constants() Constants {
	return Constants{
		RowSize:        t.tree.ValueSize(),
		LeafHeaderSize: btree.LeafHeaderSize,
		LeafCellSize:   btree.KeySize + t.tree.ValueSize(),
		MaxLeafCells:   t.tree.MaxLeafCells(),
	}
}
