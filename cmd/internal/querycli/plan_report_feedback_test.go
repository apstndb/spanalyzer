package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	spanalyzer "github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanalyzer/plancontract"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
	"github.com/goccy/go-yaml"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type feedbackPlanAnalyzer struct {
	statements []spanner.Statement
	dml        []bool
	closed     bool
	closeError error
}

func (a *feedbackPlanAnalyzer) AnalyzePlan(_ context.Context, stmt spanner.Statement, dml bool) (*spannerpb.QueryPlan, error) {
	a.statements = append(a.statements, stmt)
	a.dml = append(a.dml, dml)
	if strings.Contains(stmt.SQL, "no_plan") {
		return nil, nil
	}
	if strings.Contains(stmt.SQL, "bad_query") {
		return nil, errors.New("query rejected")
	}
	metadata, err := structpb.NewStruct(map[string]interface{}{"scan_target": "T", "scan_type": "TableScan", "Full scan": true})
	if err != nil {
		return nil, err
	}
	return &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: metadata}}}, nil
}

func (a *feedbackPlanAnalyzer) Close() error { a.closed = true; return a.closeError }

func TestPlanReportRecordsRetentionPolicyAndCleanupErrors(t *testing.T) {
	for _, drop := range []bool{false, true} {
		config, dir, opts := feedbackReportFixture(t)
		opts.DropCreatedDatabases = drop
		model := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{{Name: "Q", Catalog: "good", Kind: "sql", SQL: "SELECT Id FROM T"}}}
		analyzer := &feedbackPlanAnalyzer{closeError: errors.New("cleanup unavailable")}
		open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
			return analyzer, nil
		}
		report, err := buildPlanReportWithAnalyzer(t.Context(), config, model, dir, opts, nil, open)
		want := "retain"
		if drop {
			want = "drop_created"
		}
		if err != nil || report.CreatedDatabaseCleanup != want || !analyzer.closed || report.Queries[0].Status != "ok" {
			t.Fatalf("report = %+v, %v", report, err)
		}
		found := false
		for _, warning := range report.Warnings {
			if warning.ID == "plan-report-cleanup-error" && strings.Contains(warning.Message, "cleanup unavailable") {
				found = true
			}
		}
		if !found || summarizePlanReport(report).CreatedDatabaseCleanup != want {
			t.Fatalf("cleanup policy/error missing: %+v", report)
		}
	}
}

func feedbackReportFixture(t *testing.T) (querygen.QueryCodegenConfig, string, planReportOptions) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "schema.sql"), []byte("CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY (Id)"), 0600); err != nil {
		t.Fatal(err)
	}
	config := querygen.QueryCodegenConfig{Schemas: []querygen.QueryCodegenSchema{{Name: "good", Dialect: "spanner", DDL: "schema.sql"}, {Name: "bad", Dialect: "spanner", DDL: "schema.sql"}}}
	return config, dir, planReportOptions{Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan}
}

func TestPlanReportCollectorContinuesAfterCatalogAndQueryFailures(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	plan := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{
		{Name: "Bad1", Catalog: "bad", Kind: "sql", SQL: "SELECT 1"},
		{Name: "Static", Catalog: "good", Kind: "sql", PlanningError: "invalid LIMIT parameter"},
		{Name: "BadQuery", Catalog: "good", Kind: "sql", SQL: "bad_query"},
		{Name: "NoPlan", Catalog: "good", Kind: "sql", SQL: "no_plan"},
		{Name: "Good", Catalog: "good", Kind: "sql", SQL: "SELECT Id FROM T"},
		{Name: "Remove", Catalog: "good", Kind: "write", ReportScope: "write", Result: "row_count", SQL: "DELETE FROM T WHERE Id=1"},
		{Name: "Bad2", Catalog: "bad", Kind: "sql", SQL: "SELECT 2"},
	}}
	opened := map[string]int{}
	analyzer := &feedbackPlanAnalyzer{}
	open := func(_ context.Context, _ spanemuboost.RuntimeHandle, schema querygen.QueryCodegenSchema, _ string, _ *spanalyzer.ProtoDescriptorSet, _ planReportOptimizer) (planReportAnalyzer, error) {
		opened[schema.Name]++
		if schema.Name == "bad" {
			return nil, errors.New("DDL rejected")
		}
		return analyzer, nil
	}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, plan, dir, opts, nil, open)
	if err != nil || report.TargetSummary.Planned != 2 || report.TargetSummary.Errors != 5 || len(report.Queries) != 7 || opened["bad"] != 1 || opened["good"] != 1 || !analyzer.closed {
		t.Fatalf("collector = %#v, opened %v, err %v", report, opened, err)
	}
	if report.Queries[5].TargetID != "write/Remove" || !slices.Equal(analyzer.dml, []bool{false, false, false, true}) {
		t.Fatalf("DML target = %#v, routing %v", report.Queries[5], analyzer.dml)
	}
	if len(report.Queries[3].NormalizedOperators) != 0 || len(report.Queries[3].AccessPaths) != 0 {
		t.Fatal("failed render leaked successful normalization fields")
	}
	if err := validatePlanReportInvariants(report); err != nil {
		t.Fatal(err)
	}
}

