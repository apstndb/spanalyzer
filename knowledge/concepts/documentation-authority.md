---
type: Documentation Guide
title: Documentation Authority
description: How canonical, design, status, observational, and historical documents relate in spanalyzer.
tags: [documentation, authority, provenance, okf]
status: draft
sources:
  - id: repository-readme
    resource: ../../README.md
    title: spanalyzer README
  - id: querygen-status
    resource: ../../cmd/spanner-query-gen/IMPLEMENTATION_STATUS.md
    title: spanner-query-gen implementation status
  - id: research-index
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/research/README.md
    title: spanalyzer legacy research index
  - id: okf-research-index
    resource: https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/index.md
    title: spanalyzer OKF research authoring guide
---

# Documentation Authority

Repository documents serve different purposes. A nearby or newer-looking file
does not automatically override a canonical behavior surface.

## Choose a starting point

| Need | Canonical body |
| --- | --- |
| Project orientation and a quick start | [Repository README](../../README.md) |
| Reusable library APIs and analysis boundaries | [Package documentation](../../doc.go), with runnable Go Example tests |
| Analyzer CLI usage and formats | [Analyzer command guide](../../cmd/spanner-analyzer/README.md) |
| Generator CLI/configuration | [Query-generator guide](../../cmd/spanner-query-gen/README.md) |
| Repository checks and runtime selection | [Development guide](../../DEVELOPMENT.md) |
| Dated engine behavior and changes | [Runtime verification and engine histories](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/index.md) |

The README routes readers to these bodies. It does not reproduce their full
examples or serve as an alternate API reference.

## Evidence order

1. **Implemented behavior:** code, checked-in schemas, tests, package
   documentation, and command documentation are authoritative for what the
   current checkout does.
2. **Intended architecture:** design documents explain the target shape and
   explicitly include work that may not be implemented yet.
3. **Current drift and backlog:** implementation-status and TODO documents
   identify deliberate deferrals and open work; they are not behavior specs.
4. **Curated observations:** OKF observations synthesize claims across named
   sources while preserving their verification scope.
5. **Research evidence:** OKF-native `Research Note` concepts and legacy dated
   or environment-specific notes record how a conclusion was reached. They do
   not create a stable Spanner or spanalyzer contract.
6. **History:** archive documents and git history explain resolved work but do
   not describe the current surface.

When two layers disagree, inspect the implementation and its tests first, then
update stale guidance or record the unresolved discrepancy. The
[repository-document inventory](../references/repository-documents.md) maps
every tracked Markdown file to one of these roles.

## Single-body rule

An OKF concept may summarize and link canonical material, but it must not copy
large behavior descriptions or observation tables into a second writable body.
[spanalyzer-research](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/index.md) owns the dated studies,
their evidence and the [migration ledger](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/references/legacy-research-migrations.md).
Link an observation to a specific revision there. Keep the executable
inputs and regression tests for this program in this repository.
