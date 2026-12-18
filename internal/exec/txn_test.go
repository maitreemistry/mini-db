package exec

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/btree"
	"minidb/internal/catalog"
)

func walBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func TestCommitSurvivesReopen(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, []int{1})
	for _, src := range []string{
		"BEGIN",
		"INSERT INTO users VALUES (2, 'b', 2)",
		"UPDATE users SET name = 'one' WHERE id = 1",
		"CREATE TABLE t (id INT, PRIMARY KEY (id))",
		"INSERT INTO t VALUES (7)",
	} {
		mustRun(t, db, src)
	}
	if res := mustRun(t, db, "COMMIT"); res.Message != "Committed." {
		t.Errorf("COMMIT message %q", res.Message)
	}
	closeDB(t, db)

	db = openDB(t, path)
	if got := query(t, db, "SELECT id, name FROM users"); !reflect.DeepEqual(got, []string{"1|one", "2|b"}) {
		t.Errorf("users = %v", got)
	}
	if got := query(t, db, "SELECT * FROM t"); !reflect.DeepEqual(got, []string{"7"}) {
		t.Errorf("t = %v", got)
	}
}

// A rollback undoes inserts that split leaves and allocated pages, an
// update, a delete, a CREATE TABLE and a DROP TABLE, and the catalog cache
// follows.
func TestRollbackUndoesEverything(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, seq(1, 30))
	mustRun(t, db, "CREATE TABLE old (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "INSERT INTO old VALUES (1)")
	usersBefore := query(t, db, "SELECT * FROM users")
	pagesBefore := db.pager.PageCount()
	var dumpBefore strings.Builder
	if err := db.DumpTree(&dumpBefore, "users"); err != nil {
		t.Fatal(err)
	}

	mustRun(t, db, "BEGIN")
	for id := 1000; id < 1500; id++ { // ~40 leaves: splits and new pages
		mustRun(t, db, fmt.Sprintf("INSERT INTO users VALUES (%d, 'n', 0)", id))
	}
	mustRun(t, db, "UPDATE users SET name = 'changed' WHERE id <= 10")
	mustRun(t, db, "DELETE FROM users WHERE id > 20 AND id < 1000")
	mustRun(t, db, "CREATE TABLE fresh (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "INSERT INTO fresh VALUES (1)")
	mustRun(t, db, "DROP TABLE old")
	if db.pager.PageCount() <= pagesBefore {
		t.Fatal("test setup: the transaction allocated no pages")
	}
	if res := mustRun(t, db, "ROLLBACK"); res.Message != "Rolled back." {
		t.Errorf("ROLLBACK message %q", res.Message)
	}

	check := func(when string) {
		t.Helper()
		if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, usersBefore) {
			t.Errorf("%s: users has %d rows, want the %d from before", when, len(got), len(usersBefore))
		}
		if got := db.Tables(); !reflect.DeepEqual(got, []string{"old", "users"}) {
			t.Errorf("%s: tables = %v, want [old users]", when, got)
		}
		if got := query(t, db, "SELECT * FROM old"); !reflect.DeepEqual(got, []string{"1"}) {
			t.Errorf("%s: dropped-then-rolled-back table = %v", when, got)
		}
		if _, err := run(t, db, "SELECT * FROM fresh"); !errors.Is(err, catalog.ErrTableNotFound) {
			t.Errorf("%s: rolled-back CREATE TABLE still there: %v", when, err)
		}
		if db.pager.PageCount() != pagesBefore {
			t.Errorf("%s: page count %d, want %d", when, db.pager.PageCount(), pagesBefore)
		}
		var dump strings.Builder
		if err := db.DumpTree(&dump, "users"); err != nil {
			t.Fatal(err)
		}
		if dump.String() != dumpBefore.String() {
			t.Errorf("%s: users tree shape differs from before the transaction", when)
		}
	}
	check("after rollback")
	closeDB(t, db)
	db = openDB(t, path)
	check("after reopen")

	// The rolled-back names are free again.
	mustRun(t, db, "CREATE TABLE fresh (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "INSERT INTO users VALUES (1000, 'again', 0)")
}

func TestAutoCommitAndReadsLeaveWALAlone(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, []int{1, 2})

	// Statements commit one by one into the WAL: no checkpoint per commit.
	n := walBytes(t, path)
	if n == 0 {
		t.Fatal("WAL is empty after auto-committed statements")
	}
	mustRun(t, db, "INSERT INTO users VALUES (3, 'c', 3)")
	if walBytes(t, path) <= n {
		t.Error("an auto-committed INSERT didn't reach the WAL")
	}

	n = walBytes(t, path)
	for _, src := range []string{
		"SELECT * FROM users",
		"SELECT id FROM users WHERE id = 2",
		"UPDATE users SET age = 0 WHERE id = 99", // matches nothing
		"DELETE FROM users WHERE id > 100",
		"BEGIN", "SELECT * FROM users", "COMMIT",
		"BEGIN", "SELECT * FROM users", "ROLLBACK",
	} {
		mustRun(t, db, src)
		if got := walBytes(t, path); got != n {
			t.Fatalf("%s: WAL grew from %d to %d bytes", src, n, got)
		}
	}
	// Failed statements write nothing either.
	for _, src := range []string{
		"INSERT INTO users VALUES (1, 'dup', 0)",
		"SELECT * FROM nope",
		"UPDATE users SET id = 5",
	} {
		if _, err := run(t, db, src); err == nil {
			t.Fatalf("%s succeeded", src)
		}
		if got := walBytes(t, path); got != n {
			t.Fatalf("%s: WAL grew from %d to %d bytes", src, n, got)
		}
	}
	closeDB(t, db)
	if walBytes(t, path) != 0 {
		t.Error("WAL not emptied by Close")
	}
}

