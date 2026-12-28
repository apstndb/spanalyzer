package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apstndb/spanalyzer/internal/profilecheck"
)

type profilePairFiles struct {
	Baseline  string `json:"baseline"`
	Candidate string `json:"candidate"`
}

type profileBatchManifest struct {
	Version string             `json:"version"`
	Pairs   []profilePairFiles `json:"pairs"`
}

type profileSideTimestamps struct {
	Baseline  *time.Time `json:"baseline"`
	Candidate *time.Time `json:"candidate"`
}

type profileBatchComparison struct {
	DDLPhases       *profilePhaseReport `json:"ddl_phases,omitempty"`
	Rewrites        *rewriteReport      `json:"rewrites,omitempty"`
	OptimizerMatrix *optimizerMatrix    `json:"optimizer_matrix,omitempty"`
	Measurement     *profileMeasurement `json:"measurement,omitempty"`
	Extraction      *extractionEvidence `json:"extraction,omitempty"`
	Version         string              `json:"version"`
	ReadTimestamp   *time.Time          `json:"read_timestamp,omitempty"`
	Schedule        *profileSchedule    `json:"schedule,omitempty"`
	// Runtime, Optimizer and Fixture are set by the seeded --fixture mode.
	Runtime   *planReportBackendIdentity `json:"runtime,omitempty"`
	Optimizer *profileOptimizerReceipt   `json:"optimizer,omitempty"`
	Fixture   *profileFixtureReceipt     `json:"fixture,omitempty"`
	// Mode names a schema pair or an explicit optimizer comparison.
	Mode    string                    `json:"mode,omitempty"`
	Schemas *profileSchemaPairReceipt `json:"schemas,omitempty"`
	// Config is set when --config and --cases supplied the workload.
	Config *profileConfigReceipt `json:"config,omitempty"`
	// MutationScenarios is set by --mutation-scenarios in schema-pair mode.
	MutationScenarios []profileMutationScenarioResult `json:"mutation_scenarios,omitempty"`
	// ScanSchema is set when --database used --scan-ddl for scan readings.
	ScanSchema *profileScanSchemaReceipt `json:"scan_schema,omitempty"`
	// WriteIsolation is set when --database --rollback-dml captured DML.
	WriteIsolation *profileWriteIsolation `json:"write_isolation,omitempty"`
	// ReadTimestamps replaces ReadTimestamp when each side read its own
	// database.
	ReadTimestamps *profileSideTimestamps `json:"read_timestamps,omitempty"`
	// MatrixCandidate and BaselineCapture are set on schema-matrix
	// candidates.
	MatrixCandidate *profileMatrixCandidateReceipt `json:"matrix_candidate,omitempty"`
	BaselineCapture *profileBaselineCaptureReceipt `json:"baseline_capture,omitempty"`
	Comparisons     []profileComparison            `json:"comparisons"`
}

func decodeProfilePairManifest(data []byte, manifest any) error {
	fields, err := profilecheck.ObjectFields(data)
	if err != nil {
		return err
	}
	if raw, ok := fields["pairs"]; ok {
		var pairs []json.RawMessage
		if err := json.Unmarshal(raw, &pairs); err != nil {
			return err
		}
		for i, pair := range pairs {
			if err := profilecheck.ValidateCaptureKeys(pair); err != nil {
				return fmt.Errorf("pair %d: %w", i+1, err)
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(manifest)
}

// A live phase batch lists explicit SQL workloads. Never infer statements,
// bindings or permission to execute them from archived PROFILE results.
func readPhaseBatch(path string) ([]preparedProfilePair, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var batch struct {
		Version   string   `json:"version"`
		Workloads []string `json:"workloads"`
	}
	if decodeProfilePairManifest(data, &batch) != nil || batch.Version != "v1alpha1" || len(batch.Workloads) == 0 {
		return nil, errors.New("--phase-ddl --batch requires a v1alpha1 workloads list of SQL workload files, not saved PROFILE pairs")
	}
	var pairs []preparedProfilePair
	for i, name := range batch.Workloads {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("--batch workload %d requires a path", i+1)
		}
		part, err := readProfileWorkloadFile(resolveOutputPath(filepath.Dir(path), name), false)
		if err != nil {
			return nil, fmt.Errorf("--batch workload %d: %w", i+1, err)
		}
		pairs = append(pairs, part...)
	}
	return pairs, nil
}

func compareProfileBatch(path string, includeTree bool, policy *profileRowPolicy) (profileBatchComparison, error) {
	var report profileBatchComparison
	data, err := os.ReadFile(path)
	if err != nil {
		return report, err
	}
	var batch profileBatchManifest
	if err := decodeProfilePairManifest(data, &batch); err != nil {
		return report, fmt.Errorf("invalid PROFILE batch manifest: %w", err)
	}
	if batch.Version != "v1alpha1" || len(batch.Pairs) == 0 {
		return report, errors.New("PROFILE batch requires version v1alpha1 and at least one pair")
	}

	dir := filepath.Dir(path)
	report.Version = batch.Version
	report.Comparisons = make([]profileComparison, 0, len(batch.Pairs))
	for i, pair := range batch.Pairs {
		if strings.TrimSpace(pair.Baseline) == "" || strings.TrimSpace(pair.Candidate) == "" {
			return profileBatchComparison{}, fmt.Errorf("PROFILE pair %d requires baseline and candidate paths", i+1)
		}
		baseline := resolveOutputPath(dir, pair.Baseline)
		candidate := resolveOutputPath(dir, pair.Candidate)
		comparison, err := compareProfileFiles(baseline, candidate, includeTree, policy)
		if err != nil {
			return profileBatchComparison{}, fmt.Errorf("PROFILE pair %d: %w", i+1, err)
		}
		report.Comparisons = append(report.Comparisons, comparison)
	}
	return report, nil
}
