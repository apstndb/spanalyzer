package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestOptimizerMatrixFlags(t *testing.T) {
	for _, list := range []string{"", "4", "4,", "0,1", "1,1", "3, 4 ,3", "1,02", "latest,1", "1,+2", "-1,1", "1,4294967296"} {
		f := flag.NewFlagSet("versions", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		var vs optimizerVersions
		vs.bind(f)
		if err := f.Parse([]string{"--optimizer-versions", list}); err == nil {
			t.Errorf("accepted %q as %v", list, vs)
		}
	}
	for _, cmd := range []string{"plan-report", "profile-compare"} {
		for _, option := range []string{"--optimizer-version=4", "--optimizer-version=", "--optimizer-versions=5,6"} {
			err := run([]string{cmd, "--optimizer-versions", " 9, 5,4", option}, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "--optimizer-versions") {
				t.Errorf("%s %s: %v", cmd, option, err)
			}
		}
	}
	for _, args := range [][]string{
		{"plan-report", "--check"}, {"plan-report", "--measure-mutation-counts"}, {"plan-report", "--include-rendered-tree"},
		{"plan-report", "--summary", "--output", "json"}, {"plan-report", "--stable"},
		{"profile-compare", "--baseline", "one"}, {"profile-compare", "--capture", "missing", "--fixture", "missing", "--repeat", "2"},
		{"profile-compare", "--rollback-dml"}, {"profile-compare", "--capture", "missing", "--fixture", "a", "--fixture", "b"},
	} {
		err := run(append(args, "--optimizer-versions=4,5"), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--optimizer-versions") {
			t.Errorf("expected flag conflict for %v, got %v", args, err)
		}
	}
}

type testVersionAnalyzer struct {
	planReportAnalyzer
	seen []string
}

func (a *testVersionAnalyzer) analyzeVersion(_ context.Context, stmt spanner.Statement, dml bool, opts *spannerpb.ExecuteSqlRequest_QueryOptions) (*spannerpb.QueryPlan, error) {
	if !dml || stmt.Params["id"] != 1 || opts.OptimizerStatisticsPackage != "analyze_a" {
		return nil, errors.New("unexpected request")
	}
	a.seen = append(a.seen, opts.OptimizerVersion)
	switch opts.OptimizerVersion {
	case "4":
		return nil, status.Error(codes.InvalidArgument, "private-raw-error")
	case "5":
		return nil, nil
	}
	return &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "SpoolBuild"},
		{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "SpoolScan"},
		{Index: 2, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Spool Scan"},
		{Index: 3, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{
			"scan_type": structpb.NewStringValue("TableScan"), "Full scan": structpb.NewBoolValue(true),
		}}},
	}}, nil
}