func TestPlanReportCollectorAcquiresEachOptionalShape(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	query := querygen.QueryCodegenPlanQuery{Name: "List", Catalog: "good", Kind: "sql", SQL: "SELECT Id FROM T WHERE Id=@id", Params: []querygen.QueryCodegenParam{{Name: "id", Type: "INT64", Optional: "omit_when_null"}}, Variants: []querygen.QueryCodegenPlanQueryVariant{
		{Label: "(none)", SQL: "SELECT Id FROM T", AbsentParams: []string{"id"}},
		{Label: "id", SQL: "SELECT Id FROM T WHERE Id=@id", PresentParams: []string{"id"}},
	}}
	analyzer := &feedbackPlanAnalyzer{}
	open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
		return analyzer, nil
	}
	report, err := buildPlanReportWithAnalyzer(t.Context(), config, &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{query}}, dir, opts, nil, open)
	if err != nil || len(report.Queries) != 2 || report.TargetSummary.Planned != 2 || len(analyzer.statements[0].Params) != 0 || len(analyzer.statements[1].Params) != 1 {
		t.Fatalf("variants = %#v, %v", report, err)
	}
	if report.Queries[0].TargetID == report.Queries[1].TargetID || report.Queries[1].TargetID != "query/List" || report.Queries[0].Variant.Label != "(none)" {
		t.Fatalf("variant identities = %#v", report.Queries)
	}
	var md strings.Builder
	if err := writePlanReport(&md, "markdown", report); err != nil {
		t.Fatal(err)
	}
	for _, heading := range []string{"## List [variant 1] (none)\n", "## List [variant 2] id\n"} {
		if strings.Count(md.String(), heading) != 1 {
			t.Errorf("missing unique heading %q", heading)
		}
	}
	for _, render := range []bool{false, true} {
		if render {
			report.includeRenderedTrees()
		}
		var out strings.Builder
		if err := writePlanReport(&out, "json", report); err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Queries []struct {
				Plan  string `json:"plan"`
				Tree  string `json:"rendered_tree"`
				Label string `json:"variant_label"`
			}
		}
		if err := json.Unmarshal([]byte(out.String()), &doc); err != nil || len(doc.Queries) != 2 {
			t.Fatalf("json: %v", err)
		}
		for i, q := range doc.Queries {
			if q.Plan == "" || render && (q.Label != report.Queries[i].Variant.Label || q.Tree != q.Plan) ||
				!render && (q.Tree != "" || q.Label != "") {
				t.Errorf("render=%t query %d: %+v", render, i, q)
			}
		}
	}

}

func TestCapturedPlanAccessPathKeepsSeekAndResidualColumns(t *testing.T) {
	plan, _, _ := loadPlanReportOperatorFixture(t, "managed_ai_if_scalar_filter_control")
	paths := plancontract.NormalizeAccessPaths(plan, nil)
	if len(paths) != 1 || paths[0].ScanTarget != "Songs" || !slices.Equal(paths[0].SeekColumns, []string{"SingerId"}) || !slices.Equal(paths[0].ResidualColumns, []string{"SongName"}) || !paths[0].HasSeekCondition || paths[0].RangeSeekableKeySize != nil {
		t.Fatalf("captured access paths = %#v", paths)
	}
}

