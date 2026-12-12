// Command minidb starts the minidb REPL on a database file.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Println(banner())
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: minidb <database file>")
		os.Exit(1)
	}
	// The REPL is added in phase 1.
}

// banner returns the greeting printed when the program starts.
func banner() string {
	return "minidb - a relational database from scratch"
}
