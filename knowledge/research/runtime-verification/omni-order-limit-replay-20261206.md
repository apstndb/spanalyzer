---
type: Research Note
title: ORDER BY LIMIT scans, commit contention, and request tags in Spanner Omni
description: A pinned Omni replay measured the effect of index direction and coverage on scans and tested concurrent commits and query-statistics grouping independently.
tags: [spanner-omni, query-plan, order-by, limit, locks, query-stats, runtime-verification]
status: draft
sources:
  - id: replay
    resource: evidence/omni-order-limit-replay-20261206/observations.json
    title: Per-case PROFILE, Commit RPC and query-statistics measurements
  - id: payload
    resource: evidence/omni-order-limit-payload-20261214/observations.json
    title: Unindexed payload updates during ordered reads
  - id: controls
    resource: evidence/omni-order-limit-payload-20261214/controls.json
    title: Longer commit observation window and query statistics polling
  - id: secondary-indexes
    resource: https://docs.cloud.google.com/spanner/docs/secondary-indexes
    title: Spanner secondary indexes
  - id: request-tags
    resource: https://docs.cloud.google.com/spanner/docs/introspection/troubleshooting-with-tags
    title: Spanner request-tag grouping
---

# ORDER BY LIMIT scans, commit contention, and request tags in Spanner Omni

On December 6, 2026 JST, Spanner Omni `2026.r4-lts.3` (`linux/arm64`)
executed 26 `PROFILE` queries, 81 controlled writer commits, and a
query-statistics grouping check. The [observations](evidence/omni-order-limit-replay-20261206/observations.json)
record the image digest, exact SQL, settings, and case-level results.
Managed Spanner and Emulator behavior remain unmeasured here.

The [managed replay](managed-order-limit-20261206.md) records the later cross-engine comparison.

## Scan work and sort placement

A three-row `Songs` fixture with primary key `(SingerId, AlbumId, TrackId)`
and ascending index `SongsBySongName(SongName)` established the baseline.
Sorting ascending with `LIMIT 1` at optimizer v9 had `Full scan=true`
and stopped after scanning one row. Descending order on the ascending
index at v5 and v9 scanned all three rows and introduced `Sort Limit`. The indexed `SELECT *`
and the descending primary-key query also scanned all three rows, with
the latter using a base-table scan.

In the [November study](seek-count-prefix-units-20261129.md), `SingerId` on
`SeekPrefix27Names(FirstName, LastName, implicit SingerId)` was a suffix with no
equality on the two leading keys. Ordering only by `SingerId DESC` does not
reverse the complete index order. The case `id-limit-2` at size 2 ([plan
examples](evidence/seek-prefix-units-20261129/plan-examples.json) and
[fixture](evidence/seek-prefix-units-20261129/fixture.json)) used `Sort Limit`,
`Full scan=true`, and a `SingerId` `Residual Condition`. For
`SongsBySongName(SongName)`, `SongName` is the first explicit key, so opposite
logical order on `SongName` (`ORDER BY SongName DESC LIMIT 1`, scanning all
three rows with `Sort Limit`) leaves the order of primary-key tie breakers
unspecified. Neither case implies physical scan direction.

A 1,000-row fixture (`SongName` `0001` to `1000`) added `Duration` and a
second index on `SongName DESC`. All seven forced-index query shapes ran
at optimizer v4, v5, and v9, with every response reporting the hinted
optimizer version.

| Projection and order | Forced index | Index rows | Table rows | Total scanned |
| --- | --- | ---: | ---: | ---: |
| `SongName`, ascending | Ascending | 1 | 0 | 1 |
| `SongName`, descending | Ascending | 1000 | 0 | 1000 |
| `SongName`, descending | Descending | 1 | 0 | 1 |
| `Duration`, ascending | Ascending | 1 | 1 | 2 |
| `Duration`, descending | Ascending | 1000 | 1 | 1001 |
| `Duration`, descending | Descending | 1 | 1 | 2 |
| `*`, descending | Descending | 1 | 1 | 2 |

