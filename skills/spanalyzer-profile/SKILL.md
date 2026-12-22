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

When comparing two schemas, `fixture_comparison: different` can reflect a DDL
change alone. Check `fixture.seed_check.equal_across_schemas` and
`unchanged_after_workload` for the rows selected by the seed check.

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
