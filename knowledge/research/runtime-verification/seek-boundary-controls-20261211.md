---
type: Research Note
title: Spanner seek boundary controls for outer guards, expressions, nullability, and BETWEEN
description: Controlled Optimizer v5/v9 PLAN and v9 seeded PROFILE comparisons on Spanner Omni 2026.r4-lts.3 for correlated outer guards, computed versus precomputed expressions, nullable equality, exclusions, BETWEEN, and rewrite controls.
tags: [spanner-omni, query-plan, profile, seek-key, optimizer, spanner-query-gen]
status: draft
sources:
  - id: receipt
    resource: evidence/seek-boundary-controls-20261211/receipt.json
    title: Runtime identity and execution receipt
  - id: observations
    resource: evidence/seek-boundary-controls-20261211/observations.json
    title: Summarized PLAN (v5, v9) and seeded PROFILE (v9) observations
  - id: probe
    resource: evidence/seek-boundary-controls-20261211/probe.go.txt
    title: Self-contained Go probe for all 39 controlled queries
  - id: summarize
    resource: evidence/seek-boundary-controls-20261211/summarize.py
    title: Summary extractor for raw JSONL captures
---

# Spanner seek boundary controls for outer guards, expressions, nullability, and BETWEEN

On 2026-12-11 JST, the original probe ran 39 controlled GoogleSQL queries against local Spanner Omni `2026.r4-lts.3` (`linux/arm64`, `sha256:e1ee15b1b1f9e2f32ce9b9935998ce96f584ef60d3abe550d67dbc2a5eca521b`) using `spanemuboost` `v0.4.12` (baseline `f95a4b6628f7ab937124ca697e8b41e7de330aeb`). Each query ran `PLAN` under optimizer versions `5` and `9` (via request options) and seeded `PROFILE` under optimizer version `9`, producing 117 successful captures before the disposable container was removed.

The current [`probe.go.txt`](evidence/seek-boundary-controls-20261211/probe.go.txt) is the 2026-12-14 JST replay source. Replaying all 39 cases with `SortRank` on the same local Omni `2026.r4-lts.3` (`linux/arm64`) seed produced a compact 117-record summary from `summarize.py` (requested `PLAN` versions `5` and `9`, seeded `PROFILE` effective `9`) that matched the retained December 11 `observations.json` byte for byte. This comparison covers the compact summary only.

These are point-in-time observations for this fixture, not optimizer guarantees. A missing `seek_count` (`null`) indicates the field was omitted rather than numeric zero.

## Correlated outer guards (`guard/*`)

| Case | v5 `PLAN` size | v9 `PLAN` size | v9 `PROFILE` `rows_scanned` (`Seek Count`) | Notes |
| --- | --- | --- | --- | --- |
| `guard/array-bare` (2 eq) | `0` | `0` | `3` (omitted) | `Owners` `1` + `Events` `2`. Returns `["Owner1",["1","2"]]` |
| `guard/array-one` (2 eq + 1 guard) | `3` | `3` | `3` (`1`) | `outer_guard` `($Code = 'a')` in `Events` seek |
| `guard/array-two` (2 eq + 2 guards) | `3` | `3` | `3` (`1`) | Two `outer_guard` terms in `Events` seek |
| `guard/array-next-range-bare` (2 eq + range) | `3` | `3` | `2` (`1`) | `($Item > $Code)` in `Events` seek |
| `guard/array-next-range` (2 eq + 2 guards + range) | `3` | `3` | `2` (`1`) | Next-key range with both guards |
| `guard/array-prefix-three-bare` (3 eq) | `0` | `0` | `2` (omitted) | `Owners` `1` + `Events` `1` |
| `guard/array-prefix-three-guard` (3 eq + 1 guard) | `4` | `4` | `2` (`1`) | `outer_guard` `($Flag = 'b')` |
| `guard/array-full-key-bare` (4 eq) | `0` | `0` | `2` (omitted) | All 4 `Events` PK columns bound |
| `guard/array-full-key` (4 eq + 1 guard) | `4` | `4` | `2` (omitted) | Guarded full-key emits no `Seek Count` in this run |
| `guard/array-mismatch` (2 eq + 2 guards, `Owner2`) | `3` | `3` | `1` (omitted) | Inner `Events` `Scan` has no `execution_stats`. Returns `["Owner2",[]]` |
| `guard/apply-code` (`JOIN` + `APPLY_JOIN`) | `Items`: `0` | `Items`: `2` | `4` (`1` on `Items`) | v9 retains `($batched_Code != '0000')` in `Items` seek. The `Codes` scan retains `($Code != '0000')` residual |

