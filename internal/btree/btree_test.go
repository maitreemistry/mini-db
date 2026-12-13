package btree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minidb/internal/storage"
)

// --- helpers ---

func openPager(t *testing.T, path string) *storage.Pager {
	t.Helper()
	p, err := storage.Open(path)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	return p
}

func closePager(t *testing.T, p *storage.Pager) {
	t.Helper()
	if err := p.Close(); err != nil {
		t.Fatalf("pager Close: %v", err)
	}
}

// newTree creates a tree in a fresh file. The pager is closed when the
// test ends (needed for t.TempDir cleanup on Windows).
func newTree(t *testing.T, valueSize int) (*BTree, *storage.Pager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tree.db")
	p := openPager(t, path)
	t.Cleanup(func() { p.Close() }) // error ignored: the test may have closed it already
	root, err := Create(p)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	tree, err := Open(p, root, valueSize)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return tree, p, path
}

// setLeafCapacity lowers the leaf capacity for one test and restores it.
func setLeafCapacity(t *testing.T, n int) {
	old := leafCapacityOverride
	leafCapacityOverride = n
	t.Cleanup(func() { leafCapacityOverride = old })
}

// valueFor makes a recognizable value of size n for key k.
func valueFor(k uint64, n int) []byte {
	v := make([]byte, n)
	for i := range v {
		v[i] = byte(k) + byte(i)
	}
	return v
}

func intKey(v int32) uint64 { return uint64(EncodeInt(v)) }

// scan returns every key and value in cursor order.
func scan(t *testing.T, tree *BTree) ([]uint64, [][]byte) {
	t.Helper()
	var keys []uint64
	var vals [][]byte
	c := tree.Cursor()
	for err := c.First(); c.Valid() || err != nil; err = c.Next() {
		if err != nil {
			t.Fatalf("cursor: %v", err)
		}
		keys = append(keys, c.Key())
		vals = append(vals, c.Value())
	}
	return keys, vals
}

func mustInsert(t *testing.T, tree *BTree, k uint64) {
	t.Helper()
	if err := tree.Insert(k, valueFor(k, tree.ValueSize())); err != nil {
		t.Fatalf("Insert(%d): %v", k, err)
	}
}

// --- tests ---

func TestCreateWritesEmptyRootLeaf(t *testing.T) {
	_, p, _ := newTree(t, 299)
	page, err := p.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	var want storage.Page
	want[0] = 1 // leaf
	want[1] = 1 // is_root
	if *page != want {
		t.Errorf("new root header = % x, want % x", page[:10], want[:10])
	}
}

func TestCapacity(t *testing.T) {
	tests := []struct {
		valueSize int
		want      int
	}{
		{299, 13}, // users row: (4096-10)/307
		{0, 510},  // index trees: (4096-10)/8
		{8, 255},
		{704, 5}, // catalog row
		{MaxValueSize, 3},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.valueSize), func(t *testing.T) {
			tree, _, _ := newTree(t, tt.valueSize)
			if got := tree.MaxLeafCells(); got != tt.want {
				t.Errorf("MaxLeafCells() = %d, want %d", got, tt.want)
			}
		})
	}
	if MaxValueSize != 1354 {
		t.Errorf("MaxValueSize = %d, want 1354", MaxValueSize)
	}
}

func TestOutOfOrderInsertsComeBackSorted(t *testing.T) {
	ids := []int32{7, -5, 0, 2147483647, -2147483648, 3, -1, 100, 1, -100, 42, -42, 13}
	tree, _, _ := newTree(t, 299)
	for _, id := range ids {
		mustInsert(t, tree, intKey(id))
	}
	keys, vals := scan(t, tree)

	want := slices.Clone(ids)
	slices.Sort(want) // signed sort: negatives first
	var got []int32
	for i, k := range keys {
		got = append(got, DecodeInt(uint32(k)))
		if !bytes.Equal(vals[i], valueFor(k, 299)) {
			t.Errorf("value under id %d is wrong", got[i])
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("scan order = %v\nwant         %v", got, want)
	}
}

func TestDuplicateKey(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	for _, k := range []uint64{5, 1, 9} {
		mustInsert(t, tree, k)
	}
	for _, k := range []uint64{1, 5, 9} {
		err := tree.Insert(k, make([]byte, 8)) // different value, same key
		if !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("Insert(%d) again: %v, want ErrDuplicateKey", k, err)
		}
		if err != nil && err.Error() != "duplicate key" {
			t.Errorf("message %q, want %q", err.Error(), "duplicate key")
		}
	}
	keys, vals := scan(t, tree)
	if !slices.Equal(keys, []uint64{1, 5, 9}) {
		t.Errorf("keys after duplicates = %v", keys)
	}
	for i, k := range keys {
		if !bytes.Equal(vals[i], valueFor(k, 8)) {
			t.Errorf("duplicate insert overwrote the value of key %d", k)
		}
	}
}

