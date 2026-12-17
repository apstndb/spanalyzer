//go:build integration && omni

package querycli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"github.com/apstndb/spanemuboost"
	"github.com/apstndb/spannerplan/plantree/reference"
	"google.golang.org/api/iterator"
)

// TestIntegrationPlanComparisonWorkloadsOnOmni plans planCompareFixture under
// the base DDL, the same DDL and a covering index on one attached runtime,
// then runs --index-compare-file over both of its targets. Every database the
// commands create must be gone afterwards.
func TestIntegrationPlanComparisonWorkloadsOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	attached, err := spanemuboost.NewAttachedRuntime(spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = attached.Close() })
	databases := func() []string {
		var names []string
		it := seed.DatabaseClient.ListDatabases(t.Context(), &databasepb.ListDatabasesRequest{Parent: "projects/" + seed.ProjectID + "/instances/" + seed.InstanceID})
		for {
			db, err := it.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, db.GetName())
		}
		slices.Sort(names)
		return names
	}
	before := databases()
	deps := planReportRuntimeDeps{
		InspectOmniEndpoint: func() (bool, error) { return true, nil },
		NewAttachedRuntime:  func() (spanemuboost.RuntimeHandle, error) { return attached, nil },
	}
	reportOpts := planReportOptions{
		Backend: "omni", Format: reference.FormatCurrent, RenderMode: reference.RenderModePlan, DropCreatedDatabases: true,
		Optimizer: planReportOptimizerEnvironment{Version: "9"},
	}

	dir, configPath := planCompareFixture(t)
	config, err := readConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	covering := planCompareBaseDDL + "\nCREATE INDEX SamplesBySeq ON Samples(Seq) STORING (Payload);"
	writeTestFile(t, filepath.Join(dir, "covering.sql"), covering)
	for _, tc := range []struct {
		name, candidate, want string
		baseline, indexed     string
	}{
		{"same", "base.sql", planCompareSamePlan, "Samples", "Samples"},
		{"covering", "covering.sql", planCompareDifferentPlan, "Samples", "SamplesBySeq"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := planCompareOptions{Catalog: "app", BaselineDDL: filepath.Join(dir, "base.sql"), CandidateDDL: filepath.Join(dir, tc.candidate), Report: reportOpts}
			sides, err := preparePlanCompareSides(config, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			report, err := runPlanCompareSides(t.Context(), sides, opts, deps, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := planCompareCleanupErrors(sides); err != nil {
				t.Fatal(err)
			}
			if dir := os.Getenv("SPANALYZER_PLAN_COMPARE_EVIDENCE"); dir != "" {
				data, err := marshalIndentedJSON(report)
				if err != nil {
					t.Fatal(err)
				}
				writeTestFile(t, filepath.Join(dir, "plan-compare-"+tc.name+".json"), string(data))
			}
			query := report.Targets[0]
			if query.TargetID != "query/Payload" || query.Status != tc.want ||
				query.Baseline.SQLSHA256 != query.Candidate.SQLSHA256 || query.Baseline.BindingsSHA256 != query.Candidate.BindingsSHA256 ||
				len(query.Baseline.Scans) != 1 || query.Baseline.Scans[0].ScanTarget != tc.baseline ||
				!slices.ContainsFunc(query.Candidate.Scans, func(s planCompareScan) bool { return s.ScanTarget == tc.indexed }) {
				t.Fatalf("query target %+v / %+v / %+v", query, query.Baseline, query.Candidate)
			}
			if report.Optimizer.Requested.Version != "9" || report.BackendIdentity.Kind != "omni" {
				t.Fatalf("receipts %+v %+v", report.Optimizer, report.BackendIdentity)
			}
			for _, target := range report.Targets {
				t.Logf("%s %s: baseline %s %v, candidate %s %v", target.TargetID, target.Status,
					target.Baseline.OperatorTreeSHA256, target.Baseline.Scans, target.Candidate.OperatorTreeSHA256, target.Candidate.Scans)
			}
		})
	}

	t.Run("index file", func(t *testing.T) {
		writeTestFile(t, filepath.Join(dir, "base.sql"), covering)
		plan := querygen.BuildQueryCodegenReportPlan(config, dir)
		groups, err := prepareIndexComparisons(config, plan, dir, []indexCompareSelector{{Target: "Payload"}, {Target: "write/Relabel"}})
		if err != nil {
			t.Fatal(err)
		}
		report, err := buildPlanReportWithRuntime(t.Context(), config, plan, dir, reportOpts, attached)
		if err != nil {
			t.Fatal(err)
		}
		statuses := map[string]string{}
		for _, query := range report.Queries {
			statuses[query.TargetID] = query.Status
			var scans []string
			for _, path := range query.AccessPaths {
				scans = append(scans, path.ScanTarget)
			}
			t.Logf("%s %s %s %v", query.TargetID, query.Variant.Label, query.Status, scans)
		}
		for _, group := range groups {
			if len(group.VariantTargetIDs) != 3 {
				t.Fatalf("group %+v", group)
			}
			for _, id := range group.VariantTargetIDs {
				if statuses[id] != "ok" {
					t.Errorf("%s: %q", id, statuses[id])
				}
			}
		}
	})

	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}
