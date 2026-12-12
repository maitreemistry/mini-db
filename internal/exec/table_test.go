package exec

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestInsertThenRows(t *testing.T) {
	tbl := NewTable()
	want := []Row{
		{ID: 2, Username: "bob", Email: "bob@example.com"},
		{ID: -7, Username: "alice", Email: "alice@example.com"},
		{ID: 1, Username: "carol", Email: "carol@example.com"},
	}
	for _, r := range want {
		if err := tbl.Insert(r); err != nil {
			t.Fatalf("Insert(%v): %v", r, err)
		}
	}
	// Phase 1 returns rows in insertion order, not sorted by id.
	if got := tbl.Rows(); !slices.Equal(got, want) {
		t.Errorf("Rows() = %v, want %v", got, want)
	}
}

func TestRowsReturnsCopy(t *testing.T) {
	tbl := NewTable()
	if err := tbl.Insert(Row{ID: 1, Username: "a", Email: "a@x"}); err != nil {
		t.Fatal(err)
	}
	tbl.Rows()[0].Username = "changed"
	if got := tbl.Rows()[0].Username; got != "a" {
		t.Errorf("table changed through Rows() result: username = %q", got)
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
		{"both at max", strings.Repeat("u", 32), strings.Repeat("e", 255), false},
		// "é" is 2 bytes in UTF-8: 16 of them are 32 bytes but only 16
		// characters. The limit counts bytes.
		{"multibyte at max bytes", strings.Repeat("é", 16), "e", false},
		{"multibyte one byte over", strings.Repeat("é", 16) + "x", "e", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tbl := NewTable()
			err := tbl.Insert(Row{ID: 1, Username: tt.username, Email: tt.email})
			if tt.wantErr {
				if !errors.Is(err, ErrTextTooLong) {
					t.Fatalf("Insert error = %v, want ErrTextTooLong", err)
				}
				if n := len(tbl.Rows()); n != 0 {
					t.Errorf("rejected row was stored: %d rows", n)
				}
				return
			}
			if err != nil {
				t.Fatalf("Insert: unexpected error %v", err)
			}
			got := tbl.Rows()
			if len(got) != 1 || got[0].Username != tt.username || got[0].Email != tt.email {
				t.Errorf("Rows() = %v, want the inserted row", got)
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
