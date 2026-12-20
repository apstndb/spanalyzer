package mutationcount

import (
	"math"
	"reflect"
	"strings"
	"time"

	spannerpb "cloud.google.com/go/spanner/apiv1/spannerpb"
	"github.com/apstndb/spanalyzer/internal/catalogmodel"
)

// equalIndexValue compares normalized row facts, not SQL predicates. The
// distinction matters for NULL, rounding and stored arrays. When the server
// may normalize different spellings to the same value, retain both outcomes.
func equalIndexValue(t *catalogmodel.TypeSpec, a, b any, element bool) (same, known bool) {
	if a == nil || b == nil {
		return a == nil && b == nil, true
	}
	switch t.Code {
	case spannerpb.TypeCode_TIMESTAMP, spannerpb.TypeCode_DATE:
		// Old facts use the wire spelling, but a DML assignment or
		// default can still contain a GoogleSQL string literal.
		x, xOK := indexTime(t.Code, a)
		y, yOK := indexTime(t.Code, b)
		return x.Equal(y), xOK && yOK
	case spannerpb.TypeCode_JSON:
		if a != b {
			// Avoid emulating the server's JSON normalization with a
			// lossy conversion to Go maps and float64.
			return false, false
		}
	case spannerpb.TypeCode_FLOAT32, spannerpb.TypeCode_FLOAT64:
		if a == "NaN" && b == "NaN" {
			return element, true
		}
		x, xOK := a.(float64)
		y, yOK := b.(float64)
		if !xOK || !yOK {
			// DML can contain literals whose target coercion is unknown.
			special := func(v any) bool { return v == "NaN" || v == "Infinity" || v == "-Infinity" }
			return a == b, (xOK || special(a)) && (yOK || special(b))
		}
		if t.Code == spannerpb.TypeCode_FLOAT32 {
			x, y = float64(float32(x)), float64(float32(y))
		}
		// In the Omni controls, scalar signed zeros compared equal,
		// while changing the sign inside an ARRAY rewrote the entry.
		if element {
			return math.Float64bits(x) == math.Float64bits(y), true
		}
		return x == y, true
	case spannerpb.TypeCode_ARRAY:
		xs, xOK := a.([]any)
		ys, yOK := b.([]any)
		if !xOK || !yOK || t.ArrayElement == nil {
			return false, false
		}
		if len(xs) != len(ys) {
			return false, true
		}
		known = true
		for j, x := range xs {
			same, ok := equalIndexValue(t.ArrayElement, x, ys[j], true)
			if ok && !same {
				return false, true
			}
			known = known && ok
		}
		return known, known
	}
	return reflect.DeepEqual(a, b), true
}

// Compare only absolute timestamps and civil dates. Leave named or
// implicit zones and unevaluated commit timestamps to the server.
func indexTime(code spannerpb.TypeCode, value any) (time.Time, bool) {
	s, ok := value.(string)
	if !ok {
		return time.Time{}, false
	}
	if code == spannerpb.TypeCode_DATE {
		d, err := time.Parse("2006-1-2", s)
		return d, err == nil
	}
	s = strings.Replace(s, " ", "T", 1)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-07"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
