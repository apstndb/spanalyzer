---
type: Research Note
title: Which optimizer changes carried over to managed Spanner?
description: Managed Spanner and Omni r6.1 ran 60 GoogleSQL settings at the same effective versions. The initial scan totals differed in six settings. Rebuilding statistics added one difference.
tags: [optimizer, query-plan, profile, statistics, managed-spanner, spanner-omni, googlesql]
status: draft
sources:
  - id: comparison
    resource: evidence/managed-optimizer-replay-20261213/comparison.csv
    title: Per-setting requests, effective versions, plan keys, rows and seeks
  - id: workload
    resource: evidence/managed-optimizer-replay-20261213/workload.json
    title: SQL, typed bindings, result hashes and source fixtures
  - id: plans
    resource: evidence/managed-optimizer-replay-20261213/plans.json
    title: PLAN fingerprints, relational trees, scan targets and predicates
  - id: receipt
    resource: evidence/managed-optimizer-replay-20261213/receipt.json
    title: Runtimes, statistics packages, repeat differences, seed and rollback checks
---

# Which optimizer changes carried over to managed Spanner?

Managed Spanner and Spanner Omni 2026.r6.1 returned the same results and effective optimizer versions across all 60 GoogleSQL settings. Baseline `rows_scanned` matched in **54 of 60** settings, including 42 of the 48 settings spanning eight [version history entries](optimizer-version-history.md) and all 12 additional controls. Four entries account for the six differences. Rebuilding statistics with `ANALYZE` added one more difference on unchanged data.

