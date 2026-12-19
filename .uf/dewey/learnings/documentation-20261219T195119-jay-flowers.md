---
tag: documentation
author: jay-flowers
category: pattern
created_at: 2026-12-19T19:51:19Z
identity: documentation-20261219T195119-jay-flowers
tier: draft
as_of: "get-out@475fa8bf24952c4bfd0ce46d5625bd7d5b1d0e56"
---

Behavior-replacing doc sweeps must grep the entire doc set for the retired vocabulary, not just rewrite the feature's own sections — get-out PR #221 (chrome-tab-slack-transport) rewrote six README sections, amended the constitution, and updated both AGENTS.md sections it touched, yet left 'collect extracts the session's credentials at runtime' in the README Collector-Host prerequisites (line 122) and 'Chrome/Slack tab/token' in the AGENTS.md doctor comment (line 93), both far from any changed hunk. A pre-merge grep for the removed concept's names ('extract', 'token', the deleted function names like ExtractCredentials) across README.md and AGENTS.md catches these misses in seconds; the PR #197 single-cookie drift was the same failure mode. Second instance confirming the pattern behind learning/documentation-20261210T201118-jay-flowers.
