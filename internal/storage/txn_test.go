package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"strconv"
	"testing"

	"minidb/internal/txn"
)

// walRecord is one decoded WAL record (page images are checked separately).
type walRecord struct {
	typ  byte
	txid uint64
	page uint32 // PAGE records only
	data []byte // PAGE records only
}

// readWAL decodes the WAL file next to the database at path. It fails the
// test on anything malformed, including a bad CRC: the pager must only
// ever write whole, valid transactions.
func readWAL(t *testing.T, path string) []walRecord {
	t.Helper()
	raw, err := os.ReadFile(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	var recs []walRecord
	start := 0 // offset of the current transaction's BEGIN
	for off := 0; off < len(raw); {
		r := walRecord{typ: raw[off]}
		if off+txn.BeginSize > len(raw) {
			t.Fatalf("WAL: torn record at %d", off)
		}
		r.txid = binary.BigEndian.Uint64(raw[off+1:])
		switch r.typ {
		case txn.RecBegin:
			start = off
			off += txn.BeginSize
		case txn.RecPage:
			r.page = binary.BigEndian.Uint32(raw[off+9:])
			r.data = raw[off+13 : off+txn.PageRecSize]
			off += txn.PageRecSize
		case txn.RecCommit:
			crc := binary.BigEndian.Uint32(raw[off+9:])
			if want := crc32.ChecksumIEEE(raw[start : off+9]); crc != want {
				t.Fatalf("WAL: bad CRC at %d", off)
			}
			off += txn.CommitSize
		default:
			t.Fatalf("WAL: bad record type %d at %d", r.typ, off)
		}
		recs = append(recs, r)
	}
	return recs
}

func walSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// summary turns records into "B1 P0 P2 C1" for easy comparison.
func summary(recs []walRecord) string {
	var b bytes.Buffer
	for i, r := range recs {
		if i > 0 {
			b.WriteByte(' ')
		}
		switch r.typ {
		case txn.RecBegin:
			b.WriteString("B")
			b.WriteString(strconv.FormatUint(r.txid, 10))
		case txn.RecPage:
			b.WriteString("P")
			b.WriteString(strconv.FormatUint(uint64(r.page), 10))
		case txn.RecCommit:
			b.WriteString("C")
			b.WriteString(strconv.FormatUint(r.txid, 10))
		}
	}
	return b.String()
}

// newPagerWithPages creates a database with n data pages (1..n), filled
// with fill's pattern, checkpointed so the WAL starts empty.
func newPagerWithPages(t *testing.T, n int) (*Pager, string) {
	t.Helper()
	path := dbPath(t)
	p := mustOpen(t, path)
	for range n {
		pn, pg, err := p.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		fill(pg, pn)
	}
	mustClose(t, p)
	p = mustOpen(t, path)
	t.Cleanup(func() { p.Close() }) // error ignored: most tests close it themselves
	return p, path
}

func mutate(t *testing.T, p *Pager, n uint32, b byte) {
	t.Helper()
	pg, err := p.GetMut(n)
	if err != nil {
		t.Fatal(err)
	}
	pg[100] = b
}

func byteAt(t *testing.T, p *Pager, n uint32) byte {
	t.Helper()
	pg, err := p.Get(n)
	if err != nil {
		t.Fatal(err)
	}
	return pg[100]
}

func TestCommitWritesWALNotDB(t *testing.T) {
	p, path := newPagerWithPages(t, 3)
	dbBefore, _ := os.ReadFile(path)

	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 3, 0xEE)
	mutate(t, p, 1, 0xDD)
	mutate(t, p, 3, 0xEF) // second change to the same page: logged once
	n, pg, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	fill(pg, n)
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}

	// One transaction, pages in order, page 0 included (Allocate changed
	// the page count), each with its current contents.
	recs := readWAL(t, path)
	if got, want := summary(recs), "B1 P0 P1 P3 P4 C1"; got != want {
		t.Errorf("WAL = %s, want %s", got, want)
	}
	for _, r := range recs {
		if r.typ == txn.RecPage {
			cur, _ := p.Get(r.page)
			if !bytes.Equal(r.data, cur[:]) {
				t.Errorf("PAGE %d image differs from the cache", r.page)
			}
		}
	}
	// Nothing reaches the .db file before a checkpoint.
	if dbNow, _ := os.ReadFile(path); !bytes.Equal(dbNow, dbBefore) {
		t.Error(".db changed at commit; it must change only at a checkpoint")
	}

	// A second commit appends with the next txid (no checkpoint yet).
	mutate(t, p, 2, 0x22)
	if err := p.Commit(); err != nil { // implicit transaction
		t.Fatal(err)
	}
	if got, want := summary(readWAL(t, path)), "B1 P0 P1 P3 P4 C1 B2 P2 C2"; got != want {
		t.Errorf("WAL = %s, want %s", got, want)
	}

	mustClose(t, p)
	if s := walSize(t, path); s != 0 {
		t.Errorf("WAL is %d bytes after Close, want 0 (checkpointed)", s)
	}
	p = mustOpen(t, path)
	defer p.Close()
	if p.PageCount() != 5 {
		t.Errorf("page count %d, want 5", p.PageCount())
	}
	for pn, want := range map[uint32]byte{1: 0xDD, 2: 0x22, 3: 0xEF} {
		if got := byteAt(t, p, pn); got != want {
			t.Errorf("page %d byte = %x, want %x", pn, got, want)
		}
	}
	got, _ := p.Get(4)
	var want Page
	fill(&want, 4)
	if *got != want {
		t.Error("allocated page 4 lost after reopen")
	}
}

