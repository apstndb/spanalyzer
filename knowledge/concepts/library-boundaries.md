---
type: Architecture
title: Go API boundaries and command migration
description: Decide which Spanner operations applications should import and how to retire the original commands once replacements work.
tags: [spanalyzer, go, architecture, api, cli]
status: draft
sources:
  - id: current-layout
    resource: analyzer-framework.md
    title: Current module layout
  - id: analyzer
    resource: ../../doc.go
    title: Current Go API
  - id: generator
    resource: ../../cmd/spanalyzer/README.md
    title: Query generation and verification
  - id: contracts
    resource: ../../cmd/spanalyzer/PLAN_CONTRACTS.md
    title: Structural plan contracts
  - id: discovery
    resource: ../../survey/AGENTS.md
    title: Schema discovery and reconstruction
---

# Go API boundaries and command migration

Make query analysis, verification and code generation independently usable.
Retire each original command once its replacement works for its callers.
This local preview includes the Go operations below, a unified command, and eight
independent skills. The original commands and root Go API remain available
during migration, while workload expansion, runtime ownership, and command
configuration remain private. See the [current architecture](analyzer-framework.md) and
[command guide](../../cmd/spanalyzer/README.md) for shipped behavior.

## Start with a caller that already has a result

A Go service often owns its Spanner client, schema, and queries. Given a saved
`*spannerpb.ResultSet`, it should inspect access paths, read counters, or
generate a row type independently. Each operation should take the smallest input
the caller has, so a service with only a `PLAN` can still inspect it.

```go
// Use a complete, decoded SELECT result.
stats := result.GetStats()
paths := plan.NormalizeAccessPaths(stats.GetQueryPlan(), nil)
summary := profile.Summarize(stats)
src, err := gocode.Row(result.GetMetadata().GetRowType(),
    gocode.Options{Package: "example", Name: "LogRow"})
```

These three calls answer different questions. Join a scan's structural and
measured data only by node index within the same capture, and keep a missing
seek count absent even when another counter reports zero. Generating a DTO does
not establish that Spanner will execute the statement or that a generated
reader can decode every row.

## Public packages

Export a capability when a caller can supply its inputs, use its output, and
test it without recreating CLI policy. Import paths below are relative to
`github.com/apstndb/spanalyzer`.

| Import | Caller contract | Dependency boundary |
| --- | --- | --- |
| `plancontract/plan` | Normalize operators, links, and access paths from `*spannerpb.QueryPlan` and optional scan targets, preserving unresolved references. | No CEL, SQL parser, renderer, or runtime. |
| `profile` | Summarize `*spannerpb.ResultSetStats`, keeping query totals, per-node counters, units, and missing values distinct. | No SQL, CEL, or connection. No claim of comparable workloads. |
| [`txn`](../../txn/doc.go) | Inspect saved order/limit contests or compare rounds by layout, case, SQL and holder PROFILE mode. | Standard library only. No live transactions. |
| `gocode` | Render a Go row declaration from `*spannerpb.StructType` and explicit options, returning source bytes. | No analyzer or file writes. Generated applications may use the Spanner client. |
| `plancontract`, `plancontract/planvocab` | Evaluate structural contracts with optional write-count evidence. Inspect vocabulary independently. | Only evaluation needs CEL. Keep the existing module independent of root. |
| `schema`, `ddl` | Query schema facts or construct them from Spanner GoogleSQL DDL, separating declared and observed views. | Keep memefish in the DDL adapter. |
| `analyze` | Analyze a typed statement against a catalog, returning ordered result metadata, top-level shape, and diagnostics. | Uses the GoogleSQL frontend via the root catalog. BigQuery federation remains on the original API. |
| `mutationcount` | Estimate an operation or transaction, supplying old rows, observed indexes, or a matching commit observation separately. | No runtime or GoogleSQL frontend. Uses memefish for DDL and DML. |
| `profile/compare` | Validate complete captures and compare typed bindings and results, reporting insufficient evidence explicitly. | May use SQL inspection for DML and binding checks. No execution. |

The `schema` package, single-capture summaries, plan normalization, vocabulary
inspection, and Go row generation compile without a SQL parser. Constructing a
snapshot from DDL, comparing captures, and modeling writes may parse SQL,
without needing the GoogleSQL frontend or a running database. Among these APIs,
only the statement analyzer needs that frontend.

