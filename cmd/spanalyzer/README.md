# Query generation, PLAN and PROFILE

`spanner-query-gen` is an experimental query code generation command. It is
intended to grow in the direction of
[`sqlc`](https://github.com/sqlc-dev/sqlc)-style query-driven code generation
and [`yo`](https://github.com/cloudspannerecosystem/yo)-style Cloud Spanner Go
models.

The v1alpha configuration shape is intentionally small: config declares user
intent, `explain-plan` shows normalized semantics, and generated Go is only the
rendered result. v1alpha is pre-release and may make breaking changes before
the first stable v1 configuration.

## Config Versioning

Current YAML input must use `version: v1alpha`.

`v1alpha` is a mutable preview channel until the first stable `v1` config is
defined. Once `v1` is fixed, `v1alpha` should become a deprecated alias for
that same normalized schema for a transition period. Future breaking previews
should use a new version such as `v2alpha` rather than changing the meaning of
the post-v1 `v1alpha` alias.

The command rejects unsupported or unknown v1alpha YAML fields instead of
silently ignoring them. Use `config-schema` as the reviewable contract for
editor integration and CI validation.

This guide uses the original command names. See the
[migration table](../../knowledge/concepts/library-boundaries.md#replace-the-commands)
for their `spanalyzer` equivalents. Both entry points use the same handlers.
The [command module](../) owns runtime dependencies. The
[plan library](../../plancontract/plan/) can inspect a plan offline and
[plancontract](../../plancontract/) evaluates contracts.

Capture stdout to a fresh temporary path, keep stderr separate, and check the exit
status before replacing any saved report. Keep run metadata beside the completed
output. Separate mixed SQL with `spanalyzer analyze --mode classify_sql`, enumerate
only allowlisted dynamic shapes while binding values, split divergent result shapes
into typed queries, and treat per-commit Mutation API grouping as caller input.

Do not rely on VCS stamping alone for provenance. Nested Git worktrees can stamp the
enclosing repository revision, and installed Go module binaries can omit VCS
metadata altogether (leaving `vcs.modified` as `null`). Record the Go module
version, CLI flags, and actual source or fixture hashes separately, and switch to
`go run ./cmd/spanalyzer` in a verified matching checkout whenever the binary is
missing, stale, or lacks needed flags.

## Documentation Map

- This README describes the current command UX and examples.
- [`DESIGN.md`](../spanner-query-gen/DESIGN.md) records the intended architecture and future design
  direction.
- [`IMPLEMENTATION_STATUS.md`](../spanner-query-gen/IMPLEMENTATION_STATUS.md) summarizes where the
  current implementation intentionally differs from or lags behind the design.
- [`PLAN_CONTRACTS.md`](PLAN_CONTRACTS.md) documents the current experimental
  `plan-report --contracts` surface.
- [`../../research/spanner-query-gen/PLAN_CONTRACT_CANDIDATES.md`](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/spanner-query-gen/PLAN_CONTRACT_CANDIDATES.md)
  collects possible future plan contracts from query-optimization practices.
- [`../../tools/spanner-query-plan-shape`](../../tools/spanner-query-plan-shape)
  is a developer-only Spanner Omni probe for inspecting raw query plan shapes
  before changing operator normalization or plan contracts.

`spanalyzer version` already emits JSON, and `--json` requests that format
explicitly. Pass `--skills-dir skills` to compare the eight known `SKILL.md` entry
points in that directory against SHA-256 digests compiled into the binary from
this checkout. Each entry reports `match`, `missing`, `different`, or
`unreadable`, and the command exits `1` on any mismatch. Run `go generate
./cmd/spanalyzer` after changing repository skills to refresh the compiled
digests. This check verifies skill-file parity against the built checkout only and
cannot establish build provenance.

## Find a workflow

| Task | Section |
| --- | --- |
| Generate, check, or explain queries | [Usage](#usage) |
| Configure catalogs and emitted Go | [Minimal Config](#minimal-config) |
| Analyze and explicitly measure mutation counts | [Runnable mutation-count workflow](#runnable-mutation-count-workflow) |
| Choose among finite SQL variants | [Closed SQL choices](#closed-sql-choices) |
| Investigate an application query | [Plan-report investigations](#plan-report-investigations) |
| Compare seekable key sizes | [Compare seekable key sizes](#compare-seekable-key-sizes) |
| Mask local SQL or collect a read-only snapshot | [Observe GoogleSQL without replay](#observe-googlesql-without-replay) |
| Evaluate plan-report contracts | [Plan-report contracts](#plan-report-contracts) |
| Analyze federated queries | [EXTERNAL_QUERY](#external_query) and [Spanner External Datasets](#spanner-external-datasets) |
| Generate Mutation API or DML writes | [Writes](#writes) |

For the lightweight analyzer command, use the
[analyzer guide](ANALYZE.md). Repository-wide build, test, and
runtime selection instructions live in the [development guide](../../DEVELOPMENT.md).

## Usage

Run these examples from the repository root. The generation and check commands
use the same output override; without it, checks use the config-relative
`go.out` path instead.

```sh
go run ./cmd/spanner-query-gen generate \
  --config testdata/querygen.yaml \
  --out /tmp/querydemo.sql.go

go run ./cmd/spanner-query-gen generate \
  --config testdata/querygen.yaml \
  --out /tmp/querydemo.sql.go \
  --check

go run ./cmd/spanner-query-gen check \
  --config testdata/querygen.yaml \
  --out /tmp/querydemo.sql.go

go run ./cmd/spanner-query-gen explain-plan \
  --config testdata/querygen.yaml \
  --output yaml

go run ./cmd/spanner-query-gen plan-report \
  --config testdata/querygen.yaml \
  --output markdown

go run ./cmd/spanner-query-gen vet \
  --config testdata/querygen.yaml \
  --output yaml

go run ./cmd/spanner-query-gen config-schema \
  --output yaml

go run ./cmd/spanner-query-gen config-schema \
  --out schemas/spanner-query-gen.v1alpha.schema.json

go run ./cmd/spanner-query-gen plan-report-schema \
  --out schemas/spanner-query-gen.plan-report.v1alpha.schema.json

go run ./cmd/spanner-query-gen plan-contract-schema \
  --out schemas/spanner-query-gen.plan-contracts.v1alpha.schema.json
```

If neither config `go.out` nor `--out` is set, generated Go code is written to
stdout. Use `--out -` to force stdout. `check` is equivalent to
`generate --check`.

By default, `generate` and `check` stop at the first error. Pass `--keep-going`
to validate all configured queries and writes before exiting with a nonzero
status when any check fails, reporting the first actionable failure for each
failing target and checking shared Go DTO and package symbol conflicts without
letting a rejected target mask later errors. Whole-run configuration parsing and
CLI argument checks still fail immediately, and `check` requires a file output
path. If validation fails, stdout receives no partial Go code and any existing output
file is left unchanged; when every check passes, `generate` writes normally and
`check` verifies that the destination file is up to date.

Subcommands accept flags only. Unexpected positional arguments are rejected
before reading configuration, writing output, or starting a runtime. Pass boolean
flag values with `=`, for example `--check=false`; `--check false` is rejected.

Query DTOs, SQL constants, and basic runtime query free functions are the
baseline generated output for declared queries. Optional Spanner queries emit a
typed `<Name>Params` struct plus `Build<Name>SQL` helper instead of a single SQL
constant. `emit` controls additional runtime helper surfaces such as Cloud
Spanner mutations and DML statements. The explicit
`emit.*.query_methods` config flags are reserved for a future richer method
surface and are rejected in v1alpha.

For the shared Go target, the generated `Load` method matches aliases
case-insensitively at every level, just like the schema merger. Aliases such
as `id` and `ID` across queries share one field. A query may select a subset
of a merged result. Unknown fields, duplicate field names (including aliases
that differ only in case), and nil schema entries return an error.
Use explicit `AS` aliases for expressions. Regenerate existing packages to
pick up these checks. The generated query helpers allocate a fresh row for
each result. Calling `Load` directly on an existing row leaves fields omitted
by the current query untouched.

Regenerate Spanner read DTOs and update consuming code if needed. `PROTO`
values load as raw wire bytes (`[]byte`), and no generated Go protobuf types
are needed. Nullable `ENUM` values load as `spanner.NullInt64`, while required
`ENUM` values load as `int64`. `ARRAY` values preserve element nullability.
Required `UUID` values load as `uuid.UUID` from `github.com/google/uuid`, and
nullable `UUID` values load as `spanner.NullUUID`. `INTERVAL` values use
`spanner.Interval` or `spanner.NullInterval` depending on nullability. For the
Spanner target, `JSON` uses `spanner.NullJSON` even when marked required. JSON
`null` is a valid value distinct from SQL `NULL`. Shared Spanner and BigQuery
results use `NullValue[any]` for the JSON text. Existing write-only input
types remain unchanged.

Generated field types can change even for previously working readers, so rebuild
and update consumers after regeneration. For example, a Spanner-only
`ARRAY<STRING>` listed in `result.required.fields` changes from `[]string` to
`[]spanner.NullString`. Listing a field in `result.required.fields` does not
reject every SQL `NULL` at runtime. In a Spanner-only read, a SQL `NULL` `PROTO`
loads as a nil `[]byte`, and a SQL `NULL` `JSON` loads as `spanner.NullJSON`
with `Valid` false. A DTO shared by both reads and writes inherits the read
field types, so use a separate write input when a Spanner write requires a
different type.

`explain-plan` prints the resolved generation plan as YAML, JSON, or a human
summary. It continues after individual query/write planning errors, retaining
later result fields and reporting failures in `planning_errors`. Structured
output has top-level `status: ok | partial` and query `status: ok | error`; an
error query includes `error` and no result fields. For a failed target, only
its input identity and error are reliable. A partial plan can omit unavailable
package, catalog, struct or write metadata; independent plan-wide failures are
also recorded. When individually valid targets conflict on a shared DTO or
generated Go symbol, `explain-plan` lists independent conflicts in
`planning_errors` and `vet` lists them in `diagnostics`. Decoder errors stay
with the affected query. The command writes the report
before returning nonzero for any planning error. Config parse errors remain
fatal. `generate` and `check` continue to require a fully valid generation plan.

Configured writes additionally expose `mutation_counts` in structured
`explain-plan` output, separately for Mutation API and DML methods. Each preview
report retains schema intervals and per-index contributions. Full-key DML
updates/deletes include the possibility of matching zero rows. Missing runtime
values stay unknown, rather than being interpreted as SQL NULL. Unsupported
accounting metadata is retained in `mutation_count_error` without losing an
otherwise valid write plan. This projection performs no database reads or
writes. Both `explain-plan` and `plan-report` accept `--mutation-facts-file`
(one-row scenarios keyed by write name and API) and `--mutation-indexes-file`
(complete regular-index snapshots keyed by catalog). Relative input paths use
the config directory. Unknown names, malformed facts and mismatched DDL digests
fail explicitly. Mutation units do not measure bytes or latency.

The write-cost preview assumes successful writes.
For insert-like writes and buffered updates, omitting a
plain nullable primary key column with no declared default identifies a `NULL`
key without a written cell, while supplying `NULL` adds one. An explicitly
declared `HIDDEN` nullable primary key column with no default follows this same
rule. DML `UPDATE` still counts the complete key per matched row. For
`T(K INT64, Id INT64 NOT NULL, V INT64 NOT NULL) PRIMARY KEY(K, Id)` with no
other indexes, inserting `Id=17, V=29` counts two base cells, while supplying
`K=NULL` or DML `DEFAULT` for `K` counts three. Automatic key generation may
leave an interval, including for implicit `rowid`. These counts match local
measurements on Spanner Omni `2026.r4-lts.3`. This example has not been
verified on managed Spanner.

A facts file has the following preview shape. Values use Spanner wire encodings,
including decimal strings for INT64. Each method has its own starting state:

```json
{
  "writes": {
    "UpdateEvent": {
      "mutation": {
        "values": {"Shard": "1", "Id": "2", "Active": true},
        "facts": [{"exists": true, "old": {"Shard": "1", "Id": "2", "Active": false}}],
        "seed_dml": [
          "DELETE FROM Events WHERE Shard=1 AND Id=2",
          "INSERT INTO Events(Shard,Id,Active) VALUES(1,2,FALSE)"
        ]
      }
    }
  }
}
```

An index file has this preview shape; include every actual regular secondary
index with its observed physical name, flags and declared key/stored columns:

```json
{
  "catalogs": {
    "app": {
      "schema_sha256": "<DDL SHA-256>",
      "indexes": [{
        "table": "Events", "name": "EventsByActive",
        "type": "INDEX", "state": "READ_WRITE",
        "unique": false, "null_filtered": false, "managed": false,
        "columns": ["Active"], "stored": ["Note"]
      }]
    }
  }
}
```

This is a completeness/freshness assertion for the exact DDL bytes. The core
analyzer's `schema_sha256` identifies those bytes. Canonical JSON fields use
snake_case; the older `NullFiltered` spelling remains an input alias, and
contradictory aliases fail. Refinement rejects a plan built from different DDL
and leaves the original plan unchanged if any supplied input is invalid.
`plan-report` also reads its
new database's regular-index metadata and shares the reconciled physical names
and inferred FK selectors with `access_paths`. A supplied snapshot with different
physical names is rejected rather than used for that new database.
Mutation-only reporting without measurement or an eligible SQL target creates
no database; its supplied snapshot remains a caller freshness assertion, as in
`explain-plan`. If another target opens that catalog, the live reconciliation
also applies to skipped writes, and a rejected snapshot removes their counts.

`seed_dml` is inert during ordinary analysis. Explicit
`plan-report --measure-mutation-counts --mutation-facts-file scenarios.json`
commits the selected one-row Mutation/DML scenarios in command-created random
fixture databases. It validates target values before seeding, reads the old row
inside the measured transaction, requests CommitStats and preserves bounds,
old-row refinement and same-execution observations separately. Seeds must reset
the starting state for each API; they are separate commits and are excluded from
the target's statistic. Existing databases on an attached endpoint are never the
measurement target. Missing statistics remain unknown. Measurement errors and
counts outside the conditional interval produce diagnostics and a nonzero exit
after writing the artifact. A measured point describes that execution only.
Observation timestamps remain present with `--stable` to preserve event identity.
Mutation-only targets retain their skipped SQL PLAN status while exposing their
independent count analysis. Both full and summary structured output include it.

### Runnable mutation-count workflow

The checked-in [configuration](../../testdata/mutation-count/querygen.yaml),
[scenarios](../../testdata/mutation-count/scenarios.json) and
[contracts](../../testdata/mutation-count/contracts.yaml) compare an indexed-key
update, an unrelated-column update and a Mutation-only replace. From the
repository root, first inspect schema-only intervals, then supply explicit
old images, values and one-row cardinality assertions:

```sh
go run ./cmd/spanner-query-gen explain-plan \
  --config testdata/mutation-count/querygen.yaml --output json --stable
go run ./cmd/spanner-query-gen explain-plan \
  --config testdata/mutation-count/querygen.yaml \
  --mutation-facts-file scenarios.json --output json --stable
```

Both commands are offline. The scenario's `rows: 1` is a caller assertion for
each API, not inferred from the presence of an old image. Each API's fixture
seeds reset its own starting row. Explicitly measure the five target commits
and evaluate the three count contracts on the pinned Omni runtime with:

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config testdata/mutation-count/querygen.yaml \
  --mutation-facts-file scenarios.json --measure-mutation-counts \
  --contracts contracts.yaml --check --summary --output json \
  --drop-created-databases
```

This last command commits the selected fixture writes. The counts are 6 for
the indexed-key update, 3 for the unrelated-column update and 6 for the partial
replace on the [recorded LTS execution](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/mutation-count-feedback-20261112.md#latest-feedback-and-cli-revalidation).
The replace target keeps SQL PLAN status `skipped`; its count contract still
evaluates. These values describe these exact scenarios, not every update or
replace. Managed, Omni and Emulator evidence remains separately identified in
the [verification map](../../knowledge/concepts/mutation-count-analysis.md).

The default machine-readable plan omits heavy audit-only projection
matrix rows. Use `--audit` to include those rows, and `--stable` to omit
volatile audit fields such as verification timestamps from snapshot-oriented
output. In v1alpha, `--stable` keeps semantic fields and removes volatile audit
fields from both default and audit output; it does not freeze every plan field
across v1alpha releases.
Machine-readable YAML output is generated from the same JSON shape with
[`goccy/go-yaml`](https://github.com/goccy/go-yaml)'s `JSONToYAML`, so YAML and
JSON use the same field names, custom JSON marshalers, and `omitempty` behavior.

`plan-report` starts Spanner Omni, applies each referenced Spanner catalog DDL
to a separate database in the same Omni instance, analyzes configured Spanner
queries with `AnalyzeQuery`, and renders human-readable plan trees with
[`spannerplan`](https://github.com/apstndb/spannerplan). It writes Markdown by
default and also supports YAML/JSON for review artifacts. `plan-report` is an
optional Omni-backed workflow, not the primary DDL-first generation path.
Catalog `proto_descriptors` are merged by descriptor file name and passed to
Omni together with DDL, so CREATE/ALTER PROTO BUNDLE setup uses the same proto
definitions as static query analysis; conflicting duplicate definitions fail
before database creation.

For an enum parameter, use its fully qualified type name from the active
proto bundle, such as `examples.user.User.UserType`. The report binds the
first declared enum number, including inside arrays and structs. A proto2
enum can start at a nonzero value. The placeholder is for planning only.
Message-valued parameters remain unsupported by `plan-report`.

Random databases are retained by default on attached endpoints. This avoids
collisions and repeated database deletion operations; it also consumes database
capacity over successive invocations. Use `--drop-created-databases` to delete
only the random databases created by the current command. Previously retained
databases are never automatically evicted. When capacity is exhausted, database
creation is recorded as a catalog/target error; choose cleanup before that point
or remove retained databases explicitly outside this command. A command-owned
container is removed on exit regardless of this client cleanup policy.
Structured reports record the requested policy in `created_database_cleanup`
(`retain` or `drop_created`). Cleanup failures are recorded in the report and
cause a nonzero exit after the artifact has been written.

Cold starts use the runtime pins bundled with the binary, independent of the
config's location or working directory. `--runtime-targets <file>` explicitly
overrides that registry (relative paths use the current working directory).
The file must satisfy the same strict registry validation; invalid overrides
fail before starting Omni. Repository maintainers update the canonical root
`runtime_targets.json`, then run `go generate ./cmd/internal/runtimepins` from the
repository root to refresh its checked bundled copy.

The default LTS runtime stays pinned. `plan-report`, `plan-compare`, and `profile-compare --fixture` accept `--omni-tag` (such as `2026.r5.2`) to select a registered tag within the active registry, and `--runtime-targets FILE` to select a custom registry instead of the bundled one. The two flags can be combined. The host platform determines the digest. On attached PLAN endpoints (`plan-report` and `plan-compare`), only `--omni-tag` is rejected, while `--runtime-targets` remains unused and `--backend-version` continues to assert endpoint identity. `profile-compare` accepts these runtime flags only with `--fixture`.

It depends on Spanner Omni execution-plan support and is intended for review,
testing, and prototyping. Do not treat plan contracts as production performance
guarantees; they are review contracts for a described plan environment.
Use `--stable` for snapshot-oriented output. The current report intentionally
omits host paths, temporary database IDs, and acquisition timestamps; `--stable`
records that stable-output mode was requested while keeping semantic fields such
as backend, config digest, SQL digest, DDL digest, canonical proto descriptor
digest when configured, contract file digest, operator tree digest, and
optimizer pinning status.
For compact structured evidence, use
`plan-report --summary --output json` (or `--output yaml`). Summary mode skips
plan rendering and omits query SQL, variant SQL, operator lists, edges, and
family counts. It retains target identity/status/errors, digests, variant
choices, access paths, environment warnings, and contract results. Contracts
still run against the full in-memory evidence, so `--check` has the same
meaning. Summaries use `report_version: v1alpha-plan-summary-v1` and set every
contract's `stability.replayable_from_report` to false because omitted operator
graphs may be required for re-evaluation. Keep a full report when offline replay
is needed. `--summary` requires JSON/YAML; Markdown retains full plan trees.
Rendering flags have no effect in summary mode. `--stable` alone does not reduce
plan detail. Summary mode reduces rendering and output work, but still acquires
and normalizes plans in memory. It is not a redaction feature: access-path
expressions and errors can retain SQL fragments.
In v1alpha, `--require-optimizer-pinning` checks optimizer options requested by
`plan-report` flags. It does not infer pinning from SQL statement hints, and
`optimizer.effective` is reported as `not_recorded`.
`queries[].optimizer_not_pinned` and `query_optimizer_not_pinned` refer to the
requested optimizer version. With `--optimizer-version=9` alone, the remaining
pinning warning is `statistics_package_not_pinned`; the strict
`--require-optimizer-pinning` gate still requires both fixed values. An empty
database without a statistics package cannot satisfy that strict gate merely
by pinning its optimizer version.
Moving aliases are not pins: optimizer versions `latest`, `latest_version`,
and `default_version`, and optimizer statistics package `latest`, cause
`--require-optimizer-pinning` to fail just like an omitted value.
`--backend-version` and `--backend-image-digest` are identity assertions.
A command-owned Omni cold start records the exact `runtime_targets.json` pin as
`backend_identity.source: runtime_targets`; conflicting flags are rejected.
An attached Omni endpoint preserves those flags as `source: manual`. When an
attached endpoint has no flags, the report records `source: external_unverified`
with version and image digest `not_recorded`. The report never claims
spanemuboost observed a running container image digest.
Top-level `plan-report` status describes artifact production. It does not mean
every query target was successfully planned. Use `target_summary.planned`,
`target_summary.errors`, `target_summary.skipped`, and `queries[].status` for
target-level success. When a query is `error` or `skipped`, only input/error
fields are reliable when present; plan normalization fields are absent and are
not successful plan evidence.

`vet` validates the same plan without rendering code. Text output writes
error, warning and suppression summaries to stderr and keeps stdout empty.
Machine-readable JSON/YAML output writes reports to stdout and keeps stderr
empty unless there is a fatal CLI error.
Planning errors are unsuppressible diagnostics scoped to the affected query or
write, while independent package/catalog failures retain plan scope. A failed
target does not discard later warnings or suppressions. The report is written
before a nonzero exit; successful partial targets do not make generation valid.

`config-schema` prints a JSON Schema for the public v1alpha YAML config. It is
intended for review, editor integration, and CI checks outside this command.
The schema is canonical JSON Schema; `--output yaml` renders that same schema
document as YAML for readability through the same JSON-to-YAML conversion path.
The schema validates the public field set plus kind/operation syntax.
DDL-dependent semantics such as column existence, key inference, unsupported
type projection, and upsert column-set invariants are validated by `generate`,
`check`, `vet`, and `explain-plan` planning.
JSON Schema `uniqueItems` only rejects duplicate whole objects, so semantic
name uniqueness such as `catalogs[].name`, `queries[].name`, `writes[].name`,
binding names, and duplicate scoped parameters is diagnosed by planning.
The latest JSON schema is checked in at
[`schemas/spanner-query-gen.v1alpha.schema.json`](../../schemas/spanner-query-gen.v1alpha.schema.json);
regenerate it with `config-schema --out` when the config shape changes.
The latest `plan-report` output schema is checked in at
[`schemas/spanner-query-gen.plan-report.v1alpha.schema.json`](../../schemas/spanner-query-gen.plan-report.v1alpha.schema.json);
regenerate it with `plan-report-schema --out` when the report YAML/JSON shape
changes.
The separate summary schema is checked in at
[`schemas/spanner-query-gen.plan-summary.v1alpha.schema.json`](../../schemas/spanner-query-gen.plan-summary.v1alpha.schema.json);
regenerate it with `plan-report-schema --summary --out`.
The latest plan contract file schema is checked in at
[`schemas/spanner-query-gen.plan-contracts.v1alpha.schema.json`](../../schemas/spanner-query-gen.plan-contracts.v1alpha.schema.json);
regenerate it with `plan-contract-schema --out` when the contract file shape
changes.

Current root help:

```text
Usage:
  spanner-query-gen <subcommand> [flags]

Subcommands:
  generate       generate Go code from a v1alpha config
  check          verify the configured generated file is up to date
  explain-plan   print the resolved generation plan
  plan-report    analyze configured Spanner queries on Omni and print query plans
  plan-compare   compare one catalog's query plans under two DDL files on one Omni runtime
  profile-compare
                 compare captured profiles or measure paired read-only queries
  vet            validate the resolved generation plan
  config-schema  print the v1alpha config JSON Schema
  plan-report-schema
                 print the plan-report output JSON Schema
  plan-contract-schema
                 print the plan contracts JSON Schema

Use "spanner-query-gen <subcommand> --help" for subcommand flags.
```

Current `config-schema --help` output:

```text
Usage of spanner-query-gen config-schema:
  -out string
        write schema to file instead of stdout; use - for stdout
  -output string
        schema output format: json or yaml (default "json")
```

Current `plan-report-schema --help` output:

```text
Usage of spanner-query-gen plan-report-schema:
  -out string
        write schema to file instead of stdout; use - for stdout
  -output string
        schema output format: json or yaml (default "json")
  -summary
        emit the schema for plan-report --summary
```

Current `plan-contract-schema --help` output:

```text
Usage of spanner-query-gen plan-contract-schema:
  -out string
        write schema to file instead of stdout; use - for stdout
  -output string
        schema output format: json or yaml (default "json")
```

### SQL extraction provenance

To admit fixed SQL, enumerate allowlisted `ORDER BY` branches and use named binds for values while retaining unanalysed gaps and distinguishing substituted SQL.

Pass a config-relative `--extraction-manifest FILE` to display caller-supplied SQL origins and unanalysed source ranges in Markdown, full JSON/YAML, and summary reports. Obtain each expanded `target_id` and `sql_sha256` from a report for the same configuration and comparison options. Origins may reference any expanded report target that carries concrete SQL, including `external_query` inner targets (`query/<Name>#inner`) and DML write targets (`write/<Name>`). Mutation-only writes have no SQL. For example, this manifest declares a replacement in the query `SELECT 1 AS value`:

```json
{
  "version": "v1alpha1",
  "snapshot": {
    "github_repository": "example/sql-workload",
    "commit": "0123456789abcdef0123456789abcdef01234567",
    "as_of": "2026-12-23",
    "branch": "main",
    "branch_head": "0123456789abcdef0123456789abcdef01234568"
  },
  "origins": [{
    "target_id": "query/GetLiteral",
    "sql_sha256": "b8ccac726e885e4bae2a0596e87cc88c5113c16e87c3bdec2ffb0e09e49cb29e",
    "source": "app/store.go",
    "lines": {"start": 18, "end": 22},
    "fidelity": "substituted",
    "reason": "Dynamic projection replaced by a literal"
  }],
  "unanalysed": [{
    "source": "app/store.go",
    "lines": {"start": 23, "end": 27},
    "reason": "Projection chosen at runtime"
  }]
}
```

The optional top-level `snapshot` applies one repository and revision across all origins and unanalysed ranges. Identify the repository with either the `github_repository` (`owner/repository`) shortcut or the mutually exclusive pair `provider` (`github` or `gitlab`) and `repository_url` (an HTTPS project base with host, optional valid port, and `group/project` path, with nested namespaces supported for GitLab only). `repository_url` rejects userinfo, URL escapes in the base, queries, fragments, trailing slashes, and `.git` suffixes. Supply a 40-character lowercase hex `commit` and a caller-supplied `as_of` date (`YYYY-MM-DD`). The CLI never fetches branch history, verifies remote files, lines, or content, or inserts the current date. A different commit alone cannot establish which revision is newer.

Supplying `branch` and `branch_head` together compares `commit` to `branch_head` and emits `extraction.branch_relation` (`matches` or `different`) in `PLAN` JSON, YAML, summary, and `PROFILE` evidence. Reports generate pinned blob links at `commit` with URL-escaped paths and inclusive line ranges — `/blob/<commit>/...#L3-L8` on GitHub (such as `app/store.go#L18-L22`) and `/-/blob/<commit>/...#L3-8` on [GitLab](https://docs.gitlab.com/user/markdown/) — rendered as clickable links in Markdown, and reject conflicting explicit commits or permalinks.

Line-specific snapshot links to `.md` or `.markdown` files (case-insensitive) add `?plain=1` before the fragment for plain-text line views (see [GitHub's permanent-link guide](https://docs.github.com/en/get-started/writing-on-github/working-with-advanced-formatting/creating-a-permanent-link-to-a-code-snippet)). Whole-file links omit `?plain=1`, supplied snapshot links must match generated URLs exactly, and manual links without a snapshot remain query-free.

To span multiple repositories, use separate manifests or manual per-origin links only. Omitting `snapshot` keeps per-origin manual links (including legacy 64-character commits), and summary output still omits `original_sql`. Older preview versions may reject `snapshot`, `provider`/`repository_url`, or generated fields.

`plan report --output markdown` renders origin bullets with clickable HTTPS commit permalinks when supplied. Caller-declared `original_sql` appears in a code block, and summaries still omit it. Individual targets show source locations and optional symbols, linking when available.

Caller-declared `v1alpha1` extraction origins retain the required `target_id`, `source`, `fidelity`, and one digest. Optional fields add `symbol`, `commit` (40 or 64 lowercase hexadecimal characters), `permalink` (HTTPS with the full commit as a path segment, consistent with `commit` when both are supplied), and `original_sql` (explicit source text before expansion or substitution, which must match the registered template when supplied with `template_sha256`). `original_sql` is never executed and appears in full reports, including PROFILE captures. PLAN summaries omit this field. For `verbatim` origins with `sql_sha256`, supplied `original_sql` must hash to that same digest. Omit sensitive text. Origin metadata is never fetched or verified remotely.

For an optional SQL family, an extractor can instead record one origin with
`target_id: query/<Name>` and `template_sha256`. Hash the decoded inline
`sql` value as UTF-8, including marker text and any trailing newline, before
variant expansion. That entry describes the template. Use `sql_sha256` with
a concrete report target when attesting to exact expanded SQL. Each target ID
accepts one origin. The canonical variant uses the same `query/<Name>` ID as
the template. Variants with a distinct ID can have their own exact origins
alongside the template entry.

Use `verbatim`, `enumerated`, or `substituted` for fidelity. A substitution requires a reason. Source names are logical relative paths. Lines are 1-based and inclusive and may include surrounding non-SQL code. Omit `lines` to identify the whole source. A gap can be reported without any SQL target. The command verifies the target and SQL digest, records the manifest digest, and never opens the declared source paths. A passing plan contract applies to the concrete SQL submitted. Fidelity and gaps remain caller attestations; a missing entry provides no coverage information. Existing target counts and contract evaluations retain their meanings.

Current `plan-report --help` output:

```text
Usage of spanner-query-gen plan-report:
  -annotate string
        rendered annotation: seekability (k/N compares backend width with schema key width; prefix coverage is separate)
  -backend string
        runtime backend: omni (default "omni")
  -backend-image-digest string
        attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin digest, for example sha256:<64 hex chars>
  -backend-version string
        attached-endpoint identity assertion, or a cold-start check that must match the configured Omni pin tag
  -check
        evaluate --contracts and fail when a contract is violated
  -config string
        query code generation config file (default "spanner-query-gen.yaml")
  -contracts string
        experimental plan contracts YAML file
  -drop-created-databases
        drop databases created by this command when closing clients; default retains random databases on attached endpoints
  -extraction-manifest string
        config-relative JSON file of caller-declared SQL origins and unanalysed source ranges
  -format string
        spannerplan tree format: current, traditional, or compact (default "current")
  -include-rendered-tree
        in full JSON, also expose the existing plan and variant label as rendered_tree and variant_label
  -index-compare string
        compare the optimizer choice, base table and declared secondary indexes for a registered query or a write/<Name> UPDATE or DELETE
  -index-compare-file string
        config-relative JSON list of --index-compare targets, each with optional table and occurrence selectors
  -index-occurrence int
        1-based occurrence among matching tables in SQL text order for --index-compare
  -index-table string
        physical table name or alias to vary for --index-compare
  -measure-mutation-counts
        commit explicit one-row scenarios only in command-created fixture databases and check CommitStats against intervals
  -mutation-facts-file string
        JSON one-row scenarios keyed by write name and API
  -mutation-indexes-file string
        JSON complete regular-index snapshots keyed by catalog
  -omni-tag string
        cold-start Omni tag from the selected registry (omit to use its default)
  -optimizer-statistics-package string
        Spanner optimizer statistics package to pass to AnalyzeQuery
  -optimizer-version string
        Spanner optimizer version to pass to AnalyzeQuery
  -optimizer-versions value
        compare a comma-separated list of distinct optimizer versions (e.g. 4,5,6), instead of --optimizer-version
  -output string
        report output format: markdown, yaml, or json (default "markdown")
  -require-optimizer-pinning
        fail when optimizer version or statistics package is not pinned
  -require-targets
        fail when no Spanner query targets are available
  -runtime-targets string
        runtime target registry file for cold starts; default uses pins bundled with this binary
  -seek-compare string
        compare SEEKABLE_KEY_SIZE for one registered query name or target ID
  -seekable-key-sizes string
        comma-separated explicit sizes for --seek-compare (default 0,1,2,3,4)
  -stable
        omit volatile metadata from report output
  -summary
        emit a lightweight JSON/YAML summary without rendered plans, SQL, or operator graphs
  -wrap-width int
        maximum rendered plan width; 0 disables wrapping
```

## Inspecting saved plan and profile reports offline

Existing raw plan and profile JSON inputs continue to work. Both inspect commands also read
saved report JSON offline from a file path or stdin (`--input -`), without connecting to a
database, evaluating SQL, or recomputing row equality.

```sh
spanalyzer plan inspect --input summary.json --output markdown
spanalyzer profile inspect --input report.json --target queryName --optimizer-versions 4,9 --output markdown
```

- `plan inspect` accepts saved `plan report` JSON (summary, full, and optimizer matrix).
  `--ddl` applies only to raw plan inputs.
  Full and summary `PLAN` reports preserve producer warnings for cleanup, mutation
  measurement, and rejected index snapshots that cause inspection to fail without
  exposing diagnostics, while matrix output cannot recover unrecorded warnings.
- `profile inspect` accepts saved `profile compare` stdout JSON (single and batch
  comparisons, phases including axes, version matrices, and repeated measurements). Save
  stdout JSON separately because a `--measurement-out` file is a metadata-only receipt
  (inspection returns `metadata_only: true`) with no comparisons.
  Repeated `--fixture` and multiple `--candidate-ddl` runs produce `fixture_matrix` and
  `schema_matrix` wrappers outside this inspector, and older scheduled reports lacking
  required summary evidence are rejected.
- `--target` filters by exact `target_id` or `case_id` while retaining repeated
  occurrences. `--optimizer-versions` selects one or more distinct version numbers using
  the requested version, or the effective version when no request is recorded.

Inspection validates the entire report before applying filters, checking complete cell
coverage, status, phase-zero and first-version anchors, recorded `row_policy` (ordered or
multiset and selected unordered array columns), reported equalities, and per-round
consistency. Incomplete or failed evidence exits nonzero even outside the selected subset.
Skipped `PLAN` targets stay distinct from failures.

JSON and Markdown outputs project per-cell work, full scan targets, seek counts, joins,
aggregates, spool counters, and operators where retained. In Markdown a dash means
unavailable. JSON preserves missing fields or null values separately from measured zeroes.
`PLAN` reports have no effective version or execution counters, and saved projections
cannot restore absent counters or operator text.

For standalone `profile compare --rewrites`, inspection checks the recorded
verdicts for the shared baseline, stability control, and named variants. Raw
mismatch rows stay out of the output. Reported scan counts retain the producer's
definition. Older totals may include batch scans.

In Markdown, inspection preserves recorded totals and adds a separate reference
table for `Join` or `Apply` display names when a matching family counter is absent
or differs from the visible name total. Unrecognized names stay outside physical
families. These entries never add nodes to the totals.

For scheduled measurements, round 1 shows the validated distributions of CPU
time (ms) and rows scanned for all measured rounds on each side. A replayed
baseline reuses earlier samples. Count each observation once.

Pass `--include-predicates` to display potentially sensitive predicate text already stored
in rendered trees beside each rendered operator ID while retaining any sparse node
remapping. Predicate text stays omitted without this flag, and rendered trees exist only
when the original output retained them (use `--include-rendered-tree` when capturing
`PROFILE`). Always check identifiers and predicate text before sharing. Inspection covers
only these recorded report shapes.

## Optimizer version matrix

Pass `--optimizer-versions` to sweep a comma-separated list of two or more distinct positive decimal optimizer versions without leading zeros (preserving the requested order) across `plan report` or `profile compare`. The examples below use illustrative file names.

```sh
spanalyzer plan report --config querygen.yaml --optimizer-versions 4,5,6,7,8,9 --output json --drop-created-databases
spanalyzer profile compare --capture workload.json --fixture fixture.json --optimizer-versions 4,5,6,7,8,9
```

The single-schema preview uses a separate `v1alpha1` envelope (`mode: optimizer_matrix`) and keeps the single-version workflow intact. `--optimizer-versions` is mutually exclusive with `--optimizer-version` and fixed statement-level `OPTIMIZER_VERSION` hints, overrides ambient `SPANNER_OPTIMIZER_VERSION`, and accepts `--optimizer-statistics-package`. Use `--omni-tag` and `--runtime-targets` for cold starts.

- **`plan report --optimizer-versions`** runs on registered Omni targets, sharing one database per catalog and rolling back `PLAN`-only DML. Emits Markdown by default or JSON/YAML (`--output`). Records requested versions only and never infers effective versions or execution counters from `PLAN`. Targets without applicable SQL (such as mutation-only writes) stay visible with status `skipped` and no error code. They do not mark the matrix incomplete. Setup or per-version errors remain failures. Matrix mode rejects `--summary` and `--stable` because the matrix uses its own compact format.
- **`profile compare --optimizer-versions`** emits JSON by default or a compact operator excerpt with `--output markdown`. Run it with `--capture` and either one seeded Omni `--fixture` or one `--database` read target (obtain explicit approval before live database access). Runs both SQL texts per case at every version inside one read-only transaction. A seeded fixture can create a database and commit seed data, and `analyze: true` pins one newly generated statistics package. DML workloads, commit probes, multi-schema or multi-fixture matrices, saved pairs, `--repeat`, `--warmup`, and contract checks are unavailable in this single-schema mode. For a single additive DDL step, see [Compare axes across optimizer versions](#compare-axes-across-optimizer-versions).

In JSON and YAML, `optimizer_matrix.rows[]` records one entry per target and requested version (`PROFILE` also records a one-based `pair_number` and `side` as `baseline` or `candidate`). `plan_nodes_sha256` excludes `execution_stats`, while `operator_tree_digest`, `full_scans`, `spool_builds`, and `spool_scans` summarize plan structure. In `PROFILE`, `rows_scanned` is query-wide, `seek_count` sums only reported scan-node totals (with `scans_reporting_seeks` and per-node `scans[]`), and missing counters remain `null`. Each row records `requested_version`, `effective_version`, `version_matches`, `requested_statistics_package` when specified, and `effective_statistics_package`. Effective version drift is retained as an observation and counted in `optimizer_matrix.version_mismatches`. Unknown effective values stay `null`. Before attributing plan or counter differences to optimizer versions, compare `effective_statistics_package` across rows because an unpinned setting or `latest` can resolve to different packages. Pin a fixed statistics package or enable `analyze: true` on one fixture for controlled sweeps.

In `PROFILE`, `vs_baseline` checks `candidate` against `baseline` at each version, and `vs_first_version` checks each side against itself at the first requested version. A missing anchor is never replaced by a later version. Typed multiset checks include duplicate counts, while `ordered_equal` and `column_names_equal` are diagnostic by default (queries without `ORDER BY` carry no ordering guarantee). Use [SELECT row equivalence](#optional-select-row-equivalence) to require row order or compare named arrays without regard to element order. In an optimizer version matrix, `--equivalence-mode ordered` records `result_order` as a mismatch when the row order changes and sets `complete` to `false` even when `multiset_equal` is `true`. Per-cell errors, result type or multiset mismatches, and fixed statistics package contradictions leave readable partial output with `optimizer_matrix.complete` set to `false` and a nonzero exit status. Setup and statement-hint errors can fail before any cells run. When a runtime rejects an individual version, those cells can fail and leave other cells visible in the partial report.

### Relational operator counts

Each successful `plan report` query (also with `--summary`), each side of a
`profile compare` measurement and each `--optimizer-versions` matrix row includes
`operator_counts` when the plan has relational nodes. Without those nodes the
field is absent.

Each physical `RELATIONAL` node counts once regardless of how often it executes.
`by_display_name` preserves exact display names, including unfamiliar operators. A
wrapper and its input each count once.

Normalized family counters handle middle-dot separators, local and global variants, and
hash versus stream aggregates (plain `Aggregate` requires `iterator_type`). Sorts keep
`sort`, `minor_sort`, `sort_limit`, and `minor_sort_limit` separate, and spools keep
`spool_build` and `spool_scan` separate from `recursive_spool_scan`.

Join and apply families separate `hash_join`, `merge_join`, `push_broadcast_hash_join`,
local `apply_join` (covering `Cross Apply`, `Outer Apply`, and `Apply Join`), `semi_apply`,
`anti_semi_apply`, `distributed_semi_apply`, and `distributed_anti_semi_apply`, while
`distributed_cross_apply` includes `Distributed Outer Apply` and `Distributed Apply`.

In preview JSON, `scan_count` equals `table_scan` plus `index_scan`.
`batch_scan` counts internal batch reads separately. Filter scans, search-index
scans, vector-specific scans and unknown or untyped scans stay out of this total.
Earlier reports that have `scan_count` without `table_scan` counted every
relational `Scan`, including batch inputs.

`full_scans` lists table and index targets marked `Full scan=true` in node
order, preserving repeated targets and empty strings when names are missing.
The optimizer matrix scalar `full_scans` is now the length of this list.
It and both spool counts are null when the plan has no relational nodes.

Markdown excerpts show `tableScan`, `indexScan`, and `batchScan` columns. For example,
an offline plan with one table scan, one index scan, and one `BatchScan` reports two
physical table/index scans and one batch scan. Do not infer rows scanned, RPC counts,
or execution time from plan-node counts.

`plan inspect` and `profile inspect` now emit `operator_counts` directly from structured plan nodes without parsing ASCII trees, and both accept `--output markdown` for a compact operator excerpt such as `spanalyzer profile inspect --input sample.json --output markdown`. `plan report` Markdown output shows the same measurements, and `profile compare --output markdown` projects comparisons, samples, phases, rewrites, and optimizer matrices while retaining reported target names. Use JSON for full diagnostics and unabridged data. The `profile compare` options `--include-rendered-tree` and `--include-diff-values` require JSON.

The normalized `operator_family_counts` used in contracts has its own grouping
rules. Use the physical counts to inspect shape and the PROFILE counters to
measure work.

```sh
jq '.queries[] | select(.operator_counts != null) | {target_id, operator_counts}' plan-report.json
jq '.optimizer_matrix.rows[] | select(.operator_counts != null) | {requested_version, effective_version, operator_counts}' matrix.json
```

## Plan-report investigations

`spanalyzer plan report --output json --include-rendered-tree` adds `queries[].rendered_tree` for successful targets and `queries[].variant_label` (`variant.label`) for variants, preserving existing fields and target IDs. It requires full JSON and rejects `--summary`, Markdown, and YAML. Plain optional Markdown headings include a variant ordinal and readable label, and seek/index comparison headings stay unchanged. Full `PLAN` JSON still includes SQL, so review it before sharing.

`spanalyzer profile compare --baseline before.json --candidate after.json --include-rendered-tree` adds `baseline.rendered_tree` and `candidate.rendered_tree` in JSON after equivalence checks for file pairs, batches, and live workloads across measured samples (excluding warmups). It renders the observation projection via `spannerplan` `PROFILE` tables (rows, executions, total latency), appends reported per-ID CPU and query CPU/elapsed, and adds a sparse-ID legend. Masking can discard unrecognized details, retained identifiers can be sensitive, and rendering during capture adds local work. When a PROFILE tree fails to render because it is invalid or oversized, the comparison fails even if live queries have already executed. On repeated measurements, the top-level side trees reflect the first measured round, and `samples` holds the measured rounds.

Choose the investigation path that matches the question.

1. **Structural `PLAN` and measured `PROFILE`.** Use `PLAN` to inspect access paths. Use completed `PROFILE` results on representative data and bindings to compare scan work and latency. Execution statistics depend on the data distribution and bindings. Check scan counts alongside repeated timings, which can vary with the initial execution state. An omitted `seek_count` appears as `null`. [Spanner ResultSetStats](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/ResultSetStats)
   - Match data distribution, selectivity, bindings, results, effective optimizer and statistics package, and deletion or compaction history before interpreting workload measurements, and label any syntax-only substitute explicitly (measurements provide no runtime performance guarantee).
2. **`PLAN`-only config validation (`vet --plan-only`):** For `PLAN` investigations without generated Go readers, `vet --plan-only` keeps `unnamed-spanner-result-field` and `unsupported-spanner-result-shape` as visible, nonsuppressible warnings while leaving all other `vet` errors strict. Run plain `vet` (and `generate` or `check`) when validating a config for Go reader generation. `plan-report` can acquire structural plans when those reader diagnostics appear.
   - When reading or parsing a referenced Spanner catalog DDL file fails, `spanalyzer vet --plan-only` emits one unsuppressible `planning-error` (`scope` `catalog`, `name` set to the catalog name), exits nonzero, and skips full planning for dependent targets (including BigQuery bindings). JSON and YAML list affected declaration IDs (such as `query/Find` and `write/Save`) in `diagnostics[].not_evaluated`, and text prints a count plus up to three IDs. Valid catalogs retain their own diagnostics, and direct SQL in a blocked catalog still runs config validation plus independent parameter, variant, and syntax checks where possible. Missing descriptor files or semantic schema errors after parsing can still repeat per target. Rerun the command after fixing a catalog. Ordinary `vet` and generation stay unchanged.
3. **SQL extraction fidelity and mixed-script DDL classification.**
   - Run `spanner-analyzer --mode classify_sql --sql-file mixed.sql --output json` to separate DDL for `catalogs[].ddl` from DML and queries for individual inspection. `classify_sql` is syntax-only, so `CREATE TABLE T (K INT64) PRIMARY KEY (Missing)` is classified as DDL but fails when loaded into the catalog. Omitting `PRIMARY KEY` generates a hidden `rowid` (addressable by `SELECT`), while `PRIMARY KEY ()` declares a zero-column key with no generated `rowid`.
   - For each statement containing a single GoogleSQL pipe query (including `ORDER BY`, `EXTEND`, `LEFT JOIN`, and `UNION ALL`, also inside `WITH`), `classify_sql` and `profile compare` workload pairs can fall back to a syntax-only parser that preserves source spans and optimizer hint checks while rejecting write or export pipes, without widening `observe plan`, proving runtime validity, or making constructed SQL trusted input. The fallback accepts `SELECT`, `WHERE`, `AS`, `LIMIT`, `ORDER BY`, joins, set operations, `EXTEND`, `AGGREGATE`, `DISTINCT` and `SET` pipes. It rejects other pipe operators and `FOR UPDATE`.
   - Expand finite dynamic SQL sets with `sql_choice` (including identifiers sharing one result row type) and fixed sort clauses with `orderby_choice`. Mark open-ended fragments as `unanalysed` source ranges, and split distinct result shapes or `INSERT` column lists into separate targets.
   - Record changes to the SQL during extraction. Substituting `ORDER BY 1` on `SELECT Amount, Id ...` orders by `Amount` even when the application orders by `Id`. That substitution can add, remove, or alter a `Sort`, so record it and any `unanalysed` ranges before interpreting a plan.
   - When updating an existing note, write generated output to a separate file and validate both the existing YAML frontmatter and the updated body before replacing the note. [Classify a mixed SQL file](../spanalyzer/ANALYZE.md#classify-a-mixed-sql-file) | [Closed SQL choices](#closed-sql-choices) | [SQL extraction provenance](#sql-extraction-provenance)
4. **Application-owned mutation commit boundaries and prewrite `SELECT`s.**
   - Per-operation `mutation_counts` depend on schema and row facts, while the application defines which writes (including Mutation API batches) share a transaction and commit boundary. Group Mutation API calls by the application's actual commit and supply the full transaction to `spanner-analyzer --mode mutation_count --mutation-transaction-file`.
   - Report application-instrumented Mutation API calls per transaction separately from `CommitStats.mutation_count`.
   - A non-returning `INSERT` has no query row type. Capture non-returning DML in an owned `profile-compare` workload, and register queries (including any prewrite `SELECT` executed before buffering a `Mutation`) as `plan-report` targets to inspect their scans. [Runnable mutation-count workflow](#runnable-mutation-count-workflow) | [Mutation-count analysis](../../knowledge/concepts/mutation-count-analysis.md)

In `plan-report` output, `outer_guard` (values supplied outside the scan) and `exclusion` (excluded key values) do not contribute an equality to `leading_equality_prefix`. For a base-table lookup, `physical_source_index_scan` identifies the same-table secondary-index scan when every primary-key operand is accounted for and at least one traces to that index. The scan can also carry `self_join_input`. To vary the index for a single table occurrence in a query, pass `--index-compare` with `--index-table` (name or alias) or the 1-based `--index-occurrence` among matching physical references. [Logical access paths](PLAN_CONTRACTS.md#logical-access-paths-and-predicates) | [Compare index choices](#compare-index-choices)

For expressions such as `TIMESTAMP_ADD(ts, INTERVAL Id MINUTE)`, `plan-report` can
recover index and seek comparisons and relationship counts when the parser
rejects the interval operand at a recognized date part. It temporarily treats
the operand as a parenthesized expression for inspection, preserving source
positions and nested references. Hint variants retain the original `INTERVAL`
expression. Spanner validates operand types. Comparisons still require one
statement.

Treat specific plan shapes as observations of a given schema, hint, and runtime rather than universal optimizer rules inferred from uniqueness or a predicate alone. On Omni `2026.r4-lts.3` (optimizer version 9), we observed:

- **Apply join:** both plans forced `_BASE_TABLE` on the outer table. Equality on a nullable column indexed by a unique index remained a residual predicate and produced non-batched `Cross Apply`. The counterpart with a non-unique index produced `Create Batch` and `BatchScan`.
- **`MAX(Low)`:** an ascending index on `(Low, High)` produced an `IndexScan` and `Aggregate` without `Limit`, whereas `(Low DESC, High)` included a `Limit`.
- **`ORDER BY Low DESC LIMIT 1`:** the ascending `(Low, High)` index used `Sort Limit`, whereas the descending `(Low DESC, High)` index used `Limit` without `Sort`.

Recheck these shapes when changing schemas, hints, or optimizer versions. The Spanner documentation describes how an index in the desired sort order can make frequent reverse-order reads more efficient. [Secondary indexes](https://docs.cloud.google.com/spanner/docs/secondary-indexes) | [Plan-shape pitfalls](PLAN_CONTRACTS.md#plan-shape-pitfalls-for-contract-authors)

A non-covering index can read each matching row twice, once in the index and once in the base table. We observed `SELECT Id, Seq, Payload FROM SampleItems WHERE Seq > @bound ORDER BY Seq` with the base table and `BySeq(Seq)` forced in turn on a 1,000-row table in the same read-only transaction on Omni `2026.r4-lts.3` (optimizer version 9), comparing 1% selectivity (`@bound = 990`, 10 rows) and 90% selectivity (`@bound = 100`, 900 rows) where `profile-compare` confirmed matching ordered results within each pair. See the [workload format](#compare-captured-profile-results) and [reproduction fixture](../internal/querycli/profile_capture_omni_test.go).

| `@bound` | Selectivity | Rows | Baseline `rows_scanned` | `BySeq` `rows_scanned` |
| --- | --- | --- | --- | --- |
| `990` | 1% | `10` | `1000` | `20` (`10 + 10`) |
| `100` | 90% | `900` | `1000` | `1800` (`900 + 900`) |

## Compare index choices

Run `plan-report --config querygen.yaml --index-compare QueryName` to compare the optimizer choice, `_BASE_TABLE`, and each declared regular secondary index for a registered Spanner GoogleSQL `SELECT` (including `WITH` CTEs, derived tables, correlated subqueries, and `UNION` queries) or `UPDATE`/`DELETE` (`PLAN`-only) statement:

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config querygen.yaml --index-compare ListOrders --optimizer-version 9
```

Pipe queries, `FOR UPDATE`, nested DML, and `INSERT` are outside the supported comparison shapes.

A registered DML write can be selected with an explicit target ID such as `--index-compare write/UpdateLabel`. A bare name selects a query. Only `update` and `delete` writes with a DML `PLAN` target are supported. The report records `write/<Name>` in `index_comparison_target`, while each variant keeps the `write` scope and write parameter bindings under a distinct `write/<Name>/variant/...` `target_id` and runs as a `PLAN`-only DML request in a transaction that always rolls back. Use `--seek-compare` for reads. Mutation-only writes have no SQL plan. Index comparison also excludes `insert` and `upsert` (which emits `INSERT OR UPDATE`). `FORCE_INDEX` does not change a write's mutations, so every variant reports the selected write's static `mutation_counts`, including `--mutation-facts-file` and `--mutation-indexes-file` inputs. `--measure-mutation-counts` cannot be combined with `--index-compare`.

When a statement contains a single physical table occurrence, `--index-compare QueryName` selects it automatically. If more than one physical table occurrence matches, `--index-compare` fails by default instead of guessing:

- Pass `--index-table NAME_OR_ALIAS` to filter matched physical table occurrences by SQL alias or physical table name.
- Pass `--index-occurrence N` (1-based in SQL source order among the matched physical table occurrences) to pick one occurrence when the same table or alias appears multiple times, such as across `UNION` branches, self-joins, or correlated subqueries.
- CTE references and implicit array paths are excluded from occurrence matching; only physical table references are candidates for `FORCE_INDEX` rewriting.

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config querygen.yaml --index-compare UnionTracks \
  --index-table t --index-occurrence 2 --optimizer-version 9
```

For example, with a query such as:

```sql
SELECT OrderId, Region, RecordedAt, Status
FROM Orders
WHERE Region = @region AND RecordedAt >= @start AND Status = 'ACTIVE'
```

each variant requests a structural `PLAN` with the same query parameters (`UPDATE` and `DELETE` run `PLAN`-only without committing) and surfaces declared key positions alongside scan-owned `seek_key_predicates`, `leading_equality_prefix`, and scan-local `residual_conditions`, while leaving unavailable key metadata or `unknown` conjunct classifications explicit and keeping rejected index hints visible as error rows alongside successful plans.

Every comparison variant, including `optimizer`, is rendered from the parsed SQL AST with only the selected occurrence's `FORCE_INDEX` hint varied and its own per-variant SQL hash. Predicates on an implicit primary-key suffix have no declared index `key_position`.

In JSON and YAML reports, `physical_source_index_scan` identifies the unique
same-table secondary index supplying at least one primary-key lookup operand
when every primary-key operand is accounted for (either traced from that index
scan or matched on a remaining parameter or literal for which the index scan
proves the same equality). An upward walk to locate the Apply owning a `Map`
branch permits `Local Sort Limit` and `Local Hash`/`Stream Aggregate` wrappers
without forwarding output slots for provenance. A scan can also carry a logical
`relationship_hint`, including `self_join_input`. Use
`logical_table_reference_count` to see how often the table occurs in the
statement when the references are visible. A scalar subquery or two `UNION`
branches can each produce a count of two. If the optimizer eliminates a
join to a declared table, the remaining scans can still report their
logical annotations. The report also resolves CTEs, simple pipe queries, and
`UPDATE`/`DELETE` targets. CTE reuse can leave the logical count unavailable.
Read the physical source on its own when the logical relationship is
ambiguous.
The warning `foreign-key-join-not-scanned` appears when a query joins a child
and parent table on exactly the column pairs of a foreign key, but the plan
scans only the child. A query meant to check that the rows match can then
depend on the constraint instead of the stored parent rows. The warning reports
the SQL and the scans. It does not prove why the parent scan is absent. An
unused parent in a `LEFT JOIN`, for example, may need only a unique parent key.
No warning appears if the plan omits the child scan too, so its absence does
not show that a check read both tables. To audit the data, read the key columns from
each table separately at one timestamp and compare the pairs in the client.
See the attribution rules in [scan relationships](PLAN_CONTRACTS.md#logical-access-paths-and-predicates).
For latency and rows read, use `PROFILE` on
representative data and `profile-compare` for captured reads.

### Compare indexes for a group of targets

Use `--index-compare-file` to compare the optimizer choice, `_BASE_TABLE`,
and declared regular secondary indexes across multiple registered targets in
one Omni process. Targets in the same catalog share a database for the run.
Save a config-relative JSON file such as `index-targets.json`.

```json
{
  "version": "v1alpha1",
  "targets": [
    {"target": "FindPayload"},
    {"target": "FindID", "table": "Samples", "occurrence": 1}
  ]
}
```

```sh
spanner-query-gen plan-report --config querygen.yaml \
  --index-compare-file index-targets.json --optimizer-version 9 --output json
```

Each entry uses the single-target selector rules, including `write/<Name>`
for supported writes. Use the file in place of the single-target index flags,
and run seek-size comparisons and mutation measurements separately. The
report records `input.index_compare_file_sha256` and groups
the variant IDs under `index_comparison_targets`.

### Compare baseline and candidate plans (`plan-compare`)

`plan-compare` compares isolated baseline and candidate DDL schemas using the query declarations and typed parameters in `querygen.yaml`. Use `--output markdown` for a condensed report. Add `--stable` to omit per-target error detail from diffs.

```sh
spanner-query-gen plan-compare --config querygen.yaml --catalog app \
  --baseline-ddl baseline.sql --candidate-ddl candidate.sql \
  --optimizer-version 9 --drop-created-databases --output markdown --stable
```

JSON remains the default. JSON and YAML support `--summary` to reduce the
nested side reports. Markdown shows each target's status, scans on both sides
and access-path equality alongside the input, runtime and optimizer settings.
`--stable` omits free-form errors from all three formats, including nested
reports. It retains each failure status.

The report records the DDL digests and aligns the plans by target ID. Each
side includes a SQL digest and a digest of the bound parameter names and
declared types. The planner supplies the synthetic values used by
`plan-report`. Check the per-target status for operator tree changes,
missing targets, per-side errors, and analysis mismatches. For comparable
plans, `access_paths_equal` checks normalized access paths separately.

For example, on Omni `2026.r4-lts.3` with requested optimizer version 9, adding
`CREATE INDEX SamplesBySeq ON Samples(Seq) STORING (Payload)` to a table keyed
by `Id` changed `SELECT Payload FROM Samples WHERE Seq = @seq` from a base-table
scan to an index scan. The corresponding lookup by `Id` kept its plan.

### Choosing between empty `PLAN`, seeded `PROFILE`, and `CommitStats`

- **Analyzer and empty `PLAN` (`plan-report`, `plan-compare`):** The analyzer derives result row types, while empty `PLAN` establishes query scope, planned access paths, predicate placement (seek, residual, and scan conditions), and planned join/scan structure without requiring realistic data volume.
- **Seeded `PROFILE` (`profile-compare`):** Measures actual `rows_scanned`, CPU, and elapsed-time distributions at fixed bindings and data volume.
- **`CommitStats` (`--measure-commit-stats`):** Measures committed mutation units as an index-maintenance proxy when both sides execute the same DML and affect the same number of rows.

#### Practical workflows and authoring rules

1. **Analyze a pre-write `SELECT` with `plan-report`:** Check planned access paths and predicate placement (with result types from the analyzer) before pairing or executing write paths.
2. **Decide whether to pin an index on seeded data:** Run `profile-compare` across both low and high fractions of rows matching to compare actual `rows_scanned`, CPU, and elapsed distributions before forcing an index hint.
3. **Authoring boundaries:** Restrict dynamic `ORDER BY`, table, or projection names to a finite authorized list, use separate query names for genuinely different row shapes, and keep DDL files separate from mixed DML workload or seed files.

## Compare seekable key sizes

Choose a registered Spanner GoogleSQL SELECT with one direct table reference
and an explicit table `FORCE_INDEX` hint. For example, register
`SingersInRange` with this SQL:

```sql
SELECT SingerId, FirstName, LastName
FROM Singers@{FORCE_INDEX=SingersByFirstLastName}
WHERE FirstName >= 'A' AND FirstName < 'C'
  AND LastName >= 'M' AND LastName < 'T'
  AND SingerId BETWEEN 2 AND 5
```

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config querygen.yaml --seek-compare SingersInRange \
  --seekable-key-sizes 0,1,2,3,4 --optimizer-version 9
```

The comparison always starts with the size omitted while keeping
`FORCE_INDEX`. It then tests the listed sizes (default `0,1,2,3,4`, allowed
values `0` through `16`). All variants retain the query's other hints, typed
plan-report parameter values, and optimizer options. A query name uses its
canonical SQL shape. To select another registered shape, pass its exact
`target_id` from an ordinary plan report. The omitted-size row keeps that
target ID. When using `--contracts` with a comparison, select contracts
for the reported targets. Contracts for queries outside the comparison
will be reported as not evaluated.

Markdown includes a table with each requested and reported size, condition
columns by scan, and the owners of `Split Range` edges. The full plans below
the table contain the condition expressions. JSON and YAML include a
`seek_comparison` object per variant with the source target ID, fixed index,
requested size (`null` for omitted), and any gRPC error code. An error stays
on the variant that produced it. This uses Omni `AnalyzeQuery` to obtain
structural plans. Runtime counters and latency require `PROFILE`.

## Minimal Config

The first example is Spanner-only on purpose. BigQuery, `EXTERNAL_QUERY`,
external datasets, DTO sharing, and suppressions are separate features shown
later.

```yaml
version: v1alpha

go:
  package: querydemo
  out: querydemo.sql.go

emit:
  spanner:
    mutations: true
    dml: true

catalogs:
- name: app
  kind: spanner
  ddl: schema/spanner.sql

queries:
- name: ListSingers
  catalog: app
  kind: table
  table: Singers
  result:
    struct: SingerRow

writes:
- name: UpdateSingerName
  catalog: app
  table: Singers
  operation: update
  input: SingerWrite
  key:
  - SingerId
  update:
    columns:
    - FirstName
    - LastName
```

`catalogs` are analyzer inputs. `kind: spanner` and `kind: bigquery` default to
GoogleSQL; only non-default dialects need `dialect`.

`emit.spanner.query_methods` and `emit.bigquery.query_methods` are reserved for
future generated client-wrapper method surfaces and are rejected in v1alpha.
Basic query free functions are generated from `queries[]` without those flags.

Query entries use `kind` as a discriminated union. Supported query kinds are
`sql`, `table`, `index`, and `external_query`. Raw BigQuery SQL containing
`EXTERNAL_QUERY(...)` is rejected in v1alpha config; use
`kind: external_query` so the inner SQL and connection mapping remain
reviewable. `result.cardinality` defaults to `many` and drives generated query
free functions. v1alpha query cardinality supports row-returning `one`,
`maybe_one`, and `many`, plus DML-oriented row count and row-set modes used by
the current generated runtime surface. A future `commands` surface may replace
or refine the DML shape, but it is not required for the current v1alpha
implementation.

Spanner queries with `many`, `one`, or `maybe_one` cardinality use Go readers
that decode by name. Every output column and nested struct field needs a name.
A projected column such as `Id` already has one. Give unnamed expressions an
alias, for example `COUNT(*) AS total`, including expressions in
`ARRAY(SELECT AS STRUCT ...)` and the first branch of a `UNION ALL`.
Spanner drops top-level names beginning with `$` from result metadata.
`vet`, `generate`, and `check` identify the unnamed field by position. This error cannot be suppressed or downgraded.
`plan-report` can still inspect the SQL. [Runtime examples](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/unnamed-generated-reads-20261203.md).

The same typed Spanner readers (`many`, `one`, and `maybe_one`) also reject
top-level result shapes that managed Spanner does not return. They report
`unsupported-spanner-result-shape` before `unnamed-spanner-result-field`. Like
the unnamed-field error, it fails `vet`, `generate`, and `check` and cannot be
suppressed or downgraded. An alias cannot fix a top-level `STRUCT` column.
Project its fields as separate named columns, such as `s.x AS x`, or return
`ARRAY(SELECT AS STRUCT ...)`. A query whose final resolved result is a value
table must select named columns instead. This includes a top-level
`SELECT AS VALUE` or `SELECT AS STRUCT`, a set operation whose first branch is
a value table, and a pipe that ends in `SELECT AS VALUE`. Use
`SELECT expr AS name` for a scalar. For a struct, flatten the fields, for
example `SELECT v.a AS a FROM (SELECT AS STRUCT ...) AS v`. Value tables
remain allowed inside subqueries, in later set-operation branches and in
non-final pipe stages. The check follows managed Spanner and Omni; the
Emulator accepts top-level scalar value tables. Raw `spanner-analyzer`,
BigQuery, `row_set` DML iterators and `plan-report` are unchanged.
`plan-report` still plans the config and records Spanner's own errors for each
target.

`unsupported-spanner-result-shape` also rejects any bare `STRUCT` field inside
an `ARRAY<STRUCT>` result across additional array levels, even when the array
is empty, whereas nested `ARRAY<STRUCT>` fields built with
`ARRAY(SELECT AS STRUCT ...)` (for example
`ARRAY(SELECT AS STRUCT ARRAY(SELECT AS STRUCT 1 AS id) AS children)`) remain
allowed. As with top-level scalar value tables, this matches managed Spanner
and Omni, while the Emulator accepts those nested `STRUCT` subquery shapes.
Expression-level failures on structurally valid `ARRAY<STRUCT>` types, such as
struct-literal array constructors (`[STRUCT(...)]`) or nullable expressions
like `CAST(NULL AS ARRAY<STRUCT<...>>)`, are distinct and remain outside this
type check.

Use `queries[].params` when the analyzer needs explicit parameter types, such
as ambiguous parameters, ARRAY/STRUCT parameters, or separated BigQuery outer
and Spanner inner SQL scopes. `params` is analyzer type input, not generated
method signature customization. Regular `sql`, `table`, and `index` queries
omit `scope`; `external_query` params may use `scope: inner` or `scope: outer`
when the same parameter name could appear in both SQL scopes.
`params[].type` is parsed as a GoogleSQL type expression such as `INT64`,
`ARRAY<INT64>`, or `STRUCT<...>`. Invalid or analyzer-unsupported type
expressions are planning errors.

Generated Spanner `table` and `index` shorthand queries include deterministic
`ORDER BY` clauses by default because Spanner does not guarantee result order
without one. Omitted `order_by` means `key`: `table` queries order by the
table primary key, and `index` queries order by the index key columns plus the
base table primary key columns with duplicates removed. Use `order_by: none`
on a generated query when that ordering would block a desired query plan
optimization. Explicit `sql` and `external_query` entries own their SQL text
and cannot use `order_by`.

For Spanner `index` shorthand over a `NULL_FILTERED` index, generated SQL adds
`IS NOT NULL` predicates for every nullable index key column, including columns
also constrained by generated key-prefix equality predicates. This matches
Spanner's `FORCE_INDEX` requirement that the query exclude rows omitted from
the null-filtered index.

Generated Spanner queries are covered by a command-package emulator integration
test using [`spanemuboost`](https://github.com/apstndb/spanemuboost). Keeping
this test under `cmd/spanner-query-gen` keeps generator-specific runtime
dependencies out of the root analyzer package test graph. Cloud Spanner
Emulator rejects forced indexes created with the `CREATE NULL_FILTERED INDEX`
clause when source key columns are nullable, without analyzing query predicates.
This is true even when the forced-index query itself has `WHERE key IS NOT NULL`
predicates. The test starts the emulator gateway with
`--disable_query_null_filtered_index_check`, which has been available since
Cloud Spanner Emulator v1.5.7, so generated production SQL can run without
emulator-specific query hints.

An optional Spanner Omni check uses the same generated queries and original
`CREATE NULL_FILTERED INDEX` DDL without the emulator-specific startup flag.
It also uses Omni query plans to verify that the generated index query avoids
a Sort node, while an intentionally different ordering does require Sort.
This check is split behind an extra build tag and environment variable because
Omni is experimental and has heavier host/container requirements.

Run it locally with:

```sh
go test -tags=integration -run '^TestIntegration' ./cmd/internal/querycli
```

Run the optional Omni check with:

```sh
SPANEMUBOOST_ENABLE_OMNI_TESTS=1 go test -tags='integration omni' -run '^TestIntegration.*Omni' ./cmd/internal/querycli
```

To avoid booting a new Spanner Omni container on every test run, start a shared
runtime with [`spanemuboost serve`](https://github.com/apstndb/spanemuboost) and
point Omni integration tests at it:

```sh
spanemuboost serve omni --endpoint-file /tmp/omni-endpoint.json
SPANEMUBOOST_ENDPOINT_FILE=/tmp/omni-endpoint.json \
  SPANEMUBOOST_ENABLE_OMNI_TESTS=1 \
  go test -tags='integration omni' -p=1 -parallel=1 ./cmd/internal/querycli
```

Omni integration tests use `querygenOmniRuntime`, which attaches to the
published endpoint when `SPANEMUBOOST_ENDPOINT_FILE` or `SPANEMUBOOST_OMNI_URI`
is set and otherwise falls back to testcontainers. When an Omni endpoint is
configured, the Docker health check is skipped so tests can run without a local
container runtime.

`plan-report` retains invalid SQL targets as errors while collecting other
queries. It acquires all optional SQL variants, DML queries configured with
`result.cardinality: row_count` or `row_set`, and generated DML write helpers.
DML collection is PLAN-only and explicitly rolls back. `row_count` needs no
result struct; other result modes retain their row-struct requirement.

Full `plan-report` output traces sort keys, STRUCT fields, and materialized CTEs. See [reference origins](PLAN_CONTRACTS.md#tracing-sort-keys-and-struct-fields) when a variable has no exact match or has multiple candidates.

Reports and CEL expose scan-local `access_paths` with seek and residual
expressions, proven local column references, and catalog key facts. Full and
summary JSON and YAML reports also list each condition's
`unresolved_references` together with optional `reference_candidates` for
unique exact scalar output-link matches in the plan. Pass `--annotate seekability` to format positive
range-key metadata as `k/N` against the effective key width, including
implicit primary-key columns on regular secondary indexes. This `k/N`
annotation compares widths and does not prove prefix coverage, so a full-width
value such as `2/2` can appear when only one scan-local key column is proven.
See [Plan Contracts](PLAN_CONTRACTS.md#logical-access-paths-and-predicates)
for scoped checks, variant IDs, and the partial-report boundary.

`plan-report` uses the same Omni plan source for review artifacts. It also
attaches to `SPANEMUBOOST_ENDPOINT_FILE` or `SPANEMUBOOST_OMNI_URI` when set:

```sh
go run ./cmd/spanner-query-gen plan-report \
  --config testdata/querygen.yaml \
  --output markdown
```

Abridged report with the operator table omitted for brevity.

````markdown
# Spanner Query Plan Report

- Report version: `v1alpha-plan-report-v1`
- Status: `ok`
- Backend: `omni`
- Config SHA-256: `...`
- Plan source: `analyze_query` via `spannerplan`
- Format: `current`
- Render mode: `plan`
- Contract evaluation mode: `none`
- Included targets: `1`

## GetLiteral

- Target ID: `query/GetLiteral`
- Catalog: `app`
- Scope: `query`
- Kind: `sql`
- Status: `ok`
- SQL SHA-256: `b8ccac726e885e4bae2a0596e87cc88c5113c16e87c3bdec2ffb0e09e49cb29e`
- DDL SHA-256: `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`
- Operator tree SHA-256: `...`
- Operator families: `serialize_result`, `unit_relation`

```sql
SELECT 1 AS value
```

```text
+----+------------------------+
| ID | Operator               |
+----+------------------------+
|  0 | Serialize Result <Row> |
|  1 | +- Unit Relation <Row> |
+----+------------------------+
```
````

## Observe GoogleSQL without replay

These preview commands inspect GoogleSQL workloads without replaying sample
text. `observe mask` runs offline without credentials. For `observe capture`
and `observe plan`, use a private directory, least-privilege credentials and an
authorized database. Set `DB` to `projects/P/instances/I/databases/D`. Check
`SPANNER_EMULATOR_HOST`, which redirects the client, and keep secrets out of
command-line arguments. Both live commands accept `--database-role ROLE`.
The first read in a low-priority read-only transaction checks
`INFORMATION_SCHEMA.DATABASE_OPTIONS` for GoogleSQL. The command gives the
connection and reads a shared 60-second deadline. Native Cloud Monitoring
export is disabled for this client. The official Emulator is unsupported for
capture because the required system views and columns can be missing.

Review masked files locally before sharing. Server-side records may contain
sensitive literals. Identifiers, timings and fingerprints can remain in the
output. Treat masked SQL as display text. Offline inputs must be GoogleSQL.
Different quoting rules in other dialects can expose literals.

### Offline masking

```sh
umask 077
printf '%s\n' "SELECT 'example', 42" | spanalyzer observe mask --input -
spanalyzer observe mask --format profile --input saved-stats.json > masked.json
spanalyzer plan inspect --input masked.json
```

`observe mask` (8 MiB max) defaults to GoogleSQL text, strips comments, hides
literals, and stops at the first lexical fault, returning
`text` and `incomplete` without full parse checking. `--format profile` takes plan
or stats JSON (including decoded `QUERY_PROFILE`), keeping topology, simple
identifiers, masked predicates, and selected metrics while omitting raw SQL, rows,
bindings, advice, and arbitrary metadata. Known predicates are rebuilt from
linked scalar nodes. Unrecognized descriptions become `?` and may lose their
classification during inspection. Check the `unit` field on execution metrics
before comparing numeric values.

Both `observe mask --format sql` and `observe capture` (`query_stats.rows[].sql`)
preserve the original spelling of quoted and unquoted identifiers, including
backticks, non-ASCII characters and escapes. Review these names before sharing.
Both modes mask string, byte and numeric literals and the contents of
`@{...}` hints. Identifiers inside other braces, including graph property
names, remain visible. When a server sample is truncated, `capture` marks
it incomplete and masks the token at the cut.

Both SQL mask modes apply the same boundary rules.

- Outside literals, quoted identifiers and comments, masking stops at a macro
  reference such as `$1`, `$name` or `$$name`. It replaces the remaining text
  with `?` and sets `incomplete`. Inside a hint the existing placeholder
  suffices. A bare `$` remains visible on complete input.
- If a truncated sample ends with `?::`, `::` or `**`, `capture` hides the
  entire operator. For example, `a?::` becomes `a?`. Whitespace and comments
  separate tokens.
- A name immediately after `@@` keeps its spelling, even in `@@true`.
  A cut at the end of that name hides it, so `@@tr` becomes `@@?`.
- A numeric `0x` or `0X` without a hex digit stops masking and sets
  `incomplete`. At a known cut just after the `x` or `X`, `capture` treats
  the prefix as one hidden number. A field such as `t.0x` stays visible.

The default `--sql-mask strict` also masks `TRUE`, `FALSE` and `NULL`.
Use `--sql-mask structural` to retain these values and include
`"sql_mask":"structural"` in the masked SQL object. Strict mode still omits
`sql_mask`, so older files that hid quoted names and newer files that retain
them have the same format. Server-side fingerprints and `PROFILE` outputs
stay unchanged.

```sh
printf '%s\n' 'SELECT `Id` FROM `Events` WHERE `Removed` IS NULL AND `Active` = TRUE AND `N` = 12' \
  | spanalyzer observe mask --sql-mask structural --input -
# Masked SQL becomes SELECT `Id` FROM `Events` WHERE `Removed` IS NULL AND `Active` = TRUE AND `N` = ?
```

### Bounded capture

```sh
spanalyzer observe capture --database "$DB" --interval minute --limit 20 > snapshot.json
jq '[.query_stats.status, .query_profiles.status, .index_columns.status]' snapshot.json
if jq -e 'first(.query_profiles.rows[].profile | select(. != null))' snapshot.json > sample.json; then
  spanalyzer profile inspect --input sample.json
fi
```

Check section statuses first and skip `profile inspect` when empty.
`observe capture` writes a `v1alpha1` snapshot. Each section has a `rows` array.

| Section | What to check |
| --- | --- |
| `query_stats` | Masked `TEXT`, `TEXT_TRUNCATED`, execution counts, average CPU, optimizer versions and statistics packages from `QUERY_STATS_TOP_*` |
| `query_profiles` | Sampled `QUERY_PROFILE` objects from `QUERY_PROFILES_TOP_*`, which has no `TEXT_TRUNCATED` |
| `index_columns` | Current role-visible primary and regular indexes from `INFORMATION_SCHEMA`, even for a historical window |

`--interval` takes `minute`, `10minute` (default), or `hour` over six completed
buckets `(after, through]`. Pass an aligned RFC3339 `--end` for an inclusive
upper bound. The newest bucket comes first. Within each bucket, statistics
rank by estimated total CPU and profiles by latency. `--limit` applies to each
`TOP` section across the whole window (1–100, default 20).

- `ok` and `empty` describe the visible rows. The `TOP` views may lag, omit work
  or include observation queries. Retain interval and signed string fingerprints.
  A request tag can group distinct SQL under one fingerprint. Check `tagged`
  before associating samples with statistics.
- `partial` flags incomplete text or an omitted payload. Stats omit `sql` for
  missing or oversized text. When a truncated `TEXT` sample splits a UTF-8
  character at the end, `capture` trims only that incomplete trailing
  sequence, masks the valid prefix, and leaves `sql.incomplete` true while
  rejecting other invalid UTF-8 as `?`. Check `sql.incomplete` and `omitted`
  even under `limited`. Caps are 64 KiB per SQL text, 1 MiB per profile,
  10,000 index columns and about 8 MiB of rows per section.
- `limited` means a row or section byte cap cut the result short. The newest
  bucket alone can fill the limit and leave older buckets unseen.
  `denied` or `error` discards that section's rows and exits 1 while preserving
  available sections. A failed dialect check writes no snapshot. Check
  `spanner_sys_reader` for fine-grained access without escalating privileges.

A null ordinal on a named regular index column indicates a stored column.
`spanner_is_managed` alone cannot identify the foreign key. Use
`schema inspect --predict-backing-indexes` for predictions.

### Export masked SQL to PLAN and PROFILE inputs

`spanalyzer observe export` converts a local masked observation into a `PLAN`
config or a `PROFILE` workload offline without opening a database or executing
SQL. Pass `--input FILE` (or `-` for stdin) pointing to `observe mask` SQL JSON or
`observe capture` JSON, adding `--row N` to select a one-based `query_stats` row
from a capture. Only a single non-locking GoogleSQL `SELECT` is accepted.
Incomplete or truncated observations, hidden hints, malformed masks, and
conflicting parameter names are rejected.

Pass `--parameterize` to replace anonymous `?` tokens in order with `@mask1`,
`@mask2`, and so on, and supply typed entries through `--bindings FILE`. Existing
named parameters also require entries in `--bindings`, and unsupported
literal-only positions require manually prepared input. `--target plan --ddl
t.sql` writes a `v1alpha` config in JSON syntax accepted by `plan report
--config`, `vet`, and `codegen explain`, resolving the relative DDL path against
the saved config. `plan` requires only parameter types and omits sample values.
`--target profile` writes a `v1alpha1` workload for `profile compare --capture`
with identical baseline and candidate queries so you can edit the candidate before
comparing. `profile` requires typed sample values and writes them into the
workload.

Export rejects queries where an anonymous parameter is an entire `GROUP BY` or
`ORDER BY` item because it could represent a positional ordinal. Restore those
queries manually using the known column positions. Repeated literals in the
source query become separate parameters. When `IS NULL` predicates matter,
use `--sql-mask structural` during `observe mask` or `observe capture` only
if it is safe to retain `TRUE`, `FALSE`, and `NULL`.

Neither target reconstructs the original literal values. Exported files retain SQL
identifiers and `profile` sample values, so review them before sharing. Shell
output redirection can truncate an existing file even when a command fails, so
write each step to a fresh private file. Prefer closed SQL alternatives for
dynamic query branches, and observe runtime shapes separately for open-ended
projections.

```sh
work="$(mktemp -d)"
printf '%s\n' 'CREATE TABLE T (Id INT64 NOT NULL) PRIMARY KEY (Id);' > "$work/t.sql"
printf '%s\n' '{"mask1":{"type":{"code":"INT64"},"value":"5"}}' > "$work/sample.json"
printf '%s\n' 'SELECT Id FROM T WHERE Id = 42' \
  | spanalyzer observe mask --format sql --input - > "$work/masked.json"

spanalyzer observe export --input "$work/masked.json" \
  --parameterize --bindings "$work/sample.json" \
  --target plan --ddl t.sql > "$work/plan.json"

spanalyzer observe export --input "$work/masked.json" \
  --parameterize --bindings "$work/sample.json" \
  --target profile > "$work/workload.json"
```

### Read-only SELECT PLAN and workflow

```sh
printf '%s\n' '{"sql":"SELECT @n AS sample","bindings":{"n":{"type":{"code":"INT64"},"value":"7"}}}' |
  spanalyzer observe plan --database "$DB" --input - > select-plan.json
spanalyzer plan inspect --input select-plan.json
```

`observe plan` sends one nonlocking `SELECT` and its typed bindings (`{}`
for none) to the live API for `PLAN`. This leaves the supplied query unexecuted.
`profile compare --capture` executes reads separately.

Use fixed observation or `SELECT` `PLAN` in production, pinned synthetic Omni in dev, and isolated disposable or restored
databases in stage or QA with isolated writes. `observe` runs no DML, `PROFILE`,
DDL, `CommitStats`, or seed writes. For standard DML `PLAN`, use a separate
read-write transaction and explicitly roll it back. The tested Omni roles needed the relevant table
permissions. The minimum custom IAM permissions on managed Spanner remain open.

Keep seed DML separate from DDL and commits isolated. Compare full trusted
captures with matching bindings and results (masked projections never prove
equivalence), checking selectivity, distribution, statistics freshness, effective
optimizer, and deleted rows. Count application Mutation API calls separately
from the per-commit `mutation_count`.

Enumerate allowed dynamic tables, projections, `INSERT` column orders and
sorts. Use separate result types for branches with different shapes. Avoid
using `ORDER BY 1` to stand in for an unknown expression. Sorting by the first projected column can add or remove a sort. Write a fresh file
before merging aliases or front matter.

## Offline fixture and DDL preflight

Run `spanalyzer profile preflight` to validate fixture schemas, additive DDL steps, and seed statements offline without Docker or a database.

```sh
spanalyzer profile preflight --fixture fixture.json
spanalyzer profile preflight --ddl schema.sql
spanalyzer profile preflight --fixture seed.json --ddl schema.sql --phase-ddl add.sql
```

Provide one inline `v1alpha1` `--fixture` (with `seed` or `seed_commits`), one standalone `--ddl`, or a seed-only `--fixture` paired with `--ddl`. Choose exactly one source for the base DDL. Repeat `--phase-ddl` to apply `CREATE INDEX`, `ALTER TABLE ADD COLUMN`, or `ALTER INDEX ADD STORED COLUMN` in order without existence guards. The `:analyze` step leaves the schema unchanged.

Preflight checks seed targets once against the base schema. A seed cannot write to a column introduced in a later phase. Offline preflight does not require `seed_check` or `analyze`, though live phase comparisons retain their own requirements.

The same static guards run before starting a runtime. Regular index `STORING` clauses must omit primary-key and explicit index-key columns, including under `ALTER INDEX ADD STORED COLUMN`. Plain `INSERT ... VALUES` statements with explicit column lists check `STRING(N)` literals by Unicode code points, and direct `STORED` generated-column dependencies on `allow_commit_timestamp=true` columns are blocked. Write-dependent cases such as `UPDATE` and `ON CONFLICT` can produce warnings.

JSON output reports cumulative `ddl_statements`, `seed_statements`, `bounded_string_literals`, `schema_available`, and `warnings`. Exit status is `0` on success, `1` on a blocking input error without echoing literal values or raw SQL (identifiers may appear), and `2` on usage errors. When `schema_available` is `false`, schema-dependent checks are incomplete. Static checks cannot guarantee backend acceptance.

Supply business loop multiplicities and mutation calls per commit explicitly. Single-server Omni runs cannot estimate multi-node throughput, split placement, or network latency. Use controlled managed load tests for those measurements.

## Compare captured PROFILE results

When a complete `PROFILE` query capture reports `statistics_since_last_restart`
as boolean `true` or string `"true"`, server counters cover only the last query
segment (see [Spanner query
restarts](https://docs.cloud.google.com/spanner/docs/query-plan-visualizer-overview#query-restarts))
and `rows_returned` can be lower than the client row count, including `0`.
`profile` summaries retain usable `rows_returned` and
`statistics_since_last_restart` values, and `profile/compare` still checks every
captured row with duplicate counts while keeping overcounts, malformed counts,
incomplete captures, unmarked mismatches, and DML checks strict. In CLI output,
all measured samples are retained, `server_statistics_partial` marks affected
sides and optimizer-matrix rows, and `--repeat` excludes restarted sides only
from server counter distributions (tracking excluded rounds in
`partial_server_rounds`) while keeping client times and plan identities. Restart
warnings also surface for later rounds, warmups, and successful rewrite reports.

### Optional SELECT row equivalence

By default, `profile compare` compares `SELECT` results as row multisets preserving duplicate counts, reports `ordered_equal` as a diagnostic, and requires strict `ARRAY` element order. Pass `--equivalence-mode ordered` to require matching row order as well, or `--equivalence-mode multiset` to state the default explicitly. Pass repeatable `--unordered-array-column` flags (such as `--unordered-array-column Tags`) to compare selected top-level `ARRAY` cells as multisets of complete elements, which helps when a query uses unordered `ARRAY` subqueries or `ARRAY_AGG`.

```sh
spanalyzer profile compare --baseline before.json --candidate after.json --equivalence-mode multiset --unordered-array-column Tags
```

Each `--unordered-array-column` name must match an exact, unique output column at the same position on both sides for every compared pair. Normalization keeps `NULL` arrays distinct from empty arrays, preserves `NULL` elements and duplicate counts, and keeps struct field order and nested arrays inside elements unchanged. Equivalence options are never inferred from SQL, so use a deterministic `ORDER BY` whenever order is meaningful.

These options apply to saved pairs, batch runs, live `SELECT` pairs, phase comparisons, schema fixtures, repeated measurements, optimizer matrices, and `--rewrites`, and are rejected for DML and mutation scenarios. Under `--rewrites`, the manifest `comparison` mode is honored and a conflicting explicit `--equivalence-mode` is rejected. JSON comparison records include an optional `row_policy` object (`mode` and `unordered_array_columns`), and `ordered_equal` and distinct row counts reflect the selected normalization. Only in-memory comparison copies are normalized, and stored captures are never rewritten.

Current `profile-compare --help` output:

```text
Usage of spanner-query-gen profile-compare:
  -baseline string
        baseline PROFILE capture JSON
  -baseline-ddl string
        baseline DDL file for --fixture; with --candidate-ddl, runs baselines and candidates on two databases seeded from the same fixture
  -batch string
        JSON manifest of saved PROFILE pairs, or with --phase-ddl a live v1alpha1 list of workload files
  -candidate string
        candidate PROFILE capture JSON
  -candidate-ddl value
        candidate DDL file for --fixture; repeat for multiple schema pairs
  -capture string
        JSON workload of PROFILE statement pairs (DML requires --fixture, or --database with --rollback-dml)
  -cases string
        JSON cases naming config targets and their explicit typed-parameter values; an alternative to --capture for --baseline-ddl and --candidate-ddl
  -catalog string
        with --config and --cases, the Spanner catalog whose DDL --baseline-ddl and --candidate-ddl replace
  -commit-stats-policy string
        with --measure-commit-stats: strict (default) requires every INSERT, UPDATE or DELETE pair to execute the same DML on both sides; eligible skips the commit probe of pairs that do not and reports commit_stats null with a reason
  -compare-analyze
        compare identical read-only pairs on one seeded fixture before manual ANALYZE and with its frozen package
  -compare-axes
        with one additive --phase-ddl, compare both SQL statements on each schema against the original baseline
  -config string
        with --cases, query code generation config whose registered targets of --catalog form the schema-pair workload
  -database string
        Spanner database resource for --capture
  -equivalence-mode value
        SELECT row comparison: ordered or multiset (default multiset, or comparison from --rewrites)
  -extraction-manifest string
        caller-declared SQL origins and gaps for --capture or --cases (config-relative with --cases)
  -fixture value
        JSON fixture (DDL and seed) for --capture on a cold-started pinned Omni; allows INSERT, UPDATE and DELETE pairs, each rolled back; repeat to run the same workload on several seeded data sets on one runtime
  -fixture-jobs int
        maximum concurrent fixtures on one owned Omni (1-8); pairs within a fixture stay serial (default 1)
  -fixture-timeout duration
        per-fixture timeout after runtime startup (0 disables); cleanup may take longer
  -include-diff-values
        with --rewrites, include the first differing row values (may expose sensitive data)
  -include-rendered-tree
        include a projected PROFILE tree in each measured side (retains identifiers)
  -measure-commit-stats
        with --baseline-ddl and --candidate-ddl, commit each INSERT, UPDATE or DELETE case once per schema in a fresh fixture database and report CommitStats mutation counts
  -measurement-out string
        write a new JSON file with live run status and timings, including on failure
  -measurement-purpose string
        live capture intent: correctness, work, performance or contention; performance requires serial fixtures and a fresh baseline (default "work")
  -mutation-scenarios string
        with --fixture, --baseline-ddl and --candidate-ddl, JSON Mutation API write and delete scenarios; each commits once per schema in a fresh fixture database and reports CommitStats mutation counts; --capture is then optional
  -omni-tag string
        cold-start Omni tag from the selected registry (omit to use its default)
  -optimizer-statistics-package string
        with --fixture or --database, optimizer statistics package sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_STATISTICS_PACKAGE, then none; conflicts with a fixture that sets analyze
  -optimizer-version string
        with --fixture or --database, optimizer version sent with every PROFILE capture and commit probe; defaults to SPANNER_OPTIMIZER_VERSION, then the runtime default
  -optimizer-versions value
        compare a comma-separated list of distinct optimizer versions (e.g. 4,5,6), instead of --optimizer-version
  -output string
        output format: json or markdown (operator excerpt) (default "json")
  -phase-ddl value
        cumulative additive DDL file or :analyze (no DDL) after the baseline on one seeded --fixture with analyze and seed_check, repeatable, read-only --capture, --rewrites or live --batch
  -phase-wait duration
        with --phase-ddl or --compare-analyze, wait after freezing each new statistics package (default 3m0s)
  -repeat int
        measured rounds per live pair, alternating the first side when both are live (default 1)
  -rewrites string
        JSON read-only SQL variants with shared bindings on --database or one --fixture, one pair per variant with --phase-ddl
  -rollback-dml
        with --capture and --database, allow INSERT, UPDATE and DELETE pairs: each side runs in its own read-write transaction that is always rolled back, so its row writes are not committed, but it can lock rows and contend with other work until the rollback; the seed and any effects outside the transaction are not attested
  -runtime-targets string
        with --fixture, runtime target registry file for the cold-started Omni; default uses pins bundled with this binary
  -scan-ddl string
        with --capture and --database, local DDL file whose tables and indexes supply declared keys for the scans' access readings; when the database's INFORMATION_SCHEMA index snapshot is readable, the indexes on the tables it declares are checked against that snapshot; it does not certify the database's full schema
  -unordered-array-column value
        compare one named top-level ARRAY output as an element multiset in all SELECT pairs, repeatable
  -warmup int
        unreported warmup rounds per live pair
```

Run `spanner-query-gen profile-compare --baseline base.json --candidate index.json`
to compare two completed Spanner GoogleSQL executions offline. Give both runs
the same caller-assigned `case_id`. Record each run's `sql`, its typed named
bindings, and its complete REST
[ResultSet](https://cloud.google.com/spanner/docs/reference/rest/v1/ResultSet).
When an instrumented statement differs from the original SQL (for example with a
`FORCE_INDEX` or optimizer hint), set `execution_sql` to the exact instrumented
statement and keep `sql` as the original. Both texts must use the same bindings.
When you provide `execution_sql`, the capture must include matching
`queryStats.query_text`. Supply all rows after consuming
the result stream. For example, wrap an exported ResultSet for a read with one
`INT64` binding:

```sh
jq --rawfile sql executed.sql '{
  version: "v1alpha1", case_id: "lookup", mode: "PROFILE", complete: true,
  sql: ($sql | rtrimstr("\n")), bindings: {id: {type: {code: "INT64"}, value: "17"}},
  result_set: .
}' result-set.json > base.json
```

Use the exact executed SQL text (in `execution_sql` if set, otherwise `sql`)
when the capture includes `queryStats.query_text`. Supply `bindings: {}` for a
parameter-free statement. For reads, by default the command matches positional top-level
column types and row multisets even when top-level columns are renamed, and
reports `column_names_equal`; reordering rows changes `ordered_equal` while
still permitting a multiset comparison. Explicit row policies also apply to
each pair in a batch.

- For two non-returning DML statements with the same verb,
  `affected_row_count_only` reports equality of exact affected-row counts.
- For two `THEN RETURN` statements with the same verb,
  `returned_rows_and_affected_row_count` also compares row types and row
  multisets. Each run needs an exact affected-row count matching the number
  of captured rows. The report records `rows_returned_receipt` per run as
  `consistent`, `absent`, or `reported_zero`. In Omni 2026.r4-lts.3 with
  optimizer version 9, an UPDATE returned two rows and an exact count of two
  while PROFILE reported `rows_returned=0`. When the exact count corroborates
  the captured rows, the comparison accepts that case with a warning.
  The returned rows cover the `THEN RETURN` projection.

Capture each write from equivalent initial data in separate transactions
that roll back or in isolated fixtures. Comparisons reject different
`case_id` values or bindings, mismatched result types or row multisets,
lower bounds, missing exact DML counts, and incompatible statement kinds.
Different wire spellings of otherwise equivalent values can fail this
strict check.

JSON output records `sql_sha256` (and `execution_sql_sha256` when `execution_sql`
is supplied), query-level rows scanned, CPU and elapsed time, and each scan's
own rows and `seek_count`. An omitted measurement such as `seek_count` appears
as `null`. The report omits binding and row values, and each run retains its
own scan indices. An optional lowercase `fixture_sha256` on both captures
compares caller-supplied fixture identities (`unattested` if missing on
either capture, `different` if they differ while still emitting metrics).
Matching rows alone do not establish an identical database snapshot or explain
a timing difference.

Per-side metrics include `optimizer_version`, `optimizer_statistics_package`,
`query_plan_cached`, `deleted_rows_scanned` for the query,
`scans[].deleted_rows` and `scans[].executions`
(`execution_summary.num_executions`) for each scan, and `hash_joins[]` keyed
by node `index` (present only for `RELATIONAL` nodes named `Hash Join`, and
omitted without a match). Each `hash_joins[]` entry records
`extra_build_passes` (`HashJoin Extra Build Passes.total`), `disk_usage`
(`Disk Usage (KBytes).total`, KiB in our examples), `rows_spooled`
(`Rows Spooled.total`), and `rows_spilled` (`Rows Spilled.total`). Only an
explicit `Rows Spilled` counter supplies `rows_spilled` (a pass-through
verified only with a synthetic case). Each `samples[]` entry records the same
per-side fields for its round.

Read the query total directly, because summing scan counters need not
reproduce it. These per-node and cache fields are not aggregated across nodes
or repeat samples. `query_plan_cached` (`queryStats.query_plan_cached`)
accepts booleans and the exact strings `"true"` and `"false"`, preserving
representation, while missing and unrecognized values yield `null` (never
infer a miss). Missing values stay `null`, explicit zeros stay `0`, and
`Rows Spooled` is distinct from `Rows Spilled`.

In an offline comparison of 140 raw managed captures from the
[Hash Join study](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/managed-hash-join-20261213.md),
the parser verified 280 scan execution counts, 140 extra-pass counters, 46
disk and spooled totals, and 21 `query_plan_cached` entries, with no
`Rows Spilled` reported. At v9 with 24 repeats of the key padding and no
limit, `MULTI_PASS` ran with `extra_build_passes` `2` and `3` probe
executions, while `ONE_PASS` ran with `1` probe execution, `disk_usage`
`481111.1`, and `rows_spooled` `59999`, without changing the normalized
`PLAN`.

Deletion counts do not prove separate commits. On GoogleSQL Omni
`2026.r4-lts.3` at optimizer v9 with
`CREATE TABLE Samples (Id INT64 NOT NULL) PRIMARY KEY (Id)` and
`SELECT Id FROM Samples@{FORCE_INDEX=_BASE_TABLE} ORDER BY Id`, seeding
`INSERT` 1,000 alone reported 1,000 live and 0 deleted rows at both query and
scan levels. Seeding `INSERT` 1,000 and `DELETE` 980 in one commit reported 20
live and 980 deleted rows, matching both the two-commit fixture and the
previous single-seed CLI. The two-commit case also reported 20 live and 980
deleted rows on Omni `2026.r6.1`. There is no TTL, queue, clock, or
storage-compaction guarantee.

### Batch and live read capture (`--batch` and `--capture`)

To compare multiple saved `PROFILE` capture pairs offline, pass `--batch` with a
`v1alpha1` manifest of `{baseline, candidate}` file paths (resolved relative to
the manifest file, or absolute):

```sh
go run ./cmd/spanner-query-gen profile-compare --batch pairs.json
```

```json
{
  "version": "v1alpha1",
  "pairs": [
    {"baseline": "p990-base.json", "candidate": "p990-byseq.json"},
    {"baseline": "p100-base.json", "candidate": "p100-byseq.json"}
  ]
}
```

To execute read-only GoogleSQL pairs directly against an existing seeded
database and compare `PROFILE` results in one command, pass
`--capture` and `--database`:

```sh
go run ./cmd/spanner-query-gen profile-compare \
  --capture workload.json \
  --database projects/p/instances/i/databases/d \
  --optimizer-version 9
```

```json
{
  "version": "v1alpha1",
  "pairs": [
    {
      "case_id": "sample_narrow",
      "baseline_sql": "SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
      "candidate_sql": "SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
      "bindings": {"bound": {"type": {"code": "INT64"}, "value": "990"}}
    },
    {
      "case_id": "sample_broad",
      "baseline_sql": "SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound ORDER BY Seq",
      "candidate_sql": "SELECT Id, Seq, Payload FROM SampleItems@{FORCE_INDEX=BySeq} WHERE Seq > @bound ORDER BY Seq",
      "bindings": {"bound": {"type": {"code": "INT64"}, "value": "100"}}
    }
  ]
}
```

- By default, `--capture --database` runs **read-only GoogleSQL statements**
  using Application Default Credentials or `SPANNER_EMULATOR_HOST`. Prepare the
  database and seed representative data before running the workload.
- Read pairs share one read-only snapshot. Both sides of each pair reuse the
  named typed `bindings` and drain full `PROFILE` results into memory. The report includes `read_timestamp` when the client provides it.
- Both `--batch` and `--capture` emit `comparisons[]` in input order; if any
  pair fails eligibility or execution, the command suppresses report output and
  identifies the failing pair by its 1-based position. Use the array position
  when repeating a `case_id` in the same manifest.
- Omitted `seek_count` (`null`) reflects backend omission (unavailable
  statistics, including some back-join base scans). The optional
  `scans[].access` joins PLAN metadata by scan node index. `full_scan` reflects
  the PLAN metadata. `leading_equality_prefix` uses known key columns. It is
  absent in saved-capture comparisons and in attached captures without
  `--scan-ddl`.
  Relationship hints and source scan indexes appear when classified.
- Compare saved DML captures with `--batch` or `--baseline` and
  `--candidate`. Only explicit, controlled ordinary
  read-write DML (for example rollback-tested or isolated runs) can safely
  supply an exact affected-row count. Go `RowIterator.RowCount` alone
  does not preserve exact vs. lower-bound status or distinguish a missing count
  from zero. Low-level `ExecuteSql` preserves the stats `oneof`
  (`rowCountExact` or `rowCountLowerBound`). [Go RowIterator](https://pkg.go.dev/cloud.google.com/go/spanner#RowIterator)

#### Attached-database options

- **`--optimizer-version`:** Passed in `QueryOptions` and recorded in the report's optimizer receipt.
- **`--rollback-dml`:** Explicitly admits `INSERT`, `UPDATE`, and `DELETE` pairs on an attached database, running each write side in its own transaction that rolls back without committing. Attached database contents remain unattested, and locking, contention, or effects external to the transaction remain possible.
- **`--scan-ddl`:** Supplies declared keys from a local DDL file. The report records the file digest and leaves its correspondence with the database schema unverified.

#### Observed backing-index attribution

Seeded fixture, schema-pair, and `--scan-ddl` attached `PROFILE` captures read `INFORMATION_SCHEMA` in a separate read-only snapshot and reconcile observed regular and managed backing indexes with declared DDL.

- **Receipts & reconciled scope:** Seeded fixtures record `fixture.index_observation` and schema pairs record `schemas.{baseline,candidate}.index_observation`, reconciling against the whole database. Attached `--scan-ddl` captures record `scan_schema.index_observation` with `scope: "scan_ddl_tables"` and filter the observed snapshot locally to the fully qualified, case-insensitive table names declared in `--scan-ddl`. `indexes` and `managed` count in-scope indexes on those declared tables, while `ignored_indexes` and `ignored_managed` count regular and managed indexes on other tables in the attached database (`--scan-ddl` correspondence to the rest of the database remains unverified).
- **Outcomes & fallback:** `status` is `observed`, `unavailable`, or `rejected`. If the snapshot cannot be read or disagrees with a declared index on an included table, the capture continues with DDL-only targets and records the reason. Attached captures still require `--scan-ddl` for schema attribution. Omitting `--scan-ddl` leaves no `index_observation` receipt.
- **Observed Omni behavior:** On Omni `2026.r4-lts.3` (optimizer version 9), matching partial `--scan-ddl` exposed `leading_equality_prefix: 1` on a foreign-key backing index and linked the base-table back-join (`source_index_scan: 6`) even when an unrelated table and index existed in the attached database (`ignored_indexes: 1`, `ignored_managed: 0`).

### Compare named SQL rewrites against a baseline (`--rewrites`)

Use `profile compare --rewrites` to compare read-only SQL variants with one
baseline using the same explicit typed bindings. Choose one seeded Omni
`--fixture` or one authorized `--database` target.

```sh
spanalyzer profile compare --rewrites rewrites.json --fixture fixture.json --optimizer-version 9
```

For a fixture with `Logs(Shard INT64 NOT NULL, Id INT64 NOT NULL)`, save the
following manifest as `rewrites.json`.

```json
{
  "version": "v1alpha1",
  "case_id": "count",
  "comparison": "ordered",
  "baseline_sql": "SELECT Shard, COUNT(*) AS N FROM Logs GROUP BY Shard ORDER BY Shard",
  "bindings": {},
  "variants": [
    {
      "name": "pipe",
      "sql": "FROM Logs |> AGGREGATE COUNT(*) AS N GROUP BY Shard |> SELECT Shard, N |> ORDER BY Shard"
    }
  ]
}
```

Under `--rewrites`, `baseline_repeat_warnings` records server statistics warnings from comparing the repeated baseline against the first baseline, including when results differ by row or type. A restart that occurs only in the repeated baseline is not propagated to unrelated variants.

Within one read-only transaction the command executes the baseline twice, then
each variant in file order. Every variant must use exactly the same named
parameters as the baseline and supplied `bindings` (no parameters when `bindings` is `{}`).
Pin the optimizer version and a fixed statistics package or enable fixture
`analyze`. Check `rewrites.baseline_repeat_same_effective_optimizer` and
`same_effective_optimizer` on each variant. Both compare the effective version
and package against the first baseline whenever both captures have metrics,
even on mismatches or an unstable baseline (`false` on a known difference,
`null` when evidence is insufficient). A failed pin makes row equality
unavailable.

- `ordered` compares rows by position. Use a total order without ties.
- `multiset` preserves duplicate counts and ignores only top-level row order.
  Order inside arrays still matters. Order the input to `ARRAY_AGG` explicitly.
- Both modes compare positional column types and row wire values. Top-level
  column aliases are informational. Avoid volatile expressions. Agreement on
  one seed only describes those observations.

Read `rewrites.matches_baseline` for the whole set and
`rewrites.variants[].matches_baseline` for each variant. A match gives `true`
and a difference gives `false`. An unstable baseline or capture error gives
`null`. Any incomplete comparison makes the overall result `null`. The command
emits JSON after successful setup and cleanup and exits nonzero unless
the whole set matches. A failed setup or cleanup can prevent a report.

For a row mismatch, `first_difference` gives one-based `baseline_row_number`
and `candidate_row_number` (`null` on a missing side). In multiset mode it picks
the smallest differing deterministic encoded row key and gives both counts.
Use `--include-diff-values` only when the actual values are safe to disclose.
When `--rewrites --include-diff-values` is combined with `--unordered-array-column`, `baseline_values` and `candidate_values` show the normalized array values while the reported row numbers remain the original capture positions.

Outside `--phase-ddl`, keep this mode separate from `--capture`, DML, repeated
fixtures, schema comparisons, `--repeat` and `--optimizer-versions`. Reusing
one baseline does not support a performance comparison. With `--phase-ddl`,
each variant runs as a separate pair under the phase comparison rules.

### Repeat live PROFILE captures

Use `--warmup N` (default `0`) and `--repeat N` (default `1`) with `profile-compare --capture` to run repeated live comparisons, for example `spanner-query-gen profile-compare --capture workload.json --database <resource> --warmup 1 --repeat 4`.

- **Execution and snapshot rules:** All reads share a `ReadOnlyTransaction` snapshot per database. Each DML side runs in its own transaction and rolls back during both warmups and measured rounds. For each pair, warmups run baseline first and are excluded from reported timings. Only measured rounds alternate execution order (`baseline` first on round `1`, `candidate` first on round `2`, and so on). Both warmup and measured pairs require matching query results, and every measured round verifies stable typed results against the first measured round.
- **Statement identity vs. executed hints:** `baseline_sql` and `candidate_sql` identify the compared statements, while optional `baseline_execution_sql` and `candidate_execution_sql` supply the exact SQL sent to Spanner (such as adding a `FORCE_INDEX` hint). Execution SQL shares the same typed `bindings`, requires matching server `query_text`, and reports both `sql_sha256` and `execution_sql_sha256` when supplied.
- **Report shape and interpretation:** At defaults (`--warmup 0 --repeat 1`), the report keeps its standard JSON shape and baseline-first order. When sampling is enabled, the top-level report adds `schedule` (`{warmup, repeat, order: "alternating_baseline_first"}`) and each comparison adds an ordered `samples` array (`[{round, first, ordered_equal, baseline, candidate}]`, with `elapsed_time` and `cpu_time` when reported), while each comparison’s `baseline` and `candidate` metrics describe the first measured pair. Warmup and alternating order help limit cold-start and order bias; when the backend omits `seek_count`, JSON still emits `null`.

### Summarize measured PROFILE samples

For scheduled live capture, each comparison includes `sample_summary` with
`measured_rounds` and a breakdown for `baseline` and `candidate`. It summarizes
the measured rounds for `elapsed_time_ms`, `cpu_time_ms`, `rows_scanned`,
and `deleted_rows_scanned`.
The raw `samples` still record each run, and the comparison's `baseline` and
`candidate` metrics still describe the first measured sample.

Each metric reports `valid`, `missing`, `invalid`, `min`, `median`, and `max`,
with `min`, `median`, and `max` rendered as exact decimals. A raw `null` is
missing. Timing strings use an unsigned decimal, one space, and one of `usecs`,
`msecs`, or `secs`. A decimal point requires digits on both sides. The
summary converts accepted timings to milliseconds. Bare timing numbers and
unknown units are invalid. Both row counters accept nonnegative integers.
A measured zero is valid. With no valid samples the three statistics are `null`. For an even
number of valid observations the median is the average of the middle two.
The summary excludes warmups. Each side reports `rows_scanned_stability` as
`stable`, `varied`, `single_sample`, `incomplete`, or `unavailable`.
`timing_overlap` tests the two inclusive min/max ranges for CPU and elapsed
time. A metric is `null` if the baseline was replayed, fixtures overlapped or either series is incomplete or unavailable.
`metrics_basis` identifies the first measured round as the source of top-level
metrics and all measured rounds as the basis for the summary. [Spanner ResultSetStats](https://docs.cloud.google.com/spanner/docs/reference/rest/v1/ResultSetStats)

A backend-omitted `seek_count` remains `null` in the raw scan metrics.
Only `rows_scanned` has a stability field.

Keep client timings separate from server statistics. For a `SELECT`, the client clock starts just before `QueryWithOptions` and records time to first row (when present) and time through row consumption, including materialization. Both client timings can include read-only transaction setup on the first read. Setup can be part of the query or use a separate `BeginTransaction` RPC. When both sides share a transaction, the default `--warmup 0` can charge setup to the first side alone. Use `--warmup 1` or more to exclude initial setup from warm-read measurements. Warmup does not guarantee a particular cache state.

For DML, measure `ExecuteSql` separately from `Commit` and rollback.

Optional summaries show nearest-rank `p95` with at least `20` valid samples. Check `plan_nodes_sha256`, effective optimizer settings, and cache states on each sample. That digest covers ordered plan nodes including scalar text with execution statistics removed and plan-level advice excluded, and identical digests can still hide different runtime work.

### Capture a seeded workload on Omni

Use `--fixture` to profile reads and rollback-isolated `INSERT`, `UPDATE`, or
`DELETE` pairs on a dedicated Omni database. The command starts the bundled pinned
Omni image with Docker, creates a random database, and cleans up both at
exit. It starts its own container even when an attached endpoint is
configured. See [attached-database options](#attached-database-options)
for captures on an existing database.
The two flags are mutually exclusive. A fixture run fails if
`SPANNER_EMULATOR_HOST` is set, because it could redirect the client.

Expression-valued `INTERVAL` operands such as `INTERVAL DIV(Id, 5) MINUTE`
are accepted for inspection in seed DML, seed checks, live queries and
saved captures. The original SQL goes to Spanner for execution.

Save the schema and parameter-free seed DML as `fixture.json`, using either
`seed` (one transaction, where `[]` is permitted and commits nothing) or
`seed_commits` for one or more committed transactions. An optional read-only
`seed_check` verifies the same row multiset before and after the workload, and
its optional `expected_rows` field lists expected rows as JSON arrays in
Spanner REST value encoding.

```json
{
  "version": "v1alpha1",
  "ddl": [
    "CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX)) PRIMARY KEY (Id)",
    "CREATE INDEX SamplesBySeq ON Samples(Seq)"
  ],
  "seed": [
    "INSERT INTO Samples (Id, Seq, Payload) SELECT n, n, CONCAT('payload-', CAST(n AS STRING)) FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n"
  ],
  "seed_check": {"sql": "SELECT Id, Seq, Payload FROM Samples ORDER BY Id"}
}
```

```sh
spanner-query-gen profile-compare --capture workload.json \
  --fixture fixture.json --warmup 1 --repeat 4
```

Use the usual workload manifest and typed bindings. Both sides of a pair
use the same statement kind and DML verb. Read pairs share one snapshot.
Every DML side and round starts from the committed seed in its own
transaction and rolls back after capture. Count-only DML compares affected
row counts. A `THEN RETURN` pair also compares the typed returned rows, which
attests to the selected projection. Other write effects and commit behavior
require separate checks. Keep DML results small enough for one Spanner
`ExecuteSql` response.

The report includes the runtime identity, fixture hash, and optional seed
check. The command emits a report after successful setup, matching
results, and successful rollback, seed verification, and cleanup. For
application-owned transaction boundaries and prewrite reads, see
[Plan-report investigations](#plan-report-investigations).

#### Multiple seed commits

This separate example uses the `Id`-only table and forced base scan above.
Save it as `two.json`.

```json
{
  "version": "v1alpha1",
  "ddl": [
    "CREATE TABLE Samples (Id INT64 NOT NULL) PRIMARY KEY (Id)"
  ],
  "seed_commits": [
    [
      "INSERT INTO Samples (Id) SELECT n FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n"
    ],
    [
      "DELETE FROM Samples WHERE Id <= 980"
    ]
  ],
  "seed_check": {
    "sql": "SELECT COUNT(*) AS N FROM Samples",
    "expected_rows": [["20"]]
  }
}
```

Supply exactly one of `seed` (one batch, `[]` permitted) or `seed_commits` (an
ordered nonempty array of nonempty parameter-free DML batches, one transaction
each). Input structure is validated before startup without validating DML
semantics. Commit boundaries enter the fixture SHA, and the report records
`fixture.seed_statements` and `fixture.seed_commit_count`. The CLI replays all
commits on each independent DML or Mutation API probe database and attempts to
drop owned databases on error. `seed_check` runs after the final commit
regardless of when statistics are built.

`fixture.seed_input_sha256` hashes the decoded inline DDL and ordered, grouped
DML (a nonempty legacy `seed` becomes one group). That digest ignores statistics
timing, `seed_check`, and JSON layout but includes whitespace inside SQL
strings. Each external schema has its own `ddl_sha256`. Matching
`fixture.seed_input_sha256` alone does not prove final data equality. Compare
`fixture.seed_check.sql_sha256` and `fixture.seed_check.rows_sha256` over a
deterministic projection covering all relevant columns and rows, or check
`expected_rows` for the predicate of interest (`COUNT` alone checks only the
count). Repeat `--fixture` with the same workload and separate fixtures for
independent reports, and compare outputs explicitly across fixtures.

Separate commits are required when later DML reads an earlier
`PENDING_COMMIT_TIMESTAMP()`. On
`CREATE TABLE Samples (Id INT64 NOT NULL, Stamp TIMESTAMP NOT NULL OPTIONS (allow_commit_timestamp=true)) PRIMARY KEY (Id)`,
running
`INSERT INTO Samples (Id, Stamp) VALUES (1, PENDING_COMMIT_TIMESTAMP())` and
`INSERT INTO Samples (Id, Stamp) SELECT 2, Stamp FROM Samples WHERE Id=1`
together fails with an uncommitted commit timestamp, whereas splitting them in
`seed_commits` passes `SELECT COUNT(*), COUNT(DISTINCT Stamp) FROM Samples`
(`[["2", "1"]]`).

#### SQL origins in PROFILE captures

`profile-compare --extraction-manifest FILE` accepts caller-declared provenance for live SQL workloads. Offline comparisons and mutation-only runs reject the flag. With `--capture` on a fixture or database, entries use `baseline/<case_id>` and `candidate/<case_id>` as `target_id` with unique case IDs, `sql_sha256` of the identifying SQL before execution overrides, and at most one origin per side. With `--config --cases`, entries use the selected plan target IDs and `sql_sha256`, or their registered template IDs and `template_sha256`. Manifest paths resolve relative to the config file in `--config` mode and relative to the working directory with `--capture`. The command-wide validated `extraction` appears once with all contents retained at the outermost `fixture_matrix` or `schema_matrix` object in JSON. Read it from the top-level envelope, including for nested fixture and schema matrices. Standalone `schema_pair` and single-batch runs keep their ordinary `extraction` field, and omitting the manifest omits the field.

For a baseline query `SELECT 1 AS value`, put this entry in the manifest’s `origins` array.

```json
{
  "target_id": "baseline/q1",
  "source": "app/store.go",
  "fidelity": "verbatim",
  "sql_sha256": "b8ccac726e885e4bae2a0596e87cc88c5113c16e87c3bdec2ffb0e09e49cb29e",
  "symbol": "SelectOne",
  "original_sql": "SELECT 1 AS value"
}
```

When extracting real SQL for review, do not concatenate dynamic fragments directly. Allow only finite, allowlisted identifiers, column lists, and sort orders (because `ORDER BY 1` can alter sort behavior), and record open-ended coverage gaps. Use `classify_sql` for mixed DDL and DML, assign separate targets for distinct result shapes and `INSERT` column lists, model Mutation API calls in their explicit commit groups, and measure selectivity, skew, deletions, and statistics with fixtures. Write output to a new file before merging so existing front matter stays intact.

#### Optimizer and runtime selection for seeded fixtures

`--optimizer-version`, `--omni-tag`, and `--runtime-targets` apply to both single-fixture and schema-pair `profile-compare` runs. Optimizer version precedence is `--optimizer-version`, then `SPANNER_OPTIMIZER_VERSION`, then the runtime default.

- **Hint conflicts:** When an optimizer version is pinned, an explicit statement hint with a conflicting `OPTIMIZER_VERSION` is rejected.
The CLI sends the requested version through RPC query options for reads, DML
`PROFILE` and commit probes. The report records the request source and the
version observed in `PROFILE` statistics. For commit probes it records the
version sent, because `CommitStats` does not expose the effective version.

For live `profile-compare` captures, request a statistics package with
`--optimizer-statistics-package`. The flag takes precedence over
`SPANNER_OPTIMIZER_STATISTICS_PACKAGE`. Without either, no package is pinned.
The command compares fixed package names case-insensitively and fails
without a report on a mismatch. The alias `latest` can resolve to a different
name. Report labels such as `not_pinned` and `per_database` and version
aliases such as `latest_version` are invalid package selections.
A flag cannot create a package in a fresh database. The command never runs
statistics DDL on an attached database.

For a command-owned fixture, set `"analyze": true` at the top level to run one
`ANALYZE` per fresh SQL capture database. With `seed`, the CLI builds statistics
after seeding. Only `seed_commits` with `"analyze": true` accepts the optional
top-level `analyze_after_seed_commit` (a non-null integer from `0` to `N` for
`N` commits).

- `0` runs `ANALYZE` after schema creation and before any seed rows.
- `1..N` runs `ANALYZE` after that many completed seed commits.
- Omitting `analyze_after_seed_commit` runs `ANALYZE` after all `N` commits.

The CLI replays any remaining DML before `seed_check` and any workload. The CLI
records the applied boundary (including `0`) in
`fixture.analyze_after_seed_commit` only when analysis runs. It compares the
statistics inventory before and after `ANALYZE`, requires one new `analyze_*`
package even if `auto_*` appears, retains it with `allow_gc=false`, and pins
that package by name for each subsequent `PROFILE` on that database. This mode
conflicts with an explicit statistics package in a flag, environment variable,
or SQL hint. Each workload database can take several minutes to analyze, and
reused baselines keep their original captures and packages.

Read `optimizer.requested.statistics_package` and
`optimizer.effective.statistics_package` in each comparison report. With fixture
analysis, the requested value is `per_database` and `statistics_package_source`
is `fixture_analyze`, with concrete names recorded in
`fixture.statistics_package` or in `schemas.baseline.statistics_package` and
`schemas.candidate.statistics_package` for schema comparisons. On a single
analyzed database, `optimizer.effective.statistics_package` reports the concrete
name when fully observed. On an analyzed schema pair or matrix,
`optimizer.effective.statistics_package` reports `per_database` when every
capture and warmup confirms its own requested database package, even if
generated names differ or coincide. Unpinned drift reports `mixed`, missing
evidence reports `not_recorded`, and missing or mismatched packages on fixed
pins fail closed. Generated names never cross into separate commit or
mutation-scenario databases, and `CommitStats` cannot confirm an effective
package.

Using `two.json` above, compare statistics from just before and just after the
deletion. Both runs check for 20 remaining rows.

```sh
jq '. + {analyze:true, analyze_after_seed_commit:1}' two.json > early.json
jq '. + {analyze:true}' two.json > final.json
jq -n --arg sql 'SELECT Id FROM Samples@{FORCE_INDEX=_BASE_TABLE} ORDER BY Id' \
  '{version:"v1alpha1",pairs:[{case_id:"read",baseline_sql:$sql,candidate_sql:$sql,bindings:{}}]}' > reads.json
go run ./cmd/spanner-query-gen profile-compare \
  --fixture early.json --fixture final.json --capture reads.json --optimizer-version 9
```

On Omni `2026.r4-lts.3`, both fixtures returned 20 rows. The query reported 20
live rows and 980 deleted rows at both stages. This example checks the timing of
`ANALYZE` without assuming a plan change.

### Compare statistics before and after `ANALYZE` (`--compare-analyze`)

Use `profile compare --compare-analyze` with `analyze: true` and a final
`seed_check` on one fresh, command-owned Spanner Omni database per invocation
to compare read-only query pairs before and after a manual `ANALYZE` without
applying schema changes. The flag is mutually exclusive with `--phase-ddl`.
Run the following from the repository root.

```sh
spanalyzer profile compare --compare-analyze \
  --fixture cmd/spanalyzer/testdata/compare_analyze/soft.json \
  --capture cmd/spanalyzer/testdata/compare_analyze/reads.json \
  --optimizer-version 9 \
  --fixture-timeout 20m
```

- **Fixtures and churn setup.** `soft.json` and `hard.json` share the same
  table and index layout, using soft-delete markers and physical deletes
  respectively. Put seed DML in `seed_commits` and keep DDL separate. Each
  commit list inserts 1,000 `Events` rows in the first commit, deletes or
  marks 800 rows in the second commit, and verifies 200 active rows and 40
  distinct keys via `seed_check`. There is no separate churn flag and no
  guarantee about storage compaction or tombstone removal.
- **Read workload.** `reads.json` pairs identical executed read-only SQL to
  compare distinct active keys across automatic optimizer selection, an
  ordinary index, a filtered index, and a base-table scan.
- **Phase 0 and phase 1.** Phase 0 runs before manual analysis under the
  runtime default statistics selection. An automatic statistics package may
  already exist, and `not_recorded` covers missing and empty package names. It
  does not prove the optimizer had no statistics. Phase 1 runs `ANALYZE`,
  identifies the newly created package from the catalog difference, freezes
  it, waits `--phase-wait` (default `3m`), requests that package explicitly,
  and verifies the reported effective package name. Both phases verify the
  same seed summary with `seed_check`.
- **Reading results and alternatives.** The JSON report uses mode `ddl_phases`
  with phase kinds `before_analyze` (phase 0) and `analyze_only` (phase 1).
  Phase 0 runs the baseline and candidate once each on one shared read-only
  snapshot. Phase 1 replays the recorded phase 0 baseline and runs the
  candidate on a new snapshot. Inspect `ddl_phases.complete`, per-phase
  optimizer receipts, scan counters, and deleted-row metrics when present,
  without making causal performance claims. Cancellation or `--fixture-timeout` can suppress all JSON
  output, including phase 0. To model statistics captured at an earlier commit
  boundary instead, run separate fixtures with `analyze_after_seed_commit`.

### Compare cumulative DDL phases on one database (`--phase-ddl`)

Use `profile compare --phase-ddl` to apply cumulative schema changes on one
cold-started owned Spanner Omni database populated with one initial seed and
compare read-only query pairs across phases.

```sh
spanalyzer profile compare \
  --fixture fixture.json \
  --capture pairs.json \
  --phase-ddl add.sql \
  --phase-ddl :analyze \
  --optimizer-version 9
```

For example, define an inline-DDL fixture for
`Logs(Shard INT64, Id INT64, Note STRING(64)) PRIMARY KEY (Shard, Id)` with
`"analyze": true` and a stable explicit `seed_check` projection (ordered or
unordered) such as `SELECT Shard, Id, Note FROM Logs@{FORCE_INDEX=_BASE_TABLE}`.
Put `SELECT Id FROM Logs WHERE Note = 'flag-a'` in both `baseline_sql` and
`candidate_sql` to compare optimizer choices, and put
`CREATE INDEX LogsByNote ON Logs(Note);` in `add.sql`.

- Each phase, including phase 0, runs `ANALYZE`, freezes a
  fresh statistics package, and waits `--phase-wait` (default `3m`). Setting
  `--phase-wait 0` can expose early package behavior before the first
  measurement. By default Phase 0 measures `baseline_sql` twice on one snapshot. Each `--phase-ddl` file is
  applied cumulatively statement-by-statement in flag order, and each subsequent
  phase measures `candidate_sql` on its own snapshot against the recorded
  phase-0 baseline for each pair.
- Phase files accept `CREATE INDEX` (including
  `NULL_FILTERED`), `ALTER TABLE ... ADD COLUMN` (including generated columns),
  and `ALTER INDEX ... ADD STORED COLUMN`, without existence guards. Pass
  `:analyze` to regenerate statistics with the same DDL. Warm caches and
  background work can still change. `candidate_sql` must remain valid after the first change
  and each subsequent phase.
- Each phase checks the seed projection against phase 0 before capture and
  checks it again afterward, leaving unselected values outside the check. The
  JSON report uses mode `ddl_phases`, with `ddl_phases.complete` and
  `ddl_phases.phases[]` recording each zero-based phase number, status,
  confirmed statement count, statistics package, read timestamps, and
  comparisons. On each comparison, `fixture_comparison` value `same_digest`
  refers to the initial fixture, so combine that fixture digest with all
  `ddl_sha256` entries through that phase in order to track added DDL.
- A failed stage stops subsequent DDL and exits nonzero without assuming a
  rollback. Only completed statements count as confirmed, and a per-operation
  `DeadlineExceeded` on DDL leaves confirmation uncertain. When a comparison
  fails within a pair, `failed_pair` is one-based and `comparison_reason`
  distinguishes `result_multiset`, `result_type`, `optimizer_mismatch`, and
  `capture_error` without echoing SQL or row values.
  When `--phase-ddl` is combined with `--equivalence-mode` or `--unordered-array-column`, `comparison_reason` can also report `result_order` or `unordered_array_column_*` reasons.
  Setup, cleanup,
  cancellation, or `--fixture-timeout` can prevent JSON output for all phases,
  including completed ones, so budget the `3m` default wait per stage including
  phase 0 plus setup, DDL, `ANALYZE`, and measurement time.
- Keep `--phase-ddl` separate from live external `--database`,
  DML pairs, `--baseline-ddl`,
  `--candidate-ddl`, performance measurements, and concurrency. Avoid
  timing claims. Use separate databases to compare independent schema alternatives.
  `--optimizer-versions` requires `--compare-axes` when using `--phase-ddl`.

### Composable workloads and schedules in `--phase-ddl`

`spanalyzer profile compare --phase-ddl` runs read-only comparisons on one seeded `--fixture` with `analyze` and `seed_check`. Supply exactly one SQL workload source.

- `--capture pairs.json` for one workload with one or more SQL pairs
- `--rewrites rewrites.json` for named variants expanded into one SQL pair per variant with shared bindings and the original `case_id` plus `variant` name
- `--batch live.json` with `{"version":"v1alpha1","workloads":["a.json","b.json"]}` where each path resolves relative to the manifest, uses the `--capture` format, and flattens in listed order

Offline `--batch` manifests of saved captures stay separate and cannot supply executable SQL. Saved captures are never executed.

```sh
spanalyzer profile compare --fixture fixture.json --batch live.json --phase-ddl add.sql --compare-axes --warmup 1 --repeat 3 --output json
```

`--compare-axes` still requires one additive `--phase-ddl` and runs both SQL statements on both schemas. Without `--compare-axes`, only the baseline SQL must run on the initial schema. Each phase executes against a per-phase snapshot and frozen statistics package with optional `--warmup N` (validated and unreported) and `--repeat M` (alternating the first side in live pairs). The default (`0` warmup, `1` repeat) omits `samples`. Reused phase-0 baselines have no execution order or timing-overlap comparison. Use `input_pair` (or `pair_number` in version matrices) to distinguish repeated case IDs in the flattened workload.

Without a version sweep, phases report `comparisons[].samples` and `sample_summary`. Phase version matrices still require `--compare-axes`, measure each side on each schema, anchor same-version phase-0 baselines by input ordinal, retain the first measured result at top level, and expose the per-side `schedule`, `samples`, and `summary` (including CPU) under `ddl_phases.phases[].optimizer_matrix.rows[]`. `--include-rendered-tree` now applies to `PROFILE` version cells and measured samples, requires JSON output, and can expose identifiers. Read full stdout for measurements because `--measurement-out` records run metadata only. Use these outputs for work and correctness checks. The scan table in Markdown shows the first measured round.

### Compare SQL-only, DDL-only, and combined axes

Pass `--compare-axes` with `--phase-ddl` to compare SQL changes, additive DDL changes, and both together against one common baseline on a single seeded, owned Spanner Omni database.

```sh
spanalyzer profile compare --fixture fixture.json --capture pairs.json --phase-ddl add.sql --compare-axes --optimizer-version 9
```

`--compare-axes` accepts read-only pairs where both `baseline_sql` and `candidate_sql` are valid on both schemas and requires exactly one additive DDL file (`:analyze` is not accepted). It inherits `--phase-ddl` prerequisites, timeouts, wait settings, and `seed_check` before and after each phase, runs `ANALYZE` on each schema, requests and verifies distinct frozen statistics packages, and uses one read snapshot per phase. Existing `--phase-ddl` behavior without `--compare-axes` is unchanged and still supports candidates that depend on newly added objects.

For a single version, output uses `mode` `ddl_phases`, with one-based `input_pair` and `axis` on every entry in `ddl_phases.phases[].comparisons`. Each pair produces four measurements anchored to the recorded Phase 0 `baseline_sql` result. Phase 0 `sql_only` compares `candidate_sql` on the initial schema, while Phase 1 `ddl_only` (`baseline_sql`) and `sql_and_ddl` (`candidate_sql`) each compare against that same Phase 0 baseline. Pair failures and result mismatches return a nonzero exit status. The incomplete phase records `failed_pair`, `failed_axis`, and `comparison_reason` when a report is available. Missing or changing effective optimizer versions across the four cells, or restarted server counters, invalidate the comparison.

Inspect scanned row counts under `baseline.rows_scanned` and `candidate.rows_scanned`, or pass `--output markdown` for an operator excerpt. Cross-phase changes include both the additive DDL and refreshed statistics on a new snapshot, so results do not isolate a single cause, claim latency improvements, or simulate production workloads.

#### Compare axes across optimizer versions

Combine `--compare-axes`, exactly one additive `--phase-ddl`, and `--optimizer-versions` on one owned seeded Omni database to compare SQL-only, DDL-only, and combined changes across optimizer versions.

```sh
spanalyzer profile compare --fixture fixture.json --capture pairs.json --phase-ddl add.sql --compare-axes --optimizer-versions 4,5,9
```

The fixture must enable `analyze: true` and `seed_check`, and every read-only pair must run on both schemas. Each phase uses one snapshot and one distinct frozen `ANALYZE` statistics package shared across all requested versions, running two `PROFILE` reads per pair and version in each phase per round (four in total at the default schedule). Cross-phase shifts therefore include refreshed statistics, so interpret the counters as query work. They do not establish production latency. Omit `--optimizer-version` and `--optimizer-statistics-package`.

The JSON report keeps `mode` set to `ddl_phases` and populates `ddl_phases.phases[].optimizer_matrix.rows[]` in place of `comparisons`, grouped by `pair_number` and `requested_version`. Each row labels its `axis` as `baseline` or `sql_only` in phase 0 and `ddl_only` or `sql_and_ddl` in phase 1. `vs_baseline` compares SQL within each version and phase, `vs_first_version` compares the same side across versions within a phase, and `vs_phase_zero` checks each phase 1 row against the projected phase 0 baseline retained for that pair and version. Typed row checks honor `--equivalence-mode` and `--unordered-array-column`.

Optimizer-only sweeps record version drift. This combined mode requires matching effective optimizer versions, verified statistics packages, and no partial counters after a restart. Any failed cell, missing effective version, or result mismatch leaves the matrix incomplete, stops further DDL, reports `failed_pair`, `failed_axis`, `failed_version`, and `comparison_reason` on the failed phase, and exits nonzero. Setup failures or timeouts can prevent emitting a report. With `--output markdown`, complete runs print a compact four-column scan comparison alongside per-cell operator details without echoing raw SQL or row values.

### Compare a seeded workload across two DDL schemas

Use `--baseline-ddl` and `--candidate-ddl` with `--capture` and `--fixture` to
compare the same workload and seed data across two schemas on one cold-started
pinned Omni runtime.

```sh
spanner-query-gen profile-compare --capture workload.json \
  --fixture seed.json --baseline-ddl baseline.sql --candidate-ddl candidate.sql \
  --warmup 1 --repeat 4 --measure-commit-stats
```

For example, `baseline.sql` can declare the base table while `candidate.sql`
declares the same table plus one secondary index.

```sql
-- baseline.sql
CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX) DEFAULT ('original')) PRIMARY KEY (Id);
```

```sql
-- candidate.sql
CREATE TABLE Samples (Id INT64 NOT NULL, Seq INT64 NOT NULL, Payload STRING(MAX) DEFAULT ('original')) PRIMARY KEY (Id);
CREATE INDEX SamplesBySeq ON Samples(Seq);
```

The shared `seed.json` keeps `version: "v1alpha1"`, either `seed` or
`seed_commits`, and a required deterministic `seed_check`, omitting `ddl` or supplying `"ddl": []`. The two
SQL files provide the schemas.

```json
{
  "version": "v1alpha1",
  "seed": [
    "INSERT INTO Samples (Id, Seq) SELECT n, n FROM UNNEST(GENERATE_ARRAY(1, 1000)) AS n"
  ],
  "seed_check": {"sql": "SELECT Id, Seq, Payload FROM Samples"}
}
```

#### Flag and isolation rules

`--baseline-ddl` and `--candidate-ddl` must be passed together and require a `--fixture` and a workload supplied by `--capture`, `--config` with
`--cases`, or `--mutation-scenarios`. They are mutually exclusive with `--database` (and are rejected when `SPANNER_EMULATOR_HOST` is set). Each schema is applied to its own invocation-owned random database in the same Omni container. `seed_check` verifies that its projected row count and row digest match across both databases before `PROFILE` and remain unchanged per database after the interleaved `PROFILE` rounds (within `seed_check`'s projection). Cleanup is attempted on setup, rollback, seed-check, or probe failure, and report emission requires successful cleanup.

#### Opt-in commit mutation probe (`--measure-commit-stats`)

Pass `--measure-commit-stats` in two-DDL mode to run **one committed
transaction per DML case per side**, independent of `--warmup` and `--repeat`,
on freshly initialized owned databases. Each probe requires identical effective
DML SQL on both sides (for example, `UPDATE Samples SET Seq = Seq + 1000 WHERE
Id = @key`), verifies the fresh seed digest and affected-row count against the
`PROFILE` outcome, and commits with `ReturnCommitStats`, populating
`comparisons[].commit_stats` with `mutation_count` and
`candidate_minus_baseline`. If either side omits commit statistics, its count
and the difference are `null`.

#### Commit-stats eligibility (`--commit-stats-policy`)

`--measure-commit-stats` defaults to `strict`, requiring identical executed DML across both sides and equal affected-row counts. Passing `--commit-stats-policy=eligible` skips the commit probe when a DML pair has mismatched executed DML, recording an explicit `null` and a skip reason while still running rollback `PROFILE` and seed checks (including when every DML pair is skipped). Commit probes require at least one `INSERT`, `UPDATE`, or `DELETE` in the workload. Runtime errors still fail the command. Mutation counts quantify committed mutation units and do not measure commit latency.

#### Compare Mutation API scenarios

In schema-pair mode, `--mutation-scenarios` can accompany `--capture` or replace
it. Each Mutation API scenario records its own `CommitStats` in an isolated
probe on the complete seed without statistics DDL.

When `--mutation-scenarios` runs alone (no `--capture` or `--cases`), the CLI
skips `ANALYZE` and `allow_gc` updates even with `"analyze": true`. In that
case, `fixture.analyze_skipped` reports `no_sql_profiles`, with no applied
boundary or package. The effective statistics package is `not_recorded`. Setup
validation, seeding, `seed_check`, index metadata reads, and isolated Mutation
API `CommitStats` probes still run on the full seed.

Mixed captures still analyze their SQL databases when requested. Separate DML
commit probes always replay the complete seed without statistics DDL. Add
`--measure-commit-stats` only when the SQL workload also contains an eligible
DML pair.

```sh
go run ./cmd/spanner-query-gen profile-compare \
  --fixture fixture.json \
  --baseline-ddl baseline.sql \
  --candidate-ddl candidate.sql \
  --mutation-scenarios scenarios.json
```

Example `v1alpha1` mutation scenarios file (`insert` one row and `delete` a key-prefix range in separate scenarios):

```json
{
  "version": "v1alpha1",
  "scenarios": [
    {
      "case_id": "insert-parent",
      "mutations": [
        {
          "op": "insert",
          "table": "Parent",
          "columns": ["Id", "Name", "Tag", "Note"],
          "values": [["100", "new", "t", "n"]]
        }
      ]
    },
    {
      "case_id": "delete-child-range",
      "mutations": [
        {
          "op": "delete",
          "table": "Child",
          "key_set": {
            "ranges": [{ "start_closed": ["1"], "end_closed": ["3"] }]
          }
        }
      ]
    }
  ]
}
```

- Supported `op` values are `insert`, `update`, `insert_or_update`, `replace`, and `delete`. Write ops take `columns` and one or more row arrays in `values`. Use `delete` with a `key_set` of `keys`, `ranges` (`start_closed`/`start_open` and `end_closed`/`end_open`), or `all: true`.
- Cell values use Spanner REST wire encodings (such as decimal strings for `INT64`) typed by the DDL, and resolved types must match across baseline and candidate schemas. Delete keys also
  require matching primary key names, types, column order, and ASC/DESC
  directions. Use an empty array for an unbounded key prefix.
- All mutations within a scenario share a single commit, and each side, scenario, and candidate receives a fresh seeded database.
- Range and cascading deletes are separate cases from SQL `DELETE`. Use
  `CommitStats` to compare the operations used by the workload. When a commit omits `CommitStats`, `mutation_count` (and `candidate_minus_baseline`) remain `null`.

#### Counter and measurement units

Rollback `PROFILE` counters (`rows_scanned`, `deleted_rows_scanned`, `cpu_time`, `elapsed_time`, and
affected rows) and `comparisons[].commit_stats` measure distinct things in
different units. `PROFILE` records statement execution and scan work before
rollback. `CommitStats` reports the total mutation count of each transaction.
When the added index is the sole schema change, `candidate_minus_baseline`
shows the change in write volume in mutation units.

#### Observed Omni example

On Omni `2026.r4-lts.3` with requested optimizer `9`, `1000` seed rows, `1`
warmup round, and `4` measured rounds, the table below shows results for a
table with no secondary index, an index on `Seq`, and an index on `Seq` with
`STORING (Payload)`. Each DML case affected one row and had a `rows_scanned`
median of one across all three schemas.

| Case | Metric (unit) | No index | Plain index | `STORING (Payload)` |
| --- | --- | --- | --- | --- |
| `read-by-seq` | `rows_scanned` median (rows) | `1000` | `2` | `1` |
| `update-index-key` | `mutation_count` (mutation units) | `2` | `4` | `5` |
| `update-payload` | `mutation_count` (mutation units) | `2` | `2` | `4` |
| `delete-returning` | `mutation_count` (mutation units) | `1` | `2` | `2` |

#### Reuse `querygen.yaml` targets (`--cases`) and compare multiple candidates

Use `--config`, `--catalog`, and `--cases` to profile registered `PLAN` query and write (`UPDATE` and `DELETE`) targets against real REST-encoded bindings instead of synthetic `PLAN` binds. Use `--capture` instead when a pair requires explicitly different per-side SQL or hints.

```sh
spanner-query-gen profile-compare --config querygen.yaml --catalog app \
  --cases cases.json --fixture fixture.json \
  --baseline-ddl baseline.sql --candidate-ddl regular.sql --candidate-ddl covering.sql \
  --optimizer-version 8
```

PROFILE fixtures apply DDL without proto descriptors. The `--cases` path
rejects enum and message parameters before starting a runtime, including
parameters nested in arrays and structs.

For this example, register the read under `queries` in `querygen.yaml`.

```yaml
- name: BySeq
  catalog: app
  kind: sql
  sql: SELECT Id, Seq, Payload FROM Samples WHERE Seq > @seq ORDER BY Seq
  params:
  - name: seq
    type: INT64
  result:
    struct: PayloadRow
```

The `cases.json` manifest uses `version: "v1alpha1"` and binds each `case_id` to a `target` ID from `querygen.yaml` with REST-encoded parameter values. Encode `INT64` values as strings.

```json
{
  "version": "v1alpha1",
  "cases": [
    {
      "case_id": "by-seq",
      "target": "query/BySeq",
      "values": {
        "seq": "990"
      }
    }
  ]
}
```

- **Schema and fingerprint linkage:** Keep DDL in `--baseline-ddl` and `--candidate-ddl` (omitting `ddl` from `fixture.json`). Reports cross-link the exact SQL and type/binding fingerprints to `PLAN`.

All local inputs are preflighted before starting Omni. A single `--candidate-ddl` emits a `schema_pair`. Repeating it emits a `schema_matrix` with candidates in flag order on one owned runtime. A failed comparison or cleanup stops the command before it emits a report.

- **Shared baseline reuse:** Candidates with the same prepared baseline schema, seed, statements, and typed bindings reuse the first matching candidate's live baseline captures, seed check, `index_observation`, and cached baseline commit/scenario probes (`baseline_capture.mode: "reused"`, `source_candidate: N`). Each candidate still opens, seeds, and checks its own fresh database.
- **Candidate identity:** Each entry includes `matrix_candidate.ordinal` (1-based flag order) and `matrix_candidate.ddl_sha256`.
- **Timing boundary:** `timing_boundary` distinguishes live interleaving from replay. Reused candidates keep each side's elapsed and CPU summaries from separate runs, omit `samples[].first`, and report JSON `null` for both `sample_summary.timing_overlap` metrics.
- **Work accounting:** `work` reports runtimes, baseline/candidate workload databases, baseline/candidate `PROFILE` executions, and baseline/candidate commit and scenario probes. Probe databases are counted as probes.

### Compare across data distributions (`fixture_matrix`)

Repeat `--fixture` to run one workload across multiple seeded datasets on a single owned Omni runtime (`mode: "fixture_matrix"`, `runtime_starts: 1`). A single `--fixture` retains its normal output shape.

```sh
go run ./cmd/spanner-query-gen profile-compare \
  --capture workload.json \
  --fixture sparse.json \
  --fixture dense.json \
  --optimizer-version 9
```

For the separate schema-pair or matrix variant, omit `ddl` from each fixture JSON, include a `seed_check`, and pass `--baseline-ddl` alongside one or more `--candidate-ddl` flags.

Shared runtimes count once. In a nested matrix, the parent reports
`runtime_starts: 1` and each `fixtures[].report.work.runtimes` is `0`.
A standalone `schema_matrix` reports `work.runtimes: 1`.

- **Isolation and output structure:** All input files are preflighted before starting the runtime. `fixtures[]` preserves flag order with `ordinal`, `fixture_sha256`, and `report`. Each fixture opens and releases its own databases. Baseline reuse and write-probe caching stay within each fixture. Nested `schema_matrix` `work` counts are scoped to that fixture while top-level `runtime_starts` records the single outer runtime start. Each entry retains a separate report.
- **Interpreting cross-fixture results:** `comparison_boundary` records that result equivalence is checked within each fixture. Compare scan counts in the context of each dataset, and use each report's capture schedule to interpret timings. On Omni `2026.r4-lts.3` (optimizer version 9) comparing `SELECT Id, Seq, Payload FROM Samples@{FORCE_INDEX=_BASE_TABLE} WHERE Seq > @bound` against `FORCE_INDEX=SamplesBySeq` (`1,000` rows, `@bound = 990`, matching result multisets within each fixture), total query `rows_scanned` (including the `Payload` back-join) was `1000` vs `20` on the sparse fixture (`10` output rows) and `1000` vs `1800` on the dense fixture (`900` output rows).
- **Workflow prerequisites:** For mixed-SQL classification, distinct result shapes, `ORDER BY` preservation, transaction-scoped mutation counts, and saving CLI reports separately, see [Plan-report investigations](#plan-report-investigations).

#### Choose how to run the fixtures

Use `--measurement-purpose` with `work` (default), `correctness`, `performance`, or `contention` to record intent. Only live captures accept it. The recorded purpose is `work` both when the flag is omitted and when `work` is selected explicitly. A live measurement records elapsed time, status, and environment. On an owned runtime, `runtime_startup_us` and `runtime_close_us` bound setup and teardown. Per-fixture `open_and_seed_us` combines opening the database with seeding, and `close_us` covers client and database cleanup. Because these durations can overlap, do not add them to estimate total wall time.

Start at `--fixture-jobs 1`, scaling up to `8` workers for multiple fixtures. Workers share one runtime, each fixture gets fresh databases, statements and candidates stay serial inside a fixture, and output stays in argument order. `performance` requires one worker and at most one candidate DDL. Runs with overlapping fixtures omit `timing_overlap` values and report `timing_overlap_omitted` as `concurrent_fixtures`. A reused baseline reports `reused_baseline`, and each distribution retains its own measurements.

The CLI can establish `runtime_only` on an owned runtime with one active fixture, but it cannot attest to an exclusive VM. Pass independent observations to `profile.Environment.Assess` for a machine-level classification covering exclusive client and server allocation, no unrelated activity over the full interval, effective CPU and memory limits, throttling, memory pressure, swap, and OOM evidence. Evaluate pressure separately from exclusivity.

Use `--fixture-timeout` to bound each active fixture after startup (cleanup can take longer). Pass `--measurement-out` with an unused path for a separate record of the live attempt. A failure cancels siblings, stops new work, and suppresses incomplete comparisons while retaining skipped or cancelled entries.

#### Assess the measurement window

Record a sidecar on a live run, then classify it offline. Run these commands
from a checkout with Docker and use a fresh directory for the result.

```sh
d=cmd/spanalyzer/testdata/profile_measurement
out=$(mktemp -d)
go run ./cmd/spanalyzer profile compare --capture "$d/read.json" \
  --fixture "$d/sparse.json" --optimizer-version 9 \
  --measurement-purpose performance --warmup 2 --repeat 20 \
  --measurement-out "$out/run.json" > "$out/results.json"
go run ./cmd/spanalyzer profile assess --measurement "$out/run.json"
```

The receipt alone yields `runtime_only` for a single fixture on a private runtime.
A simultaneous fixture, a nonexclusive VM or another workload gives `shared`.
An external database with no evidence of ownership gives `unknown`.
Use `--observations FILE` to add a separate JSON record from the machine observer.

| JSON field | Evidence required |
| --- | --- |
| `measurement_sha256` | Digest of the exact `--measurement-out` file, including its final newline |
| `from`, `through` | RFC 3339 timestamps covering the entire run including setup and cleanup, on a clock aligned with the client |
| `exclusive_machine`, `other_workloads` | Boolean lease covering both client and server, and peak count of unrelated workloads over that interval |
| `cpu_quota_milli`, `memory_limit_bytes` | Positive effective budgets including any tighter enclosing limits |
| `throttled_us`, `memory_high_events`, `memory_max_events`, `oom_kills` | Nonnegative counter deltas over the interval |
| `peak_swap_bytes` | Maximum swap usage during the interval |
| `cpu_some_us`, `memory_some_us` | Optional [Linux PSI](https://docs.kernel.org/accounting/psi.html) `some` deltas in microseconds |

Leave an unobserved measurement null. A pair of idle snapshots cannot establish
continuous exclusivity. The observer must cover both machines if they differ.
A mismatched digest or incomplete time window fails. The caller supplies
the observations and remains responsible for their provenance.

`--require-isolated` exits 1 unless a single fixture on an owned runtime has
an exclusive allocation, zero unrelated work, and complete budget and pressure
evidence. The boundary is the VM, with no assertion about its physical host.
Check `assessment.pressure` separately. An isolated machine can throttle, and
`none_observed` applies only to the five required counters and any supplied
stall measurements. `assessment.pressure_signals` lists positive counters.
Even short stalls can occur without hitting the memory limit. When fixtures overlap,
assess their timings as load observations even if the whole VM was reserved.

### Compare index alternatives across a migration

Run the sequence below from the repository root with Docker and `jq`.
It writes both reports to a temporary directory and prints its path.

```sh
(
  set -eu
  unset SPANNER_EMULATOR_HOST SPANNER_OPTIMIZER_VERSION SPANNER_OPTIMIZER_STATISTICS_PACKAGE
  d=cmd/spanalyzer/testdata/profile_index_lifecycle
  out=$(mktemp -d)
  printf '%s\n' "$out"
  go build -o "$out/sqg" ./cmd/spanner-query-gen
  "$out/sqg" profile-compare --fixture "$d/existing.json" \
    --capture "$d/controls.json" --repeat 2 > "$out/controls.json"

  jq -r '.ddl[] + ";"' "$d/existing.json" > "$out/existing.sql"
  jq 'del(.ddl)' "$d/existing.json" > "$out/sparse.json"
  "$out/sqg" profile-compare --optimizer-version 9 \
    --fixture "$out/sparse.json" --fixture "$d/dense.json" \
    --baseline-ddl "$out/existing.sql" --candidate-ddl "$d/stored.sql" \
    --candidate-ddl "$d/overlap.sql" --candidate-ddl "$d/replaced.sql" \
    --capture "$d/workload.json" --measure-commit-stats \
    --mutation-scenarios "$d/writes.json" > "$out/schemas.json"

  jq -c --argjson updates 900 --argjson inserts 100 '
    .fixtures[] | .ordinal as $fixture | .report.candidates[] |
    (.comparisons[] | select(.case_id == "payload") | .commit_stats) as $update |
    (.mutation_scenarios[] | select(.case_id == "insert")) as $insert |
    def mutations($side):
      $updates * $update[$side].mutation_count +
      $inserts * $insert[$side].mutation_count;
    {fixture: $fixture, candidate: .matrix_candidate.ordinal,
     existing: mutations("baseline"), proposed: mutations("candidate")}
  ' "$out/schemas.json"
)
```

The first command compares v9 with and without `FORCE_INDEX`, then v8 and v9
without an index hint. Each run uses one snapshot and statistics package.
In two cold starts on Omni `2026.r4-lts.3` on 2026-12-14, both measured
rounds returned the same 11 ordered rows for tenant 0 of 50. With 1,000
events a minute apart and a cutoff at minute 500, v8 and v9 each scanned
1,000 rows from `Events`. Forcing `EventsByTenant` at v9 read 20 index
entries and 20 base rows.

The second command compares two tenant distributions (50 and 2 tenants)
with the same bindings and no index hint at v9. Each workload database gets
its own statistics package. `stored.sql` adds `Occurred` and `Payload` to
the existing index as stored columns. `overlap.sql` adds a second index on
`(Tenant, Occurred) STORING (Payload)`. `replaced.sql` keeps only the new index.

On Spanner Omni `2026.r4-lts.3` at v9, each layout returned the same ordered
`SELECT` results for a given distribution (11 rows for 50 tenants, 251 for
2 tenants). These scan counts and `CommitStats` measurements apply to this
seed and do not predict latency.

| Index layout | Rows scanned, 50 tenants | Rows scanned, 2 tenants | `UPDATE` mutations | Insert mutations | Projected mutations |
| --- | ---: | ---: | ---: | ---: | ---: |
| Existing | 1,000 | 1,000 | 2 | 5 | 2,300 |
| Stored columns | 20 | 500 | 4 | 7 | 4,300 |
| Both indexes | 11 | 251 | 4 | 7 | 4,300 |
| Replacement | 11 | 251 | 4 | 6 | 4,200 |

The existing layout read `Events`, the stored layout read `EventsByTenant`,
and both layouts with the new index read `EventsByTime`. Retiring the original
`(Tenant)` index reduced mutations per insert from 7 to 6. Updates to
`Payload` alone still cost 4 mutations because the original index never
stored `Payload`.

The projection weights the measured mutation count per operation by 900
one-row `Payload` updates and 100 one-row Mutation API inserts per period.
It assumes separate commits and equivalent rows with distinct insert keys.
Adjust both frequencies to your workload. Compare each candidate to its
baseline once, even when the baseline was reused.

Budget for one-time backfill separately. The example measures writes with
both indexes present and after replacement. It does not simulate a backfill.
Neither mutation counts nor `AVG_BYTES` measure stored bytes or billing.
Check the rest of the query mix, uniqueness, dependencies and forced hints
before deleting an index.

## Closed SQL choices

For `kind: sql` Spanner queries, `optional: sql_choice` selects exactly one
configured fragment at each `/*?choice:NAME*/ ... /*?end*/` marker. Every
concrete statement is analyzed and must have the same result row type. This
is part of the mutable `v1alpha` preview.

For a query with `Shard = @shard`, the following range selector permits exactly
three branches, without inventing a branch that has neither bound:

```yaml
sql: |
  SELECT Id FROM Events WHERE Shard = @shard
  /*?choice:bounds*/ AND CreatedAt BETWEEN @start AND @end /*?end*/
params:
- {name: shard, type: INT64}
- {name: start, type: TIMESTAMP}
- {name: end, type: TIMESTAMP}
- name: bounds
  type: STRING
  optional: sql_choice
  default: both
  choices:
    both: " AND CreatedAt BETWEEN @start AND @end"
    start: " AND CreatedAt >= @start"
    end: " AND CreatedAt <= @end"
```

The generated params struct has a string `Bounds` selector and `time.Time`
values for `Start` and `End`. An empty selector uses `default`; an unknown key
panics, matching the existing closed `orderby_choice` builder behavior. Only
the selected branch's real bind parameters enter the statement. Selectors
never become Spanner bind parameters. Bind names in comments and quoted text
are ignored. Values in choice fragments must be declared as required params;
the selector determines which values apply.

A second independent selector can choose `AND Active = "1"` or
`AND Pending = "1"`, producing six statements with the range selector. Put
correlated decisions into one selector rather than declaring independent
axes. Independent `omit_when_null` and `omit_when_empty` blocks still compose
with choices; the total is limited to 4,096 variants. Plan reports retain each
choice assignment, SQL digest and omitted binding list.

For `kind: sql`, `optional: null_is_null` keeps the predicate when a parameter
is `NULL`. Placing `/*?null_is_null:name*/ AND Name = @name /*?end*/` after
`WHERE TRUE` rewrites the equality to `Name IS NOT DISTINCT FROM @name`, or you
can write `Name IS NOT DISTINCT FROM @name` directly. In every expanded variant,
the statement must parse in `memefish`, the parameter must appear, and each
occurrence must be a direct operand on either side of `IS NOT DISTINCT FROM`,
allowing parentheses. `vet`, `generate`, and `check` reject `Name = @name` for
that parameter, including when another predicate compares it safely or when the
SQL uses `Name = @name OR (Name IS NULL AND @name IS NULL)`. This syntactic
check does not prove equivalence for arbitrary SQL.

For generated `kind: table` and `kind: index` key predicates, the generator
already supplies that comparison. Use `omit_when_null` when an absent value
should omit the predicate altogether. SQL choice does not change either meaning,
and `orderby_choice` remains available for closed ORDER BY clauses.
Open runtime ORDER BY expressions, table names, projection lists and INSERT
columns need an explicit finite allowlist before they can be verified this
way. Use separate named queries when row types differ. Row-count DML and
BigQuery optional variants remain unsupported.

Both `omit_when_null` and `omit_when_empty` omit the bound parameter along with
its optional fragment. Every reference to that parameter must appear inside a
block for the same parameter, even in a template without `sql_choice`. The
generator rejects any fixed reference or any reference inside another optional
parameter's block. The following query is invalid because the projected `@name`
sits outside that parameter's block.

```sql
SELECT @name AS n FROM Singers WHERE TRUE
/*?optional:name*/ AND Name = @name /*?end*/
```

Keep the predicate inside the block and project `Name` instead if that is the
intended value. These options apply to bound values only and do not provide
arbitrary dynamic SQL.

### Combining condition and `ORDER BY` choices

You can combine `sql_choice` and `orderby_choice` markers in one query to
enumerate a finite product of conditions and sort orders (here 2 x 2 = 4
variants). The example assumes a Spanner catalog named `app` with a
`Ledger` table, primary key `Id`, amount `Amount`, and boolean `Active`.
Both orders break ties with the primary key. The existing 4,096-variant limit, stable row-shape requirement,
marker rules, and explicit bindings still apply.

```yaml
queries:
  - name: FindLedger
    catalog: app
    kind: sql
    sql: |
      SELECT Id, Amount FROM Ledger WHERE TRUE
      /*?choice:state*/ AND Active /*?end*/
      /*?orderby:sort*/ ORDER BY Id /*?end*/
    result: {cardinality: many, struct: LedgerRow}
    params:
      - name: state
        type: STRING
        optional: sql_choice
        default: active
        choices:
          active: " AND Active"
          inactive: " AND NOT Active"
      - name: sort
        type: STRING
        optional: orderby_choice
        default: id
        choices:
          id: " ORDER BY Id"
          amount: " ORDER BY Amount DESC, Id"
```

### Warning on bare `ORDER BY` integer positions (`order-by-ordinal`)

Both `vet` and `plan report` emit the warning `order-by-ordinal` when a parsed
Spanner GoogleSQL query `ORDER BY` list contains a bare unsigned integer
literal, including inside expanded choice variants. The check emits a warning
only. It leaves the SQL and exit status unchanged. Reordering the SELECT list
can change a positional sort key. An ordinal alone does not predict a physical
Sort operator. Comparisons inspect the selected variants. Run `vet` to check
all choices. Each source query emits at most one `order-by-ordinal` warning.
You can suppress it under `rules.suppressions`
using scope `query/FindLedger` with a `reason`.

```yaml
rules:
  suppressions:
    - rule: order-by-ordinal
      scope: query/FindLedger
      reason: "Legacy positional sort order preserved for compatibility"
```

This warning does not cover computed expressions, window or aggregate `ORDER BY`
clauses, pipe-only syntax, or unparseable SQL. Keep separate named queries
for different result shapes. A truncated or masked observation may lose the sort clause or change
seekability. Use complete SQL with explicit bindings to verify a variant.

## Plan-report contracts

`plan-report` also has an experimental contract check mode. Plan contracts live
in a separate `v1alpha-plan-contracts` YAML file so the main
`spanner-query-gen.yaml` stays focused on DDL, SQL, DTOs, and write helpers.
Contracts are validated before SQL analysis or backend startup. Invalid modes,
operator families, or CEL syntax/types are errors even when a target is absent
or has failed. Valid contracts with unavailable targets remain `not_evaluated`.
Library callers can use `plancontract.Validate` without collecting a plan;
`ReadFile` and `Evaluate` enforce the same validation boundary. Dynamic CEL
results still require a boolean value at evaluation time.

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

Plan contracts target structural PLAN output only. Spanner Omni execution-plan
support is documented as a Preview / Pre-GA feature, so `plan-report` is
intended for development, testing, prototyping, and review workflows. The
operator work in this repository has not found an observable query optimizer
plan/operator vocabulary difference between Spanner Omni and the Cloud Spanner
DBaaS service, but DBaaS Spanner can receive optimizer/operator changes before a
matching Omni release. Do not treat plan contracts as production performance
guarantees.

See [`PLAN_CONTRACTS.md`](PLAN_CONTRACTS.md) for predefined contract names,
direct `forbid.operator_family` rules, CEL inputs, normalized topology fields,
`not_evaluated` target handling, and optimizer request/effective fields.

`plan-report` targets Spanner SQL only:

- included: configured queries with a Spanner catalog and generated `kind: sql`,
  `kind: table`, or `kind: index` SQL
- included: `kind: external_query` `inner_sql`, because the inner query is
  Spanner SQL
- included: configured DML with `row_count` / `row_set`, and generated write
  helpers with the `dml` method; PLAN acquisition rolls back without executing
- excluded: BigQuery outer SQL, BigQuery external dataset bindings, and
  mutation-only write helpers

Full machine-readable reports include `plan_source.api: analyze_query`,
`plan_source.render_tool: spannerplan`, backend identity fields with
`source: runtime_targets` for a command-owned Omni cold-start pin,
`source: manual` when `--backend-version` / `--backend-image-digest` supplied
caller assertions on an attached endpoint, or `source: external_unverified`
when an attached endpoint has no assertion, canonical target IDs such as
`query/ScanSingerIDsFast` and `query/ExternalQuerySingerIDs#inner`, target
inclusion/exclusion details, and normalization versions for the operator tree
digest and operator-family mapping.
`source: manual` is recorded as self-reported provenance, not as observed
backend evidence; `source: external_unverified` means both backend identity
fields are `not_recorded`. `source: runtime_targets` is the configured pin, not
an observation of a running container.
They also include `normalization.cel_input_defaults`, which records the replay
defaults used by CEL evaluation for absent optional fields in `operators[]` and
`operator_edges[]` in canonical order. CEL expressions that use raw
`raw_plan`/`raw_nodes` evaluator inputs are marked
`stability.replayable_from_report: false` because those raw protobuf inputs are
not serialized into the report.
The digest inputs are semantic bytes: rendered/generated SQL, resolved catalog
DDL, the canonical merged proto descriptor set when configured, and a
normalized operator tree that excludes temporary database IDs, timestamps,
runtime stats, row counts, and rendering width.
`target_summary.included_count` is the sum of `planned`, `errors`, and
`skipped`; `target_summary.excluded` is always present and is `[]` when there
are no targets excluded from the report target set. Skipped targets appear in
`queries[]`, are counted by `target_summary.skipped`, and are not duplicated in
`target_summary.excluded`. For `queries[].status: error | skipped`, only
target/input identity fields and the error message are reliable; SQL, DDL, and
proto descriptor digests are reliable only when present, and plan
normalization fields are absent.

Contract evaluator `v2` isolates runtime CEL errors such as an out-of-bounds
`access_paths[0]`. The affected contract is `not_evaluated` with
`reason: evaluation_error` and an error message; other contracts and acquired
plans remain in the artifact. `--check` fails for this state. Contract syntax,
type-checking, and configuration errors still fail before backend startup.
Historical `v1` artifacts retain their original evaluator identity. Guard
optional access with checks such as `size(access_paths) > 0` before indexing.

```yaml
queries:
- name: ScanSingerIDsFast
  catalog: app
  kind: table
  table: Singers
  order_by: none
  result:
    struct: SingerIDRow
```

## EXTERNAL_QUERY

`EXTERNAL_QUERY` connections are BigQuery catalog bindings. Each binding points
to a Spanner catalog.

```yaml
catalogs:
- name: app
  kind: spanner
  ddl: schema/spanner.sql

- name: analytics
  kind: bigquery
  project: example-project
  ddl: schema/bigquery.sql
  bindings:
    external_query_connections:
    - name: app_conn
      id: example-project.us.example-connection
      spanner_catalog: app

queries:
- name: ExternalQuerySingerIDs
  catalog: analytics
  kind: external_query
  binding: app_conn
  inner_sql: |
    SELECT SingerId
    FROM Singers
  outer_sql: |
    SELECT *
    FROM __external__
  result:
    cardinality: many
    struct: ExternalQuerySingerIDRow
```

If `outer_sql` is omitted, the generated BigQuery SQL is
`SELECT * FROM EXTERNAL_QUERY(...)`. If `outer_sql` is supplied, it must contain
exactly one `__external__` token where a table expression is valid, such as
`FROM __external__` or `JOIN __external__`.
The generator never adds `ORDER BY` to `inner_sql`; adding it manually can
prevent root-partitionable Spanner execution and still does not guarantee
BigQuery output order. Put ordering in `outer_sql` when the final BigQuery
result order matters.

## Spanner External Datasets

BigQuery Spanner external datasets are modeled as BigQuery catalog bindings,
not as `EXTERNAL_QUERY` shorthand. The generator models static catalog shape
only; it does not create BigQuery datasets, connections, IAM bindings, or
Terraform resources.

```yaml
catalogs:
- name: app
  kind: spanner
  ddl: schema/spanner.sql

- name: analytics
  kind: bigquery
  project: example-project
  bindings:
    spanner_external_datasets:
    - name: app_dataset
      dataset: analytics_spanner
      spanner_catalog: app
      spanner_database_uri: google-cloudspanner://reader@/projects/example-project/instances/app/databases/app
      location: US
      access:
        cloud_resource_connection_id: example-project.us.example-connection

queries:
- name: ExternalDatasetSingerNames
  catalog: analytics
  kind: sql
  sql: |
    SELECT SingerId, FirstName
    FROM `example-project.analytics_spanner.Singers`
  result:
    cardinality: many
    struct: ExternalSingerRow
```

The default external dataset projection policy is conservative:

- unsupported Spanner columns are rejected,
- named-schema Spanner tables are rejected,
- external dataset tables are read-only targets,
- DML or metadata mutation against an external dataset table is a planning
  error.

To match BigQuery's lossy external dataset projection behavior explicitly:

```yaml
projection:
  unsupported_columns: omit
  named_schema_tables: warn_and_omit
```

The canonical strict spelling is `reject`, which is also the default when a
projection policy is omitted. `error` and silent `named_schema_tables: omit`
are not v1alpha config values.

`spanner_database_uri` may include a database role, as in
`google-cloudspanner://reader@/projects/...`. The role is inferred into the
plan. If access verification evidence exists outside the generator, attach it
only when it is real evidence:

```yaml
access:
  cloud_resource_connection_id: example-project.us.example-connection
  verification_evidence:
    status: verified
    verifier: terraform-plan
    checked_at: "2026-05-04T10:30:00Z"
```

Config-supplied verification evidence is normalized in the plan as
`source: external_evidence`. `source: live_probe` is reserved for future
generator-owned live verification and is not a v1alpha config field.
When no evidence is supplied, the plan records `status: not_checked` without a
verification source.

## Writes

Writes declare branch semantics directly.

- `insert` uses `insert.columns`.
- `update` uses `update.columns` as the update mask.
- `upsert` requires `insert.columns` to match the exact set of writable
  primary key columns plus `update.columns`.
- `replace` is mutation-only.
- `delete` uses the table primary key, inferred when `key` is omitted.

For v1alpha writes, `key` is the table primary key set. If omitted, it is
inferred from the table DDL. Partial primary keys, unique-index keys, and future
conflict targets are not modeled by `key`.

Global `emit.spanner` gates generated write helpers. Operation-specific
incompatibility is applied after the global setting; for example, `replace`
never emits a DML helper.

Example:

```yaml
writes:
- name: UpsertSingerName
  catalog: app
  table: Singers
  operation: upsert
  input: SingerWrite
  key:
  - SingerId
  insert:
    columns:
    - SingerId
    - FirstName
    - LastName
  update:
    columns:
    - FirstName
    - LastName
```

For `operation: upsert`, v1alpha emits Spanner `INSERT OR UPDATE` semantics.
Spanner updates every non-key column listed in the statement when the row
already exists. v1alpha therefore rejects insert-only non-key columns. Use
separate writes, or a future `ON CONFLICT` strategy, when insert and update
branches need different value columns. The resolved plan records
`conflict_strategy: insert_or_update` as normalized semantics; public v1alpha
YAML does not expose a `conflict` block.

For `insert` and `replace`, include every `NOT NULL` column, including primary
keys and explicitly declared `HIDDEN` columns, unless the catalog supplies a
default or generates the column. Declaring `key` does not supply column values.
Explicit write column lists can name ordinary `HIDDEN` columns. Wildcard
projections and automatic non-key update expansion still exclude them.
Omit generated columns, including computed keys and implicit `rowid`, from
`insert.columns`. For example, with a computed `Shard` in
`PRIMARY KEY (Shard, SingerId)`, the input still includes `SingerId` and
omits `Shard`.

For `upsert`, the generator requires `insert.columns` to equal the exact set
of writable primary key columns plus `update.columns`, including writable
explicit `HIDDEN`, nullable, and defaulted keys even when Spanner would allow
omitting them. It rejects duplicate columns and insert-only non-key columns.
Mutation and DML builders (mutations only for `replace`) preserve the
configured order of `insert.columns`, and declaring `key` does not reorder
values.

When mutation helpers are enabled, `operation: upsert` emits a Spanner
`InsertOrUpdate` mutation helper. This does not allow branch-different column
sets: `InsertOrUpdate` uses one written column set, preserves unspecified
columns on existing rows, and still requires all insert-time `NOT NULL` values
to be supplied.

`input` names a write input struct. It may reuse a query result struct only
when that struct already contains every key and value field required by the
write and each field is valid for the required Spanner encode role. The
generator does not silently add write-only fields to a query DTO.

Spanner updates should normally declare touched columns because lock scope and
mutation count are cell-oriented. To intentionally update every non-key column:

```yaml
update:
  all_non_key_columns: true
```

## Rules

Suppressions are centralized under `rules.suppressions`. A suppression changes
diagnostic presentation only; it never removes plan facts such as omitted
columns, relation provenance, or catalog binding metadata. Severity overrides
are intentionally not part of v1alpha; they belong with a future stricter vet
policy layer.

```yaml
rules:
  suppressions:
  - scope: catalog-binding/analytics.app_dataset
    rule: external-dataset-access-unverified
    reason: access is validated by Terraform plan in CI
    owner: platform
    expires: "2026-12-31"
```

Supported scope prefixes are `query/`, `write/`, and `catalog-binding/`.
`expires`, when present, must use `YYYY-MM-DD` format.

## Design Direction

See [DESIGN.md](../spanner-query-gen/DESIGN.md) for the broader design, sqlc/yo comparison,
architecture direction, and roadmap.
