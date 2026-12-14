# Runtime verification

Environment-scoped Spanner investigations live
here as canonical Research Notes. Coordination handoffs may link here, but do
not own the verification findings. Runtime identity, date, SQL or case scope,
source evidence, results and unverified boundaries travel with each note.

## Engine histories

Read the [managed](managed/index.md), [Omni](omni/index.md) and
[Emulator](emulator/index.md) timelines oldest to newest. Their rows distinguish
changes, first coverage, rechecks and corrections. Same-day rows without exact
times have no claimed internal order. [History conventions](organization.md)
explain how to append observations without rewriting earlier conclusions.
Each selected investigation retains its own observation dates and engine
scopes. A later report does not refresh unrelated cases or engines.

## Query optimizer versions

Start with [Spanner query optimizer versions and observed behavior](optimizer-version-history.md)
to look up a change by version. Each entry links the original passage to the
query, measurements and remaining questions.

## Selected investigations

These are selected dated observations, not a claim about every deployment or
the latest public release. Use the engine histories for a chronological view.

| Runtime and observation scope | Research Note |
| --- | --- |
| Managed and Omni r4 LTS.3 GoogleSQL, 2026-12-14 JST | [Four index layouts with pinned statistics](managed-profile-199-20261214.md). Both engines scanned 11 or 251 rows with the new time index. Retiring the original index reduced mutations per insert from 7 to 6. |
| Omni r6.1 GoogleSQL and earlier managed captures, 2026-12-14 JST | [Testing Spanner index advice](query-advice-index-replacement-20261214.md). Two fresh Omni databases compared existing indexes with suggested DDL, then measured mutations and bytes before, during and after index replacement. |
| Managed, Omni r6.1 and Emulator v1.5.61 GoogleSQL, 2026-12-14 JST | [GoogleSQL hints by optimizer history entry](optimizer-hints-20261214.md). Managed and Omni PLAN and PROFILE comparisons for 378 cases on stored data, plus table-free, parser and Emulator controls. |
| Managed and Omni r6.1 and r4 LTS.3 GoogleSQL, 2026-12-13 JST | [Hash Join passes and Probe executions](managed-hash-join-20261213.md). In 140 paired runs, the plans matched. PROFILE distinguished repeat scans from disk use and exposed two one-row LIMIT boundaries. |
| Managed and Omni r6.1 GoogleSQL, 2026-12-13 JST | [Optimizer versions on the same data](managed-optimizer-replay-20261213.md). All 60 effective versions matched. Six scan totals differed initially and a seventh differed after a new `ANALYZE`. Includes four LTS join controls. |
| Omni r6.1 GoogleSQL, 2026-12-13 JST | [Effective versions and scan counts](omni-optimizer-access-20261213.md). A CTE query reported v4 or v5 by request method. Switching packages changed scans with an unchanged plan. |
| Omni r6.1 GoogleSQL, 2026-12-13 JST | [Regular expressions, aggregation and back joins](omni-optimizer-patterns-20261213.md). Literal patterns changed seeks at v2. At v9 a small LIMIT changed the back join without changing scan counts. |
| Omni r6.1 GoogleSQL, 2026-12-12 JST | [Large IN lists](omni-large-in-20261212.md). Cached PROFILE timings at v7 and v8, with a separate test of reordered literals. |
| Omni r6.1, 2026-12-12 JST | [Statistics across schema changes](omni-statistics-lifecycle-20261212.md). Statistics built before index creation led to a full scan only at v5. Rebuilding one index reproduced the drop in seeks after restore while preserving the original plans. Includes delete controls in both dialects. |
| Omni r6.1, both dialects, 2026-12-12 JST | [Grouping and joins](omni-optimizer-joins-20261212.md). Same PLAN and 21 seeks, 800 versus 10 rows at v8 and v9. Includes full outer join pushdown, index order and pinned statistics. |
| Managed GoogleSQL and Omni r4 LTS.3 and r6.1 linux/arm64, 2026-12-12 JST | [Optimizer controls](omni-optimizer-controls-20261212.md). Requested versus effective v5, non-covering lookups, client precedence, package adoption, index unions and hash join probe scans. See [the December 12 summary](omni-optimizer-controls-20261212.md#checks-by-optimizer-version) and [remaining checks](omni-optimizer-controls-20261212.md#package-adoption-and-remaining-checks). |
| Managed GoogleSQL and Omni r4 LTS.3 and r6.1, 2026-12-12 JST | [NDV and self-join index selection](ndv-index-choice-20261212.md). Alternating explicit statistics packages changed the inner index at v5 in the initial runs. Managed changed indexes at v4 in the matched-frequency control. Omni r6.1 showed both v4 patterns across restarts. |
| Omni r4 LTS.3 linux/arm64, 2026-12-12 JST | [Optimizer and statistics matrix](omni-optimizer-statistics-matrix-20261212.md). Compared 59 cases across optimizer versions 1 through 9 before and after explicitly selecting an ANALYZE-generated package. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-12 JST | [Unforced access paths and ANALYZE](managed-profile-184-20261212.md#unforced-access-paths-and-analyze). Both chose secondary index lookups from 1% to 90% selectivity, including with the manual statistics package. |
| Managed GoogleSQL, 2026-12-12 JST, and Omni r4 LTS.3, 2026-12-11 JST | [PROFILE selectivity replay](managed-profile-184-20261212.md). Matched scan counts for forced base-table and index paths at 1% and 90% selectivity. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-11 JST | [Optimizer-9 PROFILE matrix and FK replay](managed-profile-181-20261211.md). Matched backing-index attribution, 24 measured scan counts and 16 DML and Mutation API commit counts. |
| SpanBolt 0.7.0 linux/arm64 and Emulator 1.5.60 linux/amd64, 2026-12-11 JST | [Queue lease lifecycle](spanbolt-queue-lifecycle-20261211.md). Two-session receive races, renewal and redelivery windows, ACK, and other paired SQL features. |
| Omni r4 LTS.3 linux/arm64, 2026-12-11 JST | [Seek boundary controls](seek-boundary-controls-20261211.md). 78 PLAN and 39 PROFILE captures cover correlated guards, expression-bound keys, nullable equality, and range rewrites. |
| Omni r6.1 linux/arm64, 2026-12-10 JST, both dialects | [Omni r6.1 replay](remote-function-endpoints-and-search-branches-20261210.md#omni-2026r61-follow-up). Full-text PLANs match managed and r6, and the Remote Function PLAN error persists. |
| Managed, Omni r4 LTS.3 / r6 and Emulator 1.5.60, 2026-12-10 JST, both dialects | [Remote Function endpoints and full-text search](remote-function-endpoints-and-search-branches-20261210.md). Endpoint DDL, TVF plans, Emulator loopback calls, and the two-index `OR` and `AND` comparisons. |
| Emulator 1.5.59 and 1.5.60 linux/amd64, 2026-12-08 JST | [Emulator 1.5.60 verification](cloud-spanner-emulator-1.5.60-20261208.md). Paired JSON DML, change-stream, isolation, foreign-key, vector-index and queue probes with a 250-file source ledger. |
| Managed GoogleSQL, Omni r4 LTS.3 / r6 and Emulator 1.5.59, 2026-12-07 JST | [Timestamp Condition without tiered storage](timestamp-condition-20261207.md). Pushdown reduced scanning from 33,792 rows to zero for non-key commit timestamps with no matches. The 1,024-match control still scanned all rows. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-07 JST | [Optimizer-8 PROFILE schema matrix](managed-profile-168-20261207.md). The three layouts match on SELECT scan rows (1,000 / 1,000 / 10), UPDATE scan rows, and CommitStats mutation counts (2 / 2 / 4). |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-06–07 JST | [Automatic parameter names, collisions, and SQL rewrites](managed-order-limit-20261206.md#automatic-parameter-names-by-type). Includes PROTO and ARRAY before-and-after SQL and the numbered collision controls. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-06 JST | [Managed ORDER BY LIMIT replay and documentation checks](managed-order-limit-20261206.md). The managed replay matched all 26 profile counts and 81 commit-wait classifications. The note retains variable query-statistics capture counts and SQL probes for the mirror changes. [Fingerprint follow-up](managed-order-limit-20261206.md#fingerprint-input-after-automatic-parameterization) matches 98 statistics rows. |
| Omni r4 LTS.3, 2026-12-06 JST | [ORDER BY LIMIT, commit contention, and request tags](omni-order-limit-replay-20261206.md). The descending index reduced scan work. Predicate-bound controls isolated concurrent key-change waits, and query statistics grouped two statements under one tag. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-04 JST | [PROFILE and CommitStats across index layouts](managed-profile-schema-20261204.md). The three layouts match across engines in read scan counts and single-statement mutation counts. |
| Managed GoogleSQL, 2026-12-04 JST | [Singers mutation estimates](singers-mutation-count-managed-20261204.md). Four commits match the skill example's bounds and estimates with old-row facts. |
| Managed GoogleSQL, Omni r4 LTS.3 and Emulator 1.5.59, 2026-12-03 JST | [Unnamed result fields in generated Go reads](unnamed-generated-reads-20261203.md). Aliased and positional controls for three generated readers, plus 18 nested result-shape queries. |
| Omni r4 LTS.3, r5.2 and r6, 2026-12-02 JST | [Three-suite integration and remote-function PLAN comparison](omni-r6-integration-20261202.md). Literal and table inputs across optimizer versions 1–9. |
| Omni r4 LTS.3 and r5.2, 2026-12-02 JST | [Typed functions in Seek Condition and Split Range](seek-type-function-atlas-20261202.md). Typed primary keys, bound expressions and operator-local conditions. |
| Managed GoogleSQL, Omni r4 LTS.3 / r5.2 / r6 and Emulator 1.5.59, 2026-12-02 JST | [GoogleSQL 2026.12.1 feature probes](googlesql-release-20261202.md). Upstream 2026.12.1 candidate probes on Omni r4 LTS.3 and r6 (with replay driver), plus three five-engine read-only positive-control batches. |
| Omni r4 LTS.3 and r5.2, 2026-12-01 JST | [Disjoint integer ranges and parameter guards](seek-disjoint-intervals-20261201.md). Same-result range, membership and residual controls. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-12-01 JST | [Indexed mixed-transaction counts](mixed-disjoint-key-bounds-20261112.md#managed-and-omni-calibration-december-1). All 42 phase pairs matched, including unique-key conflict controls. |
| Managed GoogleSQL and Omni r4 LTS.3, 2026-11-28 to 2026-11-30 JST | [Composite index seek counts](seek-count-prefix-units-20261129.md). All 771 paired profiles agree on seek counts, scanned rows and captured plan fields, including the ten-row model and review controls. |
| Managed, Omni r4 LTS.3 / r5.2 and Emulator 1.5.59, 2026-11-27 UTC | [Query limits, graph casts and array-partitioned search indexes](managed-revalidation-20261127.md). Both managed dialects at the 10,000-parameter boundary, newly successful graph casts, repeated-value search and two rejected reconstructed indexes. |
| Managed GoogleSQL, 2026-11-25 22:56–23:13 JST | [GoogleSQL frontend release comparisons](googlesql-release-deltas-20261125.md). Seven upstream release pairs and 72 managed probes, including nested JSON casts and secure context. |
| Managed, Omni r4 LTS.3 / r5.2 and Emulator 1.5.59, 2026-11-25 JST | [GoogleSQL catalog comparison](managed-omni-emulator-catalogs-20261125.md). Measured system columns and optimizer-version reads on four targets, with two managed replays. |
| Managed, Omni r5.2 and Emulator 1.5.59, 2026-11-24 UTC | [Managed placement metadata and function privileges](managed-placements-and-omni-privileges-20261124.md). A 272-query managed replay and a restricted-role comparison on both local engines. |
| Managed Spanner, 2026-11-21 UTC | [Queue privileges, indexed NaN predicates and ordinary-table upserts](managed-queue-search-upsert-20261121.md). Two dialects, restricted-role execution before and after bulk grants, 144 comparisons with base scans, and a 337-query compatibility replay. |
| Managed, Omni r4 LTS.2 / r5.1 and Emulator 1.5.59, 2026-11-18 UTC | [Resolving an individual FK to its backing index](fk-backing-index-resolution-20261118.md). Constraint-name hints, an Omni forecast for seven physical names and a composite-key catalog correction in both SQL dialects. |
| Managed, Omni r4 LTS.2 / r5.1 and Emulator 1.5.59, 2026-11-13 JST | [FK backing-index names](fk-full-name-analysis-20261113.md) covers qualification, underscore-separated identifiers, and a 96-step comparison of both identifier cases and creation orders on managed, Omni LTS and Emulator. |
| Managed, Omni LTS and Emulator, 2026-11-13 | [Foreign-key enforcement controls](fk-enforcement-20261113.md) compare committed rows and ordinary-index DDL outcomes. |
| Omni r4 LTS.2 and Emulator 1.5.59, 2026-11-12 UTC/JST | [Disjoint mixed-transaction keys](mixed-disjoint-key-bounds-20261112.md): 11 cases per engine, finite component-upper sums for isolated ordinary tables, conservative overlap guards, and absent Emulator CommitStats |
| Managed, Omni r4 LTS.2 / r5.1 and Emulator 1.5.59, 2026-11-12 JST | [FK backing-index predictability](fk-backing-index-predictability-20261112.md): 504 controlled steps, schema/source/name boundaries, nullable PK and reordered-key count bounds, shared physical indexes, three-cycle FK failures and verified owned-DB cleanup |
| Omni r4 LTS.2 / r5.1 and Emulator 1.5.59, 2026-11-12 JST | [Managed-control comparison](cross-engine-managed-recheck-20261112.md): 1,165 recorded steps, secure-context and privilege boundaries, distribution/compression, typed vectors, metadata tuples and current public releases |
| Omni r4 LTS.2, 2026-11-12 JST | [Mutation-count feedback integration](mutation-count-feedback-20261112.md): shared observed FK indexes, explicit scenarios and count contracts; original 31 commits plus a separate 36-commit revalidation including the runnable CLI workflow |
| Managed Spanner, 2026-11-12 JST | [Managed revalidation and parameterized views](managed-revalidation-20261112.md): four mirror commits, secure request context and FGAC, distribution aggregation, compression frames, scorer cohorts and explicit fixture corrections |
| Managed Spanner, 2026-11-10 JST, later runs | [Queue mutation-count matrix and follow-up](queue-mutation-count-managed-20261110.md): 319 + 43 attempts, 270 + 32 CommitStats, OR IGNORE/source inserts, RW renewal rejection, cascades, quota boundaries and explicit parser/API gaps |
| Managed Spanner, 2026-11-10 JST | [Mutation-count integration](mutation-count-managed-20261110.md): 197 CommitStats observations, index-sensitive partial writes, queue restrictions, lease failure and verified owned-DB cleanup |
| Omni r4 LTS.2 and Emulator 1.5.59, 2026-11-10 JST | [Mutation-count verification](mutation-count-20261110.md): 85 attempts each, API-specific automatic cells, same-key composition, shared FK indexes and unavailable Emulator statistics |
| Emulator 1.5.59 and Omni r4 LTS.2, 2026-11-09 JST | [Closed SQL choices](finite-sql-choices-20261109.md): correlated ranges, column selection, selected bindings and six-target PLAN collection |
| Local frontend and Emulator 1.5.59, 2026-11-08 | [Inspection continuation and row deletion policy folding](inspection-feedback-20261108.md): current-baseline reproduction, partial CLI artifacts and AST/live TTL reapplication |
| Emulator 1.5.59 and Omni r4 LTS.2, 2026-11-08 | [Repository hardening verification](repository-hardening-20261108.md): seven review fixes, dependency-safe DDL, explicit DB retention, standalone builds and isolated CEL errors |
| Omni r4 LTS.2, 2026-11-08 | [Compact PLAN summaries](plan-summary-omni-lts-20261108.md): full/summary parity, separate pinning warnings, output size and actual JSON/YAML schema checks |
| Managed Spanner, 2026-11-08 | [Managed revalidation and documentation audit](managed-revalidation-20261108.md): all three new mirror commits, search pagination, queue batch defaults and unchanged catalog surfaces |
| Emulator 1.5.59 and Omni r4 LTS.2 / r5.1, 2026-11-08 | [Runtime upgrades and compatibility verification](runtime-upgrades-20261108.md): new defaults, explicit r5 selection, expression-index metadata loss and a Remote Function PLAN regression candidate |
| Omni 2026.r2.1-beta, 2026-11-08 | [Scan-local PLAN contracts and partial collection](plan-report-access-paths-omni-20261108.md): seek/residual evidence, optional targets, structured parameters, annotations and non-executing DML |
| Downstream consumers, 2026-10-07 JST | [Published spanemuboost alpha](spanemuboost-alpha-downstream-20261007.md) records nine projects and the paired catalog-drift controls. |
| Omni and managed Spanner, 2026-09-16 | [Join type and method matrix](join-type-method-matrix.md): per-cell raw plans and result checks for Hash, Apply, Distributed Apply, Merge, push broadcast, semi and anti-semi forms |
| Emulator 1.5.58, Omni and managed Spanner, 2026-09-15 | [Index choice and release checks](fts-index-choice-and-emulator-1.5.58-20260915.md): competing secondary/n-gram indexes, version boundaries, result equivalence and DDL fixes |
| Emulator 1.5.56 and Omni 2026.r2.1-beta, 2026-09-06 | [Catalog identity](catalog-identity-20260906.md): creation uniqueness, exact DDL references, query lookup, and synonym divergence |
| Emulator 1.5.57, 2026-09-05 | [Release verification](cloud-spanner-emulator-1.5.57-verification.md): announced changes, survey results and metadata |
| Emulator 1.5.56 to 1.5.57, 2026-09-05 | [Source audit](cloud-spanner-emulator-1.5.57-source-audit.md): all 105 changed files and unannounced behavior |
| Omni 2026.r2.1-beta, August 2026 observations consolidated on 2026-09-05 | [Retained runtime verification](spanner-omni-2026.r2.1-beta-verification.md): direct metadata captures and identified historical run reports |
| Omni 2026.r2.1-beta and managed Spanner, 2026-08-24 | [PLAN comparison](spanner-omni-2026.r2.1-beta-managed-plan-comparison-20260824.md): pipe syntax, optimizer v9 and DML differences |

## Evidence ownership

The [evidence lifecycle](../../concepts/evidence-lifecycle.md) governs target
identity, redaction and interpretation. Producer-owned captures already under
`survey/` remain there and are linked, without copying their bodies. Selected
release observations, logs and historical probe sources are retained beside
these notes in [evidence](evidence/). The [migration provenance](evidence/migration-provenance.json)
records original and retained hashes, transformations and historical sources.
The [artifact hash manifest](evidence/artifact-sha256.json) covers the retained
research evidence, including that provenance record.
The [November 12 retention review](research-evidence-retention-20261112.md)
maps compact historical API/test outputs and retired duplicate captures to
their pinned originals. Original acquisition/import hashes and current
retained-file hashes describe different events; the disposition records both.

Raw JSON is observation evidence. Probe source is a reproducer, and an
assertion summary is a derived check; neither is an execution attestation.
Historical reports recovered without full logs are identified as such. Each
source/image pair is independently pinned unless binary reproducibility was
actually established. Repeated runs without new findings update evidence
rather than create duplicate research bodies.

## Retained historical research

These notes were imported on November 8 without rerunning their experiments.
They preserve dated findings, including failed attempts and later corrections,
without replacing current runtime pins, catalog manifests or projection
selectors. The [import receipt](evidence/history-import-20261108/receipt.json)
records original and retained hashes at the pinned import revision and its
publication transformations. Later timeline edits keep their own history. Raw
producer hashes within older receipts continue to identify their original
inputs; transformed publication copies are not byte-identical reproductions.

- [Managed Spanner, Omni r4, and Emulator comparison, 2026-10-05](cross-engine-comparison-20261005.md)
- [Managed documentation cases on Omni r5, r4 LTS patch and Emulator 1.5.59](cross-engine-doc-delta-20261030.md)
- [JSON and Change Streams across managed Spanner, Omni r4, and Emulator 1.5.58](cross-engine-json-and-change-streams-20261010.md)
- [Spanner documentation delta through October 30, reviewed October 31](documentation-delta-review-20261031.md)
- [October 31 documentation controls across engines and memefish gaps](documentation-runtime-and-memefish-audit-20261031.md)
- [Emulator GQL ordering is already broken in the first announced graph release](emulator-gql-ordering-release-bisect-20261031.md)
- [Emulator GQL ordering: verified loss of order metadata](emulator-gql-ordering-root-cause-20261030.md)
- [Emulator issue candidates after the GQL ordering report](emulator-issue-candidates-20261031.md)
- [Emulator 1.5.59 open-issue runtime follow-up](emulator-open-issue-runtime-20261030.md)
- [Parser and analyzer impact of the October 10 JSON verification](json-parser-analyzer-impact-20261010.md)
- [Managed Spanner ordinary column semantic options, 2026-09-18](managed-column-semantic-options-20260918.md)
- [Managed Spanner documentation-delta revalidation, 2026-10-29](managed-documentation-delta-revalidation-20261029.md)
- [Managed Spanner documentation history and incomplete preflight, 2026-10-21](managed-documentation-history-and-preflight-20261021.md)
- [Managed INFORMATION_SCHEMA IS_INHERITED rollout, 2026-09-16](managed-information-schema-is-inherited-rollout-20260916.md)
- [Managed Spanner JSON and documentation-diff verification, 2026-10-10](managed-json-comparison-and-change-streams-20261010.md)
- [Managed quantified comparison probes, 2026-09-21](managed-quantified-comparisons-20260921.md)
- [Managed Spanner September release verification, 2026-09-22](managed-release-notes-20260922.md)
- [Managed Spanner revalidation, 2026-09-25](managed-revalidation-20260925.md)
- [Managed Spanner revalidation, 2026-09-29](managed-revalidation-20260929.md)
- [Managed Spanner revalidation, 2026-10-05](managed-revalidation-20261005.md)
- [Managed Spanner revalidation, 2026-10-07](managed-revalidation-20261007.md)
- [Managed Spanner revalidation, 2026-10-09](managed-revalidation-20261009.md)
- [Managed Spanner revalidation, 2026-10-11](managed-revalidation-20261011.md)
- [Managed Spanner revalidation and query-statistics documentation, November 5](managed-revalidation-20261105.md)
- [Managed Spanner revalidation and Omni differences review, November 3](managed-revalidation-and-omni-differences-20261103.md)
- [Managed Spanner queues verification, 2026-09-18](managed-spanner-queues-20260918.md)
- [Managed SPANNER_SYS distribution-column rollout](managed-spanner-sys-distribution-columns-rollout-20260916.md)
- [Managed Spanner trial revalidation, 2026-10-23](managed-trial-revalidation-20261023.md)
- [Managed vector index rebuild verification, 2026-09-19](managed-vector-rebuild-20260919.md)
- [Memefish origin audit, 2026-09-23](memefish-origin-audit-20260923.md)
- [Runtime Verification History Organization](organization.md)
- [Spanner Omni 2026.r3-beta verification](spanner-omni-2026.r3-beta-verification.md)
- [Spanner Omni 2026.r4-lts verification](spanner-omni-2026.r4-lts-verification.md)
