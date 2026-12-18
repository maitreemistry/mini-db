package exec

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/btree"
	"minidb/internal/catalog"
)

// rowsText renders result rows as strings, for easy comparison.
func rowsText(res *Result) []string {
	out := []string{}
	for _, r := range res.Rows {
		parts := make([]string, len(r))
		for i, v := range r {
			parts[i] = v.String()
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return out
}

func query(t *testing.T, db *DB, src string) []string {
	t.Helper()
	return rowsText(mustRun(t, db, src))
}

// setupUsers creates users(id, name, age) with the given ids; name is
// "u<id>" and age is id mod 7.
func setupUsers(t *testing.T, db *DB, ids []int) {
	t.Helper()
	mustRun(t, db, "CREATE TABLE users (id INT, name TEXT(20), age INT, PRIMARY KEY (id))")
	for _, id := range ids {
		mustRun(t, db, fmt.Sprintf("INSERT INTO users VALUES (%d, 'u%d', %d)", id, id, ((id%7)+7)%7))
	}
}

func seq(from, to int) []int {
	var s []int
	for i := from; i <= to; i++ {
		s = append(s, i)
	}
	return s
}

func TestTwoTablesIndependently(t *testing.T) {
	db := openDB(t, dbPath(t))
	mustRun(t, db, "CREATE TABLE users (id INT, name TEXT(20), PRIMARY KEY (id))")
	mustRun(t, db, "CREATE TABLE orders (item TEXT(10), qty INT, order_id INT, PRIMARY KEY (order_id))")
	mustRun(t, db, "INSERT INTO users VALUES (2, 'bob')")
	mustRun(t, db, "INSERT INTO users VALUES (1, 'alice')")
	mustRun(t, db, "INSERT INTO orders VALUES ('pen', 3, 100)")
	mustRun(t, db, "INSERT INTO orders (order_id, qty, item) VALUES (50, 1, 'ink')")
	// The same id in different tables is fine.
	mustRun(t, db, "INSERT INTO orders VALUES ('cap', 9, 1)")

	if got, want := query(t, db, "SELECT * FROM users"), []string{"1|alice", "2|bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("users = %v, want %v", got, want)
	}
	want := []string{"cap|9|1", "ink|1|50", "pen|3|100"}
	if got := query(t, db, "SELECT * FROM orders"); !reflect.DeepEqual(got, want) {
		t.Errorf("orders = %v, want %v", got, want)
	}
	res := mustRun(t, db, "SELECT order_id, item FROM orders WHERE qty > 1")
	if !reflect.DeepEqual(res.Columns, []string{"order_id", "item"}) {
		t.Errorf("columns = %v", res.Columns)
	}
	if got := rowsText(res); !reflect.DeepEqual(got, []string{"1|cap", "100|pen"}) {
		t.Errorf("projection = %v", got)
	}
}

func TestSelectWhereAndProjection(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, []int{-3, 1, 2, 5, 8, 13})
	tests := []struct {
		src  string
		want []string
	}{
		{"SELECT id FROM users WHERE id = 5", []string{"5"}},
		{"SELECT id FROM users WHERE id = 4", []string{}},
		{"SELECT name FROM users WHERE name = 'u8'", []string{"u8"}},
		{"SELECT id FROM users WHERE name >= 'u5'", ints{5, 8}.strs()},
		{"SELECT id FROM users WHERE age = 1", []string{"1", "8"}},
		{"SELECT id FROM users WHERE id > 1 AND age != 5", []string{"2", "8", "13"}},
		{"SELECT id FROM users WHERE id < 0 OR name = 'u13'", []string{"-3", "13"}},
		{"SELECT id FROM users WHERE NOT id > 1", []string{"-3", "1"}},
		{"SELECT id FROM users WHERE (id = 1 OR id = 2) AND age = 2", []string{"2"}},
		{"SELECT id FROM users WHERE -3 = id", []string{"-3"}},
		{"SELECT age, id, age FROM users WHERE id = 13", []string{"6|13|6"}},
		{"SELECT * FROM users WHERE id = 2", []string{"2|u2|2"}},
		{"SELECT name FROM users WHERE name < 'u2'", []string{"u-3", "u1", "u13"}},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			if got := query(t, db, tt.src); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// strs lets a table entry list ints as strings.
type ints []int

func (s ints) strs() []string {
	out := []string{}
	for _, v := range s {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

func TestUpdate(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, seq(1, 10))
	res := mustRun(t, db, "UPDATE users SET name = 'old', age = 99 WHERE id >= 8")
	if res.Message != "Updated 3 rows." || res.Plan.Kind != RangeScan {
		t.Errorf("message %q, plan %s", res.Message, res.Plan)
	}
	if got := query(t, db, "SELECT id FROM users WHERE name = 'old' AND age = 99"); !reflect.DeepEqual(got, []string{"8", "9", "10"}) {
		t.Errorf("updated rows = %v", got)
	}
	if got := query(t, db, "SELECT name FROM users WHERE id = 7"); !reflect.DeepEqual(got, []string{"u7"}) {
		t.Errorf("row 7 changed: %v", got)
	}
	res = mustRun(t, db, "UPDATE users SET age = 0 WHERE id = 42")
	if res.Message != "Updated 0 rows." {
		t.Errorf("message %q", res.Message)
	}
}

// UPDATE and DELETE over many leaves: collecting keys first means every
// matching row is changed exactly once (a cursor walking a tree while it
// changes would skip rows, or panic on the stale-cursor check).
func TestUpdateDeleteManyLeaves(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, seq(1, 2000))

	res := mustRun(t, db, "UPDATE users SET name = 'x'")
	if res.Message != "Updated 2000 rows." {
		t.Fatalf("message %q", res.Message)
	}
	if got := query(t, db, "SELECT id FROM users WHERE name != 'x'"); len(got) != 0 {
		t.Errorf("%d rows not updated", len(got))
	}

	// Delete a long run (empties whole leaves) plus scattered rows.
	res = mustRun(t, db, "DELETE FROM users WHERE id > 500 AND id <= 1500")
	if res.Message != "Deleted 1000 rows." || res.Plan.Kind != RangeScan {
		t.Fatalf("message %q, plan %s", res.Message, res.Plan)
	}
	res = mustRun(t, db, "DELETE FROM users WHERE age = 3")
	var want []string
	scattered := 0
	for id := 1; id <= 2000; id++ {
		if id > 500 && id <= 1500 {
			continue
		}
		if id%7 == 3 {
			scattered++
			continue
		}
		want = append(want, fmt.Sprint(id))
	}
	if res.Message != fmt.Sprintf("Deleted %d rows.", scattered) || res.Plan.Kind != FullScan {
		t.Errorf("delete age = 3: %q, plan %s; want %d rows by full scan", res.Message, res.Plan, scattered)
	}

	// Full scan and range scans across the emptied leaves.
	if got := query(t, db, "SELECT id FROM users"); !reflect.DeepEqual(got, want) {
		t.Errorf("full scan after deletes: %d rows, want %d", len(got), len(want))
	}
	if got := query(t, db, "SELECT id FROM users WHERE id >= 400 AND id <= 1600"); !reflect.DeepEqual(got, filter(want, 400, 1600)) {
		t.Errorf("range scan across emptied leaves = %v", got)
	}
	if got := query(t, db, "SELECT id FROM users WHERE id > 600 AND id < 1400"); len(got) != 0 {
		t.Errorf("range inside the deleted run = %v", got)
	}
	if got := query(t, db, "SELECT id FROM users WHERE id = 1000"); len(got) != 0 {
		t.Errorf("point lookup of a deleted row = %v", got)
	}
	res = mustRun(t, db, "DELETE FROM users")
	if res.Message != fmt.Sprintf("Deleted %d rows.", len(want)) {
		t.Errorf("delete all: %s", res.Message)
	}
	if got := query(t, db, "SELECT * FROM users"); len(got) != 0 {
		t.Errorf("%d rows left", len(got))
	}
	// The emptied table still works.
	mustRun(t, db, "INSERT INTO users VALUES (1000, 'back', 1)")
	if got := query(t, db, "SELECT name FROM users"); !reflect.DeepEqual(got, []string{"back"}) {
		t.Errorf("after reinsert: %v", got)
	}
}

func filter(ids []string, lo, hi int) []string {
	var out []string
	for _, s := range ids {
		var v int
		fmt.Sscan(s, &v)
		if v >= lo && v <= hi {
			out = append(out, s)
		}
	}
	return out
}

func TestCleanErrors(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, []int{1, 2})
	cols17 := make([]string, 17)
	for i := range cols17 {
		cols17[i] = fmt.Sprintf("c%d INT", i)
	}
	tests := []struct {
		name    string
		src     string
		wantErr error
		msg     string
	}{
		{"type mismatch in WHERE", "SELECT * FROM users WHERE id = 'x'", ErrTypeMismatch, "id = 'x' compares INT with TEXT"},
		{"type mismatch, text column", "SELECT * FROM users WHERE name > 5", ErrTypeMismatch, "compares TEXT with INT"},
		{"comparing a condition", "SELECT * FROM users WHERE (id = 1) = (id = 2)", ErrTypeMismatch, "compares boolean with boolean"},
		{"type mismatch in INSERT", "INSERT INTO users VALUES ('3', 'c', 1)", ErrTypeMismatch, "column id is INT, got '3'"},
		{"type mismatch in SET", "UPDATE users SET age = 'old'", ErrTypeMismatch, "column age is INT, got 'old'"},
		{"non-boolean WHERE column", "SELECT * FROM users WHERE id", ErrNotBoolean, "WHERE id is INT"},
		{"non-boolean WHERE literal", "DELETE FROM users WHERE 1", ErrNotBoolean, "WHERE 1 is INT"},
		{"non-boolean AND operand", "SELECT * FROM users WHERE id = 1 AND 2", ErrNotBoolean, "AND needs conditions on both sides, 2 is INT"},
		{"non-boolean NOT", "SELECT * FROM users WHERE NOT name", ErrNotBoolean, "NOT needs a condition"},
		{"out of range in INSERT", "INSERT INTO users VALUES (2147483648, 'x', 1)", ErrIntOutOfRange, "integer out of range: 2147483648"},
		{"out of range negative", "INSERT INTO users VALUES (-2147483649, 'x', 1)", ErrIntOutOfRange, "-2147483649"},
		{"out of range in WHERE", "SELECT * FROM users WHERE id > 3000000000", ErrIntOutOfRange, "3000000000"},
		{"out of range, text column comparison", "SELECT * FROM users WHERE name = 'a' OR age < -9999999999", ErrIntOutOfRange, "-9999999999"},
		{"out of range in SET", "UPDATE users SET age = 2147483648 WHERE id = 1", ErrIntOutOfRange, "2147483648"},
		{"unknown table SELECT", "SELECT * FROM nope", catalog.ErrTableNotFound, "no such table: nope"},
		{"unknown table INSERT", "INSERT INTO nope VALUES (1)", catalog.ErrTableNotFound, "no such table: nope"},
		{"unknown table UPDATE", "UPDATE nope SET a = 1", catalog.ErrTableNotFound, "no such table: nope"},
		{"unknown table DELETE", "DELETE FROM nope", catalog.ErrTableNotFound, "no such table: nope"},
		{"unknown column in SELECT list", "SELECT id, nope FROM users", ErrUnknownColumn, "no such column: nope in table users"},
		{"unknown column in WHERE", "SELECT * FROM users WHERE nope = 1", ErrUnknownColumn, "nope"},
		{"unknown column in INSERT list", "INSERT INTO users (id, name, nope) VALUES (3, 'c', 1)", ErrUnknownColumn, "nope"},
		{"unknown column in SET", "UPDATE users SET nope = 1", ErrUnknownColumn, "nope"},
		{"duplicate primary key", "INSERT INTO users VALUES (1, 'again', 0)", btree.ErrDuplicateKey, "primary key 1 in users: duplicate key"},
		{"primary key update", "UPDATE users SET id = 5 WHERE id = 1", ErrPKUpdate, "cannot update primary key: id"},
		{"too-long text in INSERT", "INSERT INTO users VALUES (3, '" + strings.Repeat("x", 21) + "', 1)", ErrTextTooLong, "text is 21 bytes, max 20"},
		{"too-long text in UPDATE", "UPDATE users SET name = '" + strings.Repeat("x", 21) + "'", ErrTextTooLong, "max 20"},
		{"too many columns", "CREATE TABLE wide (" + strings.Join(cols17, ", ") + ", PRIMARY KEY (c0))", catalog.ErrBadSchema, "17 columns, max 16"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := run(t, db, tt.src)
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error = %v\nwant %v containing %q", err, tt.wantErr, tt.msg)
			}
		})
	}
	// None of the failed statements changed anything.
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, []string{"1|u1|1", "2|u2|2"}) {
		t.Errorf("table after errors = %v", got)
	}
}

