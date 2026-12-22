---
tag: collector
author: jay-flowers
category: gotcha
created_at: 2026-12-22T06:04:13Z
identity: collector-20261222T060413-jay-flowers
tier: draft
as_of: "get-out@59d346805b1b023f4d55ca1a6de291f168c7286c"
---

Separating the history checkpoint (extent.newest) from thread progress (NewThreadLatest) prevents a late thread reply from advancing last_seen_ts past uncollected channel messages — the root cause of #253's silent data loss. Thread ts must never feed the history checkpoint.