func TestRollback(t *testing.T) {
	p, path := newPagerWithPages(t, 3)
	held, _ := p.Get(2) // a pointer taken before the transaction
	orig2 := *held
	countBefore := p.PageCount()

	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 2, 0x01)
	mutate(t, p, 2, 0x02) // the before-image is from the first GetMut
	if err := p.SetCatalogRoot(3); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, _, err := p.Allocate(); err != nil {
			t.Fatal(err)
		}
	}
	if p.PageCount() != countBefore+5 {
		t.Fatalf("page count %d during the transaction", p.PageCount())
	}
	if err := p.Rollback(); err != nil {
		t.Fatal(err)
	}

	if *held != orig2 {
		t.Error("page 2 not restored (seen through a pointer from before the transaction)")
	}
	if p.PageCount() != countBefore || p.CatalogRoot() != 0 {
		t.Errorf("page count %d, catalog root %d; want %d, 0", p.PageCount(), p.CatalogRoot(), countBefore)
	}
	if _, err := p.Get(countBefore); !errors.Is(err, ErrPageOutOfRange) {
		t.Errorf("Get of a rolled-back page: %v, want ErrPageOutOfRange", err)
	}
	for n := countBefore; n < countBefore+5; n++ {
		if _, ok := p.cache[n]; ok {
			t.Errorf("rolled-back page %d still in the cache", n)
		}
	}
	if p.InTxn() {
		t.Error("still in a transaction after Rollback")
	}
	// Allocation after a rollback reuses the dropped page numbers, with
	// zeroed contents.
	n, pg, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	if n != countBefore || *pg != (Page{}) {
		t.Errorf("Allocate after rollback = page %d (zeroed %v), want %d zeroed", n, *pg == Page{}, countBefore)
	}
	if s := walSize(t, path); s != 0 {
		t.Errorf("rollback wrote %d WAL bytes", s)
	}
	mustClose(t, p) // commits only the implicit Allocate above

	p = mustOpen(t, path)
	defer p.Close()
	if p.PageCount() != countBefore+1 || p.CatalogRoot() != 0 {
		t.Errorf("after reopen: page count %d, root %d", p.PageCount(), p.CatalogRoot())
	}
	if got, _ := p.Get(2); *got != orig2 {
		t.Error("rolled-back change to page 2 is on disk")
	}
}

