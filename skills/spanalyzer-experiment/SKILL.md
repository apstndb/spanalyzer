---
name: spanalyzer-experiment
description: Design and run bounded Spanner Omni experiments with seeded fixtures. Use to choose concurrency and isolation, separate scan work from timing, or interpret resource pressure.
---

# Design and measure a Spanner experiment

Examples assume `spanalyzer` on `PATH`. Run `command -v spanalyzer` and
`spanalyzer version` (or `--version`) for `spanalyzer.version/v0alpha1` JSON
(version fields may be absent, and `vcs.modified` is `null` when unknown) and
record metadata. Verify `--help` and output format. If missing, stale, or lacking
flags, replace `spanalyzer` with `go run ./cmd/spanalyzer` from a matching
checkout. Paths inside configuration files resolve relative to the config file,
and some companion flags resolve relative to it as well. Use absolute paths for
external files, and run relative sample paths from the repository root.

Compare results, plan changes, scan work and timing separately. Pass an explicit
`--omni-tag` when choosing a registered cold-start image. Repeated `--fixture`
arguments produce a `fixture_matrix` (carrying a common `extraction` manifest once
at the top level when supplied), and `--mutation-scenarios` adds write checks for
schema comparisons.

Before starting, verify the checkout revision, CLI `--help`, existing evidence, and
authorization. Prefer saved data when possible. A live run starts a pinned disposable Omni
container, seeds new databases, and cleans them up afterward. Never point it at an
unrelated database.

Switch to `spanalyzer-profile` to inspect saved captures, `spanalyzer-plan` for structural
`PLAN` shape checks, `spanalyzer-mutations` for committed write units, or `spanalyzer-txn`
for lock contention.

## Compare work on independent fixtures

```sh
d=cmd/spanalyzer/testdata/profile_measurement
spanalyzer profile compare --capture "$d/read.json" \
  --fixture "$d/sparse.json" --fixture "$d/dense.json" \
  --fixture-jobs 2 --measurement-purpose work --optimizer-version 9 \
  --warmup 1 --repeat 3
```

Check that returned rows and bindings match for each fixture before interpreting counters.
Depending on the seed, the forced base-table and secondary-index paths return `10` or
`900` matching rows from a `1,000`-row table. Because this query projects a payload
outside the index, count both index and base-table lookups.

Concurrent fixtures share one Omni runtime, while each fixture owns its databases. Output
stays in argument order. Start at `--fixture-jobs 1` and bound concurrency by active,
seeded workloads. Empty databases do not establish usable capacity.

## Measure performance separately

```sh
out=$(mktemp -d)
d=cmd/spanalyzer/testdata/profile_measurement
spanalyzer profile compare --capture "$d/read.json" \
  --fixture "$d/sparse.json" --measurement-purpose performance \
  --optimizer-version 9 --warmup 2 --repeat 20 \
  --measurement-out "$out/run.json" > "$out/report.json"
spanalyzer profile assess --measurement "$out/run.json"
```

Use `--fixture-jobs 1` and at most one candidate DDL to preserve a fresh paired baseline.
Record the container image, client, seed, bind set, effective optimizer version,
statistics package, cache state, and execution order.

Separate server elapsed and CPU time from client first-row and completion times, and
report the number of valid samples for each metric. Nearest-rank `p95` appears at `20`
valid samples, which is a reporting threshold only. Stratify different plans, caches, and
resource limits. Repeat on independent runs and reverse the comparison order before
drawing a performance conclusion.

Use the term `isolated` only at an explicit boundary. A single active fixture on an owned
runtime gives `runtime_only`. A machine-level claim also requires an exclusive client and
server VM lease covering the measurement, evidence that no unrelated work overlapped,
effective CPU and memory budgets, and observations of throttling, memory pressure, swap and OOM kills
throughout the run. Even an exclusive VM can still throttle, and the CLI cannot attest to
a VM lease. Parallel captures describe behavior under load.

Keep every failed attempt when rerunning a case. Use `--fixture-timeout` for each running
fixture, and pass `--measurement-out` with a new file path to retain live status when a
failure suppresses comparison output. Report skipped or cancelled fixtures separately.

For a machine-level assessment, add `--observations FILE` to `profile assess`. The
observation fields in `cmd/spanalyzer/README.md` (Assess the measurement window)
bind the observer's interval and the exact measurement digest. Do not fill gaps with
zeros. `--require-isolated` checks the isolation claim. Inspect `assessment.pressure`
independently. A quiet snapshot at the start and end cannot certify the interval.
