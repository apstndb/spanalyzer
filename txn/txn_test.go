package txn_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/txn"
)

const (
	r1       = `{"round":1,"affected_rows":1,"commit_code":"OK","dml_ms":580,"commit_ms":2,"outstanding_before_holder_release":false}`
	r2       = `{"round":2,"affected_rows":1,"commit_code":"OK","dml_ms":3,"commit_ms":650,"outstanding_before_holder_release":true,"after_holder_release_ms":0}`
	extra    = `"dml_code":"OK","holder_open_at_commit":true,"dml_outstanding_at_550ms":false,`
	identity = `"case":"point","holder_sql":"SELECT secret FROM T","writer_sql":"UPDATE T SET k = 'private'","holder_profile":true,"holder_rows_scanned":"0","holder_value":"sensitive","after_key":"classified","after_duration":1`
	item     = `{` + identity + `,"samples":[` + r1 + `,` + r2 + `]}`
	omni     = `{"contests":{"hold_observation_ms":550,"ascending_index_only":[` + item + `],"seed_rows":100}}`
)

func managed() string {
	return strings.NewReplacer(
		"ascending_index_only", "ascending_only",
		`"samples"`, `"omni_commit_wait_count":99,"managed_samples"`,
		`"round":`, extra+`"round":`,
		`,"seed_rows":100`, "",
	).Replace(omni)
}

func ExampleCompare() {
	result, err := txn.Compare([]byte(managed()), []byte(omni))
	if err != nil {
		panic(err)
	}
	fmt.Println(result.Match, result.Paired, result.Pending.Both, result.Pending.Neither)
	// Output: true 2 1 1
}

