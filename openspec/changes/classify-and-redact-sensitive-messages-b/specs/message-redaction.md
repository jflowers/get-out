# Allocation: MR-FR-001..MR-FR-007 allocated to `message-redaction` (this delta). Reserved MR-FR-008..MR-FR-020 for future `message-redaction` extensions. Sibling capability `raw-jsonl-record-schema` (RR-FR-xxx, #21) owns `pkg/rawrecord` types and `StripRaw`/`Validate` contracts.

## ADDED Requirements

### Requirement: MR-FR-001 Batch Classification

The redactor MUST classify candidate messages in batches through the
injected `Classifier` interface, which wraps the existing `pkg/ollama`
Granite Guardian classifier. The classifier MUST support the five
sensitivity categories `hr`, `legal`, `financial`, `health`, and
`termination` plus `none` for clean messages. The redactor MUST send the
text of every message in the batch in one call, and MUST map each
classification result back to its input message by positional index.

Batch size MUST be bounded: internally the redactor MUST chunk into at
most 100 messages per `Classify` call and overall classification for a
batch MUST complete within 30 seconds or fail-closed. This keeps a
15-minute collection cycle cheap on inexpensive hardware without
exceeding Ollama timeouts or context windows. The caller owns the batch
— typically one collection cycle's candidates — so the collector can
push or discard the whole batch atomically. Batch tuning is an internal
constant with an optional constructor override for tests.

Cardinality and input validation: if `Classify` returns a result slice
whose length differs from the input texts length, or any result is nil,
or any input `*rawrecord.MessageRecord` is nil, `RedactBatch` MUST
fail-closed — return `(nil, error)` with no records and push nothing. A
nil `text` value inside a record MUST be treated as empty string.
`RedactBatch` MUST propagate the caller-provided `context.Context` to
`Classify` so cancellation and deadlines are honored. Per-message size:
each text exceeding 64 KiB (bytes, not runes) MUST be
truncated to 64 KiB for classification input only (internal constant
with test
override) at a UTF-8 boundary — must not split a multi-byte rune and
must
produce valid UTF-8; the original text is still fully redacted and never
forwarded. Chunk atomicity: chunking is internal to `RedactBatch`; if
any chunk fails or the overall wall-clock from first chunk start exceeds
30 seconds, the entire batch MUST fail-closed with no records emitted
and any partial chunk results discarded. Error sanitization: error
strings and logs MUST NOT contain original message text, raw JSON, or
file content — only batch size, indices, error types, and classifier
identifiers may appear.

#### Scenario: Batch of mixed messages classifies each by index

- **GIVEN** a batch with three messages whose texts are "standup at 10",
  "Jane Doe's PIP discussion", and "Q2 budget"
- **WHEN** `RedactBatch` is called with the batch
- **THEN** the classifier MUST be invoked once with all three texts in
  order
- **AND** each result MUST be applied to the message at the same index

#### Scenario: Batch size keeps the 15-minute cycle cheap

- **GIVEN** a collection cycle that observed 200 messages within 15
  minutes
- **WHEN** the cycle's batch is classified
- **THEN** classification MUST use at most 3 chunked `Classify` calls
  (≤100 per call) and complete within 30 seconds without per-message
  round trips

#### Scenario: Empty batch is a no-op

- **GIVEN** a batch with zero messages
- **WHEN** `RedactBatch` is called
- **THEN** the classifier MUST NOT be invoked
- **AND** the result MUST be an empty slice with no error

#### Scenario: Cardinality mismatch triggers fail-closed

- **GIVEN** a batch of 2 messages and a classifier that returns 1 result
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error describing the length mismatch
- **AND** no records MUST be returned for pushing

#### Scenario: Nil input record triggers fail-closed

- **GIVEN** a batch containing a nil `*MessageRecord`
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error
- **AND** no records MUST be returned

### Requirement: MR-FR-002 Redacted Text Placeholder

