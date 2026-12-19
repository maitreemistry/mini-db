// Command sqlitecompare runs the same SQL workloads on minidb and on SQLite
// (through the sqlite3 command-line tool, if it is installed) and prints a
// Markdown table of the times.
//
//	go run ./bench/sqlitecompare
//
// This is the one place the project uses an external database, and only
// as a yardstick: it lives outside the database code and nothing imports
// it.
//
// Both sides get identical SQL text, workload by workload, against a
// database file on disk. minidb runs in this process: each workload opens
// the file, runs every statement through the parser and executor, and
// closes it. SQLite runs as one sqlite3 process per workload reading the
// statements from a file; the time of an empty sqlite3 run (process
// start-up) is subtracted. SQLite uses its WAL mode with synchronous=FULL,
// so both fsync on every commit.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	minidb "minidb/internal/exec"
	"minidb/internal/sql"
)

const schema = "(id INT, name TEXT(32), email TEXT(64), age INT, PRIMARY KEY (id))"

type workload struct {
	name  string
	stmts []string
}

func insert(table string, id int) string {
	return fmt.Sprintf("INSERT INTO %s VALUES (%d, 'user%d', 'user%d@example.com', %d);", table, id, id, id, id%90)
}

func workloads(rows int) []workload {
	ids := make([]int, rows)
	for i := range ids {
		ids[i] = i + 1
	}
	rand.New(rand.NewSource(42)).Shuffle(rows, func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })

	load := []string{"CREATE TABLE users " + schema + ";", "BEGIN;"}
	for _, id := range ids {
		load = append(load, insert("users", id))
	}
	load = append(load, "COMMIT;")

	autoN := min(1000, rows)
	auto := []string{"CREATE TABLE auto " + schema + ";"}
	for _, id := range ids[:autoN] {
		auto = append(auto, insert("auto", id))
	}

	rng := rand.New(rand.NewSource(1))
	var points []string
	for range 10_000 {
		points = append(points, fmt.Sprintf("SELECT * FROM users WHERE id = %d;", 1+rng.Intn(rows)))
	}
	var scans []string
	for range 10 {
		scans = append(scans, "SELECT * FROM users WHERE name = 'nobody';")
	}
	var emails []string
	for range 100 {
		emails = append(emails, fmt.Sprintf("SELECT * FROM users WHERE email = 'user%d@example.com';", 1+rng.Intn(rows)))
	}

	return []workload{
		{fmt.Sprintf("%dk INSERTs in one transaction", rows/1000), load},
		{fmt.Sprintf("%d INSERTs, each auto-committed", autoN), auto},
		{"10k point lookups by id", points},
		{fmt.Sprintf("10 full scans of %dk rows", rows/1000), scans},
		{"100 email lookups, no index", emails},
		{fmt.Sprintf("CREATE INDEX on %dk rows", rows/1000), []string{"CREATE INDEX idx_email ON users (email);"}},
		{"100 email lookups, with index", emails},
	}
}

func runMinidb(path string, stmts []string) (time.Duration, error) {
	start := time.Now()
	db, err := minidb.Open(path)
	if err != nil {
		return 0, err
	}
	for _, src := range stmts {
		stmt, err := sql.Parse(src)
		if err == nil {
			_, err = db.Execute(stmt)
		}
		if err != nil {
			db.Close()
			return 0, fmt.Errorf("%s: %w", src, err)
		}
	}
	if err := db.Close(); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

func runSQLite(path string, stmts []string) (time.Duration, error) {
	input := "PRAGMA synchronous=FULL;\n" + strings.Join(stmts, "\n") + "\n"
	cmd := exec.Command("sqlite3", "-batch", "-bail", path)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stdout = nil // results are discarded
	cmd.Stderr = &stderr
	start := time.Now()
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("sqlite3: %v: %s", err, stderr.String())
	}
	return time.Since(start), nil
}

func ms(d time.Duration) string {
	return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000)
}

func main() {
	rows := flag.Int("rows", 100_000, "rows to load")
	flag.Parse()
	if err := run(*rows); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run does the work, so that its deferred cleanup (deleting the temporary
// databases) runs even when a workload fails: os.Exit in main skips defers.
func run(rows int) error {
	dir, err := os.MkdirTemp("", "minidb-compare-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	miniPath := filepath.Join(dir, "minidb.db")
	litePath := filepath.Join(dir, "sqlite.db")

	_, lookErr := exec.LookPath("sqlite3")
	haveSQLite := lookErr == nil
	var startup time.Duration
	if haveSQLite {
		if _, err := runSQLite(litePath, []string{"PRAGMA journal_mode=WAL;"}); err != nil {
			return err
		}
		// Process start-up, best of five, subtracted from every run.
		startup = time.Hour
		for range 5 {
			d, err := runSQLite(litePath, nil)
			if err != nil {
				return err
			}
			startup = min(startup, d)
		}
	}

	fmt.Println("| Workload | minidb | SQLite | minidb / SQLite |")
	fmt.Println("|---|---:|---:|---:|")
	for _, w := range workloads(rows) {
		md, err := runMinidb(miniPath, w.stmts)
		if err != nil {
			return fmt.Errorf("minidb: %w", err)
		}
		if !haveSQLite {
			fmt.Printf("| %s | %s | (sqlite3 not installed) | |\n", w.name, ms(md))
			continue
		}
		sd, err := runSQLite(litePath, w.stmts)
		if err != nil {
			return err
		}
		sd = max(sd-startup, time.Microsecond)
		fmt.Printf("| %s | %s | %s | %.1fx |\n", w.name, ms(md), ms(sd), float64(md)/float64(sd))
	}
	if haveSQLite {
		version := "?"
		if out, err := exec.Command("sqlite3", "--version").Output(); err == nil && len(strings.Fields(string(out))) > 0 {
			version = strings.Fields(string(out))[0]
		}
		fmt.Printf("\nSQLite %s; its start-up time (%s) is subtracted from each SQLite run.\n", version, ms(startup))
	}
	return nil
}