The detached `ddl.Parse` snapshot exposes `Interleave` (`Parent`, `Enforced`
distinguishing `INTERLEAVE IN PARENT` from loose `INTERLEAVE IN`, and the
explicit `DeleteAction` clause), `RowDeletionPolicy` (`Column` and `Days`), and
`ForeignKeys` (ordered column pairs, enforcement, and an empty name when
unnamed) on `schema.Table`. On `schema.Index`, `InterleaveIn` stays empty for a
global regular index even on an interleaved child. Ordered DDL scripts reflect
inline, `ADD`, `REPLACE`, and `DROP` row deletion policies alongside supported
placement, foreign-key, and rename changes. A snapshot never proves data
validity, transition enforceability, chosen access paths, physical index names,
or actual background deletion times.

For mutation estimates, call `AnalyzeMutations` with typed mutations or
`AnalyzeDML` with ordered statements. Call `AnalyzeTransaction` for DML followed
by buffered writes, and `NewFromDDL` for a schema with queues. Expression keys
appear in schema inspection, while their write cost remains unsupported.

Keep the root as a package guide. Give pure operations concrete inputs and
results. A service can use `profile` without constructing an analyzer, or
`plancontract/plan` without compiling a contract. The vocabulary inspector and evaluator both use `plan` so inspecting the
vocabulary no longer pulls in CEL.
Convert schema observations to `plan.ScanTarget` at the caller so the plan
module never imports the application catalog.

### Move existing responsibilities

| Current entry point | Proposed replacement | Keep private |
| --- | --- | --- |
| `Catalog.ApplyDDL(ast.DDL)` | `ddl.Parse` reads text and descriptors into a `schema` snapshot. Keep live schema discovery separate. | Mutable builders, parser nodes, frontend registrations. |
| `NewAnalyzerFromDDL*`, `AddQueryParameter`, `ResultForStatement` | `analyze.New` takes the snapshot and fixed options. Pass SQL and parameter types with each statement. | Mutable frontend state, product-mode enums, debug formatting. |
| `MutationCountAnalyzer` | `mutationcount.New` uses a schema snapshot. Use `AnalyzeMutations` for `spannerpb.Mutation` inputs and `AnalyzeDML` for SQL. Preserve transaction order. | JSON loading, calibration files and execution policy. |
| `internal/querygen` and `plan-report` | Reuse row projection, plan inspection and contract evaluation independently. Resolve query variants once for every consumer. | Expansion, config versions, report assembly, suppressions, helper names, writes. |
| `profile-compare` | Use `profile` for one result and `profile/compare` for a pair of complete captures. | Seed loading, execution order, repeat counts and presentation. |

A resolved statement connects these operations. Preserve its text and ordered
parameter declarations, including the distinction between names and positions.
Keep the binding values and execution settings on the invocation. Keep target
IDs, source spans and variants in the workload. `internal/workload` selects
canonical variants, filters absent bindings and constructs target IDs. Keep
this model private until independent callers need identical semantics. A public type should never have to load a generator config.

Each check reports its own evidence. For example, a result may have a known
type, fail reader generation because of an unnamed field, and still pass a
structural plan contract. A caller can inspect all three outcomes without
inferring runtime success from any one of them. Preserve the raw input so a
future operator or metric can be inspected before the library recognizes it.

### What crosses the boundary

- **Schema.** Expose read-only key order and direction, expression keys,
  implicit primary-key suffixes, stored columns, null filtering, managed
  indexes, and coverage. Incomplete observations cannot prove absence. Keep
  observed indexes tied to the schema digest and source, and avoid SQL
  round-trips for snapshot expressions that DDL reconstruction cannot emit.
- **Result shape.** Preserve field order, nested names, and types,
  distinguishing an ordinary row, a value table, no result, and an unknown
  shape. Never infer shape from generated field names, and do not let reader
  checks for unnamed or unsupported fields disable structural inspection. Keep
  strict reader checks for generation separate from `vet --plan-only`.
- **Evidence.** Record whether `PLAN` bindings were synthetic. Require execution
  evidence for `PROFILE`. A typed parameter declaration digest cannot
  attest actual values. For `PROFILE`, compare typed values, result types by
  ordinal, and the multiset including duplicates, reporting order and names
  separately. Check executed SQL against captured query text when it differs
  from the identifying SQL. Record the fixture, backend, and both requested and
  effective optimizer version and statistics package separately, leaving the
  fixture relationship unknown when a fixture digest is missing.
