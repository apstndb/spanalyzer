package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/apstndb/spanalyzer/profile"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

type measurementFlags struct {
	purpose, out string
	jobs         int
	timeout      time.Duration
}

func (o *measurementFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.purpose, "measurement-purpose", "work", "live capture intent: correctness, work, performance or contention; performance requires serial fixtures and a fresh baseline")
	fs.IntVar(&o.jobs, "fixture-jobs", 1, "maximum concurrent fixtures on one owned Omni (1-8); pairs within a fixture stay serial")
	fs.DurationVar(&o.timeout, "fixture-timeout", 0, "per-fixture timeout after runtime startup (0 disables); cleanup may take longer")
	fs.StringVar(&o.out, "measurement-out", "", "write a new JSON file with live run status and timings, including on failure")
}

func (o measurementFlags) validate(fs *flag.FlagSet, n, candidates int, external bool) error {
	var err error
	fs.Visit(func(f *flag.Flag) {
		if err != nil {
			return
		}
		switch f.Name {
		case "measurement-purpose", "measurement-out":
			if n == 0 && !external {
				err = fmt.Errorf("--%s requires a live capture", f.Name)
			}
		case "fixture-jobs", "fixture-timeout":
			if n == 0 {
				err = fmt.Errorf("--%s requires --fixture", f.Name)
			}
		}
	})
	if err != nil {
		return err
	}
	if o.timeout < 0 {
		return errors.New("--fixture-timeout must be nonnegative")
	}
	if o.jobs < 1 || o.jobs > 8 {
		return errors.New("--fixture-jobs must be between 1 and 8")
	}
	if o.jobs > 1 && n < 2 {
		return errors.New("parallel --fixture-jobs requires repeated --fixture")
	}
	switch o.purpose {
	case "performance":
		if o.jobs > 1 || candidates > 1 {
			return errors.New("performance requires --fixture-jobs=1 and at most one --candidate-ddl; run each candidate with a fresh baseline")
		}
	case "correctness", "work", "contention":
	default:
		return errors.New("--measurement-purpose must be correctness, work, performance or contention")
	}
	return nil
}

// All offsets and durations use the client's monotonic clock. The receipt
// deliberately omits paths, endpoints, SQL, bindings and raw errors.
type profileMeasurement struct {
	Purpose          string                `json:"purpose"`
	Status           string                `json:"status"`
	StartedAt        time.Time             `json:"started_at"`
	WallUS           int64                 `json:"wall_us"`
	ClientPlatform   string                `json:"client_platform"`
	ClientGOMAXPROCS int                   `json:"client_gomaxprocs"`
	Jobs             int                   `json:"fixture_jobs,omitempty"`
	Timeout          string                `json:"fixture_timeout,omitempty"`
	StartupUS        *int64                `json:"runtime_startup_us,omitempty"`
	RuntimeCloseUS   *int64                `json:"runtime_close_us,omitempty"`
	RuntimeClosed    *bool                 `json:"runtime_closed,omitempty"`
	ObservedPlatform string                `json:"observed_runtime_platform,omitempty"`
	ObservedImageID  string                `json:"observed_image_id,omitempty"`
	Environment      profile.Environment   `json:"environment"`
	Assessment       profile.Assessment    `json:"assessment"`
	TimingUse        string                `json:"timing_use"`
	Fixtures         []profileFixtureTrial `json:"fixtures,omitempty"`
	start            time.Time
	timeout          time.Duration
}
type profileFixtureTrial struct {
	nested    bool                    // the enclosing fixture matrix counts the runtime start
	Ordinal   int                     `json:"ordinal"`
	SHA256    string                  `json:"fixture_sha256,omitempty"`
	Status    string                  `json:"status"`
	StartUS   *int64                  `json:"start_us,omitempty"`
	WallUS    *int64                  `json:"wall_us,omitempty"`
	Databases []*profileDatabaseTrial `json:"databases,omitempty"`
}
type profileDatabaseTrial struct {
	Role          string `json:"role"`
	OpenAndSeedUS int64  `json:"open_and_seed_us"`
	Opened        bool   `json:"opened"`
	CloseUS       *int64 `json:"close_us,omitempty"`
	Closed        *bool  `json:"closed,omitempty"`
}

