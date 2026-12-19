package repl

import (
	"path/filepath"
	"strings"
	"testing"

	"minidb/internal/exec"
)

// newDB opens a database on a fresh file in the test's temp directory and
// closes it when the test ends (before the directory is removed, which
// matters on Windows).
func newDB(t *testing.T) *exec.DB {
	t.Helper()
	db, err := exec.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return db
}

// run feeds input to the REPL and returns everything it printed.
func run(t *testing.T, input string) string {
	t.Helper()
	var out strings.Builder
	if err := Run(strings.NewReader(input), &out, newDB(t)); err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	return out.String()
}

// session builds the expected output: a prompt before each command's output.
// Pass "" as the last part when input ends with .exit (nothing follows the
// final prompt) or "\n" when input just ends (Run finishes the line).
func session(parts ...string) string {
	return Prompt + strings.Join(parts, Prompt)
}

const createUsers = "CREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id))"

func TestREPL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "create table",
			input: createUsers + "\n.exit\n",
			want:  session("Created table users.\n", ""),
		},
		{
			name:  "create, list, drop, list",
			input: createUsers + "\nCREATE TABLE a (k INT, PRIMARY KEY (k));\n.tables\nDROP TABLE users\n.tables\n.exit\n",
			want: session("Created table users.\n", "Created table a.\n", "a\nusers\n",
				"Dropped table users.\n", "a\n", ""),
		},
		{
			name:  "tables on an empty database",
			input: ".tables\n.exit\n",
			want:  session("", ""),
		},
		{
			name:  "schema of one table",
			input: "create table T (Name text, ID int, primary key (id))\n.schema t\n.schema T\n.exit\n",
			want: session("Created table t.\n",
				"CREATE TABLE t (name TEXT(255), id INT, PRIMARY KEY (id));\n",
				"CREATE TABLE t (name TEXT(255), id INT, PRIMARY KEY (id));\n", ""),
		},
		{
			name:  "schema of all tables",
			input: createUsers + "\nCREATE TABLE a (k INT, PRIMARY KEY (k))\n.schema\n.exit\n",
			want: session("Created table users.\n", "Created table a.\n",
				"CREATE TABLE a (k INT, PRIMARY KEY (k));\nCREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id));\n", ""),
		},
		{
			name:  "btree of an empty table",
			input: createUsers + "\n.btree users\n.exit\n",
			want:  session("Created table users.\n", "leaf page 2 (0 cells)\n", ""),
		},
		{
			name:  "constants",
			input: ".constants\n.exit\n",
			want: session("page size:          4096\n"+
				"leaf header size:   10\n"+
				"internal cell size: 12\n"+
				"max internal keys:  340\n"+
				"max row size:       1354\n"+
				"max columns:        16\n"+
				"catalog row size:   704\n", ""),
		},
		{
			name:  "help",
			input: ".help\n.exit\n",
			want:  session(helpText, ""),
		},
		{
			name:  "end of input without .exit",
			input: ".tables\n",
			want:  session("", "\n"),
		},
		{
			name:  "empty input",
			input: "",
			want:  session("\n"),
		},
		{
			name:  "nothing runs after .exit",
			input: ".exit\n" + createUsers + "\n",
			want:  session(""),
		},
		{
			name:  "blank lines are skipped",
			input: "\n   \n.tables\n.exit\n",
			want:  session("", "", "", ""),
		},
		{
			name:  "surrounding spaces are ignored",
			input: "   " + createUsers + "   \n  .tables  \n  .exit  \n",
			want:  session("Created table users.\n", "users\n", ""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(t, tt.input); got != tt.want {
				t.Errorf("output mismatch\ninput: %q\n got: %q\nwant: %q", tt.input, got, tt.want)
			}
		})
	}
}

