// Command optimizer-tree-diff compares two saved plans for the optimizer
// version replay. It never opens a Spanner connection.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/apstndb/spannerplan"
	"github.com/apstndb/spannerplan/plantree"
)

func main() {
	mode := flag.String("mode", "PROFILE", "PLAN omits execution statistics even on DML roots")
	columns := flag.String("counters", "", "PROFILE counters, comma-separated: Read,Seek,Deleted,Filtered,Rows,Exec,Passes")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "Usage: optimizer-tree-diff [flags] [before.json after.json]\nWith no paths, read a JSON array of two captures from stdin.")
		flag.PrintDefaults()
	}
	flag.Parse()
	text, err := compare(flag.Args(), os.Stdin, *mode, *columns)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print(text)
}

func readPair(paths []string, in io.Reader) ([]json.RawMessage, error) {
	switch len(paths) {
	case 0:
		b, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		var pair []json.RawMessage
		if err := json.Unmarshal(b, &pair); err != nil {
			return nil, err
		}
		if len(pair) != 2 {
			return nil, fmt.Errorf("expected two captures, got %d", len(pair))
		}
		return pair, nil
	case 2:
		pair := make([]json.RawMessage, 2)
		for i, name := range paths {
			b, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			pair[i] = b
		}
		return pair, nil
	default:
		return nil, fmt.Errorf("provide two paths or a pair on stdin")
	}
}

type capture struct {
	plan *spannerplan.QueryPlan
	root *plantree.PlanTreeNode
}

func decode(b []byte) (capture, error) {
	s, _, err := spannerplan.ExtractQueryPlan(b)
	if err != nil {
		return capture{}, err
	}
	q, err := spannerplan.New(s.GetQueryPlan().GetPlanNodes())
	if err != nil {
		return capture{}, err
	}
	root, err := plantree.ProcessPlanTree(q, plantree.WithQueryPlanOptions(
		spannerplan.HideMetadata(), spannerplan.WithTargetMetadataFormat(spannerplan.TargetMetadataFormatOn)))
	if err != nil {
		return capture{}, err
	}
	if root == nil {
		return capture{}, fmt.Errorf("no visible root")
	}
	return capture{q, root}, nil
}

func compare(paths []string, in io.Reader, mode, columns string) (string, error) {
	metrics, err := selectCounters(strings.ToUpper(mode), columns)
	if err != nil {
		return "", err
	}
	pair, err := readPair(paths, in)
	if err != nil {
		return "", err
	}
	before, err := decode(pair[0])
	if err != nil {
		return "", fmt.Errorf("before: %w", err)
	}
	after, err := decode(pair[1])
	if err != nil {
		return "", fmt.Errorf("after: %w", err)
	}
	var out strings.Builder
	if comparableTrees(before, after) {
		draw(&out, before, after, metrics)
	} else {
		out.WriteString("Before\n")
		draw(&out, before, capture{}, metrics)
		out.WriteString("After\n")
		draw(&out, after, capture{}, metrics)
	}
	return out.String(), nil
}
