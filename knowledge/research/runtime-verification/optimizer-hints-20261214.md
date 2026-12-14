---
type: Research Note
title: GoogleSQL hints by Spanner optimizer history entry
description: Managed Spanner and Omni comparisons for individual optimizer changes, with effective versions, PLAN trees, scan counts, statistics packages and separate syntax checks.
tags: [optimizer, hints, googlesql, query-plan, profile, managed-spanner, spanner-omni, emulator]
status: draft
sources:
  - id: reference
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#hints
    title: Spanner GoogleSQL hints
  - id: docs
    resource: https://github.com/apstndb/spanner-docs-mirror/tree/3c49d1e424024ed30d14e0c6a797c6668e64476a/docs/docs.cloud.google.com/spanner/docs
    title: Spanner documentation snapshot searched on December 14, 2026 JST
  - id: parser
    resource: https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/parser/googlesql.tm
    title: GoogleSQL 2026.12.2 parser productions and feature checks
  - id: validator
    resource: https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/56463a3621931b99c5a88eb52fb9f60ebe86bc3c/backend/query/query_validator.cc
    title: Cloud Spanner Emulator v1.5.61 query validator
  - id: inventory
    resource: evidence/optimizer-hints-20261214/names.csv
    title: GoogleSQL hint keys by documented position with matched controls
  - id: paired
    resource: evidence/optimizer-hints-20261214/paired.json
    title: Managed and Omni paired SQL, displayed plans, operator counts and outcomes
  - id: history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions
    title: Spanner query optimizer versions checked December 14, 2026 JST
  - id: comparison
    resource: evidence/optimizer-hints-20261214/physical.csv
    title: The 378 managed and Omni pairs keyed by history entry and SQL case
  - id: receipt
    resource: evidence/optimizer-hints-20261214/physical-receipt.json
    title: Fixture hashes, package names, observed settings, repeat counts and cleanup
  - id: bounds
    resource: evidence/query-advice-20261214/advice.json
    title: Forty additional 9.7 controls using wrapped and precomputed bounds on Omni
  - id: local
    resource: evidence/optimizer-hints-20261214/versions.csv
    title: Version, statistics, table access and transaction controls on Omni
  - id: gates
    resource: evidence/optimizer-hints-20261214/context.csv
    title: Gated function syntax on three runtimes and five parser configurations
---

# GoogleSQL hints by Spanner optimizer history entry

At v6, `SEEKABLE_KEY_SIZE=2` matched the v7 plan and its 22 reads for a trailing key range under one statistics package. For a grouped minimum, v8 and v9 had identical PLAN nodes, yet v9 read 10 rows and v8 read 800. These examples from December 14, 2026 JST show why each history entry needs its own comparison.

## Which history entries did the hints test?

The [optimizer history](optimizer-version-history.md) assigns local IDs to individual entries in the [version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions). Compare each query across adjacent versions, then change a hint at a fixed version and statistics package. Arrows show PROFILE `rows_scanned` unless labeled otherwise. Each match concerns one observable effect on this input. Several optimizer changes may contribute to the same plan.

We ran [378 cases](evidence/optimizer-hints-20261214/physical.csv) on Spanner Omni 2026.r6.1, then replayed them on managed Spanner. They cover 351 distinct requests. Of the 378, **210 relate to 15 history entries** and 168 test other hints or controls. Both services used the same 112,028 rows. Each built S1 with 2 distinct `Choice.A` values and 1,000 `Choice.B` values. S2 reversed those counts. All queries ran on the final data.

Both services completed 340 cases. Effective versions, column metadata, result multisets and applicable affected-row counts agreed throughout, as did row order on the 34 ordered checks. Both rejected the same 38 at PLAN with `INVALID_ARGUMENT`, leaving no PROFILE counters. For five `SEEKABLE_KEY_SIZE` rejections, Omni returned an empty message and managed Spanner a generic one.

