package querycli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/plancontract"
)

// The scan readings reuse the plan-report classifier, joined by node index.
func TestProfileScanAccessFromPlan(t *testing.T) {
	plan := loadPlanReportPrimaryKeyFixture(t)
	const sql = "SELECT Payload FROM Records@{FORCE_INDEX=RecordsByTag} WHERE Tag=@tag"
	targets := append(slices.Clone(scanRelationshipTargets), plancontract.ScanTarget{
		Name: "OwnersByTag", Kind: "secondary_index", BaseTable: "Owners", KeyColumns: []string{"Tag"},
	})
	profile := func(targets []plancontract.ScanTarget) profileMetrics {
		p := &loadedProfile{Decoded: &profilecheck.Decoded{
			Capture: profilecheck.Capture{SQL: sql},
			Result:  spannerpb.ResultSet{Stats: &spannerpb.ResultSetStats{QueryPlan: plan}},
		}, scanTargets: targets,
		}
		return p.metrics()
	}
	scan := func(m profileMetrics, index int32) profileScanMetrics {
		t.Helper()
		i := slices.IndexFunc(m.Scans, func(s profileScanMetrics) bool { return s.Index == index })
		if i < 0 {
			t.Fatalf("scan %d missing from %+v", index, m.Scans)
		}
		return m.Scans[i]
	}
	want := planReportPrimaryKeyFixturePath(t, plan, targets)
	withSchema := profile(targets)
	base := scan(withSchema, 31)
	if base.Access == nil || base.Access.RelationshipHint != "index_back_join_candidate" || base.Access.SourceIndexScan == nil ||
		*base.Access.SourceIndexScan != *want.SourceIndexScan || base.Access.FullScan != want.FullScan {
		t.Fatalf("base scan access = %+v, want plan-report path %+v", base.Access, want)
	}
	if (base.Access.LeadingEqualityPrefix == nil) != (want.LeadingEqualityPrefix == nil) ||
		want.LeadingEqualityPrefix != nil && *base.Access.LeadingEqualityPrefix != *want.LeadingEqualityPrefix {
		t.Fatalf("leading_equality_prefix = %v, want %v", base.Access.LeadingEqualityPrefix, want.LeadingEqualityPrefix)
	}
	// Counters were absent from this PLAN-only fixture and stay null.
	if base.ScannedRows != nil || base.SeekCount != nil {
		t.Fatalf("counters = %v / %v, want null", base.ScannedRows, base.SeekCount)
	}

	// Without declared keys the prefix is unknown, so it is omitted rather
	// than reported as zero.
	for _, s := range profile(nil).Scans {
		if s.Access == nil {
			t.Fatalf("scan %d has no access reading", s.Index)
		}
		if s.Access.LeadingEqualityPrefix != nil {
			t.Fatalf("scan %d leading_equality_prefix = %d without schema", s.Index, *s.Access.LeadingEqualityPrefix)
		}
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"full_scan":`) || strings.Contains(string(data), "leading_equality_prefix") ||
			!strings.Contains(string(data), `"scanned_rows":null`) {
			t.Fatalf("scan JSON = %s", data)
		}
	}
}

// A captured PROFILE fixture gains the reading without changing its counters.
func TestProfileScanAccessOnCapturedProfile(t *testing.T) {
	p, err := loadProfile("../../spanner-query-gen/testdata/profile_compare/omni_select_base_r4lts3.json")
	if err != nil {
		t.Fatal(err)
	}
	m := p.metrics()
	if len(m.Scans) != 1 || m.Scans[0].Access == nil || m.Scans[0].Access.FullScan || m.Scans[0].ScannedRows == nil {
		t.Fatalf("scans = %+v", m.Scans)
	}
	p.scanTargets = []plancontract.ScanTarget{
		{Name: "Logs", Kind: "table", BaseTable: "Logs", KeyColumns: []string{"Shard", "Id"}},
		{Name: "LogsByNote", Kind: "secondary_index", BaseTable: "Logs", KeyColumns: []string{"Note"}},
	}
	got := p.metrics().Scans[0].Access
	if got.LeadingEqualityPrefix == nil || *got.LeadingEqualityPrefix != 1 {
		t.Fatalf("leading_equality_prefix with declared keys = %v, want 1", got.LeadingEqualityPrefix)
	}
}

func TestProfileDDLScanTargets(t *testing.T) {
	targets := profileDDLScanTargets([]string{
		"CREATE TABLE Logs (Shard INT64 NOT NULL, Id INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Shard, Id)",
		"CREATE INDEX LogsByNote ON Logs(Note)",
	})
	names := map[string]bool{}
	for _, target := range targets {
		names[target.Name] = true
	}
	if !names["Logs"] || !names["LogsByNote"] {
		t.Fatalf("targets %+v", targets)
	}
	// Unparseable DDL leaves the prefix unknown instead of failing capture.
	if got := profileDDLScanTargets([]string{"CREATE TABLE ("}); got != nil {
		t.Fatalf("invalid DDL targets %+v", got)
	}
}
