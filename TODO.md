# TODO

This repository is still experimental. This file tracks open follow-up work
only. Completed items and historical audit trails are archived in
[`research/archive/RESOLVED_TODO_2026-06-12.md`](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/archive/RESOLVED_TODO_2026-06-12.md)
and in git history.

## Long-Term Repository Hardening Backlog

These items came from the 2026-07-03 repository review. They are deliberately
kept as long-term planning notes rather than immediate fixes because most of
them change public APIs, module boundaries, diagnostics, or larger internal
architecture.

- [ ] **Separate catalog uniqueness, DDL references, and query lookup before
  any v1 freeze.** Creation must reject names differing only by case, while DDL
  references require original case and query/DML lookup is case-insensitive.
  Preserve case-sensitive proto/enum type names. Do not replace these rules
  with one universal folded key. Add creation conflict checks across tables
  and views, honor missing-object errors versus `IF EXISTS`, and review rename,
  index, and synonym bookkeeping while preserving public map compatibility.
  The [2026-09-06 runtime comparison](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/catalog-identity-20260906.md)
  reproduces duplicate-name and silent-DROP gaps and records an Emulator/Omni
  difference for ALTER through a synonym; managed-service behavior for that
  difference remains unverified.
- [ ] **Make row-type-irrelevant DDL lenient by design.** Common migration DDL
  such as `ALTER TABLE ADD/DROP CONSTRAINT`, row deletion policies, and
  unsupported `ALTER INDEX` alterations should not hard-fail row-type analysis
  when the schema shape used by query analysis is unchanged. Add explicit
  ignore paths for known irrelevant AST nodes and consider a catalog option
  that records warnings instead of failing on unknown but likely irrelevant
  DDL.
- [ ] **Consolidate SQL scanning on parser-backed or shared lexical logic.**
  The repo still contains multiple hand-rolled scanners for table-reference
  detection, star detection, optional-parameter markers, BigQuery
  `EXTERNAL_QUERY`, string literal unescaping, and developer probes. Replace
  substring/prefix heuristics with memefish, GoogleSQL resolved AST data, or a
  single quote/comment-aware scanner package with focused tests.
- [ ] **Trim and stabilize the root public API surface.** Before freezing any
  root API, reduce constructor proliferation around analyzer/options, document
  or avoid catalog-constructor mutation, and move generator/report policy types
  out of the root package. In particular, BigQuery Spanner external dataset
  audit/remediation policy belongs with querygen/reporting unless a smaller
  reusable projection API is intentionally designed.
- [ ] **Harden BigQuery and external-query analyzer internals.** Delete or test
  dead textual-rewrite paths, avoid mutable per-analyzer `EXTERNAL_QUERY`
  prepared state where concurrent analysis can race, dedupe duplicate
  argument validation, implement or reject the full GoogleSQL string escape
  set.
- [ ] **Finish unifying proto descriptor and type-resolution passes.**
  Descriptor sets loaded from multiple files now dedupe identical descriptor
  file names and reject conflicting definitions before building a
  `protodesc.Files` pool. PROTO/ENUM fix-up must still run over every `TypeSpec`
  carrier, including model inputs/outputs and view-derived types, not only
  table columns.
- [ ] **Strengthen `plancontract` as an independently reliable module.** Input
  validation (including predicate expansion and CEL compilation before target
  lookup), per-contract runtime CEL error isolation (`not_evaluated` /
  `evaluation_error`), index-sorted `OperatorTreeDigest` including
  `scan_target`, `ClassificationWarnings` for unknown operator, join, and
  aggregate families, and baseline table-driven tests are implemented. Prefer
  typed CEL inputs for normalized data, emit diagnostics when a classified
  family comes from a heuristic fallback, and expand table-driven tests for
  remaining operator-family, topology, predefined-contract, YAML, CEL, and
  digest edge cases.
- [ ] **Refactor `plan-report` around testable boundaries.** Split the large
  command file into command, collection, rendering, and type files; replace
  historical one-line forwarding helpers with direct plancontract calls; and
  consolidate report assembly and invariant validation. The injected analyzer
  and per-target/static/catalog error isolation are already implemented; keep
  their unit-test boundary while splitting the remaining rendering code.
- [ ] **Finish querygen and optparam structural cleanup.** Generation and
  plan projection now share SQL resolution, analysis, DTO merging, write
  planning, namespace validation, and quoted struct-tag escaping. Dedupe
  table and index key-prefix predicate assembly, escape GoogleSQL string
  literals and identifiers according to dialect rules, introduce one
  package-wide symbol allocator for top-level and nested generated
  declarations, compile complete generated packages in a collision/type
  matrix, make missing required-field diagnostics deterministic, dedupe
  generated optional-builder labels when one param appears in multiple
  segments, and make marker extraction reject strings/comments/orphaned
  residual markers intentionally.
