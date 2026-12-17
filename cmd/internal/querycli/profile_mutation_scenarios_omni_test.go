//go:build integration && omni

package querycli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/api/iterator"
)

const profileMutationOmniBaseDDL = `CREATE TABLE Parent (Id INT64 NOT NULL, Name STRING(MAX), Tag STRING(MAX), Note STRING(MAX)) PRIMARY KEY (Id);
CREATE TABLE Child (Id INT64 NOT NULL, Seq INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id, Seq), INTERLEAVE IN PARENT Parent ON DELETE CASCADE;
`

// TestIntegrationProfileMutationMatrixOnOmni measures INSERT, UPDATE and
// DELETE PROFILE pairs and typed Mutation API scenarios against four
// candidate schemas: a STORING index with one and with two stored columns, a
// global index on the interleaved child, and an enforced foreign key. Every
// database the run creates must be gone afterwards.
func TestIntegrationProfileMutationMatrixOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	seed := spanemuboost.SetupClients(t, runtime, spanemuboost.EnableDatabaseAutoConfigOnly(), spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown())
	endpoint := spanemuboost.Endpoint{Backend: spanemuboost.BackendOmni, URI: seed.URI(), ProjectID: seed.ProjectID, InstanceID: seed.InstanceID}
	t.Setenv("SPANNER_EMULATOR_HOST", "")
	databases := func() []string {
		var names []string
		it := seed.DatabaseClient.ListDatabases(t.Context(), &databasepb.ListDatabasesRequest{Parent: seed.InstancePath()})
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
	deps := defaultProfileSeededDeps()
	deps.Runtime.NewColdStartRuntime = func(string) (spanemuboost.RuntimeHandle, error) {
		return spanemuboost.NewAttachedRuntime(endpoint)
	}

	dir := t.TempDir()
	write := func(name string, value any) string {
		path := filepath.Join(dir, name)
		if s, ok := value.(string); ok {
			writeTestFile(t, path, s)
			return path
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, string(data))
		return path
	}
	const ref = "CREATE TABLE Ref (Id INT64 NOT NULL, ParentId INT64) PRIMARY KEY (Id);\n"
	const refFK = "CREATE TABLE Ref (Id INT64 NOT NULL, ParentId INT64, CONSTRAINT FkRefParent FOREIGN KEY (ParentId) REFERENCES Parent (Id)) PRIMARY KEY (Id);\n"
	baseline := write("baseline.sql", profileMutationOmniBaseDDL+ref)
	candidates := []string{
		write("storing-one.sql", profileMutationOmniBaseDDL+ref+"CREATE INDEX ParentByName ON Parent(Name) STORING (Tag);\n"),
		write("storing-two.sql", profileMutationOmniBaseDDL+ref+"CREATE INDEX ParentByName ON Parent(Name) STORING (Tag, Note);\n"),
		write("child-global.sql", profileMutationOmniBaseDDL+ref+"CREATE INDEX ChildByNote ON Child(Note);\n"),
		write("enforced-fk.sql", profileMutationOmniBaseDDL+refFK),
	}
	fixture := write("fixture.json", map[string]any{
		"version": "v1alpha1",
		"seed": []string{
			"INSERT INTO Parent (Id, Name, Tag, Note) SELECT n, CONCAT('name-', CAST(n AS STRING)), 'tag', 'note' FROM UNNEST(GENERATE_ARRAY(1, 10)) AS n",
			"INSERT INTO Child (Id, Seq, Note) SELECT p, s, CONCAT('c-', CAST(s AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 10)) AS p CROSS JOIN UNNEST(GENERATE_ARRAY(1, 3)) AS s",
			"INSERT INTO Ref (Id, ParentId) SELECT n, n FROM UNNEST(GENERATE_ARRAY(1, 5)) AS n",
		},
		"seed_check": map[string]any{"sql": "SELECT (SELECT COUNT(*) FROM Parent), (SELECT COUNT(*) FROM Child), (SELECT COUNT(*) FROM Ref)"},
	})
	pair := func(caseID, sql, param, typ, value string) map[string]any {
		return map[string]any{
			"case_id": caseID, "baseline_sql": sql, "candidate_sql": sql,
			"bindings": map[string]any{param: map[string]any{"type": map[string]string{"code": typ}, "value": value}},
		}
	}
	workload := write("workload.json", map[string]any{"version": "v1alpha1", "pairs": []any{
		pair("read-by-name", "SELECT Id, Tag FROM Parent WHERE Name = @name", "name", "STRING", "name-3"),
		pair("insert-parent", "INSERT INTO Parent (Id, Name, Tag, Note) VALUES (@id, 'new', 't', 'n')", "id", "INT64", "100"),
		pair("update-name", "UPDATE Parent SET Name = 'renamed' WHERE Id = @id", "id", "INT64", "2"),
		pair("delete-child-range", "DELETE FROM Child WHERE Id = @id AND Seq BETWEEN 1 AND 2", "id", "INT64", "3"),
	}})
	scenarios := write("scenarios.json", `{"version":"v1alpha1","scenarios":[
		{"case_id":"insert-parent","mutations":[{"op":"insert","table":"Parent","columns":["Id","Name","Tag","Note"],"values":[["100","new","t","n"]]}]},
		{"case_id":"insert-two-parents","mutations":[{"op":"insert","table":"Parent","columns":["Id","Name","Tag","Note"],"values":[["101","a","t","n"],["102","b","t","n"]]}]},
		{"case_id":"update-name","mutations":[{"op":"update","table":"Parent","columns":["Id","Name"],"values":[["2","renamed"]]}]},
		{"case_id":"delete-child-range","mutations":[{"op":"delete","table":"Child","key_set":{"ranges":[{"start_closed":["1"],"end_closed":["3"]}]}}]},
		{"case_id":"delete-parent-cascade","mutations":[{"op":"delete","table":"Parent","key_set":{"keys":[["9"]]}}]},
		{"case_id":"insert-ref","mutations":[{"op":"insert","table":"Ref","columns":["Id","ParentId"],"values":[["6","6"]]}]},
		{"case_id":"delete-ref-range","mutations":[{"op":"delete","table":"Ref","key_set":{"ranges":[{"start_closed":["1"],"end_open":["4"]}]}}]}
	]}`)
	opts := profileSchemaPairOptions{
		FixturePath: fixture, WorkloadPath: workload, BaselineDDL: baseline, MutationScenariosPath: scenarios,
		MeasureCommitStats: true,
	}
	result, err := captureSchemaProfileComparisons(t.Context(), opts, candidates, deps)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_MUTATION_EVIDENCE"); dir != "" {
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "profile-mutation-matrix-report.json"), string(data))
	}
	matrix, ok := result.(profileSchemaMatrixReport)
	if !ok || len(matrix.Candidates) != len(candidates) {
		t.Fatalf("report %T", result)
	}
	names := []string{"storing-one", "storing-two", "child-global", "enforced-fk"}
	// dmlDelta[name][caseID] is the DML CommitStats candidate-minus-baseline.
	dmlDelta := map[string]map[string]int64{}
	scenarioDelta := map[string]map[string]int64{}
	for i, report := range matrix.Candidates {
		name := names[i]
		check := report.Fixture.SeedCheck
		if check == nil || !check.UnchangedAfterWorkload || check.EqualAcrossSchemas == nil || !*check.EqualAcrossSchemas {
			t.Errorf("%s seed %+v", name, check)
		}
		scenarios := map[string]profileMutationScenarioResult{}
		for _, s := range report.MutationScenarios {
			scenarios[s.CaseID] = s
			if s.Baseline.MutationCount == nil || s.Candidate.MutationCount == nil || s.CandidateMinusBaseline == nil || *s.CandidateMinusBaseline < 0 {
				t.Errorf("%s/%s: %+v", name, s.CaseID, s)
				continue
			}
			t.Logf("%s mutation %s: baseline %d candidate %d", name, s.CaseID, *s.Baseline.MutationCount, *s.Candidate.MutationCount)
		}
		if len(scenarios) != 7 {
			t.Fatalf("%s: %d scenarios", name, len(report.MutationScenarios))
		}
		for _, c := range report.Comparisons {
			if c.CommitStats != nil {
				t.Logf("%s DML %s: affected %d baseline %v candidate %v", name, c.CaseID, c.CommitStats.AffectedRows,
					profileCountLabel(c.CommitStats.Baseline.MutationCount), profileCountLabel(c.CommitStats.Candidate.MutationCount))
			}
		}
		dmlDelta[name] = map[string]int64{}
		for _, c := range report.Comparisons {
			if c.CommitStats != nil && c.CommitStats.CandidateMinusBaseline != nil {
				dmlDelta[name][c.CaseID] = *c.CommitStats.CandidateMinusBaseline
			}
		}
		if ins := report.Comparisons[1]; ins.CaseID != "insert-parent" || ins.CommitStats == nil || ins.CommitStats.AffectedRows != 1 || ins.CommitStats.CandidateMinusBaseline == nil {
			t.Errorf("%s INSERT DML commit stats: %+v", name, ins.CommitStats)
		}
		delta := func(caseID string) int64 { return *scenarios[caseID].CandidateMinusBaseline }
		scenarioDelta[name] = map[string]int64{"insert-parent": delta("insert-parent"), "update-name": delta("update-name")}
		// One-row INSERT DML and the equivalent Mutation API insert add the
		// same index maintenance.
		if dmlDelta[name]["insert-parent"] != delta("insert-parent") {
			t.Errorf("%s insert: DML delta %d, Mutation API delta %d", name, dmlDelta[name]["insert-parent"], delta("insert-parent"))
		}
		switch name {
		case "storing-one", "storing-two":
			// A new parent row and a renamed key add index entries.
			if delta("insert-parent") <= 0 || delta("update-name") <= 0 || delta("insert-two-parents") <= delta("insert-parent") {
				t.Errorf("%s parent index deltas: insert %d, two %d, update %d", name, delta("insert-parent"), delta("insert-two-parents"), delta("update-name"))
			}
			read := report.Comparisons[0]
			scans := read.Candidate.Scans
			found := slices.ContainsFunc(scans, func(s profileScanMetrics) bool {
				return s.Target == "ParentByName" && s.Access != nil && s.Access.LeadingEqualityPrefix != nil && *s.Access.LeadingEqualityPrefix == 1
			})
			if read.CaseID != "read-by-name" || !found {
				t.Errorf("%s read scans %+v", name, scans)
			}
		case "child-global":
			if delta("delete-parent-cascade") <= 0 || delta("delete-child-range") <= 0 {
				t.Errorf("child index deltas: cascade %d, range %d", delta("delete-parent-cascade"), delta("delete-child-range"))
			}
		case "enforced-fk":
			if delta("insert-ref") <= 0 || delta("delete-ref-range") <= 0 {
				t.Errorf("fk deltas: insert %d, range delete %d", delta("insert-ref"), delta("delete-ref-range"))
			}
		}
	}
	// Observed on 2026.r4-lts.3: the INSERT DML adds 2 units with one stored
	// column and 3 with two, and a second stored column adds one unit to
	// each index entry written, for both INSERT and UPDATE of the key.
	if dmlDelta["storing-one"]["insert-parent"] != 2 || dmlDelta["storing-two"]["insert-parent"] != 3 {
		t.Errorf("INSERT DML deltas: storing-one %d, storing-two %d", dmlDelta["storing-one"]["insert-parent"], dmlDelta["storing-two"]["insert-parent"])
	}
	for _, caseID := range []string{"insert-parent", "update-name"} {
		if d := scenarioDelta["storing-two"][caseID] - scenarioDelta["storing-one"][caseID]; d != 1 {
			t.Errorf("%s: storing-two minus storing-one = %d, want 1", caseID, d)
		}
		if d := dmlDelta["storing-two"][caseID] - dmlDelta["storing-one"][caseID]; d != 1 {
			t.Errorf("%s DML: storing-two minus storing-one = %d, want 1", caseID, d)
		}
	}
	if after := databases(); !slices.Equal(before, after) {
		t.Fatalf("databases before %v, after %v", before, after)
	}
}

