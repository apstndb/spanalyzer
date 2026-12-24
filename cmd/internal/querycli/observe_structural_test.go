package querycli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"cloud.google.com/go/spanner"
)

func TestObserveSQLMaskModes(t *testing.T) {
	const refs = "t.Id, t.`Id`, t.`GROUP`, t.NULL, t.`日本語`, t.`a b`, t.`a.b`, t.`a\\x41`, t.`a\\`b` FROM `s`.`Events` AS t"
	const sql = "select " + refs + " WHERE `Removed` IS null AND `Active` = true AND `N` = 12 AND Name = '`Canary9824`'"
	const strict = "SELECT " + refs + " WHERE `Removed` IS ? AND `Active` = ? AND `N` = ? AND Name = ?"
	const structural = "SELECT " + refs + " WHERE `Removed` IS NULL AND `Active` = TRUE AND `N` = ? AND Name = ?"
	for _, tc := range []struct {
		args       []string
		want, mode string
	}{
		{nil, strict, ""},
		{[]string{"--sql-mask", "strict"}, strict, ""},
		{[]string{"--sql-mask", "structural"}, structural, "structural"},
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
		samples := []struct {
			sql, want string
			truncated bool
		}{
			{sql, tc.want, false},
			{"GRAPH MusicGraph MATCH (n:Singers {SingerId: 42, `名前`: @name}) RETURN n.SingerId",
				"GRAPH MusicGraph MATCH (n:Singers {SingerId: ?, `名前`: @name}) RETURN n.SingerId", false},
			{"SELECT * FROM T@ /* gap */ {FORCE_INDEX=`Canary9824`} WHERE `Id` = 1",
				"SELECT * FROM T@ {?} WHERE `Id` = ?", false},
			{"SELECT `Id` IS NOT NULL", "SELECT `Id` IS NOT ?", true},
			{"SELECT `Id`, Canary9824", "SELECT `Id`, ?", true},
			{"SELECT `Id`, `Canary9824`", "SELECT `Id`, ?", true},
			{"SELECT `Id`, `Canary9824\\x4", "SELECT `Id`, ?", true},
			{"SELECT t.`列` ", "SELECT t.`列`", true},
		}
		reader := observationReader{read: func(_ context.Context, stmt spanner.Statement, next func(*spanner.Row) error) error {
			switch {
			case stmt.SQL == dialectSQL:
				return next(observeTestRow(t, "GOOGLE_STANDARD_SQL", observationTime))
			case strings.Contains(stmt.SQL, "QUERY_STATS_TOP"):
				for _, sample := range samples {
					if err := next(observeTestRow(t, observationTime, int64(99), []byte(sample.sql), sample.truncated, false, int64(5), 0.02, 0.03, 1.0, 0.0, []int64{9}, []string{"analyze_7"})); err != nil {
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
		if code != 0 || json.Unmarshal([]byte(data), &capture) != nil || len(capture.Stats.Rows) != len(samples) || capture.Stats.Status != "partial" || len(capture.Profiles.Rows) != 1 {
			t.Fatalf("capture %v: %d %s %s", tc.args, code, data, diag)
		}
		if tc.mode == "" && strings.Contains(data, "sql_mask") {
			t.Fatalf("unexpected mode in strict capture %s", data)
		}
		for i, sample := range samples {
			row := capture.Stats.Rows[i]
			want := maskedText{Mode: sqlMask(tc.mode), Text: sample.want, Incomplete: sample.truncated}
			if row.Fingerprint != 99 || row.Truncated != sample.truncated || row.SQL == nil || *row.SQL != want {
				t.Errorf("capture %v, %q: got %+v, want %+v", tc.args, sample.sql, row.SQL, want)
			}
		}
	}
}

func TestObservationBracesOutsideHints(t *testing.T) {
	for _, tc := range []struct{ sql, want string }{
		{"GRAPH G MATCH (s) FILTER EXISTS { MATCH (s)-[:Knows]->(t) WHERE t.`GROUP` = 42 } RETURN s",
			"GRAPH G MATCH (s) FILTER EXISTS { MATCH (s)-[:Knows]->(t) WHERE t.`GROUP` = ? } RETURN s"},
		{"SELECT NEW P { `val`: 123, nested: {field: @p} }",
			"SELECT NEW P { `val`: ?, nested: {field: @p} }"},
		{"SELECT NEW P { k: (SELECT `Id` FROM T@{FORCE_INDEX=`Canary9824`}) }",
			"SELECT NEW P { k: (SELECT `Id` FROM T@{?}) }"},
	} {
		for _, mode := range []sqlMask{"", structuralMask} {
			if got := mode.text(tc.sql, false); got.Text != tc.want || got.Incomplete {
				t.Errorf("mask %q (%q): got %+v, want %q", tc.sql, mode, got, tc.want)
			}
		}
	}
}

func TestObserveStructuralMaskLimits(t *testing.T) {
	for _, tc := range []struct {
		sql, want  string
		incomplete bool
	}{
		{"SELECT `_2`, `0`, `a-b`, FALSE FROM `s`.`Events`", "SELECT `_2`, `0`, `a-b`, FALSE FROM `s`.`Events`", false},
		{"SELECT `Id` IS NOT NULL, b'0', r\"Canary9824\", 0xf, .4e5 # end", "SELECT `Id` IS NOT NULL, ?, ?, ?, ?", false},
		{"@ /* x */ {OPTIMIZER_VERSION='9'} SELECT `Id` FROM T@{FORCE_INDEX=`Canary9824`, x=TRUE, y=Canary9824}", "@ {?} SELECT `Id` FROM T@{?}", false},
		{"SELECT `Id`, `Canary9824", "SELECT `Id`, ?", true},
		{"SELECT `Id`, `bad\\q`, `Canary9824`", "SELECT `Id`, ?", true},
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
