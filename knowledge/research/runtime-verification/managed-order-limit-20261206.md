---
type: Research Note
title: Managed Spanner replay of ORDER BY LIMIT, commit waits, and request tags
description: A managed GoogleSQL replay checks the pinned Omni cases and targeted SQL changes in four documentation mirror commits.
tags: [managed-spanner, spanner-omni, order-by, locks, query-stats, runtime-verification]
status: draft
sources:
  - id: managed-capture
    resource: evidence/managed-order-limit-20261206/observations.json
    title: Paired SQL, operator counters, transaction outcomes, and mirror checks
  - id: fingerprint-comparison
    resource: evidence/query-fingerprint-20261206/comparison.tsv
    title: Managed and Omni query-statistics fingerprint comparison
  - id: fingerprint-fixture
    resource: evidence/query-fingerprint-20261206/fixture.json
    title: Fingerprint replay SQL, bindings, and parameter nodes
  - id: auto-parameter-types
    resource: evidence/auto-parameter-types-20261207/observations.json
    title: Paired type, collision, PROTO, and array auto-parameter observations
  - id: omni-baseline
    resource: omni-order-limit-replay-20261206.md
    title: Pinned Omni baseline from PR 161
  - id: mirror
    resource: https://github.com/apstndb/spanner-docs-mirror/compare/dd0965a4c42deb097a71025b29234d0309c5d45f...ebc4d5310109ba51b4b9216468e7d17311e46762
    title: Documentation mirror diff through December 5 UTC
  - id: query-stats
    resource: https://docs.cloud.google.com/spanner/docs/introspection/query-statistics
    title: Query statistics and aggregation rules
  - id: null-filtered-indexes
    resource: https://docs.cloud.google.com/spanner/docs/secondary-indexes#null-indexing-disable
    title: Eligibility for null-filtered secondary indexes
---

# Managed Spanner replay of ORDER BY LIMIT, commit waits, and request tags

On December 6, 2026 JST, managed Spanner GoogleSQL (Enterprise,
`regional-asia-northeast1`) matched the [Omni baseline](omni-order-limit-replay-20261206.md)
across all 26 `PROFILE` scan counts and all 81 `550 ms` commit-wait
outcomes, using the same seed, DDL, SQL, and client version. The managed
replay used one disposable database and recreated `Songs` between
layouts. Separately from the direct Omni comparison, the same database
also ran targeted SQL and DML statistics checks drawn from recent
documentation mirror changes. The [evidence](evidence/managed-order-limit-20261206/observations.json)
records the exact SQL, paired results, and mirror checks.

## PROFILE and optimizer versions

On the three-row fixture, both engines reported scan counts of `1, 3, 3, 3, 3`,
including the queries that forced the ascending index (`SongsBySongName`) with
`ORDER BY SongName DESC` at optimizer v5 and v9. Both versions used `Sort
Limit`. The final control requested descending primary-key order at v9. On the
1,000-row fixture, the counts below held at each of optimizer v4, v5, and v9,
with the service reporting the requested optimizer version on every profile.

| Projection | ORDER BY | Forced index direction | Index rows | Base rows | Total |
| --- | --- | --- | ---: | ---: | ---: |
| `SongName` | ASC | ASC | 1 | 0 | 1 |
| `SongName` | DESC | ASC | 1000 | 0 | 1000 |
| `SongName` | DESC | DESC | 1 | 0 | 1 |
| `Duration` | ASC | ASC | 1 | 1 | 2 |
| `Duration` | DESC | ASC | 1000 | 1 | 1001 |
| `Duration` | DESC | DESC | 1 | 1 | 2 |
| `*` | DESC | DESC | 1 | 1 | 2 |

For `SELECT *`, both engines placed the extra v5 `Sort Limit` on the Map
side of the back join. The descending index read one row.
Versions v4 and v9 omitted that sort.

## Reader release and writer commit

The managed probe ran the same 100-row fixtures and writer DML as Omni,
repeating each case three times and restoring the updated row afterward.
It timed DML and `Commit` separately, releasing the reader if DML
remained pending at 550 ms (no DML reached that threshold) and applying
the same 550 ms guard to `Commit` before reading the written row on
success. All 81 writers committed successfully.

