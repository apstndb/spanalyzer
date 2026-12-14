---
type: Research Note
title: Comparing index layouts with pinned statistics on managed Spanner and Omni
description: A 1,000-row GoogleSQL replay measures reads and single-write mutation counts for four index layouts across two tenant distributions.
tags: [managed-spanner, spanner-omni, profile, optimizer-statistics, secondary-index, mutation-count]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-199-20261214/observations.csv
    title: Per-layout PROFILE totals and CommitStats
  - id: controls
    resource: evidence/managed-profile-199-20261214/controls.csv
    title: Existing-index and optimizer controls
  - id: workload
    resource: https://github.com/apstndb/spanalyzer/pull/199
    title: Index lifecycle fixtures and optimizer statistics selection
---

# Comparing index layouts with pinned statistics on managed Spanner and Omni

With the new `(Tenant, Occurred) STORING (Payload)` index, the read scanned exactly the 11 or 251 rows it returned. Keeping the old `(Tenant)` index alongside it cost one extra mutation per insert (7 instead of 6) with no change in rows scanned. A `Payload` update cost 4 mutations in either layout, twice the original layout's 2.

On December 14, 2026 JST, managed Spanner (GoogleSQL, Enterprise, `regional-asia-northeast1`) and Spanner Omni `2026.r4-lts.3` (`linux/arm64`) matched the [#199](https://github.com/apstndb/spanalyzer/pull/199) Omni results on all eight combinations. The [matrix](evidence/managed-profile-199-20261214/observations.csv) records the original run alongside both replays, and the [receipt](evidence/managed-profile-199-20261214/receipt.json) identifies the inputs, image, verification windows, and cleanup.

## Reads and writes

The [fixtures](https://github.com/apstndb/spanalyzer/tree/51818229dd9fb7f0679f26c666780dbd1394de70/cmd/spanner-query-gen/testdata/profile_index_lifecycle) seed 1,000 rows with `Id` from 1 to 1,000, `Tenant = MOD(Id, N)` for 50 or 2 tenants, `Occurred` set to `Id` minutes after midnight UTC on January 1, 2026, and `Payload` set to 128 copies of `x`. Bind `@tenant` to `0` (`INT64`) and `@cutoff` to `TIMESTAMP '2026-01-01T08:20:00Z'`. Both distributions include `Id` 500 at the cutoff. All four layouts returned the same ordered rows within each distribution.

```sql
SELECT Id, Occurred, Payload FROM Events WHERE Tenant = @tenant AND Occurred >= @cutoff ORDER BY Occurred, Id;
UPDATE Events SET Payload = 'revised' WHERE Id = 1000;
```

| Index layout | SELECT target | Scanned, N = 50 | Scanned, N = 2 | UPDATE mutations | Insert mutations |
| --- | --- | ---: | ---: | ---: | ---: |
| Existing | `Events` | 1,000 | 1,000 | 2 | 5 |
| Stored columns | `EventsByTenant` | 20 | 500 | 4 | 7 |
| Both indexes | `EventsByTime` | 11 | 251 | 4 | 7 |
| Replacement | `EventsByTime` | 11 | 251 | 4 | 6 |

With only `EventsByTenant(Tenant)`, the optimizer chose a full table scan. Adding `STORING (Occurred, Payload)` let it read all 20 or 500 entries for tenant 0 from the index. Making `Occurred` the second key in `EventsByTime` narrowed the scan to the requested time range. The two-index layout pairs `EventsByTime` with the original plain index, which has no `Payload` to maintain. The replacement keeps only `EventsByTime`.

Every `UPDATE` PROFILE scanned one `Events` row and affected one row. We rolled it back and measured `CommitStats.mutation_count` in separate single-row commits. The Mutation API inserted `(1001, 0, 2026-01-02T00:00:00Z, 'new')` in column order `Id, Tenant, Occurred, Payload`, and both distributions gave the same counts.

For 900 separate equivalent updates and 100 inserts with distinct keys, the projected totals in table order are 2,300, 4,300, 4,300, and 4,200 mutations. We measured each layout separately. The projection excludes backfill and says nothing about latency, stored bytes, billing or reads by other queries.

## Statistics and controls

Each replay used a dedicated database and rebuilt the table and indexes per layout and distribution. After each seed, we identified the single new `analyze_*` package created by `ANALYZE`, set `allow_gc=false` with `ALTER STATISTICS`, verified it in `INFORMATION_SCHEMA.SPANNER_STATISTICS` and specified that package by name in [QueryOptions](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/QueryOptions). All 16 matrix PROFILE captures per engine reported the requested package and optimizer version 9. Package names differ across runs. After execution, we checked `deleted_rows_scanned` in the saved PROFILE results. All matrix and control captures reported zero. A blank `select_seek_count` means the counter was absent.

The original #199 run used independently seeded commit databases. It measured 16 commits across eight cases, one v9-only `UPDATE` and one Mutation API insert per case. Its `update_mutations_pinned` cells are empty. Each replay repeated those 16 measurements and added eight `UPDATE` commits with v9 and the named statistics package, for 24 commits per engine. The two update modes returned the same mutation count in every case.

`CommitStats` do not expose effective optimizer settings. The Mutation API insert has no SQL optimizer options. Each replay checked the committed row, restored the original data in a separate transaction, and verified the 1,000-row digest after every measured write.

The [read controls](evidence/managed-profile-199-20261214/controls.csv) use only 50 tenants and the existing index layout, with each pair run twice in alternating order. At v9, forcing `EventsByTenant` scanned 40 rows (20 index entries plus 20 base rows) for the same 11 results. Without an index hint, v8 and v9 both scanned 1,000 rows.

## Reproduce

Use the [merged tree](https://github.com/apstndb/spanalyzer/commit/51818229dd9fb7f0679f26c666780dbd1394de70) with the [probe](evidence/managed-profile-199-20261214/probe.go.txt) at the relative path below. Run from the repository root with Go 1.26.12 and `jq`. The preflight checks all nine input hashes without opening a database.

```sh
set -eu
unset SPANNER_EMULATOR_HOST SPANNER_OPTIMIZER_VERSION SPANNER_OPTIMIZER_STATISTICS_PACKAGE
unset PROFILE199_DB
d=cmd/spanner-query-gen/testdata/profile_index_lifecycle
e=knowledge/research/runtime-verification/evidence/managed-profile-199-20261214
mkdir -p .tmp
out=$(mktemp -d "$PWD/.tmp/replay-199.XXXXXXXX")
printf '%s\n' "$out"
export PROFILE199_INPUT="$out/input"
mkdir "$PROFILE199_INPUT"
jq -r '.ddl[] + ";"' "$d/existing.json" > "$PROFILE199_INPUT/existing.sql"
jq 'del(.ddl)' "$d/existing.json" > "$PROFILE199_INPUT/sparse.json"
for f in dense.json stored.sql overlap.sql replaced.sql controls.json workload.json writes.json
do
  cp "$d/$f" "$PROFILE199_INPUT/$f"
done
cp "$e/probe.go.txt" "$out/probe.go"
jq -n --arg file "$PWD/cmd/spanner-query-gen/managed_profile_199_probe_test.go" \
  --arg source "$out/probe.go" '{Replace:{($file):$source}}' > "$out/overlay.json"
CGO_ENABLED=0 go test -c -overlay "$out/overlay.json" \
  -o "$out/probe.test" ./cmd/spanner-query-gen
PROFILE199_MODE=preflight PROFILE199_OUT="$out/preflight" \
  "$out/probe.test" -test.run '^TestProfile199Replay$' -test.v
```

Run the digest-pinned Omni image with Docker in the same shell.

```sh
PROFILE199_MODE=omni PROFILE199_OUT="$out/omni" \
  "$out/probe.test" -test.run '^TestProfile199Replay$' -test.timeout 135m -test.v
```

The managed probe uses Application Default Credentials (ADC). Create a new, dedicated empty GoogleSQL database with ID `pr199-pf-` followed by 12 lowercase hex digits. Set `NEW_EMPTY_DB` to its full resource name in the same shell. The probe drops and recreates its tables and indexes and leaves database cleanup to the caller. Delete only the database you created and verify its absence even if the run fails.

```sh
PROFILE199_MODE=managed PROFILE199_OUT="$out/managed" \
  PROFILE199_DB="${NEW_EMPTY_DB:?supply the full name of the new disposable database}" \
  "$out/probe.test" -test.run '^TestProfile199Replay$' -test.timeout 135m -test.v
```

Read `profiles[0]` and `profiles[1]` in each final `50-<layout>.json` or `02-<layout>.json` under the two output directories for SELECT and UPDATE. Compare `update`, `update_version_only`, and `insert` with the three commit columns in the matrix, and use `controls.json` for the alternating samples.
