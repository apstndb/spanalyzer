package querycli

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

func TestResolveProfileStatisticsPackage(t *testing.T) {
	env := func(value string) func(string) string {
		return func(name string) string {
			if name != profileStatisticsPackageEnv {
				t.Fatalf("read %s", name)
			}
			return value
		}
	}
	for _, tc := range []struct {
		name, flag, env, want, source string
	}{
		{"none", "", "", "", profileOptimizerSourceNone},
		{"flag wins", " analyze_1 ", "auto_2", "analyze_1", profileOptimizerSourceFlag},
		{"environment", "", "auto_2", "auto_2", profileOptimizerSourceEnvironment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := profileOptimizerRequest{Version: "9", Source: profileOptimizerSourceFlag}
			if err := r.resolveStatisticsPackage(tc.flag, env(tc.env)); err != nil {
				t.Fatal(err)
			}
			if r.StatisticsPackage != tc.want || r.StatisticsPackageSource != tc.source || r.Version != "9" {
				t.Fatalf("request = %+v", r)
			}
			opts := r.queryOptions()
			if opts.GetOptimizerStatisticsPackage() != tc.want || opts.GetOptimizerVersion() != "9" {
				t.Fatalf("options = %v", opts)
			}
		})
	}
	var r profileOptimizerRequest
	if err := r.resolveStatisticsPackage("x; DROP", env("")); err == nil || !strings.Contains(err.Error(), "--optimizer-statistics-package") {
		t.Fatalf("err = %v", err)
	}
	if err := r.resolveStatisticsPackage("", env("a b")); err == nil || !strings.Contains(err.Error(), profileStatisticsPackageEnv) {
		t.Fatalf("err = %v", err)
	}
	// Report-only values and version aliases cannot select a package, in any
	// case. The alias latest is valid. An invalid flag takes precedence over the environment.
	for _, tc := range []struct{ flag, env, err string }{
		{"not_pinned", "", "--optimizer-statistics-package"},
		{"NOT_RECORDED", "", "--optimizer-statistics-package"},
		{"per_database", "", "--optimizer-statistics-package"},
		{"Mixed", "", "--optimizer-statistics-package"},
		{"latest_version", "", "--optimizer-statistics-package"},
		{"DEFAULT_VERSION", "", "--optimizer-statistics-package"},
		{"", "not_pinned", profileStatisticsPackageEnv},
		{"", "latest_version", profileStatisticsPackageEnv},
		{"mixed", "analyze_ok", "--optimizer-statistics-package"},
		{"latest", "not_pinned", ""},
		{"LATEST", "", ""},
		{"", "latest", ""},
		{"auto_future_name", "", ""},
	} {
		var r profileOptimizerRequest
		err := r.resolveStatisticsPackage(tc.flag, env(tc.env))
		if tc.err == "" {
			if err != nil {
				t.Errorf("%q/%q: %v", tc.flag, tc.env, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err+" ") || !strings.Contains(err.Error(), "not an optimizer statistics package") {
			t.Errorf("%q/%q: err = %v", tc.flag, tc.env, err)
		}
	}
	// Neither a version nor a package sends no options at all.
	if opts := (profileOptimizerRequest{}).queryOptions(); opts != nil {
		t.Fatalf("options = %v", opts)
	}
	if opts := (profileOptimizerRequest{}).queryOptionsFor("analyze_x"); opts.GetOptimizerStatisticsPackage() != "analyze_x" || opts.GetOptimizerVersion() != "" {
		t.Fatalf("options = %v", opts)
	}
}

// Fixture analyze replaces the package with each database's own; an explicit
// package names another database's package and conflicts. The version stays
// independent.
func TestProfileFixtureAnalyzeRequest(t *testing.T) {
	base := profileOptimizerRequest{Version: "8", Source: profileOptimizerSourceFlag, StatisticsPackageSource: profileOptimizerSourceNone}
	same, err := base.withFixtureAnalyze(false)
	if err != nil || same != base {
		t.Fatalf("no analyze = %+v, %v", same, err)
	}
	analyzed, err := base.withFixtureAnalyze(true)
	if err != nil || analyzed.StatisticsPackageSource != profileOptimizerSourceFixtureAnalyze || analyzed.StatisticsPackage != "" || analyzed.Version != "8" {
		t.Fatalf("analyze = %+v, %v", analyzed, err)
	}
	for source, name := range map[string]string{profileOptimizerSourceFlag: "--optimizer-statistics-package", profileOptimizerSourceEnvironment: profileStatisticsPackageEnv} {
		pinned := base
		pinned.StatisticsPackage, pinned.StatisticsPackageSource = "analyze_x", source
		if _, err := pinned.withFixtureAnalyze(true); err == nil || !strings.Contains(err.Error(), name+" conflicts with fixture analyze") {
			t.Fatalf("%s: err = %v", source, err)
		}
	}
	receipt := newProfileOptimizerObserver(analyzed).receipt(true)
	if receipt.Requested.StatisticsPackage != profileStatisticsPackagePerDatabase || receipt.Requested.StatisticsPackageSource != profileOptimizerSourceFixtureAnalyze ||
		receipt.CommitProbes.StatisticsPackageSent != "not_pinned" || receipt.CommitProbes.VersionSent != "8" {
		t.Fatalf("receipt = %+v %+v", receipt.Requested, receipt.CommitProbes)
	}

	// The fixture field opts in and is part of the fixture digest.
	dir := t.TempDir()
	path := dir + "/fixture.json"
	writeTestFile(t, path, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":["INSERT INTO T (Id) VALUES (1)"],"analyze":true}`)
	fixture, err := readProfileFixture(path, false)
	if err != nil || !fixture.Analyze {
		t.Fatalf("fixture = %+v, %v", fixture, err)
	}
	writeTestFile(t, path, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64) PRIMARY KEY (Id)"],"seed":["INSERT INTO T (Id) VALUES (1)"]}`)
	plain, err := readProfileFixture(path, false)
	if err != nil || plain.Analyze || plain.digest == fixture.digest {
		t.Fatalf("plain = %+v, %v", plain, err)
	}
}

func TestProfileStatisticsPackageHints(t *testing.T) {
	pair := func(baseline, execution string) []preparedProfilePair {
		t.Helper()
		p, err := prepareProfilePair(profileWorkloadPair{CaseID: "c", Baseline: baseline, BaselineExecution: execution, Candidate: "SELECT Id FROM T WHERE Id = @id", Bindings: profileBindings{
			"id": {Type: json.RawMessage(`{"code":"INT64"}`), Value: json.RawMessage(`"1"`)},
		}}, true)
		if err != nil {
			t.Fatal(err)
		}
		return []preparedProfilePair{p}
	}
	pinned := profileOptimizerRequest{StatisticsPackage: "analyze_a", StatisticsPackageSource: profileOptimizerSourceFlag}
	analyze := profileOptimizerRequest{StatisticsPackageSource: profileOptimizerSourceFixtureAnalyze}
	unpinned := profileOptimizerRequest{StatisticsPackageSource: profileOptimizerSourceNone}
	const plain = "SELECT Id FROM T WHERE Id = @id"
	for _, tc := range []struct {
		name, baseline, execution string
		request                   profileOptimizerRequest
		want                      string
	}{
		{"same package", "@{OPTIMIZER_STATISTICS_PACKAGE=analyze_a} " + plain, "", pinned, ""},
		// Spanner resolves both spellings to the same package.
		{"same package upper case", "@{OPTIMIZER_STATISTICS_PACKAGE=ANALYZE_A} " + plain, "", pinned, ""},
		{"utc suffix case", "@{OPTIMIZER_STATISTICS_PACKAGE=analyze_20261214_02_13_51utc} " + plain, "",
			profileOptimizerRequest{StatisticsPackage: "analyze_20261214_02_13_51UTC", StatisticsPackageSource: profileOptimizerSourceFlag}, ""},
		{"other package differing only after case", "@{OPTIMIZER_STATISTICS_PACKAGE=ANALYZE_AB} " + plain, "", pinned, "OPTIMIZER_STATISTICS_PACKAGE=ANALYZE_AB conflicts"},
		{"analyze rejects matching case variant", "@{OPTIMIZER_STATISTICS_PACKAGE=ANALYZE_A} " + plain, "", analyze, "conflicts with fixture analyze"},
		{"other package", "@{OPTIMIZER_STATISTICS_PACKAGE=auto_b} " + plain, "", pinned, "OPTIMIZER_STATISTICS_PACKAGE=auto_b conflicts with the requested optimizer statistics package analyze_a"},
		{"execution_sql conflict", plain, "@{OPTIMIZER_STATISTICS_PACKAGE=auto_b} " + plain, pinned, "OPTIMIZER_STATISTICS_PACKAGE=auto_b conflicts"},
		// The case SQL is not what ran when execution_sql is present.
		{"case sql hint not executed", "@{OPTIMIZER_STATISTICS_PACKAGE=auto_b} " + plain, plain, pinned, ""},
		{"analyze rejects any package hint", "@{OPTIMIZER_STATISTICS_PACKAGE=analyze_a} " + plain, "", analyze, "conflicts with fixture analyze"},
		{"analyze ignores version hint", "@{OPTIMIZER_VERSION=7} " + plain, "", analyze, ""},
		{"unpinned keeps hint", "@{OPTIMIZER_STATISTICS_PACKAGE=auto_b} " + plain, "", unpinned, ""},
		{"interval operand", "@{OPTIMIZER_STATISTICS_PACKAGE=auto_b} SELECT Id FROM T WHERE TIMESTAMP_ADD(Ts, INTERVAL Id DAY) > @id", "", pinned, "OPTIMIZER_STATISTICS_PACKAGE=auto_b conflicts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.request.checkHints(pair(tc.baseline, tc.execution))
			if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestProfileStatisticsPackageObserver(t *testing.T) {
	load := func(name any) *loadedProfile {
		t.Helper()
		p, err := loadProfile(editProfileFixture(t, t.TempDir(), "select_base", func(_, stats map[string]any) {
			queryStats := stats["queryStats"].(map[string]any)
			if name == nil {
				delete(queryStats, "optimizer_statistics_package")
			} else {
				queryStats["optimizer_statistics_package"] = name
			}
		}))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Unpinned captures report an empty name, which attests nothing.
	unpinned := newProfileOptimizerObserver(profileOptimizerRequest{Source: profileOptimizerSourceNone})
	for _, name := range []any{"", nil} {
		if err := unpinned.observe(load(name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := unpinned.receipt(false).Effective.StatisticsPackage; got != "not_recorded" {
		t.Fatalf("unpinned effective %s", got)
	}

	// A pinned request fails on any other or missing package, in any round.
	pinned := newProfileOptimizerObserver(profileOptimizerRequest{StatisticsPackage: "analyze_a", StatisticsPackageSource: profileOptimizerSourceFlag})
	for range 3 {
		if err := pinned.observe(load("analyze_a")); err != nil {
			t.Fatal(err)
		}
	}
	if got := pinned.receipt(false); got.Effective.StatisticsPackage != "analyze_a" || got.Requested.StatisticsPackage != "analyze_a" {
		t.Fatalf("pinned receipt %+v", got)
	}

	// A lower-case request matches the reported spelling. Spellings that
	// differ only in case count as one package, and the first reported
	// spelling is kept; each capture's metrics keep its own.
	spelled := newProfileOptimizerObserver(profileOptimizerRequest{StatisticsPackage: "analyze_20261214_02_13_51utc", StatisticsPackageSource: profileOptimizerSourceFlag})
	upper, lower := load("analyze_20261214_02_13_51UTC"), load("ANALYZE_20261214_02_13_51utc")
	for _, p := range []*loadedProfile{upper, lower} {
		if err := spelled.observe(p); err != nil {
			t.Fatal(err)
		}
	}
	if got := spelled.receipt(false).Effective.StatisticsPackage; got != "analyze_20261214_02_13_51UTC" {
		t.Fatalf("case-folded effective %s", got)
	}
	if got := lower.metrics().OptimizerStatisticsPackage.GetStringValue(); got != "ANALYZE_20261214_02_13_51utc" {
		t.Fatalf("metrics spelling %s", got)
	}
	if err := pinned.observe(load("auto_b")); err == nil || !strings.Contains(err.Error(), "reported optimizer statistics package auto_b, but analyze_a was requested") {
		t.Fatalf("err = %v", err)
	}
	if err := pinned.observe(load("")); err == nil || !strings.Contains(err.Error(), "no optimizer statistics package, but analyze_a was requested") {
		t.Fatalf("err = %v", err)
	}

	// An alias is sent but not enforced: Spanner reports the package it
	// resolved to.
	alias := newProfileOptimizerObserver(profileOptimizerRequest{StatisticsPackage: "latest", StatisticsPackageSource: profileOptimizerSourceFlag})
	for _, name := range []any{"auto_c", ""} {
		if err := alias.observe(load(name)); err != nil {
			t.Fatalf("alias %v: %v", name, err)
		}
	}
	if got := alias.receipt(false); got.Requested.StatisticsPackage != "latest" || got.Effective.StatisticsPackage != "not_recorded" {
		t.Fatalf("alias receipt %+v", got)
	}

	// Under fixture analyze each database expects its own package; the
	// aggregate describes the pins and the individual names stay in metrics.
	analyze := newProfileOptimizerObserver(profileOptimizerRequest{StatisticsPackageSource: profileOptimizerSourceFixtureAnalyze})
	baseline, candidate := load("analyze_a"), load("analyze_b")
	if err := analyze.observeOn(baseline, "analyze_a"); err != nil {
		t.Fatal(err)
	}
	if err := analyze.observeOn(candidate, "analyze_b"); err != nil {
		t.Fatal(err)
	}
	got := analyze.schemaReceipt(true)
	if got.Requested.StatisticsPackage != profileStatisticsPackagePerDatabase || got.Effective.StatisticsPackage != profileStatisticsPackagePerDatabase ||
		got.CommitProbes.StatisticsPackageSent != "not_pinned" {
		t.Fatalf("analyze receipt %+v", got)
	}
	if b, c := baseline.metrics().OptimizerStatisticsPackage.GetStringValue(), candidate.metrics().OptimizerStatisticsPackage.GetStringValue(); b != "analyze_a" || c != "analyze_b" {
		t.Fatalf("metrics packages %q %q", b, c)
	}
	// Equal generated names still refer to independent, confirmed pins.
	same := newProfileOptimizerObserver(analyze.request)
	if got := same.schemaReceipt(false).Effective.StatisticsPackage; got != "not_recorded" {
		t.Fatalf("no evidence: %q", got)
	}
	for range 2 {
		if err := same.observeOn(load("ANALYZE_A"), "analyze_a"); err != nil {
			t.Fatal(err)
		}
	}
	if got := same.schemaReceipt(false).Effective.StatisticsPackage; got != profileStatisticsPackagePerDatabase {
		t.Fatalf("same names: %q", got)
	}
	if got := same.receipt(false).Effective.StatisticsPackage; got != "ANALYZE_A" {
		t.Fatalf("single database: %q", got)
	}
	for _, tc := range []struct{ reported, pin string }{
		{"analyze_a", "analyze_b"}, {"", "analyze_b"}, {"analyze_a", ""}, {"analyze_a", "latest"},
	} {
		bad := newProfileOptimizerObserver(analyze.request)
		if err := bad.observeOn(load(tc.reported), tc.pin); err == nil {
			t.Fatalf("accepted reported %q, pin %q", tc.reported, tc.pin)
		}
	}
	for _, request := range []profileOptimizerRequest{{}, alias.request} {
		drift := newProfileOptimizerObserver(request)
		for _, name := range []string{"auto_a", "auto_b"} {
			if err := drift.observe(load(name)); err != nil {
				t.Fatal(err)
			}
		}
		if got := drift.schemaReceipt(false).Effective.StatisticsPackage; got != "mixed" {
			t.Fatalf("unpinned drift: %q", got)
		}
	}
}

// Recorded captures keep their reported optimizer fields and deletion counts
// per side. An absent counter is null and an explicit 0 stays "0".
func TestProfileMetricsDeletedRowsAndOptimizerFields(t *testing.T) {
	dir := t.TempDir()
	reported := editProfileFixture(t, dir, "select_base", func(_, stats map[string]any) {
		stats["queryStats"].(map[string]any)["deleted_rows_scanned"] = "980"
		stats["queryStats"].(map[string]any)["optimizer_statistics_package"] = "analyze_a"
		for _, node := range stats["queryPlan"].(map[string]any)["planNodes"].([]any) {
			if exec, ok := node.(map[string]any)["executionStats"].(map[string]any); ok {
				if deleted, ok := exec["deleted_rows"].(map[string]any); ok {
					deleted["total"] = "980"
				}
			}
		}
	})
	absent := editProfileFixture(t, t.TempDir(), "select_base", func(_, stats map[string]any) {
		delete(stats["queryStats"].(map[string]any), "deleted_rows_scanned")
		delete(stats["queryStats"].(map[string]any), "optimizer_version")
		for _, node := range stats["queryPlan"].(map[string]any)["planNodes"].([]any) {
			if exec, ok := node.(map[string]any)["executionStats"].(map[string]any); ok {
				delete(exec, "deleted_rows")
			}
		}
	})
	comparison, err := runProfileCompareJSON(t, reported, absent)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(comparison)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Baseline, Candidate struct {
			DeletedRowsScanned         *string `json:"deleted_rows_scanned"`
			OptimizerVersion           *string `json:"optimizer_version"`
			OptimizerStatisticsPackage *string `json:"optimizer_statistics_package"`
			Scans                      []struct {
				DeletedRows *string `json:"deleted_rows"`
			} `json:"scans"`
		}
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	b, c := out.Baseline, out.Candidate
	if b.DeletedRowsScanned == nil || *b.DeletedRowsScanned != "980" || b.OptimizerVersion == nil || *b.OptimizerVersion != "9" ||
		b.OptimizerStatisticsPackage == nil || *b.OptimizerStatisticsPackage != "analyze_a" || len(b.Scans) == 0 || b.Scans[0].DeletedRows == nil || *b.Scans[0].DeletedRows != "980" {
		t.Fatalf("baseline %s", data)
	}
	// The unedited fixture reports an empty package, which is null like an
	// absent one.
	if c.DeletedRowsScanned != nil || c.OptimizerVersion != nil || c.OptimizerStatisticsPackage != nil || len(c.Scans) == 0 || c.Scans[0].DeletedRows != nil {
		t.Fatalf("candidate %s", data)
	}
	for _, key := range []string{`"deleted_rows_scanned":null`, `"deleted_rows":null`, `"optimizer_version":null`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("missing %s in %s", key, data)
		}
	}

	// An explicit zero is kept as reported.
	zero, err := loadProfile(profileFixture("select_base"))
	if err != nil {
		t.Fatal(err)
	}
	m := zero.metrics()
	if m.DeletedRowsScanned.GetStringValue() != "0" || m.Scans[0].DeletedRows.GetStringValue() != "0" {
		t.Fatalf("zero metrics %+v", m)
	}
}

func TestAnalyzeProfileDatabase(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []string
		want          string
		err           string
	}{
		{"one new", []string{"auto_1"}, []string{"auto_1", "analyze_20261214_02_13_51UTC"}, "analyze_20261214_02_13_51UTC", ""},
		// An automatic package created concurrently is never selected.
		{"concurrent auto", nil, []string{"auto_2", "analyze_x"}, "analyze_x", ""},
		{"earlier analyze kept", []string{"analyze_old"}, []string{"analyze_old", "analyze_new"}, "analyze_new", ""},
		{"auto only", nil, []string{"auto_2"}, "", "created 0 analyze_* statistics packages"},
		{"none", []string{"analyze_old"}, []string{"analyze_old"}, "", "created 0 analyze_* statistics packages"},
		{"two", nil, []string{"analyze_a", "analyze_b"}, "", "created 2 analyze_* statistics packages"},
		{"irregular name", nil, []string{"analyze_x; DROP TABLE T"}, "", "unexpected name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lists := [][]string{tc.before, tc.after}
			var ddl []string
			got, err := analyzeProfileDatabase(func() ([]string, error) {
				next := lists[0]
				lists = lists[1:]
				return next, nil
			}, func(statement string) error {
				ddl = append(ddl, statement)
				return nil
			})
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || len(ddl) != 1 {
					t.Fatalf("got %q, err %v, ddl %v", got, err, ddl)
				}
				return
			}
			if err != nil || got != tc.want || !slices.Equal(ddl, []string{"ANALYZE", "ALTER STATISTICS " + tc.want + " SET OPTIONS (allow_gc=false)"}) {
				t.Fatalf("got %q, err %v, ddl %v", got, err, ddl)
			}
		})
	}
	// Failures name the step and issue no later DDL.
	if _, err := analyzeProfileDatabase(func() ([]string, error) { return nil, errors.New("denied") }, func(string) error {
		t.Fatal("DDL after a failed inventory")
		return nil
	}); err == nil || !strings.Contains(err.Error(), "before ANALYZE: denied") {
		t.Fatalf("err = %v", err)
	}
	calls := 0
	if _, err := analyzeProfileDatabase(func() ([]string, error) { return nil, nil }, func(string) error {
		calls++
		return errors.New("timeout")
	}); err == nil || !strings.Contains(err.Error(), "fixture ANALYZE: timeout") || calls != 1 {
		t.Fatalf("err = %v, calls %d", err, calls)
	}
}

// A nested schema matrix borrows the fixture matrix's runtime and plans no
// runtime of its own; its other work is unchanged.
func TestPlanProfileSchemaMatrixBorrowedRuntime(t *testing.T) {
	prepared := profileMatrixInputs(t, &profileSchedule{Warmup: 1, Repeat: 2, Order: profileAlternatingOrder})
	owned, borrowed := planProfileSchemaMatrix(prepared, 1), planProfileSchemaMatrix(prepared, 0)
	if owned.work.Runtimes != 1 || borrowed.work.Runtimes != 0 {
		t.Fatalf("owned %+v, borrowed %+v", owned.work, borrowed.work)
	}
	borrowed.work.Runtimes = 1
	if borrowed.work != owned.work {
		t.Fatalf("owned %+v, borrowed %+v", owned.work, borrowed.work)
	}
}

// Fixture seed DML and the seed check accept expression-valued INTERVAL
// operands; capture pairs do too.
func TestProfileIntervalOperands(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/fixture.json"
	writeTestFile(t, path, `{"version":"v1alpha1","ddl":["CREATE TABLE T (Id INT64, Ts TIMESTAMP) PRIMARY KEY (Id)"],`+
		`"seed":["INSERT INTO T (Id, Ts) SELECT n, TIMESTAMP_ADD(TIMESTAMP '2026-01-01T00:00:00Z', INTERVAL DIV(n, 5) DAY) FROM UNNEST(GENERATE_ARRAY(1, 10)) AS n"],`+
		`"seed_check":{"sql":"SELECT Id FROM T WHERE Ts < TIMESTAMP_ADD(TIMESTAMP '2026-01-01T00:00:00Z', INTERVAL (Id + 1) * 2 HOUR)"}}`)
	if _, err := readProfileFixture(path, false); err != nil {
		t.Fatal(err)
	}
	p, err := prepareProfilePair(profileWorkloadPair{CaseID: "c",
		Baseline:  "UPDATE T SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id MINUTE) WHERE Id = @id THEN RETURN Id",
		Candidate: "UPDATE T SET Ts = TIMESTAMP_ADD(Ts, INTERVAL Id MINUTE) WHERE Id = @id THEN RETURN Id",
		Bindings:  profileBindings{"id": {Type: json.RawMessage(`{"code":"INT64"}`), Value: json.RawMessage(`"1"`)}},
	}, true)
	if err != nil || p.dml != "UPDATE" {
		t.Fatalf("pair = %+v, %v", p, err)
	}
	if returning, err := profilecheck.ThenReturn(p.Baseline); err != nil || !returning {
		t.Fatalf("returning = %v, %v", returning, err)
	}
	// Two statements remain rejected.
	if _, err := prepareProfilePair(profileWorkloadPair{CaseID: "c",
		Baseline: "SELECT DATE_ADD(D, INTERVAL Id DAY) FROM T; SELECT 1", Candidate: "SELECT 1",
		Bindings: profileBindings{},
	}, true); err == nil {
		t.Fatal("accepted two statements")
	}
}
