package main

import (
	"strings"
	"testing"
)

// TestBanner is a placeholder so `go test ./...` has something to run
// until the phase 1 tests exist.
func TestBanner(t *testing.T) {
	if got := banner(); !strings.Contains(got, "minidb") {
		t.Errorf("banner() = %q, want it to mention minidb", got)
	}
}
