package txn

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Inspect parses an order/limit observation export with a top-level contests
// object. It reads the original rounds, ignoring prior aggregate counts.
// Exports naming a measurement fixture must include its control_failures list.
func Inspect(data []byte) (Report, error) {
	var envelope, contests object
	if !utf8.Valid(data) || json.Unmarshal(data, &envelope) != nil {
		return Report{}, errors.New("expected one JSON object with unique keys")
	}
	if err := envelope.read(field{"contests", &contests}); err != nil {
		return Report{}, err
	}
	for k := range envelope {
		if strings.EqualFold(k, "contests") || (k != "measurement" && strings.EqualFold(k, "measurement")) {
			return Report{}, errors.New("ambiguous contest or measurement field")
		}
	}
	var report Report
	var measurement object
	if err := envelope.optional("measurement", &measurement); err != nil {
		return Report{}, err
	}
	var fixture string
	_, hasFixture := measurement["fixture"]
	if hasFixture {
		if err := measurement.read(field{"fixture", &fixture}); err != nil || strings.TrimSpace(fixture) == "" {
			return Report{}, errors.New("invalid fixture")
		}
	}
	for k := range measurement {
		if strings.EqualFold(k, "fixture") || (k != "control_failures" && strings.EqualFold(k, "control_failures")) {
			return Report{}, errors.New("ambiguous fixture or control failures field")
		}
	}
	// A new fixture name must not silently opt into legacy behavior.
	if _, present := measurement["control_failures"]; present || hasFixture {
		var failures []object
		if err := measurement.read(field{"control_failures", &failures}); err != nil {
			return Report{}, err
		}
		count := len(failures)
		report.Totals.ControlFailures = &count
	}
	if err := contests.read(field{"hold_observation_ms", &report.WindowMS}); err != nil || report.WindowMS <= 0 {
		return Report{}, errors.New("expected positive hold_observation_ms")
	}
	if err := contests.optional("seed_rows", &report.SeedRows); err != nil || (report.SeedRows != nil && *report.SeedRows < 0) {
		return Report{}, errors.New("invalid seed_rows")
	}

	for _, group := range []struct{ source, layout, format string }{
		{"ascending_only", "ascending_only", "managed"},
		{"both_indexes", "both_indexes", "managed"},
		{"ascending_index_only", "ascending_only", "omni"},
		{"both_index_directions", "both_indexes", "omni"},
	} {
		if _, ok := contests[group.source]; !ok {
			continue
		}
		if report.Format != "" && report.Format != group.format {
			return Report{}, errors.New("mixed contest formats")
		}
		report.Format = group.format
		var items []object
		if err := contests.read(field{group.source, &items}); err != nil || len(items) == 0 {
			return Report{}, fmt.Errorf("expected cases in %s", group.source)
		}
		for i, item := range items {
			c, err := parseCase(item, group.layout, report.Format == "managed")
			if err != nil {
				return Report{}, fmt.Errorf("%s[%d]: %w", group.source, i, err)
			}
			report.Cases = append(report.Cases, c)
		}
	}
	if len(report.Cases) == 0 || len(contests) != 0 {
		return Report{}, errors.New("missing or unsupported contest layout")
	}
	slices.SortFunc(report.Cases, func(a, b Case) int { return compareKey(a.CaseKey, b.CaseKey) })
	report.Totals.Cases = len(report.Cases)
	for i, c := range report.Cases {
		if i > 0 && c.CaseKey == report.Cases[i-1].CaseKey {
			return Report{}, errors.New("duplicate contest case")
		}
		for _, r := range c.Rounds {
			report.Totals.Rounds++
			if r.Pending {
				report.Totals.Pending++
			}
			if r.DMLPending != nil {
				if report.Totals.DMLPending == nil {
					report.Totals.DMLPending = new(int)
				}
				report.Totals.DMLObserved++
				if *r.DMLPending {
					(*report.Totals.DMLPending)++
				}
			}
		}
	}
	return report, nil
}

func compareKey(a, b CaseKey) int {
	if d := cmp.Or(cmp.Compare(a.Layout, b.Layout), cmp.Compare(a.Name, b.Name), cmp.Compare(a.SQLHash, b.SQLHash)); d != 0 {
		return d
	}
	if a.Profile == b.Profile {
		return 0
	}
	if a.Profile {
		return 1
	}
	return -1
}

// The JSON array frames strings unambiguously, even when SQL contains a
// separator. The inputs are always decoded strings, never arbitrary values.
func digest(values ...string) string {
	data, _ := json.Marshal(values)
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func parseCase(o object, layout string, managed bool) (Case, error) {
	var c Case
	c.Layout = layout
	var holder, writer, key string
	var duration int64
	if err := o.read(
		field{"case", &c.Name},
		field{"holder_sql", &holder},
		field{"writer_sql", &writer},
		field{"holder_profile", &c.Profile},
		field{"after_key", &key},
		field{"after_duration", &duration},
	); err != nil {
		return Case{}, err
	}
	if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(writer) == "" || (holder != "" && strings.TrimSpace(holder) == "") {
		return Case{}, errors.New("invalid case label or SQL")
	}
	c.HasHolder = holder != ""
	c.SQLHash = digest(holder, writer)
	c.ReadbackHash = digest(key, strconv.FormatInt(duration, 10))
	if c.HasHolder {
		var value string
		if err := o.read(field{"holder_value", &value}); err != nil {
			return Case{}, err
		}
		hash := digest(value)
		c.HolderValueHash = &hash
	}
	if c.Profile {
		var rows string
		if !c.HasHolder || o.read(field{"holder_rows_scanned", &rows}) != nil {
			return Case{}, errors.New("expected PROFILE holder and scanned rows")
		}
		n, err := strconv.ParseInt(rows, 10, 64)
		if err != nil || n < 0 || strconv.FormatInt(n, 10) != rows {
			return Case{}, errors.New("invalid holder_rows_scanned")
		}
		c.HolderRowsScanned = &n
	}
	samples := "samples"
	if managed {
		samples = "managed_samples"
		// A copied summary of a separate run is not evidence about this one.
		delete(o, "omni_commit_wait_count")
	} else {
		delete(o, "id")
	}
	var rows []object
	if err := o.read(field{samples, &rows}); err != nil || len(rows) == 0 {
		return Case{}, errors.New("expected non-empty sample array for layout")
	}
	if err := o.done(); err != nil {
		return Case{}, err
	}
	for i, row := range rows {
		r, err := parseRound(row, managed)
		if err != nil {
			return Case{}, fmt.Errorf("%s[%d]: %w", samples, i, err)
		}
		c.Rounds = append(c.Rounds, r)
	}
	slices.SortFunc(c.Rounds, func(a, b Round) int { return cmp.Compare(a.Number, b.Number) })
	for i := 1; i < len(c.Rounds); i++ {
		if c.Rounds[i].Number == c.Rounds[i-1].Number {
			return Case{}, errors.New("duplicate round")
		}
	}
	return c, nil
}
