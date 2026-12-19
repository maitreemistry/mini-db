package btree

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"minidb/internal/storage"
)

// Errors returned by the tree. Check them with errors.Is.
var (
	ErrDuplicateKey = errors.New("duplicate key")
	ErrKeyNotFound  = errors.New("key not found")
	ErrCorruptNode  = errors.New("corrupt node")
)

// MaxValueSize is the largest value a tree can store: it guarantees at
// least 3 cells per leaf, so each half of a split leaf has at least one
// cell. 3 * (8 + 1354) = 4086 bytes.
const MaxValueSize = (storage.PageSize-LeafHeaderSize)/3 - KeySize

// leafCapacityOverride, when > 0, lowers the number of cells per leaf.
// Tests set it (and restore it) to fill leaves with only a few keys. It is
// read when a tree is opened.
var leafCapacityOverride int

// BTree is a B+ tree of fixed-size values keyed by uint64, stored in pages
// of a pager. The tree doesn't record its own value size: whoever opens it
// supplies it (the catalog knows each table's row size).
//
// There are no parent pointers in the pages. Code that needs a node's
// parent (splitting) records the nodes it passed on the way down from the
// root, as a path stack.
type BTree struct {
	pager           *storage.Pager
	root            uint32
	valueSize       int
	maxLeafCells    int
	maxInternalKeys int
	// version counts changes. A cursor remembers the version it started
	// at and refuses to continue after a change, because inserts shift
	// cells under it.
	version uint64
}

// pathEntry is one step of a descent: the internal node at page, and the
// index of the child pointer that was followed (numKeys = right_child).
type pathEntry struct {
	page  uint32
	index int
}

// Create allocates a page, makes it an empty root leaf and returns its page
// number. Open the tree with that number afterwards.
func Create(p *storage.Pager) (uint32, error) {
	n, page, err := p.Allocate()
	if err != nil {
		return 0, fmt.Errorf("create tree: %w", err)
	}
	initLeaf(page, true) // Allocate's page is already dirty
	return n, nil
}

// Open opens the tree whose root is page root, storing values of
// valueSize bytes (0..MaxValueSize).
func Open(p *storage.Pager, root uint32, valueSize int) (*BTree, error) {
	if valueSize < 0 || valueSize > MaxValueSize {
		return nil, fmt.Errorf("open tree: value size %d, must be 0 to %d", valueSize, MaxValueSize)
	}
	t := &BTree{
		pager:           p,
		root:            root,
		valueSize:       valueSize,
		maxLeafCells:    (storage.PageSize - LeafHeaderSize) / (KeySize + valueSize),
		maxInternalKeys: maxInternalKeys,
	}
	if leafCapacityOverride > 0 && leafCapacityOverride < t.maxLeafCells {
		t.maxLeafCells = leafCapacityOverride
	}
	if internalCapacityOverride > 0 && internalCapacityOverride < t.maxInternalKeys {
		// An internal split of max+1 keys gives the right node
		// (max+1) - (max+1)/2 - 1 keys, which is 0 for a capacity of 1: a
		// node with only a right_child. 2 is the smallest that works.
		if internalCapacityOverride < 2 {
			return nil, fmt.Errorf("open tree: internal capacity override %d, must be >= 2", internalCapacityOverride)
		}
		t.maxInternalKeys = internalCapacityOverride
	}
	page, err := p.Get(root)
	if err != nil {
		return nil, fmt.Errorf("open tree at page %d: %w", root, err)
	}
	if page[offIsRoot] != 1 {
		return nil, fmt.Errorf("open tree: page %d is not a tree root: %w", root, ErrCorruptNode)
	}
	if page[offNodeType] == nodeInternal {
		err = t.checkInternalRoot(root)
	} else {
		_, err = t.readLeaf(root)
	}
	if err != nil {
		return nil, fmt.Errorf("open tree: %w", err)
	}
	return t, nil
}

