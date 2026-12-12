package exec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// makeRows returns n distinct rows with ids from first upward. Every third
// row has a negative id and max-length strings, so pages hold a mix.
func makeRows(first, n int) []Row {
	rows := make([]Row, n)
	for i := range rows {
		id := first + i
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

func TestEmptyTable(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	if rows := mustRows(t, tbl); len(rows) != 0 {
		t.Errorf("new table has %d rows", len(rows))
	}
}

func TestInsertThenRows(t *testing.T) {
	tbl := mustOpen(t, dbPath(t))
	defer tbl.Close()
	want := []Row{
		{ID: 2, Username: "bob", Email: "bob@example.com"},
		{ID: -7, Username: "alice", Email: "alice@example.com"},
		{ID: 1, Username: "carol", Email: "carol@example.com"},
	}
	insertAll(t, tbl, want)
	// Rows come back in insertion order, not sorted by id (until Phase 3).
	if got := mustRows(t, tbl); !slices.Equal(got, want) {
		t.Errorf("Rows() = %v, want %v", got, want)
	}
}

// Persistence tests: write, Close, reopen with a new Table, then check.
func TestPersistence(t *testing.T) {
	tests := []struct {
		name      string
		rows      int
		wantPages uint32 // page count including page 0
	}{
		{"one row", 1, 2},
		{"one page exactly full", rowsPerPage, 2},
		{"first row of the second page", rowsPerPage + 1, 3},
		{"100 rows over several pages", 100, 1 + 8}, // ceil(100/13) = 8 data pages
		{"1000 rows", 1000, 1 + 77},                 // ceil(1000/13) = 77
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := dbPath(t)
			want := makeRows(1, tt.rows)

			tbl := mustOpen(t, path)
			insertAll(t, tbl, want)
			mustClose(t, tbl)

			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Size(); got != int64(tt.wantPages)*storage.PageSize {
				t.Errorf("file size %d, want %d pages", got, tt.wantPages)
			}

			tbl = mustOpen(t, path)
			defer tbl.Close()
			if got := tbl.pager.PageCount(); got != tt.wantPages {
				t.Errorf("PageCount() = %d, want %d", got, tt.wantPages)
			}
			if got := mustRows(t, tbl); !slices.Equal(got, want) {
				t.Errorf("after reopen: %d rows, want %d (or contents differ)", len(got), len(want))
			}
		})
	}
}

// Appending after a reopen must continue the partly filled last page,
// not start a new one, and survive another reopen.
func TestAppendAcrossReopens(t *testing.T) {
	path := dbPath(t)
	var want []Row
	for i, batch := range []int{100, 7, 6, 50} {
		rows := makeRows(len(want)+1, batch)
		tbl := mustOpen(t, path)
		insertAll(t, tbl, rows)
		mustClose(t, tbl)
		want = append(want, rows...)

		tbl = mustOpen(t, path)
		got := mustRows(t, tbl)
		pages := tbl.pager.PageCount()
		mustClose(t, tbl)
		if !slices.Equal(got, want) {
			t.Fatalf("after batch %d: got %d rows, want %d (or contents differ)", i, len(got), len(want))
		}
		// Pages are packed: no half-empty page in the middle.
		wantPages := uint32(1 + (len(want)+rowsPerPage-1)/rowsPerPage)
		if pages != wantPages {
			t.Errorf("after batch %d (%d rows): %d pages, want %d", i, len(want), pages, wantPages)
		}
	}
}

func TestRejectedRowChangesNothing(t *testing.T) {
	tests := []struct {
		name string
		rows int // rows already in the table: 0 = no data page, 13 = last page full
	}{
		{"empty table", 0},
		{"room on last page", 5},
		{"last page full", rowsPerPage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := dbPath(t)
			want := makeRows(1, tt.rows)
			tbl := mustOpen(t, path)
			insertAll(t, tbl, want)
			pagesBefore := tbl.pager.PageCount()

			for _, bad := range []Row{
				{ID: 99, Username: strings.Repeat("u", 33), Email: "e"},
				{ID: 99, Username: "u", Email: strings.Repeat("e", 256)},
			} {
				if err := tbl.Insert(bad); !errors.Is(err, ErrTextTooLong) {
					t.Fatalf("Insert(too long) = %v, want ErrTextTooLong", err)
				}
			}
			if got := tbl.pager.PageCount(); got != pagesBefore {
				t.Errorf("rejected insert changed page count %d -> %d", pagesBefore, got)
			}
			mustClose(t, tbl)

			tbl = mustOpen(t, path)
			defer tbl.Close()
			if got := mustRows(t, tbl); !slices.Equal(got, want) {
				t.Errorf("after reopen: %v, want %v", got, want)
			}
		})
	}
}

func TestCorruptRowCount(t *testing.T) {
	path := dbPath(t)
	tbl := mustOpen(t, path)
	insertAll(t, tbl, makeRows(1, 3))
	mustClose(t, tbl)

	// Overwrite page 1's num_rows on disk with an impossible value.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], rowsPerPage+1)
	_, err = f.WriteAt(b[:], storage.PageSize)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}

	tbl = mustOpen(t, path)
	defer tbl.Close()
	if _, err := tbl.Rows(); !errors.Is(err, ErrCorruptPage) {
		t.Errorf("Rows() error = %v, want ErrCorruptPage", err)
	}
	if err := tbl.Insert(Row{ID: 1}); !errors.Is(err, ErrCorruptPage) {
		t.Errorf("Insert error = %v, want ErrCorruptPage", err)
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
