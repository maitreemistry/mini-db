package btree

import (
	"bytes"
	"fmt"
)

// Cursor walks a tree's cells in key order:
//
//	c := tree.Cursor()
//	for err := c.First(); c.Valid(); err = c.Next() { ... c.Key(), c.Value() ... }
//
// (check err as well). A cursor points at one cell: a leaf page and a cell
// index. It becomes unusable after any change to the tree, because an
// insert shifts cells and the index would point at the wrong one; using it
// then panics. Collect what you need first, then change the tree.
type Cursor struct {
	tree    *BTree
	page    uint32
	cell    int
	valid   bool
	version uint64
}

// Cursor returns a new cursor. It is invalid until First or Seek.
func (t *BTree) Cursor() *Cursor {
	return &Cursor{tree: t}
}

// First moves to the smallest key. Keys are unsigned, so 0 is below every
// key and First is simply Seek(0).
func (c *Cursor) First() error {
	return c.Seek(0)
}

// Seek moves to the first cell whose key is >= k. If there is none the
// cursor becomes invalid.
func (c *Cursor) Seek(k uint64) error {
	c.valid = false
	c.version = c.tree.version
	_, pn, l, err := c.tree.findLeaf(k)
	if err != nil {
		return fmt.Errorf("seek: %w", err)
	}
	c.page = pn
	c.cell, _ = l.search(k)
	return c.settle(l)
}

// Next moves to the following cell, or makes the cursor invalid after the
// last one.
func (c *Cursor) Next() error {
	c.check()
	c.valid = false
	l, err := c.tree.readLeaf(c.page)
	if err != nil {
		return fmt.Errorf("next: %w", err)
	}
	c.cell++
	return c.settle(l)
}

// settle makes the position a real cell. If the cursor is past the last
// cell of its leaf, it follows next_leaf to the following leaf, skipping
// leaves with no cells, until it finds a cell or runs out of leaves. Seek
// relies on this: the key it wants may be bigger than every key in the leaf
// it lands on, in which case the answer is the first cell of a later leaf.
func (c *Cursor) settle(l leaf) error {
	// A damaged next_leaf chain could loop forever; a real chain can't be
	// longer than the number of pages.
	for steps := uint32(0); c.cell >= l.numCells(); steps++ {
		next := l.nextLeaf()
		if next == 0 {
			return nil // past the last cell: cursor stays invalid
		}
		if steps > c.tree.pager.PageCount() {
			return fmt.Errorf("leaf chain from page %d loops: %w", c.page, ErrCorruptNode)
		}
		var err error
		if l, err = c.tree.readLeaf(next); err != nil {
			return err
		}
		c.page, c.cell = next, 0
	}
	c.valid = true
	return nil
}

// Valid reports whether the cursor points at a cell.
func (c *Cursor) Valid() bool {
	return c.valid
}

// Key returns the current cell's key.
func (c *Cursor) Key() uint64 {
	c.check()
	l, err := c.tree.readLeaf(c.page)
	if err != nil {
		// The page was valid when the cursor moved there and the tree
		// hasn't changed since (check), so this can't happen.
		panic(fmt.Sprintf("btree: cursor page %d unreadable: %v", c.page, err))
	}
	return l.key(c.cell)
}

// Value returns a copy of the current cell's value.
func (c *Cursor) Value() []byte {
	c.check()
	l, err := c.tree.readLeaf(c.page)
	if err != nil {
		panic(fmt.Sprintf("btree: cursor page %d unreadable: %v", c.page, err))
	}
	return bytes.Clone(l.value(c.cell))
}

// check panics on a programming error: using a cursor that isn't on a
// cell, or one whose tree changed after it was positioned.
func (c *Cursor) check() {
	if !c.valid {
		panic("btree: cursor is not on a cell")
	}
	if c.version != c.tree.version {
		panic("btree: cursor used after its tree was modified")
	}
}