func TestInsertColumnListErrors(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, nil)
	tests := []struct{ src, msg string }{
		{"INSERT INTO users (id, name) VALUES (1, 'a')", "must give every column; missing age"},
		{"INSERT INTO users (id) VALUES (1)", "missing name, age"},
		{"INSERT INTO users (id, name, id) VALUES (1, 'a', 1)", "column id listed twice"},
		{"INSERT INTO users VALUES (1, 'a')", "3 columns but 2 values"},
		{"INSERT INTO users VALUES (1, 'a', 1, 2)", "3 columns but 4 values"},
		{"INSERT INTO users (id, name, age) VALUES (1, 'a')", "3 columns but 2 values"},
		{"UPDATE users SET age = 1, age = 2", "column age set twice"},
	}
	for _, tt := range tests {
		if _, err := run(t, db, tt.src); err == nil || !strings.Contains(err.Error(), tt.msg) {
			t.Errorf("%s: %v, want error containing %q", tt.src, err, tt.msg)
		}
	}
}

// Every check happens before any row is read. To prove it, damage the only
// row of the table so that reading it fails with ErrCorruptRow: a statement
// that reports its own error instead never read the row.
func TestErrorsBeforeAnyRowIsRead(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, []int{1})
	s, _ := db.catalog.Table("users")
	page, err := db.pager.GetMut(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	// Leaf header (10) + key (8): the row starts at 18; its id is [18:22].
	page[18+3] = 99 // the row's id no longer matches its key

	if _, err := run(t, db, "SELECT * FROM users"); !errors.Is(err, ErrCorruptRow) {
		t.Fatalf("reading the damaged row = %v, want ErrCorruptRow (test setup)", err)
	}
	for _, src := range []string{
		"SELECT * FROM users WHERE name = 1",
		"SELECT * FROM users WHERE age",
		"SELECT * FROM users WHERE id < 5000000000",
		"SELECT nope FROM users",
		"UPDATE users SET name = 'way too long for twenty bytes'",
		"UPDATE users SET id = 2",
		"UPDATE users SET age = 9999999999",
		"DELETE FROM users WHERE name AND age = 1",
		"DELETE FROM users WHERE nope = 1",
	} {
		_, err := run(t, db, src)
		if err == nil || errors.Is(err, ErrCorruptRow) {
			t.Errorf("%s: %v; want its own error, reported before reading any row", src, err)
		}
	}
}

