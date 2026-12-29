package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/spanner"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const observeTestDB = "projects/test/instances/example/databases/test"

var observationTime = time.Date(2026, 3, 1, 10, 1, 7, 0, time.UTC)

func observeTestRow(t *testing.T, values ...any) *spanner.Row {
	t.Helper()
	row, err := spanner.NewRow(make([]string, len(values)), values)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func invokeObservation(t *testing.T, reader *observationReader, input string, action string, args ...string) (int, string, string) {
	t.Helper()
	var out, diag bytes.Buffer
	closed := false
	opened := false
	code := runObserve(action, args, strings.NewReader(input), &out, &diag, nil, func(ctx context.Context, name, role string) (observationReader, error) {
		if reader == nil || opened || name != observeTestDB || role != "" {
			t.Fatal("unexpected database access")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded request")
		}
		opened = true
		got := *reader
		got.close = func() { closed = true }
		return got, nil
	})
	if opened != closed {
		t.Fatal("reader left open")
	}
	if strings.Contains(out.String()+diag.String(), "Canary9824") {
		t.Fatal("input, binding or error reached output")
	}
	return code, out.String(), diag.String()
}

func TestObserveReadOnlyBoundary(t *testing.T) {
	for _, tc := range []struct {
		action, input string
		args          []string
	}{
		{"mask", "", []string{"--input", "-"}},
		{"capture", "", []string{"--input", "-"}},
		{"capture", "", []string{"--interval", "minute; DROP TABLE T"}},
		{"capture", "", []string{"--end", "2026-01-01T00:02:00Z"}},
		{"capture", "", []string{"--limit", "0"}},
		{"capture", "", []string{"--limit", "101"}},
		{"capture", "", []string{"--rollback-dml"}},
		{"capture", "", []string{"--database-role="}},
		{"capture", "", []string{"--database-role", "a.b"}},
		{"capture", "", []string{"--database-role", "Viewer", "--database-role", "Writer"}},
		{"plan", `{"sql":"SELECT 1","bindings":{}}`, []string{"--database-role", " ", "--input", "-"}},
		{"plan", `{"sql":"SELECT 1"}`, []string{"--input", "-"}},
		{"plan", `{"sql":"SELECT 1","bindings":{},"extra":"Canary9824"}`, []string{"--input", "-"}},
		{"plan", `{"sql":"SELECT 1","bindings":{},"sql":"SELECT 2"}`, []string{"--input", "-"}},
	} {
		code, out, _ := invokeObservation(t, nil, tc.input, tc.action, append([]string{"--database", observeTestDB}, tc.args...)...)
		if code == 0 || out != "" {
			t.Errorf("accepted %s %v", tc.action, tc.args)
		}
	}
	for _, sql := range []string{"", "SELECT @missing", "SELECT * FROM Ledger FOR UPDATE", "@{LOCK_SCANNED_RANGES=exclusive} SELECT * FROM T",
		"UPDATE Ledger SET B=100", "DELETE FROM Ledger WHERE TRUE THEN RETURN B",
		"INSERT INTO T(K) VALUES (1)", "SELECT 1; DELETE FROM T WHERE TRUE", "CREATE TABLE T (K INT64) PRIMARY KEY(K)",
		"CALL Procedure()", "SELECT 'Canary9824"} {
		body, _ := json.Marshal(map[string]any{"sql": sql, "bindings": map[string]any{}})
		if code, out, _ := invokeObservation(t, nil, string(body), "plan", "--database", observeTestDB, "--input", "-"); code == 0 || out != "" {
			t.Errorf("accepted %q", sql)
		}
	}
	for _, s := range []string{"POSTGRESQL", "", "GOOGLE_STANDARD_SQL "} {
		reader := observationReader{read: func(_ context.Context, q spanner.Statement, next func(*spanner.Row) error) error {
			if q.SQL != dialectSQL {
				t.Fatal("continued past dialect check")
			}
			return next(observeTestRow(t, s, observationTime))
		}}
		if code, out, _ := invokeObservation(t, &reader, "", "capture", "--database", observeTestDB); code != 1 || out != "" {
			t.Errorf("accepted dialect %q", s)
		}
	}
}

func TestObservePlanTypedBindingsAndErrors(t *testing.T) {
	reader := observationReader{
		read: func(_ context.Context, q spanner.Statement, next func(*spanner.Row) error) error {
			if q.SQL != dialectSQL {
				t.Fatal("unexpected SQL execution")
			}
			return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
		},
		plan: func(_ context.Context, stmt spanner.Statement) (*spannerpb.QueryPlan, error) {
			if stmt.SQL != "SELECT @k" || stmt.Params["k"].(spanner.GenericColumnValue).Value.GetStringValue() != "Canary9824" {
				t.Fatal("SQL or value changed")
			}
			return &spannerpb.QueryPlan{PlanNodes: []*spannerpb.PlanNode{
				{DisplayName: "Constant", Kind: spannerpb.PlanNode_SCALAR, ShortRepresentation: &spannerpb.PlanNode_ShortRepresentation{Description: "Canary9824"}},
			}}, nil
		},
	}
	const data = `{"sql":"SELECT @k","bindings":{"k":{"type":{"code":"STRING"},"value":"Canary9824"}}}`
	invoke := func() (int, string, string) {
		return invokeObservation(t, &reader, data, "plan", "--database", observeTestDB, "--input", "-")
	}
	if code, out, _ := invoke(); code != 0 || !strings.Contains(out, "Constant") {
		t.Fatalf("plan returned %d, %s", code, out)
	}
	reader.plan = func(context.Context, spanner.Statement) (*spannerpb.QueryPlan, error) {
		return nil, errors.New("Canary9824")
	}
	if code, out, _ := invoke(); code != 1 || out != "" {
		t.Errorf("error returned %d, %s", code, out)
	}
}

func TestObserveFixedCapture(t *testing.T) {
	const fp int64 = -9123456789123456789
	called := 0
	reader := observationReader{read: func(_ context.Context, q spanner.Statement, next func(*spanner.Row) error) error {
		called++
		if !strings.HasPrefix(q.SQL, "SELECT ") || strings.Contains(q.SQL, "SELECT *") {
			t.Fatal("unexpected capture query")
		}
		switch q.SQL {
		case dialectSQL:
			return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
		case indexSnapshotSQL:
			for _, row := range []*spanner.Row{
				observeTestRow(t, "s", "T", "Managed", "INDEX", "READ_WRITE", false, true, true, "", false, "Ref", int64(1), "ASC", false),
				observeTestRow(t, "s", "T", "ByRef", "INDEX", "READ_WRITE", false, false, false, "", false, "Data", spanner.NullInt64{}, spanner.NullString{}, false),
			} {
				if err := next(row); err != nil {
					return err
				}
			}
			return nil
		}
		end := observationTime.Truncate(10 * time.Minute)
		if q.Params["take"] != int64(3) || q.Params["startTime"] != end.Add(-time.Hour) || q.Params["endTime"] != end || !strings.Contains(q.SQL, "LIMIT @take") {
			t.Fatal("missing bounds")
		}
		switch {
		case strings.Contains(q.SQL, "QUERY_STATS_TOP_10MINUTE "):
			if !strings.Contains(q.SQL, "CAST(TEXT AS BYTES)") || q.Params["maxBytes"] != int64(maxTextBytes) {
				t.Fatal("query stats must fetch bounded bytes before gRPC can decode TEXT as a string")
			}
			return next(observeTestRow(t, end, fp, []byte("SELECT 'Canary9824"), true, true, int64(5), 0.02, 0.03, 1.0, 0.0, []int64{9}, []string{"analyze_7"}))
		case strings.Contains(q.SQL, "QUERY_PROFILES_TOP_10MINUTE "):
			for _, body := range []string{observedProfileFixture, observedProfileFixture, "Canary9824"} {
				if err := next(observeTestRow(t, end, fp, 0.1, body)); err != nil {
					return err
				}
			}
			return nil
		}
		t.Fatal("unrecognized query")
		return nil
	}}
	code, out, diag := invokeObservation(t, &reader, "", "capture", "--database", observeTestDB, "--limit", "2")
	var result observation
	if code != 0 || called != 4 || json.Unmarshal([]byte(out), &result) != nil {
		t.Fatalf("capture %d, %d reads: %s", code, called, diag)
	}
	if result.Stats.Status != "partial" || len(result.Stats.Rows) != 1 || !result.Stats.Rows[0].Truncated || !result.Stats.Rows[0].SQL.Incomplete || !result.Stats.Rows[0].Tagged || result.Stats.Rows[0].Fingerprint != fp {
		t.Fatal("lost SQL provenance")
	}
	if result.Profiles.Status != "limited" || len(result.Profiles.Rows) != 2 || result.Profiles.Rows[1].Profile == nil {
		t.Fatal("sampled profiles were merged or lost")
	}
	if result.Indexes.Status != "ok" || len(result.Indexes.Rows) != 2 || !result.Indexes.Rows[0].Managed || result.Indexes.Rows[1].Ordinal.Valid {
		t.Fatal("invalid index projection")
	}
}

func TestObservePartialResults(t *testing.T) {
	reader := observationReader{read: func(_ context.Context, q spanner.Statement, next func(*spanner.Row) error) error {
		if q.SQL == dialectSQL {
			return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
		}
		if q.SQL == indexSnapshotSQL {
			return nil
		}
		if strings.Contains(q.SQL, "QUERY_STATS_TOP_HOUR") {
			return status.Error(codes.PermissionDenied, "Canary9824")
		}
		return next(observeTestRow(t, observationTime, int64(1), 1.0, "Canary9824"))
	}}
	code, out, _ := invokeObservation(t, &reader, "", "capture", "--database", observeTestDB, "--interval", "hour")
	var result observation
	if code != 1 || json.Unmarshal([]byte(out), &result) != nil || result.Stats.Status != "denied" || result.Profiles.Status != "partial" || result.Indexes.Status != "empty" {
		t.Fatalf("status %d: %s", code, out)
	}
	if result.Profiles.Rows[0].Omitted != "unrecognized_profile" {
		t.Fatal("malformed sample not identified")
	}
	if code, out, _ := invokeObservation(t, &reader, "", "capture", "--database", observeTestDB, "--end", "2099-12-01T00:00:00Z"); code == 0 || out != "" {
		t.Fatal("accepted an open bucket")
	}
}

func TestObserveRoleHasNoFallback(t *testing.T) {
	for _, action := range []string{"capture", "plan"} {
		args := []string{"--database", observeTestDB, "--database-role", "LedgerViewer"}
		if action == "plan" {
			args = append(args, "--input", "-")
		}
		var out, diag bytes.Buffer
		calls := 0
		code := runObserve(action, args, strings.NewReader(`{"sql":"SELECT 1","bindings":{}}`), &out, &diag, nil, func(_ context.Context, name, role string) (observationReader, error) {
			calls++
			if name != observeTestDB || role != "LedgerViewer" {
				t.Fatalf("%s opened a different database or role", action)
			}
			return observationReader{}, status.Error(codes.PermissionDenied, "Canary9824")
		})
		if calls != 1 || code != 1 || out.Len() != 0 || strings.Contains(diag.String(), "Canary9824") || !strings.Contains(diag.String(), "PermissionDenied") {
			t.Fatalf("%s did not fail closed, code %d, calls %d, diag %q", action, code, calls, diag.String())
		}
	}
}

func TestObservePayloadBounds(t *testing.T) {
	ctx := context.Background()
	row := observeTestRow(t, observationTime, int64(3), 1.0, spanner.NullString{})
	emit := func(_ context.Context, _ spanner.Statement, next func(*spanner.Row) error) error { return next(row) }
	empty := collectSection(ctx, emit, spanner.Statement{}, 1, profileRow)
	if empty.Status != "partial" || len(empty.Rows) != 1 || empty.Rows[0].Omitted != "missing_or_oversize" || empty.Rows[0].Profile != nil {
		t.Fatalf("unexpected missing profile: %+v", empty)
	}
	failAfterRow := func(ctx context.Context, sql spanner.Statement, next func(*spanner.Row) error) error {
		if err := emit(ctx, sql, next); err != nil {
			return err
		}
		return status.Error(codes.Unavailable, "Canary9824")
	}
	interrupted := collectSection(ctx, failAfterRow, spanner.Statement{}, 2, profileRow)
	if interrupted.Status != "error" || interrupted.Code != "Unavailable" || len(interrupted.Rows) != 0 {
		t.Fatal("partial RPC results were retained")
	}
	limited := collectSection(ctx, emit, spanner.Statement{}, 2, func(*spanner.Row) (string, bool, error) {
		return strings.Repeat("x", maxObservationBytes), false, nil
	})
	if limited.Status != "limited" || len(limited.Rows) != 0 {
		t.Fatal("did not enforce JSON byte budget")
	}
	if _, err := observationInput(strings.NewReader(strings.Repeat("x", maxObservationBytes+1)), "-"); err == nil {
		t.Fatal("accepted oversized input")
	}
}

func TestObserveTruncatedAtCompleteToken(t *testing.T) {
	// A server cut just after a complete token cannot be detected by lexing.
	for _, text := range [][]byte{[]byte("SELECT TenantId"), nil} {
		row := observeTestRow(t, observationTime, int64(17), text, true, false, int64(1), 0.0, 1.0, 0.0, 0.0, []int64{9}, []string{"analyze_1"})
		got, partial, err := observeOptions{}.statRow(row)
		if err != nil || !partial || !got.Truncated || (text != nil && (got.SQL == nil || !got.SQL.Incomplete)) || text == nil && got.SQL != nil {
			t.Fatalf("truncation lost: %+v %v", got, err)
		}
	}
}

func TestObserveCaptureSplitUTF8(t *testing.T) {
	// QUERY_STATS_TOP can cut a quoted name in the middle of a UTF-8
	// character. Exercise every interior byte at the 64 KiB client limit.
	const prefix = "SELECT `Kept`, 'Canary9824', `Canary9824"
	for _, char := range []string{"é", "列", "𠮷"} {
		for cut := 1; cut < len(char); cut++ {
			sql := strings.Repeat(" ", maxTextBytes-len(prefix)-cut) + prefix + char + "`"
			raw := []byte(sql[:maxTextBytes])
			for _, mode := range []sqlMask{"", structuralMask} {
				reader := func(_ context.Context, stmt spanner.Statement, next func(*spanner.Row) error) error {
					if !strings.Contains(stmt.SQL, "QUERY_STATS_TOP") {
						return nil
					}
					for i, payload := range [][]byte{[]byte("SELECT 1"), raw, []byte("SELECT `列`")} {
						if err := next(observeTestRow(t, observationTime, int64(i), payload, i == 1, false, int64(1), 0.0, 1.0, 0.0, 0.0, []int64{9}, []string{"analyze_1"})); err != nil {
							return err
						}
					}
					return nil
				}
				got, err := captureObservation(t.Context(), observeOptions{mask: mode, interval: "MINUTE", limit: 3}, observationTime, reader)
				if err != nil || got.failed() || got.Stats.Status != "partial" || len(got.Stats.Rows) != 3 {
					t.Fatalf("%q cut %d, %q: status %q, rows %d, error %v", char, cut, mode, got.Stats.Status, len(got.Stats.Rows), err)
				}
				for i, text := range []string{"SELECT ?", "SELECT `Kept`, ?, ?", "SELECT `列`"} {
					row := got.Stats.Rows[i]
					want := maskedText{Mode: mode, Text: text, Incomplete: i == 1}
					if row.Fingerprint != int64(i) || row.Truncated != (i == 1) || row.SQL == nil || *row.SQL != want {
						t.Errorf("%q cut %d, %q, row %d: got %+v, want %+v", char, cut, mode, i, row.SQL, want)
					}
				}
			}
		}
	}
}

func TestObserveStatsUTF8Guards(t *testing.T) {
	for _, tc := range []struct {
		sql       string
		truncated bool
		want      string
	}{
		{"SELECT `Kept`, `Bad\xe5", false, "?"},
		{"SELECT `Kept`, \xff", true, "?"},
		{"SELECT `Kept`, \x80", true, "?"},
		{"SELECT `Kept`, \xe0\x80", true, "?"},
		{"SELECT `Kept`, \xff, \xe5", true, "?"},
		{"SELECT `Kept`, 'Canary9824\xf0\x90", true, "SELECT `Kept`, ?"},
		{"SELECT `Kept`, Canary9824\xc3", true, "SELECT `Kept`, ?"},
		{"SELECT `Kept`, `列` ", true, "SELECT `Kept`, `列`"},
	} {
		row := observeTestRow(t, observationTime, int64(17), []byte(tc.sql), tc.truncated, false, int64(1), 0.0, 1.0, 0.0, 0.0, []int64{9}, []string{"analyze_1"})
		got, partial, err := observeOptions{}.statRow(row)
		if err != nil || !partial || got.Truncated != tc.truncated || got.SQL == nil || !got.SQL.Incomplete || got.SQL.Text != tc.want {
			t.Errorf("%q, truncated=%v: got %+v, partial=%v, err=%v", tc.sql, tc.truncated, got.SQL, partial, err)
		}
	}
}
