# Plan Contracts

`spanner-query-gen plan-report` can evaluate optional plan contracts from a
separate `v1alpha-plan-contracts` YAML file. Contracts are intentionally outside
the main `spanner-query-gen.yaml` so the primary config stays focused on DDL,
SQL, DTOs, and write helpers.

Plan contracts exist to make careful execution plan inspection repeatable:
they encode the result of a one-time plan review as a structural check that
keeps holding (or visibly breaks) as schemas, queries, and optimizer versions
evolve. Careful plan inspection yields more confidence than superficial
benchmarks at a fraction of the cost of meaningful load testing, which is the
positioning of this whole plan-tooling surface (see the repository README).

Plan contracts target structural PLAN output only. They do not use PROFILE
runtime statistics such as rows scanned, rows returned, latency, or CPU. The
research note
[`Optimizer Decision Control And Plan Observability`](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/spanner-query-plan-shape/OPTIMIZER_DECISION_CONTROL_AND_OBSERVABILITY.md)
tracks which optimizer-version differences and hints are visible enough to be
PLAN-contract candidates.

The
Spanner Omni execution-plan feature is a Preview / Pre-GA feature in the
official Spanner Omni documentation, and is described as suitable for
development, testing, prototyping, and demonstration. In the operator work done
for this project, no observable query optimizer plan/operator vocabulary
difference has been found between Spanner Omni and the Cloud Spanner DBaaS
service. The remaining compatibility risk is release skew: DBaaS Spanner can
receive optimizer/operator changes before a corresponding Spanner Omni release.
Treat `plan-report` as a review workflow for a described plan environment, not
as a production performance guarantee.

The evaluator is implemented in `plancontract` and only consumes an
already-built plan-report projection plus optional raw `spannerpb.QueryPlan`.
It does not parse DDL, invoke the GoogleSQL frontend, or start Spanner Omni.

