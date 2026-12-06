---
tag: uf-unleash
author: jay-flowers
category: gotcha
created_at: 2026-12-06T03:00:24Z
identity: uf-unleash-20261206T030024-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

Two child sessions driving the /uf.unleash pipeline for get-out-build-rebuild-slack-db-from-raw (issue #29) died to context_thrash before completing the retrospective/demo tail. What worked on the next attempt: read the resume playbook session note first (note dcb0e40c-6ac6-49cc-a5e7-826b287fbe9e), re-anchor on get_progress and the dispatch artifacts instead of re-reading the large spec/design/tasks files, use parse_tasks and targeted greps rather than whole-file reads, and keep a tail re-run to exactly the missing pieces (completion checkpoint, retrospective, demo). A mid-pipeline re-run should never re-derive completed work from context — durable state plus one authoritative detection call is enough.