| Ascending-only layout | Writer updates row 80 | Pending at 550 ms, managed / Omni |
| --- | --- | --- |
| Unbounded ascending `LIMIT 1` | `0080` to `other-row` | 3/3 · 3/3 |
| `SongName < '0010'` and ascending `LIMIT 1` | Same change, both keys outside | 0/3 · 0/3 |
| Same bounded read | `0080` to `0000`, entering the range | 3/3 · 3/3 |

The matched matrix also includes the point-read controls, unindexed
`Duration` updates, reverse variants, and the two-index layout. Running
the ascending query in `PROFILE` mode still reported one scanned row
while delaying a concurrent index-key update outside that returned row.
These waits identify contention outcomes for this fixture. Physical
lock keys and modes were outside the probe scope.

## Query statistics

The two exact tagged SELECTs succeeded in both managed invocations.
The first managed bucket showed one row with execution count 1.
A repeat poll still showed 1 for that bucket. The second bucket
showed one row with execution count 2, matching Omni. The
`TEXT_FINGERPRINT` was `-3303096825799758028` in all three observations.
The two untagged SELECTs remained separate at count 1 per statement
in each managed replay. The displayed representative was `tagged_a`
in the first managed bucket and `tagged_b` in the second.

Separate controls grouped two identical or two different SELECTs
under each shared tag with count 2. A third control ran two base-table
queries twice each under one tag. Its first observed bucket contained
one entry with count 3 for four successful calls. These observations
establish grouping when the executions are captured. The probe did
not isolate the reason for the missing counts, and bucket counts can vary between runs.
[Query-statistics intervals and capture scope](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics)

Query-statistics documentation defines the fingerprint input as
`REQUEST_TAG` when present and `TEXT` otherwise (with partitioned DML
always using `TEXT`), without naming the hash algorithm. In an offline
comparison across four distinct `REQUEST_TAG` values and two untagged
`SELECT` strings from the retained evidence, raw UTF-8 FarmHash
Fingerprint64 (signed `INT64`, matching the documented SQL
`FARM_FINGERPRINT` example for `"1footrue"`) differed from
`TEXT_FINGERPRINT` for all six inputs. For example, `claim-tag-20261206`
hashed offline to `6106788227346200798`. Query statistics recorded
`-3303096825799758028`. This rules out direct `FARM_FINGERPRINT(input)`
on raw `REQUEST_TAG` or `TEXT` in this fixture, while leaving hashing
after internal transformation and other algorithms open.
[GoogleSQL hash functions](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/hash_functions)

### Fingerprint input after automatic parameterization

A separate read-only follow-up ran 574 successful normal queries per
engine against managed GoogleSQL and the same Omni `2026.r4-lts.3`
image. A further 48 `PROFILE` queries per engine verified parameter
nodes at optimizer v9 in a separate minute from the statistics cohorts.
The [paired statistics](evidence/query-fingerprint-20261206/comparison.tsv)
match across all 98 bucket rows, keyed by the tagged request string or
the untagged `TEXT`. `EXECUTION_COUNT` could exceed or fall below the
number of successful client calls. For fingerprint
`8140401390859743965`, the first direct bucket reported 48 on managed
and 45 on Omni for 15 calls per engine. The second bucket
reported 5 on both for 10 calls per engine. The cause remains open. The
[fixture](evidence/query-fingerprint-20261206/fixture.json) retains the
exact transmitted SQL, bindings, call counts, bucket cohorts, and
parameter nodes, and tagged rows could show different representative
SQL.

| Change | Observed fingerprint behavior on both engines |
| --- | --- |
| Internal whitespace or keyword case | Distinct for `ON`, `OFF`, `AUTO`, and an omitted hint. |
| Literal value only | One fingerprint with `ON`. Distinct with `OFF`, `AUTO`, and an omitted hint for these queries. |
| Bound value of the same explicit parameter | One fingerprint. Replacing `@v` with `@w` produced a different one. |
| Same request tag across SQL and hint variants | One fingerprint. Changing only the case of the tag for identical SQL produced another. |