// Errors are printed and the loop keeps going: each case is followed by a
// working command to prove the REPL is still running.
func TestErrorsKeepREPLRunning(t *testing.T) {
	tests := []struct {
		name    string
		command string
		wantErr string
	}{
		{"parse error", "SELEC * FROM t", `Error: line 1, column 1: expected a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK), found identifier "selec"`},
		{"parse error position", "SELECT * FORM t", `Error: line 1, column 10: expected FROM, found identifier "form"`},
		{"unterminated string", "SELECT * FROM t WHERE a = 'x", "Error: line 1, column 27: expected a closing ' for the string starting here, found end of input"},
		{"unknown table", "DROP TABLE nope", "Error: no such table: nope"},
		{"bad schema", "CREATE TABLE u (id INT)", "Error: table u needs a PRIMARY KEY: invalid table definition"},
		{"existing table", createUsers, "Error: table already exists: users"},
		{"commit without begin", "COMMIT", "Error: no open transaction"},
		{"rollback without begin", "ROLLBACK", "Error: no open transaction"},
		{"executor error", "INSERT INTO users VALUES (3000000000, 'x')", "Error: integer out of range: 3000000000"},
		{"duplicate primary key", "INSERT INTO users VALUES (1, 'a')", "Error: primary key 1 in users: duplicate key"},
		{"unknown meta command", ".foo", `Error: unrecognized meta command ".foo"`},
		{"schema of unknown table", ".schema nope", "Error: no such table: nope"},
		{"btree of unknown table", ".btree nope", "Error: no such table: nope"},
		{"btree without a table", ".btree", "Error: usage: .btree <table>"},
		{"schema with two args", ".schema a b", "Error: usage: .schema [table]"},
		{"tables with an arg", ".tables x", "Error: usage: .tables"},
		{"exit with an argument", ".exit now", "Error: usage: .exit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, createUsers+"\nINSERT INTO users VALUES (1, 'x')\n"+tt.command+"\n.tables\n.exit\n")
			want := session("Created table users.\n", "Inserted 1 row.\n", tt.wantErr+"\n", "users\n", "")
			if got != want {
				t.Errorf("\n got: %q\nwant: %q", got, want)
			}
		})
	}
}

func TestWindowsLineEndings(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			// A leftover '\r' would end up in the last token or break the
			// parse, so a clean result proves it was trimmed.
			name:  "CRLF on every line",
			input: createUsers + "\r\n.schema users\r\n.exit\r\n",
			want: session("Created table users.\n",
				"CREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id));\n", ""),
		},
		{
			name:  "CRLF with no final newline",
			input: createUsers + "\r\n.tables",
			want:  session("Created table users.\n", "users\n", "\n"),
		},
		{
			name:  "meta commands with CRLF",
			input: ".help\r\n.exit\r\n",
			want:  session(helpText, ""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(t, tt.input); got != tt.want {
				t.Errorf("\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestLineTooLong(t *testing.T) {
	input := "SELECT " + strings.Repeat("a", maxLineBytes) + " FROM t\n"
	var out strings.Builder
	if err := Run(strings.NewReader(input), &out, newDB(t)); err == nil {
		t.Fatal("Run with an over-long line: want an error, got nil")
	}
}

func TestQueryOutput(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name: "aligned table, numbers right, text left",
			input: createUsers + "\n" +
				"INSERT INTO users VALUES (1, 'alice')\n" +
				"INSERT INTO users (name, id) VALUES ('bo', -100)\n" +
				"SELECT * FROM users\n.exit\n",
			want: session("Created table users.\n", "Inserted 1 row.\n", "Inserted 1 row.\n",
				"   id | name\n"+
					"------+-------\n"+
					" -100 | bo\n"+
					"    1 | alice\n"+
					"(2 rows)\n", ""),
		},
		{
			name:  "empty result",
			input: createUsers + "\nSELECT name FROM users WHERE id = 5\n.exit\n",
			want: session("Created table users.\n",
				" name\n------\n(0 rows)\n", ""),
		},
		{
			name: "one row, header wider than values",
			input: "CREATE TABLE t (id INT, description TEXT(40), PRIMARY KEY (id))\n" +
				"INSERT INTO t VALUES (7, 'x')\nSELECT description, id FROM t\n.exit\n",
			want: session("Created table t.\n", "Inserted 1 row.\n",
				" description | id\n"+
					"-------------+----\n"+
					" x           |  7\n"+
					"(1 row)\n", ""),
		},
		{
			name: "non-ASCII text lines up by characters",
			input: createUsers + "\nINSERT INTO users VALUES (1, 'héllo')\nINSERT INTO users VALUES (2, 'ab')\n" +
				"SELECT name FROM users\n.exit\n",
			want: session("Created table users.\n", "Inserted 1 row.\n", "Inserted 1 row.\n",
				" name\n-------\n héllo\n ab\n(2 rows)\n", ""),
		},
		{
			name: "update and delete messages",
			input: createUsers + "\nINSERT INTO users VALUES (1, 'a')\nINSERT INTO users VALUES (2, 'b')\n" +
				"UPDATE users SET name = 'z'\nDELETE FROM users WHERE id = 1\nDELETE FROM users WHERE id = 1\n.exit\n",
			want: session("Created table users.\n", "Inserted 1 row.\n", "Inserted 1 row.\n",
				"Updated 2 rows.\n", "Deleted 1 row.\n", "Deleted 0 rows.\n", ""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := run(t, tt.input); got != tt.want {
				t.Errorf("\n got: %q\nwant: %q", got, tt.want)
			}
		})
	}
}

func TestTransactions(t *testing.T) {
	input := createUsers + "\n" +
		"BEGIN\n" +
		"INSERT INTO users VALUES (1, 'gone')\n" +
		"BEGIN\n" +
		"ROLLBACK\n" +
		"SELECT * FROM users\n" +
		"BEGIN\n" +
		"INSERT INTO users VALUES (2, 'kept')\n" +
		"INSERT INTO users VALUES (2, 'dup')\n" +
		"BEGIN\n" +
		"INSERT INTO users VALUES (3, 'kept')\n" +
		"COMMIT\n" +
		"SELECT id FROM users\n" +
		".exit\n"
	want := session(
		"Created table users.\n",
		"Transaction started.\n",
		"Inserted 1 row.\n",
		"Error: transaction already open\n",
		"Rolled back.\n",
		" id | name\n----+------\n(0 rows)\n",
		"Transaction started.\n",
		"Inserted 1 row.\n",
		"Error: primary key 2 in users: duplicate key (transaction rolled back)\n",
		"Transaction started.\n",
		"Inserted 1 row.\n",
		"Committed.\n",
		" id\n----\n  3\n(1 row)\n",
		"",
	)
	if got := run(t, input); got != want {
		t.Errorf("\n got: %q\nwant: %q", got, want)
	}
}

// An open transaction when the session ends is rolled back with a warning,
// by .exit and by the end of the input alike, and the rollback really
// happened: a reopened database doesn't have the row.
func TestExitWithOpenTransaction(t *testing.T) {
	const warning = "Warning: the open transaction was rolled back; end it with COMMIT to keep its changes.\n"
	tests := []struct {
		name, end, tail string
	}{
		{"exit", ".exit\n", warning},
		{"end of input", "", "\n" + warning},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test.db")
			db, err := exec.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			input := createUsers + "\nBEGIN\nINSERT INTO users VALUES (1, 'lost')\n" + tt.end
			var out strings.Builder
			if err := Run(strings.NewReader(input), &out, db); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}
			want := session("Created table users.\n", "Transaction started.\n", "Inserted 1 row.\n", tt.tail)
			if got := out.String(); got != want {
				t.Errorf("\n got: %q\nwant: %q", got, want)
			}

			db, err = exec.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			out.Reset()
			if err := Run(strings.NewReader("SELECT * FROM users\n"), &out, db); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "(0 rows)") {
				t.Errorf("after reopen: %q, want (0 rows)", out.String())
			}
		})
	}
}

