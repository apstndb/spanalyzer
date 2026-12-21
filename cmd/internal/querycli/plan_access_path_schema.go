package querycli

import "sort"

func planAccessPathJSONSchema() map[string]interface{} {
	properties := map[string]interface{}{
		"scan_index":              nonNegativeIntegerSchema("Owning Scan PlanNode index."),
		"filter_index":            map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 0},
		"scan_target":             planAccessPathEvidenceStringSchema("Raw scan target identity; empty when unavailable."),
		"scan_type":               planAccessPathEvidenceStringSchema("Normalized backend scan type; empty when unavailable."),
		"scan_target_kind":        stringSchema("Catalog target kind, explicit vector component kind, or unknown."),
		"base_table":              planAccessPathEvidenceStringSchema("Catalog-resolved base table, or empty when unknown."),
		"seekable_key_size":       planAccessPathEvidenceStringSchema("Raw range-key metadata; empty when unavailable, and zero does not mean no seek."),
		"range_seekable_key_size": map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 1},
		"declared_key_count":      map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 0},
		"null_filtered":           map[string]interface{}{"type": []interface{}{"boolean", "null"}},
	}
	for _, field := range []string{"full_scan", "conditions_complete", "has_seek_condition", "has_residual_condition", "has_timestamp_condition", "has_search_condition"} {
		properties[field] = boolSchema("Observed scan signal; conditions_complete requires an unambiguous wrapper pairing.")
	}
	for _, field := range []string{"seek_columns", "residual_columns"} {
		properties[field] = stringListSchema("Sorted, duplicate-free set of proven column references, not declared key order. Use membership tests against key_columns for key prefixes; empty does not prove no columns when bindings are unavailable.")
	}
	properties["key_columns"] = stringListSchema("Catalog key columns in declared key order; empty when schema facts are unavailable.")
	properties["stored_columns"] = stringListSchema("Catalog stored columns; empty when schema facts are unavailable.")
	referenceCandidate := objectSchema([]interface{}{"reference", "operator_index", "operator", "child_index"}, map[string]interface{}{
		"reference":      stringSchema("Verbatim Reference symbol also listed in unresolved_references."),
		"operator_index": nonNegativeIntegerSchema("PlanNode index carrying the unique matching output link."),
		"operator":       planAccessPathEvidenceStringSchema("Raw name of the node carrying the output link."),
		"child_index":    nonNegativeIntegerSchema("PlanNode index at the other end of the matching scalar output link."),
		"link_type":      stringSchema("Raw ChildLink type, when recorded."),
		"scan_target":    stringSchema("Raw target name when the matching operator reports a scan target."),
	})
	condition := objectSchema([]interface{}{"index", "expression", "columns"}, map[string]interface{}{
		"index":                 nonNegativeIntegerSchema("Immediate condition child PlanNode index."),
		"expression":            planAccessPathEvidenceStringSchema("Verbatim backend short description; empty when unavailable."),
		"columns":               stringListSchema("Sorted, duplicate-free set of column references proven by this scan's Reference bindings."),
		"unresolved_references": stringListSchema("Sorted, duplicate-free backend Reference symbols without a recognized column binding on this scan."),
		"reference_candidates":  arraySchema(referenceCandidate),
	})
	for _, field := range []string{"seek_conditions", "residual_conditions", "timestamp_conditions", "search_conditions"} {
		properties[field] = arraySchemaAllowEmpty(condition)
	}
	keys := make([]string, 0, len(properties))
	for key := range properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	required := make([]interface{}, 0, len(keys))
	for _, key := range keys {
		required = append(required, key)
	}
	// Keep the report-only fields optional for previously generated reports.
	properties["seek_key_predicates"] = arraySchemaAllowEmpty(objectSchema([]interface{}{"condition_index", "index", "expression", "kind", "operator", "column", "key_position"}, map[string]interface{}{
		"condition_index": nonNegativeIntegerSchema("Seek condition root index."),
		"index":           map[string]interface{}{"type": "integer", "minimum": -1},
		"expression":      planAccessPathEvidenceStringSchema("Backend predicate expression."),
		"kind":            enumSchema([]interface{}{"equality", "range", "in_list", "prefix", "null_point", "not_null", "exclusion", "guard", "outer_guard", "unknown"}, "Classification of this seek conjunct."),
		"operator":        planAccessPathEvidenceStringSchema("Recognized predicate operator."),
		"column":          planAccessPathEvidenceStringSchema("Scan-bound column when identifiable."),
		"key_position":    map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 0},
	}))
	properties["leading_equality_prefix"] = map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 0}
	properties["logical_table_reference_count"] = map[string]interface{}{
		"type": "integer", "minimum": 1, "description": "Number of visible SQL references to the base table across the statement.",
	}
	properties["relationship_hint"] = enumSchema([]interface{}{"self_join_input", "index_back_join_candidate"}, "Inferred relationship from PLAN and SQL.")
	properties["source_index_scan"] = nonNegativeIntegerSchema("Candidate source index scan node.")
	properties["physical_source_index_scan"] = nonNegativeIntegerSchema("Same-table secondary-index scan supplying all primary-key equality operands.")
	properties["effective_key_columns"] = stringListSchema("Schema-derived scan key in index order, including missing base primary key columns. Empty when unknown.")
	properties["effective_key_count"] = map[string]interface{}{"type": []interface{}{"integer", "null"}, "minimum": 0, "description": "Schema-derived scan key width; null when unknown."}
	properties["catalog_index_name"] = stringSchema("Resolved physical index name; scan_target retains the backend spelling.")
	properties["index_origin"] = enumSchema([]interface{}{"ddl", "observed_snapshot"}, "Source of regular-index catalog facts.")
	properties["managed"] = boolSchema("Whether the observed regular index is managed by the backend.")
	properties["inferred_constraint_selectors"] = stringListSchema("FK selectors inferred from an unambiguous match between the managed index key and the paired FK columns.")
	return objectSchema(required, properties)
}

