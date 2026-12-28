---
name: spanalyzer-profile
description: Read Spanner PROFILE counters and compare actual work across saved captures, bindings, index alternatives or repeated executions. Use for measured rows, seeks, timings or result equivalence.
---

# Compare Spanner execution evidence

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

`profile compare` results depend on data distribution, selectivity, and tombstones,
so interpret counters in fixture context and pass an explicit `--omni-tag` when
selecting an image. Repeated `--fixture` and `--candidate-ddl` flags produce
`fixture_matrix` and `schema_matrix` envelopes, reporting `extraction` once at the
top level only when a common manifest is supplied. Use `--mutation-scenarios` to
compare write effects across schemas.

Run `spanalyzer profile preflight` offline before starting Omni. Supply an
inline fixture, standalone DDL, or `--fixture seed.json --ddl schema.sql`
for a separate seed. Repeat `--phase-ddl add.sql` in application order.
Check the seed against the original schema and keep primary and index keys
out of `STORING`. Read `warnings` and `schema_available` even on exit 0.
The offline check needs neither `seed_check` nor `analyze`. Live phases
require both.

Use `operator_counts` on each measured side or `optimizer_matrix.rows[]` for
physical nodes. Each `RELATIONAL` node counts once.
An absent `operator_counts` means no relational nodes were available.
Check `by_display_name` for
exact names, including wrappers. In preview JSON, `scan_count` totals `table_scan`
and `index_scan`. Check `batch_scan` separately. `full_scans` lists table and index
targets in node order, including duplicates. Distinguish local `apply_join` from
distributed, semi and anti families. Read `recursive_spool_scan` separately from
`spool_scan`. Never infer rows, RPCs or time from node counts.

## Read a single capture before comparing

```sh
spanalyzer profile inspect \
  --input cmd/spanalyzer/testdata/profile_compare/omni_select_base_r4lts3.json
```

This reads a complete v1alpha1 capture, ResultSet, or ResultSetStats JSON offline.
Pass `--input -` for stdin. Here node 4 reads two rows from `LogsByNote`, deleted rows
are zero, and Seek Count is missing (`null`). The command rejects a plan with no
execution measurements. Keep missing counters (`null`) distinct from measured zeros
and preserve units. Separate query totals from operator counters, and match nodes by
index only within one capture.

```sh
spanalyzer profile compare \
  --baseline cmd/spanalyzer/testdata/profile_compare/omni_select_base_r4lts3.json \
  --candidate cmd/spanalyzer/testdata/profile_compare/omni_select_renamed_r4lts3.json
```

Supply one complete pair per parameter set with matching `case_id` and typed bindings.
Compare row types, duplicate counts, order, and column names separately. Here both
rows and order match while column names differ, and the fixture relationship is
unattested. Raw statistics alone cannot prove equivalent results. Pass `--batch` for
multiple saved pairs.

Use `spanalyzer profile inspect --input report.json --output markdown` (or `--input -`) to
inspect saved `profile compare` stdout JSON (single/batch comparisons, phases including
axes, version matrices, and repeated measurements) offline without connecting or
recomputing row equality. Save stdout JSON separately because a `--measurement-out` file is
a metadata-only receipt (`metadata_only` true, no comparisons). Optional `--target` (exact
`case_id`/`target_id`, retaining repeats) and `--optimizer-versions` (requested, or
effective if unrequested) run after validation of full-report coverage, status,
phase-zero/first-version anchors, `row_policy`, equalities, and per-round consistency.
Dashes mark missing data separately from zero, absent counters cannot be restored, and
`--include-predicates` prints predicate text only from retained `--include-rendered-tree`
captures. Check identifiers and predicates before sharing.

Offline inspection checks recorded verdicts on standalone `--rewrites` stdout without raw
mismatch rows, keeps the producer scan-count definition (older totals may include batch
scans), and shows validated scheduled CPU ms and rows-scanned distributions once per side
on round 1 with replayed baselines marked. Count each observation once.

## Measure only on an authorized target

