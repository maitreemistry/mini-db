package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// dbPath returns a fresh database path in a per-test temp directory, which
// the testing package deletes after the test (so every file must be closed
// by then, or cleanup fails on Windows).
func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

// mustOpen opens a pager that is closed when the test ends, even if it
// fails first: on Windows an open file would make t.TempDir's cleanup fail
// and hide the real failure. Closing twice is harmless (ErrClosed).
func mustOpen(t *testing.T, path string) *Pager {
	t.Helper()
	p, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func mustClose(t *testing.T, p *Pager) {
	t.Helper()
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// fill writes a recognizable pattern for page n into pg.
func fill(pg *Page, n uint32) {
	for i := range pg {
		pg[i] = byte(int(n)*7 + i)
	}
}

func TestNewFileHeader(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	if got := p.PageCount(); got != 1 {
		t.Errorf("PageCount() = %d, want 1", got)
	}
	if got := p.CatalogRoot(); got != 0 {
		t.Errorf("CatalogRoot() = %d, want 0", got)
	}
	mustClose(t, p)

	// Check the exact bytes on disk, independent of the pager's own reader.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]byte, PageSize)
	copy(want, "MINIDB01")
	binary.BigEndian.PutUint32(want[8:], 4096) // page size
	binary.BigEndian.PutUint32(want[12:], 1)   // page count
	// [16:20] catalog root = 0, the rest zero.
	if !bytes.Equal(raw, want) {
		t.Errorf("file bytes: got %d bytes, first 24 = % x\nwant %d bytes, first 24 = % x",
			len(raw), raw[:min(24, len(raw))], len(want), want[:24])
	}

	// And the pager reads its own header back.
	p = mustOpen(t, path)
	defer p.Close()
	if p.PageCount() != 1 || p.CatalogRoot() != 0 {
		t.Errorf("after reopen: PageCount %d, CatalogRoot %d; want 1, 0", p.PageCount(), p.CatalogRoot())
	}
}

func TestOpenRejectsBadFiles(t *testing.T) {
	// header builds a page 0 with the given fields and magic.
	header := func(magic string, pageSize, pageCount uint32) []byte {
		b := make([]byte, PageSize)
		copy(b, magic)
		binary.BigEndian.PutUint32(b[8:], pageSize)
		binary.BigEndian.PutUint32(b[12:], pageCount)
		return b
	}
	tests := []struct {
		name    string
		content []byte
		wantErr error
	}{
		{"wrong magic", header("NOTMINI!", 4096, 1), ErrBadMagic},
		{"magic of another version", header("MINIDB02", 4096, 1), ErrBadMagic},
		{"text file", []byte("hello, this is not a database\n"), ErrBadFileSize},
		{"one byte", []byte{0}, ErrBadFileSize},
		{"one byte short of a page", make([]byte, PageSize-1), ErrBadFileSize},
		{"valid header plus a partial page", append(header("MINIDB01", 4096, 1), make([]byte, 100)...), ErrBadFileSize},
		{"valid header plus one byte", append(header("MINIDB01", 4096, 1), 0), ErrBadFileSize},
		{"wrong page size", header("MINIDB01", 8192, 1), ErrBadHeader},
		{"page count 0", header("MINIDB01", 4096, 0), ErrBadHeader},
		{"page count beyond file", header("MINIDB01", 4096, 2), ErrBadHeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := dbPath(t)
			if err := os.WriteFile(path, tt.content, 0o644); err != nil {
				t.Fatal(err)
			}
			p, err := Open(path)
			if err == nil {
				p.Close()
				t.Fatalf("Open succeeded, want %v", tt.wantErr)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Open error = %v, want %v", err, tt.wantErr)
			}
			// A rejected file must be closed and left untouched.
			if err := os.Remove(path); err != nil {
				t.Errorf("remove after failed Open (file left open?): %v", err)
			}
		})
	}
}

func TestOpenAcceptsTrailingUnusedPages(t *testing.T) {
	// A header that claims fewer pages than the file holds is fine: the
	// extra pages are unused space.
	path := dbPath(t)
	b := make([]byte, 3*PageSize)
	copy(b, "MINIDB01")
	binary.BigEndian.PutUint32(b[8:], PageSize)
	binary.BigEndian.PutUint32(b[12:], 1)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	p := mustOpen(t, path)
	defer p.Close()
	if got := p.PageCount(); got != 1 {
		t.Errorf("PageCount() = %d, want 1", got)
	}
	if _, err := p.Get(1); !errors.Is(err, ErrPageOutOfRange) {
		t.Errorf("Get(1) error = %v, want ErrPageOutOfRange", err)
	}
}

func TestAllocatePersists(t *testing.T) {
	const pages = 50
	path := dbPath(t)

	p := mustOpen(t, path)
	for want := uint32(1); want <= pages; want++ {
		n, pg, err := p.Allocate()
		if err != nil {
			t.Fatalf("Allocate: %v", err)
		}
		if n != want {
			t.Fatalf("Allocate returned page %d, want %d", n, want)
		}
		if *pg != (Page{}) {
			t.Fatalf("page %d from Allocate is not zeroed", n)
		}
		fill(pg, n) // Allocate's page is already dirty: no GetMut needed
		if got := p.PageCount(); got != n+1 {
			t.Fatalf("PageCount() = %d after allocating page %d", got, n)
		}
	}
	mustClose(t, p)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != (pages+1)*PageSize {
		t.Errorf("file size %d, want %d", info.Size(), (pages+1)*PageSize)
	}

	p = mustOpen(t, path)
	defer p.Close()
	if got := p.PageCount(); got != pages+1 {
		t.Fatalf("PageCount() after reopen = %d, want %d", got, pages+1)
	}
	for n := uint32(1); n <= pages; n++ {
		pg, err := p.Get(n)
		if err != nil {
			t.Fatalf("Get(%d): %v", n, err)
		}
		var want Page
		fill(&want, n)
		if *pg != want {
			t.Errorf("page %d contents differ after reopen", n)
		}
	}
}

func TestGetMutChangesPersist(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	for range 3 {
		if _, _, err := p.Allocate(); err != nil {
			t.Fatal(err)
		}
	}
	mustClose(t, p)

	// Reopen so pages 1–3 come from disk, not from Allocate's cache entry.
	p = mustOpen(t, path)
	pg, err := p.GetMut(2)
	if err != nil {
		t.Fatal(err)
	}
	copy(pg[100:], "hello page two")
	mustClose(t, p)

	p = mustOpen(t, path)
	defer p.Close()
	pg, err = p.Get(2)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(pg[100:114]); got != "hello page two" {
		t.Errorf("page 2 [100:114] = %q after reopen", got)
	}
	for _, n := range []uint32{1, 3} {
		pg, err := p.Get(n)
		if err != nil {
			t.Fatal(err)
		}
		if *pg != (Page{}) {
			t.Errorf("page %d changed but was never modified", n)
		}
	}
}

// Close writes back only dirty pages. To see that, change page 1 on disk
// behind the pager's back after the pager has cached it with Get: a clean
// cached copy must not overwrite it.
func TestCloseWritesOnlyDirtyPages(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	if _, _, err := p.Allocate(); err != nil {
		t.Fatal(err)
	}
	mustClose(t, p)

	p = mustOpen(t, path)
	if _, err := p.Get(1); err != nil { // cached, but clean
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("external"), PageSize); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	mustClose(t, p)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw[PageSize : PageSize+8]); got != "external" {
		t.Errorf("clean page 1 was written back on Close: got %q", got)
	}
}