func TestOptimizerMatrixPlan(t *testing.T) {
	vs := optimizerVersions{"4", "5", "9"}
	client := new(testVersionAnalyzer)
	stmt := spanner.Statement{SQL: "DELETE FROM T WHERE Id=@id", Params: map[string]any{"id": 1}}
	rows := planVersionRows(t.Context(), client, stmt, true, vs, "analyze_a")
	if !reflect.DeepEqual(client.seen, []string(vs)) || len(rows) != 3 || rows[0].ErrorCode != "InvalidArgument" || rows[1].ErrorCode != "empty_plan" {
		t.Fatalf("options=%v, rows=%+v", client.seen, rows)
	}
	r := rows[2]
	if r.Status != "ok" || r.PlanNodesSHA256 == "" || r.OperatorTreeDigest == "" || *r.FullScans != 1 || *r.SpoolBuilds != 1 || *r.SpoolScans != 2 || r.RowsScanned != nil || r.SeekCount != nil || r.Effective != nil || r.EffectivePackage != nil || r.VersionMatches != nil || r.ResultRows != nil {
		t.Fatalf("unexpected PLAN counters: %+v", r)
	}
	report := planReport{Queries: []planReportQuery{{TargetID: "write/Update", versionRows: rows, SQL: stmt.SQL}, {TargetID: "query/Skip", Status: "skipped", Error: "private"}}}
	out := buildPlanOptimizerMatrix(report, vs, "analyze_a")
	if out.OptimizerMatrix.Complete || len(out.OptimizerMatrix.Rows) != 6 || out.OptimizerMatrix.Rows[5].Status != "skipped" || out.Status != "incomplete" {
		t.Fatalf("%+v", out)
	}
	for _, format := range []string{"json", "yaml", "markdown"} {
		var b bytes.Buffer
		if err := writePlanOptimizerMatrix(&b, format, out); err != nil || strings.Contains(b.String(), "private") || strings.Contains(b.String(), stmt.SQL) || !strings.Contains(b.String(), "InvalidArgument") || !strings.Contains(b.String(), r.OperatorTreeDigest) {
			t.Fatalf("%s: %v %s", format, err, b.String())
		}
	}
	for _, sql := range []string{"@{OPTIMIZER_VERSION=4} SELECT 1", "@{OPTIMIZER_STATISTICS_PACKAGE='analyze_b'} SELECT 1"} {
		stmt.SQL = sql
		for _, r := range planVersionRows(t.Context(), client, stmt, false, vs, "analyze_a") {
			if r.Status != "plan_error" || !strings.HasSuffix(r.ErrorCode, "_hint") {
				t.Errorf("unexpected row: %+v", r)
			}
		}
	}
	if len(client.seen) != 3 {
		t.Fatalf("sent conflicting statements: %v", client.seen)
	}
}

func TestOptimizerMatrixPlanSkips(t *testing.T) {
	vs := optimizerVersions{"4", "9"}
	report := planReport{Status: planReportStatusOK, Queries: []planReportQuery{
		{TargetID: "query/Read", Status: "ok", versionRows: []optimizerMatrixRow{
			{Requested: "4", Status: "ok"}, {Requested: "9", Status: "ok"},
		}},
		{TargetID: "write/Mutation", Status: "skipped", Error: "mutation-only write has no SQL PLAN target"},
	}}
	out := buildPlanOptimizerMatrix(report, vs, "")
	if !out.OptimizerMatrix.Complete || out.Status != planReportStatusOK || len(out.OptimizerMatrix.Rows) != 4 {
		t.Fatalf("a skipped write failed the PLAN matrix: %+v", out)
	}
	for i, row := range out.OptimizerMatrix.Rows[2:] {
		if row.Target != "write/Mutation" || row.Status != "skipped" || row.Requested != vs[i] || row.ErrorCode != "" || row.FullScans != nil {
			t.Fatalf("unexpected skipped row: %+v", row)
		}
	}

	// An unavailable PLAN target is still a failure at every version.
	report.Queries[1].Status = "error"
	out = buildPlanOptimizerMatrix(report, vs, "")
	if out.OptimizerMatrix.Complete || out.Status != "incomplete" || out.OptimizerMatrix.Rows[2].ErrorCode != "target_unavailable" {
		t.Fatalf("target failure got lost: %+v", out)
	}
}

func testMatrixCapture(t *testing.T, version, pkg string) *loadedProfile {
	t.Helper()
	p, err := decodeProfile([]byte(exampleProfile))
	if err != nil {
		t.Fatal(err)
	}
	stats := p.Result.Stats.QueryStats.Fields
	stats["optimizer_version"] = structpb.NewStringValue(version)
	stats["optimizer_statistics_package"] = structpb.NewStringValue(pkg)
	return p
}

