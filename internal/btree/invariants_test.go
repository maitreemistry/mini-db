package btree

import (
	"slices"
	"testing"
)

// checkInvariants walks the whole tree and fails the test if any B+ tree
// rule is broken:
//
//   - only the root page has is_root set; no page is reached twice
//   - cells in every node are strictly increasing
//   - every key lies inside the range its parent gives it: greater than the
//     separator to its left, at most the separator to its right
//   - internal nodes have at least one key
//   - all leaves are at the same depth
//   - the next_leaf chain visits exactly the leaves, left to right, and
//     ends with 0, so a scan sees every key once, in order
func checkInvariants(t *testing.T, tree *BTree) {
	t.Helper()
	var (
		leaves    []uint32
		keys      []uint64
		seen      = map[uint32]bool{}
		leafDepth = -1
	)

	// bound is an optional key limit; ok=false means "no limit".
	type bound struct {
		key uint64
		ok  bool
	}
	inRange := func(k uint64, lo, hi bound) bool {
		return (!lo.ok || k > lo.key) && (!hi.ok || k <= hi.key)
	}

	var walk func(pn uint32, lo, hi bound, depth int)
	walk = func(pn uint32, lo, hi bound, depth int) {
		if seen[pn] {
			t.Fatalf("page %d is reached twice", pn)
		}
		seen[pn] = true
		page, err := tree.pager.Get(pn)
		if err != nil {
			t.Fatalf("page %d: %v", pn, err)
		}
		wantRoot := byte(0)
		if pn == tree.root {
			wantRoot = 1
		}
		if page[offIsRoot] != wantRoot {
			t.Errorf("page %d: is_root = %d, want %d", pn, page[offIsRoot], wantRoot)
		}

		if page[offNodeType] == nodeLeaf {
			l, err := tree.readLeaf(pn)
			if err != nil {
				t.Fatalf("leaf %d: %v", pn, err)
			}
			if leafDepth == -1 {
				leafDepth = depth
			} else if depth != leafDepth {
				t.Errorf("leaf %d at depth %d, other leaves at %d", pn, depth, leafDepth)
			}
			for i := range l.numCells() {
				k := l.key(i)
				if i > 0 && k <= l.key(i-1) {
					t.Errorf("leaf %d: key %d at cell %d is not above %d", pn, k, i, l.key(i-1))
				}
				if !inRange(k, lo, hi) {
					t.Errorf("leaf %d: key %d outside its range (%v, %v]", pn, k, lo, hi)
				}
				keys = append(keys, k)
			}
			leaves = append(leaves, pn)
			return
		}

		in, err := tree.readInternal(pn)
		if err != nil {
			t.Fatalf("internal %d: %v", pn, err)
		}
		if in.numKeys() == 0 {
			t.Errorf("internal %d has no keys", pn)
		}
		for i := range in.numKeys() {
			k := in.key(i)
			if i > 0 && k <= in.key(i-1) {
				t.Errorf("internal %d: key %d at cell %d is not above %d", pn, k, i, in.key(i-1))
			}
			if !inRange(k, lo, hi) {
				t.Errorf("internal %d: separator %d outside its range (%v, %v]", pn, k, lo, hi)
			}
		}
		// Child i gets (key[i-1], key[i]]; the first child inherits lo and
		// right_child inherits hi.
		for i := range in.numKeys() + 1 {
			childLo, childHi := lo, hi
			if i > 0 {
				childLo = bound{in.key(i - 1), true}
			}
			if i < in.numKeys() {
				childHi = bound{in.key(i), true}
			}
			walk(in.childAt(i), childLo, childHi, depth+1)
		}
	}
	walk(tree.root, bound{}, bound{}, 1)

	// The leaf chain must visit the same leaves in the same order.
	var chain []uint32
	for pn := leaves[0]; pn != 0; {
		if len(chain) > len(leaves) {
			t.Fatalf("leaf chain is longer than the %d leaves (loop?)", len(leaves))
		}
		chain = append(chain, pn)
		l, err := tree.readLeaf(pn)
		if err != nil {
			t.Fatalf("leaf chain page %d: %v", pn, err)
		}
		pn = l.nextLeaf()
	}
	if !slices.Equal(chain, leaves) {
		t.Errorf("leaf chain %v, tree order %v", chain, leaves)
	}

	// And a cursor scan (which follows the chain) sees every key once, in order.
	if got, _ := scan(t, tree); !slices.Equal(got, keys) {
		t.Errorf("cursor scan has %d keys, tree walk %d (or order differs)", len(got), len(keys))
	}
	if d, err := tree.Depth(); err != nil || d != leafDepth {
		t.Errorf("Depth() = %d, %v; leaves are at depth %d", d, err, leafDepth)
	}
}