// Rollback restores the state at Begin, which includes earlier committed
// transactions that haven't been checkpointed yet.
func TestRollbackKeepsEarlierCommits(t *testing.T) {
	p, path := newPagerWithPages(t, 2)
	for _, b := range []byte{0x10, 0x20} {
		if err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		mutate(t, p, 1, b)
		if err := p.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 1, 0x30)
	mutate(t, p, 2, 0x30)
	if err := p.Rollback(); err != nil {
		t.Fatal(err)
	}
	if byteAt(t, p, 1) != 0x20 {
		t.Errorf("page 1 = %x, want the last committed 20", byteAt(t, p, 1))
	}
	mustClose(t, p)
	p = mustOpen(t, path)
	defer p.Close()
	if byteAt(t, p, 1) != 0x20 || byteAt(t, p, 2) == 0x30 {
		t.Errorf("after reopen: page 1 = %x, page 2 = %x", byteAt(t, p, 1), byteAt(t, p, 2))
	}
}

// Changes made without Begin are committed by Begin, so a Rollback after
// that can't undo them.
func TestImplicitTransactionCommittedByBegin(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	mutate(t, p, 1, 0x55) // no Begin
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	if got := summary(readWAL(t, path)); got != "B1 P1 C1" {
		t.Errorf("WAL after Begin = %s, want the implicit transaction B1 P1 C1", got)
	}
	mutate(t, p, 1, 0x66)
	if err := p.Rollback(); err != nil {
		t.Fatal(err)
	}
	if byteAt(t, p, 1) != 0x55 {
		t.Errorf("page 1 = %x, want 55 (the implicit change survives)", byteAt(t, p, 1))
	}
}