- **Writes.** Separate DML affected rows, `THEN RETURN` rows, rollback
  measurements, and committed mutation counts. Equal affected counts alone say
  nothing about the resulting data. Preserve original bounds and report
  discrepancies even when one measured commit narrows an estimate.
- **Ownership.** Borrow protobuf inputs for the call and return independent
  data. Reject malformed required metadata and distinguish unavailable evidence
  from a failed assertion. Keep paths, formatting, exit status, and suppression
  policy in the CLI.
- **Comparison.** Return mismatches as findings. An incomplete capture or
  different bind values prevent an equivalent-workload claim. A missing
  counter leaves only that metric unknown. Propagate decoding and validation
  errors with the input side and field, without printing SQL or bind values.

### Discovery, developer tools and execution

Keep [survey](../../survey/) independently testable with `GOWORK=off`.
Keep `survey/infoschem` metadata reads and `survey/spannersys` observations
usable with a caller-owned client. The
[canonical DDL classifier](../../survey/canonicalddl/canonical.go) is separate
from the metadata reader. Only SQL reconstruction and classification need
memefish here. Keep `survey/astconv` as an explicit adapter. Convert
application metadata to `schema` facts directly. A manifest of supported
system tables cannot describe an application's indexes.

Keep the analyzer, PLAN and PROFILE libraries independent of `survey` and
`tools`. An adapter may depend on both sides. The
[tree diff](../../tools/optimizer-tree-diff/) and
[Omni runner](../../tools/omni-integration-runner/) are consumers. Extract
reused algorithms into the owning library and leave rendering, target pins,
repository validation and corpus scheduling with the tools or CLI.

Defer a public execution package until callers need behavior beyond the Spanner
client. Internally separate a borrowed connection from an owned database
lease. Pass a context to I/O and never close or drop caller-owned resources.
Separate read-only queries, rollback-only DML and committed fixture writes.
Require explicit selection of an owned fixture for commits and preserve the
attached-runtime retention and cleanup controls.

## Replace the commands

Use `cmd/spanalyzer` as the single application entry point. Keep existing
flags and resolve relative paths from the same locations.

| Original invocation | Unified invocation |
| --- | --- |
| `spanner-analyzer` with any supported mode | `spanalyzer analyze` with the same flags |
| `spanner-function-catalog` | `spanalyzer functions` |
| `spanner-query-gen generate`, `check` | `spanalyzer codegen generate`, `spanalyzer codegen check` |
| `spanner-query-gen explain-plan` | `spanalyzer codegen explain` for the generation plan |
| `spanner-query-gen vet` | `spanalyzer vet` |
| `spanner-query-gen plan-report`, `plan-compare` | `spanalyzer plan report`, `spanalyzer plan compare` |
| `spanner-query-gen profile-compare` | `spanalyzer profile compare` |
| `spanner-query-gen config-schema`, `plan-report-schema`, `plan-contract-schema` | `spanalyzer schema config`, `spanalyzer schema plan-report`, `spanalyzer schema plan-contract` |

An unknown flag exits with status 2 for `analyze`, `functions`,
`schema inspect`, `plan inspect`, `profile inspect`, `txn inspect`, and
`txn compare`, `txn measure` and `profile assess`. Commands migrated from
`spanner-query-gen` keep exit status 1 for an unknown flag, so scripts should
check for a nonzero status.

Run `spanalyzer schema inspect --ddl <file>` to list application tables and
regular indexes declared by a DDL script. Add `--table <name>` and repeat
`--column <name>` to check which referenced columns each index lacks. This check
cannot establish runtime eligibility or actual access paths.

`--update-budget` attaches `tables[].update_budget` via
`mutationcount.Analyzer.UpdateBudgets` (default `--mutation-limit 80000`) for
per-writable-column budgets across the inspected tables, or one combined update
when paired with `--table` and repeated `--update-column` flags. It remains
independent of `--column` coverage checks and omits `update_budget` unless
requested. Foreign-key layouts come from DDL prediction alone, leaving their
physical index names unknown, and general upper bounds stay `null` whenever
effects are unresolved, unmodeled, or unbounded (`if_stored_written` stays a
separate conditional scenario). Like `--predict-backing-indexes`,
`--update-budget` requires a supported `mutationcount` schema across the whole
catalog, so an expression index key on any table causes an error even when
`--table` filters to another table.

