# Repository Guidelines

This file provides shared guidance for coding agents working in this repository.
Keep it short and update it only with information that would cause real mistakes
if omitted.

## Project Overview

`spanalyzer` (formerly `go-googlesql-spanner-poc`) is a Spanner analyzer
framework: an experimental Go library and CLI toolkit for deriving Cloud
Spanner GoogleSQL query result row types from Spanner DDL. It parses DDL
with `github.com/cloudspannerecosystem/memefish` and analyzes queries with
`github.com/goccy/go-googlesql`; treat both as implementation details rather
than part of the public contract.

The local directory name `spanner-analyzer` intentionally differs from the
repository name `apstndb/spanalyzer`; do not propose renaming the directory.
A v1 config freeze is deliberately deferred; `v1alpha` stays the mutable
preview channel.

Use "GoogleSQL frontend" for the analyzer/catalog library formerly named
ZetaSQL, and "Spanner GoogleSQL" for Cloud Spanner's SQL dialect. Mention
ZetaSQL only for historical upstream API, repository, or symbol names.

The CLI entry point is `cmd/spanalyzer/main.go`. Keep handlers in `cmd/internal`
and the original command paths as thin wrappers during migration. Shared row
rendering lives in `internal/gorow`. Keep the `schema`, `gocode`, `profile`, `txn` and
`plancontract/plan` imports small. Run `mise run check-library-deps` after
changing them and keep the agent skills aligned with their own commands.

The repository is a five-module Go workspace (see `go.work`): the root
analyzer module, `plancontract`, `cmd`, `survey`, and `tools`.
`go test ./...` covers only the current module; run tests per module
directory. Dependency-weight rules to preserve:

- `plancontract` normalizes raw `spannerpb.QueryPlan` values and evaluates
  plan contracts. Never add dependencies on go-googlesql, memefish,
  spanemuboost, or container tooling there.
- The root module must not depend on spanemuboost, testcontainers, the
  Docker client, or spannerplan; those belong in `cmd`
  and `tools`. The `survey` module may use spanemuboost for environment probes
  and schema reconstruction tests but must remain independently testable with
  `GOWORK=off`.

## Essential Commands

Use the Go toolchain declared in `go.mod`.

```sh
mise run lint
mise run check-mod-tidy
mise run check-standalone-builds
mise run govulncheck
mise run pre-push
go test ./...
(cd plancontract && go test ./...)
(cd cmd && go test ./...)
(cd survey && GOWORK=off go test ./...)
(cd tools && go test ./...)
go build ./...
go run ./cmd/spanalyzer analyze --ddl testdata/order-proto-schema.sql \
  --proto-descriptors-file testdata/protos/order_descriptors.pb \
  --sql 'SELECT OrderInfo.order_number FROM Orders'
```

Run `mise run hooks-install` once per clone to activate the versioned pre-push
hook. It invokes `mise run pre-push`, which is the same tidy, standalone-build,
lint, and govulncheck gate used by CI. CI remains authoritative because local hooks can
be bypassed.

Run `gofmt` on edited Go files. Run the per-module tests above (at least the
modules you touched) before reporting a change as complete.

## Implementation Notes

- `internal/catalogmodel` owns the mutable catalog. Keep `schema` independent
  of the SQL parser. Use `ddl.Parse` for immutable snapshots, `analyze` for
  statement results and `mutationcount` for offline write accounting.
- `GoogleSQLCatalog` registers tables, views, property graphs, functions,
  models, and type information into `go-googlesql` objects.
- `GoogleSQLHelper` owns parse/analyze/unparse/resolved-AST helper calls against
  a GoogleSQL catalog.
- Result conversion from GoogleSQL analyzer output to Spanner protobuf metadata
  lives in `resultconv.go`; keep it separate from catalog construction.
- `internal/workload` owns SQL variant selection, binding subsets and target
  IDs for generation, PLAN and PROFILE. Keep configuration and Go naming in
  `internal/querygen` and out of the public row renderer.
- Regular indexes, vector indexes, and search indexes are intentionally
  ignored for row-type analysis because they do not affect logical query
  result row types. Regular index metadata is still retained for query code
  generation (`kind: index`).
- Property graph support registers graph node and edge tables, labels, and
  direct column property definitions in GoogleSQL. More advanced graph
  metadata, including arbitrary property expressions and dynamic
  labels/properties, remains limited.
