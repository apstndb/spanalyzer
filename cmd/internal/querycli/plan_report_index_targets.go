package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/internal/querygen"
)

const indexCompareFileVersion = "v1alpha1"

// indexCompareFile lists several index-comparison targets for one plan-report
// run. Each entry takes the same selectors as --index-compare, --index-table
// and --index-occurrence.
type indexCompareFile struct {
	Version string                 `json:"version"`
	Targets []indexCompareSelector `json:"targets"`
}

type indexCompareSelector struct {
	Target     string `json:"target"`
	Table      string `json:"table,omitempty"`
	Occurrence *int   `json:"occurrence,omitempty"`
}

// planReportIndexComparisonTarget groups the report targets of one entry of
// --index-compare-file. VariantTargetIDs are in report order.
type planReportIndexComparisonTarget struct {
	Target           string   `json:"target" yaml:"target"`
	SourceTargetID   string   `json:"source_target_id" yaml:"source_target_id"`
	Table            string   `json:"table,omitempty" yaml:"table,omitempty"`
	Occurrence       int      `json:"occurrence,omitempty" yaml:"occurrence,omitempty"`
	VariantTargetIDs []string `json:"variant_target_ids" yaml:"variant_target_ids"`
}

// readIndexCompareFile decodes a strict versioned target list and returns it
// with the file's SHA-256 digest.
func readIndexCompareFile(path string) ([]indexCompareSelector, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var file indexCompareFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, "", fmt.Errorf("invalid --index-compare-file: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, "", errors.New("invalid --index-compare-file: trailing data after the JSON object")
	}
	if file.Version != indexCompareFileVersion {
		return nil, "", fmt.Errorf("--index-compare-file requires version %q", indexCompareFileVersion)
	}
	if len(file.Targets) == 0 {
		return nil, "", errors.New("--index-compare-file requires at least one target")
	}
	for i, target := range file.Targets {
		if strings.TrimSpace(target.Target) == "" {
			return nil, "", fmt.Errorf("--index-compare-file target %d: target is required", i+1)
		}
		if target.Occurrence != nil && *target.Occurrence < 1 {
			return nil, "", fmt.Errorf("--index-compare-file target %d: occurrence must be a positive position", i+1)
		}
	}
	return file.Targets, planReportDigest(string(data)), nil
}

// prepareIndexComparisons resolves every selector against the registered
// plan before replacing its targets, so an invalid or duplicate selector
// fails before any runtime starts. Two selectors that resolve to the same
// registered target are duplicates even when their table selectors differ.
func prepareIndexComparisons(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan, baseDir string, selectors []indexCompareSelector) ([]planReportIndexComparisonTarget, error) {
	var queries []querygen.QueryCodegenPlanQuery
	var writes []querygen.QueryCodegenPlanWrite
	groups := make([]planReportIndexComparisonTarget, 0, len(selectors))
	seen := map[string]int{}
	for i, selector := range selectors {
		occurrence := 0
		if selector.Occurrence != nil {
			occurrence = *selector.Occurrence
		}
		comparison, err := indexComparisonVariants(config, plan, baseDir, selector.Target, selector.Table, occurrence)
		if err != nil {
			return nil, fmt.Errorf("--index-compare-file target %d: %w", i+1, err)
		}
		if first, dup := seen[comparison.sourceTargetID]; dup {
			return nil, fmt.Errorf("--index-compare-file targets %d and %d both select %s", first, i+1, comparison.sourceTargetID)
		}
		seen[comparison.sourceTargetID] = i + 1
		queries = append(queries, comparison.queries...)
		for _, write := range comparison.writes {
			if !slices.ContainsFunc(writes, func(w querygen.QueryCodegenPlanWrite) bool { return w.Name == write.Name }) {
				writes = append(writes, write)
			}
		}
		groups = append(groups, planReportIndexComparisonTarget{
			Target: selector.Target, SourceTargetID: comparison.sourceTargetID,
			Table: selector.Table, Occurrence: occurrence, VariantTargetIDs: comparison.variantIDs,
		})
	}
	plan.Queries, plan.Writes = queries, writes
	return groups, nil
}

// writeIndexComparisonGroups writes one comparison table per file target.
func writeIndexComparisonGroups(b *strings.Builder, groups []planReportIndexComparisonTarget, queries []planReportQuery) {
	for _, group := range groups {
		var selected []planReportQuery
		for _, query := range queries {
			if slices.Contains(group.VariantTargetIDs, query.TargetID) {
				selected = append(selected, query)
			}
		}
		writeIndexComparisonTable(b, "## Index comparison: "+group.SourceTargetID, selected)
	}
}