func TestControlReports(t *testing.T) {
	attach := func(metadata string) []byte { return []byte(`{"measurement":{` + metadata + `},` + omni[1:]) }
	const fixture = `"fixture":"songs-order-limit-v1alpha"`
	const failure = `,"control_failures":[{"case":"private","layout":"ascending_index_only","round":1}]`
	good := attach(fixture + `,"control_failures":[]`)
	bad := attach(fixture + failure)
	for _, tc := range []struct {
		a, b []byte
		want bool
	}{
		{good, good, true}, {good, []byte(omni), true},
		{good, bad, false}, {bad, good, false}, {bad, bad, false},
	} {
		c, err := txn.Compare(tc.a, tc.b)
		if err != nil || !c.Match || c.PassesCheck() != tc.want {
			t.Fatalf("check %v, comparison=%v, error=%v", tc.want, c, err)
		}
	}
	c, err := txn.Compare([]byte(omni), good)
	if err != nil || c.Baseline.ControlFailures != nil || c.Candidate.ControlFailures == nil || *c.Candidate.ControlFailures != 0 {
		t.Fatal(c, err)
	}
	for _, invalid := range []string{
		fixture,
		`"fixture":"songs-order-limit-v2"`,
		`"fixture":"other"`,
		`"fixture":"  ","control_failures":[]`,
		fixture + `,"control_failures":null`,
		fixture + failure + failure,
		fixture + `,"CONTROL_FAILURES":[]`,
		fixture + `,"control_failures":[null]`,
	} {
		if _, err := txn.Inspect(attach(invalid)); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
}

func TestObservationGranularity(t *testing.T) {
	for _, input := range []string{omni, managed()} {
		got, err := txn.Inspect([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		c := got.Cases[0]
		if got.WindowMS != 550 || got.Totals.Cases != 1 || got.Totals.Pending != 1 || got.Totals.Rounds != 2 || c.HolderRowsScanned == nil || *c.HolderRowsScanned != 0 {
			t.Fatal(got)
		}
		if c.Rounds[0].AfterReleaseMS != nil || c.Rounds[1].AfterReleaseMS == nil || *c.Rounds[1].AfterReleaseMS != 0 {
			t.Fatal("missing duration conflated with zero")
		}
		if input == omni {
			if got.Totals.DMLPending != nil || got.Totals.DMLObserved != 0 || c.Rounds[0].DMLPending != nil || got.SeedRows == nil || *got.SeedRows != 100 {
				t.Fatal(got)
			}
		} else if got.Totals.DMLPending == nil || *got.Totals.DMLPending != 0 || got.Totals.DMLObserved != 2 || got.SeedRows != nil {
			t.Fatal(got)
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"secret", "private", "sensitive", "classified"} {
			if strings.Contains(string(b), s) {
				t.Fatal("exposed source data")
			}
		}
	}
}

func TestDuringRollback(t *testing.T) {
	input := strings.Replace(omni, `"after_holder_release_ms":0`, `"after_holder_release_ms":-1,"holder_release":"rollback OK"`, 1)
	report, err := txn.Inspect([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	row := report.Cases[0].Rounds[1]
	if row.AfterReleaseMS == nil || *row.AfterReleaseMS != -1 || row.HolderRelease == nil || *row.HolderRelease != "rollback OK" || row.HolderOpen != nil || !row.Pending {
		t.Fatalf("lost original release evidence: %+v", row)
	}
}

func TestPairing(t *testing.T) {
	a := strings.Replace(managed(), "ascending_only", "both_indexes", 1)
	b := strings.Replace(omni, "ascending_index_only", "both_index_directions", 1)
	b = strings.Replace(b, r1+","+r2, r2+","+r1, 1)
	b = strings.Replace(b, `"commit_ms":2`, `"commit_ms":1000`, 1)
	equal, err := txn.Compare([]byte(a), []byte(b))
	if err != nil || !equal.Match || equal.Pending != (txn.PendingMatrix{Both: 1, Neither: 1}) {
		t.Fatalf("%+v %v", equal, err)
	}
	// Swap two observations while preserving every aggregate count.
	b = strings.NewReplacer("release\":true", "release\":false", "release\":false", "release\":true").Replace(b)
	d, err := txn.Compare([]byte(a), []byte(b))
	if err != nil || d.Match || d.Pending != (txn.PendingMatrix{CandidateOnly: 1, BaselineOnly: 1}) || len(d.Cases[0].Changed) != 2 || d.Cases[0].Changed[0].Number != 1 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestIdentityAndMissingRounds(t *testing.T) {
	for _, e := range []struct{ old, new string }{
		{"point", "renamed"}, {"SELECT", "SELECT "}, {"private", "other"},
		{"ascending_index_only", "both_index_directions"}, {`"holder_profile":true,"holder_rows_scanned":"0"`, `"holder_profile":false`},
	} {
		b := strings.Replace(omni, e.old, e.new, 1)
		d, err := txn.Compare([]byte(omni), []byte(b))
		if err != nil || d.Match || d.Paired != 0 || len(d.Cases) != 2 {
			t.Errorf("%+v: %+v %v", e, d, err)
		}
	}
	b := strings.Replace(omni, `"round":1`, `"round":3`, 1)
	d, err := txn.Compare([]byte(omni), []byte(b))
	if err != nil || d.Match || d.Paired != 1 || !slices.Equal(d.Cases[0].BaselineOnly, []int{1}) || !slices.Equal(d.Cases[0].CandidateOnly, []int{3}) {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestChangedFields(t *testing.T) {
	b := strings.NewReplacer(
		`"after_duration":1`, `"after_duration":2`, "sensitive", "different",
		`"holder_rows_scanned":"0"`, `"holder_rows_scanned":"1"`,
		`"commit_code":"OK"`, `"commit_code":"Aborted"`, `"affected_rows":1`, `"affected_rows":0`,
		`"dml_code":"OK"`, `"dml_code":"Aborted"`, `"holder_open_at_commit":true`, `"holder_open_at_commit":false`,
		`"dml_outstanding_at_550ms":false`, `"dml_outstanding_at_550ms":true`,
	).Replace(managed())
	d, err := txn.Compare([]byte(managed()), []byte(b))
	if err != nil || d.Match || d.Paired != 2 || len(d.Cases[0].Changed) != 2 {
		t.Fatalf("%+v %v", d, err)
	}
	c := d.Cases[0]
	if !slices.Equal(c.Differences, []string{"readback", "holder_value", "holder_rows_scanned"}) || !slices.Equal(c.Changed[0].Fields, []string{"commit_code", "affected_rows", "dml_code", "dml_outstanding_at_550ms", "holder_open_at_commit"}) {
		t.Fatalf("%+v", c)
	}
}

func TestInvalidEvidence(t *testing.T) {
	const flag = `"outstanding_before_holder_release":false`
	for _, bad := range []string{
		"", "{}", omni + "{}", strings.Replace(omni, "secret", "\xff", 1),
		strings.Replace(omni, `"contests":`, `"contests":{},"contests":`, 1),
		strings.Replace(omni, `"contests":`, `"Contests":{},"contests":`, 1),
		strings.Replace(omni, `"seed_rows":100`, `"both_indexes":[`+item+`]`, 1),
		strings.Replace(omni, item, item+","+item, 1),
		strings.Replace(omni, r2, r1, 1),
		strings.Replace(omni, r1+","+r2, "", 1),
		strings.Replace(omni, flag, `"secret":false`, 1),
		strings.Replace(omni, flag, flag+","+flag, 1),
		strings.Replace(omni, flag, flag+`,"Outstanding_before_holder_release":true`, 1),
		strings.Replace(omni, flag, `"outstanding_before_holder_release":null`, 1),
		strings.Replace(omni, flag, `"outstanding_before_holder_release":"false"`, 1),
		strings.Replace(omni, `"holder_rows_scanned":"0"`, `"holder_rows_scanned":"-1"`, 1),
		strings.Replace(omni, `"commit_ms":2`, `"commit_ms":-1`, 1),
		strings.Replace(omni, `"round":1`, `"round":0`, 1),
		strings.Replace(managed(), extra, "", 1),
	} {
		r, err := txn.Inspect([]byte(bad))
		if err == nil || !reflect.DeepEqual(r, txn.Report{}) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("error %v, report %+v", err, r)
		}
	}
	for _, input := range []string{"{}", strings.Replace(omni, "550", "551", 1), strings.Replace(omni, "100", "101", 1)} {
		if _, err := txn.Compare([]byte(omni), []byte(input)); err == nil {
			t.Error("accepted incompatible candidate")
		}
	}
}
