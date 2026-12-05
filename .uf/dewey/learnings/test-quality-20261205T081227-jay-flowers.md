---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:12:27Z
identity: test-quality-20261205T081227-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

Pin the shared test fixture's contract in its own test — expected row counts, per-term FTS match counts, revision resolutions, calendar invariants — so fixture drift fails inside the fixture test instead of surfacing as confusing failures in every downstream query test. get-out's pkg/store TestSeedFixture_SeedsTheQuerySurface is the pattern: each fixture term is chosen to match exactly its documented number of messages across the dataset, and the pin asserts those counts against the raw index before any query test runs.
