package querycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanalyzer/internal/querygen"
	"google.golang.org/protobuf/encoding/protojson"
)

// profileConfigInput selects registered query and write targets of one
// catalog as the workload of a schema-pair capture. The config supplies each
// target's SQL and parameter types, and the cases file supplies case IDs and
// binding values.
type profileConfigInput struct {
	Extraction                     *extractionEvidence
	ConfigPath, Catalog, CasesPath string
}

// profileConfigCases is the --cases input.
type profileConfigCases struct {
	Version string              `json:"version"`
	Cases   []profileConfigCase `json:"cases"`
}

type profileConfigCase struct {
	CaseID string `json:"case_id"`
	// Target is a plan-report target_id: query/<name>, a variant's target
	// ID, or write/<name>.
	Target string `json:"target"`
	// Values holds one REST-encoded value per bound parameter of the
	// target, for example a string for INT64.
	Values map[string]json.RawMessage `json:"values"`
}

// profileConfigReceipt records the config inputs of a report.
type profileConfigReceipt struct {
	ConfigSHA256 string                      `json:"config_sha256"`
	Catalog      string                      `json:"catalog"`
	CasesSHA256  string                      `json:"cases_sha256"`
	Targets      []profileConfigTargetRecord `json:"targets"`
}

// profileConfigTargetRecord maps a case to the target it ran. SQLSHA256 and
// BindingsSHA256 use plan-compare's digests, so the two reports can be
// joined on them.
type profileConfigTargetRecord struct {
	CaseID         string `json:"case_id"`
	TargetID       string `json:"target_id"`
	SQLSHA256      string `json:"sql_sha256"`
	BindingsSHA256 string `json:"bindings_sha256"`
}

type profileConfigTarget struct {
	sql      string
	params   []querygen.QueryCodegenParam
	problem  string
	bindings string
}