func TestOptimizerMatrixProfile(t *testing.T) {
	m := newOptimizerMatrix(optimizerVersions{"5", "9"})
	pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{CaseID: "case", Baseline: "SELECT V FROM T", Candidate: "SELECT V AS W FROM T", CandidateExecution: "SELECT V AS W FROM T ORDER BY V"}}
	var sent []string
	capture := func(sql, exec string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
		if o.OptimizerStatisticsPackage != "analyze_a" {
			t.Fatalf("package %q", o.OptimizerStatisticsPackage)
		}
		sent = append(sent, o.OptimizerVersion+"/"+sql+"/"+exec)
		p := testMatrixCapture(t, o.OptimizerVersion, o.OptimizerStatisticsPackage)
		if exec != "" {
			p.Result.Metadata.RowType.Fields[0].Name = "W"
			p.Result.Rows[0], p.Result.Rows[2] = p.Result.Rows[2], p.Result.Rows[0]
			if o.OptimizerVersion == "5" {
				p.Result.Stats.QueryStats.Fields["optimizer_version"] = structpb.NewNumberValue(4)
			}
		}
		return p, nil
	}
	err := m.capturePair(t.Context(), 1, pair, "analyze_a", capture, newProfileOptimizerObserver(profileOptimizerRequest{}), profileMatrixRun{})
	if err != nil || !m.Complete || m.VersionMismatches != 1 || len(m.Rows) != 4 || !reflect.DeepEqual(sent, []string{"5/" + pair.Baseline + "/", "5/" + pair.Candidate + "/" + pair.CandidateExecution, "9/" + pair.Baseline + "/", "9/" + pair.Candidate + "/" + pair.CandidateExecution}) {
		t.Fatalf("%v %+v %+v", err, sent, m)
	}
	r := m.Rows[1]
	if r.PairNumber != 1 || r.Requested != "5" || *r.Effective != "4" || *r.VersionMatches || *r.EffectivePackage != r.Package || *r.ResultRows != 3 || *r.VersusBaseline.Names || *r.VersusBaseline.Ordered || !*r.VersusBaseline.Equal || r.VersusFirst != nil || r.SeekCount != nil || r.RowsScanned.GetStringValue() != "4" || !*m.Rows[3].VersusFirst.Ordered || r.ExecutionSQLSHA256 != planReportDigest(pair.CandidateExecution) {
		t.Fatalf("bad matrix row: %+v", r)
	}
	b, err := json.Marshal(m)
	if err != nil || bytes.Contains(b, []byte("private-")) || bytes.Contains(b, []byte("SELECT")) {
		t.Fatalf("matrix includes private data: %v %s", err, b)
	}
}

func TestOptimizerMatrixPreservesFailures(t *testing.T) {
	m := newOptimizerMatrix(optimizerVersions{"4", "5", "6"})
	pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{CaseID: "case", Baseline: "left", Candidate: "right"}}
	capture := func(sql, _ string, o *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
		p := testMatrixCapture(t, o.OptimizerVersion, "analyze_a")
		switch sql + o.OptimizerVersion {
		case "left4":
			return nil, status.Error(codes.InvalidArgument, "hidden")
		case "right4":
			p.Result.Stats.QueryStats.Fields["optimizer_statistics_package"] = structpb.NewStringValue("analyze_b")
		case "right5":
			// Different multiplicity for the same set of distinct rows.
			p.Result.Rows[1] = p.Result.Rows[2]
		case "right6":
			p.Result.Metadata.RowType.Fields[0].Type.Code = spannerpb.TypeCode_INT64
		}
		return p, nil
	}
	if err := m.capturePair(t.Context(), 1, pair, "analyze_a", capture, newProfileOptimizerObserver(profileOptimizerRequest{}), profileMatrixRun{}); err != nil {
		t.Fatal(err)
	}
	if m.Complete || len(m.Rows) != 6 || m.Rows[0].ErrorCode != "InvalidArgument" || m.Rows[1].Status != "statistics_package_mismatch" || m.Rows[2].Status != "ok" ||
		m.Rows[3].Status != "result_mismatch" || m.Rows[3].VersusBaseline.Reason != "result_multiset" || *m.Rows[3].VersusBaseline.Equal || m.Rows[5].VersusBaseline.Reason != "result_type" || m.Rows[5].VersusBaseline.Equal != nil {
		t.Fatalf("bad failure rows: %+v", m)
	}
	for _, r := range m.Rows {
		if r.VersusFirst != nil {
			t.Fatalf("unavailable anchor replaced: %+v", r)
		}
	}
	b, err := json.Marshal(m)
	if err != nil || bytes.Contains(b, []byte("hidden")) {
		t.Errorf("server error not filtered: %v %s", err, b)
	}
}

