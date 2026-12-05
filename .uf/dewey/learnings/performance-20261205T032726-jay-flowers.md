---
tag: performance
author: jay-flowers
category: gotcha
created_at: 2026-12-05T03:27:26Z
identity: performance-20261205T032726-jay-flowers
tier: draft
as_of: "get-out@0100000382af5c4017b3405ec20d5094fc85b1ef"
---

Dedup by re-scanning a growing append-only day file on every request is O(n) per request and O(n²) per day, and it runs under the per-file lock so it also serializes concurrent same-file writers behind the scan. For a collector that posts many batches to the same day file, cache the per-file dedup-key set in memory (load once, update as lines are appended) or maintain a side index; at minimum measure with a large day file and document the scaling limit.
