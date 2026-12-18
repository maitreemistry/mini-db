package exec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"

	"minidb/internal/catalog"
)

// Errors about row values. Check them with errors.Is.
var (
	ErrTextTooLong  = errors.New("text too long")
	ErrTypeMismatch = errors.New("type mismatch")
	ErrCorruptRow   = errors.New("corrupt row")
)

// Value is one column value: an INT or a TEXT. There are no NULLs.
type Value struct {
	Type catalog.ColumnType
	Int  int32
	Text string
}

// IntValue and TextValue build values.
func IntValue(v int32) Value   { return Value{Type: catalog.TypeInt, Int: v} }
func TextValue(s string) Value { return Value{Type: catalog.TypeText, Text: s} }

// String formats the value for display: the number, or the text as is.
func (v Value) String() string {
	if v.Type == catalog.TypeInt {
		return strconv.Itoa(int(v.Int))
	}
	return v.Text
}

// Row is one row's values, in the table's column order.
type Row []Value

// encodeRow writes row into dst[:s.RowSize()] in the table's row format:
// the columns in schema order, each in a fixed number of bytes, big-endian.
//
//	INT      4 bytes, two's-complement int32 (the value itself, not the
//	         key encoding)
//	TEXT(n)  4-byte length in bytes, then n bytes, zero-padded
//
// Every column has a fixed size, so every row of a table has the same size
// and is the value of one B+ tree cell. dst is zeroed first, so no bytes of
// an older row survive in the padding.
func encodeRow(s *catalog.TableSchema, row Row, dst []byte) error {
	if len(row) != len(s.Columns) {
		return fmt.Errorf("table %s has %d columns, got %d values", s.Name, len(s.Columns), len(row))
	}
	if len(dst) < s.RowSize() {
		return fmt.Errorf("encode row: buffer is %d bytes, need %d", len(dst), s.RowSize())
	}
	dst = dst[:s.RowSize()]
	clear(dst)
	off := 0
	for i, c := range s.Columns {
		v := row[i]
		if v.Type != c.Type {
			return fmt.Errorf("column %s is %s, got a %s value: %w", c.Name, c.Type, v.Type, ErrTypeMismatch)
		}
		switch c.Type {
		case catalog.TypeInt:
			// uint32(int32) keeps the same 32 bits, so negatives round-trip.
			binary.BigEndian.PutUint32(dst[off:], uint32(v.Int))
		case catalog.TypeText:
			// len() of a Go string counts bytes, which is what TEXT(n) limits.
			if len(v.Text) > c.Size {
				return fmt.Errorf("column %s: text is %d bytes, max %d: %w", c.Name, len(v.Text), c.Size, ErrTextTooLong)
			}
			binary.BigEndian.PutUint32(dst[off:], uint32(len(v.Text)))
			copy(dst[off+4:], v.Text)
		}
		off += c.StoredSize()
	}
	return nil
}

// decodeRow reads a row written by encodeRow.
func decodeRow(s *catalog.TableSchema, src []byte) (Row, error) {
	if len(src) != s.RowSize() {
		return nil, fmt.Errorf("table %s: row is %d bytes, want %d: %w", s.Name, len(src), s.RowSize(), ErrCorruptRow)
	}
	row := make(Row, len(s.Columns))
	off := 0
	for i, c := range s.Columns {
		switch c.Type {
		case catalog.TypeInt:
			row[i] = IntValue(int32(binary.BigEndian.Uint32(src[off:])))
		case catalog.TypeText:
			// A length bigger than the column means damaged bytes; trusting
			// it would read into the next column.
			n := binary.BigEndian.Uint32(src[off:])
			if n > uint32(c.Size) {
				return nil, fmt.Errorf("table %s column %s: length %d exceeds %d: %w", s.Name, c.Name, n, c.Size, ErrCorruptRow)
			}
			row[i] = TextValue(string(src[off+4 : off+4+int(n)]))
		}
		off += c.StoredSize()
	}
	return row, nil
}