// Statements are atomic: one that fails halfway, after changing pages,
// leaves no partial changes under auto-commit. The hook fails the UPDATE
// or DELETE at its 600th row of 1000.
func TestFailingStatementLeavesNoPartialChanges(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, seq(1, 1000))
	before := query(t, db, "SELECT * FROM users")
	walBefore := walBytes(t, path)
	boom := errors.New("injected failure")
	db.changeHook = func(i int) error {
		if i == 600 {
			return boom
		}
		return nil
	}
	for _, src := range []string{
		"UPDATE users SET name = 'half'",
		"DELETE FROM users WHERE id > 0",
	} {
		if _, err := run(t, db, src); !errors.Is(err, boom) {
			t.Fatalf("%s: %v, want the injected failure", src, err)
		}
		if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, before) {
			t.Errorf("%s left partial changes (%d rows)", src, len(got))
		}
	}
	if walBytes(t, path) != walBefore {
		t.Error("failed statements reached the WAL")
	}
	db.changeHook = nil
	closeDB(t, db)
	db = openDB(t, path)
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, before) {
		t.Errorf("after reopen: %d rows differ", len(got))
	}
}

// Inside an explicit transaction a failing statement rolls back the whole
// transaction and says so.
func TestErrorInTransactionRollsBackAll(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, []int{1})
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO users VALUES (2, 'b', 2)")
	mustRun(t, db, "CREATE TABLE t (id INT, PRIMARY KEY (id))")

	_, err := run(t, db, "INSERT INTO users VALUES (1, 'dup', 0)")
	if !errors.Is(err, btree.ErrDuplicateKey) || !strings.HasSuffix(err.Error(), "(transaction rolled back)") {
		t.Fatalf("error = %v, want a duplicate key error that reports the rollback", err)
	}
	if db.pager.InTxn() {
		t.Error("transaction still open")
	}
	if got := query(t, db, "SELECT id FROM users"); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("users = %v, want only the row from before BEGIN", got)
	}
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"users"}) {
		t.Errorf("tables = %v", got)
	}
	// Later statements are auto-committed again; COMMIT has nothing to end.
	if _, err := run(t, db, "COMMIT"); !errors.Is(err, ErrNoTxn) {
		t.Errorf("COMMIT after the rollback = %v, want ErrNoTxn", err)
	}

	// The same with a failure halfway through a statement.
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO users VALUES (3, 'c', 3)")
	db.changeHook = func(i int) error {
		if i == 1 {
			return errors.New("injected failure")
		}
		return nil
	}
	if _, err := run(t, db, "UPDATE users SET name = 'x'"); err == nil || !strings.Contains(err.Error(), "transaction rolled back") {
		t.Fatalf("UPDATE = %v", err)
	}
	db.changeHook = nil
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, []string{"1|u1|1"}) {
		t.Errorf("users = %v", got)
	}
	closeDB(t, db)
	db = openDB(t, path)
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, []string{"1|u1|1"}) {
		t.Errorf("after reopen: users = %v", got)
	}
}