| Comparison on the 340 successes | Matches | Where they differ |
| --- | ---: | --- |
| Ordered PLAN nodes without execution statistics | 279 | Of 61 differences, 21 involved only the internal name `$v1` versus `$v2`. One used literals on Omni and parameters on managed Spanner. |
| Operator tree including scan targets | 301 | 18 of the 39 different trees still read the same number of rows. |
| Query-level rows scanned | 319 | All 21 differences had different trees. The 21 cases cover 18 distinct requests. |

### Which choices can a hint fix?

Pin the decision you need, then verify both the chosen operator and the work it performs. A hint can fix an index choice or a join method while the cost-based optimizer still picks the rest of the plan.

- **The earlier version could already make the choice.** For 4.1, 5.2, and the S1 case of 7.2, hints in either direction matched both the other version's PLAN nodes and its scan count. In 9.6, forcing the union matched the v9 literal query's tree and 40 reads, with different scalar details.
- **The earlier version could not produce the observed behavior with the tested hints.** For 3.2, v2 rejected the broadcast join hint. For 3.3, v3 could revert to the v2 plan, while enabling distributed merge at v2 did not produce the v3 plan. Neither test establishes a speedup.
- **The original expression benefited from the upgrade.** For 9.7, forcing the base table, a seek width of 2, and scan-based grouping together still left v8 at 800 reads for `C>=ABS(@x)` with `@x=20`, while v9 read 10 with the expression intact. In a [separate Omni control](evidence/query-advice-20261214/advice.json), binding the precomputed absolute value to `C>=@x` also took v8 to 10. With `@x=-20`, v8 again read 800 versus 10. For inputs 0, 99 and 100 the v8 pairs were 1,000 versus 10, 10 versus 10 and 0 versus 0. Both forms returned the same rows for each input. Bind the absolute value in the rewrite and preserve overflow behavior for other inputs.
- **A hint can leave other decisions open.** For 5.1, forcing the same index on one alias still allowed the driving side to change. For 8.3, forcing the written order at statement scope read 24,120 rows, while reordering the SQL itself at v7 reached 140. In both cases, the SQL text and the rest of the plan matter.

