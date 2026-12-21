---
name: spanalyzer-mutations
description: Estimate Spanner mutation counts for DML, Mutation API writes and transactions, narrow bounds with old-row evidence, or compare the estimate with CommitStats. Use for write amplification and index maintenance.
---

# Estimate mutation units

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

Group Mutation API calls by the application’s actual commit boundary.

## Start with bounds

```sh
spanalyzer analyze --mode mutation_count --output json \
  --ddl testdata/mutation-count/schema.sql \
  --mutations-file testdata/mutation-count/update.json
```

Read `bounds.total_under_model` as the original interval. Here the one-row update
costs 3 to 6 units under the model. Repeat with the asserted old row.

```sh
spanalyzer analyze --mode mutation_count --output json \
  --ddl testdata/mutation-count/schema.sql \
  --mutations-file testdata/mutation-count/update.json \
  --mutation-facts-file testdata/mutation-count/old-row.json
```

Now `effective` narrows to 3. Explain which indexed or stored columns changed, keep
assumptions visible, and treat `upper: null` as an open bound. Mutation units do not
measure bytes, latency, or commit success.

Pass DML in `--sql` and omit `--mutations-file`. For an ordered DML and buffered
mutation batch, pass `--mutation-transaction-file
testdata/mutation-count/transaction.json` with `--ddl
testdata/mutation-count/transaction.sql`. The upper bound stays open even with
`--mutation-facts-file testdata/mutation-count/transaction-facts.json`.

## Check measured writes separately

With `plan report --config`, `--mutation-facts-file` resolves relative to the
config file and expects an object with root key `writes`, whereas
`analyze --mode mutation_count` resolves it relative to the working directory and
expects an array of row facts. Pass an absolute path and match the input format
for the command you run.

`plan report --measure-mutation-counts` requires explicit scenarios in
`--mutation-facts-file` and commits writes in command-created fixture databases, so
run it only with authorization for those writes. Match the operation, schema, indexes,
and initial row state when comparing with CommitStats, and preserve any disagreement
between measured and modeled counts. See the [mutation-count
workflow](https://github.com/apstndb/spanalyzer/blob/main/cmd/spanalyzer/README.md#runnable-mutation-count-workflow).

Keep the cost of maintaining an index separate from a writer waiting to commit. Switch to
`spanalyzer-txn` for the controlled contention fixture. Report committed mutation units
separately from latency, CPU, memory, and rolled-back DML observations.