Compare the [operator trees](#reading-the-operator-trees) side by side. The [comparison](evidence/managed-optimizer-replay-20261213/comparison.csv) numbers each setting once. Numbers in parentheses identify settings. Arrows compare PROFILE `rows_scanned` between optimizer versions on the same engine unless marked as seeks. The baseline used statistics collected after the full load (A), except for settings 21–22, which used statistics collected before loading any rows (E).

## Where the scans diverged

| History | Query and versions | Managed | Omni r6.1 | What changed |
| --- | --- | ---: | ---: | --- |
| 9.6 | First ten IDs, `Id>=@lo` with `lo=0`, v8 → v9 (3–4) | 4,858 → 40 | 4,858 → 4,858 | Managed v9 used `Union All` and read 20 rows each from `Sales.ItemsByA` and `Sales.ItemsByB`. Omni continued reading `Sales.Items`. |
| 9.6 | `A=3 OR Id=7`, v8 → v9 (7–8) | 21 → 21 | 21 → 20,000 | Managed v9 combined 20 index entries with one primary key row. Omni scanned all of `Sales.ItemsByA`. Both returned a count of 21. |
| 8.6 | Ordered join without an FK, `LIMIT 12`, v7 → v8 (15–16) | 13 → 13 | 12,013 → 113 | Managed drove `Cross Apply` from one parent and read 12 children. Omni drove `Distributed Cross Apply` from 12,000 children at v7 and 100 at v8, plus 13 parents each time. `LIMIT 11` read 12 rows on both engines at both versions. |
| 6.3 | `UPDATE BigT SET V=V+1 WHERE K=1 THEN RETURN Id`, effective v5 → v6 (19–20) | 24 → 24 | 12,000 → 24 | With `@{OPTIMIZER_VERSION=5}`, managed read 12 entries from `BigByK` and 12 base rows. Omni scanned `BigT`. Both updated the same 12 rows before rollback. |
| 8.1 | Two CTEs with empty-table statistics, v7 → v8 (21–22) | 24,010 → 24,010 | 13,010 → 24,010 | All three tables contained data at execution. At v7, managed used `Distributed Cross Apply` to read 12,000 entries from `ScaledRByK`. Omni used a second `Hash Join` and read 1,000 rows from `ScaledR`. |

For the `UPDATE` query, API requests for v4, v5, v5 with the matching statement hint, and v6 ran at **v4, v4, v5, v6** on both engines (17–20). Only the v5 request without the hint ran at a different version than requested. It read 24 rows on both engines. Checking the effective version separates this shared fallback from the scan difference at effective v5.

## Does the choice survive another ANALYZE?

The ordered query used `AUTO_PARAMETER='OFF'` and `(A=0 OR B=2)` with `ORDER BY Id LIMIT 10`. With a literal `Id>=0` and package A from the first full load, both engines went from 4,858 reads at v8 to 40 at v9 (1–2). Under B, C and D, Omni v9 read 4,858 rows from `Sales.Items`. Selecting A again restored the two index scans and 40 reads. Managed v9 read 40 rows under all four packages. On Omni, the bound-parameter form (3–4) stayed at 4,858 rows across packages. An explicit `UNION DISTINCT` of the two ranges read 40 rows at both versions on both engines (5–6), and all three forms returned the same ten IDs in order.

Only setting 2 changed its scan total when we switched between packages built from the full data. With B replacing A, 53 of 60 totals matched across engines. C and D covered the first 24 settings except 21–22, which kept E. These observations do not isolate which statistic changed, and `rows_scanned` excludes `deleted_rows_scanned`. For example, managed v9 reported 40 live rows and 9,980 deleted rows for setting 4, so a lower live scan count alone does not establish a latency improvement.

## Which other boundaries reproduced?

| History | Controls | Both engines |
| --- | --- | --- |
| 8.6 | v7 → v8, sum with and without an enforced FK (9–12) | With the FK, `ParentZ` disappeared from the plan and reads rose from 2,000 to 12,000. The query without the FK stayed at 2,000. |
| 8.1 | v7 → v8, populated statistics (23–28) | CTEs read 24,010 → 13,010, inline subqueries 13,120 → 140, and forced join order 24,010 at both versions. |
| 8.3 and 5.3 | Plain joins (29–32) | Three tables read 13,120 → 140 at v7 → v8. Two tables read 12,120 → 130 at v4 → v5. Omni 2026.r4-lts.3 also matched all four plans and counts. |
| 9.2 | v8 → v9, `LOWER(firstname)` and an indexed stored column (33–42) | Range, equality, and join reads fell from 10,000 to 10, 10,000 to 1, and 40,000 to 5 respectively. A direct expression index and an explicit `lowername` range read 10 at both versions. |
| 9.7 | v8 → v9, grouped `MIN(c)` (43–48) | `c>=ABS(@cut)` with `cut=1` read 7,936 → 256 with 577 seeks at both versions. A literal lower bound read 256 at both. Declaring the last key nullable kept the function case at 7,936 even though no value was null. |
| 2.2 | v1 → v2, additional `LIKE` controls (49–50, 53–60) | `Code LIKE 'p1%4'` read 4,096 → 640. On an expression index, the literal `'a012%'` with auto-parameterization off read 10,000 → 100, while turning it on or binding the pattern kept 10,000 reads. Bound `STARTS_WITH` read 100 at both versions. |
| 3.4 | v2 → v3, additional `GroupSlim` control (51–52) | The plan and 512 reads stayed the same while Seek Count fell from 1,153 to 641. |

The extra controls cover the `LIKE` portion of 2.2 and a separate grouping layout for 3.4. The regex and original grouping examples still need a managed replay.

## Reading the operator trees

These side-by-side trees show the relational PlanNodes from the first forward pass. The IDs are local to each plan. Follow the branches within each column. Nodes on the same line need not correspond. The labels come from `spannerplan/plantree/reference` v0.3.3, with execution annotations and scalar children omitted for space. `Input` is the renderer’s label for an unnamed apply input. The [plan catalog](evidence/managed-optimizer-replay-20261213/plans.json) gives the scan targets and conditions by node ID.

**Bound page at v9 (4)**

Under `Union All` on managed, each index seek combines an equality with `Id>=@lo`. Omni seeks only on `Id>=@lo` in the base table. Omni evaluates the `OR` at Filter Scan 5. The literal page (2) on Omni also switches from the left tree with A to the right tree with B, C and D.

```text
Managed   40 rows scanned                      │ Omni r6.1   4,858 rows scanned
 0 Serialize Result                            │  0 Global Limit
 1 └─Global Sort Limit                         │  1 └─Distributed Union
 2   └─Hash Aggregate                          │  2   └─Serialize Result
 3     └─Union All                             │  3     └─Local Limit
 4       ├─Union Input                         │  4       └─Local Distributed Union
 5       │ └─Distributed Union                 │  5         └─Filter Scan
 6       │   └─Local Distributed Union         │  6           └─Table Scan Sales.Items
 7       │     └─Filter Scan                   │
 8       │       └─Index Scan Sales.ItemsByA   │
26       └─Union Input                         │
27         └─Distributed Union                 │
28           └─Local Distributed Union         │
29             └─Filter Scan                   │
30               └─Index Scan Sales.ItemsByB   │
```

<details>
<summary>An index key or a primary key at v9 (8)</summary>

The branches on managed each have a seek condition. On Omni, Filter Scan 5 keeps the disjunction as a residual condition.

```text
Managed   21 rows scanned                      │ Omni r6.1   20,000 rows scanned
 0 Serialize Result                            │  0 Serialize Result
 1 └─Stream Aggregate                          │  1 └─Global Stream Aggregate
 2   └─Hash Aggregate                          │  2   └─Distributed Union
 3     └─Union All                             │  3     └─Local Stream Aggregate
 4       ├─Union Input                         │  4       └─Local Distributed Union
 5       │ └─Distributed Union                 │  5         └─Filter Scan
 6       │   └─Local Distributed Union         │  6           └─Index Scan Sales.ItemsByA
 7       │     └─Filter Scan                   │
 8       │       └─Index Scan Sales.ItemsByA   │
19       └─Union Input                         │
20         └─Distributed Union                 │
21           └─Local Distributed Union         │
22             └─Filter Scan                   │
23               └─Table Scan Sales.Items      │
```

</details>

<details>
<summary>An ordered join with LIMIT 12 at v8 (16)</summary>

Follow the input branch to see which table drives the join. On each engine, the v7 tree (15) has the same relational shape as its v8 tree. The scalar links below the two trees show a difference on Omni.

```text
Managed   13 rows scanned                    │ Omni r6.1   113 rows scanned
 0 Global Limit                              │  0 Global Limit
 1 └─Distributed Union                       │  1 └─Distributed Union
 2   └─Serialize Result                      │  2   └─Local Limit
 3     └─Local Limit                         │  3     └─Distributed Cross Apply
 4       └─Local Distributed Union           │  4       ├─[Input] Create Batch
 5         └─Cross Apply                     │  5       │ └─Local Distributed Union
 6           ├─[Input] Table Scan ParentZ    │  6       │   └─Compute Struct
 8           └─[Map] Distributed Union       │  7       │     └─Table Scan NoFk
 9             └─Local Limit                 │ 15       └─[Map] Serialize Result
10               └─Local Distributed Union   │ 16         └─MiniBatchKeyOrder
11                 └─Filter Scan             │ 17           └─Minor Sort Limit
12                   └─Table Scan NoFk       │ 18             └─RowCount
                                             │ 19               └─Cross Apply
                                             │ 20                 ├─[Input] RowCount
                                             │ 21                 │ └─KeyRangeAccumulator
                                             │ 22                 │   └─Local Minor Sort
                                             │ 23                 │     └─MiniBatchAssign
                                             │ 24                 │       └─Batch Scan $v2
                                             │ 36                 └─[Map] Local Limit
                                             │ 37                   └─Local Distributed Union
                                             │ 38                     └─Filter Scan
                                             │ 39                       └─Table Scan ParentZ
```

On Omni, Local Limit 2 has its own `Constant` with value `12` at both versions. At v8, Distributed Cross Apply 3 has a separate, unlabeled link to another `12`. The [plan catalog](evidence/managed-optimizer-replay-20261213/plans.json) retains these nodes and links. They do not establish why the child scan stopped after 100 rows.

```text
Omni v7 (15), selected links         │ Omni v8 (16), selected links
 2 Local Limit                       │  2 Local Limit
 3 ├─Distributed Cross Apply         │  3 ├─Distributed Cross Apply
                                     │ 60 │ └─Constant 12
60 └─[Limit] Constant 12             │ 61 └─[Limit] Constant 12
```

</details>

<details>
<summary>The update at effective v5 (19)</summary>

Managed gets the IDs from `BigByK` and looks up their rows in `BigT`. Omni evaluates `K=1` in Filter Scan 4 above a full table scan.

```text
Managed   24 rows scanned                    │ Omni r6.1   12,000 rows scanned
 0 Apply Mutations on BigT                   │  0 Apply Mutations on BigT
 1 └─Distributed Union                       │  1 └─Serialize Result
 2   └─Distributed Cross Apply               │  2   └─Distributed Union
 3     ├─[Input] Create Batch                │  3     └─Local Distributed Union
 4     │ └─RowToDataBlock                    │  4       └─Filter Scan
 5     │   └─Local Distributed Union         │  5         └─Table Scan BigT
 6     │     └─Filter Scan                   │
 7     │       └─Index Scan BigByK           │
15     └─[Map] Serialize Result              │
16       └─Cross Apply                       │
17         ├─[Input] KeyRangeAccumulator     │
18         │ └─DataBlockToRow                │
19         │   └─Batch Scan $v3              │
22         └─[Map] Local Distributed Union   │
23           └─Filter Scan                   │
24             └─Table Scan BigT             │
```

</details>

<details>
<summary>The update at v6 (20)</summary>

Both read 24 rows. On managed, `Serialize Result` is the map child of node 2. On Omni it is directly under `Apply Mutations`.

```text
Managed   24 rows scanned                    │ Omni r6.1   24 rows scanned
 0 Apply Mutations on BigT                   │  0 Apply Mutations on BigT
 1 └─Distributed Union                       │  1 └─Serialize Result
 2   └─Distributed Cross Apply               │  2   └─Distributed Union
 3     ├─[Input] Create Batch                │  3     └─Distributed Cross Apply
 4     │ └─RowToDataBlock                    │  4       ├─[Input] Create Batch
 5     │   └─Local Distributed Union         │  5       │ └─RowToDataBlock
 6     │     └─Filter Scan                   │  6       │   └─Local Distributed Union
 7     │       └─Index Scan BigByK           │  7       │     └─Filter Scan
15     └─[Map] Serialize Result              │  8       │       └─Index Scan BigByK
16       └─Cross Apply                       │ 16       └─[Map] Cross Apply
17         ├─[Input] KeyRangeAccumulator     │ 17         ├─[Input] KeyRangeAccumulator
18         │ └─DataBlockToRow                │ 18         │ └─DataBlockToRow
19         │   └─Batch Scan $v3              │ 19         │   └─Batch Scan $v3
22         └─[Map] Local Distributed Union   │ 22         └─[Map] Local Distributed Union
23           └─Filter Scan                   │ 23           └─Filter Scan
24             └─Table Scan BigT             │ 24             └─Table Scan BigT
```

</details>

<details>
<summary>CTEs with empty-table statistics at v7 (21)</summary>

Follow the probe edge from Hash Join 2. Managed uses `Distributed Cross Apply` on the probe side. Omni uses another `Hash Join`.

```text
Managed   24,010 rows scanned                │ Omni r6.1   13,010 rows scanned
 0 Serialize Result                          │  0 Serialize Result
 1 └─Stream Aggregate                        │  1 └─Stream Aggregate
 2   └─Hash Join                             │  2   └─Hash Join
 3     ├─[Build] BloomFilterBuild            │  3     ├─[Build] BloomFilterBuild
 4     │ └─Distributed Union                 │  4     │ └─Distributed Union
 5     │   └─Local Distributed Union         │  5     │   └─Local Distributed Union
 6     │     └─Table Scan ScaledS            │  6     │     └─Table Scan ScaledS
10     └─[Probe] Distributed Cross Apply     │ 10     └─[Probe] Hash Join
11       ├─[Input] Create Batch              │ 11       ├─[Build] BloomFilterBuild
12       │ └─RowToDataBlock                  │ 12       │ └─Distributed Union
13       │   └─Distributed Union             │ 13       │   └─Local Distributed Union
14       │     └─Local Distributed Union     │ 14       │     └─Table Scan ScaledL
15       │       └─Table Scan ScaledL        │ 18       └─[Probe] Distributed Union
19       └─[Map] Cross Apply                 │ 19         └─Local Distributed Union
20         ├─[Input] KeyRangeAccumulator     │ 20           └─Filter Scan
21         │ └─DataBlockToRow                │ 21             └─Table Scan ScaledR
22         │   └─Batch Scan $v3              │
25         └─[Map] Local Distributed Union   │
26           └─Filter Scan                   │
27             └─Index Scan ScaledRByK       │
```

</details>

<details>
<summary>CTEs with populated statistics on managed (23–24)</summary>

The build side switches from `ScaledS` to `ScaledL`. On the probe side, the second hash join replaces a batched lookup. Omni matched both plans.

```text
Managed v7   24,010 rows scanned             │ Managed v8   13,010 rows scanned
 0 Serialize Result                          │  0 Serialize Result
 1 └─Stream Aggregate                        │  1 └─Stream Aggregate
 2   └─Hash Join                             │  2   └─Hash Join
 3     ├─[Build] BloomFilterBuild            │  3     ├─[Build] BloomFilterBuild
 4     │ └─Distributed Union                 │  4     │ └─Distributed Union
 5     │   └─Local Distributed Union         │  5     │   └─Local Distributed Union
 6     │     └─Table Scan ScaledS            │  6     │     └─Table Scan ScaledL
10     └─[Probe] Distributed Cross Apply     │ 10     └─[Probe] Hash Join
11       ├─[Input] Create Batch              │ 11       ├─[Build] BloomFilterBuild
12       │ └─RowToDataBlock                  │ 12       │ └─Distributed Union
13       │   └─Distributed Union             │ 13       │   └─Local Distributed Union
14       │     └─Local Distributed Union     │ 14       │     └─Table Scan ScaledS
15       │       └─Table Scan ScaledL        │ 18       └─[Probe] Distributed Union
19       └─[Map] Cross Apply                 │ 19         └─Local Distributed Union
20         ├─[Input] KeyRangeAccumulator     │ 20           └─Filter Scan
21         │ └─DataBlockToRow                │ 21             └─Table Scan ScaledR
22         │   └─Batch Scan $v3              │
25         └─[Map] Local Distributed Union   │
26           └─Filter Scan                   │
27             └─Index Scan ScaledRByK       │
```

</details>

## How the plans were compared

Of the 60 baseline PLAN fingerprints, 47 matched across engines. Six of the 13 differences coincided with different scan totals. Four more (9–12) disappeared after consistently renaming generated variables. In the remaining three (17, 18, 20), the update kept the same access path, while `Serialize Result` appeared inside the map of `Distributed Cross Apply` on managed and directly below `Apply Mutations` on Omni. The [plan catalog](evidence/managed-optimizer-replay-20261213/plans.json) preserves both shapes.

Each pair ran PLAN followed by PROFILE with identical SQL, bindings and query options in a multiplexed session. Only PROFILE supplied the effective version, package name and counters. We hashed the deterministic plan protobuf after clearing execution statistics and nonempty query advice. PLAN and PROFILE agreed in 1,078 of 1,080 pairs. Only generated variable names differed in the two exceptions, the reverse pass of managed settings 11 and 12 under C. The [run record](evidence/managed-optimizer-replay-20261213/receipt.json) retains package names, execution order, fingerprints, and exceptions.

The fresh r6.1 run matched all 60 earlier Omni scan totals and all 38 available normalized plan fingerprints on the baseline packages. The earlier tests used separate fixtures. This run combined them in one database per engine. See the [access tests](omni-optimizer-access-20261213.md), [expression and prefix tests](omni-optimizer-controls-20261212.md#replay-the-expression-and-prefix-tests) and [LTS joins](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) for the original comparisons.

## Replay the comparison

1. Start with a fresh GoogleSQL database each for managed and r6.1, loading [xmix, xlab and xclosegroup](evidence/omni-optimizer-access-20261213/fixture.json) and the [expression fixture](evidence/omni-optimizer-controls-20261212/expression.json) together. Apply only the 38 `CREATE` statements, then run `ANALYZE` on the empty tables for E. At each analysis, identify the new `analyze_*` name in `INFORMATION_SCHEMA.SPANNER_STATISTICS` and set `allow_gc=false` on it. Labels identify database-local packages. Their contents may differ between engines.
2. Load `Needles` and the low-cardinality `Items` rows in both schemas. Seed `wanted` and the first ten names in each name table. For the six grouped tables, grow each of 256 groups in stages using `(10, 0)`, `(10, 1)`, `(10, 128)`, `(10, 255)`, `(11, 0)`, and `(32, 0)` (rows per group and how many leading groups have one extra row), running `ANALYZE` at each stage. At the final stage, complete all remaining loads and update `A` and `B` in both `Items` tables before generating package A. Commit at most 1,600 rows per batch, or 1,500 for the three name tables.
3. Run the SQL and typed bindings in the [workload](evidence/managed-optimizer-replay-20261213/workload.json), passing `optimizer_version` and `optimizer_statistics_package` in `ExecuteSql` query options for both PLAN and PROFILE. Use E only for settings 21–22 and A for the rest, including the wide groups. Execute settings 1–60 forward and backward. Verify the package name and effective version in each PROFILE response. Compare ordered pages in order and all other results as multisets.
4. Use a strong single-use read for `SELECT`. Run each `UPDATE` call in its own read-write transaction with sequence number 1 and roll it back. After each DML pair, verify `COUNT(*)=12000` and `SUM(V)=0` in `BigT`. We verified all 246,721 rows across 26 tables before and after the run on managed and r6.1. All 112 DML transactions on each of these engines rolled back.
5. Run `ANALYZE` again on unchanged data for B, and alternate A/B forward and B/A backward within each setting. Generate C and D the same way, then repeat settings 1–24 with A/C/D/B forward and B/D/C/A backward while keeping E once per direction for 21–22 in every pass. This yields 536 PLAN and PROFILE pairs per engine (120 + 236 + 180). On Omni 2026.r4-lts.3, load only the three `Scaled` tables (13,010 rows), run `ANALYZE`, and replay settings 29–32 in both directions for eight more pairs.

We ran the comparison on 2026-12-13 in `regional-asia-northeast1` and on single-server Omni for `linux/arm64`. We deleted the dedicated managed database, verified `NOT_FOUND` and removed both local Omni containers. This comparison measures these plans and scan counters on the stated fixtures and does not establish general version guarantees.
