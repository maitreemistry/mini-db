package exec

import (
	"encoding/binary"
	"errors"
	"fmt"

	"minidb/internal/storage"
)

// Phase 2 data page layout (temporary: Phase 3 replaces it with B+ tree
// leaves). Every page from 1 onward is a data page:
//
//	[0:4]  num_rows uint32
//	[4:]   num_rows rows of RowSize bytes, packed with no gaps
//
// Rows are appended to the last page; when it is full a new page is
// allocated. Insertion order is therefore page order, then row order.
const (
	dataHeaderSize = 4
	rowsPerPage    = (storage.PageSize - dataHeaderSize) / RowSize // 13
)

// ErrCorruptPage is returned when a data page's row count is impossible.
var ErrCorruptPage = errors.New("corrupt data page")

// Table is the users table stored in a database file.
//
// Phase 2 is the one phase where exec touches pages directly: there is no
// B+ tree yet. From Phase 3 on, rows go through the btree package.
type Table struct {
	pager *storage.Pager
}

// Open opens (or creates) the database file at path.
func Open(path string) (*Table, error) {
	p, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	return &Table{pager: p}, nil
}

// Close saves every change to disk and closes the file.
func (t *Table) Close() error {
	return t.pager.Close()
}

// Insert validates r and appends it to the last data page, allocating a
// new page when the last one is full (or there is none yet). An invalid
// row leaves the table unchanged. Duplicate ids are allowed until Phase 3.
func (t *Table) Insert(r Row) error {
	// Validate before touching any page, so a rejected row can't leave an
	// allocated but empty page behind.
	if err := r.Validate(); err != nil {
		return err
	}
	page, n, err := t.pageWithRoom()
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	off := dataHeaderSize + int(n)*RowSize
	if err := r.Serialize(page[off : off+RowSize]); err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	binary.BigEndian.PutUint32(page[0:], n+1)
	return nil
}

// pageWithRoom returns a page to modify (already marked dirty) that has
// room for one more row, and the number of rows it holds now.
func (t *Table) pageWithRoom() (*storage.Page, uint32, error) {
	if last := t.pager.PageCount() - 1; last >= 1 {
		// Look with Get first: if the page is full we won't modify it, so
		// it shouldn't be marked dirty.
		page, err := t.pager.Get(last)
		if err != nil {
			return nil, 0, err
		}
		n, err := rowCount(page, last)
		if err != nil {
			return nil, 0, err
		}
		if n < rowsPerPage {
			page, err := t.pager.GetMut(last)
			return page, n, err
		}
	}
	_, page, err := t.pager.Allocate() // zeroed, so num_rows is already 0
	return page, 0, err
}

// Rows returns every row in insertion order.
func (t *Table) Rows() ([]Row, error) {
	var rows []Row
	for pn := uint32(1); pn < t.pager.PageCount(); pn++ {
		page, err := t.pager.Get(pn)
		if err != nil {
			return nil, err
		}
		n, err := rowCount(page, pn)
		if err != nil {
			return nil, err
		}
		for i := range int(n) {
			off := dataHeaderSize + i*RowSize
			r, err := DeserializeRow(page[off : off+RowSize])
			if err != nil {
				return nil, fmt.Errorf("page %d row %d: %w", pn, i, err)
			}
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// rowCount reads a data page's num_rows and checks that it's possible.
func rowCount(page *storage.Page, pn uint32) (uint32, error) {
	n := binary.BigEndian.Uint32(page[0:])
	if n > rowsPerPage {
		return 0, fmt.Errorf("page %d has %d rows, max %d: %w", pn, n, rowsPerPage, ErrCorruptPage)
	}
	return n, nil
}
