package catalog

import (
	"encoding/binary"
	"fmt"
)

// Catalog row layout (704 bytes, big-endian):
//
//	[0]        kind: 1 = table, 2 = index
//	[1:69]     name: 4-byte length + 64 bytes
//	[69:73]    root page of the object's tree
//	[73:77]    owning table id (indexes only, else 0)
//	[77]       indexed column number (indexes only)
//	[78]       number of columns (tables)
//	[79]       primary key column number (tables)
//	[80:704]   16 column slots of 39 bytes:
//	             name: 4-byte length + 32 bytes, type (1 byte), TEXT size (uint16)
//
// Every row has room for 16 columns, so the catalog tree can use one fixed
// value size like every other tree.
const (
	RowSize = 704

	kindTable byte = 1
	kindIndex byte = 2

	offKind       = 0
	offName       = 1
	offRoot       = 69
	offOwner      = 73
	offIndexedCol = 77
	offNumCols    = 78
	offPKCol      = 79
	offColumns    = 80

	slotSize    = 39
	slotOffName = 0  // 4-byte length + 32 bytes
	slotOffType = 36 // 1 byte
	slotOffSize = 37 // uint16
)

// putName writes a length-prefixed name into a field of max bytes. The
// caller has checked the length.
func putName(dst []byte, name string) {
	binary.BigEndian.PutUint32(dst, uint32(len(name)))
	copy(dst[4:], name)
}

// getName reads a length-prefixed name, rejecting a length beyond the
// field, which can only come from damaged bytes.
func getName(src []byte, max int) (string, error) {
	n := binary.BigEndian.Uint32(src)
	if n > uint32(max) {
		return "", fmt.Errorf("name length %d exceeds %d: %w", n, max, ErrCorrupt)
	}
	return string(src[4 : 4+n]), nil
}

// encodeTable serializes a table schema into a catalog row. The schema has
// already been validated, so every field fits.
func encodeTable(s *TableSchema) []byte {
	b := make([]byte, RowSize)
	b[offKind] = kindTable
	putName(b[offName:], s.Name)
	binary.BigEndian.PutUint32(b[offRoot:], s.Root)
	b[offNumCols] = byte(len(s.Columns))
	b[offPKCol] = byte(s.PK)
	for i, c := range s.Columns {
		slot := b[offColumns+i*slotSize:]
		putName(slot[slotOffName:], c.Name)
		slot[slotOffType] = byte(c.Type)
		binary.BigEndian.PutUint16(slot[slotOffSize:], uint16(c.Size))
	}
	return b
}

// encodeIndex serializes an index schema into a catalog row.
func encodeIndex(ix *IndexSchema) []byte {
	b := make([]byte, RowSize)
	b[offKind] = kindIndex
	putName(b[offName:], ix.Name)
	binary.BigEndian.PutUint32(b[offRoot:], ix.Root)
	binary.BigEndian.PutUint32(b[offOwner:], uint32(ix.TableID))
	b[offIndexedCol] = byte(ix.Column)
	return b
}

// decodeRow decodes a catalog row with key id into a table or an index
// (exactly one is non-nil). It checks everything a damaged row could get
// wrong, so the rest of the code can trust a loaded schema.
func decodeRow(id uint64, b []byte) (*TableSchema, *IndexSchema, error) {
	if len(b) != RowSize {
		return nil, nil, fmt.Errorf("catalog row %d is %d bytes, want %d: %w", id, len(b), RowSize, ErrCorrupt)
	}
	name, err := getName(b[offName:], MaxObjectNameLen)
	if err != nil {
		return nil, nil, fmt.Errorf("catalog row %d: %w", id, err)
	}
	root := binary.BigEndian.Uint32(b[offRoot:])
	switch b[offKind] {
	case kindTable:
		s := &TableSchema{ID: id, Name: name, Root: root, PK: int(b[offPKCol])}
		n := int(b[offNumCols])
		if n > MaxColumns {
			return nil, nil, fmt.Errorf("catalog row %d: %d columns: %w", id, n, ErrCorrupt)
		}
		for i := range n {
			slot := b[offColumns+i*slotSize:]
			cname, err := getName(slot[slotOffName:], MaxColumnNameLen)
			if err != nil {
				return nil, nil, fmt.Errorf("catalog row %d column %d: %w", id, i, err)
			}
			s.Columns = append(s.Columns, Column{
				Name: cname,
				Type: ColumnType(slot[slotOffType]),
				Size: int(binary.BigEndian.Uint16(slot[slotOffSize:])),
			})
		}
		// The same rules CREATE TABLE enforced must still hold.
		if _, err := validateTable(s.Name, s.Columns, pkName(s)); err != nil {
			return nil, nil, fmt.Errorf("catalog row %d (table %s): %v: %w", id, s.Name, err, ErrCorrupt)
		}
		return s, nil, nil
	case kindIndex:
		return nil, &IndexSchema{
			ID:      id,
			Name:    name,
			Root:    root,
			TableID: uint64(binary.BigEndian.Uint32(b[offOwner:])),
			Column:  int(b[offIndexedCol]),
		}, nil
	}
	return nil, nil, fmt.Errorf("catalog row %d: unknown kind %d: %w", id, b[offKind], ErrCorrupt)
}

// pkName returns the primary key column's name, or "" if the PK number is
// out of range (which validateTable then reports).
func pkName(s *TableSchema) string {
	if s.PK < 0 || s.PK >= len(s.Columns) {
		return ""
	}
	return s.Columns[s.PK].Name
}