func TestStructuredPlanParametersPreserveTypeAndValue(t *testing.T) {
	values, err := planReportParamValues(nil, []querygen.QueryCodegenParam{{Name: "items", Type: "ARRAY<STRUCT<id INT64, nested STRUCT<label STRING, tags ARRAY<STRING>>>>"}})
	if err != nil {
		t.Fatal(err)
	}
	value, ok := values["items"].(spanner.GenericColumnValue)
	if !ok || value.Type.GetCode() != spannerpb.TypeCode_ARRAY || value.Type.GetArrayElementType().GetStructType().GetFields()[0].GetName() != "id" {
		t.Fatalf("typed value = %#v", values)
	}
	want, err := structpb.NewValue([]interface{}{[]interface{}{"1", []interface{}{"value", []interface{}{"value"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(value.Value, want) {
		t.Fatalf("nested typed parameter = %v, want %v", value.Value, want)
	}
	simple, err := planReportParamValues(nil, []querygen.QueryCodegenParam{{Name: "items", Type: "ARRAY<STRUCT<id INT64>>"}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded []*struct {
		Id int64 `spanner:"id"`
	}
	if err := simple["items"].(spanner.GenericColumnValue).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || decoded[0].Id != 1 {
		t.Fatalf("decoded = %#v", decoded)
	}

}

func TestSeekabilityRenderingLeavesOriginalPlanUntouched(t *testing.T) {
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Filter Scan", Metadata: mustStructPB(t, map[string]interface{}{"seekable_key_size": "1"}), ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}}},
		{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan", Metadata: mustStructPB(t, map[string]interface{}{"scan_type": "TableScan", "scan_target": "T"})},
	}}
	before := proto.Clone(plan)
	paths := planReportAccessPaths(plan, []plancontract.ScanTarget{{Name: "T", Kind: "table", BaseTable: "T", KeyColumns: []string{"Id", "SubId"}}})
	text, err := renderPlanReportTree(plan, paths, planReportOptions{AnnotateSeekability: true, Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan})
	if err != nil || !strings.Contains(text, "1/2") || !proto.Equal(before, plan) {
		t.Fatalf("rendered %q, error %v, mutated %t", text, err, !proto.Equal(before, plan))
	}
}

func TestPlanReportPreservesUnresolvedConditionReferences(t *testing.T) {
	scalar := func(index int32, kind, description string, children ...int32) *spannerpb.PlanNode {
		n := &spannerpb.PlanNode{
			Index: index, Kind: spannerpb.PlanNode_SCALAR, DisplayName: kind,
			ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: description},
		}
		for _, child := range children {
			n.ChildLinks = append(n.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: child})
		}
		return n
	}
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Cross Apply",
			ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 12}, {ChildIndex: 14, Type: "Map"}}},
		{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan",
			Metadata: mustStructPB(t, map[string]interface{}{"scan_type": "TableScan", "scan_target": "Items"}),
			ChildLinks: []*spannerpb.PlanNode_ChildLink{
				{ChildIndex: 2, Variable: "Shard"}, {ChildIndex: 3, Variable: "Code_1"}, {ChildIndex: 5, Type: "Seek Condition"},
			}},
		scalar(2, "Reference", "Shard"),
		scalar(3, "Reference", "Code"),
		scalar(4, "Function", "($Code_1 = $batched_Code')", 6, 7),
		scalar(5, "Function", "($Shard = @shard) AND ($batched_Code' != '$literal')", 8, 9, 7, 10, 11),
		scalar(6, "Reference", "$Code_1"),
		scalar(7, "Reference", "$batched_Code'"),
		scalar(8, "Reference", "$Shard"),
		scalar(9, "Parameter", "@shard"),
		scalar(10, "Constant", "'$literal'"),
		scalar(11, "Reference", "$batched_Code'"),
		{Index: 12, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Compute",
			ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 13, Variable: "batched_Code'"}}},
		scalar(13, "Constant", "'BC'"),
		{Index: 14, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Filter Scan",
			Metadata:   mustStructPB(t, map[string]interface{}{"seekable_key_size": "2"}),
			ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}, {ChildIndex: 4, Type: "Residual Condition"}}},
	}}
	before := proto.Clone(plan)
	paths := planReportAccessPaths(plan, []plancontract.ScanTarget{{
		Name: "Items", Kind: "table", KeyColumns: []string{"Shard", "ItemId"},
	}})
	path := paths[0]
	want := []planReportReferenceCandidate{{Reference: "$batched_Code'", OperatorIndex: 12, Operator: "Compute", ChildIndex: 13}}
	if !slices.Equal(path.SeekConditions[0].ReferenceCandidates, want) || !slices.Equal(path.ResidualConditions[0].ReferenceCandidates, want) {
		t.Fatalf("reference candidates = %+v / %+v", path.SeekConditions[0].ReferenceCandidates, path.ResidualConditions[0].ReferenceCandidates)
	}
	if !slices.Equal(path.SeekColumns, []string{"Shard"}) || !slices.Equal(path.ResidualColumns, []string{"Code"}) ||
		!slices.Equal(path.SeekConditions[0].UnresolvedReferences, []string{"$batched_Code'"}) ||
		!slices.Equal(path.ResidualConditions[0].UnresolvedReferences, []string{"$batched_Code'"}) {
		t.Fatalf("access path = %+v", path)
	}
	report := planReport{Queries: []planReportQuery{{Name: "BatchVariable", Status: "ok", AccessPaths: paths}}}
	for _, payload := range []interface{}{report, summarizePlanReport(report)} {
		for _, encode := range []func(interface{}) ([]byte, error){json.Marshal, yaml.Marshal} {
			data, err := encode(payload)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Queries []struct {
					AccessPaths []planReportAccessPath `yaml:"access_paths"`
				} `yaml:"queries"`
			}
			if err := yaml.Unmarshal(data, &decoded); err != nil {
				t.Fatalf("decode report: %v\n%s", err, data)
			}
			got := decoded.Queries[0].AccessPaths[0]
			if !slices.Equal(got.SeekConditions[0].UnresolvedReferences, path.SeekConditions[0].UnresolvedReferences) ||
				!slices.Equal(got.SeekConditions[0].ReferenceCandidates, want) ||
				!slices.Equal(got.ResidualConditions[0].Columns, []string{"Code"}) ||
				got.TimestampConditions == nil || got.SearchConditions == nil {
				t.Fatalf("encoded report lost condition evidence: %s", data)
			}
		}
	}
	contract, err := json.Marshal(planContractReport(report))
	if err != nil || strings.Contains(string(contract), "unresolved_references") || strings.Contains(string(contract), "reference_candidates") ||
		!strings.Contains(string(contract), "seek_conditions") {
		t.Fatalf("contract projection = %s, error = %v", contract, err)
	}
	rendered, err := renderPlanReportTree(plan, paths, planReportOptions{
		AnnotateSeekability: true, Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan,
	})
	if err != nil || !strings.Contains(rendered, "2/2") || !proto.Equal(plan, before) {
		t.Fatalf("width display = %q, error = %v, raw plan unchanged = %t", rendered, err, proto.Equal(plan, before))
	}

	for _, tc := range []struct {
		name           string
		edit           func(*spannerpb.QueryPlan)
		wantCandidates []planReportReferenceCandidate
	}{
		{"reordered nodes", func(plan *spannerpb.QueryPlan) {
			slices.Reverse(plan.PlanNodes)
		}, want},
		{"duplicate output name", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[14].ChildLinks = append(plan.PlanNodes[14].ChildLinks,
				&spannerpb.PlanNode_ChildLink{ChildIndex: 13, Variable: "batched_Code'"})
		}, nil},
		{"different suffix", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[12].ChildLinks[0].Variable = "batched_Code"
		}, nil},
		{"structure field only", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[12].ChildLinks[0].Variable = "batched_Code'.Field"
		}, nil},
		{"missing child", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[12].ChildLinks[0].ChildIndex = 99
		}, nil},
		{"named subquery in condition", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[5].ShortRepresentation.Subqueries = map[string]int32{"batched_Code'": 13}
		}, nil},
		{"named subquery outside condition", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[4].ShortRepresentation.Subqueries = map[string]int32{"batched_Code'": 13}
		}, want},
		{"nested subquery reuses reference", func(plan *spannerpb.QueryPlan) {
			plan.PlanNodes[5].ChildLinks = append(plan.PlanNodes[5].ChildLinks,
				&spannerpb.PlanNode_ChildLink{ChildIndex: 15})
			plan.PlanNodes = append(plan.PlanNodes, scalar(15, "Scalar Subquery", "$sv_1", 12, 7))
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := proto.CloneOf(plan)
			tc.edit(changed)
			seek := planReportAccessPaths(changed, nil)[0].SeekConditions[0]
			if !slices.Equal(seek.ReferenceCandidates, tc.wantCandidates) ||
				!slices.Equal(seek.UnresolvedReferences, []string{"$batched_Code'"}) ||
				!slices.Equal(seek.Columns, []string{"Shard"}) {
				t.Fatalf("seek condition = %+v", seek)
			}
		})
	}
}

