---
type: Research Note
title: Timestamp Condition without tiered storage
description: A 33,792-row PROFILE replay compares timestamp predicate pushdown on managed Spanner and two Omni releases without tiered storage.
tags: [managed-spanner, spanner-omni, emulator, query-plan, profile, commit-timestamp]
status: draft
sources:
  - id: observations
    resource: evidence/timestamp-condition-20261207/observations.json
    title: Paired PROFILE counts, scan conditions and replay bindings
  - id: probe
    resource: evidence/timestamp-condition-20261207/probe.go.txt
    title: DDL, transaction seed and PROFILE replay
  - id: commit-timestamps
    resource: https://docs.cloud.google.com/spanner/docs/commit-timestamp#optimize-recent-data-queries-with-commit-timestamps
    title: Optimize recent-data queries with commit timestamps
  - id: tiered-storage
    resource: https://docs.cloud.google.com/spanner/docs/sql-best-practices#optimize-timestamp-predicate-pushdown
    title: Timestamp predicate pushdown and age-based tiered storage
---

# Timestamp Condition without tiered storage

On December 7, 2026 JST, managed Spanner GoogleSQL matched Spanner Omni
`2026.r4-lts.3` and `2026.r6` across a 33,792-row `PROFILE` replay
without tiered storage. On a non-key commit timestamp column
(`Events.CommitTs`), a cutoff excluding every row yielded zero scanned
rows with the hint omitted or set to `TRUE`, and 33,792 with `FALSE`.
With 1,024 matches, all three settings scanned 33,792 rows.

## PROFILE results

Every row below lists the shared result for managed Spanner and both
Omni releases at optimizer version 9, ordered by hint setting as
omitted, `TRUE`, and `FALSE`. "Matching rows" is the `COUNT(*)` value
inside the single aggregate output row.

| Predicate and cutoff | Matching rows | Rows scanned (omitted / TRUE / FALSE) | Timestamp Condition (omitted / TRUE / FALSE) |
| --- | ---: | --- | --- |
| `Events.CommitTs > @cutoff`, last commit in the earlier cohort | 1,024 | 33,792 / 33,792 / 33,792 | yes / yes / no |
| `Events.CommitTs > @cutoff`, latest commit in the table | 0 | 0 / 0 / 33,792 | yes / yes / no |
| `Events.CommitTs >= @cutoff`, after the latest commit and before the queries | 0 | 0 / 0 / 33,792 | yes / yes / no |
| `Events.PlainTs > @cutoff`, future cutoff | 0 | 33,792 / 33,792 / 33,792 | no / no / no |
| `KeyEvents.CommitTs > @cutoff`, last commit in the earlier cohort | 1,024 | 1,024 / 1,024 / 1,024 | yes / yes / no |

Zero-scan profiles still record one execution of the `Scan` operator,
with `0` `scanned_rows` on the operator and `0` `rows_scanned` in query
statistics. On `Events`, `Residual Condition` remained in the plan under
every hint setting. On `KeyEvents`, `Seek Condition` bounded the leading
primary key under every setting. The plain timestamp, upper-bound
(`<=`), and disjunction controls had no `Timestamp Condition`, whereas
the lower-bound predicate kept it when combined with `AND Id >= 0`.

The full matrix covered 12 cases across three hint settings with three
repetitions in rotating order (108 profiles per engine). Managed Spanner
matched each Omni image on query-level and `Scan`-level row counts, one
`Scan` execution per profile, aggregate values, and the presence and
owners of `Timestamp Condition`, `Seek Condition`, `Residual Condition`,
and `Split Range`. Omni `2026.r6` at optimizer version 7 agreed on the
same fields in a separate 36-query run. Emulator `1.5.59` returned the
expected aggregates for the 12 unhinted queries without a query plan or
scan counters, and failed all 24 explicitly hinted queries with
`InvalidArgument: Unsupported hint: ALLOW_TIMESTAMP_PREDICATE_PUSHDOWN.`

