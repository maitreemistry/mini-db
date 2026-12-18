package exec

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"

	"minidb/internal/btree"
	"minidb/internal/catalog"
)

// checkIndex compares every key in an index tree with the keys computed
// from a full scan of its table: exactly one key per row, no stale keys.
// Every UPDATE, DELETE and INSERT in these tests is followed by it.
func checkIndex(t *testing.T, db *DB, name string) {
	t.Helper()
	var ix *catalog.IndexSchema
	var s *catalog.TableSchema
	for _, tbl := range db.catalog.Tables() {
		for _, x := range db.catalog.Indexes(tbl.Name) {
			if x.Name == name {
				ix, s = x, tbl
			}
		}
	}
	if ix == nil {
		t.Fatalf("no index %s", name)
	}
	var want []uint64
	for _, row := range scanRaw(t, db, s.Name) {
		want = append(want, btree.IndexKey(colKey(row[ix.Column]), row[s.PK].Int))
	}
	slices.Sort(want)
	tree, err := db.openIndexTree(ix)
	if err != nil {
		t.Fatal(err)
	}
	var got []uint64
	c := tree.Cursor()
	for err := c.First(); c.Valid() || err != nil; err = c.Next() {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, c.Key())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("index %s has %d keys, table %s needs %d (or the keys differ)", name, len(got), s.Name, len(want))
	}
}

// samePlannedAndFull runs src with the planner and with a forced full
// scan, and fails if the rows differ. It returns the planned result.
func samePlannedAndFull(t *testing.T, db *DB, src string) *Result {
	t.Helper()
	planned := mustRun(t, db, src)
	db.forceFullScan = true
	full := mustRun(t, db, src)
	db.forceFullScan = false
	if !reflect.DeepEqual(rowsText(planned), rowsText(full)) {
		t.Fatalf("%s\nplan %s returned %v\nfull scan returned %v", src, planned.Plan, rowsText(planned), rowsText(full))
	}
	return planned
}

// setupPeople creates people(id, name, email, age) with n rows whose email
// and age repeat: email "e<id%17>", age id%11 - 5 (negative ages too).
func setupPeople(t *testing.T, db *DB, from, to int) {
	t.Helper()
	if _, err := db.catalog.Table("people"); err != nil {
		mustRun(t, db, "CREATE TABLE people (id INT, name TEXT(20), email TEXT(40), age INT, PRIMARY KEY (id))")
	}
	for id := from; id <= to; id++ {
		mustRun(t, db, fmt.Sprintf("INSERT INTO people VALUES (%d, 'n%d', 'e%d', %d)", id, id, id%17, id%11-5))
	}
}

func TestCreateIndexStatement(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupPeople(t, db, 1, 300)
	res := mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
	if res.Message != "Created index idx_email on people (300 rows)." {
		t.Errorf("message %q", res.Message)
	}
	checkIndex(t, db, "idx_email") // built from the existing rows

	for _, tt := range []struct {
		src     string
		wantErr error
		msg     string
	}{
		{"CREATE INDEX idx_email ON people (name)", catalog.ErrIndexExists, "index already exists: idx_email"},
		{"CREATE INDEX people ON people (name)", catalog.ErrIndexExists, "people is the name of a table"},
		{"CREATE INDEX ix ON people (id)", catalog.ErrBadIndex, "id is the primary key of people, which needs no index"},
		{"CREATE INDEX ix ON people (nope)", catalog.ErrBadIndex, "no column nope in table people"},
		{"CREATE INDEX ix ON nope (a)", catalog.ErrTableNotFound, "no such table: nope"},
		{"CREATE TABLE idx_email (id INT, PRIMARY KEY (id))", catalog.ErrTableExists, "table already exists: idx_email"},
	} {
		if _, err := run(t, db, tt.src); !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.msg) {
			t.Errorf("%s: %v, want %v containing %q", tt.src, err, tt.wantErr, tt.msg)
		}
	}

	if got, _ := db.Schema("people"); got != "CREATE TABLE people (id INT, name TEXT(20), email TEXT(40), age INT, PRIMARY KEY (id));\nCREATE INDEX idx_email ON people (email)" {
		t.Errorf("Schema = %q", got)
	}

	// A rolled-back CREATE INDEX leaves nothing behind.
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "CREATE INDEX idx_age ON people (age)")
	mustRun(t, db, "ROLLBACK")
	if got := db.catalog.Indexes("people"); len(got) != 1 {
		t.Errorf("indexes after rollback = %d, want 1", len(got))
	}
	if res := mustRun(t, db, "EXPLAIN SELECT * FROM people WHERE age = 1"); res.Plan.Kind != FullScan {
		t.Errorf("rolled-back index still used: %s", res.Plan)
	}

	// DROP TABLE drops its indexes, and their names are free again.
	mustRun(t, db, "DROP TABLE people")
	closeDB(t, db)
	db = openDB(t, path)
	setupPeople(t, db, 1, 3)
	mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
	checkIndex(t, db, "idx_email")
}

