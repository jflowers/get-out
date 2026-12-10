---
tag: documentation
author: jay-flowers
category: pattern
created_at: 2026-12-10T20:11:18Z
identity: documentation-20261210T201118-jay-flowers
tier: draft
as_of: "get-out@e782deec9378c014522e377cfaca681c2ea7aaed"
---

Change artifacts should carry a documentation-impact callout — learned reviewing jflowers/get-out PR #197 (Enterprise Grid all-cookies): the change replaced the d-only cookie header with the full slack.com cookie set, but README.md 'How It Works' (lines 1172/1186), Constitution IV ('...and the xoxd session cookie'), and AGENTS.md Recent Changes all kept the single-cookie story, so the drift surfaced only in review and was deferred to a post-merge tracking issue (#199). A short 'Documentation impact: which prose/README/AGENTS/constitution files describe the contract being changed' line in openspec proposal.md — mirroring the 'Documentation Impact' section specs/007-v2-cli-roles/spec.md already models for speckit — prompts the author at proposal time and keeps the review round from acting as the gap-detection backstop.