Use the scan counters to quantify the effect for a given cutoff. These
measurements cover scan row counts for this fixture. HDD reads, physical
read bytes, and latency effects were outside the comparison. The
[commit timestamp guide](https://docs.cloud.google.com/spanner/docs/commit-timestamp#optimize-recent-data-queries-with-commit-timestamps)
covers general I/O reduction for recent-data queries, and the
[SQL best practices](https://docs.cloud.google.com/spanner/docs/sql-best-practices#optimize-timestamp-predicate-pushdown)
state the additional conditions for reading only from SSD when a spill
policy is configured.

## Reproduction

Use the GoogleSQL schema below. Both tables use the default storage
configuration with no explicit locality group or spill policy. The only
timestamp key is the leading primary key column in `KeyEvents`.

```sql
CREATE TABLE Events (
  Id INT64 NOT NULL,
  CommitTs TIMESTAMP NOT NULL OPTIONS (allow_commit_timestamp=true),
  PlainTs TIMESTAMP NOT NULL,
  Payload BYTES(512) NOT NULL
) PRIMARY KEY (Id);

CREATE TABLE KeyEvents (
  CommitTs TIMESTAMP NOT NULL OPTIONS (allow_commit_timestamp=true),
  Id INT64 NOT NULL,
  Payload BYTES(512) NOT NULL
) PRIMARY KEY (CommitTs, Id);
```

The [replay probe](evidence/timestamp-condition-20261207/probe.go.txt)
inserts the same 33,792 logical rows into each table using
random-looking 512-byte payloads from a fixed seed, writing 32 batches of
1,024 rows (`Id = 32*j`) followed by a final 1,024-row batch
(`Id = 32*j+1`). Each batch commits both tables together, writing the
actual commit timestamp to `CommitTs` via `spanner.CommitTimestamp` and
a pre-batch client timestamp to `Events.PlainTs`.

Run these statements in `PROFILE` with `@cutoff` bound as `TIMESTAMP` to
each engine's own observed commit times. Bind the last commit of the
earlier cohort to match 1,024 rows or the final batch's commit to match
zero. The second aggregate checks the total payload length of those rows.

```sql
@{OPTIMIZER_VERSION=9}
SELECT COUNT(*), COALESCE(SUM(BYTE_LENGTH(Payload)),0)
FROM Events WHERE CommitTs > @cutoff;

@{OPTIMIZER_VERSION=9, ALLOW_TIMESTAMP_PREDICATE_PUSHDOWN=TRUE}
SELECT COUNT(*), COALESCE(SUM(BYTE_LENGTH(Payload)),0)
FROM Events WHERE CommitTs > @cutoff;

@{OPTIMIZER_VERSION=9, ALLOW_TIMESTAMP_PREDICATE_PUSHDOWN=FALSE}
SELECT COUNT(*), COALESCE(SUM(BYTE_LENGTH(Payload)),0)
FROM Events WHERE CommitTs > @cutoff;
```

For an automated replay, copy `probe.go.txt` to a scratch `probe.go` and
run it from the repository's `tools` module with `go run /path/to/probe.go`.
Leave `SPANNER_EMULATOR_HOST` unset. For local runs, use the `image` field
under `runs` in the [observations](evidence/timestamp-condition-20261207/observations.json).
The `linux/arm64` digests correspond to Omni `2026.r4-lts.3` (`omni_lts`),
Omni `2026.r6` (`omni_r6` and `omni_r6_v7`), and Emulator `1.5.59`
(`emulator`).

- For each Omni image pass `--optimizer 9 --image <image>`. For the r6
  control pass `--optimizer 7 --image <image> --repeats 1`.
- For the Emulator pass `--emulator <image> --repeats 1` without a version hint.
- For managed Spanner set `TIMESTAMP_REPLAY_INSTANCE` to a dedicated instance
  resource and pass `--optimizer 9 --managed-fresh`. This creates a disposable
  GoogleSQL database. The replay drops it only after the create operation
  returns the requested database. If creation times out, check its status
  separately.

The probe emits a JSON line for the seed and one for each query attempt.
Check the `error` fields even when the process exits successfully. Only the
24 hinted Emulator attempts returned errors in this capture.

The [compact observations](evidence/timestamp-condition-20261207/observations.json)
retain the SQL for all controls, actual bindings, image digests,
aggregate checks, and scan statistics. The managed run created one
disposable GoogleSQL database and verified that `GetDatabase` returned
`NotFound` after deletion.
