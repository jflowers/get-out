---
tag: spec-traceability
author: jay-flowers
category: pattern
created_at: 2026-12-05T03:27:28Z
identity: spec-traceability-20261205T032728-jay-flowers
tier: draft
as_of: "get-out@0100000382af5c4017b3405ec20d5094fc85b1ef"
---

When a plan promises a specific test form, grep the diff for the promised construct instead of counting tests. get-out PR #61's plan.md and spec.md SC-001/SC-006 annotations promised CI smoke checks under testing.Short() for the performance success criteria; the shipped suite contained zero occurrences of testing.Short(), the largest single-batch POST was six records (SC-001 specifies 100), and neither the 1s 413 bound nor the writes-nothing clause was asserted — yet tasks.md T035's checkbox claimed SC verification complete. Promised-form verification (searching the diff for testing.Short, the contracted batch size, and the timing bound) catches descoped coverage that test-count or checkbox review misses.