func TestEmptyCommitWritesNothing(t *testing.T) {
	p, path := newPagerWithPages(t, 2)
	for i := range 3 {
		if err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Get(1); err != nil { // reads only
			t.Fatal(err)
		}
		var err error
		if i == 2 {
			err = p.Rollback()
		} else {
			err = p.Commit()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Commit(); err != nil { // implicit, nothing changed
		t.Fatal(err)
	}
	if s := walSize(t, path); s != 0 {
		t.Errorf("WAL is %d bytes after read-only transactions, want 0", s)
	}
	// The txid didn't advance either: the next real commit is txid 1.
	mutate(t, p, 1, 1)
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := summary(readWAL(t, path)); got != "B1 P1 C1" {
		t.Errorf("WAL = %s, want B1 P1 C1", got)
	}
}

func TestTransactionErrors(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	if err := p.Rollback(); !errors.Is(err, ErrNoTxn) || err.Error() != "no open transaction" {
		t.Errorf("Rollback without Begin = %v", err)
	}
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 1, 0x77)
	if err := p.Begin(); !errors.Is(err, ErrTxnOpen) || err.Error() != "transaction already open" {
		t.Errorf("Begin twice = %v", err)
	}
	if err := p.Checkpoint(); !errors.Is(err, ErrTxnOpen) {
		t.Errorf("Checkpoint inside a transaction = %v, want ErrTxnOpen", err)
	}
	// The failed calls changed nothing: still in the transaction, change
	// intact and uncommitted.
	if !p.InTxn() || byteAt(t, p, 1) != 0x77 || walSize(t, path) != 0 {
		t.Errorf("state changed by a failed call: in txn %v, byte %x, WAL %d bytes",
			p.InTxn(), byteAt(t, p, 1), walSize(t, path))
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	mustClose(t, p)
	p = mustOpen(t, path)
	defer p.Close()
	if byteAt(t, p, 1) != 0x77 {
		t.Error("commit after the failed calls was lost")
	}
	if err := p.Rollback(); !errors.Is(err, ErrNoTxn) {
		t.Errorf("Rollback without Begin after reopen = %v", err)
	}
}

func TestCloseRollsBackOpenTransaction(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 1, 0x99)
	if _, _, err := p.Allocate(); err != nil {
		t.Fatal(err)
	}
	mustClose(t, p)
	p = mustOpen(t, path)
	defer p.Close()
	if byteAt(t, p, 1) == 0x99 || p.PageCount() != 2 {
		t.Errorf("uncommitted transaction survived Close: byte %x, page count %d", byteAt(t, p, 1), p.PageCount())
	}
}

// Checkpoints happen only when the WAL passes the threshold, not after
// every commit.
func TestCheckpointThreshold(t *testing.T) {
	old := checkpointPages
	checkpointPages = 4
	t.Cleanup(func() { checkpointPages = old })

	p, path := newPagerWithPages(t, 3)
	dbBefore, _ := os.ReadFile(path)
	commit := func(pages ...uint32) {
		t.Helper()
		if err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		for _, n := range pages {
			mutate(t, p, n, byte(n))
		}
		if err := p.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	commit(1, 2) // 2 page records
	commit(3)    // 3
	commit(1)    // 4: not more than 4 yet
	if got := summary(readWAL(t, path)); got != "B1 P1 P2 C1 B2 P3 C2 B3 P1 C3" {
		t.Errorf("WAL = %s", got)
	}
	if dbNow, _ := os.ReadFile(path); !bytes.Equal(dbNow, dbBefore) {
		t.Error(".db written before the threshold")
	}
	commit(2) // 5 > 4: checkpoint
	if s := walSize(t, path); s != 0 {
		t.Errorf("WAL is %d bytes after passing the threshold, want 0", s)
	}
	dbNow, _ := os.ReadFile(path)
	for _, n := range []int{1, 2, 3} {
		if dbNow[n*PageSize+100] != byte(n) {
			t.Errorf("page %d not checkpointed into .db", n)
		}
	}
	commit(3) // txids restart at 1 after a checkpoint
	if got := summary(readWAL(t, path)); got != "B1 P3 C1" {
		t.Errorf("WAL after checkpoint = %s, want B1 P3 C1", got)
	}
}

func TestExplicitCheckpoint(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	mutate(t, p, 1, 0x42) // implicit: Checkpoint commits it first
	if err := p.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if s := walSize(t, path); s != 0 {
		t.Errorf("WAL is %d bytes after Checkpoint", s)
	}
	raw, _ := os.ReadFile(path)
	if raw[PageSize+100] != 0x42 {
		t.Error("Checkpoint didn't write page 1")
	}
}

// A failed commit stops the pager rather than guessing what is durable.
func TestFailedCommitStopsPager(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	mutate(t, p, 1, 0x11)
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	p.wal.Close() // every WAL write now fails

	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 1, 0x22)
	if err := p.Commit(); !errors.Is(err, ErrFailed) {
		t.Fatalf("Commit with a broken WAL = %v, want ErrFailed", err)
	}
	if _, err := p.Get(1); !errors.Is(err, ErrFailed) {
		t.Errorf("Get after a failed commit = %v, want ErrFailed", err)
	}
	if err := p.Begin(); !errors.Is(err, ErrFailed) {
		t.Errorf("Begin after a failed commit = %v, want ErrFailed", err)
	}
	p.Close() // closes the .db file; the WAL close error is expected
	if err := p.Close(); !errors.Is(err, ErrClosed) {
		t.Errorf("second Close = %v", err)
	}

	// The WAL holds only the transaction that committed; reopening
	// recovers exactly that.
	if got := summary(readWAL(t, path)); got != "B1 P1 C1" {
		t.Fatalf("WAL = %s, want only the first commit", got)
	}
	p = mustOpen(t, path)
	defer p.Close()
	if byteAt(t, p, 1) != 0x11 {
		t.Errorf("page 1 = %x, want 11", byteAt(t, p, 1))
	}
}

// A rejected file doesn't get a WAL created next to it.
func TestRejectedFileGetsNoWAL(t *testing.T) {
	path := dbPath(t)
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, err := Open(path); err == nil {
		p.Close()
		t.Fatal("Open succeeded")
	}
	if _, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("WAL stat = %v, want not exist", err)
	}
}