func planAccessPathEvidenceStringSchema(description string) map[string]interface{} {
	// These fields are always emitted, including an empty string when metadata
	// or catalog facts are missing. Required presence is not non-empty evidence.
	return map[string]interface{}{"type": "string", "description": description}
}

func planReportVariantJSONSchema() map[string]interface{} {
	return objectSchema([]interface{}{"label", "sql", "sql_sha256"}, map[string]interface{}{
		"label":              stringSchema("Human-readable optional SQL shape."),
		"sql":                stringSchema("Resolved variant SQL."),
		"sql_sha256":         sha256Schema("SHA-256 of variant SQL."),
		"present_params":     stringListSchema("Present optional parameters."),
		"absent_params":      stringListSchema("Omitted optional parameters."),
		"choice_assignments": map[string]interface{}{"type": "object", "additionalProperties": map[string]interface{}{"type": "string"}},
	})
}

func queryResultJSONSchema() map[string]interface{} {
	schema := objectSchema(nil, map[string]interface{}{
		"cardinality": enumSchema([]interface{}{"one", "maybe_one", "many", "row_count", "row_set"}, "Read cardinality or DML result mode. Defaults to many."),
		"struct":      stringSchema("Generated or shared result struct; not required for row_count."),
		"required": objectSchema(nil, map[string]interface{}{
			"policy": enumSchema([]interface{}{"override", "strict"}, "Requiredness override policy."),
			"fields": stringArraySchema("Result fields required by user override."),
		}),
	})
	schema["allOf"] = []interface{}{map[string]interface{}{
		"if":   map[string]interface{}{"properties": map[string]interface{}{"cardinality": map[string]interface{}{"const": "row_count"}}, "required": []interface{}{"cardinality"}},
		"then": map[string]interface{}{},
		"else": map[string]interface{}{"required": []interface{}{"struct"}},
	}}
	return schema
}
