# Tasks: raw-jsonl-record-schema

## 1. Package Scaffolding and Record Types

- [x] 1.1 Create `pkg/rawrecord/` directory with `doc.go` — package-level GoDoc documenting the raw JSONL contract (append-only, source of truth, record shape, on-disk layout, revision semantics)
- [x] 1.2 Define `MessageRecord` struct in `pkg/rawrecord/record.go` — eighteen version 1 keys (`schema_version`, `team_id`, `conversation_id`, `ts`, `thread_ts`, `user`, `subtype`, `text`, `deleted`, `redaction`, `edited`, `reactions`, `files`, `attachments`, `collected_at`, `collector_host`, `content_sha256`, `raw`) with JSON tags ensuring no `omitempty` (nullable fields use pointer or nullable helper to emit `null`)
- [x] 1.3 Define `RedactionInfo` struct in `pkg/rawrecord/record.go` — fields `redacted` (bool), `categories` ([]string), `classifier` (string), `classified_at` (string, RFC 3339)
- [x] 1.4 Define category and version constants in `pkg/rawrecord/record.go` — `SchemaVersion = 1`, `CategoryHR`, `CategoryLegal`, `CategoryFinancial`, `CategoryHealth`, `CategoryTermination`, `CategoryNone`, and `ValidCategories` set
- [x] 1.5 Reuse `slackapi` types for `reactions`, `files`, `attachments`, `edited` — import `pkg/slackapi` and alias or embed `slackapi.Reaction`, `slackapi.File`, `slackapi.Attachment`, `slackapi.Edited` in `MessageRecord`
- [x] 1.6 Implement custom `MarshalJSON` / `UnmarshalJSON` on `MessageRecord` if needed to guarantee uniform key emission (all 18 keys present, nil → `null`, empty slices → `[]`); verify with `json.Marshal` output
- [x] 1.7 Implement `StripRaw(raw json.RawMessage) (json.RawMessage, error)` in `pkg/rawrecord/redact.go` — when `redacted==true`, remove sensitive text fields (text, blocks[].text.text, blocks[].elements[].text, blocks[].fields[].value, attachments text/fallback/pretext/title/fields[].value, files name/title) from raw while preserving IDs; return raw unchanged when `redacted==false`

## 2. JSON Schema

- [x] 2.1 Author `pkg/rawrecord/raw-record.schema.json` — JSON Schema draft 2020-12 with `additionalProperties: false` and `required` listing all 18 keys; define every field: `schema_version` (const 1), identity fields (`team_id`/`conversation_id` pattern `^[A-Z0-9]+$`, `ts` pattern `^[0-9]+\.[0-9]+$`, `thread_ts` nullable), `redaction` object with enum-constrained `categories`, `content_sha256` pattern `^[0-9a-f]{64}$`, `collected_at` RFC 3339 format via `format: date-time`, `deleted` boolean, array fields, and `raw` (object); `redaction` sub-schema enforces `categories: []` when `redacted: false`
- [x] 2.2 Embed the schema in Go via `//go:embed` in `pkg/rawrecord/schema.go` — export `SchemaJSON []byte` and `Schema *jsonschema.Schema` (compiled at init)
- [x] 2.3 Add `Validate(record *MessageRecord) error` in `pkg/rawrecord/validate.go` — marshal record to JSON, validate against embedded schema, wrap errors with field context via `fmt.Errorf("rawrecord: validate: %w", err)`
- [x] 2.4 Add `ValidateBytes(data []byte) error` helper for validating raw JSON bytes via the embedded schema (traces to Machine-Validated Contract — ingest path for wire bytes); wrap errors with field context

## 3. Content Hashing

- [x] 3.1 Implement `ContentHash(rawMsg json.RawMessage) string` in `pkg/rawrecord/hash.go` — canonical JSON: sort object keys recursively (error on duplicate keys), preserve array order, reject non-finite numbers (NaN/Infinity), normalize via `json.Number` lexical form; SHA-256 digest as lowercase hex; wrap errors with context
- [x] 3.2 Document that `content_sha256` is computed on the collector from the pre-redaction Slack message object; the hash function itself is pure and testable

## 4. On-Disk Layout

- [x] 4.1 Define permission constants in `pkg/rawrecord/layout.go` — `FilePerm = 0o600` and `DirPerm = 0o700` per constitution VI method b
- [x] 4.2 Implement `DayBucket(ts string) (string, error)` in `pkg/rawrecord/layout.go` — parse `ts` seconds component, convert to UTC `time.Time`, return `yyyy/mm/dd` bucket (zero-padded); thread replies bucket by their own `ts`
- [x] 4.3 Implement `RecordPath(record *MessageRecord) (string, error)` in `pkg/rawrecord/layout.go` — validate `team_id` and `conversation_id` against `^[A-Z0-9]+$`, call `DayBucket` for date components, return `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl`; return named error on invalid IDs
- [x] 4.4 Implement `DedupKey(record *MessageRecord) string` in `pkg/rawrecord/layout.go` — return `conversation_id + "/" + ts + "/" + content_sha256` deterministic key

## 5. Dependencies

- [x] 5.1 Add `github.com/santhosh-tekuri/jsonschema/v6` to `go.mod` via `go get` — pure Go, no transitive dependencies; run `go mod tidy`

## 6. Tests — Round-Trip and Golden Files

- [x] 6.1 Add `pkg/rawrecord/record_test.go` — round-trip tests: construct records covering top-level message, thread reply, redacted message, tombstone (`deleted: true`), message with reactions/files/attachments/edited; marshal → unmarshal → `cmp.Diff` deep-equal; re-marshal byte-equality check
- [x] 6.2 Add `pkg/rawrecord/golden_test.go` — golden-file tests: marshal fixture records to JSON, compare byte-for-byte against `testdata/*.golden` files (one per scenario: minimal, full, thread-reply, redacted, tombstone)
- [x] 6.3 Generate golden files under `pkg/rawrecord/testdata/` and verify they contain all 18 keys with correct null/empty-array encoding

## 7. Tests — Schema Validation and Helpers

- [x] 7.1 Add `pkg/rawrecord/validate_test.go` — table-driven valid fixtures (all pass) and invalid fixtures (malformed `ts`, unsafe IDs, unknown category, non-empty categories when `redacted: false`, bad `schema_version`, bad `collected_at` format, wrong `content_sha256` length, empty `team_id`/`user`/`collector_host`, `additionalProperties` with unknown key); assert `Validate` error messages name the failing field
- [x] 7.2 Add `pkg/rawrecord/layout_test.go` — table-driven tests for `DayBucket` (UTC bucketing, edit-file-under-original-day) and `RecordPath` (happy path, edit path, unsafe-ID rejection, path never escapes `raw/`); assert permission constants are `0600`/`0700`
- [x] 7.3 Add `pkg/rawrecord/hash_test.go` — tests for `ContentHash` (same input → same hash, edited input → different hash, known SHA-256 vector) and `DedupKey` (same content → same key, edited → different `content_sha256` component)

## 8. Verification

- [x] 8.1 Run `go build ./...` — no compilation errors
- [x] 8.2 Run `go test -race -count=1 ./...` — all tests pass with no regressions
- [x] 8.3 Run `go vet ./pkg/rawrecord/...` — no vet warnings
- [x] 8.4 Verify constitution alignment: package is pure (no I/O), self-describing via schema, and testable in isolation — aligns with I (Autonomous Collaboration), II (Composability), III (Observable Quality), IV (Testability)