// TestIntegrationProfileDatabaseRollbackOnOmni runs INSERT, UPDATE and DELETE
// pairs with --rollback-dml against an attached database and checks that its
// rows are unchanged afterwards.
func TestIntegrationProfileDatabaseRollbackOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(), spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs([]string{"CREATE TABLE Items (Id INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id)", "CREATE INDEX ItemsByNote ON Items(Note)"}),
	)
	rows := []*spanner.Mutation{
		spanner.Insert("Items", []string{"Id", "Note"}, []any{int64(1), "a"}),
		spanner.Insert("Items", []string{"Id", "Note"}, []any{int64(2), "b"}),
	}
	if _, err := clients.Client.Apply(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		it := clients.Client.Single().Query(t.Context(), spanner.Statement{SQL: "SELECT Id, Note FROM Items ORDER BY Id"})
		defer it.Stop()
		var out []string
		for {
			row, err := it.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			var note spanner.NullString
			if err := row.Columns(&id, &note); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%d=%s", id, note))
		}
		data, _ := json.Marshal(out) // a string slice always encodes
		return string(data)
	}
	before := snapshot()
	dir := t.TempDir()
	workload := filepath.Join(dir, "workload.json")
	writeTestFile(t, workload, `{"version":"v1alpha1","pairs":[
		{"case_id":"insert","baseline_sql":"INSERT INTO Items (Id, Note) VALUES (@id, 'c')","candidate_sql":"INSERT INTO Items (Id, Note) VALUES (@id, 'c')","bindings":{"id":{"type":{"code":"INT64"},"value":"3"}}},
		{"case_id":"update","baseline_sql":"UPDATE Items SET Note = 'z' WHERE Id = @id","candidate_sql":"UPDATE Items@{FORCE_INDEX=_BASE_TABLE} SET Note = 'z' WHERE Id = @id","bindings":{"id":{"type":{"code":"INT64"},"value":"1"}}},
		{"case_id":"delete","baseline_sql":"DELETE FROM Items WHERE Note = @note","candidate_sql":"DELETE FROM Items@{FORCE_INDEX=ItemsByNote} WHERE Note = @note","bindings":{"note":{"type":{"code":"STRING"},"value":"b"}}},
		{"case_id":"read","baseline_sql":"SELECT Id FROM Items WHERE Note = @note","candidate_sql":"SELECT Id FROM Items@{FORCE_INDEX=ItemsByNote} WHERE Note = @note","bindings":{"note":{"type":{"code":"STRING"},"value":"a"}}}
	]}`)
	scanDDL := filepath.Join(dir, "schema.sql")
	writeTestFile(t, scanDDL, "CREATE TABLE Items (Id INT64 NOT NULL, Note STRING(MAX)) PRIMARY KEY (Id);\nCREATE INDEX ItemsByNote ON Items(Note)")
	db := "projects/" + clients.ProjectID + "/instances/" + clients.InstanceID + "/databases/" + clients.DatabaseID
	t.Setenv("SPANNER_EMULATOR_HOST", clients.URI())
	var out bytes.Buffer
	if err := run([]string{"profile-compare", "--capture", workload, "--database", db, "--rollback-dml", "--scan-ddl", scanDDL, "--optimizer-version", "8", "--repeat", "2"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("SPANALYZER_PROFILE_MUTATION_EVIDENCE"); dir != "" {
		writeTestFile(t, filepath.Join(dir, "profile-database-rollback-report.json"), out.String())
	}
	var report profileBatchComparison
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("rows changed: before %s, after %s", before, after)
	}
	if report.WriteIsolation == nil || report.WriteIsolation.Mode != "rollback_only" || report.Optimizer == nil ||
		report.Optimizer.Requested.Version != "8" || report.Optimizer.Effective.Version != "8" || report.ScanSchema == nil || len(report.Comparisons) != 4 {
		t.Fatalf("report receipts %+v %+v %+v", report.WriteIsolation, report.Optimizer, report.ScanSchema)
	}
	for _, c := range report.Comparisons {
		overlap := "null"
		if o := c.SampleSummary.TimingOverlap.ElapsedTimeMS; o != nil {
			overlap = fmt.Sprint(*o)
		}
		// --scan-ddl supplies the declared keys, so every keyed read knows
		// its one-column equality prefix.
		if c.CaseID != "insert" && !slices.ContainsFunc(c.Baseline.Scans, func(s profileScanMetrics) bool {
			return s.Access != nil && s.Access.LeadingEqualityPrefix != nil && *s.Access.LeadingEqualityPrefix == 1
		}) {
			t.Errorf("%s baseline scans %+v", c.CaseID, c.Baseline.Scans)
		}
		if c.SampleSummary.Baseline.RowsScannedStability == "" || c.SampleSummary.MetricsBasis == "" {
			t.Errorf("%s summary %+v", c.CaseID, c.SampleSummary)
		}
		t.Logf("%s affected %s elapsed overlap %s stability %s/%s", c.CaseID, profileCountLabel(c.AffectedRows), overlap,
			c.SampleSummary.Baseline.RowsScannedStability, c.SampleSummary.Candidate.RowsScannedStability)
	}
}
