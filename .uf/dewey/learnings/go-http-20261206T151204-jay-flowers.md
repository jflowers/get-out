---
tag: go-http
author: jay-flowers
category: pattern
created_at: 2026-12-06T15:12:04Z
identity: go-http-20261206T151204-jay-flowers
tier: draft
as_of: "get-out@5c6c9826adbe807772bec6cea3d7d0a94addd946"
evidence:
  - "dewey:pkg/ollama/client.go"
  - "specs/009-optional-semantic-search-ollama-embeddings/spec.md"
---

Retry-loop context classification for HTTP clients (get-out pkg/ollama Embed/EmbedBatch): wrap each attempt in context.WithTimeout(callerCtx, perAttemptBudget) and, when the attempt fails, test callerCtx.Err() FIRST — a done caller context is terminal (return wrapped ctx.Err(), never retry), while a nil caller ctx with a failed attempt (network error, or the attempt's own budget expiring inside Do/ReadAll) is transient and retried. This distinguishes "caller gave up" from "this attempt was slow", which is what lets a worst-case batch be priced as attempts×budget+backoff (4×60s+backoff ≈ 4.5 min) while still honoring immediate cancellation. Make the between-attempts sleep an injectable func(ctx, time.Duration) error field so tests observe retry delays without real time; full jitter is drawn before calling it, and a parsed Retry-After (seconds or HTTP-date, capped) replaces the jittered delay only when the header is present-and-parseable — keep a separate bool so "Retry-After: 0" (immediate retry) is distinguishable from an absent header (computed backoff).
