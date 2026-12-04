## Context

get-out v1 wrote rendered documents straight
to Google Drive. Epic #18 replaces that with
a collector-to-archive flow:

```
collector (Chrome/CDP + Granite Guardian)
  -> POST over SSH tunnel -> ingest
  -> raw/*.jsonl -> build -> slack.db
```

Raw JSONL is the source of truth. The record
contract in #21 (`pkg/rawrecord`) already
defines where redaction lives:
`MessageRecord.Text`,
`MessageRecord.Redaction` (`redacted`,
`categories`, `classifier`,
`classified_at`), and the stripped `raw`
object via `StripRaw`. Design decision M1
requires that sensitive text never leave the
collector — redaction happens pre-push, and
thread structure survives so context is not
lost.

`pkg/ollama` already ships the Granite
Guardian batch classifier (`Guardian.Classify`
plus `SensitivityResult` with `sensitive`,
`category`, `confidence`, and the five
categories hr, legal, financial, health,
termination, and the fail-safe none). That
package owns prompt construction, response
parsing, the one-retry path, and the err-on-
caution fallback. This change does not alter
it.

What remains is a batch-aware redaction
stage that applies the classifier to a push
cycle's candidates, rewrites the records
that are flagged, and gates the push so a
classifier outage cannot leak plaintext.

Constitution alignment from the proposal
carries forward: Autonomous Collaboration
via the record contract, Composability via
an injectable classifier, Observable Quality
via provenance-bearing redacted records and
an explicit fail-closed error, and
Testability via a fake classifier with no
network in tests.

## Goals / Non-Goals

### Goals

- Classify every candidate message in a
  push batch in one classifier call and
  apply the results by index
- Replace flagged message text with
  `[REDACTED: <category>]` and strip every
  sensitive field from `raw` via the
  contract's `StripRaw`
- Populate the `redaction` block defined
  in #21 so every output record — redacted
  or not — carries `classifier` and
  `classified_at` provenance
- Fail closed when classification errors or
  Ollama is unreachable, so no record from
  that batch is pushed
- Keep a 15-minute collection cycle cheap
  by classifying in batches, not per
  message
- Prove no redacted plaintext survives
  anywhere in the serialized record

### Non-Goals

