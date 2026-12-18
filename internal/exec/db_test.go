package exec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/catalog"
	"minidb/internal/sql"
	"minidb/internal/storage"
)

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

// openDB opens a database that is closed when the test ends (unless the
// test closed it already).
func openDB(t *testing.T, path string) *DB {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func closeDB(t *testing.T, db *DB) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// run parses and executes one statement.
func run(t *testing.T, db *DB, src string) (*Result, error) {
	t.Helper()
	stmt, err := sql.Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return db.Execute(stmt)
}

func mustRun(t *testing.T, db *DB, src string) *Result {
	t.Helper()
	res, err := run(t, db, src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return res
}

// insertRaw puts a row straight into a table's tree. INSERT arrives with
// the rest of the executor; until then this lets tests put data in tables.
func insertRaw(t *testing.T, db *DB, table string, row Row) {
	t.Helper()
	s, err := db.catalog.Table(table)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := db.openTree(s)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, s.RowSize())
	if err := encodeRow(s, row, buf); err != nil {
		t.Fatal(err)
	}
	if err := tree.Insert(keyOf(row[s.PK].Int), buf); err != nil {
		t.Fatal(err)
	}
}

// scanRaw reads every row of a table's tree in key order.
func scanRaw(t *testing.T, db *DB, table string) []Row {
	t.Helper()
	s, err := db.catalog.Table(table)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := db.openTree(s)
	if err != nil {
		t.Fatal(err)
	}
	var rows []Row
	c := tree.Cursor()
	for err := c.First(); c.Valid() || err != nil; err = c.Next() {
		if err != nil {
			t.Fatal(err)
		}
		r, err := decodeRow(s, c.Value())
		if err != nil {
			t.Fatal(err)
		}
		if pkOf(c.Key()) != r[s.PK].Int {
			t.Fatalf("row under key %d has pk %d", pkOf(c.Key()), r[s.PK].Int)
		}
		rows = append(rows, r)
	}
	return rows
}

func TestCreateTable(t *testing.T) {
	db := openDB(t, dbPath(t))
	res := mustRun(t, db, "CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id))")
	if res.Message != "Created table users." {
		t.Errorf("message = %q", res.Message)
	}
	s, err := db.catalog.Table("users")
	if err != nil {
		t.Fatal(err)
	}
	want := []catalog.Column{
		{Name: "id", Type: catalog.TypeInt},
		{Name: "username", Type: catalog.TypeText, Size: 32},
		{Name: "email", Type: catalog.TypeText, Size: 255},
	}
	if !reflect.DeepEqual(s.Columns, want) || s.PK != 0 || s.RowSize() != 299 {
		t.Errorf("schema = %+v (row size %d)", s, s.RowSize())
	}
	// TEXT without a size defaults to 255; the PK may be any column.
	mustRun(t, db, "create table notes (body text, n int, primary key (n))")
	s, _ = db.catalog.Table("notes")
	if s.Columns[0].Size != 255 || s.PK != 1 {
		t.Errorf("notes schema = %+v", s)
	}
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"notes", "users"}) {
		t.Errorf("Tables() = %v", got)
	}
}