func TestPlanReportRejectsUnsupportedProtoParameters(t *testing.T) {
	_, err := planReportParamValue(nil, &spanalyzer.TypeSpec{Code: spannerpb.TypeCode_PROTO, ProtoTypeFQN: "example.Message"})
	if err == nil {
		t.Fatal("unsupported PROTO parameter must fail explicitly")
	}
}

type seekabilityPlanAnalyzer struct {
	plan *spannerpb.QueryPlan
}

func (a seekabilityPlanAnalyzer) AnalyzePlan(context.Context, spanner.Statement, bool) (*spannerpb.QueryPlan, error) {
	return a.plan, nil
}

func (a seekabilityPlanAnalyzer) Close() error { return nil }

type seekabilityIndexObserver struct {
	seekabilityPlanAnalyzer
}

func (a seekabilityIndexObserver) ObserveIndexes(context.Context) ([]spanalyzer.MutationCountIndexObservation, error) {
	return []spanalyzer.MutationCountIndexObservation{
		{Name: "SingersByFirstLastName", Table: "Singers", Type: "INDEX", State: "READ_WRITE", Columns: []string{"FirstName", "LastName"}},
	}, nil
}

func TestPlanReportSeekabilityUsesEffectiveSecondaryKey(t *testing.T) {
	config, dir, opts := feedbackReportFixture(t)
	ddl := `CREATE TABLE Singers (SingerId INT64 NOT NULL, FirstName STRING(64), LastName STRING(64)) PRIMARY KEY (SingerId);
CREATE INDEX SingersByFirstLastName ON Singers (FirstName, LastName);`
	if err := os.WriteFile(filepath.Join(dir, "schema.sql"), []byte(ddl), 0600); err != nil {
		t.Fatal(err)
	}
	opts.AnnotateSeekability = true
	model := &querygen.QueryCodegenPlan{Queries: []querygen.QueryCodegenPlanQuery{
		{Name: "Range", Catalog: "good", Kind: "sql", SQL: "SELECT SingerId FROM Singers@{FORCE_INDEX=SingersByFirstLastName, SEEKABLE_KEY_SIZE=3} WHERE SingerId BETWEEN 2 AND 5"},
	}}
	plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
		{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Filter Scan",
			Metadata:   mustStructPB(t, map[string]interface{}{"seekable_key_size": "3"}),
			ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}}},
		{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan",
			Metadata:   mustStructPB(t, map[string]interface{}{"scan_type": "IndexScan", "scan_target": "SingersByFirstLastName"}),
			ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 2, Type: "Seek Condition"}}},
		{Index: 2, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Function",
			ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: "($SingerId >= 2 AND $SingerId <= 5)"}},
	}}
	before := proto.Clone(plan)
	analyzer := seekabilityPlanAnalyzer{plan: plan}
	for _, tc := range []struct {
		origin   string
		analyzer planReportAnalyzer
	}{
		{origin: "ddl", analyzer: analyzer},
		{origin: "observed_snapshot", analyzer: seekabilityIndexObserver{analyzer}},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			open := func(context.Context, spanemuboost.RuntimeHandle, querygen.QueryCodegenSchema, string, *spanalyzer.ProtoDescriptorSet, planReportOptimizer) (planReportAnalyzer, error) {
				return tc.analyzer, nil
			}
			report, err := buildPlanReportWithAnalyzer(t.Context(), config, model, dir, opts, nil, open)
			if err != nil {
				t.Fatal(err)
			}
			q := report.Queries[0]
			if q.Status != "ok" || len(q.AccessPaths) != 1 || !strings.Contains(q.Plan, "3/3") || !strings.Contains(q.Plan, "Seek Condition") {
				t.Fatalf("seekability report = %#v", q)
			}
			path := q.AccessPaths[0]
			if path.IndexOrigin != tc.origin || path.DeclaredKeyCount == nil || *path.DeclaredKeyCount != 2 ||
				!slices.Equal(path.KeyColumns, []string{"FirstName", "LastName"}) ||
				path.EffectiveKeyCount == nil || *path.EffectiveKeyCount != 3 ||
				!slices.Equal(path.EffectiveKeyColumns, []string{"FirstName", "LastName", "SingerId"}) ||
				path.SeekableKeySize != "3" || !path.HasSeekCondition || !proto.Equal(before, plan) {
				t.Fatalf("access path = %#v", path)
			}
			if got := planContractReport(report).Queries[0].AccessPaths[0]; !slices.Equal(got.KeyColumns, path.KeyColumns) || got.SeekableKeySize != "3" {
				t.Fatalf("contract path = %#v", got)
			}
			for _, encode := range []func(interface{}) ([]byte, error){json.Marshal, yaml.Marshal} {
				for _, payload := range []interface{}{q, summarizePlanReport(report).Queries[0]} {
					data, err := encode(payload)
					if err != nil || !strings.Contains(string(data), "effective_key_count") ||
						!strings.Contains(string(data), "effective_key_columns") || !strings.Contains(string(data), "SingerId") ||
						!strings.Contains(string(data), "declared_key_count") || strings.Contains(string(data), "accesspath:") {
						t.Fatalf("serialized access path = %s, %v", data, err)
					}
				}
			}
		})
	}
}

