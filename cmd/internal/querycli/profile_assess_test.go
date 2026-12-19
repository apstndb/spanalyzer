package querycli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProfileAssessmentBindsWindowAndScope(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	trial := profileFixtureTrial{Ordinal: 1, Status: "completed", StartUS: new(int64(100)), WallUS: new(int64(500))}
	trial.Databases = []*profileDatabaseTrial{{Role: "capture", Opened: true, OpenAndSeedUS: 50, Closed: new(true), CloseUS: new(int64(10))}}
	m := profileMeasurement{RuntimeCloseUS: new(int64(20)), Status: "completed", StartedAt: start, WallUS: 1000, StartupUS: new(int64(50)), RuntimeClosed: new(true), Jobs: 1, Fixtures: []profileFixtureTrial{trial}}
	m.Environment.OwnedRuntime = true
	m.Environment.PeakFixtures = 1
	for _, change := range []func(*profileMeasurement){
		func(m *profileMeasurement) { m.RuntimeCloseUS = nil },
		func(m *profileMeasurement) { m.RuntimeCloseUS = new(int64(401)) },
		func(m *profileMeasurement) { m.StartupUS = new(int64(101)) },
		func(m *profileMeasurement) { m.Fixtures[0].Databases = nil },
		func(m *profileMeasurement) { m.Fixtures[0].Databases = []*profileDatabaseTrial{nil} },
		func(m *profileMeasurement) { m.Fixtures[0].Databases[0].Closed = new(false) },
		func(m *profileMeasurement) { m.Fixtures[0].Databases[0].CloseUS = new(int64(451)) },
	} {
		bad := m
		db := *trial.Databases[0]
		bad.Fixtures = []profileFixtureTrial{trial}
		bad.Fixtures[0].Databases = []*profileDatabaseTrial{&db}
		change(&bad)
		if err := validateOwnedMeasurement(bad); err == nil {
			t.Fatalf("unexpected complete lifecycle: %+v", bad)
		}
	}
	// Ignore an unverified assertion embedded in a receipt.
	m.Assessment.Isolation = "isolated"
	write := func(file string, v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		return planReportDigest(string(data))
	}
	in := filepath.Join(dir, "run.json")
	file := filepath.Join(dir, "window.json")
	zero := new(int64(0))
	good := machineObservations{MeasurementSHA256: write(in, m), From: start, Through: start.Add(time.Millisecond), ExclusiveMachine: new(true), OtherWorkloads: new(0), CPUQuotaMilli: new(int64(4000)), MemoryLimitBytes: new(int64(8 << 30)), ThrottledUS: zero, OOMKills: zero, PeakSwapBytes: zero, MemoryHighEvents: zero, MemoryMaxEvents: zero}
	args := []string{"--measurement", in, "--require-isolated"}
	var out, diag bytes.Buffer
	if code := AssessProfile(args, &out, &diag); code != 1 || !bytes.Contains(out.Bytes(), []byte("runtime_only")) || diag.Len() != 0 {
		t.Fatalf("no observer: status %d, %s %s", code, &out, &diag)
	}
	args = append(args, "--observations", file)
	for _, tc := range []struct {
		name, scope, pressure string
		modify                func(*machineObservations)
	}{
		{"exact", "isolated", "none_observed", func(*machineObservations) {}},
		{"CPU throttling", "isolated", "observed", func(o *machineObservations) { o.ThrottledUS = new(int64(2)) }},
		{"memory pressure", "isolated", "observed", func(o *machineObservations) { o.MemoryHighEvents = new(int64(5)) }},
		{"stalls without limit events", "isolated", "observed", func(o *machineObservations) { o.MemorySomeUS = new(int64(6)) }},
		{"unknown budget", "runtime_only", "none_observed", func(o *machineObservations) { o.CPUQuotaMilli = nil }},
		{"no pressure accounting", "runtime_only", "unknown", func(o *machineObservations) { o.OOMKills = nil }},
		{"sibling", "shared", "none_observed", func(o *machineObservations) { o.OtherWorkloads = new(1) }},
		{"wrong digest", "", "", func(o *machineObservations) { o.MeasurementSHA256 = "no" }},
		{"missing first nanosecond", "", "", func(o *machineObservations) { o.From = o.From.Add(1) }},
		{"missing last nanosecond", "", "", func(o *machineObservations) { o.Through = o.Through.Add(-1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := good
			tc.modify(&h)
			wantDigest := write(file, h)
			var stdout, stderr bytes.Buffer
			code := AssessProfile(args, &stdout, &stderr)
			if tc.scope == "" {
				if code != 1 || stdout.Len() != 0 || stderr.Len() == 0 {
					t.Fatalf("accepted invalid observation: %d %s %s", code, &stdout, &stderr)
				}
				return
			}
			var got measurementAssessment
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("%v %s", err, &stderr)
			}
			if (code == 0) != (tc.scope == "isolated") || got.Assessment.Isolation != tc.scope || got.Assessment.Pressure != tc.pressure || got.ObservationsSHA256 != wantDigest {
				t.Fatalf("%d %+v", code, got)
			}
		})
	}
	// Use a complete window so an error cannot come from a missing digest
	// or timestamp. JSON folds U+017F to S when matching struct fields.
	data, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	alias := bytes.Replace(data, []byte(`"exclusive_machine":true`),
		[]byte(`"exclusive_machine":false,"exclu\u017five_machine":true`), 1)
	for _, input := range []string{string(alias), `{"from":null,"From":null}`, `{"isolation":"isolated"}`, `{}{}`} {
		if err := os.WriteFile(file, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := assessProfileFiles(in, file); err == nil {
			t.Fatal("unexpected acceptance", input)
		}
	}
	m.Status = "timeout"
	write(in, m)
	if _, err := assessProfileFiles(in, ""); err == nil {
		t.Fatal("accepted failed measurement")
	}
	m.Status = "completed"
	trial.Ordinal = 2
	m.Fixtures = append(m.Fixtures, trial)
	write(in, m)
	if _, err := assessProfileFiles(in, ""); err == nil {
		t.Fatal("accepted contradicting fixture intervals")
	}
	m.Environment.PeakFixtures = 2
	m.Jobs = 2
	good.MeasurementSHA256 = write(in, m)
	write(file, good)
	got, err := assessProfileFiles(in, file)
	if err != nil || got.Assessment.Isolation != "shared" {
		t.Fatalf("observer overrode CLI: %+v %v", got, err)
	}
}
