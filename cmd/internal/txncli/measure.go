package txncli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"cloud.google.com/go/spanner"
	database "cloud.google.com/go/spanner/admin/database/apiv1"
	"cloud.google.com/go/spanner/admin/database/apiv1/databasepb"
	spannerapi "cloud.google.com/go/spanner/apiv1"
	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/cmd/internal/runtimepins"
	"github.com/apstndb/spanalyzer/txn"
	"github.com/apstndb/spanemuboost"
)

const (
	window   = 550 * time.Millisecond
	seedRows = 100
)

type capture struct {
	Contests    contests    `json:"contests"`
	Measurement measurement `json:"measurement"`
}

type contests struct {
	WindowMS  int64         `json:"hold_observation_ms"`
	SeedRows  int           `json:"seed_rows"`
	Ascending []contestCase `json:"ascending_index_only"`
	Both      []contestCase `json:"both_index_directions"`
}

type contestCase struct {
	Case        string         `json:"case"`
	ID          int            `json:"id"`
	HolderSQL   string         `json:"holder_sql"`
	WriterSQL   string         `json:"writer_sql"`
	Profile     bool           `json:"holder_profile"`
	Value       string         `json:"holder_value,omitempty"`
	RowsScanned string         `json:"holder_rows_scanned,omitempty"`
	Key         string         `json:"after_key"`
	Duration    int64          `json:"after_duration"`
	Rounds      []contestRound `json:"samples"`
}

type contestRound struct {
	Round          int    `json:"round"`
	DMLMS          int64  `json:"dml_ms"`
	Affected       int64  `json:"affected_rows"`
	CommitMS       int64  `json:"commit_ms"`
	CommitCode     string `json:"commit_code"`
	Pending        bool   `json:"outstanding_before_holder_release"`
	Release        string `json:"holder_release,omitempty"`
	AfterReleaseMS *int64 `json:"after_holder_release_ms,omitempty"`
}

type measurement struct {
	Fixture         string                       `json:"fixture"`
	Image           spanemuboost.ImageProvenance `json:"image"`
	Isolation       string                       `json:"requested_isolation_level"`
	LockMode        string                       `json:"requested_read_lock_mode"`
	Samples         []evidence                   `json:"samples"`
	ControlFailures []evidenceKey                `json:"control_failures"`
}

type evidenceKey struct {
	Layout string `json:"layout"`
	Case   string `json:"case"`
	Round  int    `json:"round"`
}

type evidence struct {
	evidenceKey
	// All offsets are from the writer's first Commit invocation, as
	// observed on the client. Rollback start and completion are separate.
	CommitStart       time.Time `json:"commit_start"`
	ObservedUS        int64     `json:"observed_us"`
	CommitUS          int64     `json:"commit_completed_us"`
	DMLStartUS        *int64    `json:"dml_start_us"`
	DMLDoneUS         *int64    `json:"dml_completed_us"`
	HolderReadDoneUS  *int64    `json:"holder_read_completed_us,omitempty"`
	RollbackStartUS   *int64    `json:"rollback_start_us,omitempty"`
	RollbackDoneUS    *int64    `json:"rollback_completed_us,omitempty"`
	CommitTimestamp   time.Time `json:"commit_timestamp"`
	OptimizerVersion  string    `json:"optimizer_version,omitempty"`
	StatisticsPackage *string   `json:"optimizer_statistics_package,omitempty"`
	Scans             []scan    `json:"scans,omitempty"`
}

type scan struct {
	Target string `json:"target"`
	Rows   string `json:"rows_scanned"`
}

