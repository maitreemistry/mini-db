package btree

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"testing"

	"minidb/internal/storage"
)

// usersValueSize is the users row size: 13 cells per leaf, the same shape
// as the real table.
const usersValueSize = 299

// leafStats follows the leaf chain and returns how many leaves there are
// and how many of them are empty.
func leafStats(t *testing.T, tree *BTree) (leaves, empty int) {
	t.Helper()
	_, pn, _, err := tree.findLeaf(0)
	if err != nil {
		t.Fatal(err)
	}
	for pn != 0 {
		l, err := tree.readLeaf(pn)
		if err != nil {
			t.Fatal(err)
		}
		leaves++
		if l.numCells() == 0 {
			empty++
		}
		pn = l.nextLeaf()
	}
	return leaves, empty
}

func checkAllGets(t *testing.T, tree *BTree, keys []uint64) {
	t.Helper()
	for _, k := range keys {
		v, err := tree.Get(k)
		if err != nil {
			t.Fatalf("Get(%d): %v", k, err)
		}
		if !bytes.Equal(v, valueFor(k, tree.ValueSize())) {
			t.Fatalf("Get(%d): wrong value", k)
		}
	}
}

func TestTenThousandInserts(t *testing.T) {
	for _, order := range []string{"random", "ascending", "descending"} {
		t.Run(order, func(t *testing.T) {
			tree, _, _ := newTree(t, usersValueSize)
			keys := orderedKeys(order, 10_000, 1)
			for _, k := range keys {
				mustInsert(t, tree, k)
			}
			checkInvariants(t, tree)

			got, _ := scan(t, tree)
			if want := slices.Sorted(slices.Values(keys)); !slices.Equal(got, want) {
				t.Fatalf("scan: %d keys, want %d sorted", len(got), len(want))
			}
			checkAllGets(t, tree, keys)

			d, err := tree.Depth()
			if err != nil {
				t.Fatal(err)
			}
			leaves, _ := leafStats(t, tree)
			t.Logf("%s: depth %d, %d leaves", order, d, leaves)
			// 10,000 keys need over 341 leaves (the most two levels allow).
			if d < 3 {
				t.Errorf("depth %d, want >= 3", d)
			}
		})
	}
}

func TestTinyCapacitiesDeepTrees(t *testing.T) {
	setLeafCapacity(t, 3)
	setInternalCapacity(t, 3)
	for _, order := range []string{"random", "ascending", "descending"} {
		t.Run(order, func(t *testing.T) {
			tree, _, _ := newTree(t, 8)
			keys := orderedKeys(order, 2000, 2)
			for i, k := range keys {
				mustInsert(t, tree, k)
				// Check often while the tree is small and every split is new.
				if i < 200 || i%250 == 0 {
					checkInvariants(t, tree)
				}
			}
			checkInvariants(t, tree)
			checkAllGets(t, tree, keys)
			d, _ := tree.Depth()
			t.Logf("%s: depth %d", order, d)
			if d < 7 {
				t.Errorf("depth %d, want >= 7", d)
			}
		})
	}
}

func TestReopenAfterTenThousand(t *testing.T) {
	tree, p, path := newTree(t, usersValueSize)
	keys := orderedKeys("random", 10_000, 3)
	for _, k := range keys {
		mustInsert(t, tree, k)
	}
	closePager(t, p)

	p = openPager(t, path)
	defer p.Close()
	tree, err := Open(p, 1, usersValueSize)
	if err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, tree)
	checkAllGets(t, tree, keys)
	if got, _ := scan(t, tree); len(got) != len(keys) {
		t.Errorf("scan after reopen: %d keys, want %d", len(got), len(keys))
	}
}

