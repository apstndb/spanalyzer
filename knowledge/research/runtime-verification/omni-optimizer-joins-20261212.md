---
type: Research Note
title: What the plan misses about grouping and joins
description: On Omni r6.1 the same seek condition and 21 seeks read 800 rows at v8 and 10 at v9. Separate controls isolate key order, statistics, index selection and full outer join predicates.
tags: [spanner-omni, optimizer, statistics, group-by, profile, joins]
status: draft
sources:
  - id: concerts-projection-json
    resource: evidence/omni-optimizer-joins-20261212/projection.json
    title: Concerts schema, seed, SQL, replay and expected rows
  - id: concerts-projection-csv
    resource: evidence/omni-optimizer-joins-20261212/projection.csv
    title: Aggregate position, batch fields, scan and output counts
  - id: apply-inputs
    resource: evidence/omni-optimizer-joins-20261212/apply.json
    title: Distributed apply inputs and selected plan nodes
  - id: apply-observations
    resource: evidence/omni-optimizer-joins-20261212/apply.csv
    title: Batch fields, restored columns, execution methods and row counts
  - id: versions
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions
    title: Spanner query optimizer versions
  - id: syntax
    resource: https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax
    title: GoogleSQL query syntax and GROUPBY_SCAN_OPTIMIZATION
  - id: inputs
    resource: evidence/omni-optimizer-joins-20261212/inputs.json
    title: Runtime, DDL, seed phases, SQL templates, parameters and plans
  - id: first
    resource: evidence/omni-optimizer-joins-20261212/first.csv
    title: Grouping, parent-child joins, index selection and IN lists
  - id: repeat
    resource: evidence/omni-optimizer-joins-20261212/repeat.csv
    title: Full outer joins and aggregation controls in a second database
  - id: lookup-json
    resource: evidence/omni-optimizer-joins-20261212/lookup.json
    title: One-to-many fixture, query inputs and lookup paths
  - id: lookup-csv
    resource: evidence/omni-optimizer-joins-20261212/lookup.csv
    title: Full join limits, group counts and join algorithm controls
  - id: cases
    resource: evidence/omni-optimizer-joins-20261212/examples.json
    title: Selected seek conditions, counters, plan hashes and result hashes
---

# What the plan misses about grouping and joins

On December 12, 2026 JST, the same GoogleSQL query on Spanner Omni `2026.r6.1` scanned **800 rows at v8 and 10 at v9**. Both versions returned ten groups with a minimum of 20. Both reported 21 seeks, with the same normalized PLAN and the same seek condition.

```sql
-- Bind @y as INT64 with value -230.
SELECT P,MIN(C) FROM Children WHERE P>=230 AND C>=ABS(@y)-210 GROUP BY P
```

The scan used `(($P >= 230) AND ($C >= (ABS(@y) - 210)))`. Disabling the [grouping optimization](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax) with `Children@{GROUPBY_SCAN_OPTIMIZATION=false}` restored 800 reads at v9. Reversing the version order in a second database reproduced the difference. See the [scan conditions and hashes](evidence/omni-optimizer-joins-20261212/examples.json).

## Separate the grouping key from the minimum

The [v9 history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) describes more scan-based aggregation for comparisons with functions. Here the expression that distinguished v8 from v9 was on **C**, the input to `MIN`. Putting the expression only on **P**, the grouping key, did not expose that change. The plans do not identify the internal rule.

All rows below use the same ten parents. Keep `P>=230` unless shown otherwise. Bind `@lo=20`, `@neg=-20` and `@y=-230` as INT64. Leave both hints out unless specified.

| Lower bound or predicate | v8 reads | v9 reads |
| --- | ---: | ---: |
| `C>=20` or `C>=@lo` | 10 | 10 |
| `P>=ABS(@y) AND C>=20` | 10 | 10 |
| `C>=ABS(@neg)` or `C>=@lo+0` | 800 | 10 |
| `C>=ABS(-20)`, automatic parameterization omitted or OFF | 10 | 10 |
| `C>=ABS(-20)`, `AUTO_PARAMETER='ON'` | 800 | 10 |
| `C>=ABS(@y)-210`, grouping optimization disabled | 800 | 800 |

