package catalog

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/btree"
	"minidb/internal/storage"
)

// --- helpers ---

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

// openCatalog opens the pager and catalog at path. The pager is closed at
// the end of the test unless the test closes it first.
func openCatalog(t *testing.T, path string) (*Catalog, *storage.Pager) {
	t.Helper()
	p, err := storage.Open(path)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	c, err := Open(p)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	return c, p
}

func closePager(t *testing.T, p *storage.Pager) {
	t.Helper()
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

var usersCols = []Column{
	{Name: "id", Type: TypeInt},
	{Name: "username", Type: TypeText, Size: 32},
	{Name: "email", Type: TypeText, Size: 255},
}

func mustCreate(t *testing.T, c *Catalog, name string, cols []Column, pk string) *TableSchema {
	t.Helper()
	s, err := c.CreateTable(name, cols, pk)
	if err != nil {
		t.Fatalf("CreateTable(%s): %v", name, err)
	}
	return s
}

func tableNames(c *Catalog) []string {
	var names []string
	for _, s := range c.Tables() {
		names = append(names, s.Name)
	}
	return names
}

// --- tests ---

func TestNewDatabaseCatalogAtPage1(t *testing.T) {
	path := dbPath(t)
	c, p := openCatalog(t, path)
	if p.CatalogRoot() != 1 {
		t.Errorf("catalog root = %d, want 1", p.CatalogRoot())
	}
	if c.tree.ValueSize() != 704 || c.tree.MaxLeafCells() != 5 {
		t.Errorf("catalog tree: value size %d, %d cells per leaf; want 704, 5", c.tree.ValueSize(), c.tree.MaxLeafCells())
	}
	if len(c.Tables()) != 0 {
		t.Errorf("new catalog has tables: %v", tableNames(c))
	}
	closePager(t, p)

	// The header on disk records it.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.BigEndian.Uint32(raw[16:20]); got != 1 {
		t.Errorf("header catalog root on disk = %d, want 1", got)
	}
}

func TestRowSizeAndSQL(t *testing.T) {
	s := &TableSchema{Name: "users", Columns: usersCols, PK: 0}
	if got := s.RowSize(); got != 299 {
		t.Errorf("users RowSize = %d, want 299", got)
	}
	want := "CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id))"
	if got := s.SQL(); got != want {
		t.Errorf("SQL() = %q\nwant    %q", got, want)
	}
	if s.ColumnIndex("email") != 2 || s.ColumnIndex("nope") != -1 {
		t.Error("ColumnIndex wrong")
	}
}

// The exact catalog row for one table, byte for byte.
func TestTableRowLayout(t *testing.T) {
	s := &TableSchema{ID: 1, Name: "users", Root: 2, Columns: []Column{
		{Name: "id", Type: TypeInt},
		{Name: "email", Type: TypeText, Size: 300},
	}, PK: 0}
	got := encodeTable(s)

	want := make([]byte, 704)
	want[0] = 1                          // kind: table
	copy(want[1:], []byte{0, 0, 0, 5})   // name length
	copy(want[5:], "users")              // name, zero-padded to [69]
	copy(want[69:], []byte{0, 0, 0, 2})  // root page
	copy(want[73:], []byte{0, 0, 0, 0})  // owning table (none)
	want[77] = 0                         // indexed column (n/a)
	want[78] = 2                         // number of columns
	want[79] = 0                         // pk column
	copy(want[80:], []byte{0, 0, 0, 2})  // slot 0: name length
	copy(want[84:], "id")                //         name, padded to [116]
	want[116] = 1                        //         type INT
	copy(want[117:], []byte{0, 0})       //         size 0
	copy(want[119:], []byte{0, 0, 0, 5}) // slot 1 starts at 80+39
	copy(want[123:], "email")            //
	want[155] = 2                        //         type TEXT
	copy(want[156:], []byte{0x01, 0x2C}) //         size 300
	if !bytes.Equal(got, want) {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("byte %d = %#x, want %#x", i, got[i], want[i])
			}
		}
	}
}

func TestIndexRowLayout(t *testing.T) {
	got := encodeIndex(&IndexSchema{ID: 3, Name: "ix", Root: 9, TableID: 1, Column: 2})
	want := make([]byte, 704)
	want[0] = 2
	copy(want[1:], []byte{0, 0, 0, 2})
	copy(want[5:], "ix")
	copy(want[69:], []byte{0, 0, 0, 9})
	copy(want[73:], []byte{0, 0, 0, 1})
	want[77] = 2
	if !bytes.Equal(got, want) {
		t.Errorf("index row differs:\n got % x\nwant % x", got[:80], want[:80])
	}
}

