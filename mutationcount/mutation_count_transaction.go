package mutationcount

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Transaction describes DML executed in statement order followed
// by buffered wire mutations in commit order. Both inputs must be nonempty.
// It does not describe SDK call order: buffered mutations execute after DML,
// even when the application buffered them first. No statement is executed.
type Transaction struct {
	Statements []string        `json:"statements" yaml:"statements"`
	Mutations  json.RawMessage `json:"mutations" yaml:"mutations"`
}

// AnalyzeTransaction estimates one mixed DML and Mutation API transaction.
// Each DML statement and the buffered commit retain separate quota boundaries;
// the cumulative total is not compared to a single 80,000-mutation limit.
// Provably disjoint complete primary keys on ordinary tables without FK or
// interleave relationships retain the sum of component upper bounds. An exact
// sum is retained when both component counts are exact and the shared tables
// have no secondary indexes or meet the ordinary non-unique index rule.
// That rule requires DDL-declared global indexes without filtering or stored
// columns, exact index effects, and no repeated DML keys on shared tables.
// Other disjoint cases retain a zero lower bound.
// Single-row UPDATEs can refine the total when the DML and buffered keys
// provably match, both stages are exact and the asserted old images agree.
// Related writes without a key proof keep an unknown combined interval. A
// matching whole-transaction observation can refine the total,
// never its individual parts. UPDATE/DELETE cardinality remains caller-supplied.
func (a *Analyzer) AnalyzeTransaction(input Transaction, options Options) (Report, error) {
	ops, err := a.dmlOperations(input.Statements)
	if err != nil {
		return Report{}, err
	}
	buffered, err := decodeMutationCountInput(a.schema, input.Mutations)
	if err != nil {
		return Report{}, err
	}
	if len(buffered) == 0 {
		return Report{}, fmt.Errorf("mixed transaction requires buffered mutations")
	}
	// Canonical JSON ignores object layout while retaining SQL text and both
	// sequence orders. A subset observation cannot acquire this input identity.
	var mutations interface{}
	if err := json.Unmarshal(input.Mutations, &mutations); err != nil {
		return Report{}, err
	}
	b, err := json.Marshal(struct {
		Statements []string    `json:"statements"`
		Mutations  interface{} `json:"mutations"`
	}{input.Statements, mutations})
	if err != nil {
		return Report{}, err
	}
	return a.analyze(append(ops, buffered...), digestMutationInput("mixed_transaction", b), "mixed_dml_mutation_transaction", options)
}

// BufferedCommit retains only the buffered subset's modeled
// boundary. A whole-transaction CommitStats observation does not refine it.
type BufferedCommit struct {
	Count   Interval `json:"count" yaml:"count"`
	Verdict string   `json:"limit_verdict" yaml:"limit_verdict"`
}

