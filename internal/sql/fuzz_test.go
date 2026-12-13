package sql

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// FuzzParse feeds random inputs to the tokenizer and parser. For any input
// they must not panic or hang, and must return either a statement or a
// *ParseError with a sensible position. A statement must also print back
// to SQL that parses to the same AST.
//
// "go test" runs only the seeds (and any saved failures in testdata/fuzz).
// To search for new failures:
//
//	go test -fuzz=FuzzParse -fuzztime=30s ./internal/sql
//
// A failing input is saved under testdata/fuzz/FuzzParse; commit it so it
// stays a regression test.
func FuzzParse(f *testing.F) {
	for _, src := range validStatements() {
		f.Add(src)
	}
	for _, src := range invalidStatements() {
		f.Add(src)
	}
	for _, src := range []string{"'", "''", "'''", "-", "!", "<", ">=", "(", ")", "\n\r", "\xff", "a\x00b"} {
		f.Add(src)
	}
	// A chain longer than the nesting limit: its printed form once nested
	// too deeply to parse back.
	f.Add("SELECT * FROM t WHERE " + strings.Repeat("a = 1 AND ", maxDepth+5) + "a = 1")

	f.Fuzz(func(t *testing.T, src string) {
		stmt, err := Parse(src)
		if err != nil {
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("Parse(%q) error %v is %T, not *ParseError", src, err, err)
			}
			if stmt != nil {
				t.Fatalf("Parse(%q) returned both a statement and an error", src)
			}
			lines := strings.Count(src, "\n") + 1
			if pe.Line < 1 || pe.Line > lines || pe.Col < 1 {
				t.Fatalf("Parse(%q): error position %d:%d outside the input (%d lines)", src, pe.Line, pe.Col, lines)
			}
			if pe.Expected == "" || pe.Found == "" {
				t.Fatalf("Parse(%q): error without expected/found: %+v", src, pe)
			}
			return
		}
		if stmt == nil {
			t.Fatalf("Parse(%q) returned neither a statement nor an error", src)
		}
		printed := stmt.String()
		again, err := Parse(printed)
		if err != nil {
			t.Fatalf("Parse(%q) printed as %q, which doesn't parse: %v", src, printed, err)
		}
		if !reflect.DeepEqual(stmt, again) {
			t.Fatalf("round trip changed the AST:\ninput   %q\nprinted %q\nreparsed %s", src, printed, again)
		}
	})
}