func TestRowRoundTrip(t *testing.T) {
	cols := []Column{{Name: strings.Repeat("c", 32), Type: TypeInt}}
	for i := 1; i < MaxColumns; i++ {
		cols = append(cols, Column{Name: fmt.Sprintf("col%d", i), Type: TypeText, Size: 10 + i})
	}
	tests := []*TableSchema{
		{ID: 1, Name: "users", Root: 2, Columns: usersCols, PK: 0},
		{ID: 77, Name: strings.Repeat("t", 64), Root: 123456, Columns: cols, PK: 0},
		{ID: 5, Name: "pk_last", Root: 3, Columns: []Column{{Name: "a", Type: TypeText, Size: 1}, {Name: "b", Type: TypeInt}}, PK: 1},
	}
	for _, s := range tests {
		table, index, err := decodeRow(s.ID, encodeTable(s))
		if err != nil || index != nil {
			t.Fatalf("decode %s: %v (index %v)", s.Name, err, index)
		}
		if !reflect.DeepEqual(table, s) {
			t.Errorf("round trip of %s:\n got %+v\nwant %+v", s.Name, table, s)
		}
	}
	ix := &IndexSchema{ID: 9, Name: "idx_email", Root: 40, TableID: 1, Column: 2}
	table, index, err := decodeRow(9, encodeIndex(ix))
	if err != nil || table != nil || !reflect.DeepEqual(index, ix) {
		t.Errorf("index round trip: %+v, %v", index, err)
	}
}

func TestDecodeCorruptRows(t *testing.T) {
	valid := func() []byte {
		return encodeTable(&TableSchema{ID: 1, Name: "users", Root: 2, Columns: usersCols, PK: 0})
	}
	tests := []struct {
		name   string
		damage func(b []byte) []byte
	}{
		{"short row", func(b []byte) []byte { return b[:703] }},
		{"unknown kind", func(b []byte) []byte { b[0] = 3; return b }},
		{"kind 0", func(b []byte) []byte { b[0] = 0; return b }},
		{"name length 65", func(b []byte) []byte { binary.BigEndian.PutUint32(b[1:], 65); return b }},
		{"17 columns", func(b []byte) []byte { b[78] = 17; return b }},
		{"0 columns", func(b []byte) []byte { b[78] = 0; return b }},
		{"pk column out of range", func(b []byte) []byte { b[79] = 3; return b }},
		{"pk column is TEXT", func(b []byte) []byte { b[79] = 1; return b }},
		{"column name length 33", func(b []byte) []byte { binary.BigEndian.PutUint32(b[80:], 33); return b }},
		{"unknown column type", func(b []byte) []byte { b[80+36] = 9; return b }},
		{"TEXT size 0", func(b []byte) []byte { binary.BigEndian.PutUint16(b[80+39+37:], 0); return b }},
		{"row too big", func(b []byte) []byte { binary.BigEndian.PutUint16(b[80+39+37:], 1300); return b }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := decodeRow(1, tt.damage(valid())); !errors.Is(err, ErrCorrupt) {
				t.Errorf("decodeRow = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestCreateTableValidation(t *testing.T) {
	text := func(name string, n int) Column { return Column{Name: name, Type: TypeText, Size: n} }
	id := Column{Name: "id", Type: TypeInt}
	many := []Column{id}
	for i := 1; i <= MaxColumns; i++ { // 17 columns
		many = append(many, Column{Name: fmt.Sprintf("c%d", i), Type: TypeInt})
	}
	sixteen := many[:16]
	tests := []struct {
		name    string
		table   string
		cols    []Column
		pk      string
		wantErr string // "" = must succeed
	}{
		{"users", "users", usersCols, "id", ""},
		{"table name at 64 bytes", strings.Repeat("t", 64), []Column{id}, "id", ""},
		{"table name 65 bytes", strings.Repeat("t", 65), []Column{id}, "id", "table name is 65 bytes, max 64"},
		{"column name at 32 bytes", "t", []Column{{Name: strings.Repeat("c", 32), Type: TypeInt}}, strings.Repeat("c", 32), ""},
		{"column name 33 bytes", "t", []Column{id, text(strings.Repeat("c", 33), 1)}, "id", "is 33 bytes, max 32"},
		{"16 columns", "t", sixteen, "id", ""},
		{"17 columns", "t", many, "id", "has 17 columns, max 16"},
		{"no columns", "t", nil, "id", "has no columns"},
		{"duplicate column", "t", []Column{id, text("a", 1), text("a", 2)}, "id", "duplicate column name a"},
		{"TEXT(0)", "t", []Column{id, text("a", 0)}, "id", "TEXT size must be at least 1"},
		{"negative TEXT size", "t", []Column{id, text("a", -3)}, "id", "TEXT size must be at least 1"},
		{"row at max 1354", "t", []Column{id, text("a", 1346)}, "id", ""},
		{"row 1355", "t", []Column{id, text("a", 1347)}, "id", "row size 1355 bytes exceeds the max 1354"},
		{"huge TEXT size", "t", []Column{id, text("a", math.MaxInt)}, "id", "larger than the max row size"},
		{"no primary key", "t", []Column{id}, "", "needs a PRIMARY KEY"},
		{"pk not a column", "t", []Column{id}, "nope", "PRIMARY KEY column nope is not a column"},
		{"pk is TEXT", "t", []Column{id, text("name", 5)}, "name", "PRIMARY KEY column name must be INT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := openCatalog(t, dbPath(t))
			s, err := c.CreateTable(tt.table, tt.cols, tt.pk)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CreateTable: %v", err)
				}
				if s.RowSize() > MaxRowSize {
					t.Errorf("accepted row size %d", s.RowSize())
				}
				return
			}
			if !errors.Is(err, ErrBadSchema) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CreateTable error = %v, want ErrBadSchema containing %q", err, tt.wantErr)
			}
			if len(c.Tables()) != 0 {
				t.Error("rejected table was recorded")
			}
		})
	}
}