Use `--table <name> --sql '<query>'` with `schema inspect` for per-index
`storing_candidates`. Pass one query and supply parameter types with
`--param name=TYPE` or `--positional-param TYPE`. Each regular index lists
missing column names in table declaration order, or `[]` for no candidates.

The analyzer skips a `NOT NULL` column used only as the direct argument to
plain aggregate `COUNT(column)`. It keeps nullable inputs, including the
null-extended side of an outer join. `COUNT(DISTINCT column)`, window
functions, a value predicate or `SUM(column)` also prevent this shortcut.
`--column` checks physical coverage independently.

Inspection rejects queries that read through views or property graphs because
the resolved scans can hide uses of base columns. Check whether a candidate
can be stored and whether an expression key already supplies the expression
you need. The list cannot establish index eligibility, index selection or the
absence of a back join.

Use `--sql-file <file>` instead of `--sql` to inspect semicolon-separated
queries against one DDL and catalog. Both flags require `--table`, and only one
of `--ddl` and `--sql-file` can read stdin via `-`. Supplied parameter types
are shared across statements, with positional parameters starting from the
first position in each statement.

Each entry in `workload.queries` identifies a statement by one-based `ordinal`,
`line` and byte `column`. The zero-based byte range `[start_byte, end_byte)`
locates the SQL without its delimiter. Its `indexes` field maps considered
declared index names to missing columns, using `[]` when a considered index
needs no extra columns and omitting indexes outside the comparison. Each
considered regular index reports the union across successful statements in
`storing_candidates` and maps each candidate column to statement ordinals in
`storing_candidate_queries`. An index that no successful statement considered
omits both fields.

Both `--sql` and `--sql-file` default to `--force-index-mode ignore`, comparing
every scan of the selected table against all its declared regular indexes.
Use `--force-index-mode respect` to evaluate each forced scan against its
specified index. Unforced scans still consider all declared regular indexes.
Scans forced to `_BASE_TABLE` are excluded. A table-level directive overrides
a statement-wide `_BASE_TABLE`. Unknown or unsupported targets for the selected
table and directives on a CTE reference cause a statement error. Place the
directive on the base table inside the CTE to identify the scan.

Each query must scan the selected table. A query that reads only another
table counts as a statement error. Inspection continues after a statement
error. The failed entry has an `error` and `indexes: null`. The command sets
`workload.complete` to `false`, includes only successful statements in the
union and exits with status 1. File-level errors
such as an unterminated string prevent splitting the input and emit no report.
As with single-query inspection, workload candidates are static column
requirements and do not establish index eligibility, optimizer choice, or the
absence of a back join.

Use `--suggest-indexes` with `--sql` or `--sql-file` to derive single-table
index keys independently of declared secondary indexes.
`tables[].index_design.queries` records the equality, range, ordering, and
grouping terms recognized by the analyzer, or a `skipped` reason when a
statement is outside scope. The preview skips joins, scalar subqueries and
filters over a nested `LIMIT`. Failed statements do not contribute. In
`respect` mode, a forced scan reports `forced_index` and produces no new
design. An explicit secondary index still receives its coverage check. A scan
forced to `_BASE_TABLE` contributes to neither comparison.

Equality terms use declaration order as a tie-breaker, and direct string calls
to `LOWER` and `UPPER` can supply expression keys. A conflicting range and sort
can yield separate alternatives. A trailing sort term can remain implicit when
the primary key supplies it in the required order. Once equality and sort terms
determine a complete primary key, later terms cannot break ties. The report
records those terms without extending the proposed key. This reflects logical
ordering only, so verify sort elimination on the actual plan.

`unhandled_predicates` counts unclassified filter terms, adding one per
unrecognized `WHERE` conjunct and counting a post-aggregate filter as one.
`unhandled_order_by` and `unhandled_group_by` flag clauses the analyzer could
not use, and queries with grouping sets or rollups are outside scope. The
analyzer skips an unused inner ordering. A nested `LIMIT` can make that ordering
relevant.