// checkInternalRoot does the fuller check of an internal root that
// readInternal skips for speed. It runs once per Open, so reading every
// child pointer is cheap here. A root with no keys only exists in the
// middle of an insert (right after moveRootDown), never on disk.
func (t *BTree) checkInternalRoot(root uint32) error {
	in, err := t.readInternal(root)
	if err != nil {
		return err
	}
	if in.numKeys() == 0 {
		return fmt.Errorf("internal root %d has no keys: %w", root, ErrCorruptNode)
	}
	for i := range in.numKeys() + 1 {
		if c := in.childAt(i); c == 0 || c == root || c >= t.pager.PageCount() {
			return fmt.Errorf("internal root %d: child %d is page %d: %w", root, i, c, ErrCorruptNode)
		}
	}
	return nil
}

// Root returns the root page number. It never changes: a root split moves
// the root's contents down instead of making a new root page.
func (t *BTree) Root() uint32 { return t.root }

// ValueSize returns the size of each value in bytes.
func (t *BTree) ValueSize() int { return t.valueSize }

// MaxLeafCells returns how many cells fit in one leaf.
func (t *BTree) MaxLeafCells() int { return t.maxLeafCells }

// MaxInternalKeys returns how many keys fit in one internal node.
func (t *BTree) MaxInternalKeys() int { return t.maxInternalKeys }

// readLeaf loads page n read-only and checks that it is a leaf with a
// possible cell count, so later reads can't run off the end of the page.
func (t *BTree) readLeaf(n uint32) (leaf, error) {
	page, err := t.pager.Get(n)
	if err != nil {
		return leaf{}, err
	}
	l := leaf{page: page, cellSize: KeySize + t.valueSize}
	if page[offNodeType] != nodeLeaf {
		return leaf{}, fmt.Errorf("page %d has node type %d, want leaf: %w", n, page[offNodeType], ErrCorruptNode)
	}
	if c := l.numCells(); c > t.maxLeafCells {
		return leaf{}, fmt.Errorf("page %d has %d cells, max %d: %w", n, c, t.maxLeafCells, ErrCorruptNode)
	}
	return l, nil
}

// readInternal loads page n read-only and checks that it is an internal
// node with a possible key count. It deliberately doesn't check every child
// pointer: that would read all ~341 of them on each step of a descent,
// making a lookup linear in the node size instead of a binary search, and
// one bad pointer would make the whole node unreadable. A bad pointer is
// caught when it is followed instead: page 0 (the file header) and pages
// past the end fail the node-type or range checks.
func (t *BTree) readInternal(n uint32) (internal, error) {
	page, err := t.pager.Get(n)
	if err != nil {
		return internal{}, err
	}
	in := internal{page: page}
	if page[offNodeType] != nodeInternal {
		return internal{}, fmt.Errorf("page %d has node type %d, want internal: %w", n, page[offNodeType], ErrCorruptNode)
	}
	if c := in.numKeys(); c > t.maxInternalKeys {
		return internal{}, fmt.Errorf("page %d has %d keys, max %d: %w", n, c, t.maxInternalKeys, ErrCorruptNode)
	}
	return in, nil
}

// findLeaf walks from the root down to the leaf where key is or would be.
// It returns that leaf and the path of internal nodes above it (root
// first), each with the index of the child pointer it followed.
func (t *BTree) findLeaf(key uint64) ([]pathEntry, uint32, leaf, error) {
	var path []pathEntry
	n := t.root
	for {
		page, err := t.pager.Get(n)
		if err != nil {
			return nil, 0, leaf{}, err
		}
		if page[offNodeType] == nodeLeaf {
			l, err := t.readLeaf(n)
			return path, n, l, err
		}
		in, err := t.readInternal(n)
		if err != nil {
			return nil, 0, leaf{}, err
		}
		// A real tree is never deeper than the file has pages; deeper means
		// the child pointers form a loop.
		if uint32(len(path)) >= t.pager.PageCount() {
			return nil, 0, leaf{}, fmt.Errorf("descent from page %d loops: %w", t.root, ErrCorruptNode)
		}
		i := in.search(key)
		path = append(path, pathEntry{page: n, index: i})
		n = in.childAt(i)
	}
}

// Depth returns the number of levels: 1 for a root leaf. All leaves are at
// the same depth, so following the first child all the way down is enough.
func (t *BTree) Depth() (int, error) {
	path, _, _, err := t.findLeaf(0)
	if err != nil {
		return 0, err
	}
	return len(path) + 1, nil
}

