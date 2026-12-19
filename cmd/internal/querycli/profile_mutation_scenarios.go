package querycli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"cloud.google.com/go/spanner"
	"github.com/apstndb/spanalyzer"
	"github.com/apstndb/spanalyzer/internal/profilecheck"
	"github.com/apstndb/spanemuboost"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// profileMutationWorkload is the --mutation-scenarios input: Mutation API
// writes committed once per schema, each scenario in its own freshly seeded
// database. Cells use the Spanner REST value encoding (INT64 as a decimal
// string, for example); their types come from each schema's DDL, and both
// schemas must resolve every cell to the same type.
type profileMutationWorkload struct {
	Version   string                    `json:"version"`
	Scenarios []profileMutationScenario `json:"scenarios"`
}

type profileMutationScenario struct {
	CaseID    string                `json:"case_id"`
	Mutations []profileMutationSpec `json:"mutations"`
}

// profileMutationSpec is one Mutation API write. Op is insert, update,
// insert_or_update, replace or delete. Writes name columns and rows of
// values; delete names a key_set of full keys, key-prefix ranges, or all.
type profileMutationSpec struct {
	Op      string                 `json:"op"`
	Table   string                 `json:"table"`
	Columns []string               `json:"columns,omitempty"`
	Values  []json.RawMessage      `json:"values,omitempty"`
	KeySet  *profileMutationKeySet `json:"key_set,omitempty"`
}

type profileMutationKeySet struct {
	Keys   []json.RawMessage         `json:"keys,omitempty"`
	Ranges []profileMutationKeyRange `json:"ranges,omitempty"`
	All    bool                      `json:"all,omitempty"`
}

// profileMutationKeyRange takes exactly one start and one end bound, each a
// JSON array holding a prefix of the primary key.
type profileMutationKeyRange struct {
	StartClosed json.RawMessage `json:"start_closed,omitempty"`
	StartOpen   json.RawMessage `json:"start_open,omitempty"`
	EndClosed   json.RawMessage `json:"end_closed,omitempty"`
	EndOpen     json.RawMessage `json:"end_open,omitempty"`
}

// profileMutationScenarioResult reports one scenario's commits. Each side
// committed the same typed mutations once, in its own database seeded like
// the PROFILE databases. MutationCount is CommitStats.mutation_count, null
// when the commit returned none; the difference is then null too.
type profileMutationScenarioResult struct {
	CaseID string `json:"case_id"`
	// Mutations is the number of mutation specs in the scenario; a write
	// spec with several rows of values sends one mutation per row.
	Mutations int `json:"mutations"`
	// TypedMutationsSHA256 digests the resolved table, column and key types
	// with the values, which are equal on both sides.
	TypedMutationsSHA256   string             `json:"typed_mutations_sha256"`
	Baseline               profileCommitProbe `json:"baseline"`
	Candidate              profileCommitProbe `json:"candidate"`
	CandidateMinusBaseline *int64             `json:"candidate_minus_baseline"`
}

// preparedProfileMutationScenario holds a scenario's mutations for each side.
type preparedProfileMutationScenario struct {
	caseID    string
	count     int
	digest    string
	mutations [2][]*spanner.Mutation
}

func readProfileMutationWorkload(path string) (profileMutationWorkload, error) {
	var workload profileMutationWorkload
	data, err := os.ReadFile(path)
	if err != nil {
		return workload, err
	}
	if _, err := profilecheck.ObjectFields(data); err != nil {
		return workload, fmt.Errorf("invalid mutation scenarios: %w", err)
	}
	if err := decodeStrictJSON(data, &workload); err != nil {
		return workload, fmt.Errorf("invalid mutation scenarios: %w", err)
	}
	if workload.Version != "v1alpha1" || len(workload.Scenarios) == 0 {
		return workload, errors.New("mutation scenarios require version v1alpha1 and at least one scenario")
	}
	seen := map[string]bool{}
	for i, scenario := range workload.Scenarios {
		if strings.TrimSpace(scenario.CaseID) == "" || len(scenario.Mutations) == 0 {
			return workload, fmt.Errorf("mutation scenario %d requires case_id and at least one mutation", i+1)
		}
		if seen[scenario.CaseID] {
			return workload, fmt.Errorf("mutation scenario %d: duplicate case_id %q", i+1, scenario.CaseID)
		}
		seen[scenario.CaseID] = true
	}
	return workload, nil
}

