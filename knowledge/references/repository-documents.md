---
type: Reference
title: Repository Markdown Inventory
description: Every tracked Markdown document in spanalyzer, grouped by authority and purpose.
tags: [documentation, repository, inventory, okf]
status: draft
sources:
  - id: repository-readme
    resource: ../../README.md
    title: spanalyzer README
---

# Repository Markdown Inventory

This inventory makes every tracked Markdown document discoverable through the
OKF bundle without moving or duplicating its canonical body. Ignored local
review notes and untracked work are intentionally outside the inventory.

See [Documentation authority](../concepts/documentation-authority.md) for how
the groups below relate when their contents appear to disagree.

## Repository entry points and maintenance

- [README](../../README.md) - project orientation, quick starts, module map,
  and routes to canonical guides.
- [Development guide](../../DEVELOPMENT.md) - module checks, push gate, pinned
  runtime selection, and documentation/evidence maintenance.
- [SQL analysis](../../skills/spanalyzer/SKILL.md) - infer types and classify SQL.
- [Schema inspection](../../skills/spanalyzer-schema/SKILL.md) - inspect declared index keys and column coverage.
- [Code generation](../../skills/spanalyzer-codegen/SKILL.md) - validate config and preview generated readers.
- [Plan inspection](../../skills/spanalyzer-plan/SKILL.md) - interpret access paths and compare plans.
- [Profile comparison](../../skills/spanalyzer-profile/SKILL.md) - read execution metrics and compare like workloads.
- [Mutation counts](../../skills/spanalyzer-mutations/SKILL.md) - estimate write cost and check observations.
- [Experiment design](../../skills/spanalyzer-experiment/SKILL.md) - compare seeded workloads and assess measurement isolation.
- [Transaction tests](../../skills/spanalyzer-txn/SKILL.md) - inspect transaction evidence and controlled contention tests.
- [Analyzer command guide](../../cmd/spanalyzer/ANALYZE.md) - detailed
  analyzer CLI examples, formats, dialects, and mutation-count inputs.
- [AGENTS](../../AGENTS.md) - repository rules for coding agents, including
  module boundaries and validation commands.
- [TODO](../../TODO.md) - unresolved work only; not a current behavior spec.

## Query generator

- [Original analyzer entry point](../../cmd/spanner-analyzer/README.md) - compatibility pointer.
- [Original generator entry point](../../cmd/spanner-query-gen/README.md) - compatibility pointer.
- [Original contracts guide](../../cmd/spanner-query-gen/PLAN_CONTRACTS.md) - compatibility pointer.
- [README](../../cmd/spanalyzer/README.md) - current CLI and
  configuration UX.
- [DESIGN](../../cmd/spanner-query-gen/DESIGN.md) - intended architecture and
  roadmap, including unimplemented work.
- [IMPLEMENTATION_STATUS](../../cmd/spanner-query-gen/IMPLEMENTATION_STATUS.md)
  - explicit implementation/design drift and deferrals.
- [PLAN_CONTRACTS](../../cmd/spanalyzer/PLAN_CONTRACTS.md) - plan
  contract format, semantics, and examples.

## Plan libraries and developer tools

- [planvocab README](../../plancontract/planvocab/README.md) - observational
  catalog, drift checker, generation, and provenance rules.
- [spanner-query-plan-shape README](../../tools/spanner-query-plan-shape/README.md)
  - developer probe usage, case families, and runtime requirements.

## Cross-environment survey producer

- [Survey AGENTS](../../survey/AGENTS.md) - producer purpose, package map,
  validation commands, and reconstruction boundaries.
- [Survey CLAUDE](../../survey/CLAUDE.md) - agent-guide indirection retained
  for tool compatibility.
- [Survey TODO](../../survey/TODO.md) - open and completed producer work.
- [Survey handoff](../../survey/HANDOFF.md) - dated environment findings and
  maintenance handoff.
- [Unsupported DDL](../../survey/UNSUPPORTED_DDL.md) - explicit memefish,
  INFORMATION_SCHEMA, and reconstruction boundaries.

## OKF bundle

- [Bundle index](../index.md) - progressive-disclosure root.
- [Concepts](../concepts/index.md) - architecture and documentation guides.
- [Observations](../observations/index.md) - curated cross-source findings.
- [References](index.md) - canonical-document discovery.
