---
tag: test-seams
author: jay-flowers
category: pattern
created_at: 2026-12-05T05:53:28Z
identity: test-seams-20261205T055328-jay-flowers
tier: draft
as_of: "get-out@82b6e8832a8d1bf5c570bb40b348d2cfa29d0f96"
---

An unexported func-field seam on a production type (get-out pkg/ingest appender.syncFile wrapping f.Sync, justified against the no-package-level-vars rule CS-007) serves double duty beyond counting calls for accounting contracts like FR-008's one-fsync-per-day-file: it is a deterministic event-injection point for between-iterations contract tests. Cancel the request context inside the first file's sync callback to test mid-batch abort contracts (already-fsynced file stands, next file skipped, mixed durable map) with no races or timing windows; fail the second file's sync through the seam to reproduce multi-file partial-persistence 500 responses deterministically under any uid — chmod-based failure injection self-skips under root because root bypasses mode bits, so the seam is the only environment-unconditional way to exercise those durability contracts.
