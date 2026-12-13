package btree

import (
	"encoding/binary"
	"sort"

	"minidb/internal/storage"
)

// Node page layout. Every tree page starts with the common header:
//
//	[0]  node type (0 = internal, 1 = leaf)
//	[1]  is_root (0/1)
//
// A leaf continues with:
//
//	[2:6]   num_cells uint32
//	[6:10]  next_leaf page uint32 (0 = none; page 0 is the file header,
//	        never a leaf, so 0 can mean "no next leaf")
//	[10:]   cells [key uint64][value: valueSize bytes], sorted by key, no gaps
const (
	nodeInternal byte = 0
	nodeLeaf     byte = 1

	offNodeType = 0
	offIsRoot   = 1
	offNumCells = 2
	offNextLeaf = 6

	// LeafHeaderSize is the number of bytes before the first leaf cell.
	LeafHeaderSize = 10
	// KeySize is the size of a key in a cell.
	KeySize = 8
)

// leaf is a view of a page as a leaf node: it reads and writes the page's
// bytes in place and holds no data of its own. It only works on pages from
// GetMut when calling a method that changes the page (insertAt, setters).
type leaf struct {
	page     *storage.Page
	cellSize int // KeySize + the tree's valueSize
}

// initLeaf turns page into an empty leaf. A fresh page is all zeros, which
// would read as an internal node (type 0), so every new leaf must go
// through here.
func initLeaf(page *storage.Page, isRoot bool) {
	clear(page[:])
	page[offNodeType] = nodeLeaf
	if isRoot {
		page[offIsRoot] = 1
	}
}

func (l leaf) numCells() int {
	return int(binary.BigEndian.Uint32(l.page[offNumCells:]))
}

func (l leaf) setNumCells(n int) {
	binary.BigEndian.PutUint32(l.page[offNumCells:], uint32(n))
}

func (l leaf) nextLeaf() uint32 {
	return binary.BigEndian.Uint32(l.page[offNextLeaf:])
}

func (l leaf) setNextLeaf(n uint32) {
	binary.BigEndian.PutUint32(l.page[offNextLeaf:], n)
}

// cellOffset returns where cell i starts. Cells have a fixed size, so this
// is plain arithmetic: no per-cell offset table is needed.
func (l leaf) cellOffset(i int) int {
	return LeafHeaderSize + i*l.cellSize
}

func (l leaf) key(i int) uint64 {
	return binary.BigEndian.Uint64(l.page[l.cellOffset(i):])
}

// value returns cell i's value as a slice of the page itself (no copy).
// Callers outside this package only ever get copies.
func (l leaf) value(i int) []byte {
	start := l.cellOffset(i) + KeySize
	return l.page[start:l.cellOffset(i+1)]
}

// search returns the index of the first cell whose key is >= k, and
// whether that cell's key equals k. The index is where k belongs if it
// isn't there yet: num_cells when k is bigger than every key.
//
// sort.Search is a binary search: it needs a predicate that is false for a
// prefix of indexes and true for the rest, which holds because the cells
// are sorted. It takes O(log n) key reads instead of n.
func (l leaf) search(k uint64) (int, bool) {
	n := l.numCells()
	i := sort.Search(n, func(i int) bool { return l.key(i) >= k })
	return i, i < n && l.key(i) == k
}

// insertAt makes room at index i by shifting cells i..n-1 one cell to the
// right, then writes the new cell there. The caller has checked that the
// leaf has room and that the page came from GetMut.
func (l leaf) insertAt(i int, k uint64, v []byte) {
	n := l.numCells()
	start, end := l.cellOffset(i), l.cellOffset(n)
	// Go's copy handles overlapping source and destination correctly (like
	// memmove), so the shift can't overwrite cells it hasn't moved yet.
	copy(l.page[start+l.cellSize:end+l.cellSize], l.page[start:end])
	binary.BigEndian.PutUint64(l.page[start:], k)
	copy(l.page[start+KeySize:start+l.cellSize], v)
	l.setNumCells(n + 1)
}

// removeAt deletes cell i by shifting cells i+1..n-1 one cell to the left,
// and zeroes the freed last cell so no stale bytes stay in the page.
func (l leaf) removeAt(i int) {
	n := l.numCells()
	start, end := l.cellOffset(i), l.cellOffset(n)
	copy(l.page[start:end-l.cellSize], l.page[start+l.cellSize:end])
	clear(l.page[end-l.cellSize : end])
	l.setNumCells(n - 1)
}
