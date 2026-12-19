package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/apstndb/spanalyzer/profile"
)

// A separate observer can cover the whole run, including startup and teardown.
// The hash binds its observations to the exact file, including its final LF.
// Neither the digest nor this command authenticates a machine or a lease.
type machineObservations struct {
	MeasurementSHA256 string    `json:"measurement_sha256"`
	From              time.Time `json:"from"`
	Through           time.Time `json:"through"`
	ExclusiveMachine  *bool     `json:"exclusive_machine"`
	OtherWorkloads    *int      `json:"other_workloads"`
	CPUQuotaMilli     *int64    `json:"cpu_quota_milli"`
	MemoryLimitBytes  *int64    `json:"memory_limit_bytes"`
	ThrottledUS       *int64    `json:"throttled_us"`
	OOMKills          *int64    `json:"oom_kills"`
	PeakSwapBytes     *int64    `json:"peak_swap_bytes"`
	MemoryHighEvents  *int64    `json:"memory_high_events"`
	MemoryMaxEvents   *int64    `json:"memory_max_events"`
	// Optional cgroup PSI "some" total deltas over the same window.
	CPUSomeUS    *int64 `json:"cpu_some_us,omitempty"`
	MemorySomeUS *int64 `json:"memory_some_us,omitempty"`
}

type measurementAssessment struct {
	MeasurementSHA256  string              `json:"measurement_sha256"`
	ObservationsSHA256 string              `json:"observations_sha256,omitempty"`
	Environment        profile.Environment `json:"environment"`
	Assessment         profile.Assessment  `json:"assessment"`
}

// AssessProfile classifies a completed measurement offline. The optional
// isolation gate says nothing about pressure, query results or performance.
func AssessProfile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer profile assess", flag.ContinueOnError)
	fs.SetOutput(stderr)
	receipt := fs.String("measurement", "", "completed --measurement-out JSON file")
	observations := fs.String("observations", "", "optional matching full-window machine observations in JSON")
	require := fs.Bool("require-isolated", false, "exit 1 unless the supplied evidence supports VM isolation (independent of pressure)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 || *receipt == "" {
		fs.Usage()
		return 2
	}
	out, err := assessProfileFiles(*receipt, *observations)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(out)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *require && out.Assessment.Isolation != "isolated" {
		return 1
	}
	return 0
}

func readMeasurementJSON(path string, dst any) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return "", err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return "", err
	}
	return planReportDigest(string(data)), nil
}

// An outer success flag cannot certify a fixture that was skipped or a
// database that was left open. Check the recorded lifetimes against the
// enclosing interval before accepting independent machine observations.
func validateOwnedMeasurement(m profileMeasurement) error {
	peak := m.Environment.PeakFixtures
	if m.RuntimeClosed == nil || !*m.RuntimeClosed || m.StartupUS == nil || m.RuntimeCloseUS == nil ||
		*m.StartupUS < 0 || *m.RuntimeCloseUS < 0 || *m.StartupUS > m.WallUS-*m.RuntimeCloseUS ||
		peak < 1 || peak > len(m.Fixtures) || peak > m.Jobs {
		return errors.New("incomplete owned runtime evidence")
	}
	var lastEnd int64
	for i, v := range m.Fixtures {
		if v.Ordinal != i+1 || v.Status != "completed" || v.StartUS == nil || v.WallUS == nil ||
			*v.StartUS < *m.StartupUS || *v.WallUS < 0 || *v.StartUS > m.WallUS-*m.RuntimeCloseUS-*v.WallUS ||
			len(v.Databases) == 0 {
			return errors.New("invalid fixture observation")
		}
		if peak == 1 && *v.StartUS < lastEnd {
			return errors.New("overlapping fixture intervals contradict serial execution")
		}
		for _, d := range v.Databases {
			if d == nil || !d.Opened || d.Closed == nil || !*d.Closed || d.CloseUS == nil ||
				d.OpenAndSeedUS < 0 || *d.CloseUS < 0 || d.OpenAndSeedUS > *v.WallUS-*d.CloseUS {
				return errors.New("incomplete fixture database lifecycle")
			}
		}
		lastEnd = *v.StartUS + *v.WallUS
	}
	return nil
}

func assessProfileFiles(receipt, observations string) (measurementAssessment, error) {
	var m profileMeasurement
	var out measurementAssessment
	digest, err := readMeasurementJSON(receipt, &m)
	if err != nil {
		return out, fmt.Errorf("read measurement: %w", err)
	}
	if m.Status != "completed" || m.StartedAt.IsZero() || m.WallUS <= 0 || m.WallUS > math.MaxInt64/int64(time.Microsecond) {
		return out, errors.New("expected a completed measurement with a valid window")
	}
	// Runtime ownership and overlap come exclusively from the CLI. Never
	// promote a saved assessment or machine metadata embedded in a receipt.
	env := profile.Environment{OwnedRuntime: m.Environment.OwnedRuntime, PeakFixtures: m.Environment.PeakFixtures}
	if env.OwnedRuntime {
		if err := validateOwnedMeasurement(m); err != nil {
			return out, err
		}
	}
	out.MeasurementSHA256 = digest
	if observations != "" {
		var h machineObservations
		out.ObservationsSHA256, err = readMeasurementJSON(observations, &h)
		if err != nil {
			return out, fmt.Errorf("read observations: %w", err)
		}
		if h.MeasurementSHA256 != digest {
			return out, errors.New("observations do not match the measurement SHA-256")
		}
		if h.From.IsZero() || h.From.After(m.StartedAt) || h.Through.Before(m.StartedAt.Add(time.Duration(m.WallUS)*time.Microsecond)) {
			return out, errors.New("observations do not cover the measurement window")
		}
		env.ExclusiveMachine, env.OtherWorkloads = h.ExclusiveMachine, h.OtherWorkloads
		env.CPUQuotaMilli, env.MemoryLimitBytes = h.CPUQuotaMilli, h.MemoryLimitBytes
		env.ThrottledUS, env.OOMKills, env.PeakSwapBytes = h.ThrottledUS, h.OOMKills, h.PeakSwapBytes
		env.MemoryHighEvents, env.MemoryMaxEvents = h.MemoryHighEvents, h.MemoryMaxEvents
		env.CPUSomeUS, env.MemorySomeUS = h.CPUSomeUS, h.MemorySomeUS
	}
	out.Environment = env
	out.Assessment = env.Assess()
	return out, nil
}