func analyzeMixedMutationCount(s *mutationCountSchemaModel, dml, buffered []mutationCountOperation, strategy string) (Analysis, error) {
	statements, err := analyzeMutationCount(s, dml, strategy)
	if err != nil {
		return Analysis{}, err
	}
	commit, err := analyzeMutationCount(s, buffered, strategy)
	if err != nil {
		return Analysis{}, err
	}
	a := Analysis{
		Strategy: strategy, Count: mutationAdd(statements.Count, commit.Count),
		LimitScope:   "dml_statements_and_buffered_commit_separately",
		LimitVerdict: "within_each_model_boundary_only",
		Results:      append(statements.Results, commit.Results...), OperationCount: len(dml) + len(buffered),
		Statements:     statements.Statements,
		BufferedCommit: &BufferedCommit{Count: commit.Count, Verdict: commit.LimitVerdict},
		Reasons:        append(statements.Reasons, commit.Reasons...),
	}
	// A complete key proof on isolated ordinary tables permits a combined
	// upper. An exact sum requires exact components and independent index
	// effects for the calibrated ordinary non-unique index shapes.
	// See https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mixed-transactions-and-evidence-20261112.md.
	related := mutationRelatedTables(s, dml)
	for _, op := range buffered {
		if !related[strings.ToLower(op.Table)] {
			continue
		}
		isolated := mutationIsolatedTables(s)
		disjoint, repeatedDML := mutationStageKeysDisjoint(s, dml, buffered, related, isolated)
		if disjoint {
			if a.Count.exact() && mutationMixedIndexEffectsAdditive(s, buffered, related, a.Results, repeatedDML) {
				a.Reasons = append(a.Reasons, "mixed_stage_disjoint_primary_keys_exact_sum")
			} else {
				a.Count.Lower = 0
				a.Reasons = append(a.Reasons, "mixed_stage_disjoint_primary_keys_upper_bound")
			}
		} else if strategy == "row-image" && a.Count.exact() && mutationSameRowUpdates(s, dml, buffered, isolated) {
			// The buffered component already combines repeated updates by key.
			// Never merge it with the last DML statement or add raw writes.
			a.Reasons = append(a.Reasons, "mixed_stage_same_row_update_sum")
		} else {
			a.Count = mutationUncertain(0, nil)
			a.BufferedCommit.Count = mutationUncertain(0, nil)
			a.BufferedCommit.Verdict = "indeterminate"
			a.Reasons = append(a.Reasons, "mixed_stage_related_writes_not_calibrated")
		}
		break
	}
	verdicts := []string{statements.LimitVerdict, a.BufferedCommit.Verdict}
	for _, v := range verdicts {
		if strings.HasPrefix(v, "model_exceeds_") {
			a.LimitVerdict = "model_exceeds_transaction_component_limit"
			break
		}
		if v == "indeterminate" {
			a.LimitVerdict = "indeterminate"
		}
	}
	if strategy == "shape" {
		a.LimitVerdict = "comparison_only"
	}
	slices.Sort(a.Reasons)
	a.Reasons = slices.Compact(a.Reasons)
	return a, nil
}

func mutationMixedIndexEffectsAdditive(s *mutationCountSchemaModel, buffered []mutationCountOperation, related map[string]bool, estimates []Estimate, repeatedDML bool) bool {
	sharedIndexed := make(map[string]bool)
	for _, op := range buffered {
		table := strings.ToLower(op.Table)
		indexes := s.Indexes[table]
		if !related[table] || len(indexes) == 0 || sharedIndexed[table] {
			continue
		}
		if repeatedDML {
			return false
		}
		for _, index := range indexes {
			unique, known := s.DeclaredIndexUnique[index.Name]
			// A snapshot boolean can default to false when omitted in JSON.
			// The calibrated rule needs explicit DDL provenance.
			if index.Origin != "ddl" || !known || unique || index.Managed ||
				index.NullFiltered || index.PredicateUnknown || len(index.Stored) != 0 {
				return false
			}
		}
		sharedIndexed[table] = true
	}
	if len(sharedIndexed) == 0 {
		return true
	}
	for _, estimate := range estimates {
		if sharedIndexed[strings.ToLower(estimate.Table)] && slices.ContainsFunc(estimate.IndexEffects, func(effect IndexEffect) bool {
			return !effect.Count.exact()
		}) {
			return false
		}
	}
	return true
}

func mutationRelatedTables(s *mutationCountSchemaModel, dml []mutationCountOperation) map[string]bool {
	// An undirected closure is deliberately conservative: shared ancestors or
	// FK targets can connect indirect effects even when target names differ.
	related := map[string]bool{}
	for _, op := range dml {
		related[strings.ToLower(op.Table)] = true
	}
	connect := func(left, right string) bool {
		left, right = strings.ToLower(left), strings.ToLower(right)
		if left == "" || right == "" || related[left] == related[right] {
			return false
		}
		related[left], related[right] = true, true
		return true
	}
	for changed := true; changed; {
		changed = false
		for name, t := range s.Tables {
			changed = connect(name, t.Parent) || changed
		}
		for _, fk := range s.ForeignKeys {
			changed = connect(fk.Table, fk.Referenced) || changed
		}
	}
	return related
}
