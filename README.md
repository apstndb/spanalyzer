# spanalyzer

[![Go Reference](https://pkg.go.dev/badge/github.com/apstndb/spanalyzer.svg)](https://pkg.go.dev/github.com/apstndb/spanalyzer)

`spanalyzer` is an experimental Go library and CLI toolkit for Cloud Spanner
GoogleSQL: it infers query result types from DDL, generates Go query code,
inspects query plans, and estimates mutation-count intervals. BigQuery analysis
is also available. APIs remain experimental. Query-generator configuration uses a mutable
`v1alpha` schema with no stable `v1` config.

Previously named `go-googlesql-spanner-poc`, the project uses
[memefish](https://github.com/cloudspannerecosystem/memefish) and the
[GoogleSQL frontend Go binding](https://github.com/goccy/go-googlesql) as
implementation details; experimental low-level APIs may expose their types
directly.

## Usage

Build the experimental unified command from this checkout with
`go build -o spanalyzer ./cmd/spanalyzer`, or run it directly with
`go run ./cmd/spanalyzer`. Start with `--help` or the
[command migration table](knowledge/concepts/library-boundaries.md#replace-the-commands).
During this preview, the three original entry points share the same handlers.

To package a preview `spanalyzer` binary alongside its eight matched skill
folders from one clean revision without changing personal skill installations,
see
[Build a matched bundle](knowledge/concepts/library-boundaries.md#build-a-matched-bundle).

Install the public preview from outside a checkout with
`go install github.com/apstndb/spanalyzer/cmd/spanalyzer@main`. For a
reproducible build, use `@<commit>` in place of `@main`.

Verify the executable with `command -v spanalyzer` and `spanalyzer version` (or
`--version`). That command emits `spanalyzer.version/v0alpha1` JSON with
`module_version`, `root_module_version`, optional `root_replaced`, `vcs.revision`,
and `vcs.modified` (`null` when unknown), though some fields may be absent. Record
available fields alongside CLI flags and source hashes, or use
`go run ./cmd/spanalyzer` from a verified matching checkout when the binary is
missing or stale.
A Go build stamp of `(devel)`, such as from a local workspace, does not identify a
pinned module revision.

Infer result types from a schema and a compiled descriptor set.

```sh
go run ./cmd/spanalyzer analyze \
  --ddl testdata/order-proto-schema.sql \
  --proto-descriptors-file testdata/protos/order_descriptors.pb \
  --sql 'SELECT OrderInfo.order_number FROM Orders'
```

Output excerpt:

```yaml
fields:
- name: order_number
  type:
    code: STRING
```

See the [analyzer command guide](cmd/spanalyzer/ANALYZE.md) for query
parameters, standalone expressions, output formats, metadata catalogs, and
BigQuery federation.

You can also estimate write mutation counts statically (preview):

```sh
go run ./cmd/spanalyzer analyze --mode mutation_count \
  --ddl testdata/mutation-count/schema.sql \
  --mutations-file testdata/mutation-count/update.json --output json
```

From the schema alone, this command reports `[3,6]`. Passing
`--mutation-facts-file testdata/mutation-count/old-row.json` narrows the
estimate to `3` only under those supplied old-row assertions, not as a universal
price for the write. Intervals count Spanner mutation units rather than commit
bytes, latency, or commit success. See the
[mutation-count feature map](knowledge/concepts/mutation-count-analysis.md) for
library, CLI, transaction, queue, and measurement workflows.

For offline SQL and profile masking, bounded `SPANNER_SYS` and index capture, or
nonlocking `SELECT` `PLAN` checks on an authorized GoogleSQL database without
replaying queries, see
[read-only observation](cmd/spanalyzer/README.md#observe-googlesql-without-replay).

### Agent skill (experimental)

Choose one or more workflows. Each directory under [skills](skills/) is
self-contained. Copy the whole directory, including `SKILL.md`, to a search
path below, replacing `spanalyzer` in the example paths and invocations with the
chosen skill name. Run the CLI from the same checkout or bundle.

| Skill | When to use it |
| --- | --- |
| [spanalyzer](skills/spanalyzer/SKILL.md) | Infer types and classify mixed SQL offline |
| [spanalyzer-schema](skills/spanalyzer-schema/SKILL.md) | Inspect index keys, implicit columns and `STORING` coverage offline |
| [spanalyzer-codegen](skills/spanalyzer-codegen/SKILL.md) | Validate a config, preview Go readers or check generated files |
| [spanalyzer-plan](skills/spanalyzer-plan/SKILL.md) | Inspect a saved plan or collect one on Omni |
| [spanalyzer-profile](skills/spanalyzer-profile/SKILL.md) | Inspect measured work or compare captures with the same bindings |
| [spanalyzer-mutations](skills/spanalyzer-mutations/SKILL.md) | Estimate mutation units and narrow bounds with old rows |
| [spanalyzer-experiment](skills/spanalyzer-experiment/SKILL.md) | Compare seeded workloads and assess measurement isolation |
| [spanalyzer-txn](skills/spanalyzer-txn/SKILL.md) | Inspect transaction evidence or run controlled contention tests on Omni |

| Agent | Repository directory (relative to the repository root) | User directory | Invocation |
| --- | --- | --- | --- |
| Codex | `.agents/skills/spanalyzer/` | `~/.agents/skills/spanalyzer/` | `$spanalyzer` |
| Claude Code | `.claude/skills/spanalyzer/` | `~/.claude/skills/spanalyzer/` | `/spanalyzer` |
| Antigravity CLI | `.agents/skills/spanalyzer/` | `~/.gemini/config/skills/spanalyzer/` | `/spanalyzer` |

Codex and Antigravity CLI can share one repository copy. The Codex example
was also verified with the skill in `~/.codex/skills/spanalyzer/`.

With the `Singers` table DDL available, try this prompt in Claude Code or
Antigravity CLI. In Codex, start it with `$spanalyzer`.

```text
/spanalyzer Using the Singers table DDL, infer the result types of SELECT SingerId, BirthDate, SingerInfo FROM Singers.
```

The inferred fields are `SingerId` (`INT64`), `BirthDate` (`DATE`), and
`SingerInfo` (`BYTES`).

For write estimates on the same table, use `$spanalyzer-mutations` in Codex or the following invocation.

```text
/spanalyzer-mutations Estimate mutation units for setting only LastName to "Reed" on the existing singer with SingerId 1. Compare an unknown old surname with the old rows (Ada, Reed) and (Ada, Park).
```

With a secondary index on `(FirstName, LastName)`, the offline estimate is
2–4 mutation units when the old surname is unknown. Supplying the old row
narrows it to 2 for `(Ada, Reed)` (index entry unchanged) or 4 for
`(Ada, Park)` (index entry replaced).

[Managed Spanner CommitStats](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/singers-mutation-count-managed-20261204.md) matched these estimates in four single-row commits, returning counts of 2 and 4.

## Library components

Already have a decoded Spanner result? Use
[`plancontract/plan`](plancontract/plan/) for operators and access paths,
[`profile.Summarize`](profile/) for execution counters or
[`gocode.Row`](gocode/) for a Go row declaration. These operations need
no database connection or SQL frontend.

For local SQL, parse DDL once with [`ddl.Parse`](ddl/). Inspect the
[schema](schema/), infer statement results with [`analyze.New`](analyze/), or
estimate writes with [`mutationcount.New`](mutationcount/). Summarize measured
work with [PROFILE summary](profile/), or compare complete captures with
[`compare.Captures`](profile/compare/) to check typed bindings and results.
Use [`txn`](txn/) to compare saved transaction observations by case and round.

To embed analysis in Go programs, see the
[package documentation](https://pkg.go.dev/github.com/apstndb/spanalyzer) for
convenience analyzers, composable catalogs, result converters, and the
mutation-count preview API. The Go `Example` tests provide runnable API examples.

## Documentation map

| Goal | Start here |
| --- | --- |
| Choose a CLI workflow with a coding agent | [Experimental agent skills](#agent-skill-experimental) |
| Call the Go library and browse runnable examples | [Package documentation](https://pkg.go.dev/github.com/apstndb/spanalyzer) |
| Analyze SQL types or mutation counts from the CLI | [Analyzer command guide](cmd/spanalyzer/ANALYZE.md) |
| Generate Go query code or collect plan reports | [Query generation, PLAN and PROFILE](cmd/spanalyzer/README.md) |
| Author or evaluate structural plan contracts | [Plan contracts](cmd/spanalyzer/PLAN_CONTRACTS.md) and [planvocab](plancontract/planvocab/README.md) |
| Build, test, or work with pinned runtimes | [Development guide](DEVELOPMENT.md) |
| Read architecture notes and observations | [Knowledge bundle](knowledge/index.md) |
| Track engine behavior across versions | [Verification register](https://github.com/apstndb/spanalyzer-research/blob/main/knowledge/references/verification-register.md) and [engine histories](https://github.com/apstndb/spanalyzer-research/blob/main/knowledge/research/runtime-verification/index.md) |
| Check open work or repository agent guidelines | [TODO](TODO.md) and [AGENTS](AGENTS.md) |

Design documents describe intended architecture, whereas implementation-status
documents record current gaps; see the
[documentation authority guide](knowledge/concepts/documentation-authority.md)
for how they relate. [spanalyzer-research](https://github.com/apstndb/spanalyzer-research)
holds the dated studies and evidence. Building and testing spanalyzer
requires only this checkout.

## Modules

A checked-in `go.work` workspace links five Go modules so heavy runtime and
container dependencies stay isolated from core packages:

| Module | Responsibility and dependency boundary |
| --- | --- |
| Root `github.com/apstndb/spanalyzer` | Catalogs, SQL and mutation analysis, type conversion, offline metrics, and Go source generation without containers |
| [`plancontract`](plancontract/) | Spanner plan normalization and structural contract evaluation without the GoogleSQL frontend or container dependencies |
| [`cmd`](cmd/) | Unified CLI, compatibility commands, and optional runtime integrations |
| [`survey`](survey/) | Schema discovery, DDL reconstruction, and cross-engine evidence producers; independently testable with `GOWORK=off` |
| [`tools`](tools/) | Developer probes and repository checks; may depend on container tooling |

## Why plan inspection

Plan tooling captures, normalizes, and checks Spanner execution plans against
explicit structural contracts so plan reviews are repeatable across changes.
Structural `PLAN` topology does not prove query latency, CPU consumption, or
production workload performance; see
[query-plan inspection](knowledge/concepts/query-plan-inspection.md) for the
workflow and its evidence boundaries.

## Limitations

The analyzer derives result types and structural metadata from DDL and catalogs
rather than executing database queries; opt-in measurement in the query
generator is a separate workflow. Protocol Buffer bundles require compiled
descriptor sets, Spanner Graph metadata support is partial, and dialect-specific
features have explicit support boundaries documented in the
[package documentation](https://pkg.go.dev/github.com/apstndb/spanalyzer) and
[analyzer command guide](cmd/spanalyzer/ANALYZE.md).

## Repository verification

The [development guide](DEVELOPMENT.md) covers validation across all five
modules, the pre-push gate, container prerequisites, and opt-in managed
verification. [`runtime_targets.json`](runtime_targets.json) records the
checked-in runtime selections used by those checks; a pinned version records a
verification target, not a claim that it is the latest public release.

## License

This project is licensed under the Apache License 2.0.

The source distribution does not vendor
[`github.com/goccy/go-googlesql`](https://github.com/goccy/go-googlesql) or its
embedded `googlesql.wasm` artifact. Binary distributions built from this
project do include that dependency transitively, so distributors should include
the relevant third-party license notices for at least:

- [`github.com/goccy/go-googlesql`](https://github.com/goccy/go-googlesql) and
  [`github.com/goccy/googlesql-wasm`](https://github.com/goccy/googlesql-wasm),
  which are MIT licensed.
- [`github.com/google/googlesql`](https://github.com/google/googlesql), the
  GoogleSQL frontend embedded in that WASM artifact, which is Apache-2.0
  licensed.

If future releases vendor dependencies or attach compiled binaries, add the
corresponding third-party license and NOTICE material to those release
artifacts.
