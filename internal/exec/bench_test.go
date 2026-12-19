package exec

// Benchmarks, run with:
//
//	go test -run '^$' -bench . -benchtime 3x -benchmem ./internal/exec
//
// Every statement goes through the same path as the REPL: SQL text is
// parsed, planned and executed, so the numbers include parsing. Results and
// how to read them are in BENCHMARKS.md.

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"minidb/internal/sql"
)

const benchRows = 100_000

// benchSchema is the table every benchmark uses. A row is 112 bytes
// (4 + 36 + 68 + 4), so 34 rows fit in a leaf.
const benchSchema = "(id INT, name TEXT(32), email TEXT(64), age INT, PRIMARY KEY (id))"

// benchInsert is the INSERT for row id; the email is unique per row.
func benchInsert(table string, id int) string {
	return fmt.Sprintf("INSERT INTO %s VALUES (%d, 'user%d', 'user%d@example.com', %d)", table, id, id, id, id%90)
}

// benchIDs returns 1..n in a fixed random order, so inserts split leaves
// all over the tree as real data would, rather than always at the right
// edge.
func benchIDs(n int) []int {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i + 1
	}
	rand.New(rand.NewSource(42)).Shuffle(n, func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	return ids
}

func execB(b testing.TB, db *DB, src string) *Result {
	b.Helper()
	stmt, err := sql.Parse(src)
	if err != nil {
		b.Fatalf("parse %q: %v", src, err)
	}
	res, err := db.Execute(stmt)
	if err != nil {
		b.Fatalf("%s: %v", src, err)
	}
	return res
}

// The lookup and scan benchmarks share one database, built once per test
// binary: users (100k rows, email indexed) and users_plain (the same rows,
// no index).
var (
	fixtureOnce sync.Once
	fixtureDB   *DB
	fixtureDir  string
)

func fixture(b *testing.B) *DB {
	b.Helper()
	fixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "minidb-bench-")
		if err != nil {
			b.Fatal(err)
		}
		fixtureDir = dir
		db, err := Open(filepath.Join(dir, "bench.db"))
		if err != nil {
			b.Fatal(err)
		}
		for _, table := range []string{"users", "users_plain"} {
			execB(b, db, "CREATE TABLE "+table+" "+benchSchema)
			execB(b, db, "BEGIN")
			for _, id := range benchIDs(benchRows) {
				execB(b, db, benchInsert(table, id))
			}
			execB(b, db, "COMMIT")
		}
		execB(b, db, "CREATE INDEX idx_email ON users (email)")
		fixtureDB = db
	})
	if fixtureDB == nil {
		b.Fatal("fixture build failed earlier")
	}
	return fixtureDB
}

// TestMain closes and deletes the shared fixture after all tests and
// benchmarks (it's only built if a benchmark asked for it).
func TestMain(m *testing.M) {
	code := m.Run()
	if fixtureDB != nil {
		fixtureDB.Close() // closed before removing: Windows can't delete open files
	}
	if fixtureDir != "" {
		os.RemoveAll(fixtureDir)
	}
	os.Exit(code)
}

// One op = 100k INSERTs inside BEGIN ... COMMIT into an empty table: one
// WAL write and one fsync for the whole batch (plus the checkpoint the
// commit triggers, which copies the pages into the .db file).
func BenchmarkInsert100kOneTxn(b *testing.B) {
	ids := benchIDs(benchRows)
	stmts := make([]string, len(ids))
	for i, id := range ids {
		stmts[i] = benchInsert("users", id)
	}
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		db, err := Open(filepath.Join(b.TempDir(), fmt.Sprintf("ins%d.db", i)))
		if err != nil {
			b.Fatal(err)
		}
		execB(b, db, "CREATE TABLE users "+benchSchema)
		b.StartTimer()

		execB(b, db, "BEGIN")
		for _, src := range stmts {
			execB(b, db, src)
		}
		execB(b, db, "COMMIT")

		b.StopTimer()
		if err := db.Close(); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(benchRows*b.N)/b.Elapsed().Seconds(), "rows/s")
}

// One op = 1000 INSERTs, each its own auto-committed transaction: one WAL
// write and one fsync per row. Compare with the batch above to see what
// an fsync costs.
func BenchmarkInsert1kAutoCommit(b *testing.B) {
	const n = 1000
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		db, err := Open(filepath.Join(b.TempDir(), fmt.Sprintf("auto%d.db", i)))
		if err != nil {
			b.Fatal(err)
		}
		execB(b, db, "CREATE TABLE users "+benchSchema)
		b.StartTimer()

		for _, id := range benchIDs(n) {
			execB(b, db, benchInsert("users", id))
		}

		b.StopTimer()
		if err := db.Close(); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
	b.ReportMetric(float64(n*b.N)/b.Elapsed().Seconds(), "rows/s")
}

// One op = 10k SELECTs by primary key (POINT LOOKUP), random ids.
func BenchmarkPointLookup10k(b *testing.B) {
	db := fixture(b)
	rng := rand.New(rand.NewSource(1))
	stmts := make([]string, 10_000)
	for i := range stmts {
		stmts[i] = fmt.Sprintf("SELECT * FROM users WHERE id = %d", 1+rng.Intn(benchRows))
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, src := range stmts {
			if res := execB(b, db, src); len(res.Rows) != 1 {
				b.Fatalf("%s returned %d rows", src, len(res.Rows))
			}
		}
	}
	b.ReportMetric(float64(len(stmts)*b.N)/b.Elapsed().Seconds(), "lookups/s")
}

// One op = one FULL SCAN of 100k rows. The WHERE matches nothing, so this
// measures reading and checking every row, not building a result.
func BenchmarkFullScan100k(b *testing.B) {
	db := fixture(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := execB(b, db, "SELECT * FROM users WHERE name = 'nobody'")
		if len(res.Rows) != 0 || res.Plan.Kind != FullScan {
			b.Fatalf("got %d rows with plan %s", len(res.Rows), res.Plan)
		}
	}
	b.ReportMetric(float64(benchRows*b.N)/b.Elapsed().Seconds(), "rows/s")
}

// One op = 100 SELECTs by email, on the table without an index (a full
// scan each) and on the table with one (an index lookup each). Same rows,
// same queries.
func BenchmarkEmailLookup(b *testing.B) {
	db := fixture(b)
	rng := rand.New(rand.NewSource(2))
	ids := make([]int, 100)
	for i := range ids {
		ids[i] = 1 + rng.Intn(benchRows)
	}
	for _, tc := range []struct {
		name, table string
		want        PlanKind
	}{
		{"no_index", "users_plain", FullScan},
		{"index", "users", IndexLookup},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				for _, id := range ids {
					res := execB(b, db, fmt.Sprintf("SELECT * FROM %s WHERE email = 'user%d@example.com'", tc.table, id))
					if len(res.Rows) != 1 || res.Plan.Kind != tc.want {
						b.Fatalf("got %d rows with plan %s", len(res.Rows), res.Plan)
					}
				}
			}
			b.ReportMetric(float64(len(ids)*b.N)/b.Elapsed().Seconds(), "lookups/s")
		})
	}
}