func TestCreateTableErrors(t *testing.T) {
	cols16 := make([]string, 16)
	cols17 := make([]string, 17)
	for i := range cols17 {
		if i < 16 {
			cols16[i] = fmt.Sprintf("c%d INT", i)
		}
		cols17[i] = fmt.Sprintf("c%d INT", i)
	}
	tests := []struct {
		name    string
		src     string
		wantErr error
		msg     string
	}{
		{"already exists", "CREATE TABLE t (id INT, PRIMARY KEY (id))", catalog.ErrTableExists, "table already exists: t"},
		{"no primary key", "CREATE TABLE u (id INT)", catalog.ErrBadSchema, "needs a PRIMARY KEY"},
		{"TEXT primary key", "CREATE TABLE u (name TEXT(5), PRIMARY KEY (name))", catalog.ErrBadSchema, "must be INT"},
		{"unknown pk column", "CREATE TABLE u (id INT, PRIMARY KEY (nope))", catalog.ErrBadSchema, "not a column"},
		{"duplicate column", "CREATE TABLE u (id INT, id INT, PRIMARY KEY (id))", catalog.ErrBadSchema, "duplicate column name id"},
		{"too many columns", "CREATE TABLE u (" + strings.Join(cols17, ", ") + ", PRIMARY KEY (c0))", catalog.ErrBadSchema, "17 columns, max 16"},
		{"TEXT(0)", "CREATE TABLE u (id INT, a TEXT(0), PRIMARY KEY (id))", catalog.ErrBadSchema, "at least 1"},
		{"row too big", "CREATE TABLE u (id INT, a TEXT(1000), b TEXT(400), PRIMARY KEY (id))", catalog.ErrBadSchema, "row size 1412 bytes exceeds the max 1354"},
		{"huge TEXT size", "CREATE TABLE u (id INT, a TEXT(9223372036854775807), PRIMARY KEY (id))", catalog.ErrBadSchema, "larger than the max row size"},
		{"table name too long", "CREATE TABLE " + strings.Repeat("x", 65) + " (id INT, PRIMARY KEY (id))", catalog.ErrBadSchema, "65 bytes, max 64"},
		{"column name too long", "CREATE TABLE u (" + strings.Repeat("c", 33) + " INT, PRIMARY KEY (id))", catalog.ErrBadSchema, "33 bytes, max 32"},
	}
	db := openDB(t, dbPath(t))
	mustRun(t, db, "CREATE TABLE t (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "CREATE TABLE sixteen ("+strings.Join(cols16, ", ")+", PRIMARY KEY (c0))")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := run(t, db, tt.src)
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error = %v\nwant %v containing %q", err, tt.wantErr, tt.msg)
			}
		})
	}
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"sixteen", "t"}) {
		t.Errorf("tables after failed creates = %v", got)
	}
}

func TestDropTable(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	mustRun(t, db, "CREATE TABLE a (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "CREATE TABLE b (id INT, s TEXT(5), PRIMARY KEY (id))")
	insertRaw(t, db, "b", Row{IntValue(1), TextValue("x")})

	res := mustRun(t, db, "DROP TABLE b")
	if res.Message != "Dropped table b." {
		t.Errorf("message = %q", res.Message)
	}
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("tables = %v", got)
	}
	_, err := run(t, db, "DROP TABLE b")
	if !errors.Is(err, catalog.ErrTableNotFound) || err.Error() != "no such table: b" {
		t.Errorf("drop again = %v, want \"no such table: b\"", err)
	}
	if _, err := db.Schema("b"); !errors.Is(err, catalog.ErrTableNotFound) {
		t.Errorf("Schema(b) = %v", err)
	}
	closeDB(t, db)

	// Gone after reopen too, and a new b starts empty.
	db = openDB(t, path)
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("tables after reopen = %v", got)
	}
	mustRun(t, db, "CREATE TABLE b (id INT, s TEXT(5), PRIMARY KEY (id))")
	if rows := scanRaw(t, db, "b"); len(rows) != 0 {
		t.Errorf("recreated b has %d rows from the old table", len(rows))
	}
}

// Tables, their schemas and their data survive reopen.
func TestSchemaAndDataSurviveReopen(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	mustRun(t, db, "CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id))")
	mustRun(t, db, "CREATE TABLE scores (player TEXT(20), points INT, id INT, PRIMARY KEY (id))")
	var users, scores []Row
	for i := range 200 { // enough to split both tables' trees
		u := Row{IntValue(int32(i - 100)), TextValue(fmt.Sprintf("user%d", i)), TextValue(fmt.Sprintf("u%d@x.io", i))}
		s := Row{TextValue(fmt.Sprintf("p%d", i)), IntValue(int32(i * 7)), IntValue(int32(i))}
		insertRaw(t, db, "users", u)
		insertRaw(t, db, "scores", s)
		users = append(users, u)
		scores = append(scores, s)
	}
	wantSchema, _ := db.Schema("scores")
	closeDB(t, db)

	db = openDB(t, path)
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"scores", "users"}) {
		t.Fatalf("tables after reopen = %v", got)
	}
	if got, _ := db.Schema("scores"); got != wantSchema {
		t.Errorf("schema after reopen = %q, want %q", got, wantSchema)
	}
	if got := scanRaw(t, db, "users"); !reflect.DeepEqual(got, users) {
		t.Errorf("users rows differ after reopen (%d rows)", len(got))
	}
	if got := scanRaw(t, db, "scores"); !reflect.DeepEqual(got, scores) {
		t.Errorf("scores rows differ after reopen (%d rows)", len(got))
	}
}

