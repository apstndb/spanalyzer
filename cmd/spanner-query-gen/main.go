// Command spanner-query-gen retains the previous invocation during the spanalyzer migration.
package main

import (
	"os"

	"github.com/apstndb/spanalyzer/cmd/internal/querycli"
)

func main() { os.Exit(querycli.Run("", os.Args[1:], os.Stdout, os.Stderr)) }
