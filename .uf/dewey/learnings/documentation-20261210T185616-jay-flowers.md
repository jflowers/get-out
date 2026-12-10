---
tag: documentation
author: jay-flowers
category: pattern
created_at: 2026-12-10T18:56:16Z
identity: documentation-20261210T185616-jay-flowers
tier: draft
as_of: "get-out@e67d46dda2b28e65b3511a648dcbf756d112b221"
---

get-out PRs that change credential-extraction or other user-visible collector behavior must sync the top-level documentation layer in the same PR, not just the spec artifacts: README.md's mechanism prose (PR #197's all-slack.com-cookies switch left "Extracts `xoxd` cookie for authentication" at README.md:1172 and "(`xoxc` token + `d` cookie)" at README.md:1186 stale), AGENTS.md's per-change Recent Changes entry (every recent in-flight change carries one, added in-PR), and the constitution's extraction-strategy wording (principle IV names the xoxd session cookie; Governance requires documentation for extraction-strategy changes, and #34 update-readme-agents-md-and-constitution is the dedicated-docs-change precedent for constitution amendments). A change's tasks.md should carry an explicit documentation-sync task so this layer is never skipped.