Source:
[`View Spanner Omni execution plans`](https://docs.cloud.google.com/spanner-omni/execution-plans)

## Minimal Contract File

```yaml
version: v1alpha-plan-contracts

contracts:
- name: SingerIndexLookupPlan
  target: query/ScanSingerIDsFast
  use:
  - no_explicit_sort
```

Run it with:

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config spanner-query-gen.yaml \
  --contracts plan-contracts.yaml \
  --check \
  --output yaml
```

Passing `--contracts` evaluates contracts and includes results in the report
while keeping exit code 0 on violations or unavailable targets. Adding
`--check` makes violations and `not_evaluated` contract targets exit non-zero.

Add `--summary --output json` (or `yaml`) to skip rendered plans and retain
compact access-path and contract-result evidence. Evaluation and `--check`
behavior stay the same. Summary artifacts use `v1alpha-plan-summary-v1` and
always mark `stability.replayable_from_report: false`: full operator graphs are
omitted, even when the contract tier remains `normalized_operator`. Replay
examples below describe full reports. Use `plan-report-schema --summary` for
the separate summary schema.

`contract_summary.status` describes contract truth, not process exit status:
it is `pass` only when every configured contract was evaluated and passed, and
it is `fail` when any contract failed or was `not_evaluated`. Process exit is
controlled by `contract_evaluation_mode`: `report_only` keeps exit code 0 even
when `contract_summary.status` is `fail`, while `check` exits non-zero when the
summary status is `fail`.

## Target IDs

`target` is the required stable selector.

- `query/ScanSingerIDsFast`: a regular configured query target.
- `query/ExternalQuerySingerIDs#inner`: the Spanner inner SQL of a configured
  `kind: external_query` target.
- `write/RemoveSinger`: a configured write. Its DML helper can have a SQL PLAN.
  Mutation-only writes retain skipped PLAN status and independently expose
  conditional mutation-count analysis.
- `query/ListSingers/variant/<label>`: a noncanonical optional SQL shape. The
  suffix is the unpadded base64url encoding of the reported variant label. Copy
  the reported ID rather than deriving it from enumeration order.

Configured query and contract names are v1alpha identifiers
(`[A-Za-z_][A-Za-z0-9_]*`) so target IDs do not need escaping.

Optional queries produce every enumerated shape. The canonical all-on shape
keeps `query/Name`; other shapes have distinct variant IDs. `variant` records
its readable label, present/absent parameters and allowlisted ORDER BY choices.
Omitted parameters are absent from the backend statement. A contract selecting
the canonical ID does not automatically cover every other shape.

DML queries use `result.cardinality: row_count` or `row_set`; only row_count
can omit `result.struct`. `row_set` describes DML THEN RETURN output. Both use
read-write `AnalyzeQuery` in PLAN mode and explicitly roll back. This collection
path does not execute mutations. The separate, explicit `--measure-mutation-counts`
path commits supplied one-row scenarios in command-created fixture databases;
its result is a CommitStats observation, not PLAN or PROFILE data. The operator
family `row_count` is separate from the config's DML result mode.

Contract names must be unique within one contract file. Runtime validation
rejects duplicate names because report consumers may use
`contract_evaluations[].name` as a stable key.

Unknown query references and skipped/error targets are represented in the
artifact as `status: not_evaluated` with `reason: target_not_found` or
`reason: target_error`.

## Rule Modes

Each contract entry must use exactly one rule mode:

- `use`: predefined contract names.
- `forbid`: direct normalized operator-family counts.
- `cel`: CEL expression over the normalized report view and raw plan inputs.

Direct `forbid` rules count normalized operator nodes after operator-family
normalization. If `max_count` is omitted, the tool treats it as `0` and the
report always emits the resolved `max_count`.

Most operator families are concrete: one `normalized_operators[]` entry has one
concrete `family`. `explicit_sort` and `blocking_operator` are different. They
are derived umbrella families used only for counts and contracts:

```text
operator_family_counts["explicit_sort"]
  == operator_family_counts["full_sort"]
   + operator_family_counts["minor_sort"]

operators[i].subtree_family_counts["explicit_sort"]
  == operators[i].subtree_family_counts["full_sort"]
   + operators[i].subtree_family_counts["minor_sort"]

operator_family_counts["blocking_operator"]
  == count(full_sort, hash_aggregate, hash_join, push_broadcast_hash_join,
           aggregate, join, bloom_filter_build, spool_build)
   + count(stream_aggregate where scalar_aggregate == true)
```

`operator_families` lists concrete families observed in
`normalized_operators[].family`. Derived families such as `explicit_sort` and
`blocking_operator` may appear in `operator_family_counts` and
`subtree_family_counts`, but they do not appear as a PlanNode's concrete
family.

`aggregate` and `join` are generic fallback concrete families, not derived
umbrella families. `aggregate` means an `Aggregate` PlanNode whose hash/stream
classification could not be resolved from metadata. It is not a shorthand for
`hash_aggregate + stream_aggregate`, and direct `forbid.operator_family:
aggregate` catches only generic fallback aggregate nodes. `join` similarly
means a join-like PlanNode that could not be mapped to a more specific join
family such as `hash_join`, `merge_join`, `apply_join`, or
`push_broadcast_hash_join`.

## Operator Families

The authoritative machine-readable list is the `operator_family` enum generated
in `schemas/spanner-query-gen.plan-contracts.v1alpha.schema.json` and
`schemas/spanner-query-gen.plan-report.v1alpha.schema.json`. The implementation
source is `plancontract.KnownOperatorFamilies()`.

Every family below is valid in `forbid.operator_family` and
`operator_family_counts`. All families except `explicit_sort` and
`blocking_operator` can appear as a concrete `normalized_operators[].family`;
`explicit_sort` is derived from `full_sort + minor_sort`, and
`blocking_operator` is derived from stream-blocking families for count and
contract convenience.

| Family | Kind | Meaning |
| --- | --- | --- |
| `aggregate` | Concrete fallback | `Aggregate` PlanNode whose hash/stream classification could not be resolved. |
| `anti_semi_apply` | Concrete | Standalone Anti Semi Apply operator. |
| `apply_join` | Concrete | Standalone Apply Join, Cross Apply, or Outer Apply operator. |
| `apply_mutations` | Concrete | DML `Apply Mutations` write operator. |
| `array_subquery` | Concrete | Array Subquery operator. |
| `array_unnest` | Concrete | Array Unnest operator. |
| `bloom_filter_build` | Concrete | BloomFilterBuild operator. |
| `blocking_operator` | Derived | Count-only umbrella for stream-blocking operator instances; currently `full_sort`, `hash_aggregate`, `hash_join`, `push_broadcast_hash_join`, fallback `aggregate` / `join`, `bloom_filter_build`, `spool_build`, and `stream_aggregate` only when `scalar_aggregate: true`. |
| `change_stream_tvf` | Concrete | ChangeStream TVF operator. |
| `compute` | Concrete | Compute operator. |
| `compute_struct` | Concrete | Compute Struct operator. |
| `create_batch` | Concrete | Create Batch operator. |
| `crowd` | Concrete, observed | GQL `IS_FIRST(...) OVER (...)` analytic operator displayed as `Crowd` in the retained Spanner Omni plan. |
| `data_block_to_row` | Concrete | DataBlockToRow operator (`DataBlockToRowAdapter` in the official docs). |
| `distributed_anti_semi_apply` | Concrete | Distributed Anti Semi Apply wrapper. |
| `distributed_anti_semi_apply_internal_apply` | Concrete contextual | Semi/Anti Semi Apply inside a Distributed Anti Semi Apply wrapper when it consumes a Batch Scan. |
| `distributed_cross_apply` | Concrete | Distributed Cross Apply, Distributed Outer Apply, or Distributed Apply wrapper. |
| `distributed_cross_apply_internal_apply` | Concrete contextual | Cross/Outer Apply inside a Distributed Cross/Outer Apply wrapper when it consumes a Batch Scan. |
| `distributed_merge_union` | Concrete | Documented Distributed Merge Union behavior, normalized from `Distributed Union` with `preserve_subquery_order: true` or an explicit Distributed Merge Union display name. |
| `distributed_semi_apply` | Concrete | Distributed Semi Apply wrapper. |
| `distributed_semi_apply_internal_apply` | Concrete contextual | Semi/Anti Semi Apply inside a Distributed Semi Apply wrapper when it consumes a Batch Scan. |
| `distributed_union` | Concrete | Distributed Union without Distributed Merge Union semantics. Local Distributed Union still maps here; inspect `call_type` when locality matters. |
| `empty_relation` | Concrete | Empty Relation operator. |
| `explicit_sort` | Derived | Count-only umbrella for `full_sort + minor_sort`; it never appears as `normalized_operators[].family`. |
| `filter` | Concrete | Filter operator. |
| `filter_scan` | Concrete | Filter Scan operator. |
| `full_sort` | Concrete | Sort, Sort Limit, Local Sort, or Local Sort Limit. |
| `generate_relation` | Concrete | Generate Relation operator. |
| `hash_aggregate` | Concrete | Aggregate classified as hash aggregation from metadata or display/description text. |
| `hash_join` | Concrete | Hash Join not classified as the internal hash join of Push Broadcast Hash Join. |
| `join` | Concrete fallback | Join-like PlanNode that could not be mapped to a specific join family. |
| `key_range_accumulator` | Concrete | KeyRangeAccumulator operator. |
| `limit` | Concrete | Global Limit, Limit, or Local Limit operator. |
| `local_split_union` | Concrete | Local Split Union operator. |
| `merge_join` | Concrete | Merge Join operator. |
| `mini_batch_assign` | Concrete | MiniBatchAssign operator. |
| `mini_batch_key_order` | Concrete | MiniBatchKeyOrder operator. |
| `minor_sort` | Concrete | Minor Sort, Minor Sort Limit, Local Minor Sort, or Local Minor Sort Limit. |
| `push_broadcast_hash_join` | Concrete | Push Broadcast Hash Join wrapper, including outer/semi/anti-semi variants. |
| `push_broadcast_hash_join_internal_hash_join` | Concrete contextual | Hash Join inside a Push Broadcast Hash Join wrapper when it consumes a Batch Scan. |
| `random_id_assign` | Concrete | Random ID Assign operator. |
| `recursive_spool_scan` | Concrete | Recursive Spool Scan operator. |
| `recursive_union` | Concrete | Recursive Union operator. |
| `row_count` | Concrete | RowCount operator. |
| `row_to_data_block` | Concrete | RowToDataBlock operator (`RowToDataBlockAdapter` in the official docs). |
| `scalar` | Concrete fallback | Scalar-kind PlanNode that matches no concrete operator family, such as Reference, Function, Constant, or Parameter. Display-name families win first: Array Subquery and Scalar Subquery nodes are kind SCALAR but still classify as `array_subquery` and `scalar_subquery`. Scalar-kind nodes never fall back to `unknown`. |
| `scalar_subquery` | Concrete | Scalar Subquery operator. |
| `search_predicate` | Concrete | Full Text Search predicate operator reached from a `Search Predicate` child link. |
| `search_query_conversion_tvf` | Concrete | Full Text Search query-conversion TVF operator, displayed as `TVF` with metadata `name=Search Query Conversion`. |
| `scan` | Concrete | Scan, Table Scan, or Index Scan operator. |
| `semi_apply` | Concrete | Standalone Semi Apply operator. |
| `serialize_result` | Concrete | Serialize Result operator. |
| `spool_build` | Concrete | SpoolBuild operator. |
| `spool_scan` | Concrete | SpoolScan operator. |
| `stream_aggregate` | Concrete | Aggregate classified as stream aggregation from metadata or display/description text. |
| `tvf` | Concrete | Generic table-valued function operator that is not one of the specialized TVF families; `normalized_operators[].tvf_name` preserves its metadata identity. |
| `union_all` | Concrete | Union All operator. |
| `union_input` | Concrete | Union Input operator. |
| `unit_relation` | Concrete | Unit Relation operator. |
| `verify_determinism` | Concrete | Full Text Search determinism check operator displayed as `VerifyDeterminism`. |
| `unknown` | Concrete fallback | Relational PlanNode that did not match any known normalization rule. Scalar-kind PlanNodes map to `scalar` instead. Use this in strict contracts when unknown operators should fail review. |

```yaml
contracts:
- name: NoExplicitSort
  target: query/ScanSingerIDsFast
  forbid:
  - operator_family: explicit_sort
    max_count: 0
```

## Predefined Contracts

The v1alpha predefined set is intentionally small:

| Name | Equivalent forbidden families | Intent |
| --- | --- | --- |
| `no_explicit_sort` | `explicit_sort` | Reject both full and minor explicit sort operators. |
| `no_full_sort` | `full_sort` | Reject full `Sort` / `Sort Limit` operators while allowing minor sorts. |
| `no_minor_sort` | `minor_sort` | Reject `Minor Sort` / `Minor Sort Limit` operators. |
| `no_hash_join` | `hash_join`, `push_broadcast_hash_join` | Reject standalone hash joins and Push Broadcast Hash Join wrappers. |
| `no_standalone_hash_join` | `hash_join` | Reject only standalone hash joins. |
| `no_push_broadcast_hash_join` | `push_broadcast_hash_join` | Reject only Push Broadcast Hash Join wrappers. |
| `no_apply_join` | `apply_join`, `semi_apply`, `anti_semi_apply`, `distributed_cross_apply`, `distributed_semi_apply`, `distributed_anti_semi_apply` | Reject standalone apply-family operators and distributed apply-family wrappers. |
| `no_standalone_apply_join` | `apply_join`, `semi_apply`, `anti_semi_apply` | Reject only standalone apply-family operators. |
| `no_distributed_cross_apply` | `distributed_cross_apply` | Reject Distributed Cross/Outer Apply wrappers. |
| `no_merge_join` | `merge_join` | Reject Merge Join operators. |
| `no_hash_aggregate` | `hash_aggregate` | Reject hash aggregate operators. |
| `no_stream_aggregate` | `stream_aggregate` | Reject stream aggregate operators. |
| `no_full_scan` | metadata rule | Reject scan operators whose metadata says `Full scan: true`. |
| `no_full_scan_without_timestamp_condition` | metadata plus child-link rule | Reject full scan operators unless the scan itself or its unique Filter Scan wrapper has a `Timestamp Condition` child link. |
| `require_timestamp_condition` | child-link rule | Require at least one Scan or Filter Scan operator with a `Timestamp Condition` child link. |
| `no_blocking_operator_under_limit` | topology rule | Reject stream-blocking descendants below `Limit` or `Sort Limit`. `Minor Sort Limit` is not treated as blocking by this rule. |

The table above is the public predefined vocabulary. Conceptually, each
operator-family predefined contract expands to direct `forbid.operator_family`
rules like the following. `no_full_scan`,
`no_full_scan_without_timestamp_condition`, `require_timestamp_condition`, and
`no_blocking_operator_under_limit` are different: `no_full_scan` reads
normalized scan metadata, `no_full_scan_without_timestamp_condition` combines
scan metadata with child links, `require_timestamp_condition` reads normalized
child links, and `no_blocking_operator_under_limit` uses a topology-aware rule
because it depends on ancestor/descendant relationships, not only whole-plan
counts.

```yaml
contracts:
- name: NoExplicitSort
  target: query/Target
  forbid:
  - operator_family: explicit_sort

- name: NoFullSort
  target: query/Target
  forbid:
  - operator_family: full_sort

- name: NoMinorSort
  target: query/Target
  forbid:
  - operator_family: minor_sort

- name: NoHashJoin
  target: query/Target
  forbid:
  - operator_family: hash_join
  - operator_family: push_broadcast_hash_join

- name: NoStandaloneHashJoin
  target: query/Target
  forbid:
  - operator_family: hash_join

- name: NoPushBroadcastHashJoin
  target: query/Target
  forbid:
  - operator_family: push_broadcast_hash_join

- name: NoApplyJoin
  target: query/Target
  forbid:
  - operator_family: apply_join
  - operator_family: semi_apply
  - operator_family: anti_semi_apply
  - operator_family: distributed_cross_apply
  - operator_family: distributed_semi_apply
  - operator_family: distributed_anti_semi_apply

- name: NoStandaloneApplyJoin
  target: query/Target
  forbid:
  - operator_family: apply_join
  - operator_family: semi_apply
  - operator_family: anti_semi_apply

- name: NoDistributedCrossApply
  target: query/Target
  forbid:
  - operator_family: distributed_cross_apply

- name: NoMergeJoin
  target: query/Target
  forbid:
  - operator_family: merge_join

- name: NoHashAggregate
  target: query/Target
  forbid:
  - operator_family: hash_aggregate

- name: NoStreamAggregate
  target: query/Target
  forbid:
  - operator_family: stream_aggregate

- name: NoFullScan
  target: query/Target
  use:
  - no_full_scan

- name: NoFullScanWithoutTimestampCondition
  target: query/Target
  use:
  - no_full_scan_without_timestamp_condition

- name: RequireTimestampCondition
  target: query/Target
  use:
  - require_timestamp_condition

- name: NoBlockingOperatorUnderLimit
  target: query/Target
  use:
  - no_blocking_operator_under_limit
```

The same pass/fail intent can also be written with CEL over
`operator_family_counts`. These CEL examples are useful when composing a custom
condition, but they are not byte-for-byte equivalent to predefined/direct
`forbid` results: CEL rules do not emit `matched_operator_indexes`,
predefined `source` / `predefined` fields, built-in remediation, or the special
aggregate/join `classification_unknown` failure used by aggregate- and
join-family `forbid` rules.

CEL contracts are evaluated literally. They do not automatically apply the
`classification_unknown` safeguards used by predefined and direct `forbid`
rules. If a CEL contract forbids a specific join or aggregate family and needs
the same conservative behavior, also check `operator_family_counts["join"]` or
`operator_family_counts["aggregate"]`, or use predefined/direct `forbid` rules.
When a CEL rule fails, the report uses `failure_kind: violation` and does not
emit `diagnostic_id`; `classification_unknown` is reserved for
predefined/direct `forbid_operator_family` rules.

```yaml
contracts:
- name: NoExplicitSortCEL
  target: query/Target
  cel: operator_family_counts["explicit_sort"] == 0

- name: NoFullSortCEL
  target: query/Target
  cel: operator_family_counts["full_sort"] == 0

- name: NoMinorSortCEL
  target: query/Target
  cel: operator_family_counts["minor_sort"] == 0

- name: NoHashJoinCEL
  target: query/Target
  cel: |
    operator_family_counts["hash_join"] == 0 &&
    operator_family_counts["push_broadcast_hash_join"] == 0

- name: NoStandaloneHashJoinCEL
  target: query/Target
  cel: operator_family_counts["hash_join"] == 0

- name: NoPushBroadcastHashJoinCEL
  target: query/Target
  cel: operator_family_counts["push_broadcast_hash_join"] == 0

- name: NoApplyJoinCEL
  target: query/Target
  cel: |
    operator_family_counts["apply_join"] == 0 &&
    operator_family_counts["semi_apply"] == 0 &&
    operator_family_counts["anti_semi_apply"] == 0 &&
    operator_family_counts["distributed_cross_apply"] == 0 &&
    operator_family_counts["distributed_semi_apply"] == 0 &&
    operator_family_counts["distributed_anti_semi_apply"] == 0

- name: NoStandaloneApplyJoinCEL
  target: query/Target
  cel: |
    operator_family_counts["apply_join"] == 0 &&
    operator_family_counts["semi_apply"] == 0 &&
    operator_family_counts["anti_semi_apply"] == 0

- name: NoDistributedCrossApplyCEL
  target: query/Target
  cel: operator_family_counts["distributed_cross_apply"] == 0

- name: NoMergeJoinCEL
  target: query/Target
  cel: operator_family_counts["merge_join"] == 0

- name: NoHashAggregateCEL
  target: query/Target
  cel: operator_family_counts["hash_aggregate"] == 0

- name: NoStreamAggregateCEL
  target: query/Target
  cel: operator_family_counts["stream_aggregate"] == 0

- name: NoFullScanCEL
  target: query/Target
  cel: operators.all(o, !((o.family == "scan" || o.family == "filter_scan") && o.full_scan))

- name: NoFullScanWithoutTimestampConditionCEL
  target: query/Target
  cel: |
    operators.all(o,
      !((o.family == "scan" || o.family == "filter_scan") && o.full_scan) ||
      operator_edges.exists(e,
        e.type == "Timestamp Condition" &&
        (e.parent_index == o.index ||
         operators.exists(f,
           f.family == "filter_scan" &&
           e.parent_index == f.index &&
           f.child_indexes.exists(i, i == o.index) &&
           operators.filter(s,
             s.family == "scan" &&
             f.child_indexes.exists(i, i == s.index)).size() == 1))))

- name: RequireTimestampConditionCEL
  target: query/Target
  cel: |
    operator_edges.exists(e,
      e.type == "Timestamp Condition" &&
      operators.exists(o,
        o.index == e.parent_index &&
        (o.family == "scan" || o.family == "filter_scan")))

- name: NoBlockingOperatorUnderLimitCEL
  target: query/Target
  cel: |
    operators.all(limit,
      !(limit.family == "limit" || limit.display_name.endsWith("Sort Limit")) ||
      operators.all(descendant,
        !limit.descendant_indexes.exists(index, index == descendant.index) ||
        descendant.family != "full_sort" &&
        descendant.family != "hash_aggregate" &&
        descendant.family != "hash_join" &&
        descendant.family != "push_broadcast_hash_join" &&
        descendant.family != "aggregate" &&
        descendant.family != "join" &&
        descendant.family != "bloom_filter_build" &&
        descendant.family != "spool_build" &&
        !(descendant.family == "stream_aggregate" &&
          descendant.scalar_aggregate)))
```

`no_hash_join` does not count the internal implementation Hash Join reached
through a non-branching relational path from the Push Broadcast `Map` child and
consuming a pushed batch scan; that node is reported separately as
`push_broadcast_hash_join_internal_hash_join`.

`no_apply_join` similarly ignores internal apply implementation nodes under
distributed wrappers, which are reported separately as
`distributed_cross_apply_internal_apply` or
`distributed_semi_apply_internal_apply` /
`distributed_anti_semi_apply_internal_apply`.

`Push Broadcast Hash Join Semi Apply` and `Push Broadcast Hash Join Anti Semi
Apply` are normalized as the `push_broadcast_hash_join` wrapper family. They
are therefore rejected by `no_hash_join` or `no_push_broadcast_hash_join`, not
by `no_apply_join`.

Join-specific contracts fail conservatively when the plan contains generic
fallback `join` nodes. In that case the evaluator cannot prove the node is not
the specific join family being forbidden, so it emits
`failure_kind: classification_unknown` with
`diagnostic_id: plan.join_classification_unknown` and the ambiguous join node
indexes in `matched_operator_indexes`. If a contract intentionally wants to
reject only fallback join nodes, use direct `forbid.operator_family: join`.

There are no dedicated `no_distributed_semi_apply` or
`no_distributed_anti_semi_apply` predefined contracts in v1alpha. Use direct
`forbid.operator_family` rules for those narrower policies:

```yaml
contracts:
- name: NoDistributedSemiApplyOnly
  target: query/Foo
  forbid:
  - operator_family: distributed_semi_apply
  - operator_family: distributed_anti_semi_apply
```

Each expanded predefined rule result records its origin in the report. For
example, `use: [no_hash_join]` expands into `forbid_operator_family` results
with `source: use/no_hash_join` and `predefined: no_hash_join`. Direct
`forbid` entries use source strings such as `forbid[0]`, where `0` is the
0-based YAML order index in that contract's original `forbid` array.

When `source` has the form `use/<name>`, `predefined` is present and equals
`<name>`. That equality is a runtime invariant tested by the implementation;
the schema restricts the value domains. When `source` is `forbid[n]` or `cel`,
`predefined` is absent.
The plan-report schema also enforces the rule/source kind coupling:
`rule: cel` requires `source: cel`, while `rule: forbid_operator_family`
requires `source: use/<operator-family-predefined-name>` or
`source: forbid[n]`, and `rule: forbid_blocking_operator_under_limit` requires
`source: use/no_blocking_operator_under_limit`. `rule: forbid_full_scan`
requires `source: use/no_full_scan`.
`rule: forbid_full_scan_without_timestamp_condition` requires
`source: use/no_full_scan_without_timestamp_condition`.
`rule: require_timestamp_condition` requires
`source: use/require_timestamp_condition`.
Direct `forbid` entries must not repeat the same `operator_family` within one
contract. Runtime validation rejects duplicates with
`plan_contract.duplicate_forbid_operator_family` rather than merging ambiguous
rules.
Contract names must also be unique within one contract file; duplicate names
are rejected with `plan_contract.duplicate_contract_name`.

For `forbid_operator_family`, `forbid_full_scan`,
`forbid_full_scan_without_timestamp_condition`,
`require_timestamp_condition`, and `forbid_blocking_operator_under_limit`
rules, `matched_operator_indexes` is always present: it is `[]` when
`observed_count == 0`, otherwise it contains every matching
`normalized_operators[].index` in ascending order. CEL rules do not emit
`matched_operator_indexes` in v1alpha.

For concrete families, matching means `operator.family == operator_family`.
For derived umbrella families, `matched_operator_indexes` contains indexes of
the concrete operators that contribute to the derived count. For
`explicit_sort`, that means `full_sort` and `minor_sort` operator indexes.
For `blocking_operator`, that means stream-blocking concrete operator indexes.

For `forbid_blocking_operator_under_limit` rules,
`matched_operator_indexes` contains blocking descendant operator indexes, not
the `Limit` or `Sort Limit` ancestor indexes. This is useful for queries where
a limiting operator is expected to stream early rows but a descendant full sort,
hash aggregate, scalar Stream Aggregate, hash join, BloomFilterBuild, or
SpoolBuild can force upstream materialization first.

For `forbid_full_scan` rules, `matched_operator_indexes` contains scan
operators whose normalized metadata has `full_scan: true`. This rule is a
PLAN-level early warning only: it does not prove how many rows are scanned, and
a non-full scan can still read too many rows if important predicates remain as
residual conditions.

For `forbid_full_scan_without_timestamp_condition` rules,
`matched_operator_indexes` contains full-scan operator indexes that are not
associated with a `Timestamp Condition` child link. Captured shapes can put the
link on the Scan itself or on a Filter Scan wrapper while `full_scan` lives on
its unique Scan child. This is the preferred
broad OLTP guardrail when recent-data commit timestamp reads are allowed to
rely on storage-level timestamp pruning. An ambiguous wrapper with multiple
direct Scan children is not accepted as evidence for any of them.

For `require_timestamp_condition` rules, `matched_operator_indexes` contains
the Scan or Filter Scan parent indexes that own a `Timestamp Condition` child
link. Same-named edges on unrelated operators do not satisfy the rule. This
rule is for recent-data commit timestamp reads where storage-level timestamp
pruning is expected. It intentionally does not require the absence of
`full_scan: true`: current Spanner plans can still report a full table scan
while a `Timestamp Condition` reduces I/O below the scan operator.

The plan-contract and plan-report `operator_family` schema enums are generated
from the same normalizer registry used by `plan-report`; the two schema enums
are expected to match exactly.
The plan-report schema additionally exposes `concrete_operator_family` for
fields that cannot contain derived umbrella families, namely
`normalized_operators[].family` and `operator_families[]`.

## Unknown Classification

`unknown` is reserved for relational plan nodes that the normalizer cannot
classify into a known operator family. Scalar-kind plan nodes first get the
same display-name classification as relational nodes, so subquery operators
such as Array Subquery and Scalar Subquery keep their concrete families;
expression nodes such as Reference, Function, Constant, and Parameter that
match no concrete family classify as `scalar` and never as `unknown`.
Unknown operators appear in `operator_families`,
`operator_family_counts`, and `normalized_operators` like any other family, so
direct `forbid` contracts can target `operator_family: unknown` when a strict
"no unclassified operator" policy is useful.

Predefined contracts do not fail merely because an unrelated `unknown` family
is present. They fail on unknown classification only when the specific rule
depends on that classification. The same protection applies to direct
`forbid.operator_family: hash_aggregate` and
`forbid.operator_family: stream_aggregate` rules: aggregate-family contracts
fail with `failure_kind: classification_unknown` and
`diagnostic_id: plan.aggregate_classification_unknown` when an `Aggregate` node
has no decisive `iterator_type` metadata. In that case
`matched_operator_indexes` contains the ambiguous `Aggregate` node indexes.
Join-specific predefined and direct contracts use the same conservative
classification-unknown policy for fallback `join` nodes and report
`diagnostic_id: plan.join_classification_unknown`.

Strict CI can reject unknown operators with a direct `forbid` rule:

```yaml
contracts:
- name: NoUnknownOperators
  target: query/ImportantQuery
  forbid:
  - operator_family: unknown
    max_count: 0
```

## Plan-Shape Pitfalls For Contract Authors

These optimizer behaviors, verified on Spanner Omni 2026.r1-beta, change what
a contract actually asserts. Details and reproductions live in
[`research/spanner-query-gen/PLAN_REPORT_OPERATOR_COVERAGE_2026-06-12.md`](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/spanner-query-gen/PLAN_REPORT_OPERATOR_COVERAGE_2026-06-12.md).

- **Join elimination can make join-family contracts vacuous.** An INNER JOIN
  backed by declared referential integrity (interleaving, an enforced
  `FOREIGN KEY`, or a `NOT ENFORCED` foreign key) is removed entirely when
  only the join key is referenced from the joined side, and a `JOIN_METHOD`
  hint on an eliminated join is silently ignored. In particular, a contract
  that only forbids a join family can pass vacuously because the join
  disappeared, not because the intended alternative join method was selected.
  Prefer contracts about the shape that should exist (scans, seeks, sort
  absence) over assumptions about hint effects.
- **Unhinted aggregate methods follow available index orderings.** Without a
  `GROUP@{GROUP_METHOD=...}` hint, the same query plans as a hash aggregate
  with no index on the grouping key and as a stream aggregate once such an
  index exists. A `hash_aggregate` / `stream_aggregate` contract on an
  unhinted query will break when index design evolves; pin the hint when the
  aggregate family matters.
- **`no_full_scan` does not catch "reads the whole index through a seek".**
  A range predicate covering all key values (for example a shard column
  filtered with `BETWEEN 0 AND 9` when shards span 0-9) produces a Seek
  Condition and no `Full scan: true` metadata while still reading
  everything. In the sharded timestamp pattern the wasteful shape is caught
  by `no_explicit_sort` (the global `Sort Limit`) rather than
  `no_full_scan`; per-shard equality probes are the fix on the query side.
- **ANN vector root scans carry `Full scan: true`.** An efficient ANN plan can
  scan the vector index's root centroid table before probing selected leaves.
  The predefined `no_full_scan` contract is deliberately faithful to that raw
  metadata and therefore matches `vector_index_root_scan`. If the policy is
  intended to forbid full base-row access rather than every raw full-scan bit,
  use CEL to exclude that scan type and keep a separate assertion that the ANN
  plan contains both `vector_index_root_scan` and `vector_index_leaf_scan`.
- **A Seek Condition is a plan-representation fact, not a runtime
  guarantee.** Range extraction happens at runtime, and fragmented
  multi-range seeks can be processed like residual filtering. Contracts on
  seekability and rendered `seekable_key_size: k/N` annotations assert plan
  structure; they do not estimate rows scanned, I/O, or latency. Performance
  claims still need PROFILE evidence, which is out of scope for plan contracts
  by design.

## Status Invariants

`plan-report` validates these invariants before writing an artifact. A
violation is treated as a generator bug rather than a consumer responsibility.

- Top-level `status` reports whether a plan-report artifact was produced. It
  does not mean every query target was successfully planned.
- Use `target_summary.planned`, `target_summary.errors`,
  `target_summary.skipped`, and `queries[].status` for target-level success.
- `target_summary.included_count == target_summary.planned +
  target_summary.errors + target_summary.skipped`.
- `target_summary.excluded` is always present. It is `[]` when no target was
  excluded from the report target set. Skipped targets are included in
  `queries[]`, counted in `target_summary.skipped`, and not duplicated in
  `target_summary.excluded`.
- `queries[].status: ok` means plan fields such as `operator_tree_sha256`,
  `operator_family_counts`, `normalized_operators`, `operator_edges`, and
  `plan` are valid. `operator_edges` is always present for `ok` targets and is
  `[]` when the normalized edge list is empty.
- For each `queries[].status: ok` target, `normalized_operators[].index` is
  unique; every `operator_edges[].parent_index`,
  `operator_edges[].child_index`, `operators[].child_indexes[]`, and
  `operators[].descendant_indexes[]` entry refers to an existing
  `normalized_operators[].index`; every
  `operators[].subtree_family_counts` matches that operator's normalized
  subtree; and `queries[].operator_family_counts` matches the whole normalized
  operator list.
- `queries[].status: error | skipped` means only partial input/error fields are
  reliable. Target identity and `error` are reliable; for `skipped`, `error` is
  a skip message rather than necessarily a failure. `sql`, `sql_sha256`,
  `ddl_sha256`, and `proto_descriptor_sha256` are reliable only when present.
  Plan normalization fields such as
  `operator_tree_sha256`, `operator_families`, `operator_family_counts`,
  `normalized_operators`, `operator_edges`, `plan`, and
  `classification_warnings` are absent and must not be interpreted as successful
  plan evidence.
- A contract evaluation is `pass` iff every rule result is `pass`.
- A contract evaluation is `fail` iff at least one rule result is `fail`.
- A contract evaluation is `not_evaluated` when the target is missing or could
  not be analyzed, and then it has no `results`.
- `contract_summary.status` is `pass` iff every evaluation is `pass`.
- `contract_summary.status` is `fail` if any evaluation is `fail` or
  `not_evaluated`.
- `contract_summary.contracts == len(contract_evaluations)`.
- `contract_summary.passed == count(contract_evaluations[].status == pass)`.
- `contract_summary.failed == count(contract_evaluations[].status == fail)`.
- `contract_summary.not_evaluated == count(contract_evaluations[].status == not_evaluated)`.
- `contract_summary.environment_warnings` is always present. It is `[]` when
  no warning applies.
- Top-level `warnings` is also always present. It is `[]` when the artifact has
  no general production warnings.
- Top-level `warnings` records artifact-wide production and completeness
  warnings. `contract_summary.environment_warnings` records warnings that
  affect contract interpretation under the selected backend, optimizer, and
  contract mode.
- `contract_rule_result.matched_operator_indexes`, when present, refers only to
  indexes in the target's `normalized_operators`.

`target_summary.excluded[].reason` uses the same namespaced style as diagnostic
IDs. Current v1alpha plan-report keeps unavailable configured targets in
`queries[]` as `status: skipped`; therefore `excluded` is normally `[]`.
Reserved examples for future target-set pruning include:

- `target.filtered_by_selector`
- `target.non_spanner_catalog`
- `target.missing_catalog`
- `target.external_dataset`

An abridged no-target excerpt has no query entries and no contract evaluation:

```yaml
status: no_targets
warnings: []
target_summary:
  included_count: 0
  planned: 0
  errors: 0
  skipped: 0
  excluded: []
queries: []
contract_evaluation_mode: none
```

If `--contracts` is supplied and a contract targets a missing, error, or
skipped target, top-level artifact production can still be `ok` or
`no_targets`; the contract entry itself is `status: not_evaluated` and
`contract_summary.status` is `fail`.

## Minimal Report Outcomes

The following snippets are contract-related excerpts from a full
`plan-report` artifact. They omit unrelated top-level report fields, but each
`contract_evaluations` entry includes the fields required by the plan-report
schema for the shown status.

Pass example:

```yaml
contract_evaluation_mode: check
contract_summary:
  status: pass
  contracts: 1
  passed: 1
  failed: 0
  not_evaluated: 0
  environment_warnings: []
contract_evaluations:
- name: NoExplicitSort
  query: ScanSingerIDsFast
  target_id: query/ScanSingerIDsFast
  scope: query
  status: pass
  stability:
    tier: normalized_operator
    reasons:
    - contract uses the normalized plan-report view
    check_recommended: true
    replayable_from_report: true
  results:
  - rule: forbid_operator_family
    source: use/no_explicit_sort
    predefined: no_explicit_sort
    operator_family: explicit_sort
    status: pass
    observed_count: 0
    max_count: 0
    matched_operator_indexes: []
```

`report_only` fail example. The report records `status: fail`, but the process
exit code remains 0 because `--check` was not requested:

```yaml
contract_evaluation_mode: report_only
contract_summary:
  status: fail
  contracts: 1
  passed: 0
  failed: 1
  not_evaluated: 0
  environment_warnings: []
contract_evaluations:
- name: NoHashJoin
  query: ListAlbums
  target_id: query/ListAlbums
  scope: query
  status: fail
  stability:
    tier: normalized_operator
    reasons:
    - contract uses the normalized plan-report view
    check_recommended: true
    replayable_from_report: true
  results:
  - rule: forbid_operator_family
    source: use/no_hash_join
    predefined: no_hash_join
    operator_family: hash_join
    status: fail
    failure_kind: violation
    observed_count: 1
    max_count: 0
    matched_operator_indexes:
    - 3
```

Unavailable target example:

```yaml
contract_evaluation_mode: check
contract_summary:
  status: fail
  contracts: 1
  passed: 0
  failed: 0
  not_evaluated: 1
  environment_warnings: []
contract_evaluations:
- name: MissingTarget
  target_id: query/MissingTarget
  status: not_evaluated
  reason: target_not_found
  stability:
    tier: normalized_operator
    reasons:
    - contract uses the normalized plan-report view
    check_recommended: true
    replayable_from_report: true
```

## Logical access paths and predicates

`access_paths[]` joins a Scan with its unique direct Filter Scan wrapper. Its
condition roots belong to those two nodes; predicates from another scan, a join
or an arbitrary ancestor are not silently assigned to it. Ambiguous or unpaired
ancestor filters make `conditions_complete` false. Check that flag before making
an absence claim about residual conditions.

Each path includes scan/filter indexes, the case-preserving `scan_target`,
`scan_type`, `scan_target_kind`, `base_table`, and `full_scan`. The catalog adds
`key_columns`, `declared_key_count`, stored columns and null-filtered facts for
tables and regular secondary indexes. The legacy key-count field also accepts
observed regular-index keys. Supplemental fields `catalog_index_name`,
`index_origin`, `managed` and `inferred_constraint_selectors` distinguish physical
metadata from DDL declarations and inferred FK associations. The same reconciled
index catalog feeds mutation accounting. Generated index names come from metadata.
For composite foreign keys, the referenced primary key or observed unique
managed index determines the column order. The analyzer maps that order to
the child through the declared column pairs. A selector requires an
unambiguous match on the complete key, uniqueness and NULL filtering.
Ambiguous target aliases keep unknown facts. Missing facts are empty or null.

The JSON and YAML report fields `effective_key_columns` and
`effective_key_count` describe the scan key derived from the schema. For a
regular secondary index with a known base primary key, they include primary-key
columns absent from the index key, in primary-key order. For a base table they describe its primary key. An unresolved target or
missing key metadata results in an empty list and a null count. Managed indexes
also leave these effective fields unknown. CEL continues to use the shared
normalized fields, including `key_columns` and `declared_key_count`.

`has_seek_condition`, `has_residual_condition`, `has_timestamp_condition` and
`has_search_condition` come from typed child links. Their corresponding
`*_conditions` entries retain each condition root's index, verbatim backend
`expression`, and proven scan-local `columns`. `seek_columns` and
`residual_columns` combine that column evidence. References are resolved through
the owning scan's bindings, so a foreign join variable or a string literal is
not guessed to be a local column. Empty column evidence does not prove that a
predicate has no columns when a binding is unavailable.

In CEL, `p.seek_key_predicates` splits structurally verified top-level `AND` conjunctions of scan-owned `Seek Condition` roots ordered by zero-based `key_position` over `key_columns`, with non-key or unresolved conjuncts ordered last (`key_position: null`). Predicate kinds distinguish `equality` (`=` and `IS_NOT_DISTINCT_FROM`), `range`, `in_list`, `prefix`, `null_point` (`ISNULL`), `not_null` (`ISNOTNULL` / `IS NOT NULL`), `exclusion` (a scan column compared with `!=`, which the backend also uses to render `<>`), reference-free parameter or constant `guard` checks, `outer_guard` checks, and `unknown` conjuncts. An `outer_guard` references no column of the scan, and each of its references has exactly one producer that feeds the scan from the input side of an enclosing apply or of the operator that evaluates a correlated subquery. A missing, renamed, or duplicated producer, or one that is not on the input side, leaves the conjunct `unknown`.

`p.leading_equality_prefix` counts consecutive declared keys starting at position zero constrained by `equality`; for an index on `(Region, RecordedAt)`, `Region = @region AND RecordedAt >= @start` yields `1`, while reversing equality and range yields `0`. `guard` and `outer_guard` checks neither extend nor end the equality prefix, and `null_point` and `exclusion` do not count as equality. Incomplete scan conditions, unavailable key metadata, or any `unknown` conjunct leave `p.leading_equality_prefix` `null`.

Both `Search Predicate` and `Search Condition` child links populate `has_search_condition` and `search_conditions`. A larger prefix or key width describes structural `PLAN` predicate placement only and does not by itself guarantee fewer rows read or lower latency.

In JSON and YAML reports, base-table scans can carry report-only lineage and
relationship diagnostics (none are exposed to CEL contracts). When a full
primary-key equality lookup on a base table uses a single same-table
secondary-index scan that supplies at least one primary-key equality operand,
the base scan accounts for every primary-key operand before recording
`physical_source_index_scan`. Each operand must trace to the same index
through pass-through and batch slots, or be a literal or parameter that the
index itself uses in the same equality on that key. The field describes the
physical scan independently of SQL join intent or logical table occurrence counts. A same-table lookup in a derived table or subquery can receive
`index_back_join_candidate` and `source_index_scan` when the table is
referenced once across the statement. Repeated references in an unambiguous
single SELECT block can report `self_join_input`.

`logical_table_reference_count` counts visible SQL references to the table
across the statement. A scalar subquery, a `STRUCT IN` semi-join, and sibling
`UNION` branches can all reference a table twice. With references in different
blocks, the report leaves `relationship_hint` and `source_index_scan` unset
and retains `physical_source_index_scan` where lineage is proven.

Scan-relationship analysis resolves declared base tables in the target's DDL
catalog alongside scans in the plan. Join elimination can remove a declared
table's scan while preserving logical annotations on the remaining scans.
For example, on Omni 2026.r4-lts.3 with optimizer version 9, an enforced
foreign key with a non-null child key let the optimizer remove the parent
join from a child self-join. The remaining child scan still reports
`logical_table_reference_count: 2` and `self_join_input`.
[Join-elimination fixtures](../internal/querycli/plan_report_join_elimination_test.go)

### Table references in CTEs, pipe queries, and DML

CTE names resolve in their lexical scope. A declared table receives
`logical_table_reference_count` when each syntactic reference to it has one
route from the statement through the CTE use chain. A table referenced in an
unused or reused definition has no count or single-reference candidate. A direct
self-join within one textual block can still report `self_join_input`. Another
table with a clear reference count can keep its own annotation. The count
describes SQL references. Actual scan executions depend on the plan and data.

Logical attribution covers `FROM`-first and `SELECT`-based pipe queries with
parsed `SELECT`, `WHERE`, `AS`, `SET` and `LIMIT` operators. An `UPDATE` or
`DELETE` target counts as one reference along with any references in its
subqueries. For example, an update whose target also occurs once in a subquery
has a count of two. Physical lookup provenance can still be available.

Views, TVFs, `GRAPH_TABLE`, ambiguous table paths, nested DML, `INSERT`,
and unsupported pipe operators leave logical attribution unavailable.
The current parser also leaves `WITH RECURSIVE` unavailable. The report can still emit
`physical_source_index_scan` wherever the plan proves the relationship.
[GoogleSQL pipe syntax](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/pipe-syntax)

The top-level warning `foreign-key-join-not-scanned` uses these counts. It
requires a query with one reference to the parent, a join with qualified
`ON` equalities that equal the foreign key's column pairs in any order, a
child scan for every child reference, and no scan of the parent. An outer join
must preserve the child: `LEFT JOIN` with the child on the left, or
`RIGHT JOIN` with the child on the right. The check sees only the SQL and the
scans. It can therefore also fire on such an outer join when the parent key is
unique and its columns are unused, where no foreign key is needed to drop the
parent. It is withheld if the plan omits the child scan too, for example if an
orphan check on `NOT NULL` columns becomes an empty result. It is also withheld
if any scan target is unresolved, since an unnamed backing index could read the
parent. Each distinct set of column pairs gives one warning, which names every
constraint on those pairs. The check does not cover `USING`, `WHERE` joins,
`IN` or `EXISTS` subqueries, extra `ON` terms, self-references, or DML. It
does not change contract results or the exit status.

When tracing through an inner `Cross Apply` or `Distributed Cross Apply`, an
undeclared slot passes through unchanged, and a `Batch` or `Map` output must
rename one bare slot. The trace enters only the input or `Map` side that
contains the slot's single producer along a single-parent relational chain.
`Local Sort Limit` and `Local Hash`/`Stream Aggregate` wrappers are allowed only
in the upward walk finding the Apply that owns the `Map` branch. Output-slot
tracing still stops at those wrappers. This covers chained apply joins in which
the secondary-index scan follows an unrelated scan under the same `Create Batch`
as well as `Local Sort Limit` and `Local Hash Aggregate` `Map` shapes. All-invariant
lookups (no primary-key operand supplied by the index scan), multiple or
unreachable producers, computed outputs, and other apply operators leave
`physical_source_index_scan` unset.

Full and summary JSON and YAML reports include an optional
`unresolved_references` list on each scan condition. This lexically sorted,
deduplicated list records typed backend `Reference` symbols that lack a
recognized column binding on the owning scan. Parameters and literals never
appear in this list.

Each condition can also include an optional `reference_candidates` array,
sorted by `reference`. Each candidate name also appears in
`unresolved_references`. An entry appears when stripping a single leading `$`
from the `Reference` symbol matches a unique exact `ChildLink` variable name
across the plan with an existing scalar child node. Lookup preserves exact
case, punctuation, and suffixes, and the entry retains the original
`reference` string.

Each candidate records `operator` and raw `PlanNode` indices in
`operator_index` and `child_index`. Entries also include optional `link_type`
from that output link's own raw type and optional `scan_target` from the
candidate operator's metadata, which preserves target context in summary
reports that omit the operator tree.

Missing matches, duplicate bindings on distinct links, absent or non-scalar
child nodes, and conflicting expression-local subquery mappings omit the
candidate entry and leave the symbol in `unresolved_references`. The candidate
lookup also skips references inside nested scalar or array subqueries. A
whole-structure reference requires its own named output link.

In a hash join, a Probe-side residual condition can report `K` in `columns`
and `"$existence_filter"` in `unresolved_references` alongside a candidate
naming the Build-side `BloomFilterBuild` operator. The join connects
`BloomFilterBuild` through a `Build` link, and `BloomFilterBuild`'s own output
link carries no `link_type`. The captured plan produces the following entry.

```yaml
reference_candidates:
  - reference: "$existence_filter"
    operator_index: 2
    operator: BloomFilterBuild
    child_index: 9
```

An entry identifies a named output link in the captured plan. Establishing
table-column lineage or runtime evaluation order requires following the value
through its operators. `reference_candidates` is report-only and leaves
confirmed scan-local columns, CEL contract inputs, and the raw plan unchanged.

`seek_columns`, `residual_columns`, and each condition's `columns` are
duplicate-free sets serialized in lexicographic order. `key_columns` preserves
the catalog's declared key order. For a key `(Shard, CreatedAt)`, seek evidence
for both columns is `[CreatedAt, Shard]`; comparing those two lists for equality
is incorrect. Use `"Shard" in p.seek_columns`, or test
`p.key_columns[0] in p.seek_columns && p.key_columns[1] in p.seek_columns`
after checking the key count, to verify membership for a declared prefix.
Membership establishes the participating columns; it does not by itself prove
range bounds, scan direction, or their runtime selectivity.

`seekable_key_size` preserves raw metadata. `range_seekable_key_size` is a
positive integer or null. In particular, zero never means "no seek": an equality
prefix with a later key left residual can also report zero. Use typed condition
signals and column evidence to prove that the required predicates participate.
The reported size can differ from the number of proven scan-local columns.
For example, both batched and unbatched Apply plans on the key
`(Shard, Owner, Id)` reported size `3` with `[Owner, Shard]` in
`seek_columns`. The inner `$Owner_1` reference supplied `Owner`. A separate
comparison with `$batched_Owner` in the batched plan used the outer input
and supplied no additional scan-local column. Inspect the condition
expression and its bindings when a column appears to be missing.
A `Split Range` remains under its distribution operator in the rendered
plan and appears as a typed `operator_edges` entry in a full JSON or YAML
report. It can coexist with `full_scan: true` on a child scan.
Backend expression spellings remain optimizer/version sensitive; prefer column
and topology checks over whole-expression text equality when possible.

For example, these two paths can coexist in one plan:

```yaml
version: v1alpha-plan-contracts
contracts:
- name: ScopedSeekAndFullScan
  target: query/LatestEvents
  cel: |
    access_paths.exists(p,
      p.scan_target == "Events" && p.conditions_complete &&
      p.has_seek_condition && "Shard" in p.seek_columns &&
      "CreatedAt" in p.seek_columns) &&
    access_paths.exists(p,
      p.scan_target == "Surrogates" && p.conditions_complete &&
      p.full_scan && !p.has_seek_condition)
- name: LaterKeyRemainsResidual
  target: query/EventsByShardAndId
  cel: |
    access_paths.exists(p,
      p.scan_target == "Events" && p.conditions_complete &&
      "Shard" in p.seek_columns && "Id" in p.residual_columns)
```

To reject residuals on one reviewed scan, require a matching complete path and
`!p.has_residual_condition` in that same `exists` clause. This only describes
scan-owned residual links; it does not assert that the entire query has no
separate Filter operator. A whole-query `no_full_scan` contract is unsuitable
when a different, intentionally small table is fully scanned.

The access-path compatibility marker is
`normalization.access_paths_version: v1alpha.4`. Operator and child-edge
`expression` fields also preserve the backend short descriptions. Expressions
participate in `operator_tree_sha256`, whose input revision is now `v1alpha.4`.
ANN root/leaf components retain their backend scan kinds; logical ANN coalescing
and search/vector catalog enrichment remain follow-up work. A centroid scan's
full-scan flag must not be interpreted as a full scan of application base rows.

`--annotate seekability` formats positive range-key metadata as `k/N` on a
private copy of the plan. `k` is the backend's reported seekable width and `N`
is the schema-derived effective key width, including implicit primary-key
columns on regular secondary indexes. `k/N` compares widths and does not
guarantee a constrained key prefix. Even `k == N` can appear in a skip scan
that leaves a leading key column unconstrained. Check `seek_columns` and each
condition's columns to confirm which scan-local columns participate.

Raw plan metadata, CEL inputs, and digests keep their original values. Zero
values, unknown effective key widths, and `k` values greater than `N` keep
their raw metadata strings, and absent metadata stays absent.

The annotation uses the pinned stock renderer and needs no external workspace
replacement.

### Tracing sort keys and struct fields

In full JSON and YAML reports, `queries[].reference_origins` links a scalar `reference_index` to the `consumer_index` that reads it and the `operator_index` that provides evidence. Markdown renders these diagnostics below the plan.

- For `descending_key` and `ascending_key`, an exact name match wins. In observed ordering positions, ` (DESC)` and ` (ASC NULLS FIRST)` can qualify a unique output on the input branch. Only a direct reference chain identifies the scan column.
- `struct_fields` groups a whole value such as `$v1` with `v1.Pid` and `v1.N` on a single Compute Struct. Output scalar indices stay distinct even when names repeat (`duplicate_name`).
- For `field_access`, read `field_path` outward from the base. A field named `S.Pid1` is one step, while accessing `S` then `Pid1` is two steps. Zero-based `ordinal` appears only when Field metadata supplies the index. Use `source` for a unique constructor output and `candidates` for repeated names. Because two SQL offsets can produce identical public plans, keep both the expression and input type to tell them apart.
- A CTE read can rename a value. Follow `spool.reference_index` to the SpoolBuild input for the matching SpoolScan slot, where the number identifies a projected value, and follow `spool_projection` across another materialization. `spool_struct_fields` names the constructor when all valid one-to-one assignments agree, and `spool_slot_context` lists remaining candidate operators on a tie.
- `input_reference` identifies an Array Unnest input when an enclosing Create Batch reuses its name. A Split Range can still list both operators under `ambiguous_name_context`. The remaining context kinds (`batch_order_context`, `empty_struct_context`, and `change_stream_context`) identify a nearby operator only.

When Field reads a Function result, `queries[].computed_fields` groups input references by argument. An IF condition can affect the result without supplying its value. Summary and contract reports omit both diagnostics, leaving `reference_candidates`, `unresolved_references`, `seek_columns`, CEL inputs, and plan digests unchanged.

## Partial reports

Static per-query analysis errors, catalog/DDL setup failures, parameter encoding
errors and backend PLAN errors are retained as `status: error` for their targets.
Other eligible targets continue. A failed catalog startup is cached once for
that batch, so dependent targets do not repeatedly create databases. Error and
skipped targets have no successful normalization payload. Malformed config or
contracts and invalid global runtime selection still fail before collection.

Generation remains strict. `explain-plan` retains partial inspection results,
and `plan-report` uses the same resolver per target with the required catalog
dependency closure, so an unrelated missing DDL file cannot discard a valid
query. Reporting errors does not make a target satisfy its contracts: `--check`
continues to fail for an unavailable contracted PLAN target. A CEL expression
using only `mutation_counts` can evaluate the independently available conditional
accounting of a skipped Mutation-only target; mixing operator inputs into that
expression keeps the missing-PLAN failure.

## CEL Inputs

CEL contracts are useful for query-specific checks that are too narrow or too
experimental for predefined names. Prefer normalized inputs for CI. Raw plan
inputs remain available for exploratory checks, but are marked with
`stability.tier: raw_query_plan` and `check_recommended: false`.

Current CEL variables:

- `backend`
- `query`
- `operators`
- `operator_edges`
- `access_paths`
- `mutation_counts`
- `operator_families`
- `operator_family_counts`
- `optimizer`
- `raw_plan`
- `raw_nodes`

Evaluator revision `v3` adds `mutation_counts`, keyed by `mutation` and `dml`.
Each entry exposes `effective.lower`, nullable `effective.upper`,
`effective.overflow`, `effective_basis` and `disagreements`. Integer bounds retain
INT64 precision. Unknown upper bounds are null; an observed zero is a distinct
point. For example, a bounded conditional check is:

```cel
mutation_counts.mutation.effective.upper != null &&
mutation_counts.mutation.effective.upper <= 80000 &&
mutation_counts.mutation.disagreements.size() == 0
```

This checks the described successful scenario and supplied facts. It does not
prove future affected-row counts, commit-byte limits, or server quota enforcement.
A same-execution observation narrows only that execution. Failed or unavailable
measurements cannot become zero, and out-of-interval observations remain visible
without replacing the model. The report's SQL PLAN status remains independent.

`raw_plan` is the in-memory `spannerpb.QueryPlan` supplied to the evaluator;
`raw_nodes` is `raw_plan.plan_nodes`. These are evaluator inputs, not
serialized report fields. A CEL contract that reads either variable is marked
`stability.tier: raw_query_plan`, `check_recommended: false`, and
`replayable_from_report: false`, because it cannot be replayed from the
YAML/JSON report alone unless the evaluator is also supplied with the original
raw QueryPlan.

`operator_family_counts` is a complete map over every plan-report
`operator_family` enum value, including derived umbrella families such as
`explicit_sort`. Families absent from the plan are represented as `0`, never as
a missing map key. `operator_families` remains the compact list of concrete
families that were actually observed in `normalized_operators[].family`.

Each `operators[]` entry includes stable topology fields:
`child_indexes`, `descendant_indexes`, and `subtree_family_counts`.
`subtree_family_counts` is also a complete map over every `operator_family`
enum value, so CEL may use direct indexing such as
`o.subtree_family_counts["scan"]`.

CEL evaluation is performed against the tool's normalized CEL input, not by
running CEL directly over the serialized report YAML/JSON. Optional string
fields in both `operators[]` and `operator_edges[]` default to `""` in CEL;
optional boolean fields default to `false`. External evaluators that replay CEL
from the report must apply the same defaults. The report records this contract
under `normalization.cel_input_defaults`.
Stability classification for CEL expressions is based on parsed CEL identifiers
and select fields; mentioning `raw_nodes`, `execution_stats`, or a metadata
field inside a string literal does not by itself change the stability tier.

For `operators[]`, optional string metadata includes `execution_method`,
`iterator_type`, `scan_method`, `scan_format`, `scan_type`, `scan_target`,
`seekable_key_size`, `join_type`, `join_configuration`, `call_type`,
`distribution_table`, `subquery_cluster_node`, `spool_name`, and `tvf_name`.
Optional
boolean metadata fields such as `scalar_aggregate` and `full_scan` default to
`false`. For
`operator_edges[]`, optional string fields include `type`, `variable` and
`expression`. `operators[].expression` also defaults to an empty string.
Access-path fields are explicit in serialized reports; unknown numeric facts
remain null in CEL rather than being coerced to zero.

`scan_type` uses normalized spelling such as `table_scan`, `index_scan`,
`batch_scan`, `search_index_scan`, `vector_index_metadata_scan`,
`vector_index_root_scan`, `vector_index_leaf_scan`, and `filter_scan`, not raw
PlanNode metadata values such as `TableScan`, `IndexScan`,
`VectorIndexMetadataScan`, `VectorIndexRootScan`, or `FilterScan`.

`execution_stats` is explicitly rejected.

Useful examples:

```cel
operators.exists(o, o.scan_target == "SingersByLastName")
```

```cel
operators.exists(o,
  o.scan_type == "vector_index_root_scan" &&
  o.scan_target == "VectorDocumentsByEmbedding") &&
operators.exists(o, o.scan_type == "vector_index_leaf_scan")
```

For a policy that permits the ANN root-centroid scan but rejects other raw
full-scan metadata:

```cel
operators.all(o,
  !(o.full_scan &&
    (o.family == "filter_scan" ||
     (o.family == "scan" &&
      o.scan_type != "vector_index_root_scan"))))
```

```cel
operators.all(o, !(o.family == "scan" && o.full_scan))
```

```cel
operator_family_counts["hash_join"] == 0 &&
operator_family_counts["push_broadcast_hash_join"] == 0
```

```cel
operator_edges.exists(e, e.parent_index == 0 && e.type == "Input")
```

```cel
operators.exists(o,
  o.family == "hash_aggregate" &&
  o.subtree_family_counts["scan"] == 1)
```

Approximate root-partitionable PLAN-shape review can also be written as a
structural CEL contract. This mirrors the documented PartitionQuery rule at the
PLAN shape level, but it is not a `PartitionQuery` API acceptance probe. The
normalized operator view exposes `subquery_cluster_node` metadata. Observed
Spanner Omni plans use that metadata on distributed plan fragments; Local
Distributed Unions also have it, but they are excluded by `call_type: local`.
Using that metadata keeps the rule resilient if Spanner adds new distributed
operator names later.

`subquery_cluster_node` is raw PlanNode metadata copied into the plan-report
normalized operator view. It is intentionally hidden by human-readable
`spannerplan` renderers such as `reference`, so this contract cannot be audited
from the rendered plan alone. Use YAML/JSON plan-report output when reviewing
the metadata that drives the CEL expression.

```yaml
contracts:
- name: ApproximateRootPartitionablePlanShape
  target: query/ExportSingers
  cel: |
    operator_family_counts["unknown"] == 0 &&
    (
      (
        operators.exists(o,
          o.index == 0 &&
          o.family == "distributed_union" &&
          o.subquery_cluster_node != "" &&
          o.call_type != "local") &&
        operators.filter(o,
          o.subquery_cluster_node != "" &&
          o.call_type != "local").size() == 1
      ) ||
      (
        operators.filter(o,
          o.subquery_cluster_node != "" &&
          o.call_type != "local").size() == 0
      )
    )
```

`distributed_merge_union` is intentionally rejected here. It includes the
documented Distributed Merge Union behavior that appears as `Distributed Union`
with `preserve_subquery_order: true` in raw plans. The root node still has
`subquery_cluster_node`, but its normalized family is `distributed_merge_union`
rather than `distributed_union`, so the first branch rejects it.

Because this CEL reads metadata-derived normalized fields, the report keeps the
stability tier as `normalized_operator` but records the dependency in
`stability.reasons`:

```yaml
stability:
  tier: normalized_operator
  reasons:
  - contract uses the normalized plan-report view
  - "contract reads metadata-derived normalized fields: call_type, subquery_cluster_node"
  check_recommended: true
  replayable_from_report: true
```

This is still a PLAN-shape review contract, not an authoritative
`PartitionQuery` probe. The official Spanner docs note that `PartitionQuery`
runs queries in batch mode and can choose a different plan from the plan shown
by normal analysis tools. If exact API acceptance matters, add a separate
backend probe that calls `PartitionQuery` and checks whether partition creation
succeeds.

The example rejects `operator_family_counts["unknown"] > 0` so future
distributed operators that are not yet normalized cannot silently pass through
the zero-distributed-fragment branch. If a looser exploratory check is desired,
remove that guard and review `classification_warnings` together with the
result.

The normalized topology fields are intentionally shallow data, not CEL macros:

- `operator_edges`: parent/child child-link records for the whole target.
- `operators[].child_indexes`: direct child PlanNode indexes.
- `operators[].descendant_indexes`: transitive child PlanNode indexes.
- `operators[].subtree_family_counts`: operator-family counts for this
  PlanNode subtree, including the operator itself.

This keeps user CEL simple without requiring recursive CEL expressions or
custom predicate macros.

## Optimizer Fields

The report separates requested and effective optimizer settings:

- `optimizer.requested.version`
- `optimizer.requested.statistics_package`
- `optimizer.effective.version`
- `optimizer.effective.statistics_package`

`--optimizer-version` and `--optimizer-statistics-package` populate requested
settings passed to `AnalyzeQuery`. `--require-optimizer-pinning` checks the
requested pinning state. v1alpha records effective optimizer values as
`not_recorded`.
Optimizer versions `latest`, `latest_version`, and `default_version`, and
optimizer statistics package `latest`, are moving aliases rather than fixed
environment identities. They are recorded as requested but treated as unpinned
by warnings and `--require-optimizer-pinning`.
This check does not infer optimizer pinning from SQL statement hints such as
`@{OPTIMIZER_VERSION=...}` or `@{OPTIMIZER_STATISTICS_PACKAGE=...}`. If a query
relies on statement hints for pinning, review the rendered SQL and the report
environment together.

Sort-related plan contracts can also be sensitive to statement hints such as
`ALLOW_DISTRIBUTED_MERGE`. v1alpha does not model that hint as optimizer
pinning; when a contract depends on it, make the hint visible in the rendered
SQL and review the SQL digest / optimizer matrix evidence together.

For example, a query using a sort contract might intentionally include:

```sql
@{ALLOW_DISTRIBUTED_MERGE=FALSE}
SELECT SingerId, SongGenre FROM Songs ORDER BY SongGenre
```

`--require-optimizer-pinning` still only checks requested optimizer version and
statistics package; it does not treat statement-level plan-shape hints as
optimizer pinning.