func TestFillLeafToCapacity(t *testing.T) {
	tests := []struct {
		name      string
		valueSize int
		override  int
		capacity  int
	}{
		{"users rows", 299, 0, 13},
		{"max value size", MaxValueSize, 0, 3},
		{"no value", 0, 0, 510},
		{"capacity override 3", 299, 3, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.override > 0 {
				setLeafCapacity(t, tt.override)
			}
			tree, _, _ := newTree(t, tt.valueSize)
			// Insert in shuffled order so every slot position gets used.
			rng := rand.New(rand.NewSource(1))
			keys := make([]uint64, tt.capacity)
			for i := range keys {
				keys[i] = uint64(i * 10)
			}
			rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
			for _, k := range keys {
				mustInsert(t, tree, k)
			}

			got, vals := scan(t, tree)
			if len(got) != tt.capacity || !slices.IsSorted(got) {
				t.Fatalf("full leaf scan: %d keys, sorted=%v", len(got), slices.IsSorted(got))
			}
			for i, k := range got {
				if !bytes.Equal(vals[i], valueFor(k, tt.valueSize)) {
					t.Fatalf("value of key %d damaged by shifting", k)
				}
			}

			// A duplicate into a full leaf is rejected without splitting.
			if err := tree.Insert(10, valueFor(10, tt.valueSize)); !errors.Is(err, ErrDuplicateKey) {
				t.Errorf("duplicate into full leaf: %v, want ErrDuplicateKey", err)
			}
			if d, _ := tree.Depth(); d != 1 {
				t.Errorf("depth %d after a rejected duplicate, want 1", d)
			}
			// One more new key splits the leaf.
			mustInsert(t, tree, 5)
			checkInvariants(t, tree)
			if d, _ := tree.Depth(); d != 2 {
				t.Errorf("depth %d after overfilling a leaf, want 2", d)
			}
			if after, _ := scan(t, tree); len(after) != tt.capacity+1 {
				t.Errorf("after split: %d keys, want %d", len(after), tt.capacity+1)
			}
		})
	}
}

func TestInsertWrongValueSize(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	for _, n := range []int{0, 7, 9} {
		if err := tree.Insert(1, make([]byte, n)); err == nil {
			t.Errorf("Insert with %d-byte value into 8-byte tree succeeded", n)
		}
	}
}

func TestGet(t *testing.T) {
	tree, _, _ := newTree(t, 16)
	for _, k := range []uint64{30, 10, 20} {
		mustInsert(t, tree, k)
	}
	for _, k := range []uint64{10, 20, 30} {
		v, err := tree.Get(k)
		if err != nil {
			t.Fatalf("Get(%d): %v", k, err)
		}
		if !bytes.Equal(v, valueFor(k, 16)) {
			t.Errorf("Get(%d) = % x", k, v)
		}
		v[0] ^= 0xFF // must not change the stored value
	}
	if v, _ := tree.Get(10); !bytes.Equal(v, valueFor(10, 16)) {
		t.Error("changing Get's result changed the tree")
	}
	for _, k := range []uint64{0, 15, 31, ^uint64(0)} {
		if _, err := tree.Get(k); !errors.Is(err, ErrKeyNotFound) {
			t.Errorf("Get(%d) = %v, want ErrKeyNotFound", k, err)
		}
	}
}

func TestSeek(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	for _, k := range []uint64{30, 10, 20} {
		mustInsert(t, tree, k)
	}
	tests := []struct {
		seek uint64
		want []uint64 // keys from Seek to the end; empty = invalid at once
	}{
		{0, []uint64{10, 20, 30}},  // before the first key
		{10, []uint64{10, 20, 30}}, // exactly the first key
		{11, []uint64{20, 30}},     // between keys
		{20, []uint64{20, 30}},
		{29, []uint64{30}},
		{30, []uint64{30}}, // exactly the last key
		{31, nil},          // past the last key
		{^uint64(0), nil},  // largest possible key
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.seek), func(t *testing.T) {
			c := tree.Cursor()
			var got []uint64
			for err := c.Seek(tt.seek); c.Valid() || err != nil; err = c.Next() {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, c.Key())
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Seek(%d) then Next: %v, want %v", tt.seek, got, tt.want)
			}
		})
	}
}

