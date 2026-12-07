---
tag: go-http
author: jay-flowers
category: pattern
created_at: 2026-12-06T15:12:00Z
identity: go-http-20261206T151200-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:pkg/ollama/client.go"
  - "specs/009-optional-semantic-search-ollama-embeddings/contracts/ollama-embed.md"
---

Go no-follow redirect hardening for a subset of a shared client's requests (get-out pkg/ollama): http.CheckRedirect lives on http.Client, not http.Request, so scoping a no-follow policy to only the embed endpoints requires deriving a second client. Pattern: in NewClient, after functional options run, shallow-copy the configured client and set CheckRedirect to return http.ErrUseLastResponse — Transport and Timeout stay shared (connection pooling preserved) and only the redirect policy differs, so the existing Generate/Ping/ModelAvailable surface keeps its follow behavior untouched. With ErrUseLastResponse the 3xx response surfaces as the raw response with a nil error, so classify any 300..399 status in the response handler as a typed RedirectError naming the status and Location host; never retry it. This keeps a POST body carrying sanitized Slack text from being forwarded off a loopback-only endpoint (spec-review iteration-3 finding 1).