The analyzer checks the first primary key column after any leading columns fixed
by equality. An `IN` list, `IN UNNEST` with a bound array or an array of
fixed values, and an `OR` whose branches each restrict that column to specific
values can trigger `unresolved_primary_key_filter`. The same guard covers
equality and `IS NOT DISTINCT FROM` with supported fixed expressions such as
`CAST(@id AS UUID)`, `@id + 1` and `FROM_HEX(@id)`. Other functions can remain
unclassified. That conservative heuristic withholds a
competing design because the primary key may already serve the query, without
guaranteeing actual index selection. Merely excluding a row with `Id != @self`
does not block other candidates.

Each entry in `index_design.candidates` groups query ordinals by key layout
and maps `storing_candidates` to the statements needing each column in
`storing_candidate_queries`. A single `--sql` statement has ordinal 1. If an
unfiltered global index already has the same effective keys,
`matching_indexes` lists it and the analyzer omits `create_index_sql`. Compare
stored columns separately. The match requires the same key order and
directions, including the implicit primary key suffix. Before adding an
index, check whether a longer index or a different order of equality keys
already serves the query.

The candidates are unranked. Verify that the optimizer uses the proposed keys.
Review generated names, key size, column eligibility, write cost, and actual
`PLAN` and `PROFILE` results. The command never runs DDL.

`schema inspect` reports `foreign_keys` (ordered column pairs), `interleave`
(parent, enforcement, and delete action), `row_deletion_policy` (column and days),
and global or `interleave_in` placement on regular indexes. Columns carry
`allow_commit_timestamp`, `has_default`, `generated`, and `has_on_update`. Passing
`--include-expressions` exposes normalized `default_sql`, `generated_sql`, and
`on_update_sql`, which can contain sensitive literals, while existing index
expressions and predicates stay visible.

`--predict-backing-indexes` places inferred foreign-key layouts and unresolved sides
separately under `backing_index_prediction`. It requires a schema supported by
`mutationcount.New`, so features such as expression indexes block it.
`--check-overlaps` returns directional `index_overlaps` for declared keys with
direction and expressions matched by SQL spelling across `pk_exact_duplicate`,
`pk_prefix`, `pk_superset`, `exact_duplicate_index`, and `index_prefix`.

Overlap flags distinguish `unique_stricter` (`UNIQUE` on a shorter primary-key
prefix), `unique_preserved`, `filter_compatible` (conservative for longer
`NULL_FILTERED` keys), `interleave_compatible`, `stored_covered`, and
`effective_order_prefix` (implicit primary-key order). `wider_entry_caveat`
separates structural containment from entry-width cost. A uniqueness, filter,
foreign-key, or local placement difference needs separate analysis. Never infer safe
`DROP` from flags, and verify with `plan` and `profile`.

Passing both `--check-overlaps` and `--predict-backing-indexes` to `spanalyzer
schema inspect` adds `tables[].backing_index_overlaps`, kept separate from
`index_overlaps` and `regular_indexes`. Each entry pairs `declared_index` with a
zero-based `prediction_index` into `backing_index_prediction.indexes` in the same
response after any `--table` filter. Its `kind` is `exact_keys`,
`declared_prefix_of_backing`, or `backing_prefix_of_declared`, matching ordered
explicit keys including direction and ignoring shared interior columns. An
unresolved FK side on the table sets `backing_index_overlaps_incomplete` to `true`
even when `backing_index_overlaps` is empty, pointing callers to
`backing_index_prediction.unresolved`.

The directional booleans `filter_compatible`, `unique_preserved`,
`stored_covered`, and `effective_order_prefix` evaluate from the declared index to
the predicted layout. They describe declared structure and do not guarantee
runtime behavior. `storing_supported` and `force_index_portable` are always
`false` because backing indexes cannot add `STORING` and observed physical names
can change across databases. The overlap check makes no prediction about
placement, physical names, optimizer use or write cost.

`stored_covered` checks only explicit `STORING` columns on the declared index
and does not check extra declared key columns. For example, an unfiltered
`UNIQUE` predicted layout on `(A, B)` that is a strict prefix of a `UNIQUE`
declared index on `(A, B, Note)` preserves uniqueness while leaving `Note`
uncovered unless `Note` appears elsewhere in the predicted layout. A `false`
value for `unique_preserved` means this conservative check did not establish
uniqueness preservation. An absent `backing_index_overlaps_incomplete` field
does not show whether the comparison ran, so check for `backing_index_overlaps`
first.