// Measure runs the fixed synthetic fixture on a fresh, owned Omni runtime.
func Measure(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("spanalyzer txn measure", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rounds := fs.Int("rounds", 3, "rounds per case and layout, from 1 to 3 (starts a fresh pinned Omni container)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *rounds < 1 || *rounds > 3 || fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	out, err := measure(ctx, *rounds)
	if err == nil {
		var data []byte
		data, err = json.Marshal(out)
		if err == nil {
			_, err = txn.Inspect(data)
		}
		if err == nil {
			_, err = stdout.Write(append(data, '\n'))
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if len(out.Measurement.ControlFailures) > 0 {
		_, _ = fmt.Fprintln(stderr, "error: contention controls did not reproduce; see control_failures in the capture")
		return 1
	}
	return 0
}

func measure(ctx context.Context, rounds int) (out capture, err error) {
	if spanemuboost.EndpointConfiguredForBackend(spanemuboost.BackendOmni) || os.Getenv("SPANNER_EMULATOR_HOST") != "" {
		return out, errors.New("txn measure requires an owned Omni runtime; unset configured Spanner endpoints")
	}
	if host := os.Getenv("TESTCONTAINERS_HOST_OVERRIDE"); host != "" && !isLoopback(host) {
		return out, errors.New("txn measure requires a loopback container host")
	}
	if host := os.Getenv("DOCKER_HOST"); host != "" && !strings.HasPrefix(host, "unix:///") {
		return out, errors.New("txn measure requires a local Unix Docker socket")
	}
	omniImage, err := runtimepins.ImageFromRegistry("", "omni", "", "linux/"+runtime.GOARCH)
	if err != nil {
		return out, err
	}
	r, err := spanemuboost.Run(ctx, spanemuboost.BackendOmni, spanemuboost.WithContainerImage(omniImage), spanemuboost.DisableAutoConfig(), spanemuboost.ForceSchemaTeardown())
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	host, _, err := net.SplitHostPort(r.URI())
	if err != nil || !isLoopback(host) {
		return out, errors.New("owned Omni runtime did not expose a loopback endpoint")
	}
	image, err := spanemuboost.RuntimeImageProvenance(ctx, r)
	if err != nil {
		return out, err
	}
	if !image.ObservedByThisProcess || image.RequestedImage != omniImage {
		return out, errors.New("owned pinned Omni image provenance was unavailable")
	}
	out.Contests.WindowMS = window.Milliseconds()
	out.Contests.SeedRows = seedRows
	out.Measurement = measurement{
		Fixture:         "songs-order-limit-v1alpha",
		Image:           image,
		Isolation:       spannerpb.TransactionOptions_SERIALIZABLE.String(),
		LockMode:        spannerpb.TransactionOptions_ReadWrite_PESSIMISTIC.String(),
		ControlFailures: []evidenceKey{},
	}
	opts := r.ClientOptions()
	admin, err := database.NewDatabaseAdminClient(ctx, opts...)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, admin.Close()) }()
	api, err := spannerapi.NewClient(ctx, opts...)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, api.Close()) }()
	for _, layout := range []struct {
		Name, Database string
		Desc           bool
		Destination    *[]contestCase
	}{
		{"ascending_index_only", "lockreviewasccleanexplicit", false, &out.Contests.Ascending},
		{"both_index_directions", "lockreviewbothcleanexplicit", true, &out.Contests.Both},
	} {
		ddl := []string{
			"CREATE TABLE Songs (SingerId INT64 NOT NULL, AlbumId INT64 NOT NULL, TrackId INT64 NOT NULL, SongName STRING(MAX), Duration INT64) PRIMARY KEY (SingerId, AlbumId, TrackId)",
			"CREATE INDEX SongsBySongName ON Songs(SongName)",
		}
		if layout.Desc {
			ddl = append(ddl, "CREATE INDEX SongsBySongNameDesc ON Songs(SongName DESC)")
		}
		op, err := admin.CreateDatabase(ctx, &databasepb.CreateDatabaseRequest{
			Parent: r.InstancePath(), CreateStatement: "CREATE DATABASE " + layout.Database, ExtraStatements: ddl,
		})
		if err != nil {
			return out, err
		}
		db, err := op.Wait(ctx)
		if err != nil {
			return out, err
		}
		client, err := spanner.NewClientWithConfig(ctx, db.GetName(), spanemuboost.RecommendedOmniClientConfig(), opts...)
		if err != nil {
			return out, err
		}
		*layout.Destination, err = exercise(ctx, api, client, db.GetName(), layout.Name, rounds, &out.Measurement)
		client.Close()
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}