// Deleting half of 10,000 keys, including long runs that empty whole leaves,
// then checking Get, the scan, Seek into the emptied regions and past the
// end, and reinsertion.
func TestDeleteHalf(t *testing.T) {
	configs := []struct {
		name          string
		leaf, interna int
		valueSize     int
	}{
		{"real capacities", 0, 0, usersValueSize},
		{"tiny capacities", 3, 3, 8},
	}
	for _, cfg := range configs {
		t.Run(cfg.name, func(t *testing.T) {
			if cfg.leaf > 0 {
				setLeafCapacity(t, cfg.leaf)
				setInternalCapacity(t, cfg.interna)
			}
			tree, p, path := newTree(t, cfg.valueSize)
			keys := orderedKeys("random", 10_000, 4) // 10, 20, ..., 100000
			for _, k := range keys {
				mustInsert(t, tree, k)
			}

			// Delete: every other key, plus the whole run 20000..40000
			// (empties many leaves in the middle) and everything above
			// 95000 (empties the tail, so Seek there must be invalid).
			deleted := map[uint64]bool{}
			for _, k := range keys {
				if (k/10)%2 == 0 || (k >= 20_000 && k <= 40_000) || k > 95_000 {
					deleted[k] = true
				}
			}
			// Delete in random order, so leaves empty in no particular order.
			for _, k := range keys {
				if deleted[k] {
					if err := tree.Delete(k); err != nil {
						t.Fatalf("Delete(%d): %v", k, err)
					}
				}
			}
			checkInvariants(t, tree)
			_, empty := leafStats(t, tree)
			if empty == 0 {
				t.Fatal("no leaf became empty; the test doesn't cover empty leaves")
			}
			t.Logf("%d deleted, %d empty leaves", len(deleted), empty)

			var live []uint64
			for _, k := range slices.Sorted(slices.Values(keys)) {
				if deleted[k] {
					if _, err := tree.Get(k); !errors.Is(err, ErrKeyNotFound) {
						t.Fatalf("Get(deleted %d) = %v, want ErrKeyNotFound", k, err)
					}
					if err := tree.Delete(k); !errors.Is(err, ErrKeyNotFound) {
						t.Fatalf("Delete(deleted %d) again = %v, want ErrKeyNotFound", k, err)
					}
				} else {
					live = append(live, k)
				}
			}
			checkAllGets(t, tree, live)
			if got, _ := scan(t, tree); !slices.Equal(got, live) {
				t.Fatalf("scan after deletes: %d keys, want %d", len(got), len(live))
			}

			// Seek into the emptied run lands on the first live key after it.
			for _, k := range []uint64{19_995, 20_000, 25_555, 40_000} {
				c := tree.Cursor()
				if err := c.Seek(k); err != nil {
					t.Fatal(err)
				}
				if !c.Valid() || c.Key() != 40_010 {
					t.Errorf("Seek(%d): valid=%v, want 40010", k, c.Valid())
				}
			}
			// Into the emptied tail: nothing left.
			for _, k := range []uint64{94_995, 95_000, 99_999, ^uint64(0)} {
				c := tree.Cursor()
				if err := c.Seek(k); err != nil {
					t.Fatal(err)
				}
				if c.Valid() {
					t.Errorf("Seek(%d) valid at %d, want invalid", k, c.Key())
				}
			}
			// The cursor walks to the end across all the empty leaves.
			c := tree.Cursor()
			if err := c.Seek(94_000); err != nil {
				t.Fatal(err)
			}
			var tail []uint64
			for ; c.Valid(); c.Next() {
				tail = append(tail, c.Key())
			}
			if want := []uint64{94_010, 94_030, 94_050, 94_070, 94_090, 94_110}; !slices.Equal(tail[:6], want) || tail[len(tail)-1] != 94_990 {
				t.Errorf("tail scan from 94000 = %v...%d", tail[:6], tail[len(tail)-1])
			}

			// Survives reopen with empty leaves in it.
			closePager(t, p)
			p = openPager(t, path)
			defer p.Close()
			tree, err := Open(p, 1, cfg.valueSize)
			if err != nil {
				t.Fatal(err)
			}
			checkInvariants(t, tree)

			// Reinsert everything that was deleted: lands in the old
			// (possibly empty) leaves, splitting them as needed.
			for _, k := range keys {
				if deleted[k] {
					mustInsert(t, tree, k)
				}
			}
			checkInvariants(t, tree)
			if got, _ := scan(t, tree); len(got) != len(keys) {
				t.Errorf("after reinsert: %d keys, want %d", len(got), len(keys))
			}
			checkAllGets(t, tree, keys)
		})
	}
}

