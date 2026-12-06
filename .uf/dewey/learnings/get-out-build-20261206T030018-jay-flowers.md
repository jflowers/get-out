---
tag: get-out-build
author: jay-flowers
category: pattern
created_at: 2026-12-06T03:00:18Z
identity: get-out-build-20261206T030018-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
evidence:
  - "pkg/build/trigger.go"
  - "pkg/build/watch.go"
  - "pkg/ingest/build_hook.go"
---

get-out build layers automatic triggering without coupling packages: pkg/ingest exposes an optional OnBatch func() hook (nil-default, invoked after a successful batch that accepted or deduplicated at least one record) and the CLI layer wires it to pkg/build's debounced trigger — pkg/ingest does not import pkg/build and vice versa (grep-verified composability). The debounce (pkg/build/trigger.go) coalesces ingest bursts into one incremental build per window (default 30s, floor 1s, max-wait starvation bound); on lock timeout it logs a warning and re-arms rather than failing. Watch mode (pkg/build/watch.go) runs incremental builds on a timer (default 5m, minimum 10s, first build immediate) and drains gracefully on SIGINT/SIGTERM: exit 0 with in-flight transactions awaited up to 10s, then forced rollback with a warning naming the in-flight file. signal.NotifyContext is watch-mode only — a one-shot build keeps the default SIGINT disposition so a half-built temp DB is never swapped in. Concurrent builds serialize through a slack.db.lock file (build.lockTimeout setting); callers own the lock via pkg/build AcquireLock/Release around Incremental, which does not acquire the lock itself.