The comparison uses only table names declared in the supplied schema, and
`--table` does not expand aliases or synonyms. Use declared table names in
`REFERENCES` clauses. An unresolved foreign key side with no matching declared
table name appears only when `--table` is omitted.

Predicted layouts list all contributing constraints in `sources[]`, and each
unresolved entry records one `source`. Each source carries `declaring_table`,
zero-based `foreign_key_index`, `side`, and optional `constraint`, locating the
child table's final `foreign_keys` entry for `schema_sha256` across named and
unnamed constraints. Under `--table`, `declaring_table` can point outside the
filtered response, so use the same DDL without `--table` to find the declaration.
`inferred_constraint_selectors` lists named constraints only and need not align
with `sources[]`.

PLAN and PROFILE preserve the original `CREATE INDEX` statement text, including
comments, for a qualified `INTERLEAVE IN` parent to avoid quoting the dot as part
of one identifier. Other statements use normalized SQL.

For single saved JSON inputs use `spanalyzer plan inspect --input <file>`
or `spanalyzer profile inspect --input <file>`. Pass `-` to read stdin.
Both commands read a saved `QueryPlan`, `ResultSet`, `ResultSetStats`, or
complete `v1alpha1` `PROFILE` capture as JSON without running SQL.
`plan inspect` requires plan nodes, while `profile inspect` requires execution
measurements even when given a raw `QueryPlan`. A single capture cannot
establish workload equivalence.

`spanalyzer plan inspect --input plan.json --ddl schema.sql` accepts one local
GoogleSQL DDL file, and omitting `--ddl` leaves behavior unchanged. Known matching
targets gain declared keys, stored columns, zero-based seek key positions, and the
leading equality prefix. Unknown targets stay unknown, and the plan digest stays
unchanged. The `scan_schema` field records `ddl_sha256` and `source:
local_ddl_unverified`. No SQL executes, and no physical snapshot is read.

