package querycli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestDDLPhasePreflight(t *testing.T) {
	dir := t.TempDir()
	add := filepath.Join(dir, "add.sql")
	writeTestFile(t, add, "ALTER TABLE T ADD COLUMN Flag BOOL AS (IF(DeletedAt IS NULL, TRUE, NULL)) STORED; CREATE NULL_FILTERED INDEX Ix ON T(Flag); ALTER INDEX Ix ADD STORED COLUMN DeletedAt;")
	f := profilePhaseFlags{}
	fs := flag.NewFlagSet("phases", flag.ContinueOnError)
	f.bind(fs)
	if err := fs.Parse([]string{"--phase-ddl", add, "--phase-ddl", ":analyze"}); err != nil {
		t.Fatal(err)
	}
	plan, err := f.prepare(fs, 1, "pairs", "work")
	if err != nil || plan.wait != 3*time.Minute || len(plan.steps) != 3 || len(plan.steps[1].statements) != 3 || plan.steps[1].digest == "" || plan.steps[2].digest != "" {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	for _, s := range []string{"", "DELETE FROM T WHERE TRUE", "DROP INDEX Ix", "CREATE TABLE T (X INT64) PRIMARY KEY (X)", "ALTER TABLE T DROP COLUMN X", "ALTER INDEX Ix DROP STORED COLUMN DeletedAt", "ALTER TABLE T ADD COLUMN IF NOT EXISTS X STRING(MAX)", "CREATE INDEX IF NOT EXISTS Ix ON T(Y)", "CREATE INDEX Ix ON T(X); DROP TABLE T"} {
		writeTestFile(t, add, s)
		if _, err := f.prepare(fs, 1, "pairs", "work"); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, tc := range [][]string{
		{"--phase-wait=0"}, {"--phase-ddl", " "}, {"--phase-ddl", ":analyze"},
		{"--capture", "w", "--database", "external", "--phase-ddl", ":analyze"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--phase-wait=-1s"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--fixture", "f"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--baseline-ddl", "b", "--candidate-ddl", "c"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--measurement-purpose", "performance"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--repeat", "1"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--optimizer-versions", "4,9"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--rewrites", "r"},
		{"--fixture", "f", "--capture", "w", "--phase-ddl", ":analyze", "--optimizer-statistics-package", "pkg"},
	} {
		var out bytes.Buffer
		err := runProfileCompare("profile compare", tc, &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "phase") || out.Len() != 0 {
			t.Errorf("%v: %v %s", tc, err, out.String())
		}
	}
}

func TestDDLPhaseRequirements(t *testing.T) {
	d := t.TempDir()
	paths := func(name, content string) string {
		p := filepath.Join(d, name+".json")
		writeTestFile(t, p, content)
		return p
	}
	const fixture = `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY(Id)"],"seed_commits":[["INSERT INTO T(Id) VALUES(1)"]],"analyze":true,"seed_check":{"sql":"SELECT Id FROM T"}}`
	const work = `{"version":"v1alpha1","pairs":[{"case_id":"new","baseline_sql":"SELECT Id FROM T","candidate_sql":"SELECT Id FROM T@{FORCE_INDEX=NewIndex}","bindings":{}}]}`
	opts := profileSeededOptions{Phases: &profilePhasePlan{}}
	for _, tc := range [][3]string{
		{fixture, work, ""},
		{strings.Replace(fixture, "true", "false", 1), work, "seed_check"},
		{strings.Replace(fixture, `,"seed_check":{"sql":"SELECT Id FROM T"}`, "", 1), work, "seed_check"},
		{strings.Replace(fixture, `"seed_check"`, `"analyze_after_seed_commit":0,"seed_check"`, 1), work, "last seed commit"},
		{fixture, strings.ReplaceAll(strings.ReplaceAll(work, "@{FORCE_INDEX=NewIndex}", ""), "SELECT Id FROM T", "DELETE FROM T WHERE TRUE"), "read-only"},
		{fixture, strings.Replace(work, "SELECT Id FROM T", "@{OPTIMIZER_STATISTICS_PACKAGE='old'} SELECT Id FROM T", 1), "OPTIMIZER_STATISTICS_PACKAGE"},
	} {
		opts.FixturePath = paths("f", tc[0])
		opts.WorkloadPath = paths("p", tc[1])
		_, err := prepareSeededProfiles(opts)
		if tc[2] == "" && err != nil || tc[2] != "" && (err == nil || !strings.Contains(err.Error(), tc[2])) {
			t.Errorf("want %q got %v", tc[2], err)
		}
	}
}

func TestPhaseWorkload(t *testing.T) {
	pairs := []preparedProfilePair{{profileWorkloadPair: profileWorkloadPair{Baseline: "a", BaselineExecution: "b", Candidate: "c", CandidateExecution: "d"}}}
	before := phaseWorkload(pairs, true)
	after := phaseWorkload(pairs, false)
	if before[0].Candidate != "a" || before[0].CandidateExecution != "b" || after[0].Candidate != "c" || after[0].CandidateExecution != "d" {
		t.Fatal("phase reused the wrong SQL")
	}
}

func TestDDLPhaseSequence(t *testing.T) {
	plan := &profilePhasePlan{steps: []profileSchemaDDL{{}, {digest: "add", statements: []string{"add", "index"}}, {}}}
	for _, tc := range []struct{ name, want string }{
		{"ok", "ok"}, {"ddl", "ddl_failed"}, {"analyze", "analyze_failed"}, {"repeat", "invalid_package"}, {"auto", "invalid_package"},
		{"seed", "seed_check_failed"}, {"changed", "seed_changed"}, {"capture", "comparison_failed"}, {"verify", "seed_recheck_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			mark := func(e string) { events = append(events, e) }
			count := 0
			secret := status.Error(codes.InvalidArgument, "private sql")
			ops := profilePhaseOps{
				apply: func(sql string) error {
					mark(sql)
					if tc.name == "ddl" && sql == "index" {
						return secret
					}
					return nil
				},
				analyze: func() (string, error) {
					mark("pin")
					count++
					if count == 2 {
						switch tc.name {
						case "analyze":
							return "", secret
						case "repeat":
							return "analyze_1", nil
						case "auto":
							return "auto_x", nil
						}
					}
					return fmt.Sprintf("analyze_%d", count), nil
				},
				seed: func() (*profileSeedCheckReceipt, error) {
					mark("seed")
					if tc.name == "seed" && count == 2 {
						return nil, secret
					}
					s := &profileSeedCheckReceipt{Rows: 2, RowsSHA256: "rows"}
					if tc.name == "changed" && count == 2 {
						s.RowsSHA256 = "other"
					}
					return s, nil
				},
				capture: func(p *profilePhase, ddl []string) error {
					mark("capture")
					want := []string{"table"}
					if count > 1 {
						want = append(want, "add", "index")
					}
					if !slices.Equal(ddl, want) || p.Number+1 != count || p.FrozenAt == nil || p.Package == "" || p.CaptureAfterUS == nil {
						t.Fatalf("%v: %+v", ddl, p)
					}
					if tc.name == "capture" && count == 2 {
						return secret
					}
					return nil
				},
				verify: func(*profileSeedCheckReceipt) error {
					mark("verify")
					if tc.name == "verify" && count == 2 {
						return secret
					}
					return nil
				},
			}
			report, err := plan.run(t.Context(), []string{"table"}, ops)
			if err != nil || report.Complete != (tc.name == "ok") || report.Phases[1].Status != tc.want || report.Phases[0].Status != "ok" {
				t.Fatalf("got %+v, %v", report, err)
			}
			if tc.name == "ok" {
				want := []string{"pin", "seed", "capture", "verify", "add", "index", "pin", "seed", "capture", "verify", "pin", "seed", "capture", "verify"}
				if !reflect.DeepEqual(events, want) || report.Phases[2].Kind != "analyze_only" || !report.Phases[2].SeedCheck.UnchangedAfterWorkload {
					t.Fatalf("wrong sequence: %v, %+v", events, report)
				}
			} else {
				if report.Phases[2].Status != "not_run" || count > 2 {
					t.Fatal("ran beyond failure")
				}
				if tc.name == "ddl" && (report.Phases[1].Confirmed != 1 || report.Phases[1].ErrorCode != "InvalidArgument" || count != 1) {
					t.Fatal("unconfirmed DDL or ANALYZE counted")
				}
				if tc.name == "capture" && events[len(events)-1] != "verify" {
					t.Fatal("skipped seed recheck")
				}
			}
			trial := newProfileMeasurement(measurementFlags{purpose: "work", jobs: 1}, 1)
			_, err = trial.capture("", func() (any, error) { return profileBatchComparison{DDLPhases: report}, nil })
			if err != nil || (trial.Status == "failed") == report.Complete {
				t.Fatalf("sidecar %v %v", trial, err)
			}
			raw, err := json.Marshal(report)
			if err != nil || bytes.Contains(raw, []byte("private")) {
				t.Fatalf("%s %v", raw, err)
			}
		})
	}
}

func TestDDLPhaseOperationContextCode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{context.DeadlineExceeded, "DeadlineExceeded"},
		{context.Canceled, "Canceled"},
		{errors.New("unknown"), ""},
	} {
		var phase profilePhase
		phase.fail("ddl_failed", fmt.Errorf("private SQL: %w", tc.err))
		if phase.ErrorCode != tc.code {
			t.Errorf("code for %v: got %q, want %q", tc.err, phase.ErrorCode, tc.code)
		}
	}
}

