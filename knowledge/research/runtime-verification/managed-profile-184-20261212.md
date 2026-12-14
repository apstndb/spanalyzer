---
type: Research Note
title: Managed replay of the PROFILE selectivity fixtures
description: Forced and unforced PROFILE scan counts across selectivity fixtures on managed Spanner and Omni, with an ANALYZE follow-up.
tags: [managed-spanner, spanner-omni, profile, secondary-index, selectivity]
status: draft
sources:
  - id: observations
    resource: evidence/managed-profile-184-20261212/observations.json
    title: Paired PROFILE scan counters and seed checks
  - id: unforced-observations
    resource: evidence/managed-profile-184-20261212/unforced/observations.json
    title: Unforced PLAN, PROFILE counters, and statistics package observations
  - id: omni-replay
    resource: evidence/managed-profile-184-20261212/unforced/omni-adoption-20261214.json
    title: December 14 Omni statistics package selection and plan digests
  - id: optimizer-statistics
    resource: https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#construct_a_new_statistics_package
    title: Query optimizer statistics packages and ANALYZE
  - id: implementation
    resource: https://github.com/apstndb/spanalyzer/pull/184
    title: Multi-fixture PROFILE comparison
---

# Managed replay of the PROFILE selectivity fixtures

Managed Spanner GoogleSQL (Enterprise, `regional-asia-northeast1`)
matched all four `rows_scanned` values in the retained #184 Spanner Omni
`2026.r4-lts.3` (`linux/arm64`) capture. The managed replay ran on
December 12, 2026 JST, and the Omni capture ran on December 11 JST.
Both engines reported effective optimizer version 9 in their `PROFILE`
query statistics. [#184](https://github.com/apstndb/spanalyzer/pull/184) · [Paired observations and runtime identities](evidence/managed-profile-184-20261212/observations.json)

| Fixture (1,000 seeded rows each) | Rows returned | Managed base table | Managed index and back join | Omni base table | Omni index and back join |
| --- | ---: | ---: | ---: | ---: | ---: |
| Sparse, 1% match | 10 | 1,000 | 20 (10 + 10) | 1,000 | 20 (10 + 10) |
| Dense, 90% match | 900 | 1,000 | 1,800 (900 + 900) | 1,000 | 1,800 (900 + 900) |

`SamplesBySeq` has no `STORING (Payload)`. The forced index path read
one index entry and fetched one base-table row for each qualifying row.
The two forced paths returned identical typed row multisets within each
engine and fixture. The full seed hashes matched across engines.
The measurements cover scan work for the two forced plans and fixtures.

## Reproduction

Both fixtures create `Samples` with `Id INT64 NOT NULL` as the primary
key, `Seq INT64 NOT NULL`, `Payload STRING(100) NOT NULL`, and the index
`SamplesBySeq ON Samples(Seq)`. Both seed IDs 1 through 1,000 with
`Payload = 'original'`. The sparse fixture sets `Seq = Id`. The dense
fixture sets `Seq = 991` for IDs 1 through 900 and `Seq = 1` for the
remaining 100 rows. [Exact #184 inputs](evidence/managed-profile-184-20261212/fixture/)

```sql
SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound;
SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=SamplesBySeq} WHERE Seq > @bound;
```

The workload binds `@bound` as `INT64` to `990` and executes one
`PROFILE` per access path in the same read-only transaction for each
fixture. Run from the repository root at commit
`5d0fabdb0764933da16684d656104718a7eb2444` with the retained inputs
locally available and `SPANNER_EMULATOR_HOST` unset.

```sh
evidence=/absolute/path/to/retained/managed-profile-184-20261212
go run ./cmd/spanner-query-gen profile-compare \
  --capture "$evidence/fixture/workload.json" \
  --fixture "$evidence/fixture/sparse.json" \
  --fixture "$evidence/fixture/dense.json" --optimizer-version 9
```

For managed Spanner, use one empty, disposable GoogleSQL database. The
probe drops and recreates `Samples` and `SamplesBySeq` for the second
fixture and verifies that the read workload leaves each seed intact.
Export `PROFILE_184_DB` with the full resource name
`projects/PROJECT/instances/INSTANCE/databases/pr184-pf-HHMMSS-xxxxxx`,
using six lowercase hex digits for the suffix. Run the probe from the
same checkout and delete the disposable database afterward. The original
run confirmed `NotFound` at 03:36:07 JST. [Go test probe](evidence/managed-profile-184-20261212/probe.go.txt)

```sh
evidence=/absolute/path/to/retained/managed-profile-184-20261212
probe_out=$(mktemp -d)
jq -n --arg target "$PWD/cmd/spanner-query-gen/managed_profile_184_probe_test.go" \
  --arg src "$evidence/probe.go.txt" '{Replace:{($target):$src}}' > "$probe_out/overlay.json"
PROFILE_184_FIXTURE="$evidence/fixture" PROFILE_184_OUT="$probe_out" CGO_ENABLED=0 \
  go test -overlay "$probe_out/overlay.json" ./cmd/spanner-query-gen \
  -run '^TestManagedProfile184$' -count=1 -timeout=9m
```

## Unforced access paths and ANALYZE

On December 12, 2026 JST, a second comparison ran on managed Spanner
GoogleSQL (Enterprise, `regional-asia-northeast1`) and the same Omni
`2026.r4-lts.3` image. Five tables per database had the same layout and
1,000 rows each. This allowed a single `ANALYZE` operation after all
fixtures were seeded. Each table had a secondary index on `Seq`, and
`Payload` was fetched from the base table when the plan used that index.
[Exact DDL, seed SQL and bindings](evidence/managed-profile-184-20261212/unforced/inputs.json)

The 1% and 90% cases reuse the #184 row values. In the 1% case,
`Seq = Id`. In the 90% case, `Seq` is 991 for the first 900 IDs and 1
otherwise. The 10% and 50% fixtures use the same two-value distribution
as the 90% fixture with 100 and 500 IDs at 991. A second 1% fixture uses
10 IDs at 991 to check distribution shape at the same selectivity.

```sql
SELECT Id, Seq, Payload FROM Samples WHERE Seq > @bound;
```

The other fixtures substitute only the table name. Every query binds
`@bound` to `INT64 990`. The probe requests optimizer version 9 through
the RPC and checks the effective version in each `PROFILE` response.
For each fixture and measurement, it obtains a `PLAN` and a `PROFILE`
in the same read-only transaction and validates every returned row
against the seed formula.

| Fixture | Rows returned | Managed Spanner rows scanned | Omni rows scanned |
| --- | ---: | ---: | ---: |
| 1%, `Seq = Id` | 10 | 20 | 20 |
| 10%, two values | 100 | 200 | 200 |
| 50%, two values | 500 | 1,000 | 1,000 |
| 90%, two values | 900 | 1,800 | 1,800 |
| 1%, two values | 10 | 20 | 20 |

The counts are the same before ANALYZE, with the new package explicitly
selected, and after the default selection was observed using it. In all
five fixtures both engines chose the secondary `IndexScan` and
a `TableScan` to fetch `Payload` by primary key. The plan uses
`Distributed Cross Apply`, `BatchScan`, and a per-key table lookup.
Each physical scan read one row per result. The 90% unforced path
scanned 1,800 rows, compared with 1,000 observed for the forced
base-table path in the earlier 90% fixture. This compares scan work
only.

The probe waited for the `ANALYZE` DDL operation, listed packages through
`INFORMATION_SCHEMA.SPANNER_STATISTICS`, and read the effective package
from `PROFILE` query statistics. Google documents a delay of up to ten
minutes after the DDL completes before planning accounts for the new
package. [Query optimizer overview](https://docs.cloud.google.com/spanner/docs/query-optimizer/overview#construct_a_new_statistics_package)

The initial run generated a distinct `analyze_*` package on each engine.
PLAN shapes and scan counts stayed the same. Both attempts stopped
polling when a single-table probe returned an `auto_*` package. The
separate `new_effective_package_confirmed` flag checked only the first
fixture in the subsequent full sweep. It was true on Omni, where all
five fixtures reported `auto_*`. It was false on managed Spanner, where
the first fixture returned an empty package name in both subsequent
sweeps. Neither initial run established adoption of `analyze_*`. The
managed database was confirmed absent at 04:26:03 JST.
[PLAN and PROFILE evidence](evidence/managed-profile-184-20261212/unforced/observations.json)

In the corrected follow-up, each engine used its own manually generated
package, `analyze_20261211_19_32_52UTC` on managed Spanner and
`analyze_20261211_19_28_03UTC` on Omni. The probe set `allow_gc=false`
on the generated package and selected it with the query option
`optimizer_statistics_package`. All five PROFILE responses on each
engine confirmed the requested package. The PLAN and scanned-row totals
were unchanged from before ANALYZE. The first measured sweep in which
every fixture reported the manual package under default selection ended
about 5m 21s after the managed DDL completed and 3m 45s after the Omni
DDL completed. Before those sweeps, the same managed query could report
the manual package in one PROFILE and an empty package field or
`auto_*` in another. The scan counts and PLAN shapes stayed the same.
The second managed database was confirmed absent at 04:40:34 JST.

On December 14, 2026 JST, an Omni `2026.r4-lts.3` follow-up at optimizer
version 9 reported an empty package on all five tables right after
`ANALYZE`, then reported the generated `analyze_*` package on all five once
`allow_gc=false` and `optimizer_statistics_package` were applied. Subsequent
default sweeps returned empty names (18 sweeps) and `auto_*` (1 sweep)
before matching `analyze_*` in a sweep that ended about 397 seconds after
the DDL completed. The exact adoption time is unknown. In all four phases,
scan counts and structural plan hashes (excluding `executionStats`)
matched the December 12 results.
[Omni adoption replay](evidence/managed-profile-184-20261212/unforced/omni-adoption-20261214.json)

For future plan comparisons, request the generated statistics package by
name through `optimizer_statistics_package` and verify the effective name in
each PROFILE response. Use the default selection to measure automatic
adoption separately.

### Reproduce the unforced comparison

The [retained inputs](evidence/managed-profile-184-20261212/unforced/inputs.json)
and [observations](evidence/managed-profile-184-20261212/unforced/observations.json)
were captured against commit `9ce2d8922b16089e6df890710637be0e5752c2c5`.
For each of the 80 PLAN and PROFILE pairs, use `measurements` for the
timestamps and effective PROFILE package. Match each `table` to
`shared_results_by_table` for the SQL, plan hashes and scan counts
shared by all runs of that fixture.

The [replay probe](evidence/managed-profile-184-20261212/unforced/probe.go.txt)
uses the seed API introduced after that capture. Run it from the repository
root containing this note with `SPANNER_EMULATOR_HOST` unset. It retains the
single seed transaction across all five tables. The updated probe
distinguishes `analyze_*` from automatic packages. It uses an explicit
package choice as a control after exempting the generated package from
garbage collection in the disposable database. The SELECT has no
index hint in either run. Check `packages-after-final.json` for
`default_all_used_analyze_package`. A timeout does not establish the
time of automatic adoption.

```sh
evidence="$PWD/knowledge/research/runtime-verification/evidence/managed-profile-184-20261212/unforced"
probe_out=$(mktemp -d)
jq -n --arg target "$PWD/cmd/spanner-query-gen/unforced_selectivity_probe_test.go" \
  --arg src "$evidence/probe.go.txt" '{Replace:{($target):$src}}' > "$probe_out/overlay.json"
SELECTIVITY_ENGINE=omni SELECTIVITY_OUT="$probe_out" CGO_ENABLED=0 \
  go test -overlay "$probe_out/overlay.json" ./cmd/spanner-query-gen \
  -run '^TestUnforcedSelectivity$' -count=1 -timeout=45m
```

For managed Spanner, use `SELECTIVITY_ENGINE=managed` and export
`SELECTIVITY_DB` with the full resource name of an empty disposable
GoogleSQL database named `sel184-HHMMSS-xxxxxx`. Use six lowercase hex
digits for the suffix. Delete that database after the probe.
