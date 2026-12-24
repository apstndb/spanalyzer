// Package mutationcount estimates mutation intervals for Spanner writes
// without connecting to a database. Use New with a schema from ddl.Parse,
// or NewFromDDL for scripts that also declare queues.
//
// AnalyzeMutations accepts a buffered Mutation API commit. AnalyzeDML
// respects SQL statement boundaries. Use AnalyzeTransaction to model DML
// followed by buffered mutations. Keep observations and row facts separate
// from the baseline estimate. Unknown upper bounds remain nil.
// Use [Analyzer.UpdateBudgets] to compare individual and combined column
// updates without supplying row values.
package mutationcount

import (
	"encoding/json"
	"fmt"
	"reflect"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
	"github.com/apstndb/spanalyzer/schema"
	"google.golang.org/protobuf/encoding/protojson"
)

// New reuses a parsed catalog and derives additional write facts from the
// original DDL. A digest mismatch or an unsupported expression key fails
// before any estimates are produced, even for writes to other tables.
func New(snapshot schema.Snapshot) (*Analyzer, error) {
	c, err := catalogmodel.ForAnalysis(snapshot)
	if err != nil {
		return nil, err
	}
	_, sql := snapshot.DDL()
	model, err := modelFromCatalog(c, sql, sql, nil)
	if err != nil {
		return nil, err
	}
	if model.SourceSHA256 != snapshot.SHA256() {
		return nil, fmt.Errorf("schema digest does not match DDL")
	}
	return &Analyzer{schema: model}, nil
}

// AnalyzeMutations estimates one Mutation API commit. It reads protobuf
// values directly and uses their canonical proto-JSON representation for
// input identity. JSON supplied separately with different field spellings or
// explicit defaults may have a different digest.
func (a *Analyzer) AnalyzeMutations(messages []*spannerpb.Mutation, opts Options) (Report, error) {
	var ops []mutationCountOperation
	wire := make([]json.RawMessage, len(messages))
	for n, m := range messages {
		// The generated oneof accessors dereference a typed nil wrapper.
		if m == nil || m.GetOperation() == nil || reflect.ValueOf(m.GetOperation()).IsNil() {
			return Report{}, fmt.Errorf("mutation %d: missing operation", n)
		}
		part, err := mutationCountOperations(a.schema, m)
		if err != nil {
			return Report{}, fmt.Errorf("mutation %d: %w", n, err)
		}
		ops = append(ops, part...)
		wire[n], err = protojson.Marshal(m)
		if err != nil {
			return Report{}, fmt.Errorf("mutation %d: %w", n, err)
		}
	}
	encoded, err := json.Marshal(wire)
	if err != nil {
		return Report{}, err
	}
	return a.mutationsReport(ops, encoded, opts)
}
