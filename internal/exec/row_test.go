package exec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestRowSize(t *testing.T) {
	if RowSize != 299 {
		t.Errorf("RowSize = %d, want 299", RowSize)
	}
	if rowsPerPage != 13 {
		t.Errorf("rowsPerPage = %d, want 13", rowsPerPage)
	}
}

func TestRowRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		row  Row
	}{
		{"simple", Row{ID: 1, Username: "alice", Email: "alice@example.com"}},
		{"zero id, empty strings", Row{ID: 0, Username: "", Email: ""}},
		{"negative id", Row{ID: -42, Username: "neg", Email: "n@x"}},
		{"min int32", Row{ID: math.MinInt32, Username: "min", Email: "min@x"}},
		{"max int32", Row{ID: math.MaxInt32, Username: "max", Email: "max@x"}},
		{"max-length strings", Row{ID: 7, Username: strings.Repeat("u", 32), Email: strings.Repeat("e", 255)}},
		{"multibyte UTF-8 at max bytes", Row{ID: 8, Username: strings.Repeat("é", 16), Email: strings.Repeat("日本", 42)}},
		// Zero bytes are stored with an explicit length, so they survive
		// (a C-style NUL terminator would cut the string short).
		{"embedded zero bytes", Row{ID: 9, Username: "a\x00b", Email: "\x00\x00"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := make([]byte, RowSize)
			if err := tt.row.Serialize(buf); err != nil {
				t.Fatalf("Serialize: %v", err)
			}
			got, err := DeserializeRow(buf)
			if err != nil {
				t.Fatalf("DeserializeRow: %v", err)
			}
			if got != tt.row {
				t.Errorf("round trip: got %+v, want %+v", got, tt.row)
			}
		})
	}
}

// TestRowLayout pins the exact bytes of one row, so an accidental format
// change fails here rather than as unreadable data files.
func TestRowLayout(t *testing.T) {
	buf := make([]byte, RowSize)
	if err := (Row{ID: -2, Username: "bob", Email: "b@x.io"}).Serialize(buf); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, RowSize)
	copy(want[0:], []byte{0xFF, 0xFF, 0xFF, 0xFE}) // -2 as two's-complement, big-endian
	copy(want[4:], []byte{0, 0, 0, 3})             // username length
	copy(want[8:], "bob")                          // username, zero-padded to [40]
	copy(want[40:], []byte{0, 0, 0, 6})            // email length
	copy(want[44:], "b@x.io")                      // email, zero-padded to [299]
	if !bytes.Equal(buf, want) {
		t.Errorf("serialized bytes differ\n got % x\nwant % x", buf[:56], want[:56])
	}
	if offUsername != 8 || offEmailLen != 40 || offEmail != 44 {
		t.Errorf("offsets: username %d, email len %d, email %d; want 8, 40, 44", offUsername, offEmailLen, offEmail)
	}
}

func TestSerializeClearsOldBytes(t *testing.T) {
	buf := bytes.Repeat([]byte{0xAA}, RowSize+10)
	if err := (Row{ID: 1, Username: "a", Email: "b"}).Serialize(buf); err != nil {
		t.Fatal(err)
	}
	// Padding after the short strings must be zero, not the old 0xAA.
	for _, i := range []int{9, 39, 45, 298} {
		if buf[i] != 0 {
			t.Errorf("byte %d = %#x, want 0", i, buf[i])
		}
	}
	// Bytes past RowSize belong to someone else (the next row on the page).
	if buf[RowSize] != 0xAA {
		t.Errorf("Serialize wrote past RowSize")
	}
}

func TestSerializeErrors(t *testing.T) {
	tests := []struct {
		name    string
		row     Row
		bufLen  int
		wantErr error // nil: any error is fine
	}{
		{"username too long", Row{Username: strings.Repeat("u", 33)}, RowSize, ErrTextTooLong},
		{"email too long", Row{Email: strings.Repeat("e", 256)}, RowSize, ErrTextTooLong},
		{"buffer too small", Row{ID: 1}, RowSize - 1, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := make([]byte, tt.bufLen)
			err := tt.row.Serialize(buf)
			if err == nil {
				t.Fatal("Serialize succeeded, want an error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDeserializeCorrupt(t *testing.T) {
	valid := func() []byte {
		b := make([]byte, RowSize)
		if err := (Row{ID: 1, Username: "a", Email: "b"}).Serialize(b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	tests := []struct {
		name  string
		bytes func() []byte
	}{
		{"short buffer", func() []byte { return valid()[:RowSize-1] }},
		{"empty buffer", func() []byte { return nil }},
		{"username length 33", func() []byte {
			b := valid()
			binary.BigEndian.PutUint32(b[offUsernameLen:], 33)
			return b
		}},
		{"email length 256", func() []byte {
			b := valid()
			binary.BigEndian.PutUint32(b[offEmailLen:], 256)
			return b
		}},
		{"huge length", func() []byte {
			b := valid()
			binary.BigEndian.PutUint32(b[offEmailLen:], math.MaxUint32)
			return b
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DeserializeRow(tt.bytes()); !errors.Is(err, ErrCorruptRow) {
				t.Errorf("error = %v, want ErrCorruptRow", err)
			}
		})
	}
}

func TestTextLengthLimits(t *testing.T) {
	tests := []struct {
		name     string
		username string
		email    string
		wantErr  bool
	}{
		{"empty strings", "", "", false},
		{"username at max", strings.Repeat("u", 32), "e", false},
		{"username one over", strings.Repeat("u", 33), "e", true},
		{"email at max", "u", strings.Repeat("e", 255), false},
		{"email one over", "u", strings.Repeat("e", 256), true},
		// "é" is 2 bytes in UTF-8: 16 of them are 32 bytes but only 16
		// characters. The limit counts bytes.
		{"multibyte at max bytes", strings.Repeat("é", 16), "e", false},
		{"multibyte one byte over", strings.Repeat("é", 16) + "x", "e", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Row{ID: 1, Username: tt.username, Email: tt.email}.Validate()
			if tt.wantErr && !errors.Is(err, ErrTextTooLong) {
				t.Errorf("Validate() = %v, want ErrTextTooLong", err)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestRowString(t *testing.T) {
	got := Row{ID: -3, Username: "bob", Email: "b@x.com"}.String()
	if want := "(-3, bob, b@x.com)"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}
