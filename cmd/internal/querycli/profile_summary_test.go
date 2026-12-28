package querycli

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/apstndb/spanalyzer/profile"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProfileSampleSummary(t *testing.T) {
	str := structpb.NewStringValue
	num := structpb.NewNumberValue
	metrics := func(elapsed, cpu, rows *structpb.Value) profileMetrics {
		return profileMetrics{ElapsedTime: elapsed, CPUTime: cpu, RowsScanned: rows}
	}
	samples := []profileSample{
		// Mixed units normalize to milliseconds.
		{Round: 1, Baseline: metrics(str("1.5 msecs"), str("250 usecs"), str("10")), Candidate: metrics(str("0.002 secs"), nil, num(900))},
		{Round: 2, Baseline: metrics(str("0.5 msecs"), str("0.001 secs"), str("12")), Candidate: metrics(str("3 msecs"), str("bogus"), num(900))},
		{Round: 3, Baseline: metrics(str("2 secs"), str("1 msecs"), str("11")), Candidate: metrics(str("1.25 msecs"), nil, str("901"))},
		{Round: 4, Baseline: metrics(str("750 usecs"), str("1.25 msecs"), str("10")), Candidate: metrics(nil, nil, nil)},
	}
	got := summarizeProfileSamples(samples)
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"measured_rounds":4,"metrics_basis":"top_level_metrics_first_measured_round_summary_all_measured_rounds",` +
		// Sorted 0.5, 0.75, 1.5, 2000: the even median is (0.75+1.5)/2.
		`"baseline":{"elapsed_time_ms":{"valid":4,"missing":0,"invalid":0,"min":0.5,"median":1.125,"max":2000},` +
		`"cpu_time_ms":{"valid":4,"missing":0,"invalid":0,"min":0.25,"median":1,"max":1.25},` +
		`"rows_scanned":{"valid":4,"missing":0,"invalid":0,"min":10,"median":10.5,"max":12},"rows_scanned_stability":"varied","deleted_rows_scanned":{"valid":0,"missing":4,"invalid":0,"min":null,"median":null,"max":null}},` +
		// Sorted 1.25, 2, 3: the odd median is the middle value.
		`"candidate":{"elapsed_time_ms":{"valid":3,"missing":1,"invalid":0,"min":1.25,"median":2,"max":3},` +
		// Missing and invalid samples are counted, never read as zero.
		`"cpu_time_ms":{"valid":0,"missing":3,"invalid":1,"min":null,"median":null,"max":null},` +
		`"rows_scanned":{"valid":3,"missing":1,"invalid":0,"min":900,"median":900,"max":901},"rows_scanned_stability":"incomplete","deleted_rows_scanned":{"valid":0,"missing":4,"invalid":0,"min":null,"median":null,"max":null}},` +
		// The candidate misses one elapsed time and has no valid CPU time, so
		// neither overlap is asserted.
		`"timing_overlap":{"elapsed_time_ms":null,"cpu_time_ms":null}}`
	if string(data) != want {
		t.Fatalf("summary:\n got %s\nwant %s", data, want)
	}
}

func TestProfileSummaryLongMedian(t *testing.T) {
	// The even median of two 70-digit fractions needs one more digit.
	long := func(last string) profileMetrics {
		return profileMetrics{ElapsedTime: structpb.NewStringValue("0." + strings.Repeat("0", 69) + last + " msecs")}
	}
	got := summarizeProfileSamples([]profileSample{{Baseline: long("1")}, {Baseline: long("2")}}).Baseline.ElapsedTimeMS
	if want := "0." + strings.Repeat("0", 69) + "15"; got.Median == nil || got.Median.String() != want || got.Valid != 2 {
		t.Fatalf("median = %+v, want %s", got, want)
	}
}

func TestProfileSummaryParsing(t *testing.T) {
	for _, tc := range []struct {
		value *structpb.Value
		ms    string
	}{
		{structpb.NewStringValue("1.69 msecs"), "1.69"},
		{structpb.NewStringValue("0.12 msecs"), "0.12"},
		{structpb.NewStringValue("0 msecs"), "0"},
		{structpb.NewStringValue("1.234567 secs"), "1234.567"},
		{structpb.NewStringValue("3 usecs"), "0.003"},
		// Long fractions stay exact: 70 digits in usecs become 73 in msecs.
		{structpb.NewStringValue("0." + strings.Repeat("1", 69) + "7 usecs"), "0.000" + strings.Repeat("1", 69) + "7"},
		{structpb.NewStringValue("12345678901234567890.5 secs"), "12345678901234567890500"},
		// A bare number has no unit: it must not become milliseconds.
		{structpb.NewNumberValue(1.5), ""},
		{structpb.NewStringValue("1.5"), ""},
		{structpb.NewStringValue("2 mins"), ""},
		{structpb.NewStringValue("-1 msecs"), ""},
		{structpb.NewStringValue("1e3 msecs"), ""},
		{structpb.NewStringValue(".5 msecs"), ""},
		{structpb.NewStringValue("1.5  msecs"), ""},
		{structpb.NewStringValue("1.5msecs"), ""},
		{structpb.NewBoolValue(true), ""},
	} {
		r, ok := profileDurationMS(tc.value)
		got := ""
		if ok {
			got = profileDecimal(r).String()
		}
		if got != tc.ms {
			t.Errorf("%v: got %q, want %q", tc.value, got, tc.ms)
		}
	}
	for _, tc := range []struct {
		value *structpb.Value
		count string
	}{
		{structpb.NewStringValue("0"), "0"},
		{structpb.NewStringValue("18446744073709551617"), "18446744073709551617"},
		{structpb.NewNumberValue(900), "900"},
		{structpb.NewNumberValue(1.5), ""},
		{structpb.NewNumberValue(-1), ""},
		{structpb.NewStringValue("1.0"), ""},
		{structpb.NewStringValue("-3"), ""},
		{structpb.NewStringValue("3 rows"), ""},
	} {
		r, ok := profileCount(tc.value)
		got := ""
		if ok {
			got = profileDecimal(r).String()
		}
		if got != tc.count {
			t.Errorf("%v: got %q, want %q", tc.value, got, tc.count)
		}
	}
}

func TestProfileSummaryStabilityAndOverlap(t *testing.T) {
	str := structpb.NewStringValue
	side := func(elapsed string, rows *structpb.Value) profileMetrics {
		m := profileMetrics{RowsScanned: rows, CPUTime: str("1 msecs")}
		if elapsed != "" {
			m.ElapsedTime = str(elapsed)
		}
		return m
	}
	boolLabel := func(b *bool) string {
		if b == nil {
			return "null"
		}
		if *b {
			return "true"
		}
		return "false"
	}
	for _, tc := range []struct {
		name                       string
		samples                    []profileSample
		baseline, candidate        string
		elapsedOverlap, cpuOverlap string
	}{
		{
			// One sample per side: each range is a point, so equal points overlap.
			name:     "single sample",
			samples:  []profileSample{{Baseline: side("2 msecs", str("5")), Candidate: side("2 msecs", str("5"))}},
			baseline: profileStabilitySingleSample, candidate: profileStabilitySingleSample,
			elapsedOverlap: "true", cpuOverlap: "true",
		},
		{
			// Touching endpoints overlap because the ranges are inclusive.
			name: "stable and touching",
			samples: []profileSample{
				{Baseline: side("1 msecs", str("5")), Candidate: side("3 msecs", str("7"))},
				{Baseline: side("3 msecs", str("5")), Candidate: side("4 msecs", str("8"))},
			},
			baseline: profileStabilityStable, candidate: profileStabilityVaried,
			elapsedOverlap: "true", cpuOverlap: "true",
		},
		{
			name: "disjoint",
			samples: []profileSample{
				{Baseline: side("1 msecs", str("5")), Candidate: side("3.001 msecs", str("5"))},
				{Baseline: side("3 msecs", str("5")), Candidate: side("4 msecs", str("5"))},
			},
			baseline: profileStabilityStable, candidate: profileStabilityStable,
			elapsedOverlap: "false", cpuOverlap: "true",
		},
		{
			// Malformed and absent counts are never read as zero or as agreement.
			name: "malformed and missing",
			samples: []profileSample{
				{Baseline: side("1 msecs", str("5")), Candidate: side("", nil)},
				{Baseline: side("1 msecs", str("five")), Candidate: side("bogus", nil)},
			},
			baseline: profileStabilityIncomplete, candidate: profileStabilityUnavailable,
			elapsedOverlap: "null", cpuOverlap: "true",
		},
		{
			// One missing round makes the series incomplete: the remaining
			// samples would be disjoint, but overlap stays null.
			name: "incomplete timing",
			samples: []profileSample{
				{Baseline: side("1 msecs", str("5")), Candidate: side("9 msecs", str("5"))},
				{Baseline: side("", str("5")), Candidate: side("9 msecs", str("5"))},
			},
			baseline: profileStabilityStable, candidate: profileStabilityStable,
			elapsedOverlap: "null", cpuOverlap: "true",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := summarizeProfileSamples(tc.samples)
			if got.Baseline.RowsScannedStability != tc.baseline || got.Candidate.RowsScannedStability != tc.candidate {
				t.Errorf("stability = %s / %s, want %s / %s", got.Baseline.RowsScannedStability, got.Candidate.RowsScannedStability, tc.baseline, tc.candidate)
			}
			if e, c := boolLabel(got.TimingOverlap.ElapsedTimeMS), boolLabel(got.TimingOverlap.CPUTimeMS); e != tc.elapsedOverlap || c != tc.cpuOverlap {
				t.Errorf("overlap = %s / %s, want %s / %s", e, c, tc.elapsedOverlap, tc.cpuOverlap)
			}
			if got.MetricsBasis != profileSummaryMetricsBasis {
				t.Errorf("metrics_basis = %q", got.MetricsBasis)
			}
		})
	}
}

func TestProfileSampleSummaryResourceMetrics(t *testing.T) {
	str := structpb.NewStringValue
	num := structpb.NewNumberValue
	samples := []profileSample{
		{Baseline: profileMetrics{
			QueryMetrics: profile.QueryMetrics{
				FilesystemDelaySeconds:   str("25 usecs"),
				LockingDelay:             str("1 secs"),
				RuntimeCached:            structpb.NewBoolValue(false),
				MemoryPeakUsageBytes:     str("4"),
				TotalMemoryPeakUsageByte: str("12"),
				DataBytesRead:            num(0),
				RemoteServerCalls:        str("6/8"),
			},
			ClientFirstRowTime: str("2 msecs"),
			ClientDrainTime:    str("3 msecs"),
		}},
		{Baseline: profileMetrics{
			QueryMetrics: profile.QueryMetrics{
				FilesystemDelaySeconds: str("0 msecs"),
				LockingDelay:           num(0),
				RuntimeCached:          str("true"),
				DataBytesRead:          str("11"),
				BytesReturned:          str("0"),
			},
			ClientDrainTime: str("4 usecs"),
		}},
		{Baseline: profileMetrics{QueryMetrics: profile.QueryMetrics{
			FilesystemDelaySeconds: str("20 ticks"),
			LockingDelay:           str("2 msecs"),
		}}},
	}
	got := summarizeProfileSamples(samples)
	b := got.Baseline.QueryMetrics
	if b == nil || b.RuntimeCached == nil || *b.RuntimeCached != (profileCacheSummary{True: 1, False: 1, Missing: 1}) {
		t.Fatalf("cache summary: %+v", b)
	}
	for _, tc := range []struct {
		name                    string
		stat                    *profileStatSummary
		valid, missing, invalid int
		median                  string
	}{
		{"filesystem_delay_ms", b.FilesystemDelayMS, 2, 0, 1, "0.0125"},
		{"locking_delay_ms", b.LockingDelayMS, 2, 0, 1, "501"},
		{"memory_peak_usage_bytes", b.MemoryPeakUsageBytes, 1, 2, 0, "4"},
		{"total_memory_peak_usage_byte", b.TotalMemoryPeakUsageByte, 1, 2, 0, "12"},
		{"data_bytes_read", b.DataBytesRead, 2, 1, 0, "5.5"},
		{"bytes_returned", b.BytesReturned, 1, 2, 0, "0"},
		{"client_first_row_time_ms", got.Baseline.ClientFirstRowTimeMS, 1, 2, 0, "2"},
		{"client_drain_time_ms", got.Baseline.ClientDrainTimeMS, 2, 1, 0, "1.502"},
	} {
		if s := tc.stat; s == nil || s.Valid != tc.valid || s.Missing != tc.missing || s.Invalid != tc.invalid ||
			s.Median == nil || s.Median.String() != tc.median || s.P95 != nil {
			t.Errorf("%s: got %+v, want counts %d/%d/%d and median %s", tc.name, s, tc.valid, tc.missing, tc.invalid, tc.median)
		}
	}
	if b.ClientWaitTimeMS != nil || b.TimeToFirstRowMS != nil || got.Candidate.QueryMetrics != nil ||
		got.Candidate.ClientDrainTimeMS != nil {
		t.Fatalf("all-missing metrics should be absent: %+v", got)
	}
}

func TestProfileSampleSummaryNearestRankP95(t *testing.T) {
	var samples []profileSample
	for i := 20; i >= 1; i-- {
		sample := profileSample{Baseline: profileMetrics{ElapsedTime: structpb.NewStringValue(strconv.Itoa(i) + " msecs")}}
		if i != 1 {
			sample.Candidate = sample.Baseline
		}
		samples = append(samples, sample)
	}
	samples = append(samples, profileSample{Baseline: profileMetrics{ElapsedTime: structpb.NewStringValue("21")}})
	got := summarizeProfileSamples(samples)
	b, c := got.Baseline.ElapsedTimeMS, got.Candidate.ElapsedTimeMS
	if b.Valid != 20 || b.Invalid != 1 || b.P95 == nil || b.P95.String() != "19" ||
		c.Valid != 19 || c.Missing != 2 || c.P95 != nil || got.TimingOverlap.ElapsedTimeMS != nil {
		t.Fatalf("percentiles or overlap: %+v / %+v / %+v", b, c, got.TimingOverlap)
	}
}

func TestRestartedProfileRounds(t *testing.T) {
	read := func(partial bool) *loadedProfile {
		p, err := loadProfile(profileFixture("select_base"))
		if err != nil {
			t.Fatal(err)
		}
		if partial {
			p.Result.Stats.QueryStats.Fields["statistics_since_last_restart"] = structpb.NewStringValue("true")
		}
		p.clientDrain = structpb.NewStringValue("3 msecs")
		return p
	}
	full, part := read(false), read(true)
	count := 0
	capture := func(side int, _, _ string) (*loadedProfile, error) {
		if side == 1 {
			count++
			if count != 2 {
				return part, nil
			}
		}
		return full, nil
	}
	got, err := captureProfilePair(capture, "pair", preparedProfilePair{}, &profileSchedule{Warmup: 1, Repeat: 2}, false)
	if err != nil {
		t.Fatal(err)
	}
	c := got.SampleSummary.Candidate
	if got.Candidate.ServerStatisticsPartial || !got.Samples[1].Candidate.ServerStatisticsPartial || len(got.Warnings) != 2 ||
		c.PartialServerRounds != 1 || c.RowsScanned.Missing != 1 || c.RowsScanned.Valid != 1 || c.RowsScannedStability != profileStabilityIncomplete ||
		c.ClientDrainTimeMS == nil || c.ClientDrainTimeMS.Valid != 2 || got.SampleSummary.TimingOverlap.ElapsedTimeMS != nil ||
		got.SampleSummary.Baseline.PartialServerRounds != 0 || got.SampleSummary.Baseline.RowsScanned.Valid != 2 {
		t.Fatalf("got %+v, summary %+v", got, got.SampleSummary)
	}
	rewrite, err := compareRewrite(part, full, "multiset", false)
	if err != nil || len(rewrite.Warnings) != 1 {
		t.Errorf("rewrite %+v, %v", rewrite, err)
	}
	var m optimizerMatrixRow
	m.observeProfile(part)
	if !m.ServerStatisticsPartial {
		t.Error("optimizer row lost statistics scope")
	}
}
