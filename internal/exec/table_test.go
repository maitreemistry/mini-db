package exec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minidb/internal/btree"
	"minidb/internal/storage"
)

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

func mustOpen(t *testing.T, path string) *Table {
	t.Helper()
	tbl, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	return tbl
}

func mustClose(t *testing.T, tbl *Table) {
	t.Helper()
	if err := tbl.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func mustRows(t *testing.T, tbl *Table) []Row {
	t.Helper()
	rows, err := tbl.Rows()
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	return rows
}

func insertAll(t *testing.T, tbl *Table, rows []Row) {
	t.Helper()
	for _, r := range rows {
		if err := tbl.Insert(r); err != nil {
			t.Fatalf("Insert(%v): %v", r, err)
		}
	}
}

// sortedByID returns a copy of rows sorted by id: the order Rows returns.
func sortedByID(rows []Row) []Row {
	s := slices.Clone(rows)
	slices.SortFunc(s, func(a, b Row) int { return int(a.ID) - int(b.ID) })
	return s
}

// makeRows returns n distinct rows in a scrambled id order, with every
// third id negative and using max-length strings.
func makeRows(n int) []Row {
	rows := make([]Row, n)
	for i := range rows {
		id := (i*7)%n + 1 // a permutation of 1..n when n isn't a multiple of 7
		r := Row{ID: int32(id), Username: fmt.Sprintf("user%d", id), Email: fmt.Sprintf("user%d@example.com", id)}
		if id%3 == 0 {
			r.ID = int32(-id)
			r.Username = fmt.Sprintf("%-32d", id)
			r.Email = strings.Repeat("e", 255-len(r.Username)) + r.Username
		}
		rows[i] = r
	}
	return rows
}

// maxRows is how many rows fit before the single root leaf is full.
const maxRows = 13

func TestEmptyTable(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	if rows := mustRows(t, tbl); len(rows) != 0 {
		t.Errorf("new table has %d rows", len(rows))
	}
}

func TestRowsSortedByID(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	in := []Row{
		{ID: 2, Username: "bob", Email: "bob@example.com"},
		{ID: -7, Username: "alice", Email: "alice@example.com"},
		{ID: 2147483647, Username: "max", Email: "max@x"},
		{ID: 1, Username: "carol", Email: "carol@example.com"},
		{ID: -2147483648, Username: "min", Email: "min@x"},
		{ID: 0, Username: "zero", Email: "zero@x"},
	}
	insertAll(t, tbl, in)
	want := []Row{in[4], in[1], in[5], in[3], in[0], in[2]}
	if got := mustRows(t, tbl); !slices.Equal(got, want) {
		t.Errorf("Rows() = %v\nwant     %v", got, want)
	}
}

func TestDuplicateID(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	first := Row{ID: 5, Username: "first", Email: "f@x"}
	insertAll(t, tbl, []Row{first})
	err := tbl.Insert(Row{ID: 5, Username: "second", Email: "s@x"})
	if !errors.Is(err, btree.ErrDuplicateKey) {
		t.Fatalf("Insert duplicate = %v, want btree.ErrDuplicateKey", err)
	}
	if want := "id 5: duplicate key"; err.Error() != want {
		t.Errorf("error message %q, want %q", err.Error(), want)
	}
	if got := mustRows(t, tbl); !slices.Equal(got, []Row{first}) {
		t.Errorf("duplicate changed the table: %v", got)
	}
}

func TestLeafFull(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	rows := makeRows(maxRows)
	insertAll(t, tbl, rows)
	err := tbl.Insert(Row{ID: 1000, Username: "one", Email: "too@many"})
	if !errors.Is(err, btree.ErrLeafFull) {
		t.Fatalf("Insert row %d = %v, want btree.ErrLeafFull", maxRows+1, err)
	}
	if got := mustRows(t, tbl); !slices.Equal(got, sortedByID(rows)) {
		t.Errorf("rows changed by the failed insert")
	}
}

// Persistence tests: write, Close, reopen with a new Table, then check.
func TestPersistence(t *testing.T) {
	for _, n := range []int{1, 5, maxRows} {
		t.Run(fmt.Sprintf("%d rows", n), func(t *testing.T) {
			path := dbPath(t)
			rows := makeRows(n)
			tbl := mustOpen(t, path)
			insertAll(t, tbl, rows)
			mustClose(t, tbl)

			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Size(); got != 2*storage.PageSize {
				t.Errorf("file size %d, want 2 pages (header + root leaf)", got)
			}

			tbl = mustOpen(t, path)
			defer tbl.Close()
			if got := mustRows(t, tbl); !slices.Equal(got, sortedByID(rows)) {
				t.Errorf("after reopen: %v\nwant %v", got, sortedByID(rows))
			}
			if err := tbl.Insert(rows[0]); !errors.Is(err, btree.ErrDuplicateKey) {
				t.Errorf("duplicate after reopen: %v, want ErrDuplicateKey", err)
			}
		})
	}
}

func TestAppendAcrossReopens(t *testing.T) {
	path := dbPath(t)
	all := makeRows(maxRows)
	var want []Row
	for _, batch := range [][]Row{all[:4], all[4:5], all[5:]} {
		tbl := mustOpen(t, path)
		insertAll(t, tbl, batch)
		mustClose(t, tbl)
		want = append(want, batch...)

		tbl = mustOpen(t, path)
		got := mustRows(t, tbl)
		mustClose(t, tbl)
		if !slices.Equal(got, sortedByID(want)) {
			t.Fatalf("after %d rows: got %v", len(want), got)
		}
	}
}

func TestRejectedRowChangesNothing(t *testing.T) {
	path := dbPath(t)
	want := makeRows(5)
	tbl := mustOpen(t, path)
	insertAll(t, tbl, want)
	for _, bad := range []Row{
		{ID: 99, Username: strings.Repeat("u", 33), Email: "e"},
		{ID: 99, Username: "u", Email: strings.Repeat("e", 256)},
	} {
		if err := tbl.Insert(bad); !errors.Is(err, ErrTextTooLong) {
			t.Fatalf("Insert(too long) = %v, want ErrTextTooLong", err)
		}
	}
	mustClose(t, tbl)

	tbl = mustOpen(t, path)
	defer tbl.Close()
	if got := mustRows(t, tbl); !slices.Equal(got, sortedByID(want)) {
		t.Errorf("after reopen: %v", got)
	}
}

// The id lives in both the key and the row; Rows must notice a mismatch.
func TestKeyRowMismatchIsCorrupt(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	var buf [RowSize]byte
	if err := (Row{ID: 6, Username: "a", Email: "b"}).Serialize(buf[:]); err != nil {
		t.Fatal(err)
	}
	if err := tbl.tree.Insert(keyOf(5), buf[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := tbl.Rows(); !errors.Is(err, ErrCorruptRow) {
		t.Errorf("Rows() = %v, want ErrCorruptRow", err)
	}
}

func TestConstants(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	want := Constants{RowSize: 299, LeafHeaderSize: 10, LeafCellSize: 307, MaxLeafCells: 13}
	if got := tbl.Constants(); got != want {
		t.Errorf("Constants() = %+v, want %+v", got, want)
	}
}

func TestOpenRejectsNonDatabase(t *testing.T) {
	path := dbPath(t)
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	tbl, err := Open(path)
	if err == nil {
		tbl.Close()
		t.Fatal("Open succeeded on a non-database file")
	}
	if !errors.Is(err, storage.ErrBadFileSize) {
		t.Errorf("Open error = %v, want storage.ErrBadFileSize", err)
	}
}

// A file whose page 1 isn't a root leaf (for example the flat data page
// format used before the B+ tree) is rejected, and the file is closed.
func TestOpenRejectsNonTreePage1(t *testing.T) {
	path := dbPath(t)
	p, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, page, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	page[3] = 3 // [num_rows uint32 = 3]: byte 0 = 0 reads as an internal node
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	tbl, err := Open(path)
	if err == nil {
		tbl.Close()
		t.Fatal("Open succeeded")
	}
	if !errors.Is(err, btree.ErrCorruptNode) {
		t.Errorf("Open error = %v, want btree.ErrCorruptNode", err)
	}
	if err := os.Remove(path); err != nil {
		t.Errorf("file left open after failed Open: %v", err)
	}
}
