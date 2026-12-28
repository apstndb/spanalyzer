package querycli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/ddl"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract/plan"
	"github.com/apstndb/spanalyzer/profile"
	"github.com/apstndb/spanalyzer/schema"
	"google.golang.org/protobuf/encoding/protojson"
)

// Inspect reads one local capture or saved report. It never loads runtime options, resolves
// an endpoint or attempts to execute the SQL in a capture.
func Inspect(kind string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer "+kind+" inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var help, ddlPath string
	if kind == "plan" {
		fs.Func("ddl", "optional local GoogleSQL DDL file providing declared scan keys and stored columns", func(path string) error {
			if path == "" || path == "-" || ddlPath != "" {
				return errors.New("expected one DDL file path")
			}
			ddlPath = path
			return nil
		})
		help = "path to a QueryPlan, ResultSet, ResultSetStats or v1alpha1 PROFILE capture in JSON, or - for stdin"
	} else {
		help = "path to JSON with execution statistics (QueryPlan, ResultSet, ResultSetStats or v1alpha1 PROFILE), or - for stdin"
	}
	var options savedInspectOptions
	options.bind(fs)
	output := fs.String("output", "json", "output format: json or markdown (operator excerpt or saved comparison)")
	path := fs.String("input", "", help+". Also accepts saved "+kind+" reports in JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *path == "" || fs.NArg() != 0 || !validOperatorOutput(*output) {
		fs.Usage()
		return 2
	}
	if err := inspect(kind, *path, ddlPath, *output, options, stdin, stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func inspect(kind, path, ddlPath, output string, options savedInspectOptions, stdin io.Reader, stdout io.Writer) error {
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
	fields, err := profilecheck.ObjectFields(data)
	if err != nil {
		return errors.New("expected a single JSON object with unique keys")
	}
	if kind == "profile" && fields["mode"] != nil {
		var mode string
		if json.Unmarshal(fields["mode"], &mode) == nil && (mode == profileFixtureMatrixMode || mode == profileSchemaMatrixMode) {
			return fmt.Errorf("profile inspect does not support saved %s reports", mode)
		}
	}
	if isSavedReport(fields) {
		if ddlPath != "" {
			return errors.New("--ddl applies only to raw plan inputs")
		}
		return options.inspect(kind, data, fields, output, stdout)
	}
	if options.target != "" || options.versions != nil || options.predicates {
		return errors.New("--target, --optimizer-versions and --include-predicates require a saved report")
	}
	stats, err := readStatsFields(data, fields)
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
		s := profile.Summarize(stats)
		counts := countOperators(qp)
		if output != "json" {
			restart := s.StatisticsSinceLastRestart
			return renderOperatorExcerpt(stdout, []operatorExcerpt{{
				target: "PROFILE", counts: counts, scanned: s.RowsScanned, version: metricText(s.OptimizerVersion),
				partial: restart.GetBoolValue() || restart.GetStringValue() == "true",
			}})
		}
		return encoder.Encode(struct {
			profile.Summary
			OperatorCounts *operatorCounts `json:"operator_counts,omitempty"`
		}{s, counts})
	}
	if len(qp.GetPlanNodes()) == 0 {
		return errors.New("no plan nodes in input")
	}
	var targets []plan.ScanTarget
	var scanSchema *profileScanSchemaReceipt
	if ddlPath != "" {
		targets, scanSchema, err = inspectScanSchema(ddlPath)
		if err != nil {
			return fmt.Errorf("--ddl: %w", err)
		}
	}
	counts := countOperators(qp)
	if output != "json" {
		return renderOperatorExcerpt(stdout, []operatorExcerpt{{target: "PLAN", counts: counts}})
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
		OperatorCounts *operatorCounts           `json:"operator_counts,omitempty"`
		Schema         *profileScanSchemaReceipt `json:"scan_schema,omitempty"`
		Digest         string                    `json:"operator_tree_digest"`
		Operators      []operatorSummary         `json:"operators"`
		Edges          []plan.OperatorEdge       `json:"edges"`
		Access         []plan.AccessPath         `json:"access_paths"`
		Warnings       []plan.Diagnostic         `json:"warnings,omitempty"`
	}{
		OperatorCounts: counts, Schema: scanSchema, Digest: plan.OperatorTreeDigest(qp), Operators: nodes,
		Edges: plan.NormalizeOperatorEdges(qp), Access: plan.NormalizeAccessPaths(qp, targets),
		Warnings: plan.ClassificationWarnings(ops),
	})
}

// Use application declarations only. Do not add system tables or
// synthesize managed indexes while matching an unverified local file.
func inspectScanSchema(path string) ([]plan.ScanTarget, *profileScanSchemaReceipt, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	snap, err := ddl.Parse(path, string(data))
	if err != nil {
		return nil, nil, err
	}
	tables := snap.TableNames()
	if len(tables) == 0 {
		return nil, nil, errors.New("no tables declared")
	}
	columnNames := func(keys []schema.Key) []string {
		names := make([]string, len(keys))
		for i, k := range keys {
			// An expression cannot be bound to its input column. Keep
			// the key order unknown instead of shifting later ordinals.
			if k.Expression != "" {
				return nil
			}
			names[i] = k.Name
		}
		return names
	}
	var targets []plan.ScanTarget
	for _, name := range tables {
		t, _ := snap.Table(name)
		targets = append(targets, plan.ScanTarget{Name: name, Kind: "table", BaseTable: name, KeyColumns: columnNames(t.PrimaryKey)})
	}
	for _, name := range snap.IndexNames() {
		idx, _ := snap.Index(name)
		targets = append(targets, plan.ScanTarget{Name: name, Kind: "secondary_index", BaseTable: idx.Table, KeyColumns: columnNames(idx.Keys), StoredColumns: idx.StoredColumns, NullFiltered: idx.NullFiltered})
	}
	return targets, &profileScanSchemaReceipt{DDLSHA256: snap.SHA256(), Source: "local_ddl_unverified"}, nil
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
	return readStatsFields(data, fields)
}

func readStatsFields(data []byte, fields map[string]json.RawMessage) (*spannerpb.ResultSetStats, error) {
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
