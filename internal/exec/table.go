package exec

import "slices"

// Table is the Phase 1 users table, held in an in-memory slice.
// This is temporary: Phase 2 replaces the slice with pages on disk.
type Table struct {
	rows []Row
}

// NewTable returns an empty table.
func NewTable() *Table {
	return &Table{}
}

// Insert validates r and appends it. An invalid row leaves the table
// unchanged. Duplicate ids are allowed for now; Phase 3 rejects them.
func (t *Table) Insert(r Row) error {
	if err := r.Validate(); err != nil {
		return err
	}
	t.rows = append(t.rows, r)
	return nil
}

// Rows returns every row in insertion order. It returns a copy, so callers
// can't change the table's contents through the returned slice.
func (t *Table) Rows() []Row {
	return slices.Clone(t.rows)
}