func decodeStrictJSON(data []byte, out any) error {
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("expected one JSON document")
	}
	return nil
}

// rejectDuplicateJSONKeys fails when any object, at any depth, repeats a key.
// encoding/json matches field names case-insensitively and keeps the last
// value, so "op" twice or "Op" beside "op" would otherwise pass silently.
func rejectDuplicateJSONKeys(data []byte) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := walkJSONValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("expected one JSON document")
	}
	return nil
}

// Fold each rune to the smallest member of its Unicode case-fold set.
// This matches encoding/json field lookup, including long S and Kelvin
// sign, for which simply lowercasing keys can miss a duplicate.
func foldedJSONKey(key string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for v := unicode.SimpleFold(r); v != r; v = unicode.SimpleFold(v) {
			least = min(least, v)
		}
		return least
	}, key)
}

// walkJSONValue consumes one JSON value from dec, checking object keys.
func walkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string) // object keys are always strings
			folded := foldedJSONKey(key)
			if seen[folded] {
				return fmt.Errorf("duplicate field %q", key)
			}
			seen[folded] = true
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // the closing brace
		return err
	case json.Delim('['):
		for dec.More() {
			if err := walkJSONValue(dec); err != nil {
				return err
			}
		}
		_, err = dec.Token() // the closing bracket
		return err
	}
	return nil
}

// prepareProfileMutationScenarios resolves every scenario against both
// schemas before any runtime starts. It fails when a table, column or key is
// missing on either side, when a value does not match its column type, or
// when the two schemas give a cell different types.
func prepareProfileMutationScenarios(workload profileMutationWorkload, ddls [2]profileSchemaDDL) ([]preparedProfileMutationScenario, error) {
	var catalogs [2]*spanalyzer.Catalog
	for side, ddl := range ddls {
		catalog, err := spanalyzer.BuildSchemaCatalog("profile", strings.Join(ddl.statements, ";\n"))
		if err != nil {
			return nil, fmt.Errorf("mutation scenarios need the %s DDL catalog: %w", profileSideName(side), err)
		}
		catalogs[side] = catalog
	}
	out := make([]preparedProfileMutationScenario, 0, len(workload.Scenarios))
	for i, scenario := range workload.Scenarios {
		prepared := preparedProfileMutationScenario{caseID: scenario.CaseID, count: len(scenario.Mutations)}
		var signatures [2][]string
		for side, catalog := range catalogs {
			for j, spec := range scenario.Mutations {
				mutations, signature, err := buildProfileMutation(catalog, spec)
				if err != nil {
					return nil, fmt.Errorf("mutation scenario %d (%s) mutation %d on %s: %w", i+1, scenario.CaseID, j+1, profileSideName(side), err)
				}
				prepared.mutations[side] = append(prepared.mutations[side], mutations...)
				signatures[side] = append(signatures[side], signature)
			}
		}
		for j := range signatures[0] {
			if signatures[0][j] != signatures[1][j] {
				return nil, fmt.Errorf("mutation scenario %d (%s) mutation %d resolves to different tables, columns or types on the two schemas", i+1, scenario.CaseID, j+1)
			}
		}
		prepared.digest = planReportDigest(strings.Join(signatures[0], "\x00"))
		out = append(out, prepared)
	}
	return out, nil
}

func profileSideName(side int) string {
	return [2]string{"baseline", "candidate"}[side]
}

func profileCatalogTable(catalog *spanalyzer.Catalog, name string) *spanalyzer.Table {
	if table := catalog.Tables[name]; table != nil {
		return table
	}
	var found *spanalyzer.Table
	for key, table := range catalog.Tables {
		if strings.EqualFold(key, name) {
			if found != nil {
				return nil
			}
			found = table
		}
	}
	return found
}

