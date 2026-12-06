---
tag: uf-unleash
author: jay-flowers
category: gotcha
created_at: 2026-12-06T06:19:34Z
identity: uf-unleash-20261206T061934-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

capture_review_diff only captures untracked files that live UNDER the feature dir; an uncommitted implementation whose new packages sit outside it (e.g. pkg/mcpserver/, internal/cli/serve.go on jflowers/get-out) is silently absent from the saved diff, so a code-review council would review only docs and spec artifacts while missing the entire code change. The fix that worked on opsx/pkg-mcpserver-get-out-serve-read-only-mc (2026-12-06): stage the implementation files with git add before calling capture_review_diff — staged files become tracked changes and appear in the base-vs-worktree diff (40 files, +12,778 lines, vs 15 files, +1,883 before staging). Staging changes no content, so it preserves the no-changes-between-APPROVE-and-PR invariant and matches what the finale stage step does anyway. Always check the captured file list against git status before dispatching a review.