With `ABS(-20)`, the seek condition showed the constant 20 when automatic parameterization was omitted or off. With it on, the plan retained `ABS(@_auto_p1_int64_)`. Across 144 paired comparisons in the `sfx` batch, 64 changed scan totals. None changed normalized plans or seek counts between versions for the same settings.

For `C>=ABS(@y)-210`, varying the bound through 0, 20, 98, 99 and 100 gave 1,000, 800, 20, 10 and 0 reads at v8. At v9 the counts were 10, 10, 10, 10 and 0. All ten cases reported 21 seeks. With just `P=230` and a bound of 20 the change was 80 to 1. The same effect held for `MIN(K)` on the ordered index `ByPK` with the corresponding bound on K.

## Count groups and intermediate keys

The base table orders rows by `(P,C)`, the interleaved index `ByPK` by `(P,K,C)` and `ByK` by `(K,P,C)`. Each parent has 100 children with C from 0 to 99 and K equal to `MOD(C*17,100)`.

```sql
-- Bind @y as INT64 with value -230. No lower bound on C here.
SELECT P,MIN(C) FROM Children@{FORCE_INDEX=ByPK,GROUPBY_SCAN_OPTIMIZATION=true}
WHERE P>=ABS(@y) GROUP BY P
```

When the minimum followed the grouping key in storage order, forcing the optimization read 10 rows for `MIN(C)` on the base table and `MIN(K)` on `ByPK`. For `MIN(C)` on `ByPK` it still read 1,000 rows. On this last path Seek Count rose from 1 at v7 to 2,021 at v8 and v9. Omitting the grouping hint or setting it to false kept Seek Count at 1 at v8 and v9.