- [ ] **Use tooling to prevent repeat classes of bugs.** Add targeted lints or
  tests for exhaustive `spannerpb.TypeCode` and AST-kind switches, add a
  focused GC-enabled subprocess or stress gate so suite-wide GC suppression
  does not permanently hide WASM-wrapper lifecycle regressions, and modernize
  developer probes such as semicolon-splitting DDL helpers so they reuse
  existing parsers instead of ad hoc string handling.

## Analyzer And Catalog

- [x] **Replay the 70 historical row-type queries on four Omni images.**
  [December 15 results](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/reverification-20261215.md) include 10 local analyzer
  successes rejected by PLAN on each image. Current `vet` and `generate`
  both accepted five of those ten. The same study separates generated
  reader failures from analysis and PLAN rejection.
- [ ] **Check the physical schema before introducing diagnostics.** Compare
  managed and local PLAN, returned metadata and generated reads on the same
  empty and seeded tables. The managed CTE controls cover only part of the
  fixture. Keep the SQL and DDL with each outcome.
  - Contrast `ARRAY_AGG(STRUCT(...))` with an explicitly typed empty-array
    fallback using `COALESCE` and with an array subquery.
  - Run `ROW_NUMBER` and `SUM` separately and together with identical and
    different window specifications.
  - Compare SELECT-list calls with `SEARCH` in `WHERE`,
    `PENDING_COMMIT_TIMESTAMP()` in an eligible write, and
    `APPROX_COSINE_DISTANCE` in a vector-index `ORDER BY ... LIMIT`.
- Continue comparing native proto/enum analyzer behavior with Cloud Spanner
  and the Cloud Spanner emulator (top-level proto outputs, nested fields,
  arrays, enum values). Compare full returned protobuf types, including type
  names, using the same descriptor set on each engine.
- Keep regular indexes, vector indexes, and search indexes ignored for
  row-type analysis unless a future feature needs index metadata for
  generated queries or plan reports.
- Add live verification hooks for BigQuery external dataset access when a
  stable evidence source is available. The current config support is static
  modeling.

## Queue Mutation Counts