To replay the saved [managed](https://github.com/apstndb/spanalyzer-research/blob/6c0d7f4fadb8f10486889ddc021eb231be31e0d8/knowledge/research/runtime-verification/evidence/managed-order-limit-20261206/observations.json)
and [Omni](https://github.com/apstndb/spanalyzer-research/blob/6c0d7f4fadb8f10486889ddc021eb231be31e0d8/knowledge/research/runtime-verification/evidence/omni-order-limit-replay-20261206/observations.json)
exports, save them as `managed.json` and `omni.json`.

```sh
spanalyzer txn inspect --input managed.json
spanalyzer txn compare --baseline managed.json --candidate omni.json --check
```

Missing DML observations stay unknown. The comparison reports matching outcomes independently of the control checks. A reported control failure makes `--check` fail even if both inputs match. Older exports leave the control failure count null. Run `txn measure --rounds 3` only with permission for a disposable local Omni runtime and the two built-in synthetic layouts. Inspect `control_failures` and the exit code even when output was written. Transaction isolation and machine exclusivity are independent.

See the [measurement guide](../../cmd/spanalyzer/README.md#assess-the-measurement-window) for the offline `spanalyzer profile assess` check.

`--check` exits with status 1 for a missing round or a difference in comparable
outcomes. A pending Commit records the probe's observation at the 550 ms checkpoint.
Elapsed time alone cannot identify a lock holder.

Keep the existing configuration filename, schema IDs, report versions,
diagnostic IDs and target IDs independent of executable names. Leave survey,
vocabulary and maintenance commands on their existing paths.

### One implementation during the transition

The `cmd` module replaces the `cmd/spanner-query-gen` module, keeping the
workspace at five modules. Keep `profile`, `txn`, `gocode`, `schema`, `ddl`,
`analyze` and `mutationcount` as packages in the root module. Keep
`plancontract/plan` in the existing `plancontract` module. A package boundary
controls compiled imports. A new module is justified by an independent
installation or dependency constraint. The compiler can omit parser code
while the module graph still lists parser requirements. Test both properties
separately before adding more modules.

Handlers under `cmd/internal` take explicit arguments and streams, and only a
`main` package exits. During migration, the three old entry points translate
arguments to the same handlers as `cmd/spanalyzer`, avoiding shell delegation or
a second implementation. The combined executable pays for all linked features,
while library consumers who only inspect captures can import the small packages
independently.

For distribution, publish the module boundary first so the root module archive
excludes `cmd`, then pin `cmd/go.mod` to that reachable root revision and a
published `plancontract` revision without `replace` or `exclude`. Pinning a root
that still contains these commands causes ambiguous imports for
`cmd/spanner-analyzer` and `cmd/spanner-function-catalog`, and `go.work` or a
temporary `replace` can hide that ambiguity.

Verify installation outside the checkout with `GOWORK=off` and a fresh module
cache, then run `go version -m` on the installed binary to check its
`github.com/apstndb/spanalyzer/cmd` module path and exact dependency revisions.
To avoid selecting an older build of the nested module
`github.com/apstndb/spanalyzer/cmd/spanner-query-gen`, install the unified CLI
at an explicit revision.

### Build a matched bundle

Run `tools/spanalyzer-bundle` from the repository root in a clean checkout of
the chosen revision with Git, Go, and the compiler required for a normal build,
writing the archive to a fresh path outside the checkout.

```sh
out=$(mktemp -d)
go run ./tools/spanalyzer-bundle -o "$out/spanalyzer.tar.gz"
tar -xzf "$out/spanalyzer.tar.gz" -C "$out"
cd "$out/spanalyzer"
shasum -a 256 -c SHA256SUMS
./bin/spanalyzer version
```

The tool compiles `spanalyzer` from a temporary local Git clone of the selected
clean revision using the committed `go.work` and host toolchain. It excludes
Git-ignored sources and overrides `GOFLAGS` for the CLI build. The initial
`go run` still uses your environment. Go may fetch missing modules and checksums.
Choose a fresh output path on a filesystem that supports hard links.

The unpacked `spanalyzer/` subtree contains the host build at `bin/spanalyzer`,
all eight `skills/<name>/SKILL.md` files, `LICENSE`, relative example inputs, an
experimental `manifest.json` recording the Git revision and target OS and
architecture, and `SHA256SUMS` covering every file except `SHA256SUMS` itself.
Compare `.vcs.revision` from `./bin/spanalyzer version` against the manifest
revision and require `.vcs.modified` to be `false`. To run examples from the
unpacked directory without changing personal skill installations, set
`PATH="$PWD/bin:$PATH"` or invoke `./bin/spanalyzer` together with that bundle's
`skills` directory.

Use only trusted input. Local checksums detect damage or version mixups and
cannot authenticate an archive. Building a bundle does not install skills, start
a database or publish a release.

## Sequence and exit criteria

1. Record a case for each current action, including failure paths and side
   effects. Introduce the dispatcher and the temporary wrappers together.
   Move command tests and runtime pin generation with their owners.
2. Extract the three offline operations. Compare operator identity, edges,
   access paths, unresolved references, digests and counters on saved results.
   Compile emitted Go in a downstream module. Use `go list -deps` to reject
   parser, frontend, CEL and runtime imports in those three packages.
3. Share variant selection across generation, PLAN and PROFILE. Keep schema,
   analysis, comparison, write accounting and runtime ownership separate. Check all modules with
   the workspace enabled and each standalone consumer with `GOWORK=off`.

### Retire each wrapper independently

- Keep the three wrappers in the source tree during the preview. Retire each in
  a separate PR once its migration checks pass.
- Validate `cmd/spanner-analyzer` against `spanalyzer analyze` and
  `cmd/spanner-function-catalog` against `spanalyzer functions` offline using
  success and error cases alongside a consumer inventory.
- Keep `cmd/spanner-query-gen` (mapped across `codegen`, `vet`, `plan`,
  `profile`, and `schema` in [Replace the commands](#replace-the-commands))
  until runtime side effects and failure paths also pass, including generated
  output checks, no partial writes, and owned Omni cleanup.

Library restructuring can continue after a command has retired. Before removal,
verify each replacement against the existing command.

- Verify installation against published dependencies, including the module
  path and version. Pin a working prior revision for rollback.
- Compare stdout, stderr, exit codes, generated files and cleanup. Check
  unexpected arguments, `--keep-going`, no partial writes and protection of
  existing files. Review intentional help text changes separately.
- For commands that execute queries, use pinned Omni inputs to exercise
  successful runs and failures. An argument error proves only dispatch and
  validation.
- Update CI, scripts, examples and the skill. Remove the old entry point when
  these checks pass. No fixed overlap period is required.

New Go packages need godoc and runnable examples as they land. Document breaking
imports separately from command migration. This proposal makes no stable API
promise and requires no permanent compatibility aliases.
