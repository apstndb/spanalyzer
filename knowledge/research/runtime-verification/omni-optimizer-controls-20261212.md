---
type: Research Note
title: When does a v5 request use v4, and when does v5 scan the table?
description: GoogleSQL replay on managed Spanner and Omni, PostgreSQL controls on Omni, and checks of optimizer versions, hints, JDBC and statistics packages.
tags: [managed-spanner, spanner-omni, optimizer, statistics, profile, jdbc]
status: draft
sources:
  - id: php-options-json
    resource: evidence/omni-optimizer-controls-20261212/php.json
    title: PHP optimizer settings, transport capture and effective options by dialect
  - id: schema-selection-json
    resource: evidence/omni-optimizer-controls-20261212/schemas.json
    title: Schema and index DDL, seeds, SQL and replay checks
  - id: schema-selection-csv
    resource: evidence/omni-optimizer-controls-20261212/schemas.csv
    title: Access paths and effective versions by schema
  - id: skew-controls-json
    resource: evidence/omni-optimizer-controls-20261212/factor.json
    title: Ten controlled distributions, SQL and live-row checks
  - id: skew-controls-csv
    resource: evidence/omni-optimizer-controls-20261212/factor.csv
    title: Index and scan counts by distribution and version
  - id: hint-controls-json
    resource: evidence/omni-optimizer-controls-20261212/bindings.json
    title: Four-package hint matrix and seek and residual expressions
  - id: hint-controls-csv
    resource: evidence/omni-optimizer-controls-20261212/bindings.csv
    title: Per-query expression references before and after restart
  - id: direct-dotnet-json
    resource: evidence/omni-optimizer-controls-20261212/dotnet.json
    title: Direct session creation and optimizer settings with the C# clients
  - id: early-reboot-json
    resource: evidence/omni-optimizer-controls-20261212/boundary.json
    title: Two restart points, SQL, bindings and scan patterns
  - id: early-reboot-csv
    resource: evidence/omni-optimizer-controls-20261212/boundary.csv
    title: Scan patterns before and after each server restart
  - id: elapsed-replay-json
    resource: evidence/omni-optimizer-controls-20261212/age.json
    title: Six sample times after restoring the original rows
  - id: elapsed-replay-csv
    resource: evidence/omni-optimizer-controls-20261212/age.csv
    title: Explicit package matches and automatic choices without a restart
  - id: restart-procedure
    resource: evidence/omni-optimizer-controls-20261212/replan.json
    title: Server restarts, retained package names, SQL and cache observations
  - id: restart-scans
    resource: evidence/omni-optimizer-controls-20261212/replan.csv
    title: Access paths and plan identifiers across three server starts
  - id: rules-inputs
    resource: evidence/omni-optimizer-controls-20261212/rules.json
    title: Two-table seed, ANALYZE timings, version requests, SQL and plan details
  - id: rules-measurements
    resource: evidence/omni-optimizer-controls-20261212/rules.csv
    title: Index choices and row counts across 19 statistics packages per dialect
  - id: columnar-inputs
    resource: evidence/omni-optimizer-controls-20261212/readshare.json
    title: Columnar read workloads and compaction controls
  - id: columnar-pairs
    resource: evidence/omni-optimizer-controls-20261212/readshare.csv
    title: Scan format, PROFILE byte counters and tagged read shares
  - id: columnar-monitoring
    resource: https://docs.cloud.google.com/spanner/docs/monitor-columnar-engine
    title: Monitoring columnar read share
  - id: adoption-json
    resource: evidence/omni-optimizer-controls-20261212/adoption.json
    title: Package adoption inputs and timing references
  - id: adoption-csv
    resource: evidence/omni-optimizer-controls-20261212/adoption.csv
    title: Reported packages and observed plan transitions
  - id: adoption-cte-csv
    resource: evidence/omni-optimizer-controls-20261212/adoption-cte.csv
    title: Referenced CTE with pinned and automatic packages
  - id: adoption-clients-csv
    resource: evidence/omni-optimizer-controls-20261212/adoption-clients.csv
    title: Java defaults and Ruby and C# query option replays
  - id: ndv-scan-inputs
    resource: evidence/omni-optimizer-controls-20261212/ndv-scan.json
    title: Self-join scan hint controls and predicate positions
  - id: ndv-scan-observations
    resource: evidence/omni-optimizer-controls-20261212/ndv-scan.csv
    title: Scan hint acceptance under alternating NDV distributions
  - id: optimizer-scan-inputs
    resource: evidence/omni-optimizer-controls-20261212/scans.json
    title: Scan and execution method inputs and relational paths
  - id: optimizer-scan-pairs
    resource: evidence/omni-optimizer-controls-20261212/scans.csv
    title: Scan and execution method observations by package and version
  - id: optimizer-bucket-replay
    resource: evidence/omni-optimizer-controls-20261212/buckets.json
    title: Single changes to optimizer settings across four minutes
  - id: optimizer-bucket-observations
    resource: evidence/omni-optimizer-controls-20261212/buckets.csv
    title: Query settings and scan counts in one-minute and ten-minute windows
  - id: mode-observations
    resource: evidence/omni-optimizer-controls-20261212/modes.json
    title: Effective settings by query mode and minute statistics by tag
  - id: mode-reference
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/QueryMode
    title: ExecuteSql query modes
  - id: minute-reference
    resource: https://docs.cloud.google.com/spanner/docs/introspection/query-statistics
    title: Query statistics and grouping
  - id: expression-json
    resource: evidence/omni-optimizer-controls-20261212/expression.json
    title: Computed column fixtures and queries
  - id: expression-csv
    resource: evidence/omni-optimizer-controls-20261212/expression.csv
    title: Scan targets and rows by optimizer version
  - id: prefix-json
    resource: evidence/omni-optimizer-controls-20261212/prefix.json
    title: Prefix predicate statements and bindings
  - id: prefix-csv
    resource: evidence/omni-optimizer-controls-20261212/prefix.csv
    title: Prefix plan excerpts and row counts
  - id: timing-json
    resource: evidence/omni-optimizer-controls-20261212/timing.json
    title: Paired PROFILE measurements for v1 and v2
  - id: timing-csv
    resource: evidence/omni-optimizer-controls-20261212/timing.csv
    title: CPU and elapsed time comparisons
  - id: version-matrix
    resource: evidence/omni-optimizer-controls-20261212/versions.json
    title: Version aliases, catalog snapshots and CTE profiles across eight Omni images
  - id: package-observations
    resource: evidence/omni-statistics-lifecycle-20261212/packages.json
    title: DDL progress, pin changes, query selection and version catalog rows
  - id: overview
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/overview
    title: Query optimizer overview
  - id: settings
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer
    title: Manage the query optimizer
  - id: history
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/versions
    title: Spanner query optimizer versions
  - id: catalog
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/version-statistics
    title: Query optimizer version statistics
  - id: cli-output
    resource: evidence/omni-optimizer-controls-20261212/cli.json
    title: Local Cloud CLI inputs and paired PROFILE outputs
  - id: jdbc
    resource: https://docs.cloud.google.com/spanner/docs/jdbc-session-mgmt-commands
    title: JDBC session management commands
  - id: inputs
    resource: evidence/omni-optimizer-controls-20261212/fixture.json
    title: Ordered inputs and query options
  - id: results
    resource: evidence/omni-optimizer-controls-20261212/matrix.csv
    title: GoogleSQL scan counts and effective versions
  - id: runtime
    resource: evidence/omni-optimizer-controls-20261212/runs.json
    title: Runtime digests, statistics names and checks
  - id: clients
    resource: evidence/omni-optimizer-controls-20261212/options.json
    title: Dialect, JDBC and package adoption controls
  - id: replay
    resource: evidence/omni-optimizer-controls-20261212/replay.json
    title: Matched SQL, packages and runtime checks
  - id: scans
    resource: evidence/omni-optimizer-controls-20261212/replay.csv
    title: Effective versions and physical scan targets by run
  - id: layers
    resource: evidence/omni-optimizer-controls-20261212/client-settings.csv
    title: Version and package precedence in Python and Node.js
  - id: pin
    resource: evidence/omni-optimizer-controls-20261212/client-checks.json
    title: Database pin timeline and statement hint controls
  - id: wide
    resource: evidence/omni-optimizer-controls-20261212/union.json
    title: Seed phases, SQL templates and package names for index unions and hash joins
  - id: union
    resource: evidence/omni-optimizer-controls-20261212/union.csv
    title: Index union plans and per-scan reads
  - id: hash
    resource: evidence/omni-optimizer-controls-20261212/hash-join.csv
    title: Hash join probe scans and disk use
  - id: distributed
    resource: https://docs.cloud.google.com/spanner/docs/query-operators-distributed
    title: Distributed merge union
  - id: ordering
    resource: evidence/omni-optimizer-controls-20261212/sort.json
    title: Ordering and key predicates with union metadata and sort references
  - id: ordering-scans
    resource: evidence/omni-optimizer-controls-20261212/sort.csv
    title: Operators and scan counters by package and version
---

# When does a v5 request use v4, and when does v5 scan the table?

On December 12, 2026 JST, both Omni `2026.r4-lts.3` and `2026.r6.1` reported optimizer **v4 for some GoogleSQL requests specifying v5**. Requesting v5 and adding the same version as a statement hint could change both the effective version and the work performed. Check the version and statistics package in PROFILE before comparing costs.

## Separate the v5 request from the v5 scan

On December 12, 2026 JST, managed Spanner and Omni r6.1 agreed on the effective optimizer version in all 408 GoogleSQL comparisons.

With the API set to v5 and no version hint, 22 of 60 GoogleSQL PROFILEs on each engine reported v4. These were the queries that read from a CTE and the five DML forms, repeated across package settings. An unused CTE, a derived table and an `IN` subquery in a plain SELECT kept v5.

The table uses `full` statistics. Each cell shows rows scanned with the API set to v5, first alone and then with a v5 statement hint. Both GoogleSQL engines went from v4 to v5 in these cases. Omni PostgreSQL reported v5 both times. None of its 60 API v5 requests without a version hint returned v4. With v5 set in both the API and the statement, all 60 requests per completed run reported v5. The 22 GoogleSQL cases split into 12 CTE and 10 DML observations.

| SQL shape | Managed and Omni GoogleSQL | Omni PostgreSQL |
| --- | ---: | ---: |
| `wrap` — put the join count in X | 12,120 → 130 | 130 → 130 |
| `cte` — put only the Docs projection in X | 12,120 → 12,120 | 12,120 → 12,120 |
| `upd-in` and `del-in`, each | 12,010 → 130 | 130 → 130 |
| `tiny.join` — join X back to tiny | 3 → 6 | 6 → 6 |

```sql
WITH X AS (SELECT COUNT(*) AS n FROM Docs l JOIN KeysT s ON l.G=s.G) SELECT n FROM X;
WITH X AS (SELECT G FROM Docs) SELECT COUNT(*) FROM X l JOIN KeysT s ON l.G=s.G
```

Both queries return 120. An optimizer version change alone does not predict how much scan work a query performs. In GoogleSQL the hint changed the effective version of both, but only the first switched from scanning ByG to starting with KeysT. In the three-row join the scan count even rose.

### Non-covering lookups stayed on v5