func TestDDLPhaseComparisonReason(t *testing.T) {
	result := func(rows ...*structpb.ListValue) *profilecheck.Decoded {
		return &profilecheck.Decoded{Result: spannerpb.ResultSet{
			Metadata: &spannerpb.ResultSetMetadata{RowType: &spannerpb.StructType{
				Fields: []*spannerpb.StructType_Field{{Name: "secret", Type: &spannerpb.Type{Code: spannerpb.TypeCode_STRING}}},
			}}, Rows: rows,
		}}
	}
	_, mismatch := profilecheck.Compare(result(), result(&structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("secret")}}))
	if mismatch == nil {
		t.Fatal("accepted different result rows")
	}
	for _, tc := range []struct {
		cause        error
		optimizer    bool
		reason, code string
	}{
		{fmt.Errorf("secret: %w", mismatch), false, "result_multiset", ""},
		{errors.New("secret"), true, "optimizer_mismatch", ""},
		{status.Error(codes.InvalidArgument, "secret"), false, "capture_error", "InvalidArgument"},
	} {
		wrapped := failedProfilePair(2, tc.optimizer, tc.cause)
		if !errors.Is(wrapped, tc.cause) || wrapped.Error() != tc.cause.Error() {
			t.Fatal("changed the CLI error")
		}
		var phase profilePhase
		phase.fail("comparison_failed", wrapped)
		raw, err := json.Marshal(phase)
		if err != nil || phase.FailedPair != 2 || phase.ComparisonReason != tc.reason || phase.ErrorCode != tc.code || bytes.Contains(raw, []byte("secret")) {
			t.Errorf("failure %s, %v", raw, err)
		}
	}
}

func TestDDLPhaseWaitCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	plan := &profilePhasePlan{wait: time.Hour, steps: []profileSchemaDDL{{}}}
	ops := profilePhaseOps{analyze: func() (string, error) { cancel(); return "analyze_a", nil }}
	if _, err := plan.run(ctx, nil, ops); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
