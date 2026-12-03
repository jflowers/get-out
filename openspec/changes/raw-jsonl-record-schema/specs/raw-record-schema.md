## ADDED Requirements

### Requirement: Record Shape

Each raw JSONL record MUST be a single JSON object serialized on one line. Every record MUST carry the complete version 1 key set: `schema_version`, `team_id`, `conversation_id`, `ts`, `thread_ts`, `user`, `subtype`, `text`, `deleted`, `redaction`, `edited`, `reactions`, `files`, `attachments`, `collected_at`, `collector_host`, `content_sha256`, and `raw`. All keys MUST be present on every record — writers MUST NOT omit keys for absent values. Absent nullable values MUST serialize as JSON `null`, and absent array values MUST serialize as `[]`, never `null`.

#### Scenario: Complete record marshals with every key

- **GIVEN** a `MessageRecord` constructed for a top-level message with no reactions, files, or attachments
- **WHEN** the record is marshaled to JSON
- **THEN** the output contains all eighteen version 1 keys
- **AND** `thread_ts`, `subtype`, and `edited` serialize as `null`
- **AND** `reactions`, `files`, and `attachments` serialize as `[]`

#### Scenario: Round-trip preserves all fields

- **GIVEN** a marshaled record covering every field type (thread reply, reactions, files, attachments, edited, redacted text, non-empty raw)
- **WHEN** the JSON is unmarshaled into a `MessageRecord` and re-marshaled
- **THEN** the re-marshaled output equals the original byte-for-byte
- **AND** unmarshaling produces a value deep-equal to the original record

### Requirement: Schema Version

Every record MUST carry `schema_version` as an integer. This change defines version `1`, and `Validate` MUST accept only version `1` records; a record with any other `schema_version` value MUST be rejected. Future versions MUST bump this field and ship a new schema rather than mutating version `1` semantics.

#### Scenario: Version 1 record validates

- **GIVEN** an otherwise-valid record with `schema_version: 1`
- **WHEN** `Validate` is called on the record
- **THEN** validation succeeds

#### Scenario: Unknown version is rejected

- **GIVEN** an otherwise-valid record with `schema_version: 2`
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `schema_version` as the failing field

### Requirement: Identity Fields

`ts` MUST be a non-empty Slack timestamp string matching `^[0-9]+\.[0-9]+$` (seconds.microseconds since Unix epoch, UTC). `thread_ts` MUST be `null` for top-level messages and MUST equal the parent message's `ts` for thread replies. `team_id` and `conversation_id` MUST be non-empty strings matching `^[A-Z0-9]+$`. `user` MUST be a non-empty string. `subtype` MUST be `null` for normal messages or a non-empty string for subtype messages (for example `message_changed`, `message_deleted`).

#### Scenario: Thread reply carries the parent timestamp

- **GIVEN** a reply posted in a thread whose parent message has `ts` `1712345678.000100`
- **WHEN** the reply is recorded
- **THEN** the record's own `ts` is the reply's timestamp
- **AND** the record's `thread_ts` is `1712345678.000100`

#### Scenario: Malformed timestamp is rejected

- **GIVEN** a record whose `ts` is `1712345678` (no fractional part)
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `ts` as the failing field

#### Scenario: Unsafe conversation ID is rejected

- **GIVEN** a record whose `conversation_id` is `../../etc`
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `conversation_id` as the failing field

### Requirement: Redaction Block