When the classifier marks a message as sensitive, the redactor MUST
replace the record's `text` with the placeholder `[REDACTED:
<category>]` where `<category>` is the first category returned for that
message. The category used in the placeholder MUST be validated against
`ValidCategories` (see MR-FR-004); if invalid, the redactor MUST
fail-closed rather than interpolating attacker-controlled text. The
redactor MUST preserve the original thread structure — `ts`,
`thread_ts`, `user`, `team_id`, `conversation_id`, reactions, and
non-text metadata MUST remain unchanged so the conversation stays
navigable. Messages the classifier marks as not sensitive MUST keep
their original `text` verbatim.

#### Scenario: Sensitive message text is replaced

- **GIVEN** a message with text "Sarah's salary is $180k" classified as
  sensitive with category `financial`
- **WHEN** the batch is redacted
- **THEN** the output record's `text` MUST be `[REDACTED: financial]`
- **AND** the output record's `thread_ts`, `user`, and `conversation_id`
  MUST equal the input values

#### Scenario: Multi-category message uses the first category

- **GIVEN** a message classified as sensitive with categories `["hr",
  "legal"]` in that order
- **WHEN** the batch is redacted
- **THEN** the placeholder MUST be `[REDACTED: hr]`

#### Scenario: Clean message passes unchanged

- **GIVEN** a message classified as not sensitive with category `none`
- **WHEN** the batch is redacted
- **THEN** the output record's `text` MUST equal the input text verbatim

### Requirement: MR-FR-003 Raw Field Stripping

When a message is redacted, the redactor MUST strip every sensitive text
field
from the stored `raw` object via `rawrecord.StripRaw` so no plaintext
survives
in the JSON. Stripped fields MUST include at minimum the top-level
`text`,
every `blocks[].text.text`, `blocks[].elements[].text`,
`blocks[].fields[].value`, `attachments[].text`,
`attachments[].fallback`,
`attachments[].pretext`, `attachments[].title`,
`attachments[].fields[].value`, and every `files[].name` and
`files[].title`,
and any additional text-bearing field (e.g., `author_name`, `url`,
rich_text fallbacks) MUST also be stripped — implementation MUST follow
an
allow-list (preserve only `ts`, `user`, `type`, `id`, timestamps,
structure)
and strip all else. The stripped `raw` MUST still contain structure and
IDs —
`ts`, `user`, `type`, and file IDs — so readers keep thread context.
When a
message is not redacted, `raw` MUST be stored unchanged.

#### Scenario: Redacted raw loses text fields but keeps IDs

- **GIVEN** a message with `text`, `blocks`, and a file whose `raw`
  contains those fields
- **WHEN** the message is redacted
- **THEN** the output record's `raw` MUST NOT contain the original text
  in any stripped field
- **AND** `raw` MUST still contain the message's `ts`, `user`, and file
  `id`

#### Scenario: Unredacted raw is preserved

- **GIVEN** a message classified as not sensitive
- **WHEN** the batch is redacted
- **THEN** the output record's `raw` MUST equal the input `raw`
  byte-for-byte

### Requirement: MR-FR-004 Redaction Metadata

Every output record MUST populate the `redaction` block defined in #21
(`rawrecord.RedactionInfo`). For a redacted message the block MUST have
`redacted` `true`, `categories` set to the classifier's categories,
`classifier` set to the model identifier (for example
`granite-guardian:8b`), and `classified_at` set to the classification
time as an RFC 3339 UTC timestamp. For an unredacted message the block
MUST have `redacted` `false`, `categories` empty, and the same
`classifier` and `classified_at` values so provenance is uniform. A
fail-safe redaction with no category MUST record `categories` as
`["none"]`.

Category validation: every category returned by the classifier MUST be
validated against `ValidCategories = {"hr", "legal", "financial",
"health", "termination", "none"}` (single source from `rawrecord`). If
any category is outside this set, `RedactBatch` MUST fail-closed (nil,
error) and not record an invalid `redaction.categories`.

Content hash invariant: `content_sha256` (defined in #21) MUST be
computed by the redactor on the pre-redaction raw content before any
text/raw stripping, so dedup stays stable; the collector trusts this
value and MUST NOT recompute after redaction. Duplicate ownership with
the `raw-jsonl-record-schema` sibling is resolved to the redactor as the
writer of the record — the collector does not compute the hash
separately.

#### Scenario: Redacted metadata carries category and provenance

- **GIVEN** a message classified as `hr`-sensitive by
  `granite-guardian:8b` at `2026-12-04T10:00:00Z`
- **WHEN** the batch is redacted
- **THEN** `redaction.redacted` MUST be `true`
- **AND** `redaction.categories` MUST be `["hr"]`
- **AND** `redaction.classifier` MUST be `granite-guardian:8b`
- **AND** `redaction.classified_at` MUST be `2026-12-04T10:00:00Z`

#### Scenario: Unredacted metadata is still populated

- **GIVEN** a message classified as not sensitive
- **WHEN** the batch is redacted
- **THEN** `redaction.redacted` MUST be `false`
- **AND** `redaction.categories` MUST be `[]`
- **AND** `redaction.classifier` MUST be the configured model identifier
- **AND** `redaction.classified_at` MUST be a valid RFC 3339 timestamp

#### Scenario: Fail-safe category none is accepted

- **GIVEN** a message redacted without a specific category
- **WHEN** the record is built
- **THEN** `redaction.categories` MUST be `["none"]`
- **AND** `rawrecord.Validate` MUST accept the record

#### Scenario: Pre-redaction hash invariant

- **GIVEN** a message with `text` "hello" and `raw` containing that text
- **WHEN** the message is redacted
- **THEN** `content_sha256` MUST equal SHA-256 of the pre-redaction raw
  JSON, not of the redacted placeholder

#### Scenario: Unknown category triggers fail-closed

- **GIVEN** a classifier result with category `salary` (outside
  ValidCategories)
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error naming the invalid category
- **AND** no records MUST be returned

### Requirement: MR-FR-005 Fail-Closed on Classification Error

`RedactBatch` MUST fail closed — return `(nil, error)` and no records —
on any of: `Classify` returns an error, Ollama is unreachable or times
out, context is cancelled or deadline exceeded, classifier response
parse failure after its internal retry, `StripRaw` or `Validate`
failure, or category validation failure (see MR-FR-004). No record from
a failed batch MUST be pushed to the archive. The collector, which owns
retry, retains the batch and retries on the next run. A classifier
result that marks a message sensitive due to the classifier's own
caution policy (for example its internal retry fallback) is not an error
— it is a successful classification and MUST produce a redacted record.
Error taxonomy: retryable failures (transport, timeout, context) MUST be
wrapped so `errors.Is`/`As` can distinguish them from permanent failures
(category validation, StripRaw/Validate) — e.g., `ErrInvalidCategory`
for unknown category — so the collector can dead-letter poison batches
after N retries. Error sanitization: error strings MUST NOT contain
original message text or raw content (see MR-FR-001).

Collector durability, backoff, retry limits, observability, and push
atomicity are owned by #23 (collector) and #24 (ingest), not by this
package. This requirement covers only the redactor's return contract: on
any failure enumerated above, push nothing for that batch.

#### Scenario: Classifier error blocks the batch

- **GIVEN** a batch of two messages and a classifier that returns an
  error
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error
- **AND** no records MUST be returned for pushing

#### Scenario: Ollama unreachable blocks the batch

- **GIVEN** an Ollama endpoint that cannot be reached
- **WHEN** `RedactBatch` is called via the production `Guardian`
- **THEN** the call MUST return an error naming the connectivity failure

#### Scenario: Ollama timeout blocks the batch

- **GIVEN** a `Classify` call that exceeds its deadline
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error naming the timeout
- **AND** no records MUST be returned

#### Scenario: Context cancellation propagates

- **GIVEN** a cancelled context passed to `RedactBatch`
- **WHEN** `RedactBatch` is called
- **THEN** `Classify` MUST be invoked with that context and the call
  MUST return `context.Canceled`

#### Scenario: Retry after failure can succeed

- **GIVEN** a batch that failed closed on the previous run
- **WHEN** the collector retries the same batch and classification
  succeeds
- **THEN** redacted and unredacted records MUST be produced normally

#### Scenario: Unknown category blocks the batch

- **GIVEN** a batch where the classifier returns category `unknown_xyz`
- **WHEN** `RedactBatch` is called
- **THEN** the call MUST return an error and no records

### Requirement: MR-FR-006 No Plaintext in the Serialized Record

No character sequence from a redacted message's original text MUST
appear anywhere in the serialized output record — not in `text`, not in
`raw`, not in `redaction`, and not in any other field. This invariant
MUST be enforced by a test that serializes the redacted record to JSON
and asserts the original text is absent from the byte string.

#### Scenario: Redacted text absent from every field

- **GIVEN** a message with text "John's termination is Friday"
  classified as `termination`-sensitive
- **WHEN** the redacted record is marshaled to JSON
- **THEN** the JSON bytes MUST NOT contain the substring "John's
  termination is Friday" in any casing
- **AND** the JSON bytes MUST NOT contain the substring in `raw`'s
  stripped fields

#### Scenario: Multiple sensitive messages leave no plaintext

- **GIVEN** a batch with two sensitive messages with distinct original
  texts
- **WHEN** the batch is redacted and each record is marshaled
- **THEN** each record's JSON MUST NOT contain its own original text
  anywhere

### Requirement: MR-FR-007 Redactor Contract and Classifier Interface

The package MUST expose a `Classifier` interface whose batch method
accepts message texts and returns indexed sensitivity results, and a
`Redactor` type that depends only on that interface and on `rawrecord`
types. Production code MUST use `ollama.Guardian` as the `Classifier`
implementation; tests MUST inject a fake `Classifier` that can simulate
redact, pass, and error outcomes without contacting Ollama.

```go
type Classifier interface {
  Classify(ctx context.Context, texts []string) ([]ClassifyResult, error)
}
```

`ClassifyResult` MUST carry `Sensitive bool` and `Categories []string`
plus `Classifier` model identifier for provenance. The `Classifier`
interface MUST propagate `context.Context` to allow
timeout/cancellation. `ValidCategories` is owned by `pkg/rawrecord` as
the single source of truth; `pkg/redact` MUST NOT re-define it
separately (alias or import only).

#### Scenario: Production wiring uses Guardian

- **GIVEN** a `Redactor` constructed with an `ollama.Guardian` backed by
  a live Ollama endpoint
- **WHEN** a batch is classified
- **THEN** the Granite Guardian model MUST be invoked via
  `Guardian.Classify`

#### Scenario: Fake classifier covers all three outcomes

- **GIVEN** a fake `Classifier` configured to return sensitive,
  not-sensitive, and error for successive calls
- **WHEN** `RedactBatch` is called with each configuration
- **THEN** the redactor MUST produce a redacted record, an unredacted
  record, and a fail-closed error respectively without contacting the
  network

## MODIFIED Requirements

None

## REMOVED Requirements

None
