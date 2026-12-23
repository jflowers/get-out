---
tag: documentation-drift
author: jay-flowers
category: gotcha
created_at: 2026-12-23T19:29:13Z
identity: documentation-drift-20261223T192913-jay-flowers
tier: draft
as_of: "get-out@1172c1be3980a0efcae4a563282e70a5fe74cc13"
---

When a change makes a CLI flag's behavior conditional, every surface that states the flag's semantics must be updated together, because several of them print side by side: in get-out's collect-since change (PR #271), --full began re-streaming from a per-conversation collectSince date, and the Long help text, README --full reference line, AGENTS.md and the man page were updated — but the cobra flag usage string (which prints in the auto-generated Flags section directly below the Long text in `--help`), the runtime banner, the README compose sentence ("re-streams exactly that one conversation from oldest"), the example-block comment, and the Features overview all kept the old unconditional "from oldest" wording, leaving `--help` stating two different origins for the same flag. Grep the repo for the old phrasing (e.g. "from oldest", "re-stream") when a flag's semantics change, not just the files the diff touches.
