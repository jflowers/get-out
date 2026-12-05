---
tag: observability
author: jay-flowers
category: gotcha
created_at: 2026-12-05T03:27:25Z
identity: observability-20261205T032725-jay-flowers
tier: draft
as_of: "get-out@0100000382af5c4017b3405ec20d5094fc85b1ef"
---

Metrics counters placed inside a conditional success branch silently under-report. In an HTTP handler, increment request/outcome counters at the observation boundary (once per parsed request), before branching into success, rejection, or error paths, and keep a separate counter for failed requests. Co-locating counters with the append-success path means empty, all-rejected, and 500 responses never appear in /metrics, producing a false-healthy signal in the exact feature operators rely on to detect a misbehaving client or failing disk.
