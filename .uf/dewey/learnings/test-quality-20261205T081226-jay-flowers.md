---
tag: test-quality
author: jay-flowers
category: gotcha
created_at: 2026-12-05T08:12:26Z
identity: test-quality-20261205T081226-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

A JSON-column decode path tested only through its empty default cannot detect column-order swaps or JSON-tag drift between the write-side and read-side types: every payload-bearing field renders as '[]' or NULL, and empty arrays are interchangeable. Round-trip tests for JSON-backed struct fields need at least one fixture record carrying non-empty data for each column, or the decode contract is pinned only for the values that cannot fail.
