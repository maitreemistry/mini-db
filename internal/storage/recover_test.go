package storage

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"minidb/internal/txn"
)

// The crash tests build a database, "crash" it with SimulateCrash (both
// files closed, WAL left as is), then damage copies of the files the way a
// power cut could, with every file closed before it is edited (Windows).

func crash(t *testing.T, p *Pager) {
	t.Helper()
	if err := p.SimulateCrash(); err != nil {
		t.Fatal(err)
	}
}

// copyDB copies the database and its WAL into a fresh directory, so each
// subtest damages its own copy of the same crashed state.
func copyDB(t *testing.T, path string) string {
	t.Helper()
	dst := dbPath(t)
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst+suffix, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func truncateFile(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// writeAt edits a closed file in place.
func writeAt(t *testing.T, path string, b []byte, off int64) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.WriteAt(b, off)
	if err := errors.Join(werr, f.Close()); err != nil {
		t.Fatal(err)
	}
}

// state is what a test checks after recovery: the marker byte of pages
// 1..3 and the page count.
type state struct {
	b1, b2, b3 byte
	pages      uint32
}

func stateOf(t *testing.T, path string) state {
	t.Helper()
	p := mustOpen(t, path)
	defer p.Close()
	return state{byteAt(t, p, 1), byteAt(t, p, 2), byteAt(t, p, 3), p.PageCount()}
}

// threeCommits builds a database with pages 1..3, then commits three
// transactions and crashes:
//
//	txn 1: page 1 = 0x01
//	txn 2: page 2 = 0x02
//	txn 3: page 1 = 0x03, allocates page 4 (so page 0 changes too)
//
// It returns the path, the state each prefix of transactions gives, and
// the WAL size after each commit.
func threeCommits(t *testing.T) (string, [4]state, [4]int64) {
	t.Helper()
	p, path := newPagerWithPages(t, 3)
	base := state{byteAt(t, p, 1), byteAt(t, p, 2), byteAt(t, p, 3), p.PageCount()}
	states := [4]state{base}
	var sizes [4]int64
	steps := []func(){
		func() { mutate(t, p, 1, 0x01) },
		func() { mutate(t, p, 2, 0x02) },
		func() {
			mutate(t, p, 1, 0x03)
			if _, _, err := p.Allocate(); err != nil {
				t.Fatal(err)
			}
		},
	}
	for i, step := range steps {
		if err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		step()
		if err := p.Commit(); err != nil {
			t.Fatal(err)
		}
		states[i+1] = state{byteAt(t, p, 1), byteAt(t, p, 2), byteAt(t, p, 3), p.PageCount()}
		sizes[i+1] = walSize(t, path)
	}
	crash(t, p)
	return path, states, sizes
}

func TestCrashBeforeCheckpoint(t *testing.T) {
	p, path := newPagerWithPages(t, 3)
	dbBefore, _ := os.ReadFile(path)
	for _, b := range []byte{0xA1, 0xA2} {
		if err := p.Begin(); err != nil {
			t.Fatal(err)
		}
		mutate(t, p, 1, b)
		n, pg, err := p.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		fill(pg, n)
		if err := p.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// An uncommitted transaction at the moment of the crash.
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	mutate(t, p, 2, 0xCC)
	if _, _, err := p.Allocate(); err != nil {
		t.Fatal(err)
	}
	crash(t, p)

	if dbNow, _ := os.ReadFile(path); !bytes.Equal(dbNow, dbBefore) {
		t.Fatal("test setup: .db changed before any checkpoint")
	}
	p = mustOpen(t, path)
	// Open checkpointed: the WAL is empty and .db holds the commits even
	// before this pager is closed.
	if s := walSize(t, path); s != 0 {
		t.Errorf("WAL is %d bytes after recovery, want 0", s)
	}
	if raw, _ := os.ReadFile(path); raw[PageSize+100] != 0xA2 || int64(len(raw)) != 6*PageSize {
		t.Errorf(".db after recovery: page 1 byte %x, %d bytes", raw[PageSize+100], len(raw))
	}
	check := func() {
		t.Helper()
		if p.PageCount() != 6 || byteAt(t, p, 1) != 0xA2 || byteAt(t, p, 2) == 0xCC {
			t.Errorf("page count %d, page 1 %x, page 2 %x; want 6, a2, not cc",
				p.PageCount(), byteAt(t, p, 1), byteAt(t, p, 2))
		}
		for _, n := range []uint32{4, 5} {
			var want Page
			fill(&want, n)
			if got, err := p.Get(n); err != nil || *got != want {
				t.Errorf("allocated page %d not recovered (%v)", n, err)
			}
		}
	}
	check()
	mustClose(t, p)
	p = mustOpen(t, path)
	defer p.Close()
	check()
}

// A crash during the append leaves the last transaction torn. Wherever the
// cut falls, that transaction is discarded and the earlier ones are kept.
func TestWALTruncatedMidTransaction(t *testing.T) {
	path, states, sizes := threeCommits(t)
	tests := []struct {
		name string
		cut  int64
		want state
	}{
		{"inside BEGIN", sizes[2] + 4, states[2]},
		{"after BEGIN", sizes[2] + 9, states[2]},
		{"inside a PAGE header", sizes[2] + 9 + 6, states[2]},
		{"inside page data", sizes[2] + 9 + 13 + 2000, states[2]},
		{"before COMMIT", sizes[3] - 13, states[2]},
		{"inside COMMIT", sizes[3] - 7, states[2]},
		{"last crc byte missing", sizes[3] - 1, states[2]},
		{"whole WAL", sizes[3], states[3]},
		{"inside the second transaction", sizes[1] + 100, states[1]},
		{"inside the first transaction", 50, states[0]},
		{"empty WAL", 0, states[0]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := copyDB(t, path)
			truncateFile(t, p+"-wal", tt.cut)
			if got := stateOf(t, p); got != tt.want {
				t.Errorf("state %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A corrupted byte inside a transaction discards it and everything after
// it, even the valid transaction 3 that follows.
func TestCorruptedByteSkipsRest(t *testing.T) {
	path, states, sizes := threeCommits(t)
	tests := []struct {
		name string
		off  int64
		want state
	}{
		{"txn 2 page data", sizes[1] + 9 + 13 + 100, states[1]},
		{"txn 2 page number", sizes[1] + 9 + 12, states[1]},
		{"txn 2 txid in BEGIN", sizes[1] + 3, states[1]},
		{"txn 2 COMMIT crc", sizes[2] - 2, states[1]},
		{"txn 1 record type", 0, states[0]},
		{"txn 3 page data", sizes[2] + 9 + 13 + 5, states[2]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := copyDB(t, path)
			wal, _ := os.ReadFile(p + "-wal")
			writeAt(t, p+"-wal", []byte{wal[tt.off] ^ 0x80}, tt.off)
			if got := stateOf(t, p); got != tt.want {
				t.Errorf("state %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A crash during the checkpoint that follows recovery means recovery runs
// again on the next open. Replaying full page images is idempotent, so the
// result is byte-for-byte the same.
func TestRecoveryTwice(t *testing.T) {
	path, _, _ := threeCommits(t)
	saved := copyDB(t, path) // the crashed state, before any recovery

	// Recovery once, as normal.
	once := copyDB(t, saved)
	mustClose(t, mustOpen(t, once))
	want, _ := os.ReadFile(once)

	t.Run("crash after .db was written, before the WAL was truncated", func(t *testing.T) {
		p := copyDB(t, once) // .db fully checkpointed
		wal, _ := os.ReadFile(saved + "-wal")
		if err := os.WriteFile(p+"-wal", wal, 0o644); err != nil {
			t.Fatal(err)
		}
		mustClose(t, mustOpen(t, p))
		if got, _ := os.ReadFile(p); !bytes.Equal(got, want) {
			t.Error(".db differs after recovering twice")
		}
	})
	t.Run("crash after writing only some pages", func(t *testing.T) {
		p := copyDB(t, saved)
		// Copy the first PAGE record's image into .db by hand, as if the
		// checkpoint died after one write.
		recs := readWAL(t, saved)
		writeAt(t, p, recs[1].data, int64(recs[1].page)*PageSize)
		mustClose(t, mustOpen(t, p))
		if got, _ := os.ReadFile(p); !bytes.Equal(got, want) {
			t.Error(".db differs after a partial checkpoint and recovery")
		}
	})
	t.Run("recover the recovered database again", func(t *testing.T) {
		mustClose(t, mustOpen(t, once))
		if got, _ := os.ReadFile(once); !bytes.Equal(got, want) {
			t.Error("reopening changed .db")
		}
	})
}

// Torn checkpoint: a crash while a checkpoint appended a new page leaves
// half a page at the end of .db. The full page is in the WAL, so recovery
// rewrites it, and the size check, which runs after recovery, passes.
func TestTornCheckpoint(t *testing.T) {
	p, path := newPagerWithPages(t, 1)
	if err := p.Begin(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		n, pg, err := p.Allocate()
		if err != nil {
			t.Fatal(err)
		}
		fill(pg, n)
	}
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	crash(t, p)
	if s := fileSize(t, path); s != 2*PageSize {
		t.Fatalf("test setup: .db is %d bytes", s)
	}
	// Half of page 2 (the first new page) made it to disk.
	var half Page
	fill(&half, 2)
	writeAt(t, path, half[:PageSize/2], 2*PageSize)

	t.Run("without the WAL the file is rejected", func(t *testing.T) {
		p := copyDB(t, path)
		truncateFile(t, p+"-wal", 0)
		if pg, err := Open(p); !errors.Is(err, ErrBadFileSize) {
			if err == nil {
				pg.Close()
			}
			t.Errorf("Open = %v, want ErrBadFileSize", err)
		}
	})

	p = mustOpen(t, path)
	defer p.Close()
	if s := fileSize(t, path); s%PageSize != 0 || s != 5*PageSize {
		t.Errorf(".db is %d bytes after recovery, want %d", s, 5*PageSize)
	}
	for n := uint32(2); n <= 4; n++ {
		var want Page
		fill(&want, n)
		if got, err := p.Get(n); err != nil || *got != want {
			t.Errorf("page %d not recovered (%v)", n, err)
		}
	}
}

// A new database whose first commit never reached a checkpoint has an
// empty .db (or a torn first page), and page 0 lives only in the WAL.
func TestCrashedNewDatabase(t *testing.T) {
	path := dbPath(t)
	p := mustOpen(t, path)
	n, pg, err := p.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	fill(pg, n)
	if err := p.Commit(); err != nil {
		t.Fatal(err)
	}
	crash(t, p)
	if s := fileSize(t, path); s != 0 {
		t.Fatalf("test setup: .db is %d bytes", s)
	}
	recs := readWAL(t, path)

	for name, dbBytes := range map[string][]byte{
		"empty .db":            nil,
		"torn page 0":          recs[1].data[:100], // recs[1] is page 0
		"page 0 but no page 1": recs[1].data,
	} {
		t.Run(name, func(t *testing.T) {
			p := copyDB(t, path)
			if err := os.WriteFile(p, dbBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			pager := mustOpen(t, p)
			defer pager.Close()
			var want Page
			fill(&want, 1)
			if got, err := pager.Get(1); err != nil || *got != want || pager.PageCount() != 2 {
				t.Errorf("page 1 not recovered (%v), page count %d", err, pager.PageCount())
			}
		})
	}
}

// A torn transaction at the end of the WAL is removed by the checkpoint
// after recovery. If it stayed, the next commits would be appended after
// it, and the following recovery, which stops at the first bad
// transaction, would never see them. That includes a WAL holding nothing
// but the torn transaction, where the checkpoint has no page to write.
func TestTornTailIsRemoved(t *testing.T) {
	for _, keepValid := range []bool{true, false} {
		name := "after a valid transaction"
		if !keepValid {
			name = "torn transaction only"
		}
		t.Run(name, func(t *testing.T) {
			p, path := newPagerWithPages(t, 1)
			mutate(t, p, 1, 0x01)
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			crash(t, p)
			wal, _ := os.ReadFile(path + "-wal")
			torn := wal[:50]
			if keepValid {
				torn = append(append([]byte{}, wal...), torn...)
			}
			if err := os.WriteFile(path+"-wal", torn, 0o644); err != nil {
				t.Fatal(err)
			}

			p = mustOpen(t, path)
			if s := walSize(t, path); s != 0 {
				t.Errorf("WAL is %d bytes after recovery, want 0", s)
			}
			mutate(t, p, 1, 0x02)
			if err := p.Commit(); err != nil {
				t.Fatal(err)
			}
			crash(t, p)
			p = mustOpen(t, path)
			defer p.Close()
			if got := byteAt(t, p, 1); got != 0x02 {
				t.Errorf("page 1 = %x after the second crash, want 02", got)
			}
		})
	}
}

// A file with the wrong magic is rejected before its WAL is read, so the
// WAL is left alone.
func TestBadMagicLeavesWALAlone(t *testing.T) {
	path, _, sizes := threeCommits(t)
	writeAt(t, path, []byte("NOTMINI!"), 0)
	if p, err := Open(path); !errors.Is(err, ErrBadMagic) {
		if err == nil {
			p.Close()
		}
		t.Fatalf("Open = %v, want ErrBadMagic", err)
	}
	if s := walSize(t, path); s != sizes[3] {
		t.Errorf("WAL is %d bytes, want %d (untouched)", s, sizes[3])
	}
	// A page 0 in the WAL with a bad magic (but a valid CRC) is caught by
	// the same check, after recovery.
	p := copyDB(t, path)
	writeAt(t, p, []byte(magic), 0)
	bad := make([]byte, PageSize)
	copy(bad, "NOTMINI!")
	walBytes, err := txn.EncodeTxn(1, []txn.PageImage{{No: 0, Data: bad}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+"-wal", walBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if pg, err := Open(p); !errors.Is(err, ErrBadMagic) {
		if err == nil {
			pg.Close()
		}
		t.Errorf("Open with a bad page 0 in the WAL = %v, want ErrBadMagic", err)
	}
}