func TestCreateTableRejectsExisting(t *testing.T) {
	c, p := openCatalog(t, dbPath(t))
	mustCreate(t, c, "users", usersCols, "id")
	pages := p.PageCount()
	_, err := c.CreateTable("users", []Column{{Name: "x", Type: TypeInt}}, "x")
	if !errors.Is(err, ErrTableExists) {
		t.Fatalf("second CREATE TABLE users = %v, want ErrTableExists", err)
	}
	if p.PageCount() != pages {
		t.Error("rejected CREATE TABLE allocated a page")
	}
}

func TestCreateTablesGetIDsAndRoots(t *testing.T) {
	c, _ := openCatalog(t, dbPath(t))
	a := mustCreate(t, c, "a", []Column{{Name: "id", Type: TypeInt}}, "id")
	b := mustCreate(t, c, "b", []Column{{Name: "id", Type: TypeInt}}, "id")
	if a.ID != 1 || b.ID != 2 {
		t.Errorf("ids %d, %d; want 1, 2", a.ID, b.ID)
	}
	// Page 1 is the catalog root, so tables start at page 2.
	if a.Root != 2 || b.Root != 3 {
		t.Errorf("roots %d, %d; want 2, 3", a.Root, b.Root)
	}
	// Each root is an empty leaf with the table's row size.
	for _, s := range []*TableSchema{a, b} {
		tree, err := btree.Open(c.pager, s.Root, s.RowSize())
		if err != nil {
			t.Fatalf("open %s tree: %v", s.Name, err)
		}
		if d, _ := tree.Depth(); d != 1 {
			t.Errorf("%s tree depth %d", s.Name, d)
		}
	}
	// The cache returns a copy-safe schema: changing the caller's slice
	// afterwards doesn't change the catalog.
	cols := []Column{{Name: "id", Type: TypeInt}}
	s := mustCreate(t, c, "c", cols, "id")
	cols[0].Name = "changed"
	if got, _ := c.Table("c"); got.Columns[0].Name != "id" || s.Columns[0].Name != "id" {
		t.Error("CreateTable kept a reference to the caller's slice")
	}
}

