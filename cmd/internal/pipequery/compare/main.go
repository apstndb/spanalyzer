// Command compare replays one {"id":"...","sql":"..."} object per input line.
// Run from the repository root with go run ./cmd/internal/pipequery/compare.
// It never sends SQL to a database. Use opaque IDs as they are echoed verbatim.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/cmd/internal/pipequery/shadow"
)

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(input io.Reader, output io.Writer) error {
	// Parse normally treats a frontend initialization failure as a rejection.
	// In a replay that would make the comparison misleading.
	if err := spanalyzer.InitGoogleSQL(); err != nil {
		return fmt.Errorf("initialize GoogleSQL frontend: %w", err)
	}
	scan := bufio.NewScanner(input)
	scan.Buffer(nil, 16<<20)
	enc := json.NewEncoder(output)
	line := 0
	for scan.Scan() {
		line++
		var in struct {
			ID  string  `json:"id"`
			SQL *string `json:"sql"`
		}
		if !utf8.Valid(scan.Bytes()) || json.Unmarshal(scan.Bytes(), &in) != nil || in.ID == "" || in.SQL == nil {
			return fmt.Errorf("line %d: expected a UTF-8 JSON object with a nonempty string id and a string sql", line)
		}
		if err := enc.Encode(struct {
			ID string `json:"id"`
			shadow.Result
		}{in.ID, shadow.Compare(*in.SQL)}); err != nil {
			return fmt.Errorf("line %d: write result: %w", line, err)
		}
	}
	if err := scan.Err(); err != nil {
		return fmt.Errorf("line %d: read input: %w", line+1, err)
	}
	return nil
}
