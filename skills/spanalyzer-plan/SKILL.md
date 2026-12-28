---
name: spanalyzer-plan
description: Inspect a saved Spanner QueryPlan, trace seek and residual predicates or compare index, schema and seek-hint choices in Omni. Use for structural PLAN questions, including plans without execution counters.
---

# Inspect an access path

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

Use `plan inspect --ddl` for offline key and stored-column attribution, and pass
`plan report --extraction-manifest` to attach caller-declared origins and unanalysed
gaps. Check `ORDER BY` alongside `LIMIT` when reviewing access paths.

## Start with saved evidence

```sh
spanalyzer plan inspect \
  --input cmd/spanalyzer/testdata/scan_relationships/omni_index_back_join_r6.json
```

This reads a local JSON QueryPlan, ResultSet, ResultSetStats, or complete v1alpha1
PROFILE capture. Pass `--input -` for stdin. The example shows `RecordsByTag` at node
6 and `Records` at node 31. Follow edges and `access_paths[].scan_index` within that
capture, inspecting `seek_columns`, `residual_columns`, and unresolved references.
Use `spanalyzer-schema` for declared key coverage. Leave missing facts unknown.
A zero `seekable_key_size` alone cannot establish a full scan. Avoid sharing predicates that expose sensitive literals.

Use `spanalyzer observe export` with `--parameterize` and `--bindings` to bridge
local masked SQL offline into fresh private `PLAN` configs or `PROFILE` workloads,
and review retained identifiers and sample values before sharing.

Use `spanalyzer plan inspect --input summary.json --output markdown` (or `--input -`) to
inspect saved `plan report` JSON (summary, full, or optimizer matrix) offline alongside raw
plans (`--ddl` stays raw-plan only). Optional `--target` (exact `target_id`, retaining
repeats) and `--optimizer-versions` apply after full-report validation,
failing nonzero on incomplete or failed evidence outside the filter while keeping skipped
`PLAN` targets distinct. `PLAN` inputs have no effective version or execution counters,
dashes mark unavailable data, and `--include-predicates` emits stored tree
predicates beside rendered operator IDs only when trees were retained.
Check identifiers and predicates before sharing.

## Collect a PLAN only when needed

Use `spanalyzer observe mask` offline without credentials for saved GoogleSQL.
Use `--format profile` for JSON plans. Review retained identifiers before sharing. For authorized
live databases, run `spanalyzer observe plan` with typed bindings (`{}` for none)
and inspect with `spanalyzer plan inspect`.

For an authorized Omni run, use `plan report --config <file> --output json`. This can
create a database on an attached endpoint (`SPANEMUBOOST_ENDPOINT_FILE` or
`SPANEMUBOOST_OMNI_URI`) or start pinned Omni via Docker. Attached databases remain by
default, so pass `--drop-created-databases` only for authorized cleanup of this run's
databases. Pass `--omni-tag` for a registered cold-start image.

With `plan report --config`, both `--contracts` and `--extraction-manifest` resolve
relative to the config directory. Check `target_summary` and each `queries[].status`. A missing
forced index can produce exit 0 and top-level `status: ok` with zero plans and one
error. For `plan compare`, check `targets[].status` on every pair.

Pass `plan report --config <file> --output json --optimizer-versions
4,5,6,7,8,9` (two or more distinct positive decimal versions without leading
zeros, preserving order) to collect a preview `v1alpha1` `optimizer_matrix`
across registered Omni targets using one shared database per catalog, rolling
back `PLAN`-only DML. The flag is mutually exclusive with `--optimizer-version`
and fixed `OPTIMIZER_VERSION` statement hints, overrides ambient
`SPANNER_OPTIMIZER_VERSION`, and accepts `--optimizer-statistics-package`. Use
`--omni-tag` and `--runtime-targets` for cold starts.
Matrix mode rejects `--summary` and `--stable` because the matrix uses a
separate compact format.

Inspect `optimizer_matrix.rows[]` for structural plan changes
(`plan_nodes_sha256` excluding `execution_stats`, `operator_tree_digest`,
`full_scans`, `spool_builds`, and `spool_scans`). `PLAN` records requested
versions only and leaves `effective_version`, `version_matches`, and execution
counters `null`. Per-cell failures preserve partial output with `complete:
false` and a nonzero exit, while setup and hint errors can fail before any cells
run. Targets with no applicable SQL (such as mutation-only writes) remain
visible as `skipped` with no error code and do not mark the matrix incomplete,
while setup and per-version errors remain failures.

Read `operator_counts` on each query (including `--summary`) or matrix row.
Count each physical `RELATIONAL` node once.
An absent `operator_counts` means no relational nodes were available.
Check `by_display_name` for exact
names, including wrappers. In preview JSON, `scan_count` totals `table_scan` and
`index_scan`. Check `batch_scan` separately. `full_scans` lists table and index
targets in node order, including duplicates. Distinguish `merge_join`, `hash_join`
and `push_broadcast_hash_join`. `distributed_cross_apply` includes `Distributed
Outer Apply`. Use `operator_family_counts` for contract families.

Distinguish key coverage (`leading_equality_prefix`) from `seekable_key_size`, check
`physical_source_index_scan` for lookups, and record backend and optimizer settings.
Run `plan report --index-compare` for a query or a DML-enabled UPDATE or DELETE
selected by `write/<Name>` in a rollback transaction, passing `--index-table`
with the 1-based `--index-occurrence` on `plan report` to select a repeated
table reference. Run `plan report --seek-compare` for a supported single-table
SELECT with an explicit `FORCE_INDEX`, and check `plan compare --help` for two
schemas. Inspect PROFILE counters separately before claiming savings.

Separate plan shape from performance. A change from a scalar constant to an automatically
generated parameter can change the plan fingerprint without changing scan work. Switch to
`spanalyzer-profile` to check repeated `PROFILE` observations, the optimizer version, and
the statistics package before attributing a difference to an index, and use
`spanalyzer-experiment` to plan any new live measurement.
