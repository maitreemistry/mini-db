package repl

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"minidb/internal/exec"
)

// newTable opens a table on a fresh file in the test's temp directory and
// closes it when the test ends (before the directory is removed, which
// matters on Windows).
func newTable(t *testing.T) *exec.Table {
	t.Helper()
	tbl, err := exec.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open table: %v", err)
	}
	t.Cleanup(func() {
		if err := tbl.Close(); err != nil {
			t.Errorf("close table: %v", err)
		}
	})
	return tbl
}

// run feeds input to the REPL and returns everything it printed.
func run(t *testing.T, input string) string {
	t.Helper()
	var out strings.Builder
	if err := Run(strings.NewReader(input), &out, newTable(t)); err != nil {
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

func TestREPL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "insert then select",
			input: "insert 1 alice alice@example.com\nselect\n.exit\n",
			want:  session("Inserted 1 row.\n", "(1, alice, alice@example.com)\n(1 row)\n", ""),
		},
		{
			name:  "select sorts by id",
			input: "insert 2 b b@x\ninsert -1 c c@x\ninsert 1 a a@x\nselect\n.exit\n",
			want: session("Inserted 1 row.\n", "Inserted 1 row.\n", "Inserted 1 row.\n",
				"(-1, c, c@x)\n(1, a, a@x)\n(2, b, b@x)\n(3 rows)\n", ""),
		},
		{
			name:  "duplicate id is rejected",
			input: "insert 1 a a@x\ninsert 1 b b@x\nselect\n.exit\n",
			want:  session("Inserted 1 row.\n", "Error: id 1: duplicate key\n", "(1, a, a@x)\n(1 row)\n", ""),
		},
		{
			name:  "btree on empty table",
			input: ".btree\n.exit\n",
			want:  session("leaf page 1 (0 cells)\n", ""),
		},
		{
			name:  "btree shows sorted ids",
			input: "insert 3 a a@x\ninsert -2 b b@x\ninsert 1 c c@x\n.btree\n.exit\n",
			want: session("Inserted 1 row.\n", "Inserted 1 row.\n", "Inserted 1 row.\n",
				"leaf page 1 (3 cells)\n  - -2\n  - 1\n  - 3\n", ""),
		},
		{
			name:  "constants",
			input: ".constants\n.exit\n",
			want: session("row size:         299\n"+
				"leaf header size: 10\n"+
				"leaf cell size:   307\n"+
				"max leaf cells:   13\n", ""),
		},
		{
			name:  "select on empty table",
			input: "select\n.exit\n",
			want:  session("(0 rows)\n", ""),
		},
		{
			name:  "end of input without .exit",
			input: "select\n",
			want:  session("(0 rows)\n", "\n"),
		},
		{
			name:  "empty input",
			input: "",
			want:  session("\n"),
		},
		{
			name:  "nothing runs after .exit",
			input: ".exit\ninsert 1 a b\n",
			want:  session(""),
		},
		{
			name:  "blank lines are skipped",
			input: "\n   \nselect\n.exit\n",
			want:  session("", "", "(0 rows)\n", ""),
		},
		{
			name:  "help",
			input: ".help\n.exit\n",
			want:  session(helpText, ""),
		},
		{
			name:  "surrounding spaces and tabs are ignored",
			input: "  insert   1 \t a   a@x  \n  select \n  .exit  \n",
			want:  session("Inserted 1 row.\n", "(1, a, a@x)\n(1 row)\n", ""),
		},
		{
			name:  "string lengths at max are accepted",
			input: "insert 1 " + strings.Repeat("u", 32) + " " + strings.Repeat("e", 255) + "\nselect\n.exit\n",
			want: session("Inserted 1 row.\n",
				"(1, "+strings.Repeat("u", 32)+", "+strings.Repeat("e", 255)+")\n(1 row)\n", ""),
		},
		{
			name:  "username one byte over max is rejected",
			input: "insert 1 " + strings.Repeat("u", 33) + " e\nselect\n.exit\n",
			want:  session("Error: username is 33 bytes, max 32: text too long\n", "(0 rows)\n", ""),
		},
		{
			name:  "email one byte over max is rejected",
			input: "insert 1 u " + strings.Repeat("e", 256) + "\nselect\n.exit\n",
			want:  session("Error: email is 256 bytes, max 255: text too long\n", "(0 rows)\n", ""),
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

func TestInsertID(t *testing.T) {
	tests := []struct {
		id      string
		wantErr bool
	}{
		{"0", false},
		{"42", false},
		{"-5", false},
		{"+7", false},
		{"2147483647", false},  // max int32
		{"-2147483648", false}, // min int32
		{"2147483648", true},   // max int32 + 1
		{"-2147483649", true},  // min int32 - 1
		{"3000000000", true},
		{"abc", true},
		{"1.5", true},
		{"0x10", true},
		{"12abc", true},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			got := run(t, "insert "+tt.id+" user u@x\nselect\n.exit\n")
			var want string
			if tt.wantErr {
				want = session(
					`Error: invalid id "`+tt.id+`": must be an integer from -2147483648 to 2147483647`+"\n",
					"(0 rows)\n", "")
			} else {
				// Printing goes through int32, so "+7" comes back as "7".
				id := strings.TrimPrefix(tt.id, "+")
				want = session("Inserted 1 row.\n", "("+id+", user, u@x)\n(1 row)\n", "")
			}
			if got != want {
				t.Errorf("\n got: %q\nwant: %q", got, want)
			}
		})
	}
}

