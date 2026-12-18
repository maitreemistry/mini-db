package sql

import (
	"fmt"
	"strings"
)

// TokenKind says what sort of token a Token is.
type TokenKind int

const (
	TokEOF       TokenKind = iota // end of input
	TokKeyword                    // Text is the keyword in upper case
	TokIdent                      // Text is the name folded to lower case
	TokInt                        // Text is the digits (no sign)
	TokString                     // Text is the value, '' already turned into '
	TokLParen                     // (
	TokRParen                     // )
	TokComma                      // ,
	TokSemicolon                  // ;
	TokStar                       // *
	TokEq                         // =
	TokNe                         // !=
	TokLt                         // <
	TokLe                         // <=
	TokGt                         // >
	TokGe                         // >=
	TokMinus                      // -
)

// symbols maps each punctuation kind to its text.
var symbols = map[TokenKind]string{
	TokLParen: "(", TokRParen: ")", TokComma: ",", TokSemicolon: ";", TokStar: "*",
	TokEq: "=", TokNe: "!=", TokLt: "<", TokLe: "<=", TokGt: ">", TokGe: ">=", TokMinus: "-",
}

// keywords is the set of reserved words. They are matched case-insensitively
// and can't be used as table or column names.
var keywords = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "INSERT": true, "INTO": true,
	"VALUES": true, "CREATE": true, "TABLE": true, "PRIMARY": true, "KEY": true,
	"INT": true, "TEXT": true, "UPDATE": true, "SET": true, "DELETE": true,
	"DROP": true, "AND": true, "OR": true, "NOT": true, "BEGIN": true,
	"COMMIT": true, "ROLLBACK": true, "INDEX": true, "ON": true, "EXPLAIN": true,
}

// Token is one lexical unit of SQL, with the position where it starts.
// Line and Col count from 1; Col counts characters (runes), not bytes.
type Token struct {
	Kind TokenKind
	Text string
	Line int
	Col  int
}

// describe returns how the token is named in error messages.
func (t Token) describe() string {
	switch t.Kind {
	case TokEOF:
		return "end of input"
	case TokKeyword:
		return "keyword " + t.Text
	case TokIdent:
		return fmt.Sprintf("identifier %q", t.Text)
	case TokInt:
		return "integer " + t.Text
	case TokString:
		return "string " + quoteString(t.Text)
	default:
		return fmt.Sprintf("%q", symbols[t.Kind])
	}
}

// quoteString writes s as an SQL string literal: in single quotes, with
// each ' doubled.
func quoteString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