Run `spanalyzer observe capture` on an authorized GoogleSQL database to collect
masked `QUERY_STATS_TOP_*`, sampled `QUERY_PROFILES_TOP_*`, and visible indexes
without replaying queries. Check per-section statuses and `sql.incomplete` first,
skip inspection when no profile sample exists, extract one non-null profile for
`spanalyzer profile inspect`, and reserve `profile compare --capture` for
intentional replay.

Run `profile compare --help` before a live run. With `--capture <file> --database
<resource>`, execute read-only pairs on the selected database. A seeded Omni fixture
can create databases and commit seed writes. Keep DML rollback and explicit commit
measurements separate, and never infer final data equality from identical affected
counts.

Use `profile compare --rewrites <file>` with one fixture or an authorized
read-only database for named SQL variants. Outside `--phase-ddl`, the baseline runs twice in the
same transaction. Choose `ordered` with a total order or `multiset` for
duplicate-preserving equality. Arrays stay ordered by default. Use
`--unordered-array-column` for selected columns only. Pin optimizer settings
and inspect `same_effective_optimizer` and `rewrites.matches_baseline`.
Check the per-variant results even on a nonzero exit. A null result means
the comparison is unavailable. Omit `--include-diff-values` unless it is
safe to disclose the first differing values.

Pass `profile compare --capture <workload> --fixture <fixture>
--optimizer-versions 4,5,6,7,8,9` (or one authorized read-only `--database`
target with explicit live-access approval) to collect a preview `v1alpha1`
`optimizer_matrix` JSON report inside one read-only transaction. The flag
requires two or more distinct positive decimal versions without leading zeros,
overrides ambient `SPANNER_OPTIMIZER_VERSION`, conflicts with
`--optimizer-version` and fixed version hints, and supports
`--optimizer-statistics-package`, `analyze: true` on one seeded Omni fixture,
plus cold-start `--omni-tag` and `--runtime-targets`. DML workloads, commit
probes, multi-fixture or multi-schema matrices, saved pairs, `--repeat`,
`--warmup`, and contract checks are rejected in this single-schema mode.

Inspect `optimizer_matrix.version_mismatches` and each row in
`optimizer_matrix.rows[]` for `requested_version`, `effective_version`,
`version_matches`, `effective_statistics_package`, `rows_scanned` (query-wide),
`seek_count` (sum of reported scan-node totals with `scans_reporting_seeks` and
`scans[]`, leaving missing counters `null`), and structural plan fields
(`plan_nodes_sha256`, `operator_tree_digest`, `full_scans`, `spool_builds`,
`spool_scans`). `vs_baseline` checks candidate against baseline per version and
`vs_first_version` checks each side against its first requested version (never
substituting a missing anchor), with typed multiset checks including duplicates
and diagnostic-only `ordered_equal` and `column_names_equal` (no ordering
guarantee without `ORDER BY`). Per-cell errors, result mismatches, and
statistics package contradictions emit partial output with `complete: false` and
exit nonzero.

When a runtime rejects an individual version, those cells can fail and leave
other cells visible. Before attributing differences to optimizer versions,
compare `effective_statistics_package` across rows because unpinned or `latest`
requests can change packages, and pin a fixed package or use `analyze: true` on
one fixture.

When comparing two schemas, `fixture_comparison: different` can reflect a DDL
change alone. Check `fixture.seed_check.equal_across_schemas` and
`unchanged_after_workload` for the rows selected by the seed check.

Use `profile compare --compare-analyze` on a fresh command-owned Omni database
(mutually exclusive with `--phase-ddl`, with no schema changes) to compare
identical read-only pairs (`analyze: true`) before and after manual `ANALYZE`.
Put multi-step seed DML in `seed_commits` and compare the seed summary at both
phases with `seed_check`. There is no separate churn flag and no compaction or
tombstone guarantee. Phase 0 uses runtime default statistics (an automatic
package may already exist, and `not_recorded` covers missing or empty package
names), while phase 1 runs `ANALYZE`, picks the new package from the catalog
difference, freezes it, waits `--phase-wait` (default `3m`), requests it
explicitly, and verifies the reported name. Compare phase 1 against the
recorded phase 0 baseline, check `ddl_phases.complete`, per-phase optimizer
fields, scan work, and deleted-row metrics when present. Use
`analyze_after_seed_commit` separately for earlier statistics. Avoid claiming
an isolated speed effect.

