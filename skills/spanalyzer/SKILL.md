---
name: spanalyzer
description: Infer Spanner GoogleSQL result types, check parameter types, or classify a mixed SQL file offline. Use for static type and SQL classification questions before generating Go.
---

# Analyze Spanner GoogleSQL

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

`spanalyzer analyze --mode classify_sql` labels mixed statements by kind so callers
can route DDL separately from seed DML. Enumerate only allowlisted dynamic
identifiers, projections, sort orders, and `INSERT` shapes, bind values, and split
divergent result shapes into typed queries.

Run `spanalyzer version --json --skills-dir skills` to check the eight known
`SKILL.md` entry points against digests compiled into the binary (and refresh
digests with `go generate ./cmd/spanalyzer` after skill changes), keeping in mind
that this check does not establish build provenance.

## Infer a row type

```sh
spanalyzer analyze --sql 'SELECT @id AS id' --param id=INT64 --output json
```

Expect `fields[0].name` to be `id` and `fields[0].type.code` to be `INT64`. Report
fields in order, keeping nested names and array element types. Supply parameter
**types** here, and keep actual bind values for execution.

Pass `--ddl` for application tables and `--proto-descriptors-file` for referenced
proto bundles.

```sh
spanalyzer analyze \
  --ddl testdata/order-proto-schema.sql \
  --proto-descriptors-file testdata/protos/order_descriptors.pb \
  --sql 'SELECT OrderInfo.order_number FROM Orders' --output json
```

## Split a mixed SQL file

Run `analyze --mode classify_sql --sql-file <file> --output json` and read
`statements[].kind` (`ddl`, `dml`, `query`, `other`). Preserve order when extracting
DDL and report parse failures. Inferred types alone cannot establish runtime
acceptance, Go reader compatibility, an access path or a mutation count.

Use `spanalyzer-schema` for declared index keys and column coverage,
`spanalyzer-codegen` for generated Go readers, `spanalyzer-plan` for access paths,
`spanalyzer-profile` for execution measurements, and `spanalyzer-mutations` for write
estimates. Each skill works independently.
