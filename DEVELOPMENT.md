# Development and verification

Run these commands from the repository root unless a module directory is
specified. Use the Go toolchain declared in `go.mod` and the repository's
`mise.toml` tasks. The committed `go.work` connects five modules; a root
`go test ./...` does not test nested modules.

- [Local checks and push gate](#local-checks-and-push-gate)
- [Runtime pins and container checks](#runtime-pins-and-container-checks)
- [Documentation and evidence maintenance](#documentation-and-evidence-maintenance)

## Local checks and push gate

The repository root provides verification tasks across all five modules
and the currently pinned target runtimes:

```sh
mise run lint               # all five Go modules
mise run check-mod-tidy     # fail if go mod tidy would change module files
mise run govulncheck        # all five Go modules
mise run pre-push           # tidy + standalone builds + lint + govulncheck
mise run check-library-deps # offline Go API import boundaries
mise run verify-local       # modules, generated evidence, OKF, Markdown policy
mise run verify-containers  # exact Emulator/Omni manifests; no evidence writes
mise run verify-managed     # point-in-time checks against TEST_REAL_SPANNER_DATABASE
mise run verify-current     # local + containers + managed
```

`check-mod-tidy` runs `go mod tidy` in each module and fails if module files
change; it can leave those changes in the checkout for inspection.

Activate the versioned pre-push hook once in each clone:

```sh
mise run hooks-install
```

The hook runs `mise run pre-push`, the same tidy, standalone-build, lint, and
govulncheck gates as CI, and blocks a push when any of them fail. Git does not activate
repository hooks on clone, so the installation step is intentionally explicit.
`git push --no-verify` can still bypass a local hook; CI remains the
authoritative shared gate.

### Compare pipe query recognition offline

Compare the existing GoogleSQL frontend fallback with the experimental
zetajones recognizer on individual statements. This developer command
calls both directly. It does not execute SQL or change how `classify_sql`
or PROFILE handles a statement.

```sh
go run ./cmd/internal/pipequery/compare <<'JSONL'
{"id":"plain","sql":"FROM T |> SELECT id"}
{"id":"in","sql":"FROM T |> WHERE k IN @{JOIN_METHOD=HASH_JOIN} (SELECT k FROM U)"}
JSONL
```

Both accept `plain`. Only `current` accepts `in`. For that row the
`zetajones_rejection` field reports `parse_error`.
With `GOWORK=off`, use `go -C cmd run ./internal/pipequery/compare`
with the same input.

- Supply one UTF-8 JSON object per line under 16 MiB with a nonempty string
  `id` and a string `sql`. Use opaque IDs. The output echoes them and
  omits SQL text and hint values.
- Compare `current` and `zetajones`, counting `skipped: true` inputs
  (those without `|>`) separately. The GoogleSQL frontend explicitly
  enables pipe syntax on default language options. The zetajones
  parser uses its full default feature set, so non-pipe syntax such
  as `QUALIFY` can differ. Only zetajones reports a rejection reason
  (`zetajones_rejection`), so two rejections do not establish a
  common reason.
- If both accept and either finds a leading hint, `hints` reports `match`
  or `different` for the byte ranges of the hint, keys and values.
  A span difference alone says nothing about runtime behavior.
- Discard partial output if the command exits with an error.

### Compare GoogleSQL masks with a second lexer

The developer command compares strict and structural masking against
zetajones. The regular `spanalyzer` binary still uses memefish alone for
SQL masking.

```sh
go run ./cmd/internal/observecompare replay <<'JSONL'
{"sql":"SELECT TRUE, 'example'"}
{"sql":"SELECT 'example'","cut_bytes":10}
JSONL
```

Supply one UTF-8 JSON object per line under 16 MiB. An optional string
`id` is ignored. A full `sql` string follows `observe mask` rules (1 byte
to 8 MiB). Setting `cut_bytes` passes the first N bytes to the
`observe capture` masker with `TEXT_TRUNCATED` set. N can range from
zero to the smaller of the input length in bytes and 64 KiB. A cut can
split a UTF-8 character. To replay an already truncated sample, specify
its full byte count.

Replay reports a line number and both mask modes. Inspect `text_match`
and compare `current_incomplete` with `candidate_incomplete` separately.
The optional `rejection` distinguishes `invalid_utf8`, `lexer_error` and
`unsupported_token` (for example, a macro). Both passes share a rendering
policy. On a lexical error memefish can retain a masked prefix while
zetajones discards its token stream. The comparison uses `?` and marks
that candidate incomplete. Neither the input, the masked strings, IDs nor
lexer messages appear in replay reports. Discard partial results on error.

To compare one mode during an invocation, pass `mask` or `capture` with
the usual observe flags. Only `capture` connects to a database.

```sh
printf '%s\n' 'SELECT 42' | go run ./cmd/internal/observecompare mask --input -
go run ./cmd/internal/observecompare capture --database "$DATABASE" --sql-mask structural
```

With the workspace disabled, use
`GOWORK=off go -C cmd run ./internal/observecompare` from the repository root.

Standard output keeps the regular result, including identifiers. Standard
error receives one comparison record per retained SQL text, in output
order. For `capture`, match records to `query_stats.rows` entries that
include `sql`. Omitted text and PROFILE JSON skip the lexer. On failure,
standard error can also contain plain text. A comparison write failure
returns a nonzero status even if standard output is complete.

The command never prints the candidate mask. Its lexer can interpret
part of a malformed literal as an identifier, even when the mask appears
complete.

### Generated-client offline tests

The `generatedclients` tests exercise generated code against real BigQuery and Spanner Go clients using an in-memory HTTP transport and gRPC listener.

```sh
GOWORK=off go -C internal/querygen/testdata/clients mod download
go test -tags=generatedclients -count=1 -run '^TestGeneratedClients$' ./internal/querygen
```

The first command downloads the fixture's pinned dependencies outside the
five-module workspace. Once the workspace and fixture dependencies are
cached, the tests run offline without emulators or credentials. Generated
files go to a temporary copy of the fixture. CI enables this tag for the
root tests. Run the commands above separately from `mise run verify-local`.

## Runtime pins and container checks

When using an active Colima Docker context, pass both the host socket and the
container-side socket to testcontainers. A working `docker info` alone does not
ensure that testcontainers can discover the daemon or mount its cleanup socket:

```sh
DOCKER_HOST="$(docker context inspect --format '{{.Endpoints.docker.Host}}')" \
TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=/var/run/docker.sock \
mise run verify-containers
```

[`runtime_targets.json`](runtime_targets.json) is the single source of truth
for the descriptive tags and platform-specific OCI manifest digests used by
Emulator and Omni tests. Container check commands compare live catalog surfaces
with retained evidence and emit compact JSON; they do not create new captures.
The Omni integration suites share one runtime in `verify-containers`.

The current defaults are Emulator `1.5.59` and Omni `2026.r4-lts.3`.
Run `mise run verify-emulator-1-5-62` to check the alternative Emulator
image on the host architecture. This tests schema drift and the CLI integration
suite. Expression indexes in this version retain their keys in `GetDatabaseDdl`
even though `INDEX_COLUMNS` still omits those expressions. The default capture
and its expected gaps remain separate.

The [cmd](cmd/go.mod), [survey](survey/go.mod), and [tools](tools/go.mod)
modules each declare their `spanemuboost` dependency. Its Omni startup
support remains experimental. `runtime_targets.json` selects the test images
independently of the library defaults. It also pins Omni `2026.r5.2` and
`2026.r6` by platform. Use one of these tasks to select an Omni version.

```sh
mise run verify-omni-integration
mise run verify-omni-r5-integration
mise run verify-omni-r6-integration
# Equivalent r6 selection from the tools module:
go run ./omni-integration-runner --repo-root .. --omni-version 2026.r6
```

The unqualified task always selects the default. Unknown version names
fail before a container is started. Each report records the selected tagged
manifest reference; an available image tag alone is not runtime verification.

On Linux arm64, LTS.3 passed all three suites. On r5.2 and r6, query
generation and schema reconstruction passed, but all 18 remote-function PLAN
requests returned `Internal` (two inputs, optimizer versions 1–9). The
[three-image comparison](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/omni-r6-integration-20261202.md)
includes the SQL and test commands.

These are the checked-in selections, not a live release-discovery result.
`verify-managed` requires `TEST_REAL_SPANNER_DATABASE` and configured credentials;
its observations are point-in-time. New disposable-database investigations need
their own authorized lifecycle and are not implied by editing documentation.

## Documentation and evidence maintenance

Keep library guidance in [godoc](doc.go) and runnable Go Example tests, analyzer
command usage in the [command guide](cmd/spanalyzer/ANALYZE.md), and query
generator UX in [its guide](cmd/spanalyzer/README.md). The root README is
the starting point, not a second detailed manual.

Use the [documentation authority guide](knowledge/concepts/documentation-authority.md)
to distinguish implemented behavior, intended design, backlog, and evidence.
Store dated investigations and compact results in
[spanalyzer-research](https://github.com/apstndb/spanalyzer-research). Its
[verification register](https://github.com/apstndb/spanalyzer-research/blob/main/knowledge/references/verification-register.md)
links each topic to its evidence and next check. Use commit-pinned links
for results and keep executable tests and inputs here. See the
[evidence lifecycle](knowledge/concepts/evidence-lifecycle.md#minimum-retained-evidence).

When adding or removing Markdown outside the bundle, update the
[repository-document inventory](knowledge/references/repository-documents.md).
Bundle concepts also need metadata, directory reachability, and publication
inventory membership as described in [AGENTS.md](AGENTS.md). Run:

```sh
(cd tools && go run ./okf-check --repo-root .. --gate all)
(cd tools && go run ./markdown-language-check --repo-root ..)
```

These checks do not publish to Google Cloud. Use `--publication-require-clean`
for a committed bundle before any separately authorized synchronization.

### Checking an independent research bundle

Run `make check` in the research repository to use its pinned tools. To
test a checker change here against that bundle, set `RESEARCH` to the
absolute path of the research checkout and run this from `tools/`.

```sh
go run ./okf-check --repo-root "$RESEARCH" --repository spanalyzer-research --gate all
```

The research checkout owns its publication inventory and evidence hashes. A clean manifest pins links to that repository. Ordinary spanalyzer checks do not require a second checkout.
