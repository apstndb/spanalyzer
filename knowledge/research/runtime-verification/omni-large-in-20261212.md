---
type: Research Note
title: Large IN lists at optimizer versions 7 and 8
description: Two Omni runs separate repeated execution from plan creation on lists of 8 to 8,192 integers. The cache state mattered more than the version in this fixture.
tags: [spanner-omni, optimizer, profile, statistics, plan-cache]
status: draft
sources:
  - id: history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions
    title: Query optimizer version history
  - id: inputs
    resource: evidence/omni-large-in-20261212/inputs.json
    title: Runtime, statistics packages, result checks and normalized plan hashes
  - id: paired
    resource: evidence/omni-large-in-20261212/measurements.csv
    title: Paired measurements with cached plans
  - id: rotated
    resource: evidence/omni-large-in-20261212/rotated.csv
    title: First and repeated requests after rotating literal order
---

# Large IN lists at optimizer versions 7 and 8

The [optimizer history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) lists faster queries with large `IN` lists at v8. **None of 16 cases showed a reproducible v8 gain with cached plans** in two runs on Spanner Omni 2026.r6.1. Reordering the same literals made a much larger difference on the first request. This measures one local GoogleSQL workload. It leaves other data distributions, managed Spanner and application latency open.

## Compare versions on the same statement

The [earlier comparison](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately) checked plan shapes and scans through 2,048 elements. Here each run used a fresh database with one table. The primary key `Id` and an unindexed column `K` each held every integer from 0 through 16,383 once. The probe selected 8, 256, 2,048 or 8,192 distinct integers in the order `MOD(i * 7919 + 71, 16384)` starting at i = 0.

```sql
@{AUTO_PARAMETER='OFF'} SELECT COUNT(*), SUM(Id) FROM Membership
WHERE Id IN (71,7990,15909,7444,15363,6898,14817,6352);

@{AUTO_PARAMETER='OFF'} SELECT COUNT(*), SUM(Id) FROM Membership
WHERE Id IN UNNEST(@ids)
```

Bind the same values as an INT64 array. Repeat both forms with `K` in place of `Id` in the predicate. Within each database, run `ANALYZE` after seeding, protect the new manual package from garbage collection and request it by name. Compare v7 and v8 within each form. For each version run PLAN and two warm-up PROFILE requests, then alternate which version runs first across 24 pairs. Reverse the case order in the second database.

All 1,536 measured PROFILEs reported the requested package and version and `query_plan_cached=true`. Each case returned the expected count and sum. Its PLAN and PROFILE node lists matched after removing execution statistics, including across versions and databases. A primary key lookup read one row per value. Filtering on `K` always read 16,384 rows.

| Cached workload | Run 1 | Run 2 |
| --- | ---: | ---: |
| Median paired v8/v7 CPU ratios across the 16 cases | 0.932–1.080 | 0.950–1.082 |
| Median paired v8/v7 elapsed ratios across the 16 cases | 0.916–1.071 | 0.945–1.079 |

For each case and server metric, take the median of 24 within-pair ratios. A ratio below 1 favors v8. The preselected criterion required a median ratio at most 0.90 and a two-sided sign test with ties excluded at p < 0.05 / 32 in both runs. No case met it. These [local measurements](evidence/omni-large-in-20261212/measurements.csv) do not establish equal performance.

## Separate plan creation from execution

After the second run, rotate the literal list left by one through 24 positions at size 2,048 and one through six positions at size 8,192. Keep the value set fixed. For each column and rotation, send the SQL twice per version in alternating order, starting with a different version on successive rotations. Do not issue PLAN first.

All 120 first PROFILEs reported plan creation time. Of 120 repeats, 118 reported a cached plan. The other two reported plan creation again, both at v8 on `Id` with 8,192 literals. The [rotation samples](evidence/omni-large-in-20261212/rotated.csv) do not explain those two misses. A dash means the field was absent. By contrast, changing only the bound array size during the main runs retained a cache hit on the first PROFILE after each size change.

| 2,048 literals, 24 rotations | Median plan creation on first request (ms) | Median elapsed on first request (ms) | Median elapsed on repeat (ms) |
| --- | ---: | ---: | ---: |
| Id, v7 | 46.655 | 59.425 | 6.010 |
| Id, v8 | 46.150 | 57.460 | 6.515 |
| K, v7 | 50.405 | 62.990 | 4.660 |
| K, v8 | 40.995 | 51.330 | 4.575 |

These are separate medians of server timings. Plan creation is part of the first request. Compare like cache states before attributing a difference to an optimizer version. The rotation trial is exploratory and does not identify a cache key algorithm.

## Reproduce

See the [inputs and plan hashes](evidence/omni-large-in-20261212/inputs.json). From the repository root, use Go 1.26.12, Python 3 and Docker with a Linux arm64 runtime. The observed Docker VM had four CPUs and about 7.7 GiB of memory. The [runner](evidence/omni-large-in-20261212/replay.sh.txt) uses the [Go test overlay](evidence/omni-large-in-20261212/probe.go.txt) and [runtime pins](evidence/omni-large-in-20261212/pins.json) to create and close two local containers in sequence. It prints the output directory.

```sh
sh knowledge/research/runtime-verification/evidence/omni-large-in-20261212/replay.sh.txt
```

To recompute the tables without Docker, copy both CSVs and the [summary script](evidence/omni-large-in-20261212/report.py.txt) to a scratch directory. Run `python3 report.py.txt` there. It prints rotation medians and writes `summary.csv` with per-case ratios, medians, sign counts and p-values. Times in both CSVs are in microseconds.
