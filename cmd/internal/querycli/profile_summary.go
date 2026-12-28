package querycli

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"slices"

	"google.golang.org/protobuf/types/known/structpb"
)

// profileSampleSummary condenses the measured rounds of a scheduled capture,
// for baseline and candidate separately. Ranges also account for the run schedule
// and whether the comparison used a replayed baseline.
type profileSampleSummary struct {
	MeasuredRounds int `json:"measured_rounds"`
	// MetricsBasis states that the comparison's top-level baseline and
	// candidate metrics repeat the first measured round, while this summary
	// covers every measured round. It is always profileSummaryMetricsBasis.
	MetricsBasis string             `json:"metrics_basis"`
	Baseline     profileSideSummary `json:"baseline"`
	Candidate    profileSideSummary `json:"candidate"`
	// TimingOverlapOmitted records a comparison excluded by the run schedule.
	TimingOverlapOmitted string               `json:"timing_overlap_omitted,omitempty"`
	TimingOverlap        profileTimingOverlap `json:"timing_overlap"`
}

const profileSummaryMetricsBasis = "top_level_metrics_first_measured_round_summary_all_measured_rounds"

// profileTimingOverlap reports whether the inclusive [min, max] ranges of
// the two sides' valid samples intersect. A single valid sample is a point
// range. The value is null when either side has a missing or invalid sample,
// or no sample at all, so absent rounds cannot assert disjointness. Overlapping
// ranges do not show that the timings are equal, and disjoint ranges from a
// few rounds do not show a significant difference.
type profileTimingOverlap struct {
	ElapsedTimeMS *bool `json:"elapsed_time_ms"`
	CPUTimeMS     *bool `json:"cpu_time_ms"`
}

// rows_scanned_stability values. A sample whose rows_scanned is missing or
// invalid makes the side incomplete, even when every valid sample agrees.
const (
	profileStabilityStable       = "stable"
	profileStabilityVaried       = "varied"
	profileStabilitySingleSample = "single_sample"
	profileStabilityIncomplete   = "incomplete"
	profileStabilityUnavailable  = "unavailable"
)

// profileSideSummary normalizes timings to milliseconds and summarizes
// counts separately. Operator metrics remain attached to individual samples.
type profileSideSummary struct {
	PartialServerRounds int                  `json:"partial_server_rounds,omitempty"`
	PlanNodeVariants    *profilePlanVariants `json:"plan_node_variants,omitempty"`
	QueryPlanCached     *profileCacheSummary `json:"query_plan_cached,omitempty"`
	ElapsedTimeMS       profileStatSummary   `json:"elapsed_time_ms"`
	CPUTimeMS           profileStatSummary   `json:"cpu_time_ms"`
	RowsScanned         profileStatSummary   `json:"rows_scanned"`
	// RowsScannedStability is "stable" when at least two samples are valid,
	// none is missing or invalid, and all are equal; "varied" when they are
	// complete but differ; "single_sample" for one complete valid sample;
	// "incomplete" when any sample is missing or invalid while at least one
	// is valid; and "unavailable" when none is valid.
	RowsScannedStability string `json:"rows_scanned_stability"`
	// DeletedRowsScanned summarizes query_stats.deleted_rows_scanned like
	// rows_scanned; a capture that did not report it counts as missing.
	DeletedRowsScanned   profileStatSummary          `json:"deleted_rows_scanned"`
	QueryMetrics         *profileQueryMetricsSummary `json:"query_metrics,omitempty"`
	ClientFirstRowTimeMS *profileStatSummary         `json:"client_first_row_time_ms,omitempty"`
	ClientDrainTimeMS    *profileStatSummary         `json:"client_drain_time_ms,omitempty"`
}

