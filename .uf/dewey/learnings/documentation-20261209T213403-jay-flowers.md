---
tag: documentation
author: jay-flowers
category: pattern
created_at: 2026-12-09T21:34:03Z
identity: documentation-20261209T213403-jay-flowers
tier: draft
as_of: "get-out@6b6d0224a3ff69c4866f6d0efffd6eea8ce2b8b6"
---

When a change supersedes behavior that multiple spec artifacts record, grep the spec corpus for the superseded symbol or behavior and annotate every live restatement, not just the requirement clause being amended. collect-push-required (get-out PR #188) added its supersession note to specs/007 FR-019's retention clause but missed specs/006 FR-012's amendment note, which restates the same clause ("The rawTreeEmitter remains solely as a test/pre-v2 seam for endpoint-less runs") that collect-push-required FR-003 removed. The repo's established pattern is inline parenthetical amendment/supersession notes at each live description (specs/006 FR-012 itself carries an "*(Amended by 007 — FR-019...)*" note), so cross-spec restatements of a superseded clause are findable with a one-command grep for the superseded identifier.