func TestSeekSignedKeys(t *testing.T) {
	tree, _, _ := newTree(t, 4)
	for _, id := range []int32{-10, 0, 10} {
		mustInsert(t, tree, intKey(id))
	}
	c := tree.Cursor()
	if err := c.Seek(intKey(-3)); err != nil || !c.Valid() {
		t.Fatalf("Seek(-3): valid=%v err=%v", c.Valid(), err)
	}
	if got := DecodeInt(uint32(c.Key())); got != 0 {
		t.Errorf("Seek(-3) landed on %d, want 0", got)
	}
	if err := c.Seek(intKey(-2147483648)); err != nil || DecodeInt(uint32(c.Key())) != -10 {
		t.Errorf("Seek(min int32) should land on -10")
	}
}

func TestEmptyTreeCursor(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	c := tree.Cursor()
	if c.Valid() {
		t.Error("new cursor is valid before First")
	}
	if err := c.First(); err != nil || c.Valid() {
		t.Errorf("First on empty tree: valid=%v err=%v", c.Valid(), err)
	}
	if err := c.Seek(5); err != nil || c.Valid() {
		t.Errorf("Seek on empty tree: valid=%v err=%v", c.Valid(), err)
	}
}

func TestZeroSizeValues(t *testing.T) {
	tree, _, _ := newTree(t, 0)
	for _, k := range []uint64{3, 1, 2} {
		if err := tree.Insert(k, nil); err != nil {
			t.Fatal(err)
		}
	}
	keys, vals := scan(t, tree)
	if !slices.Equal(keys, []uint64{1, 2, 3}) {
		t.Errorf("keys = %v", keys)
	}
	for _, v := range vals {
		if len(v) != 0 {
			t.Errorf("value = % x, want empty", v)
		}
	}
}

func TestCursorPanicsAfterModification(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	mustInsert(t, tree, 1)
	mustInsert(t, tree, 3)
	c := tree.Cursor()
	if err := c.First(); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, tree, 2) // shifts key 3, so the cursor's index is stale

	for name, use := range map[string]func(){
		"Key":   func() { c.Key() },
		"Value": func() { c.Value() },
		"Next":  func() { c.Next() },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("%s on a stale cursor did not panic", name)
				}
			}()
			use()
		})
	}

	// Re-positioning makes it usable again.
	if err := c.First(); err != nil || c.Key() != 1 {
		t.Error("cursor not usable after First")
	}
}

func TestCursorPanicsWhenInvalid(t *testing.T) {
	tree, _, _ := newTree(t, 8)
	c := tree.Cursor()
	defer func() {
		if recover() == nil {
			t.Error("Key on an invalid cursor did not panic")
		}
	}()
	c.Key()
}

