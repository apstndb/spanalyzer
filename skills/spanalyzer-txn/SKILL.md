---
name: spanalyzer-txn
description: Inspect or compare saved Spanner transaction contests offline, or reproduce a controlled Omni holder and writer experiment. Use for lock waits, commit checkpoints, and control failures.
---

# Compare transaction contention

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

Compare saved Spanner transaction contests and reproduce the controlled `Commit`
checkpoint on a disposable Omni runtime. Switch to `spanalyzer-experiment` for
read-workload design, `spanalyzer-profile` for general `PROFILE` counters, or
`spanalyzer-mutations` for write-unit accounting. Confirm saved contest paths and
`--help` flags match the active binary.

## Inspect before running anything

```sh
spanalyzer txn inspect --input "$baseline"
spanalyzer txn compare --baseline "$baseline" --candidate "$candidate" --check
```

Set `baseline` and `candidate` to complete saved contest exports. Match the layout, exact
SQL, holder `PROFILE` mode, and round. Inspect the observation window and any unmatched
cases.

`txn compare --check` fails on missing rounds, outcome changes, or reported control
failures. Even when `match` is true, check both `control_failures` counts. A null count
means that the capture supplied no control report.

Hashes are identifiers and can reveal low-entropy inputs. The input
format alone cannot establish which backend produced a capture.

## Run the controlled fixture only with permission

```sh
out=$(mktemp -d)
spanalyzer txn measure --rounds 3 > "$out/contest.json" &&
  spanalyzer txn inspect --input "$out/contest.json"
```

Use a fresh output path and local Docker. `txn measure` owns a pinned Omni container and
two built-in synthetic layouts only (ascending indexing alone, or ascending and
descending). It does not support arbitrary schemas.

Each run requests `SERIALIZABLE` and `PESSIMISTIC`, executes `15` cases per layout,
and accepts `1` through `3` rounds via `--rounds`. In `txn measure`, an RPC
error, including an aborted `Commit`, stops the run without writing a partial capture.
A completed run with a failed control writes JSON and exits nonzero. Check
the exit status, control failures, holder release, and commit offsets. A `Commit` still
pending at the `550 ms` checkpoint does not prove which lock caused the delay. Keep DML
timing, `Commit` timing, returned rows, and readback evidence separate. Never
reinterpret a missing counter as zero.