// Get returns a copy of the value stored under key, or ErrKeyNotFound.
func (t *BTree) Get(key uint64) ([]byte, error) {
	_, _, l, err := t.findLeaf(key)
	if err != nil {
		return nil, err
	}
	i, found := l.search(key)
	if !found {
		return nil, ErrKeyNotFound
	}
	// Copy, so the caller can't change the cached page through the result.
	return bytes.Clone(l.value(i)), nil
}

// Insert adds key with value, keeping the cells sorted. It returns
// ErrDuplicateKey if key exists. value must be exactly ValueSize bytes.
// A full leaf is split in two.
func (t *BTree) Insert(key uint64, value []byte) error {
	if len(value) != t.valueSize {
		return fmt.Errorf("insert: value is %d bytes, tree stores %d", len(value), t.valueSize)
	}
	path, pn, l, err := t.findLeaf(key)
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	i, found := l.search(key)
	if found {
		return ErrDuplicateKey
	}
	if l.numCells() < t.maxLeafCells {
		page, err := t.pager.GetMut(pn)
		if err != nil {
			return fmt.Errorf("insert: %w", err)
		}
		leaf{page: page, cellSize: l.cellSize}.insertAt(i, key, value)
	} else if err := t.splitLeafAndInsert(path, pn, l, i, key, value); err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	t.version++
	return nil
}

// Delete removes key and its value, or returns ErrKeyNotFound.
//
// Nodes are never merged or rebalanced: the cell is removed from its leaf,
// which may become empty, and the parent keys are left alone. An old
// separator is still a correct upper bound for the keys that remain, so
// searches still find every key. Cursors skip empty leaves.
func (t *BTree) Delete(key uint64) error {
	_, pn, l, err := t.findLeaf(key)
	if err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	i, found := l.search(key)
	if !found {
		return ErrKeyNotFound
	}
	page, err := t.pager.GetMut(pn)
	if err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	leaf{page: page, cellSize: l.cellSize}.removeAt(i)
	t.version++
	return nil
}

// Update overwrites the value of an existing key in place; the key and the
// cell's position don't change. A missing key returns ErrKeyNotFound.
func (t *BTree) Update(key uint64, value []byte) error {
	if len(value) != t.valueSize {
		return fmt.Errorf("update: value is %d bytes, tree stores %d", len(value), t.valueSize)
	}
	_, pn, l, err := t.findLeaf(key)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	i, found := l.search(key)
	if !found {
		return ErrKeyNotFound
	}
	page, err := t.pager.GetMut(pn)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	copy(leaf{page: page, cellSize: l.cellSize}.value(i), value)
	// Cell positions didn't move, but a cursor's Value() would now return
	// different bytes: treat it as a change like any other.
	t.version++
	return nil
}

// Dump writes the tree's structure to w: each node on a line, its contents
// below it, indented by depth. An internal node lists its children with
// each separator key between them. formatKey turns a key into text (the
// tree doesn't know what its keys mean).
func (t *BTree) Dump(w io.Writer, formatKey func(uint64) string) error {
	return t.dump(w, t.root, 0, formatKey)
}

func (t *BTree) dump(w io.Writer, n uint32, depth int, formatKey func(uint64) string) error {
	if depth > int(t.pager.PageCount()) {
		return fmt.Errorf("dump: tree under page %d loops: %w", t.root, ErrCorruptNode)
	}
	indent := strings.Repeat("  ", depth)
	page, err := t.pager.Get(n)
	if err != nil {
		return err
	}
	if page[offNodeType] == nodeInternal {
		in, err := t.readInternal(n)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%sinternal page %d (%d keys)\n", indent, n, in.numKeys())
		for i := range in.numKeys() + 1 {
			if err := t.dump(w, in.childAt(i), depth+1, formatKey); err != nil {
				return err
			}
			if i < in.numKeys() {
				fmt.Fprintf(w, "%s  key %s\n", indent, formatKey(in.key(i)))
			}
		}
		return nil
	}
	l, err := t.readLeaf(n)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%sleaf page %d (%d cells)\n", indent, n, l.numCells())
	for i := range l.numCells() {
		fmt.Fprintf(w, "%s  - %s\n", indent, formatKey(l.key(i)))
	}
	return nil
}
