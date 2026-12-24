package analyze

import (
	"slices"
	"strings"

	"cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/schema"
)

type indexAdvisory struct {
	Code    string   `json:"code"`
	Columns []string `json:"columns"`
	Message string   `json:"message"`
}

// A sole explicit flag can precede a timestamp in the implicit primary
// key suffix. Inspect that physical order for flag_time_prefix, stopping at
// expressions where the underlying value distribution is unknown.
func (c indexCandidate) advisories(t schema.Table) []indexAdvisory {
	var result []indexAdvisory
	var prefix []string
	report := func(code, message string) {
		result = append(result, indexAdvisory{Code: code, Columns: slices.Clone(prefix), Message: message})
	}
	for i, key := range slices.Concat(c.Keys, c.Implicit) {
		p := slices.IndexFunc(t.Columns, func(col schema.Column) bool { return col.Name == key.Name })
		if key.Name == "" || p < 0 {
			break
		}
		col := t.Columns[p]
		prefix = append(prefix, col.Name)
		name := strings.ReplaceAll(strings.ToLower(col.Name), "_", "")
		if col.Type.GetCode() == spannerpb.TypeCode_TIMESTAMP {
			if i > 0 {
				report("flag_time_prefix", "A possible low-cardinality key prefix followed by a TIMESTAMP can concentrate writes or skew partitions. Review actual frequency and skew, and for a sparse hot subset consider a nullable generated BOOL STORED column with a NULL_FILTERED index and matching query rewrite after validating null handling and read/write cost.")
			} else {
				if name == "deletedat" && col.NotNull {
					report("soft_delete_time", "If the leading non-null timestamp tracks soft deletes, active rows may cluster on a sentinel value and timestamps may concentrate writes. Check how updates affect old index entries.")
				} else if name == "deletedat" {
					report("soft_delete_time", "If the leading timestamp tracks soft deletes, active rows may cluster on NULL and timestamps may concentrate writes. Check how updates affect old index entries.")
				}
				if col.AllowCommitTimestamp {
					report("commit_timestamp_leading", "The leading TIMESTAMP key has allow_commit_timestamp=true, which can concentrate writes if values are mostly monotonic. Verify actual write distribution because the option alone does not prove monotonic writes.")
				}
			}
			break
		}
		if !possibleFlag(col, name) {
			break
		}
		if i == 0 && len(c.Keys) == 1 {
			report("low_cardinality_key", "The sole explicit key column may have low cardinality. Review actual selectivity, skew, and write concentration before adding or keeping this index.")
		}
	}
	return result
}

func possibleFlag(col schema.Column, name string) bool {
	switch col.Type.GetCode() {
	case spannerpb.TypeCode_BOOL:
		return true
	case spannerpb.TypeCode_STRING, spannerpb.TypeCode_INT64:
		if col.Type.GetCode() == spannerpb.TypeCode_STRING && col.Length != nil && *col.Length == 1 {
			return true
		}
		return strings.HasSuffix(name, "flag") || (name != "flags" && len(name) == 5 && strings.HasPrefix(name, "flag") && name[4] >= 'a' && name[4] <= 'z')
	}
	return false
}
