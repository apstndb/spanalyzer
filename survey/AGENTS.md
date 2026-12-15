# Survey Module Guidance

Guidance for coding agents working in the nested
`github.com/apstndb/spanalyzer/survey` module.

## Task tracking

- Before proceeding with unfinished work, write the remaining actionable tasks
  to `TODO.md` at the module root and update that file as tasks are
  completed or superseded.

## Project purpose

This module round-trips Cloud Spanner DDL through `INFORMATION_SCHEMA`:
DDL string → memefish AST → `infoschem` structs (mirror of `INFORMATION_SCHEMA` rows) → DDL string.
The same `infoschem` structs can be populated by querying a live database (real or emulator)
and converted back to DDL via `astconv`.

Scope is bounded by what `GetDatabaseDdl` (`gcloud spanner databases ddl describe`) emits:
primarily `CREATE` statements, `GRANT`, and `ALTER DATABASE`. Managed
Spanner can also retain `ALTER TABLE ... ADD CONSTRAINT`; AST-to-schema conversion folds its
check or foreign-key constraint into the target table metadata. Input
`ALTER TABLE ... ADD ROW DELETION POLICY` after a table's creation is also folded
into the same metadata as an inline policy; missing targets and duplicate
policies fail closed. Whether
`GetDatabaseDdl` retains `ALTER STATISTICS` pins is unconfirmed. Other `ALTER` operations and
all `DROP`/`RENAME` statements are intentionally out of scope. Items that cannot be expressed
(no memefish AST node, or INFORMATION_SCHEMA loses information) are tracked in
`UNSUPPORTED_DDL.md` with linked upstream issues — keep that file current when changing
capability.

## Build, test, run

We use `mise` to define and run project tasks. Run `mise tasks` to see all available tasks.

```sh
mise run build               # Build all packages
mise run test                # unit tests; emulator is started in-process
mise run test-drift-emulator # Run drift test against Cloud Spanner Emulator
mise run test-drift-omni     # Run drift test against Spanner Omni
mise run test-drift-real     # Required real-Spanner drift gate; fails unless
                             # TEST_REAL_SPANNER_DATABASE is set (e.g. in a
                             # gitignored `mise.local.toml` [env] block)
mise run test-uuid-real      # Managed-Spanner UUID metadata/reconstruction fixture;
                             # uses a collision-safe temporary table and verifies cleanup
mise run test-canonical-real # Read-only aggregate GetDatabaseDdl versus reconstructed DDL comparison
mise run test-expression-index-real
                             # Managed-Spanner expression-index syntax and metadata fixture;
                             # uses collision-safe temporary objects and verifies cleanup
mise run run-roundtrip       # end-to-end demo: starts emulator via spanemuboost,
                             # creates sample DDL, queries INFORMATION_SCHEMA,
                             # rebuilds DDL, prints generated SQL
GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/infoschema-capture \
  --target managed --write --repo-root ..
GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/infoschema-capture \
  --target emulator --write --repo-root ..
GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/infoschema-capture \
  --target omni --write --repo-root ..
GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/spanner-sys-capture \
  --target managed --write --repo-root ..
GOWORK=off GOFLAGS=-mod=readonly go run ./cmd/spanner-sys-capture \
  --target omni --write --repo-root ..
```

`--write` creates but never replaces the canonical capture path. An equivalent
rerun preserves the first artifact only when its producer-source and invocation
hashes also match. If either producer identity changes, the command fails
closed and reports both identities; review or remove the retained file before
recapturing rather than treating stale provenance as a successful rerun.
Container targets default to the exact host-platform image manifest pinned in
the repository-root `runtime_targets.json`; `--image` is an explicit probe
override and the running manifest is still inspected before a capture is
accepted.

