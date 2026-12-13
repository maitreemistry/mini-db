package btree

import (
	"encoding/binary"
	"sort"

	"minidb/internal/storage"
)

// Internal node layout, after the common header ([0] type = 0, [1] is_root):
//
//	[2:6]   num_keys uint32
//	[6:10]  right_child page uint32
//	[10:]   cells [child page uint32][key uint64], sorted by key
//
// key[i] is an upper bound on every key under child[i], and every key under
// child[i] is greater than key[i-1]. right_child holds the keys greater
// than the last key. So a node with keys [10, 20] and children a, b, r
// sends k <= 10 to a, 10 < k <= 20 to b and k > 20 to r.
const (
	offNumKeys        = 2
	offRightChild     = 6
	internalCellSize  = 4 + KeySize // 12
	internalHeaderLen = LeafHeaderSize

	// maxInternalKeys is how many cells fit in an internal node: 340.
	maxInternalKeys = (storage.PageSize - internalHeaderLen) / internalCellSize
)

// internalCapacityOverride, when > 0, lowers the number of keys per
// internal node. Tests set it to build deep trees from a few keys.
var internalCapacityOverride int

// internal is a view of a page as an internal node, like leaf.
type internal struct {
	page *storage.Page
}

// initInternal turns page into an internal node with no keys and only a
// right child.
func initInternal(page *storage.Page, isRoot bool, rightChild uint32) {
	clear(page[:])
	page[offNodeType] = nodeInternal
	if isRoot {
		page[offIsRoot] = 1
	}
	binary.BigEndian.PutUint32(page[offRightChild:], rightChild)
}

func (n internal) numKeys() int {
	return int(binary.BigEndian.Uint32(n.page[offNumKeys:]))
}

func (n internal) setNumKeys(c int) {
	binary.BigEndian.PutUint32(n.page[offNumKeys:], uint32(c))
}

func (n internal) rightChild() uint32 {
	return binary.BigEndian.Uint32(n.page[offRightChild:])
}

func (n internal) setRightChild(c uint32) {
	binary.BigEndian.PutUint32(n.page[offRightChild:], c)
}

func (n internal) cellOffset(i int) int {
	return internalHeaderLen + i*internalCellSize
}

func (n internal) child(i int) uint32 {
	return binary.BigEndian.Uint32(n.page[n.cellOffset(i):])
}

func (n internal) setChild(i int, c uint32) {
	binary.BigEndian.PutUint32(n.page[n.cellOffset(i):], c)
}

func (n internal) key(i int) uint64 {
	return binary.BigEndian.Uint64(n.page[n.cellOffset(i)+4:])
}

func (n internal) setKey(i int, k uint64) {
	binary.BigEndian.PutUint64(n.page[n.cellOffset(i)+4:], k)
}

// childAt returns child i, where i == numKeys means right_child. This lets
// a path stack record "which pointer did we follow" as a single index.
func (n internal) childAt(i int) uint32 {
	if i == n.numKeys() {
		return n.rightChild()
	}
	return n.child(i)
}

// search returns the index of the child that may hold k: the first i with
// key[i] >= k, or numKeys (meaning right_child) if k is above every key.
func (n internal) search(k uint64) int {
	return sort.Search(n.numKeys(), func(i int) bool { return n.key(i) >= k })
}