func TestIndexAndExplain(t *testing.T) {
	input := createUsers + "\n" +
		"INSERT INTO users VALUES (1, 'alice')\n" +
		"INSERT INTO users VALUES (2, 'bob')\n" +
		"EXPLAIN SELECT * FROM users WHERE name = 'bob'\n" +
		"CREATE INDEX idx_name ON users (name)\n" +
		"EXPLAIN SELECT * FROM users WHERE name = 'bob'\n" +
		"EXPLAIN DELETE FROM users WHERE id = 1\n" +
		"SELECT id FROM users WHERE name = 'bob'\n" +
		".schema users\n" +
		"CREATE INDEX bad ON users (id)\n" +
		"EXPLAIN INSERT INTO users VALUES (3, 'c')\n" +
		".exit\n"
	want := session(
		"Created table users.\n",
		"Inserted 1 row.\n",
		"Inserted 1 row.\n",
		"FULL SCAN users\n",
		"Created index idx_name on users (2 rows).\n",
		"INDEX LOOKUP idx_name (name = 'bob')\n",
		"POINT LOOKUP users (id = 1)\n",
		" id\n----\n  2\n(1 row)\n",
		"CREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id));\nCREATE INDEX idx_name ON users (name);\n",
		"Error: id is the primary key of users, which needs no index: invalid index definition\n",
		"Error: line 1, column 9: expected SELECT, UPDATE or DELETE after EXPLAIN, found keyword INSERT\n",
		"",
	)
	if got := run(t, input); got != want {
		t.Errorf("\n got: %q\nwant: %q", got, want)
	}
}
