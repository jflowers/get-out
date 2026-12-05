---
tag: concurrency-testing
author: jay-flowers
category: pattern
created_at: 2026-12-05T02:47:59Z
identity: concurrency-testing-20261205T024759-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

A shared wall-clock deadline cannot verify lock granularity in a concurrency test: N serialized fast operations (append+fsync, each ~ms) complete well inside any CI-tolerant timeout (5s), so a deadline-based "disjoint resources do not block" test only detects deadlocks — a regression from per-resource locks to a global mutex passes it silently. To lock down per-resource lock independence deterministically, hold one resource's lock from the test goroutine (or block one operation mid-sequence via a test seam) and assert that an operation on a disjoint resource completes while the first is still held, with a short bounded wait. Unit tests on the lock registry (distinct mutexes per key) do not cover the usage site, so the integration-level independence claim needs this deterministic shape.
