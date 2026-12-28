---
name: spanalyzer-schema
description: Inspect Spanner GoogleSQL DDL offline for declared regular index keys, implicit primary key columns, STORING coverage, sort direction, or expression keys. Check coverage for a query or SQL workload before running a PLAN.
---

# Inspect declared schema facts

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

Pass `--ddl-only` to `spanalyzer schema inspect`, `spanalyzer analyze`, or
`spanalyzer analyze --mode classify_sql --output sql` to keep all DDL and drop
parsed DML from mixed files without executing seed statements.

Use `schema inspect --check-overlaps` with its compatibility guards, noting that
`unique_stricter` or `filter_compatible=false` can block substitution, and never
infer safe drops from flags alone. Pass `--include-expressions` only when needed
because normalized defaults, generated SQL, and update expressions can contain
sensitive literals.

Run `spanalyzer schema inspect --ddl schema.sql --check-overlaps
--predict-backing-indexes` to compare declared indexes with inferred foreign-key
layouts. Check `backing_index_overlaps`, `backing_index_overlaps_incomplete`, and
`backing_index_prediction.unresolved`. You cannot add `STORING` to a backing
index. Its physical name can change across databases. Overlap alone cannot
establish a safe `DROP`. Verify with `PLAN` and `PROFILE`.

```sh
spanalyzer schema inspect \
  --ddl testdata/mutation-count/schema.sql --table Events \
  --column Id --column Note --column Extra
```

Read `tables[].primary_key` and `tables[].regular_indexes[]`. The example
declares `ByActive` on `Active`. Its `implicit` keys are `Shard` and `Id`, and
its `stored` list includes `Note`. Only `Extra` appears in `coverage.missing`.

Pass `--update-budget` to `schema inspect` for offline per-row update
mutation intervals and mutation-only row ceilings per writable non-key
column, or combine `--table` with repeated `--update-column` flags to
model one combined, non-additive update over that column set. Unmodeled
features and unbounded automatic updates (such as affected `STORED`
generated columns, implicit `ON UPDATE` expressions, or unresolved FK
layouts) leave upper bounds `null`. Treat `if_stored_written` as a
conditional what-if scenario that never makes an unknown general upper
bound finite. Row ceilings do not check commit byte size or deadlines.
Validate against actual
`CommitStats`.

Pass one query with `--sql` and choose its table with `--table`. Queries that
read through views or property graphs are unsupported because they can hide
base column references.

```sh
spanalyzer schema inspect \
  --ddl testdata/mutation-count/schema.sql --table Events \
  --sql 'SELECT Active, COUNT(Extra) FROM Events GROUP BY Active'
```

Because `Extra` is nullable, `ByActive` lists `["Extra"]` in `storing_candidates`.
If only the declaration of `Extra` changes to `NOT NULL`, the list becomes `[]`
because this query uses `Extra` only in `COUNT(Extra)`. `--column Extra` still
reports it missing in either case. Check the chosen plan before recommending
a change.

Use `--sql-file PATH` with `--table` to inspect a multi-query workload. When
`--ddl` reads from a file, `--sql-file -` can read SQL from stdin.

```sh
spanalyzer schema inspect \
  --ddl testdata/mutation-count/schema.sql --table Events \
  --sql-file - --force-index-mode respect <<'SQL'
SELECT Active, COUNT(*) FROM Events GROUP BY Active;
SELECT Active, COUNT(Extra) FROM Events@{FORCE_INDEX=ByActive} GROUP BY Active;
SELECT Extra FROM Events@{FORCE_INDEX=_BASE_TABLE} WHERE Shard=1;
SQL
```

For `ByActive`, `storing_candidate_queries` maps `Extra` to `[2]` because the
third statement forces `_BASE_TABLE`. With the default mode
`--force-index-mode ignore`, `Extra` maps to `[2,3]`. Inspect
`workload.queries[].indexes` for per-statement candidates and check
`workload.complete` before acting on the results. Because this is a static
column check, verify actual plans before changing an index.

Use `spanalyzer schema inspect --sql-file` without `--table` to inspect direct
scans across the schema, or pair `--config` with `--catalog` to inspect one named
GoogleSQL Spanner catalog at a time.

Config read analysis marks declared writes `excluded` (skipping write planning),
checks the query shape, parameter declarations, and templates on `row_count`
queries before excluding them (failing invalid shapes), and marks
`external_query` inner reads targeting that catalog `excluded` (reason
`external_query`, `target_id` ending in `#inner`).

Add `--table T --skip-unrelated` to mark analyzed reads with no matching scan as
`unrelated`, optionally passing `--suggest-indexes` or `--force-index-mode`
(`ignore` or `respect`). Inspect `workload.counts` and `workload.queries[]`
(`ordinal` linking `tables[].regular_indexes[].storing_candidate_queries`,
`target_id`, `variant_label`, `query_number` or `write_number`), treating
`workload.complete=false` and a nonzero exit as partial results without assuming
optimizer index selection.

Add `--suggest-indexes` with `--sql`, `--sql-file` or `--config` to propose new index keys
even when the table has no declared secondary indexes.

```sh
spanalyzer schema inspect \
  --ddl testdata/mutation-count/schema.sql --table Events \
  --suggest-indexes --sql "SELECT Note FROM Events WHERE Shard=1 AND Active='yes' ORDER BY Id DESC LIMIT 5"
```

Read `tables[].index_design.candidates`. This example proposes `(Shard,
Active, Id DESC) STORING (Note)` because the implicit ascending `Id` does not
satisfy the requested descending order. Treat `create_index_sql` as a static
draft, and compare actual `PLAN`, `PROFILE`, and write costs before adopting
any index.

Check `tables[].index_design.candidates[].advisories` on new drafts and
`matching_indexes` candidates. Advisories do not alter `create_index_sql`,
ordering, or ranking. Review actual skew, write concentration, and read/write
costs before acting on them.

Inspect `tables[].index_design.queries` for unhandled predicates, ordering, and
grouping. Restricting a primary key column to a list of possible values can
cause the analyzer to withhold a competing design.

Omit `--table`, `--column`, `--sql`, `--sql-file` and `--config` to list declared tables.
Pass the exact table name when checking columns, `--ddl -` for stdin, or
`--proto-descriptors-file` for a referenced proto bundle. Record `schema_sha256`
to identify the DDL bytes.

Report expression keys separately from named keys, since a key on
`LOWER(Email)` does not supply the original `Email` value by itself. Check
`desc`, `null_filtered`, and `predicate_sql` before making ordering or
eligibility claims, and redact sensitive literals in expressions and predicates
before sharing output.

Coverage checks only the requested column names. An empty missing list cannot
establish actual index selection or eliminate a base-table lookup, and
service-created indexes may be absent. Use `spanalyzer-plan` to inspect an
observed access path.