func newProfileMeasurement(o measurementFlags, n int) *profileMeasurement {
	t := time.Now()
	m := &profileMeasurement{Purpose: o.purpose, Status: "pending", start: t, StartedAt: t.UTC(), ClientPlatform: runtime.GOOS + "/" + runtime.GOARCH, ClientGOMAXPROCS: runtime.GOMAXPROCS(0), timeout: o.timeout, TimingUse: "descriptive"}
	if n > 0 {
		m.Jobs = o.jobs
		if o.timeout != 0 {
			m.Timeout = o.timeout.String()
		}
		m.Fixtures = make([]profileFixtureTrial, n)
		for i := range m.Fixtures {
			m.Fixtures[i] = profileFixtureTrial{Ordinal: i + 1, Status: "skipped", nested: n > 1}
		}
	}
	return m
}

func runStatus(err error) string {
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded:
		return "timeout"
	case errors.Is(err, context.Canceled), status.Code(err) == codes.Canceled:
		return "cancelled"
	default:
		return "failed"
	}
}

// Record a failure independently of the comparison. Never emit a partial
// comparison, and never clobber an existing capture or follow a symlink.
func (m *profileMeasurement) capture(path string, run func() (any, error)) (any, error) {
	var sidecar *os.File
	if path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, fmt.Errorf("--measurement-out: %w", err)
		}
		sidecar = f
	}
	report, err := run()
	m.WallUS = time.Since(m.start).Microseconds()
	if err == nil {
		// Accept the report shape before persisting a completed measurement.
		report, err = m.attach(report)
	}
	m.Status = runStatus(err)
	// A sibling can return context.Canceled before the failing fixture exits.
	// Keep the primary failure visible regardless of argument order.
	for _, trial := range m.Fixtures {
		if trial.Status == "failed" {
			m.Status = "failed"
			break
		}
		if trial.Status == "timeout" {
			m.Status = "timeout"
		}
	}
	m.Assessment = m.Environment.Assess()
	if err != nil {
		m.TimingUse = "incomplete"
	} else if m.Environment.PeakFixtures > 1 {
		m.TimingUse = "under_load"
	}
	// A completed capture can still have an inconclusive or unequal result.
	// Record the failure before serializing either receipt.
	if batch, ok := report.(profileBatchComparison); ok && (batch.failedRewrites() || batch.failedPhases()) {
		m.Status, m.TimingUse = "failed", "incomplete"
		if len(m.Fixtures) == 1 {
			m.Fixtures[0].Status = "failed"
		}
	}
	if sidecar != nil {
		err = errors.Join(err, json.NewEncoder(sidecar).Encode(m), sidecar.Close())
	}
	if err != nil {
		return nil, err
	}
	return report, nil
}

func (m *profileMeasurement) attach(report any) (any, error) {
	switch r := report.(type) {
	case profileBatchComparison:
		r.Measurement = m
		return r, nil
	case profileFixtureMatrixReport:
		r.Measurement = m
		return r, nil
	case profileSchemaMatrixReport:
		r.Measurement = m
		return r, nil
	default:
		return nil, fmt.Errorf("unexpected live PROFILE report %T", report)
	}
}

func (m *profileMeasurement) startOmni(ctx context.Context, handle spanemuboost.RuntimeHandle) error {
	lazy, ok := handle.(*spanemuboost.LazyRuntime)
	if !ok {
		return nil
	}
	t := time.Now()
	rt, err := lazy.Get(ctx)
	m.StartupUS = new(time.Since(t).Microseconds())
	if err != nil {
		return err
	}
	m.Environment.OwnedRuntime = true
	if image, err := spanemuboost.RuntimeImageProvenance(ctx, rt); err == nil && image.ObservedByThisProcess {
		m.ObservedPlatform = image.Platform
		m.ObservedImageID = image.ImageID
	}
	return nil
}

func (t *profileFixtureTrial) database(role string) *profileDatabaseTrial {
	d := &profileDatabaseTrial{Role: role}
	if t != nil {
		t.Databases = append(t.Databases, d)
	}
	return d
}

func (d *profileDatabaseTrial) opened(start time.Time, err error) {
	d.OpenAndSeedUS = time.Since(start).Microseconds()
	d.Opened = err == nil
}
func (d *profileDatabaseTrial) close(clients *spanemuboost.Clients) error {
	t := time.Now()
	err := clients.Close()
	if d != nil {
		d.CloseUS = new(time.Since(t).Microseconds())
		d.Closed = new(err == nil)
	}
	return err
}

// Match the units used by profileDurationMS. A zero-row query has a
// completion time but no first-row time.
func clientDuration(d time.Duration) *structpb.Value {
	return structpb.NewStringValue(fmt.Sprintf("%d usecs", d.Microseconds()))
}
