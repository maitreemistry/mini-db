package sql

import "fmt"

// ParseError reports bad SQL: where it went wrong, what the tokenizer or
// parser found there and what it expected instead. Every error from
// Tokenize and Parse is a *ParseError (check with errors.As).
type ParseError struct {
	Line     int    // from 1
	Col      int    // from 1, in characters
	Found    string // e.g. `identifier "form"`, `end of input`
	Expected string // e.g. `FROM`, `a column name`
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("line %d, column %d: expected %s, found %s", e.Line, e.Col, e.Expected, e.Found)
}
