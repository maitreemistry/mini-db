package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
)

// PageSize is the size of every page, in bytes. Page n lives at file
// offset n * PageSize.
const PageSize = 4096

// Page is one page of the database file.
type Page [PageSize]byte

// Header layout on page 0 (big-endian).
const (
	magic          = "MINIDB01"
	offMagic       = 0  // 8 bytes
	offPageSize    = 8  // uint32
	offPageCount   = 12 // uint32, includes page 0
	offCatalogRoot = 16 // uint32, 0 = none
)

// Errors returned by the pager. Check them with errors.Is.
var (
	ErrBadMagic       = errors.New("not a minidb file (bad magic)")
	ErrBadFileSize    = errors.New("file size is not a multiple of the page size")
	ErrBadHeader      = errors.New("corrupt header")
	ErrPageOutOfRange = errors.New("page out of range")
	ErrClosed         = errors.New("pager is closed")
)

// Pager reads and writes fixed-size pages of one database file and keeps
// every page it has touched in memory.
//
// The cache never evicts: once a page is loaded it stays until Close. The
// whole database fits in memory at this project's scale, and Phase 7's
// transactions rely on it (uncommitted changes live only in the cache).
//
// Pages change only in the cache. Nothing goes to disk until Close, which
// writes back exactly the pages marked dirty by GetMut or Allocate.
type Pager struct {
	file  *os.File
	cache map[uint32]*Page
	dirty map[uint32]bool
}

