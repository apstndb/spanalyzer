---
type: Observation
title: Spanner Scalar-Expression Indexes
description: Cross-target syntax and metadata boundaries, fail-closed reconstruction, and observed query-plan shapes for scalar-expression indexes.
tags: [spanner, spanner-omni, emulator, expression-index, information-schema, query-plan]
status: draft
sources:
  - id: generated-column-guide
    resource: https://docs.cloud.google.com/spanner/docs/generated-column/how-to
    title: Create an index on an expression
  - id: documentation-change
    resource: https://github.com/apstndb/spanner-docs-mirror/commit/7673834e6449a2ec3f760b9121cb431aa580df2b
    title: Spanner documentation change adding expression-index guidance
  - id: original-pins
    resource: https://github.com/apstndb/spanalyzer/blob/007811db713aa0fd992c344497c174970de96bca/runtime_targets.json
    title: Original Emulator and Omni versions for the August observations
  - id: runtime-targets
    resource: ../../runtime_targets.json
    title: Pinned Emulator and Spanner Omni runtime identities
  - id: survey-probe
    resource: ../../survey/infoschem/expression_index_integration_test.go
    title: Cross-target expression-index syntax and metadata probe
  - id: reconstruction-boundary
    resource: ../../survey/astconv/expression_index_test.go
    title: Fail-closed expression-index reconstruction test
  - id: plan-probes
    resource: ../../tools/spanner-query-plan-shape/expression_index_cases.go
    title: Expression-index query-plan cases
  - id: plan-expectations
    resource: ../../tools/spanner-query-plan-shape/testdata/expression_index_expectations.json
    title: Expression-index planvocab expectations
---

# Spanner Scalar-Expression Indexes

Observed on 2026-08-28, with an Emulator follow-up on 2026-12-17.

Status: **documented syntax with environment-scoped runtime observations**.
The Spanner generated-column guide now documents secondary indexes whose key
is a scalar expression. No release-note entry was used to infer a launch stage,
and the observations below are not evidence of fleet-wide availability or a
stable optimizer contract.

## Documented surface

The documented GoogleSQL form adds parentheses around an expression used in an
index key:

```sql
CREATE INDEX VenuesByCity
ON Venues((JSON_VALUE(VenueData.address.city)));
```

An expression key can be combined with ordinary column keys. The service still
applies its determinism rules to the expression; `CURRENT_TIMESTAMP()` was
rejected as a non-deterministic index expression in the retained probes.

## Runtime boundaries

The managed database observed on 2026-08-28 and Spanner Omni 2026.r2.1-beta
accepted the documented form and a mixed ordinary/expression key. They also
accepted a form without the extra expression wrapper. Both rejected `DESC`
after a GoogleSQL expression key with a syntax error. The Cloud Spanner
Emulator 1.5.56 rejected the documented form. See the
[original runtime pins](https://github.com/apstndb/spanalyzer/blob/007811db713aa0fd992c344497c174970de96bca/runtime_targets.json).

The [survey probe](../../survey/infoschem/expression_index_integration_test.go)
now checks DDL serialization and key metadata separately. On 2026-12-17,
Emulator 1.5.59 and 1.5.62 both accepted the expression keys. On 1.5.59,
`GetDatabaseDdl` lost those keys. On 1.5.62 it preserved the expressions,
including the mixed key. Both returned only the ordinary column of the
mixed key in `INFORMATION_SCHEMA.INDEX_COLUMNS`. Use `GetDatabaseDdl`
for the tested expressions on 1.5.62. Do not infer a complete key from
`INDEX_COLUMNS` alone.

## INFORMATION_SCHEMA and reconstruction

In the managed and Omni observations, `INFORMATION_SCHEMA.INDEX_COLUMNS`
exposes both of these values for an expression key.

- the scalar text in `EXPRESSION`; and
- an internal `_ExpressionIndex_<index>_<position>` value in `COLUMN_NAME`.

The internal key name is not exposed as a row in `INFORMATION_SCHEMA.COLUMNS`.
It is an implementation identifier, not a user-authored table column.

The survey retains these values where available. memefish v0.9.0 can parse expression keys,
and both survey conversion directions reject them explicitly. Reconstructing
them requires using the expression text as SQL with its original key order
and direction. Emitting the internal column name would produce misleading DDL.

## Query-plan observation

On the original Omni runtime, both automatic selection and `FORCE_INDEX` used a
normal `Scan` node with `scan_type: IndexScan` and the expression index name as
`scan_target`. The key equality appeared under `Seek Condition`, while the
distributed access range appeared as `Split Range` under `Distributed Union`.
A mixed column/expression key produced the same operator family, and an
explicit `_BASE_TABLE` control produced a `TableScan` instead.

No expression-index-specific physical operator was observed. The retained
contract therefore checks existing operator/link/metadata combinations and
does not add a new plan-vocabulary family.
