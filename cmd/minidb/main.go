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
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// run is separate from main because os.Exit skips deferred calls: keeping
// it out of this function guarantees the deferred Close (which saves the
// data) always runs.
func run(path string) (err error) {
	table, err := exec.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		// Report a failed Close (data not saved) unless an earlier error
		// is already being returned.
		if cerr := table.Close(); err == nil {
			err = cerr
		}
	}()
	return repl.Run(os.Stdin, os.Stdout, table)
}

// banner returns the greeting printed when the program starts.
func banner() string {
	return "minidb - a relational database from scratch"
}