func TestCatalogSurvivesReopen(t *testing.T) {
	path := dbPath(t)
	c, p := openCatalog(t, path)
	want := map[string]*TableSchema{}
	// Enough tables to split the catalog tree (5 rows per leaf).
	for i := range 23 {
		cols := []Column{
			{Name: "name", Type: TypeText, Size: i + 1},
			{Name: "id", Type: TypeInt},
		}
		s := mustCreate(t, c, fmt.Sprintf("table_%02d", i), cols, "id")
		want[s.Name] = s
	}
	if d, _ := c.tree.Depth(); d < 2 {
		t.Fatalf("catalog tree depth %d, want >= 2 (test should split it)", d)
	}
	closePager(t, p)

	c, p = openCatalog(t, path)
	if got := len(c.Tables()); got != len(want) {
		t.Fatalf("%d tables after reopen, want %d", got, len(want))
	}
	for name, s := range want {
		got, err := c.Table(name)
		if err != nil {
			t.Fatalf("Table(%s) after reopen: %v", name, err)
		}
		if !reflect.DeepEqual(got, s) {
			t.Errorf("%s after reopen:\n got %+v\nwant %+v", name, got, s)
		}
	}
	// Ids continue after the largest one.
	s := mustCreate(t, c, "later", []Column{{Name: "id", Type: TypeInt}}, "id")
	if s.ID != 24 {
		t.Errorf("new id after reopen = %d, want 24", s.ID)
	}
}

func TestDropTable(t *testing.T) {
	path := dbPath(t)
	c, p := openCatalog(t, path)
	mustCreate(t, c, "a", usersCols, "id")
	mustCreate(t, c, "b", usersCols, "id")
	mustCreate(t, c, "c", []Column{{Name: "id", Type: TypeInt}}, "id")

	// Give b an index, plus an index of another table that must survive.
	if _, err := c.CreateIndex("b_email", "b", "email"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateIndex("a_username", "a", "username"); err != nil {
		t.Fatal(err)
	}

	if err := c.DropTable("b"); err != nil {
		t.Fatalf("DropTable: %v", err)
	}
	if _, err := c.Table("b"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("Table(b) after drop = %v, want ErrTableNotFound", err)
	}
	if got := tableNames(c); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Errorf("tables after drop = %v", got)
	}
	if c.indexes["b_email"] != nil || c.indexes["a_username"] == nil {
		t.Errorf("indexes after drop: %v", c.indexes)
	}
	if err := c.DropTable("b"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("second drop = %v, want ErrTableNotFound", err)
	}
	if err := c.DropTable("missing"); !errors.Is(err, ErrTableNotFound) {
		t.Errorf("drop missing = %v, want ErrTableNotFound", err)
	}
	closePager(t, p)

	// The drop is on disk, and the name can be reused.
	c, _ = openCatalog(t, path)
	if got := tableNames(c); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Errorf("tables after reopen = %v", got)
	}
	if c.indexes["b_email"] != nil || c.indexes["a_username"] == nil {
		t.Errorf("indexes after reopen: %v", c.indexes)
	}
	again := mustCreate(t, c, "b", []Column{{Name: "k", Type: TypeInt}}, "k")
	if again.ID != 6 {
		t.Errorf("recreated b has id %d, want 6 (largest id 5, + 1)", again.ID)
	}
}

func TestTableNameClashesWithIndex(t *testing.T) {
	c, _ := openCatalog(t, dbPath(t))
	mustCreate(t, c, "a", usersCols, "id")
	if _, err := c.CreateIndex("ix", "a", "email"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateTable("ix", []Column{{Name: "id", Type: TypeInt}}, "id"); !errors.Is(err, ErrTableExists) {
		t.Errorf("CREATE TABLE with an index's name = %v, want ErrTableExists", err)
	}
}

func TestOpenRejectsOldFormat(t *testing.T) {
	// A file from before the catalog: pages, but catalog root 0.
	path := dbPath(t)
	p, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := btree.Create(p); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Open = %v, want ErrCorrupt", err)
	}
	closePager(t, p)
}

