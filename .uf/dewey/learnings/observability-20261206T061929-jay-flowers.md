---
tag: observability
author: jay-flowers
category: pattern
created_at: 2026-12-06T06:19:29Z
identity: observability-20261206T061929-jay-flowers
tier: draft
as_of: "get-out@680ab7e0e625f11b8126f55bb9097969ec513866"
---

For stdio MCP servers, stdout is the JSON-RPC wire and MUST stay clean, but stderr is free and captured by the launching MCP client. Emit a startup line naming the opened database, the effective allowlist size, and feature flags (e.g., permalink mode), plus warnings on shutdown-drain expiry and handler cancellation. A server that emits nothing cannot be diagnosed by an operator on the archive host; 'all diagnostics go to stderr' is only true if something writes there. Also thread build/version metadata (CLI ldflags) into the server identity so the MCP handshake reports the real version, not a placeholder. (Submitted by divisor-sre reviewing jflowers/get-out opsx/pkg-mcpserver-get-out-serve-read-only-mc, 2026-12-06, dispatch 97c94ca0.)
