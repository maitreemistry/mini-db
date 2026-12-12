package exec

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Column limits of the fixed Phase 1–5 users table:
// id INT, username TEXT(32), email TEXT(255).
// TEXT sizes count bytes, not characters, because rows are stored with a
// fixed number of bytes per column (Phase 2 onward).
const (
	UsernameMaxBytes = 32
	EmailMaxBytes    = 255
)

// RowSize is the serialized size of a users row: an INT is 4 bytes and a
// TEXT(n) is a 4-byte length plus n bytes. 4 + (4+32) + (4+255) = 299.
const RowSize = 4 + (4 + UsernameMaxBytes) + (4 + EmailMaxBytes)

// Byte offsets of each column inside a serialized row.
const (
	offID          = 0
	offUsernameLen = offID + 4
	offUsername    = offUsernameLen + 4
	offEmailLen    = offUsername + UsernameMaxBytes
	offEmail       = offEmailLen + 4
)

// ErrCorruptRow is returned when serialized row bytes can't be decoded.
var ErrCorruptRow = errors.New("corrupt row")

// ErrTextTooLong is returned when a TEXT value has more bytes than its
// column allows. Callers can check for it with errors.Is.
var ErrTextTooLong = errors.New("text too long")

// Row is one row of the fixed users table.
type Row struct {
	ID       int32
	Username string
	Email    string
}

// Validate checks the row against the column limits. len() of a Go string
// is its length in bytes (UTF-8), which is exactly what TEXT(n) limits.
func (r Row) Validate() error {
	if len(r.Username) > UsernameMaxBytes {
		return fmt.Errorf("username is %d bytes, max %d: %w", len(r.Username), UsernameMaxBytes, ErrTextTooLong)
	}
	if len(r.Email) > EmailMaxBytes {
		return fmt.Errorf("email is %d bytes, max %d: %w", len(r.Email), EmailMaxBytes, ErrTextTooLong)
	}
	return nil
}

// String formats the row as "(id, username, email)". Implementing String
// makes Row satisfy fmt.Stringer, so fmt.Println(row) uses this format.
func (r Row) String() string {
	return fmt.Sprintf("(%d, %s, %s)", r.ID, r.Username, r.Email)
}

// Serialize writes r into dst[:RowSize] in the on-disk row format.
// It writes in place (dst is usually a slice of a page) rather than
// returning a new slice, so inserting a row allocates nothing.
//
// Layout, all big-endian:
//
//	[0:4]     id as a two's-complement int32
//	[4:8]     username length in bytes
//	[8:40]    username bytes, zero-padded to 32
//	[40:44]   email length in bytes
//	[44:299]  email bytes, zero-padded to 255
func (r Row) Serialize(dst []byte) error {
	if len(dst) < RowSize {
		return fmt.Errorf("serialize row: buffer is %d bytes, need %d", len(dst), RowSize)
	}
	if err := r.Validate(); err != nil {
		return err
	}
	dst = dst[:RowSize]
	// Zero first: dst may hold an older row, and its bytes must not leak
	// into the padding after a shorter string.
	clear(dst)
	// uint32(int32) keeps the same 32 bits, so negative ids round-trip.
	binary.BigEndian.PutUint32(dst[offID:], uint32(r.ID))
	putText(dst[offUsernameLen:], r.Username)
	putText(dst[offEmailLen:], r.Email)
	return nil
}

// DeserializeRow decodes a row written by Serialize.
func DeserializeRow(src []byte) (Row, error) {
	if len(src) < RowSize {
		return Row{}, fmt.Errorf("row is %d bytes, need %d: %w", len(src), RowSize, ErrCorruptRow)
	}
	username, err := getText(src[offUsernameLen:], UsernameMaxBytes)
	if err != nil {
		return Row{}, fmt.Errorf("username: %w", err)
	}
	email, err := getText(src[offEmailLen:], EmailMaxBytes)
	if err != nil {
		return Row{}, fmt.Errorf("email: %w", err)
	}
	return Row{
		ID:       int32(binary.BigEndian.Uint32(src[offID:])),
		Username: username,
		Email:    email,
	}, nil
}

// putText writes a TEXT column: a 4-byte length, then the bytes. The
// caller has already zeroed the padding and checked the length.
func putText(dst []byte, s string) {
	binary.BigEndian.PutUint32(dst, uint32(len(s)))
	copy(dst[4:], s)
}

// getText reads a TEXT(maxBytes) column. A length bigger than the column
// means the bytes are damaged; trusting it would read into the next column.
func getText(src []byte, maxBytes int) (string, error) {
	n := binary.BigEndian.Uint32(src)
	if n > uint32(maxBytes) {
		return "", fmt.Errorf("length %d exceeds %d: %w", n, maxBytes, ErrCorruptRow)
	}
	// string(bytes) copies, so the result doesn't alias the page.
	return string(src[4 : 4+n]), nil
}
