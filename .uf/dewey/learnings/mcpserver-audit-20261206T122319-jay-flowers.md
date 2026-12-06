---
tag: mcpserver-audit
author: jay-flowers
category: pattern
created_at: 2026-12-06T12:23:19Z
identity: mcpserver-audit-20261206T122319-jay-flowers
tier: draft
as_of: "get-out@b1c14e5bde05a560fc0b083b35e96696a1b65efb"
---

Per-agent allowlists: bounded non-blocking stderr audit (256-line buffered channel, drop-on-full accounting, bounded shutdown drain, classified sanitized payload) stays decoupled from MCP stdio and never blocks tool handling — overflow is intentional lossiness, not backpressure.