All `guard/array-*` cases keep the same structural sizes at v5 and v9. In `guard/apply-code`, v5 keeps `($Code_1 != '0000')` in the inner `Items` residual while v9 promotes the external `Code` guard into the inner seek (`outer_guard`) and leaves `($Code != '0000')` as a residual on `Codes`. These observations do not establish that an outer guard always increases key width or is physically evaluated twice.

### Covering the inner scan

On 2026-12-14 JST, eight `PLAN`-only controls (no `PROFILE`) ran `guard/apply-code` on only the [`Codes` and `Items` definitions](evidence/seek-boundary-controls-20261211/probe.go.txt) via `spanner-query-gen plan-report` against an empty Omni `2026.r4-lts.3` (`linux/arm64`, same image digest) with `--optimizer-version` `5` and `9` and a synthetic `INT64` binding for `@shard`.

Varying `ItemsByCode` between `(Shard, Code)` and `(Code)` without `STORING (SortRank)` kept the inner scan on `Items` (`seekable_key_size` `0` at v5, `2` at v9). Adding `STORING (SortRank)` switched both key lists to `ItemsByCode` (width `3` at both versions, three effective keys including the primary-key suffix, `outer_guard` predicate `$batched_Code != '0000'` in the inner `Seek Condition`). Match the stored columns as well as the SQL when reproducing this comparison. These plans give no timings.

## Scalar/precomputed versus row-varying expressions (`expression/*`)

Against 20 `HashOwners` and 20 `HashEvents` rows, `expression/stored`, `expression/cte`, `expression/computed-prefix`, `expression/computed-full`, and `expression/computed-unbatched` all return the same 20 rows and scan 40 rows (`20` `HashOwners` + `20` `HashEvents`):

- **v9 inner `HashEvents` size and `Seek Count`:** `stored`, `cte`, and `scalar` (single-row parameter lookup, `rows_scanned=1`) report size `0` and omit `Seek Count`. Direct `SHA256` over the outer reference reports size `2` (`computed-prefix`, 2 bound keys) or `3` (`computed-full` and `computed-unbatched`, 3 bound keys) with `seek_count=20` each.
- **v5 CTE vs v9 CTE:** At v5, `expression/cte` inlines `SHA256($batched_Owner)` into the inner seek with size `3`. At v9, it binds `$batched_OwnerHash_1` with size `0`.
- **Control (`expression/lower`):** Joining 2 `Owners` rows to `LowerEvents` on `LOWER(o.Owner)` reports size `2` and `seek_count=2`.

Keep direct expression evaluation distinct from precomputed/stored inputs, and do not equate reported size `0` with a specific internal point-lookup algorithm.

## Nullable equality, exclusions, and `BETWEEN`

- **Nullable index equality (`LogsByNote`):** With a `NULL` bind (`nullable/equal-null-bind`), ordinary `Note = @note` scans `2` index rows and returns `0`, whereas `Note IS NOT DISTINCT FROM @note` (`nullable/null-safe-null-bind`) scans `2` and returns `2`. Both use the same physical `IS_NOT_DISTINCT_FROM($Note, @note)` seek, while ordinary equality retains `($Note = @note)` as a residual.
- **Non-null and literal controls:** `nullable/null-filtered` (`LogsByNonNullNote`), `nullable/not-null` (`LogsByOwner`), and `nullable/literal` (`@{AUTO_PARAMETER='OFF'}`) have no equality residual. `nullable/primary-key` (`NullablePK`, nullable PK) retains `($K = @k)` as a residual (`rows_scanned=1`, `rows_returned=1`). `nullable/is-null` (`Note IS NULL`) reports size `1`, `null_point`, `rows_scanned=2`, and `seek_count=1`.
- **Exclusions (`exclusion/*`):** `exclusion/bounded` (`Shard = @shard AND Id <= @maxId AND Id != @skipId`) keeps size `2` at v5 and v9, scanning `3` rows (`seek_count=2`) and returning `3`. `exclusion/unbounded` (`Shard = @shard AND Id != @skipId`) drops from size `2` at v5 to size `0` at v9 (moving `$Id != @skipId` to residual), scanning `4` rows and omitting `Seek Count` for the same `3` returned rows.
- **`BETWEEN` (`between/*`):** Under v9, both `between/cross-column` (`@x BETWEEN Low AND High`) and `between/column-endpoint` (`Low BETWEEN @low AND High`, size `2` at v5) fall back to full scans (`size=0`, `rows_scanned=4`). Rewriting the cross-column query explicitly (`between/expanded`: `Low <= @x AND @x <= High`) seeks on the leading key (`size=1` at v9, `size=2` at v5) and scans `3` rows (`seek_count=1`) for the same `3` IDs (`1`, `2`, `4`).

