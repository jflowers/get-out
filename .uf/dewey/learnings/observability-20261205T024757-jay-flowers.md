---
tag: observability
author: jay-flowers
category: pattern
created_at: 2026-12-05T02:47:57Z
identity: observability-20261205T024757-jay-flowers
tier: draft
as_of: "get-out@3d8b755faebc0b7f0d4cd40ffb57071da03cf58c"
---

Counter increments for a request's metrics must be on the single response path (just before writing the 200), not inside an inner processing branch such as 'if len(groups) > 0'. Placing them in the branch silently drops fully-rejected or empty requests from batch/rejected counters, and a happy-path-plus-one-rejected test will not catch it.
