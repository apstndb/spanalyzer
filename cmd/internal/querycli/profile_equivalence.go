package querycli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type profileRowPolicy struct {
	Mode    string   `json:"mode"`
	Columns []string `json:"unordered_array_columns,omitempty"`
}

func (p *profileRowPolicy) bind(fs *flag.FlagSet) {
	fs.Func("equivalence-mode", "SELECT row comparison: ordered or multiset (default multiset, or comparison from --rewrites)", func(s string) error {
		if p.Mode != "" || (s != "ordered" && s != "multiset") {
			return errors.New("choose ordered or multiset once")
		}
		p.Mode = s
		return nil
	})
	fs.Func("unordered-array-column", "compare one named top-level ARRAY output as an element multiset in all SELECT pairs, repeatable", func(s string) error {
		if strings.TrimSpace(s) == "" || slices.Contains(p.Columns, s) {
			return errors.New("expected a distinct nonempty output column name")
		}
		p.Columns = append(p.Columns, s)
		return nil
	})
}

func (p profileRowPolicy) resolve(rewrites *profileRewrites, writes bool) (*profileRowPolicy, error) {
	if p.Mode == "" && len(p.Columns) == 0 {
		return nil, nil
	}
	if writes {
		return nil, errors.New("--equivalence-mode and --unordered-array-column require read-only PROFILE comparisons")
	}
	if rewrites != nil {
		if p.Mode != "" && p.Mode != rewrites.order {
			return nil, errors.New("--equivalence-mode conflicts with --rewrites comparison")
		}
		p.Mode = rewrites.order
	} else if p.Mode == "" {
		p.Mode = "multiset"
	}
	return &p, nil
}

func (p *profileRowPolicy) apply(pairs []preparedProfilePair) error {
	if p == nil {
		return nil
	}
	for i := range pairs {
		if pairs[i].dml != "" {
			return fmt.Errorf("pair %d: --equivalence-mode and --unordered-array-column require SELECT pairs", i+1)
		}
	}
	for i := range pairs {
		pairs[i].rowPolicy = p
	}
	return nil
}

type rowPolicyError struct{ reason string }

func rowPolicyCode(err error) string {
	if problem, ok := errors.AsType[*rowPolicyError](err); ok {
		return problem.reason
	}
	return "row_policy_error"
}

func (e *rowPolicyError) Error() string { return "PROFILE comparison: " + e.reason }

func (p *profileRowPolicy) positions(rowType *spannerpb.StructType) ([]int, error) {
	var positions []int
	for _, name := range p.Columns {
		column := -1
		for i, field := range rowType.GetFields() {
			if field.GetName() != name {
				continue
			}
			if column != -1 || field.GetType().GetCode() != spannerpb.TypeCode_ARRAY {
				return nil, &rowPolicyError{"unordered_array_column_ambiguous_or_not_array"}
			}
			column = i
		}
		if column < 0 {
			return nil, &rowPolicyError{"unordered_array_column_missing"}
		}
		positions = append(positions, column)
	}
	return positions, nil
}

// Sort only the selected outer list. A deterministic wire key keeps each
// typed element intact, including nested ARRAY fields of STRUCTs. NULL
// elements and duplicates participate; an outer NULL stays distinct from [].
func orderedElements(value *structpb.Value) (*structpb.Value, error) {
	list := value.GetListValue()
	if list == nil || len(list.Values) < 2 {
		return value, nil
	}
	type item struct {
		key   []byte
		value *structpb.Value
	}
	items := make([]item, len(list.Values))
	for i, v := range list.Values {
		key, err := (proto.MarshalOptions{Deterministic: true}).Marshal(v)
		if err != nil {
			return nil, err
		}
		items[i] = item{key, v}
	}
	slices.SortFunc(items, func(a, b item) int { return bytes.Compare(a.key, b.key) })
	sorted := make([]*structpb.Value, len(items))
	for i, item := range items {
		sorted[i] = item.value
	}
	return structpb.NewListValue(&structpb.ListValue{Values: sorted}), nil
}

// Work on validated captures only. Revalidate the projected rows to reuse
// the normal type and binding checks without copying protobuf message state.
// Raw input, execution metrics and any recorded baseline remain untouched.
func (p *profileRowPolicy) project(in *loadedProfile) (*loadedProfile, error) {
	if p == nil {
		return in, nil
	}
	if in.DML != "" {
		return nil, &rowPolicyError{"row_policy_requires_select"}
	}
	out := *in
	out.rowPolicy = p
	if len(p.Columns) == 0 {
		return &out, nil
	}
	positions, err := p.positions(in.Result.GetMetadata().GetRowType())
	if err != nil {
		return nil, err
	}
	out.arrayPositions = positions
	rows := make([]*structpb.ListValue, len(in.Result.Rows))
	for i, row := range in.Result.Rows {
		values := slices.Clone(row.Values)
		for _, j := range positions {
			values[j], err = orderedElements(values[j])
			if err != nil {
				return nil, err
			}
		}
		rows[i] = &structpb.ListValue{Values: values}
	}
	out.Decoded, err = profilecheck.Validate(&profilecheck.Decoded{
		Capture: in.Capture,
		Result:  spannerpb.ResultSet{Metadata: in.Result.Metadata, Stats: in.Result.Stats, Rows: rows},
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func compatibleRowPolicy(a, b *loadedProfile) *rowPolicyError {
	if !slices.Equal(a.arrayPositions, b.arrayPositions) {
		return &rowPolicyError{"unordered_array_column_position"}
	}
	return nil
}

func (p *profileRowPolicy) ordered() bool { return p != nil && p.Mode == "ordered" }
