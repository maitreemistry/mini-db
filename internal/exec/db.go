package exec

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"minidb/internal/btree"
	"minidb/internal/catalog"
	"minidb/internal/sql/ast"
	"minidb/internal/storage"
)

// Transaction control errors, from the pager. Check them with errors.Is.
var (
	ErrTxnOpen = storage.ErrTxnOpen // BEGIN inside a transaction
	ErrNoTxn   = storage.ErrNoTxn   // COMMIT or ROLLBACK outside one
)

// DB is an open database: the pager underneath and the catalog of tables.
type DB struct {
	pager   *storage.Pager
	catalog *catalog.Catalog
	// forceFullScan makes every statement ignore the planner and scan the
	// whole table. Tests use it to check each plan against a full scan.
	forceFullScan bool
	// changeHook, when set, runs before UPDATE or DELETE changes its i-th
	// row; an error fails the statement there. Tests use it to make a
	// statement fail halfway, after it has already changed pages.
	changeHook func(i int) error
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
	// A new file's header and empty catalog are changes made without
	// Begin. Commit them now, so every statement starts with nothing
	// pending (and a new database is durable as soon as Open returns).
	if err := p.Commit(); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), p.Close())
	}
	return &DB{pager: p, catalog: c}, nil
}

// InTxn reports whether an explicit transaction (BEGIN without COMMIT or
// ROLLBACK yet) is open.
func (db *DB) InTxn() bool { return db.pager.InTxn() }

// Close closes the database. An open transaction is rolled back, as if
// the program had stopped; everything committed is checkpointed into the
// .db file.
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
//
// BEGIN, COMMIT and ROLLBACK control an explicit transaction. Any other
// statement outside one runs in its own transaction (auto-commit): it is
// committed if it succeeds and rolled back if it fails, so a statement
// either happens completely or not at all. Inside an explicit
// transaction, a failing statement rolls back the whole transaction, and
// the error says so.
func (db *DB) Execute(stmt ast.Statement) (*Result, error) {
	switch stmt.(type) {
	case *ast.Begin:
		if err := db.pager.Begin(); err != nil {
			return nil, err
		}
		return &Result{Message: "Transaction started."}, nil
	case *ast.Commit:
		// The pager's Commit outside a transaction would commit the
		// implicit one; for the user that's an error that changes nothing.
		if !db.pager.InTxn() {
			return nil, ErrNoTxn
		}
		if err := db.pager.Commit(); err != nil {
			return nil, err
		}
		return &Result{Message: "Committed."}, nil
	case *ast.Rollback:
		if err := db.rollback(); err != nil {
			return nil, err
		}
		return &Result{Message: "Rolled back."}, nil
	}

	if db.pager.InTxn() {
		res, err := db.run(stmt)
		if err != nil {
			if rbErr := db.rollback(); rbErr != nil {
				return nil, errors.Join(err, rbErr)
			}
			return nil, fmt.Errorf("%w (transaction rolled back)", err)
		}
		return res, nil
	}

	if err := db.pager.Begin(); err != nil {
		return nil, err
	}
	res, err := db.run(stmt)
	if err != nil {
		return nil, errors.Join(err, db.rollback())
	}
	// A SELECT touched no pages, so this Commit writes nothing.
	if err := db.pager.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// rollback rolls back the pager's transaction, then reloads the catalog
// cache, which may hold tables created or dropped in the transaction.
func (db *DB) rollback() error {
	if err := db.pager.Rollback(); err != nil {
		return err
	}
	if err := db.catalog.Reload(); err != nil {
		return fmt.Errorf("reload catalog after rollback: %w", err)
	}
	return nil
}

// run executes one statement other than BEGIN, COMMIT or ROLLBACK.
func (db *DB) run(stmt ast.Statement) (*Result, error) {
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
	case *ast.CreateIndex:
		return db.createIndex(s)
	case *ast.Select:
		return db.selectRows(s, false)
	case *ast.Update:
		return db.update(s, false)
	case *ast.Delete:
		return db.delete(s, false)
	case *ast.Explain:
		switch inner := s.Stmt.(type) {
		case *ast.Select:
			return db.selectRows(inner, true)
		case *ast.Update:
			return db.update(inner, true)
		case *ast.Delete:
			return db.delete(inner, true)
		}
		return nil, fmt.Errorf("can't EXPLAIN %T", s.Stmt)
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

// Schema returns the CREATE TABLE statement of the named table, followed
// by a CREATE INDEX statement for each of its indexes, separated by ";\n".
func (db *DB) Schema(name string) (string, error) {
	s, err := db.catalog.Table(name)
	if err != nil {
		return "", err
	}
	stmts := []string{s.SQL()}
	for _, ix := range db.catalog.Indexes(name) {
		stmts = append(stmts, ix.SQL(s))
	}
	return strings.Join(stmts, ";\n"), nil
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
