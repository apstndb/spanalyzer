---
type: Research Note
title: Reusing optimizer statistics across schema and data changes
description: Omni tests compare optimizer statistics before and after bulk deletes, schema changes, backup restores and index rebuilds.
tags: [spanner-omni, optimizer, statistics, analyze, profile]
status: draft
sources:
  - id: delete-samples-json
    resource: evidence/omni-statistics-lifecycle-20261212/deletes.json
    title: Bulk delete setup, SQL, package order and scan patterns
  - id: delete-samples-csv
    resource: evidence/omni-statistics-lifecycle-20261212/deletes.csv
    title: Per-scan results on the remaining rows by version and package
  - id: historical-managed-settings
    resource: evidence/omni-statistics-lifecycle-20261212/observations.json
    title: Historical managed package and version observation locations
  - id: first-build
    resource: evidence/omni-statistics-lifecycle-20261212/first-build.json
    title: Database creation requests, statistics build events and catalog samples
  - id: create-database
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/projects.instances.databases/create
    title: Additional DDL statements in a database creation request
  - id: snapshot-replay
    resource: evidence/omni-statistics-lifecycle-20261212/restart.json
    title: Historical reads and strong reads around two Omni restarts
  - id: timestamp-bounds
    resource: https://docs.cloud.google.com/spanner/docs/timestamp-bounds
    title: Reading at an exact timestamp
  - id: package-observations
    resource: evidence/omni-statistics-lifecycle-20261212/packages.json
    title: DDL progress, pin changes, query selection and version catalog rows
  - id: overview
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/overview
    title: Optimizer statistics and retention
  - id: backups
    resource: https://docs.cloud.google.com/spanner-omni/backups
    title: Backup storage on Spanner Omni
  - id: stages
    resource: evidence/omni-statistics-lifecycle-20261212/inputs.json
    title: Fixture, runtime digest, SQL, parameters, package names and expected results
  - id: scans
    resource: evidence/omni-statistics-lifecycle-20261212/scans.csv
    title: Scan targets and counters on fixed data
  - id: startup
    resource: evidence/omni-statistics-lifecycle-20261212/startup.csv
    title: Startup event times in UTC
  - id: restore
    resource: evidence/omni-statistics-lifecycle-20261212/restore.json
    title: Restored packages and PLAN and PROFILE differences from the source
  - id: rebuild
    resource: evidence/omni-statistics-lifecycle-20261212/rebuild.json
    title: Controls for rebuilding the two indexes in opposite orders
  - id: history
    resource: evidence/omni-statistics-lifecycle-20261212/history.json
    title: Temporary updates, live data checks and per-stage seek counts
---

# Reusing optimizer statistics across schema and data changes

On Spanner Omni 2026.r6.1 (GoogleSQL, Linux arm64), the same 10,000 rows and the same SQL produced different plans when only the requested package changed. This extends the [NDV comparison](ndv-index-choice-20261212.md) with statistics from before column B and before both indexes existed.

## Four snapshots on a single table

Run the [DDL and DML](evidence/omni-statistics-lifecycle-20261212/inputs.json) in the order below, with one `ANALYZE` per stage. Identify the new `analyze_*` name in `INFORMATION_SCHEMA.SPANNER_STATISTICS` and set `ALLOW_GC=FALSE`. Run all measurements on the final data. Set both QueryOptions fields explicitly for every PLAN and PROFILE.

| Package | Distinct A / B at build | Schema at build | Join at v4 | Join at v5–v9 |
| --- | --- | --- | ---: | ---: |
| `before` | 2 / absent | No B or indexes | ByB 50,010 | ByB 50,010 |
| `column` | 2 / 1,000 | B populated, no indexes | ByB 50,010 | ByB 50,010 |
| `indexes` | 2 / 1,000 | Both indexes | ByA 110 | ByB 50,010 |
| `flip` | 1,000 / 2 | Both indexes | ByA 110 | ByA 110 |

Each cell gives the chosen index and total rows scanned. Ten driving rows each matched either 5,000 or 10 index entries on the leading key. Filtering on the other column left 50 matches in both cases.

