---
topic: observability
tier: draft
compiled_at: 2026-12-21T23:34:05Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - observability-20261205T024757-jay-flowers
  - observability-20261205T032725-jay-flowers
  - observability-20261206T061929-jay-flowers
  - graceful-degradation-20261207T000100-jay-flowers
  - mcpserver-audit-20261206T122319-jay-flowers
---

# observability

## HTTP request metrics

Count each parsed request once at the observation boundary, before it can take a success, rejection, or error path, and track failed requests in a separate counter [observability-20261205T032725-jay-flowers]. For requests that return 200, record batch and rejected-item counts on the shared response path just before writing the response, not inside the branch that appends accepted groups [observability-20261205T024757-jay-flowers].

Counters tied to successful appends can omit empty requests, fully rejected requests, and requests that return 500 from `/metrics`, making a misbehaving client or failing disk look healthy [observability-20261205T032725-jay-flowers]. Test empty and fully rejected batches explicitly: a test with accepted groups and one rejection still enters the append branch and won’t catch misplaced counters [observability-20261205T024757-jay-flowers].

## Stdio MCP server diagnostics

Keep stdout reserved for JSON-RPC and write diagnostics to stderr, which the launching MCP client captures [observability-20261206T061929-jay-flowers]. Emit a startup line that names the opened database and reports the effective allowlist size and feature flags, such as permalink mode [observability-20261206T061929-jay-flowers]. Warn on stderr when shutdown draining expires or a handler is canceled so operators on the archive host can diagnose those events [observability-20261206T061929-jay-flowers]. Pass build and version metadata from the CLI linker flags into the server identity so the MCP handshake reports the actual version rather than a placeholder [observability-20261206T061929-jay-flowers].

For per-agent allowlists, send classified, sanitized audit records to stderr through a bounded, non-blocking channel buffered for 256 lines, keeping audit output separate from MCP stdio [mcpserver-audit-20261206T122319-jay-flowers]. When the buffer fills, drop new records and account for the drops rather than blocking tool handling, and bound the drain at shutdown [mcpserver-audit-20261206T122319-jay-flowers].

## Graceful degradation for optional embeddings

An optional, rebuildable capability should make each degradation state distinct and actionable on its own surface without changing core behavior or becoming a reliability gate for the archive [graceful-degradation-20261207T000100-jay-flowers].

For Ollama embeddings stored in SQLite, generate embeddings only after the message tables commit [graceful-degradation-20261207T000100-jay-flowers]. If Ollama is unavailable during the build, exit with status 0, preserve all messages and keyword search, and write an `embeddingsIncomplete` sidecar marker so the next incremental build backfills the embeddings [graceful-degradation-20261207T000100-jay-flowers]. The server should start normally against a database with no embeddings, including databases built before the feature was added [graceful-degradation-20261207T000100-jay-flowers].

At query time, return distinct structured unavailable errors: if embeddings are disabled, tell the caller to enable them in `settings.json`; if the embeddings table is missing, tell the caller to run `get-out build` [graceful-degradation-20261207T000100-jay-flowers]. If the Ollama endpoint is unavailable at query time, return an error scoped to the embeddings tool and suggest retrying [graceful-degradation-20261207T000100-jay-flowers]. The other five MCP tools remain unaffected in every degradation state [graceful-degradation-20261207T000100-jay-flowers].
