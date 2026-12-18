package txn

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func page(fillByte byte) []byte {
	return bytes.Repeat([]byte{fillByte}, PageSize)
}

func TestRecordSizes(t *testing.T) {
	if BeginSize != 9 || PageRecSize != 4109 || CommitSize != 13 {
		t.Errorf("sizes = %d, %d, %d; want 9, 4109, 13", BeginSize, PageRecSize, CommitSize)
	}
}

// The exact bytes of a two-page transaction, field by field.
func TestEncodeTxnLayout(t *testing.T) {
	const txid = 0x0102030405060708
	buf, err := EncodeTxn(txid, []PageImage{{No: 7, Data: page(0xAA)}, {No: 0x01020304, Data: page(0xBB)}})
	if err != nil {
		t.Fatal(err)
	}
	if want := BeginSize + 2*PageRecSize + CommitSize; len(buf) != want {
		t.Fatalf("length %d, want %d", len(buf), want)
	}
	txidBytes := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	// BEGIN
	if buf[0] != RecBegin || !bytes.Equal(buf[1:9], txidBytes) {
		t.Errorf("BEGIN = % x", buf[:9])
	}
	// PAGE 1
	r := buf[9:]
	if r[0] != RecPage || !bytes.Equal(r[1:9], txidBytes) || !bytes.Equal(r[9:13], []byte{0, 0, 0, 7}) {
		t.Errorf("PAGE 1 header = % x", r[:13])
	}
	if !bytes.Equal(r[13:13+PageSize], page(0xAA)) {
		t.Error("PAGE 1 image differs")
	}
	// PAGE 2
	r = buf[9+PageRecSize:]
	if r[0] != RecPage || !bytes.Equal(r[9:13], []byte{1, 2, 3, 4}) || !bytes.Equal(r[13:13+PageSize], page(0xBB)) {
		t.Errorf("PAGE 2 header = % x", r[:13])
	}
	// COMMIT: the CRC covers everything before the crc field.
	c := buf[len(buf)-CommitSize:]
	if c[0] != RecCommit || !bytes.Equal(c[1:9], txidBytes) {
		t.Errorf("COMMIT = % x", c)
	}
	if got, want := binary.BigEndian.Uint32(c[9:]), crc32.ChecksumIEEE(buf[:len(buf)-4]); got != want {
		t.Errorf("crc = %08x, want %08x", got, want)
	}
}

func TestEncodeTxnRejectsBadPageSize(t *testing.T) {
	for _, n := range []int{0, PageSize - 1, PageSize + 1} {
		if _, err := EncodeTxn(1, []PageImage{{No: 1, Data: make([]byte, n)}}); !errors.Is(err, ErrBadPageImage) {
			t.Errorf("%d-byte image: %v, want ErrBadPageImage", n, err)
		}
	}
}

func TestAppendSyncTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db-wal")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if w.Size() != 0 || w.PageRecords() != 0 {
		t.Fatalf("new WAL: size %d, %d page records", w.Size(), w.PageRecords())
	}
	t1, _ := EncodeTxn(1, []PageImage{{0, page(1)}, {3, page(2)}})
	t2, _ := EncodeTxn(2, []PageImage{{3, page(3)}})
	if err := w.AppendTxn(1, []PageImage{{0, page(1)}, {3, page(2)}}); err != nil {
		t.Fatal(err)
	}
	if err := w.AppendTxn(2, []PageImage{{3, page(3)}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	if w.Size() != int64(len(t1)+len(t2)) || w.PageRecords() != 3 {
		t.Errorf("size %d, %d page records; want %d, 3", w.Size(), w.PageRecords(), len(t1)+len(t2))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, append(t1, t2...)) {
		t.Error("file is not the two transactions back to back")
	}

	// Reopen: the size is picked up from the file.
	w, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.Size() != int64(len(raw)) {
		t.Errorf("reopened size %d, want %d", w.Size(), len(raw))
	}
	if err := w.Truncate(); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Size() != 0 || w.Size() != 0 || w.PageRecords() != 0 {
		t.Errorf("after Truncate: file %d bytes, Size %d, %d records", info.Size(), w.Size(), w.PageRecords())
	}
	// Appending after a truncate starts at offset 0 again.
	if err := w.AppendTxn(1, nil); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Size() != BeginSize+CommitSize {
		t.Errorf("after append: file %d bytes, want %d", info.Size(), BeginSize+CommitSize)
	}
}
