# Research: get-out collect — Collect, Redact, and Push over SSH Tunnel

**Feature**: `007-get-out-collect-collect-redact-and-push` | **Date**: 2026-12-05

## 1. SSH Tunnel Lifecycle — Open-or-Reuse

**Decision**: Probe-then-spawn with `pkg/tunnel`. Local port derived from
`collector.ingestEndpoint` URL port (default 8765 when absent). Probe via
`net.DialTimeout("tcp", 127.0.0.1:<localPort>, 200ms)`: if dial succeeds,
forward already exists → reuse. Otherwise spawn
`ssh -N -L 127.0.0.1:<localPort>:127.0.0.1:<remotePort> <sshTarget>` via
`os/exec` with fleet keys. Poll dial until ready or context timeout.
Cleanup func kills only tunnels we spawned; existing forwards left alone.

**Rationale**: The collector must not break a user-managed forward
(FR-008). `net.DialTimeout` is the stdlib probe with no extra deps. Spawning
`ssh` via `exec` keeps fleet key handling in SSH (no Go SSH library needed,
no key parsing). Derived local port matches ingest binding so the same URL
works over tunnel or direct loopback in tests.

**Alternatives**: `golang.org/x/crypto/ssh` — rejected, would require re-
implementing key-agent integration that fleet already handles; `ssh -f` —
rejected, daemonizes and hides errors.

## 2. Batch POST and Retry

> **M1 reconciliation (review)**: the durable M1 contract is batch-of-1 —
> each `MessageRecord` is POSTed as its own bare one-element array with a
> per-record ack (data-model §4, spec FR-009). The general batching
> machinery described below remains valid as the future multi-record
> optimization and as the shape of the `pkg/redact` batch interface; only
> the POST granularity changed for M1.

**Decision**: `pkg/push` POSTs bare JSON array via `net/http` with
`Content-Type: application/json`, 30s per-request timeout (the failure
bound, not an SLO — a successful loopback POST is budgeted <100ms per
spec), bounded retries (3) on 5xx/network errors with linear backoff
(100ms × retry attempt, ≤600ms total added — the landed `pkg/push`
behavior; earlier "exponential" prose overstated it, and the binding
contract is the bound: retries plus backoff stay well inside the
15-minute launchd window), fail fast on 413/400. The tunnel probe dial
timeout is 200ms (matching `pkg/tunnel`'s `DialTimeout` default).
Parse response as `IngestResponse{Accepted,Duplicate,Rejected,Errors}`.
Ack-gated advance only when response reports accepted for that batch's records.

**Rationale**: Ingest contract is bare array (FR-006, #24 FR-002). 5xx is
retriable (server transient); 4xx is not (bad batch would loop forever).
Bounded retries prevent 15-min window overrun. Response parsing validates the
ack before state advance (FR-009/FR-011).

**Alternatives**: gRPC/streaming — out of scope, ingest is HTTP; unlimited
retries — violates 15-min cadence.

## 3. Redaction Integration and Fail-Closed

> **M1 reconciliation (review)**: on M1 the redaction stage classifies and
> redacts each record before its individual POST (batch-of-1), so
> fail-closed scopes to that record; the buffering granularity below
> describes `pkg/redact`'s batch interface, not a multi-record POST batch.

**Decision**: Buffer streamed records per batch (100 messages or one
conversation's page), call `redact.Redactor.RedactBatch(ctx, records)` with
`Classifier` seam (production `ollama.Guardian` adapter, tests fake), replace
text/strip raw on sensitive, copy `redaction` metadata on all. On `Classify`
error, return classifier exit code 6, POST nothing for that batch, state not
advanced (FR-005).

**Rationale**: `pkg/redact` already owns batching/chunking/timeouts
(MR-FR-001). Fail-closed is the #22 safety invariant — must not push
unclassified text. Batch granularity lets earlier batches ack and advance even
when later batch classifier fails (per-conversation FR-009).

**Alternatives**: Per-message classify — too slow for 15-min window;
classifier skip on error — violates fail-closed.

## 4. State Advance — Ack-Gated and Atomic

**Decision**: Per-conversation staged checkpoint (greatest `ts` + thread
`latest_reply` map) held in memory during stream, promoted into
`FileStateStore` only after POST ack for records from that conversation.
`FileStateStore.Save` writes temp file + rename with 0600 (FR-010).

**Rationale**: Exactly the #23 FR-013 semantics extended to include ingest
ack: state only advances after durable write on lap1. Atomic rename prevents
torn state on power loss. Byte-equal on empty run (FR-010) satisfied by
skipping Save when no batches acked.

**Alternatives**: Advance before POST — loses data on network failure;
per-record advance — too many fsyncs, not needed.

## 5. Exit Codes for launchd / Alerting

**Decision**: Central `collectExitError` mapping: 0 success, 2 bad args
(unknown --conversation, flag parse), 3 config/scope (missing
conversations.json, unconfigured ingestEndpoint, state corrupt), 4 auth
(credential extraction, Slack 401), 5 transport (tunnel/ingest
unreachable/5xx, per-record rejected), 6 classifier (Ollama down, classify
error), 7 partial (≥1 conversation succeeded, ≥1 failed non-auth), 1
unexpected. stderr one-line per class for human.

**Rationale**: Issue requires distinct codes for alerting. Mapping stays in
one function for testability. Transport and classifier errors are distinct
from auth — launchd can page differently. Partial success distinct so
monitoring knows to alert on data-loss risk.

**Alternatives**: Single non-zero code — fails alert discrimination; syslog
codes — not portable to launchd.

## 6. Flags --full and --conversation

**Decision**: `--full` bool: when set, omit `oldest` on history fetch for
every conversation (full pagination). `--conversation <id>` string: when set,
validate ID in scope before any Slack/tunnel work, filter scope to that one
ID, advance only its checkpoint (others untouched). Composition allowed.

**Rationale**: --full is backfill after scope change; --conversation is
debug/one-DM targeted run. Composing covers re-collecting one conversation
from scratch without touching others (FR-014). Early validation fails fast
without side effects (FR-013).

**Alternatives**: Separate `collect --backfill` command — unnecessary; editing
state file manually — error-prone, violates FR-011 no-advance guarantee.