// Errors are printed and the loop keeps going: each case is followed by a
// working insert and select to prove the REPL is still running.
func TestErrorsKeepREPLRunning(t *testing.T) {
	tests := []struct {
		name    string
		command string
		wantErr string
	}{
		{"unknown command", "foo", `Error: unrecognized command "foo"`},
		{"unknown command with args", "update 1 a b", `Error: unrecognized command "update"`},
		{"commands are case-sensitive", "SELECT", `Error: unrecognized command "SELECT"`},
		{"unknown meta command", ".tables", `Error: unrecognized meta command ".tables"`},
		{"meta command with args", ".btree users", `Error: unrecognized meta command ".btree users"`},
		{"insert with too few args", "insert 1 alice", "Error: usage: insert <id> <username> <email>"},
		{"insert with too many args", "insert 1 a b c", "Error: usage: insert <id> <username> <email>"},
		{"insert with no args", "insert", "Error: usage: insert <id> <username> <email>"},
		{"select with args", "select *", "Error: usage: select"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, tt.command+"\ninsert 1 a a@x\nselect\n.exit\n")
			want := session(tt.wantErr+"\n", "Inserted 1 row.\n", "(1, a, a@x)\n(1 row)\n", "")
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
			// The email is the last field on the line, so a leftover '\r'
			// would end up stored in it and printed.
			name:  "CRLF on every line",
			input: "insert 1 alice alice@example.com\r\nselect\r\n.exit\r\n",
			want:  session("Inserted 1 row.\n", "(1, alice, alice@example.com)\n(1 row)\n", ""),
		},
		{
			name:  "CRLF with no final newline",
			input: "insert 1 a a@x\r\nselect",
			want:  session("Inserted 1 row.\n", "(1, a, a@x)\n(1 row)\n", "\n"),
		},
		{
			name:  "meta commands with CRLF",
			input: ".help\r\n.exit\r\n",
			want:  session(helpText, ""),
		},
		{
			name:  "email at max length with CRLF",
			input: "insert 1 u " + strings.Repeat("e", 255) + "\r\nselect\r\n.exit\r\n",
			want:  session("Inserted 1 row.\n", "(1, u, "+strings.Repeat("e", 255)+")\n(1 row)\n", ""),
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
	input := "insert 1 a " + strings.Repeat("e", maxLineBytes) + "\n"
	var out strings.Builder
	if err := Run(strings.NewReader(input), &out, newTable(t)); err == nil {
		t.Fatal("Run with an over-long line: want an error, got nil")
	}
}

// The 14th row no longer fits in one leaf: the root splits and .btree
// shows two leaves under it.
func TestBTreeAfterSplit(t *testing.T) {
	var in strings.Builder
	var want []string
	for id := 1; id <= 14; id++ {
		fmt.Fprintf(&in, "insert %d u u@x\n", id)
		want = append(want, "Inserted 1 row.\n")
	}
	in.WriteString(".btree\n.exit\n")
	tree := "internal page 1 (1 keys)\n  leaf page 2 (7 cells)\n"
	for id := 1; id <= 7; id++ {
		tree += fmt.Sprintf("    - %d\n", id)
	}
	tree += "  key 7\n  leaf page 3 (7 cells)\n"
	for id := 8; id <= 14; id++ {
		tree += fmt.Sprintf("    - %d\n", id)
	}
	want = append(want, tree, "")
	if got := run(t, in.String()); got != session(want...) {
		t.Errorf("\n got: %q\nwant: %q", got, session(want...))
	}
}