- Collecting messages, pushing to the
  archive, or reading the raw tree — owned
  by #23–#25, #27, #29 and the ingest
  receiver (#24)
- Redacting non-text content such as file
  bodies or image bytes (files stay as
  metadata only per #21)
- Re-classification on the archive host;
  the ingest receiver trusts the
  collector's redaction
- New CLI flags, config keys, or Drive
  changes

## Decisions

### 1. New package `pkg/redact` with a
`Classifier` interface

Isolate redaction behind a one-method
interface owned by this package:

```go
type Classifier interface {
  Classify(ctx context.Context,
    texts []string) ([]ClassifyResult, error)
}
```

Production code adapts
`ollama.Guardian.Classify` to this
interface with a thin adapter; tests inject
a fake that can return redact, pass, or
error without touching the network. The
package imports `rawrecord` for the record
shape and the `StripRaw` contract, and
`ollama` only through the adapter — the
core logic does not depend on HTTP.

This keeps the seam narrow and explicit
(SRP / Dependency Inversion) and mirrors
the `ollama.Client` injection style already
used in `pkg/slackapi`.

### 2. Batch-first API `RedactBatch`

```go
func (r *Redactor) RedactBatch(
  ctx context.Context,
  records []*rawrecord.MessageRecord,
) ([]*rawrecord.MessageRecord, error)
```

The method extracts `text` from every input
record, classifies the texts once, and maps
results back by positional index. Empty
input short-circuits with no classifier call.
The caller owns the batch — typically one
collection cycle's candidates — so the
collector can push or discard the whole
batch atomically.

Per-message wrappers are unnecessary; the
collector already operates in cycles. The
batch call also lets the 15-minute budget
stay cheap: chunks of ≤100 messages per
`Classify` call with a 30s overall wall-clock
(measured from first chunk start) — atomic:
if any chunk fails or the deadline is
exceeded, the entire batch fails closed with
no records and partial results discarded.
Chunking is required, not optional, and an
internal constant with test override keeps
tuning flexible.

### 3. Redaction policy: placeholder plus
`StripRaw`

A flagged record becomes:

- `text` set to `[REDACTED: <category>]`
  where `<category>` is the first category
  of the classifier result; when the
  classifier returns several, the first one
  is the placeholder's label but all of them
  are stored in `redaction.categories` so
  nothing is lost
- `raw` replaced by
  `rawrecord.StripRaw(raw)` — the contract-
  defined minimum (top-level text, block
  text, attachment text/fallback/pretext/
  title and field values, file name/title)
  stripped while IDs, timestamps, and
  structure survive
- `redaction` populated from the
  classifier's model identifier and the
  wall-clock time of classification
  (RFC 3339 UTC)

Unflagged records keep their text and raw
and receive `redacted: false` with empty
categories so provenance is uniform — every
output record carries `classifier` and
`classified_at` regardless of outcome, which
satisfies Observable Quality.

### 4. `content_sha256` computed on
pre-redaction content

The hash in #21 is defined as the SHA-256
of the pre-redaction Slack message object.
The redactor computes `ContentHash` before
overwriting text/raw so dedup stays stable:
an edit that does not change observed
content still yields the same hash after
redaction. Computing it after would make the
hash redaction-dependent and defeat dedup.

### 5. Fail-closed, collector-retries

If `Classify` returns an error — Ollama
unreachable, timeout, or parse failure that
survived the classifier's own retry — the
redactor returns `(nil, error)` and no
records. The collector treats the batch as
not pushed and retains it for the next run.
This is M1's plain-text-never-leaves
guarantee implemented as control flow.

The classifier's own fallback (mark all as
sensitive on double parse failure) is not a
redactor error: that call succeeded and
returned sensitivity results, so the redactor
honors them and produces redacted records.
Only transport/parse errors that survive
`Guardian.Classify` trigger fail-closed.

### 6. No file I/O in this package

Like `pkg/rawrecord`, the redactor is pure
transformation of in-memory records. File
creation, `O_APPEND` writes, torn-write
skipping, and permission enforcement remain
with the ingest receiver (#24). This keeps
tests deterministic (no temp file
choreography beyond what the caller owns)
and preserves Composability.

## Risks / Trade-offs

- **Classifier latency on the collector**:
  one Ollama call per 15-minute cycle is
  cheap, but a cold model load could still
  exceed the cycle budget. Mitigated by
  batching, which is the requirement, and
  by the collector's retry — a failed
  cycle simply pushes next time.
- **Category fidelity vs model drift**:
  the Granite Guardian model may return a
  category outside the five defined here;
  the redactor treats an unknown category
  as a classification error and fails
  closed rather than recording an invalid
  `redaction.categories` value that would
  fail `rawrecord.Validate`.
- **No archive-side re-classification**:
  a compromised collector could skip
  redaction; accepted because the ingest
  receiver has no independent access to
  Ollama and re-adding a classifier there
  would couple the archive to the model.
- **Legacy sensitivity filter**: `pkg/exporter/sensitivity.go` wraps the
  same Guardian for v1 Drive export. Epic #18 supersedes Drive output;
  this package is the v2 collector path with distinct batch/raw/redaction
  invariants. `ValidCategories` single source is `pkg/rawrecord` — this
  package aliases, never re-defines. `pkg/exporter/sensitivity.go` to be
  deprecated after epic completes (tracked in #34 constitution amendment).
- **Constitution amendment deferred**:
  VII/VIII still mandate Drive output until
  #34 amends them; proposal records the
  supersession explicitly (same note as
  #21).
