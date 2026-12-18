package catalog

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Limits of the catalog format.
const (
	MaxColumns       = 16
	MaxColumnNameLen = 32   // bytes
	MaxObjectNameLen = 64   // bytes, for tables and indexes
	MaxRowSize       = 1354 // bytes: at least 3 rows fit in a leaf
	intSize          = 4    // an INT column
	textLengthPrefix = 4    // a TEXT(n) column is a 4-byte length + n bytes
)

// Errors returned by the catalog. Check them with errors.Is.
var (
	ErrTableExists   = errors.New("table already exists")
	ErrTableNotFound = errors.New("no such table")
	ErrBadSchema     = errors.New("invalid table definition")
	ErrCorrupt       = errors.New("corrupt catalog")
	ErrIndexExists   = errors.New("index already exists")
	ErrBadIndex      = errors.New("invalid index definition")
)

// ColumnType is a column's type. The values are the on-disk type codes.
type ColumnType uint8

const (
	TypeInt  ColumnType = 1
	TypeText ColumnType = 2
)

func (t ColumnType) String() string {
	switch t {
	case TypeInt:
		return "INT"
	case TypeText:
		return "TEXT"
	}
	return "type(" + strconv.Itoa(int(t)) + ")"
}

// Column is one column of a table.
type Column struct {
	Name string
	Type ColumnType
	Size int // TEXT(n): n bytes; 0 for INT
}

// StoredSize is the number of bytes the column takes in a row.
func (c Column) StoredSize() int {
	if c.Type == TypeInt {
		return intSize
	}
	return textLengthPrefix + c.Size
}

// TableSchema describes a table: its columns in order, which one is the
// primary key, and the root page of the B+ tree holding its rows.
type TableSchema struct {
	ID      uint64 // catalog tree key
	Name    string
	Root    uint32
	Columns []Column
	PK      int // index into Columns
}

// RowSize is the size of one serialized row: the sum of the column sizes.
// It is also the value size of the table's B+ tree.
func (s *TableSchema) RowSize() int {
	n := 0
	for _, c := range s.Columns {
		n += c.StoredSize()
	}
	return n
}

// ColumnIndex returns the position of the named column, or -1.
func (s *TableSchema) ColumnIndex(name string) int {
	for i, c := range s.Columns {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// SQL returns the CREATE TABLE statement that defines the table.
func (s *TableSchema) SQL() string {
	parts := make([]string, 0, len(s.Columns)+1)
	for _, c := range s.Columns {
		if c.Type == TypeInt {
			parts = append(parts, c.Name+" INT")
		} else {
			parts = append(parts, fmt.Sprintf("%s TEXT(%d)", c.Name, c.Size))
		}
	}
	parts = append(parts, "PRIMARY KEY ("+s.Columns[s.PK].Name+")")
	return "CREATE TABLE " + s.Name + " (" + strings.Join(parts, ", ") + ")"
}

// IndexSchema describes a secondary index on one column of a table. Its
// B+ tree has valueSize 0: the key alone (btree.IndexKey) holds the
// indexed value's colKey and the row's primary key.
type IndexSchema struct {
	ID      uint64
	Name    string
	Root    uint32
	TableID uint64
	Column  int // indexed column number in the table
}

// SQL returns the CREATE INDEX statement for the index on table t.
func (ix *IndexSchema) SQL(t *TableSchema) string {
	return "CREATE INDEX " + ix.Name + " ON " + t.Name + " (" + t.Columns[ix.Column].Name + ")"
}

// validateTable checks a table definition against the format's limits and
// the rules for tables. pk is the name of the primary key column ("" if
// none was given). It returns the primary key's column index.
func validateTable(name string, cols []Column, pk string) (int, error) {
	bad := func(format string, args ...any) (int, error) {
		return -1, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), ErrBadSchema)
	}
	if name == "" {
		return bad("table name is empty")
	}
	if len(name) > MaxObjectNameLen {
		return bad("table name is %d bytes, max %d", len(name), MaxObjectNameLen)
	}
	if len(cols) == 0 {
		return bad("table %s has no columns", name)
	}
	if len(cols) > MaxColumns {
		return bad("table %s has %d columns, max %d", name, len(cols), MaxColumns)
	}
	seen := map[string]bool{}
	rowSize := 0
	for _, c := range cols {
		if c.Name == "" {
			return bad("column name is empty")
		}
		if len(c.Name) > MaxColumnNameLen {
			return bad("column name %s is %d bytes, max %d", c.Name, len(c.Name), MaxColumnNameLen)
		}
		if seen[c.Name] {
			return bad("duplicate column name %s", c.Name)
		}
		seen[c.Name] = true
		switch c.Type {
		case TypeInt:
			if c.Size != 0 {
				return bad("INT column %s has a size", c.Name)
			}
		case TypeText:
			if c.Size < 1 {
				return bad("column %s: TEXT size must be at least 1, got %d", c.Name, c.Size)
			}
			// Check one column on its own first, so a huge size can't
			// overflow the sum below.
			if c.Size > MaxRowSize {
				return bad("column %s: TEXT(%d) is larger than the max row size %d", c.Name, c.Size, MaxRowSize)
			}
		default:
			return bad("column %s has unknown type %d", c.Name, c.Type)
		}
		rowSize += c.StoredSize()
	}
	if rowSize > MaxRowSize {
		return bad("row size %d bytes exceeds the max %d", rowSize, MaxRowSize)
	}
	if pk == "" {
		return bad("table %s needs a PRIMARY KEY", name)
	}
	pkIdx := -1
	for i, c := range cols {
		if c.Name == pk {
			pkIdx = i
		}
	}
	if pkIdx < 0 {
		return bad("PRIMARY KEY column %s is not a column of %s", pk, name)
	}
	if cols[pkIdx].Type != TypeInt {
		return bad("PRIMARY KEY column %s must be INT", pk)
	}
	return pkIdx, nil
}
