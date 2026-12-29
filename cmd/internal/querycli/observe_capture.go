package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/spanner"
	"google.golang.org/grpc/codes"
)

const (
	maxObservationBytes = 8 << 20
	maxProfileBytes     = 1 << 20
	maxTextBytes        = 64 << 10
	maxIndexColumns     = 10000
	dialectSQL          = `SELECT OPTION_VALUE, CURRENT_TIMESTAMP()
FROM INFORMATION_SCHEMA.DATABASE_OPTIONS WHERE OPTION_NAME='database_dialect'`
	indexSnapshotSQL = `SELECT i.TABLE_SCHEMA,i.TABLE_NAME,i.INDEX_NAME,i.INDEX_TYPE,
 i.INDEX_STATE,i.IS_UNIQUE,i.IS_NULL_FILTERED,i.SPANNER_IS_MANAGED,
 i.PARENT_TABLE_NAME,i.FILTER IS NOT NULL,c.COLUMN_NAME,c.ORDINAL_POSITION,
 c.COLUMN_ORDERING,c.EXPRESSION IS NOT NULL
FROM INFORMATION_SCHEMA.INDEXES AS i
LEFT JOIN INFORMATION_SCHEMA.INDEX_COLUMNS AS c
USING(TABLE_CATALOG,TABLE_SCHEMA,TABLE_NAME,INDEX_TYPE,INDEX_NAME)
WHERE i.INDEX_TYPE IN ('PRIMARY_KEY','INDEX')
 AND i.TABLE_SCHEMA NOT IN ('INFORMATION_SCHEMA','SPANNER_SYS')
ORDER BY i.TABLE_SCHEMA,i.TABLE_NAME,i.INDEX_NAME,c.ORDINAL_POSITION,c.COLUMN_NAME
LIMIT @take`
)

type observeOptions struct {
	mask     sqlMask
	probe    *MaskProbe
	database string
	interval string
	limit    int
	end      time.Time
}

type observedStats struct {
	End         time.Time           `json:"interval_end"`
	Fingerprint int64               `json:"text_fingerprint,string"`
	SQL         *maskedText         `json:"sql,omitempty"`
	Truncated   bool                `json:"text_truncated"`
	Tagged      bool                `json:"tagged"`
	Executions  int64               `json:"execution_count"`
	Latency     spanner.NullFloat64 `json:"avg_latency_seconds"`
	CPU         spanner.NullFloat64 `json:"avg_cpu_seconds"`
	Rows        spanner.NullFloat64 `json:"avg_rows"`
	Scanned     spanner.NullFloat64 `json:"avg_rows_scanned"`
	Versions    []int64             `json:"query_optimizer_versions"`
	Packages    []string            `json:"statistics_package_names"`
}

type observedProfile struct {
	End         time.Time           `json:"interval_end"`
	Fingerprint int64               `json:"text_fingerprint,string"`
	Latency     spanner.NullFloat64 `json:"latency_seconds"`
	Profile     json.RawMessage     `json:"profile,omitempty"`
	Omitted     string              `json:"omitted,omitempty"`
}

// Keep the physical catalog as observed. Managed status alone is not a
// constraint-to-index mapping. A stored column has a null key ordinal.
type observedIndexColumn struct {
	Schema       string             `json:"table_schema"`
	Table        string             `json:"table_name"`
	Index        string             `json:"index_name"`
	Type         string             `json:"index_type"`
	State        spanner.NullString `json:"index_state"`
	Unique       bool               `json:"is_unique"`
	NullFiltered bool               `json:"is_null_filtered"`
	Managed      bool               `json:"spanner_is_managed"`
	Parent       spanner.NullString `json:"parent_table_name"`
	HasFilter    bool               `json:"has_filter"`
	Column       spanner.NullString `json:"column_name"`
	Ordinal      spanner.NullInt64  `json:"ordinal_position"`
	Order        spanner.NullString `json:"column_ordering"`
	Expression   bool               `json:"is_expression"`
}

type observationSection[T any] struct {
	Rows   []T    `json:"rows"`
	Status string `json:"status"`
	Code   string `json:"error_code,omitempty"`
}