See also the [independent Choice example](omni-statistics-lifecycle-20261212.md#a-full-scan-confined-to-v5). On Omni, using statistics built before index creation produced a v5 full scan even when both indexes were available.

```sql
SELECT Id,V FROM Docs WHERE K='k01234';
SELECT Id,V FROM Docs WHERE G=111
```

Each cell below gives the K lookup followed by the G lookup. A count of 2 means one ByK entry plus one Docs row. A count of 24 means twelve ByG entries plus twelve Docs rows. A count of 12,000 here means a full table scan of Docs.

| Package and runtime | v1–v3 | v4 | v5 | v6–v9 |
| --- | ---: | ---: | ---: | ---: |
| `small`, all completed runs | 12,000 / 12,000 | 2 / 24 | 12,000 / 12,000 | 2 / 24 |
| `full`, managed GoogleSQL | 2 / 24 | 2 / 24 | 2 / 24 | 2 / 24 |
| `full`, Omni in both dialects | 2 / 24 | 2 / 24 | 12,000 / 12,000 | 2 / 24 |

Managed GoogleSQL used `ByK` or `ByG` and fetched matching rows from `Docs` at v5 with `full`. The covering control (`SELECT Id` for the same K) read one entry throughout. With `full`, the two non-covering lookups account for all 16 differences in GoogleSQL scan totals across 408 comparisons. Each lookup ran with automatic parameterization left at its default or set to OFF, with and without the v5 hint, twice per combination. All 408 effective versions, returned multisets and affected counts matched across engines. Normalized plans differed in 68 comparisons. Beyond the 16 lookup cases, 52 UPDATE or DELETE pairs had the same scan targets and totals but a different position for `Serialize Result` in the list of relational nodes. Because each engine generated its own statistics packages, these observations do not identify which optimizer or statistics detail caused the difference.

### Reproduce the replay

Use the [replay inputs and package names](evidence/omni-optimizer-controls-20261212/replay.json) with the [seed intervals](evidence/omni-optimizer-controls-20261212/fixture.json). Insert KeysT and the first ten Docs rows, retain the `small` package, then append the remaining rows and retain `full`. For PostgreSQL use the same initial values and append 3,990, 4,000 and 4,000 rows in three Mutation API commits, as verified on Omni. For the combined PostgreSQL hint use `/*@OPTIMIZER_VERSION=5, AUTO_PARAMETER=OFF*/`. A separate preflight with API v4 returned v5 with this spelling. Explicitly request each retained package by name. Run the main blocks before creating and populating tiny. Do not analyze again. The tiny block alternates `full` and an omitted package. Managed GoogleSQL returned an empty name 24 times and `small` 12 times when omitted. An empty name cannot identify a package.

Each completed run contains 336 main and 72 tiny pairs. Read [observations](evidence/omni-optimizer-controls-20261212/replay.csv) by run, section and zero-based ID. Slashes group identical observations or list scan targets in plan order. `all` means every run listed in the replay inputs. Targets include only table and index scans, lowercased, with `*` for a full scan of that target. The version, package and scan total come from PROFILE. All 372 explicit selections in each run returned the requested package name. Each PLAN matched its paired PROFILE after removing node execution statistics and sorting JSON object keys. DML ran in separate rolled-back transactions. Checks before and after the trials found 12,000 rows, 12,000 distinct K values, 1,000 distinct G values and zero sum of V.

Before seeding, managed PostgreSQL listed v1 through v9 in `spanner_sys.supported_optimizer_versions`, including v5, with v9 as the default. The version rows and first seed check matched Omni PostgreSQL. Both had 10 Docs rows with 10 distinct K and G values each, zero sum of V and keys from `k00001` to `k00010`. Managed PostgreSQL stopped during the first 3,990-row append. The multi-row INSERT returned `DeadlineExceeded` after the ten-row package had been created and before any comparison, as it did on the initial Omni PostgreSQL attempt. Both managed databases were deleted and checked for absence. The managed PostgreSQL results remain open.

## Isolate the version change on Omni

Use a table `tiny(id, k)` with an integer primary key on `id` and rows `(1,1), (2,1), (3,2)`. Set `optimizer_version` to `5` in the query options. Each query returns 3.

```sql
WITH X AS (SELECT * FROM tiny) SELECT COUNT(*) FROM X
```

| r6.1 control | GoogleSQL PROFILE | PostgreSQL PROFILE |
| --- | ---: | ---: |
| Read directly from tiny | 5 | 5 |
| Declare X but read from tiny | 5 | 5 |
| Read from a derived table | 5 | 5 |
| Read from X, join X to tiny, or join X to itself | 4 | 5 |
| Also set the v5 statement hint | 5 | 5 |

Prefix the statement with `@{OPTIMIZER_VERSION=5}` for GoogleSQL or `/*@OPTIMIZER_VERSION=5*/` for PostgreSQL. The Go probe varied six SQL forms, six request/hint combinations and two package settings in both dialects (144 PROFILE calls). The split persisted with and without an explicit retained package. JDBC reproduced it for the single-reference query. The plan does not explain the internal version choice.

With current statistics in the larger GoogleSQL fixture, the two forms below each affected 120 rows. We rolled back every trial.

```sql
UPDATE Docs SET V=1 WHERE G IN (SELECT G FROM KeysT) THEN RETURN Id;
DELETE FROM Docs WHERE G IN (SELECT G FROM KeysT) THEN RETURN Id
```

| Request | Hint | Effective | Scanned per statement |
| --- | --- | ---: | ---: |
| 5 | omitted | 4 | 12,010 |
| 5 | 5 | 5 | 130 |

The same version change appeared for a single-row insert and simple updates and deletes. The scan counts above are specific to the subqueries. The non-covering lookup below stayed on v5 and read 12,000 rows with or without the v5 hint.

## Vary the statistics while keeping all 12,000 rows on Omni

`small` was built when Docs contained 10 rows. `full` was built after appending 11,990 more. The schema and all 12,000 rows stayed fixed during the comparison. No query forced an index.

| Query and package | v1–v3 | v4 | v5 | v6–v9 |
| --- | ---: | ---: | ---: | ---: |
| `noncover`, small | 12,000 | 2 | 12,000 | 2 |
| `noncover`, full | 2 | 2 | 12,000 | 2 |
| `sort`, small | 2,111 | 2,111 | 2,111 | 2,111 |
| `sort`, full | 24 | 2,111 | 2,111 | 2,111 |
| `join`, small | 12,120 | 12,120 | 12,120 | 12,120 |
| `join`, full | 12,120 | 12,120 | 130 | 130 |

```sql
@{AUTO_PARAMETER='OFF'} SELECT Id,V FROM Docs WHERE K='k01234';
SELECT Id,K FROM Docs WHERE G=111 ORDER BY K LIMIT 3;
SELECT COUNT(*) FROM Docs l JOIN KeysT s ON l.G=s.G
```

The two-row path reads the `ByK` entry and fetches `V` from Docs. Selecting only `Id` makes the lookup covering and reads one entry throughout. For `sort`, reading in `ByK` order avoids a sort but examines 2,111 entries to find three matches. The other plan reads 12 `ByG` entries and 12 base rows. For `join`, the 130-row path starts with the ten KeysT rows. These are scan counts. No latency ranking follows from them.

## What the version history did and did not predict

- **v1 and v2.** The 19 queries in batch 1 had identical normalized plans across v1 and v2 for both packages. The redundant left join was already absent at v1. With `AUTO_PARAMETER='OFF'`, `K LIKE 'k012%'`, `STARTS_WITH(K,'k012')` and the equivalent half-open range read 100 entries. `REGEXP_CONTAINS(K,'^k012')` and `K LIKE @p` with the same prefix pattern read 12,000 for the same 100 IDs. All nine versions gave these counts for the unforced queries and the bare regex prefix tested here. The [r6.1 regex replay](omni-optimizer-patterns-20261213.md#why-a-bare-prefix-can-still-scan-the-index) separates the effect of anchoring the pattern from forcing the same index. The unforced bare prefix still scanned every entry on the second fixture. The ordered five-group LIMIT read 73 rows both with and without the tested parameter function. The [prefix comparison](#prefix-matching-at-v2) checks the rewrite separately on a different fixture.
- **v3 to v5.** The small-package lookup is consistent with the documented v4 preference for a leading index key. The sort example shows why fewer scanned rows cannot be assumed for every new version. The [NDV replay](ndv-index-choice-20261212.md) covers the separate v4 to v5 join boundary.
- **v6 to v9.** The [earlier 59-query comparison](omni-optimizer-statistics-matrix-20261212.md) and the present cases sample DML, seeks, joins, grouping and limits. They do not quantify distributed traffic, estimation error or the general performance effect of changes to CTEs and large IN lists. A feature listed under a version need not first appear there in a modern binary.

### Checks by optimizer version

For every release-history entry, see [Spanner query optimizer versions and observed behavior](optimizer-version-history.md). The table below summarizes the December 12 controls.

Use the [version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions) to choose controls. The examples below measure selected behaviors on Omni. A version boundary in one fixture cannot identify the internal cost rule.

| Version | What the comparison established | Limit or counterexample |
| --- | --- | --- |
| v1 | [Statistics changed index selection](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) even at v1. | The chosen index read 9,010 rows where the forced alternative read 20. |
| v2 | The [literal prefix](#prefix-matching-at-v2) on `LOWER(firstname)` dropped from 10,000 reads to 100. | Binding the pattern kept 10,000 reads. |
| v3 | The [Concerts join](omni-optimizer-joins-20261212.md#which-calculations-move-before-the-join-at-v3) sent a count in place of ticket prices. | All versions still read 20,000 rows. |
| v4 | [Single-pass hash join](#when-does-a-hash-join-read-the-probe-side-twice) succeeded after v3 rejected the hint. | The second probe scan depended on payload size and execution mode. |
| v5 | [The bound self-join](ndv-index-choice-20261212.md#same-packages-across-staggered-restarts) first switched indexes with S1 at v5 in the initial runs. | After restarting r6.1, S1 already gave 50,010 reads at v4. Separately, [a v5 table scan](#non-covering-lookups-stayed-on-v5) can occur with effective v5. |
| v6 | With a [full outer join](omni-optimizer-joins-20261212.md#a-limit-on-each-lookup-at-v6), a local limit reduced child reads from 12,000 to 360. | This is one branch of the join. Other scans contributed to the total. |
| v7 | [Index union](#when-does-an-index-union-read-fewer-rows) replaced a table scan in 18 of 24 unforced comparisons. | Six kept the table scan. |
| v8 | The [three-way join](omni-optimizer-statistics-matrix-20261212.md#version-boundaries-and-release-history) read 140 rows with the explicit package, down from 13,120 at v7. | [Large IN lists](omni-large-in-20261212.md) showed no repeatable cached speedup in 16 cases. |
| v9 | The [wide projection](omni-optimizer-joins-20261212.md#which-fields-reach-the-map-side-at-v9) reduced five batch fields to two. | Both versions read 128 rows. The 954 v8 and v9 index union comparisons also showed no plan or scan difference. |

## Same rows, different packages

On Omni `2026.r6.1`, repeating `ANALYZE` yielded packages that selected different access paths without any writes to either table. Under optimizer `v1`, a `UNION ALL` requiring `payload` scanned both 10,000-row tables with `S5`, and selecting `S6` read 10 index entries and 5 base rows per branch. The visible rows matched at both builds, and both queries returned the same 10 rows including duplicates. A join on `a` and `b` moved in the opposite direction. At `v5`, `S5` read 110 rows while `S6` read 50,010 for the same count of 50. These differences persisted after opening new sessions in both dialects.

```sql
-- Bind p1=1 and p2=1.
SELECT id,LENGTH(payload) FROM alpha WHERE a=@p1 AND b=@p2
UNION ALL
SELECT id,LENGTH(payload) FROM bravo WHERE a=@p1 AND b=@p2;

-- Bind p1=1 and p2=10.
SELECT COUNT(*) FROM alpha x JOIN bravo y
ON x.a=y.a AND x.b=y.b WHERE x.id BETWEEN @p1 AND @p2;
```

The first query used `alphabya` and `bravobya` under S6. The second read ten outer rows with both packages, then 100 entries in `bravobya` under S5 or 50,000 in `bravobyb` under S6. The index on each column stores the other column. Removing `LENGTH(payload)` from both branches let the covering indexes answer the first query in 20 reads at v1 with every package from S1 to S7 in the original rerun block. The [restart control](#replaying-retained-packages-after-a-restart) uses a separate build sequence.

We then held both tables fixed under the opposite distribution. Across two runs of three consecutive builds (`S8` through `S10` and `S11` through `S13`), the `v1` query read 20,000, 30, and 30 rows in package creation order. Deferring all retention changes in the second run until after the third `ANALYZE` rules out intervening `ALTER STATISTICS` statements as a necessary condition. The observed plans do not expose sampling, internal statistics, or a timing rule.

A third sequence rules out a fixed first-build effect. S14 through S17 each read 20,000 rows, including S16 after an 18-second pause. S18 and S19 each read 30 after a 61-second pause before S18. There was less than a second between observing completion and submitting the next request within each of the three pairs. The results do not establish a wait threshold. Both dialects shared one server.

### Replaying retained packages after a restart

On Omni `2026.r6.1`, selecting the same named statistics package and optimizer version did not reproduce the same access path across a server restart. After the first restart, scan totals differed for 14 of the 35 combinations in each dialect. After the second, all 35 matched the first restart. The `S5` and `S6` differences disappeared for both the `v1` non-covering union and the `v5` join.

| Query | Initial S5 | Initial S6 | After either restart, S5 and S6 |
| --- | ---: | ---: | ---: |
| Covering union, v1 | 20 | 20 | 10,000 |
| Union with payload, v1 | 20,000 | 30 | 20,000 |
| Union with payload, v4 | 30 | 30 | 10,010 |
| Join, v5 or v9 | 110 | 50,010 | 50,010 |

The table counts scanned rows. After restart the covering union read 5,000 entries from each index on `b`. The v4 union fetched another five rows per table. The join read ten outer rows and 50,000 entries from `bravobyb`. All result multisets matched the seed.

This was a separate build of S1 through S7 in each dialect. Restore both tables to S3 after S7, then run the five query and version pairs above against each retained package with explicit query options. Restart the same container twice without rebuilding statistics or writing rows. At every pass, check the database creation time, DDL, retained names and all 10,000 rows per table. Verify the effective version and package on every PROFILE. The [replay inputs](evidence/omni-optimizer-controls-20261212/replan.json) give the SQL, bindings, package order and RPC order. The [35 comparisons](evidence/omni-optimizer-controls-20261212/replan.csv) combine matching scan counts across dialects and keep separate plan identifiers. For example, the GoogleSQL S3 join at v5 and v9 changed variable names while retaining the same scan targets and counts.

For each combination, the first `PROFILE` reported `query_plan_creation_time`. Three repeats, including two in another session, reported `query_plan_cached=true` and scanned the same number of rows within that block. Reversing package order and adding output aliases after the restart yielded the same scan counts. These checks separate the observed change from simple reuse of an already cached query plan, without isolating server state, elapsed time, or statistics loading as a cause. Both dialects shared a single process.

### Waiting without a restart

On a separate Omni `2026.r6.1` run with no restart, all 35 explicit package, query, and version combinations in each dialect kept their initial scan targets and totals through the final 615-second pass, including SQL with fresh output aliases. The initial counts reproduced the pre-restart comparison, including the `S5` and `S6` differences.

When the package was omitted, the reported name was initially empty. The 270-second pass observed both `S3` and `S4`, and by the 405-second pass all unpinned controls reported `S7`. For the fixed `v1` union with `payload`, the first `PROFILE` at 270 and 405 seconds reported `query_plan_cached=true` both times, yet scanned rows changed from 20,000 to 30 as the reported package changed from `S3` to `S7`. A cache hit alone does not identify which plan ran, and these sampled offsets only bound the observed transitions.

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview) allows up to ten minutes for a new package to affect planning. Here the six passes started at scheduled offsets of 0, 65, 145, 270, 405 and 615 seconds from restoring both tables to S3. The last pass began over ten minutes after the S7 operation ended. In each dialect, 30 of the 35 explicit requests with a new alias then reported plan creation time on their first PROFILE. The other five reported a cache hit for S7. Earlier in that pass, the same five queries with the package omitted had already selected S7. At 405 seconds the order was reversed, and the five omitted controls were the ones reporting cache hits. The runs used separate sets of packages, so elapsed time alone did not reproduce the restart observation here. The comparison cannot identify an internal cause.

Use the [timing and replay inputs](evidence/omni-optimizer-controls-20261212/age.json) with the preceding restart fixture. The [observations](evidence/omni-optimizer-controls-20261212/age.csv) compare 840 explicit and 120 omitted request groups across both dialects. Each request group consists of a PROFILE, a PLAN and another PROFILE. Both profiles matched the PLAN after excluding execution statistics and returned the expected multiset. The two match columns compare ordered scan targets and counts with the initial and post-restart columns in the separate experiment.

### Restarting before the fourth build

In a separate build sequence on Omni `2026.r6.1`, we restarted the server after `S3` and again after `S7`. With the same live `S3` rows, the first restart changed scan targets or counts in 20 of 42 GoogleSQL cases and 22 of 42 PostgreSQL cases. All 42 cases per dialect then remained unchanged when measured again after four more builds and a reset to the `S3` rows, before the second restart.

For the single-table queries at `v1` and `v4`, `S1` and `S2` initially selected the index on `a` for both tables. After the first restart, `S1` used `b` for both tables, whereas `S2` used `a` for `alpha` and `b` for `bravo`. On the live rows, switching to `b` changed the scan from 10 to 5,000 entries. In this experiment, a named package and a fixed optimizer version alone did not guarantee a repeatable access path.

| Packages | Index on alpha and bravo before the first restart | After the first restart | Before the second restart | After the second restart |
| --- | --- | --- | --- | --- |
| S1 | a, a | b, b | b, b | b, b |
| S2 | a, a | a, b | a, b | a, b |
| S3 | a, a | a, a | a, a | a, a |
| S4 | Not built | Not built | a, a | a, b |
| S5 and S6 | Not built | Not built | a, a | b, b |
| S7 | Not built | Not built | a, a | b, a |

The table covers the single-table queries only. After the second restart each chosen index led with the column that had 1,000 distinct values at build time. That column also had fewer matches for 1 at build time. This fixture cannot separate those two effects.

Across all queries the second restart changed 40 of 98 GoogleSQL cases and 38 of 98 PostgreSQL cases. The only cross-dialect differences were the two branch orders of the v1 union projecting payload length under S3. Between restarts, GoogleSQL scanned 30 rows and PostgreSQL scanned 20,000. Both scanned 20,000 after the second restart. All 35 cases per dialect shared with the [previous restart control](#replaying-retained-packages-after-a-restart) then matched its post-restart scan targets and counts. Package labels refer to build stages within each experiment. These observations do not establish how the server loads statistics.

Follow the [build sequence, SQL and bindings](evidence/omni-optimizer-controls-20261212/boundary.json) and compare the [four passes](evidence/omni-optimizer-controls-20261212/boundary.csv). Each of the 560 groups used PROFILE, PLAN and PROFILE in that order. After removing execution statistics, all three plans matched within each group. Both executions reported the requested version and package and returned the expected rows including duplicates.

### When distinct counts and value frequencies disagree

On Omni `2026.r6.1`, the same distinct counts led to different index choices. In packages `rc` and `cr`, both columns had 1,000 distinct values. After a server restart, at `v5` and `v9`, literal queries with `AUTO_PARAMETER=OFF` selected the index on the column where the requested value occurred 10 times at build time. The other column had 5,000 matches. Exchanging `1` and `1000` in the seed reversed that choice. Explicit binds without a hint kept `by_a`, as did both query forms at `v4`.

These are the index and rows scanned for `SELECT id FROM choice WHERE a=1 AND b=1` and its bound equivalent after the restart. The build columns give the number of distinct values and the number of rows equal to 1. Each package label identifies the distributions of A and B in that order.

| Package | A at build (distinct / matches) | B at build (distinct / matches) | Bound at v4, v5, v9 or literal OFF at v4 | Literal OFF at v5 and v9 |
| --- | ---: | ---: | --- | --- |
| `rc` | 1,000 / 10 | 1,000 / 5,000 | A, 10 | A, 10 |
| `cr` | 1,000 / 5,000 | 1,000 / 10 | A, 10 | B, 5,000 |
| `lc` | 2 / 10 | 1,000 / 5,000 | B, 5,000 | A, 10 |
| `cl` | 1,000 / 5,000 | 2 / 10 | A, 10 | B, 5,000 |

The last two rows put NDV and the frequency of 1 in conflict. For `lc`, the literal at v5 used the index with just two distinct keys. In the bound self-join on both columns, the inner scan used B for `lc` and A for `cl` at all three versions. Including ten outer rows, the join read 50,010 and 110 rows respectively and returned a count of 50.

Before the restart, all of those `rc` and `cr` queries used `by_a`. Across all 10 packages, the restart changed 19 of 150 scan patterns per dialect, and GoogleSQL and PostgreSQL agreed across all 300 comparisons. These observations show that distinct counts alone cannot predict the selected index here. The first run varied the query form and the hint together.

Of those 19 changes, 15 came from `hr`, where 1 and 1000 each appeared 5,000 times in A, and B had 1,000 distinct values with ten matches for 1. All 15 switched from A to B. The other four came from the two equal-NDV packages shown above.

Follow the [ten builds and SQL](evidence/omni-optimizer-controls-20261212/factor.json) and [scan comparison](evidence/omni-optimizer-controls-20261212/factor.csv). Restore the same 10,000 live rows without another `ANALYZE`. On those rows each probe value matches ten entries in A, 5,000 in B and five rows in both. Both dialects shared one server. Each of 1,200 groups checked both PROFILE result multisets and the reported version and package. The two plans matched the intervening PLAN after excluding execution statistics. This experiment does not expose the sampled histograms described in the [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#query-optimizer-statistics-packages).

#### Comparing literal and bound values under the same hint

In a fresh four-package run on Omni `2026.r6.1`, explicit binds kept their parameter references and selected the same index across all four `AUTO_PARAMETER` settings for each package and version within each pass. For literal SQL, `ON` generated two parameters and chose the same index as the bound query, whereas `AUTO`, `OFF`, and the omitted setting kept the constants in the seek and residual predicates. Both dialects agreed.

Before the restart, all queries in this run used `by_a`. After the restart, all 48 overlapping cases per dialect matched the scan targets and counts of the ten-package run, compared with 36 of 48 before the restart. At `v5` and `v9` with `rc` and `cr`, the index switched with the literal value under `AUTO`, `OFF`, and the omitted setting, whereas neither explicit binds nor literal `ON` showed that switch. The two runs used separate packages and different build orders.

For example, in `cr` after restart at v5, both forms of this GoogleSQL query returned IDs 1, 1001, 2001, 3001 and 4001. The first read 5,000 entries of `by_b` with `($b = 1)` in Seek Condition and `($a = 1)` in Residual Condition. The second read 10 entries of `by_a` with `($a = @_auto_p0_int64_)` in Seek Condition and `($b = @_auto_p1_int64_)` in Residual Condition.

```sql
@{AUTO_PARAMETER='AUTO'} SELECT id FROM choice WHERE a=1 AND b=1
```

```sql
@{AUTO_PARAMETER='ON'} SELECT id FROM choice WHERE a=1 AND b=1
```

Follow the [four-package replay](evidence/omni-optimizer-controls-20261212/bindings.json) and [condition matrix](evidence/omni-optimizer-controls-20261212/bindings.csv). Both dialects used a new set of packages built in order `rc`, `cr`, `lc`, `cl`. The 1,536 groups cover two values, two query forms, four hint settings, three versions, four packages, both dialects, two server starts and both package orders. For PostgreSQL use `/*@AUTO_PARAMETER='ON'*/`. The preliminary run with unquoted `ON` failed to parse in PostgreSQL and is excluded.

### Repeated predicates and derived tables

At `v1`, repeating a predicate with the same parameter left the normalized plan unchanged. Comparing the same column against two different parameters introduced a parameter equality into both `Split Range` and `Seek Condition`, even when the column was only stored in the index. With conflicting values, the query reported 0 scanned rows and the `Scan` node carried no execution statistics. Projecting `a+b` twice still produced two addition nodes, even when a subquery gave the sum a single alias, which leaves the number of runtime evaluations unknown.

```sql
SELECT id FROM alpha@{FORCE_INDEX=alphabyb}
WHERE a=@p1 AND b=@p2 AND a=@p3
```

With `p1=p2=1` and `p3=1`, the index on `b` read 5,000 entries for five IDs. With `p3=2`, the same plan read zero. The equality `@p1=@p3` appeared alongside `b=@p2` even though `a=@p1` remained a residual condition. Writing the parameter equality directly in place of the last predicate produced the same normalized plan across the guard block. This isolates a case where a seek condition includes a test on non-key inputs.

Two additional controls illustrate the [v1 optimizer rules](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-1).

- In `left`, joining on a unique right key with no right columns projected left only the eight-row scan of alpha. Selecting a right column restored the second scan. Changing the join to the nonunique column a returned 80 rows even with just the left ID projected.
- Filtering a derived table on `id>=5001` with `ORDER BY id LIMIT 4` read four rows. Adding `ORDER BY id LIMIT 5002` inside the derived table limited the result to IDs 5001 and 5002 and cost 5,002 reads at v1. Moving the filter below that inner limit would change the result.

### Replay the repeated builds

Use the [inputs and selected plan details](evidence/omni-optimizer-controls-20261212/rules.json) with the [scan counts](evidence/omni-optimizer-controls-20261212/rules.csv). The package labels here are local to this fixture. Each table has 10,000 rows. Start both at 2 distinct values for a and 1,000 for b. Swap the columns on alpha, then bravo, for S2 and S3. Restore bravo for S4, then alpha for S5. Repeat for S6 without rewriting either table. Swap bravo again for S7, then reset alpha. All measured queries used the S3 row values. The data changed between the guard and rerun blocks and returned to the S3 distribution before measurements resumed. The cleanest unchanged-data comparison uses S8 onward.

Bind INT64 values in the order recorded. Every measured PLAN and PROFILE used an explicit optimizer version and the exact retained package name for its database. Each entry in `analyze` records submission and the first observation of completion in UTC. Each CSV row groups matching scan targets, reads and output counts across the indicated packages and both dialects. A dash in a scan count means its counter was absent. Reconstruct repetition counts from the block sequences. Each of the 4,680 pairs matched on normalized plan after removing execution statistics. We checked PROFILE settings and complete results including multiplicity, using exact order where specified. No managed engine was tested here.

## Index selection across named schemas at v9

On Omni `2026.r6.1`, the index choice on `sales.choice` varied with the statistics package at v9 in both dialects. After a restart, the covering lookup on `sales.choice` scanned 10 or 5,000 index rows depending on the distribution recorded for that table, whereas at v8 it always scanned 10. The corresponding lookup in the default schema already varied at v8. These observations are consistent with the [v9 change for named schemas](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions#version-9). We did not isolate the reason for the differences across the restart or establish that a restart is required.

Each schema had a table called `choice` with 10,000 rows and two covering indexes, `by_a` and `by_b`. We ran `ANALYZE` on four distributions. In each package label, the first letter identifies the column with 1,000 distinct values in the default schema and the second identifies that column in `sales`. The other column had two values. Changing the distribution also changed the frequency of each value. We kept the `aa` rows in both tables throughout measurement.

The table gives total rows scanned after the restart, in package order `bb / ba / ab / aa`. GoogleSQL and PostgreSQL agreed in every cell. The lookup used `a=1 AND b=1`, both as bound values and as literals with `AUTO_PARAMETER='OFF'`. The join used the two columns together.

| Query in SQL order | v8 | v9 |
| --- | --- | --- |
| Default lookup | 5,000 / 5,000 / 10 / 10 | 5,000 / 5,000 / 10 / 10 |
| Sales lookup | 10 / 10 / 10 / 10 | 5,000 / 10 / 5,000 / 10 |
| Default joined to sales | 60,000 / 60,000 / 10,100 / 10,100 | 50,010 / 110 / 50,010 / 110 |
| Sales joined to sales | 10,010 / 10,010 / 10,010 / 10,010 | 50,010 / 110 / 50,010 / 110 |
| Sales joined to default | 50,010 / 50,010 / 110 / 110 | 50,010 / 50,010 / 110 / 110 |

```sql
SELECT COUNT(*) FROM choice x JOIN sales.choice y
ON x.a=y.a AND x.b=y.b WHERE x.id BETWEEN @p1 AND @p2
```

Bind 1 and 10. All joins returned 50. At v8 this query scanned 10,000 entries in `sales.by_a` and 50,000 or 100 in a default index. At v9 it read ten rows from `choice`, then 50,000 entries in `sales.by_b` or 100 in `sales.by_a`. The package that matched the live rows therefore mattered. With `bb`, v9 scanned 110 rows before the restart and 50,010 afterward. The same v9 totals held with the filtered left input in a CTE.

Across the restart, 74 of 224 combinations per dialect changed scan targets or counts. In each of the 1,792 groups, both PROFILE plans matched PLAN after excluding execution statistics. Both executions reported the requested package and returned the expected rows. For every v5 request using a CTE, GoogleSQL reported v4 and PostgreSQL reported v5.

An earlier GoogleSQL test on Omni `2026.r4-lts.3` used different data and SQL. With statistics collected after loading the tables, a direct join of `Sales.BigT` and `Sales.Tiny` scanned 12,120 rows at v8 and 130 at v9, whereas projecting `K` from `Sales.BigT` through a CTE kept the scan count at 12,120 even at v9. All 104 `PLAN` and `PROFILE` pairs were rechecked, and every execution returned a count of 120.

The [DDL, seeds, SQL and expected results](evidence/omni-optimizer-controls-20261212/schemas.json) include the earlier control and the scan pattern key for the [two-dialect measurements](evidence/omni-optimizer-controls-20261212/schemas.csv). Only Omni was tested in this comparison.

## Matching expressions to indexes at v9

On December 12, 2026 JST, on Omni `2026.r6.1`, both dialects distinguished two ways to index `LOWER(firstname)`. A direct expression index supported the range filter from `v1`. With an index on the stored generated column `lowername AS (LOWER(firstname))`, writing the expression in the query first selected that index at `v9`, whereas querying `lowername` by name also worked at earlier versions. This distinction explains why testing only the expression index can miss the [v9 change](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions).

| Predicate on the table with the generated column index | v8 small | v8 full | v9 either package |
| --- | ---: | ---: | ---: |
| `LOWER(firstname) > 'k' LIMIT 10` | 10,000 | 10,000 | 10 |
| `LOWER(firstname) = 'a01234'` | 10,000 | 10,000 | 1 |
| `LOWER(s.firstname) = w.keyname`, either order in the SQL | 30,003 | 40,000 | 5 |

Each value is the `PROFILE` row scan total. In the full-package join at `v8`, the large table accounted for 10,000 rows and the 3-row lookup table for 30,000 across repeated reads. At `v9`, the lookup table contributed 3 rows and the index 2. Adding `TRIM` inside `LOWER` produced the same results on these inputs but used neither index. Naming `lowername` did not select the direct expression index.

### Prefix matching at v2

On the expression-index table, `LOWER(firstname) LIKE 'a012%'` read 10,000 rows at `v1`. At `v2` through `v9`, the plan showed `STARTS_WITH` and read 100 when automatic parameterization was omitted, `OFF`, or `AUTO`. `ON` and an explicitly bound `LIKE` pattern read 10,000 across all versions. Even when a bound pattern used the index at `v5` and `v6`, it read the entire index. For a literal prefix search, binding `a012` without the wildcard to `STARTS_WITH` read 100 entries at every version and setting. This substitution does not implement arbitrary `LIKE` patterns.

On the unindexed GoogleSQL table, the same `v2` rewrite for `firstname LIKE 'A012%'` still scanned all 10,000 rows. In two blocks of 32 paired measurements, median `v2`/`v1` CPU ratios were `0.9045` and `0.9411`, and none of the 8 cases met the preselected test for a repeatable 10% reduction in CPU or elapsed time. These measurements compare optimizer settings within a single binary.

### Replay the expression and prefix tests

1. Use the [DDL, package names, SQL and expected results](evidence/omni-optimizer-controls-20261212/expression.json). Create the tables and indexes first. Insert `(0,'z09990'), (1,'a01234'), (2,'none')` into `wanted`. For IDs 0 through 9,999 in each of `exprs`, `stored` and `bare`, set `firstname` to A below 9,990 and Z otherwise, followed by the five-digit zero-padded ID. Set `lastname` to x followed by the unpadded ID. Write the first ten IDs, then the remainder in batches of up to 1,500 per table using the Mutation API. Run `ANALYZE` and disable GC for the resulting manual package after each phase. Keep all 10,000 rows in place during measurement.
2. Run the 36 queries at v1 through v9 with `small` then `full` by exact name in the API. Repeat in reverse version and package order. The [2,592 PLAN and PROFILE pairs](evidence/omni-optimizer-controls-20261212/expression.csv) cover both dialects. The CSV pairs each physical scan target with its scanned rows in plan order. An asterisk indicates a full scan. Each row covers both repetitions at every listed version.
3. Use `full` for the [prefix SQL and STRING bindings](evidence/omni-optimizer-controls-20261212/prefix.json). Each entry gives SQL and a value, empty for unbound statements. Bind `p` for GoogleSQL and `p1` for PostgreSQL. Run all seven variants from v9 down to v1. Five variants excluding the two explicit `STARTS_WITH` cases also ran in ascending order. The [1,008 distinct cells](evidence/omni-optimizer-controls-20261212/prefix.csv) include plan excerpts. Across both matrices the requested versions and packages matched PROFILE, results matched the seed and each PLAN matched PROFILE after removing node execution statistics.
4. For the [GoogleSQL timing measurements](evidence/omni-optimizer-controls-20261212/timing.json), use `full` and run eight queries in the recorded order, then reverse the query order for block 1. In each block discard four warm-up pairs per query. For each remaining round and query, run v1 first when their zero-based indices sum to an even number, otherwise v2 first. Each observation contains v1 then v2, including the warm-ups. The [summary](evidence/omni-optimizer-controls-20261212/timing.csv) uses the median paired ratio and a two-sided exact sign test excluding ties. Require a ratio at most 0.90 and p below 0.05/32 in both blocks for the same metric. Shared host load and correlated samples limit timing comparisons.

## Where the sort runs

The [operator guide](https://docs.cloud.google.com/spanner/docs/query-operators-distributed) describes distributed merge union as enabled by default starting at v3. On single-node Omni 2026.r6.1 with GoogleSQL, the raw plan operator is still `Distributed Union`. For `SELECT Id FROM Ranked ORDER BY V,Id`, the `v2` `Sort` sits above the outer union, whereas at `v3` `Sort` moved below the union and `preserve_subquery_order` became `true` with child references to both sort keys. That raw operator layout is consistent with merging sorted subqueries, though a single-node capture cannot establish cross-server traffic or performance.

All versions read 10,000 rows for `ORDER BY V,Id`, even with `LIMIT 10`, whereas in primary-key order `(K,Id)` `LIMIT 10` read only 10 rows. For `ORDER BY Id` alone without `LIMIT`, `v5` chose the upper sort with `full` statistics and the lower sort with statistics from the empty table, while the reported optimizer version stayed `5`. All 756 PROFILEs across 21 queries returned the expected IDs in order. Each matched its paired PLAN after removing execution statistics. Across the 9 key-predicate controls, we observed no `v3`-to-`v4` change in seek width. For `K BETWEEN 10 AND 90 AND Id=7012`, the change appeared at `v7`, where rows read rose from 1 to 810 as `Seek Count` fell from 163 to 1.

For the partial key order `ORDER BY K,V,Id LIMIT 10`, all nine versions used `Minor Sort Limit` and read 11 rows. With `ORDER BY Id LIMIT 10`, all nine read 10,000 rows, and v5 placed the sort below the outer union with either package.

Use the [Ranked fixture](evidence/omni-optimizer-controls-20261212/sort.json) and [scan matrix](evidence/omni-optimizer-controls-20261212/sort.csv). Run `ANALYZE` on the empty table and again after inserting all rows. Retain both names with `ALLOW_GC=FALSE`. For each query at v1–v9, explicitly request the packages in the order `empty, full, full, empty`. Check each effective version and package in PROFILE and verify the IDs in SQL order against the generated values. The CSV groups identical repeats and versions by normalized plan and counters. Plan numbers link to the outer union metadata in the fixture for the sort queries. Width is the reported `Filter Scan.seekable_key_size` when present. A dash means the scan omitted Seek Count.

## When does an index union read fewer rows?

On Omni `2026.r6.1` GoogleSQL, v8 and v9 produced matching plans and scan totals across all 954 paired comparisons, including repeated controls. This workload did not isolate the v9 index union change described in the [version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions). In the 24 unforced v6 and v7 controls, 18 changed from a table scan to an index union at v7. The other six kept the table scan.

Create the table and both indexes in the [fixture](evidence/omni-optimizer-controls-20261212/union.json). Commit each seed statement separately, then run `ANALYZE` after each phase and retain its new package. The `few` data had four distinct values per indexed column and an eight-character `Pad`. The `many` phase raised the distinct count to 1,000 and introduced 20 rows with different L and R. The `wide` phase expanded `Pad` to 512 characters. Keep the final 20,000 rows fixed and request each package explicitly. Verify its name and the version in PROFILE.

With `AUTO_PARAMETER='OFF'` and `L=0 OR R=2`, both projections returned 40 rows. Adding `V` made the indexes non-covering.

| Projection at v8 and v9 | `few` | `many` | `wide` |
| --- | ---: | ---: | ---: |
| `Id` | 20,000 | 40 | 40 |
| `Id,V` | 20,000 | 20,000 | 80 |

For the next query, use `wide` and compare the unhinted access path with `Probes@{INDEX_STRATEGY=FORCE_INDEX_UNION}`. For a table-only control use `Probes@{FORCE_INDEX=_BASE_TABLE}`.

```sql
@{AUTO_PARAMETER='OFF'} SELECT Id FROM Probes
WHERE L BETWEEN 10 AND 11 OR R BETWEEN 12 AND 13
ORDER BY Id LIMIT 5
```

| LIMIT at v8 and v9 | No index hint | Forced index union | Forced table |
| --- | ---: | ---: | ---: |
| Omitted | 80 | 80 | 20,000 |
| 3 | 13 | 80 | 13 |
| 4 | 14 | 80 | 14 |
| 5 | 1,011 | 80 | 1,011 |
| 50 | 12,012 | 80 | 12,012 |

`ORDER BY Id` alone used both indexes. Adding any tested limit switched to a table scan. The first four matches have IDs 10 through 13 and the fifth has ID 1,010. The [scan totals](evidence/omni-optimizer-controls-20261212/union.csv) measure rows read and do not establish which plan runs faster. Batch 5 uses `r2-none` for this predicate. Each of the 1,956 PLAN and PROFILE pairs matched after stripping execution statistics. Result checks compared multisets, including the IDs selected by each limit.

## When does a hash join read the probe side twice?

On the same `wide` fixture, repeat `Pad` on both sides of the join. Vary the repeat count and omit or change only `HASH_JOIN_EXECUTION`.

```sql
SELECT COUNT(*) FROM Probes a
JOIN@{JOIN_METHOD=HASH_JOIN,HASH_JOIN_BUILD_SIDE=BUILD_LEFT,HASH_JOIN_EXECUTION=ONE_PASS} Probes b
ON CONCAT(CAST(a.Id AS STRING),':',REPEAT(a.Pad,12))=CONCAT(CAST(b.Id+1 AS STRING),':',REPEAT(b.Pad,12))
```

At v4 and v9, all three modes scanned 40,000 rows for repeat counts 1, 4 and 8. For 12 and 16, the default and `MULTI_PASS` scanned the build side once and the probe side twice, totaling 60,000 rows. The join reported one extra build pass. `ONE_PASS` kept both scans at one execution each and reported 241,111.1 and 321,111.1 KiB of disk use respectively. An absent disk counter in the other modes does not mean zero.

Version 3 rejected `ONE_PASS` at a repeat count of 1. All [56 successful runs](evidence/omni-optimizer-controls-20261212/hash-join.csv) returned a single row with a count of 19,999. The observed transition on this instance does not identify a fixed memory threshold.

## A v5 statement hint differs from four other settings

On Omni `2026.r6.1`, both Python and Node.js reproduced the split on the three-row `tiny` fixture. The [optimizer guide](https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer) allows an older version for some query shapes and describes the statement hint as forcing a version. Each cell below gives the version reported by PROFILE. The join returns one row containing the count 3. It scanned three rows at v4 and six at v5.

| Where v5 was set | GoogleSQL direct count or unused CTE | GoogleSQL referenced CTE or join back to tiny | PostgreSQL, all four queries |
| --- | ---: | ---: | ---: |
| Database, client, environment or request | 5 | 4 | 5 |
| Statement hint over an API request for v8 | 5 | 5 | 5 |

In these client runs, optimizer version and statistics package resolved independently. With client 6/Q, environment 7/P and a request specifying only v8, PROFILE reported 8/P. Changing the environment to 8/Q after creating a Python client or Node.js database handle left 7/P in effect on that handle. A new handle picked up 8/Q. A query override lasted one call.

A package name valid in one database may be absent in another. A Python client configured with Q from one database received an error on the other even with a version override. Overriding just the package with the destination's P in the request or statement worked in both directions.

### The first matching name can be temporary

On unchanged data, create and retain manual package P, set the database version to 5, then create and retain Q. Pin the database to P. Both catalogs showed P, yet PROFILE without an explicit package progressed from an empty name through an automatic name, P, Q and finally back to P.

| Dialect | First P (s) | Last intervening Q (s) | First return to P (s) |
| --- | ---: | ---: | ---: |
| GoogleSQL | 141.53 | 299.49 | 307.52 |
| PostgreSQL | 165.43 | 299.38 | 307.42 |

Times are sample offsets from completion of the **database pin** DDL. They bracket transitions in one run. The ten-minute guidance for `ANALYZE` uses a different starting point. Staggered Python and Node.js samples initially disagreed on the implicit package. Concurrent rounds agreed on Q and later P. In Go, requesting omitted, P, Q, `latest`, omitted returned Q/P/Q/Q/Q during the intervening period and P/P/Q/Q/P in checks after 615 and 700 seconds. Specify each package by name and check PROFILE when comparing plans.

### Test the spelling as well as the setting

On PostgreSQL, `AUTO_PARAMETER='ON'` worked alone but failed alongside `OPTIMIZER_VERSION=5` in a single statement hint. Separate hint comments also failed. These forms produced v5 and a generated parameter in the predicate.

```sql
-- PostgreSQL, request optimizer_version = 5
/*@AUTO_PARAMETER='ON'*/ WITH X AS (SELECT * FROM tiny) SELECT COUNT(*) FROM X WHERE id > 0;

-- GoogleSQL, client optimizer_version = 6
@{OPTIMIZER_VERSION=5, AUTO_PARAMETER='ON'} WITH X AS (SELECT * FROM tiny) SELECT COUNT(*) FROM X WHERE id > 0
```

Using only the parameterization hint with API v5 on GoogleSQL returned v4 for the referenced CTE. For OFF, both dialects accepted the combined unquoted form. On PostgreSQL, quoting either value failed in all twelve combinations of quoted values, key order and comma spacing. The four unquoted variants succeeded.

The [settings matrix](evidence/omni-optimizer-controls-20261212/client-settings.csv) uses `version/package` per layer. See the [SQL, package history and controls](evidence/omni-optimizer-controls-20261212/client-checks.json) for exact inputs. We used Python `google-cloud-spanner` 3.72.3 and Node.js `@google-cloud/spanner` 9.1.1. Each client ran 23 configurations × 4 queries × 2 dialects × 3 rounds. In all 1,104 pairs, PLAN and PROFILE agreed on plan nodes after removing execution statistics. The clients matched on effective versions and scan counts. The package timeline and additional syntax and error controls are separate from this count.

## Checking a query's effective optimizer settings

On December 12, 2026 JST, both dialects on Omni `2026.r6.1` showed the same [query mode](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/QueryMode) behavior. In this test, `WITH_STATS` returned the effective optimizer version, statistics package name, and scanned rows without returning a plan. `WITH_PLAN_AND_STATS` added the plan, while only `PROFILE` returned per-operator execution statistics. `NORMAL` returned only the query result, and `PLAN` returned a plan without query statistics. The three modes that return query statistics agreed across every matched comparison.

Hold the statistics package fixed and send optimizer version `5` in the API. The following CTE returned `92,460`.

```sql
WITH x AS (SELECT id,grp,val FROM records)
SELECT SUM(val) AS n FROM x WHERE grp=123
```

GoogleSQL reported `v4` and read `10` entries from `bygrp` and `10` rows from `records`, whereas adding the `v5` statement hint changed this to `v5` and `10,000` table rows. PostgreSQL reported `v5` and read `10,000` rows with or without the hint. Removing the CTE also produced `v5` and `10,000` rows in both dialects. These results held with either package.

### What minute statistics retain

The [query statistics guide](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics) describes two lists for the time window. Do not pair `QUERY_OPTIMIZER_VERSIONS` and `STATISTICS_PACKAGE_NAMES` by position in `SPANNER_SYS.QUERY_STATS_TOP_MINUTE`. A single version paired with two packages produced array lengths of `1` and `2`, and swapping the roles produced lengths `2` and `1`. Even equal-length arrays can mislead. For the GoogleSQL tag `east`, the requests ran `v4` with `small` and `v9` with `full`, yet the minute row recorded versions `[4, 9]` and packages `[full, small]`. Pairing by position would reverse both assignments.

The GoogleSQL `mix` tag ran all four combinations, yet its minute row reported only `v4`. For PostgreSQL tag `onlyprofile`, the client recorded 12 successful calls. The minute row reported an execution count of 64. Neither dialect showed a row for the `PLAN`-only tag. These observations cannot establish how the system selected versions or counted executions, so retain each query's returned statistics whenever the exact version and package matter.

The slower PostgreSQL control also returned the **same two arrays in the same order** for opposite assignments. Both point queries returned 246 and scanned one row per call.

| Request tag | Confirmed by WITH_STATS, eight calls per pair | Versions | Packages | Reported execution count |
| --- | --- | --- | --- | ---: |
| `slowup` | v4 with small, v9 with full | [4, 9] | [full, small] | 24 |
| `slowdown` | v4 with full, v9 with small | [4, 9] | [full, small] | 4 |

### Replay the query modes

Use the [DDL, queries, selected tags and minute rows](evidence/omni-optimizer-controls-20261212/modes.json). Write `(id, grp, val) = (i, i % 1000, 2 * i)` for IDs 0 through 9,999. Seed the first ten rows together, then append the rest in batches of at most 1,500 using the Mutation API. After each phase run `ANALYZE`, identify the new manual package, and set `allow_gc=false` on it. Use the two local names for `small` and `full`. Run the three query shapes with each package and all five modes on the final data, using strong single-use reads. For the hinted variant prepend `@{OPTIMIZER_VERSION=5}` in GoogleSQL or `/*@OPTIMIZER_VERSION=5*/` in PostgreSQL.

In a separate minute, repeat the four `WITH_STATS` calls eight times in this order with 1.25 seconds between calls. Use v4 for `slowup` then `slowdown`, followed by v9 for `slowup` then `slowdown`. Read the completed minute and compare the arrays with each response. The earlier `east` and `mix` cases used twelve rounds without the delay. The saved rows describe this run. Array order and reported counts can vary.

### When one change disappears from the minute row

On Omni `2026.r6.1`, a query could execute under two optimizer versions and two retained packages while the minute row reported only one of each. For each execution, we used `WITH_STATS` to check the effective settings and row scan count. The unhinted aggregate on `records` always returned `92,460`, with a `v9` request using the `small` package scanning `20` rows and a `v5` request using the `full` package scanning `10,000` rows.

In the first GoogleSQL minute, the same SQL ran `8` times under each of two tags, differing only in the position of the `v5` call. The actual mean was `1,267.5` rows per call for both tags.

| Tag | Position of v5 | Reported count | Reported mean rows scanned | Versions | Packages |
| --- | ---: | ---: | ---: | --- | --- |
| `bucketfixed0` | 1 | 4 | 2,515 | 5 and 9 | full and small |
| `bucketfixed1` | 2 | 4 | 20 | 9 | small |

The second row rules out the hypothesis that the first four calls always contribute with their actual scan counts. The mean in the first row is consistent with one `10,000`-row scan and three `20`-row scans, whereas in PostgreSQL group `fixed3` in the first minute a single expensive call contributed the equivalent of `20` such scans to the reported mean and count. Because these weights are inferred from two known scan sizes, they do not identify an internal sampling algorithm or prove that a query ran again.

Of 204 groups that switched **both** settings for just one call, the minute row included both versions and both packages for 38 of 102 GoogleSQL groups and 43 of 102 PostgreSQL groups. In a separate minute, we changed just one setting for one of eight calls. The version array captured both versions in 2 of 8 GoogleSQL and 4 of 8 PostgreSQL groups. The package array captured both packages in 4 of 8 groups in each dialect. These are observations from one run. They do not estimate capture probabilities.

For all 122 rows in `QUERY_STATS_TOP_10MINUTE`, the count matched the sum of the corresponding minute counts and each settings list matched the union of the minute values. A setting missing throughout the minute rows did not reappear in the longer window. Use the individual responses to distinguish an effective v4 from a v5 that scanned the table.

### Replay the single changes

Use the same seed as [the query modes](#replay-the-query-modes) in fresh databases, with the [DDL and statistics queries](evidence/omni-optimizer-controls-20261212/buckets.json). Use strong single-use reads with both query options explicit. Run `SELECT SUM(val) AS {} FROM records WHERE grp=123`, replacing `{}` with the alias below. Execute groups serially per dialect without a delay. Place blocks 0 through 3 in four consecutive minutes inside the same ten-minute window.

* Block 0 uses v9 with small, except for one v5 with full at the one-based position in [the observations](evidence/omni-optimizer-controls-20261212/buckets.csv). A zero position means no change. Use the group order and call counts in the file. Use the alias `probe` for the fixed groups and prefix other group names with `alt`. Leave plain groups untagged and prefix all other group names with `bucket` for the request tag.
* Block 1 reverses both group order and call order within each group. The file gives the resulting positions. Block 2 follows block 0 with the two version and package pairs interchanged.
* Block 3 uses the same tag convention and the alias prefix `solo`. Change v9 to v5 for the ver groups or small to full for the pkg groups. Keep the other setting at v9 or small.

The 302 minute rows cover 4,966 calls. The rows labeled `ten` aggregate those same calls. In each row, `actual_10000` counts individual responses with 10,000 scanned rows. The remaining calls scanned 20 rows. We calculated `weight_10000` as `(avg_rows_scanned - 20) * execution_count / 9980` before rounding the displayed mean. The distribution count matched the reported execution and statement counts. Slashes separate set members or successive entries of the reported bucket counts.

## A statistics change can make a table hint fail

On Omni `2026.r6.1`, the same table hint succeeded under one statistics package and failed under another. The table held `100,000` rows throughout. We changed only the explicit package in the API, kept optimizer `v5`, and checked both GoogleSQL and PostgreSQL.

| Hint on the lookup | Statistics from 10 or 10,000 rows | Statistics from 100,000 rows |
| --- | --- | --- |
| None | 100,000 rows scanned | 200 rows scanned |
| Statement `SCAN_METHOD=BATCH` | 100,000 | 200 |
| Table `SCAN_METHOD=ROW` | 100,000 | 200 |
| Table `SCAN_METHOD=BATCH` or `COLUMNAR` | 100,000 | `INVALID_ARGUMENT` |

Without the table hint, the newer package led to an index lookup through `bygrp` followed by a back join to fetch `val`. Forcing that non-covering index caused both table hints (`SCAN_METHOD=BATCH` and `COLUMNAR`) to fail even with the older packages, whereas forcing the base table allowed both hints to succeed. After adding a covering index that included `val`, forcing that index allowed both hints and read `100` entries. All successful executions of the query returned `100` and `9,924,600`.

Both `PLAN` and `PROFILE` rejected the same cases. The error mentions the right side of an apply join and names `scan_method=batch` even when `COLUMNAR` is specified. Because rejected plans are unavailable, the unhinted plans and forced controls implicate the back join without establishing an internal planning sequence. The successful statement hint set `scan_method=Batch` on the index scan while the base-table fetch kept `scan_method=Row`.

The v5 table-hint failure reproduced on each of eight visits to the 100,000-row package per hint and dialect in the alternating control. Each of the eight visits to older packages succeeded. On the same 100,000 rows, v4 and v6 used the index without a hint even with the older packages. A v5 request alone therefore does not predict a table scan.

### Reproduce the hint scope comparison

Use these statements with the version and statistics package set in the API. Omit the hint for the baseline. To test statement scope move the hint immediately before `SELECT`.

```sql
-- GoogleSQL
SELECT COUNT(*) AS n, SUM(val) AS total FROM records@{SCAN_METHOD=BATCH} WHERE grp=123;
-- PostgreSQL
SELECT COUNT(*) AS n, SUM(val) AS total FROM records /*@SCAN_METHOD=BATCH*/ WHERE grp=123;
```

Start with the [query mode seed](#replay-the-query-modes) in a new database. Keep the packages from 10 and 10,000 rows (`small` and `full`). After the 10,000-row matrix, continue the same formula through ID 99,999 in batches of 1,500. Run `ANALYZE` again, retain the new package as `large` and select each package by name. Run `large`, `look` and `repeat` on these unchanged rows. For `cover`, add `covergrp` without another analysis. Supply `FORCE_INDEX` in the table hint, alongside the scan setting if present. The [DDL, SQL templates and plan paths](evidence/omni-optimizer-controls-20261212/scans.json) include the PostgreSQL spelling and the package order for each repeated hint.

Expand the slash-separated dialect, version and package fields in [the results](evidence/omni-optimizer-controls-20261212/scans.csv) as a Cartesian product. In `matrix` and `large`, the three hint fields are statement scan method, execution method and table scan method. Empty fields omit the option. Append the shape predicate to the SQL template. In the other phases, the hint column names a lookup template. In the `look` phase, the `cover` shape replaces `SUM(val)` with `SUM(id)` to test a projection already covered by `bygrp`. The `lookup` shape in the `cover` phase keeps `SUM(val)` and changes the forced index.

The two dialects contributed 3,344 PLAN and PROFILE pairs including repeats. All 3,096 successful pairs agreed on plan nodes after removing operator execution statistics. PROFILE reported the requested version and package in every success. The other 248 pairs include rejected back joins and invalid hint controls. Both modes rejected explicit `SCAN_METHOD=AUTO` and `EXECUTION_METHOD=DEFAULT`. To use those defaults, omit the hints as described in the [GoogleSQL](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax) and [PostgreSQL](https://docs.cloud.google.com/spanner/docs/reference/postgresql/query-syntax) references.

### Read scan and execution metadata separately

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview) describes automatic processing choices. On this fixture all 540 unhinted pairs in the two size matrices reported `execution_method=Row` for table and index scans. The corresponding `scan_method` was either `Row` or `Automatic`. A separate `BatchScan` of an input batch in an apply join does not describe the table's scan method.

At v9 on the 10,000-row aggregate with `full` and no filter, the statement hint `SCAN_METHOD=BATCH` produced `scan_method=Batch` with `execution_method=Row` in both dialects. With `SCAN_METHOD=COLUMNAR`, the scan reported `scan_format=Columnar` and both methods were `Batch`. Adding `EXECUTION_METHOD=ROW` changed only the execution method among these three fields. This metadata shows how the plan represented each choice. It does not establish that columnar storage was available or that columnar data was read.

### The same table hint can switch sides in a self-join

A back join is not required for this rejection. On Omni `2026.r6.1`, both aliases of `Matched` had covering indexes. At `v9`, changing only the explicit statistics package in GoogleSQL reversed which alias accepted the table hint. These runs used literal bounds and `AUTO_PARAMETER=AUTO`, and every successful query counted `10` pairs.

| Placement of SCAN_METHOD=BATCH | GoogleSQL S1 | GoogleSQL S2 | PostgreSQL S1 and S2 |
| --- | ---: | ---: | ---: |
| Omitted or statement | 110 | 10,100 | 110 |
| On c | Rejected | 10,100 | Rejected |
| On d | 110 | Rejected | 110 |

Table values are scanned rows. In the GoogleSQL baseline, `S1` read `10` rows from `Matched` and `100` entries from `MatchedByB`, whereas `S2` read `10,000` entries and then `100` entries, both from `MatchedByA`. The statement hint gave the input scan `scan_method=Batch` while the map scan kept `scan_method=Row`.

In GoogleSQL, the reversal appeared at `v6` through `v9` with `AUTO` and literal bounds, and at `v6` and `v9` it also appeared with `OFF`. At v6 and v9, with `ON` or bound parameters, both packages read `110` rows without a scan hint and only `d` accepted the batch table hint. On PostgreSQL, the same literal `AUTO` comparison did not reverse the accepted alias.

Forcing apply join order on `Matched` at `v9` caused the right-hand alias to reject the batch or columnar table hint in either SQL order, whereas forcing a hash join allowed either alias. This isolates the role of the apply map side for these queries. A rejected request returns no plan.

```sql
-- GoogleSQL, v9. Rejected with S1, accepted with S2.
@{AUTO_PARAMETER='AUTO'} SELECT COUNT(*) FROM Matched@{SCAN_METHOD=BATCH} c
JOIN Matched d ON c.A=d.A AND c.B=d.B WHERE d.Id BETWEEN 1 AND 10
```

Move the table hint from `c` to `d` to reverse the GoogleSQL result. In the unhinted v9 plans, the `Id` range on `d` identifies which side did the filtering. The range appeared in the input seek under `S1` and the map seek under `S2`. PostgreSQL kept the range on the input in both cases. Changing just the optimizer version also mattered. With the GoogleSQL literal bounds and AUTO, v4 accepted the batch table hint only on `d` under either package. Version 5 accepted it only on `c` under either package.

The [original distribution experiment](ndv-index-choice-20261212.md) also reproduced in both Omni dialects. On `Choice` with bound parameters and no join or scan hint, v4 read 110 rows under either package. At v5 through v9, `S1` read 50,010 and `S2` read 110. Both paths returned 50 pairs. This separates a change in index choice from a change in which alias accepts the hint.

#### Replay the join controls

Use the [DDL, predicates and SQL examples](evidence/omni-optimizer-controls-20261212/ndv-scan.json) and the original [S1 and S2 values](evidence/ndv-index-choice-20261212/fixture.json) for both tables. Use the Mutation API in 2,500-row transactions. Insert both tables for S1 and update A and B for S2. Check the distributions, run `ANALYZE` and retain the new manual package after each phase. Leave S2 data in place. Use strong single-use reads and set version and package by name in the query options. For parameter runs replace 1 and 10 with INT64 parameters `@lo` and `@hi`, or `$1` and `$2` on PostgreSQL.

In the [observations](evidence/omni-optimizer-controls-20261212/ndv-scan.csv), expand dialects and versions independently. Each path lists the two storage scans in plan traversal order. The side comes from the enclosing join's child link. A path named `error` represents the recorded `INVALID_ARGUMENT` in both modes.

* The matrix uses AUTO. Substitute the relation on both sides. Place the scan option on the named alias, in the statement hint or nowhere. Use the join method after JOIN when specified. The `auto` label omits the join hint.
* The ordered and fixed phases use `FORCE_JOIN_ORDER=TRUE` with the listed SQL alias order and join method on Choice and Matched respectively.
* The flags phase varies automatic parameterization on Matched. Quote its values with double quotes in PostgreSQL. Unquoted `ON` failed to parse in a separate preflight.

Alternate S1, S2, S1, S2 in each cell, starting with S2 instead in the flags phase. Across 4,416 PLAN and PROFILE pairs, 3,568 succeeded and 848 rejected the table hint. Every success returned the expected count and requested version and package. PLAN and PROFILE matched after removing node execution statistics. Both visits to each package agreed on the reported scan targets, methods and counts or the rejection. This comparison covers a new Omni run only.

## Automatic columnar reads with an unchanged plan

Automatic columnar reads appeared in both Omni `2026.r6.1` dialects. On a `200,000`-row table containing a `512`-character string, an unhinted `SELECT SUM(v)` with an `INT64` range upper bound reported positive columnar bytes even though the normalized `PLAN` remained identical across every bound and the `Scan` metadata kept `scan_method=Automatic`, `scan_format=Automatic`, and `execution_method=Row`. In a second query that varied both bounds, starting at `0` in GoogleSQL and increasing the range from `18,884` to `18,885` rows reduced `data_bytes_read` from `5,628,722` to `352,141`. At `18,884` rows, the `columnar_data_bytes_read` field was absent and the share was `0`, whereas at `18,885` rows the response reported `4,925` columnar bytes, roughly `1.4%` of the reported total. Because the cutoff varied with the starting key, these local brackets do not establish a general threshold, a runtime heuristic, or a latency improvement.

```sql
SELECT SUM(v) FROM padded WHERE id < @n;
SELECT SUM(v) FROM padded WHERE id >= @lo AND id < @hi
```

Run the statements separately. PostgreSQL uses `$1` and `$2` in positional order. In the first query, the largest tested bound with zero share was 18,432 and the smallest with positive share was 20,480. All three passes agreed at each bound for v5 and v9, using both the statistics built before the table existed and those built after loading it. Each dialect produced one normalized plan across these 132 pairs.

For the second query, fix v9 and the post-load package. Vary the number of rows in the half-open range, with `hi = lo + rows`. Each cell shows adjacent row counts with zero and positive shares. The last six probes repeated the lower and upper counts in the order L, H, H, L, L, H. All repeats agreed on whether columnar reads occurred. The normalized plan was constant within each dialect across all 71 pairs.

| Starting key | GoogleSQL | PostgreSQL |
| ---: | ---: | ---: |
| 0 | 18,884 → 18,885 | 18,908 → 18,909 |
| 50,000 | 18,900 → 18,901 | 18,899 → 18,900 |
| 150,000 | 18,865 → 18,866 | 18,913 → 18,914 |

### How to tell which format was read

A `Columnar` scan in `PLAN` does not guarantee any columnar bytes. In both Omni `2026.r6.1` dialects, we loaded two tables with the same `120,000` rows, enabling `columnar_policy` on only one table. Before manual compaction, both `PLAN` outputs for a `SUM` query with `SCAN_METHOD=COLUMNAR` showed `scan_format=Columnar`, while both `PROFILE` responses reported zero `data_bytes_read` and both minute query statistics rows reported `AVG_COLUMNAR_READ_SHARE=0`. This observation is not evidence of a physical row read.

After compaction, the same hint on the policy-enabled table produced a share of `1.0` even with `EXECUTION_METHOD=ROW`, whereas the table without the policy produced `0.0`. The execution method, the scan format shown in `PLAN`, and the observed columnar read share describe separate properties.

Appending `1,080,000` rows grew the enabled table to `1,200,000` rows. Before the next compaction, `SUM(v)` covered all rows, yet `PROFILE` reported the same columnar and total byte counters as for the first `120,000` rows, and the share remained `1.0`. The share measures bytes. It cannot establish how many rows have been converted to columnar storage. Without a scan hint, we observed no positive share in either the `120,000`- or `1,200,000`-row tests, which does not rule out automatic selection in other workloads.

For `SELECT SUM(v) FROM padded` at v9 with the post-load package, GoogleSQL reported 4,925 columnar bytes out of 352,391 with no hint, 4,925 out of 4,925 with `SCAN_METHOD=COLUMNAR`, and zero share with `NO_COLUMNAR`. PostgreSQL reported 4,931 out of 352,691, 4,931 out of 4,931 and zero share, respectively. All six sums were 39,999,800,000. The tables differ in several respects, so the experiment does not isolate row width as the cause.

### Replay and checks

Use the [DDL, SQL templates, settings and operation times](evidence/omni-optimizer-controls-20261212/readshare.json) and [paired measurements](evidence/omni-optimizer-controls-20261212/readshare.csv). See the official guides on [columnar policy](https://docs.cloud.google.com/spanner/docs/configure-columnar-engine), [compaction](https://docs.cloud.google.com/spanner/docs/manual-data-compaction), [format selection](https://docs.cloud.google.com/spanner/docs/query-columnar-data) and [monitoring](https://docs.cloud.google.com/spanner/docs/monitor-columnar-engine).

1. Use a fresh database per dialect. Insert consecutive IDs from zero using the Mutation API. Set `grp = id % 1000`, `v = 2 * id` and each `wJ = id * (J + 2) % 100003`. Run `ANALYZE` and retain each new manual package by name, setting `allow_gc=false`. Build `small` with ten rows in `wide`, `large` with 120,000 and `twins` after loading 120,000 into `enabledwide`. Use batches of up to 2,000.
2. Run `initial`, then `after` following manual compaction. Append to `enabledwide` in 3,000-row batches through ID 1,199,999 and build `million`. Run `mixed`, compact and run `final`. At each compaction use `CALL compact_all()` or `CALL spanner.compact_all()` and verify successful completion of the returned operation.
3. Create `padded` and load 200,000 rows in batches of 2,000. Use the same id, grp and v formulas. Set pad to the 512 lowercase hexadecimal characters from SHAKE256 of the decimal ASCII ID, with 256 output bytes. Build `payload`, compact and run `padded`, `ranges`, `bind` and `edge`. In `ranges`, substitute the integer literal following the n in the shape. For `bind` and `edge`, use that integer as the row count and bind INT64 values. For each starting key in `edge`, test 1 and 45,000 rows and bisect using the floor midpoint and the presence of positive columnar bytes. The observed brackets are specific to this run.
4. Run each phase in case ID order per dialect. Prefix templates with `SELECT`, substitute the table, and apply nonempty hints at statement scope. Pin version and package in query options. Use separate strong single-use PLAN and PROFILE calls. Give only PROFILE the unique request tag defined in the inputs. After the minute closes, match the tag to `SPANNER_SYS.QUERY_STATS_TOP_MINUTE`. The reported share measures the fraction of bytes read from columnar storage.
5. All 1,678 pairs agreed on plan nodes after removing execution statistics. Each PROFILE matched the requested settings and the independently computed sum or count. Each tag had one execution with matching version, package and scanned rows. Positive shares matched `columnar_data_bytes_read / data_bytes_read`. A dash denotes a missing field. An empty dialect group in `edge` means that dialect did not probe that point.

## Reading the effective version from the CLI

On Omni `2026.r6.1`, Google Cloud CLI `595.0.0` ran `gcloud spanner databases ddl update` to set database optimizer version `5` and select the already retained package `P`. An isolated, anonymous loopback adapter translated the CLI's REST calls to Omni gRPC, so the check covers local command output. Direct REST support and managed CLI connectivity remain untested. A separate Go query confirmed both database options.

With `P` explicit in the statement and `v5` inherited from the database, a CTE joined back to `tiny` returned `3` in both dialects. GoogleSQL reported `v4` and scanned 3 rows, whereas PostgreSQL reported `v5` and scanned 6 rows. Adding a `v5` statement hint produced `v5` and 6 scanned rows in both dialects.

We checked [34 pairs of PROFILE commands](evidence/omni-optimizer-controls-20261212/cli.json) against their individual responses. The default table showed the effective version and rows scanned. For the package name, use `gcloud spanner databases execute-sql` with `--query-mode=PROFILE --format=json` and read `.stats.queryStats.optimizer_statistics_package`. The 12 PLAN commands returned plans without query statistics.

The first 24 PROFILEs that inherited the database package returned an empty name. All 20 that named P explicitly returned P. After the independent Go controls picked up P, we repeated the first 24 commands. The name changed to P in every response. Results, effective versions and scan counts stayed the same.

## JDBC settings and package names

For the JDBC probe we used driver `2.51.0` on r6.1, with an explicit loopback host, `usePlainText=true` and no credentials. Verify the parsed endpoint before connecting. Do not rely on `SPANNER_EMULATOR_HOST` alone with a hostless JDBC URL.

In each local database, retain a manual package P and an automatic package Q by setting `allow_gc=false`. Set the optimizer environment variables to 8 and Q. Supply `optimizerVersion=4;optimizerStatisticsPackage=<P>` in the URL. Run `SELECT COUNT(*) FROM tiny` after each change. The two dialects agreed.

| Step | JDBC SHOW | PROFILE |
| --- | --- | --- |
| URL options | 4 / P | 4 / P |
| SET both properties | 1 / Q | 1 / Q |
| Hint both properties for this statement | 1 / Q | 7 / P |
| Next unhinted query | 1 / Q | 1 / Q |
| Reset properties to empty strings | empty / empty | 8 / Q |

Use `SHOW VARIABLE OPTIMIZER_VERSION` and `SET OPTIMIZER_VERSION='1'` in GoogleSQL, or `SHOW SPANNER.OPTIMIZER_VERSION` and `SET SPANNER.OPTIMIZER_VERSION='1'` in PostgreSQL. Substitute `OPTIMIZER_STATISTICS_PACKAGE` to check or set the package. Use a bare package name in a statement hint. A single-quoted name in the hint failed in both dialects. The URL and SET values prevailed over the environment in this JDBC configuration. The general client option precedence diagram alone cannot predict JDBC session state.

We read SHOW before each query, checked its count through JDBC and replayed it using the same connection's underlying Java `analyzeQuery` in PROFILE mode. The latter needs driver-internal access in this probe. SHOW describes connection state. It cannot identify a per-statement override.

## Omitting a version and requesting the default

With the database optimizer version set to `4`, the three-row join below used `v4` when the request omitted the version. Explicitly requesting `default_version` through the API selected the catalog default. A `default_version` statement hint over API `v4` behaved the same way. In both dialects, this raised the number of rows scanned from 3 to 6 while the returned count stayed at `3`.

```sql
WITH x AS (SELECT * FROM tiny) SELECT COUNT(*) AS n FROM x JOIN tiny t ON t.id=x.id
```

The three tested `r1` beta images listed `v1`–`v8` and rejected `v9`, whereas the next tested image, `r2.1-beta`, listed `v1`–`v9` and accepted `v9`. In every tested image, the highest listed version was also the catalog default, and both `latest` and `latest_version` selected that version. Because the catalog default never lagged behind the latest supported version in these images, they could not show how those aliases behave when the two diverge.

The GoogleSQL `v5` result held across all eight images, including `2026.r1-beta`. With `v5` set in the API option alone, the join used `v4` and scanned `3` rows, whereas a `v5` statement hint produced `v5` and scanned `6` rows. PostgreSQL used `v5` and scanned `6` rows in both cases, and a direct count without the CTE kept `v5` in both dialects. This three-row example establishes an observed difference in plan and scan count without explaining the internal version decision.

Across the eight images and two database settings, the GoogleSQL join plan with API v5 alone matched explicit v4 in 16 of 16 comparisons and matched hinted v5 in none. PostgreSQL showed the reverse. For the CTE count without the join, the plans matched both controls in both dialects. To distinguish the versions in that case, read `optimizer_version` in PROFILE. The comparison covers the entire list of plan nodes after removing `executionStats`.

| Omni on Linux arm64 | Catalog default and maximum | Omitted on DB v4 | API `default_version` on DB v4 | Explicit API v9 |
| --- | ---: | ---: | ---: | --- |
| 2026.r1-beta, r1-beta.1, r1-beta.2 | 8 | 4 | 8 | Rejected |
| 2026.r2.1-beta, r3-beta, r4-lts, r5.1, r6.1 | 9 | 4 | 9 | 9 |

Use the [version matrix](evidence/omni-optimizer-controls-20261212/versions.json) to reproduce the comparison. In each dialect, run the constant query, create `tiny` and insert the three rows in one commit. Run the direct count, CTE count and join first on a fresh database and again after setting the database version to 4. Check that the direct count reports v4 before starting the second block. Use the numeric setting `SET spanner.optimizer_version = 4` in PostgreSQL. Substitute your database name in the DDL.

Each database had seven constant controls and 13 API and hint combinations per table query per block. For each pair use separate strong single-use reads. Across 16 databases, all 1,302 successful pairs matched after removing node execution statistics. The 58 other pairs rejected unsupported version numbers with `INVALID_ARGUMENT` in both modes. No package was requested. Every successful PROFILE returned an empty package name, so these observations cannot identify the statistics used. The test establishes behavior on the listed images only. It does not date a managed rollout.

## Compare release dates with the version catalog

On December 12, 2026, existing managed captures and fresh Omni `2026.r6.1` samples in both dialects reported [identical version rows](evidence/omni-statistics-lifecycle-20261212/packages.json). Versions `1` through `5` matched the dates in the [public version history](https://docs.cloud.google.com/spanner/docs/query-optimizer/versions). For `v6` through `v9`, `RELEASE_DATE` preceded the history date by `6`, `19`, `35`, and `103` days respectively. The catalogs marked `v9` as the default while the history page listed `v8`. Neither date establishes the start of a rollout.

For v9 the catalog reported April 9, 2026 and the history listed July 21, 2026. The managed PostgreSQL catalog was captured before the seed timeout. It provides no PostgreSQL query comparison.

## When a package changes the plan

On Omni `2026.r6.1`, GoogleSQL and PostgreSQL both returned `50` from the same optimizer `v5` self-join throughout the first adoption window. Before `S1` became the default, the reported statistics package changed from empty to an automatic package, and both dialects read `110` rows through `Choice` and `ChoiceByA`. When an unpinned `PROFILE` first reported `S1`, the plan used `ChoiceByB` and read `50,010` rows, whereas naming `S1` explicitly had already selected that path in the first sweep. A new read at the original timestamp and repeated queries within the original read-only transaction also changed plans, showing that holding the data snapshot fixed did not pin optimizer statistics. These sample boundaries describe this run only.

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview) allows up to ten minutes after `ANALYZE` for the optimizer to account for a new package. To see the effect on an actual plan, build S1 on the [NDV fixture](evidence/ndv-index-choice-20261212/fixture.json), retain it, then swap A and B before polling. Both tables have 10,000 rows. Write in 2,500-row Mutation API batches, using PostgreSQL `bigint`, `varchar(1000)`, inline primary keys and `INCLUDE` for the covering indexes. Leave the data unchanged from here on. After four consecutive sweeps reporting S1 on the three automatic routes, run `ANALYZE` again and retain S2. Identify each new manual name from the catalog difference.

```sql
@{AUTO_PARAMETER='AUTO'}
SELECT COUNT(*) FROM Choice c JOIN Choice d ON c.A=d.A AND c.B=d.B
WHERE d.Id BETWEEN @lo AND @hi
```

Bind INT64 1 and 10, using `/*@AUTO_PARAMETER=AUTO*/` and `$1`, `$2` in PostgreSQL. Every five seconds, send separate strong single-use PLAN and PROFILE requests with API v5. In order, omit the package, set API `latest`, set a statement hint of `latest` over API S1, then name S1 and, when available, S2 in the API. The table shows PROFILE request starts in seconds from each operation's server-reported end time. These are samples on a shared local instance with different client and server clocks.

| Dialect | Package | Last previous name, omitted | First new name, omitted | First named control |
| --- | --- | ---: | ---: | ---: |
| GoogleSQL | S1 | 485.38 | 490.38 | 5.54 |
| GoogleSQL | S2 | 485.87 | 490.88 | 6.07 |
| PostgreSQL | S1 | 485.19 | 490.19 | 5.37 |
| PostgreSQL | S2 | 485.78 | 490.78 | 6.04 |

All three automatic routes first reported the target in round 97 of each sweep, counting from zero. The named controls worked in round 0. After S2 adoption the automatic routes returned to ChoiceByA and 110 rows. Explicit S1 still read 50,010. All 1,818 sweep pairs returned 50 at effective v5 and had matching normalized PLAN and PROFILE nodes.

The [observations](evidence/omni-optimizer-controls-20261212/adoption.csv) group consecutive rounds with identical reported name, index, scan total and PLAN comparison. Each range includes both endpoints. The [inputs](evidence/omni-optimizer-controls-20261212/adoption.json) give exact SQL, timestamps and names. The ten table rows plus 100 or 50,000 index entries account for the scan totals. `blank` means the empty string. `plan_match=1` compares plan nodes after removing execution statistics. Cache columns count only explicit `true` values. A missing flag cannot establish a cache miss.

Two additional series omitted the package. Every 15 seconds, compare a continued read-only transaction, a new read at its timestamp and a fresh strong read. Every 2.5 seconds, run PROFILE alone for the original query followed by a new output alias each round. All 381 transaction pairs and 962 alias-series PROFILEs followed both plan changes. The read timestamp even predates the creation of S2. In PostgreSQL the fresh alias first reported S1 one round before the repeated SQL. The requests were sequential, so that difference alone cannot establish a cache delay.

### The same scan count can hide an effective v4

Run the [CTE controls](evidence/omni-optimizer-controls-20261212/adoption-cte.csv) before and after S2 adoption. Compare the query above with the count named `n`, the same query inside a derived table, an unused CTE and a referenced CTE. Request v4, v5, v5 with a v5 hint and v6. Each combination ran twice per phase and package setting. All 384 pairs returned a count of 50.

```sql
@{AUTO_PARAMETER='AUTO'}
WITH x AS (
  SELECT COUNT(*) AS n FROM Choice c JOIN Choice d ON c.A=d.A AND c.B=d.B
  WHERE d.Id BETWEEN @lo AND @hi
)
SELECT n FROM x
```

| Referenced CTE | API v5 | API v5 plus hint v5 |
| --- | --- | --- |
| GoogleSQL, S1 | v4, 110 | v5, 50,010 |
| PostgreSQL, S1 | v5, 50,010 | v5, 50,010 |
| GoogleSQL, S2 | v4, 110 | v5, 110 |
| PostgreSQL, S2 | v5, 110 | v5, 110 |

Only the referenced GoogleSQL CTE reported v4 on API v5. With no package specified, the S1 access paths applied before adoption and the S2 choices afterward. Even when the plan reads the same number of rows, check both `optimizer_version` and `optimizer_statistics_package`. This additional comparison covers Omni only.

### Which settings reach the server?

Java `setDefaultQueryOptions` was scoped to a single `DatabaseId` within a shared `Spanner` service. Tested in both directions, setting optimizer version `6` and a named package on one database left the other on version `9` and its own default package with no other overrides. Ruby and C# issued normal queries, and a loopback adapter captured their SQL and options to replay each request separately in `PROFILE` mode. The adapter translated C# `BatchCreateSessions` into multiplexed session creation. The [direct session test](#testing-multiplexed-sessions-directly) checks the same client version without the adapter.

The [client matrix](evidence/omni-optimizer-controls-20261212/adoption-clients.csv) covers 256 Java PROFILEs and 128 replays each for Ruby and C#. Each row combines matching outcomes for the two dialects. Follow the [option precedence guide](https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer) for GoogleSQL. The PostgreSQL results are local observations.

- In each phase, use version 6 and the new named package as application defaults. Java runs the self-join without the AUTO hint on the configured database and its peer. Ruby and C# set defaults per database and query the ten-row key interval. Their original queries and replays returned 10.
- In fresh processes set neither environment variable, `SPANNER_OPTIMIZER_VERSION=7`, `SPANNER_OPTIMIZER_STATISTICS_PACKAGE=latest`, or both. Compare default, partial and combined requests, statement hints and a final default request. A dash means unset or, for Java capture columns, unobserved.
- Setting only the request version preserved the inherited package. Setting only the package preserved the version. Hints won for the specified fields. The final request returned to the initial settings. During the S2 phase, for example, overriding only the version to 8 kept S2 with no environment override, but used S1 when the environment selected `latest`.

### Testing multiplexed sessions directly

On Omni `2026.r6.1` in both dialects, `Google.Cloud.Spanner.Data` `5.7.0` failed at `ExecuteReaderAsync` with `InvalidArgument` requiring multiplexed sessions. Independent `BatchCreateSessions` and non-multiplexed `CreateSession` calls failed with the same message, whereas the generated `Google.Cloud.Spanner.V1` `5.7.0` client succeeded using `CreateSession(Multiplexed=true)` on the same direct endpoint without a session adapter.

Across three fresh processes for the generated client, all 42 `PLAN` and `PROFILE` pairs matched after removing `executionStats`, and each `PROFILE` returned a count of 10 while scanning 10 rows. Statement hints for version `4` and package `P` overrode request settings of `8` and `latest`. With only `P` specified in the request, `PROFILE` reported `9` and `P` even when environment defaults were `7` and `latest`. This tests explicit RPC fields and does not establish high-level client defaults.

The [direct client checks](evidence/omni-optimizer-controls-20261212/dotnet.json) include the schema, session calls, SQL and reported settings. P is the retained package generated by `ANALYZE` in each database. Use [Session.Multiplexed](https://docs.cloud.google.com/dotnet/docs/reference/Google.Cloud.Spanner.V1/latest/Google.Cloud.Spanner.V1.Session) on a single session creation request to repeat the successful path.

## PHP query options before transport

On Omni `2026.r6.1`, all ten cases per dialect returned a count of one. PHP resolved the optimizer version and statistics package independently, with a query option taking precedence over an environment variable and an environment variable taking precedence over the client setting. Replacing only the version left the package intact, while a statement hint changed both effective values from `v7` and `P` to `v8` and `Q`.

We captured the `QueryOptions` message from `google/cloud-spanner` `1.106.0` immediately before transport and replayed it via Python gRPC. The PHP connection picked up environment changes between calls. This checks PHP request construction and Omni execution separately without exercising the PHP gRPC extension.

For the [ten inputs and paired observations](evidence/omni-optimizer-controls-20261212/php.json), use one PHP connection per dialect with client settings `4` and `P`. Create the one-row table, run `ANALYZE` twice and substitute the exact retained names for `P` and `Q`. Unset each environment variable marked null and omit each null query option. In `Connection\Grpc::executeStreamingSql`, capture the serialized `queryOptions` at the entry to `send`. Use those options for both PLAN and PROFILE, adding the SQL hint only to the last pair.

| Environment | Query options | PHP message | PROFILE |
| --- | --- | --- | --- |
| v6, Q | version only, v7 | v7, Q | v7, Q |
| v6, Q | package only, P | v6, P | v6, P |
| v6, Q | v7, P | v7, P | v7, P |
| v6, Q | v7, P plus a statement hint | v7, P | v8, Q |

Every PROFILE scanned one row. After removing node execution statistics, all 20 plans matched their PROFILE counterparts.

## Package adoption and remaining checks

On r6.1 we checked four v4 requests roughly every 30 seconds after both packages had been retained. We omitted the package, requested `latest` in the API, specified `latest` as a statement hint over API Q, or requested P by name. Times below run from completion of the manual DDL operation to the start of the sampled request. The name P was already returned by the explicit control in the first sweep.

| Dialect | Last empty names for the first three requests (s) | First P for all three (s) | First sweep with explicit P (s) |
| --- | ---: | ---: | ---: |
| GoogleSQL | 480.26–480.37 | 510.44–510.51 | 268.69 |
| PostgreSQL | 500.37–500.47 | 530.54–530.61 | 288.93 |

These two observations fit the documented ten-minute window. They bound the transition in the reported name. An empty string does not identify the previous package or prove that planning used no statistics. Both databases ran on the same local instance. For immediate comparisons, select a retained package by its exact name and verify the response.

| Documentation area | Observed scope | Still open |
| --- | --- | --- |
| Supported versions | The three r1 beta builds listed 1–8 and marked 8 as default. The other five builds in the version matrix listed 1–9 and marked 9 as default. The public history consulted listed 8 as default. | A catalog snapshot cannot establish managed rollout dates. Test default versus latest on a system where they differ. |
| Explicit settings | Both r6.1 dialects accepted version `latest`, `latest_version` and `default_version` as 9. Package `latest` was accepted. Version 10 and package `latest_version` were rejected. | Other client versions and drivers, the managed console, managed CLI connectivity and monitoring displays. |
| Statistics lifecycle | Manual creation, retention flags, selection and visibility can be checked locally. | A three-day automatic build interval and 30-day GC need continuous observations. Coexisting auto and manual names do not establish cancellation of an in-flight build. |
| Cost and storage | Controlled changes show that a package can change the access path. | An [Omni restore](omni-statistics-lifecycle-20261212.md#restoring-statistics-packages) preserved package names but changed some plans. Histogram contents, sampling algorithm, PII retention, encryption and managed backup behavior remain unverified. |
| Service behavior | The original matrices used local single-node instances. | Managed replication, distributed costs, multi-split routing and real spill thresholds require separate controls. |

The [Cloud Monitoring metric catalog](https://docs.cloud.google.com/monitoring/api/metrics_gcp_p_z#spanner) lists `database`, `status`, `query_type` and `optimizer_version` for `spanner.googleapis.com/query_count`. These labels support the grouping in the [optimizer management guide](https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer). The descriptor gives no statistics package name or query fingerprint. A grouped count alone cannot identify a particular plan. We checked the documentation only, without reading a managed time series.

For limits on inferring a schedule from package names, see [observations across databases](omni-statistics-lifecycle-20261212.md#comparing-package-names-across-databases).

## Reproduce the original Omni matrices

Apply the [fixture](evidence/omni-optimizer-controls-20261212/fixture.json) DDL and insert KeysT. Run each Docs seed interval in its own transaction, first `small`, then `full_append`. After each phase execute `ANALYZE`, select the new `analyze_*` name by comparing `INFORMATION_SCHEMA.SPANNER_STATISTICS` before and after, then run `ALTER STATISTICS <name> SET OPTIONS (allow_gc=false)`. Ignore concurrent automatic names. Run the ordered batches using the specified per-query versions and packages. A request/hint pair of `5/0` means request 5 with no hint. Add nonzero hints at statement scope, combining them with any existing options.

[Run identities](evidence/omni-optimizer-controls-20261212/runs.json) cover linux/arm64. The first LTS run covered batches 1 and 2 (518 pairs). A new LTS instance and r6.1 each included batch 3 (602 pairs each). Each pair contains one PLAN and one PROFILE, in one read-only transaction for SELECT or separate rolled-back transactions for DML. All 1,722 pairs reported the requested package in PROFILE. Removing per-node `executionStats` and sorting JSON object keys gave identical PLAN and PROFILE plans within each pair. For overlapping runs, plan hashes, effective versions, result multisets, affected counts and scan totals agreed. An unordered LIMIT is only an observation of the returned subset.

The [matrix](evidence/omni-optimizer-controls-20261212/matrix.csv) collapses identical settings within each batch. Count repeats separately per participating runtime. Targets include intermediate scans such as `$v2`. The [client controls](evidence/omni-optimizer-controls-20261212/options.json) record SQL, package aliases and adoption samples. Plan and result comparisons summarize the raw captures. Reproduce them with a fresh run of the fixture.
