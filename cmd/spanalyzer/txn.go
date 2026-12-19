package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/apstndb/spanalyzer/txn"
)

func runTxn(action string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer txn "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var input, baseline, candidate string
	var check bool
	const file = "saved contest observation JSON file, or - for stdin"
	if action == "inspect" {
		fs.StringVar(&input, "input", "", file)
	} else {
		fs.StringVar(&baseline, "baseline", "", file)
		fs.StringVar(&candidate, "candidate", "", file)
		fs.BoolVar(&check, "check", false, "also exit 1 for outcome changes, unmatched rounds or reported control failures")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	badCompare := action == "compare" && (baseline == "" || candidate == "" || (baseline == "-" && candidate == "-"))
	if fs.NArg() != 0 || (action == "inspect" && input == "") || badCompare {
		fs.Usage()
		return 2
	}
	read := func(path string) ([]byte, error) {
		if path == "-" {
			return io.ReadAll(stdin)
		}
		return os.ReadFile(path)
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	if action == "inspect" {
		data, err := read(input)
		if err != nil {
			return fail(err)
		}
		result, err := txn.Inspect(data)
		if err != nil {
			return fail(err)
		}
		if err := enc.Encode(result); err != nil {
			return fail(err)
		}
		return 0
	}
	a, err := read(baseline)
	if err != nil {
		return fail(err)
	}
	b, err := read(candidate)
	if err != nil {
		return fail(err)
	}
	result, err := txn.Compare(a, b)
	if err != nil {
		return fail(err)
	}
	if err := enc.Encode(result); err != nil {
		return fail(err)
	}
	if check && !result.PassesCheck() {
		return 1
	}
	return 0
}
