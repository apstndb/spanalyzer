---
type: Research Note
title: Spanner query optimizer versions and observed behavior
description: Each entry in Google's v1–v9 optimizer history links to a version comparison, a counterexample or a specific measurement still missing. Includes short tree comparisons and replayable PLAN and PROFILE captures for all eight adjacent version pairs.
tags: [optimizer, query-plan, profile, statistics, spanner-omni, managed-spanner, googlesql, postgresql]
status: draft
sources:
  - id: history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions
    title: Spanner query optimizer versions, Google Cloud, checked 2026-12-13 JST
  - id: snapshot
    resource: https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md
    title: Version history and examples in the 2026-12-12 documentation snapshot
  - id: catalog
    resource: evidence/omni-statistics-lifecycle-20261212/packages.json
    title: Supported versions, release dates and default flags
  - id: joins
    resource: evidence/optimizer-version-history-20261213/lts-joins.json
    title: LTS join hints and the Albums query with input data and results
  - id: hash-children
    resource: evidence/optimizer-version-history-20261213/hash-children.csv
    title: Hash Join and immediate Probe child execution counts and latencies on Omni r6.1
  - id: v1-plan-fields
    resource: evidence/optimizer-version-history-20261213/v1-plan-fields.csv
    title: v1 relational operators, seek predicates, limits and serialized expressions on LTS and r6.1
  - id: trees
    resource: evidence/optimizer-version-history-20261213/trees/replay.py
    title: Replay saved PLAN and PROFILE trees for adjacent versions
  - id: hint-comparisons
    resource: evidence/optimizer-hints-20261214/physical.csv
    title: Per-entry hint controls on managed Spanner and Spanner Omni, December 14, 2026 JST
---

# Spanner query optimizer versions and observed behavior

Trace an entry in [Google Cloud’s Spanner query optimizer versions](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) to measured query behavior. Date links open the official sections. The item numbers link to each original passage and any examples in a [fixed copy](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md). Follow the observation links for SQL, test conditions, and measurements. Only text in quotation marks is a direct excerpt.

## Which version ran?

