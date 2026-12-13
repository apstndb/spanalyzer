---
type: Research Note
title: When does a hash join read Probe again?
description: Managed Spanner and two Spanner Omni builds agreed on hash join counters in 140 paired runs. At two LIMIT boundaries, one more match triggered another Probe scan.
tags: [optimizer, hash-join, query-plan, profile, managed-spanner, spanner-omni, googlesql]
status: draft
sources:
  - id: comparison
    resource: evidence/managed-hash-join-20261213/comparison.csv
    title: Paired PROFILE results, plan keys, execution counts, disk usage and rows scanned
  - id: workload
    resource: evidence/managed-hash-join-20261213/workload.json
    title: DDL, seed, SQL substitutions and request settings
  - id: receipt
    resource: evidence/managed-hash-join-20261213/receipt.json
    title: Runtime identities, statistics packages, normalized plan hashes and node timings
  - id: columns
    resource: evidence/managed-hash-join-20261213/columns.yaml
    title: Reusable per-node columns for rendertree
  - id: modes
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#hash_join_execution
    title: Hash Join Execution in GoogleSQL for Spanner
  - id: v4
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-4
    title: Spanner query optimizer version 4
---

# When does a hash join read Probe again?

On 2026-12-13, managed Spanner and Spanner Omni agreed on results, effective optimizer versions, normalized plans, scan counts, extra build passes, Probe executions, disk usage and spooled row counts in **140 paired GoogleSQL runs** over the same 20,000 rows. There were 86 distinct combinations of SQL and optimizer version. Of the 140 pairs, 108 used Omni 2026.r6.1 and 32 used 2026.r4-lts.3.

The [comparison](evidence/managed-hash-join-20261213/comparison.csv) gives one row per setting. The four series columns count matched pairs in each Omni series. The `n` column gives the repeat count in `REPEAT(Pad,n)`. Each shared value was checked on both engines. A separate v3 control rejected `ONE_PASS` during PLAN on managed Spanner and LTS with `INVALID_ARGUMENT`. At v3 with 12 repeats, the default and explicit `MULTI_PASS` both scanned 60,000 rows. At v4, both engines also accepted `ONE_PASS`, which scanned 40,000.

## What the plan can tell you

Changing only the execution hint left the normalized PLAN unchanged within each of the 29 groups defined by optimizer version, repeat count and query shape. The difference appeared in PROFILE.

Every Hash Join ran once. Its immediate `Probe` child ran **one more time than the reported extra build pass count**. The Probe scan ran as many times as that child. The Build child and its scan each ran once even when the join reported three extra passes. These counts describe a single join execution. The experiment did not cover a join that itself runs multiple times.

Follow the `Build` and `Probe` child links. The two columns below show the same v9 plan with `REPEAT(Pad,24)` in both join keys, with read counts taken from the two Scan nodes. Each cell is shared by managed Spanner and r6.1. The [PROFILE examples m008 and m009](evidence/managed-hash-join-20261213/receipt.json) include the execution counts for intermediate nodes 4 and 10.

```text
Node                                           MULTI_PASS           ONE_PASS
 2 Hash Join                                   1 run, 2 extra       1 run, 0 extra
   +-- 3 Build  Distributed Union              1 run                1 run
   |   +-- 4 Local Distributed Union           1 run                1 run
   |       +-- 5 Table Scan on Probes          20,000 rows          20,000 rows
   +-- 9 Probe  Distributed Union              3 runs               1 run
       +-- 10 Local Distributed Union          3 runs               1 run
           +-- 11 Table Scan on Probes         60,000 rows          20,000 rows
```

## Wider keys and disk usage

With v9 and no limit on the full table, all three modes returned 19,999 matches. Each repeat adds 512 ASCII bytes to the padded part of each computed key. The default omits only `HASH_JOIN_EXECUTION` and matched explicit `MULTI_PASS` on every shared setting. The middle columns show both of those modes. `ONE_PASS` always scanned 40,000 rows here. The last column shows its `Disk Usage (KBytes)` total. The Hash Join reports `KiB` in the counter’s `unit` field.

| Repeats | Extra passes, default or multi | Probe runs | Total rows scanned | One-pass disk (KiB) |
| ---: | ---: | ---: | ---: | ---: |
| 8–11 | 0 | 1 | 40,000 | 0 |
| 12 | 1 | 2 | 60,000 | 241,111.1 |
| 24 | 2 | 3 | 80,000 | 481,111.1 |
| 32 | 2 | 3 | 80,000 | 641,111.1 |
| 36 | 3 | 4 | 100,000 | 721,111.1 |

Managed Spanner covered every row in this table. Both Omni releases covered 8, 12 and 24 repeats. Only r6.1 covered 9–11 and 32, and only LTS covered 36.

Per side of the comparison, all 46 `ONE_PASS` runs reported zero extra passes and one Probe execution. Ten reported both disk usage and `Rows Spooled` as zero. The other 36 reported positive disk usage and 59,999 rows spooled. Both fields were absent in all 94 default and explicit multi-pass runs. We also saw `Disk Write Latency (msecs)` only with `ONE_PASS`.

