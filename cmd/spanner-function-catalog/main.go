// Command spanner-function-catalog retains the previous invocation during the spanalyzer migration.
package main

import (
	"os"

	"github.com/apstndb/spanalyzer/cmd/internal/functions"
)

func main() { os.Exit(functions.Run(os.Args[0], os.Args[1:], os.Stdout, os.Stderr)) }
