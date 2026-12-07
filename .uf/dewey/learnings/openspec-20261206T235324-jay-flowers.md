---
tag: openspec
author: jay-flowers
category: pattern
created_at: 2026-12-06T23:53:24Z
identity: openspec-20261206T235324-jay-flowers
tier: draft
as_of: "jflowers/get-out@ba0456169522db377753a0efdc094187dcf9fdb8"
---

Task 1.1 of the update-readme-agents-md-and-constitution change (branch opsx/update-readme-agents-md-and-constitution, 2026-12-06) caught reverse-direction inventory gaps before they became documentation errors: the design's package enumerations omitted pkg/models, pkg/parser, and internal/cli/build.go — all live on main. Recording them as task-blocker notes (inventory-verification.md in the change dir) with the authoritative landed listings let the downstream tree-regeneration tasks (README Project Structure, AGENTS.md regeneration) rebuild from the real tree instead of the design's illustrative lists, so the docs agree with the code without dropping live packages. The pattern: when a spec's enumerations and the landed tree disagree, the tree is authoritative and the discrepancy is recorded in the change dir for downstream tasks to consume, never silently resolved per task.
