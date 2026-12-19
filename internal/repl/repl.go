package repl

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"minidb/internal/exec"
	"minidb/internal/sql"
	"minidb/internal/sql/ast"
)

// Prompt is printed before reading each command.
const Prompt = "minidb> "

// maxLineBytes caps one input line. bufio.Scanner's default limit is 64 KiB;
// a longer line makes Scan fail with bufio.ErrTooLong.
const maxLineBytes = 1 << 20

const helpText = `Enter one SQL statement per line, for example:
  CREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id))
  INSERT INTO users VALUES (1, 'alice')
  SELECT * FROM users WHERE id > 0
  UPDATE users SET name = 'bob' WHERE id = 1
  DELETE FROM users WHERE id = 1
  DROP TABLE users
  CREATE INDEX idx_name ON users (name)
  EXPLAIN SELECT * FROM users WHERE name = 'bob'
Each statement commits on its own, unless inside BEGIN ... COMMIT
(or ROLLBACK to undo the whole transaction).
Meta commands:
  .tables              list the tables
  .schema [table]      show the CREATE TABLE and CREATE INDEX statements
  .btree <table>       print a table's B+ tree
  .constants           print storage layout constants
  .help                show this help
  .exit                quit
`

// Run reads commands from in, one per line, and writes results to out until
// it reads .exit or reaches the end of input. Taking an io.Reader and an
// io.Writer (instead of os.Stdin/os.Stdout) lets tests drive the REPL with
// a strings.Reader and capture the output in a strings.Builder.
//
// Command errors are printed and the loop continues; Run itself only
// returns an error if reading the input fails.
//
// A transaction still open when Run ends (BEGIN without COMMIT, then
// .exit or the end of the input) is rolled back, with a warning: closing
// the database would roll it back anyway, and silently losing the
// changes would be a nasty surprise.
func Run(in io.Reader, out io.Writer, db *exec.DB) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 4096), maxLineBytes)

	for {
		fmt.Fprint(out, Prompt)
		if !scanner.Scan() {
			// End of input (or a read error). Finish the prompt's line so the
			// shell prompt doesn't end up after "minidb> ".
			fmt.Fprintln(out)
			rollbackOpenTxn(out, db)
			return scanner.Err()
		}
		// TrimSpace removes the '\r' of Windows "\r\n" line endings, as well
		// as any leading or trailing spaces.
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == ".exit" {
			rollbackOpenTxn(out, db)
			return nil
		}
		var err error
		if strings.HasPrefix(line, ".") {
			err = meta(strings.Fields(line), out, db)
		} else {
			err = statement(line, out, db)
		}
		if err != nil {
			fmt.Fprintf(out, "Error: %v\n", err)
		}
	}
}

// rollbackOpenTxn rolls back an open transaction and says so.
func rollbackOpenTxn(out io.Writer, db *exec.DB) {
	if !db.InTxn() {
		return
	}
	if _, err := db.Execute(&ast.Rollback{}); err != nil {
		fmt.Fprintf(out, "Error: rolling back the open transaction: %v\n", err)
		return
	}
	fmt.Fprintln(out, "Warning: the open transaction was rolled back; end it with COMMIT to keep its changes.")
}

// statement parses and runs one SQL statement.
func statement(line string, out io.Writer, db *exec.DB) error {
	stmt, err := sql.Parse(line)
	if err != nil {
		return err
	}
	res, err := db.Execute(stmt)
	if err != nil {
		return err
	}
	if res.Columns != nil {
		printTable(out, res.Columns, res.Rows)
	} else if res.Message != "" {
		fmt.Fprintln(out, res.Message)
	}
	return nil
}

// meta runs a meta command; args[0] is the command itself.
func meta(args []string, out io.Writer, db *exec.DB) error {
	usage := func(u string) error { return fmt.Errorf("usage: %s", u) }
	switch args[0] {
	case ".exit":
		// Run handles a bare ".exit"; reaching here means it had arguments.
		return usage(".exit")
	case ".help":
		if len(args) != 1 {
			return usage(".help")
		}
		fmt.Fprint(out, helpText)
	case ".tables":
		if len(args) != 1 {
			return usage(".tables")
		}
		for _, name := range db.Tables() {
			fmt.Fprintln(out, name)
		}
	case ".schema":
		switch len(args) {
		case 1:
			for _, name := range db.Tables() {
				s, err := db.Schema(name)
				if err != nil {
					return err
				}
				fmt.Fprintln(out, s+";")
			}
		case 2:
			// Names are case-insensitive, like in SQL.
			s, err := db.Schema(strings.ToLower(args[1]))
			if err != nil {
				return err
			}
			fmt.Fprintln(out, s+";")
		default:
			return usage(".schema [table]")
		}
	case ".btree":
		if len(args) != 2 {
			return usage(".btree <table>")
		}
		return db.DumpTree(out, strings.ToLower(args[1]))
	case ".constants":
		if len(args) != 1 {
			return usage(".constants")
		}
		for _, c := range exec.Constants() {
			fmt.Fprintf(out, "%-19s %d\n", c.Name+":", c.Value)
		}
	default:
		return fmt.Errorf("unrecognized meta command %q", args[0])
	}
	return nil
}
