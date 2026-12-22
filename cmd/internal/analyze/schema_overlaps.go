package analyze

import (
	"slices"
	"strings"

	"github.com/apstndb/spanalyzer/mutationcount"
	"github.com/apstndb/spanalyzer/schema"
)

// Compare A to B directionally. A key match alone says nothing about
// substitutability, selectivity, row width or the cost of fetching the base.
type indexOverlap struct {
	Index                string `json:"index"`
	Kind                 string `json:"kind"`
	OtherIndex           string `json:"other_index,omitempty"` // absent when comparing to the primary key
	UniqueStricter       bool   `json:"unique_stricter"`
	UniquePreserved      bool   `json:"unique_preserved"`
	FilterCompatible     bool   `json:"filter_compatible"`
	StoredCovered        bool   `json:"stored_covered"`
	InterleaveCompatible bool   `json:"interleave_compatible"`
	EffectiveOrderPrefix bool   `json:"effective_order_prefix"`
	WiderEntryCaveat     bool   `json:"wider_entry_caveat"`
}

func keyPrefix(a, b []schema.Key) bool {
	if len(a) == 0 || len(a) > len(b) {
		return false
	}
	for i, k := range a {
		other := b[i]
		// EqualFold would conflate string literals within expression keys.
		if k.Desc != other.Desc || k.Expression != other.Expression || !strings.EqualFold(k.Name, other.Name) {
			return false
		}
	}
	return true
}

func indexOverlaps(table schema.Table, indexes []schema.Index) []indexOverlap {
	matches := []indexOverlap{}
	pk := schema.Index{Keys: table.PrimaryKey, Unique: true}
	if table.Interleave != nil {
		pk.InterleaveIn = table.Interleave.Parent
	}
	for _, col := range table.Columns {
		pk.StoredColumns = append(pk.StoredColumns, col.Name)
	}
	for i, a := range indexes {
		switch {
		case len(a.Keys) == len(pk.Keys) && keyPrefix(a.Keys, pk.Keys):
			matches = append(matches, compareIndex(a, pk, "pk_exact_duplicate"))
		case keyPrefix(a.Keys, pk.Keys):
			matches = append(matches, compareIndex(a, pk, "pk_prefix"))
		case keyPrefix(pk.Keys, a.Keys):
			matches = append(matches, compareIndex(a, pk, "pk_superset"))
		}
		for j, b := range indexes {
			if i == j || !keyPrefix(a.Keys, b.Keys) {
				continue
			}
			kind := "index_prefix"
			if len(a.Keys) == len(b.Keys) {
				kind = "exact_duplicate_index"
			}
			matches = append(matches, compareIndex(a, b, kind))
		}
	}
	return matches
}

func compareIndex(a, b schema.Index, kind string) indexOverlap {
	// NULL_FILTERED also excludes rows with a NULL in a suffix key.
	// Do not infer that such a key is non-null or that two predicates imply each other.
	compatible := a.NullFiltered == b.NullFiltered && a.PredicateSQL == b.PredicateSQL &&
		(!a.NullFiltered || len(a.Keys) == len(b.Keys))
	unique := !a.Unique || (b.Unique && len(b.Keys) == len(a.Keys) && compatible)
	if kind == "pk_exact_duplicate" || kind == "pk_superset" {
		// The complete PK determines at most one row even within a filtered subset.
		unique = true
	}
	return indexOverlap{
		Index: a.Name, Kind: kind, OtherIndex: b.Name,
		UniqueStricter:       a.Unique && kind == "pk_prefix",
		UniquePreserved:      unique,
		FilterCompatible:     compatible,
		StoredCovered:        b.ContainsColumns(a.StoredColumns...),
		InterleaveCompatible: strings.EqualFold(a.InterleaveIn, b.InterleaveIn),
		EffectiveOrderPrefix: keyPrefix(slices.Concat(a.Keys, a.Implicit), slices.Concat(b.Keys, b.Implicit)),
		WiderEntryCaveat:     len(b.Keys) > len(a.Keys) || !a.ContainsColumns(b.StoredColumns...),
	}
}

// Compare the declared index to the predicted layout in one direction.
// Placement and the physical index name cannot be read from this forecast.
type backingIndexOverlap struct {
	DeclaredIndex        string `json:"declared_index"`
	PredictionIndex      int    `json:"prediction_index"`
	Kind                 string `json:"kind"`
	UniquePreserved      bool   `json:"unique_preserved"`
	FilterCompatible     bool   `json:"filter_compatible"`
	StoredCovered        bool   `json:"stored_covered"`
	EffectiveOrderPrefix bool   `json:"effective_order_prefix"`
	StoringSupported     bool   `json:"storing_supported"`
	ForceIndexPortable   bool   `json:"force_index_portable"`
}

func backingIndexOverlaps(table string, declared []schema.Index, predicted []mutationcount.PredictedBackingIndex) []backingIndexOverlap {
	matches := []backingIndexOverlap{}
	for position, layout := range predicted {
		if layout.Table != table {
			continue
		}
		// PredictBackingIndexes withholds layouts with descending keys.
		target := schema.Index{Keys: ascendingKeys(layout.Keys), Implicit: ascendingKeys(layout.Implicit), Unique: layout.Unique, NullFiltered: layout.NullFiltered}
		for _, idx := range declared {
			var kind string
			switch {
			case len(idx.Keys) == len(target.Keys) && keyPrefix(idx.Keys, target.Keys):
				kind = "exact_keys"
			case keyPrefix(idx.Keys, target.Keys):
				kind = "declared_prefix_of_backing"
			case keyPrefix(target.Keys, idx.Keys):
				kind = "backing_prefix_of_declared"
			default:
				continue
			}
			guards := compareIndex(idx, target, kind)
			// A unique prefix determines at most one row for every longer key.
			// A NULL_FILTERED prefix leaves out rows that can still be subject
			// to the declared uniqueness constraint.
			if kind == "backing_prefix_of_declared" && target.Unique && !target.NullFiltered {
				guards.UniquePreserved = true
			}
			matches = append(matches, backingIndexOverlap{
				DeclaredIndex: idx.Name, PredictionIndex: position, Kind: kind,
				UniquePreserved: guards.UniquePreserved, FilterCompatible: guards.FilterCompatible,
				StoredCovered: guards.StoredCovered, EffectiveOrderPrefix: guards.EffectiveOrderPrefix,
				StoringSupported: false, ForceIndexPortable: false,
			})
		}
	}
	return matches
}

func ascendingKeys(names []string) []schema.Key {
	keys := make([]schema.Key, len(names))
	for i, name := range names {
		keys[i].Name = name
	}
	return keys
}
