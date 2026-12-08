// Package redact implements the redaction stage of the get-out v2
// collector-to-archive pipeline: it classifies a batch of collected
// Slack messages for sensitivity with the Granite Guardian model and
// rewrites the flagged records before they are pushed to the archive,
// so sensitive text never leaves the collector (epic #18 design
// decision M1). Collecting, pushing, retrying, and dead-lettering are
// owned by the collector (issue #23); the ingest receiver (issue #24)
// trusts the collector's redaction and performs no re-classification.
//
// The stage is a thin wrapper over two existing contracts. The
// Classifier interface adapts the batch classifier in pkg/ollama —
// Granite Guardian, whose sensitivity categories are hr, legal,
// financial, health, and termination, plus none for clean messages.
// The record shape is owned by pkg/rawrecord (OpenSpec change
// raw-jsonl-record-schema, issue #21): MessageRecord, its
// RedactionInfo block, StripRaw, and ContentHash.
//
// The package is pure transformation of in-memory records behind an
// injected Classifier: no storage, no file I/O, and no direct
// network — the only I/O is whatever the injected Classifier itself
// performs. Every behavior is testable with a fake Classifier,
// without contacting Ollama, Slack, or the filesystem.
//
// # Classifier
//
// Classifier is the seam between redaction and classification:
//
//	Classify(ctx context.Context, texts []string) ([]ClassifyResult, error)
//
// Production code wraps *ollama.Guardian in the GuardianClassifier
// adapter; tests inject a fake that returns redact, pass, or error
// outcomes without touching the network. ValidCategories — the
// accepted category set hr, legal, financial, health, termination,
// and none — is owned by pkg/rawrecord as the single source of
// truth; this package aliases it and MUST NOT re-define it, so the
// redaction policy and the record contract cannot drift apart.
//
// # Batch classification
//
// RedactBatch classifies one push cycle's candidates in a single
// logical pass: it extracts the text of every input
// *rawrecord.MessageRecord, sends the texts through the classifier,
// and maps each result back to its record by positional index. The
// caller owns the batch — typically one 15-minute collection cycle's
// messages — so the collector can push or discard the whole batch
// atomically.
//
// Batching keeps the cycle cheap on inexpensive hardware: texts are
// chunked into at most 100 messages per Classify call (an internal
// constant with an optional override for tests), and overall
// classification MUST complete within 10 minutes of wall clock
// measured from the first chunk start, or the batch fails closed.
// Chunking is internal and atomic — if any chunk fails or the
// deadline is exceeded, the entire batch fails with no records and
// partial chunk results are discarded. An empty batch is a no-op: it
// returns an empty slice and never invokes the classifier.
// RedactBatch MUST propagate the caller's context.Context to every
// Classify call so cancellation and deadlines are honored.
//
// # Redaction policy
//
// A message the classifier flags as sensitive has its Text replaced
// with the placeholder [REDACTED: <category>], where <category> is
// the first returned category; when several categories are returned,
// the first names the placeholder and all of them are recorded in
// the redaction block, so nothing is lost. Its Raw is stripped of
// every sensitive text field via rawrecord.StripRaw — the top-level
// text, block text, attachment text/fallback/pretext/title and
// field values, and file name/title — while IDs, timestamps, and
// structure survive. Thread structure is preserved: ts, thread_ts,
// user, team_id, conversation_id, reactions, and other non-text
// metadata are never rewritten, so the conversation stays
// navigable. A message the classifier passes as clean keeps its
// Text and Raw unchanged.
//
// ContentSHA256 is computed by the redactor over the pre-redaction
// message object via rawrecord.ContentHash, before any placeholder
// or stripping rewrites the record: redaction changes what a record
// reveals, not which message it is, so deduplication stays stable.
// The collector trusts this value and MUST NOT recompute it after
// redaction.
//
// # Redaction metadata
//
// Every output record — redacted or not — carries the redaction
// block defined by pkg/rawrecord (issue #21): RedactionInfo with
// Redacted, Categories, Classifier (the model identifier, for
// example granite3-guardian:8b), and ClassifiedAt (an RFC 3339 UTC
// timestamp). For a redacted message, Redacted is true and
// Categories holds the classifier's categories; when the
// classifier's fail-safe flags a message sensitive without naming a
// category, Categories is ["none"]. For an unredacted message,
// Redacted is false and Categories is empty, carrying the same
// Classifier and ClassifiedAt values so provenance is uniform:
// readers can distinguish redacted, unredacted, and fail-safe
// records without inspecting text.
//
// # Fail-closed behavior
//
// RedactBatch fails closed on any of the following, returning
// (nil, error) and no records: Classify returns an error, Ollama is
// unreachable or times out, the context is cancelled or its
// deadline exceeded, the 30-second wall clock is exceeded, the
// classifier returns a result count that differs from its input
// count or any nil result, an input record is nil, a category falls
// outside ValidCategories, rawrecord.ContentHash cannot canonicalize
// a Raw, rawrecord.StripRaw cannot strip a Raw, or an output record
// fails rawrecord.Validate — the validate gate runs after every
// rewrite, on redacted and clean records alike. No record from a
// failed batch is pushed; the collector, which owns retry, retains
// the batch and retries on the next run, so a classifier outage
// cannot leak plaintext. A classifier result that marks a message
// sensitive because of the classifier's own err-on-caution fallback
// is not an error — the call succeeded, and the redactor produces a
// redacted record.
//
// Errors are wrapped so errors.Is and errors.As can distinguish
// retryable failures (transport, timeout, context, cardinality —
// they carry no sentinel) from permanent ones: an unknown category,
// a Raw that ContentHash cannot canonicalize, a Raw that StripRaw
// cannot strip, and an output record that Validate rejects all wrap
// the ErrInvalidCategory sentinel, letting the collector dead-letter
// poison batches after repeated retries.
//
// Error sanitization: error strings and logs MUST NOT contain
// original message text, raw JSON, or file content — only batch
// sizes, indices, error types, and classifier identifiers may
// appear. Text that must not leave the collector must not leak
// through its diagnostics either.
//
// The authoritative requirements live in the message-redaction
// capability spec (OpenSpec change
// classify-and-redact-sensitive-messages-b, issue #22); the record
// contract it builds on is raw-jsonl-record-schema (issue #21).
package redact