## Additional rewrite and projection controls (`control/*`)

- **`control/unique` vs `control/nonunique`:** Different query inputs (`Owners`/`@code` vs `NonUniqueOwners`/`@flag`) produce `rows_scanned=4` (`2+2`, `Outer Apply`) vs `5` (`2+3`, `Create Batch` + `Distributed Outer Apply` + `KeyRangeAccumulator`).
- **`control/max`:** `SELECT MAX(Low)` on ascending `IntervalsBySpan` scans all `4` rows (`full_scan=true`).
- **`control/or` vs `control/union`:** Both return `[1, 2, 4]`, scanning `4` rows (single full scan with `OR` residual at v9) vs `6` rows (`2` via `IntervalsBySpan` + `4` via `Intervals` under `Union All`).
- **`control/covering` vs `control/lookup`:** On 1,000 `HistTbl` rows (`@bound=990`), covering `SeqId` scans `10` rows via `HistBySeq` (`seek_count=1`). Adding `HistUuid, Payload` falls back to a `1000`-row base-table scan for the same `10` rows.

These controls constrain overclaims about automatic rewrites and do not establish latency or break-even thresholds.

## Tooling workflow guidance (`spanner-query-gen` & `spanner-analyzer`)

For applying these patterns in repository workflows, see [Plan-report investigations](../../../cmd/spanner-query-gen/README.md#plan-report-investigations), [Choosing between empty PLAN, seeded PROFILE, and CommitStats](../../../cmd/spanner-query-gen/README.md#choosing-between-empty-plan-seeded-profile-and-commitstats), and [Mutation-count analysis](../../concepts/mutation-count-analysis.md):

- **Mixed SQL and dynamic queries:** Run `spanner-analyzer --mode classify_sql` to extract DDL separately and supply seed DML explicitly. For dynamic SQL, finite variants use `sql_choice` / `orderby_choice`, while open-ended fragments remain `unanalysed`. Record provenance because `ORDER BY 1` substitutions change query semantics and plans.
- **Target identity, batching, and projections:** Assign separate query IDs for distinct DTO shapes or `INSERT` column lists, model `Mutation` API batches explicitly per commit (`--mutation-transaction-file`), register pre-write `SELECT`s in `plan-report`, and note that `vet --plan-only` keeps unnamed projections usable for `PLAN` with a diagnostic while `generate` still requires a supported named shape.
- **Markdown composition and noise:** Redirecting command stdout with `>` replaces the destination file, so preserve YAML frontmatter during caller composition. Small-test wall-clock timings overlap across repeated runs. Prefer deterministic `rows_scanned` and committed mutation units for structural questions (such as the existing `900`/`1000` vs `10`/`1000` controls in `cmd/spanner-query-gen/README.md`), without treating them as engine performance promises.

## Replay

Copy `evidence/seek-boundary-controls-20261211/probe.go.txt` to `<scratch>/probe.go`, build from `tools/`, run with `DOCKER_DEFAULT_PLATFORM=linux/arm64`, capture JSONL, and summarize:

```sh
cp knowledge/research/runtime-verification/evidence/seek-boundary-controls-20261211/probe.go.txt "$scratch/probe.go"
(cd tools && go build -o "$scratch/probe" "$scratch/probe.go")
DOCKER_DEFAULT_PLATFORM=linux/arm64 "$scratch/probe" > "$scratch/raw.jsonl"
python3 knowledge/research/runtime-verification/evidence/seek-boundary-controls-20261211/summarize.py "$scratch/raw.jsonl"
```

The retained summary strips timing and run-history variability.