func TestDataSurvivesReopen(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, seq(-50, 250))
	mustRun(t, db, "CREATE TABLE notes (id INT, body TEXT(100), PRIMARY KEY (id))")
	mustRun(t, db, "INSERT INTO notes VALUES (1, 'it''s here')")
	mustRun(t, db, "UPDATE users SET name = 'changed' WHERE id < 0")
	mustRun(t, db, "DELETE FROM users WHERE id > 200")
	before := query(t, db, "SELECT * FROM users")
	closeDB(t, db)

	db = openDB(t, path)
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"notes", "users"}) {
		t.Fatalf("tables = %v", got)
	}
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, before) {
		t.Errorf("users after reopen differ (%d rows, want %d)", len(got), len(before))
	}
	if got := query(t, db, "SELECT body FROM notes WHERE id = 1"); !reflect.DeepEqual(got, []string{"it's here"}) {
		t.Errorf("notes = %v", got)
	}
	if got := query(t, db, "SELECT id FROM users WHERE name = 'changed' AND id = -50"); !reflect.DeepEqual(got, []string{"-50"}) {
		t.Errorf("update lost: %v", got)
	}
}

func TestPlannerChoices(t *testing.T) {
	db := openDB(t, dbPath(t))
	setupUsers(t, db, seq(1, 20))
	tests := []struct {
		where string
		kind  PlanKind
		plan  string
	}{
		{"id = 5", PointLookup, "POINT LOOKUP users (id = 5)"},
		{"5 = id", PointLookup, "POINT LOOKUP users (id = 5)"},
		{"id = 5 AND name = 'u5'", PointLookup, "POINT LOOKUP users (id = 5)"},
		{"age > 1 AND id = 5", PointLookup, "POINT LOOKUP users (id = 5)"},
		{"id > 3 AND id <= 9", RangeScan, "RANGE SCAN users (id >= 4 AND id <= 9)"},
		{"3 < id", RangeScan, "RANGE SCAN users (id >= 4)"},
		{"id < 10", RangeScan, "RANGE SCAN users (id <= 9)"},
		{"id >= 2 AND id >= 5 AND id < 100 AND id <= 7", RangeScan, "RANGE SCAN users (id >= 5 AND id <= 7)"},
		{"id > 10 AND name != 'x'", RangeScan, "RANGE SCAN users (id >= 11)"},
		{"id > 9 AND id < 3", RangeScan, "RANGE SCAN users (no rows can match)"},
		{"id > 2147483647", RangeScan, "RANGE SCAN users (no rows can match)"},
		{"id < -2147483648", RangeScan, "RANGE SCAN users (no rows can match)"},
		{"id <= 2147483647", RangeScan, "RANGE SCAN users ()"},
		{"name = 'x'", FullScan, "FULL SCAN users"},
		{"id = 1 OR id = 2", FullScan, "FULL SCAN users"},
		{"id != 3", FullScan, "FULL SCAN users"},
		{"NOT id = 3", FullScan, "FULL SCAN users"},
		{"(id > 3 AND id < 5) OR age = 1", FullScan, "FULL SCAN users"},
		{"id = age", FullScan, "FULL SCAN users"},
	}
	for _, tt := range tests {
		t.Run(tt.where, func(t *testing.T) {
			res := mustRun(t, db, "SELECT id FROM users WHERE "+tt.where)
			if res.Plan.Kind != tt.kind || res.Plan.String() != tt.plan {
				t.Errorf("plan = %s, want %s", res.Plan, tt.plan)
			}
		})
	}
	if res := mustRun(t, db, "SELECT * FROM users"); res.Plan.Kind != FullScan {
		t.Errorf("no WHERE: plan %s", res.Plan)
	}
}

