package btree

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// setInternalCapacity lowers the internal node capacity for one test.
func setInternalCapacity(t *testing.T, n int) {
	old := internalCapacityOverride
	internalCapacityOverride = n
	t.Cleanup(func() { internalCapacityOverride = old })
}

// orderedKeys returns n keys (10, 20, ...) in the named order.
func orderedKeys(order string, n int, seed int64) []uint64 {
	keys := make([]uint64, n)
	for i := range keys {
		keys[i] = uint64(i+1) * 10
	}
	switch order {
	case "ascending":
	case "descending":
		slices.Reverse(keys)
	case "random":
		rng := rand.New(rand.NewSource(seed))
		rng.Shuffle(n, func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	default:
		panic("unknown order " + order)
	}
	return keys
}

func dumpString(t *testing.T, tree *BTree) string {
	t.Helper()
	var b strings.Builder
	if err := tree.Dump(&b, func(k uint64) string { return fmt.Sprint(k) }); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	return b.String()
}

// The first split, for each insert order and several leaf capacities:
// a full root leaf plus one key becomes a root (same page) with one key
// over two leaves.
func TestFirstSplit(t *testing.T) {
	capacities := []struct {
		name      string
		valueSize int
		override  int
		capacity  int
	}{
		{"users rows", 299, 0, 13},
		{"index (no value)", 0, 0, 510},
		{"max value size", MaxValueSize, 0, 3},
		{"capacity 4", 8, 4, 4},
	}
	for _, c := range capacities {
		for _, order := range []string{"ascending", "descending", "random"} {
			t.Run(c.name+"/"+order, func(t *testing.T) {
				if c.override > 0 {
					setLeafCapacity(t, c.override)
				}
				tree, p, _ := newTree(t, c.valueSize)
				keys := orderedKeys(order, c.capacity+1, 42)

				for _, k := range keys[:c.capacity] {
					mustInsert(t, tree, k)
				}
				if d, _ := tree.Depth(); d != 1 {
					t.Fatalf("depth %d with a full leaf, want 1", d)
				}
				pagesBefore := p.PageCount()

				mustInsert(t, tree, keys[c.capacity]) // the split
				checkInvariants(t, tree)

				if d, _ := tree.Depth(); d != 2 {
					t.Errorf("depth %d after the split, want 2", d)
				}
				// Root split allocates the moved-down copy and the new right leaf.
				if got := p.PageCount(); got != pagesBefore+2 {
					t.Errorf("page count %d, want %d", got, pagesBefore+2)
				}
				if tree.Root() != 1 {
					t.Errorf("root moved to page %d", tree.Root())
				}
				root, err := tree.readInternal(1)
				if err != nil {
					t.Fatalf("root after split is not an internal node: %v", err)
				}
				if root.numKeys() != 1 {
					t.Fatalf("root has %d keys, want 1", root.numKeys())
				}
				leftPage, rightPage := root.child(0), root.rightChild()
				left, err := tree.readLeaf(leftPage)
				if err != nil {
					t.Fatal(err)
				}
				right, err := tree.readLeaf(rightPage)
				if err != nil {
					t.Fatal(err)
				}

				total := c.capacity + 1
				wantLeft := (total + 1) / 2 // ceil(total/2)
				if left.numCells() != wantLeft || right.numCells() != total-wantLeft {
					t.Errorf("split %d/%d, want %d/%d", left.numCells(), right.numCells(), wantLeft, total-wantLeft)
				}
				// The root's key is the left half's largest key.
				if got, want := root.key(0), left.key(left.numCells()-1); got != want {
					t.Errorf("root key %d, want left max %d", got, want)
				}
				if left.nextLeaf() != rightPage || right.nextLeaf() != 0 {
					t.Errorf("leaf chain: left.next = %d, right.next = %d; want %d, 0",
						left.nextLeaf(), right.nextLeaf(), rightPage)
				}
				for _, k := range keys {
					v, err := tree.Get(k)
					if err != nil {
						t.Fatalf("Get(%d): %v", k, err)
					}
					if !bytes.Equal(v, valueFor(k, c.valueSize)) {
						t.Fatalf("Get(%d): wrong value", k)
					}
				}
				if err := tree.Insert(keys[0], valueFor(keys[0], c.valueSize)); !errors.Is(err, ErrDuplicateKey) {
					t.Errorf("duplicate after split: %v", err)
				}
			})
		}
	}
}

// The exact tree after each insert of 1..6 with 4 cells per leaf.
func TestSplitStepByStep(t *testing.T) {
	setLeafCapacity(t, 4)
	tree, _, _ := newTree(t, 8)
	steps := []string{
		"leaf page 1 (1 cells)\n  - 1\n",
		"leaf page 1 (2 cells)\n  - 1\n  - 2\n",
		"leaf page 1 (3 cells)\n  - 1\n  - 2\n  - 3\n",
		"leaf page 1 (4 cells)\n  - 1\n  - 2\n  - 3\n  - 4\n",
		// 5 cells don't fit: root contents move to page 2, which splits
		// into page 2 (1,2,3) and new page 3 (4,5).
		"internal page 1 (1 keys)\n" +
			"  leaf page 2 (3 cells)\n    - 1\n    - 2\n    - 3\n" +
			"  key 3\n" +
			"  leaf page 3 (2 cells)\n    - 4\n    - 5\n",
		"internal page 1 (1 keys)\n" +
			"  leaf page 2 (3 cells)\n    - 1\n    - 2\n    - 3\n" +
			"  key 3\n" +
			"  leaf page 3 (3 cells)\n    - 4\n    - 5\n    - 6\n",
	}
	for i, want := range steps {
		mustInsert(t, tree, uint64(i+1))
		if got := dumpString(t, tree); got != want {
			t.Fatalf("after inserting %d:\n%s\nwant:\n%s", i+1, got, want)
		}
		checkInvariants(t, tree)
	}
}

// A split of a leaf that the parent reaches through a cell (not through
// right_child): the cell's key shrinks to leftMax and a new cell with the
// old key is inserted after it.
func TestSplitMiddleChild(t *testing.T) {
	setLeafCapacity(t, 4)
	tree, _, _ := newTree(t, 8)
	for _, k := range []uint64{10, 20, 30, 40, 50, 60} {
		mustInsert(t, tree, k)
	}
	// Now: root [page 2 | key 30 | page 3], page 2 = 10,20,30.
	mustInsert(t, tree, 15)
	mustInsert(t, tree, 25) // page 2 = 10,15,20,25,30 -> split
	want := "internal page 1 (2 keys)\n" +
		"  leaf page 2 (3 cells)\n    - 10\n    - 15\n    - 20\n" +
		"  key 20\n" +
		"  leaf page 4 (2 cells)\n    - 25\n    - 30\n" +
		"  key 30\n" +
		"  leaf page 3 (3 cells)\n    - 40\n    - 50\n    - 60\n"
	if got := dumpString(t, tree); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	checkInvariants(t, tree)
}

// Many splits at the real capacity, staying within two levels.
func TestManySplitsDepth2(t *testing.T) {
	for _, order := range []string{"ascending", "descending", "random"} {
		t.Run(order, func(t *testing.T) {
			tree, _, _ := newTree(t, 299)
			keys := orderedKeys(order, 2000, 7)
			for _, k := range keys {
				mustInsert(t, tree, k)
			}
			checkInvariants(t, tree)
			if d, _ := tree.Depth(); d != 2 {
				t.Errorf("depth %d, want 2", d)
			}
			for _, k := range keys {
				if v, err := tree.Get(k); err != nil || !bytes.Equal(v, valueFor(k, 299)) {
					t.Fatalf("Get(%d): %v", k, err)
				}
			}
			got, _ := scan(t, tree)
			want := slices.Sorted(slices.Values(keys))
			if !slices.Equal(got, want) {
				t.Errorf("scan returned %d keys, want %d sorted", len(got), len(want))
			}
		})
	}
}

// Signed ids, negatives included, through splits.
func TestSplitSignedKeys(t *testing.T) {
	setLeafCapacity(t, 4)
	tree, _, _ := newTree(t, 4)
	rng := rand.New(rand.NewSource(3))
	ids := rng.Perm(60)
	var want []int32
	for _, v := range ids {
		id := int32(v - 30)
		mustInsert(t, tree, intKey(id))
		want = append(want, id)
	}
	checkInvariants(t, tree)
	slices.Sort(want)
	keys, _ := scan(t, tree)
	var got []int32
	for _, k := range keys {
		got = append(got, DecodeInt(uint32(k)))
	}
	if !slices.Equal(got, want) {
		t.Errorf("scan = %v\nwant   %v", got, want)
	}
}

// Seek must find the first key >= k even when it lives in a later leaf.
func TestSeekAcrossLeaves(t *testing.T) {
	setLeafCapacity(t, 4)
	tree, _, _ := newTree(t, 8)
	var keys []uint64
	for _, k := range orderedKeys("random", 40, 11) {
		mustInsert(t, tree, k*2) // even keys 20..800
		keys = append(keys, k*2)
	}
	slices.Sort(keys)
	for k := uint64(0); k <= 802; k++ {
		c := tree.Cursor()
		if err := c.Seek(k); err != nil {
			t.Fatal(err)
		}
		i, _ := slices.BinarySearch(keys, k) // oracle: first key >= k
		if i == len(keys) {
			if c.Valid() {
				t.Errorf("Seek(%d) valid at %d, want invalid", k, c.Key())
			}
			continue
		}
		if !c.Valid() || c.Key() != keys[i] {
			t.Errorf("Seek(%d): valid=%v, want key %d", k, c.Valid(), keys[i])
		}
	}
}

// The first internal split, worked out by hand. Leaves hold 3 cells and
// internal nodes 2 keys; keys 1..8 go in ascending order.
//
//	after 4: root [p2 |2| p3]                     leaves p2[1 2] p3[3 4]
//	after 6: root [p2 |2| p3 |4| p4]              p4[5 6]
//	after 8: p4 splits into p4[5 6] p5[7 8], so the root would need keys
//	         [2 4 6] (3 > 2): the root moves down to p6 and splits with
//	         m = 3/2 = 1: p6 keeps [p2 |2| p3], key 4 moves up, new p7
//	         gets [p4 |6| p5]. Root = [p6 |4| p7].
func TestInternalSplitStepByStep(t *testing.T) {
	setLeafCapacity(t, 3)
	setInternalCapacity(t, 2)
	tree, _, _ := newTree(t, 8)
	for k := uint64(1); k <= 8; k++ {
		mustInsert(t, tree, k)
		checkInvariants(t, tree)
	}
	want := `internal page 1 (1 keys)
  internal page 6 (1 keys)
    leaf page 2 (2 cells)
      - 1
      - 2
    key 2
    leaf page 3 (2 cells)
      - 3
      - 4
  key 4
  internal page 7 (1 keys)
    leaf page 4 (2 cells)
      - 5
      - 6
    key 6
    leaf page 5 (2 cells)
      - 7
      - 8
`
	if got := dumpString(t, tree); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if d, _ := tree.Depth(); d != 3 {
		t.Errorf("depth %d, want 3", d)
	}
}

func TestInternalCapacityOverrideTooSmall(t *testing.T) {
	setInternalCapacity(t, 1)
	path := filepath.Join(t.TempDir(), "tree.db")
	p := openPager(t, path)
	defer p.Close()
	root, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p, root, 8); err == nil {
		t.Error("Open with internal capacity 1 succeeded")
	}
}

func TestSplitPersistence(t *testing.T) {
	tree, p, path := newTree(t, 299)
	keys := orderedKeys("random", 1500, 9)
	for _, k := range keys {
		mustInsert(t, tree, k)
	}
	before := dumpString(t, tree)
	closePager(t, p)

	p = openPager(t, path)
	defer p.Close()
	tree, err := Open(p, 1, 299)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, tree)
	if after := dumpString(t, tree); after != before {
		t.Error("tree structure changed across reopen")
	}
	for _, k := range keys {
		if v, err := tree.Get(k); err != nil || !bytes.Equal(v, valueFor(k, 299)) {
			t.Fatalf("Get(%d) after reopen: %v", k, err)
		}
	}
	// And it keeps growing after reopen.
	for k := uint64(1); k < 300; k += 10 {
		mustInsert(t, tree, k)
	}
	checkInvariants(t, tree)
}
