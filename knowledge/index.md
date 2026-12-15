---
okf_version: "0.3"
title: spanalyzer Knowledge
description: Find program documentation, executable evidence, and related engine studies.
---

# spanalyzer Knowledge

This directory is an [Open Knowledge Format (OKF) v0.3](https://github.com/open-knowledge-format/open-knowledge-format/blob/527e81aff55992be21507e97004286789126f88c/SPEC.md)
bundle embedded in the spanalyzer repository. It provides curated discovery
metadata and relationships without replacing the repository's canonical code,
schemas, tests, package documentation, or command documentation.

The specification link pins the upstream revision used by this bundle.

Each concept has one writable body. Repository indexes may link to a concept,
but must not maintain a second copy of its findings.

For day-to-day use, start with the [library documentation](../doc.go),
[analyzer command guide](../cmd/spanner-analyzer/README.md),
[query-generator guide](../cmd/spanner-query-gen/README.md), or
[development guide](../DEVELOPMENT.md). For measured engine behavior, use the
[runtime histories](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/research/runtime-verification/index.md). These remain
separate from the current implementation contract.

## Browse by purpose

- [Concepts](concepts/index.md) - cross-cutting explanations of the repository's
  architecture, evidence lifecycle, documentation authority, query generation,
  and plan tooling.
- [Observations](observations/index.md) - curated, non-normative findings tied
  to identified sources and an explicit verification scope.
- [Research register](https://github.com/apstndb/spanalyzer-research/blob/bb55d33460bcf39caf39e5a7a35653aea38c7bcf/knowledge/references/verification-register.md) -
  dated investigations, engine comparisons and follow-up checks in
  spanalyzer-research.
- [References](references/index.md) - role-based inventories of canonical
  Markdown documents and selected knowledge-bearing repository assets that
  remain outside this bundle.

## Concept types

- `Architecture`: the purpose and boundaries of a component or subsystem.
- `Documentation Guide`: how to select and interpret repository documentation.
- `Observation`: non-normative evidence tied to identified sources and a
  specific comparison or verification scope.
- `Reference`: discovery metadata for canonical material and durable routing
  metadata such as historical migration lineage.

The bundle is intentionally a navigation and synthesis layer. Current CLI
behavior remains defined by code, schemas, tests, package documentation, and
command documentation; research notes remain environment-scoped evidence.