| Version | History date | Catalog `RELEASE_DATE` | Start here |
| --- | --- | --- | --- |
| [v9](#v9) | [2026-07-21](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-9) | 2026-04-09 | Generated keys and named schemas |
| [v8](#v8) | [2024-10-28](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-8) | 2024-09-23 | CTEs and join order |
| [v7](#v7) | [2024-05-22](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-7) | 2024-05-03 | Partial keys and hash joins |
| [v6](#v6) | [2023-09-11](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-6) | 2023-09-05 | Full outer joins and DML |
| [v5](#v5) | [2022-07-15](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-5) | 2022-07-15 | Join order and statistics |
| [v4](#v4) | [2022-03-01](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-4) | 2022-03-01 | Index access and hash spills |
| [v3](#v3) | [2021-08-01](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-3) | 2021-08-01 | Join hints and early computation |
| [v2](#v2) | [2020-03-01](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-2) | 2020-03-01 | Prefix and regex matching |
| [v1](#v1) | [2019-06-18](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-1) | 2019-06-18 | Rules and competing indexes |

The [guide](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L9-L13) listed v8 as the default and v9 as the latest, whereas the [catalogs on managed Spanner and Omni](omni-optimizer-controls-20261212.md#compare-release-dates-with-the-version-catalog) marked v9 as the default in both dialects. For v6–v9, catalog dates preceded article dates by 6, 19, 35, and 103 days. Neither date records when a database switched versions. These snapshots cannot verify the stated 30-day minimum before automatic adoption.

Check the [target database’s version catalog](evidence/omni-statistics-lifecycle-20261212/packages.json) before interpreting a version number.

```sql
SELECT version, release_date, is_default
FROM spanner_sys.supported_optimizer_versions
ORDER BY version
```

- **Check the request path.** With the database set to v4 on Omni r6.1, [omitting the version](omni-optimizer-controls-20261212.md#omitting-a-version-and-requesting-the-default) kept v4 in both dialects. Requesting `default_version` selected v9.
- **Read the response.** With the API option alone, [22 of 60 GoogleSQL requests for v5](omni-optimizer-controls-20261212.md#separate-the-v5-request-from-the-v5-scan) reported v4 on each engine (managed Spanner and Omni). With a v5 statement hint, all 60 reported v5 on each engine. All 60 Omni PostgreSQL cases reported v5 even without the hint. Query structure is one possible factor. [Some common table expressions (CTEs) coincided with v4](omni-optimizer-access-20261213.md#when-a-cte-coincided-with-v4). Others kept the requested version, and a `UNION ALL` without a CTE also reported v4.
- **Keep the data and SQL fixed.** Pin the statistics package by name and record both `optimizer_version` and `optimizer_statistics_package` from PROFILE. Check the result, plan, per-scan work, and timing separately, because [identical normalized plans](omni-optimizer-access-20261213.md#the-same-plan-read-different-numbers-of-rows) can read different numbers of rows.

## How to read the comparisons

Unless marked otherwise, observations come from GoogleSQL on single-server Spanner Omni `2026.r6.1` on December 12–13, 2026 JST. **LTS** denotes Omni `2026.r4-lts.3`, and **both dialects** means GoogleSQL and PostgreSQL on Omni. Managed results are labeled explicitly.

The numbers follow the 37 entries in document order. Letters mark the six nested points. Each arrow compares the preceding version with the heading version unless the row specifies another comparison. Counts report PROFILE `rows_scanned` across the statement unless labeled as index entries, branch reads, seeks, or another unit. A different plan can support several explanations, and scan counts alone cannot establish a speedup.

See the [managed Spanner replay](managed-optimizer-replay-20261213.md) for 48 settings across eight entries and 12 additional controls. It compares effective versions, plan shapes and scan counts on the same GoogleSQL data.

## Read the changes in the trees

The [December 14 hint comparison](optimizer-hints-20261214.md#which-history-entries-did-the-hints-test) links 210 cases to 15 individual entries, with 168 additional controls. The [hint controls](optimizer-hints-20261214.md#which-choices-can-a-hint-fix) distinguish choices an older version could make from benefits that needed a newer version or a rewrite in these tests. For [7.2](#v7), `SEEKABLE_KEY_SIZE=2` at v6 matched the v7 plan and 22 reads under S1. For [9.7](#v9), `GROUPBY_SCAN_OPTIMIZATION=FALSE` at v9 restored 800 reads even though the original PLAN already matched v8.

For [6.3](#v6), [testing the index advice](query-advice-index-replacement-20261214.md) compares forcing the original index with storing another column and measuring the extra mutations.

The [service differences](optimizer-hints-20261214.md#where-the-services-diverged) cover index choice (5.1), the filtered full outer join (6.1 and 7.3), DML (6.3) and index union (9.6). From [the replay directory](evidence/optimizer-hints-20261214/replay.py), run `python3 replay.py --history 9.6` for the SQL, options and both observations. See [12 hint comparisons](evidence/optimizer-hints-20261214/trees.txt) and [seven cross-service PROFILE pairs](evidence/optimizer-hints-20261214/cross-service.txt) for the individual operators.

In the three managed Spanner examples below, each pair used the same GoogleSQL, bindings and statistics package and returned the same multiset of rows. Compare the operators in PLAN with their counters in PROFILE.

- Node IDs are local to each tree. `...` skips intermediate operators.
- `Read` shows the scan's `scanned_rows` counter. `Deleted` shows `deleted_rows` separately. `Seek` is the reported Seek Count.
- In a shared tree, a single value applies to both versions. `absent` marks a missing counter or metadata value. The first two trees come from `--diff --counters Read,Seek`. The v9 excerpt uses `--diff --counters Read,Deleted` and omits intermediate operators and predicates.

**Seek Count changed** ([3.4](#v3)). For `SELECT a,b FROM GroupSlim GROUP BY a,b`, the PLAN nodes were identical. PROFILE showed 512 fewer seeks at v3 for the same 512 rows scanned.

```text
v2 -> v3 | managed A | PROFILE | analyze_20261213_03_50_30UTC
Rows scanned 512 -> 512 | result rows 512
... #5 Table Scan on GroupSlim  Read 512  Seek 1,153 -> 641
```

**The predicate moved** ([7.2](#v7)). This query forced `ChoiceByA` and filtered only on the trailing key under [package S1](ndv-index-choice-20261212.md#where-the-boundary-changes), which described two distinct leading-key values. Node 0 kept the same Split Range at both versions. The leaf scan gained the range as a Seek Condition at v7.

```text
v6 -> v7 | managed S1 | PROFILE | analyze_20261211_23_28_34UTC
Rows scanned 10,011 -> 22 | result rows 11
... #1 Distributed Cross Apply
|-- #2 [Input] Create Batch
|   `-- ... #5 Filter Scan  k 0 -> 2
|       - Residual Condition  BETWEEN($Id, 5000, 5010)
|       `-- #6 Index Scan on ChoiceByA  full true -> absent  Read 10,000 -> 11  Seek absent -> 2,001
|           + Seek Condition  BETWEEN($Id, 5000, 5010)
`-- #14 [Map] Serialize Result
    `-- #15 Cross Apply
        |-- #16 [Input] KeyRangeAccumulator
        |   `-- ... #18 Batch Scan on $v2
        `-- #21 [Map] Local Distributed Union
            `-- ... #23 Table Scan on Choice  Read 11
```

`k` is Filter Scan's `seekable_key_size` metadata. The index scan reported `Full scan` only at v6. At v7, total reads dropped from 10,011 to 22 (11 index entries plus 11 table rows). With S2, which described 1,000 distinct leading values, both versions read 10,011.

**An index union replaced the table scan** ([9.6](#v9)). With `(A=0 OR B=2) AND Id>=@lo`, `lo=0`, and `ORDER BY Id LIMIT 10`, both versions returned the same ten IDs. The v9 index scans read 40 entries in total and reported 9,980 deleted rows separately. In the [Omni 2026.r6.1](managed-optimizer-replay-20261213.md#where-the-scans-diverged) control, both versions scanned 4,858 table rows.

```text
v8
... #5 Filter Scan  k 1
`-- #6 Table Scan on Sales.Items  method Row  Read 4,858  Deleted 0

v9
... #3 Union All
|-- #4 Union Input
|   `-- ... #7 Filter Scan  k 2
|       `-- #8 Index Scan on Sales.ItemsByA  method Row  Read 20  Deleted 4,980
`-- #26 Union Input
    `-- ... #29 Filter Scan  k 2
        `-- #30 Index Scan on Sales.ItemsByB  method Row  Read 20  Deleted 5,000
```

See [Replay the saved plans](#replay-the-saved-plans) for full trees, predicates, and per-node counters.

## v9

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [9.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L21) Distributed Apply and “required columns” | [Wide distributed join](omni-optimizer-joins-20261212.md#which-fields-reach-the-map-side-at-v9), both dialects. The Map batch shrank from five fields to `g` and `__row_id`, and Apply restored four fields. Both versions read 128 rows. | Using `pad` in the join put it back in the batch. No cross-server byte count was measured. |
| [9.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L23-L43) Matching expressions to indexed columns | [Stored generated column](omni-optimizer-controls-20261212.md#matching-expressions-to-indexes-at-v9), both dialects. With full statistics, the `LOWER(firstname)` range with `LIMIT 10` read 10,000 → 10 rows and the join read 40,000 → 5. | The direct expression index already served the range at v1. The change appeared when the query had to match the expression to the generated column. [Managed GoogleSQL](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) matched the stored expression cases. |
| [9.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L45) Batching and sorting interleaved lookups | [Ordered back join on `LeafK`](omni-optimizer-patterns-20261213.md#what-limit-changes-in-a-back-join) with `LIMIT 3`. Cross Apply became Distributed Cross Apply with `Create Batch`. Both read 6 rows. | The batch is visible. Storage key order and time saved remain unknown. |
| [9.4](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L47) More accurate “cardinality estimation” | [Nine statistics builds on unchanged data](omni-optimizer-access-20261213.md#did-the-difference-recur-on-a-fresh-instance) gave the same split at v8 and v9. Five read 743 rows and four read 13,617 for the same 16 results. | This tests sensitivity to statistics. The records lack the row estimates needed to measure prediction error. |
| [9.5](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L49) Apply choice without `LIMIT` | [`LeafK` without `LIMIT`](omni-optimizer-patterns-20261213.md#what-limit-changes-in-a-back-join) changed from `Cross Apply` to `Distributed Cross Apply` at [480 reads](evidence/omni-optimizer-patterns-20261213/limits.csv) in both versions. At v9, literal limits 1 and 2 kept `Cross Apply`. A limit of 3 selected the distributed operator. | The same case exercises interleaving. It does not isolate the heuristic involving a Distributed Union on the Map side. |
| [9.6](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L51) Index unions “more aggressively” | [First ten IDs on `Sales.Items`](omni-optimizer-access-20261213.md#what-changed-between-adjacent-versions) read 4,858 → 40 with `Id>=0` (20 from each index), whereas `Id>=@lo` bound to zero read 4,858 at both versions. | The schema also matters. All [954 earlier pairs](omni-optimizer-controls-20261212.md#when-does-an-index-union-read-fewer-rows) matched in plan and reads. [Managed](managed-optimizer-replay-20261213.md#does-the-choice-survive-another-analyze) read 40 at v9 with both `Id>=0` and `Id>=@lo` across four packages. |
| [9.7](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L53) Function bounds in grouped scans | [`MIN(C)` with `C>=ABS(@neg)`](omni-optimizer-joins-20261212.md#separate-the-grouping-key-from-the-minimum) read 800 → 10. A function on the grouping key `P` with `C>=20` read 10 at both versions. | [A second fixture](omni-optimizer-access-20261213.md#other-controls-that-changed-the-comparison) gave 7,936 → 256 with 577 seeks at both. Making the final key nullable removed the reduction. [Managed](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) matched the second fixture. |
| [9.8](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L55) Costing in named schemas | [`sales.choice` after restart](omni-optimizer-controls-20261212.md#index-selection-across-named-schemas-at-v9), both dialects. v8 read 10 index entries with every package, whereas v9 read 10 or 5,000 depending on the package. | The default schema already varied at v8. The test does not establish that a restart is necessary. |

## v8

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [8.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L59) “WITH” and plan cost | [Two CTEs in a three-table join](omni-optimizer-access-20261213.md#other-controls-that-changed-the-comparison). Empty-table statistics gave 13,010 → 24,010, whereas full-table statistics reversed the change to 24,010 → 13,010. | The data stayed fixed. Inlining both CTEs with full statistics gave 13,120 → 140. [Managed](managed-optimizer-replay-20261213.md#where-the-scans-diverged) read 24,010 at both versions with empty-table statistics. |
| [8.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L61) Distributed Apply and index lookups | [Forced batched lookup](omni-optimizer-access-20261213.md#did-the-difference-recur-on-a-fresh-instance) with `LIMIT 16`. All nine packages gave 13,617 reads at v7, whereas at v8 five fell to 743 and four stayed at 13,617. | Same ordered result. The normalized v8 plan matched across packages. |
| [8.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L63) Join “reordering” | [LTS three-table join](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) with the analyzed package. The driving table changed from 1,000 rows to 10 rows, and reads fell from 13,120 to 140. | Both plans used Distributed Cross Apply. [Managed](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) matched 13,120 → 140. |
| [8.4](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L65) Faster large `IN` lists | [Two timing runs](omni-large-in-20261212.md#compare-versions-on-the-same-statement) covered 16 cases with 8 to 8,192 values, literals and bound arrays, on a key and a non-key. | No repeatable v8 speedup with cached plans. [First requests](omni-large-in-20261212.md#separate-plan-creation-from-execution) were sensitive to literal order. |
| [8.5](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L67) `GROUP BY` performance | [`MIN(C)` on `ByPK(P,K,C)`](omni-optimizer-joins-20261212.md#count-groups-and-intermediate-keys) with scan grouping forced. Both read 1,000 entries, while seeks rose from 1 to 2,021. | With the index fixed and the grouping hint omitted, v8 used one seek. No speedup follows from this comparison. |
| [8.6](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L69) `LIMIT`, foreign keys and index choice | The [ordered `limit12` join](evidence/omni-optimizer-access-20261213/fixture.json) in the [scan results](evidence/omni-optimizer-access-20261213/boundaries.csv) read 12,013 → 113. In the [enforced foreign key (FK) case](omni-optimizer-access-20261213.md#what-changed-between-adjacent-versions), the parent scan disappeared while reads rose from 2,000 to 12,000. Without the FK both read 2,000. | [Index choice](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately) varied within v8. Small and full packages gave 14,401 and 61 reads respectively. This does not isolate a v8 index rule. [Managed](managed-optimizer-replay-20261213.md#where-the-scans-diverged) read 13 at both versions for `LIMIT 12`. |

## v7

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [7.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L73) Costing index unions | [Unforced alternatives](omni-optimizer-controls-20261212.md#when-does-an-index-union-read-fewer-rows). In 18 of 24 pairs a table scan became an index union. | Six pairs kept the table scan. Forcing a union would bypass the choice being tested. |
| [7.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L75) “seek versus scan” with missing key predicates | [Trailing `Id` range](ndv-index-choice-20261212.md#where-the-boundary-changes) on managed Spanner, LTS and r6.1. With two distinct leading values in the statistics, index entries fell from 10,000 to 11, while the opposite package kept 10,000. | Every plan also read 11 base rows. The hint fixed the index but left the seek strategy to the optimizer. |
| [7.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L77) Hash join costing | [Full outer join](omni-optimizer-joins-20261212.md#compare-join-shapes-before-assigning-a-version-boundary) changed from two apply branches to one hash join, 720 → 480. | v4 already used two hash joins and read 960. The [September forced-method comparison](join-type-method-matrix.md#full-outer-optimizer-version-boundary) separately shows how the representation changed. |

## v6

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [6.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L81) Full outer joins, filters and “limit pushing” | [`COALESCE(p.P,o.Q)<4`](omni-optimizer-joins-20261212.md#check-which-side-of-a-full-outer-join-still-reads-rows) gave 244 → 4. Without a predicate, [`LIMIT 3` on a one-to-many join](omni-optimizer-joins-20261212.md#a-limit-on-each-lookup-at-v6) cut lookup reads from 12,000 to 360. | The second query read 40,240 → 28,600 in total. `LIMIT 1 OFFSET 99` read 40,240 at both versions. |
| [6.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L83) Estimates and costs | [LTS FK lookup](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) with the analyzed package read 1,000 → 2, whereas before `ANALYZE` both read 2. | The retained results lack the estimates and costs needed to attribute the change to a particular rule. |
| [6.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L85) Cost-based DML plans | [`update_eq`](omni-optimizer-access-20261213.md#what-changed-between-adjacent-versions) updated 12 rows and rolled back. With a SQL hint keeping v5 effective, reads fell from 12,000 to 24. | The v5 API request alone ran at v4 and read 24. Comparing only the requested versions would hide this change. [Managed](managed-optimizer-replay-20261213.md#where-the-scans-diverged) read 24 even at effective v5. |

## v5

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [5.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L89) Indexes, distribution, sorting and grouping | In the initial [`Choice` self-join](ndv-index-choice-20261212.md) on managed Spanner and both Omni builds, S1 gave 110 → 50,010 and S2 kept 110. At v5 the [sort](omni-optimizer-controls-20261212.md#where-the-sort-runs) moved across Distributed Union by package. [Aggregation](omni-optimizer-patterns-20261213.md#separate-the-aggregate-from-the-index) changed from hash to sort and stream only with the small package, at 512 entries. | After an [Omni restart](ndv-index-choice-20261212.md#same-packages-across-staggered-restarts), v4 with S1 already read 50,010. Sort placement does not quantify data transferred between servers. |
| [5.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L91) Choosing a join algorithm | [`p.P+120=o.Q+0`](omni-optimizer-joins-20261212.md#compare-join-shapes-before-assigning-a-version-boundary) switched from distributed apply to hash, 57,840 → 480. The [LTS merge hint](evidence/optimizer-version-history-20261213/lts-joins.json) produced Merge Join at v5. | The hinted run tests that choice directly. It cannot establish whether an unhinted plan could ever select merge. |
| [5.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L93) Join “commutativity” | [LTS two-table join](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) with the analyzed package. The 10-row table replaced the 12,000-row driver, 12,120 → 130. | Both plans used Distributed Cross Apply. [Small statistics](omni-optimizer-controls-20261212.md#vary-the-statistics-while-keeping-all-12000-rows-on-omni) on r6.1 kept 12,120. [Managed](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) matched 12,120 → 130. |

## v4

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [4.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L97) Secondary access paths | [Non-covering range](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately) with `K<1`. A 24,000-row table scan became 240 index entries and 240 base rows. | The index path read 43,200 rows for `K<90`. |
| [4.1a](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L99) Interleaved joins | [Nine parent-child joins](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately) changed from `ByPK` to `ByK` with small statistics. | Full statistics removed the difference. |
| [4.1b](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L100) Covering lookups | [One parent and `K<60`](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately). Both covered the projection. Each query read one parent and 60 index entries, while index seeks rose from 1 to 121. | Changing between two covering paths does not isolate a preference for coverage. |
| [4.1c](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L101) “outdated” statistics | [`noncover`](omni-optimizer-controls-20261212.md#vary-the-statistics-while-keeping-all-12000-rows-on-omni) ran on 12,000 rows. With statistics from 10 rows it read 12,000 → 2, whereas with full statistics it read 2 at both versions. | The older package also describes a smaller table. The experiment cannot separate the two effects. |
| [4.1d](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L102) Leading keys with missing or small-table statistics | [Leading `K` and `G` equalities](omni-optimizer-controls-20261212.md#non-covering-lookups-stayed-on-v5) on managed GoogleSQL and Omni with small statistics. Each read 12,000 at v3, then 2 and 24 respectively at v4. | The package describes a small table. This comparison does not cover the absence of statistics. |
| [4.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L104-L129) “single pass” hash join | [`ONE_PASS`](omni-optimizer-controls-20261212.md#when-does-a-hash-join-read-the-probe-side-twice) failed at v3 and worked at v4. For `REPEAT(Pad,12)` at v4 and v9 it scanned the probe once and reported 241,111.1 KiB on disk. | The default mode and `MULTI_PASS` scanned the probe twice, 60,000 total rows versus 40,000 with `ONE_PASS`. Smaller payloads needed only one scan in all three modes. |
| [4.2a](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L126) Right child execution count | [At v4 and v9](evidence/optimizer-version-history-20261213/hash-children.csv), the default hash join ran once and its immediate `Probe` child ran twice for repeat counts 12 and 16. | With a repeat count of 8, both nodes ran once. At 12 and 16, `ONE_PASS` also kept the child at one execution. |
| [4.2b](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L127) Right child latency | [At v9 with repeat count 12](evidence/optimizer-version-history-20261213/hash-children.csv), total child latency was 13.94 ms in the default mode and 24.25 ms with `ONE_PASS`. The join reported 231.41 ms and 3.12 s respectively. | One sample per mode cannot define high latency or predict a speedup. Check the child time as well as the number of executions. |
| [4.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L131) Seek key count | [Nine key predicates](omni-optimizer-controls-20261212.md#where-the-sort-runs) showed no change in reported seek width at v3 → v4. | For `K BETWEEN 10 AND 90 AND Id=7012` a later change at v7 reduced seeks from 163 to 1 while reads rose from 1 to 810. |

The [managed and Omni replay of 4.2–4.2b](managed-hash-join-20261213.md) found the same normalized plan across execution modes. With one Hash Join execution, the Probe child ran once plus the extra build pass count. At v9, [two LIMIT boundaries](managed-hash-join-20261213.md#where-limit-changes-the-work) changed the number of scans. [Node timings](managed-hash-join-20261213.md#does-one-probe-run-make-the-join-faster) show why fewer Probe runs alone cannot predict a faster join.

## v3

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [3.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L135-L169) Merge join hint | [LTS `Fact` and `RootT`](evidence/optimizer-version-history-20261213/lts-joins.json) used Merge Join with the join hint at v1 through v5. Every execution counted 100 matches and read 201 rows. | On this binary the join-level hint already worked at v1. This does not date its introduction or test the statement-level spelling. |
| [3.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L171-L189) Push broadcast hash hint | On the [same LTS seed](evidence/optimizer-version-history-20261213/lts-joins.json), PLAN rejected `push_broadcast_hash_join` with `InvalidArgument` at requested v1 and v2, whereas v3 used Push Broadcast Hash Join and read 10,100 rows for 100 matches. | The rejection occurred before PROFILE. There is no effective version for those attempts. |
| [3.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L191) “distributed merge union” | [`ORDER BY V,Id`](omni-optimizer-controls-20261212.md#where-the-sort-runs) moved Sort below Distributed Union at v3 and set `preserve_subquery_order=true`. Both read 10,000 rows. | The raw node name stayed `Distributed Union`. The single-server run cannot show a speedup from merging remote results. |
| [3.4](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L193-L226) Grouping without extrema | [`SELECT a,b … GROUP BY a,b`](omni-optimizer-joins-20261212.md#check-the-v3-grouping-example-with-and-without-a-hint) read 4,000 at both versions. Forcing scan grouping gave 400 at both and 881 → 481 seeks. | [Eleven layouts](omni-optimizer-access-20261213.md#when-grouping-saved-seeks) help explain the seek counts. The counters do not show whether storage fetched `c`. [Managed](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) measured 1,153 → 641 seeks on `GroupSlim`. |
| [3.5](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L228-L250) Ordered limit before Apply | [LTS `Albums` example](evidence/optimizer-version-history-20261213/lts-joins.json). All nine versions had `Sort Limit` on the Apply input. From v2 to v3 the root changed from `Serialize Result` to `Limit`, with 10,020 reads at both versions. | This seed does not show the first use of that input sort. Ten rows tied at the cutoff. Any two distinct members were valid. |
| [3.6](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L252-L269) Moving work across joins | [`Concerts`](omni-optimizer-joins-20261212.md#which-calculations-move-before-the-join-at-v3) passed a count at v3 where v2 had passed ticket prices. Both read 20,000 and ran the aggregate 10,000 times. | This tests the subquery example. A separate effect for struct construction remains open. |

## v2

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [2.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L273) Index choice | [19 queries with two packages](omni-optimizer-controls-20261212.md#what-the-version-history-did-and-did-not-predict) yielded the same normalized plans and scan counts at v1 and v2 in [114 pairs](evidence/omni-optimizer-controls-20261212/runs.json) across two LTS runs and one r6.1 run. | No distinct index-selection boundary in that batch. The predicate cases below use other fixtures. |
| [2.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L274) “REGEXP_CONTAINS” and “LIKE” | [Anchored regex literals](omni-optimizer-patterns-20261213.md#when-the-regular-expression-becomes-a-seek) reduced 16,384 reads to 1 for an exact match and 128 for a prefix. [`LOWER(firstname) LIKE 'a012%'`](omni-optimizer-controls-20261212.md#prefix-matching-at-v2) gave 10,000 → 100. | Binding the patterns or using `AUTO_PARAMETER='ON'` kept the full reads. A [bare regex prefix](omni-optimizer-patterns-20261213.md#why-a-bare-prefix-can-still-scan-the-index) also behaved differently. [Managed](managed-optimizer-replay-20261213.md#which-other-boundaries-reproduced) matched the `LIKE` and `STARTS_WITH` controls. |
| [2.3](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L275) Grouped scan performance | [First five ordered groups](omni-optimizer-controls-20261212.md#what-the-version-history-did-and-did-not-predict) read 73 rows at both versions, with and without the tested parameter expression. | This case did not isolate a v2 gain. The v3 examples measure seeks separately. |

## v1

| History passage | Observation | Scope and counterexamples |
| --- | --- | --- |
| [1.1](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L279) Pushdown and “redundant join” removal | In [batch 1](evidence/omni-optimizer-controls-20261212/fixture.json), `eq` pushed the equality into Scan, `top` placed `LIMIT 3` below the outer union, and `elide` dropped the left join. They [read 1, 3 and 10 rows](evidence/omni-optimizer-controls-20261212/matrix.csv) respectively. | In [`dup`](evidence/optimizer-version-history-20261213/v1-plan-fields.csv), the Scan had one `BETWEEN` for two identical predicates. Both `G+1` outputs remained visible. The plan does not give their evaluation count. |
| [1.2](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md?plain=1#L281) Statistics and index choice | [LTS competing indexes](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history). After selecting the generated package, six equality cases used the index on `A` instead of a table scan. | Where `B` was more selective, the optimizer read 9,010 through `A`. Forcing `B` read 20 for the same result multiset. |

## Replay the saved plans

From the repository root, pass the later version of a pair (`v2` through `v9`) to the [replay script](evidence/optimizer-version-history-20261213/trees/replay.py). The script reads saved captures without connecting to Spanner. It requires Python 3.7 or later and invokes [rendertree v0.3.5](https://github.com/apstndb/spannerplan/releases/tag/v0.3.5) via Go for full trees.

```sh
trees=knowledge/research/runtime-verification/evidence/optimizer-version-history-20261213/trees
python3 "$trees/replay.py" v7 --diff --mode PLAN
python3 "$trees/replay.py" v7 --diff --counters Read,Seek
python3 "$trees/replay.py" v9 --diff --counters Read,Deleted
python3 "$trees/replay.py" v7 --mode PROFILE
python3 "$trees/replay.py" v7 --mode PROFILE --json 2
```

The `--diff` flag runs [optimizer-tree-diff](../../../tools/optimizer-tree-diff/main.go), which uses `plantree.ProcessPlanTree` to compare pairs such as v6 with v7 (`S1`, then `S2`) or v8 with v9 (managed Spanner, then Omni). It compares adjacent versions within each runtime and statistics package. A shared tree requires matching roles, operators, targets and metadata in the same order. The comparison ignores the local `subquery_cluster_node` ID and shows changes to three string attributes inline. These are `seekable_key_size` (`k`), `scan_method` (`method`) and `Full scan` (`full`). Other metadata differences, changed paths, ambiguous siblings and reused nodes produce separate trees, each showing the available attributes.

The diff uses ASCII for tree branches and change markers so terminal width settings do not shift the columns. SQL text and identifiers retain their original characters. In a shared tree, `...` skips unchanged intermediate steps. A minus (`-`) or plus (`+`) marks a removed or added predicate under its operator. A reported zero stays `0`.

`PLAN` omits execution counters. The default `PROFILE` diff shows `Read,Seek,Deleted`. Use `--counters` to select any of these or `Filtered,Rows,Exec,Passes` (filtered rows, output rows, executions, and Hash Join extra build passes).

Omit `--diff` to print the SQL, bindings, and full trees using [custom PROFILE columns](evidence/optimizer-version-history-20261213/trees/columns.yaml). The last command uses `--json N` to extract a single QueryPlan with Python alone. Capture 2 is v7 under S1 in this example.

For offline rendering, point `OPTIMIZER_TREE_DIFF` and `RENDERTREE` to local executables. Build the diff tool from this checkout with `go -C tools build -o /tmp/optimizer-tree-diff ./optimizer-tree-diff`.

| Later version | Saved comparison |
| --- | --- |
| [v2](evidence/optimizer-version-history-20261213/trees/v2.json) | Managed `LIKE` prefix, replay 49–50 |
| [v3](evidence/optimizer-version-history-20261213/trees/v3.json) | Managed `GroupSlim`, replay 51–52 |
| [v4](evidence/optimizer-version-history-20261213/trees/v4.json) | [Omni 2026.r6.1 non-covering range](omni-optimizer-joins-20261212.md#compare-index-selection-and-scan-work-separately) |
| [v5](evidence/optimizer-version-history-20261213/trees/v5.json) | [Managed `Choice` self-join](ndv-index-choice-20261212.md) with S1 |
| [v6](evidence/optimizer-version-history-20261213/trees/v6.json) | Omni 2026.r6.1 rolled-back UPDATE, replay 19–20 (only v5 used a statement hint to keep v5 effective) |
| [v7](evidence/optimizer-version-history-20261213/trees/v7.json) | Managed trailing `Id` range with S1 and S2 |
| [v8](evidence/optimizer-version-history-20261213/trees/v8.json) | Managed three-table join, replay 29–30 |
| [v9](evidence/optimizer-version-history-20261213/trees/v9.json) | Bound `Id>=@lo` on managed Spanner and Omni 2026.r6.1, replay 3–4 |

Replay numbers refer to the [60-setting comparison](evidence/managed-optimizer-replay-20261213/comparison.csv). Each capture records the requested API version and the effective version and package from PROFILE. Each file stores identical PLANs once. Within each capture, PLAN and PROFILE nodes matched after removing `executionStats`. To reconstruct PROFILE, the script replaces per-node statistics and restores any PROFILE-only `queryAdvice`.

In the UPDATE comparison (`replay.py v6`), the v5 and v6 PLANs both reported zero rows and one execution on the root node. Each PROFILE reported 12 rows there. The script sets the rendering mode explicitly because [rendertree’s AUTO mode](https://github.com/apstndb/spannerplan/blob/v0.3.5/queryplan.go#L482-L491) checks the first node for statistics and displays PROFILE columns even for these PLANs.

## Source and scope

For 4.2a and 4.2b, match `batch` and `id` in the [node timings](evidence/optimizer-version-history-20261213/hash-children.csv) to the [scan counts](evidence/omni-optimizer-controls-20261212/hash-join.csv). The [fixture](evidence/omni-optimizer-controls-20261212/union.json) supplies the `wide` package and the SQL template. Column `n` controls `REPEAT`. The right child is the `Distributed Union` directly linked as `Probe`. The totals retain the units from each node.

Google Cloud, [Spanner query optimizer versions](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions), [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). The page showed December 3, 2026 UTC as its last update, and we checked all nine headings and 43 list items against the [December 12 snapshot](https://github.com/apstndb/spanner-docs-mirror/blob/efdf260b1a9e77b8ffdf9ed130ba09b1a70dbcf9/docs/docs.cloud.google.com/spanner/docs/query-optimizer/versions.md) on December 13, 2026 JST. We added the numbering, summaries, test results, and interpretations.

For 1.1, the [selected plan fields](evidence/optimizer-version-history-20261213/v1-plan-fields.csv) matched in PLAN and PROFILE for four batch 1 queries with both packages on [three runs](evidence/omni-optimizer-controls-20261212/runs.json) (two LTS and one r6.1). Each row lists relational nodes in plan order and the scalar outputs of `Serialize Result`.

The [LTS join records](evidence/optimizer-version-history-20261213/lts-joins.json) preserve the seed, SQL, selected package, effective versions, and results of two trials per setting. The [59-query matrix](omni-optimizer-statistics-matrix-20261212.md) uses a separate LTS fixture, and the [September join matrix](join-type-method-matrix.md#evidence-scope) covers managed Spanner and Omni `2026.r2.1-beta`. See [optimizer controls](omni-optimizer-controls-20261212.md#package-adoption-and-remaining-checks) for package adoption and client settings beyond the release history.
