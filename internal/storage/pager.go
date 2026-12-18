package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"

	"minidb/internal/txn"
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
	ErrTxnOpen        = errors.New("transaction already open")
	ErrNoTxn          = errors.New("no open transaction")
	// ErrFailed wraps the cause after a commit or checkpoint failed partway.
	// The pager then refuses all work: memory may no longer match what is
	// durable. Reopening the file returns to the last committed state.
	ErrFailed = errors.New("pager failed, reopen the database")
)

// checkpointPages is the WAL size, in page records, past which a commit
// triggers a checkpoint. A variable so tests can lower it.
var checkpointPages = 1000

// Pager reads and writes fixed-size pages of one database file and keeps
// every page it has touched in memory.
//
// The cache never evicts: once a page is loaded it stays until Close. The
// whole database fits in memory at this project's scale, and transactions
// rely on it (uncommitted changes live only in the cache).
//
// Pages change only in the cache. Every change belongs to a transaction:
// an explicit one (Begin ... Commit or Rollback), or else the implicit one
// that collects changes made without Begin and is committed by the next
// Begin, Commit, Checkpoint or Close. Commit appends the touched pages to
// the WAL and fsyncs it; nothing is written to the .db file until a
// checkpoint copies the committed pages there.
type Pager struct {
	file    *os.File
	walPath string
	wal     *txn.WAL
	cache   map[uint32]*Page

	// The current transaction (explicit or implicit).
	inTxn     bool             // an explicit transaction is open
	touched   map[uint32]bool  // pages changed or allocated in it
	before    map[uint32]*Page // explicit only: page contents before its first GetMut
	allocated map[uint32]bool  // pages allocated in it (no before-image: rollback drops them)
	txid      uint64           // id of the last commit since the last checkpoint

	// Pages committed to the WAL but not yet copied to the .db file.
	unflushed map[uint32]bool

	failed error // set by a failed commit or checkpoint; see ErrFailed
}

