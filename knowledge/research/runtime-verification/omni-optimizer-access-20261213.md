---
type: Research Note
title: Effective optimizer versions and scan counts on Omni
description: A CTE query ran at v4 or v5 depending on how v5 was requested. Two statistics packages on unchanged data also changed scan counts at the same effective version and plan.
tags: [spanner-omni, optimizer, statistics, profile, googlesql]
status: draft
sources:
  - id: fixture
    resource: evidence/omni-optimizer-access-20261213/fixture.json
    title: Runtime, reproduction protocol, DDL, data, SQL, expected results and version paths
  - id: versions
    resource: evidence/omni-optimizer-access-20261213/versions.csv
    title: Requested and effective versions, settings and statement hints
  - id: packages
    resource: evidence/omni-optimizer-access-20261213/packages.csv
    title: Per-scan counts across eight alternating package selections
  - id: boundaries
    resource: evidence/omni-optimizer-access-20261213/boundaries.csv
    title: Adjacent versions, DML, indexed OR predicates and statistics controls
  - id: scans
    resource: evidence/omni-optimizer-access-20261213/scans.csv
    title: Join order, projection, grouping and foreign key comparisons
  - id: grouping
    resource: evidence/omni-optimizer-access-20261213/grouping.csv
    title: Grouped prefix scans and seek counts for eleven key layouts
  - id: reanalysis
    resource: evidence/omni-optimizer-access-20261213/reanalysis.csv
    title: Nine independent statistics packages built over unchanged data
---

# When the optimizer version and scan counts diverge on Omni

On Spanner Omni `2026.r6.1` (GoogleSQL, single server, December 13, 2026 JST), the same join returned `120` while scanning either `130` or `12,120` rows. Check the effective version in `PROFILE` first. Even when both the effective version and the visible plan stayed fixed, two statistics packages built from unchanged data produced different scan counts in a separate ordered join.

## When a CTE coincided with v4

The [optimizer settings guide](https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer) describes the database setting as an upper bound. We set that database value, selected a named statistics package, and compared three ways to request the same version. The [version comparison](evidence/omni-optimizer-access-20261213/versions.csv) includes the unwrapped join and unused definitions. Each cell below reports the effective version and rows scanned, where the API column sets the query option and the SQL column adds a statement hint such as `@{OPTIMIZER_VERSION=5}`.

```sql
WITH X AS (SELECT COUNT(*) AS n FROM Star s JOIN Pick p ON s.K=p.K)
SELECT n FROM X
```

| Database version | Database alone | API | SQL |
|---|---|---|---|
| 5 | 4 / 12,120 | 4 / 12,120 | 5 / 130 |
| 6 | 4 / 12,120 | 6 / 130 | 6 / 130 |
| 7 | 4 / 12,120 | 7 / 130 | 7 / 130 |
| 8 | 8 / 130 | 8 / 130 | 8 / 130 |
| 9 | 9 / 130 | 9 / 130 | 9 / 130 |

At `v4`, the query read `12,000` entries from `StarByK` and `120` rows from `Pick`, whereas the `130`-row path read `10` rows from `Pick` and `120` entries from `StarByK`. Running the inner `SELECT` alone kept the configured version in all five cases.

Adding one unused common table expression (CTE) to the unwrapped join left its effective version and scan counts unchanged. With three unused CTEs, the database setting alone fell to `v4` at `v5`–`v7`. With four unused CTEs, `v8`–`v9` still held, while five unused CTEs fell to `v4`. A statement hint kept the requested version throughout this comparison.

A `UNION ALL` over `Pick` showed the same shift without a CTE or `JOIN`. At database `v7`, increasing the branch count from four to five changed the effective version from `7` to `4`. At database `v9`, the shift from `9` to `4` occurred between six and seven branches. All four queries returned `1`.

The `v8` history notes cost-based decisions with `WITH`, which describes a potential plan change at a fixed effective version while leaving unspecified when a request reports `v4`. A separate single-table query, `SELECT SUM(V) FROM Hits WHERE K=1`, illustrates the distinction (`unused_three` and `unused_four`). API `v5` reported `v5` and read `12,000` rows with three unused CTEs, then reported `v4` and read `24` with four, whereas an explicit `v5` statement hint kept both at `v5` with `12,000` reads. Every variant returned `198,036`.

**Hypothesis.** CTE declarations and references may influence version selection alongside statement complexity and the scope of the version request. A CTE was neither necessary nor sufficient for the shift to `v4`. The internal selection rule remains open.

## The same plan read different numbers of rows

