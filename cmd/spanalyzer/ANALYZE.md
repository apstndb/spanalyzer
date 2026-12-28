# Analyze GoogleSQL

Use `go run ./cmd/spanalyzer analyze` with the same arguments as the
original `go run ./cmd/spanner-analyzer` examples in this guide.

`spanner-analyzer` analyzes SQL locally against a catalog derived from DDL. It
returns result types or generated Go structs, and exposes parser/analyzer debug
modes. The standalone `mutation_count` mode estimates write-impact intervals.
The standalone `classify_sql` mode lists statements in a mixed SQL file.
These modes do not execute database queries or mutations.

Run all commands below from the repository root. For reusable Go APIs and
analysis boundaries, use the [package documentation](https://pkg.go.dev/github.com/apstndb/spanalyzer).
For query generation and opt-in runtime collection, see
[`spanner-query-gen`](README.md). Build and verification
tasks live in the [development guide](../../DEVELOPMENT.md).

- [Declared index coverage](#declared-index-coverage)
- [Queries and proto bundles](#queries-and-proto-bundles)
- [SQL UDFs](#sql-udfs)
- [Parameters and result schemas](#parameters-and-result-schemas)
- [Expressions](#expressions)
- [Built-in metadata catalogs](#built-in-metadata-catalogs)
- [Analyzer controls and output formats](#analyzer-controls-and-output-formats)
- [Go result structs](#go-result-structs)
- [BigQuery and EXTERNAL_QUERY](#bigquery-and-external_query)
- [Modes and language features](#modes-and-language-features)
- [Classify a mixed SQL file](#classify-a-mixed-sql-file)
- [Mutation counts](#mutation-counts)
- [Companion tools and fixtures](#companion-tools-and-fixtures)

## Declared index coverage

```sh
go run ./cmd/spanalyzer schema inspect \
  --ddl testdata/mutation-count/schema.sql --table Events \
  --column Id --column Note --column Extra
```

The declared index `ByActive` includes `Id` through the primary key and
stores `Note`. Only `Extra` appears in `coverage.missing`.
See the [schema inspection example](../../skills/spanalyzer-schema/SKILL.md)
for direction, expression keys and the limits of this check.

Local type analysis accepts DDL with expression keys. Their write cost and
key-based reader generation remain unsupported. Check the
[environment observations](../../knowledge/observations/spanner-expression-indexes.md)
before relying on schema discovery.

To compare declared indexes with foreign-key backing indexes, pass your DDL as `schema.sql`.

```sh
go run ./cmd/spanalyzer schema inspect \
  --ddl schema.sql --check-overlaps --predict-backing-indexes
```

Spanner maintains foreign-key backing indexes separately from declared indexes, so
matching key columns never implies interchangeability. A plain declared index on a
nullable foreign key can report `exact_keys` and `filter_compatible=false`
together. The predicted backing index excludes null keys and the plain index keeps
them. You cannot add `STORING` columns to a backing index. Its physical name can
change across databases. Using the constraint name with `FORCE_INDEX` is
undocumented. Never treat an overlap as a safe `DROP`, and verify access paths
with `PLAN` and `PROFILE`.

To locate the foreign key behind a predicted layout or a withheld entry in
`backing_index_prediction.unresolved`, follow `sources[]` or `source`,
respectively, to the child table's zero-based `foreign_keys` list for the same DDL
snapshot. Both named and unnamed constraints use this child-table reference even
when the entry sits on the parent side. If `--table` filtered out that child
table, re-run the same command without `--table` to inspect its declaration.
Expression indexes do not support this prediction.

In DDL-only schema inspection, `--predict-backing-indexes` forecasts catalog
layout and does not establish insert success. Some tested cyclic foreign keys
had no child index even when matching inserts failed. In DDL-only `analyze
--mode mutation_count`, `cyclic_pk_permutation` in `uncertainties` marks
conservative headroom in bounds and row-image estimates for inserts, upserts,
updates, and deletes. The four-column study tested matching inserts only. A
complete observed snapshot overrides DDL-only index accounting.

### Estimate update mutation budgets (`--update-budget`)

```sh
spanalyzer schema inspect --ddl schema.sql --update-budget --mutation-limit 60000
spanalyzer schema inspect --ddl schema.sql --update-budget --table Items --update-column A --update-column B
```

`--update-budget` calls `mutationcount.Analyzer.UpdateBudgets` (default
`--mutation-limit 80000`, leaving ordinary `schema inspect` output unchanged)
to estimate separate DML and Mutation API costs for existing-row full-PK
updates on distinct keys with no other writes. It stays independent of
`--column` coverage checks. By default each non-key writable column is
evaluated alone, while `--table` with repeated `--update-column` models one
combined, non-additive update. On `Items(Id PK, RefKey, A, B)` with
`ByRef(RefKey) STORING (A, B)`, `A` alone costs `4`, `B` `4`, both `6`, and
`RefKey` `2..6`.

For a `per_row` range `[lower, upper]`, `rows_at_lower_cost`
(`floor(limit/lower)`) is an optimistic ceiling and `rows_at_upper_cost`
(`floor(limit/upper)`) is a conservative mutation-only model (`null` when
unresolved, unmodeled, or unbounded by stored/`ON UPDATE` effects), never a
commit-size, byte, or deadline guarantee ([Spanner
quotas](https://docs.cloud.google.com/spanner/quotas)). Affected `STORED`
columns add a separate conditional `if_stored_written` scenario (each stored
column once plus one full PK on Mutation API rewrites) without making an
unknown upper bound finite.

Foreign-key layouts are predicted from DDL only, so their physical index names
remain unknown. Because the flag requires a schema supported by
`mutationcount.New`, an expression index key on any table in the catalog fails
the command even when `--table` selects a different table. Compare estimates
against actual `CommitStats`.

### Workloads across tables

Keep `--sql` paired with `--table`. Omit `--table` with `--sql-file` to inspect
direct schema scans once per statement, or pass `--table T --skip-unrelated` to
mark analyzed reads without a matching scan as `unrelated` (strict `--sql-file
--table` keeps its prior shape and fails on unrelated queries). Both `--sql-file`
and `--config` support `--table T --skip-unrelated`, `--suggest-indexes`, and
`--force-index-mode` (`ignore` or `respect`). Invalid SQL, unknown forced indexes
on a mixed path in `respect` mode, views, graphs, and unsupported scans fail.

Pair `--config` with `--catalog` to inspect one named GoogleSQL Spanner catalog
at a time (omitting `--ddl`, `--sql`, `--sql-file`, `--param`, and
`--proto-descriptors-file`). It validates config shape, resolves relative DDL and
descriptors, expands `sql`, `table`, and `index` queries with optional variants,
permits per-declaration parameter types, and performs static read analysis only
(skipping DTO generation, uniform result-type checks, and optimizer-choice
claims).

Read analysis marks declared writes `excluded` (skipping write planning), checks
the query shape, parameter declarations, and templates on `row_count` queries
before marking them `excluded` (failing invalid shapes), and marks
`external_query` inner reads routed to this Spanner catalog `excluded` with
reason `external_query` and a `target_id` ending in `#inner`.
BigQuery SQL reads through `spanner_external_datasets` fall outside this Spanner
inspection and are omitted.

```sh
spanalyzer schema inspect --config internal/querygen/testdata/clients/spanner/config.yaml --catalog app
```

This example reports `workload.counts` of `included` 6, `unrelated` 1
(`ReadShadow` has no base scan), `excluded` 5 (writes), and `failed` 0, expanding
`Find` to `(none)`, `ids`, `ids+name`, and `name`. Use the one-based `ordinal` in
`workload.queries[]` to follow
`tables[].regular_indexes[].storing_candidate_queries` back to each read, its
`scanned_tables` and indexes. Config entries include `target_id` (`PLAN`
identity), optional `variant_label`, and one-based `query_number` or
`write_number`. Failed targets set `workload.complete=false`, preserve good rows,
and exit nonzero.

### Index key advisories

`spanalyzer schema inspect --suggest-indexes` adds an optional `advisories` list to each entry in `tables[].index_design.candidates[]`, including candidates that match existing declared indexes (`matching_indexes`). Each advisory reports `code`, the ordered `columns` that triggered it, and a `message`. Advisories do not change `create_index_sql`, key ordering, candidate ranking, or enforcement.

- `low_cardinality_key`: The sole explicit physical key column is `BOOL`, `STRING(1)`, or a `STRING`/`INT64` column whose name (ignoring case and underscores) is `flag`, ends with `flag`, or matches `flag` followed by one ASCII letter (such as `FlagA`, excluding `flags` for `INT64` and longer `STRING` columns).
- `soft_delete_time`: A leading explicit physical `TIMESTAMP` column named `deleted_at` or `DeletedAt` (ignoring case and underscores). Nullable columns can cluster active rows on `NULL`, and `NOT NULL` columns can cluster active rows on a sentinel value. Timestamped updates can concentrate writes and change or remove old index entries. Logical deletes are not storage tombstone measurements.
- `commit_timestamp_leading`: A leading explicit physical `TIMESTAMP` column declared with `allow_commit_timestamp=true` in either sort direction. The option alone does not prove monotonic writes.
- `flag_time_prefix`: One or more possible low-cardinality physical key columns followed immediately by a `TIMESTAMP` column, walking explicit keys followed by the implicit primary-key suffix in physical order and stopping at an expression or any other key. A sole explicit flag column followed by an implicit `TIMESTAMP` primary key emits both `low_cardinality_key` on the flag and `flag_time_prefix` on the two columns.

Use these advisories to review value skew, write concentration, and actual query frequency against real data. For a sparse hot query, you can consider a nullable generated `BOOL AS (IF(<fixed condition>, TRUE, NULL)) STORED` column with a `NULL_FILTERED` index, provided you apply a matching query rewrite, verify null handling for every key column (`FALSE` stays indexed, and a `NULL` `DeletedAt` on a `NULL_FILTERED` index keyed on `DeletedAt` excludes active rows), and validate read and write costs. The analyzer does not check predicate equivalence, emit generated-column rewrites as DDL, or make production performance claims.

## Queries and proto bundles

```sh
go run ./cmd/spanner-analyzer \
  --ddl testdata/order-proto-schema.sql \
  --proto-descriptors-file testdata/protos/order_descriptors.pb \
  --sql 'SELECT OrderInfo.order_number FROM Orders'
```

Output excerpt:

```yaml
fields:
- name: order_number
  type:
    code: STRING
```

`--proto-descriptors-file` accepts a Protocol Buffers `FileDescriptorSet` used
to resolve types named by `CREATE PROTO BUNDLE` or `ALTER PROTO BUNDLE`. The
flag is repeatable.

`--ddl` is optional. Queries that only use built-in functions, parameters,
`INFORMATION_SCHEMA`, or `SPANNER_SYS` can be analyzed without a schema file:

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES'
```

[`TOKENIZE_BOOL`](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/search_functions#tokenize_bool)
accepts scalar `BOOL` inputs (including `TRUE`, `FALSE`, typed `NULL`, and scalar
columns) and rejects `ARRAY<BOOL>` inputs.

## SQL UDFs

`spanner-analyzer` loads Cloud Spanner GoogleSQL scalar SQL user-defined
functions from `--ddl` (`CREATE FUNCTION`, `CREATE OR REPLACE FUNCTION`, and
`DROP FUNCTION`, including `SQL SECURITY INVOKER`) and preserves their parameter
names, literal `DEFAULT` values (including `DEFAULT NULL`), named arguments
(`arg => value`), and explicit or body-inferred return types.

Define SQL UDFs in a named schema. Save the following DDL as `schema.sql`.

```sql
CREATE SCHEMA app;

CREATE FUNCTION app.add_offset(x INT64, delta INT64 DEFAULT 4)
AS (x + delta);
```

Call the UDF with a named argument. The analyzer infers `total` as `INT64`.

```sh
go run ./cmd/spanner-analyzer --ddl schema.sql \
  --sql 'SELECT app.add_offset(x => 10) AS total'
```

Scalar SQL UDFs can call other scalar SQL UDFs defined in the catalog and
use scalar subqueries over literals. Unknown callees, dependency cycles,
and references to tables or views produce errors.

### Function signature types

In Spanner GoogleSQL DDL, table columns accept sized `STRING(N|MAX)`, `BYTES(N|MAX)`, and `ARRAY<...>(vector_length=>N)`, whereas `CREATE FUNCTION` and `CREATE OR REPLACE FUNCTION` signatures (both SQL and Remote Functions) require unsized `STRING`, `BYTES`, and `ARRAY<...>` in formal parameters and `RETURNS`, including inside `ARRAY<...>`. `spanner-analyzer` validates this when loading the schema catalog. Sized `STRUCT` fields are rejected during parsing.

```sql
-- Table columns keep sizes and vector_length; function signatures use unsized types.
CREATE SCHEMA app;

CREATE TABLE Items (
  Id INT64 NOT NULL,
  Name STRING(64),
  Embedding ARRAY<FLOAT32>(vector_length=>3)
) PRIMARY KEY (Id);

-- Invalid:
-- CREATE FUNCTION app.tag(name STRING(64)) RETURNS STRING(MAX)
-- SQL SECURITY INVOKER AS (UPPER(name));
-- CREATE FUNCTION app.norm(v ARRAY<FLOAT32>(vector_length=>3)) RETURNS ARRAY<FLOAT32>(vector_length=>3)
-- SQL SECURITY INVOKER AS (v);

-- Valid:
CREATE FUNCTION app.tag(name STRING) RETURNS STRING
SQL SECURITY INVOKER AS (UPPER(name));
CREATE FUNCTION app.norm(v ARRAY<FLOAT32>) RETURNS ARRAY<FLOAT32>
SQL SECURITY INVOKER AS (v);
```

## Parameters and result schemas

Named query parameters can be declared with `--param name=TYPE`. Positional
parameters can be declared with repeatable `--positional-param TYPE`.

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT @id AS id' \
  --param id=INT64
```

More complex queries can mix aggregate functions, conditional expressions, and
proto field access. The output is still the Cloud Spanner result row type, not
query data.

```sh
go run ./cmd/spanner-analyzer \
  --ddl testdata/order-proto-schema.sql \
  --proto-descriptors-file testdata/protos/order_descriptors.pb \
  --sql '
    SELECT
      COUNT(*) AS order_count,
      SUM(Id) AS id_sum,
      AVG(Id) AS avg_id,
      IF(COUNT(*) > 0, "nonempty", "empty") AS status,
      CASE WHEN MAX(Id) >= 100 THEN "large" ELSE "small" END AS id_bucket,
      COALESCE(MIN(OrderInfo.order_number), "none") AS first_order_number
    FROM Orders'
```

Output:

```yaml
fields:
- name: order_count
  type:
    code: INT64
- name: id_sum
  type:
    code: INT64
- name: avg_id
  type:
    code: FLOAT64
- name: status
  type:
    code: STRING
- name: id_bucket
  type:
    code: STRING
- name: first_order_number
  type:
    code: STRING
```

## Expressions

`--sql-mode expression` analyzes a single GoogleSQL expression and returns a
single Spanner `Type` instead of a query result row type.

```sh
go run ./cmd/spanner-analyzer \
  --sql-mode expression \
  --sql 'AI.SCORE(@prompt)' \
  --param 'prompt=STRING(MAX)'
```

Output:

```yaml
code: FLOAT64
```

Polymorphic functions resolve their return type from the argument type.

```sh
go run ./cmd/spanner-analyzer \
  --sql-mode expression \
  --sql 'ARRAY_FIRST([1, 2, 3])'
```

Output:

```yaml
code: INT64
```

```sh
go run ./cmd/spanner-analyzer \
  --sql-mode expression \
  --sql 'ARRAY_FIRST(["a", "b"])'
```

Output:

```yaml
code: STRING
```

## Built-in metadata catalogs

Cloud Spanner `INFORMATION_SCHEMA` tables are registered as built-in catalog
tables for analysis. They provide names and column types only; no row data is
materialized. The built-in surface comes from the generated
[`information_schema_manifest.json`](../../information_schema_manifest.json), whose
[`projection source`](../../information_schema_projection_source.json) selects one
exact point-in-time managed observation. Observed and rolling columns are
projected, while documented columns absent from that observation remain
evidence metadata only. The observation is scoped to one database and does not
claim that managed Spanner has a fleet-wide or durable metadata version.

Validate the selected capture, producer registry, projection source, and exact
generated manifest bytes:

```sh
(cd tools && go run ./infoschema-survey-check)
```

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, SPANNER_TYPE
         FROM INFORMATION_SCHEMA.COLUMNS'
```

Cloud Spanner `SPANNER_SYS` introspection tables are also registered as built-in
catalog tables. The built-in surface comes from the pinned, live-primary
[`spanner_sys_manifest.json`](../../spanner_sys_manifest.json): only columns observed
with identical type and ordinal on both the recorded managed and Omni targets
are projected, while known-absent entries and documentation conflicts remain
evidence metadata. This is a pinned common surface, not a guarantee about every
deployment or future rollout. The tables are useful for type-checking monitoring
queries and statistics helpers such as `SPANNER_SYS.DISTRIBUTION_PERCENTILE`.

`SPANNER_SYS.DISTRIBUTION_AGG` is registered as an aggregate for type inference
only (no evaluation), returning `STRING` for `STRING` inputs and returning the
same `STRUCT` type for distribution `STRUCT` inputs such as
`LATENCY_DISTRIBUTION[SAFE_OFFSET(0)]` on `SPANNER_SYS.QUERY_STATS_TOP_MINUTE`.

Validate the manifest and reproduce its exact bytes from the retained
in-repository survey exporter:

```sh
(cd tools && go run ./spannersys-survey-check)
```

The immutable mapping from the unpublished legacy source snapshot to the
initial imported subtree is checked separately:

```sh
(cd tools && go run ./survey-import-check)
```

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT
           INTERVAL_END,
           TABLE_NAME,
           READ_QUERY_COUNT
         FROM SPANNER_SYS.TABLE_OPERATIONS_STATS_MINUTE'
```

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT
           SPANNER_SYS.DISTRIBUTION_PERCENTILE(LATENCY_DISTRIBUTION[OFFSET(0)], 99.0) AS p99
         FROM SPANNER_SYS.QUERY_STATS_TOTAL_10MINUTE'
```

The Spanner lock statistics documentation uses a join between transaction and
lock statistics tables. The same shape can be analyzed without DDL:

```sh
go run ./cmd/spanner-analyzer \
  --sql 'SELECT
           t.INTERVAL_END,
           t.AVG_COMMIT_LATENCY_SECONDS,
           l.TOTAL_LOCK_WAIT_SECONDS
         FROM SPANNER_SYS.TXN_STATS_TOTAL_10MINUTE AS t
         LEFT JOIN SPANNER_SYS.LOCK_STATS_TOTAL_10MINUTE AS l
           ON t.INTERVAL_END = l.INTERVAL_END
         ORDER BY t.INTERVAL_END'
```

## Analyzer controls and output formats

The CLI also exposes selected GoogleSQL analyzer options from
`execute_query_tool`, including `--product-mode`, `--strict-name-resolution`,
`--fold-literal-cast`, `--prune-unused-columns`, and
`--parse-location-record-type`. The default `--product-mode` is `external`,
matching Cloud Spanner's public GoogleSQL dialect. `--mode=spanner_type` emits
the Cloud Spanner type protobuf as YAML by default. YAML output is produced by
converting the `protojson` result with
[`github.com/goccy/go-yaml`](https://github.com/goccy/go-yaml). Use
`--output json` or `--output textproto` to emit another protobuf format.

```sh
go run ./cmd/spanner-analyzer \
  --sql-mode expression \
  --sql '1'
```

Output:

```yaml
code: INT64
```

JSON output is still available:

```sh
go run ./cmd/spanner-analyzer \
  --sql-mode expression \
  --sql '1' \
  --output json
```

Output:

```json
{
  "code": "INT64"
}
```

## Go result structs

`--mode=go_struct` emits Go code for a struct that can receive query result
rows. Use `--go-client=bigquery`, `--go-client=spanner`, or
`--go-client=both` to choose struct tags and field types. The default is
`both`, which emits both `bigquery` and `spanner` tags. In `both` mode the
generator keeps one field per result column and emits a small `NullValue[T]`
helper so the same DTO can be loaded from BigQuery with `bigquery.ValueLoader`
and from Spanner with `spanner.Decoder`.

```sh
go run ./cmd/spanner-analyzer \
  --mode go_struct \
  --sql 'SELECT 1 AS n'
```

Output excerpt:

```go
type QueryRow struct {
	N NullValue[int64] `bigquery:"n" spanner:"n"`
}

func (r *QueryRow) Load(values []bigquery.Value, schema bigquery.Schema) error {
	if len(values) != len(schema) {
		return fmt.Errorf("bigquery row has %d values for %d schema fields", len(values), len(schema))
	}
	seen := make(map[string]bool, len(schema))
	for i, field := range schema {
		if field == nil {
			return fmt.Errorf("bigquery schema field %d is nil", i)
		}
		name := strings.ToLower(field.Name)
		if seen[name] {
			return fmt.Errorf("duplicate bigquery field %q", field.Name)
		}
		seen[name] = true
		switch name {
		case "n":
			if err := r.N.LoadBigQuery(values[i]); err != nil {
				return fmt.Errorf("n: %w", err)
			}
		default:
			return fmt.Errorf("unknown bigquery field %q", field.Name)
		}
	}
	return nil
}

type NullValue[T any] struct {
	Value T
	Valid bool
}
```

## BigQuery and EXTERNAL_QUERY

BigQuery mode is also available. It analyzes BigQuery GoogleSQL queries against
[BigQuery DDL](https://cloud.google.com/bigquery/docs/reference/standard-sql/data-definition-language)
and emits a BigQuery REST
[`TableSchema`](https://cloud.google.com/bigquery/docs/reference/rest/v2/tables#TableSchema)
shaped result. The default mode for `--dialect=bigquery` is
`--mode=bigquery_type`.

```sh
go run ./cmd/spanner-analyzer \
  --dialect bigquery \
  --sql 'SELECT 1 AS n, ["a", "b"] AS tags'
```

Output:

```yaml
fields:
- name: "n"
  type: INTEGER
  mode: NULLABLE
- name: tags
  type: STRING
  mode: REPEATED
```

BigQuery and Spanner use different GoogleSQL feature presets. The current
analyzer accepts pipe query syntax in both modes. This example selects the
BigQuery preset and emits BigQuery schema metadata; the Spanner preset emits
Spanner protobuf types. Analyzer acceptance does not establish support on a
particular Spanner runtime.

```sh
go run ./cmd/spanner-analyzer \
  --dialect bigquery \
  --sql 'FROM UNNEST([STRUCT("apples" AS item, 2 AS sales, "fruit" AS category),
                      STRUCT("carrots", 8, "vegetable"),
                      STRUCT("apples", 7, "fruit")]) AS produce
         |> WHERE category = "fruit"
         |> AGGREGATE COUNT(*) AS num_items, SUM(sales) AS total_sales
            GROUP BY item
         |> ORDER BY item'
```

Output:

```yaml
fields:
- name: item
  type: STRING
  mode: NULLABLE
- name: num_items
  type: INTEGER
  mode: NULLABLE
- name: total_sales
  type: INTEGER
  mode: NULLABLE
```

BigQuery DDL is analyzed by the GoogleSQL frontend, so BigQuery table schemas
can use nested `STRUCT`, repeated `ARRAY`, `JSON`, `BIGNUMERIC`, and
`RANGE<DATE|DATETIME|TIMESTAMP>` types.

```sh
go run ./cmd/spanner-analyzer \
  --dialect bigquery \
  --ddl bigquery-schema.sql \
  --sql 'SELECT customer_id, profile, events FROM mydataset.customers'
```

For
[BigQuery-to-Spanner federated queries](https://cloud.google.com/bigquery/docs/spanner-federated-queries)
that use `EXTERNAL_QUERY`, pass BigQuery DDL and Spanner DDL for each BigQuery
connection ID. The analyzer provides a `EXTERNAL_QUERY` table-valued function
that returns the row type inferred from the inner Spanner query using the
connection-specific Spanner catalog.

Only the two-argument form `EXTERNAL_QUERY(connection, sql)` is analyzed. The
optional third options argument is a hard error
(`EXTERNAL_QUERY options argument is currently not supported for static
analysis`), because the analyzer cannot evaluate connection options
statically; remove it from the SQL under analysis.

```sh
go run ./cmd/spanner-analyzer \
  --dialect bigquery \
  --ddl bigquery-schema.sql \
  --external-ddl my-project.us.example-db=spanner-schema.sql \
  --sql "SELECT c.customer_id, rq.first_order_date
         FROM mydataset.customers AS c
         LEFT JOIN EXTERNAL_QUERY(
           'my-project.us.example-db',
           '''SELECT CustomerId AS customer_id, MIN(OrderDate) AS first_order_date
              FROM Orders
              GROUP BY CustomerId''') AS rq
           ON rq.customer_id = c.customer_id"
```

If the Spanner schema uses `PROTO BUNDLE`, provide descriptor sets for the same
connection. Proto fields are available while analyzing that connection's inner
Spanner SQL, but top-level `PROTO` values still cannot be returned through
BigQuery `EXTERNAL_QUERY`.

```sh
go run ./cmd/spanner-analyzer \
  --dialect bigquery \
  --external-ddl example-project.asia-northeast1.example-connection=testdata/order-proto-schema.sql \
  --external-proto-descriptors-file example-project.asia-northeast1.example-connection=testdata/protos/order_descriptors.pb \
  --sql "SELECT * FROM EXTERNAL_QUERY(
           'example-project.asia-northeast1.example-connection',
           '''SELECT OrderInfo.order_number, OrderInfo.shipping_address.city FROM Orders''')"
```

Output:

```yaml
fields:
- name: order_number
  type: STRING
  mode: NULLABLE
- name: city
  type: STRING
  mode: NULLABLE
```

## Modes and language features

`--mode` is inspired by GoogleSQL
[`execute_query`](https://github.com/google/googlesql/blob/master/execute_query.md)
modes. The default `--mode=spanner_type` returns the Cloud Spanner row type for
query mode, or a single Cloud Spanner type for expression mode. With
`--dialect=bigquery`, the default `--mode=bigquery_type` returns a BigQuery
`TableSchema` shaped schema. `--mode=parse` prints the parser AST,
`--mode=analyze` prints the resolved AST debug string like GoogleSQL
`execute_query` analyze mode, `--mode=unparse` prints parser AST converted
back to SQL, and `--mode=go_struct` prints Go result struct code. Modes can be
comma-separated, for example `--mode=parse,analyze,spanner_type`.

GoogleSQL is initialized once per process through `go-googlesql`.

Dialect feature presets start from GoogleSQL
`EnableMaximumLanguageFeaturesForDevelopment()` and then disable features that
are not available in the selected dialect. Use
`--enable-maximum-development-language-features` to skip that blacklist and try
raw development features, for example when validating a newly released Spanner
feature before this project has updated its preset.

## Classify a mixed SQL file

Use the standalone `classify_sql` mode to list statements in a Spanner
GoogleSQL file before passing its DDL and DML to their respective tools.

```sh
go run ./cmd/spanner-analyzer --mode classify_sql --sql-file mixed.sql \
  --output json > statements.json
jq -r '.statements[] | select(.kind == "ddl") | .sql + ";"' statements.json > schema.sql
```

The report lists statements in source order as `ddl`, `dml`, `query` (including
standalone graph queries), or `other` (such as `CALL`). Each entry contains its
1-based ordinal, line, and byte column, plus 0-based `start_byte` and exclusive
`end_byte` offsets into the original UTF-8 file. Save the file without a
byte-order mark. The `sql` field preserves the
text within that span, including internal comments and string literals.
Leading or trailing comments, surrounding whitespace, and statement
terminators are outside the span.

YAML is the default output. The mode performs syntax inspection locally without
type checking or execution, and a syntax error anywhere in the file fails the
command with a diagnostic and no partial result. Expression-valued single-part
`INTERVAL` operands such as `INTERVAL n MINUTE` or `INTERVAL DIV(Id, 5) MINUTE`
are inspected while preserving the original SQL (including internal comments)
and exact UTF-8 byte offsets. Extracted DDL still needs to be applied in
dependency order with any external prerequisites available.

Pass `--ddl-only` to filter parsed DML statements out of mixed DDL-and-seed files
without executing any seed statement. Both `spanalyzer schema inspect --ddl
mixed.sql --ddl-only` and `spanalyzer analyze --ddl mixed.sql --ddl-only --sql
...` preserve all DDL statements, drop only parsed DML, and reject queries,
invalid scripts, or files containing no DDL. Filtering a `--ddl` input preserves
original line and byte positions for diagnostics. To emit compact DDL text
directly, run `spanalyzer analyze --mode classify_sql --sql-file mixed.sql
--ddl-only --output sql`. Omitting `--ddl-only` keeps the existing unfiltered
behavior.

```sh
spanalyzer analyze --mode classify_sql --sql-file mixed.sql --ddl-only --output sql
spanalyzer schema inspect --ddl mixed.sql --ddl-only
spanalyzer analyze --ddl mixed.sql --ddl-only --sql 'SELECT Id FROM T'
```

## Mutation counts

This preview estimates mutation units from DDL and explicitly supplied facts;
it does not infer runtime cardinality or perform database reads/writes:

```sh
go run ./cmd/spanner-analyzer --mode mutation_count \
  --ddl testdata/mutation-count/schema.sql \
  --mutations-file testdata/mutation-count/update.json --output json
```

Add `--mutation-facts-file testdata/mutation-count/old-row.json` to refine the
schema-only `[3,6]` interval to 3 under that old-row assertion. Unknown fields in
refinement files fail explicitly. For ordered DML and buffered mutations,
use `--mutation-transaction-file testdata/mutation-count/transaction.json`
with `--ddl testdata/mutation-count/transaction.sql` instead of `--mutations-file`.

The [feature map](../../knowledge/concepts/mutation-count-analysis.md) links
bounds, old-row/index refinements, same-execution observations, queue limits,
and the query-generator's explicit measurement workflow. See the
[transaction API](https://pkg.go.dev/github.com/apstndb/spanalyzer#MutationCountAnalyzer.AnalyzeTransaction)
for ordering and separate quota boundaries. An observed execution is not a
universal price; mutation units do not establish byte limits or commit success.

## Companion tools and fixtures

Registered GoogleSQL frontend and Spanner function signatures can be dumped
with the dedicated function catalog command:

```sh
go run ./cmd/spanner-function-catalog
```

Use `--verbose=false` to print only function names. `--ddl` and
`--proto-descriptors-file` are also accepted when the catalog depends on schema
objects or proto descriptors.

Developer-only probes live under `tools/`. For example,
[`tools/spanner-query-plan-shape`](../../tools/spanner-query-plan-shape) starts
Spanner Omni through [`spanemuboost`](https://github.com/apstndb/spanemuboost)
and prints raw query plan node shapes for plan normalization work.
Existing legacy investigation notes and review archives live under
[`research/`](https://github.com/apstndb/spanalyzer-research/tree/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research); new substantive research is authored under
[`knowledge/research/`](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/index.md). Both are non-normative
supporting material rather than the public CLI contract.

The repository includes the Protocol Buffers example from the
[Cloud Spanner protocol buffers reference](https://cloud.google.com/spanner/docs/reference/standard-sql/protocol-buffers)
under `testdata/protos/`, including
`order_protos.proto` and its compiled `order_descriptors.pb` descriptor set.
