---
name: spanalyzer
description: Infer Spanner GoogleSQL result types, check parameter types, or classify a mixed SQL file offline. Use for static type and SQL classification questions before generating Go.
---

# Analyze Spanner GoogleSQL

Run from an existing spanalyzer checkout containing `cmd/spanalyzer`. Use absolute
paths for files from other projects. Record the revision with `git rev-parse HEAD`
when saving evidence. The commands below work offline.

## Infer a row type

```sh
go run ./cmd/spanalyzer analyze --sql 'SELECT @id AS id' --param id=INT64 --output json
```

Expect `fields[0].name` to be `id` and `fields[0].type.code` to be `INT64`. Report
fields in order, keeping nested names and array element types. Supply parameter
**types** here, and keep actual bind values for execution.

Pass `--ddl` for application tables and `--proto-descriptors-file` for referenced
proto bundles.

```sh
go run ./cmd/spanalyzer analyze \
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
