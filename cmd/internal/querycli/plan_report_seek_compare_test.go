package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/cloudspannerecosystem/memefish"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSeekComparisonSQLPreservesOtherSQL(t *testing.T) {
	const prefix = "/* café */ @{OPTIMIZER_VERSION=9, AUTO_PARAMETER='OFF'} SELECT s.Id FROM app.T@{"
	const suffix = "} AS s WHERE s.Id IN UNNEST(@ids) ORDER BY s.Id LIMIT 10"
	for _, test := range []struct {
		name, hints, baseline, explicit string
	}{
		{"insert", "FORCE_INDEX=ById /* tail */", "FORCE_INDEX=ById /* tail */", "FORCE_INDEX=ById, SEEKABLE_KEY_SIZE=0 /* tail */"},
		{"first", "SEEKABLE_KEY_SIZE=1 /* comma , */, FORCE_INDEX=ById", " /* comma , */ FORCE_INDEX=ById", "SEEKABLE_KEY_SIZE=0 /* comma , */, FORCE_INDEX=ById"},
		{"after force", "FORCE_INDEX=ById /* , */, SEEKABLE_KEY_SIZE=1, SCAN_METHOD=BATCH", "FORCE_INDEX=ById /* , */ , SCAN_METHOD=BATCH", "FORCE_INDEX=ById /* , */, SEEKABLE_KEY_SIZE=0, SCAN_METHOD=BATCH"},
		{"last", "FORCE_INDEX=_BASE_TABLE, SEEKABLE_KEY_SIZE=1", "FORCE_INDEX=_BASE_TABLE ", "FORCE_INDEX=_BASE_TABLE, SEEKABLE_KEY_SIZE=0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseSeekComparisonSQL(prefix + test.hints + suffix)
			if err != nil {
				t.Fatal(err)
			}
			explicit := got.beforeSize + "0" + got.afterSize
			if got.baseline != prefix+test.baseline+suffix || explicit != prefix+test.explicit+suffix {
				t.Fatalf("baseline = %q\nexplicit = %q", got.baseline, explicit)
			}
			if _, err := memefish.ParseQuery("", got.baseline); err != nil {
				t.Fatal(err)
			}
			if _, err := memefish.ParseQuery("", explicit); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSeekComparisonRejectsAmbiguousSQLAndInvalidSizes(t *testing.T) {
	for _, sql := range []string{
		"SELECT Id FROM T",
		"SELECT Id FROM T@{SEEKABLE_KEY_SIZE=1}",
		"SELECT Id FROM T@{FORCE_INDEX=I, FORCE_INDEX=J}",
		"SELECT Id FROM T@{FORCE_INDEX=I, SEEKABLE_KEY_SIZE=1, SEEKABLE_KEY_SIZE=2}",
		"SELECT T.Id FROM T@{FORCE_INDEX=I} JOIN U ON T.Id=U.Id",
		"SELECT Id FROM T@{FORCE_INDEX=I} WHERE Id IN (SELECT Id FROM U)",
		"WITH T AS (SELECT Id FROM U) SELECT Id FROM T@{FORCE_INDEX=I}",
		"DELETE FROM T WHERE Id=1",
		"SELECT Id FROM T@{FORCE_INDEX=I}; SELECT Id FROM T@{FORCE_INDEX=I}",
	} {
		if _, err := parseSeekComparisonSQL(sql); err == nil {
			t.Errorf("expected rejection for %s", sql)
		}
	}
	if got, err := parseSeekableKeySizes(""); err != nil || !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("default sizes = %v, %v", got, err)
	}
	if got, err := parseSeekableKeySizes(" 3,0,16"); err != nil || !slices.Equal(got, []int{3, 0, 16}) {
		t.Fatalf("explicit sizes = %v, %v", got, err)
	}
	for _, raw := range []string{"-1", "17", "0,0", "1,", "all"} {
		if _, err := parseSeekableKeySizes(raw); err == nil {
			t.Errorf("accepted invalid sizes %q", raw)
		}
	}
	if err := run([]string{"plan-report", "--seekable-key-sizes", "1"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "requires --seek-compare") {
		t.Fatalf("unpaired sizes flag returned %v", err)
	}
}

type seekComparisonFixtureAnalyzer struct {
	plan       *spannerpb.QueryPlan
	statements []spanner.Statement
	dml        []bool
}

func (a *seekComparisonFixtureAnalyzer) AnalyzePlan(_ context.Context, stmt spanner.Statement, dml bool) (*spannerpb.QueryPlan, error) {
	a.statements = append(a.statements, stmt)
	a.dml = append(a.dml, dml)
	if strings.Contains(stmt.SQL, "SEEKABLE_KEY_SIZE=4") {
		return nil, status.Error(codes.InvalidArgument, "size rejected")
	}
	return a.plan, nil
}

func (a *seekComparisonFixtureAnalyzer) Close() error { return nil }

func TestPlanReportSeekComparisonCollectsOneShapeAndRetainsRejection(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	const querySQL = "@{AUTO_PARAMETER='OFF'} SELECT Id FROM T@{FORCE_INDEX=_BASE_TABLE} WHERE Id BETWEEN @lo AND @hi LIMIT 3; -- query end"
	const configuredSQL = "@{AUTO_PARAMETER='OFF'} SELECT Id FROM T@{FORCE_INDEX=_BASE_TABLE,SEEKABLE_KEY_SIZE=1} WHERE Id BETWEEN @lo AND @hi LIMIT 3; -- query end"
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{
		{Name: "Range", Catalog: "good", Kind: "sql", SQL: configuredSQL, Params: []querygen.QueryCodegenParam{{Name: "lo", Type: "INT64"}, {Name: "hi", Type: "INT64"}}},
		{Name: "Other", Catalog: "bad", Kind: "sql", SQL: "SELECT Id FROM T"},
	}}
	var err error
	opts.SeekComparison, err = prepareSeekComparison(config, plan, "query/Range", []int{0, 4, 2})
	if err != nil {
		t.Fatal(err)
	}
	analyzer := &seekComparisonFixtureAnalyzer{plan: &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Distributed Union", ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}, {ChildIndex: 2, Type: "Split Range"}}},
		{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: mustStructPB(t, map[string]interface{}{"scan_type": "TableScan", "scan_target": "T", "seekable_key_size": "0"})},
		{Index: 2, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Function", ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: "$Id >= @lo"}},
	}}}
	opens := 0
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		opens++
		return analyzer, nil
	}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, opts, nil, open)
	if err != nil || opens != 1 || len(report.Queries) != 4 || len(analyzer.statements) != 4 {
		t.Fatalf("comparison: opens=%d statements=%v report=%#v err=%v", opens, analyzer.statements, report, err)
	}
	if report.TargetSummary.Planned != 3 || report.TargetSummary.Errors != 1 || !slices.Equal(analyzer.dml, []bool{false, false, false, false}) {
		t.Fatalf("summary = %#v; DML = %v", report.TargetSummary, analyzer.dml)
	}
	for i, label := range []string{"omitted", "0", "4", "2"} {
		query, stmt := report.Queries[i], analyzer.statements[i]
		wantSQL := querySQL
		if label != "omitted" {
			wantSQL = strings.Replace(configuredSQL, "SEEKABLE_KEY_SIZE=1", "SEEKABLE_KEY_SIZE="+label, 1)
		}
		if stmt.SQL != wantSQL || len(stmt.Params) != 2 || !reflect.DeepEqual(stmt.Params, analyzer.statements[0].Params) {
			t.Fatalf("statement %d = %#v; want %q with same bindings", i, stmt, wantSQL)
		}
		if query.Variant.Label != "seek-size="+label || query.SeekComparison.ForceIndex != "_BASE_TABLE" ||
			query.SeekComparison.SourceTargetID != "query/Range" ||
			query.SQLSHA256 != planReportDigest(wantSQL) {
			t.Fatalf("case %s = %#v", label, query)
		}
	}
	if report.Queries[0].SeekComparison.RequestedSize != nil || *report.Queries[1].SeekComparison.RequestedSize != 0 ||
		report.Queries[2].SeekComparison.ErrorCode != "InvalidArgument" || len(report.Queries[2].AccessPaths) != 0 ||
		report.Queries[3].Status != "ok" {
		t.Fatalf("comparison sizes or status = %#v", report.Queries)
	}
	var markdown bytes.Buffer
	if err := writePlanReportMarkdown(&markdown, report); err != nil {
		t.Fatal(err)
	}
	for _, row := range []string{"| omitted | ok | #1: 0 | - | - | #0 |", "| 4 | error (InvalidArgument) | - | - | - | - |"} {
		if !strings.Contains(markdown.String(), row) {
			t.Fatalf("missing %q in %s", row, markdown.String())
		}
	}
	data, err := json.Marshal(summarizePlanReport(report).Queries)
	if err != nil || !bytes.Contains(data, []byte(`"requested_size":null`)) ||
		!bytes.Contains(data, []byte(`"requested_size":0`)) || !bytes.Contains(data, []byte(`"error_code":"InvalidArgument"`)) {
		t.Fatalf("summary = %s, %v", data, err)
	}
}