func TestTransactionControlErrors(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, []int{1})

	for _, src := range []string{"COMMIT", "ROLLBACK"} {
		_, err := run(t, db, src)
		if !errors.Is(err, ErrNoTxn) || err.Error() != "no open transaction" {
			t.Errorf("%s without BEGIN = %v", src, err)
		}
	}
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO users VALUES (2, 'b', 2)")
	_, err := run(t, db, "BEGIN")
	if !errors.Is(err, ErrTxnOpen) || err.Error() != "transaction already open" {
		t.Errorf("BEGIN twice = %v", err)
	}
	// The second BEGIN neither ended nor rolled back the transaction.
	if !db.pager.InTxn() {
		t.Fatal("BEGIN twice closed the transaction")
	}
	mustRun(t, db, "INSERT INTO users VALUES (3, 'c', 3)")
	mustRun(t, db, "COMMIT")
	want := []string{"1", "2", "3"}
	if got := query(t, db, "SELECT id FROM users"); !reflect.DeepEqual(got, want) {
		t.Errorf("users = %v, want %v", got, want)
	}

	closeDB(t, db)
	db = openDB(t, path)
	for _, src := range []string{"COMMIT", "ROLLBACK"} {
		if _, err := run(t, db, src); !errors.Is(err, ErrNoTxn) {
			t.Errorf("%s after reopen = %v, want ErrNoTxn", src, err)
		}
	}
	if got := query(t, db, "SELECT id FROM users"); !reflect.DeepEqual(got, want) {
		t.Errorf("after reopen: users = %v, want %v", got, want)
	}
}

func TestCloseRollsBackOpenTransaction(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, []int{1})
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO users VALUES (2, 'b', 2)")
	mustRun(t, db, "CREATE TABLE t (id INT, PRIMARY KEY (id))")
	closeDB(t, db)

	db = openDB(t, path)
	if got := query(t, db, "SELECT id FROM users"); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("users = %v", got)
	}
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"users"}) {
		t.Errorf("tables = %v", got)
	}
}

// Crash after commits but before any checkpoint: everything committed
// (tables, rows, updates) comes back from the WAL; the transaction that was
// open at the crash leaves no trace.
func TestCrashRecoversCommittedStatements(t *testing.T) {
	path := dbPath(t)
	db := openDB(t, path)
	setupUsers(t, db, seq(1, 300)) // auto-commit, many splits
	mustRun(t, db, "CREATE TABLE notes (id INT, body TEXT(50), PRIMARY KEY (id))")
	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO notes VALUES (1, 'committed')")
	mustRun(t, db, "DELETE FROM users WHERE id > 250")
	mustRun(t, db, "COMMIT")
	want := query(t, db, "SELECT * FROM users")

	mustRun(t, db, "BEGIN")
	mustRun(t, db, "INSERT INTO notes VALUES (2, 'lost')")
	mustRun(t, db, "CREATE TABLE lost (id INT, PRIMARY KEY (id))")
	mustRun(t, db, "UPDATE users SET name = 'lost'")
	if err := db.pager.SimulateCrash(); err != nil {
		t.Fatal(err)
	}
	if walBytes(t, path) == 0 {
		t.Fatal("test setup: nothing in the WAL")
	}

	db = openDB(t, path)
	if got := db.Tables(); !reflect.DeepEqual(got, []string{"notes", "users"}) {
		t.Errorf("tables = %v", got)
	}
	if got := query(t, db, "SELECT * FROM users"); !reflect.DeepEqual(got, want) {
		t.Errorf("users: %d rows, want %d", len(got), len(want))
	}
	if got := query(t, db, "SELECT body FROM notes"); !reflect.DeepEqual(got, []string{"committed"}) {
		t.Errorf("notes = %v", got)
	}
	// The recovered database keeps working and survives a clean close.
	mustRun(t, db, "INSERT INTO notes VALUES (2, 'after')")
	closeDB(t, db)
	db = openDB(t, path)
	if got := query(t, db, "SELECT body FROM notes"); !reflect.DeepEqual(got, []string{"committed", "after"}) {
		t.Errorf("notes after reopen = %v", got)
	}
}