- Proto bundle support follows Spanner's input shape: DDL names active proto
  bundle types, while descriptor set files provide Protocol Buffers metadata.
  The supplied descriptor set is loaded into the GoogleSQL frontend descriptor
  pool so active proto and enum types can be registered as native analyzer
  types and converted back to Spanner row metadata.

## Testing Guidelines

Keep tests close to the code under test:

- DDL catalog behavior: `catalog_test.go`, `ddl/` and `internal/catalogmodel/`
- Typed statements and write accounting: `analyze/` and `mutationcount/`
- GoogleSQL analyzer behavior: `analyzer_googlesql_test.go`
- Query generator behavior: `internal/querygen/*_test.go`
- Query generator CLI and integration behavior: `cmd/internal/querycli/*_test.go`

When a new Spanner GoogleSQL function appears in documentation or on a
runtime, add a minimal reproducible SQL case in a new dated batch and link
it from the runtime index. Follow the [typed function atlas](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/seek-type-function-atlas-20261202.md)
for the function index and evidence format. Where valid, test the function on
the key and on the bound value. Record the runtime and the operators that own
the seek, split and residual conditions, or why the case could not run.

For PLAN and PROFILE comparisons after `ANALYZE`, prefer the per-query
`optimizer_statistics_package` option with the generated package name.
Record the effective package from PROFILE query statistics. Use the
default selection when testing automatic adoption itself. See the
[selectivity and ANALYZE replay](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/managed-profile-184-20261212.md#unforced-access-paths-and-analyze).

Prefer focused regression tests using small inline DDL. For proto tests, use
the descriptor fixture at:

```text
testdata/protos/order_descriptors.pb
```

## Documentation Guidelines

The [`knowledge/`](knowledge/index.md) bundle covers the program. Keep
commands, design and status documents at their repository-native paths.
Link them from OKF concepts. Keep reusable probes, regression fixtures,
survey captures and their producer contracts here. A clean checkout must
build and test without a sibling repository or network access to research.

Write dated studies and compact evidence in
[spanalyzer-research](https://github.com/apstndb/spanalyzer-research). Follow its
[authoring guide](https://github.com/apstndb/spanalyzer-research/blob/main/knowledge/research/index.md)
and update the [verification register](https://github.com/apstndb/spanalyzer-research/blob/main/knowledge/references/verification-register.md)
and relevant runtime histories there. Links for navigation or authoring
may follow `main`. Pin citations for measured results to a full research
commit. Retain inputs, versions, failure details and measurements.
Keep bulk logs in task scratch or CI artifacts. Check consumers and hashes
before retiring evidence. See
[Evidence lifecycle](knowledge/concepts/evidence-lifecycle.md#minimum-retained-evidence).

When adding or removing tracked Markdown outside the program bundle, update
[`knowledge/references/repository-documents.md`](knowledge/references/repository-documents.md).
Every non-`index.md` concept must have YAML frontmatter with a non-empty
`type` and be reachable through directory indexes from `knowledge/index.md`.
Keep the transfer ledger and the frozen legacy baselines in `tools/okf-check`
intact. The research checkout owns its active inventory.

Non-Markdown discovery is intentionally narrower than repository inventory.
[`knowledge/references/repository-assets.md`](knowledge/references/repository-assets.md)
classifies contract schemas, plan-vocabulary artifacts, executable plan
evidence, and reusable fixtures. Do not extend it into a census of general Go
sources, module files, CI configuration, IDE metadata, or other operational
files. Inventory membership is discovery metadata, not evidence that an asset
supports a claim; `planvocab` continues to derive its authoritative hashed
inputs from `catalog_source.info.local_evidence`.

Run the OKF checks from the `tools` module after changing the bundle or either
inventory:

```sh
go run ./okf-check --repo-root .. --gate all
go run ./markdown-language-check --repo-root ..
```

The `all` gate includes the checked Knowledge Catalog publication inventory.
It does not write to Google Cloud. Use `--publication-manifest <temporary-path>`
to inspect a candidate manifest; require a committed bundle with
`--publication-require-clean` before any external synchronization.

## Coding Style

Follow idiomatic Go and `gofmt`. Keep helpers small and explicit. Avoid broad
refactors unless they directly support the DDL or query-semantics behavior being
implemented. Saved files, comments, commit messages, and documentation in this
repository should be written in English.
