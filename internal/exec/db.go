package exec

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	"minidb/internal/btree"
	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
	"minidb/internal/storage"
)

// ErrNotSupported is returned for statements the executor can't run yet.
var ErrNotSupported = errors.New("not supported yet")

// DB is an open database: the pager underneath and the catalog of tables.
type DB struct {
	pager   *storage.Pager
	catalog *catalog.Catalog
	// forceFullScan makes every statement ignore the planner and scan the
	// whole table. Tests use it to check each plan against a full scan.
	forceFullScan bool
}

// Open opens (or creates) the database file at path.
func Open(path string) (*DB, error) {
	p, err := storage.Open(path)
	if err != nil {
		return nil, err
	}
	c, err := catalog.Open(p)
	if err != nil {
		// Close the file before failing (Windows can't delete open files).
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), p.Close())
	}
	return &DB{pager: p, catalog: c}, nil
}

// Close saves every change to disk and closes the file.
func (db *DB) Close() error {
	return db.pager.Close()
}

// Result is what a statement returns. A SELECT fills Columns and Rows
// (Rows is non-nil, possibly empty); other statements set Message. Plan is
// how a SELECT, UPDATE or DELETE read the table.
type Result struct {
	Message string
	Columns []string
	Rows    []Row
	Plan    *Plan
}

// Execute runs one parsed statement.
func (db *DB) Execute(stmt ast.Statement) (*Result, error) {
	switch s := stmt.(type) {
	case *ast.CreateTable:
		return db.createTable(s)
	case *ast.DropTable:
		if err := db.catalog.DropTable(s.Name); err != nil {
			return nil, err
		}
		return &Result{Message: "Dropped table " + s.Name + "."}, nil
	case *ast.Insert:
		return db.insert(s)
	case *ast.Select:
		return db.selectRows(s)
	case *ast.Update:
		return db.update(s)
	case *ast.Delete:
		return db.delete(s)
	case *ast.Begin, *ast.Commit, *ast.Rollback:
		return nil, fmt.Errorf("%s: %w", stmt, ErrNotSupported)
	}
	return nil, fmt.Errorf("unknown statement %T", stmt)
}

func (db *DB) createTable(s *ast.CreateTable) (*Result, error) {
	cols := make([]catalog.Column, len(s.Columns))
	for i, c := range s.Columns {
		col := catalog.Column{Name: c.Name}
		switch c.Type {
		case ast.TypeInt:
			col.Type = catalog.TypeInt
		case ast.TypeText:
			col.Type = catalog.TypeText
			// The parser allows any int64 size; anything this large is
			// rejected by the catalog anyway, so clamp rather than let the
			// conversion to int wrap around on a 32-bit platform.
			col.Size = int(min(c.Size, math.MaxInt32))
		}
		cols[i] = col
	}
	if _, err := db.catalog.CreateTable(s.Name, cols, s.PrimaryKey); err != nil {
		return nil, err
	}
	return &Result{Message: "Created table " + s.Name + "."}, nil
}

// Tables returns the names of all tables, sorted.
func (db *DB) Tables() []string {
	var names []string
	for _, s := range db.catalog.Tables() {
		names = append(names, s.Name)
	}
	return names
}

// Schema returns the CREATE TABLE statement of the named table.
func (db *DB) Schema(name string) (string, error) {
	s, err := db.catalog.Table(name)
	if err != nil {
		return "", err
	}
	return s.SQL(), nil
}

// openTree opens the B+ tree that holds a table's rows.
func (db *DB) openTree(s *catalog.TableSchema) (*btree.BTree, error) {
	tree, err := btree.Open(db.pager, s.Root, s.RowSize())
	if err != nil {
		return nil, fmt.Errorf("table %s: %w", s.Name, err)
	}
	return tree, nil
}

// keyOf returns a table tree's key for a primary key value. EncodeInt
// makes the tree's unsigned key order equal to signed int order.
func keyOf(pk int32) uint64 { return uint64(btree.EncodeInt(pk)) }

// pkOf reverses keyOf.
func pkOf(k uint64) int32 { return btree.DecodeInt(uint32(k)) }

// DumpTree writes the named table's B+ tree to w, keys shown as primary
// key values.
func (db *DB) DumpTree(w io.Writer, name string) error {
	s, err := db.catalog.Table(name)
	if err != nil {
		return err
	}
	tree, err := db.openTree(s)
	if err != nil {
		return err
	}
	return tree.Dump(w, func(k uint64) string { return strconv.Itoa(int(pkOf(k))) })
}

// Constant is a named storage constant, for the .constants command.
type Constant struct {
	Name  string
	Value int
}

// Constants returns the storage layout constants.
func Constants() []Constant {
	return []Constant{
		{"page size", storage.PageSize},
		{"leaf header size", btree.LeafHeaderSize},
		{"internal cell size", 4 + btree.KeySize},
		{"max internal keys", (storage.PageSize - btree.LeafHeaderSize) / (4 + btree.KeySize)},
		{"max row size", catalog.MaxRowSize},
		{"max columns", catalog.MaxColumns},
		{"catalog row size", catalog.RowSize},
	}
}
