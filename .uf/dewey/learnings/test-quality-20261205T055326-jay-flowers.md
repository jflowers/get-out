---
tag: test-quality
author: jay-flowers
category: pattern
created_at: 2026-12-05T05:53:26Z
identity: test-quality-20261205T055326-jay-flowers
tier: draft
as_of: "get-out@82b6e8832a8d1bf5c570bb40b348d2cfa29d0f96"
---

When a review finding documents behavior that is wrong-but-tracked, pin the current behavior with a characterization test whose comment names the tracking issue and states the test exists to make the fix a deliberate, visible flip. Model: TestHandleBatch_CountersSkipEmptyAndFullyRejectedBatches in get-out PR #61 (durability_test.go) — it asserts the counter-skip behavior for empty/fully-rejected batches, cites the follow-up issue for moving the increments to the request-observation boundary, and includes a mixed-batch positive control proving the zero readings are the skip contract rather than broken observation. When the tracked fix lands, the characterization test fails loudly and is updated as part of that change, so the behavioral flip can never happen silently.
