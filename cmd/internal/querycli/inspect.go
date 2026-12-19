package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract/plan"
	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/encoding/protojson"
)

// Inspect reads one local capture. It never loads runtime options, resolves
// an endpoint or attempts to execute the SQL in a capture.
func Inspect(kind string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer "+kind+" inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var help string
	if kind == "plan" {
		help = "path to a QueryPlan, ResultSet, ResultSetStats or v1alpha1 PROFILE capture in JSON, or - for stdin"
	} else {
		help = "path to JSON with execution statistics (QueryPlan, ResultSet, ResultSetStats or v1alpha1 PROFILE), or - for stdin"
	}
	path := fs.String("input", "", help)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *path == "" || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	if err := inspect(kind, *path, stdin, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func inspect(kind, path string, stdin io.Reader, stdout io.Writer) error {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	stats, err := readStats(data)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	qp := stats.GetQueryPlan()
	// Both views key measurements or links by node index.
	if qp != nil {
		if err := checkNodeLinks(qp); err != nil {
			return err
		}
	}
	if kind == "profile" {
		if !profilecheck.HasMeasurements(stats) {
			return errors.New("no execution statistics in input")
		}
		return encoder.Encode(profile.Summarize(stats))
	}
	if len(qp.GetPlanNodes()) == 0 {
		return errors.New("no plan nodes in input")
	}
	ops := plan.NormalizeOperators(qp)
	// Per-operator subtree counts can dominate a capture. Keep full normalized
	// operators available through the Go API and show the edges and scans here.
	nodes := make([]operatorSummary, 0, len(ops))
	for _, op := range ops {
		nodes = append(nodes, operatorSummary{
			Index: op.Index, Name: op.DisplayName, Family: op.Family,
			Target: op.ScanTarget, SeekableKeySize: op.SeekableKeySize,
			ScanMethod: op.ScanMethod, ScanFormat: op.ScanFormat,
		})
	}
	return encoder.Encode(struct {
		Digest    string              `json:"operator_tree_digest"`
		Operators []operatorSummary   `json:"operators"`
		Edges     []plan.OperatorEdge `json:"edges"`
		Access    []plan.AccessPath   `json:"access_paths"`
		Warnings  []plan.Diagnostic   `json:"warnings,omitempty"`
	}{plan.OperatorTreeDigest(qp), nodes, plan.NormalizeOperatorEdges(qp), plan.NormalizeAccessPaths(qp, nil), plan.ClassificationWarnings(ops)})
}

type operatorSummary struct {
	Index           int32  `json:"index"`
	Name            string `json:"display_name"`
	Family          string `json:"family"`
	Target          string `json:"scan_target,omitempty"`
	SeekableKeySize string `json:"seekable_key_size,omitempty"`
	ScanMethod      string `json:"scan_method,omitempty"`
	ScanFormat      string `json:"scan_format,omitempty"`
}

// Use strict protobuf JSON decoding after identifying the envelope. A malformed
// saved comparison must not be silently treated as a partial raw result.
func readStats(data []byte) (*spannerpb.ResultSetStats, error) {
	fields, err := profilecheck.ObjectFields(data)
	if err != nil {
		return nil, errors.New("expected a single JSON object with unique keys")
	}
	var stats spannerpb.ResultSetStats
	switch {
	case fields["result_set"] != nil:
		capture, err := decodeProfile(data)
		if err != nil {
			return nil, fmt.Errorf("invalid PROFILE capture: %w", err)
		}
		return capture.Result.GetStats(), nil
	case fields["stats"] != nil:
		var rs spannerpb.ResultSet
		if err := protojson.Unmarshal(data, &rs); err != nil {
			return nil, errors.New("invalid Spanner ResultSet JSON")
		}
		return rs.GetStats(), nil
	case fields["plannodes"] != nil || fields["plan_nodes"] != nil:
		stats.QueryPlan = new(spannerpb.QueryPlan)
		if err := protojson.Unmarshal(data, stats.QueryPlan); err != nil {
			return nil, errors.New("invalid Spanner QueryPlan JSON")
		}
	default:
		if err := protojson.Unmarshal(data, &stats); err != nil {
			return nil, errors.New("invalid Spanner ResultSetStats JSON")
		}
	}
	return &stats, nil
}

func checkNodeLinks(qp *spannerpb.QueryPlan) error {
	nodes := make(map[int32]*spannerpb.PlanNode, len(qp.PlanNodes))
	for _, n := range qp.PlanNodes {
		if n.GetIndex() < 0 || nodes[n.GetIndex()] != nil || n.GetDisplayName() == "" {
			return fmt.Errorf("invalid or duplicate plan node %d", n.GetIndex())
		}
		nodes[n.Index] = n
	}
	// Sharing is allowed. A cycle or dangling edge cannot identify a producer.
	seen := map[int32]bool{}
	var visit func(int32) error
	visit = func(index int32) error {
		if done, ok := seen[index]; ok {
			if !done {
				return fmt.Errorf("cycle at plan node %d", index)
			}
			return nil
		}
		n := nodes[index]
		if n == nil {
			return fmt.Errorf("missing plan node %d", index)
		}
		seen[index] = false
		for _, link := range n.ChildLinks {
			if err := visit(link.GetChildIndex()); err != nil {
				return err
			}
		}
		seen[index] = true
		return nil
	}
	for _, n := range qp.PlanNodes {
		if err := visit(n.Index); err != nil {
			return err
		}
	}
	return nil
}
