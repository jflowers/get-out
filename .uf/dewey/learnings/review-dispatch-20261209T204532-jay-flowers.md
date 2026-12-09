---
tag: review-dispatch
author: jay-flowers
category: gotcha
created_at: 2026-12-09T20:45:32Z
identity: review-dispatch-20261209T204532-jay-flowers
tier: draft
as_of: "get-out@10f37b30f4a6a4b12b35922f45490531ff3ae0fd"
---

Divisor-curator dispatched inside review-council runs read-only: the dispatch Prohibitions (no issue creation in any tracker; no access to external services not provided in context) override the persona's standalone `gh issue create`/`gh issue list` bash surface, so a website-documentation gap cannot be filed during the review itself. Working pattern from the get-out PR #188 review (2026-12-09): verify the gap from in-context evidence plus Dewey prior knowledge, then submit a finding that carries the full suggested issue title, body, duplicate-check command, and `gh issue create` command so the parent/author files it manually before merge — the persona's graceful-degradation table applied to dispatch confinement. A second read-only consequence: the review worktree may sit at the PR base SHA, so base-tree greps for stale doc text must be reconciled against the diff hunks before flagging anything as missed.
