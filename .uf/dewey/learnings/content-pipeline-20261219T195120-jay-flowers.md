---
tag: content-pipeline
author: jay-flowers
category: context
created_at: 2026-12-19T19:51:20Z
identity: content-pipeline-20261219T195120-jay-flowers
tier: draft
as_of: "get-out@475fa8bf24952c4bfd0ce46d5625bd7d5b1d0e56"
---

Second confirmed instance of the get-out website-doc gate gap (PR #221, chrome-tab-slack-transport): an auth-architecture change with operator-visible CLI surface (setup-browser Steps 4–5, doctor C3, collect exit semantics, Enterprise Grid guidance) shipped with no linked unbound-force/website issue and no website-impact callout in the openspec proposal — mirroring the #197-era drift class. The gate from specs/007-v2-cli-roles ('a GitHub issue in unbound-force/website MUST be filed before the implementing PR merges') applies to workflow-changing architecture migrations, not only new-command changes. Dispatch-confined curator reviews resolve it by carrying the full issue title, body, duplicate-check command, and gh issue create command in the finding for the author to file before merge (the working pattern from learning/review-dispatch-20261209T204532-jay-flowers). Extends learning/documentation-20261210T201118-jay-flowers: the proposal-time documentation-impact callout must name the website repo explicitly, not just in-repo files (README/AGENTS/constitution).
