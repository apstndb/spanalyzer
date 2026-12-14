---
type: Research Note
title: Testing Spanner index advice against an existing index
description: A two-database Omni replay of index recommendations from managed Spanner and Omni, with scan counts, committed mutations and bytes written during and after index replacement.
tags: [spanner-omni, managed-spanner, googlesql, optimizer, query-advice, indexes, mutation-count, profile]
status: draft
sources:
  - id: advice
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/ResultSetStats#IndexAdvice
    title: IndexAdvice fields and estimated latency improvement
  - id: indexes
    resource: https://docs.cloud.google.com/spanner/docs/secondary-indexes
    title: Secondary index creation and backfill
  - id: commits
    resource: https://docs.cloud.google.com/spanner/docs/reference/rest/v1/CommitResponse
    title: CommitStats mutation count
  - id: bytes
    resource: https://docs.cloud.google.com/spanner/docs/introspection/transaction-statistics
    title: Transaction statistics and AVG_BYTES
  - id: comparisons
    resource: evidence/query-advice-20261214/advice.json
    title: Reproduction inputs, previous advice, paired access paths and timing controls
  - id: writes
    resource: evidence/query-advice-20261214/index-replacement.json
    title: DDL stages, DML, Mutation API, estimated counts and tagged transaction statistics
---

# Testing Spanner index advice against an existing index

In a 12-row update on Spanner Omni 2026.r6.1, forcing an existing index cut the scan from 12,000 to 24 rows with no extra mutations. The suggested stored column cut the scan to 12 rows and doubled the mutation count. Dropping the old index in a replacement trial left that write overhead in place.

We tested the DDL on two fresh GoogleSQL databases on the same local Omni server on December 14, 2026 JST. Only one database received the six proposed changes. The managed Spanner results below come from earlier captures with the original schema.

## What does an index recommendation buy?