For `SELECT *` on the descending index, v5 places `Sort Limit` in the
Map side of the back join (`Distributed Cross Apply`). The index
scan reads one row at every tested optimizer version. These plans
show the effect of matching explicit index direction for these shapes.
[Secondary indexes](https://docs.cloud.google.com/spanner/docs/secondary-indexes)

## Read-write contention

The probe restored the updated row after each case in the 100-row
fixture. The reader executed its query inside a held read-write
transaction. The writer finished DML and called the `Commit` RPC, and
the reader rolled back after the RPC finished or after 550 ms, whichever
came first. Each case ran three times, and the probe verified every
commit by reading the updated row. The table below covers the
ascending-index-only layout.

| Reader | Writer | Commit still pending before reader release |
| --- | --- | ---: |
| No reader | Move another `SongName` outside the original values | 0/3 |
| Point read of `Duration` | Update the same cell | 3/3 |
| Point read of `Duration` | Update another row | 0/3 |
| Ascending or descending `LIMIT 1` on the ascending index | Update another row's unindexed `Duration` | 0/3 per order |
| Ascending `LIMIT 1` | Move a non-returned index key to `0079x`, leaving `0001` first | 3/3 |
| Ascending `LIMIT 1`, no predicate | Move row 80 from `0080` to `other-row` | 3/3 |
| Ascending `LIMIT 1`, with `SongName < '0010'` | Move row 80 from `0080` to `other-row` (outside-to-outside) | 0/3 |
| Same bounded read | Move row 80 from `0080` to `0000` (outside-to-inside) | 3/3 |

A separate layout with both index directions reproduced those controls.
With the descending index forced, the writer waited in 3/3 contests
when changing a non-returned key while leaving `0100` first. The writer
also waited in 3/3 contests against the ascending read in `PROFILE` mode
(`rows_scanned=1`) when changing the other row's key to `other-row`.

All 81 DML statements affected one row, and all 81 commits succeeded.
Every commit still pending at 550 ms completed after the reader rolled
back. The writer waited on a key outside the one row returned by the
ascending scan, and adding the bounded predicate changed which updates
waited. The probe measured contention only and did not inspect physical
lock keys or lock modes.

### Updating unindexed Duration

On December 14, 2026 JST, an Omni-only (`2026.r4-lts.3`, `linux/arm64`,
GoogleSQL) extension tested 21 separate writer commits (three rounds each of
four payload cases plus three controls) on the 1,000-row GoogleSQL fixture with
both index directions (`LOCK_DESC_INDEX=1`), distinct from the 81 commits above.
In the four index-read cases, each held reader executed `@{OPTIMIZER_VERSION=9}
SELECT SongName FROM Songs@{FORCE_INDEX=SongsBySongName} ORDER BY SongName
[DESC] LIMIT 1` in `PROFILE` mode on the forced ascending index, whereas the two
point reads used normal query mode and the no-holder control did not use
`PROFILE`. The writer ran `UPDATE Songs SET Duration = Duration + 1 WHERE
SingerId = 1 AND AlbumId = 1 AND TrackId = @id` on the returned or opposite row,
and the 550 ms observation window began after DML at the `Commit` step. Each
held reader rolled back when the RPC completed or the window ended, whichever
came first.

| Case | Reader | `rows_scanned` | Writer `@id` | Pending at 550 ms |
| --- | --- | ---: | ---: | ---: |
| `no-holder` | None | `—` | `1` | `0/3` |
| `point-overlap` | Point read of `Duration` (`TrackId = 1`) | `—` | `1` | `3/3` |
| `point-disjoint` | Point read of `Duration` (`TrackId = 1`) | `—` | `1000` | `0/3` |
| `asc-other` | `ORDER BY SongName LIMIT 1` (`0001`) | `1` | `1000` | `0/3` |
| `asc-returned` | `ORDER BY SongName LIMIT 1` (`0001`) | `1` | `1` | `0/3` |
| `desc-other` | `ORDER BY SongName DESC LIMIT 1` (`1000`) | `1000` | `1` | `0/3` |
| `desc-returned` | `ORDER BY SongName DESC LIMIT 1` (`1000`) | `1000` | `1000` | `0/3` |

All 21 DML statements affected one row, all 21 commits succeeded (`Duration`
read back as `2` or `1001`), and every held reader rolled back (`rollback OK`).
In all four forced-index `PROFILE` cases, `Commit` finished before releasing the
reader (`0/3` pending at 550 ms), whereas `point-overlap` was `3/3` pending. Do
not conflate read scan footprint with lock footprint or generalize beyond these
tested statements. See
[observations](evidence/omni-order-limit-payload-20261214/observations.json) and
[payload.patch](evidence/omni-order-limit-payload-20261214/payload.patch).

To reproduce from the repository root, start a fresh container as in
[Replay](#replay), set `OMNI_ENDPOINT`, patch the lock producer into a temporary
directory, and run it with `LOCK_DESC_INDEX=1`.

```sh
work=$(mktemp -d)
patch -s -o "$work/payload.go" \
  knowledge/research/runtime-verification/evidence/omni-order-limit-replay-20261206/locks.go.txt \
  < knowledge/research/runtime-verification/evidence/omni-order-limit-payload-20261214/payload.patch
LOCK_DESC_INDEX=1 go run "$work/payload.go"
```

### Five-second control on 100 rows

A separate control run (`long` in
[controls](evidence/omni-order-limit-payload-20261214/controls.json)) tested
100 rows with the ascending index only (`descending_index: false`), unprofiled
readers (`holder_profile: false`), three rounds per case, a 5 s guard, and a
12 s writer timeout (18 commits, 15 reader rollbacks, 18 verified readbacks).
Updating `Duration` on track 50 (`asc-payload` and `desc-payload`) was `0/3`
pending in each case at 5 s (readback `Duration=51`, `SongName='0050'`).
Updating `SongName` to `'other-row'` on track 80 (`asc-index-other-after` and
`desc-index-other-after`, readback `Duration=80`, `SongName='other-row'`) and
the `point-overlap` control on track 1 (`Duration=2`, `SongName='0001'`) were
each `3/3` pending at 5 s and completed after reader release, while
`no-holder` on track 80 was `0/3` pending. These counts describe
this fixture and timeout window only and make no general lock guarantees.

A second independent `long` run on a fresh database
([controls](evidence/omni-order-limit-payload-20261214/controls.json))
repeated the same six cases and `0/3` vs. `3/3` pending counts across 18 more
verified commits, with two statistics queries,
`SELECT COUNT(*) FROM SPANNER_SYS.LOCK_STATS_TOP_MINUTE` and
`SELECT INTERVAL_END, COUNT(*) FROM SPANNER_SYS.LOCK_STATS_TOP_MINUTE GROUP BY INTERVAL_END ORDER BY INTERVAL_END`.
We sampled after the first `no-holder` case, immediately after the run, then
75 s and 135 s later. Those four samples returned `0`, `3` (`07:15:00Z`), `6`
(`3` in `07:15:00Z`, `3` in `07:16:00Z`), and `6` lock-statistics rows
respectively. The samples count rows in minute buckets. They cannot identify
individual locks, waiting transactions, or the time of publication.

## Request-tag grouping

In one `QUERY_STATS_TOP_MINUTE` bucket, `SELECT 900001 AS tagged_a` and
`SELECT 900002 AS tagged_b` shared one request tag and grouped into a
single row with execution count 2 and fingerprint `-3303096825799758028`.
The two untagged statements produced separate rows with execution count 1
each. Polling matched the target tag and exact untagged texts while
retaining `INTERVAL_END`. An earlier invocation of a separate probe on
the same image reported `tagged_b` as the representative `TEXT`. The
observations record that run's producer and capture hashes. The final
run reported `tagged_a` with the same fingerprint and execution count.
[Request tags](https://docs.cloud.google.com/spanner/docs/introspection/troubleshooting-with-tags)

### Polling matchers and traced minute buckets

Six follow-up runs (`poll` and `trace` in
[controls](evidence/omni-order-limit-payload-20261214/controls.json)) compared
a self-matching `TEXT LIKE '%90000%'` selector
(`fingerprint 2667333868685962432`) against an exact
`TEXT IN ('SELECT 900003 AS untagged_a', 'SELECT 900004 AS untagged_b')`
selector (`-4752433633781369835`). Both retained the tag predicate. The broad
selector returned its own text in runs 1–4 and 6 and also returned the exact
selector in runs 4 and 6. The exact selector returned only the workload rows.
In all six runs, `untagged_a` and `untagged_b` reported count `1` each, while
the shared-tag row varied by run.

Among the three gRPC-traced (`trace`) runs, sending `tagged_a` and `tagged_b`
in the same UTC minute produced `count = 2` (representative `tagged_b`) in Run
4 (`07:00:58Z`, `07:01:00Z` bucket) and `count = 1` (representative
`tagged_a`) in Run 6 (`07:03:41Z`, `07:04:00Z` bucket). Run 5 straddled the
minute boundary (`07:02:59.243Z` and `07:03:00.760Z`) and reported `count = 1`
in `07:03:00Z` (`tagged_a`) and `count = 1` in `07:04:00Z` (`tagged_b`). Both
selectors stopped at four rows in this run before either polling statement
appeared. Run 6 started before Run 5 finished. They used separate containers
and databases, each with its own `07:04:00Z` bucket.

Earlier untraced Run 1 (concurrent with `long` on a separate
database) reported an outlier `count = 21` (representative `tagged_b`) in the
`06:50:00Z` bucket. All counts and representative texts are run-specific
observations without causal inference.
[Query statistics](https://docs.cloud.google.com/spanner/docs/introspection/query-statistics)

## Replay

Use the Go client pinned by spanalyzer at `2a6c5c7` (`v1.96.2`). Copy the
[PROFILE producer](evidence/omni-order-limit-replay-20261206/profiles.go.txt)
and [lock producer](evidence/omni-order-limit-replay-20261206/locks.go.txt)
to separate `.go` files in scratch and run `go run` from the repository
root with `go.work` active and one file argument at a time. Start a
disposable container from the image digest recorded in the observations
with `start-single-server --listen-addresses=0.0.0.0`, publish gRPC port
`15000` on a loopback host port, and set `OMNI_ENDPOINT` to
`127.0.0.1:port` for each probe.

Run the PROFILE producer with `PROFILE_ROWS=3` for the three-row fixture
and unset it for the 1,000-row and query-statistics checks. For the
tag-grouping comparison, confirm that both tagged executions and both
untagged controls land in the same `INTERVAL_END`. If they span minute
buckets, repeat the probe in a fresh container before comparing counts.
Run the lock producer with `LOCK_DESC_INDEX` unset for the
ascending-index-only layout and `LOCK_DESC_INDEX=1` for the two-index
layout. Each invocation creates and seeds its own local fixture database.
Use a fresh container for another complete replay. The container used for
this run was removed after the checks.

For the `long`, `poll`, and `trace` controls under
`evidence/omni-order-limit-payload-20261214/`, patch the historical producers
into scratch with `patch -s -o`, unset `LOCK_DESC_INDEX` and `PROFILE_ROWS`,
and run each against a fresh local loopback `2026.r4-lts.3` container
(`OMNI_ENDPOINT`). Apply `long.patch` to
`../omni-order-limit-replay-20261206/locks.go.txt`, apply `poll.patch` to
`../omni-order-limit-replay-20261206/profiles.go.txt`, and apply `trace.patch`
to the resulting `poll.go`. Polling uses 10 s steps with an 80 s deadline per
selector and varies by run (Run 1 ran `long` and `poll` concurrently on
separate databases). The trial 4 `trace` log printed a literal `\n` instead of
a newline, which is a display-formatting difference only.