For the [ordered join comparison](evidence/omni-optimizer-access-20261213/packages.csv), we ran `ANALYZE` twice without intervening data writes and explicitly requested `S1` and `S2` in the order `S1, S2, S2, S1, S2, S1, S1, S2`. With `@val = 0`, every run of the query below returned the same `16` ordered pairs, from `(0, 0)` through `(0, 15)`.

```sql
@{AUTO_PARAMETER='OFF',FORCE_JOIN_ORDER=TRUE}
SELECT c.Pid,c.N FROM SouthRows c
JOIN@{JOIN_METHOD=APPLY_JOIN,BATCH_MODE=TRUE} SouthMap p ON c.Pid=p.Id
WHERE p.G=@val ORDER BY c.Pid,c.N LIMIT 16
```

| Predicate and limit | v7, S1 / S2 | v8 and v9, S1 / S2 |
|---|---|---|
| Equality, 16 | 13,617 / 13,617 | 743 / 13,617 |
| Equality, 1 | 13,603 / 13,603 | 103 / 2,413 |
| `IN UNNEST(@vals)` with `[0]`, 16 | 13,617 / 13,617 | 162 / 2,341 |
| `TRUE`, 16 | 13,617 / 13,617 | 117 / 117 |

In the first row at `v8` and `v9`, the parent scan stayed at `17` while the child scan changed from `726` to `13,600`. The saved `QueryPlan` objects returned by `PLAN` for the initial `S1`/`S2` pair matched within each version, and the normalized `PROFILE` plans also matched across all eight runs within each version. The package predicted the scan count for this pair, yet these observations cannot identify which statistic drove the choice or predict what a subsequent `ANALYZE` will produce.

### Did the difference recur on a fresh instance?

Yes. We loaded the same `800` parents and `13,600` children on a fresh instance and verified the table contents before each of nine `ANALYZE` runs and again after measuring. The same forced ordered join with `@val=0` and `LIMIT 16` returned identical rows. At both `v8` and `v9`, five packages gave `743` reads and four gave `13,617`, with the same normalized plan across all nine packages within each version, while at `v7` all nine gave `13,617` reads.

The array form at `v9` also kept one plan while producing three totals (`162`, `2,341`, and `13,617`). Dropping both join hints while keeping automatic parameterization off and binding the same scalar yielded two plans and totals of `17` or `1,312` rows at `v9`. Checking only the plan can miss a difference, and forcing a join method to isolate an effect can also hide an alternative with fewer reads.

A separate control used two earlier packages built on the same `25`-value distribution, followed by a third built after updating every parent attribute to zero, with all executions reading the final all-zero data. At `v9`, the first two packages scanned `623` and `12,012` rows for `NarrowCols.Col07`, compared with `12,012` and `623` for `FlatCols.Col38`, while the last gave `112` for both. Switching to the newer package did not always reduce work.

## What changed between adjacent versions

The [version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) helps select controls, though these local comparisons cannot establish which internal change caused a plan. Each pair below reports rows scanned unless the row explicitly states seeks, and the [boundary measurements](evidence/omni-optimizer-access-20261213/boundaries.csv) use the query IDs in the [SQL and data fixture](evidence/omni-optimizer-access-20261213/fixture.json).

| Versions | Control | Observed change |
|---|---|---|
| v1 to v2 | `like_residual`, `Code LIKE 'p1%4'` | 4,096 to 640 for the same count of 64 |
| v2 to v3 | `group_prefix`, two grouping keys | 1,153 to 641 seeks at 512 rows in both |
| v3 to v4 | `union_forced`, two forced index union branches | 40,000 to 400. The same test read 40,000 at v5 and 400 at v6 |
| v4 to v5 to v6 | `update_eq`, 12 updated rows, rolled back | 24 to 12,000 to 24 when the SQL hint kept v5. API v5 alone reported v4 and read 24 |
| v6 to v7 | `pairs`, `Id=0` on an `(A,B)` index | 16,384 to 1 with statistics for 512 distinct pairs. Both versions read 16,384 with statistics for 1,024 pairs on the same live data |
| v7 to v8 | `with_fk` and `without_fk`, identical children | With the enforced foreign key the parent scan disappeared but total reads rose from 2,000 to 12,000. Both versions read 2,000 without the constraint |
| v8 to v9 | `page_literal` and `page_bound`, first 10 ordered IDs | 4,858 to 40 with `Id>=0`, but 4,858 at both versions with `Id>=@lo` bound to zero. An explicit `UNION DISTINCT` read 40 at both versions |

The counts above report `rows_scanned`. In the `pairs` comparison, the separate `deleted_rows_scanned` counter was `147,872` on the `16,384`-row path and `0` on the single-row path.

Three controls help interpret a difference.

