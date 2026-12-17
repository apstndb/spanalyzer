// Package workload gives generators, structural reports and PROFILE cases
// one interpretation of optional SQL shapes, bindings and target identities.
// It holds no database handle, generated Go fields or command configuration.
package workload

import (
	"encoding/base64"
	"maps"
	"slices"
)

// Param describes a declared binding or a selector for a SQL fragment.
type Param struct {
	Name  string `json:"name" yaml:"name"`
	Type  string `json:"type" yaml:"type"`
	Scope string `json:"scope,omitempty" yaml:"scope,omitempty"`
	// Optional selects how this parameter shapes the generated SQL. The
	// empty string is equivalent to "required" (current behavior). See
	// internal/optparam for the full data model.
	//
	// Supported values: "required", "null_is_null", "omit_when_null",
	// "omit_when_empty", "orderby_choice", "sql_choice".
	Optional string `json:"optional,omitempty" yaml:"optional,omitempty"`
	// Choices is the allowlist of SQL fragments for a choice selector,
	// keyed by the runtime choice key. orderby_choice uses ORDER BY clauses.
	Choices map[string]string `json:"choices,omitempty" yaml:"choices,omitempty"`
	// Default is the choice key used when the runtime caller does not
	// specify one. Required for choice selectors; must match a key in
	// Choices.
	Default string `json:"default,omitempty" yaml:"default,omitempty"`
}

// Variant holds one concrete SQL shape. SQLSHA256 identifies the rewritten
// SQL. Label is a stable selection key, independent of the query name.
// AbsentParams also includes unused required bindings when an alternative
// fragment references a different set of parameters.
type Variant struct {
	Label             string            `json:"label" yaml:"label"`
	SQL               string            `json:"sql" yaml:"sql"`
	SQLSHA256         string            `json:"sql_sha256" yaml:"sql_sha256"`
	PresentParams     []string          `json:"present_params,omitempty" yaml:"present_params,omitempty"`
	AbsentParams      []string          `json:"absent_params,omitempty" yaml:"absent_params,omitempty"`
	ChoiceAssignments map[string]string `json:"choice_assignments,omitempty" yaml:"choice_assignments,omitempty"`
}

// Selection binds a variant to the parameters needed by that SQL.
type Selection struct {
	Variant   Variant
	Canonical bool
	Params    []Param
}

// Canonical picks the most present parameters, breaking ties by label.
// A caller with no variants continues to use the original SQL.
func Canonical(variants []Variant) (Variant, bool) {
	if len(variants) == 0 {
		return Variant{}, false
	}
	best := variants[0]
	for _, v := range variants[1:] {
		if len(v.PresentParams) > len(best.PresentParams) ||
			(len(v.PresentParams) == len(best.PresentParams) && v.Label < best.Label) {
			best = v
		}
	}
	return best, true
}

// Expand preserves declaration order. Each result can be changed to try a
// hint or an index without changing another result or the input definition.
func Expand(params []Param, variants []Variant) []Selection {
	canonical, ok := Canonical(variants)
	if !ok {
		return nil
	}
	out := make([]Selection, len(variants))
	for i, v := range variants {
		v.PresentParams = slices.Clone(v.PresentParams)
		v.AbsentParams = slices.Clone(v.AbsentParams)
		v.ChoiceAssignments = maps.Clone(v.ChoiceAssignments)
		out[i] = Selection{Variant: v, Canonical: v.Label == canonical.Label}
		for _, p := range params {
			if !slices.Contains(v.AbsentParams, p.Name) {
				p.Choices = maps.Clone(p.Choices)
				out[i].Params = append(out[i].Params, p)
			}
		}
	}
	return out
}

// TODO: Switch the command module's planReportTargetID and
// planReportVariantTargetID to this helper once it imports this revision.

// TargetID preserves the original identity for the canonical shape. Pass
// the normalized contract scope. Inner-query suffixes follow the variant.
func TargetID(name, scope string, variant *Variant, canonical bool) string {
	prefix, suffix := "query/", ""
	switch scope {
	case "external_query.inner":
		suffix = "#inner"
	case "write":
		prefix = "write/"
	}
	id := prefix + name
	if variant != nil && !canonical {
		id += "/variant/" + base64.RawURLEncoding.EncodeToString([]byte(variant.Label))
	}
	return id + suffix
}
