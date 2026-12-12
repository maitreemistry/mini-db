package main

import (
	"strings"
	"testing"
)

// TestBanner checks the startup greeting. The REPL itself is tested in
// internal/repl through repl.Run.
func TestBanner(t *testing.T) {
	if got := banner(); !strings.Contains(got, "minidb") {
		t.Errorf("banner() = %q, want it to mention minidb", got)
	}
}
