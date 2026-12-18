package btree

import (
	"slices"
	"testing"
)

// Rolling back inserts that split leaves and internal nodes (and grew the
// root, allocating pages) restores the tree exactly: same keys, same page
// count, invariants intact. Then the same tree takes more inserts.
func TestRollbackAfterSplits(t *testing.T) {
	setLeafCapacity(t, 3)
	setInternalCapacity(t, 3)
	tree, p, path := newTree(t, 8)
	for _, k := range orderedKeys("random", 20, 1) {
		mustInsert(t, tree, k)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	keysBefore, _ := scan(t, tree)
	dumpBefore := dumpString(t, tree)
	countBefore := p.PageCount()
	depthBefore, _ := tree.Depth()

	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	for k := uint64(1000); k < 1200; k++ {
		mustInsert(t, tree, k)
	}
	for _, k := range keysBefore[:5] {
		if err := tree.Delete(k); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := tree.Depth(); d <= depthBefore || p.PageCount() <= countBefore {
		t.Fatalf("test setup: depth %d, pages %d; want the transaction to grow the tree", d, p.PageCount())
	}
	if err := p.Rollback(); err != nil {
		t.Fatal(err)
	}

	if p.PageCount() != countBefore {
		t.Errorf("page count %d, want %d", p.PageCount(), countBefore)
	}
	if got := dumpString(t, tree); got != dumpBefore {
		t.Errorf("tree after rollback:\n%s\nwant:\n%s", got, dumpBefore)
	}
	checkInvariants(t, tree)

	// The rolled-back tree keeps working, and survives reopen.
	for k := uint64(500); k < 540; k++ {
		mustInsert(t, tree, k)
	}
	checkInvariants(t, tree)
	want, _ := scan(t, tree)
	closePager(t, p)

	p = openPager(t, path)
	defer p.Close()
	tree, err := Open(p, tree.Root(), 8)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := scan(t, tree); !slices.Equal(got, want) {
		t.Errorf("after reopen: %d keys, want %d", len(got), len(want))
	}
	checkInvariants(t, tree)
}