func TestDeleteAllThenReuse(t *testing.T) {
	setLeafCapacity(t, 3)
	setInternalCapacity(t, 3)
	tree, _, _ := newTree(t, 8)
	keys := orderedKeys("random", 300, 5)
	for _, k := range keys {
		mustInsert(t, tree, k)
	}
	for _, k := range keys {
		if err := tree.Delete(k); err != nil {
			t.Fatal(err)
		}
	}
	checkInvariants(t, tree)
	c := tree.Cursor()
	if err := c.First(); err != nil || c.Valid() {
		t.Fatalf("First on emptied tree: valid=%v err=%v", c.Valid(), err)
	}
	if leaves, empty := leafStats(t, tree); leaves != empty {
		t.Errorf("%d of %d leaves not empty", leaves-empty, leaves)
	}
	for _, k := range keys {
		mustInsert(t, tree, k)
	}
	checkInvariants(t, tree)
	checkAllGets(t, tree, keys)
}

func TestDeleteSingleLeaf(t *testing.T) {
	tree, p, _ := newTree(t, 4)
	for _, k := range []uint64{1, 2, 3, 4, 5} {
		if err := tree.Insert(k, []byte{byte(k), byte(k), byte(k), byte(k)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []uint64{1, 3, 5} { // first, middle, last cell
		if err := tree.Delete(k); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := scan(t, tree); !slices.Equal(got, []uint64{2, 4}) {
		t.Errorf("keys = %v, want [2 4]", got)
	}
	page, _ := p.Get(1)
	l := leaf{page: page, cellSize: 12}
	if l.numCells() != 2 {
		t.Fatalf("num_cells = %d", l.numCells())
	}
	// Freed cells are zeroed: nothing of 1, 3 or 5 remains past the end.
	if !bytes.Equal(page[l.cellOffset(2):], make([]byte, len(page)-l.cellOffset(2))) {
		t.Error("bytes after the last cell are not zero")
	}
}

func TestUpdate(t *testing.T) {
	setLeafCapacity(t, 4)
	setInternalCapacity(t, 3)
	tree, p, path := newTree(t, 8)
	keys := orderedKeys("random", 200, 6)
	for _, k := range keys {
		mustInsert(t, tree, k)
	}
	before := dumpString(t, tree)
	pages := p.PageCount()

	newVal := func(k uint64) []byte { return valueFor(k^0xFFFF, 8) }
	for _, k := range keys {
		if err := tree.Update(k, newVal(k)); err != nil {
			t.Fatalf("Update(%d): %v", k, err)
		}
	}
	// Keys, structure and page count are unchanged; only values changed.
	if dumpString(t, tree) != before || p.PageCount() != pages {
		t.Error("Update changed the tree's structure")
	}
	checkInvariants(t, tree)
	gotKeys, gotVals := scan(t, tree)
	for i, k := range gotKeys {
		if !bytes.Equal(gotVals[i], newVal(k)) {
			t.Fatalf("value of %d not updated", k)
		}
	}

	// Errors: missing key, deleted key, wrong value size.
	for _, k := range []uint64{0, 5, 2001, ^uint64(0)} {
		if err := tree.Update(k, newVal(k)); !errors.Is(err, ErrKeyNotFound) {
			t.Errorf("Update(missing %d) = %v, want ErrKeyNotFound", k, err)
		}
	}
	if err := tree.Delete(keys[0]); err != nil {
		t.Fatal(err)
	}
	if err := tree.Update(keys[0], newVal(keys[0])); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("Update(deleted) = %v, want ErrKeyNotFound", err)
	}
	if err := tree.Update(keys[1], make([]byte, 7)); err == nil {
		t.Error("Update with a 7-byte value succeeded")
	}

	// Survives reopen.
	closePager(t, p)
	p = openPager(t, path)
	defer p.Close()
	tree, err := Open(p, 1, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys[1:] {
		if v, err := tree.Get(k); err != nil || !bytes.Equal(v, newVal(k)) {
			t.Fatalf("Get(%d) after reopen: %v", k, err)
		}
	}
}

func TestCursorStaleAfterDeleteAndUpdate(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	for _, k := range []uint64{1, 2, 3} {
		mustInsert(t, tree, k)
	}
	for name, change := range map[string]func() error{
		"Delete": func() error { return tree.Delete(2) },
		"Update": func() error { return tree.Update(1, make([]byte, 8)) },
	} {
		t.Run(name, func(t *testing.T) {
			c := tree.Cursor()
			if err := c.First(); err != nil {
				t.Fatal(err)
			}
			if err := change(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if recover() == nil {
					t.Error("Next on a stale cursor did not panic")
				}
			}()
			c.Next()
		})
	}
}

// --- oracle test ---

var oracleSeed = flag.Int64("oracle.seed", 0, "run TestOracle with only this seed (0 = the fixed seeds)")

// TestOracle runs ~20,000 random operations against the tree and against a
// Go map holding the same data, and checks they always agree. The map is
// only the test's reference answer; the tree never uses it.
//
// Every failure message includes the seed. Rerun one with
//
//	go test ./internal/btree -run TestOracle -oracle.seed=N -v
func TestOracle(t *testing.T) {
	seeds := []int64{1, 2, 3}
	if *oracleSeed != 0 {
		seeds = []int64{*oracleSeed}
	}
	configs := []struct {
		name               string
		leaf, internalKeys int
		valueSize          int
		keySpace           int
	}{
		// The mix grows the tree (more inserts than deletes) so the real
		// capacities reach depth 3, while still deleting enough to empty
		// leaves.
		{"real capacities", 0, 0, usersValueSize, 1 << 30},
		{"tiny capacities", 3, 3, 8, 3000},
	}
	for _, cfg := range configs {
		for _, seed := range seeds {
			t.Run(fmt.Sprintf("%s/seed=%d", cfg.name, seed), func(t *testing.T) {
				if cfg.leaf > 0 {
					setLeafCapacity(t, cfg.leaf)
					setInternalCapacity(t, cfg.internalKeys)
				}
				runOracle(t, seed, cfg.valueSize, cfg.keySpace)
			})
		}
	}
}

func runOracle(t *testing.T, seed int64, valueSize, keySpace int) {
	const ops = 20_000
	const checkEvery = 300

	tree, p, path := newTree(t, valueSize)
	rng := rand.New(rand.NewSource(seed))
	oracle := map[uint64][]byte{}
	// live mirrors the oracle's keys in a slice, so a random existing key
	// can be picked in O(1); pos maps a key to its index in live.
	var live []uint64
	pos := map[uint64]int{}
	addLive := func(k uint64) {
		pos[k] = len(live)
		live = append(live, k)
	}
	removeLive := func(k uint64) { // swap with the last element, then shrink
		i, last := pos[k], live[len(live)-1]
		live[i], pos[last] = last, i
		live = live[:len(live)-1]
		delete(pos, k)
	}

	fail := func(op int, format string, args ...any) {
		t.Helper()
		t.Fatalf("seed %d, op %d: %s", seed, op, fmt.Sprintf(format, args...))
	}
	randomValue := func() []byte {
		v := make([]byte, valueSize)
		rng.Read(v)
		return v
	}
	// Half the time pick a key that exists, so deletes and updates hit.
	pickKey := func() uint64 {
		if len(live) > 0 && rng.Intn(2) == 0 {
			return live[rng.Intn(len(live))]
		}
		return uint64(rng.Intn(keySpace))
	}
	compareAll := func(op int) {
		t.Helper()
		keys, vals := scan(t, tree)
		want := slices.Sorted(maps.Keys(oracle))
		if !slices.Equal(keys, want) {
			fail(op, "scan has %d keys, oracle %d", len(keys), len(want))
		}
		for i, k := range keys {
			if !bytes.Equal(vals[i], oracle[k]) {
				fail(op, "value of key %d differs", k)
			}
		}
		checkInvariants(t, tree)
		if t.Failed() {
			fail(op, "invariants broken")
		}
	}

	for op := 1; op <= ops; op++ {
		k := pickKey()
		_, exists := oracle[k]
		switch r := rng.Intn(100); {
		case r < 55: // insert
			v := randomValue()
			err := tree.Insert(k, v)
			if exists {
				if !errors.Is(err, ErrDuplicateKey) {
					fail(op, "Insert(existing %d) = %v, want ErrDuplicateKey", k, err)
				}
			} else if err != nil {
				fail(op, "Insert(%d): %v", k, err)
			} else {
				oracle[k] = v
				addLive(k)
			}
		case r < 75: // delete
			err := tree.Delete(k)
			if exists {
				if err != nil {
					fail(op, "Delete(%d): %v", k, err)
				}
				delete(oracle, k)
				removeLive(k)
			} else if !errors.Is(err, ErrKeyNotFound) {
				fail(op, "Delete(missing %d) = %v, want ErrKeyNotFound", k, err)
			}
		case r < 85: // update
			v := randomValue()
			err := tree.Update(k, v)
			if exists {
				if err != nil {
					fail(op, "Update(%d): %v", k, err)
				}
				oracle[k] = v
			} else if !errors.Is(err, ErrKeyNotFound) {
				fail(op, "Update(missing %d) = %v, want ErrKeyNotFound", k, err)
			}
		case r < 93: // get
			v, err := tree.Get(k)
			if exists {
				if err != nil || !bytes.Equal(v, oracle[k]) {
					fail(op, "Get(%d) = %v, wrong value or error", k, err)
				}
			} else if !errors.Is(err, ErrKeyNotFound) {
				fail(op, "Get(missing %d) = %v, want ErrKeyNotFound", k, err)
			}
		default: // seek, then a few Next steps
			sorted := slices.Sorted(maps.Keys(oracle))
			i, _ := slices.BinarySearch(sorted, k)
			c := tree.Cursor()
			err := c.Seek(k)
			for step := 0; step < 4; step, i = step+1, i+1 {
				if err != nil {
					fail(op, "Seek(%d) step %d: %v", k, step, err)
				}
				if i >= len(sorted) {
					if c.Valid() {
						fail(op, "Seek(%d) step %d: valid at %d, want end", k, step, c.Key())
					}
					break
				}
				if !c.Valid() || c.Key() != sorted[i] {
					fail(op, "Seek(%d) step %d: valid=%v, want key %d", k, step, c.Valid(), sorted[i])
				}
				err = c.Next()
			}
		}
		if op%checkEvery == 0 {
			compareAll(op)
		}
	}
	compareAll(ops)

	// Finally, everything survives reopen.
	closePager(t, p)
	p = openPager(t, path)
	defer p.Close()
	var err error
	if tree, err = Open(p, 1, valueSize); err != nil {
		fail(ops, "reopen: %v", err)
	}
	compareAll(ops)
	d, _ := tree.Depth()
	t.Logf("seed %d: %d keys at the end, depth %d", seed, len(oracle), d)
}

// A child pointer of 0 (the file header page) is caught when a lookup
// follows it: page 0 starts with "MINIDB01", and 'M' is not a node type.
func TestZeroChildPointerIsCorrupt(t *testing.T) {
	setLeafCapacity(t, 4)
	tree, p, _ := newTree(t, 8)
	for k := uint64(1); k <= 40; k++ {
		mustInsert(t, tree, k)
	}
	root, err := tree.readInternal(1)
	if err != nil {
		t.Fatal(err)
	}
	if root.numKeys() < 2 {
		t.Fatalf("root has %d keys, want >= 2", root.numKeys())
	}
	firstMax := root.key(0) // child 0 holds keys 1..firstMax
	page, err := p.GetMut(1)
	if err != nil {
		t.Fatal(err)
	}
	internal{page: page}.setChild(0, 0) // damage only the first child pointer

	if _, err := tree.Get(1); !errors.Is(err, ErrCorruptNode) {
		t.Errorf("Get through the zero pointer = %v, want ErrCorruptNode", err)
	}
	// Keys under the other, undamaged pointers are still reachable.
	if _, err := tree.Get(firstMax + 1); err != nil {
		t.Errorf("Get(%d) under an intact pointer: %v", firstMax+1, err)
	}
}

// BenchmarkGet measures point lookups in a 3-level tree of users-sized rows.
func BenchmarkGet(b *testing.B) {
	path := b.TempDir() + "/bench.db"
	p, err := storage.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close()
	root, err := Create(p)
	if err != nil {
		b.Fatal(err)
	}
	tree, err := Open(p, root, usersValueSize)
	if err != nil {
		b.Fatal(err)
	}
	keys := orderedKeys("random", 10_000, 1)
	for _, k := range keys {
		if err := tree.Insert(k, valueFor(k, usersValueSize)); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		if _, err := tree.Get(keys[i%len(keys)]); err != nil {
			b.Fatal(err)
		}
	}
}
