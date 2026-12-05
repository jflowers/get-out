---
tag: durability
author: jay-flowers
category: gotcha
created_at: 2026-12-05T02:47:56Z
identity: durability-20261205T024756-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

Dedup-by-presence conflates 'line exists on disk' with 'line is fsynced'. If a batch writes lines, then a write/fsync error returns durable=0, the next request's dedup scan sees those unsynced lines and reports them duplicate, so retries never re-fsync them and a host crash loses records the client believes were stored. Recovery code that trusts dedup must fsync (or best-effort sync) partially-written lines before returning the error.