Use `profile compare --fixture <fixture> --capture <pairs> --phase-ddl <file>`
for cumulative changes on one owned Omni database. Require `analyze: true`,
a stable `seed_check`, and read-only pairs. By default, phase 0 runs
`baseline_sql` twice.
Each later phase compares `candidate_sql` with that recorded baseline after
applying the file, freezing fresh statistics and waiting `--phase-wait`
(default `3m`, also used at phase 0). Pass `--phase-ddl :analyze` to refresh
statistics without more DDL. Check `ddl_phases.complete` and each phase's
status and confirmed statement count. A partial failure stops further DDL.
Use separate databases for independent alternatives and avoid timing claims.

For `profile compare --phase-ddl`, supply one `--fixture` with `analyze` and
`seed_check` plus exactly one read-only SQL source (`--capture`, `--rewrites`,
or `--batch` of `--capture` files resolved relative to the manifest and
flattened in order). Keep offline saved-capture `--batch` inputs separate and
never execute a saved capture. `--compare-axes` still requires one additive step
and runs both statements on both schemas. Use `--warmup N` (validated,
unreported) and `--repeat M` (alternates first side in live pairs, default `0`
and `1` omits `samples`, reused phase-0 baselines omit timing-overlap
comparisons) on each phase's frozen statistics package. Phase version matrices
still require `--compare-axes`, anchor phase-0 cells by input ordinal, and
expose per-side `samples` and `summary` (including CPU) under
`ddl_phases.phases[].optimizer_matrix.rows[]`, while plain phases use
`comparisons[].samples` and `sample_summary`. `--include-rendered-tree` works on
`PROFILE` version cells and measured samples in JSON output and can expose
identifiers. Read stdout for results (`--measurement-out` is run metadata only)
and use the data for work and correctness checks.

To compare SQL-only, DDL-only, and combined changes, add `--compare-axes`
with exactly one additive `--phase-ddl`. Both statements must run on both
schemas. Add `--optimizer-versions 4,5,9` to sweep versions with one snapshot
and one distinct frozen `ANALYZE` package per phase.
Read `ddl_phases.phases[].optimizer_matrix.rows[]`
(keyed by `pair_number`, `requested_version`, and `axis`) with `vs_baseline`,
`vs_first_version`, and `vs_phase_zero`, honoring `--equivalence-mode`
and `--unordered-array-column`. This mode requires matching effective versions,
verified packages, and restart-free counters. On a failed cell, inspect
`failed_pair`, `failed_axis`, `failed_version`, and `comparison_reason` on
the failed phase. Omit `--optimizer-version` and `--optimizer-statistics-package`.
Use `--output markdown` for the four-column scan table on complete runs.
Cross-phase changes include refreshed statistics.

For a hinted variant, record `baseline_execution_sql` or `candidate_execution_sql`
alongside the identifying SQL. With `--capture`, `--extraction-manifest` resolves
relative to the working directory and keys its origins by `baseline/<case_id>` or
`candidate/<case_id>`. Try `--warmup 1 --repeat 4` to measure alternating order and
inspect `sample_summary`. Report the observed optimizer version, statistics package,
backend, and bindings without disclosing sensitive values. See the [capture
format](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanalyzer/README.md#compare-captured-profile-results).

Use `spanalyzer-experiment` to choose a live run and interpret its measurement scope,
or switch to `spanalyzer-txn` when investigating lock contention. A constant
`rows_scanned` total does not imply constant latency, CPU, or memory. Inspect plan
node fingerprints across rounds, and distinguish plan cache from runtime cache.

For a `SELECT`, the client clock starts just before `QueryWithOptions`. Drain time
includes row materialization through iterator completion. Empty results omit
first-row timing. Both client timings can include read-only transaction setup on
first use. With a shared transaction and the default `--warmup 0`, this can affect
the first side alone. For warm reads, use `--warmup 1` or more and check cache state
separately.

Keep client timing separate from server timing. A DML sample records `ExecuteSql`
separately from rollback and `Commit`.
