package txn

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"
)

// threeTxns builds a WAL of three transactions:
//
//	txid 1: page 1 = 0x11, page 2 = 0x12
//	txid 2: page 1 = 0x21
//	txid 3: page 3 = 0x33
//
// and returns it with the offset where each transaction ends.
func threeTxns(t *testing.T) ([]byte, []int) {
	t.Helper()
	var wal []byte
	var ends []int
	for i, pages := range [][]PageImage{
		{{1, page(0x11)}, {2, page(0x12)}},
		{{1, page(0x21)}},
		{{3, page(0x33)}},
	} {
		b, err := EncodeTxn(uint64(i+1), pages)
		if err != nil {
			t.Fatal(err)
		}
		wal = append(wal, b...)
		ends = append(ends, len(wal))
	}
	return wal, ends
}

// expected returns the pages after replaying the first n transactions of
// threeTxns.
func expected(n int) map[uint32]byte {
	want := map[uint32]byte{}
	if n >= 1 {
		want[1], want[2] = 0x11, 0x12
	}
	if n >= 2 {
		want[1] = 0x21 // later transactions win
	}
	if n >= 3 {
		want[3] = 0x33
	}
	return want
}

func checkReplay(t *testing.T, rec *Recovery, n int, ends []int) {
	t.Helper()
	validBytes := 0
	if n > 0 {
		validBytes = ends[n-1]
	}
	if rec.Txns != n || rec.ValidBytes != int64(validBytes) {
		t.Fatalf("replayed %d txns, %d valid bytes; want %d, %d", rec.Txns, rec.ValidBytes, n, validBytes)
	}
	want := expected(n)
	if len(rec.Pages) != len(want) {
		t.Fatalf("%d pages, want %d", len(rec.Pages), len(want))
	}
	for no, b := range want {
		if !bytes.Equal(rec.Pages[no], page(b)) {
			t.Fatalf("page %d is not the image %#x", no, b)
		}
	}
}

func TestReplayWhole(t *testing.T) {
	wal, ends := threeTxns(t)
	checkReplay(t, Replay(wal), 3, ends)
	checkReplay(t, Replay(nil), 0, ends)
}

// A crash can cut the WAL at any byte. Every cut keeps exactly the
// transactions that are complete before it.
func TestReplayEveryTruncation(t *testing.T) {
	wal, ends := threeTxns(t)
	for cut := 0; cut <= len(wal); cut++ {
		n := 0
		for n < len(ends) && ends[n] <= cut {
			n++
		}
		rec := Replay(wal[:cut])
		if rec.Txns != n {
			t.Fatalf("cut at %d: replayed %d txns, want %d", cut, rec.Txns, n)
		}
	}
	// One full check per kind of cut point inside the last transaction.
	start := ends[1]
	for _, cut := range []int{start + 1, start + BeginSize, start + BeginSize + 5, start + BeginSize + 13 + 100, ends[2] - CommitSize, ends[2] - 1} {
		checkReplay(t, Replay(wal[:cut]), 2, ends)
	}
}

// A flipped byte anywhere in a transaction (type, txid, page number, page
// data, crc) discards that transaction and everything after it, even the
// valid transactions that follow.
func TestReplayEveryFlippedByte(t *testing.T) {
	wal, ends := threeTxns(t)
	buf := make([]byte, len(wal))
	for i := range wal {
		copy(buf, wal)
		buf[i] ^= 0x01
		n := 0
		for n < len(ends) && ends[n] <= i {
			n++
		}
		rec := Replay(buf)
		if rec.Txns != n {
			t.Fatalf("byte %d flipped: replayed %d txns, want %d", i, rec.Txns, n)
		}
		if n == 1 && !bytes.Equal(rec.Pages[1], page(0x11)) {
			t.Fatalf("byte %d flipped: page 1 should keep txn 1's image", i)
		}
	}
}

// Records whose CRC is right but whose structure is wrong are rejected
// too: a PAGE record with another transaction's id, or a BEGIN inside a
// transaction.
func TestReplayRejectsMalformedWithValidCRC(t *testing.T) {
	fixCRC := func(b []byte, start int) {
		crcAt := len(b) - 4
		binary.BigEndian.PutUint32(b[crcAt:], crc32.ChecksumIEEE(b[start:crcAt]))
	}
	good, _ := EncodeTxn(1, []PageImage{{1, page(1)}})

	wrongTxid, _ := EncodeTxn(2, []PageImage{{1, page(2)}})
	binary.BigEndian.PutUint64(wrongTxid[BeginSize+1:], 9) // the PAGE record's txid
	fixCRC(wrongTxid, 0)

	nestedBegin, _ := EncodeTxn(2, []PageImage{{1, page(2)}})
	nestedBegin[BeginSize] = RecBegin // the PAGE record becomes a BEGIN
	fixCRC(nestedBegin, 0)

	for name, bad := range map[string][]byte{"wrong txid": wrongTxid, "nested BEGIN": nestedBegin} {
		rec := Replay(append(append([]byte{}, good...), bad...))
		if rec.Txns != 1 || rec.ValidBytes != int64(len(good)) {
			t.Errorf("%s: replayed %d txns, %d valid bytes; want 1, %d", name, rec.Txns, rec.ValidBytes, len(good))
		}
	}
	// A WAL starting with something other than BEGIN has no valid prefix.
	if rec := Replay(good[BeginSize:]); rec.Txns != 0 {
		t.Errorf("WAL starting with a PAGE record replayed %d txns", rec.Txns)
	}
}