// Rule 10: every plan returns exactly the rows a full scan returns. The
// table has gaps and the int32 extremes; WHERE clauses are random mixes of
// pk bounds (near the gaps and the extremes), other columns, AND, OR, NOT.
func TestEveryPlanMatchesFullScan(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	ids := []int{math.MinInt32, math.MinInt32 + 1, -1000, -1, 0, 1, math.MaxInt32 - 1, math.MaxInt32}
	for i := 2; i < 600; i += 3 { // gaps: only every third id
		ids = append(ids, i)
	}
	setupUsers(t, db, ids)
	mustRun(t, db, "DELETE FROM users WHERE id > 100 AND id < 300") // empty leaves too

	bounds := []int64{math.MinInt32, math.MinInt32 + 1, -1001, -1000, -999, -2, -1, 0, 1, 2, 3, 4,
		99, 100, 101, 299, 300, 301, 598, 599, 600, math.MaxInt32 - 1, math.MaxInt32}
	ops := []string{"=", "!=", "<", "<=", ">", ">="}
	rng := rand.New(rand.NewSource(1))
	term := func() string {
		v := bounds[rng.Intn(len(bounds))]
		switch rng.Intn(6) {
		case 0:
			return fmt.Sprintf("age %s %d", ops[rng.Intn(len(ops))], rng.Intn(8))
		case 1:
			return fmt.Sprintf("%d %s id", v, ops[rng.Intn(len(ops))]) // literal on the left
		default:
			return fmt.Sprintf("id %s %d", ops[rng.Intn(len(ops))], v)
		}
	}
	kinds := map[PlanKind]int{}
	for i := range 3000 {
		var parts []string
		for range 1 + rng.Intn(3) {
			parts = append(parts, term())
		}
		joiner := " AND "
		if rng.Intn(5) == 0 {
			joiner = " OR "
		}
		where := strings.Join(parts, joiner)
		if rng.Intn(10) == 0 {
			where = "NOT (" + where + ")"
		}
		src := "SELECT id, name FROM users WHERE " + where

		db.forceFullScan = false
		planned := mustRun(t, db, src)
		db.forceFullScan = true
		scanned := mustRun(t, db, src)
		db.forceFullScan = false
		if scanned.Plan.Kind != FullScan {
			t.Fatal("forceFullScan didn't force a full scan")
		}
		if !reflect.DeepEqual(rowsText(planned), rowsText(scanned)) {
			t.Fatalf("query %d: %s\nplan %s returned %v\nfull scan returned %v",
				i, src, planned.Plan, rowsText(planned), rowsText(scanned))
		}
		kinds[planned.Plan.Kind]++
	}
	t.Logf("plans used: %d point, %d range, %d full", kinds[PointLookup], kinds[RangeScan], kinds[FullScan])
	for _, k := range []PlanKind{PointLookup, RangeScan, FullScan} {
		if kinds[k] < 100 {
			t.Errorf("plan kind %d used only %d times; the test doesn't cover it", k, kinds[k])
		}
	}
	// UPDATE and DELETE use the same scan; check them against a copy of the
	// expected result too.
	before := query(t, db, "SELECT id FROM users WHERE id >= 0 AND id <= 50")
	res := mustRun(t, db, "DELETE FROM users WHERE 0 <= id AND id <= 50")
	if res.Plan.Kind != RangeScan || res.Message != fmt.Sprintf("Deleted %s.", rowCount(len(before))) {
		t.Errorf("delete: %s, %s (want %d rows)", res.Plan, res.Message, len(before))
	}
	if got := query(t, db, "SELECT id FROM users WHERE id >= 0 AND id <= 50"); len(got) != 0 {
		t.Errorf("rows left after delete: %v", got)
	}
}
