package repl

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"minidb/internal/exec"
)

// Prompt is printed before reading each command.
const Prompt = "minidb> "

// maxLineBytes caps one input line. bufio.Scanner's default limit is 64 KiB;
// a longer line makes Scan fail with bufio.ErrTooLong.
const maxLineBytes = 1 << 20

const helpText = `Commands:
  insert <id> <username> <email>   add a row (id: 32-bit integer)
  select                           print all rows, sorted by id
Meta commands:
  .btree                           print the users B+ tree
  .constants                       print storage layout constants
  .help                            show this help
  .exit                            quit
`

// Run reads commands from in, one per line, and writes results to out until
// it reads .exit or reaches the end of input. Taking an io.Reader and an
// io.Writer (instead of os.Stdin/os.Stdout) lets tests drive the REPL with
// a strings.Reader and capture the output in a strings.Builder.
//
// Command errors are printed and the loop continues; Run itself only
// returns an error if reading the input fails.
func Run(in io.Reader, out io.Writer, table *exec.Table) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 4096), maxLineBytes)

	for {
		fmt.Fprint(out, Prompt)
		if !scanner.Scan() {
			// End of input (or a read error). Finish the prompt's line so the
			// shell prompt doesn't end up after "minidb> ".
			fmt.Fprintln(out)
			return scanner.Err()
		}
		// TrimSpace removes the '\r' of Windows "\r\n" line endings, as well
		// as any leading or trailing spaces.
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == ".exit" {
			return nil
		}
		if err := execute(line, out, table); err != nil {
			fmt.Fprintf(out, "Error: %v\n", err)
		}
	}
}

// execute runs one non-empty, trimmed input line other than .exit.
func execute(line string, out io.Writer, table *exec.Table) error {
	if strings.HasPrefix(line, ".") {
		switch line {
		case ".help":
			fmt.Fprint(out, helpText)
			return nil
		case ".btree":
			return table.DumpTree(out)
		case ".constants":
			c := table.Constants()
			fmt.Fprintf(out, "row size:         %d\n", c.RowSize)
			fmt.Fprintf(out, "leaf header size: %d\n", c.LeafHeaderSize)
			fmt.Fprintf(out, "leaf cell size:   %d\n", c.LeafCellSize)
			fmt.Fprintf(out, "max leaf cells:   %d\n", c.MaxLeafCells)
			return nil
		default:
			return fmt.Errorf("unrecognized meta command %q", line)
		}
	}

	// strings.Fields splits on any run of whitespace, so values can't
	// contain spaces. That's fine until the SQL parser arrives in Phase 5.
	fields := strings.Fields(line)
	switch fields[0] {
	case "insert":
		return insert(fields[1:], out, table)
	case "select":
		if len(fields) != 1 {
			return fmt.Errorf("usage: select")
		}
		rows, err := table.Rows()
		if err != nil {
			return err
		}
		for _, r := range rows {
			fmt.Fprintln(out, r)
		}
		fmt.Fprintf(out, "(%d %s)\n", len(rows), plural(len(rows), "row", "rows"))
		return nil
	default:
		return fmt.Errorf("unrecognized command %q", fields[0])
	}
}

// insert handles "insert <id> <username> <email>"; args excludes "insert".
func insert(args []string, out io.Writer, table *exec.Table) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: insert <id> <username> <email>")
	}
	id, err := parseID(args[0])
	if err != nil {
		return err
	}
	if err := table.Insert(exec.Row{ID: id, Username: args[1], Email: args[2]}); err != nil {
		return err
	}
	fmt.Fprintln(out, "Inserted 1 row.")
	return nil
}

// parseID parses a base-10 int32. ParseInt with bitSize 32 rejects values
// outside [-2147483648, 2147483647], so the int32 conversion can't overflow.
func parseID(s string) (int32, error) {
	v, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid id %q: must be an integer from %d to %d", s, math.MinInt32, math.MaxInt32)
	}
	return int32(v), nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
