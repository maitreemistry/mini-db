package exec

import (
	"errors"
	"fmt"
)

// Column limits of the fixed Phase 1–5 users table:
// id INT, username TEXT(32), email TEXT(255).
// TEXT sizes count bytes, not characters, because rows are stored with a
// fixed number of bytes per column (Phase 2 onward).
const (
	UsernameMaxBytes = 32
	EmailMaxBytes    = 255
)

// ErrTextTooLong is returned when a TEXT value has more bytes than its
// column allows. Callers can check for it with errors.Is.
var ErrTextTooLong = errors.New("text too long")

// Row is one row of the fixed users table.
type Row struct {
	ID       int32
	Username string
	Email    string
}

// Validate checks the row against the column limits. len() of a Go string
// is its length in bytes (UTF-8), which is exactly what TEXT(n) limits.
func (r Row) Validate() error {
	if len(r.Username) > UsernameMaxBytes {
		return fmt.Errorf("username is %d bytes, max %d: %w", len(r.Username), UsernameMaxBytes, ErrTextTooLong)
	}
	if len(r.Email) > EmailMaxBytes {
		return fmt.Errorf("email is %d bytes, max %d: %w", len(r.Email), EmailMaxBytes, ErrTextTooLong)
	}
	return nil
}

// String formats the row as "(id, username, email)". Implementing String
// makes Row satisfy fmt.Stringer, so fmt.Println(row) uses this format.
func (r Row) String() string {
	return fmt.Sprintf("(%d, %s, %s)", r.ID, r.Username, r.Email)
}