The [index advisor](https://docs.cloud.google.com/spanner/docs/index-advisor) proposes DDL, and the [estimated latency factor](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/ResultSetStats#IndexAdvice) is a prediction for the whole recommendation. Keep `queryAdvice.indexAdvice[].ddl` together and measure the result. A recommendation belongs to the whole QueryPlan and can change independently of `planNodes`.

Of the [378 settings](optimizer-hints-20261214.md#which-history-entries-did-the-hints-test), 340 succeeded on each service. No PLAN offered a recommendation. Only the PROFILE of `v6-s2-5-base` proposed DDL. Both services suggested adding `V` to `BigByK`. They had made the same recommendation on [replay 19](evidence/managed-optimizer-replay-20261213/comparison.csv) in a different database on December 13, where managed Spanner read 24 rows with an estimated factor of 2.23 and Omni read 12,000 with a factor of 1.52. The two managed repeats on December 14 used new sessions in that day's database. Only the Omni follow-up applied the DDL.

Each new Omni database started with the same 77,624 rows. The [16 settings](evidence/query-advice-20261214/advice.json) replay 14 earlier controls plus two separate `Children` probes, and both databases started with matching results and scan counts. We ran PLAN and PROFILE with explicit statistics packages. Refreshing the unchanged control with `ANALYZE` preserved its scan counts. On the candidate, the pre-DDL and refreshed packages also agreed. With the original SQL, seven settings scanned fewer rows, six were unchanged and three scanned more. The 16 include controls with no recommendation.

| Proposal | Setting | Rows scanned before and after |
| --- | --- | --- |
| `WithFk(N)` | v8 eliminated the join. v7 retained it. | 12,000 to 1,000 at v8. Unchanged at 2,000 at v7. |
| `NoFk(N)` | v7 and v8 | Unchanged at 2,000. |
| Store `V` in `BigByK` | The update affected 12 rows. | 12,000 to 12 at effective v5. 24 to 12 at effective v4 and v6. |
| `AllSet(c)` | v9 function bound and both literal bounds | 256 to 7,936. The v8 function bound stayed at 7,936. |
| `LooseLast(c)` | Nullable key, function bound | Unchanged at 7,936. |
| Store `V` in `ByK` | v8 and v9 | 960 to 480. The 480 base-table reads disappeared. |

Managed Spanner had proposed `AllSet(c)`, while the new Omni controls had not. With that index available, Omni chose it, and forcing the base table restored the 256 reads in each of the three affected cases. The effect on managed Spanner remains untested. On the new Omni baseline, only replay 10, replay 19 and the two `Children` probes returned advice. All four scanned fewer rows after applying it.

## Inspect a saved recommendation

The [version history replay](optimizer-version-history.md#read-the-changes-in-the-trees) returns a QueryPlan. For a full ResultSet, look under `stats.queryPlan.queryAdvice`.

```sh
python3 knowledge/research/runtime-verification/evidence/optimizer-version-history-20261213/trees/replay.py v6 --mode PROFILE --json 1 | jq '.queryAdvice.indexAdvice'
```

With `spannerplan` v0.3.5 and the Go Spanner client v1.96.2, `ExtractQueryPlan` preserved the advice in QueryPlan, ResultSetStats and ResultSet JSON. `rendertree --print full` produced identical output with and without the advice. Of the three `spanner-query-gen profile-compare` inputs checked, two had advice and one did not. None of the summaries included the field. Inspect the original field separately.

## Try the original index first

At optimizer v5, the update returned the same 12 IDs in all three cases. The original `BigByK` indexes `K`. Seed `BigT(Id, K, V)` with `(i, 1 + MOD(i-1, 1000), 0)` for `i` from 1 through 12,000. Restore `V` to zero after each committed test. After the ALTER, repeat the first statement on the candidate. We measured PROFILE and committed writes separately from the repeated timing trials.

```sql
@{OPTIMIZER_VERSION=5} UPDATE BigT SET V=V+1 WHERE K=1 THEN RETURN Id;
@{OPTIMIZER_VERSION=5} UPDATE BigT@{FORCE_INDEX=BigByK} SET V=V+1 WHERE K=1 THEN RETURN Id;
-- Candidate database only
ALTER INDEX BigByK ADD STORED COLUMN V;
```

| Choice | Rows scanned | Mutations per commit |
| --- | ---: | ---: |
| Original index on K, automatic | 12,000 | 24 |
| Same index, forced | 24 (12 index, 12 table) | 24 |
| Same index after adding V, automatic | 12 | 48 |

With the original index forced, the local NORMAL ExecuteSql RPC finished sooner than with the automatic covering index in 21 of 24 balanced rounds (medians 3.633 and 4.995 ms). Each trial rolled back, and these timings exclude transaction start and commit, so they do not establish a production latency ranking. The [captured trials](evidence/query-advice-20261214/advice.json) include all four automatic and forced combinations.

## How much does retiring the old index save?

The advice changes an existing index in place. To measure replacement separately, we created `BigByKV ON BigT(K) STORING(V)` alongside `BigByK ON BigT(K)`, then dropped `BigByK`. We waited for each DDL operation to finish before committing writes on 12 keys at a time. [DML and Mutation API counts](evidence/query-advice-20261214/index-replacement.json) matched across all 36 operation and schema combinations, and each new-only count matched the separate ALTER test. The [index backfill](https://docs.cloud.google.com/spanner/docs/secondary-indexes) is outside these counts.

| Write | Original | Both | Replacement only |
| --- | ---: | ---: | ---: |
| Change V | 24 | 48 | 48 |
| Write unchanged V | 24 | 48 | 48 |
| Change K | 48 | 84 | 60 |
| Change K and V | 60 | 96 | 72 |
| Insert 12 rows | 48 | 72 | 60 |
| Delete 12 individual keys | 24 | 36 | 24 |

Retiring an index removes its own maintenance. Because the original index never stored V, dropping it saved nothing on V-only writes. In the control that kept V and changed K from ascending to descending, the 12-row V update went from 48 to 72 and back to 48, and all six operations returned to their starting counts. Index sort order can still matter for other queries, and a statement that continued forcing the retired `BigByK` failed at PLAN with `INVALID_ARGUMENT`.

For an offline check, `spanner-analyzer --mode mutation_count` with row facts gave the exact count in 30 of the 36 configurations. For each delete, we supplied a single key set with 12 distinct keys and `rows=12`. With one index, the estimate was 13–24 and we measured 24. With two, the estimate was 25–36 and we measured 36.

### Count bytes as well as mutations

In smaller companion tables we changed only `K` and varied the length of the stored string `V`. Both groups used 48, 84 and 60 mutations in the three stages. The table shows [AVG_BYTES](https://docs.cloud.google.com/spanner/docs/introspection/transaction-statistics) per 12-row transaction.

| Unchanged V | Original | Both | Replacement only |
| --- | ---: | ---: | ---: |
| 8 ASCII characters | 1,152 | 2,112 | 1,344 |
| 512 ASCII characters | 1,152 | 8,160 | 7,392 |

For the wider rows, keeping only the new index still wrote about 6.4 times as many bytes as the original. These statistics do not measure billing or physical I/O.

Single-use commits exposed 69 of 90 tags in `SPANNER_SYS.TXN_STATS_TOP_MINUTE`, while adding one point read before each commit in the other database exposed all 90 tags across 270 commits. All 69 common byte averages matched, and missing tags give no measurement.

## Test the whole proposal

One `indexAdvice` entry for a disjunction contained two DDL statements, one per branch. On a 20,000-row table with 512 characters of padding, the v9 query `WHERE L<5 OR R<5` read 400 rows. Storing `V` in `ByL` cut that to 300. Storing it in `ByR` as well cut it to 200. All three returned the same 100 rows. Treat the estimated factor as a prediction for the complete proposal.

Before retiring an index, check coverage, ordering, constraints and hints for the other queries that use it. To estimate the steady-state change, take the difference between the replacement-only and original counts for each operation. Multiply each difference by the frequency of that operation and sum the products. Repeat with bytes. Budget separately for backfill and for the time when both indexes are live.