// The index returns the same rows as a full scan, for duplicate values, for
// values not in the table, for INT and TEXT columns, and with other terms
// around the indexed one. Half the rows exist before CREATE INDEX (built
// by the scan) and half are inserted after (maintained by INSERT).
func TestIndexMatchesFullScan(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupPeople(t, db, 1, 400)
	mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
	mustRun(t, db, "CREATE INDEX idx_age ON people (age)")
	setupPeople(t, db, 401, 800)
	mustRun(t, db, fmt.Sprintf("INSERT INTO people VALUES (-7, 'min', 'edge', %d)", math.MinInt32))
	mustRun(t, db, fmt.Sprintf("INSERT INTO people VALUES (-8, 'max', 'edge', %d)", math.MaxInt32))
	checkIndex(t, db, "idx_email")
	checkIndex(t, db, "idx_age")

	conds := []string{
		"email = 'e3'", "'e3' = email", "email = 'e16'", "email = 'nope'", "email = ''", "email = 'edge'",
		"age = 0", "age = -5", "5 = age", "age = 6", "age = -2147483648", "age = 2147483647",
		"email = 'e3' AND age = 1", "email = 'e3' AND id > 400", "id < 100 AND email = 'e5'",
		"email = 'e3' AND name != 'n3'", "age = 2 AND NOT email = 'e2'",
	}
	for _, cond := range conds {
		res := samePlannedAndFull(t, db, "SELECT * FROM people WHERE "+cond)
		if res.Plan.Kind != IndexLookup {
			t.Errorf("%s: plan %s, want an index lookup", cond, res.Plan)
		}
	}
	// e3 really has many rows: duplicates come back, in id order.
	if got := query(t, db, "SELECT id FROM people WHERE email = 'e3'"); len(got) != 47 || got[0] != "3" || got[1] != "20" {
		t.Errorf("email = 'e3' returned %d rows starting %v", len(got), got[:2])
	}
}

