package spanalyzer

import (
	"strings"
	"testing"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	googlesql "github.com/goccy/go-googlesql"
)

func TestSpannerFunctionFallbacksStillNeeded(t *testing.T) {
	analyzer, err := NewAnalyzerFromDDL("schema.sql", "")
	if err != nil {
		t.Fatal(err)
	}
	base, opts, err := newGoogleSQLAnalyzerObjects("spanner", analyzer.googleSQL.TypeFactory, defaultAnalyzerConfig())
	if err != nil {
		t.Fatal(err)
	}
	// A qualified built-in like NET.HOST can be resolved in a child
	// catalog without appearing in the root FunctionNames list. Probe
	// resolution directly before any Spanner catalogs are installed.
	check := func(sql string) error {
		_, err := googlesql.AnalyzeStatement(sql, opts, base, analyzer.googleSQL.TypeFactory)
		return err
	}
	if err := check("SELECT NET.HOST('https://example.org')"); err != nil {
		t.Fatalf("qualified built-in control failed: %v", err)
	}
	const name = "SPANNER_SYS.DISTRIBUTION_AGG"
	if err := check("SELECT " + name + "(CAST(NULL AS STRING))"); err == nil || !strings.Contains(strings.ToUpper(err.Error()), "FUNCTION NOT FOUND: "+name) {
		t.Errorf("recheck %s registration against the bare GoogleSQL frontend, got %v", name, err)
	}
}

func TestAnalyzerSpannerSysDistributionAggFallback(t *testing.T) {
	analyzer, err := NewAnalyzerFromDDL("schema.sql", "")
	if err != nil {
		t.Fatal(err)
	}
	row, err := analyzer.RowTypeForStatement(`
SELECT d.COUNT AS samples, encoded,
       SPANNER_SYS.DISTRIBUTION_PERCENTILE(d, 99.0) AS struct_p99,
       SPANNER_SYS.DISTRIBUTION_PERCENTILE(encoded, 99.0) AS json_p99
FROM (
  SELECT
    SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION[SAFE_OFFSET(0)]) AS d,
    SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION_JSON_STRING) AS encoded
  FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE
)`)
	if err != nil {
		t.Fatal(err)
	}
	assertField(t, row.Fields[0], "samples", spannerpb.TypeCode_INT64)
	assertField(t, row.Fields[1], "encoded", spannerpb.TypeCode_STRING)
	assertField(t, row.Fields[2], "struct_p99", spannerpb.TypeCode_FLOAT64)
	assertField(t, row.Fields[3], "json_p99", spannerpb.TypeCode_FLOAT64)
	_, err = analyzer.RowTypeForStatement(`
SELECT SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION)
FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE`)
	if err == nil || !strings.Contains(err.Error(), "No matching signature for aggregate function") {
		t.Fatalf("got %v, want aggregate signature mismatch for ARRAY input", err)
	}
}

func TestAnalyzerDistributionAggGrouping(t *testing.T) {
	a, err := NewAnalyzerFromDDL("audit.sql", "")
	if err != nil {
		t.Fatal(err)
	}
	const sql = "SELECT TEXT_FINGERPRINT, SPANNER_SYS.DISTRIBUTION_AGG(LATENCY_DISTRIBUTION_JSON_STRING) AS d FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE"
	row, err := a.RowTypeForStatement(sql + " GROUP BY TEXT_FINGERPRINT")
	if err != nil {
		t.Fatal(err)
	}
	assertField(t, row.Fields[1], "d", spannerpb.TypeCode_STRING)
	if _, err := a.RowTypeForStatement(sql); err == nil || !strings.Contains(strings.ToLower(err.Error()), "group") {
		t.Fatalf("ungrouped column should require grouping, got %v", err)
	}
}