func TestReloadRejectsDamagedCatalog(t *testing.T) {
	tests := []struct {
		name string
		row  func(c *Catalog) (uint64, []byte)
	}{
		{"root page past the end", func(c *Catalog) (uint64, []byte) {
			return 9, encodeTable(&TableSchema{Name: "x", Root: 999, Columns: usersCols})
		}},
		{"root page 0", func(c *Catalog) (uint64, []byte) {
			return 9, encodeTable(&TableSchema{Name: "x", Root: 0, Columns: usersCols})
		}},
		{"root is the catalog's own root", func(c *Catalog) (uint64, []byte) {
			return 9, encodeTable(&TableSchema{Name: "x", Root: 1, Columns: usersCols})
		}},
		{"name used twice", func(c *Catalog) (uint64, []byte) {
			return 9, encodeTable(&TableSchema{Name: "users", Root: 2, Columns: usersCols})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := openCatalog(t, dbPath(t))
			mustCreate(t, c, "users", usersCols, "id")
			id, row := tt.row(c)
			if err := c.tree.Insert(id, row); err != nil {
				t.Fatal(err)
			}
			if err := c.Reload(); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Reload = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestCreateIndex(t *testing.T) {
	path := dbPath(t)
	c, p := openCatalog(t, path)
	users := mustCreate(t, c, "users", usersCols, "id")
	mustCreate(t, c, "other", usersCols, "id")
	ix, err := c.CreateIndex("idx_email", "users", "email")
	if err != nil {
		t.Fatal(err)
	}
	if ix.TableID != users.ID || ix.Column != 2 || ix.ID != 3 || ix.Root == 0 {
		t.Errorf("index = %+v", ix)
	}
	if got := ix.SQL(users); got != "CREATE INDEX idx_email ON users (email)" {
		t.Errorf("SQL = %q", got)
	}
	mustIndex := func(name, table, col string) {
		t.Helper()
		if _, err := c.CreateIndex(name, table, col); err != nil {
			t.Fatal(err)
		}
	}
	mustIndex("a_name", "users", "username")
	mustIndex("o_email", "other", "email")

	tests := []struct {
		name, index, table, col string
		wantErr                 error
		msg                     string
	}{
		{"index name taken", "idx_email", "users", "username", ErrIndexExists, "index already exists: idx_email"},
		{"table name taken", "other", "users", "username", ErrIndexExists, "other is the name of a table"},
		{"unknown table", "ix", "nope", "email", ErrTableNotFound, "no such table: nope"},
		{"unknown column", "ix", "users", "nope", ErrBadIndex, "no column nope in table users"},
		{"primary key", "ix", "users", "id", ErrBadIndex, "id is the primary key of users"},
		{"empty name", "", "users", "email", ErrBadIndex, "index name is empty"},
		{"long name", strings.Repeat("x", 65), "users", "email", ErrBadIndex, "65 bytes, max 64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.CreateIndex(tt.index, tt.table, tt.col)
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error = %v, want %v containing %q", err, tt.wantErr, tt.msg)
			}
		})
	}
	// A table can't take an index's name either.
	if _, err := c.CreateTable("a_name", usersCols, "id"); !errors.Is(err, ErrTableExists) {
		t.Errorf("CREATE TABLE a_name = %v, want ErrTableExists", err)
	}

	indexNames := func() []string {
		var names []string
		for _, ix := range c.Indexes("users") {
			names = append(names, ix.Name)
		}
		return names
	}
	if got := indexNames(); !reflect.DeepEqual(got, []string{"a_name", "idx_email"}) {
		t.Errorf("Indexes(users) = %v", got)
	}
	if got := c.Indexes("nope"); got != nil {
		t.Errorf("Indexes(nope) = %v", got)
	}
	closePager(t, p)

	c, _ = openCatalog(t, path)
	if got := indexNames(); !reflect.DeepEqual(got, []string{"a_name", "idx_email"}) {
		t.Errorf("Indexes(users) after reopen = %v", got)
	}
	if got := c.Indexes("other"); len(got) != 1 || got[0].Name != "o_email" {
		t.Errorf("Indexes(other) after reopen = %v", got)
	}
}

// An index row that points at a missing table, a missing column or the
// primary key can't come from CreateIndex, so Reload rejects it.
func TestReloadRejectsBadIndexRows(t *testing.T) {
	for name, ix := range map[string]*IndexSchema{
		"missing table":  {ID: 9, Name: "ix", Root: 2, TableID: 7, Column: 1},
		"missing column": {ID: 9, Name: "ix", Root: 2, TableID: 1, Column: 3},
		"primary key":    {ID: 9, Name: "ix", Root: 2, TableID: 1, Column: 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := openCatalog(t, dbPath(t))
			mustCreate(t, c, "users", usersCols, "id")
			if err := c.tree.Insert(ix.ID, encodeIndex(ix)); err != nil {
				t.Fatal(err)
			}
			if err := c.Reload(); !errors.Is(err, ErrCorrupt) {
				t.Errorf("Reload = %v, want ErrCorrupt", err)
			}
		})
	}
}