// profileConfigPairs plans the catalog's targets under both DDL files, as
// plan-compare does, and turns each case into a workload pair. Every
// rejection happens here, before a runtime starts.
func profileConfigPairs(input profileConfigInput, baselineDDL, candidateDDL string) ([]preparedProfilePair, *profileConfigReceipt, error) {
	config, err := readConfig(input.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	configDigest, err := planReportFileDigest(input.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	sides, err := preparePlanCompareSides(config, filepath.Dir(input.ConfigPath), planCompareOptions{
		Catalog: input.Catalog, BaselineDDL: baselineDDL, CandidateDDL: candidateDDL,
	})
	if err != nil {
		return nil, nil, err
	}
	var targets [2]map[string]profileConfigTarget
	for i, side := range sides {
		targets[i] = profileConfigTargets(side.config, side.plan)
	}
	data, err := os.ReadFile(input.CasesPath)
	if err != nil {
		return nil, nil, err
	}
	cases, err := readProfileConfigCases(data)
	if err != nil {
		return nil, nil, err
	}
	receipt := &profileConfigReceipt{
		ConfigSHA256: configDigest, Catalog: input.Catalog, CasesSHA256: planReportDigest(string(data)),
		Targets: make([]profileConfigTargetRecord, 0, len(cases.Cases)),
	}
	pairs := make([]preparedProfilePair, 0, len(cases.Cases))
	seen := map[string]bool{}
	for i, c := range cases.Cases {
		label := fmt.Sprintf("PROFILE case %d (%s)", i+1, c.CaseID)
		if seen[c.CaseID] {
			return nil, nil, fmt.Errorf("%s: duplicate case_id", label)
		}
		seen[c.CaseID] = true
		pair, record, err := profileConfigPair(c, targets, input.Catalog)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", label, err)
		}
		pairs = append(pairs, pair)
		receipt.Targets = append(receipt.Targets, record)
	}
	if input.Extraction != nil {
		selected := make(map[string]bool, len(receipt.Targets))
		for _, t := range receipt.Targets {
			selected[t.TargetID] = true
		}
		for _, side := range sides {
			if err := input.Extraction.checkPlanTargets(side.config, side.plan, selected); err != nil {
				return nil, nil, err
			}
		}
	}
	return pairs, receipt, nil
}

func readProfileConfigCases(data []byte) (profileConfigCases, error) {
	var out profileConfigCases
	fields, err := profilecheck.ObjectFields(data)
	if err != nil {
		return out, fmt.Errorf("invalid PROFILE cases: %w", err)
	}
	if raw, ok := fields["cases"]; ok {
		var cases []json.RawMessage
		if err := json.Unmarshal(raw, &cases); err != nil {
			return out, fmt.Errorf("invalid PROFILE cases: %w", err)
		}
		for i, c := range cases {
			caseFields, err := profilecheck.ObjectFields(c)
			if err != nil {
				return out, fmt.Errorf("invalid PROFILE case %d: %w", i+1, err)
			}
			if values, ok := caseFields["values"]; ok && string(values) != "null" {
				if _, err := profilecheck.ObjectFields(values); err != nil {
					return out, fmt.Errorf("invalid PROFILE case %d values: %w", i+1, err)
				}
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, fmt.Errorf("invalid PROFILE cases: %w", err)
	}
	if out.Version != "v1alpha1" || len(out.Cases) == 0 {
		return out, errors.New("PROFILE cases require version v1alpha1 and at least one case")
	}
	for i, c := range out.Cases {
		if strings.TrimSpace(c.CaseID) == "" || strings.TrimSpace(c.Target) == "" || c.Values == nil {
			return out, fmt.Errorf("PROFILE case %d requires case_id, target and explicit values (they may be empty)", i+1)
		}
	}
	return out, nil
}

// profileConfigTargets indexes one side's targets by target ID with the SQL
// and parameters plan-report would analyze. Federated targets are already
// removed by preparePlanCompareSides.
func profileConfigTargets(config querygen.QueryCodegenConfig, plan *querygen.QueryCodegenPlan) map[string]profileConfigTarget {
	out := map[string]profileConfigTarget{}
	configQueries := queryCodegenQueriesByName(config.Queries)
	bindings := planCompareBindingDigests(config, plan)
	for _, query := range querygen.ExpandPlanReportQueries(plan.Queries) {
		reportQuery, params := initialReportQuery(query, planReportConfigQuery(configQueries, query))
		target := profileConfigTarget{sql: reportQuery.SQL, params: params, bindings: bindings[reportQuery.TargetID]}
		switch {
		case query.PlanningError != "":
			target.problem = "does not plan offline: " + query.PlanningError
		case query.ReportSkipReason != "":
			target.problem = "has no SQL target: " + query.ReportSkipReason
		case strings.TrimSpace(reportQuery.SQL) == "":
			target.problem = "has no SQL"
		}
		out[reportQuery.TargetID] = target
	}
	return out
}

// PROFILE fixtures only apply DDL. Without descriptors, ParseTypeSpec
// cannot distinguish a message from an enum, even inside an array or
// struct. Treating both as PROTO would skip enum number validation.
func profileNeedsProtoDescriptors(spec *spanalyzer.TypeSpec) bool {
	if spec == nil {
		return false
	}
	if spec.ProtoTypeFQN != "" || profileNeedsProtoDescriptors(spec.ArrayElement) {
		return true
	}
	for _, field := range spec.StructFields {
		if profileNeedsProtoDescriptors(field.Type) {
			return true
		}
	}
	return false
}

// profileConfigPair resolves one case. Both sides must resolve the target to
// the same SQL and parameter types; otherwise a difference in the captures
// could not be attributed to the schema alone.
func profileConfigPair(c profileConfigCase, targets [2]map[string]profileConfigTarget, catalog string) (preparedProfilePair, profileConfigTargetRecord, error) {
	var record profileConfigTargetRecord
	var resolved [2]profileConfigTarget
	for i, name := range []string{"baseline", "candidate"} {
		target, ok := targets[i][c.Target]
		if !ok {
			return preparedProfilePair{}, record, fmt.Errorf("target %q is not a query or write target of catalog %q under the %s DDL", c.Target, catalog, name)
		}
		if target.problem != "" {
			return preparedProfilePair{}, record, fmt.Errorf("target %q %s under the %s DDL", c.Target, target.problem, name)
		}
		resolved[i] = target
	}
	if resolved[0].sql != resolved[1].sql || resolved[0].bindings != resolved[1].bindings {
		return preparedProfilePair{}, record, fmt.Errorf("target %q resolves to different SQL or parameter types under the baseline and candidate DDL", c.Target)
	}
	bindings := profileBindings{}
	declared := map[string]bool{}
	for _, param := range resolved[0].params {
		switch strings.ToLower(strings.TrimSpace(param.Optional)) {
		case "orderby_choice", "sql_choice":
			// Choice selectors are SQL, not bind parameters.
			continue
		}
		declared[strings.ToLower(param.Name)] = true
		value, ok := c.Values[param.Name]
		if !ok {
			return preparedProfilePair{}, record, fmt.Errorf("missing value for parameter %q (%s)", param.Name, param.Type)
		}
		spec, err := spanalyzer.ParseTypeSpec("param", param.Type)
		if err != nil {
			return preparedProfilePair{}, record, fmt.Errorf("parameter %q: %w", param.Name, err)
		}
		if profileNeedsProtoDescriptors(spec) {
			return preparedProfilePair{}, record, fmt.Errorf("parameter %q type %s requires proto descriptors, which PROFILE --cases does not apply", param.Name, param.Type)
		}
		typ, err := spec.SpannerPB()
		if err != nil {
			return preparedProfilePair{}, record, fmt.Errorf("parameter %q type %s: %w", param.Name, param.Type, err)
		}
		encoded, err := protojson.Marshal(typ)
		if err != nil {
			return preparedProfilePair{}, record, fmt.Errorf("parameter %q type %s: %w", param.Name, param.Type, err)
		}
		bindings[param.Name] = struct {
			Type  json.RawMessage `json:"type"`
			Value json.RawMessage `json:"value"`
		}{Type: encoded, Value: value}
	}
	for name := range c.Values {
		if !declared[strings.ToLower(name)] {
			return preparedProfilePair{}, record, fmt.Errorf("value %q is not a bound parameter of target %q", name, c.Target)
		}
	}
	if len(bindings) != len(c.Values) {
		return preparedProfilePair{}, record, errors.New("values name a parameter more than once")
	}
	sql := resolved[0].sql
	pair, err := prepareProfilePair(profileWorkloadPair{CaseID: c.CaseID, Baseline: sql, Candidate: sql, Bindings: bindings}, true)
	if err != nil {
		return preparedProfilePair{}, record, fmt.Errorf("target %q: %w", c.Target, err)
	}
	record = profileConfigTargetRecord{CaseID: c.CaseID, TargetID: c.Target, SQLSHA256: planReportDigest(sql), BindingsSHA256: resolved[0].bindings}
	return pair, record, nil
}

// profileConfigFlagError checks the config inputs before any file is read.
func profileConfigFlagError(config, catalog, cases, capture, baselineDDL string) error {
	switch {
	case config == "" && catalog == "" && cases == "":
		return nil
	case config == "" || catalog == "" || cases == "":
		return errors.New("--config, --catalog and --cases are required together")
	case capture != "":
		return errors.New("--cases and --capture are alternative workloads; give one")
	case baselineDDL == "":
		return errors.New("--cases requires --fixture, --baseline-ddl and --candidate-ddl")
	}
	return nil
}

// profileConfigCaseIDs lists the case IDs, for tests and diagnostics.
func profileConfigCaseIDs(pairs []preparedProfilePair) []string {
	ids := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		ids = append(ids, pair.CaseID)
	}
	return slices.Clip(ids)
}