The `ON` plans replaced projection, array, and predicate literals with
generated parameters. Leading and trailing spaces, SQL comments, and
spacing after the hint survived in the statistical text. `AUTO` and the
omitted hint left the literals in place in these fixtures, and adding
an explicit `AUTO` or `OFF` hint to an otherwise identical query
produced a distinct fingerprint.

For an untagged replay, submit each line below as a separate statement
through a client API while preserving the SQL bytes. Run the first three
in one minute and the last two in the next minute. Send the fourth
statement with `_auto_p0_int64_` bound in separate calls to `31` and
`37`, and bind `v` to `31` in the fifth, using `INT64` values for all
three bindings.

```sql
@{AUTO_PARAMETER='ON'} SELECT 31 AS fpx_1206_b_direct
@{AUTO_PARAMETER='ON'} SELECT 37 AS fpx_1206_b_direct
@{AUTO_PARAMETER='ON'} SELECT 0x1f AS fpx_1206_b_direct
@{AUTO_PARAMETER='ON'} SELECT @_auto_p0_int64_ AS fpx_1206_b_direct
@{AUTO_PARAMETER='ON'} SELECT @v AS fpx_1206_b_direct
```

The first three statements shared the same fingerprint after rewriting
to the fourth statement. Explicitly sending the fourth produced the
same `8140401390859743965` fingerprint in the second bucket. The fifth
statement yielded `-5333419147716389796`. This supports the
auto-parameterized SQL text as the untagged fingerprint input for these
queries, without identifying the hash function.

Read the completed minute buckets with the query below, binding
`@marker` as the string `fpx_1206_b_direct` and `@since` and `@until`
as bracketing timestamps. The fixture retains the full-capture
statistics query and its tag controls.

```sql
SELECT INTERVAL_END, REQUEST_TAG, TEXT_FINGERPRINT, TEXT, EXECUTION_COUNT
FROM SPANNER_SYS.QUERY_STATS_TOP_MINUTE
WHERE INTERVAL_END > @since AND INTERVAL_END <= @until
  AND STRPOS(TEXT, @marker) > 0
ORDER BY INTERVAL_END, TEXT_FINGERPRINT
```

