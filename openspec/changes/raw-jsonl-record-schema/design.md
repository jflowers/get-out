## Context

get-out v1 exports Slack conversations to Google Drive
as rendered documents. Epic #18 replaces that pipeline
with a collector-to-archive flow:

```
collector (Chrome/CDP + Granite Guardian)
  -> POST over SSH tunnel -> ingest -> raw/*.jsonl
  -> build -> slack.db (FTS5, rebuildable)
```

Raw JSONL is the source of truth; SQLite is a
rebuildable cache. The record shape must be settled
before redaction (#22), collector (#23), ingest (#24),
backfill (#27), and SQLite build (#29) can be written.
No prior schema exists to inherit.

## Goals / Non-Goals

### Goals

- Define one JSON object per line whose shape is the
  contract for every v2 component
- Capture identity, redaction, provenance, content hash,
  and path layout as pure types and helpers
- Make validation machine-enforceable via an embedded
  JSON Schema (draft 2020-12)
- Keep the package I/O-free and reusable by non-Go
  consumers via the schema

### Non-Goals

- Collecting, redacting, pushing, appending to files,
  or reading records (owned by #22–#25, #27, #29)
- Defining the redaction policy or classifier
  thresholds (owned by #22)
- Defining the SQLite schema or export format (owned
  by #28–#29)
- CLI, config, or Drive changes

## Decisions

### 1. New package `pkg/rawrecord`

Isolate the contract in one importable package. Reuse
existing `pkg/slackapi` types for `reactions`, `files`,
`attachments`, and `edited` so Slack shapes are not
duplicated.

### 2. Eighteen-key uniform record

Every record carries all version 1 keys; absent
nullable values serialize as `null`, absent arrays as
`[]`. This avoids `omitempty` drift and makes every
line self-describing for log-style consumers.

Added `deleted` boolean for tombstones so readers do
not need Slack subtype knowledge.

### 3. Redacted `raw` fields

When `redacted == true`, `raw` retains the Slack
message object but with sensitive text fields removed:

- `text`, `blocks[].text.text`,
  `blocks[].elements[].text`, `blocks[].fields[].value`,
  `attachments[].text`, `attachments[].fallback`,
  `attachments[].pretext`, `attachments[].title`,
  `attachments[].fields[].value`, `files[].name`,
  `files[].title`, plus any additional text-bearing
  field (conservative: strip when in doubt)

Structure and IDs remain; only human-readable text is
stripped. The stripped set is enumerated here so
implementers cannot silently leave PII in `raw`.

### 4. Category enum

`hr`, `legal`, `financial`, `health`, `termination`,
`none` (fail-safe with no category). Secrets and
credentials are covered by the redaction policy in #22;
if a secrets category is needed it will be added there
without breaking this schema's `none` fail-safe.

### 5. Embedded JSON Schema (draft 2020-12)

One `raw-record.schema.json` is the single source of
truth. Go types and schema are tested together via
round-trip and golden files so they cannot drift.
Exported as `SchemaJSON` for non-Go consumers.

### 6. Dependency: `santhosh-tekuri/jsonschema/v6`

Pure Go, no transitive dependencies. Chosen over
hand-rolled validation because the schema is the
contract and must be enforceable outside Go. Alternative
(stdlib only) would duplicate schema logic in code.

### 7. Canonical JSON for `content_sha256`

Sort object keys recursively (reject duplicate keys),
preserve array order, normalize numbers via
`json.Number` lexical form (1, 1.0, 1e0 remain distinct
 — callers MUST use consistent numeric encoding), reject
non-finite numbers (NaN, Infinity) as invalid input, and
hash the UTF-8 bytes. This yields deterministic digests.

### 8. Path layout and permissions

`raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl`
bucketed by UTC day of `ts`. IDs validated against
`^[A-Z0-9]+$` so no path escapes `raw/`. File `0600`,
directory `0700` per constitution VI method b.

### 9. Append-only revisions and dedup

Edits/deletes append a new line with same `ts` and
newer `collected_at`; latest `collected_at` wins
(file order breaks ties). Dedup key is
`(conversation_id, ts, content_sha256)` where the hash
is over pre-redaction canonical JSON.

### 10. Torn-write handling

Writers MUST use `O_APPEND` single-`write()` for
append-only day files; `write-to-temp + rename` is only
valid for bulk file replacement, notappend. Readers must
skip a final line that does not parse as JSON or fails
`Validate`, and MUST validate every line before
ingestion. This keeps the source-of-truth file valid
after power loss.

## Risks / Trade-offs

- **Schema as source of truth**: adds one dependency
  but avoids code/schema drift; mitigated by pure-Go
  choice with no transitive deps.
- **Canonical JSON complexity**: number normalization
  edge cases are covered by fixture tests.
- **Constitution amendment deferred**: VII/VIII still
  mandate Drive output until #34 amends them; proposal
  records the supersession explicitly.