func TestPlanReportEffectiveKeyUsesOnlyUnambiguousRegularIndexFacts(t *testing.T) {
	managed := true
	index := plancontract.AccessPath{ScanTargetKind: "secondary_index", BaseTable: "app.Events", KeyColumns: []string{"Region", "Sequence"}}
	declared := int64(len(index.KeyColumns))
	index.DeclaredKeyCount = &declared
	primaryKeys := map[string][]string{"app.events": {"sequence", "EventId"}}
	if got := planReportEffectiveKey(index, primaryKeys); !slices.Equal(got, []string{"Region", "Sequence", "EventId"}) {
		t.Fatalf("effective key = %v", got)
	}
	if got := planReportEffectiveKey(index, nil); got != nil {
		t.Fatalf("unresolved base key = %v", got)
	}
	index.Managed = &managed
	if got := planReportEffectiveKey(index, primaryKeys); got != nil {
		t.Fatalf("managed index has an inferred key: %v", got)
	}
}

func TestPlanReportSeekabilityPreservesZeroAndSplitRangeOwnership(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		seek bool
		full bool
	}{
		{name: "zero with residual and split range", raw: "0", full: true},
		{name: "zero with seek", raw: "0", seek: true},
		{name: "metadata absent", full: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := &spannerpb.PlanNode{Index: 1, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Filter Scan", ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 2}}}
			scan := &spannerpb.PlanNode{Index: 2, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Scan",
				Metadata: mustStructPB(t, map[string]interface{}{"scan_type": "TableScan", "scan_target": "T", "Full scan": tc.full})}
			root := &spannerpb.PlanNode{Index: 0, Kind: spannerpb.PlanNode_RELATIONAL, DisplayName: "Distributed Union", ChildLinks: []*spannerpb.PlanNode_ChildLink{{ChildIndex: 1}, {ChildIndex: 3, Type: "Split Range"}}}
			if tc.raw != "" {
				filter.Metadata = mustStructPB(t, map[string]interface{}{"seekable_key_size": tc.raw})
			}
			if tc.seek {
				scan.ChildLinks = append(scan.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 4, Type: "Seek Condition"})
			} else {
				filter.ChildLinks = append(filter.ChildLinks, &spannerpb.PlanNode_ChildLink{ChildIndex: 4, Type: "Residual Condition"})
			}
			plan := &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
				root, filter, scan,
				{Index: 3, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Function", ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: "$Id >= 1"}},
				{Index: 4, Kind: spannerpb.PlanNode_SCALAR, DisplayName: "Function", ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: "$Id = 2"}},
			}}
			paths := planReportAccessPaths(plan, []plancontract.ScanTarget{{Name: "T", Kind: "table", KeyColumns: []string{"Id"}}})
			path := paths[0]
			if path.SeekableKeySize != tc.raw || path.RangeSeekableKeySize != nil || path.HasSeekCondition != tc.seek ||
				path.HasResidualCondition == tc.seek || path.FullScan != tc.full {
				t.Fatalf("scan conditions and metadata = %#v", path)
			}
			got, err := renderPlanReportTree(plan, paths, planReportOptions{AnnotateSeekability: true, Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan})
			if err != nil || !strings.Contains(got, "Split Range: $Id >= 1") || strings.Contains(got, "0/1") ||
				strings.Contains(got, "seekable_key_size: 0") != (tc.raw != "") {
				t.Fatalf("rendered = %s, %v", got, err)
			}
			split := func(edge planReportOperatorEdge) bool {
				return edge.Type == "Split Range" && edge.ParentIndex == 0 && edge.ChildIndex == 3 && edge.Expression == "$Id >= 1"
			}
			if !slices.ContainsFunc(planReportOperatorEdges(plan), split) {
				t.Fatal("Split Range is missing from its distribution operator")
			}
		})
	}
}