A separate `PROFILE` control mixed an explicit generated-looking name
bound to `73` with a literal. Both engines returned `73, 31` and
allocated `@_auto_p0_int64_0_` for the literal, and an uppercase
explicit name produced the same collision avoidance. With `OFF`, the
explicit name still worked and `31` remained a constant. This shows the
spelling is usable in these cases, while treating the generated spelling
as an observation of these runtimes.
[Named query parameters](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/lexical#named_query_parameters)

```sql
@{AUTO_PARAMETER='ON'} SELECT @_auto_p0_int64_ AS supplied, 31 AS literal
```

### Automatic parameter names by type

A December 6–7 JST follow-up ran read-only GoogleSQL queries on managed
Spanner and Omni `2026.r4-lts.3` on `linux/arm64`. The
[type matrix](evidence/auto-parameter-types-20261207/type-matrix.tsv)
contains 286 paired `PROFILE` cases with matching status, result types,
and parameter names. The 37 custom-bundle cases in that matrix ran on
Omni. Both engines ran the subsequent built-in PROTO controls.

| Scope | Observed type names in generated parameters |
| --- | --- |
| Both engines | `bool`, `bytes`, `date`, `float32`, `float64`, `int64`, `interval`, `json`, `numeric`, `string`, `timestamp`, `uuid`, `array`, `struct`, `proto` |
| Omni with a custom bundle | `enum` |

A generated name such as `@_auto_p0_int64_` reflects the
parameterized expression. For example, `INTERVAL 3 DAY` replaces the
integer `3`, a range-style interval literal uses `interval`, and
`PARSE_JSON('…')` replaces its string argument. A folded literal array
uses `array` regardless of its element type. For
`ARRAY<INTERVAL>[INTERVAL 3 DAY, INTERVAL 4 DAY]`, two `int64` parameters
represent the individual magnitudes. A `STRUCT` literal used through field access produced
`struct`. No generated parameter name was observed in `PROFILE` for the
tested typed `NULL` values. The graph controls
without `LIMIT` produced no auto names for graph elements or paths.
Returning `TOKENLIST` directly was rejected (`InvalidArgument`). The
successful `DEBUG_TOKENLIST`-wrapped queries kept their string
literal and produced no generated parameters.

The [13 collision controls](evidence/auto-parameter-types-20261207/observations.json)
matched on both engines. With the base spelling occupied, the generator
picked the lowest available suffix `0_`, `1_`, `2_`, and so on, through
`10_` when `0_` to `9_` were all occupied, and reused a gap at `1_` even
with `2_` occupied. Case variants took the same slot. Repeating an
explicit parameter reference used one name. Separate literal positions
received separate candidates. This naming pattern is an
observation from these runtimes.

```sql
-- Bind the two explicit names to INT64 values 73 and 74.
-- Before
@{AUTO_PARAMETER='ON'} SELECT @_auto_p0_int64_, @_auto_p0_int64_0_, 31;
-- PROFILE also reports this generated parameter for the final literal.
-- @_auto_p0_int64_1_
```

#### PROTO and ARRAY before and after rewriting

The built-in `google.protobuf.Timestamp` worked in both test databases
without adding a PROTO bundle. The 32 PROTO and 20 array `PROFILE` cases
matched in status, types, parameter names, and returned values. A
separate replay captured 14 PROTO and six array rewrites from
`QUERY_STATS_TOP_MINUTE.TEXT`, with matching text and fingerprint in
both environments. The SQL files below remove only the capture marker
and use semicolons as display delimiters.

- [PROTO before and after](evidence/auto-parameter-types-20261207/proto-before-after.sql)
  includes both `NEW` forms, `SELECT AS` in a subquery, inferred
  construction, explicit casts, and the collision control.
- [ARRAY before and after](evidence/auto-parameter-types-20261207/array-before-after.sql)
  includes literal coercion, element casts, empty and `NULL` arrays, and
  the rejected bulk casts.

With an explicit cast from proto text or wire bytes, the input was
parameterized as `string` or `bytes`. With an already typed context
using `COALESCE`, either literal was coerced to a `PROTO` parameter.
The replay also supplied the first spelling explicitly and observed
`@_auto_p0_proto_0_` for the generated parameter.

```sql
-- Before
@{AUTO_PARAMETER='ON'} SELECT CAST('seconds: 31' AS `google.protobuf.Timestamp`) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`) AS p;

