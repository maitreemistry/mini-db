package txn

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
)

// Recovery is what Replay found in a WAL.
type Recovery struct {
	// Pages holds the newest committed image of every page in the valid
	// transactions. The slices point into the buffer given to Replay.
	Pages map[uint32][]byte
	// Txns is the number of valid transactions replayed.
	Txns int
	// ValidBytes is the length of the valid prefix: everything from here
	// on (a torn or damaged transaction, and whatever follows it) was
	// ignored.
	ValidBytes int64
}

// Replay reads WAL records from buf and collects the pages of every
// transaction whose COMMIT is complete and whose CRC matches, in order,
// later transactions overwriting earlier ones.
//
// It stops at the first transaction that is torn (the crash cut it short),
// malformed or fails its CRC, and ignores everything after it. Later
// transactions may have been built on top of the bad one's changes (a
// page split in it, a row inserted by it), so applying them without it
// could produce a tree that never existed.
func Replay(buf []byte) *Recovery {
	rec := &Recovery{Pages: make(map[uint32][]byte)}
	off := 0
	for off < len(buf) {
		pages, end, ok := parseTxn(buf, off)
		if !ok {
			break
		}
		for _, pg := range pages {
			rec.Pages[pg.No] = pg.Data
		}
		rec.Txns++
		off = end
	}
	rec.ValidBytes = int64(off)
	return rec
}

// parseTxn parses the transaction starting at buf[start]. It returns its
// pages and the offset just past its COMMIT, or ok == false if the
// transaction is torn, malformed or has a bad CRC.
func parseTxn(buf []byte, start int) (pages []PageImage, end int, ok bool) {
	if start+BeginSize > len(buf) || buf[start] != RecBegin {
		return nil, 0, false
	}
	txid := binary.BigEndian.Uint64(buf[start+1:])
	pos := start + BeginSize
	for {
		if pos+headerSize > len(buf) {
			return nil, 0, false // torn
		}
		// Every record repeats its transaction's id. A mismatch means the
		// bytes aren't what the pager wrote.
		if binary.BigEndian.Uint64(buf[pos+1:]) != txid {
			return nil, 0, false
		}
		switch buf[pos] {
		case RecPage:
			if pos+PageRecSize > len(buf) {
				return nil, 0, false // torn
			}
			no := binary.BigEndian.Uint32(buf[pos+headerSize:])
			pages = append(pages, PageImage{No: no, Data: buf[pos+headerSize+4 : pos+PageRecSize]})
			pos += PageRecSize
		case RecCommit:
			if pos+CommitSize > len(buf) {
				return nil, 0, false // torn
			}
			crcAt := pos + headerSize
			// The CRC covers the whole transaction up to the crc field, so
			// a flipped bit anywhere in it, a record type or page number
			// included, is caught here.
			if binary.BigEndian.Uint32(buf[crcAt:]) != crc32.ChecksumIEEE(buf[start:crcAt]) {
				return nil, 0, false
			}
			return pages, pos + CommitSize, true
		default:
			return nil, 0, false // BEGIN inside a transaction, or junk
		}
	}
}

// Recover reads the whole WAL and replays it (see Replay). It doesn't
// change the file: the caller applies the pages, then checkpoints, which
// truncates the WAL.
//
// The WAL is read into memory at once. It stays small, because a commit
// that pushes it past 1000 page records triggers a checkpoint; the
// exception is one huge transaction, which the cache had to hold anyway.
func (w *WAL) Recover() (*Recovery, error) {
	buf := make([]byte, w.size)
	if n, err := w.f.ReadAt(buf, 0); int64(n) != w.size {
		return nil, fmt.Errorf("read wal: %w", err)
	}
	return Replay(buf), nil
}