- **Key values.** With `20,000` rows and `1,000` distinct leading key values, forcing four indexes with the same `Id=0` predicate read `20,000` rows for `v` and `v+1`, compared with `1` row for `v+100000` and `500000+1234567*v`, where `v=Id%1000`. Each pattern held across `v7` to `v9` over nine packages built without data changes. Because the columns and indexes also differ, this comparison rules out prediction from exact distinct counts and frequency alone.
- **Parameterization.** With `K+1=@want`, binding the comparison value alone allowed `v9` to read `1` index entry under `AUTO_PARAMETER='AUTO'` or `'OFF'`, whereas `'ON'` read all `10,000` rows. This query computes a count and sum independently of the projection comparison.
- **Schema and predicate.** For `A=0 OR B=2`, the default schema changed from `20,000` to `40` at `v7`, whereas the same test in `Sales` changed from `20,000` to `40` at `v9`. Other predicates were more expensive at `v9`, such as `A=3 OR Id=7` on `Sales.Items`, which rose from `21` to `20,000`. Because the version history entries on named schemas, generated columns, and index unions overlap, a change at `v9` does not isolate a single cause.

## Other controls that changed the comparison

- **Join order.** The [scan comparisons](evidence/omni-optimizer-access-20261213/scans.csv) separate the empty and full packages. A three-way join with two CTEs returned `120` on the same live data. With a package built from empty tables, scanned rows rose from `13,010` at `v7` to `24,010` at `v8`, whereas a package built from populated tables reversed that direction. Forcing join order on both joins kept the populated-package counts at `24,010`. With the same populated package, replacing the CTEs with inline subqueries (`join_inline`) gave `13,120` reads at `v7` and `140` at `v8`.
- **Indexed expressions.** At `v9`, `WHERE K+1=@w` with `@w=1235` read `1` row when projecting `Id, K+1`, compared with `10,000` when projecting `Id, CalcAd`, where `CalcAd` stores `K+1`. Forcing the generated-column index in the latter case cost `10,000` index and `10,000` table reads, while `CalcAd=@w` directly read `1` row at both `v8` and `v9`. For `A+1=2 OR B+1=3` on a separate fixture, `v8` scanned `16,384` rows and `v9` read `15` entries from each generated-column index, with both returning `30`.
- **Group boundaries.** For `256` groups on an ascending key, `MIN(c)` with `c>=ABS(@cut)` and `@cut=1` dropped from `7,936` rows at `v8` to `256` at `v9` while `Seek Count` stayed at `577`, whereas literal `c>=1` already read `256` at `v8`. A descending key with `MAX(c)` showed the corresponding reduction. Making the final key nullable removed that reduction even though every stored key was non-null.
- **Foreign keys.** With `256` populated parents and `32` children each at query time, packages built at `20` and `21` children per parent gave `8,192` and `256` reads at `v8` and `v9`. With only `128` of the `256` parents populated, both packages gave `128` reads on that fixture, showing that the average per populated parent alone cannot explain the difference.

### When grouping saved seeks

With `24` rows per group in both the data and statistics, all `11` primary-key layouts read `1` row per group at `v2` and `v3`. When returning only the grouping prefix, `v3` used `1` fewer seek per group than `v2`, whereas adding `MIN(c)` removed that difference. For the `Flat` table with `16` first-key values and `256` groups, `Seek Count` fell from `545` to `289` for keys alone and stayed at `545` for `MIN(c)`.

The number of rows present during `ANALYZE` did not define a simple cutoff. On the one-column grouping prefix of `Unary` with `6,144` live rows, `v9` read `256` rows with statistics built at `2,848` rows, `6,144` with statistics built at `3,072` rows, and `256` with statistics built at `4,096` rows. Those points alone rule out a monotonic cutoff based solely on the exact average rows per group in this fixture.

See the [grouped prefix measurements](evidence/omni-optimizer-access-20261213/grouping.csv) for the v2 and v3 seek counts and the v9 package sweep.

## Reproduction and limits

Use the [reproduction fixture](evidence/omni-optimizer-access-20261213/fixture.json) to rebuild each database independently. Select each new package by its exact name and verify both `optimizer_statistics_package` and `optimizer_version` in `PROFILE`. Compare the returned rows before inspecting `rows_scanned` and per-scan counters. A version change, a plan change, and a change in execution work each require separate evidence. These local observations do not establish a latency improvement, a managed Spanner result, or an implementation formula. See the [fresh package controls](evidence/omni-optimizer-access-20261213/reanalysis.csv) for the separate nine-package run.

See the [earlier optimizer controls](omni-optimizer-controls-20261212.md) for the managed and Omni baseline, and the [pattern and grouping controls](omni-optimizer-patterns-20261213.md) for other checks on this build.