-- Before
@{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), 'seconds: 31') AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), @_auto_p0_proto_) AS p;
```

Bulk casts from `ARRAY<STRING>` and `ARRAY<BYTES>` to `ARRAY<PROTO>`
returned `InvalidArgument`, including the tested `SAFE_CAST` from
`ARRAY<STRING>`. The typed array constructor coerced each literal and
allowed one parameter for the whole array. Individual explicit casts
parameterized their input literals separately.

```sql
-- Before
@{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>['seconds: 31', 'seconds: 37'] AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_ AS probe_value;

-- Before
@{AUTO_PARAMETER='ON'} SELECT [CAST('seconds: 31' AS `google.protobuf.Timestamp`), CAST('seconds: 37' AS `google.protobuf.Timestamp`)] AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT [CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`), CAST(@_auto_p1_string_ AS `google.protobuf.Timestamp`)] AS probe_value;
```

A same-type cast and `CAST([] AS ARRAY<…>)` also produced one array
parameter. `CAST(NULL AS ARRAY<…>)` kept the typed `NULL` expression. The [observations](evidence/auto-parameter-types-20261207/observations.json)
retain wire values, bindings, and the Omni-only `User` and nested
`Order` controls. `SELECT AS typename` succeeded in a subquery. The
top-level value table returned `Unimplemented` in the probe.
[PROTO constructors](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-types#constructing_a_proto)
and [array cast rules](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/conversion_functions#cast_as_array).

## Documentation mirror checks

The [mirror comparison](https://github.com/apstndb/spanner-docs-mirror/compare/dd0965a4c42deb097a71025b29234d0309c5d45f...ebc4d5310109ba51b4b9216468e7d17311e46762)
covers four December 2–5 UTC commits and 64 paths, including 46 managed
documentation paths and 14 Omni documentation paths. Managed release
notes add GA for visual graph modeling and a client-library fix. Other
changes cover SDK setup, FK and index eligibility, query statistics,
timestamp pushdown, queues, types, and search-index DDL. The Omni
release-note changes describe Azure deployment and the r4 LTS.3 and
r5.2 patches. The managed checks below exercise SQL behavior on the
test database, including cases described in the changed references.

- A forced two-column `NULL_FILTERED` index with a parameter array
  required an explicit `IS NOT NULL` on both nullable columns in
  this fixture. The scalar `IN (@x)` control worked with just the
  guard on the other nullable column. The base-table query returned
  both matching first names, including the row with a NULL last name.
  For each forced composite FK backing index, a guard on `Y` alone
  (`Y IS NOT NULL`) was rejected. Adding `X IS NOT NULL` made the
  lookup succeed. The FK probe covered these two forms.
  [Secondary indexes](https://docs.cloud.google.com/spanner/docs/secondary-indexes#null-indexing-disable)
- `CREATE SEARCH INDEX IF NOT EXISTS` returned `InvalidArgument`.
  Plain `CREATE SEARCH INDEX` and `DROP SEARCH INDEX IF EXISTS`
  succeeded. The latter also succeeded after the index was absent.
- The timestamp-pushdown hint was accepted as omitted, `TRUE`, and
  `FALSE` on a non-tiered control. That check covers hint admission
  and result equality. A spill-policy fixture is needed to measure
  SSD and HDD reads.
  [Timestamp predicate pushdown](https://docs.cloud.google.com/spanner/docs/sql-best-practices#optimize-timestamp-predicate-pushdown).
  The [December 7 replay](timestamp-condition-20261207.md) measures rows
  scanned with a commit timestamp predicate on non-tiered data.
- The UUID comparison with a string literal and the
  array-of-STRUCT-of-array example succeeded. The typed STRUCT
  constructor with an input alias failed. The locality-group
  table-size catalog included `USED_SSD_BYTES` and `USED_HDD_BYTES`
  and omitted a combined `USED_BYTES` column.

Ordinary DML, batch DML, and partitioned DML produced four rows in
one managed minute bucket. Two tagged UPDATEs shared one
`QUERY` entry with execution count 2 and statement count 2. Two
untagged batches of two and three identical UPDATEs shared a
single entry with execution count 2, statement count 5,
`AVG_ROWS_WRITTEN=2.5`, `AVG_ROWS_SCANNED=2.5`, and
`TEXT_TRUNCATED=TRUE`. Each tagged partitioned UPDATE instead
had its own `PARTITIONED_QUERY` row and fingerprint. Both had count
1 and an empty reported request tag. These cases exercised an indexed
table. They do not isolate maintenance CPU from statement CPU.
[Query statistics for DML and batch DML](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics)

## Replay and cleanup

Use the Go workspace pinned at `b06d5ba` and the
[retained producers](evidence/managed-order-limit-20261206/) with managed
Application Default Credentials. Set `ORDER_REPLAY_DB` to the full
resource name of a newly created, empty, disposable GoogleSQL database
whose ID starts with `order161-`, and leave `SPANNER_EMULATOR_HOST` unset.
Copy the retained producers into a scratch directory, removing the
`.txt` suffix. From the repository root, use `go run` with the path
to each individual `.go` file. Run `profiles.go` first with
`PROFILE_ROWS=3`, then with that variable unset. Run `locks.go` next
with `LOCK_DESC_INDEX` unset, then with `LOCK_DESC_INDEX=1`. The probe
recreates the test table for each layout. In this capture, after the
`PROFILE` and lock phase finished at `03:02:26Z` (`managed.replay_end_utc`),
`tagcheck.go`, `tagscan.go`, and `mirror-probe.go` overlapped against the
same database. Those statistics checks may also be launched separately,
allowing completed minute buckets to become visible.

The disposable database was deleted and a subsequent describe returned
`NOT_FOUND`.
