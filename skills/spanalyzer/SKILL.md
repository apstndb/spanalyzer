---
name: spanalyzer
description: Experimental workflow for using spanalyzer (spanner-analyzer and spanner-query-gen) with Cloud Spanner GoogleSQL. Use it to infer result types, classify mixed SQL, check generated Go code, estimate mutation units, inspect Omni plans, or compare captured read profiles.
---

# Use spanalyzer (experimental)

When working in another project, locate an existing `apstndb/spanalyzer`
checkout and pass absolute paths for external `--ddl`, `--sql-file`, `--config`,
and external `--out` paths. Paths inside a query-generator config (and config
companions such as `--contracts`, `--extraction-manifest`,
`--mutation-facts-file`, and `--mutation-indexes-file`) resolve relative to the
config directory. With `profile-compare --capture`, resolve
`--extraction-manifest` from the working directory and key origins by
`baseline/<case_id>` or `candidate/<case_id>`. Use `--omni-tag` for a
registered cold-start image on PLAN commands or seeded PROFILE runs.
Run examples from the spanalyzer checkout root, or use
binaries built from that same revision. Record `git rev-parse HEAD` with saved
reports.

## Start with SQL or a schema

A query using only parameters and built-ins needs no DDL. This example returns one field named `id` of type `INT64`.

```sh
go run ./cmd/spanner-analyzer --sql 'SELECT @id AS id' --param id=INT64 --output json
```

Supply `--ddl` for application tables and `--proto-descriptors-file` for referenced proto bundles. For a mixed SQL file, run `spanner-analyzer --mode classify_sql --sql-file <file> --output json`. Read `statements[].kind` (`ddl`, `dml`, `query`, `other`) and preserve source order when extracting DDL. A parse error fails classification. Confirm runtime acceptance on the engine of interest. [Analyzer guide](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanner-analyzer/README.md)

## Choose a workflow for a registered query

| Question | What to run |
| --- | --- |
| Is the config valid, and what would be generated? | Use `spanner-query-gen vet --config <file>` for diagnostics and `explain-plan --config <file> --output json` for the offline generation plan. Plain `vet`, `generate`, and `check` fail on `unnamed-spanner-result-field` and `unsupported-spanner-result-shape`. For `PLAN` inspection without Go reader generation, run `vet --plan-only` to surface those two diagnostics as visible, nonsuppressible warnings while keeping all other `vet` errors strict. Use `plan-report` to inspect the SQL plan. |
| Is a generated file up to date? | Run `check` with the same config and file path used by `generate`. The path comes from `--out` or the config's `go.out`. With neither set, `generate` writes to stdout and `check` requires a file. Add `--keep-going` to collect independent target failures. |
| Which access path did Omni choose? | Use `spanner-query-gen plan-report` to call Omni `AnalyzeQuery` for a structural PLAN. Inspect `target_summary` and each `queries[].status`. Read `seek_key_predicates` and `leading_equality_prefix` alongside `seekable_key_size`, and check residual conditions and `physical_source_index_scan` for index lookups. |
| Did the index change the amount of data read? | Run `spanner-query-gen profile-compare --baseline <base.json> --candidate <index.json>` offline. Capture a pair for each binding value. Within a pair, use the same `case_id` and typed bindings. The comparison rejects mismatched case IDs, bindings, result types or row multisets. Inspect `ordered_equal` when order matters. |

This command previews the generated Go code on stdout and preserves the sample config's `querydemo.sql.go`.

```sh
go run ./cmd/spanner-query-gen generate --config testdata/querygen.yaml --out -
```

**Compare PLAN variants.** `--index-compare` selects a registered query by name, or a DML-enabled update or delete by `write/<Name>`. The latter obtains a PLAN in a transaction that rolls back. For repeated table references, use `--index-table` to select a table or alias and `--index-occurrence` for its 1-based occurrence in SQL source order. `--seek-compare` accepts a supported single-table SELECT with explicit `FORCE_INDEX`.

**Identify the runtime.** When `plan-report` needs Omni, it reuses a configured endpoint (`SPANEMUBOOST_ENDPOINT_FILE` or `SPANEMUBOOST_OMNI_URI`) or cold-starts pinned Omni via Docker. Attached endpoints retain new databases by default. Use `--drop-created-databases` to clean up those created by this run. Record the reported backend and optimizer settings with your findings. [PLAN guide](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanner-query-gen/README.md#find-a-workflow)

**Compare profiles across bindings.** Use one pair per parameter set.
Use `profile-compare --batch pairs.json` for saved captures, or
`profile-compare --capture workload.json --database <resource>` to execute
read-only query pairs in one snapshot on an existing seeded database.
Use `--warmup 1 --repeat 4` to discard a warmup pair per binding and collect
four measured rounds with alternating execution order. Use `sample_summary`
for min, median, and max of valid timing and row-count observations. Add
`baseline_execution_sql` or `candidate_execution_sql` when sending a hinted
variant while preserving its identifying SQL. An omitted `seek_count` appears
as `null`, including on some base-table back-lookups. Compare latency using
representative data and bindings.

To compare an index hint, optimizer versions, stored columns, index overlap and replacement on seeded Omni databases, see [Compare index alternatives across a migration](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanner-query-gen/README.md#compare-index-alternatives-across-a-migration).

**Capture DML.** Use saved captures from isolated ordinary read-write DML,
such as transactions that roll back. Prefer low-level `ExecuteSql` to
preserve the exact `rowCountExact` field. Go `RowIterator.RowCount` reports
a value after draining the iterator, and the capture producer needs to
establish that the count is exact. For `THEN RETURN`, include all typed
returned rows and check that their count matches the exact affected-row count.
[PROFILE capture format](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanner-query-gen/README.md#compare-captured-profile-results)

## Estimate a write before measuring commits

```sh
go run ./cmd/spanner-analyzer --mode mutation_count \
  --ddl testdata/mutation-count/schema.sql \
  --mutations-file testdata/mutation-count/update.json \
  --output json
```

For this DDL and one-row update, `bounds.total_under_model` spans 3 to 6 mutation units. Adding `--mutation-facts-file testdata/mutation-count/old-row.json` narrows `effective` to 3 under the asserted old-row values. The original bounds remain visible.

For a batch, use `--mutation-transaction-file testdata/mutation-count/transaction.json` with `--ddl testdata/mutation-count/transaction.sql`. This estimates an ordered DML and buffered-mutation batch offline. The example returns `upper: null`, meaning the model cannot establish an upper bound. Adding `--mutation-facts-file testdata/mutation-count/transaction-facts.json` raises the lower bound from 0 to 3 and leaves the upper bound open. For observed CommitStats, `spanner-query-gen plan-report --measure-mutation-counts` requires explicit scenarios in `--mutation-facts-file` and commits writes in command-created fixture databases. Run measurement separately from index or seek comparisons. [Mutation-count workflow](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanner-query-gen/README.md#runnable-mutation-count-workflow)
