---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T08:12:16Z
identity: test-quality-20261205T081216-jay-flowers
tier: draft
as_of: "get-out@b020a1ab02d26c32ab25ad385d6d808b94e35f4a"
---

A shared test fixture earns a fixture-contract test. Pin the seed dataset itself — row counts, revision resolutions, tombstone state, redaction categories, per-term FTS hit counts for every exposed search term, day-context counts, and UTC day-boundary placement — before any query test runs. A term collision or a seeded timestamp drifting to the wrong day fails there with a dataset-centered message instead of surfacing as inexplicable failures across every downstream query test. The pattern also licenses downstream tests to assert exact expected values (specific timestamps, counts, orderings) rather than presence checks, because the fixture's meaning is independently locked down. Apply this whenever multiple test files build on one seeded dataset.