Prefix either capture command with `check` and omit `--write` to compare the
live target with retained evidence and emit only a compact read-only report.
INFORMATION_SCHEMA check accepts `--observations=1..10` for sequential
read-only observations in one runtime; it reports inconsistent surfaces and
column-level/queryability deltas. SPANNER_SYS check reports column-level deltas.
Both comparison reports identify this preview format as `schema_version: v0alpha2`;
stored capture revisions and original observations retain their own versions.
The SPANNER_SYS command writes the provenance-complete `v0alpha2` capture
format. Its legacy `v0alpha1` sidecars remain immutable inputs to the existing
manifest and serve as comparison baselines until an equivalent v0alpha2
observation is deliberately retained.

`cmd/roundtrip` requires Docker (uses `spanemuboost` / testcontainers).

## Package structure

- `spannertype/` — parses `SPANNER_TYPE` strings (e.g. `STRING(MAX)`, `ARRAY<INT64>`) into
  `ast.SchemaType`. `ParseSchemaType` delegates to `memefish.ParseSchemaType`, which is
  exported since memefish v0.8.0. Reverse direction is just `ast.SchemaType.SQL()`.

- `infoschem/` — Go struct mirrors of all 48 `INFORMATION_SCHEMA` tables (`tables.go`),
  plus `TableMeta`/`ColumnMeta` registry (`meta.go`).
  `DiscoverColumns(client)` queries `INFORMATION_SCHEMA.COLUMNS` at runtime to
  identify which columns are actually present in the target database.
  `TableMeta.Query(discovered)` then emits a `SELECT` that lists only those
  columns, ensuring safety across Emulator, Omni, and Real Spanner without
  hardcoded target-specific logic.
  If a column exists in the database but is missing from our `TableMeta`
  registry, a `WARNING` is logged via `infoschem.WarnUnknownColumns`. Use
  `spanner.SelectAll` with `spanner.WithLenient()` for robustness. Structs hold
  the **superset** of all known columns. `AllTableMetas` and `TableMetaByName`
  return defensive copies; callers must not assume they can mutate the registry.
  `LoadSchemaFromDiscovered` always performs discovery again inside its own
  read-only transaction so a caller-supplied map cannot describe a stale
  snapshot. Loader retries are limited to rejected `IS_INHERITED` flags in
  `COLUMN_OPTIONS` and `LOCALITY_GROUP_OPTIONS`; errors for identity or other
  semantic columns remain fatal. Failed reads are buffered so retries cannot
  append duplicate partial rows. `PlacementKeyColumn`, `SequenceGrant`, `SchemaGrant`, and
  `AllSchemaGrant` preserve AST-only state that current INFORMATION_SCHEMA
  surfaces cannot recover.

- `spannersys/` — Go structs for 53 known `SPANNER_SYS` tables. Target-specific
  advertisements remain dated observations in the retained captures; the
  superset also includes the documented Enterprise-only `VECTOR_INDEX_STATS`. Tables that exist per interval
  (e.g. `QUERY_STATS_TOP_MINUTE` / `_10MINUTE` / `_HOUR`) share a single struct; pick the
  table via `Interval` constants and `*Query(interval)` helpers in `query.go`; these
  helpers reject any interval outside the documented `MINUTE`, `10MINUTE`, and `HOUR`
  set. Shared
  nested `STRUCT` types (e.g. `LatencyDistribution`, `OperationsByTable`) live in `types.go`.
  `Audit` retains the complete advertised table/column/raw-type/ordinal tuples,
  reports relative-order drift, and distinguishes registry-known columns absent
  from a successful target capture from unknown advertised metadata. Missing or
  failed capture data is not an observed absence.
  The private descriptor extractor derives the complete 53-table / 638-column
  structural type surface from the decoder structs. Its canonical renderer keeps pointer
  nullability as decoder evidence only and compares all advertised raw types
  without parsing nested `SPANNER_TYPE` strings.
  `ExportManifest(sourceCommit)` uses the explicit v0alpha2 in-repository producer
  identity and combines those private descriptors with the
  strict redacted managed and Omni captures embedded from `spannersys/evidence/`.
  It emits the prerelease JSON contract defined under `schemas/`, performs no
  Git lookup or live probe, and fails closed unless every required target has a
  complete agreeing observation. The selected common projection remains 50/539;
  the November 30 managed capture is 52/630 with eight known-absent entries. The
  superset registers both batch-operation tables and lock/split distributions. `cmd/spanner-sys-export` is the corresponding
  explicit-commit CLI. The parent analyzer pins its bytes without importing
  producer packages into the root module.
  `CaptureSurfaceFromTransaction` and `cmd/spanner-sys-capture` independently
  produce the provenance-complete `v0alpha2` observational contract. Managed
  targets retain a point-in-time read timestamp; Omni targets retain the exact
  platform manifest digest. This does not rewrite or silently upgrade the
  legacy manifest inputs.

