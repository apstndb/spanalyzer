---
type: Research Note
title: Literal patterns, aggregation and back joins on Omni
description: Regex anchors and index hints changed seeks at v2. A change of aggregate strategy at v5 and a back join change at v9 show why plan changes and scan counts need separate comparisons.
tags: [spanner-omni, optimizer, statistics, profile, googlesql]
status: draft
sources:
  - id: fixture
    resource: evidence/omni-optimizer-patterns-20261213/fixture.json
    title: Runtime, DDL, seed formulas and named packages
  - id: observations
    resource: evidence/omni-optimizer-patterns-20261213/observations.csv
    title: Queries, bindings, plans and scan counts
  - id: regex
    resource: evidence/omni-optimizer-patterns-20261213/regex.csv
    title: Paired projection and forced index controls
  - id: limits
    resource: evidence/omni-optimizer-patterns-20261213/limits.csv
    title: Ordered back joins with literal and bound limits
  - id: cpu
    resource: evidence/omni-optimizer-patterns-20261213/cpu.csv
    title: Individual paired CPU times in milliseconds
  - id: timing
    resource: evidence/omni-optimizer-patterns-20261213/timing.csv
    title: Retained CPU and elapsed time comparisons across both blocks
---

# When literals change the access path

On Spanner Omni `2026.r6.1`, a literal regular expression allowed `v2` to read `1` index entry where `v1` read `16,384`, whereas a bound pattern caused both versions to read all `16,384`. At `v9`, even how a query supplied a small `LIMIT` changed how an index lookup fetched the base row. We ran these GoogleSQL comparisons on a local single-server instance on December 13, 2026 JST. A second instance of the same image provided the bare-prefix control.

## When the regular expression becomes a seek

```sql
SELECT COUNT(*) FROM D WHERE REGEXP_CONTAINS(Txt,r'^AB012-00012$');
SELECT COUNT(*) FROM D WHERE REGEXP_CONTAINS(Txt,r'^AB012.*$');
```

With automatic parameterization omitted, `OFF`, or `AUTO`, `v1` evaluated the regular expression as a residual predicate. At `v2`, the first pattern became an equality seek and the second became a `STARTS_WITH` seek, dropping scans from `16,384` rows to `1` and `128` respectively. `ON` left a parameter in the residual predicate and both versions read the entire index, and binding the pattern explicitly also read `16,384` rows at `v1`, `v2`, and `v9`. Binding the plain string to equality or `STARTS_WITH` instead read `1` or `128` rows at all three versions, though substituting a prefix test for an arbitrary regular expression can change the result.

A seek can add work when every value shares the prefix. With `ByTxt` forced, `v2` extracted the common prefix `AB` from `^AB.12` and still ran the regular expression, so both versions read `16,384` rows and matched `256`. The two median paired `v2`/`v1` CPU ratios were `1.81` and `1.70`, whereas for the first query above without an index hint, both ratios rounded to `0.31`. These local ratios describe two selected comparisons.

### Why a bare prefix can still scan the index