// Random UPDATEs (of indexed and other columns), DELETEs and INSERTs keep
// every index exactly in step with its table, through rollbacks and reopen.
func TestIndexMaintenance(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupPeople(t, db, 1, 500)
	mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
	mustRun(t, db, "CREATE INDEX idx_age ON people (age)")
	mustRun(t, db, "CREATE INDEX idx_name ON people (name)")
	check := func() {
		t.Helper()
		for _, ix := range []string{"idx_email", "idx_age", "idx_name"} {
			checkIndex(t, db, ix)
		}
		for _, cond := range []string{"email = 'e4'", "email = 'moved'", "age = 3", "age = 99", "name = 'n42'"} {
			samePlannedAndFull(t, db, "SELECT * FROM people WHERE "+cond)
		}
	}

	rng := rand.New(rand.NewSource(8))
	next := 501
	stmts := func() []string {
		lo := rng.Intn(600)
		return []string{
			fmt.Sprintf("UPDATE people SET email = 'moved' WHERE id >= %d AND id < %d", lo, lo+40),
			fmt.Sprintf("UPDATE people SET age = 99, name = 'renamed' WHERE email = 'e%d'", rng.Intn(17)),
			fmt.Sprintf("UPDATE people SET email = 'e%d' WHERE age = %d", rng.Intn(17), rng.Intn(11)-5),
			fmt.Sprintf("UPDATE people SET name = 'same' WHERE id = %d", rng.Intn(600)),
			fmt.Sprintf("DELETE FROM people WHERE email = 'e%d'", rng.Intn(17)),
			fmt.Sprintf("DELETE FROM people WHERE id > %d AND id < %d", lo, lo+25),
			fmt.Sprintf("DELETE FROM people WHERE age = %d", rng.Intn(11)-5),
		}
	}
	for range 12 {
		for _, src := range stmts() {
			mustRun(t, db, src)
		}
		for range 30 {
			mustRun(t, db, fmt.Sprintf("INSERT INTO people VALUES (%d, 'n%d', 'e%d', %d)", next, next, rng.Intn(17), rng.Intn(11)-5))
			next++
		}
		check()

		// A rolled-back batch leaves the indexes as they were.
		mustRun(t, db, "BEGIN")
		for _, src := range stmts() {
			mustRun(t, db, src)
		}
		mustRun(t, db, "ROLLBACK")
		check()
	}

	// UPDATE setting an indexed column to the value it already has.
	mustRun(t, db, "UPDATE people SET email = 'e5' WHERE email = 'e5'")
	check()

	closeDB(t, db)
	db = openDB(t, path)
	check()
}

// A hash collision puts rows with different TEXT values under the same
// colKey. With a hash that sends everything to one value, an index lookup
// reads every row of the index, and the WHERE re-check must keep only the
// rows that really match. Updates and deletes must still find their keys.
func TestIndexHashCollision(t *testing.T) {
	for name, hash := range map[string]func(string) uint32{
		"every text collides":       func(string) uint32 { return 7 },
		"texts of one length clash": func(s string) uint32 { return uint32(len(s)) },
	} {
		t.Run(name, func(t *testing.T) {
			old := textKey
			textKey = hash
			t.Cleanup(func() { textKey = old })

			db := openDB(t, dbPath(t))
			setupPeople(t, db, 1, 200) // emails e0..e16: lots of equal lengths
			mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
			for _, src := range []string{
				"SELECT * FROM people WHERE email = 'e3'",
				"SELECT * FROM people WHERE email = 'e13'",
				"SELECT * FROM people WHERE email = 'zz'", // collides, matches nothing
			} {
				res := samePlannedAndFull(t, db, src)
				if res.Plan.Kind != IndexLookup {
					t.Errorf("%s: plan %s", src, res.Plan)
				}
			}
			if got := query(t, db, "SELECT id FROM people WHERE email = 'e3'"); len(got) != 12 {
				t.Errorf("email = 'e3' returned %d rows, want 12", len(got))
			}
			// e3 -> e4 has the same colKey (same hash), so the key stays;
			// e4 -> e10 changes it. Both must leave the index exact.
			mustRun(t, db, "UPDATE people SET email = 'e4' WHERE email = 'e3'")
			mustRun(t, db, "UPDATE people SET email = 'e10' WHERE email = 'e4'")
			checkIndex(t, db, "idx_email")
			mustRun(t, db, "DELETE FROM people WHERE email = 'e10'")
			checkIndex(t, db, "idx_email")
			for _, e := range []string{"e3", "e4", "e10", "e11"} {
				samePlannedAndFull(t, db, "SELECT * FROM people WHERE email = '"+e+"'")
			}
		})
	}
}

