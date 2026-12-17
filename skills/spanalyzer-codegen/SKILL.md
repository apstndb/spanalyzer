---
name: spanalyzer-codegen
description: Validate a spanalyzer v1alpha query configuration, inspect its offline Go generation plan, preview Go readers or check generated files for drift. Use for generation diagnostics and code review.
---

# Validate and preview generated Go

Run from a spanalyzer checkout containing `cmd/spanalyzer`. Pass an absolute
`--config` path for another project, since configured inputs resolve relative to the
config directory.

Start with diagnostics, then inspect what the generator would emit. Both steps run
offline.

```sh
go run ./cmd/spanalyzer vet --config testdata/querygen.yaml --output json
go run ./cmd/spanalyzer codegen explain --config testdata/querygen.yaml --output json
go run ./cmd/spanalyzer codegen generate --config testdata/querygen.yaml --out -
```

The preview writes to stdout and preserves the configured file. Look for `LiteralRow`
in this example, and inspect the config schema with `spanalyzer schema config`. The
generation plan describes Go output. To inspect database operators use `plan inspect`
or `plan report`.

Run `codegen check --config <file>` with the same `--out` path used for generation, or
rely on `go.out` when set. Pass an absolute output path for another project. Run
file-writing generation only when requested. Pass `--keep-going` with `generate` or
`check` to collect independent failures, report any nonzero exit, and preserve the
previous file.

Add explicit SQL aliases when `unnamed-spanner-result-field` blocks generation, and
check the top-level row projection for `unsupported-spanner-result-shape`. For PLAN
work only, `vet --plan-only` turns those two errors into visible warnings while
keeping other errors strict. Run `vet` without `--plan-only` before generating
readers.