The [December 12 test](omni-optimizer-controls-20261212.md#what-the-version-history-did-and-did-not-predict) read all 12,000 entries of `ByK` for `^k012`. We repeated the comparison on a fresh server using the same r6.1 image and the D fixture. With `AUTO_PARAMETER='OFF'`, **every plan used ByTxt**, including the plans without an index hint. Changing the projection between `Id` and `COUNT(*)` made no difference to the scan counts.

| Literal pattern | v1, either setting | v2 and v9, no hint | v2 and v9, forced ByTxt |
| --- | ---: | ---: | ---: |
| `^AB012` | 16,384 | 16,384 | 128 |
| `^AB012.*$` | 16,384 | 128 | 128 |
| `^AB012-00012$` | 16,384 | 1 | 1 |

For the bare prefix, forcing the same index at v2 and v9 added a `STARTS_WITH` seek and kept the regex as a residual predicate. The anchored patterns needed no residual at either version. Both prefix forms matched the same 128 IDs in this seed. This does not imply that the two expressions agree on arbitrary strings.

## Separate the aggregate from the index

```sql
SELECT P FROM Ch GROUP BY P;
SELECT B,MIN(Id) FROM D WHERE A<4 GROUP BY B;
SELECT A,MIN(Id) FROM D WHERE Id<1024 GROUP BY A;
SELECT P,MIN(K) FROM Ch WHERE P>=120 AND K>=ABS(@k) GROUP BY P;
SELECT P,K,MIN(J) FROM Ch WHERE P>=120 AND K>=2 AND J>=ABS(@k) GROUP BY P,K;
```

The first query returned `128` groups and read `128` rows at `v2` and `v3`, while `Seek Count` fell from `257` to `129`. These counters do not reveal which physical columns storage fetched.

The second query returned `103` groups and read `512` entries of `ByABC` in all four settings. The small package captured 256 D rows and the full package captured 16,384. All queries ran on the full data. At `v4`, both packages selected hash aggregation, whereas at `v5` the `small` package led to a sort followed by stream aggregation while the `full` package kept hash aggregation. The third query changed its access path as well, moving with `full` statistics from `1,024` table rows at `v4` to `128` `ByA` entries at `v5`, while both versions read `1,024` rows with `small` statistics.

Bind `@k` as `INT64` with value `2` for the last two queries. From `v8` to `v9`, reads fell from `512` to `8` and from `256` to `16`, while `Seek Count` stayed at `17` and `49` respectively. In each case, the function constrains the input to `MIN`.

The last two queries repeat the [MIN input control](omni-optimizer-joins-20261212.md#separate-the-grouping-key-from-the-minimum) on a different fixture. The aggregate and index comparisons describe these particular packages and server state. The [staggered restart test](ndv-index-choice-20261212.md#same-packages-across-staggered-restarts) shows why a version alone cannot predict a plan.

## What LIMIT changes in a back join

```sql
SELECT Id,Payload FROM Leaf@{FORCE_INDEX=LeafK}
WHERE P BETWEEN 1 AND 15 AND K<2048 ORDER BY P,K,Id LIMIT 3;
```

`LeafK` is interleaved in `Parents` and lacks `Payload`. At `v8`, the ordered query without `OFFSET` used `Cross Apply` for every literal limit tested. At `v9`, `1` and `2` still used `Cross Apply`, whereas the tested values starting at `3` and the query without a limit used `Distributed Cross Apply` with `Create Batch`. Both versions read `6` rows for `LIMIT 3`. The plan does not establish whether storage sorted keys or saved network traffic.

At `v9`, `AUTO` and `OFF` retained the `2` to `3` transition, whereas `ON` or a bound limit produced `Distributed Cross Apply` even for `1`. With literal `LIMIT 1 OFFSET 2`, v8 used Cross Apply and v9 used Distributed Cross Apply. In comparison, `LIMIT 2 OFFSET 1` used `Distributed Cross Apply` at both versions. On `PlainK`, a regular index with the same keys, both versions used `Distributed Cross Apply` for the entire literal sweep without `OFFSET`. The boundary depends on this query and index.

## Replay the comparisons

1. Start Omni 2026.r6.1 in single-server mode with the image digest in the [fixture](evidence/omni-optimizer-patterns-20261213/fixture.json). Follow its DDL and seed stages in order. Use the Python expressions to generate rows in column order. Insert at most 1,500 rows per mutation batch. After each `ANALYZE`, find the new `analyze_*` package in `INFORMATION_SCHEMA.SPANNER_STATISTICS` and disable garbage collection for it. Substitute the names from your run.
2. Run the [SQL and bindings](evidence/omni-optimizer-patterns-20261213/observations.csv) against the final D and Ch data. Use strong single-use reads. Set the version and package explicitly in the query options and check both in PROFILE. Bind `k` as INT64 and `p` as STRING. Compare the returned values as well as the number of scanned rows. A dash for seeks means the counter was absent. For `plan_id`, remove each node's `executionStats` from the protobuf JSON, serialize the ordered node list with Python's `json.dumps(nodes, sort_keys=True)` and keep the first 20 hexadecimal digits of SHA-256.
3. On another fresh server, repeat the fixture through the full package. Run the [36 regex controls](evidence/omni-optimizer-patterns-20261213/regex.csv) in file order and then in reverse. The normalized PLAN and PROFILE matched in every pair. Both passes returned the expected results and agreed on plans and reads. The CSV records each setting once. The matching IDs are 12 plus multiples of 128 below 16,384 for the prefix cases and just 12 for the exact case.
4. For the [ordered LIMIT controls](evidence/omni-optimizer-patterns-20261213/limits.csv), use the twin package and the Leaf query above. Substitute the index and limit, omitting LIMIT for a dash. Append OFFSET only for positive values. For AUTO, ON or OFF, add the statement hint `@{AUTO_PARAMETER='...'}`. For `bind`, omit the hint and supply `LIMIT @n` and any `OFFSET @o` as INT64. `Apply` denotes Cross Apply. Both `DA` and `DA-local` denote Distributed Cross Apply with Create Batch. Only the latter explicitly reports `call_type=Local`. Missing metadata does not establish remote execution. All 79 retained pairs had equal scan counts across v8 and v9.

### CPU measurements

Use the full package with automatic parameterization omitted. The [CPU pairs](evidence/omni-optimizer-patterns-20261213/cpu.csv) cover the unforced exact pattern and forced `^AB.12` query. Each block started with two warm-up pairs followed by 20 alternating pairs. The second block reversed the starting order. Compute the median of the per-pair v2/v1 PROFILE CPU ratios. The initial screen covered 80 queries and two metrics. Only candidates passing the first block went to a second block. We required the same direction in both, a median ratio at most 0.90 or at least 1.10, and a two-sided sign test excluding ties below 0.05/160 in each block. Across the [14 regex queries that met these criteria](evidence/omni-optimizer-patterns-20261213/timing.csv), ten had lower CPU or elapsed time at v2 and four had higher CPU or elapsed time. Each row shows one qualifying metric and the two paired median ratios and sign-test probabilities. The CPU examples illustrate opposite outcomes on a local server. They do not predict a latency change on managed Spanner.