// buildProfileMutation types one spec against a catalog. A write spec yields
// one mutation per row of values; a delete yields one mutation. The signature
// records the resolved names, types and values so both sides can be compared.
func buildProfileMutation(catalog *spanalyzer.Catalog, spec profileMutationSpec) ([]*spanner.Mutation, string, error) {
	table := profileCatalogTable(catalog, spec.Table)
	if strings.TrimSpace(spec.Table) == "" || table == nil {
		return nil, "", fmt.Errorf("unknown table %q", spec.Table)
	}
	tableName := table.Name.String()
	var signature strings.Builder
	fmt.Fprintf(&signature, "%s\x01%s", spec.Op, tableName)
	cell := func(raw json.RawMessage, column *spanalyzer.Column) (spanner.GenericColumnValue, error) {
		typ, err := column.Type.SpannerPB()
		if err != nil {
			return spanner.GenericColumnValue{}, fmt.Errorf("column %s: %w", column.Name, err)
		}
		value := new(structpb.Value)
		if err := protojson.Unmarshal(raw, value); err != nil || !profilecheck.ValidValue(value, typ) {
			return spanner.GenericColumnValue{}, fmt.Errorf("value %s is not a valid %s for column %s", raw, typ.GetCode(), column.Name)
		}
		typeText, _ := protojson.Marshal(typ)
		wire, _ := (proto.MarshalOptions{Deterministic: true}).Marshal(value)
		fmt.Fprintf(&signature, "\x01%s:%s=%x", column.Name, typeText, wire)
		return spanner.GenericColumnValue{Type: typ, Value: value}, nil
	}
	row := func(raw json.RawMessage, columns []*spanalyzer.Column, prefix bool) ([]spanner.GenericColumnValue, error) {
		var cells []json.RawMessage
		if err := json.Unmarshal(raw, &cells); err != nil {
			return nil, fmt.Errorf("row %s must be a JSON array", raw)
		}
		if len(cells) > len(columns) || !prefix && len(cells) != len(columns) {
			return nil, fmt.Errorf("row %s has %d values for %d columns", raw, len(cells), len(columns))
		}
		out := make([]spanner.GenericColumnValue, len(cells))
		for i, c := range cells {
			v, err := cell(c, columns[i])
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
	switch spec.Op {
	case "insert", "update", "insert_or_update", "replace":
		if spec.KeySet != nil || len(spec.Columns) == 0 || len(spec.Values) == 0 {
			return nil, "", fmt.Errorf("%s requires columns and values and takes no key_set", spec.Op)
		}
		columns := make([]*spanalyzer.Column, len(spec.Columns))
		names := make([]string, len(spec.Columns))
		seen := map[string]bool{}
		for i, name := range spec.Columns {
			column, _ := table.Column(name)
			if column == nil {
				return nil, "", fmt.Errorf("unknown column %s.%s", tableName, name)
			}
			if seen[strings.ToLower(column.Name)] {
				return nil, "", fmt.Errorf("duplicate column %s", column.Name)
			}
			seen[strings.ToLower(column.Name)] = true
			columns[i], names[i] = column, column.Name
		}
		var mutations []*spanner.Mutation
		for _, raw := range spec.Values {
			cells, err := row(raw, columns, false)
			if err != nil {
				return nil, "", err
			}
			values := make([]any, len(cells))
			for i, c := range cells {
				values[i] = c
			}
			signature.WriteString("\x02")
			switch spec.Op {
			case "insert":
				mutations = append(mutations, spanner.Insert(tableName, names, values))
			case "update":
				mutations = append(mutations, spanner.Update(tableName, names, values))
			case "insert_or_update":
				mutations = append(mutations, spanner.InsertOrUpdate(tableName, names, values))
			case "replace":
				mutations = append(mutations, spanner.Replace(tableName, names, values))
			}
		}
		return mutations, signature.String(), nil
	case "delete":
		if spec.KeySet == nil || len(spec.Columns) != 0 || len(spec.Values) != 0 {
			return nil, "", errors.New("delete requires a key_set and takes no columns or values")
		}
		keyColumns := make([]*spanalyzer.Column, len(table.PrimaryKey))
		for i, part := range table.PrimaryKey {
			column, _ := table.Column(part.Name)
			if column == nil {
				return nil, "", fmt.Errorf("primary key column %s is not declared", part.Name)
			}
			keyColumns[i] = column
			// The key identity is part of the signature: the same REST range
			// selects different rows when key order or direction differs.
			typ, err := column.Type.SpannerPB()
			if err != nil {
				return nil, "", fmt.Errorf("column %s: %w", column.Name, err)
			}
			typeText, _ := protojson.Marshal(typ) // a Type message always encodes
			fmt.Fprintf(&signature, "\x05pk:%s:%s:desc=%t", column.Name, typeText, part.Desc)
		}
		toKey := func(raw json.RawMessage, prefix bool) (spanner.Key, error) {
			if strings.TrimSpace(string(raw)) == "null" {
				return nil, errors.New("a key or range bound is null; use [] for an unbounded range prefix")
			}
			cells, err := row(raw, keyColumns, prefix)
			if err != nil {
				return nil, err
			}
			key := make(spanner.Key, len(cells))
			for i, c := range cells {
				part, err := planReportMeasurementKeyPart(c)
				if err != nil {
					return nil, err
				}
				key[i] = part
			}
			return key, nil
		}
		set := spec.KeySet
		if set.All && (len(set.Keys) != 0 || len(set.Ranges) != 0) {
			return nil, "", errors.New("key_set all excludes keys and ranges")
		}
		if !set.All && len(set.Keys) == 0 && len(set.Ranges) == 0 {
			return nil, "", errors.New("key_set requires keys, ranges or all")
		}
		var sets []spanner.KeySet
		if set.All {
			signature.WriteString("\x03all")
			sets = append(sets, spanner.AllKeys())
		}
		for _, raw := range set.Keys {
			signature.WriteString("\x03key")
			key, err := toKey(raw, false)
			if err != nil {
				return nil, "", err
			}
			sets = append(sets, key)
		}
		for _, r := range set.Ranges {
			if (r.StartClosed == nil) == (r.StartOpen == nil) || (r.EndClosed == nil) == (r.EndOpen == nil) {
				return nil, "", errors.New("each key range needs exactly one of start_closed and start_open and one of end_closed and end_open")
			}
			startRaw, endRaw := r.StartClosed, r.EndClosed
			kind := spanner.ClosedClosed
			switch {
			case r.StartOpen != nil && r.EndOpen != nil:
				startRaw, endRaw, kind = r.StartOpen, r.EndOpen, spanner.OpenOpen
			case r.StartOpen != nil:
				startRaw, kind = r.StartOpen, spanner.OpenClosed
			case r.EndOpen != nil:
				endRaw, kind = r.EndOpen, spanner.ClosedOpen
			}
			fmt.Fprintf(&signature, "\x03range%d", kind)
			start, err := toKey(startRaw, true)
			if err != nil {
				return nil, "", err
			}
			signature.WriteString("\x04")
			end, err := toKey(endRaw, true)
			if err != nil {
				return nil, "", err
			}
			sets = append(sets, spanner.KeyRange{Start: start, End: end, Kind: kind})
		}
		return []*spanner.Mutation{spanner.Delete(tableName, spanner.KeySets(sets...))}, signature.String(), nil
	}
	return nil, "", fmt.Errorf("unsupported op %q; use insert, update, insert_or_update, replace or delete", spec.Op)
}

// runProfileMutationScenario commits one side's mutations in a fresh fixture
// database and returns its CommitStats.mutation_count.
func runProfileMutationScenario(ctx context.Context, deps profileSeededDeps, runtime spanemuboost.RuntimeHandle, ddl []string, fixture preparedProfileFixture, seed *profileSeedCheckReceipt, mutations []*spanner.Mutation) (_ *int64, err error) {
	trial := deps.trial.database("mutation_probe")
	started := time.Now()
	clients, err := deps.Open(ctx, runtime, ddl, fixture.commits)
	trial.opened(started, err)
	if err != nil {
		return nil, fmt.Errorf("create scenario database: %w", err)
	}
	defer func() {
		if closeErr := trial.close(clients); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("drop scenario database: %w", closeErr))
		}
	}()
	got, err := runProfileSeedCheck(ctx, clients.Client, fixture)
	if err != nil {
		return nil, fmt.Errorf("scenario seed check: %w", err)
	}
	if got.Rows != seed.Rows || got.RowsSHA256 != seed.RowsSHA256 {
		return nil, fmt.Errorf("scenario seed check differs from the PROFILE seed (%d rows, PROFILE %d)", got.Rows, seed.Rows)
	}
	response, err := clients.Client.ReadWriteTransactionWithOptions(ctx, func(ctx context.Context, tx *spanner.ReadWriteTransaction) error {
		return tx.BufferWrite(mutations)
	}, spanner.TransactionOptions{CommitOptions: spanner.CommitOptions{ReturnCommitStats: true}})
	if err != nil {
		return nil, err
	}
	if response.CommitStats == nil {
		return nil, nil
	}
	count := response.CommitStats.GetMutationCount()
	return &count, nil
}
