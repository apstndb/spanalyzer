---
type: Architecture
title: Mutation-count analysis
description: Implemented Mutation API and DML accounting, explicit refinement and measurement, and environment-scoped verification evidence.
tags: [spanner, mutation-count, dml, queues, write-analysis, evidence]
status: draft
sources:
  - id: api
    resource: ../../doc.go
    title: Package documentation and runnable mutation-count examples
  - id: analyzer
    resource: ../../mutationcount/mutation_count.go
    title: Non-executing analyzer and separately qualified refinements
  - id: cli
    resource: ../../cmd/internal/analyze/mutation_count.go
    title: Standalone write-accounting CLI
  - id: generator
    resource: ../../cmd/spanalyzer/README.md
    title: Configured writes, scenarios, runtime reports and contracts
  - id: local
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-20261110.md
    title: Local Omni and Emulator evidence
  - id: managed
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-managed-20261110.md
    title: Managed ordinary-write verification
  - id: queues
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/queue-mutation-count-managed-20261110.md
    title: Managed queue matrix and focused follow-up
  - id: integration
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-feedback-20261112.md
    title: Shared observed indexes, scenario measurement and latest CLI revalidation
  - id: mixed-transactions
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mixed-transactions-and-evidence-20261112.md
    title: Mixed-transaction integration, remaining uncertainties and evidence retention
  - id: fk-predictability
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/fk-backing-index-predictability-20261112.md
    title: FK backing-index source and runtime investigation
  - id: disjoint-keys
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mixed-disjoint-key-bounds-20261112.md
    title: Disjoint primary-key upper bounds and local mixed-commit controls
---

# Mutation-count analysis

Mutation-count accounting is an implemented preview in the root library and
both CLIs. The lab retains historical strategy comparisons; it is not the
feature's execution engine. Current API behavior belongs in godoc and current
command behavior in the command documentation. This concept connects those
surfaces to the verification record without duplicating their instructions.

## Implemented surfaces

| Surface | Supported input and behavior | Execution boundary |
| --- | --- | --- |
| `MutationCountAnalyzer` | DDL, wire Mutation arrays, ordinary DML, mixed transactions, configured write shapes, explicit old rows/cardinality, complete observed-index snapshots and input-qualified observations | No database reads or writes |
| `spanner-analyzer --mode mutation_count` | Mutation arrays, `--sql` or `--mutation-transaction-file`, optional facts/index/observation files, JSON or YAML reports; unknown fields fail explicitly | No database connection |
| `spanner-query-gen explain-plan` | API-specific configured-write intervals and explicit scenario files | No database connection; `seed_dml` is inert |
| `spanner-query-gen plan-report` | Live regular-index metadata shared with access paths and write accounting | Ordinary SQL PLAN collection retains its rollback behavior |
| Explicit `--measure-mutation-counts` | Selected one-row Mutation/DML commits, separate fixture seeds, transactional old-row reads and CommitStats | Writes only to command-created fixture databases on Omni |
| Count contracts | `mutation_counts.<api>.effective`, basis and disagreement inputs | Independent of whether a Mutation-only target has a SQL PLAN |