// Open opens the database file at path, creating it if needed, and
// recovers committed transactions from its WAL. An empty file with an
// empty WAL gets a fresh header. A file that is too short, has the wrong
// magic, a bad header or a size that isn't a whole number of pages is
// rejected.
func Open(path string) (*Pager, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	p := &Pager{
		file:      f,
		walPath:   path + "-wal",
		cache:     make(map[uint32]*Page),
		touched:   make(map[uint32]bool),
		before:    make(map[uint32]*Page),
		allocated: make(map[uint32]bool),
		unflushed: make(map[uint32]bool),
	}
	if err := p.open(); err != nil {
		// Close before returning: on Windows an open file can't be deleted,
		// so a leaked handle would break the caller's cleanup.
		if p.wal != nil {
			p.wal.Close()
		}
		f.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return p, nil
}

// open loads page 0, runs recovery and checks the file, in the order that
// makes a crash at any point recoverable:
//
//  1. Check the magic in the file's page 0, so a file that isn't a minidb
//     database is rejected before its "WAL" is read or touched.
//  2. Recover: load every committed page from the WAL into the cache.
//  3. Checkpoint: write those pages to the .db file and empty the WAL.
//  4. Only now check the file size. A crash in the middle of an earlier
//     checkpoint can leave a torn last page (a partial page at the end of
//     the file); its full image is in the WAL, so step 3 rewrote it whole.
//     Checking the size first would reject a database that is fine.
//
// Page 0 then stays in the cache for the pager's whole life, so PageCount
// and CatalogRoot never touch the disk.
func (p *Pager) open() error {
	size, err := p.fileSize()
	if err != nil {
		return err
	}

	// 1. Page 0 in the file. A file shorter than a page has no readable
	// header: either it is new (size 0) or a crash tore the very first
	// checkpoint, and then page 0 must come from the WAL.
	var fileHeader *Page
	if size >= PageSize {
		fileHeader = new(Page) // new() returns a pointer to a zeroed Page
		if _, err := p.file.ReadAt(fileHeader[:], 0); err != nil {
			return fmt.Errorf("read header: %w", err)
		}
		if err := checkHeader(fileHeader); err != nil {
			return err
		}
	}

	// 2. Recovery. A missing WAL means there is nothing to recover; it is
	// created after the checks below, so a rejected file doesn't get one.
	if _, err := os.Stat(p.walPath); err == nil {
		if p.wal, err = txn.Open(p.walPath); err != nil {
			return err
		}
		rec, err := p.wal.Recover()
		if err != nil {
			return err
		}
		for n, data := range rec.Pages {
			pg := new(Page)
			copy(pg[:], data)
			p.cache[n] = pg
			p.unflushed[n] = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	switch {
	case p.cache[0] != nil:
		// The WAL holds a newer page 0 than the file: check it the same way.
		if err := checkHeader(p.cache[0]); err != nil {
			return fmt.Errorf("page 0 in the WAL: %w", err)
		}
	case len(p.unflushed) > 0:
		// Every first commit logs page 0 (the new header, or the page count
		// of any allocation), so committed pages without it in a file with
		// no header can't come from the pager.
		if fileHeader == nil {
			return fmt.Errorf("WAL has pages but no header: %w", ErrBadHeader)
		}
		p.cache[0] = fileHeader
	case size == 0:
		h := new(Page)
		copy(h[offMagic:], magic)
		binary.BigEndian.PutUint32(h[offPageSize:], PageSize)
		binary.BigEndian.PutUint32(h[offPageCount:], 1)
		// Catalog root stays 0. The new header is a change of the implicit
		// transaction, so the first commit (at the latest, Close) logs it
		// and the checkpoint writes it.
		p.cache[0] = h
		p.touched[0] = true
		return p.openWAL()
	case fileHeader == nil:
		return fmt.Errorf("size %d: %w", size, ErrBadFileSize)
	default:
		p.cache[0] = fileHeader
	}

	// 3. Checkpoint. It also empties a WAL that held only a torn or damaged
	// transaction: left there, it would hide every later commit from the
	// next recovery, which stops at the first bad transaction.
	if p.wal != nil {
		if err := p.checkpoint(); err != nil {
			return err
		}
	}

	// 4. The file checks, now that the file holds every committed page.
	if size, err = p.fileSize(); err != nil {
		return err
	}
	if size%PageSize != 0 {
		return fmt.Errorf("size %d: %w", size, ErrBadFileSize)
	}
	// The header must not claim pages the file doesn't have. A file longer
	// than the page count is allowed: those trailing pages are unused and
	// a later Allocate overwrites them.
	if count := p.PageCount(); count == 0 || int64(count) > size/PageSize {
		return fmt.Errorf("page count %d for a %d-page file: %w", count, size/PageSize, ErrBadHeader)
	}
	return p.openWAL()
}

// openWAL opens (creating) the WAL, unless recovery already opened it.
func (p *Pager) openWAL() error {
	if p.wal != nil {
		return nil
	}
	var err error
	p.wal, err = txn.Open(p.walPath)
	return err
}

func (p *Pager) fileSize() (int64, error) {
	info, err := p.file.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// checkHeader checks the magic and page size of a page 0.
func checkHeader(h *Page) error {
	if string(h[offMagic:offMagic+len(magic)]) != magic {
		return ErrBadMagic
	}
	if ps := binary.BigEndian.Uint32(h[offPageSize:]); ps != PageSize {
		return fmt.Errorf("page size %d, want %d: %w", ps, PageSize, ErrBadHeader)
	}
	return nil
}

// Get returns page n for reading only. Never modify the returned page:
// the change would not join the transaction, so it would never be logged
// or saved, and Rollback couldn't undo it. Use GetMut to modify a page.
//
// The pointer refers to the cached page itself, so later GetMut changes to
// page n are visible through it.
func (p *Pager) Get(n uint32) (*Page, error) {
	if err := p.usable(); err != nil {
		return nil, err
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

// GetMut returns page n and adds it to the current transaction. Call it
// before modifying a page.
//
// In an explicit transaction the first GetMut of a page saves a copy of
// it (the before-image) for Rollback, unless the page was allocated in
// this transaction: rollback simply drops those. Later GetMuts of the same
// page save nothing, so the before-image is the page as it was when the
// transaction started.
func (p *Pager) GetMut(n uint32) (*Page, error) {
	pg, err := p.Get(n)
	if err != nil {
		return nil, err
	}
	if p.inTxn && !p.touched[n] {
		img := *pg // copies the whole 4096-byte array
		p.before[n] = &img
	}
	p.touched[n] = true
	return pg, nil
}

// Allocate adds a zeroed page at the end of the file and returns its
// number and contents. It is already part of the current transaction. The new page count is
// stored in page 0, which is the only record of it.
func (p *Pager) Allocate() (uint32, *Page, error) {
	if err := p.usable(); err != nil {
		return 0, nil, err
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
	p.touched[n] = true
	p.allocated[n] = true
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

// usable returns the error that stops the pager from working, if any.
func (p *Pager) usable() error {
	if p.file == nil {
		return ErrClosed
	}
	return p.failed
}

// fail records err as the reason the pager can no longer be used.
func (p *Pager) fail(err error) error {
	p.failed = fmt.Errorf("%w: %w", ErrFailed, err)
	return p.failed
}

// InTxn reports whether an explicit transaction is open.
func (p *Pager) InTxn() bool { return p.inTxn }

// Begin starts an explicit transaction. Changes made before it without
// Begin (the implicit transaction) are committed first, so Rollback can
// never undo them.
func (p *Pager) Begin() error {
	if err := p.usable(); err != nil {
		return err
	}
	if p.inTxn {
		return ErrTxnOpen
	}
	if err := p.commit(); err != nil {
		return err
	}
	p.inTxn = true
	return nil
}

// Commit commits the explicit transaction, or the implicit one if none is
// open. It returns only after the WAL has been fsynced: from then on the
// changes survive a crash. A transaction that touched no pages writes
// nothing and doesn't Sync.
//
// If the commit leaves more than 1000 page records in the WAL, a
// checkpoint follows.
func (p *Pager) Commit() error {
	if err := p.usable(); err != nil {
		return err
	}
	if err := p.commit(); err != nil {
		return err
	}
	if p.wal.PageRecords() > checkpointPages {
		return p.checkpoint()
	}
	return nil
}

// commit writes the current transaction to the WAL and ends it.
func (p *Pager) commit() error {
	if len(p.touched) > 0 {
		pages := make([]txn.PageImage, 0, len(p.touched))
		for _, n := range slices.Sorted(maps.Keys(p.touched)) {
			pages = append(pages, txn.PageImage{No: n, Data: p.cache[n][:]})
		}
		p.txid++
		// A failed write or Sync leaves the WAL ending in a partial or
		// unsynced transaction, and the cache holding changes that may not
		// be durable. Rather than guess, stop: recovery on the next open
		// keeps exactly the transactions whose COMMIT made it to disk.
		if err := p.wal.AppendTxn(p.txid, pages); err != nil {
			return p.fail(fmt.Errorf("commit: %w", err))
		}
		if err := p.wal.Sync(); err != nil {
			return p.fail(fmt.Errorf("commit: %w", err))
		}
		for n := range p.touched {
			p.unflushed[n] = true
		}
	}
	p.endTxn()
	return nil
}

// endTxn forgets the current transaction's bookkeeping.
func (p *Pager) endTxn() {
	p.inTxn = false
	clear(p.touched)
	clear(p.before)
	clear(p.allocated)
}

// Rollback undoes the explicit transaction: every changed page gets its
// before-image back and pages allocated in the transaction leave the
// cache. The page count needs no separate undo: it lives in page 0, and
// Allocate changed page 0 through GetMut, so page 0's before-image holds
// the old count. Rollback outside an explicit transaction returns
// ErrNoTxn and changes nothing.
func (p *Pager) Rollback() error {
	if err := p.usable(); err != nil {
		return err
	}
	if !p.inTxn {
		return ErrNoTxn
	}
	for n, img := range p.before {
		// Copy into the cached page rather than replacing the pointer:
		// callers may still hold the *Page from an earlier Get.
		*p.cache[n] = *img
	}
	for n := range p.allocated {
		delete(p.cache, n)
	}
	p.endTxn()
	return nil
}

// Checkpoint commits the implicit transaction, then copies every committed
// page not yet in the .db file there, fsyncs the .db file and empties the
// WAL. It can't run inside an explicit transaction: the cache then holds
// uncommitted changes.
func (p *Pager) Checkpoint() error {
	if err := p.usable(); err != nil {
		return err
	}
	if p.inTxn {
		return ErrTxnOpen
	}
	if err := p.commit(); err != nil {
		return err
	}
	return p.checkpoint()
}

// checkpoint does the copy, with no transaction pending.
//
// A crash anywhere in here is harmless: the WAL is truncated only after
// the .db file is synced, and until then recovery would replay the full
// page images again, which gives the same result however many times it
// runs.
func (p *Pager) checkpoint() error {
	if len(p.unflushed) == 0 && p.wal.Size() == 0 {
		return nil // nothing to copy, nothing to truncate
	}
	for _, n := range slices.Sorted(maps.Keys(p.unflushed)) {
		if _, err := p.file.WriteAt(p.cache[n][:], int64(n)*PageSize); err != nil {
			return p.fail(fmt.Errorf("checkpoint: write page %d: %w", n, err))
		}
	}
	if err := p.file.Sync(); err != nil {
		return p.fail(fmt.Errorf("checkpoint: sync: %w", err))
	}
	if err := p.wal.Truncate(); err != nil {
		return p.fail(fmt.Errorf("checkpoint: %w", err))
	}
	clear(p.unflushed)
	p.txid = 0 // txids restart at 1 after each checkpoint
	return nil
}

// Close ends the pager: an open explicit transaction is rolled back, the
// implicit one is committed, and a checkpoint copies everything to the
// .db file. Both files are closed even if that fails, and the pager can't
// be used afterwards. A failed pager just closes its files: recovery on
// the next open sorts out the WAL.
func (p *Pager) Close() error {
	if p.file == nil {
		return ErrClosed
	}
	var err error
	if p.failed == nil {
		if p.inTxn {
			err = p.Rollback()
		}
		if err == nil {
			err = p.Checkpoint()
		}
	}
	err = errors.Join(err, p.wal.Close(), p.file.Close())
	p.file, p.wal, p.cache = nil, nil, nil
	return err
}

// SimulateCrash closes both files the way a crash would leave them: no
// rollback, no commit of the implicit transaction, no checkpoint. The WAL
// keeps every committed transaction and the .db file keeps whatever the
// last checkpoint wrote. For tests only; the next Open runs recovery.
func (p *Pager) SimulateCrash() error {
	if p.file == nil {
		return ErrClosed
	}
	err := errors.Join(p.wal.Close(), p.file.Close())
	p.file, p.wal, p.cache = nil, nil, nil
	return err
}
