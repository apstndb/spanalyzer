// Command observecompare runs the regular observe mask or capture with a
// second, diagnostic-only lexer, or replays an offline JSONL corpus.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"github.com/apstndb/spanalyzer/cmd/internal/querycli"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, in io.Reader, out, diag io.Writer) int {
	probe := querycli.MaskProbe{Tokens: tokens}
	switch {
	case len(args) == 1 && args[0] == "replay":
		if err := replay(probe, in, out); err != nil {
			_, _ = fmt.Fprintln(diag, err)
			return 1
		}
		return 0
	case len(args) > 0 && (args[0] == "mask" || args[0] == "capture"):
		enc := json.NewEncoder(diag)
		var err error
		probe.Record = func(result querycli.MaskComparison) {
			if err == nil {
				err = enc.Encode(result)
			}
		}
		code := probe.Observe(args[0], args[1:], in, out, diag)
		if err != nil && code == 0 {
			return 1
		}
		return code
	default:
		_, _ = fmt.Fprintln(diag, "usage: observecompare replay | mask [flags] | capture [flags]")
		return 2
	}
}

func replay(probe querycli.MaskProbe, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 16<<20)
	enc := json.NewEncoder(out)
	line := 0
	for sc.Scan() {
		line++
		var input struct {
			ID  string  `json:"id"` // Accept the pipequery replay format without echoing IDs.
			SQL *string `json:"sql"`
			Cut *int    `json:"cut_bytes"`
		}
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.DisallowUnknownFields()
		if !utf8.Valid(sc.Bytes()) || !json.Valid(sc.Bytes()) || dec.Decode(&input) != nil || input.SQL == nil {
			return fmt.Errorf("line %d: expected UTF-8 JSON with sql and optional cut_bytes", line)
		}
		strict, ok := probe.Replay(*input.SQL, input.Cut, false)
		if !ok {
			return fmt.Errorf("line %d: invalid input size or byte cut", line)
		}
		structural, _ := probe.Replay(*input.SQL, input.Cut, true)
		// Correlate by line number, never an ID or other caller-supplied text.
		if err := enc.Encode(struct {
			Line       int                     `json:"line"`
			Strict     querycli.MaskComparison `json:"strict"`
			Structural querycli.MaskComparison `json:"structural"`
		}{line, strict, structural}); err != nil {
			return fmt.Errorf("line %d: could not write result", line)
		}
	}
	if sc.Err() != nil {
		return errors.New("could not read input (maximum line size 16 MiB)")
	}
	return nil
}
