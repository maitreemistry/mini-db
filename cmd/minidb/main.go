// Command minidb starts the minidb REPL on a database file.
package main

import (
	"fmt"
	"os"

	"minidb/internal/exec"
	"minidb/internal/repl"
)

func main() {
	fmt.Println(banner())
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: minidb <database file>")
		os.Exit(1)
	}
	// Phase 1 keeps rows in memory, so the database file isn't opened yet.
	// Phase 2 opens it with the pager.
	if err := repl.Run(os.Stdin, os.Stdout, exec.NewTable()); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// banner returns the greeting printed when the program starts.
func banner() string {
	return "minidb - a relational database from scratch"
}