// Open opens the database file at path, creating it if needed. An empty
// file gets a fresh header (written on Close). A file that is too short,
// has the wrong magic, a bad header or a size that isn't a whole number of
// pages is rejected.
func Open(path string) (*Pager, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	p := &Pager{
		file:  f,
		cache: make(map[uint32]*Page),
		dirty: make(map[uint32]bool),
	}
	if err := p.loadHeader(); err != nil {
		// Close before returning: on Windows an open file can't be deleted,
		// so a leaked handle would break the caller's cleanup.
		f.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return p, nil
}

// loadHeader reads and checks page 0, or creates it for an empty file.
// Page 0 then stays in the cache for the pager's whole life, so PageCount
// and CatalogRoot never touch the disk.
func (p *Pager) loadHeader() error {
	info, err := p.file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()

	if size == 0 {
		h := new(Page) // new() returns a pointer to a zeroed Page
		copy(h[offMagic:], magic)
		binary.BigEndian.PutUint32(h[offPageSize:], PageSize)
		binary.BigEndian.PutUint32(h[offPageCount:], 1)
		// Catalog root stays 0. Marking the page dirty is what makes Close
		// write it, so a new file is valid only after a clean Close.
		p.cache[0] = h
		p.dirty[0] = true
		return nil
	}

	if size < PageSize {
		return fmt.Errorf("size %d: %w", size, ErrBadFileSize)
	}
	h := new(Page)
	if _, err := p.file.ReadAt(h[:], 0); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if string(h[offMagic:offMagic+len(magic)]) != magic {
		return ErrBadMagic
	}
	if ps := binary.BigEndian.Uint32(h[offPageSize:]); ps != PageSize {
		return fmt.Errorf("page size %d, want %d: %w", ps, PageSize, ErrBadHeader)
	}
	if size%PageSize != 0 {
		return fmt.Errorf("size %d: %w", size, ErrBadFileSize)
	}
	// The header must not claim pages the file doesn't have. A file longer
	// than the page count is allowed: those trailing pages are unused and
	// a later Allocate overwrites them.
	count := binary.BigEndian.Uint32(h[offPageCount:])
	if count == 0 || int64(count) > size/PageSize {
		return fmt.Errorf("page count %d for a %d-page file: %w", count, size/PageSize, ErrBadHeader)
	}
	p.cache[0] = h
	return nil
}

// Get returns page n for reading only. Never modify the returned page:
// the change would not be marked dirty, so Close would not save it (and in
// Phase 7 it would bypass the transaction). Use GetMut to modify a page.
//
// The pointer refers to the cached page itself, so later GetMut changes to
// page n are visible through it.
func (p *Pager) Get(n uint32) (*Page, error) {
	if p.file == nil {
		return nil, ErrClosed
	}
	if count := p.PageCount(); n >= count {
		return nil, fmt.Errorf("get page %d (page count %d): %w", n, count, ErrPageOutOfRange)
	}
	if pg, ok := p.cache[n]; ok {
		return pg, nil
	}
	pg := new(Page)
	// ReadAt may report io.EOF together with a full read at the end of the
	// file, so check the byte count rather than only the error.
	if k, err := p.file.ReadAt(pg[:], int64(n)*PageSize); k != PageSize {
		return nil, fmt.Errorf("read page %d: %w", n, err)
	}
	p.cache[n] = pg
	return pg, nil
}

// GetMut returns page n and marks it dirty. Call it before modifying a
// page; the modified page is written back on Close.
func (p *Pager) GetMut(n uint32) (*Page, error) {
	pg, err := p.Get(n)
	if err != nil {
		return nil, err
	}
	p.dirty[n] = true
	return pg, nil
}

// Allocate adds a zeroed page at the end of the file and returns its
// number and contents. The page is already dirty. The new page count is
// stored in page 0, which is the only record of it.
func (p *Pager) Allocate() (uint32, *Page, error) {
	if p.file == nil {
		return 0, nil, ErrClosed
	}
	n := p.PageCount()
	if n == math.MaxUint32 {
		return 0, nil, errors.New("allocate: database is full")
	}
	h, err := p.GetMut(0)
	if err != nil {
		return 0, nil, fmt.Errorf("allocate: %w", err)
	}
	pg := new(Page)
	p.cache[n] = pg
	p.dirty[n] = true
	binary.BigEndian.PutUint32(h[offPageCount:], n+1)
	return n, pg, nil
}

// PageCount returns the number of pages, page 0 included (0 after Close).
func (p *Pager) PageCount() uint32 {
	h, ok := p.cache[0]
	if !ok {
		return 0
	}
	return binary.BigEndian.Uint32(h[offPageCount:])
}

// CatalogRoot returns the catalog's root page, or 0 if there is none yet.
func (p *Pager) CatalogRoot() uint32 {
	h, ok := p.cache[0]
	if !ok {
		return 0
	}
	return binary.BigEndian.Uint32(h[offCatalogRoot:])
}

// SetCatalogRoot records the catalog's root page in the header.
func (p *Pager) SetCatalogRoot(n uint32) error {
	h, err := p.GetMut(0)
	if err != nil {
		return fmt.Errorf("set catalog root: %w", err)
	}
	binary.BigEndian.PutUint32(h[offCatalogRoot:], n)
	return nil
}

// Close writes every dirty page back to the file, fsyncs it and closes it.
// The file is closed even if writing fails, and the pager can't be used
// afterwards.
func (p *Pager) Close() error {
	if p.file == nil {
		return ErrClosed
	}
	flushErr := p.flush()
	closeErr := p.file.Close()
	p.file, p.cache, p.dirty = nil, nil, nil
	return errors.Join(flushErr, closeErr)
}

// flush writes the dirty pages in page order, then fsyncs. Without the
// Sync the data could still be sitting in the OS cache after Close
// returns, and a power cut would lose it. (A crash in the middle of flush
// can still leave a mix of old and new pages; Phase 7's WAL fixes that.)
func (p *Pager) flush() error {
	for _, n := range slices.Sorted(maps.Keys(p.dirty)) {
		if _, err := p.file.WriteAt(p.cache[n][:], int64(n)*PageSize); err != nil {
			return fmt.Errorf("write page %d: %w", n, err)
		}
	}
	if err := p.file.Sync(); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	clear(p.dirty)
	return nil
}
