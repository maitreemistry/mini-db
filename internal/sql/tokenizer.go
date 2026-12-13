package sql

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// tokenizer turns SQL text into tokens. It walks the input one rune at a
// time, tracking the line and column of the current position.
type tokenizer struct {
	src  string
	pos  int // byte offset of the next rune
	line int
	col  int
}

// Tokenize splits src into tokens. The last token is always TokEOF, so the
// parser can look ahead without running off the end. Errors are
// *ParseError.
func Tokenize(src string) ([]Token, error) {
	tz := &tokenizer{src: src, line: 1, col: 1}
	var toks []Token
	for {
		tok, err := tz.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		if tok.Kind == TokEOF {
			return toks, nil
		}
	}
}

// peek returns the next rune without consuming it (0 at the end). Invalid
// UTF-8 bytes come back as utf8.RuneError; they are only allowed inside
// strings, where they are kept as they are.
func (tz *tokenizer) peek() rune {
	if tz.pos >= len(tz.src) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(tz.src[tz.pos:])
	return r
}

// advance consumes one rune and updates the position.
func (tz *tokenizer) advance() {
	r, size := utf8.DecodeRuneInString(tz.src[tz.pos:])
	tz.pos += size
	if r == '\n' {
		tz.line++
		tz.col = 1
	} else {
		tz.col++
	}
}

func (tz *tokenizer) errorAt(line, col int, expected, found string) error {
	return &ParseError{Line: line, Col: col, Expected: expected, Found: found}
}

func isLetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' }
func isDigit(r rune) bool  { return r >= '0' && r <= '9' }

// next reads one token.
func (tz *tokenizer) next() (Token, error) {
	// Skip whitespace. '\r' is whitespace, so "\r\n" line endings work.
	for tz.pos < len(tz.src) {
		r := tz.peek()
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			break
		}
		tz.advance()
	}
	line, col, start := tz.line, tz.col, tz.pos
	tok := Token{Line: line, Col: col}
	if tz.pos >= len(tz.src) {
		tok.Kind = TokEOF
		return tok, nil
	}

	r := tz.peek()
	switch {
	case isLetter(r):
		for isLetter(tz.peek()) || isDigit(tz.peek()) {
			tz.advance()
		}
		word := tz.src[start:tz.pos]
		if up := strings.ToUpper(word); keywords[up] {
			tok.Kind, tok.Text = TokKeyword, up
		} else {
			tok.Kind, tok.Text = TokIdent, strings.ToLower(word)
		}
		return tok, nil

	case isDigit(r):
		for isDigit(tz.peek()) {
			tz.advance()
		}
		// "12abc" is almost certainly a typo, not the number 12 followed by
		// the name abc: report it here rather than as a confusing parse error.
		if isLetter(tz.peek()) {
			for isLetter(tz.peek()) || isDigit(tz.peek()) {
				tz.advance()
			}
			return tok, tz.errorAt(line, col, "a number", fmt.Sprintf("%q", tz.src[start:tz.pos]))
		}
		tok.Kind, tok.Text = TokInt, tz.src[start:tz.pos]
		return tok, nil

	case r == '\'':
		return tz.readString(tok)
	}

	// Punctuation. Two-character operators are checked first.
	tz.advance()
	switch r {
	case '(':
		tok.Kind = TokLParen
	case ')':
		tok.Kind = TokRParen
	case ',':
		tok.Kind = TokComma
	case ';':
		tok.Kind = TokSemicolon
	case '*':
		tok.Kind = TokStar
	case '-':
		tok.Kind = TokMinus
	case '=':
		tok.Kind = TokEq
	case '<':
		tok.Kind = TokLt
		if tz.peek() == '=' {
			tz.advance()
			tok.Kind = TokLe
		}
	case '>':
		tok.Kind = TokGt
		if tz.peek() == '=' {
			tz.advance()
			tok.Kind = TokGe
		}
	case '!':
		if tz.peek() != '=' {
			return tok, tz.errorAt(line, col, `"!="`, `"!"`)
		}
		tz.advance()
		tok.Kind = TokNe
	default:
		found := fmt.Sprintf("character %q", r)
		if r == utf8.RuneError {
			found = fmt.Sprintf("byte 0x%02x", tz.src[start])
		}
		return tok, tz.errorAt(line, col, "a keyword, name, number, string or symbol", found)
	}
	tok.Text = symbols[tok.Kind]
	return tok, nil
}

// readString reads a 'quoted' string starting at the opening quote. Inside
// it, ” stands for one quote; anything else, newlines included, is taken
// as is.
func (tz *tokenizer) readString(tok Token) (Token, error) {
	tz.advance() // opening quote
	var b strings.Builder
	for {
		if tz.pos >= len(tz.src) {
			// Point at the opening quote: that's where the user needs to look.
			return tok, tz.errorAt(tok.Line, tok.Col, "a closing ' for the string starting here", "end of input")
		}
		if tz.src[tz.pos] == '\'' {
			tz.advance()
			if tz.pos < len(tz.src) && tz.src[tz.pos] == '\'' {
				tz.advance()
				b.WriteByte('\'')
				continue
			}
			tok.Kind, tok.Text = TokString, b.String()
			return tok, nil
		}
		// Copy the bytes of one rune as they are (even invalid UTF-8), so
		// the string's value is exactly what was typed.
		start := tz.pos
		tz.advance()
		b.WriteString(tz.src[start:tz.pos])
	}
}
