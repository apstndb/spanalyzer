---
type: Research Note
title: How column distributions change index choice in a self-join
description: A managed Spanner and Omni replay isolates a v4 to v5 change in the inner index and a separate difference in which input applies a literal range.
tags: [managed-spanner, spanner-omni, optimizer, statistics, query-plan, profile]
status: draft
sources:
  - id: restart-json
    resource: evidence/ndv-index-choice-20261212/crossover.json
    title: Server start times, alias control and paired scan patterns
  - id: restart-csv
    resource: evidence/ndv-index-choice-20261212/crossover.csv
    title: Per-setting comparison before and after each restart
  - id: inputs
    resource: evidence/ndv-index-choice-20261212/fixture.json
    title: DDL, ordered seed transactions, distribution checks, SQL and bindings
  - id: matrix
    resource: evidence/ndv-index-choice-20261212/matrix.csv
    title: Paired access paths and scan counts
  - id: receipts
    resource: evidence/ndv-index-choice-20261212/receipt.json
    title: Runtime identities, package names and verification counts
  - id: plans
    resource: evidence/ndv-index-choice-20261212/excerpts.json
    title: Selected PROFILE scan and predicate nodes
  - id: history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5
    title: Spanner optimizer version history
---

# How column distributions change index choice in a self-join

