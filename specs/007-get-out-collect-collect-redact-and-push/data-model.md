# Data Model: get-out collect — Collect, Redact, and Push

**Feature**: `007-get-out-collect-collect-redact-and-push` | **Date**: 2026-12-05

## 1. CollectionScope (from #23, consumed)

Ordered, deduplicated set of `conversation_id` strings read from
`conversations.json` where `export_enabled: true` (legacy) or scope entry
present. Read-only, validated before any Slack/tunnel work. Filtering via
`--conversation` narrows it to one ID after scope load.

## 2. ConversationState (per-conversation checkpoint, from #23)

Stored in `collector-state.json` under `conversations[conversation_id]`:

```
{
  "last_seen_ts": "1234567890.000200",
  "threads": {
    "<thread_ts>": "1234567890.000500"
  },
  "last_seen_at": "2026-12-05T10:00:00Z" // diagnostics, not pagination
}
```

`last_seen_ts` is greatest history `ts` emitted+acked, thread replies
excluded (`openspec/changes/checkpoint-excludes-replies`
FR-007); `threads[thread_ts]` is
greatest `latest_reply` observed for that thread. Advance only after batch
ack (FR-009). Added per-user `users` map at top level per #23
clarifications.

## 3. CollectorRun (this change's orchestration)

One `get-out collect` invocation:

- Inputs: `Options{ConfigDir, Full bool, Conversation string, Client
  SlackClient, Redactor, Pusher, Tunnel, StateStore, TeamID}`
- Steps: LoadScope → ValidateFlags → WireClient → EnsureTunnel → NewCollector
  → StreamPages → RedactBatch → PostBatch → AdvanceStatePerAck → Summary
- Output: `RunSummary{PerConversation map[id]Result, Users, Totals}` + exit
  code

## 4. Batch (push unit)

One `MessageRecord` (post-redaction) per POST on M1 — the batch-of-1
contract: `pushingEmitter.Emit` posts each record as its own bare JSON
array to `POST /ingest`, and the checkpoint advances per record on its
200 ack. Larger multi-record batching is a future optimization that
MUST preserve per-record ack semantics. Response:
`IngestResponse{Accepted, Duplicate, Rejected, Errors[]}` where
`accepted+duplicate+rejected == len(batch)`. Ack means a 200 response
with the record accepted or counted duplicate (server-side dedup); any
rejection or non-200 makes the batch a transport failure (exit 5) with
no state advance — there is no mixed accepted/rejected state within a
batch.

## 5. Tunnel (SSH local forward)

```
Options{SSHTarget string, LocalAddr string, RemoteAddr string, SSHPath string, DialTimeout time.Duration}
Manager{opts, cmd *exec.Cmd, owned bool}
  Ensure(ctx) (cleanup func, error) // probe, spawn if needed
  Probe() bool                       // dial local port
```

LocalAddr `127.0.0.1:<port>`, RemoteAddr `127.0.0.1:<ingestPort>`. Probe
distinguishes existing forward (reuse, not owned) from our spawn (owned,
cleanup kills).

## 6. Pusher (ingest HTTP client)

```
Options{IngestURL string, HTTPClient *http.Client, MaxRetries int, Logger}
Pusher interface { PostBatch(ctx context.Context, recs []rawrecord.MessageRecord) (Result, error) }
Result{Accepted, Duplicate, Rejected int, Errors []RecordError}
```

Bare array POST, 413/400 → transport error (exit 5), 5xx retriable with
backoff, network error → transport error. Response parsed before state
advance.

## 7. ExitCode (FR-015 contract)

```
0  success
1  unexpected
2  bad args (unknown --conversation, flag parse)
3  config/scope (missing conversations.json, unconfigured ingestEndpoint, corrupt state)
4  auth (credential extraction, Slack 401/IsAuthError)
5  transport (tunnel/ingest unreachable, 5xx, per-record rejected)
6  classifier (Ollama down, Classify error)
7  partial (≥1 succeeded, ≥1 failed non-auth)
```

## 8. Options/Result Shapes (pkg/push, pkg/tunnel, internal/cli)

```go
// pkg/push
type Options struct { IngestURL string; Client *http.Client; MaxRetries int; Logger *log.Logger }
type Result struct { Accepted, Duplicate, Rejected int; Errors []RecordError }

// pkg/tunnel
type Options struct { SSHTarget, LocalAddr, RemoteAddr string; SSHPath string; DialTimeout time.Duration }
type Manager struct { /* unexported */ }

// internal/cli
type collectOptions struct { ConfigDir string; Full bool; Conversation string }
```

All constructors validate and return early errors; business logic under
`pkg/` testable without real network via injected `http.Client` (`httptest`)
and `exec` seam.

## 9. Redaction Fixture Contract (SC-001/FR-004 test values)

The redaction contract is owned by `pkg/redact` (issue #22); this
section restates the concrete values SC-001 and FR-004 assert against
so their acceptance criteria are testable from this spec alone. The
owning package remains the single source of truth — if `pkg/redact`
changes these values, this section follows.

- Sensitive placeholder text: `[REDACTED: <category>]`, where
  `<category>` is the classifier-named category (the first when
  several are named); when the classifier's fail-safe flags a message
  sensitive without naming a category, a fixed fallback category is
  used and all named categories are still recorded.
- Redaction provenance (`redaction` block on the record): `Classifier`
  (classifier identifier), `ClassifiedAt` (RFC 3339 timestamp), and
  `Categories` (list) — present on both sensitive and clean messages
  so provenance is uniform.
- Sensitive messages: text replaced with the placeholder and raw
  fields stripped per `rawrecord.StripRaw`; the pre-redaction content
  remains verifiable only via `rawrecord.ContentHash`.
- Fake-classifier predicate (tests): the behavioral
  `fakeClassifier` in `pkg/redact/fake_test.go` maps a configured
  `ClassifyResult` to each text in a matching-length batch — a test
  marks a message sensitive by configuring a sensitive result for its
  position. It is unexported and lives in `pkg/redact`'s test
  build — cross-package tests (internal/cli's E2E) define their
  own `Classifier` double implementing the exported
  `redact.Classifier` interface with the same position-mapped
  predicate, and assert that sensitive positions hold
  `[REDACTED: <category>]` plus the provenance triple while clean
  positions keep their text and provenance.
