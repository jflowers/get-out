---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:12:28Z
identity: test-quality-20261205T081228-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

A determinism matrix that compares two stores' (or two runs') outputs by deep equality passes vacuously when both sides return the same wrong result — including both-empty. Guard the matrix with a per-query-kind non-empty tally so at least one scenario of each kind is proven to carry real content, as TestDeterminism_RebuildEqualityAcrossTwoStores does with its nonEmptyByKind check that fails the test when any query kind's scenarios all return empty.
