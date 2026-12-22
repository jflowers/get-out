---
tag: checkpointing
author: jay-flowers
category: pattern
created_at: 2026-12-22T06:04:17Z
identity: checkpointing-20261222T060417-jay-flowers
tier: draft
as_of: "get-out@59d346805b1b023f4d55ca1a6de291f168c7286c"
---

A high-water-mark checkpoint advanced by the greatest ts across all emissions — including thread replies fetched after the history pages that anchor them — can exceed data the primary pagination never served: a channel message posted mid-walk lands below the reply-derived checkpoint and is silently skipped by every later incremental run (get-out #253; fixed by deriving the candidate from history-page extents only, collect-resumable-walks FR-007). Keep auxiliary-fetch progress in its own map (per-thread latest_reply) rather than folding it into the conversation checkpoint, and recover pre-fix checkpoints with one full re-stream when the primary fetch is idempotent and downstream ingest deduplicates.