func TestSchemaSQL(t *testing.T) {
	db := openDB(t, dbPath(t))
	src := "CREATE TABLE t (name TEXT, id INT, bio TEXT(1000), PRIMARY KEY (id))"
	mustRun(t, db, src)
	got, err := db.Schema("t")
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE TABLE t (name TEXT(255), id INT, bio TEXT(1000), PRIMARY KEY (id))"
	if got != want {
		t.Errorf("Schema = %q\nwant     %q", got, want)
	}
	// It is valid SQL that recreates the same table.
	db2 := openDB(t, dbPath(t))
	mustRun(t, db2, got)
	again, _ := db2.Schema("t")
	if again != got {
		t.Errorf("recreated schema %q != %q", again, got)
	}
}

func TestDumpTree(t *testing.T) {
	db := openDB(t, dbPath(t))
	mustRun(t, db, "CREATE TABLE t (id INT, PRIMARY KEY (id))")
	for _, id := range []int32{3, -1, 10} {
		insertRaw(t, db, "t", Row{IntValue(id)})
	}
	var b strings.Builder
	if err := db.DumpTree(&b, "t"); err != nil {
		t.Fatal(err)
	}
	// Page 1 is the catalog, so t's root is page 2.
	if want := "leaf page 2 (3 cells)\n  - -1\n  - 3\n  - 10\n"; b.String() != want {
		t.Errorf("DumpTree =\n%s\nwant\n%s", b.String(), want)
	}
	if err := db.DumpTree(&b, "nope"); !errors.Is(err, catalog.ErrTableNotFound) {
		t.Errorf("DumpTree(nope) = %v", err)
	}
}

func TestStatementsNotSupportedYet(t *testing.T) {
	db := openDB(t, dbPath(t))
	mustRun(t, db, "CREATE TABLE t (id INT, PRIMARY KEY (id))")
	for _, src := range []string{"BEGIN", "COMMIT", "ROLLBACK"} { // Phase 7
		if _, err := run(t, db, src); !errors.Is(err, ErrNotSupported) {
			t.Errorf("%s: %v, want ErrNotSupported", src, err)
		}
	}
}

func TestOpenRejectsBadFiles(t *testing.T) {
	t.Run("not a database", func(t *testing.T) {
		path := dbPath(t)
		if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(path); !errors.Is(err, storage.ErrBadFileSize) {
			if err == nil {
				db.Close()
			}
			t.Errorf("Open = %v, want ErrBadFileSize", err)
		}
	})
	t.Run("file from before the catalog", func(t *testing.T) {
		path := dbPath(t)
		p, err := storage.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.Allocate(); err != nil { // a page, but no catalog root
			t.Fatal(err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := Open(path)
		if !errors.Is(err, catalog.ErrCorrupt) {
			if err == nil {
				db.Close()
			}
			t.Errorf("Open = %v, want catalog.ErrCorrupt", err)
		}
		if err := os.Remove(path); err != nil {
			t.Errorf("file left open after failed Open: %v", err)
		}
	})
}

func TestConstants(t *testing.T) {
	got := map[string]int{}
	for _, c := range Constants() {
		got[c.Name] = c.Value
	}
	want := map[string]int{
		"page size": 4096, "leaf header size": 10, "internal cell size": 12,
		"max internal keys": 340, "max row size": 1354, "max columns": 16, "catalog row size": 704,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Constants() = %v\nwant %v", got, want)
	}
}
