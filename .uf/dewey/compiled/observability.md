---
topic: observability
tier: draft
compiled_at: 2026-12-15T13:15:19Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - observability-20261205T024757-jay-flowers
  - observability-20261205T032725-jay-flowers
  - observability-20261206T061929-jay-flowers
---

# observability

## HTTP request metrics

Count each parsed request once at the observation boundary, before it can take a success, rejection, or error path, and track failed requests in a separate counter [observability-20261205T032725-jay-flowers]. For requests that return 200, record batch and rejected-item counts on the shared response path just before writing the response, not inside the branch that appends accepted groups [observability-20261205T024757-jay-flowers].

Counters tied to successful appends can omit empty requests, fully rejected requests, and requests that return 500 from `/metrics`, making a misbehaving client or failing disk look healthy [observability-20261205T032725-jay-flowers]. Test empty and fully rejected batches explicitly: a test with accepted groups and one rejection still enters the append branch and won’t catch misplaced counters [observability-20261205T024757-jay-flowers].

## Stdio MCP server diagnostics

Keep stdout reserved for JSON-RPC and write diagnostics to stderr, which the launching MCP client captures [observability-20261206T061929-jay-flowers]. Emit a startup line that names the opened database and reports the effective allowlist size and feature flags, such as permalink mode [observability-20261206T061929-jay-flowers]. Warn on stderr when shutdown draining expires or a handler is canceled so operators on the archive host can diagnose those events [observability-20261206T061929-jay-flowers]. Pass build and version metadata from the CLI linker flags into the server identity so the MCP handshake reports the actual version rather than a placeholder [observability-20261206T061929-jay-flowers].
