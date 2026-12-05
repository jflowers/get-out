---
tag: 006-ingest-append-only-receiver
author: jay-flowers
category: context
created_at: 2026-12-05T02:48:56Z
identity: 006-ingest-append-only-receiver-20261205T024856-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

The 006-ingest-append-only-receiver code review council (7 reviewers: adversary, architect, curator, gaze-testing, guard, sre, testing; correlation 168913ea-dd7a-4f2d-a224-9ff52b9ccc8a) returned APPROVE WITH ADVISORIES on the first iteration with 19 advisories (7 MEDIUM, 12 LOW), none blocking. The MEDIUM advisories worth follow-up issues on the archive's durability and observability story: (1) Prometheus counters increment only inside the append-path branch, so fully-rejected or empty batches return 200 without counting — metrics cannot be trusted for alerting (handler.go:158); (2) dedup-by-presence conflates "line written" with "line fsynced", so after a write/sync error a retry reports unsynced lines as duplicate without ever re-fsyncing them — a host crash can lose records the collector believes stored (append.go:212); (3) TestConcurrent_DisjointFilesDoNotBlock uses a 5s shared deadline that cannot distinguish serialized-fast from parallel execution, so FR-009 per-file lock independence has no effective regression test (concurrency_test.go:181); (4) plan.md's promised testing.Short() smoke checks for SC-001/SC-006 were never implemented; (5) the multi-file partial-persistence 500 contract (mixed durable entries in files[]) and the Content-Type tolerance edge case are untested; (6) README's project structure tree is stale relative to AGENTS.md. Per the approving-verdict rule these were recorded for the final report rather than blocking the PR.