// profileQueryMetricsSummary condenses optional query metrics. A field is
// omitted when it was absent in every measured round.
type profileQueryMetricsSummary struct {
	TimeToFirstRowMS         *profileStatSummary  `json:"time_to_first_row_ms,omitempty"`
	ServerQueueDelayMS       *profileStatSummary  `json:"server_queue_delay_ms,omitempty"`
	LockingDelayMS           *profileStatSummary  `json:"locking_delay_ms,omitempty"`
	ClientWaitTimeMS         *profileStatSummary  `json:"client_wait_time_ms,omitempty"`
	FilesystemDelayMS        *profileStatSummary  `json:"filesystem_delay_ms,omitempty"`
	RuntimeCreationTimeMS    *profileStatSummary  `json:"runtime_creation_time_ms,omitempty"`
	QueryPlanCreationTimeMS  *profileStatSummary  `json:"query_plan_creation_time_ms,omitempty"`
	MemoryPeakUsageBytes     *profileStatSummary  `json:"memory_peak_usage_bytes,omitempty"`
	TotalMemoryPeakUsageByte *profileStatSummary  `json:"total_memory_peak_usage_byte,omitempty"`
	DataBytesRead            *profileStatSummary  `json:"data_bytes_read,omitempty"`
	BytesReturned            *profileStatSummary  `json:"bytes_returned,omitempty"`
	RuntimeCached            *profileCacheSummary `json:"runtime_cached,omitempty"`
}

// Counts of whole observed plan-node projections, keyed by their digest.
type profilePlanVariants struct {
	Counts  map[string]int `json:"counts"`
	Missing int            `json:"missing"`
}

type profileCacheSummary struct {
	True    int `json:"true"`
	False   int `json:"false"`
	Missing int `json:"missing"`
}

// profileStatSummary counts each sample once: valid, missing (null in the
// raw sample) or invalid (present but not in the accepted syntax). Missing
// and invalid samples are never read as zero. min, median and max are exact
// decimals over the valid samples and null when there are none; the median of
// an even count is the mean of the two middle values. P95 is descriptive,
// using the nearest rank over the valid samples, and needs at least 20.
type profileStatSummary struct {
	Valid   int          `json:"valid"`
	Missing int          `json:"missing"`
	Invalid int          `json:"invalid"`
	Min     *json.Number `json:"min"`
	Median  *json.Number `json:"median"`
	Max     *json.Number `json:"max"`
	P95     *json.Number `json:"p95,omitempty"`
}