- `astconv/` — bidirectional conversion between `infoschem.Schema` (a bag holding every
  `infoschem` slice) and `[]ast.DDL`. Each DDL family has paired files `to_ast_<family>.go`
  / `from_ast_<family>.go` (table, index, view, change_stream, sequence, model, graph,
  placement, schema, role, database, statistics, function, vector_index, proto_bundle,
  locality_group). `schema.go` declares `Schema` and the entry points
  `ToDDLStatements()` / `FromDDLStatements()`; `from_ast.go` dispatches on AST node type;
  `helpers.go` holds `ident`/`path` and option/options builders.
  `ToDDLStatements` stably orders known DDL dependencies, including sequence
  defaults, SQL function calls, view references, named schemas and locality
  groups. Family/name order breaks ties; cycles fail with object diagnostics.
  External references remain allowed for partial-schema exports. The exporter
  is not a general migration planner and does not validate missing external
  objects or reconstruct dependencies hidden in opaque remote function bodies.
  Expression indexes are loaded from `INDEX_COLUMNS.EXPRESSION`. Although
  memefish v0.9.0 can parse expression keys, both conversion directions report
  unsupported expression keys. This preserves the existing reconstruction
  boundary and prevents emitting a service-internal `_ExpressionIndex_*` name.

## Architectural notes that aren't obvious from the code

- **Dependency: memefish v0.9.0.** `ast.IndexKey` has mutually exclusive
  `Name` and `Expr` fields. Earlier releases added `ColumnDef.PlacementKey`,
  `PrivilegeOnSequence`, and `PrivilegeOnAllSequencesInSchema`.
  Several earlier types changed shape from
  v0.6.2/v0.7.0:
  `CreateSearchIndex.Name`/`TableName`, `PrivilegeOnTable.Names`,
  `SelectPrivilegeOnChangeStream.Names` are now `*ast.Path` / `[]*ast.Path` (was
  `*ast.Ident` / `[]*ast.Ident`). Use `astconv/helpers.go` helpers: `ident`/`path`
  when building AST, and `leafName(p *ast.Path)` when extracting the leaf identifier.
  `InterleaveIn.TableName` remains an `*ast.Ident`. A 2026-07-26 raw-DDL probe
  confirmed that emulator v1.5.55 and real Spanner accept a qualified regular-
  index interleave target, while the unqualified form emitted through this AST
  resolves in the emulator's default schema. Named-schema interleaved indexes
  therefore fail closed until memefish can retain the target schema.

- **Placement keys and sequence grants are AST-only metadata.** Real Spanner
  accepts both surfaces, and `GetDatabaseDdl` returns an explicit sequence
  grant, but the current production INFORMATION_SCHEMA has neither a placement-
  key attribute on `COLUMNS` nor a role-sequence-grant table. Preserve them in
  `Schema.PlacementKeyColumns`, `Schema.SequenceGrants`, and
  `Schema.AllSchemaGrants`; do not claim live recovery from `LoadSchema`.
  `GetDatabaseDdl` expands `ON ALL SEQUENCES IN SCHEMA` to exact grants for
  existing sequences and emits nothing for an empty schema, so it cannot
  recover the original wildcard intent either.