## Using older statistics after adding a column and indexes

An older statistics package remained selectable after schema changes and kept both new indexes available. In all four runs, the `v4` self-join read 50,010 rows with statistics taken just before index creation and 110 rows with statistics taken just after index creation, even though no user rows changed between those two builds. At `v5` through `v9`, both packages read 50,010 rows, and updating statistics after reversing the distributions reduced the scan to 110 rows. These comparisons cannot separate the effects of index metadata from variation between statistics samples.

The single-table query returned 5 rows in all cases. At `v4`, it read 15 rows with the package that predated column `B`, 5,005 rows with the next package, and 15 rows with the package built after index creation. Refreshing statistics did not produce a monotonic reduction.

### A full scan confined to v5

```sql
SELECT Id,Payload FROM Choice WHERE A=@a AND B=@b
```

Bind both INT64 parameters to 1. With `column`, v4 and v6–v9 used ChoiceByB and read 5,005 rows. At v5 the table scan reported `Full scan=true` and read all 10,000 rows. The effective version stayed at v5. With `indexes`, all six versions picked ChoiceByA and read 15 rows. This second example of a [v5 full scan](omni-optimizer-controls-20261212.md) is specific to the Omni fixture. The earlier managed comparison used Docs.

### Forcing the same index still left a choice

Both forced queries restricted only the trailing key `Id BETWEEN 5000 AND 5010`. At v4–v6 both scanned 10,000 index entries plus 11 table rows with every package. At v7–v9, `ChoiceByA` read 11 entries with the first three packages and 10,000 with `flip`. For `ChoiceByB` the counts reversed. The 11-entry index scans reported 2,001 seeks. The 10,000-entry index scans omitted the counter. Fewer rows alone cannot establish lower latency.

Four fresh databases gave the same [scan observations](evidence/omni-statistics-lifecycle-20261212/scans.csv). Each ran four queries at six versions with four packages twice, or 192 PLAN/PROFILE pairs. PROFILE confirmed the requested version and package and the expected row multiset in each pair. PLAN matched PROFILE after removing node execution statistics. Plan IDs group equal node lists within the first run. The other three runs repeated the same scan counts and targets.

## Rebuilding statistics after a large delete

On Omni `2026.r6.1`, rebuilding statistics after deleting 40,000 of 50,000 rows in `swapb` reduced the scan count for one self-join in both dialects. Before the server restart, its self-join at v5, v8, and v9 scanned 50,010 rows with either pre-delete package and 110 with either post-delete package. Both paths returned a count of 50 on the same 10,000 remaining rows, whereas at v4 all four packages produced 50,010 reads. This comparison measures scan work only.

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#construct-a-new-statistics-package) recommends running `ANALYZE` after bulk changes. To isolate package selection, we made all measurements on the surviving rows. We ran two builds before the deletes (`pre1`, `pre2`) and two afterward (`post1`, `post2`). Every query named a package explicitly.

| Table | Rows before → after | Distinct A / B before → after |
| --- | ---: | --- |
| `swapa` | 50,000 → 10,000 | 1,000 / 40,002 → 1,000 / 2 |
| `swapb` | 50,000 → 10,000 | 40,002 / 1,000 → 2 / 1,000 |
| `scaled` | 50,000 → 10,000 | 1,000 / 2 → 1,000 / 2 |
| `steady` | 10,000 → 10,000 | 1,000 / 2 → 1,000 / 2 |

```sql
SELECT COUNT(*) FROM swapb x JOIN swapb y
ON x.a=y.a AND x.b=y.b WHERE x.id BETWEEN @p1 AND @p2
```

Bind 1 and 10. After restarting the same server, both dialects gave the following scan totals on **both** `swapa` and `swapb`. Each cell compares a pre-delete package with a post-delete package. The two builds at each stage agreed. The lookup uses `a=1 AND b=1` and returns five rows.

