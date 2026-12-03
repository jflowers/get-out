## Why

get-out v2 (epic #18) replaces the Google Drive export pipeline with a collector-to-archive flow: a collector on the laptop gathers Slack messages, redacts sensitive text, and pushes records to an archive host, where they are written once to raw JSONL and later rebuilt into SQLite. Raw JSONL is the source of truth — SQLite and every downstream consumer are rebuildable from it — so the record shape and on-disk layout must be settled before the redaction pipeline (#22), collector (#23), ingest receiver (#24), history backfill (#27), and SQLite build (#29) can be written. Issue #21 tracks this work.

Today no such schema exists. The v1 pipeline wrote rendered documents straight to Google Drive (being removed in #19), so there is no record format to inherit. This change defines that format once, as a contract every v2 component shares.

## What Changes

Define the raw JSONL record schema and its on-disk layout as Go types plus a machine-readable JSON Schema (draft 2020-12), with round-trip tests pinning the wire format.

- **Record shape**: a new `pkg/rawrecord` package defines `MessageRecord` — one JSON object per line — carrying identity fields (`team_id`, `conversation_id`, `ts`, `thread_ts`, `user`, `subtype`), the post-redaction `text`, a `redaction` block (`redacted`, `categories`, `classifier`, `classified_at`), Slack message metadata (`edited`, `reactions`, `files`, `attachments`), collector provenance (`collected_at`, `collector_host`), a `content_sha256` content hash, and the original Slack message object under `raw` with sensitive text fields removed when redacted.
- **On-disk layout**: records are filed at `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl`, one record per LF-terminated line, bucketed by the UTC day of the message's own `ts`. A pure path-derivation helper turns a record into its target path and validates IDs against a safe charset.
- **Append-only revision semantics**: edits and deletes append a new record with the same `ts` and a newer `collected_at`; existing lines are never rewritten. Readers resolve a message by taking the record with the greatest `collected_at` for its `ts` (file order breaks ties). A `deleted` boolean marks tombstone records so readers do not need Slack subtype knowledge.
- **Deduplication**: the dedup key is `(conversation_id, ts, content_sha256)`, where `content_sha256` is a SHA-256 over the pre-redaction Slack message object computed on the collector. A re-push of the same observed content writes nothing.
- **Validation**: an embedded JSON Schema is the single machine-enforced source of truth for the record contract; `Validate` checks a record against it. This adds one pure-Go dependency (`github.com/santhosh-tekuri/jsonschema/v6`) — the trade-off is documented in design.md.
- **Tests**: round-trip (marshal → unmarshal → deep-equal), golden-file (exact wire bytes), and valid/invalid fixture suites covering schema rejection and path derivation.

This change ships types, schema, validation, and pure
helpers (including `StripRaw` and path/hash utilities)
only. It performs no file I/O: collecting, pushing,
appending to files, and reading back the raw tree are
owned by #22–#25, #27, and #29, which MUST conform to
the line-encoding, torn-write, and permission invariants
defined in this contract.

## Capabilities

### New Capabilities

- `raw-record-schema`: the JSONL record contract — Go types, embedded JSON Schema, `Validate`, the uniform key set (no `omitempty`), revision semantics (append-only, latest `collected_at` wins), and the dedup key
- `raw-record-layout`: the on-disk contract — `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl` path derivation, UTC day bucketing by message `ts`, LF-terminated line encoding, and file/directory permissions

### Modified Capabilities

- None

### Removed Capabilities

- None

## Impact

- **pkg/rawrecord/** (new): `MessageRecord`,
  `RedactionInfo`, category and version constants,
  embedded `raw-record.schema.json`, `Validate`,
  `StripRaw`, `RecordPath`, `DayBucket`, and `DedupKey`
  — all pure functions with no file I/O
- **go.mod**: adds `github.com/santhosh-tekuri/jsonschema/v6` (schema validation; no transitive dependencies)
- **pkg/slackapi/** (reuse only): the record's `reactions`, `files`, `attachments`, and `edited` fields reuse the existing `slackapi` types; no changes to that package
- **No CLI, config, or filesystem changes**: no commands, flags, or settings are added; the `raw/` tree is created by the ingest receiver (#24), not by this change
- **Downstream consumers** (#22, #23, #24, #27, #29):
  they build against this contract and MUST respect its
  invariants (line encoding, atomic append, torn-write
  handling, path layout, permissions, and raw stripping)
- **Documentation**: package-level GoDoc documents the contract; README and AGENTS.md updates for v2 land in #34

## Constitution Alignment

Assessed against the Unbound Force org constitution
and the local hero constitution
(.specify/memory/constitution.md).

> **Note on local constitution VII/VIII**: The hero
> constitution still mandates Google Drive output
> (VII/VIII), written for v1. Epic #18 explicitly
> removes Google Drive integration; the v2 collector-to-
> archive flow in this proposal supersedes that mandate.
> A constitution amendment removing or revising VII/VIII
> for v2 is tracked in #34 (docs) and will land before
> v2 ships. This change's implementation does not depend
> on Google Drive and introduces no new Drive code.

### I. Autonomous Collaboration

**Assessment**: PASS

The record schema is a self-describing artifact: a JSON Schema plus Go types that any consumer can read without runtime coupling to this package. Downstream changes (#22–#29) collaborate through this contract rather than through shared code beyond the types themselves. Provenance fields (`collected_at`, `collector_host`, `classifier`, `content_sha256`) make each record independently interpretable.

### II. Composability First

**Assessment**: PASS

`pkg/rawrecord` is usable alone: pure types, pure functions, no I/O, no dependency on the collector, classifier, or ingest receiver. The JSON Schema is consumable by non-Go tooling without importing the package. The single added dependency (`santhosh-tekuri/jsonschema/v6`) is pure Go with no transitive dependencies, preserving standalone buildability.

### III. Observable Quality

**Assessment**: PASS

The record format is machine-parseable by definition (one JSON object per line) and carries full provenance: `schema_version` for evolution, `collected_at`/`collector_host` for collection context, `classifier`/`classified_at` for redaction provenance, and `content_sha256` for integrity and dedup. The JSON Schema is embedded and exported so any consumer can validate records with the same rules.

### IV. Testability

**Assessment**: PASS

Every function in the package is pure and testable in isolation with no external services: round-trip and golden tests pin the wire format, fixture suites cover schema acceptance and rejection, and path derivation and dedup keys are deterministic functions of their inputs. No test touches the network, Ollama, Slack, or the filesystem outside `t.TempDir`.
