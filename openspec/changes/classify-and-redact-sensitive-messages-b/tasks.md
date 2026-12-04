# Tasks: classify-and-redact-sensitive-messages-b

## 1. Package Scaffolding and Classifier Contract

- [x] 1.1 Create `pkg/redact/doc.go` — package GoDoc documenting the
  redaction contract: wraps Granite Guardian (hr, legal, financial,
  health, termination), replaces flagged text with `[REDACTED:
  <category>]`, strips `raw` via `rawrecord.StripRaw`, sets the
  `redaction` block from #21, fails closed on classification error, and
  classifies in batches for the 15-minute cycle
- [x] 1.2 Define `Classifier` interface and result types in
  `pkg/redact/redact.go` — `Classifier` with `Classify(ctx
  context.Context, texts []string) ([]ClassifyResult, error)`,
  `ClassifyResult` with `Sensitive bool`, `Categories []string`,
  `Classifier string`, and alias `ValidCategories` from `pkg/rawrecord`
  only (never re-define or alias from `ollama`) so callers use one source
- [x] 1.3 Implement `Redactor` struct and constructor in
  `pkg/redact/redact.go` — `Redactor` holding a `Classifier` and model
  identifier, `NewRedactor(classifier Classifier, opts ...Option)` with
  `WithModel`/`WithClock` functional options for deterministic
  `classified_at` in tests, wire to `rawrecord` types only

## 2. Redaction Logic

- [x] 2.1 Implement `RedactBatch` batch classification in
  `pkg/redact/redact.go` — extract `text` from every input
  `*rawrecord.MessageRecord` (handle nil text as empty, per-message
  truncate to 64 KiB before Classify), chunk texts into ≤100 per
  `Classifier.Classify` call with 30s overall wall-clock from first chunk
  (internal constant with override), propagate caller `ctx` to each
  `Classify`, validate cardinality (`len(results)!=len(texts)` or any nil
  result/entry → fail-closed), nil `*MessageRecord` → fail-closed; empty
  input returns empty slice with no classifier call; wrap classifier
  errors with `fmt.Errorf("redact: classify: %w", err)` and ensure error
  strings never contain plaintext
- [x] 2.2 Implement placeholder formatting in `pkg/redact/redact.go` —
  when `Sensitive` is true format `Text` as `[REDACTED: <first-category>]`
  (first element of `Categories`), preserve `ts`, `thread_ts`, `user`,
  `team_id`, `conversation_id`, `reactions`, and other non-text metadata
  so thread structure survives
- [x] 2.3 Wire `rawrecord.StripRaw` and redaction metadata in
  `pkg/redact/redact.go` — when redacted, compute `ContentSHA256` via
  `rawrecord.ContentHash` on pre-redaction canonical JSON *before*
  `StripRaw` (redactor owns hash, collector trusts), then replace `Raw`
  with `StripRaw(Raw)` and populate `Redaction` with `Redacted: true`,
  `Categories` from classifier, `Classifier` as model identifier,
  `ClassifiedAt` as RFC 3339 UTC via injected clock; when not redacted,
  keep `Text`/`Raw` unchanged and set `Redacted: false`, `Categories: []`,
  same `Classifier`/`ClassifiedAt`; ensure context propagation and
  hash-before-strip ordering per MR-FR-001/004
- [x] 2.4 Implement fail-closed and unknown-category handling in
  `pkg/redact/redact.go` — if `Classify` returns an error, timeout,
  context cancel, cardinality mismatch, nil entry, unknown category
  outside `ValidCategories`, or `StripRaw`/`Validate` failure, return
  `(nil, error)` with wrapped sentinel (`ErrInvalidCategory` for
  permanent) and no records; do not partially redact a batch and discard
  partial chunk results atomically; normalize `Categories` to `["none"]`
  when classifier fail-safe returns empty on sensitive; error taxonomy:
  retryable vs permanent for collector dead-lettering, and never emit
  plaintext in errors/logs
- [x] 2.5 Add production adapter in `pkg/redact/guardian.go` —
  `GuardianClassifier` wrapping `*ollama.Guardian`, adapting
  `Guardian.Classify` (`[]string` → `[]SensitivityResult`) to
  `Classifier.Classify` (`[]string` → `[]ClassifyResult`) by translating
  `Sensitive`/`Category` shape; handle single-category `Guardian` result
  by wrapping in `[]string{category}`

## 3. Tests — Fake Classifier and Contract Coverage

- [x] 3.1 Create `pkg/redact/fake_test.go` — `fakeClassifier`
  implementing `Classifier` with configurable per-call behavior: return
  sensitive results, not-sensitive results, or an error; record the texts
  it was called with and call count for batch assertions; no network,
  deterministic
- [x] 3.2 Add `pkg/redact/redact_test.go` — table-driven tests via the
  fake covering: (a) redact — sensitive `hr`/`financial` input produces
  `[REDACTED: <cat>]` and `redacted:true` with stripped `raw`, (b) pass —
  not-sensitive input keeps original text and `raw` unchanged with
  `redacted:false`, (c) error fail-closed — classifier error returns nil
  records and an error, and a batch with mixed sensitive/clean produces
  both kinds in one call with correct index mapping, thread fields
  preserved, empty text/batch handled, and `classified_at` is valid RFC
  3339 via injected clock
- [x] 3.3 Add serialization-guarantee test in
  `pkg/redact/redact_test.go` — construct a message with known plaintext,
  classify it sensitive via the fake, redact, marshal the output
  `*rawrecord.MessageRecord` to JSON, and assert the original plaintext
  substring appears nowhere in the JSON bytes (covers `text` and every
  stripped `raw` field); repeat for a batch with two distinct sensitive
  texts asserting each is absent from its own serialized record
- [x] 3.4 Add batch and edge tests in `pkg/redact/redact_test.go` —
  verify a batch of N messages chunked correctly (e.g., 150→2 calls,
  200→2-3 calls) with context propagation and 30s deadline, empty batch
  zero calls, cardinality mismatch and nil `*MessageRecord` fail-closed
  with correct sentinel, per-message 64 KiB truncation, unknown category
  fail-closed, chunk atomicity (one chunk failure discards all), and a
  message with `blocks`/`attachments`/`files` has all contract-minimum raw
  fields stripped after redaction per `rawrecord.StripRaw`

## 4. Verification

- [x] 4.1 Run `go build ./...` — no compilation errors; run `go vet
  ./pkg/redact/...` — no vet warnings
- [x] 4.2 Run `go test -race -count=1 ./...` — all tests pass with no
  regressions, including the three-way fake coverage (redact, pass, error)
  and the no-plaintext-serialization assertion
- [x] 4.3 Verify constitution alignment: `pkg/redact` is pure
  transformation behind an injected `Classifier` (no I/O), records are
  self-describing via `rawrecord` contract and `redaction` provenance, and
  every branch is testable via the fake with no Ollama/Slack/filesystem
  dependency — aligns with I (Autonomous Collaboration), II
  (Composability), III (Observable Quality), IV (Testability)