The [command documentation](../../cmd/spanalyzer/README.md#runnable-mutation-count-workflow)
contains a checked-in configuration, scenario file and contracts that exercise
the feature from CLI input through explicit measurement and CEL evaluation.
The preview channels remain mutable; this is not a stable quota-gate promise.

## What narrows an interval

Schema-only analysis retains `bounds`. Explicit facts can add `old_rows`, and
a same-input/same-schema observation can add `observation`; `effective` states
which conditional result is currently available. A missing upper bound is
`null`, and missing statistics are unknown. The original bounds remain visible
when an observation disagrees.

An update depends on the indexes affected by its written columns and generated
dependencies. An unrelated column, a stored column and an index key have
different effects. Old/new membership also matters for NULL_FILTERED indexes.
The table's total index count is therefore not a fixed coefficient for every
update. DML additionally needs affected-row information; an old image alone
does not supply an explicit cardinality assertion in the current API.

When an update names a non-primary index key column, compare keys and stored
values. On a non-unique index, a change replaces the entire entry. In the Omni
`UNIQUE` controls, keeping the key unchanged charged 1 plus the number of
changed stored columns, or 0 when none changed. Omitting every index key
charges only when an existing entry has a stored column in the write,
including writes of unchanged values. A Mutation API `REPLACE` counts removal
of an old entry and insertion of a new one separately, even when their values
match. For JSON values with different spellings, the estimate allows either
outcome. These controls measure mutation counts.

The `row-image` model treats `UNIQUE` index and floating-point comparison
rules as experimental because they come from Spanner Omni alone. Managed
Spanner matched the 1,024-update non-unique matrix without verifying those
controls. Any exact count under those assumptions is conditional, and the
broader schema bounds remain available. Absolute timestamps with recognized
offsets compare by instant, while unknown zones keep both outcomes possible.

For a mixed transaction, the model can sum exact component counts for point
updates to the same isolated row with consistent old images. Supply the state immediately before each DML
statement, then the same post-DML state for all buffered updates. Missing
or inconsistent facts leave the combined upper bound open for overlapping
writes. The DML and buffered quota checks remain separate.

`IndexCatalog()` exposes the same validated index facts used by accounting.
Observed physical names and managed flags remain distinct from inferred
constraint selectors. Offline snapshots assert completeness and freshness for
the exact DDL bytes; `plan-report` reconciles against the database it creates.
It does not invent generated index names.

## Foreign key backing indexes

`mutationcount.Analyzer.PredictBackingIndexes()` predicts candidate layouts
from GoogleSQL DDL. It pairs the parent's ordered key with the corresponding
child columns, groups constraints that can share an index, and reports
uncertain layouts separately. Predictions supply no generated index name, do
not replace a catalog snapshot, and do not turn a mutation count into an
observed value.

For schemas with foreign keys, the DDL-only mutation report includes
`backing_index_prediction`. Check `unresolved` before treating an empty
list as complete. Descending keys that affect the layout still appear as
`descending_primary_key`.

A two-column swap is its own inverse. A cycle can give two different orders.
For a parent key `(A,B,C)` and `FOREIGN KEY (CA,CB,CC) REFERENCES P(B,C,A)`,
the referenced columns occupy positions 2, 3 and 1. The child primary key
`(CB,CC,CA)` follows those positions and produced no child secondary index.
The child primary key `(CC,CA,CB)` follows the inverse order, pairing each
parent key column with its child column. Spanner created a secondary index
on `(CC,CA,CB)` even though it matched that primary key.

Matching inserts into the first layout failed with `INTERNAL` on managed
Spanner and Omni. The forecast describes the layout. The DDL-only estimate
still allows for an extra index in its upper bound. Affected writes, including
updates, upserts and deletes, report `cyclic_pk_permutation` under
`uncertainties`. The warning explains that allowance. Only inserts were tested.
The [four-column study](https://github.com/apstndb/spanalyzer-research/blob/a4efb09cf663a34f1b119338750625787800ace2/knowledge/research/runtime-verification/fk-key-permutations-20261221.md)
found the same distinction across 216 cases.

Spanner can use a foreign key's [backing
index](https://docs.cloud.google.com/spanner/docs/foreign-keys/overview#backing-indexes)
as a secondary index for reads. You cannot alter it to add `STORING` columns,
and its generated name is hard to predict. For
[`FORCE_INDEX`](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/query-syntax#table_hints),
look up the physical name in `INFORMATION_SCHEMA`. [Managed Spanner and Omni
accepted a constraint
name](https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/fk-backing-index-resolution-20261118.md),
but this spelling is undocumented. Avoid depending on it. Prefer a
user-created index when a query requires a stable name or extra stored
columns. It can coexist with a backing index and increase write costs.

A predicted layout does not guarantee that DDL will succeed. In the
[managed Spanner and Omni naming tests](https://github.com/apstndb/spanalyzer-research/blob/6da7ab2e39129d4339d2e87b8875ca1b53a877e7/knowledge/research/runtime-verification/fk-full-name-analysis-20261113.md#reproduced-full-name-collision),
`sales_order(shipping_address_id)` and `sales_order_shipping(address_id)`
each produced the same physical index name in isolation. Creating both in
one schema failed on the second table in either order.

## Verification map

| Concern | Retained evidence and present limitation |
| --- | --- |
| Insert, update, insert-or-update, replace, delete; partial updates | [Managed ordinary writes](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-managed-20261110.md), plus [Omni/API integration](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-feedback-20261112.md); observations identify their schema, input and runtime |
| Index keys, STORING, NULL_FILTERED, FK backing indexes, automatic columns and cascades | [Local comparison](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-20261110.md) and [reference audit](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mutation-count-reference-audit-20261110.md); unresolved values or fanout preserve intervals/unknown upper bounds |
| FK nullability, referenced-column order and generated physical names | [November 12 source/runtime investigation](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/fk-backing-index-predictability-20261112.md): the upper bound counts each distinct predicted layout once and allows one extra index per unresolved side. A complete observed snapshot counts each shared physical index once |
| Queue Send/Ack, missing messages, payload/key variants, same-key composition, DML and limit probes | [Managed queue matrix](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/queue-mutation-count-managed-20261110.md), with the completed 43-attempt follow-up retained separately |
| Mixed DML and buffered Mutation commits | [Initial integration](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mixed-transactions-and-evidence-20261112.md) replays both retained managed observations; the [disjoint-key follow-up](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mixed-disjoint-key-bounds-20261112.md) retains component upper sums for provably disjoint keys on isolated ordinary tables. On unindexed shared tables, two exact component counts now give their exact sum under the same proof. Other related stages remain uncertain. A whole-commit measurement refines only the total |
| Queue RECEIVE and RENEWLEASE | The queue API and CLI classify these separately; the [managed note](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/queue-mutation-count-managed-20261110.md) explains why their query responses do not provide caller CommitStats |
| Emulator | [Local controls](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-20261110.md) execute writes and inspect metadata; unavailable CommitStats do not provide numerical agreement or zero counts |
| Latest feedback and command integration | [November 12 follow-up](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-feedback-20261112.md#latest-feedback-and-cli-revalidation): foundation-versus-main disposition, strict input correction, runnable workflow, fresh runtime and contract results |

Same-key operations are not generally additive. Arbitrary application commit
assembly, source-code write discovery and queue internal bookkeeping need their
own evidence; the one-row measurement command does not infer mixed execution.
The offline mixed API accepts an explicit complete input instead. Mutation
counts also do not measure transaction bytes, latency,
contention, DDL backfill cost or future commit success.

See the [implemented strategy comparison](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mutation-count-alternatives-20261110.md)
for why conditional bounds were selected over a universal scalar, and the
[integration alternatives](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-feedback-20261112.md#alternatives-and-chosen-boundaries)
for observed-index reuse, explicit scenarios and opt-in measurement.
