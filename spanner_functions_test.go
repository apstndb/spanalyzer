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
	base, _, err := newGoogleSQLAnalyzerObjects("spanner", analyzer.googleSQL.TypeFactory, defaultAnalyzerConfig())
	if err != nil {
		t.Fatal(err)
	}
	const name = "SPANNER_SYS.DISTRIBUTION_AGG"
	found, err := catalogHasFunction(base, name)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Errorf("GoogleSQL now registers %s. Check its overloads before keeping the fallback.", name)
	}

	// A pre-existing built-in retains its overloads and return type.
	stringType, err := analyzer.googleSQL.TypeFactory.GetString()
	if err != nil {
		t.Fatal(err)
	}
	if err := analyzer.googleSQL.addSpannerFunctionFallback([]string{"LENGTH"}, googlesql.FunctionEnums_ModeScalar,
		spannerFunctionOverload{result: stringType, args: functionArgs(stringType)}); err != nil {
		t.Fatal(err)
	}
	row, err := analyzer.RowTypeForStatement("SELECT LENGTH('x') AS n")
	if err != nil {
		t.Fatal(err)
	}
	assertField(t, row.Fields[0], "n", spannerpb.TypeCode_INT64)
}

func TestAnalyzerSpannerSysDistributionAggFallback(t *testing.T) {
	analyzer, err := NewAnalyzerFromDDL("schema.sql", "")
	if err != nil {
		t.Fatal(err)
	}
	row, err := analyzer.RowTypeForStatement(`
SELECT d.COUNT AS samples, encoded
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