- **`token.Pos` zero value is valid.** memefish treats `token.Pos(0)` as a real position;
  the sentinel for "no position" is `token.InvalidPos = -1`. Optional positional fields
  (e.g. `IdentityColumn.Rparen`, `Hidden`, `Stored`) must be set to `token.InvalidPos`
  when absent. Setting them to `token.Pos(1)` is how you opt into emitting the optional
  syntax (e.g. parentheses around an empty `IDENTITY()`).

- **`ast.SchemaType` ≠ `ast.Type`.** `memefish.ParseType` returns `ast.Type`, which is
  not assignable to fields like `ColumnDef.Type`. Always go through
  `spannertype.ParseSchemaType` for column types.

- **GRANT views vs. tables.** `ROLE_TABLE_GRANTS` mixes table and view grants. Round-trip
  must build a view-name set from `Schema.Views` and emit `SelectPrivilegeOnView` for
  view names; otherwise `gcloud spanner databases ddl describe` output won't match.

- **PROPERTY GRAPH metadata is JSON-backed.** `INFORMATION_SCHEMA` stores the graph
  definition as JSON in `PROPERTY_GRAPHS.PROPERTY_GRAPH_METADATA_JSON`, and
  `astconv` now reconstructs default-schema `CREATE PROPERTY GRAPH` statements
  by rebuilding canonical SQL from that JSON and reparsing it with memefish.
  memefish still only accepts unqualified graph / element names here, so named
  schema graphs remain partially blocked upstream. By contrast,
  `SCHEMATA.PROTO_BUNDLE` is deserialized from its `FileDescriptorSet` payload to
  recover `CREATE PROTO BUNDLE` type names automatically. See `UNSUPPORTED_DDL.md`
  for the remaining partial / unsupported features and the upstream memefish issues
  blocking them.

- **Locality groups have two representations.** `LocalityGroupOptions` is the live
  INFORMATION_SCHEMA representation and can identify only groups with options;
  `Schema.LocalityGroups` preserves every `CREATE LOCALITY GROUP` seen in an AST,
  including optionless groups. Option values retain their expression text rather
  than being quoted a second time on regeneration.

- **Unsupported surfaces fail closed.** User queues and model grants lack a
  supported memefish AST/conversion path and return explicit errors.
  Named-schema tables, non-interleaved regular/search indexes, views, sequences,
  scalar functions, and path-backed grant targets are supported; DDL families
  or clauses whose AST still exposes only an unqualified identifier remain
  explicit errors.
  `ToDDLStatements` never silently drops a grant or dequalifies an object.
  Consult `UNSUPPORTED_DDL.md` before adding a new family.

- **Routine reconstruction.** Spanner has no user-defined `CREATE PROCEDURE`.
  `toFunctionsDDL` considers user-schema `FUNCTION` rows when reconstructing
  SQL and remote UDFs.
  Managed GoogleSQL also lists generated change-stream `READ_<stream>` and
  queue `RECEIVE_<queue>` and `RENEWLEASE_<queue>` routines as
  `TABLE FUNCTION`. These functions belong to their owning objects. The exporter
  rejects queue DDL until it can reconstruct it. See the
  [managed catalog observation](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/managed-spanner-queues-20260918.md).

- **Target evidence.** Redacted retained observations live under
  `infoschem/evidence/`: managed captures are timestamp-primary, while Omni and
  Emulator captures are keyed by OCI manifest digest and platform. The root
  `information_schema_projection_source.json` explicitly selects one managed
  capture; no `/tmp` output or modification-time-based `latest` file is an
  authority. Canonical capture commands require `GOWORK=off` and
  `GOFLAGS=-mod=readonly`, so the producer hash closes over the survey module's
  pinned dependency graph. The [dated schema reports](https://github.com/apstndb/spanalyzer-research/tree/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/survey/docs)
  remain historical summaries.
  SPANNER_SYS uses the same target-identity and create-once policy under
  `spannersys/evidence/`; new captures use nested managed or digest/platform
  paths while the two flat v0alpha1 files stay frozen for manifest compatibility.