Managed Spanner and Spanner Omni both switched the inner index when we alternated statistics packages at optimizer v5. At v4 the same query chose `ChoiceByA` under both packages in the original runs. A [two-server replay](#same-packages-across-staggered-restarts) found that v4 also switched indexes after an Omni restart. All four v4 and v5 combinations counted **50 matching pairs**. The difference was how many index entries the join read to find them.

On December 12, 2026 JST we ran this GoogleSQL query on managed Spanner (Enterprise, `regional-asia-northeast1`) and Omni `2026.r4-lts.3` and `2026.r6.1` (Linux arm64). We bound `@lo = 1` and `@hi = 10` as INT64. Neither index was forced.

```sql
@{AUTO_PARAMETER='AUTO'} SELECT COUNT(*) FROM Choice c JOIN Choice d ON c.A=d.A AND c.B=d.B WHERE d.Id BETWEEN @lo AND @hi
```

We built two statistics packages from 10,000 rows. The number of distinct values (NDV) for `A` and `B` was 2 and 1,000 for `S1`, then 1,000 and 2 for `S2`. We left the second distribution in place while changing only the requested package within each version.

| Optimizer | Package | Inner index on all three runtimes | Outer rows + index entries | PROFILE rows scanned |
| --- | --- | --- | ---: | ---: |
| v4 | S1 | `ChoiceByA` | 10 + 100 | 110 |
| v4 | S2 | `ChoiceByA` | 10 + 100 | 110 |
| v5–v9 | S1 | `ChoiceByB` | 10 + 50,000 | 50,010 |
| v5–v9 | S2 | `ChoiceByA` | 10 + 100 | 110 |

Under `S1`, `B` had the higher NDV in the seed used for statistics. In the live table, however, all ten outer rows had `B = 1`, shared by 5,000 rows. The inner scan sought on `B` and checked `A` as a residual predicate. Under `S2` the scan sought on `A`, which had just ten entries per outer value. The covering indexes store the other column, so neither path fetched the base row for the inner lookup. [Scan and predicate excerpts](evidence/ndv-index-choice-20261212/excerpts.json)

The [v5 release history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5) describes changes to the index-selection cost model. The observed switch fits that description. The packages also differ in value frequencies, and the [underlying statistics](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#query-optimizer-statistics-packages) are private to the optimizer. This experiment cannot identify a specific NDV formula.

## Where the boundary changes

- **Reverse the live data.** Restoring the first distribution without rebuilding either package reversed the scan advantage. At v5 and v9 the parameterized query read 110 rows with `S1` and 50,010 with `S2`. At v4 both read 50,010 through `ChoiceByA`.
- **Match the frequency of the value 1.** In `Matched`, both `A = 1` and `B = 1` matched ten rows in either seed. The other values still had different distributions. At **v4**, managed already chose `MatchedByB` for `S1` and `MatchedByA` for `S2`. The original Omni r6.1 run did the same. LTS chose `MatchedByA` under both packages. The [restart experiment](#same-packages-across-staggered-restarts) reproduced both patterns on r6.1. Every v4 run read 110 rows for a count of 10. At v5 and v9 all three runtimes chose B for `S1` and A for `S2` with explicitly bound parameters.
- **Remove the join.** For `SELECT Id,Payload FROM Choice WHERE A=@a AND B=@b` with both values set to 1 on the second distribution, every tested version and package used `ChoiceByA` and read 15 rows, including five base-table fetches.
- **Filter on the trailing key alone.** With a forced index and `Id BETWEEN 5000 AND 5010`, v4–v6 scanned all 10,000 index entries. At v7–v9 all three runtimes scanned just 11 entries when the package came from a seed with two distinct leading values (`ChoiceByA` with `S1`, `ChoiceByB` with `S2`). The opposite package still gave 10,000. Each plan also read 11 base rows.

### Literal bounds can change the outer scan

With `BETWEEN 1 AND 10` and `AUTO_PARAMETER='OFF'` or `'AUTO'`, the v5 plan on the second distribution differed even though the inner index name agreed. Managed sought ten rows by `Id` on the outer side. Omni scanned 10,000 entries of `ChoiceByA` first and applied the `Id` range on the inner side. That added 9,990 scanned rows on Omni under each package.

| v5 literal bounds | Managed S1 | Omni S1 | Managed S2 | Omni S2 |
| --- | ---: | ---: | ---: | ---: |
| OFF or AUTO | 50,010 | 60,000 | 110 | 10,100 |
| ON | 50,010 | 50,010 | 110 | 110 |

On `Choice` the same outer-scan difference persisted through v9. The frequency control differed. For `Matched` at v9 with `S1` and literal OFF or AUTO, the original r6.1 run matched managed at 110 rows while LTS read 10,100. Fresh r6.1 servers also read 10,100 before restart. These measurements do not isolate a release difference. With `ON` both engines showed generated parameters in the outer seek. Explicitly bound queries used the ten-row outer scan under all three settings. These observations cover the measured deployments and seeds. They do not establish why the optimizers costed the literal plans differently.

## Same packages across staggered restarts

On Omni `2026.r6.1`, the v4 to v5 change in the bound `Choice` join depended on when we measured it. Two independent GoogleSQL servers reproduced the original result before either restarted, reading 110 rows at v4 with either package and 50,010 with `S1` at v5. We then restarted only one server without rebuilding either package. At v4 with `S1`, the restarted server switched to `ChoiceByB` and read 50,010 rows, whereas the server left running kept `ChoiceByA` and read 110. Both returned a count of 50.

| Servers restarted so far | First server, v4 S1 | Second server, v4 S1 | Different plans across servers |
| --- | ---: | ---: | ---: |
| Neither | A, 110 | A, 110 | 0 of 252 |
| First only | B, 50,010 | A, 110 | 72 of 252 |
| Both | B, 50,010 | B, 50,010 | 0 of 252 |

A and B denote the inner index. The figures include the ten outer rows. In all three phases, the bound `dual/AUTO/param` query scanned 110 rows with S2 at v4 through v9. With S1 it scanned 50,010 at v5 through v9. After both restarts, reversing the live distribution without rebuilding either package gave 110 rows with S1 and 50,010 with S2 even at v4.

We added the output alias `paired_count` to the same query and repeated the join in a new session on each server. On both servers, the first `PROFILE` for each version and package reported `query_plan_creation_time`, and the v4 difference with `S1` persisted. Reuse of the earlier cached query plan alone cannot explain this result. The optimizer's estimates remain private. No managed restart was tested.

Each server changed the same 72 settings on restart. Those settings comprised 40 direct lookups, 22 `Choice` joins and 10 `Matched` joins. For example, with either package the v5 bound `direct/AUTO/param` lookup went from 15 reads to a 10,000-row table scan. With S1 the v9 literal `dual/AUTO/literal` join dropped from 60,000 to 50,010 reads. The v4 bound `matched/dual/AUTO/param` join switched from `MatchedByA` to `MatchedByB` while reading 110 rows both times.

The initial runs matched the earlier r6.1 scan paths in 244 of 252 settings. All eight differences were on `Matched` with S1. Both servers initially reproduced the LTS pattern in those eight settings. At v4, all six combinations of parameterization and binding used `MatchedByA`. At v9, literal OFF and AUTO read 10,100 rows. After restart, the same image showed the other pattern in those settings. The observed v4 to v5 boundary on `Choice` applies to the original runs and these initial measurements. The version history does not guarantee that boundary.

### Replay the two servers

Use the original [fixture](evidence/ndv-index-choice-20261212/fixture.json) on two new local servers. Run batches 1 and 2 in each phase, synchronizing before each phase and using a fresh session. Iterate cases before versions in this replay, reversing the original loop nesting. Keep the original S1, S2, S1, S2 order. Stop and start each server once, preserving its databases. Run batch 3 only after both restarts and the mirror updates.

The [server windows, alias control and scan patterns](evidence/ndv-index-choice-20261212/crossover.json) accompany the [comparison by setting](evidence/ndv-index-choice-20261212/crossover.csv). The first part of each measurement column identifies the server and the second identifies the phase. Each of the 3,168 main captures and 24 alias captures paired PLAN with PROFILE in one strong read-only transaction. We checked normalized plans, reported packages and versions, complete result multisets and scan counts. No new statistics package was requested after the S2 build.

## Reproduction and checks

The following procedure and totals cover the original three runtimes before the separate restart experiment.

1. Use an empty GoogleSQL database per runtime. Apply the [fixture](evidence/ndv-index-choice-20261212/fixture.json) DDL and run each listed DML statement in its own transaction. The two tables each have an `Id` primary key, reciprocal covering indexes on `A` and `B`, and a 128-character payload.
2. After each of the `S1` and `S2` seed phases, verify the counts and run `ANALYZE`. Compare `INFORMATION_SCHEMA.SPANNER_STATISTICS` before and after each operation. Keep the new `analyze_*` name and run `ALTER STATISTICS <name> SET OPTIONS (allow_gc=false)`. Ignore any concurrent `auto_*` entry.
3. Run batches 1 and 2 on the second distribution. Then apply the mirror updates and run batch 3 without another `ANALYZE`. For each listed optimizer version and SQL template, request `S1, S2, S1, S2` through the per-query options `optimizer_version` and `optimizer_statistics_package`. Capture PLAN and PROFILE in the same read-only transaction per execution. Batch 1 also forces each index separately to test a range on the trailing `Id` key.
4. Compare the returned PROFILE version and package name against the request, then compare result multisets and query-level `rows_scanned`. The [matrix](evidence/ndv-index-choice-20261212/matrix.csv) records physical scans in plan order with each scan's row count in parentheses. It combines two stable repetitions per setting. For plan comparisons we removed `executionStats` from each plan node and compared the remaining JSON with object keys sorted. The [receipts](evidence/ndv-index-choice-20261212/receipt.json) map `S1` and `S2` to each database's own package names.

Each runtime completed 576 captures across 288 settings. A capture pairs one PLAN with one PROFILE. All effective versions and package names matched the requests, and all result multisets agreed across runtimes. The disposable managed database returned `NotFound` after deletion.

| Compared with managed | Different scan totals | Different index with equal totals |
| --- | ---: | ---: |
| Omni LTS | 36 settings (72 captures) | 6 settings (12 captures) |
| Omni r6.1 | 34 settings (68 captures) | 0 |

To reproduce the table from the matrix, compare each runtime's `*_rows_scanned` with `managed_rows_scanned`. For rows with equal totals, compare `*_scans` with `managed_scans` to find the index changes. Count rows for settings and sum `repeats` for captures.

The matrix retains one row per setting. The receipts summarize checks made on the original captures, including repeat stability, normalized plan equality, and comparison with an earlier unpublished 432-capture Omni run per image. Those checks cannot be reconstructed from the condensed files alone. A new run of the fixture can test the behavior again.
