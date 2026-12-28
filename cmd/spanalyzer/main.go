// Command spanalyzer analyzes GoogleSQL and inspects Spanner queries.
package main

import (
	"io"
	"os"

	"github.com/apstndb/spanalyzer/cmd/internal/analyze"
	"github.com/apstndb/spanalyzer/cmd/internal/functions"
	"github.com/apstndb/spanalyzer/cmd/internal/querycli"
	"github.com/apstndb/spanalyzer/cmd/internal/txncli"
)

const usage = `Usage: spanalyzer <command> [action] [flags]

  version              print local Go module and VCS build metadata as JSON
  analyze              infer row types, classify SQL or estimate mutation units
  functions            list registered functions
  codegen generate     generate Go code
  codegen check        compare generated code with a file
  codegen explain      show the offline generation plan
  vet                  validate the query configuration
  plan inspect         read a local QueryPlan or result and report access paths
  plan report          obtain structural plans on Omni
  plan compare         compare plans for two schemas on Omni
  observe export       turn masked SQL into a local PLAN config or PROFILE workload
  observe capture      read masked query statistics, sampled profiles and index columns
  observe plan         request a masked read-only GoogleSQL SELECT plan
  observe mask         mask GoogleSQL or project a saved plan or profile offline
  profile inspect      read counters from one local result
  profile compare      compare saved captures or measure a workload
  profile preflight    check fixture seeds, base DDL and ordered DDL phases offline
  profile assess       check isolation and resource pressure offline
  txn inspect          inspect a saved transaction contest offline
  txn compare          compare two saved contests by case and round
  txn measure          run synthetic contention controls on owned Omni
  schema inspect       inspect keys, coverage and STORING candidates for queries or workloads
  schema config        print the configuration schema
  schema plan-report   print the plan report schema
  schema plan-contract print the plan contract schema

Use --help after a command and its action to see flags.
`

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, usage)
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		return writeUsage(stdout)
	case "version", "--version":
		return runVersion(args[1:], stdout, stderr)
	case "analyze":
		return analyze.Run("spanalyzer analyze", args[1:], stdout, stderr)
	case "functions":
		return functions.Run("spanalyzer functions", args[1:], stdout, stderr)
	case "vet":
		return querycli.Run("spanalyzer vet", args, stdout, stderr)
	}
	if len(args) >= 2 {
		if args[0] == "observe" && args[1] == "export" {
			return querycli.ExportObservation(args[2:], stdin, stdout, stderr)
		}
		if args[0] == "observe" && (args[1] == "capture" || args[1] == "plan" || args[1] == "mask") {
			return querycli.Observe(args[1], args[2:], stdin, stdout, stderr)
		}
		if args[0] == "profile" && args[1] == "preflight" {
			return querycli.PreflightProfile(args[2:], stdout, stderr)
		}
		if args[0] == "profile" && args[1] == "assess" {
			return querycli.AssessProfile(args[2:], stdout, stderr)
		}
		if args[0] == "txn" {
			switch args[1] {
			case "inspect", "compare":
				return runTxn(args[1], args[2:], stdin, stdout, stderr)
			case "measure":
				return txncli.Measure(args[2:], stdout, stderr)
			}
		}
		if args[0] == "schema" && args[1] == "inspect" {
			return analyze.InspectSchema(args[2:], stdin, stdout, stderr)
		}
		if (args[0] == "plan" || args[0] == "profile") && args[1] == "inspect" {
			return querycli.Inspect(args[0], args[2:], stdin, stdout, stderr)
		}
		if leaf, ok := actions[[2]string{args[0], args[1]}]; ok {
			return querycli.Run("spanalyzer "+args[0]+" "+args[1], append([]string{leaf}, args[2:]...), stdout, stderr)
		}
		if (args[1] == "--help" || args[1] == "-h") && (args[0] == "txn" || args[0] == "observe" || hasGroup(args[0])) {
			return writeUsage(stdout)
		}
	}
	_, _ = io.WriteString(stderr, usage)
	return 2
}

// Match argument boundaries exactly so one shell word can never select a
// two-word action. Forward flags unmodified to the operation that owns them.
var actions = map[[2]string]string{
	{"codegen", "generate"}:     "generate",
	{"codegen", "check"}:        "check",
	{"codegen", "explain"}:      "explain-plan",
	{"plan", "report"}:          "plan-report",
	{"plan", "compare"}:         "plan-compare",
	{"profile", "compare"}:      "profile-compare",
	{"schema", "config"}:        "config-schema",
	{"schema", "plan-report"}:   "plan-report-schema",
	{"schema", "plan-contract"}: "plan-contract-schema",
}

func hasGroup(group string) bool {
	for key := range actions {
		if group == key[0] {
			return true
		}
	}
	return false
}

func writeUsage(w io.Writer) int {
	if _, err := io.WriteString(w, usage); err != nil {
		return 1
	}
	return 0
}