type observation struct {
	Version  string                                  `json:"version"`
	Dialect  string                                  `json:"dialect"`
	At       time.Time                               `json:"observed_at"`
	Interval string                                  `json:"interval"`
	After    time.Time                               `json:"after"`
	Through  time.Time                               `json:"through"`
	Stats    observationSection[observedStats]       `json:"query_stats"`
	Profiles observationSection[observedProfile]     `json:"query_profiles"`
	Indexes  observationSection[observedIndexColumn] `json:"index_columns"`
}

type observationRead func(context.Context, spanner.Statement, func(*spanner.Row) error) error

func observeDialect(ctx context.Context, read observationRead) (time.Time, error) {
	var at time.Time
	var dialect string
	n := 0
	err := read(ctx, spanner.NewStatement(dialectSQL), func(row *spanner.Row) error {
		n++
		return row.Columns(&dialect, &at)
	})
	if err != nil {
		return time.Time{}, err
	}
	if n != 1 || at.IsZero() || dialect != "GOOGLE_STANDARD_SQL" {
		return time.Time{}, errors.New("GoogleSQL dialect not confirmed")
	}
	return at.UTC(), nil
}

func observationStep(interval string) time.Duration {
	switch interval {
	case "MINUTE":
		return time.Minute
	case "10MINUTE":
		return 10 * time.Minute
	case "HOUR":
		return time.Hour
	}
	return 0
}

// Only these SELECTs reach the capture reader. Bind values separately and
// never send the observed SQL or a sampled query back to Spanner.
func captureObservation(ctx context.Context, opts observeOptions, at time.Time, read observationRead) (observation, error) {
	step := observationStep(opts.interval)
	if step == 0 || opts.limit < 1 || opts.limit > 100 {
		return observation{}, errors.New("invalid capture options")
	}
	end := opts.end
	if end.IsZero() {
		end = at.Truncate(step)
	}
	if end.After(at) || !end.Equal(end.Truncate(step)) {
		return observation{}, errObservationWindow
	}
	obs := observation{Version: "v1alpha1", Dialect: "GOOGLE_STANDARD_SQL", At: at, Interval: opts.interval, After: end.Add(-6 * step), Through: end}
	top := func(columns, source, order string, size int64) spanner.Statement {
		return spanner.Statement{
			SQL: "SELECT INTERVAL_END,TEXT_FINGERPRINT, " + columns + " FROM SPANNER_SYS." + source + "_TOP_" + opts.interval +
				" WHERE INTERVAL_END > @startTime AND INTERVAL_END <= @endTime ORDER BY INTERVAL_END DESC, " + order + " DESC, TEXT_FINGERPRINT LIMIT @take",
			Params: map[string]any{"startTime": obs.After, "endTime": obs.Through, "take": int64(opts.limit + 1), "maxBytes": size},
		}
	}
	// A byte cut in QUERY_STATS_TOP can split a UTF-8 character. Returning
	// TEXT as STRING would fail gRPC decoding for the whole section before
	// the masker could handle the affected row.
	stats := top(`IF(BYTE_LENGTH(TEXT)<=@maxBytes,CAST(TEXT AS BYTES),NULL), TEXT_TRUNCATED,
        COALESCE(REQUEST_TAG,'') != '', EXECUTION_COUNT, AVG_LATENCY_SECONDS, AVG_CPU_SECONDS,
        AVG_ROWS, AVG_ROWS_SCANNED, QUERY_OPTIMIZER_VERSIONS, STATISTICS_PACKAGE_NAMES`,
		"QUERY_STATS", "EXECUTION_COUNT * AVG_CPU_SECONDS", maxTextBytes)
	profiles := top("LATENCY_SECONDS,IF(BYTE_LENGTH(QUERY_PROFILE)<=@maxBytes,QUERY_PROFILE,NULL)",
		"QUERY_PROFILES", "LATENCY_SECONDS", maxProfileBytes)
	indexes := spanner.Statement{SQL: indexSnapshotSQL, Params: map[string]any{"take": int64(maxIndexColumns + 1)}}
	obs.Stats = opts.collectStats(ctx, read, stats)
	obs.Profiles = collectSection(ctx, read, profiles, opts.limit, profileRow)
	obs.Indexes = collectSection(ctx, read, indexes, maxIndexColumns, indexRow)
	return obs, nil
}

var (
	errObservationWindow = errors.New("expected a completed interval boundary")
	errObservationLimit  = errors.New("capture limit reached")
)

