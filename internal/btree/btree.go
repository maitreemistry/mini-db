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
	ErrLeafFull     = errors.New("leaf full")
	ErrCorruptNode  = errors.New("corrupt node")
)

// MaxValueSize is the largest value a tree can store: it guarantees at
// least 3 cells per leaf, so that (from node splitting on) each half of a
// split leaf has at least one cell. 3 * (8 + 1354) = 4086 bytes.
const MaxValueSize = (storage.PageSize-LeafHeaderSize)/3 - KeySize

// leafCapacityOverride, when > 0, lowers the number of cells per leaf.
// Tests set it (and restore it) to fill leaves with only a few keys. It is
// read when a tree is opened.
var leafCapacityOverride int

// BTree is a B+ tree of fixed-size values keyed by uint64, stored in pages
// of a pager. The tree doesn't record its own value size: whoever opens it
// supplies it (the users table knows its row size).
type BTree struct {
	pager        *storage.Pager
	root         uint32
	valueSize    int
	maxLeafCells int
	// version counts changes. A cursor remembers the version it started
	// at and refuses to continue after a change, because inserts shift
	// cells under it.
	version uint64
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
		pager:        p,
		root:         root,
		valueSize:    valueSize,
		maxLeafCells: (storage.PageSize - LeafHeaderSize) / (KeySize + valueSize),
	}
	if leafCapacityOverride > 0 && leafCapacityOverride < t.maxLeafCells {
		t.maxLeafCells = leafCapacityOverride
	}
	page, err := p.Get(root)
	if err != nil {
		return nil, fmt.Errorf("open tree at page %d: %w", root, err)
	}
	if page[offIsRoot] != 1 {
		return nil, fmt.Errorf("open tree: page %d is not a tree root: %w", root, ErrCorruptNode)
	}
	if _, err := t.readLeaf(root); err != nil {
		return nil, fmt.Errorf("open tree: %w", err)
	}
	return t, nil
}

// Root returns the root page number.
func (t *BTree) Root() uint32 { return t.root }

// ValueSize returns the size of each value in bytes.
func (t *BTree) ValueSize() int { return t.valueSize }

// MaxLeafCells returns how many cells fit in one leaf.
func (t *BTree) MaxLeafCells() int { return t.maxLeafCells }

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

// findLeaf returns the leaf where key is or would be. With only one level
// that is always the root.
func (t *BTree) findLeaf(key uint64) (uint32, leaf, error) {
	l, err := t.readLeaf(t.root)
	return t.root, l, err
}

// Get returns a copy of the value stored under key, or ErrKeyNotFound.
func (t *BTree) Get(key uint64) ([]byte, error) {
	_, l, err := t.findLeaf(key)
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
// ErrDuplicateKey if key exists and ErrLeafFull if the leaf has no room.
// value must be exactly ValueSize bytes.
func (t *BTree) Insert(key uint64, value []byte) error {
	if len(value) != t.valueSize {
		return fmt.Errorf("insert: value is %d bytes, tree stores %d", len(value), t.valueSize)
	}
	pn, l, err := t.findLeaf(key)
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	// Check for a duplicate before checking for room, so a full leaf still
	// reports the more useful error.
	i, found := l.search(key)
	if found {
		return ErrDuplicateKey
	}
	if l.numCells() >= t.maxLeafCells {
		return fmt.Errorf("%w (page %d holds %d cells)", ErrLeafFull, pn, t.maxLeafCells)
	}
	page, err := t.pager.GetMut(pn)
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	leaf{page: page, cellSize: l.cellSize}.insertAt(i, key, value)
	t.version++
	return nil
}

// Dump writes the tree's structure to w: each node on a line, its keys
// below it, indented by depth. formatKey turns a key into text (the tree
// doesn't know what its keys mean).
func (t *BTree) Dump(w io.Writer, formatKey func(uint64) string) error {
	return t.dump(w, t.root, 0, formatKey)
}

func (t *BTree) dump(w io.Writer, n uint32, depth int, formatKey func(uint64) string) error {
	indent := strings.Repeat("  ", depth)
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