// Spanner reports query timings as decimal strings with a unit, for example
// "1.69 msecs" or "0.25 secs". A bare number has no unit and is invalid.
var profileDurationPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) (usecs|msecs|secs)$`)

var profileDurationScale = map[string]*big.Rat{
	"usecs": big.NewRat(1, 1000),
	"msecs": big.NewRat(1, 1),
	"secs":  big.NewRat(1000, 1),
}

// profileDurationMS parses a timing into milliseconds.
func profileDurationMS(v *structpb.Value) (*big.Rat, bool) {
	m := profileDurationPattern.FindStringSubmatch(v.GetStringValue())
	if m == nil {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return nil, false
	}
	return r.Mul(r, profileDurationScale[m[2]]), true
}

var profileCountPattern = regexp.MustCompile(`^[0-9]+$`)

// profileCount parses a non-negative integer count, as a decimal string or an
// integral JSON number.
func profileCount(v *structpb.Value) (*big.Rat, bool) {
	switch x := v.GetKind().(type) {
	case *structpb.Value_StringValue:
		if !profileCountPattern.MatchString(x.StringValue) {
			return nil, false
		}
		return new(big.Rat).SetString(x.StringValue)
	case *structpb.Value_NumberValue:
		n := x.NumberValue
		if n < 0 || n != math.Trunc(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return new(big.Rat).SetFloat64(n), true
	}
	return nil, false
}

// profileStatRange holds the exact extremes of a statistic's valid samples;
// both are nil when no sample is valid. complete is false when any sample
// was missing or invalid.
type profileStatRange struct {
	min, max *big.Rat
	complete bool
}

func summarizeProfileStat(samples []profileSample, value func(profileSample) *structpb.Value, parse func(*structpb.Value) (*big.Rat, bool)) (profileStatSummary, profileStatRange) {
	var s profileStatSummary
	var values []*big.Rat
	for _, sample := range samples {
		v := value(sample)
		if v == nil {
			s.Missing++
			continue
		}
		r, ok := parse(v)
		if !ok {
			s.Invalid++
			continue
		}
		values = append(values, r)
	}
	s.Valid = len(values)
	if len(values) == 0 {
		return s, profileStatRange{}
	}
	slices.SortFunc(values, func(a, b *big.Rat) int { return a.Cmp(b) })
	n := len(values)
	median := new(big.Rat).Set(values[n/2])
	if n%2 == 0 {
		median.Add(median, values[n/2-1]).Quo(median, big.NewRat(2, 1))
	}
	s.Min, s.Median, s.Max = profileDecimal(values[0]), profileDecimal(median), profileDecimal(values[n-1])
	if n >= 20 {
		// ceil(0.95 * n) is n - floor(n / 20).
		s.P95 = profileDecimal(values[n-n/20-1])
	}
	return s, profileStatRange{min: values[0], max: values[n-1], complete: s.Missing+s.Invalid == 0}
}

func profileRowsScannedStability(s profileStatSummary, r profileStatRange) string {
	switch {
	case s.Valid == 0:
		return profileStabilityUnavailable
	case s.Missing+s.Invalid > 0:
		return profileStabilityIncomplete
	case s.Valid == 1:
		return profileStabilitySingleSample
	case r.min.Cmp(r.max) == 0:
		return profileStabilityStable
	}
	return profileStabilityVaried
}

// profileRangesOverlap is nil unless both series are complete and non-empty.
// The ranges are inclusive, so touching endpoints overlap.
func profileRangesOverlap(a, b profileStatRange) *bool {
	if a.min == nil || b.min == nil || !a.complete || !b.complete {
		return nil
	}
	overlap := a.min.Cmp(b.max) <= 0 && b.min.Cmp(a.max) <= 0
	return &overlap
}

func summarizeProfileSamples(samples []profileSample) *profileSampleSummary {
	type sideRanges struct{ elapsed, cpu profileStatRange }
	side := func(raw func(profileSample) profileMetrics) (profileSideSummary, sideRanges) {
		// Keep the raw samples. Treat a partial segment as missing in
		// whole-query distributions, including stability and overlap.
		pick := func(s profileSample) profileMetrics {
			m := raw(s)
			if !m.ServerStatisticsPartial {
				return m
			}
			return profileMetrics{ClientFirstRowTime: m.ClientFirstRowTime, ClientDrainTime: m.ClientDrainTime}
		}
		var out profileSideSummary
		v := &profilePlanVariants{Counts: map[string]int{}}
		for _, s := range samples {
			m := raw(s)
			if m.ServerStatisticsPartial {
				out.PartialServerRounds++
			}
			if id := m.PlanNodesSHA256; id != "" {
				v.Counts[id]++
			} else {
				v.Missing++
			}
		}
		if len(v.Counts) > 0 {
			out.PlanNodeVariants = v
		}
		out.QueryPlanCached = summarizeProfileCache(samples, func(s profileSample) *structpb.Value { return pick(s).QueryPlanCached })
		var ranges sideRanges
		var rows profileStatRange
		out.ElapsedTimeMS, ranges.elapsed = summarizeProfileStat(samples, func(s profileSample) *structpb.Value { return pick(s).ElapsedTime }, profileDurationMS)
		out.CPUTimeMS, ranges.cpu = summarizeProfileStat(samples, func(s profileSample) *structpb.Value { return pick(s).CPUTime }, profileDurationMS)
		out.RowsScanned, rows = summarizeProfileStat(samples, func(s profileSample) *structpb.Value { return pick(s).RowsScanned }, profileCount)
		out.RowsScannedStability = profileRowsScannedStability(out.RowsScanned, rows)
		out.DeletedRowsScanned, _ = summarizeProfileStat(samples, func(s profileSample) *structpb.Value { return pick(s).DeletedRowsScanned }, profileCount)
		summarizeOptional := func(value func(profileMetrics) *structpb.Value, parse func(*structpb.Value) (*big.Rat, bool)) *profileStatSummary {
			s, _ := summarizeProfileStat(samples, func(s profileSample) *structpb.Value { return value(pick(s)) }, parse)
			if s.Missing == len(samples) {
				return nil
			}
			return &s
		}
		out.ClientFirstRowTimeMS = summarizeOptional(func(m profileMetrics) *structpb.Value { return m.ClientFirstRowTime }, profileDurationMS)
		out.ClientDrainTimeMS = summarizeOptional(func(m profileMetrics) *structpb.Value { return m.ClientDrainTime }, profileDurationMS)
		query := profileQueryMetricsSummary{
			TimeToFirstRowMS:         summarizeOptional(func(m profileMetrics) *structpb.Value { return m.TimeToFirstRow }, profileDurationMS),
			ServerQueueDelayMS:       summarizeOptional(func(m profileMetrics) *structpb.Value { return m.ServerQueueDelay }, profileDurationMS),
			LockingDelayMS:           summarizeOptional(func(m profileMetrics) *structpb.Value { return m.LockingDelay }, profileDurationMS),
			ClientWaitTimeMS:         summarizeOptional(func(m profileMetrics) *structpb.Value { return m.ClientWaitTime }, profileDurationMS),
			FilesystemDelayMS:        summarizeOptional(func(m profileMetrics) *structpb.Value { return m.FilesystemDelaySeconds }, profileDurationMS),
			RuntimeCreationTimeMS:    summarizeOptional(func(m profileMetrics) *structpb.Value { return m.RuntimeCreationTime }, profileDurationMS),
			QueryPlanCreationTimeMS:  summarizeOptional(func(m profileMetrics) *structpb.Value { return m.QueryPlanCreationTime }, profileDurationMS),
			MemoryPeakUsageBytes:     summarizeOptional(func(m profileMetrics) *structpb.Value { return m.MemoryPeakUsageBytes }, profileCount),
			TotalMemoryPeakUsageByte: summarizeOptional(func(m profileMetrics) *structpb.Value { return m.TotalMemoryPeakUsageByte }, profileCount),
			DataBytesRead:            summarizeOptional(func(m profileMetrics) *structpb.Value { return m.DataBytesRead }, profileCount),
			BytesReturned:            summarizeOptional(func(m profileMetrics) *structpb.Value { return m.BytesReturned }, profileCount),
			RuntimeCached:            summarizeProfileCache(samples, func(s profileSample) *structpb.Value { return pick(s).RuntimeCached }),
		}
		if query != (profileQueryMetricsSummary{}) {
			out.QueryMetrics = &query
		}
		return out, ranges
	}
	baseline, baselineRanges := side(func(s profileSample) profileMetrics { return s.Baseline })
	candidate, candidateRanges := side(func(s profileSample) profileMetrics { return s.Candidate })
	return &profileSampleSummary{
		MeasuredRounds: len(samples),
		MetricsBasis:   profileSummaryMetricsBasis,
		Baseline:       baseline,
		Candidate:      candidate,
		TimingOverlap: profileTimingOverlap{
			ElapsedTimeMS: profileRangesOverlap(baselineRanges.elapsed, candidateRanges.elapsed),
			CPUTimeMS:     profileRangesOverlap(baselineRanges.cpu, candidateRanges.cpu),
		},
	}
}

func summarizeProfileCache(samples []profileSample, pick func(profileSample) *structpb.Value) *profileCacheSummary {
	var out profileCacheSummary
	for _, sample := range samples {
		cache := pick(sample)
		switch {
		case cache.GetBoolValue() || cache.GetStringValue() == "true":
			out.True++
		case cache.GetKind() != nil:
			// Raw summaries retain only boolean cache flags and their string equivalents.
			out.False++
		default:
			out.Missing++
		}
	}
	if out.Missing == len(samples) {
		return nil
	}
	return &out
}

// profileDecimal renders a terminating decimal exactly, without an exponent.
// Every summarized value is a decimal input scaled by a power of ten, or the
// mean of two such values, so its reduced denominator is 2^a * 5^b and
// max(a, b) fraction digits are exact.
func profileDecimal(r *big.Rat) *json.Number {
	denominator := new(big.Int).Set(r.Denom())
	digits := 0
	for _, p := range []int64{2, 5} {
		factor, count := big.NewInt(p), 0
		for new(big.Int).Rem(denominator, factor).Sign() == 0 {
			denominator.Quo(denominator, factor)
			count++
		}
		digits = max(digits, count)
	}
	if denominator.Cmp(big.NewInt(1)) != 0 {
		// Unreachable for parsed inputs; a non-terminating value is a bug.
		panic("profileDecimal: non-terminating decimal " + r.String())
	}
	n := json.Number(r.FloatString(digits))
	return &n
}
