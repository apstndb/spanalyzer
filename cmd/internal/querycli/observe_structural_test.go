package querycli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
)

func TestObserveSQLMaskModes(t *testing.T) {
	const sql = "select `Id` FROM `Events` WHERE `Removed` IS null AND `Active` = true AND `N` = 12"
	const retained = "SELECT `Id` FROM `Events` WHERE `Removed` IS NULL AND `Active` = TRUE AND `N` = ?"
	const hidden = "SELECT ? FROM ? WHERE ? IS ? AND ? = ? AND ? = ?"
	for _, tc := range []struct {
		args       []string
		want, mode string
	}{
		{nil, hidden, ""},
		{[]string{"--sql-mask", "strict"}, hidden, ""},
		{[]string{"--sql-mask", "structural"}, retained, "structural"},
	} {
		code, out, diag := invokeObservation(t, nil, sql, "mask", append([]string{"--input", "-"}, tc.args...)...)
		var got struct {
			Text       string `json:"text"`
			Mode       string `json:"sql_mask"`
			Incomplete bool
		}
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Mode != tc.mode || got.Text != tc.want || got.Incomplete || (tc.mode == "" && strings.Contains(out, "sql_mask")) {
			t.Fatalf("mask %v: %d %s %s", tc.args, code, out, diag)
		}
		reader := observationReader{read: func(_ context.Context, stmt spanner.Statement, next func(*spanner.Row) error) error {
			switch {
			case stmt.SQL == dialectSQL:
				return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
			case strings.Contains(stmt.SQL, "QUERY_STATS_TOP"):
				for _, sample := range []string{sql, "SELECT `Id` IS NOT NULL"} {
					if err := next(observeTestRow(t, observationTime, int64(99), sample, sample != sql, false, int64(5), 0.02, 0.03, 1.0, 0.0, []int64{9}, []string{"analyze_7"})); err != nil {
						return err
					}
				}
			case strings.Contains(stmt.SQL, "QUERY_PROFILES_TOP"):
				return next(observeTestRow(t, observationTime, int64(99), 0.1, observedProfileFixture))
			}
			return nil
		}}
		code, data, diag := invokeObservation(t, &reader, "", "capture", append([]string{"--database", observeTestDB}, tc.args...)...)
		var capture observation
		if code != 0 || json.Unmarshal([]byte(data), &capture) != nil || len(capture.Stats.Rows) != 2 || capture.Stats.Status != "partial" || len(capture.Profiles.Rows) != 1 {
			t.Fatalf("capture %v: %d %s %s", tc.args, code, data, diag)
		}
		first, last := capture.Stats.Rows[0], capture.Stats.Rows[1]
		if first.Fingerprint != 99 || first.SQL == nil || first.SQL.Text != tc.want || first.SQL.Incomplete || last.SQL == nil || !last.SQL.Incomplete || !strings.HasSuffix(last.SQL.Text, "NOT ?") || strings.Count(data, `"sql_mask":"structural"`) != 2*strings.Count(out, `"sql_mask":"structural"`) {
			t.Fatalf("inconsistent capture %s", data)
		}
	}
}

func TestObserveStructuralMaskLimits(t *testing.T) {
	for _, tc := range []struct {
		sql, want  string
		incomplete bool
	}{
		{"SELECT `_2`, `a.b`, `a b`, `0`, `日本`, `a\\x41`, `a-b`, FALSE FROM `s`.`Events`", "SELECT `_2`, ?, ?, ?, ?, ?, ?, FALSE FROM `s`.`Events`", false},
		{"SELECT `Id` IS NOT NULL, b'0', r\"Canary9824\", 0xf, .4e5 # end", "SELECT `Id` IS NOT NULL, ?, ?, ?, ?", false},
		{"@ /* x */ {OPTIMIZER_VERSION='9'} SELECT `Id` FROM T@{FORCE_INDEX=`Canary9824`, x=TRUE, y=Canary9824}", "@ {?} SELECT `Id` FROM T@{?}", false},
		{"SELECT `Id`, `Canary9824", "SELECT `Id`, ?", true},
		{"SELECT @x, 'Canary9824", "SELECT @x, ?", true},
		{"SELECT `Id` FROM T@{FORCE_INDEX=`Canary9824`", "SELECT `Id` FROM T@{?", true},
	} {
		code, out, diag := invokeObservation(t, nil, tc.sql, "mask", "--input", "-", "--sql-mask", "structural")
		var got maskedText
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Text != tc.want || got.Incomplete != tc.incomplete {
			t.Errorf("mask %q: %d %s %s", tc.sql, code, out, diag)
		}
	}
	for _, tc := range []struct {
		action string
		args   []string
	}{
		{"plan", []string{"--sql-mask", "structural", "--database", observeTestDB, "--input", "-"}},
		{"mask", []string{"--sql-mask", "strict", "--format", "profile", "--input", "-"}},
		{"capture", []string{"--database", observeTestDB, "--sql-mask", "Canary9824"}},
		{"mask", []string{"--sql-mask=", "--input", "-"}},
	} {
		if code, out, _ := invokeObservation(t, nil, observedProfileFixture, tc.action, tc.args...); code != 2 || out != "" {
			t.Fatalf("accepted %v", tc)
		}
	}
}