On that forced path, the observed count equaled `2 * (qualifying P values) + 2 * (qualifying (P,K) pairs) + 1`. At 100 K values per parent, 1, 2, 5 and 10 parents gave 203, 405, 1,011 and 2,021 seeks. Restricting ten parents to `K<2` gave 61 seeks. Each pair here contains only one C. The [repeated-key control](#separate-the-number-of-groups-key-pairs-and-rows) below gives each pair ten rows. The formula applies only to the ranges and plan tested.

## Compare index selection and scan work separately

With the `small` package, nine covering parent-child joins switched from `ByPK` at v3 to `ByK` at v4. For one parent and `K<60`, both read one parent and 60 index entries, yet the index seek count rose from 1 to 121. The `full` package eliminated this version difference. For that same parent and range at v8 and v9, `small` chose `ByK` and read 14,401 rows with one index seek. The `full` package chose `ByPK` and read 61 rows, also with one index seek.

```sql
SELECT p.P,c.C,p.PV FROM Parents p JOIN Children c ON p.P=c.P
WHERE p.P=120 AND c.K<60;

SELECT P,C,V FROM Children WHERE K<1
```

For the second, non-covering lookup, v1–v3 and v5 scanned all 24,000 children. Versions 4 and 6–9 read 240 index entries and 240 base rows under both packages. At `K<90`, those same index plans read 43,200 rows. See [other v5 lookups](omni-optimizer-controls-20261212.md#non-covering-lookups-stayed-on-v5) for a case where the managed and Omni plans differed.

The literal `IN` list and `IN UNNEST` controls tested dense, sparse and repeated keys up to 2,048 elements. Each statement produced matching normalized plans and scan totals across v7, v8 and v9. These counters alone cannot establish or rule out a performance gain. See [paired v7 and v8 timings](omni-large-in-20261212.md) for up to 8,192 values.

## Check which side of a full outer join still reads rows

```sql
SELECT p.P AS left_id,o.Q AS right_id
FROM Parents p FULL OUTER JOIN Others o ON p.P=o.Q
WHERE COALESCE(p.P,o.Q)<4
```

With P from 0 to 239 and Q from 120 to 359, this returned four rows, scanning 244 at v5 and four at v6. On the second branch, v5 filtered above a scan of all 240 `Others` rows. At v6 the scan had a seek condition `Q<4` and read zero rows. Adding `ORDER BY COALESCE(p.P,o.Q) LIMIT 3` kept the 244 versus 4 split. Without a predicate, projecting and ordering by the merged key with `LIMIT 3` read 720 rows in both versions. The evidence isolates predicate placement. To isolate LIMIT pushdown we next used a join with multiple matches per key.

## A limit on each lookup at v6

A one-to-many full outer join separated the effect of `LIMIT` from predicate placement on Omni `r6.1` GoogleSQL. In a third database we set `K = MOD(C,10)`, loaded all rows, then ran `ANALYZE` once. We selected the new manual package explicitly in every query. The join has no `WHERE` clause.

```sql
SELECT o.Q AS l_id,c.P AS p_id,c.C AS c_id
FROM Others o FULL OUTER JOIN Children@{FORCE_INDEX=_BASE_TABLE} c
ON o.Q=c.P ORDER BY c.P,c.C,o.Q LIMIT 3
```

Of 240 outer keys, 120 match 100 children each. At `v5`, the lookup on `Children` read all 12,000 matches. At `v6`, a local `Limit` appeared on the `Map` input of `Cross Apply`. The per-key `Limit` executed 240 times. The underlying scan read 360 child rows in total for `LIMIT 3`. We ran each setting in the order v6, v5, v6, v5. Lookup reads followed `120 * min(100, LIMIT + OFFSET)` at `v6`. Both versions returned the same three rows for the query above. The child columns were `NULL` and the Q values were 240 through 242.

| LIMIT | OFFSET | v5 lookup | v6 lookup | v5 total | v6 total |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 0 | 12,000 | 120 | 40,240 | 28,360 |
| 3 | 0 | 12,000 | 360 | 40,240 | 28,600 |
| 1 | 2 | 12,000 | 360 | 40,240 | 28,600 |
| 1 | 98 | 12,000 | 11,880 | 40,240 | 40,120 |
| 1 | 99 | 12,000 | 12,000 | 40,240 | 40,240 |

The remaining scans contributed 240, 20,000, and 8,000 rows in these forced runs. Without the index hint, `LIMIT 3` changed the lookup from `ByPK` to `Children` at `v6`, whereas with `LIMIT 99` both versions used `ByPK` and read 12,000 matches. The formula describes only the lookup on the forced path. See block 6 in the [per-scan results](evidence/omni-optimizer-joins-20261212/lookup.csv) and the [Map paths](evidence/omni-optimizer-joins-20261212/lookup.json).

## Separate the number of groups, key pairs and rows

On the same fixture, the last 10 parents still have 1,000 children, but each `(P, K)` pair now contains 10 rows. In the earlier forced `ByPK` query with `MIN(C)`, `v8` and `v9` read 100 rows with 221 seeks. With `K<2`, they read 20 rows with 61 seeks out of 200 candidates. These counts track qualifying key pairs even with duplicates. With the same ten parents and no bound on K, omitting the grouping hint gave 1,000 reads and 1 seek. With the hint enabled, the [seek count](#count-groups-and-intermediate-keys) matched `2 * parents + 2 * distinct (P,K) pairs + 1` for all 16 combinations of 1, 2, 5 or 10 parents and 1, 2, 5 or 10 qualifying K values per parent at both v8 and v9 (block 2).

## Check the v3 grouping example with and without a hint

For the [v3 example](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-3) `SELECT a,b FROM myTable GROUP BY a,b`, we used 40 values of `a`, 10 `b` per `a`, and 10 `c` per pair. With no hint, both `v2` and `v3` read 4,000 rows and the `Scan` projected `a` and `b`. With `GROUPBY_SCAN_OPTIMIZATION=true`, both read 400 rows, while `Seek Count` fell from 881 to 481. With `a<3 AND b<4`, both read 12 rows with 31 and 19 seeks respectively. Normalized plans for the unrestricted forced query matched. These counters do not tell us whether storage fetched `c`.

With the same hint and only `b<1`, all three versions tested returned 40 groups. At v2 and v3 this was a residual condition. Reads stayed at 3,640 even as seeks fell from 881 to 121. At v9 the predicate became a seek condition. The scan still reported 121 seeks but read just 40 rows. See `prefix/40/1/ab` in block 5.

## Which calculations move before the join at v3?

On Omni `2026.r6.1` GoogleSQL, the `Concerts` example in the `v3` version history changes what crosses the join. At `v1` and `v2`, the batch carries `TicketPrices`, whereas at `v3` through `v9` it carries the count instead. Every version still reads 20,000 rows and executes the aggregate 10,000 times.

With a `LEFT JOIN` on the unique `VenueId` and an explicit `APPLY_JOIN` hint, `v3` could rank concerts before looking up their venues, reading 2 venue rows instead of 10,000 at `v2`. The input still required all 10,000 concerts and all 10,000 counts. When the count also depended on `VenueName`, both versions read 10,000 venue rows. With the original count and ordering only by `ConcertDate`, both versions read 2 venue rows and executed the aggregate 2 times.

```sql
SELECT t.ConcertDate,
       (SELECT COUNT(*) FROM UNNEST(t.TicketPrices) p WHERE p > 10) AS expensive_tickets,
       u.VenueName
FROM Concerts t LEFT JOIN@{JOIN_METHOD=APPLY_JOIN} Venues u ON t.VenueId = u.VenueId
ORDER BY expensive_tickets, t.ConcertDate LIMIT 2
```

| Change to this query | Venue rows scanned at v2 | At v3 | At v5 |
| --- | ---: | ---: | ---: |
| As shown | 10,000 | 2 | 2 |
| Add `AND u.VenueId > 1` to ON | 9,990 | 1 | 1 |
| Use `p > 10+LENGTH(u.VenueName)` | 10,000 | 10,000 | 10,000 |
| Order only by date | 2 | 2 | 2 |
| Drop the join hint | 1,000 | 1,000 | 2 |

The date breaks ties. With venue 1 excluded, the first concert still appears with a NULL venue. Without the hint, the hash join at v3 scanned all 1,000 venues even though the Venues scan emitted only two rows. At v5 the unhinted plan used Distributed Outer Apply.

The [v3 example](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-3) uses an inner join and orders only by the count. See `published` in the [inputs](evidence/omni-optimizer-joins-20261212/projection.json). The [measurements](evidence/omni-optimizer-joins-20261212/projection.csv) cover 41 queries, nine effective versions and two passes, with 738 PLAN and PROFILE pairs checked against the seed. A scalar comparison of constructed structs and its fieldwise equivalent both sent `batched_val` for the left-only inner join even at v1. Adding a venue field to the comparison kept `batched_TicketPrices` at every version. These controls do not establish a v3 threshold for struct construction.

## Compare join shapes before assigning a version boundary

In block 4, for the inner join on `p.P+120=o.Q+0` under `p.P<240`, `v4` used distributed cross apply and read 57,840 rows, whereas `v5` used a hash join and read 480. For a full outer join on `p.P=o.Q` with the same bound applied before joining, `v4` used two hash joins (960 reads), `v5` and `v6` used apply branches (720), and `v7` used one hash join (480). Seeing a hash join does not identify when the optimizer began comparing its cost with other join methods.

The [third fixture](evidence/omni-optimizer-joins-20261212/lookup.json) records 1,068 PLAN and PROFILE pairs across six blocks. Every PROFILE reported the requested package and version. Each PLAN matched its PROFILE after removing execution statistics. We compared result multisets with the seed, including the rows selected by ordered pages. For unordered limits, we checked only cardinality and membership with multiplicity. We did not check output order.

## Which fields reach the Map side at v9?

On Omni `2026.r6.1`, the `Map` side of `Distributed Cross Apply` read fewer fields from the batch at `v9` even when both versions scanned the same 128 rows. In the unordered wide projection, `v8` read all five input fields, whereas `v9` read only `g` and `__row_id` in the batch scan and restored `id`, `label`, `n`, and `pad` at the apply node. Referencing the 2,048-character `pad` column in the join condition placed it back into the batch scan. When only `l.g` and `r.label` were projected with only `l.g=r.id` as the join condition, both versions read just `g` from the batch.

```sql
SELECT l.id, l.g, l.n, l.label, l.pad, r.label
FROM driving l JOIN detailrows r ON l.g = r.id
```

| Change to the query above | v9 BatchScan fields | v9 restored fields | Result rows |
| --- | --- | --- | ---: |
| None | `g, __row_id` | `id, label, n, pad` | 64 |
| Add `AND l.n = r.n` | `g, n, __row_id` | `id, label, pad` | 32 |
| Add `AND l.pad = r.pad` | `g, pad, __row_id` | `id, label, n` | 16 |
| Add both predicates | `g, n, pad, __row_id` | `id, label` | 16 |

Adding `ORDER BY l.id` produced an order-preserving apply at both versions, and even the `BATCH` execution hint left that operator in `Row` mode with all five input fields in the batch scan. With `ORDER BY l.id DESC` and the same hint, both apply operators ran in `Batch` mode, yet only `v9` restored the four output fields. A `ROW` hint kept all five fields for the unordered wide query at both versions.

These are plan observations in both dialects. All profiles reported zero remote calls, and the batch field lists cannot quantify network traffic or demonstrate a speedup. The [v9 history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-9) describes reducing the columns sent to the Map side. Check the `BatchScan` variables and the apply node's `restored_*` links together. A `Create Batch` link can name the batch as a whole. Even an order-preserving plan with all five fields can include `__row_id`.

### Replay the batch comparison

Use the [DDL, seed formulas, SQL fragments and PLAN excerpts](evidence/omni-optimizer-joins-20261212/apply.json). Insert 64 rows in `driving` and 1,024 in `detailrows`. Run `ANALYZE`, disable GC for the generated package and pass its name and the optimizer version through QueryOptions for every PLAN and PROFILE. The two databases generated identically named packages independently.

Each [observation](evidence/omni-optimizer-joins-20261212/apply.csv) summarizes two repetitions in each dialect. Read the case path as block, join choice, execution hint (hints block only), projection, predicate and suffix. In the extra block, combine the sort key with the final LIMIT component, omitting the limit for `all`. Wrap nonempty hint bodies in `@{…}` for GoogleSQL and `/*@…*/` for PostgreSQL. The matrix and hints blocks used v8, v9, v9, v8. The extra block reversed that order.

All 1,136 pairs reported the requested settings and matched the PLAN after removing execution statistics. We checked complete rows including duplicates, and order for sorted queries. For unordered `LIMIT 7`, we checked size and membership with multiplicity. The CSV omits variable prefixes and leaves missing metadata blank.

## Reproduce the first two runs

Use the [fixture and statement templates](evidence/omni-optimizer-joins-20261212/inputs.json) on two independent local databases. Each retained a `small` statistics package built on 400 children and a `full` package built on all 24,000. Commit each seed statement separately and run `ANALYZE` after each phase. Pin each newly generated manual package by name in the query options. The measured data stayed fixed after the final insert.

- [First run](evidence/omni-optimizer-joins-20261212/first.csv) covers 1,880 pairs. Use `expr/suffix/min/default` for the opening example and `key` for the index-order controls. The first outer-join batch had a name collision between a projected P and table alias p in ORDER BY. The whole batch is excluded and replaced in the second run.
- [Second run](evidence/omni-optimizer-joins-20261212/repeat.csv) covers 1,252 pairs. Use `outer` and `co` for the join controls, `sfx` for expression variants, `pos` for predicate placement, `scale` for group and bound counts and `mirror` for the two storage orders.

For all 3,132 retained pairs in the first two runs the requested version and package matched PROFILE, the normalized PLAN matched the PROFILE tree after removing execution statistics, and the result multiset matched the seed-derived expectation. The plan numbers in the CSV files are local to each run. A missing scan counter is distinct from zero. No managed engine was tested in this comparison.
