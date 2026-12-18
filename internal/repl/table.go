package repl

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"minidb/internal/catalog"
	"minidb/internal/exec"
)

// printTable writes a query result as an aligned table, then the row count:
//
//	 id | name
//	----+-------
//	  1 | alice
//	 -7 | bob
//	(2 rows)
//
// Numbers are right-aligned and text left-aligned, like most SQL shells.
// Widths count characters, not bytes, so non-ASCII text lines up.
func printTable(out io.Writer, columns []string, rows []exec.Row) {
	widths := make([]int, len(columns))
	for i, c := range columns {
		widths[i] = utf8.RuneCountInString(c)
	}
	cells := make([][]string, len(rows))
	for r, row := range rows {
		cells[r] = make([]string, len(row))
		for i, v := range row {
			cells[r][i] = v.String()
			widths[i] = max(widths[i], utf8.RuneCountInString(cells[r][i]))
		}
	}

	pad := func(s string, width int, right bool) string {
		gap := strings.Repeat(" ", width-utf8.RuneCountInString(s))
		if right {
			return gap + s
		}
		return s + gap
	}
	line := func(parts []string) {
		fmt.Fprintln(out, strings.TrimRight(" "+strings.Join(parts, " | "), " "))
	}

	// A header is aligned like its column, so "id" sits over the numbers.
	// The column's type comes from its first row (left with no rows).
	header := make([]string, len(columns))
	rule := make([]string, len(columns))
	for i, c := range columns {
		header[i] = pad(c, widths[i], len(rows) > 0 && rows[0][i].Type == catalog.TypeInt)
		rule[i] = strings.Repeat("-", widths[i])
	}
	line(header)
	fmt.Fprintln(out, "-"+strings.Join(rule, "-+-")+"-")
	for r, row := range rows {
		parts := make([]string, len(row))
		for i, v := range row {
			parts[i] = pad(cells[r][i], widths[i], v.Type == catalog.TypeInt)
		}
		line(parts)
	}
	if len(rows) == 1 {
		fmt.Fprintln(out, "(1 row)")
	} else {
		fmt.Fprintf(out, "(%d rows)\n", len(rows))
	}
}
