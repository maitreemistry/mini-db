package txn

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
)

// PageSize is the size of a page image in a PAGE record. It must equal
// storage.PageSize; txn doesn't import storage, so the value is repeated.
const PageSize = 4096

// Record types and sizes. Every record starts with [type byte][txid uint64].
const (
	RecBegin  = 1
	RecPage   = 2
	RecCommit = 3

	headerSize  = 1 + 8
	BeginSize   = headerSize                // [type][txid]
	PageRecSize = headerSize + 4 + PageSize // [type][txid][pageNo][page]
	CommitSize  = headerSize + 4            // [type][txid][crc32]
)

// ErrBadPageImage reports a page image that isn't exactly PageSize bytes.
var ErrBadPageImage = errors.New("page image is not 4096 bytes")

// PageImage is one page to log: its number and its full contents.
type PageImage struct {
	No   uint32
	Data []byte
}

// WAL is the write-ahead log file: records appended one after another,
// with no file header. It keeps its size and the number of PAGE records in
// memory, so the pager can decide when to checkpoint without reading the
// file.
type WAL struct {
	f           *os.File
	size        int64
	pageRecords int
}

// Open opens (or creates) the WAL file at path. The caller must make sure
// it is empty or has been recovered before appending: Open itself only
// counts its size.
func Open(path string) (*WAL, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open wal %s: %w", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("open wal %s: %w", path, err)
	}
	return &WAL{f: f, size: info.Size()}, nil
}

// Size returns the WAL's length in bytes.
func (w *WAL) Size() int64 { return w.size }

// PageRecords returns the number of PAGE records appended since the WAL
// was last truncated.
func (w *WAL) PageRecords() int { return w.pageRecords }

// EncodeTxn builds the bytes of one whole transaction: BEGIN, one PAGE
// record per image in the given order, then COMMIT. The COMMIT's CRC
// covers every byte before the crc field, from the start of BEGIN, so
// recovery can tell a complete transaction from a torn or damaged one.
func EncodeTxn(txid uint64, pages []PageImage) ([]byte, error) {
	buf := make([]byte, 0, BeginSize+len(pages)*PageRecSize+CommitSize)
	buf = append(buf, RecBegin)
	buf = binary.BigEndian.AppendUint64(buf, txid)
	for _, pg := range pages {
		if len(pg.Data) != PageSize {
			return nil, fmt.Errorf("page %d: %w", pg.No, ErrBadPageImage)
		}
		buf = append(buf, RecPage)
		buf = binary.BigEndian.AppendUint64(buf, txid)
		buf = binary.BigEndian.AppendUint32(buf, pg.No)
		buf = append(buf, pg.Data...)
	}
	buf = append(buf, RecCommit)
	buf = binary.BigEndian.AppendUint64(buf, txid)
	buf = binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
	return buf, nil
}

// AppendTxn writes one whole transaction at the end of the WAL. It does
// not Sync: the transaction counts as committed only after the caller's
// Sync returns.
//
// The transaction is built in memory and written with one WriteAt, but a
// crash can still tear it on disk. That's fine: recovery checks the CRC.
func (w *WAL) AppendTxn(txid uint64, pages []PageImage) error {
	buf, err := EncodeTxn(txid, pages)
	if err != nil {
		return fmt.Errorf("append txn %d: %w", txid, err)
	}
	if _, err := w.f.WriteAt(buf, w.size); err != nil {
		return fmt.Errorf("append txn %d: %w", txid, err)
	}
	w.size += int64(len(buf))
	w.pageRecords += len(pages)
	return nil
}

// Sync flushes the WAL to stable storage (fsync).
func (w *WAL) Sync() error {
	if err := w.f.Sync(); err != nil {
		return fmt.Errorf("sync wal: %w", err)
	}
	return nil
}

// Truncate empties the WAL and syncs it, ending a checkpoint. The Sync
// matters: without it a crash could bring back the old records, which is
// harmless (replaying page images is idempotent) but wasteful.
func (w *WAL) Truncate() error {
	if err := w.f.Truncate(0); err != nil {
		return fmt.Errorf("truncate wal: %w", err)
	}
	if err := w.f.Sync(); err != nil {
		return fmt.Errorf("truncate wal: sync: %w", err)
	}
	w.size, w.pageRecords = 0, 0
	return nil
}

// Close closes the WAL file.
func (w *WAL) Close() error {
	return w.f.Close()
}