func TestExplain(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupPeople(t, db, 1, 50)
	explain := func(src string) string {
		t.Helper()
		res := mustRun(t, db, "EXPLAIN "+src)
		if res.Columns != nil || res.Plan == nil || res.Message != res.Plan.String() {
			t.Fatalf("EXPLAIN %s: result %+v", src, res)
		}
		return res.Message
	}

	// Without an index, a lookup by email is a full scan.
	if got := explain("SELECT * FROM people WHERE email = 'e3'"); got != "FULL SCAN people" {
		t.Errorf("before CREATE INDEX: %s", got)
	}
	mustRun(t, db, "CREATE INDEX idx_email ON people (email)")
	mustRun(t, db, "CREATE INDEX idx_age ON people (age)")

	tests := []struct{ src, want string }{
		{"SELECT * FROM people WHERE email = 'e3'", "INDEX LOOKUP idx_email (email = 'e3')"},
		{"SELECT name FROM people WHERE 'it''s' = email", "INDEX LOOKUP idx_email (email = 'it''s')"},
		{"SELECT * FROM people WHERE age = -5", "INDEX LOOKUP idx_age (age = -5)"},
		{"UPDATE people SET name = 'x' WHERE email = 'e1'", "INDEX LOOKUP idx_email (email = 'e1')"},
		{"DELETE FROM people WHERE age = 2", "INDEX LOOKUP idx_age (age = 2)"},
		// The pk beats an index; an index beats a pk range.
		{"SELECT * FROM people WHERE email = 'e3' AND id = 3", "POINT LOOKUP people (id = 3)"},
		{"SELECT * FROM people WHERE id > 10 AND email = 'e3'", "INDEX LOOKUP idx_email (email = 'e3')"},
		{"SELECT * FROM people WHERE email = 'e3' AND age = 1", "INDEX LOOKUP idx_email (email = 'e3')"},
		// Things an index can't serve.
		{"SELECT * FROM people WHERE email != 'e3'", "FULL SCAN people"},
		{"SELECT * FROM people WHERE age > 3", "FULL SCAN people"},
		{"SELECT * FROM people WHERE email = 'e3' OR email = 'e4'", "FULL SCAN people"},
		{"SELECT * FROM people WHERE NOT email = 'e3'", "FULL SCAN people"},
		{"SELECT * FROM people WHERE name = 'n3'", "FULL SCAN people"},
		{"SELECT * FROM people WHERE email = name", "FULL SCAN people"},
		{"SELECT * FROM people", "FULL SCAN people"},
		// The other plans.
		{"SELECT * FROM people WHERE id = 5", "POINT LOOKUP people (id = 5)"},
		{"SELECT * FROM people WHERE id > 3", "RANGE SCAN people (id >= 4)"},
		{"DELETE FROM people WHERE id <= 9 AND name = 'x'", "RANGE SCAN people (id <= 9)"},
	}
	for _, tt := range tests {
		if got := explain(tt.src); got != tt.want {
			t.Errorf("EXPLAIN %s\n got %s\nwant %s", tt.src, got, tt.want)
		}
	}

	// EXPLAIN runs nothing: rows unchanged, WAL untouched.
	before := query(t, db, "SELECT * FROM people")
	wal := walBytes(t, path)
	explain("DELETE FROM people")
	explain("UPDATE people SET email = 'x'")
	if got := query(t, db, "SELECT * FROM people"); !reflect.DeepEqual(got, before) || walBytes(t, path) != wal {
		t.Error("EXPLAIN changed the table")
	}

	// EXPLAIN reports the errors the statement itself would.
	for _, tt := range []struct {
		src     string
		wantErr error
	}{
		{"EXPLAIN SELECT nope FROM people", ErrUnknownColumn},
		{"EXPLAIN SELECT * FROM people WHERE email = 3", ErrTypeMismatch},
		{"EXPLAIN SELECT * FROM people WHERE age", ErrNotBoolean},
		{"EXPLAIN UPDATE people SET id = 1", ErrPKUpdate},
		{"EXPLAIN UPDATE people SET name = '" + strings.Repeat("x", 21) + "'", ErrTextTooLong},
		{"EXPLAIN DELETE FROM nope", catalog.ErrTableNotFound},
		{"EXPLAIN DELETE FROM people WHERE age = 9999999999", ErrIntOutOfRange},
	} {
		if _, err := run(t, db, tt.src); !errors.Is(err, tt.wantErr) {
			t.Errorf("%s: %v, want %v", tt.src, err, tt.wantErr)
		}
	}
}