- [x] [Local queue replay](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/reverification-20261215.md#catalog-and-lease-boundaries)
  covered scalar-in-array and array bindings, invalid tokens, repeated ACK
  and bounded receive windows on two Emulator versions and SpanBolt.
- [ ] Repeat those controls on a matched managed queue. Check whether caller
  CommitStats expose RECEIVE and RENEWLEASE costs. A missing count leaves
  the cost unknown. See the [earlier observations](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/write-analysis/mixed-transactions-and-evidence-20261112.md#remaining-known-unknowns-after-document-review).

## Generated Code Surface

These change the generated API, so they should be decided together before any
config/output freeze (v1 freeze is deliberately deferred).

- [ ] **Derive query result struct nullability from DDL for `kind: table` and
  `kind: index`.** Write input structs follow DDL `NOT NULL`, including
  primary keys that omit it: those fields stay nullable (`spanner.NullInt64`
  or the common `NullValue`) and their DML predicates use
  `IS NOT DISTINCT FROM`. Result structs always emit nullable types.
  Shorthand kinds project bare table columns, so nullability is derivable.
  Decide whether `kind: sql` stays conservative and whether that split is
  acceptable for DTO reuse. Exercise named projections with a NULL scalar,
  empty arrays, and nullable nested values in generated readers before changing
  defaults or the caller's `required` override.
- [ ] **omit_when_empty on kind:index.** Currently rejected (key columns are
  scalar; ARRAY keys are rare). Lift if needed.
- [ ] **Tristate API.** Combine `null_is_null` + `omit_when_null` into a
  single `tristate` Go field expressing match-all / match-NULL / match-value.

## Plan Reports And Contracts

- [ ] **Complete the remaining PROFILE comparisons for seek width.** The
  [Omni predicate controls](tools/spanner-query-plan-shape/predicate_seek_controls_omni_test.go)
  already cover outer guards, next-key ranges and nullable index lookups.
  Repeat the computed-versus-stored hash comparison with
  `BATCH_MODE=TRUE` to complement the existing `FALSE` profile. Compare
  nullable index and primary-key lookups with a
  non-NULL literal under `AUTO_PARAMETER=OFF` and with a NULL binding.
  Record result rows and scan-local rows and seeks for true, false and NULL
  inputs. Distinguish an omitted counter from zero.

- Capture effective optimizer version and statistics package when the backend
  source can expose them reliably.
- [ ] **Reconcile `plan-report` backend identity with `spanemuboost` image
  provenance.** Command-owned Omni cold starts already record the configured
  `runtime_targets.json` pin (`source: runtime_targets`), while attached
  endpoints record caller flags (`source: manual`) or `not_recorded`
  (`source: external_unverified`). `spanemuboost` v0.4.12 exposes
  `RuntimeImageProvenance` (container inspection for owned runtimes with
  `ObservedByThisProcess: true`, producer-reported `Endpoint.Provenance` with
  `ObservedByThisProcess: false`, and `unverified` for raw URIs or legacy
  endpoints). Decide whether and how `plan-report` should surface observed
  owned-container and producer-reported endpoint provenance without
  conflating configured pins, container inspection, endpoint metadata, and
  caller assertions, while keeping raw-URI/external endpoints unverified
  until Omni exposes runtime identity directly.
- Keep PLAN-only contract evaluation explicit. PROFILE execution stats are
  out of scope unless a separate profile-contract surface is designed.
- Grow predefined operator families only from observed plans, fixtures, or
  concrete contract use cases.
- [ ] **Add live proto-bundle plan-report coverage.** Plan acquisition now
  canonicalizes, merges, and dedupes configured descriptor sets, passes them to
  spanemuboost database creation, and records the deterministic merged
  descriptor digest. Add a tagged Omni case that creates a PROTO BUNDLE and
  successfully analyzes a proto-field query end to end.
- [ ] **Complete advanced scan access paths.** The scan/Filter Scan view,
  condition expressions, local column bindings and regular-index catalog facts
  are implemented. Add search/vector catalog facts and coalesce a
  VectorIndexRootScan with its batch-driven VectorIndexLeafScan into one
  logical ANN path. Do not interpret the centroid table's full-scan flag as
  a full base-row scan; keep later base-table back joins separate.

- [ ] **Add non-vacuous positive plan predicates.** Start with
  `require.operator_family` plus `min_count` and matched indexes. Forbidding
  `hash_aggregate` does not prove a Stream Aggregate exists, and join
  elimination can make negative join-family contracts pass vacuously.
- [ ] **Add captured QueryPlan replay and a DBaaS fixture corpus.** Accept the
  protojson/protoyaml envelopes produced by `spanner-query-plan-shape`, retain
  backend/optimizer/statistics/capture and catalog provenance, and cover
  Local Split Union, MiniBatch/RowCount, generic TVFs, join elimination,
  historical spellings, and other operators Omni cannot produce. Use the
  exact DDL/data/query/hint recipes in
  [probe matrix](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/spanner-query-plan-shape/UNOBSERVED_PLAN_PROBE_MATRIX_2026-07-10.md)
  rather than empty-schema variants for the data-dependent cases.
- [ ] **Canonicalize operator-tree digests independently of PlanNode numbers.**
  Concrete normalization IDs now change when digest inputs or family semantics
  change; the remaining step is a canonical topology encoding that does not
  make an otherwise equivalent renumbered plan compare different.
- [ ] **Make repeated read-only PROFILE measurements reproducible.** Build
  on [offline PROFILE comparison](cmd/spanner-query-gen/README.md#compare-captured-profile-results).
  Record dataset and setup, warm-up, repetitions, and selectivity when capturing
  each pair. Compare hinted and unhinted reads at low and high selectivity
  with identical bindings and result rows. Report index and base-table work
  separately. Keep latency thresholds outside structural PLAN contracts.
- [ ] **Decide blocking_operator attribution for wrapper/implementation
  pairs.** Found by reading family-annotated rendered output: the
  push_broadcast_hash_join wrapper is in `streamBlockingOperatorFamily` but
  `push_broadcast_hash_join_internal_hash_join` is not, so the node that
  performs the actual hash build renders without the blocking_operator
  attribute and contributes nothing to subtree blocking counts. Plan-wide
  counts avoid double counting this way, but a subtree rooted strictly
  between the wrapper and the implementation (for example a pushed Limit on
  the Map side) would see zero blocking operators above a hash build. A
  more principled attribution may be the inverse: the implementation node
  is blocking and the distribution wrapper is not, keeping plan-wide counts
  at one while fixing subtree scoping. Changes observable
  operator_family_counts, so decide deliberately (v1alpha allows it).
- [ ] **Support applying database options in the Omni plan probes once Omni
  accepts them.** Needed to verify
  `use_unenforced_foreign_key_for_query_optimization` (for example a
  `--database-option key=value` flag that pins the database ID and issues
  `ALTER DATABASE`). Blocked: Omni 2026.r1-beta rejects that option via
  `ALTER DATABASE` (empty-message InvalidArgument) and does not parse the
  documented `SET DATABASE OPTIONS` syntax, while `version_retention_period`
  applies fine — the gap is the option, not the harness. See
  [operator coverage report](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/spanner-query-gen/PLAN_REPORT_OPERATOR_COVERAGE_2026-06-12.md).

## Schema-Aware Plan Rendering (this repo, not spannerplan)

Visualization enrichment that needs inputs spannerplan deliberately does not
have belongs here: this repository uniquely holds the DDL catalog
(root module), the operator-family normalization (`plancontract`), and the
plan acquisition workflows. spannerplan already covers variable resolution
(`rendertree --resolve-vars --resolve-vars-recursive`) and spannerplanviz
already draws distribution boundaries (dashed, SVG / mermaid.js), so those
are out of scope.

- [ ] **Upstream the spannerplan `RowAnnotator` hook before restoring family
  annotations.** The seekability flag now uses a private plan clone with the
  stock renderer and needs no hook, whereas family labels still need the
  additive row hook (`plantree.WithRowAnnotator` /
  `reference.WithRowAnnotator`). Restore their prototype from commit
  `7b5d032` only with standalone dependency closure, aligned released module
  requirements, and passing `GOWORK=off` standalone-build checks
  (`mise run check-standalone-builds`).
- [ ] **Restore operator-family annotations in rendered reports after the
  dependency gate above.** The validated `plan-report --annotate families`
  prototype renders
  `{<family>[: <umbrella>...]}`
  labels per relational row from plancontract normalization (for example
  `{full_sort: blocking_operator, explicit_sort}` — the single-valued
  concrete family left of the colon, derived umbrella attributes right of it
  in lexicographic order), without adding a
  plancontract dependency to spannerplan. Braces are reserved for these
  labels by convention. The umbrella suffixes come from the metadata-aware
  `plancontract.DerivedOperatorFamiliesForOperator`; the family-only
  `DerivedOperatorFamilies` remains pinned to `AddDerivedOperatorFamilyCounts`,
  while the operator-aware helper additionally marks scalar Stream Aggregates
  as blocking.
- [ ] **Consider a families annotation mode that skips trivial labels.**
  Observed on real and fixture plans: most rows render labels that merely
  restate the display name (`Global Limit {limit}`, `Batch Scan ... {scan}`,
  `DataBlockToRow {data_block_to_row}`), while the value concentrates where
  the family diverges from the title (`Local Sort Limit {full_sort:
  blocking_operator, explicit_sort}`, `Distributed Union on idx
  {distributed_merge_union}`, `Hash Join
  {push_broadcast_hash_join_internal_hash_join}`). A mode that labels only
  rows whose family differs from the trivially normalized display name or
  carries umbrella attributes would cut the noise; keep the current
  exhaustive mode for normalization debugging.
- [ ] **Normalized plan diff for optimizer comparisons.** An aligned tree
  diff over plancontract-normalized operators (shared prefix folded,
  differing operators expanded) to replace eyeballing
  `--optimizer-version-diff` compact trees. The operator tree digest
  normalization already provides the alignment vocabulary.
- [ ] **Hidden-scalar summary in rendered trees.** Rendered IDs jump over
  scalar-kind nodes, and classification warnings can reference nodes that
  are invisible in the tree; a per-row summary of folded scalar children
  (counts by display name) would make those references resolvable. Note for
  edge labels: Recursive Union inputs (`input_0` / `input_1`) should not be
  hard-labeled Base/Recursive because recursive CTE support could make the
  branch count variable.

## Dependencies And Infrastructure

- [ ] **Decide how attached Omni integration tests should clean up their
  random databases.** [Issue #30](https://github.com/apstndb/spanalyzer/issues/30)
  also covered `plan-report`, which already retains databases by default and
  supports [opt-in cleanup](cmd/spanner-query-gen/README.md#usage). The
  generated-query, operator-family, scan-relationship, and plan-report
  feedback tests still request random databases on a shared endpoint. The
  [Omni SQL-choice test](cmd/spanner-query-gen/sql_choice_omni_test.go)
  does so through its shared helper. Verify the chosen test policy after
  success and failure, including continued access to a pre-existing database.
- [ ] **Consider surfacing testcontainers Docker-host discovery failures as
  errors instead of panics** (spanemuboost propagates the
  `rootless Docker not found` panic from `MustExtractDockerHost`; a wrapped
  error with remediation hints would be friendlier for CLI users).
