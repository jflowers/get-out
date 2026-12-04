## Why

get-out v2 (epic #18) moves Slack history off
Google Drive into a collector-to-archive flow:
a collector gathers messages on the laptop,
and an ingest receiver appends them as raw
JSONL on an archive host. Sensitive text must
never leave the collector (design decision
M1). The raw record schema in #21 already
defines where redaction metadata lives, but
no code fills it — the text and raw fields
are still written verbatim.

Without this change any message the Granite
Guardian classifier marks as hr, legal,
financial, health, or termination would be
pushed unchanged and every downstream
consumer (SQLite, search, backup) would
inherit it. Issue #22 tracks closing that
gap.

## What Changes

Add `pkg/redact` — a thin redaction stage
that wraps the existing `pkg/ollama` Granite
Guardian classifier (contract only; wiring
into the collector's pre-push pipeline lands
in #23).

- **Classify in batches**: collect all
  candidate messages for one push cycle,
  send their text to the classifier in a
  single batch call, and map results back
  by index. Batch size is bounded so a
  15-minute collection cycle stays cheap.
- **Redact flagged messages**: when the
  classifier marks a message sensitive,
  replace its `text` with
  `[REDACTED: <category>]` (first category
  wins when several are returned) and strip
  every sensitive field from the stored
  `raw` object via `rawrecord.StripRaw` —
  top-level `text`, block text,
  attachment text/fallback/pretext/title
  and field values, and file name/title.
  Thread structure, IDs, timestamps,
  reactions, and non-text metadata survive
  so conversation context is preserved.
- **Populate the redaction block**: set the
  `redaction` fields defined in #21 —
  `redacted`, `categories`, `classifier`,
  and `classified_at` (RFC 3339) — so
  readers can distinguish redacted,
  unredacted, and fail-safe records without
  inspecting text.
- **Fail closed**: if classification
  returns an error or Ollama is
  unreachable, nothing from that batch is
  pushed. The collector retains the batch
  and retries on the next run, so a
  classifier outage cannot leak plaintext.

This change defines the redaction contract
only. Collecting, pushing, and reading
records are owned by #23–#25 and #27. The
ingest receiver (#24) trusts the collector's
redaction and performs no re-classification.
Collector persistence, backoff, retry
limits, and push atomicity are owned by #23
— this package only guarantees that a failed
batch returns `(nil, error)` and pushes
nothing (fail-closed).

## Capabilities

### New Capabilities
- `message-redaction`: redaction stage in
  `pkg/redact` that classifies a batch of
  messages and returns redacted
  `MessageRecord` values with correct
  `redaction` metadata and stripped `raw`
- `Classifier` interface: abstraction over
  the Granite Guardian batch classifier so
  production code uses `ollama.Guardian`
  while tests inject a fake

### Modified Capabilities
- None — the pipeline wiring that calls
  `pkg/redact` lands in #23 (collector);
  this change ships the package and its
  contract but does not yet modify the
  collector loop

### Removed Capabilities
- None

## Impact

- **pkg/redact/** (new): `redact.go` with
  `Classifier` interface, `Redactor` type,
  `RedactBatch`, placeholder formatting,
  and fail-closed error handling;
  `doc.go` with package GoDoc
- **pkg/rawrecord/** (reuse only): redacted
  records use `rawrecord.MessageRecord`,
  `RedactionInfo`, `StripRaw`, and the
  category constants defined in #21; no
  changes to that package
- **pkg/ollama/** (reuse only): the
  production classifier is
  `ollama.Guardian classifying via
  `Classify`; the redactor depends on its
  `SensitivityResult` shape but does not
  alter it
- **No CLI, config, or filesystem
  changes**: no commands, flags, or
  settings are added; batch tuning is an
  internal constant with an optional
  constructor override for tests
- **Documentation Impact**: no user-facing
  docs changes in this package-only
  stage; collector wiring (#23) will add
  a website issue when workflow surface
  appears; AGENTS.md v2 structure
  alignment deferred to #34
- **Downstream consumers** (#23, #24,
  #27, #29): they receive records that
  already satisfy the redaction invariants
  and the serialization guarantee tested
  here (no redacted plaintext anywhere in
  the JSON)

## Constitution Alignment

Assessed against the Unbound Force org
constitution and the local hero constitution
(.specify/memory/constitution.md).

> **Note on local constitution VII/VIII**:
> The hero constitution still mandates
> Google Drive output (VII/VIII), written
> for v1. Epic #18 explicitly removes
> Google Drive integration; the v2
> collector-to-archive flow supersedes that
> mandate. An amendment is tracked in #34
> and will land before v2 ships. This
> change does not add Drive code.

### I. Autonomous Collaboration

**Assessment**: PASS

Records collaborate through the
`rawrecord.MessageRecord` contract defined
in #21 rather than through runtime
coupling. The new `Classifier` interface is
a narrow, batch-oriented boundary: the
redactor and the Ollama client agree on
indexed text in and indexed results out, and
every other component consumes the
self-describing `redaction` block without
calling the classifier. Provenance fields
(`classifier`, `classified_at`) keep each
record independently interpretable.

### II. Composability First

**Assessment**: PASS

`pkg/redact` is usable alone: pure
transformation of in-memory records behind
an injected `Classifier`, with no
dependency on the collector, ingest
receiver, or archive storage. The fake
classifier used in tests demonstrates the
boundary. No new transitive dependencies are
added beyond the existing `pkg/ollama`
client.

### III. Observable Quality

**Assessment**: PASS

Redaction is observable: every output record
carries `redacted`, `categories`,
`classifier`, and `classified_at`, and the
redacted `text` placeholder names its
category explicitly. Fail-closed behavior is
surfaced as an error return, not a silent
fallback, so the collector can log and retry
without losing provenance.

### IV. Testability

**Assessment**: PASS

Every behavior is testable in isolation
with no external services: a fake
`Classifier` covers the three contract
outcomes — redact, pass, and error
(fail-closed) — and a serialization test
asserts no redacted plaintext survives
anywhere in the JSON. No test contacts
Ollama, Slack, or the filesystem outside
`t.TempDir`.
