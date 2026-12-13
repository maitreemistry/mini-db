package btree

import (
	"encoding/binary"
	"fmt"
)

// splitLeafAndInsert inserts [key, value] at slot i of the full leaf at
// page pn by splitting it. path holds the internal nodes above the leaf,
// root first (empty when the leaf is the root).
//
// The original page keeps the lower half and a new page gets the upper
// half. The parent then needs one more key, the largest key of the lower
// half, to tell the two pages apart; adding it may split the parent too,
// and so on up the path.
func (t *BTree) splitLeafAndInsert(path []pathEntry, pn uint32, l leaf, i int, key uint64, value []byte) error {
	// Build the n+1 cells in memory first. A full leaf plus one more cell
	// doesn't fit in a page (users: 14 * 307 = 4298 > 4086 bytes), so the
	// new cell can't be inserted in place and then split.
	n := l.numCells()
	cs := l.cellSize
	cells := make([]byte, 0, (n+1)*cs)
	cells = append(cells, l.page[l.cellOffset(0):l.cellOffset(i)]...)
	cells = binary.BigEndian.AppendUint64(cells, key)
	cells = append(cells, value...)
	cells = append(cells, l.page[l.cellOffset(i):l.cellOffset(n)]...)

	if len(path) == 0 {
		// The leaf is the root: move its contents down a level, then split
		// the moved copy like any other leaf.
		child, err := t.moveRootDown()
		if err != nil {
			return fmt.Errorf("split root leaf %d: %w", pn, err)
		}
		pn = child
		path = []pathEntry{{page: t.root, index: 0}} // index 0 == numKeys: right_child
	}

	// The lower half stays in the original page: ceil((n+1)/2) cells.
	total := n + 1
	leftCount := (total + 1) / 2
	leftMax := binary.BigEndian.Uint64(cells[(leftCount-1)*cs:])

	newPn, newPage, err := t.pager.Allocate()
	if err != nil {
		return fmt.Errorf("split leaf %d: %w", pn, err)
	}
	initLeaf(newPage, false)
	right := leaf{page: newPage, cellSize: cs}
	copy(newPage[LeafHeaderSize:], cells[leftCount*cs:])
	right.setNumCells(total - leftCount)

	leftPage, err := t.pager.GetMut(pn)
	if err != nil {
		return fmt.Errorf("split leaf %d: %w", pn, err)
	}
	left := leaf{page: leftPage, cellSize: cs}
	// Clear the old cells first so the bytes past the new last cell are
	// zero, not stale copies of cells that moved to the right page.
	clear(leftPage[LeafHeaderSize:])
	copy(leftPage[LeafHeaderSize:], cells[:leftCount*cs])
	left.setNumCells(leftCount)

	// Link the new page into the leaf chain right after the original:
	// left -> right -> whatever followed left before.
	right.setNextLeaf(left.nextLeaf())
	left.setNextLeaf(newPn)

	return t.insertIntoParent(path, pn, newPn, leftMax)
}

// moveRootDown copies the root (leaf or internal) to a newly allocated page
// and turns the root into an internal node with no keys whose right_child
// is that page. The root keeps its page number, so whoever stores the root
// (the header, the catalog) never has to be updated. Nothing else points
// at the old contents (there are no parent pointers), so nothing else
// needs rewriting either.
func (t *BTree) moveRootDown() (uint32, error) {
	root, err := t.pager.GetMut(t.root)
	if err != nil {
		return 0, err
	}
	n, child, err := t.pager.Allocate()
	if err != nil {
		return 0, err
	}
	*child = *root // copies all 4096 bytes: Page is an array, not a slice
	child[offIsRoot] = 0
	initInternal(root, true, n)
	return n, nil
}

// icell is an internal node cell held in memory during a split.
type icell struct {
	child uint32
	key   uint64
}