A missing field differs from a reported zero. For eight repeats, both strategies had zero extra passes. Only `ONE_PASS` reported disk usage of zero. The counters distinguished their behavior in this sample, but they cannot recover the original SQL hint text.

With 24 repeats, restricting the build to `a.Id < 1000` gave 999 matches and 21,000 rows scanned in every mode. Switching to `BUILD_RIGHT` on the unrestricted query preserved the 80,000 versus 40,000 split on managed Spanner and LTS.

## Where LIMIT changes the work

At v9 and 24 repeats, one extra match triggered a new Probe scan at **9,546 → 9,547** and again at **19,091 → 19,092**. The table shows the default and explicit multi-pass counts. We checked the second boundary one row at a time from 19,089 through 19,093 on managed Spanner and r6.1.

| LIMIT | Extra passes | Probe runs | Build rows | Probe rows | Total rows scanned |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 0 | 1 | 9,548 | 1 | 9,549 |
| 9,546 | 0 | 1 | 9,548 | 9,546 | 19,094 |
| 9,547 | 1 | 2 | 19,093 | 29,547 | 48,640 |
| 19,091 | 1 | 2 | 19,093 | 39,091 | 58,184 |
| 19,092 | 2 | 3 | 20,000 | 59,092 | 79,092 |
| 19,999 | 2 | 3 | 20,000 | 59,999 | 79,999 |
| None | 2 | 3 | 20,000 | 60,000 | 80,000 |

For the sampled limits in these two modes, Probe rows equaled `20,000 × extra passes + LIMIT`. This fits a final scan that stops early. At `LIMIT 19999` the result and number of Probe executions matched the unlimited query, but the unlimited scan read one more row.

Every limited `ONE_PASS` query scanned 40,000 rows and reported 481,111.1 KiB, including `LIMIT 1`. The thresholds depend on this data, key expression and execution environment. The query has no `ORDER BY` and compares only `COUNT(*)` results.

## Does one Probe run make the join faster?

[Optimizer v4](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-4) suggests checking both child executions and latency when considering [one-pass execution](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#hash_join_execution). In the first unrestricted v9 pair at 24 repeats, the Probe child took less time with `ONE_PASS`, while the join took longer.

| Runtime | Probe, multi → one | Hash Join, multi → one |
| --- | ---: | ---: |
| Managed | 113.73 → 20.76 ms | 529.17 ms → 6.13 s |
| Omni r6.1 | 25.72 → 14.35 ms | 443.85 ms → 2.67 s |

These are node totals from one pair per engine (m008 and m009). They do not establish a speed ranking or a memory limit.

## Reproduce the comparison

We used a dedicated GoogleSQL database in `asia-northeast1` and fresh single-server Omni instances. We deleted the managed database after measurement and confirmed `NotFound`.

Use the [workload](evidence/managed-hash-join-20261213/workload.json) to create and load `Probes`, verify the seed, and run `ANALYZE`. Pin the new `analyze_*` package and set both `optimizer_statistics_package` and `optimizer_version` in QueryOptions on each PLAN and PROFILE request, verifying both returned values in PROFILE. The [receipt](evidence/managed-hash-join-20261213/receipt.json) lists the observed packages, image identities, plan fingerprints, and example timings.

```sql
SELECT COUNT(*) FROM (
  SELECT a.Id
  FROM Probes a
  JOIN@{JOIN_METHOD=HASH_JOIN,HASH_JOIN_BUILD_SIDE=BUILD_LEFT,HASH_JOIN_EXECUTION=MULTI_PASS} Probes b
  ON CONCAT(CAST(a.Id AS STRING),':',REPEAT(a.Pad,24))=CONCAT(CAST(b.Id+1 AS STRING),':',REPEAT(b.Pad,24))
  LIMIT 9547
)
```

Change the limit to 9546, 19091, or 19092, and switch the mode to `ONE_PASS` or remove only `,HASH_JOIN_EXECUTION=MULTI_PASS`. For the unrestricted control, run `SELECT COUNT(*)` directly over the join. Compare each child's `execution_summary.num_executions`, each scan's `scanned_rows.total`, and the join's `HashJoin Extra Build Passes`, disk and spool totals. See [optimizer history items 4.2–4.2b](optimizer-version-history.md#v4) for the earlier observations.

## Display the counters on the tree

Save the PROFILE QueryPlan as `profile.json`. From the repository root, use the [column definitions](evidence/managed-hash-join-20261213/columns.yaml) with [rendertree v0.3.4](https://github.com/apstndb/spannerplan/releases/tag/v0.3.4).

```sh
go run github.com/apstndb/spannerplan/cmd/rendertree@v0.3.4 \
  --mode PROFILE --print none \
  --custom-file knowledge/research/runtime-verification/evidence/managed-hash-join-20261213/columns.yaml \
  < profile.json
```
