---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-04T12:54:52Z
identity: test-quality-20261204T125452-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

pkg/rawrecord pins its version-1 wire contract three independent ways so no representation can drift silently: (1) byte-for-byte golden-file comparison of marshaled fixtures (TestGolden_MarshaledRecordsMatchGoldenFiles), (2) a structural test that re-reads the committed golden files from disk and re-verifies key sets, null-vs-[] encoding, and schema validity (TestGolden_FilesAreCompleteVersionOneRecords), and (3) Validate/ValidateBytes on every fixture so the Go types and the embedded JSON Schema are always checked together. The -update flag for regenerating goldens is a deliberate opt-in developer action, keeping the CI comparison path read-only and isolated. Residual gap to watch: enum values that no fixture carries (e.g. a category that exists only in a Go-side mirror map like ValidCategories) escape all three pins — pair the triangulation with a per-enum-value fixture table.