| Query | v4 | v5 | v8 and v9 |
| --- | ---: | ---: | ---: |
| Self-join | 50,010 → 110 | 50,010 → 110 | 50,010 → 110 |
| Select id | 5,000 → 10 | 5,000 → 10 | 5,000 → 10 |
| Select id and length of payload | 5,005 → 15 | 5,005 → 10,000 | 5,005 → 15 |

In `swapb`, ten outer rows drove 50,000 reads through the index on A or 100 through the index on B. In `swapa` the indexes exchanged roles. The v4 crossover here limits how far the [earlier v4 to v5 result](ndv-index-choice-20261212.md) generalizes. The setups differ in data history, table sizes at build time and SQL. This experiment does not isolate the reason for the restart difference.

At v5, fetching the unindexed payload changed the tradeoff. The pre-delete path read 5,000 index entries and fetched five base rows. Both newer packages scanned all 10,000 base rows. On `scaled` and `steady`, the same projection used a v5 full scan with all four packages after restart. Before restart only GoogleSQL with `pre2` did so on these controls, even though no rows changed between `pre1` and `pre2`. The control joins always read 110 rows.

Use the [DDL, data formulas, SQL, package order and scan patterns](evidence/omni-statistics-lifecycle-20261212/deletes.json) with the [measurements](evidence/omni-statistics-lifecycle-20261212/deletes.csv). In each of 2,048 groups, the two PROFILEs surrounding PLAN matched its plan nodes after excluding execution statistics. Both executions reported the requested version and package, returned the expected multiset and matched the sum of the scan counters. No managed database was used for this experiment.

### Building statistics between seed commits

On 2026-12-14 JST, Omni `2026.r6.1` and `2026.r4-lts.3` (GoogleSQL, `linux/arm64`, effective optimizer `v9`) ran the `swapb` self-join in fresh databases. Neither run included a restart. Each database ran 20 insert commits of 2,500 rows to reach 50,000 and 16 delete commits of 2,500 rows to remove IDs 10,001 through 50,000.

Each database pinned one statistics package built after commit 20 or 36. LTS reversed the case order and added a package built on an empty table before commit 1. Both sides ran the same SQL (bounds 1 and 10) for one warmup and three agreeing pairs per stage, with an all-column `seed_check` verifying 10,000 survivors.

| Omni | Commits before `ANALYZE` | Package | Inner index | `rows_scanned` | `deleted_rows_scanned` |
|---|---:|---|---|---:|---:|
| 2026.r6.1 | 20 | `analyze_20261214_09_11_19UTC` | `swapbbya` | 50,010 | 0 |
| 2026.r6.1 | 36 | `analyze_20261214_09_14_10UTC` | `swapbbyb` | 110 | 40,000 |
| 2026.r4-lts.3 | 36 | `analyze_20261214_09_18_22UTC` | `swapbbyb` | 110 | 40,000 |
| 2026.r4-lts.3 | 20 | `analyze_20261214_09_21_46UTC` | `swapbbya` | 50,010 | 0 |
| 2026.r4-lts.3 | 0 | `analyze_20261214_09_25_06UTC` | `swapbbya` | 50,010 | 0 |

`rows_scanned` counts 10 outer rows plus 50,000 rows on `A` or 100 on `B`, while `deleted_rows_scanned` counts the 40,000 deleted rows traversed on `B`. Read the counters separately. Independent databases leave physical history uncontrolled, so these observations alone cannot establish a latency improvement.

A second replay reproduced the inner index and both counts for all five cases. Its five reports shared the `fixture.seed_input_sha256` prefix `23bd0b5435df` and the `fixture.seed_check.rows_sha256` prefix `be5c43d99891`. DML formatting affects the input digest. The all-column multiset check verifies the 10,000 surviving rows.

<details>
<summary>Replay with command-owned databases from the repository root (Docker, Go and jq)</summary>

