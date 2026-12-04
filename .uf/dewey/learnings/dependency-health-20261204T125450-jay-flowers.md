---
tag: dependency-health
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:54:50Z
identity: dependency-health-20261204T125450-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

A dependency's "no transitive dependencies" claim must be verified against the resolved module graph, not the library README. Adding github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 pulls github.com/dlclark/regexp2 v1.11.0 into go.sum (both content and go.mod hashes) even though go.mod may not gain an explicit indirect requirement. Use `go mod tidy -diff` to confirm tidy state and state the actual module-graph footprint accurately in design docs.