`redaction` MUST be an object with four keys: `redacted` (boolean), `categories` (array), `classifier` (non-empty string, the model identifier such as `granite-guardian:8b`), and `classified_at` (RFC 3339 timestamp). Each `categories` entry MUST be one of `hr`, `legal`, `financial`, `health`, `termination`, or `none`. When `redacted` is `false`, `categories` MUST be empty. `text` MUST hold post-redaction text: when `redacted` is `true`, `text` holds the redaction placeholder produced by the redaction policy (issue #22), and `raw` MUST have its sensitive text fields removed; when `redacted` is `false`, `text` and `raw` hold the message as observed.

#### Scenario: Redacted record carries categories and a stripped raw object

- **GIVEN** a message classified as `hr`-sensitive by `granite-guardian:8b` at `2026-12-03T10:00:00Z`
- **WHEN** the record is built
- **THEN** `redaction.redacted` is `true`
- **AND** `redaction.categories` is `["hr"]`
- **AND** `redaction.classifier` is `granite-guardian:8b`
- **AND** `redaction.classified_at` is `2026-12-03T10:00:00Z`
- **AND** `raw` contains the Slack message object with its text fields removed

#### Scenario: Non-redacted record has empty categories

- **GIVEN** a record with `redaction.redacted` set to `false` and `redaction.categories` set to `["hr"]`
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `redaction.categories` as the failing field

#### Scenario: Unknown category is rejected

- **GIVEN** a record whose `redaction.categories` contains `"salary"`
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `redaction.categories` as the failing field

#### Scenario: Fail-safe redaction with no category

- **GIVEN** classification failed and the fail-safe policy redacted the message without a category
- **WHEN** the record is built
- **THEN** `redaction.redacted` is `true`
- **AND** `redaction.categories` is `["none"]`
- **AND** `Validate` accepts the record

### Requirement: Content Hash

Every record MUST carry `content_sha256`: the lowercase hexadecimal SHA-256 digest of the pre-redaction Slack message object serialized as canonical JSON (object keys sorted, no insignificant whitespace), computed on the collector before redaction is applied. Two observations of the same unchanged message MUST produce the same `content_sha256`; any change to the observed message content MUST produce a different digest.

#### Scenario: Re-observed unchanged content produces an identical hash

- **GIVEN** the same Slack message object observed on two collection runs
- **WHEN** `content_sha256` is computed for each observation
- **THEN** both digests are equal

#### Scenario: Edited content produces a different hash

- **GIVEN** a Slack message object and the same object after its text was edited
- **WHEN** `content_sha256` is computed for each version
- **THEN** the digests differ

### Requirement: Provenance Fields

Every record MUST carry `collected_at` as an RFC 3339 timestamp in UTC and `collector_host` as a non-empty string identifying the machine that collected the message.

#### Scenario: Non-RFC 3339 collection time is rejected

- **GIVEN** a record whose `collected_at` is `2026-12-03 10:00:00`
- **WHEN** `Validate` is called on the record
- **THEN** validation fails and names `collected_at` as the failing field

### Requirement: Slack Metadata Fields

`reactions`, `files`, `attachments`, and `edited` MUST reuse the existing `slackapi` types (`Reaction`, `File`, `Attachment`, `Edited`). `files` MUST carry metadata only — no file bodies or content — matching the existing `slackapi.File` shape. `edited` MUST be `null` for never-edited messages.

#### Scenario: File metadata is stored without bodies

- **GIVEN** a message with an attached file
- **WHEN** the record is built
- **THEN** the `files` array contains the file's metadata (id, name, mimetype, size, URLs)
- **AND** no file body or content appears anywhere in the record

#### Scenario: Never-edited message carries a null edited field

- **GIVEN** a message that was never edited
- **WHEN** the record is built and marshaled
- **THEN** `edited` serializes as `null`

### Requirement: Revision Semantics

The raw store is append-only: an edit or delete MUST append a new record with the same `conversation_id` and `ts` and a newer `collected_at`. Existing lines MUST never be rewritten, reordered, or removed. A delete MUST set `deleted` to `true` on the appended record so readers recognize tombstones without interpreting Slack subtypes. A message resolves to the record with the greatest `collected_at` for its `(conversation_id, ts)`; when two records share the same `collected_at`, the record appearing later in the file wins.

#### Scenario: Edit appends a new revision

- **GIVEN** a stored record for `ts` `1712345678.000100` in conversation `C06DDJ2UH2M`
- **WHEN** the message is edited and re-collected
- **THEN** a new record is appended with the same `conversation_id` and `ts`
- **AND** the new record's `collected_at` is greater than the existing record's
- **AND** the existing line is unchanged

#### Scenario: Delete appends a tombstone

- **GIVEN** a stored record for `ts` `1712345678.000100`
- **WHEN** the message is deleted and the deletion is collected
- **THEN** a new record is appended with `deleted: true` and the same `ts`
- **AND** no existing line is modified

#### Scenario: Latest collected_at wins

- **GIVEN** two stored records for the same `(conversation_id, ts)` with `collected_at` values `10:00Z` and `11:00Z`
- **WHEN** a reader resolves the message
- **THEN** the record with `collected_at` `11:00Z` is the message's current state

### Requirement: Deduplication Key

The deduplication key for a record MUST be the triple `(conversation_id, ts, content_sha256)`. The package MUST expose the key as a deterministic function of the record. A re-observed, unchanged message yields the same key as its stored record, so a re-push of the same content writes nothing; an edited message yields a different key and appends a new revision.

#### Scenario: Re-push of the same content yields the same key

- **GIVEN** a stored record and a re-observation of the same unchanged message
- **WHEN** the deduplication key is computed for both
- **THEN** the keys are equal

#### Scenario: Edited message yields a different key

- **GIVEN** a stored record and a re-observation after the message text changed
- **WHEN** the deduplication key is computed for both
- **THEN** the keys differ in their `content_sha256` component

### Requirement: Machine-Validated Contract

The record contract MUST be defined once as a JSON Schema (draft 2020-12) embedded in the package and exported for external consumers. `Validate` MUST check a record by validating its marshaled form against the embedded schema, so the Go types and the JSON Schema cannot drift. The wire format MUST be pinned by tests: round-trip tests (marshal, unmarshal, deep-equal) and golden-file tests (exact serialized bytes).

#### Scenario: Valid record passes validation

- **GIVEN** a fixture record covering the full field set
- **WHEN** `Validate` is called
- **THEN** validation succeeds

#### Scenario: Invalid record fails with field context

- **GIVEN** a fixture record with a `categories` entry outside the enum
- **WHEN** `Validate` is called
- **THEN** validation fails
- **AND** the error message identifies the failing field

#### Scenario: Wire format is pinned by golden files

- **GIVEN** fixture records covering top-level messages, thread replies, redacted messages, and tombstones
- **WHEN** each record is marshaled
- **THEN** the output matches the corresponding golden file byte-for-byte

### Requirement: Redacted Raw Field Stripping

When `redaction.redacted` is `true`, `raw` MUST have
its sensitive text fields removed while preserving
structure and IDs.

Stripped fields MUST include at minimum `text`,
`blocks[].text.text`, `blocks[].elements[].text`,
`blocks[].fields[].value`, `attachments[].text`,
`attachments[].fallback`, `attachments[].pretext`,
`attachments[].title`, `attachments[].fields[].value`,
`files[].name`, and `files[].title`. Writers MUST strip
any additional text-bearing field that contains user
content; when in doubt, strip the field rather than
preserve it.

#### Scenario: Redacted raw retains structure without text

- **GIVEN** a message with `text`, `blocks`, and file
  metadata that was redacted
- **WHEN** the record is built
- **THEN** `raw.text` is absent or empty
- **AND** `raw` still contains `ts`, `user`, `type`,
  and file IDs

## MODIFIED Requirements

None

## REMOVED Requirements

None