// The leaf layout on disk, byte for byte.
func TestLeafLayout(t *testing.T) {
	tree, p, _ := newTree(t, 4)
	for _, k := range []uint64{0x0303, 0x0101, 0x0202} {
		if err := tree.Insert(k, []byte{byte(k), byte(k), byte(k), byte(k)}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := p.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		1,          // node type: leaf
		1,          // is_root
		0, 0, 0, 3, // num_cells = 3
		0, 0, 0, 0, // next_leaf = none
		0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, // cell 0: key 0x0101, value
		0, 0, 0, 0, 0, 0, 2, 2, 2, 2, 2, 2, // cell 1
		0, 0, 0, 0, 0, 0, 3, 3, 3, 3, 3, 3, // cell 2
	}
	if !bytes.Equal(page[:len(want)], want) {
		t.Errorf("leaf bytes\n got % x\nwant % x", page[:len(want)], want)
	}
	if !bytes.Equal(page[len(want):], make([]byte, storage.PageSize-len(want))) {
		t.Error("bytes after the last cell are not zero")
	}
}

func TestPersistence(t *testing.T) {
	tree, p, path := newTree(t, 299)
	ids := []int32{5, -3, 12, 0, -2147483648, 99}
	for _, id := range ids {
		mustInsert(t, tree, intKey(id))
	}
	before, beforeVals := scan(t, tree)
	closePager(t, p)

	p = openPager(t, path)
	defer p.Close()
	tree, err := Open(p, 1, 299)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	after, afterVals := scan(t, tree)
	if !slices.Equal(after, before) {
		t.Errorf("keys after reopen = %v, want %v", after, before)
	}
	for i := range after {
		if !bytes.Equal(afterVals[i], beforeVals[i]) {
			t.Errorf("value %d differs after reopen", i)
		}
	}
	for _, id := range ids {
		if _, err := tree.Get(intKey(id)); err != nil {
			t.Errorf("Get(%d) after reopen: %v", id, err)
		}
	}
	// The reopened tree still rejects duplicates and accepts new keys.
	if err := tree.Insert(intKey(5), make([]byte, 299)); !errors.Is(err, ErrDuplicateKey) {
		t.Errorf("duplicate after reopen: %v", err)
	}
	mustInsert(t, tree, intKey(7))
	if keys, _ := scan(t, tree); len(keys) != len(ids)+1 {
		t.Errorf("after inserting 7: %d keys", len(keys))
	}
}

func TestOpenRejects(t *testing.T) {
	tests := []struct {
		name      string
		valueSize int
		damage    func(page *storage.Page) // applied to page 1, nil = none
		wantErr   error                    // nil = any error
	}{
		{"negative value size", -1, nil, nil},
		{"value size too big", MaxValueSize + 1, nil, nil},
		{"zeroed page (not a leaf, not a root)", 8, func(p *storage.Page) { clear(p[:]) }, ErrCorruptNode},
		{"not marked root", 8, func(p *storage.Page) { p[offIsRoot] = 0 }, ErrCorruptNode},
		{"internal node type, no keys", 8, func(p *storage.Page) { p[offNodeType] = nodeInternal }, ErrCorruptNode},
		{"internal root, child is page 0", 8, func(p *storage.Page) {
			initInternal(p, true, 1)
			internal{page: p}.insertCellForTest(0, 0, 5)
		}, ErrCorruptNode},
		{"internal root, child is itself", 8, func(p *storage.Page) {
			initInternal(p, true, 1)
			internal{page: p}.insertCellForTest(0, 1, 5)
		}, ErrCorruptNode},
		{"internal root, child past the end", 8, func(p *storage.Page) {
			initInternal(p, true, 99)
			internal{page: p}.insertCellForTest(0, 1, 5)
		}, ErrCorruptNode},
		{"unknown node type", 8, func(p *storage.Page) { p[offNodeType] = 7 }, ErrCorruptNode},
		{"too many cells", 8, func(p *storage.Page) { binary.BigEndian.PutUint32(p[offNumCells:], 256) }, ErrCorruptNode},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, p, _ := newTree(t, 8)
			if tt.damage != nil {
				page, err := p.GetMut(1)
				if err != nil {
					t.Fatal(err)
				}
				tt.damage(page)
			}
			_, err := Open(p, 1, tt.valueSize)
			if err == nil {
				t.Fatal("Open succeeded")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("Open error = %v, want %v", err, tt.wantErr)
			}
		})
	}
	t.Run("root page out of range", func(t *testing.T) {
		_, p, _ := newTree(t, 8)
		if _, err := Open(p, 2, 8); !errors.Is(err, storage.ErrPageOutOfRange) {
			t.Errorf("Open(page 2) = %v, want ErrPageOutOfRange", err)
		}
	})
}

func TestDump(t *testing.T) {
	tree, _, _ := newTree(t, 4)
	for _, id := range []int32{3, -1, 10} {
		mustInsert(t, tree, intKey(id))
	}
	var out strings.Builder
	err := tree.Dump(&out, func(k uint64) string { return fmt.Sprint(DecodeInt(uint32(k))) })
	if err != nil {
		t.Fatal(err)
	}
	want := "leaf page 1 (3 cells)\n  - -1\n  - 3\n  - 10\n"
	if out.String() != want {
		t.Errorf("Dump =\n%s\nwant\n%s", out.String(), want)
	}
}

// insertCellForTest appends a raw cell to an internal node (test helper for
// building damaged pages).
func (n internal) insertCellForTest(i int, child uint32, k uint64) {
	n.setNumKeys(i + 1)
	n.setChild(i, child)
	n.setKey(i, k)
}
