package exec

import (
	"bytes"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"minidb/internal/catalog"
)

// usersSchema is the old fixed users table, now just one schema among many.
var usersSchema = &catalog.TableSchema{Name: "users", PK: 0, Columns: []catalog.Column{
	{Name: "id", Type: catalog.TypeInt},
	{Name: "username", Type: catalog.TypeText, Size: 32},
	{Name: "email", Type: catalog.TypeText, Size: 255},
}}

// mixedSchema has the primary key in the middle and several INTs and TEXTs.
var mixedSchema = &catalog.TableSchema{Name: "mixed", PK: 2, Columns: []catalog.Column{
	{Name: "a", Type: catalog.TypeText, Size: 1},
	{Name: "b", Type: catalog.TypeInt},
	{Name: "id", Type: catalog.TypeInt},
	{Name: "c", Type: catalog.TypeText, Size: 10},
}}

func TestRowSizes(t *testing.T) {
	if got := usersSchema.RowSize(); got != 299 {
		t.Errorf("users RowSize = %d, want 299", got)
	}
	if got := mixedSchema.RowSize(); got != (4+1)+4+4+(4+10) {
		t.Errorf("mixed RowSize = %d", got)
	}
}

func TestRowRoundTrip(t *testing.T) {
	tests := []struct {
		name   string
		schema *catalog.TableSchema
		row    Row
	}{
		{"users", usersSchema, Row{IntValue(1), TextValue("alice"), TextValue("alice@example.com")}},
		{"users at max lengths", usersSchema, Row{IntValue(-7), TextValue(strings.Repeat("u", 32)), TextValue(strings.Repeat("e", 255))}},
		{"empty strings", usersSchema, Row{IntValue(0), TextValue(""), TextValue("")}},
		{"int32 extremes", mixedSchema, Row{TextValue("x"), IntValue(math.MinInt32), IntValue(math.MaxInt32), TextValue("0123456789")}},
		{"multibyte UTF-8 at max bytes", mixedSchema, Row{TextValue(""), IntValue(1), IntValue(2), TextValue("ééééé")}},
		{"zero bytes in text", mixedSchema, Row{TextValue("\x00"), IntValue(1), IntValue(2), TextValue("a\x00b")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := make([]byte, tt.schema.RowSize())
			if err := encodeRow(tt.schema, tt.row, buf); err != nil {
				t.Fatalf("encodeRow: %v", err)
			}
			got, err := decodeRow(tt.schema, buf)
			if err != nil {
				t.Fatalf("decodeRow: %v", err)
			}
			if !reflect.DeepEqual(got, tt.row) {
				t.Errorf("round trip: got %v, want %v", got, tt.row)
			}
		})
	}
}

// The users row is byte-for-byte the same format as before the catalog.
func TestRowLayout(t *testing.T) {
	buf := make([]byte, usersSchema.RowSize())
	if err := encodeRow(usersSchema, Row{IntValue(-2), TextValue("bob"), TextValue("b@x.io")}, buf); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 299)
	copy(want[0:], []byte{0xFF, 0xFF, 0xFF, 0xFE}) // -2, two's complement
	copy(want[4:], []byte{0, 0, 0, 3})             // username length
	copy(want[8:], "bob")                          // padded to [40]
	copy(want[40:], []byte{0, 0, 0, 6})            // email length
	copy(want[44:], "b@x.io")                      // padded to [299]
	if !bytes.Equal(buf, want) {
		t.Errorf("bytes differ\n got % x\nwant % x", buf[:56], want[:56])
	}

	// The mixed schema: columns in schema order, whatever the PK position.
	buf = make([]byte, mixedSchema.RowSize())
	if err := encodeRow(mixedSchema, Row{TextValue("z"), IntValue(1), IntValue(258), TextValue("hi")}, buf); err != nil {
		t.Fatal(err)
	}
	want = []byte{
		0, 0, 0, 1, 'z', // a: length 1, "z"
		0, 0, 0, 1, // b = 1
		0, 0, 1, 2, // id = 258
		0, 0, 0, 2, 'h', 'i', 0, 0, 0, 0, 0, 0, 0, 0, // c: length 2, "hi", padded to 10
	}
	if !bytes.Equal(buf, want) {
		t.Errorf("mixed bytes\n got % x\nwant % x", buf, want)
	}
}

func TestEncodeRowClearsOldBytes(t *testing.T) {
	buf := bytes.Repeat([]byte{0xAA}, usersSchema.RowSize()+5)
	if err := encodeRow(usersSchema, Row{IntValue(1), TextValue("a"), TextValue("b")}, buf); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{9, 39, 45, 298} {
		if buf[i] != 0 {
			t.Errorf("byte %d = %#x, want 0", i, buf[i])
		}
	}
	if buf[299] != 0xAA {
		t.Error("encodeRow wrote past the row size")
	}
}

func TestEncodeRowErrors(t *testing.T) {
	tests := []struct {
		name    string
		row     Row
		wantErr error // nil: any error
	}{
		{"username one byte over", Row{IntValue(1), TextValue(strings.Repeat("u", 33)), TextValue("")}, ErrTextTooLong},
		{"email one byte over", Row{IntValue(1), TextValue(""), TextValue(strings.Repeat("e", 256))}, ErrTextTooLong},
		{"multibyte over by one byte", Row{IntValue(1), TextValue(strings.Repeat("é", 16) + "x"), TextValue("")}, ErrTextTooLong},
		{"TEXT value in INT column", Row{TextValue("1"), TextValue(""), TextValue("")}, ErrTypeMismatch},
		{"INT value in TEXT column", Row{IntValue(1), IntValue(2), TextValue("")}, ErrTypeMismatch},
		{"too few values", Row{IntValue(1), TextValue("")}, nil},
		{"too many values", Row{IntValue(1), TextValue(""), TextValue(""), TextValue("")}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := encodeRow(usersSchema, tt.row, make([]byte, usersSchema.RowSize()))
			if err == nil {
				t.Fatal("encodeRow succeeded")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
	if err := encodeRow(usersSchema, Row{IntValue(1), TextValue(""), TextValue("")}, make([]byte, 298)); err == nil {
		t.Error("encodeRow into a short buffer succeeded")
	}
}

func TestDecodeRowCorrupt(t *testing.T) {
	valid := make([]byte, usersSchema.RowSize())
	if err := encodeRow(usersSchema, Row{IntValue(1), TextValue("a"), TextValue("b")}, valid); err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(valid)
	damaged[7] = 33 // username length 33 > 32
	tests := map[string][]byte{
		"short":               valid[:298],
		"long":                append(bytes.Clone(valid), 0),
		"text length too big": damaged,
	}
	for name, b := range tests {
		if _, err := decodeRow(usersSchema, b); !errors.Is(err, ErrCorruptRow) {
			t.Errorf("%s: decodeRow = %v, want ErrCorruptRow", name, err)
		}
	}
}

func TestValueString(t *testing.T) {
	if got := IntValue(-3).String(); got != "-3" {
		t.Errorf("IntValue(-3) = %q", got)
	}
	if got := TextValue("it's").String(); got != "it's" {
		t.Errorf("TextValue = %q", got)
	}
}