// insertIntoParent records that page orig was split into orig (keys <=
// sep) and newPn (the keys above sep, up to orig's old bound). path is the
// descent that led to orig: its last entry is orig's parent and says which
// pointer of the parent led to orig.
//
// The parent gains one cell. If that overfills it, the parent is split
// with the internal-node rule and the same thing repeats one level up,
// using the next entry of the path; a split of the root moves the root
// down first. This is why no parent pointers are needed: the path from the
// root, recorded on the way down, is exactly the list of nodes that may
// need to change.
func (t *BTree) insertIntoParent(path []pathEntry, orig, newPn uint32, sep uint64) error {
	for {
		at := path[len(path)-1]
		path = path[:len(path)-1]

		node, err := t.readInternal(at.page)
		if err != nil {
			return fmt.Errorf("update parent %d: %w", at.page, err)
		}
		cells := make([]icell, node.numKeys(), node.numKeys()+1)
		for i := range cells {
			cells[i] = icell{node.child(i), node.key(i)}
		}
		rightChild := node.rightChild()

		// Why the separators stay correct: every key under orig is now <=
		// sep, and every key under newPn is > sep and still within orig's
		// old bound.
		if at.index == len(cells) {
			// orig was right_child (no upper bound). It gets a real cell with
			// bound sep, and newPn becomes the unbounded right_child.
			cells = append(cells, icell{orig, sep})
			rightChild = newPn
		} else {
			// orig was cell [orig, oldKey]. orig's bound shrinks to sep, and
			// newPn takes over the old bound in a new cell right after it.
			oldKey := cells[at.index].key
			cells[at.index].key = sep
			cells = insertICell(cells, at.index+1, icell{newPn, oldKey})
		}

		if len(cells) <= t.maxInternalKeys {
			return t.writeInternal(at.page, cells, rightChild)
		}

		// Overfull: split this internal node.
		pn := at.page
		if len(path) == 0 {
			// It's the root: move it down first, then split the copy with the
			// (now empty) root as its parent.
			child, err := t.moveRootDown()
			if err != nil {
				return fmt.Errorf("split root %d: %w", pn, err)
			}
			pn = child
			path = []pathEntry{{page: t.root, index: 0}}
		}

		// With keys k0..kn-1 and m = n/2: the left node keeps cells 0..m-1
		// and its right_child becomes child[m]; the right node gets cells
		// m+1..n-1 and the old right_child. k[m] is the largest key under
		// the left node (it bounded child[m]), so it moves up as the
		// separator, and it is stored in neither half.
		m := len(cells) / 2
		up := cells[m].key
		newRight, rightPage, err := t.pager.Allocate()
		if err != nil {
			return fmt.Errorf("split internal %d: %w", pn, err)
		}
		initInternal(rightPage, false, 0)
		if err := t.writeInternal(newRight, cells[m+1:], rightChild); err != nil {
			return err
		}
		if err := t.writeInternal(pn, cells[:m], cells[m].child); err != nil {
			return err
		}
		orig, newPn, sep = pn, newRight, up
	}
}

// insertICell inserts c at index i, shifting later cells right.
func insertICell(cells []icell, i int, c icell) []icell {
	cells = append(cells, icell{})
	copy(cells[i+1:], cells[i:])
	cells[i] = c
	return cells
}

// writeInternal replaces the cells and right_child of the internal node at
// page pn, keeping its node type and is_root bytes. Bytes after the last
// cell are cleared so no stale cells are left behind.
func (t *BTree) writeInternal(pn uint32, cells []icell, rightChild uint32) error {
	page, err := t.pager.GetMut(pn)
	if err != nil {
		return fmt.Errorf("write internal %d: %w", pn, err)
	}
	node := internal{page: page}
	clear(page[internalHeaderLen:])
	for i, c := range cells {
		off := node.cellOffset(i)
		binary.BigEndian.PutUint32(page[off:], c.child)
		binary.BigEndian.PutUint64(page[off+4:], c.key)
	}
	node.setNumKeys(len(cells))
	node.setRightChild(rightChild)
	return nil
}
