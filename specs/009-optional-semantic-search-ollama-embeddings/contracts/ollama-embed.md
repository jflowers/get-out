# Contract: Ollama Embeddings Endpoint

**Package**: `pkg/ollama/client.go` addition
**Date**: 2026-12-06

## Interface Extension

Existing `pkg/ollama.Client` gains:

```go
// Embed returns the normalized embedding for
// text via Ollama's /api/embed endpoint.
// text MUST be non-empty after sanitization;
// empty returns error without HTTP call.
func (c *Client) Embed(ctx context.Context,
  text string) ([]float32, error)

// EmbedBatch returns embeddings for each input
// text in one HTTP call. Inputs MUST all be
// non-empty; any empty is an error.
func (c *Client) EmbedBatch(ctx context.Context,
  inputs []string) ([][]float32, error)

// EmbedDimensions reports the model's vector
// dimensions, known from EmbeddingsConfig or
// from a prior Embed call. Used to guard
// dimension mismatch.
```

**Existing surface unbroken**: `Generate`,
`Ping`, `ModelAvailable` unchanged. New methods
share `endpoint`, `model`, `httpClient`,
`defaultTimeout` fields.

## HTTP Contract

### Primary: POST /api/embed

**Request**:

```json
{
  "model": "granite-embedding:30m",
  "input": ["hello world", "second text"]
}
```

- `model`: from `Client.model`
  (`EmbeddingsConfig.model`).
- `input`: string or string array; this
  contract always sends array (batch-friendly).
- No `stream`, no `format` field needed.

**Response**:

```json
{
  "model": "granite-embedding:30m",
  "embeddings": [[0.1, 0.2, ...], [0.3, 0.4, ...]]
}
```

- `embeddings`: `[][]float64` (Ollama returns
  `float64`; Go converts to `float32`).
- One embedding per input, same order.
- Length of each embedding is the model's
  dimensions (e.g., 768).

### Fallback: POST /api/embeddings

**Request**:

```json
{
  "model": "granite-embedding:30m",
  "prompt": "hello world"
}
```

**Response**:

```json
{
  "embedding": [0.1, 0.2, ...]
}
```

- Single vector only; batch requires loop.
- Used only when `/api/embed` returns 404.

## Client Behavior

```text
Embed(ctx, text):
  trim text
  if empty -> error "empty input"
  POST /api/embed {model, input:[text]}
  if 404 -> POST /api/embeddings {model, prompt:text}
  if !200 -> error "unexpected status"
  decode JSON
  validate len(embeddings)==1 or embedding non-empty
  convert float64->float32
  if dims != expected (from config) ->
    error "dimension mismatch: got %d want %d"
  normalize L2 (divide by norm; zero-norm -> error)
  return vec

EmbedBatch(ctx, inputs):
  validate all non-empty
  POST /api/embed {model, input:inputs}
  if 404 -> loop Embed per input via fallback
  if !200 -> error
  decode [][]float64
  if len(embeddings)!=len(inputs) -> error
  for each vec: convert + dim check + normalize
  return vecs
```

**Context**: Calls respect `ctx` cancel;
`http.NewRequestWithContext` carries it. The 60s
`httpClient.Timeout` is the REQUIRED per-batch timeout
(see Retry policy under Error Handling).

**Redirect policy** (spec-review iteration-3
finding 1, HIGH security): `Embed`/`EmbedBatch`
requests MUST NOT follow HTTP redirects. The embed
client sets `CheckRedirect` to return
`http.ErrUseLastResponse` (or an equivalent
no-follow policy) and treats any 3xx status as a
typed transport error naming the status and the
`Location` target host — the error is NOT retried
and the batch is skipped with the sidecar marked
incomplete. Rationale: the POST body carries
sanitized Slack text, and the loopback-only
endpoint guard (FR-001) must not be bypassable by
a compromised or malicious loopback service
returning a `Location` header that would forward
that body to an external host.

**Thread safety**: `http.Client` is safe for
concurrent use; `Embed` may be called from
sequential loop or future `errgroup` fan-out.

## Error Handling

| Condition | Behavior |
|-----------|----------|
| endpoint unreachable | transient — retried per retry policy; after retries exhausted, error, caller warns, marks incomplete (FR-006 path) |
| 404 on /api/embed | retry once via /api/embeddings (protocol fallback, not a transient retry) |
| 3xx redirect | typed transport error "unexpected redirect: <status> -> <Location host>" — NEVER followed (no-follow `CheckRedirect` policy), NOT retried; batch skipped, sidecar incomplete (spec-review iteration-3 finding 1, HIGH security) |
| 5xx / 429 / network error | transient — retried per retry policy; after retries exhausted, batch marked failed, warn + sidecar incomplete (FR-006 path) |
| dims mismatch | error "dimension mismatch", batch skipped, sidecar incomplete |
| empty `input` | validation error, no HTTP call |
| `ctx` canceled | `ctx.Err()` wrapped |
| JSON decode fail | error "decode embeddings" |

**Retry policy** (spec-review finding 3, HIGH error-handling;
concrete parameters added by spec-review iteration-2 finding
2, MEDIUM): the per-batch `httpClient.Timeout` MUST be 60s
(required, not incidental). Transient failures — endpoint
unreachable, 5xx, 429, network errors — MUST be retried
with bounded exponential backoff, at most 3 retries, base
delay 500 ms, max delay 8 s, full jitter (each delay drawn
uniformly from [0, min(max, base*2^attempt)]) — and when
Ollama returns 429/5xx with a `Retry-After` header, the
client MUST honor it in place of the computed backoff,
capped at 60 s — before the FR-006 Ollama-unavailable path
applies. A batch that fails after retries leaves its messages
unembedded and the sidecar records `embeddingsIncomplete`;
the next incremental build MUST re-attempt only the
unembedded messages — a transient failure MUST NOT force
a full backfill.

**Build integration**: Error is logged as
warning with model + cause, not fatal.
`pkg/build` never fails build on Ollama error
(FR-006).

## Testability

Constructor option `WithHTTPClient(hc)` already
exists — tests inject `httptest.Server` client.

Fake server example:

```go
srv := httptest.NewServer(http.HandlerFunc(
  func(w http.ResponseWriter, r *http.Request) {
    assert.Equal(t, "/api/embed", r.URL.Path)
    var req struct {
      Model string   `json:"model"`
      Input []string `json:"input"`
    }
    json.NewDecoder(r.Body).Decode(&req)
    // deterministic vec per input
    vecs := fakeEmbed(req.Input)
    json.NewEncoder(w).Encode(map[string]any{
      "embeddings": vecs,
    }
  }))
c := ollama.NewClient(srv.URL, "granite-embedding:30m",
  ollama.WithHTTPClient(srv.Client()))
```

**Dimension fake**: Return `[][]float64` of
configured dims; mismatch fake returns wrong
dims to exercise guard.

## Non-Goals

- Streaming embeddings (not supported by
  Ollama).
- Authentication or TLS (loopback only).
- Caching (build's fingerprint sidecar is
  the cache).
