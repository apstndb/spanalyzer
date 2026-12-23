//go:build integration && omni

package querycli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestIntegrationProfileCompareOnOmni captures PROFILE results for reads and
// DML with and without THEN RETURN. Every DML runs in a read-write transaction that is rolled
// back, so all captures observe the same seeded rows. With
// SPANALYZER_PROFILE_COMPARE_EVIDENCE set, the envelopes are written there as
// the testdata/profile_compare fixtures.
func TestIntegrationProfileCompareOnOmni(t *testing.T) {
	if os.Getenv("SPANEMUBOOST_ENABLE_OMNI_TESTS") == "" {
		t.Skip("set SPANEMUBOOST_ENABLE_OMNI_TESTS=1 to run Spanner Omni tests")
	}
	querygenOmniIntegrationRequireRuntime(t)
	runtime := querygenOmniRuntime(t)
	clients := spanemuboost.SetupClients(t, runtime,
		spanemuboost.WithRandomDatabaseID(),
		spanemuboost.ForceSchemaTeardown(),
		spanemuboost.WithSetupDDLs(querygenIntegrationDDLs(t, "profile-compare.sql", mapLookupDDL)),
	)
	ctx := t.Context()
	if _, err := clients.Client.Apply(ctx, []*spanner.Mutation{
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(1), int64(10), "n", "b"}),
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(2), int64(10), "n", "a"}),
		spanner.Insert("Logs", []string{"Shard", "Id", "Note", "Tag"}, []any{int64(1), int64(11), "m", "c"}),
	}); err != nil {
		t.Fatal(err)
	}
	api, err := spannerapi.NewClient(ctx, clients.ClientOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = api.Close() })
	db := "projects/" + clients.ProjectID + "/instances/" + clients.InstanceID + "/databases/" + clients.DatabaseID
	// Omni accepts only multiplexed sessions.
	session, err := api.CreateSession(ctx, &spannerpb.CreateSessionRequest{Database: db, Session: &spannerpb.Session{Multiplexed: true}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if evidence := os.Getenv("SPANALYZER_PROFILE_COMPARE_EVIDENCE"); evidence != "" {
		dir = evidence
	}
	capture := func(name, caseID, sql, param, value string) string {
		t.Helper()
		req := &spannerpb.ExecuteSqlRequest{
			Session: session.Name, Sql: sql, QueryMode: spannerpb.ExecuteSqlRequest_PROFILE,
			Params:     &structpb.Struct{Fields: map[string]*structpb.Value{param: structpb.NewStringValue(value)}},
			ParamTypes: map[string]*spannerpb.Type{param: {Code: spannerpb.TypeCode_STRING}},
		}
		verb, err := profilecheck.DMLVerb(sql)
		if err != nil {
			t.Fatal(err)
		}
		var txID []byte
		if verb != "" {
			tx, err := api.BeginTransaction(ctx, &spannerpb.BeginTransactionRequest{Session: session.Name, Options: &spannerpb.TransactionOptions{
				Mode: &spannerpb.TransactionOptions_ReadWrite_{ReadWrite: &spannerpb.TransactionOptions_ReadWrite{}}}})
			if err != nil {
				t.Fatal(err)
			}
			txID = tx.Id
			req.Transaction = &spannerpb.TransactionSelector{Selector: &spannerpb.TransactionSelector_Id{Id: tx.Id}}
			req.Seqno = 1
		}
		result, err := api.ExecuteSql(ctx, req)
		if txID != nil {
			if rollbackErr := api.Rollback(ctx, &spannerpb.RollbackRequest{Session: session.Name, TransactionId: txID}); rollbackErr != nil {
				t.Fatal(rollbackErr)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		// Session-scoped transaction state is not part of the measurement.
		result.PrecommitToken = nil
		result.GetMetadata().Transaction = nil
		resultJSON, err := protojson.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.MarshalIndent(map[string]any{
			"version": "v1alpha1", "case_id": caseID, "sql": sql, "mode": "PROFILE", "complete": true,
			"bindings":   map[string]any{param: map[string]any{"type": map[string]string{"code": "STRING"}, "value": value}},
			"result_set": json.RawMessage(resultJSON),
		}, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "omni_"+name+"_r4lts3.json")
		if err := os.WriteFile(path, append(envelope, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const (
		update    = "UPDATE Logs SET Tag='x' WHERE Note=@note"
		updateIdx = "UPDATE Logs@{FORCE_INDEX=LogsByNote} SET Tag='x' WHERE Note=@note"
	)
	selectBase := capture("select_base", "notes", "SELECT Shard, Id FROM Logs WHERE Note=@note", "note", "n")
	selectRenamed := capture("select_renamed", "notes", "SELECT Shard AS S, Id AS I FROM Logs@{FORCE_INDEX=LogsByNote} WHERE Note=@note", "note", "n")
	updateBase := capture("update_base", "notes", update, "note", "n")
	updateIndex := capture("update_index", "notes", updateIdx, "note", "n")
	zeroBase := capture("update_zero_base", "none", update, "note", "zzz")
	zeroIndex := capture("update_zero_index", "none", updateIdx, "note", "zzz")
	returning := capture("update_return", "notes", update+" THEN RETURN Shard, Id", "note", "n")
	returningIndex := capture("update_return_index", "notes", updateIdx+" THEN RETURN Shard, Id", "note", "n")
	returningAlias := capture("update_return_alias", "notes", updateIdx+" THEN RETURN Shard AS S, Id AS I", "note", "n")
	returningSwapped := capture("update_return_swapped", "notes", updateIdx+" THEN RETURN Id, Shard", "note", "n")
	returningNote := capture("update_return_note", "notes", updateIdx+" THEN RETURN Shard, Note", "note", "n")
	returningZero := capture("update_return_zero_base", "none", update+" THEN RETURN Shard, Id", "note", "zzz")
	returningZeroIndex := capture("update_return_zero_index", "none", updateIdx+" THEN RETURN Shard, Id", "note", "zzz")
	deleteReturning := capture("delete_return", "notes", "DELETE FROM Logs WHERE Note=@note THEN RETURN Shard, Id", "note", "n")
	// Same case, bindings and exact count (2) as the UPDATE pair.
	deleted := capture("delete_base", "notes", "DELETE FROM Logs WHERE Note=@note", "note", "n")

	compare := func(a, b string) (profileComparison, error) {
		left, err := loadProfile(a)
		if err != nil {
			return profileComparison{}, err
		}
		right, err := loadProfile(b)
		if err != nil {
			return profileComparison{}, err
		}
		return compareProfiles(left, right, true)
	}
	if got, err := compare(selectBase, selectRenamed); err != nil || got.Baseline.RenderedTree == "" || got.Candidate.RenderedTree == "" || got.StatementKind != "query" || got.ColumnNamesEqual == nil || *got.ColumnNamesEqual || got.ResultRows != 2 {
		t.Errorf("renamed select = %+v, %v", got, err)
	}
	for _, pair := range [][2]string{{updateBase, updateIndex}, {zeroBase, zeroIndex}} {
		got, err := compare(pair[0], pair[1])
		if err != nil || got.StatementKind != "dml" || got.Equivalence != "affected_row_count_only" || got.DMLStatement != "UPDATE" ||
			got.AffectedRows == nil || len(got.Warnings) != 1 || got.ResultMultisetEqual != nil || got.OrderedEqual != nil {
			t.Errorf("%s: %+v, %v", filepath.Base(pair[1]), got, err)
		}
	}
	for _, tc := range []struct {
		a, b        string
		rows        int
		names, zero bool
	}{
		{returning, returningIndex, 2, true, true},
		{returning, returningAlias, 2, false, true},
		{returningZero, returningZeroIndex, 0, true, false},
	} {
		got, err := compare(tc.a, tc.b)
		if err != nil || got.Equivalence != "returned_rows_and_affected_row_count" || got.DMLStatement != "UPDATE" ||
			got.AffectedRows == nil || *got.AffectedRows != int64(tc.rows) || got.ResultRows != tc.rows ||
			got.ColumnNamesEqual == nil || *got.ColumnNamesEqual != tc.names || (len(got.Warnings) == 2) != tc.zero {
			t.Errorf("%s: %+v, %v", filepath.Base(tc.b), got, err)
		}
	}
	for _, tc := range []struct{ a, b, why string }{
		{selectBase, updateBase, "mixed read and write profiles"},
		{updateBase, zeroBase, "different case_id"},
		{updateBase, returning, "mixed returning (THEN RETURN) and non-returning DML"},
		{selectBase, returning, "mixed read and write profiles"},
		{returning, returningSwapped, "different result row multisets"},
		{returning, returningNote, "different result row types"},
		{returning, deleteReturning, "different DML statements"},
		{updateBase, deleted, "different DML statements"},
	} {
		if _, err := compare(tc.a, tc.b); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s vs %s: want %q, got %v", filepath.Base(tc.a), filepath.Base(tc.b), tc.why, err)
		}
	}
}