func TestGetReturnsCachedPage(t *testing.T) {
	p := mustOpen(t, dbPath(t))
	defer p.Close()
	n, _, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	mut, err := p.GetMut(n)
	if err != nil {
		t.Fatal(err)
	}
	mut[0] = 42
	ro, err := p.Get(n)
	if err != nil {
		t.Fatal(err)
	}
	if ro != mut {
		t.Error("Get and GetMut returned different *Page for the same page")
	}
	if ro[0] != 42 {
		t.Errorf("Get sees %d, want the GetMut change 42", ro[0])
	}
}

func TestSetCatalogRootPersists(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	if _, _, err := p.Allocate(); err != nil {
		t.Fatal(err)
	}
	if err := p.SetCatalogRoot(1); err != nil {
		t.Fatal(err)
	}
	if got := p.CatalogRoot(); got != 1 {
		t.Errorf("CatalogRoot() = %d, want 1", got)
	}
	mustClose(t, p)

	p = mustOpen(t, path)
	defer p.Close()
	if got := p.CatalogRoot(); got != 1 {
		t.Errorf("CatalogRoot() after reopen = %d, want 1", got)
	}
	if got := p.PageCount(); got != 2 {
		t.Errorf("PageCount() after reopen = %d, want 2", got)
	}
}

func TestPageOutOfRange(t *testing.T) {
	p := mustOpen(t, dbPath(t))
	defer p.Close()
	if _, _, err := p.Allocate(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []uint32{2, 3, 1000, ^uint32(0)} {
		if _, err := p.Get(n); !errors.Is(err, ErrPageOutOfRange) {
			t.Errorf("Get(%d) error = %v, want ErrPageOutOfRange", n, err)
		}
		if _, err := p.GetMut(n); !errors.Is(err, ErrPageOutOfRange) {
			t.Errorf("GetMut(%d) error = %v, want ErrPageOutOfRange", n, err)
		}
	}
}

func TestUseAfterClose(t *testing.T) {
	p := mustOpen(t, dbPath(t))
	mustClose(t, p)
	if _, err := p.Get(0); !errors.Is(err, ErrClosed) {
		t.Errorf("Get after Close: %v, want ErrClosed", err)
	}
	if _, err := p.GetMut(0); !errors.Is(err, ErrClosed) {
		t.Errorf("GetMut after Close: %v, want ErrClosed", err)
	}
	if _, _, err := p.Allocate(); !errors.Is(err, ErrClosed) {
		t.Errorf("Allocate after Close: %v, want ErrClosed", err)
	}
	if err := p.SetCatalogRoot(1); !errors.Is(err, ErrClosed) {
		t.Errorf("SetCatalogRoot after Close: %v, want ErrClosed", err)
	}
	if err := p.Close(); !errors.Is(err, ErrClosed) {
		t.Errorf("second Close: %v, want ErrClosed", err)
	}
}

func TestCloseWithoutChangesKeepsFile(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	n, pg, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	fill(pg, n)
	mustClose(t, p)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Open, read everything, close: the file must be byte-for-byte equal.
	p = mustOpen(t, path)
	for i := range p.PageCount() {
		if _, err := p.Get(i); err != nil {
			t.Fatal(err)
		}
	}
	mustClose(t, p)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("file changed after a read-only open/close")
	}
}