func TestSeekComparisonUsesSelectedOptionalShape(t *testing.T) {
	config, dir, reportOpts := feedbackReportFixture(t)
	const baseSQL = "SELECT Id FROM T@{FORCE_INDEX=_BASE_TABLE}"
	variants := []querygen.QueryCodegenPlanQueryVariant{
		{Label: "empty", SQL: baseSQL, AbsentParams: []string{"id"}},
		{Label: "id", SQL: baseSQL + " WHERE Id=@id", PresentParams: []string{"id"}},
	}
	original := querygen.QueryCodegenPlanQuery{
		Name: "Select", Kind: "sql", Catalog: "good",
		Params:   []querygen.QueryCodegenParam{{Name: "id", Type: "INT64"}},
		Variants: variants,
	}
	for _, tc := range []struct {
		selector string
		sourceID string
		variant  querygen.QueryCodegenPlanQueryVariant
	}{
		{"Select", "query/Select", variants[1]},
		{"query/Select/variant/ZW1wdHk", "query/Select/variant/ZW1wdHk", variants[0]},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{original}}
			opts, err := prepareSeekComparison(config, plan, tc.selector, []int{2})
			if err != nil {
				t.Fatal(err)
			}
			optsForShape := reportOpts
			optsForShape.SeekComparison = opts
			analyzer := &feedbackPlanAnalyzer{}
			open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
				return analyzer, nil
			}
			report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, optsForShape, nil, open)
			if err != nil || len(report.Queries) != 2 || len(analyzer.statements) != 2 {
				t.Fatalf("comparison = %#v, statements=%v, err=%v", report, analyzer.statements, err)
			}
			baseline, sized := report.Queries[0], report.Queries[1]
			if baseline.TargetID != tc.sourceID || baseline.SQL != tc.variant.SQL ||
				sized.TargetID == tc.sourceID || sized.TargetID == "query/Select" {
				t.Fatalf("incorrect target IDs or baseline: %q %q %q", baseline.TargetID, sized.TargetID, baseline.SQL)
			}
			for i, query := range report.Queries {
				if query.SeekComparison.SourceTargetID != tc.sourceID ||
					!slices.Equal(query.Variant.PresentParams, tc.variant.PresentParams) ||
					!slices.Equal(query.Variant.AbsentParams, tc.variant.AbsentParams) ||
					len(analyzer.statements[i].Params) != len(tc.variant.PresentParams) {
					t.Fatalf("incorrect shape: %#v, bindings=%v", query, analyzer.statements[i].Params)
				}
			}
			if got := planContractReport(report).Queries[0].TargetID; got != tc.sourceID {
				t.Fatalf("contract baseline target = %q, want %q", got, tc.sourceID)
			}
		})
	}
}