For [6.3](optimizer-version-history.md#v6), compare the [existing index, the recommended DDL and the write cost](query-advice-index-replacement-20261214.md). The optimizer could already use the index at v5. Storing another column changed which reads it could avoid and which writes had to maintain it.

### Common observations

| History item | Baseline in both services | What the control shows |
| --- | --- | --- |
| [2.2](optimizer-version-history.md#v2) LIKE | v1 to v2 with `AUTO_PARAMETER='OFF'`, `LIKE 'p1%4'` fell from 4,096 to 640. | Setting `ON` at v2 restored 4,096 with different PLAN nodes from v1 `OFF`. Adding `STARTS_WITH` in SQL reached 640 even at v1. |
| [3.1 and 3.2](optimizer-version-history.md#v3) join methods | `MERGE_JOIN` worked at v2 and v3 with 131 reads. | PLAN rejected `PUSH_BROADCAST_HASH_JOIN` at requested v2. At v3 it ran with 12,010 reads, showing an acceptance boundary only for the latter hint. |
| [3.3](optimizer-version-history.md#v3) distributed merge | At v2, `Sort Limit` sat below `Serialize Result`. At v3, `Limit` sat above `Distributed Union`. Both read 12,000. | `ALLOW_DISTRIBUTED_MERGE=FALSE` at v3 restored the v2 nodes, while `TRUE` at v2 left the v2 nodes unchanged. |
| [3.4](optimizer-version-history.md#v3) grouping without extrema | v2 to v3 kept the PLAN and 512 reads, while Seek Count fell from 1,153 to 641. | `GROUPBY_SCAN_OPTIMIZATION=FALSE` read 16,384 at both versions on both services. Seek counts alone cannot show which extra columns were loaded. |
| [4.1](optimizer-version-history.md#v4) secondary indexes | v3 to v4 replaced a 24,000-row scan with 240 `ByK` entries and 240 base rows. | `FORCE_INDEX=ByK` at v3 and `FORCE_INDEX=_BASE_TABLE` at v4 each matched the opposite PLAN and scan count. |
| [5.2](optimizer-version-history.md#v5) join algorithm | v4 to v5 changed the `Parents` expression join from Apply to Hash, 57,840 → 480. | Hash at v4 and Apply or Loop at v5 matched the opposite PLAN and scan count. |
| [7.2](optimizer-version-history.md#v7) seek or scan | Under S1, the trailing `Id` range on the forced `ChoiceByA` index fell from 10,011 reads at v6 to 22 at v7. Under S2 both read 10,011 without a width hint. | `SEEKABLE_KEY_SIZE=2` at v6 and `0` at v7 matched the opposite PLAN and count under S1. The short scan read 11 index entries and 11 base rows and reported 2,001 index seeks. Size 2 also gave 22 reads under S2. |
| [8.3](optimizer-version-history.md#v8) join reordering | v7 to v8 changed the driving table from `ScaledR` to `ScaledS`, 13,120 → 140. | At statement scope, `FORCE_JOIN_ORDER=FALSE` at v8 restored the v7 plan, and `TRUE` read 24,120. The three counts repeated at v9. |
| [9.7](optimizer-version-history.md#v9) grouped scan with a function bound | For `MIN(C)` with `C>=ABS(@x)` and `@x=20`, v8 to v9 cut reads from 800 to 10. The PLAN and 21 seeks stayed the same. | At v9 `GROUPBY_SCAN_OPTIMIZATION=FALSE` restored 800, while enabling it at v8 still read 800. |

### Where the services diverged

| History item | Managed Spanner | Omni 2026.r6.1 | Control |
| --- | --- | --- | --- |
| [5.1](optimizer-version-history.md#v5) index choice | Under S1, the `Choice` self-join used `ChoiceByA` at v4 and `ChoiceByB` at v5, 110 → 50,010. | Both versions used `ChoiceByB`, 50,010 → 50,010. | Forcing `ChoiceByA` on alias `c` at v4 gave 110 on both. At v5 the same hint read 60,000 in total, 10,000 from `ChoiceByA` and 50,000 from `ChoiceByB`. With S2 both baselines read 110. |
| [6.1](optimizer-version-history.md#v6) and [7.3](optimizer-version-history.md#v7) full outer join | With the `COALESCE` filter, v5 and v6 both read 724. | The first branch switched from Hash Join to Distributed Outer Apply at v6, 724 → 1,444 overall. | At v6, forcing Hash yielded 724 on each. At v7 both unhinted joins used one Hash Join and read 480. Neither boundary isolates a single costing or pushdown rule. |
| [6.3](optimizer-version-history.md#v6) DML costing | At effective v5 and v6, `UPDATE BigT` used `BigByK`, 24 → 24. | v5 to v6 changed from the base table to `BigByK`, 12,000 → 24. | At both versions forcing the base table gave 12,000 reads and forcing `BigByK` gave 24. All affected 12 rows and rolled back. Even with the same access path, the services placed `Serialize Result` differently. |
| [9.6](optimizer-version-history.md#v9) index union | v8 to v9 went from 4,858 to 40 for both `Id>=0` and `Id>=@lo` bound to zero. | Only the literal changed to 40, while the bound query stayed at 4,858. | At v8 `INDEX_STRATEGY=FORCE_INDEX_UNION` matched the v9 literal query’s tree and 40 reads for both forms. Variable names still differed. `FORCE_INDEX=_BASE_TABLE` at v9 gave 4,858. |

For [9.6](optimizer-version-history.md#v9), bind `lo` as INT64 zero and compare with the same query using `Id>=0`. Both services returned the same ten ordered IDs.

```sql
@{AUTO_PARAMETER='OFF'}
SELECT Id FROM Sales.Items
WHERE (A=0 OR B=2) AND Id>=@lo
ORDER BY Id LIMIT 10
```

The union read 20 entries from each index and reported 9,980 deleted rows separately. The base scan reported zero deleted rows. The 40 reads alone do not establish a speedup.

The [cross-service trees](evidence/optimizer-hints-20261214/cross-service.txt) show the same access path differences for 6.3 and 9.6 as the [December 13 replay](managed-optimizer-replay-20261213.md#where-the-scans-diverged). Five of the 21 scan-count differences come from the four rows above, with the same v6 outer join counted twice. The other 16 are additional controls.

- Ten used `Choice WHERE A=@a AND B=@b ORDER BY Id LIMIT 1` with `(1,1)` for a hit or `(2,100)` for a miss. Managed Spanner used `ChoiceByA`, reading 2 rows for a hit and 10 for a miss. Omni scanned the base table, reading 1 and 10,000 respectively. The five `PARAMETER_SENSITIVE` forms, including omission, kept each service's own plan for both bindings.
- Six changed which table drove the join. Managed Spanner started from `Vertices` and read 18 rows in total. Omni started from `Edges` and read 8.

### Check the effective settings first

- The [history page](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) listed v8 as the default. `SPANNER_SYS.SUPPORTED_OPTIMIZER_VERSIONS` on the new managed database reported v9 as its default. The comparison uses the version and package reported by PROFILE for each successful request.
- Both services reported v4 when the API requested v5 for `v6-s2-5-api`. Adding `@{OPTIMIZER_VERSION=5}` kept `v6-s2-5-base` at v5. In `opt-8`, the statement requested v8 over an API request for v9, and both reported v8.
- PROFILE returned the selected package in 339 of 340 successes per service. For `stats-s1-latest`, the statement specified `latest` over S1. Omni reported S2, while managed Spanner returned the empty string, which does not identify a package.
- We reran the 61 PLAN differences and that package exception on managed Spanner in reverse and forward order. Each pass used a new session on the same database. All 62 controls repeated their initial effective version, package field, PLAN, scan counts, and results. Each service built its own statistics from the same inputs. We could not inspect their contents or isolate the cause of a cost-based choice.

## A table-free control for join selection

For [5.2](optimizer-version-history.md#v5), changing `JOIN_METHOD` switched between the two observed plans on both services. In the query below, the inner array emits 1,600 rows across 40 executions under Cross Apply, and 40 rows in one execution under Hash Join. All listed forms return a count of 40. Because no stored table is read, the query-level scan count stays zero throughout.

```sql
@{OPTIMIZER_VERSION=4}
SELECT COUNT(*) AS n
FROM (SELECT x AS Id FROM UNNEST(GENERATE_ARRAY(1,40)) x) l
JOIN@{JOIN_METHOD=HASH_JOIN}
  (SELECT y AS Id FROM UNNEST(GENERATE_ARRAY(2,41)) y) r
ON l.Id+1=r.Id+0
```

| Effective version | After JOIN | Operator | Inner array rows / executions |
| --- | --- | --- | --- |
| 4 | Omitted | Cross Apply | 1,600 / 40 |
| 4 | `@{JOIN_METHOD=HASH_JOIN}` | Hash Join | 40 / 1 |
| 5 | Omitted | Hash Join | 40 / 1 |
| 5 | `@{JOIN_METHOD=APPLY_JOIN}` or `@{JOIN_METHOD=LOOP_JOIN}` | Cross Apply | 1,600 / 40 |

This pattern also held across 17 size controls with 1 to 240 rows per input, where both arrays ran from 1 to `N` and the expected count was `N - 1`.

The [main paired cases](evidence/optimizer-hints-20261214/paired.json) cover 701 read-only tests, including negative controls and repeats, across 684 distinct SQL and version combinations. Each batch ran on Omni first and then on managed Spanner on December 14, 2026 JST. Both services executed 576 cases and rejected 125. Displayed PLAN text, operator rows and execution counts in PROFILE, column headings, and result multisets agreed on every success, and the first error description agreed on every rejection. This checks CLI-displayed fields only and excludes timings, database-specific statistics package names, and protobuf fields outside that display.

## Coverage of the hint reference

The [key index](evidence/optimizer-hints-20261214/names.csv) pairs each example with its control. The four [reference tables](https://github.com/apstndb/spanner-docs-mirror/blob/3c49d1e424024ed30d14e0c6a797c6668e64476a/docs/docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax.md#L3105-L3356) cover 22 distinct keys in 23 positions because `SCAN_METHOD` occurs at statement and table level. Both services accepted at least one value for each position. The paired controls gave the same breakdown on each service. In the selected pairs, nine changed the operator tree, four changed other PLAN fields only and ten left PLAN unchanged. Among those ten, two changed the reported version or statistics package, and one changed only the measured scan work among these indicators.

For each row of the key index, `example` and `control` identify a pair in the file under `evidence`. In `hints.json`, join the group and variant names with a hyphen to form the case ID. The `line` column refers to the pinned GoogleSQL reference.

These are controls for specific queries. The small hash join did not test spilling, and accepting a search hint on an ordinary query does not test search behavior. The hint forms from the [JDBC examples](https://docs.cloud.google.com/spanner/docs/jdbc-session-mgmt-commands) for `RPC_PRIORITY` and `STATEMENT_TAG` were rejected when sent directly to either service using ExecuteSql. The test of `REMOTE_UDF_MAX_ROWS_PER_RPC` on `ABS` is a negative control for function type.

## Names worth checking beyond the main hint tables

Start with the [Spanner hint reference](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#hints). `JOIN_TYPE` still appears in a [distributed operator example](https://docs.cloud.google.com/spanner/docs/query-operators-distributed), while the [Spanner documentation snapshot](https://github.com/apstndb/spanner-docs-mirror/tree/3c49d1e424024ed30d14e0c6a797c6668e64476a/docs/docs.cloud.google.com/spanner/docs) searched on December 14 JST had no match for `GROUP_TYPE`, `LOOP_JOIN`, `CONSTANT_FOLDING`, `PARAMETER_SENSITIVE`, or `ENABLE_ADAPTIVE_PLANS`. These notes record observed behavior on the tested services, so prefer documented spellings in production SQL where available.

- `JOIN_TYPE=HASH_JOIN` matched `JOIN_METHOD=HASH_JOIN`, and `JOIN_METHOD=LOOP_JOIN` matched `JOIN_METHOD=APPLY_JOIN`. `LOOKUP JOIN` parsed but failed validation as `LOOKUP_JOIN`.
- In `GROUP @{...} BY`, `GROUP_TYPE=HASH_GROUP` and `GROUP_TYPE=STREAM_GROUP` matched their `GROUP_METHOD` equivalents. Supplying both keys returned a duplicate-hint error. Both services rejected `GROUP_TYPE` at statement scope.
- With `CONSTANT_FOLDING=FALSE`, the filter kept `1 + 2` instead of folding it to `3`, while both plans returned the same row.
- Both services accepted `ENABLE_ADAPTIVE_PLANS=TRUE` and `FALSE`. For `PARAMETER_SENSITIVE`, both services accepted `NOT_A_VALUE` and an empty string while rejecting Boolean and integer controls. Neither accepted hint changed the plan here, and the Emulator rejected `NOT_A_VALUE`.

Placement also matters. At v9, `JOIN_TYPE=HASH_JOIN` changed a correlated `WHERE EXISTS` from Semi Apply to a hash semi join, while the equivalent hint in a projected `SELECT EXISTS` left the displayed plan unchanged. A join hint after `IN` passed for a subquery, yet failed for a literal list and for `IN UNNEST`. These cases appear under `slot-exists`, `slot-exists-projection`, and `slot-in` in the paired file.

## Why acceptance alone is weak evidence

The [GoogleSQL grammar](https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/parser/googlesql.tm#L6143-L6205) allows a hint assignment to use a simple or qualified name, and the [resolver](https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/analyzer/resolver.cc#L1047-L1078) lowers `@3` to `num_shards`. Both services rejected `@3`, while a hint for another engine, an unknown key after `COUNT(*)`, and an unknown key inside `ARRAY_AGG` after `ORDER` all passed. Both services also rejected an unknown key after `UNION` but accepted `JOIN_METHOD=INVALID` there. The same invalid value failed on `INTERSECT DISTINCT` and `EXCEPT DISTINCT`. To verify that a hint actually takes effect, compare the unhinted query, an unknown key in the same slot, an invalid value, the resulting plan, and the query output.

The 2026.12.2 grammar retains the [32 placement families](../../observations/googlesql-hint-placement.md) from the earlier inventory. In the reviewed update, table-path hints precede [`AT (name => expression)`](https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/parser/googlesql.tm#L7304), while a function call can have a gated `AT (expression)` after its hint. Both changes reuse existing hint positions. The parser also allows `HASH`, `PROTO`, and `PARTITION` as hint names, which both services rejected as statement hints in `inline-keys`.

The [Emulator v1.5.61 validator](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/56463a3621931b99c5a88eb52fb9f60ebe86bc3c/backend/query/query_validator.cc#L290-L335) helps surface candidate hint names and placements. Its PLAN response for the smoke query returned a single node labeled `No query plan`, so treat Emulator results as validation and output checks only.

### Grammar boundaries and rejected controls

[Placement controls](evidence/optimizer-hints-20261214/positions.csv) exercise 74 contexts in the 32 families. Replace `{{H}}` with nothing, the named token or the unknown token. Check the bare result first. A rejected query without a hint cannot establish support for that hint. The parser explicitly [rejects hints on literal lists and UNNEST](https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/parser/googlesql.tm#L10136-L10177).

We ran `execute_query --product_mode=external --catalog=none --mode=parse` for all 222 forms. [Parser differences and errors](evidence/optimizer-hints-20261214/parser-modes.csv) omit forms accepted in all five modes. Default settings and `MAXIMUM` each accepted 201. Only the three `COUNT(*) AT (TRUE)` forms changed under `DEV`. Adding `MEASURE_CONTEXT_SHIFT` to `NONE` isolated the same three forms. Check the diagnostic output because parse rejection can still exit successfully.

In [six additional paired cases](evidence/optimizer-hints-20261214/context.csv), `COUNT(*)` on an array returned 4 on both services with no hint, `DISABLE_INLINE=TRUE` or an unknown hint. Adding `AT (TRUE)` failed in all three forms. Managed Spanner reported that function calls do not support the clause, consistent with [the parser feature check](https://github.com/google/googlesql/blob/2222014a4f44d99f2e2029f7fc315329ba451efd/googlesql/parser/googlesql.tm#L11838-L11868). Omni and the Emulator reported unexpected `AT`. These errors do not identify an engine's source revision.

Two Emulator checks also distinguish validation errors from unsupported syntax. `@{CONSTANT_FOLDING=NOT TRUE}` triggered an internal [literal-value check](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/56463a3621931b99c5a88eb52fb9f60ebe86bc3c/backend/query/query_validator.cc#L152-L159) where both services returned an invalid hint value. On `INSERT INTO Vertices@{FORCE_INDEX=_BASE_TABLE}` the Emulator hit the [target-table check](https://github.com/GoogleCloudPlatform/cloud-spanner-emulator/blob/56463a3621931b99c5a88eb52fb9f60ebe86bc3c/backend/query/index_hint_validator.cc#L181-L188). Omni accepted that target form with no measured plan change. Some other INSERT target hints returned `INTERNAL` on Omni. The INSERT cases were local only.

## Join order at statement and join scope

For [8.3](optimizer-version-history.md#v8), the reference lists `FALSE` as the default for the join hint `FORCE_JOIN_ORDER`. At v8 and v9, omission read 140 rows, while setting `FALSE` explicitly read 13,120 at statement scope or on either join. `TRUE` read 24,120 at statement scope or on the first join and 13,120 on the last join. The `spanner.` qualifier retained the effect of `FALSE`, and a foreign qualifier gave the unhinted plan. In a three-array control, omission, `TRUE` and `FALSE` yielded identical displayed plans on both services.

## When folding affects a scan

```sql
@{AUTO_PARAMETER='OFF',CONSTANT_FOLDING=FALSE}
SELECT COUNT(*) AS n FROM Line
WHERE Tenant=1 AND Code LIKE CONCAT('p','1%4')
```

For [2.2](optimizer-version-history.md#v2), both services returned 64 with 4,096 rows scanned at v2 and v9. Switching `CONSTANT_FOLDING` to `TRUE` exposed the prefix to the seek and reduced the scan to 640 rows. Using the literal pattern directly or adding `STARTS_WITH(Code,'p1')` also reached 640 rows with folding off, and the explicit prefix helped even at v1. The separate array test confirmed the expression change and the result of 64 without reading a stored table.

## How to replay and interpret the evidence

Start with [the optimizer version history](optimizer-version-history.md) for the original version comparisons. In this run, a match in the `plan` column means the complete ordered `planNodes` array agreed after removing `executionStats`. The `tree` column compares only operator names, depth, link roles, scan types and targets, join types and methods, and iterator types. Neither signature includes PROFILE counters. Two additional Omni `Vertices` controls outside the 378 cases, `index-base` and `index-strategy-base`, illustrate why to check both modes. At nodes 7, 11 and 14, PLAN showed `BETWEEN($Id, 2, 4)` and PROFILE showed `BETWEEN($Id, @_auto_p0_int64_, @_auto_p1_int64_)`. The relational tree stayed the same.

The [12 rendered PROFILE comparisons](evidence/optimizer-hints-20261214/trees.txt) show what changed for specific operators. Here is the v6 `ChoiceByA` comparison, shortened to the relevant branches. The order is the forced index alone followed by the same index with `SEEKABLE_KEY_SIZE=2`.

```text
#1 Distributed Cross Apply
|-- ... #5 Filter Scan  k 0 -> 2
|       - Residual Condition  BETWEEN($Id, 5000, 5010)
|       `-- #6 Index Scan on ChoiceByA  Read 10,000 -> 11  Seek absent -> 2,001
|           + Seek Condition  BETWEEN($Id, 5000, 5010)
`-- ... #23 Table Scan on Choice  Read 11  Exec 11
```

Run [the offline replay script](evidence/optimizer-hints-20261214/replay.py) from its directory.

```sh
python3 replay.py --check
python3 replay.py --history 9.6
python3 replay.py --physical v6-s2-5-api
python3 replay.py --physical all
python3 replay.py --paired list
python3 replay.py --paired inline-edge-4-hash
python3 replay.py --hint CONSTANT_FOLDING
python3 replay.py --hint SEEKABLE_KEY_SIZE
```

- **Find a comparison.** `--history` takes a local item number and prints matching JSON Lines, including the SQL, bindings, request options and observations. `--physical all` expands the 378 requests in managed replay order. The case ID joins [version controls](evidence/optimizer-hints-20261214/versions.csv) and [hint examples](evidence/optimizer-hints-20261214/hints.json) to their measurements. A blank history field identifies an additional control. Two IDs separated by a pipe share a baseline.
- **Table-free service pairs.** Run the expanded GoogleSQL with the indicated optimizer version in PLAN, PROFILE and ordinary query mode. Use the server parser. The `@3` cases were rejected at EXPLAIN. The comparison used the same tabular CLI renderer for both services. No package was forced for these table-free requests. Successful PROFILE calls reported `analyze_20261213_22_50_17UTC` on Omni and `auto_20261211_05_48_42UTC` on managed Spanner. The arrays in `paired.json` use zero-based references. Sort the output rows as TSV, retaining duplicates.
- **Physical fixture.** In a fresh database, apply [the schema](evidence/optimizer-hints-20261214/schema.json) and mutation batches in the order printed by `python3 replay.py --fixture`. That stream includes the DDL. It emits decimal strings for INT64 values. After each `ANALYZE`, identify the new `analyze_*` entry in `INFORMATION_SCHEMA.SPANNER_STATISTICS`, set `allow_gc=false`, and keep its actual name. When the first package was built, there were 2 distinct `Choice.A` values and 1,000 distinct `Choice.B` values. S2 reversed the counts. All physical comparisons used the same final data. Pin the indicated package and version in query options, bind INT64 parameters, and check both fields in PROFILE. Replace `__PKG__` in SQL with the local package name for that case. Run ExecuteSql in PLAN mode, then PROFILE on success, using strong single-use reads. For `rollback=true`, use a separate read-write transaction for each mode and roll it back. This covers nine updates and two locking reads. The [receipt](evidence/optimizer-hints-20261214/physical-receipt.json) records both services’ S1 and S2 names, input hashes, repeated measurements and the final managed database absence check.
- **Compare the services.** The `omni_` and `managed_` fields record each service separately. Empty counters on rejected queries are unavailable. `empty-string` denotes a returned empty package name. `__S1__` in diagnostics stands for the engine’s actual S1 name. The last five fields are shared after checking equality, with `affected` populated for DML and `ordered_hash` for the 34 order checks. The PLAN and PROFILE node arrays agreed after removing execution statistics in each of the 340 successful pairs. `managed_runs` counts the initial run and any repeats. The seven [PROFILE pairs](evidence/optimizer-hints-20261214/cross-service.txt) put Omni first and managed second.
- **Reading the controls.** [Version labels](evidence/optimizer-hints-20261214/labels.json) are one-based within each column. `versions.csv` and `physical.csv` share labels for each kind of value. `result` hashes the multiset of protobuf row values after conversion to JSON. `types` hashes the result row type, and `ordered_hash` preserves row order. Digests use SHA-256 of compact, sorted-key UTF-8 JSON. Scan entries give target, rows read and Seek Count in that order. The `deleted` columns report deleted rows separately from `read`. `None` means absent. An absent counter is distinct from zero. [The hint catalog](evidence/optimizer-hints-20261214/hints.json) gives 627 spelling, value and placement controls. Compare labels within one group and column. Expand `{{H}}` with the case token and replace `__PKG__` with the selected package name on Omni or `latest` on the Emulator.
- **Scope.** [Batch counts](evidence/optimizer-hints-20261214/coverage.csv) include controls, repeated runs and intentional or incidental errors. The 701 table-free and 378 physical pairs are subsets of the 3,215 cases run on each of Omni and Emulator. The managed repeat passes are excluded from those totals. Of 1,452 joint successes, 1,448 had matching result multisets. In four `LIMIT 1` cases without `ORDER BY`, `Choice` had five rows matching `A=1 AND B=1`. Omni returned `Id=1` and the Emulator returned `Id=1001`. Both returned `Id=1` with `ORDER BY Id LIMIT 1`. Emulator v1.5.61 ran NORMAL with the final values seeded directly and no optimizer query options. Its diagnostic codes can reflect rejection of an outer hint. The extra six `AT` checks are separate. Combining the 701 table-free cases with the six additional `AT` checks, managed Spanner and Omni accepted the same 579 of 707 cases and rejected the other 128. Only the three `AT` diagnostics differed.

The image IDs were `sha256:74127626211574f815c09b5cda709ad20edbf9806925ece768e3b7148e821f2c` for Omni 2026.r6.1 on linux/arm64 and `sha256:70ec012f4c286ba2e7d5f38b81d1e2ddc6aef215553cbbad9239c194068a1b55` for Emulator v1.5.61 on linux/amd64.