Use the [fixture timing option](../../../cmd/spanner-query-gen/README.md#optimizer-and-runtime-selection-for-seeded-fixtures) with the same SQL on both sides. Run with no emulator host or optimizer overrides in the environment. Compare the input and row hashes across independent reports. Generated package names vary.

```sh
set -eu
jq -e '.targets[] | select(.kind=="omni" and .tag=="2026.r4-lts.3") |
  .platforms[] | select(.platform=="linux/arm64") |
  .digest=="sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b"' \
  runtime_targets.json >/dev/null
d=$(mktemp -d)
src=knowledge/research/runtime-verification/evidence/omni-statistics-lifecycle-20261212/deletes.json
jq --arg x "'x'" '.dialects.gsql as $g | {
  version:"v1alpha1", ddl:$g.ddl[3:6], analyze:true,
  seed_commits:(
    [range(1;50001;2500) as $i |
      ["INSERT INTO swapb (id,a,b,payload) SELECT n, IF(n <= 10000, IF(n <= 5000, 1, 1000), n), IF(n <= 10000, 1 + MOD(n-1, 1000), 1), REPEAT(\($x),128) FROM UNNEST(GENERATE_ARRAY(\($i), \($i+2499))) AS n"]] +
    [range(10001;50001;2500) as $i |
      ["DELETE FROM swapb WHERE id BETWEEN \($i) AND \($i+2499)"]]),
  seed_check:{sql:"SELECT id,a,b,payload FROM swapb"}
}' "$src" > "$d/post.json"
jq '.analyze_after_seed_commit=20' "$d/post.json" > "$d/pre.json"
jq '.analyze_after_seed_commit=0' "$d/post.json" > "$d/empty.json"
jq '.dialects.gsql.queries["swapb-join"] as [$sql,$values] |
  def param: {type:{code:"INT64"},value:tostring};
  {version:"v1alpha1",pairs:[{case_id:"swapb-join",baseline_sql:$sql,candidate_sql:$sql,
    bindings:{p1:($values[0]|param),p2:($values[1]|param)}}]}' "$src" > "$d/join.json"
jq --slurpfile data "$src" '(.targets[] | select(.kind=="omni")) |=
  (.tag=$data[0].runtime.version | .platforms=[
    {platform:"linux/amd64",digest:"sha256:1601e600f0b2a26262dabf0df772858ab63368dc655bfda2fb4edc7067dfdb15"},
    {platform:"linux/arm64",digest:$data[0].runtime.image_digest}])' runtime_targets.json > "$d/r61.json"
run_join() {
  go run ./cmd/spanner-query-gen profile-compare --optimizer-version 9 --warmup 1 --repeat 3 \
    --capture "$d/join.json" "$@"
}
run_join --runtime-targets "$d/r61.json" --fixture "$d/pre.json" --fixture "$d/post.json" > "$d/r61-out.json"
run_join --fixture "$d/post.json" --fixture "$d/pre.json" --fixture "$d/empty.json" > "$d/lts-out.json"
jq -c '.fixtures[].report | [.fixture.analyze_after_seed_commit, .fixture.seed_input_sha256,
  .fixture.seed_check.rows_sha256, .optimizer.effective,
  ([.comparisons[].samples[] | (.baseline,.candidate) | [.rows_scanned,.deleted_rows_scanned]] | unique)]' \
  "$d/r61-out.json" "$d/lts-out.json"
```

</details>

### Comparing package names across databases

A package name alone cannot identify a database. The GoogleSQL and PostgreSQL databases produced the same name for their first builds, and GoogleSQL `post2` shared a name with PostgreSQL `post1`. A separate review of 117 managed records from 27 files found 13 distinct automatic names, with a maximum interval of 68.11 hours from the timestamp in a name to an observation. These records do not establish database continuity or verify a three-day generation interval.

The [historical sample references](evidence/omni-statistics-lifecycle-20261212/observations.json) also locate nine managed catalog queries that marked v9 as the default from September 24 through October 29, 2026 UTC. Each confirms the flag only at the time of that query.

## Early manual builds

Four empty databases each acquired an automatic statistics package. In two databases, the server recorded the manual `SCAN_STATISTICS` state between the start and successful completion of the initial automatic build, and both package names were visible in the final sample. This checks startup behavior on Omni, and it neither identifies any cancellation request nor establishes how a periodic build behaves on managed Spanner.

Use four new GoogleSQL databases without user tables. Omit `ANALYZE` in the control. Submit it before the first catalog query, after that query or after five seconds in the other three. Read the same statistics catalog every five seconds through 160 seconds. All final packages had `ALLOW_GC=TRUE`.

The [startup timeline](evidence/omni-statistics-lifecycle-20261212/startup.csv) gives UTC times on 2026-12-12. Match server log events by database and automatic package ID, and manual events by DDL operation ID. The automatic start and completion come from the builder. The `auto_ddl_complete` column records the later CREATE STATISTICS completion log. First visibility is the first positive catalog sample, which can precede that log. The two overlaps lasted about 198 ms and 0.8 ms from the manual state marker to automatic construction completion. These are observed intervals between log messages.

### ANALYZE at database creation

On Omni `2026.r6.1`, a successful GoogleSQL `CreateDatabase` request with `ANALYZE` in `extraStatements` did not establish that a manual statistics package was available. Across two databases (one empty and one created with a table), only `auto_*` appeared through the last samples before the separate request (162.6 and 167.0 seconds after creation). In each database, the first recorded `SCAN_STATISTICS` marker belonged to the subsequent separate `UpdateDatabaseDdl` `ANALYZE` call, and both catalogs showed `analyze_*` alongside `auto_*` about six seconds after that request. This observation window cannot rule out later effects.

PostgreSQL rejected all three nonempty `extraStatements` lists, including `CREATE TABLE` alone. In both dialects, submitting `ANALYZE` separately immediately after creation produced both packages, with the manual scan marker preceding successful automatic construction by about `139 ms` in GoogleSQL and `38 ms` in PostgreSQL. These startup events do not establish how a periodic automatic build responds to `ANALYZE`.

The [15 creation requests](evidence/omni-statistics-lifecycle-20261212/first-build.json) include exact extra statements, catalog SQL, observed package names and server times. Use a fresh database per request. Submit the first six arms per dialect concurrently and sample the catalog about every two seconds. Match automatic events by database and package ID and manual events by DDL operation ID. The intervals depend on scheduling.

| Arm | When to submit a separate ANALYZE | Catalog observation |
| --- | --- | --- |
| plain, table | Never | Automatic package at the first positive sample in each successful run |
| early, after | Immediately after creation succeeds or two seconds later | Both packages in each dialect. Only the immediate requests overlapped automatic construction |
| init, both | After sampling the catalog for over 160 seconds | GoogleSQL changed from one package to two after the separate request |

Three additional GoogleSQL controls checked validation. Two consecutive `ANALYZE` statements succeeded, as did one between two table definitions. Both tables appeared in the returned DDL. The four-second samples covered only about 73 seconds and saw neither package in either control. Replacing the middle statement with `ANALYZE BROKEN` returned `INVALID_ARGUMENT`, and the database lookup returned `NOT_FOUND`.

## Restoring statistics packages

Omni restored the names and `ALLOW_GC` flags of all five statistics packages. Selecting the same package by name did not reproduce every plan. Each restored database accepted 48 requests per retained manual package in the first replay. We checked the automatic package only in the catalog.

Repeat the four stages above in a fresh database. After the final measurements create an on-demand backup with a 48-hour expiry on isolated S3-compatible storage. Restore it to a new database in the same deployment without running `ANALYZE`. Verify all 10,000 rows against the final fixture, query `INFORMATION_SCHEMA.SPANNER_STATISTICS`, and replay the 192 PLAN and PROFILE pairs with explicit optimizer versions and package names.

Stop the source deployment. On a fresh deployment of the same image, register the same external storage, list its backup descriptors and import the matching descriptor with 24-hour retention. The CLI timed out at 240 seconds. The operation later completed and the backup reached `READY` with the same version time. Restore it and repeat the checks without running `ANALYZE`.

In each restore, all 192 pairs matched the source database on effective optimizer version, statistics package and result multiset. Normalized plans and scan totals changed in 16 pairs. Six additional pairs kept the same plan and scan total but differed in Seek Count. The two restored databases agreed on all 192 normalized plans and all 22 differences from the source. Each combination below ran twice per restore.

| Query and package | Version | Source → restored | Pairs |
| --- | --- | --- | ---: |
| Single table, `indexes` or `flip` | v5 | ChoiceByA and table lookup → full table scan, 15 → 10,000 rows | 4 |
| Single table, `indexes` | v4 and v6–v9 | ChoiceByA → ChoiceByB, 15 → 5,005 rows | 10 |
| Self-join, `indexes` | v4 | ChoiceByA → ChoiceByB, 110 → 50,010 rows | 2 |
| Forced ChoiceByB, `flip` | v7–v9 | 22 rows in both runs, index Seek Count 2,001 → 5 | 6 |

On the fresh deployment, wait 105 seconds after the replay and append ` /* delayed */` to each SQL string. All 192 pairs reproduced the immediate replay, including effective options, result multisets, normalized plans and scan counters. The comment changes the SQL text but does not guarantee a cache miss.

See the [restore comparison](evidence/omni-statistics-lifecycle-20261212/restore.json). These observations test package availability and plan selection. They do not reveal histogram contents or isolate the cause of the changes. No managed backup was tested.

The [earlier setup attempts](evidence/omni-statistics-lifecycle-20261212/inputs.json) failed once without external storage and three times while obtaining credentials. The successful run used an isolated in-memory endpoint with test credentials and the S3 XML namespace on multipart upload responses.

## Rebuilding the two indexes in opposite orders

On Omni `2026.r6.1`, rebuilding `ChoiceByB` reproduced the `Seek Count` drop seen in the restore without reproducing the plan changes. In two fresh GoogleSQL databases, run the four-stage fixture above and measure before and after creating an unrelated empty table. Drop and recreate one index at a time using its original name and DDL (`A` then `B` in one database, and `B` then `A` in the other), replay the same 192 pairs after each rebuild, then run `ANALYZE` again and alternate the retained names with the new package.

All original package selections preserved the source plans and scan totals. With `flip` at `v7` through `v9`, the forced `ChoiceByB` index still read 11 entries and fetched 11 base rows, while `Seek Count` dropped from 2,001 to 5 only when `ChoiceByB` was rebuilt. In particular, the `v5` single-table reads with `indexes` and `flip` remained at 15 rows, whereas both restores read 10,000 rows.

The [rebuild checks](evidence/omni-statistics-lifecycle-20261212/rebuild.json) cover 1,056 PLAN and PROFILE pairs per database. Run each DROP and CREATE separately. For the final 288 pairs, append `refresh, indexes, flip, refresh` to the original eight package selections per query and version. The new package matched `flip` in all 24 query and version combinations.

### Previous key values still affected seeks

On a fresh database, load the final 10,000 rows directly and build both indexes. Run `ANALYZE` and keep that statistics package. For each update stage, temporarily update `B` in one transaction and reset it in another, verifying all columns so that only two `B` values (`1` and `1000`) are live at measurement time. Run the query over the same `Id` range (`5000` to `5010`) on `ChoiceByB`.

On `v7` through `v9`, the index read 11 entries and the table read 11 rows throughout. Over this short run, `Seek Count` followed `2H + 1`, where `H` is the number of distinct `B` values written since index creation, including the two live values. Reusing previously written values for different `Id` values did not increase `Seek Count`. Running a fresh `ANALYZE` left 4,019 seeks even when explicitly selecting the new statistics package, whereas rebuilding only `ChoiceByB` reduced `Seek Count` back to `5` under either package. Across 600 pairs on `v5` through `v9`, neither the normalized plans nor the scan totals changed within a query and version. This pattern is consistent with prior index entries affecting navigation, though it does not establish how long the effect persists or whether a storage block retains tombstones.

```sql
SELECT Id,Payload FROM Choice@{FORCE_INDEX=ChoiceByB} WHERE Id BETWEEN 5000 AND 5010
```

Execute the [history steps](evidence/omni-statistics-lifecycle-20261212/history.json) in the recorded order. Commit each update separately. After each reset, compare all four queries at v5–v9, twice with the retained initial package. For the last two steps use the recorded four selections instead. Each entry below is the index counter for the query above at v7–v9. The table scan omitted this counter.

| Temporary B values and IDs | Distinct B values written since index creation | Seek Count |
| --- | ---: | ---: |
| None | 2 | 5 |
| Write 1, 2, 10, 100, then 998 distinct values starting at 2 over IDs 1–998 | 3, 4, 12, 102, 1,000 | 7, 9, 25, 205, 2,001 |
| Reuse those values below, above and inside the requested ID range | 1,000 | 2,001 |
| Add 998 new values over IDs 8,001–8,998 | 1,998 | 3,997 |
| Add 11 new values over IDs 5,000–5,010 | 2,009 | 4,019 |
| Run `ANALYZE` and alternate both packages | 2,009 | 4,019 |
| Recreate `ChoiceByB` and alternate both packages | 2 | 5 |

## Keep `ANALYZE` in a separate DDL request

On Omni `2026.r6.1` in both GoogleSQL and PostgreSQL, placing two `ANALYZE` statements in one `UpdateDatabaseDdl` call left the first statistics package in place and failed the second with operation error code `6` (`ALREADY_EXISTS`) and no error message. Across all 6 failing batches, both statements shared a schema change identifier, and the server log reported that same integer as the ID of a statistics package already in `READY` state. That integer matched the first statement's progress start time in Unix microseconds, and the failure occurred several seconds after the request began.

```json
{"statements":["ANALYZE","ANALYZE"]}
```

We submitted this request twice per dialect. In a third request per dialect, we inserted an `ALTER TABLE ... ADD COLUMN` statement between the two `ANALYZE` statements, and both the first package and the added column survived the failed operation. Check [`commitTimestamps`](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/UpdateDatabaseDdlMetadata) and the catalog before retrying. Two successive requests containing a single `ANALYZE` each succeeded in both dialects.

In a separate control, `CREATE INDEX` started at `05:01:14 UTC` and the following `ANALYZE` had a progress start at `05:01:24 UTC`. Both databases produced `analyze_20261212_05_01_14UTC`, showing that the name tracked the first statement’s progress start to the second in these two requests. These observations describe Omni only and do not establish how managed Spanner executes such a batch.

## Check package eligibility separately from the catalog

In both dialects, pinning a package on the database made an `ALLOW_GC=TRUE` package selectable by name through either `QueryOptions` or a statement hint once the pin took effect. Immediately after switching from automatic package `A` to manual package `Q`, `DATABASE_OPTIONS` showed `Q`, yet explicit `A` still succeeded and `Q` failed. Around 50 seconds later, `A` failed and `Q` succeeded. These are sample timings, and this test checks only whether a query can select a package, without measuring 30-day garbage collection.

We also retained a same-named manual package `X` only in the GoogleSQL database and another package `Y` only in the PostgreSQL database. Each name worked only in the database where garbage collection had been disabled. Scope package identifiers to the database.

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#garbage-collection-of-statistics-packages) allows selecting a package if the database pins it or if garbage collection is disabled. The `ALTER STATISTICS` sections of the [GoogleSQL](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/data-definition-language) and [PostgreSQL](https://docs.cloud.google.com/spanner/docs/reference/postgresql/data-definition-language) references state the stricter rule for hints. Both Omni tests reproduced the pin exception.

| Dialect | Pin A, last rejection → first success (s) | Switch to Q, last rejection → first success (s) |
| --- | ---: | ---: |
| GoogleSQL | 44.455 → 52.641 | 40.205 → 48.376 |
| PostgreSQL | 42.998 → 51.187 | 43.416 → 51.616 |

Times run from the DDL commit to receipt of the named API PROFILE response, using server and client clocks. The probes sampled roughly every eight seconds. The table gives observations, not a propagation guarantee.

### Replay the package checks

1. Use the [three-row seed, DDL batches and observations](evidence/omni-statistics-lifecycle-20261212/packages.json). Retain the initial manual package P with `ALLOW_GC=FALSE`. Record the automatic package A, the first double request’s Q and the following single request’s R. Leave GC enabled on A, Q and R.
2. Pin A, run the remaining DDL batches and switch the pin to Q after A becomes selectable. To replay the cross-database control, run the two databases in parallel and choose two manual names present in both. Retain X only on GoogleSQL and Y only on PostgreSQL. The [management guide](https://docs.cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer) scopes name uniqueness to a database. Substitute the observed package names and database ID in the recorded SQL.
3. Request version 9 for `SELECT COUNT(*) AS n FROM tiny`. Compare a named API option with its statement hint, `latest` through both routes, and an omitted package. Use separate strong single-use reads for PLAN and PROFILE. Each dialect had 374 successful pairs with identical plans after dropping execution statistics, three scanned rows and a count of three. Both calls in each of the other 152 pairs returned `INVALID_ARGUMENT` because the requested package was neither frozen nor effectively pinned.

In the final sample, omitting the package selected Q and `latest` selected Y in both databases. GoogleSQL still rejected Y by name. Earlier, `latest` selected Q while a direct request for Q failed in both databases. An empty package name in PROFILE identifies no specific package. Read the reported name even when the catalog already shows the desired pin.

## Reading an old snapshot after a restart

On Omni `2026.r6.1` in both dialects, an exact read timestamp reproduced the historical data and catalog as of that timestamp, but it did not lock in which statistics packages could be requested by name.

For each dialect, insert `(1,1)`, `(2,1)`, and `(3,2)` into `tiny` and wait for automatic package `A`. Next, run `ANALYZE` to create `P`, set `ALLOW_GC` to `false` on `P`, create `Q` with `ANALYZE`, pin `Q` at the database level, and create `R` with `ANALYZE`, issuing each DDL statement separately. Use the five DDL commit timestamps together with 1 microsecond on either side of each, yielding 15 timestamps per database. At each timestamp, read `SPANNER_STATISTICS` and `DATABASE_OPTIONS`, and run `SELECT COUNT(*) AS n FROM tiny` with optimizer version `9`, pairing `PLAN` with `PROFILE` across `A`, `P`, `Q`, `R`, an omitted package, and `latest`. Run the first two rounds before restarting, the third after the first restart, and the last two after a second restart on the same volume. Use the same read timestamps in every round.

Once the pin took effect, naming `P` or `Q` succeeded even one microsecond before `P` existed, while naming `A` or `R` failed. Between the last two rounds, insert `(4,2)`, disable GC on `R`, and enable GC on `P`, keeping `Q` pinned. Across all 15 old timestamps, `R` now succeeded and `P` failed, even where the historical catalog showed `P` retained, and omitting the package still selected `Q`. Strong reads counted 4 rows, whereas every successful historical `PROFILE` counted and scanned 3 rows.

All 300 catalog reads matched the DDL boundaries. Of the 900 historical `PLAN` and `PROFILE` pairs, 570 succeeded with matching plans once execution statistics were removed, and 330 failed in both modes with `INVALID_ARGUMENT`. Immediately after the first restart, `latest` reported an empty package name while omitting the package selected `Q`. An empty name alone cannot establish that the optimizer used no statistics.

The [replay data](evidence/omni-statistics-lifecycle-20261212/restart.json) include the DDL, commit times, package names and results in request order. Another 616 PLAN and PROFILE pairs used strong reads. The API and statement hint agreed when both were tested. On the first restart, the two existing databases kept their original four catalog entries. A fresh GoogleSQL database without a user table first showed an automatic package between the polls at 122 and 127 seconds after creation. This short test cannot establish the interval between successive automatic packages.

For a control with repeated builds on unchanged rows, see [same rows, different packages](omni-optimizer-controls-20261212.md#same-rows-different-packages). The v1 query scanned 20,000 rows with one package and 30 with another.

## Remaining scope

The [optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview) describes a three-day generation interval and eligibility for garbage collection after 30 days. Neither the interval nor actual collection was verified here. Sample contents, encryption and billing also remain open. See the [optimizer controls](omni-optimizer-controls-20261212.md) for explicit package selection, pins and version overrides.
