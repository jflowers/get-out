// Package rawrecord defines the raw JSONL record contract shared by
// every component of the get-out v2 collector-to-archive pipeline:
// a collector gathers Slack messages, redacts sensitive text, and
// pushes records to an archive host, where an ingest receiver
// appends them to raw JSONL files from which SQLite is later
// rebuilt.
//
// The raw JSONL tree is the source of truth. SQLite and every
// downstream consumer are rebuildable from it, so the record shape
// and on-disk layout are settled here, once, as a contract the
// redaction pipeline, collector, ingest receiver, history backfill,
// and SQLite build all conform to.
//
// The package is pure: Go types, an embedded JSON Schema, and pure
// helper functions, with no file I/O. Collecting, redacting,
// pushing, appending to day files, and reading the raw tree are
// owned by the downstream components, which MUST honor the
// invariants documented here — line encoding, atomic append,
// torn-write handling, path layout, permissions, and raw stripping.
//
// # Record shape
//
// A record is a single JSON object serialized on one line, defined
// in Go as MessageRecord. Every record carries the complete version
// 1 key set: schema_version, team_id, conversation_id, ts,
// thread_ts, user, subtype, text, deleted, redaction, edited,
// reactions, files, attachments, collected_at, collector_host,
// content_sha256, and raw. All keys MUST be present on every
// record; writers MUST NOT omit keys for absent values. Absent
// nullable values serialize as JSON null and absent arrays
// serialize as [], never null, so every line is self-describing
// for log-style consumers.
//
// The contract is machine-enforced by an embedded JSON Schema
// (draft 2020-12), exported as SchemaJSON for non-Go consumers,
// pinning the per-field constraints: identity patterns, the
// category enum, timestamp formats, and the content hash shape.
// Validate checks a record by validating its marshaled form
// against that schema, so the Go types and the schema cannot
// drift. Every record MUST carry schema_version 1; Validate
// accepts only version 1 records, and future versions MUST bump
// the field and ship a new schema rather than mutating version 1
// semantics.
//
// content_sha256 is the lowercase hexadecimal SHA-256 digest of
// the pre-redaction Slack message object serialized as canonical
// JSON — object keys sorted recursively, no insignificant
// whitespace — computed on the collector before redaction is
// applied. Two observations of the same unchanged message produce
// the same digest; any change to the observed content produces a
// different one.
//
// # On-disk layout
//
// Records are filed, relative to the archive root, at
//
//	raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl
//
// The yyyy, mm, and dd components are zero-padded and derive from
// the UTC calendar day of the record's own ts, not from
// collected_at: an edit of an old message files under the original
// day, and a thread reply files under the day of the reply's own
// ts. Day bucketing MUST NOT depend on the local timezone of any
// machine. RecordPath derives the full path, validating team_id
// and conversation_id against ^[A-Z0-9]+$ so that no record can
// produce a path outside the raw/ tree; DayBucket derives the
// yyyy/mm/dd component alone.
//
// Day files are UTF-8 newline-delimited JSON: one record object
// per line, each line (including the final one) terminated by a
// single \n. Records MUST NOT be pretty-printed, and a file MUST
// NOT contain a byte-order mark or blank lines. Writers create
// day files with mode 0600 and directories with mode 0700; the
// package exports these as FilePerm and DirPerm.
//
// # Revision semantics
//
// The raw store is append-only. An edit or delete MUST append a
// new record with the same conversation_id and ts and a newer
// collected_at; existing lines MUST never be rewritten, reordered,
// or removed. A delete sets deleted to true, marking a tombstone
// so readers do not need Slack subtype knowledge. A message
// resolves to the record with the greatest collected_at for its
// (conversation_id, ts); when two records share the same
// collected_at, the record appearing later in the file wins.
//
// The deduplication key is (conversation_id, ts, content_sha256),
// exposed as DedupKey. A re-observed, unchanged message yields
// the same key as its stored record, so a re-push of the same
// content writes nothing; an edited message yields a different
// key and appends a new revision.
//
// # Torn writes
//
// Writers MUST append via a single write with O_APPEND;
// write-to-temp-and-rename replaces the file and is not valid for
// append-only day files. Readers MUST skip a final line that does
// not parse as JSON or fails Validate, treating it as a torn write
// from power loss, and MUST validate every line before ingestion.
// This keeps the source-of-truth files valid after power loss.
//
// # Redaction
//
// The text field holds post-redaction text. When
// redaction.redacted is true, raw retains the Slack message object
// with its sensitive text fields removed — structure and IDs are
// preserved — and text holds the redaction placeholder produced by
// the redaction policy; StripRaw implements the stripping. When
// redaction.redacted is false, categories MUST be empty and text
// and raw hold the message as observed. Each categories entry MUST
// be one of hr, legal, financial, health, termination, or none; a
// fail-safe redaction with no category records "none".
//
// The authoritative requirements live in the raw-record-schema and
// raw-record-layout capability specs (OpenSpec change
// raw-jsonl-record-schema, issue #21).
package rawrecord