func TestOptimizerMatrixLocalCaptureFailure(t *testing.T) {
	m := newOptimizerMatrix(optimizerVersions{"9", "4"})
	capture := func(string, string, *spannerpb.ExecuteSqlRequest_QueryOptions) (*loadedProfile, error) {
		return nil, errors.New("private conversion failure")
	}
	if err := m.capturePair(t.Context(), 1, preparedProfilePair{}, "", capture, nil, profileMatrixRun{}); err != nil {
		t.Fatal(err)
	}
	if m.Complete || len(m.Rows) != 4 {
		t.Fatalf("failed capture: %+v", m)
	}
	for _, row := range m.Rows {
		if row.Status != "capture_error" || row.ErrorCode != "profile_unavailable" {
			t.Fatalf("non-RPC error misclassified: %+v", row)
		}
	}
}

func TestOptimizerMatrixRejectsProfileOverrides(t *testing.T) {
	vs := optimizerVersions{"4", "5"}
	pair := preparedProfilePair{profileWorkloadPair: profileWorkloadPair{Baseline: "SELECT 1", Candidate: "FROM T |> SELECT Id"}}
	if err := vs.preflight([]preparedProfilePair{pair}, profileOptimizerRequest{}); err != nil {
		t.Fatal(err)
	}
	pair.CandidateExecution = "@{OPTIMIZER_VERSION=4} SELECT 2"
	if err := vs.preflight([]preparedProfilePair{pair}, profileOptimizerRequest{}); err == nil {
		t.Error("accepted pinned override")
	}
	pair.CandidateExecution = "@{OPTIMIZER_STATISTICS_PACKAGE='analyze_b'} SELECT 1"
	for _, request := range []profileOptimizerRequest{{StatisticsPackage: "latest"}, {StatisticsPackage: "analyze_a"}, {StatisticsPackageSource: profileOptimizerSourceFixtureAnalyze}} {
		if err := vs.preflight([]preparedProfilePair{pair}, request); err == nil || !strings.Contains(err.Error(), "statistics_package_hint") {
			t.Errorf("conflicting package accepted: %v", err)
		}
	}
	if err := vs.preflight([]preparedProfilePair{pair}, profileOptimizerRequest{StatisticsPackage: "ANALYZE_B"}); err != nil {
		t.Error(err)
	}
	pair.CandidateExecution = ""
	pair.dml = "INSERT"
	if err := vs.preflight([]preparedProfilePair{pair}, profileOptimizerRequest{}); err == nil {
		t.Error("accepted DML")
	}
}

func TestOptimizerMatrixSeekTotals(t *testing.T) {
	for _, tc := range []struct {
		inputs    []any
		reporting int
		want      *int64
	}{
		{[]any{nil}, 0, nil},
		{[]any{"0", nil}, 1, new(int64(0))},
		{[]any{1e6, "2"}, 2, new(int64(1000002))},
		{[]any{"-1", "2"}, 2, nil},
		{[]any{1.75}, 1, nil},
		{[]any{float64(1 << 53)}, 1, nil},
		{[]any{"9223372036854775807"}, 1, new(int64(9223372036854775807))},
		{[]any{"9223372036854775807", "1"}, 2, nil},
	} {
		p := testMatrixCapture(t, "", "")
		plan := p.Result.Stats.QueryPlan
		plan.PlanNodes = nil
		for i, v := range tc.inputs {
			op := &spannerpb.PlanNode{Index: int32(i), Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan"}
			op.Metadata, _ = structpb.NewStruct(map[string]any{"scan_target": "T"})
			if v != nil {
				op.ExecutionStats, _ = structpb.NewStruct(map[string]any{"Seek Count": map[string]any{"total": v}})
			}
			plan.PlanNodes = append(plan.PlanNodes, op)
		}
		var r optimizerMatrixRow
		r.observeProfile(p)
		if r.Effective != nil || r.VersionMatches != nil || r.EffectivePackage != nil || r.ReportingScans != tc.reporting || !reflect.DeepEqual(r.SeekCount, tc.want) {
			t.Errorf("input=%v reporting=%d count=%v", tc.inputs, r.ReportingScans, r.SeekCount)
		}
	}
}
