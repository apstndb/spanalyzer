// Command spanner-analyzer retains the previous invocation during the spanalyzer migration.
package main

import (
	"os"

	"github.com/apstndb/spanalyzer/cmd/internal/analyze"
)

func main() { os.Exit(analyze.Run(os.Args[0], os.Args[1:], os.Stdout, os.Stderr)) }