// A result capped by the client, a missing sample and a denied query have
// different meanings. Do not present partial rows from a failed RPC as valid.
func collectSection[T any](ctx context.Context, read observationRead, stmt spanner.Statement, limit int, decode func(*spanner.Row) (T, bool, error)) observationSection[T] {
	out := observationSection[T]{Rows: []T{}, Status: "ok"}
	remaining := maxObservationBytes
	err := read(ctx, stmt, func(row *spanner.Row) error {
		if len(out.Rows) >= limit {
			return errObservationLimit
		}
		item, partial, err := decode(row)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return err
		}
		remaining -= len(encoded) + 1
		if remaining < 0 {
			return errObservationLimit
		}
		if partial {
			out.Status = "partial"
		}
		out.Rows = append(out.Rows, item)
		return nil
	})
	switch {
	case errors.Is(err, errObservationLimit):
		out.Status = "limited"
	case err != nil:
		out.Rows = []T{}
		out.Status = "error"
		code := spanner.ErrCode(err)
		if code == codes.PermissionDenied {
			out.Status = "denied"
		}
		out.Code = code.String()
	case len(out.Rows) == 0:
		out.Status = "empty"
	}
	return out
}

// collectStats defers comparisons until the section is final. A late RPC
// error discards all rows and the byte budget can drop the last decoded row.
// The retained rows are always a prefix. Each non-omitted SQL contributes
// one small record, so buffering costs at most the row limit (100 records).
func (opts observeOptions) collectStats(ctx context.Context, read observationRead, stmt spanner.Statement) observationSection[observedStats] {
	if opts.probe == nil {
		return collectSection(ctx, read, stmt, opts.limit, opts.statRow)
	}
	probe := *opts.probe
	record := probe.Record
	var pending []MaskComparison
	probe.Record = func(r MaskComparison) { pending = append(pending, r) }
	opts.probe = &probe
	stats := collectSection(ctx, read, stmt, opts.limit, opts.statRow)
	for _, row := range stats.Rows {
		if row.SQL != nil {
			record(pending[0])
			pending = pending[1:]
		}
	}
	return stats
}

func (opts observeOptions) statRow(row *spanner.Row) (observedStats, bool, error) {
	var item observedStats
	var sql []byte
	err := row.Columns(&item.End, &item.Fingerprint, &sql, &item.Truncated, &item.Tagged, &item.Executions,
		&item.Latency, &item.CPU, &item.Rows, &item.Scanned, &item.Versions, &item.Packages)
	if err != nil {
		return item, false, err
	}
	for i, pkg := range item.Packages {
		if !observationName.MatchString(pkg) {
			item.Packages[i] = "?"
		}
	}
	item.SQL = opts.captureText(sql, item.Truncated)
	return item, item.SQL == nil || item.SQL.Incomplete, nil
}

func (opts observeOptions) captureText(sql []byte, truncated bool) *maskedText {
	if sql == nil || len(sql) > maxTextBytes {
		return nil
	}
	if truncated {
		sql = trimIncompleteRune(sql)
	}
	text := opts.maskText(string(sql), truncated)
	return &text
}

// trimIncompleteRune removes only a possible prefix of a final rune.
// FullRune treats invalid encodings as complete. Leave them in place so
// the masker's UTF-8 check still rejects the entire text.
func trimIncompleteRune(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && len(b)-i < utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}

func profileRow(row *spanner.Row) (observedProfile, bool, error) {
	var item observedProfile
	var body spanner.NullString
	if err := row.Columns(&item.End, &item.Fingerprint, &item.Latency, &body); err != nil {
		return item, false, err
	}
	if !body.Valid || len(body.StringVal) > maxProfileBytes {
		item.Omitted = "missing_or_oversize"
		return item, true, nil
	}
	profile, err := maskProfile([]byte(body.StringVal))
	if err != nil {
		item.Omitted = "unrecognized_profile"
		return item, true, nil
	}
	item.Profile = profile
	return item, false, nil
}

func indexRow(row *spanner.Row) (observedIndexColumn, bool, error) {
	var c observedIndexColumn
	err := row.Columns(&c.Schema, &c.Table, &c.Index, &c.Type, &c.State, &c.Unique, &c.NullFiltered,
		&c.Managed, &c.Parent, &c.HasFilter, &c.Column, &c.Ordinal, &c.Order, &c.Expression)
	return c, false, err
}

func (o observation) failed() bool {
	return o.Stats.Code != "" || o.Profiles.Code != "" || o.Indexes.Code != ""
}
