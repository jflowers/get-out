## ADDED Requirements

### Requirement: On-Disk Path Layout

Raw records MUST be filed at `raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl` relative to the archive root, where `yyyy`, `mm`, and `dd` are zero-padded (4, 2, and 2 digits) and derive from the UTC day of the record's own `ts`. The package MUST expose path derivation as a pure function from a record to its target file path, and the derivation MUST independently validate `team_id` and `conversation_id` against `^[A-Z0-9]+$` so that no record can produce a path outside the `raw/` tree.

#### Scenario: Record files under its own UTC day

- **GIVEN** a record with `ts` `1712345678.000100` (2026-04-05 in UTC) in team `T06DDJ2UH2M`, conversation `C06ABC123`
- **WHEN** the record's path is derived
- **THEN** the path is `raw/T06DDJ2UH2M/C06ABC123/2026/04/05.jsonl`

#### Scenario: Edit of an old message files under the original day

- **GIVEN** a message from 2026-04-05 that was edited on 2026-12-03
- **WHEN** the edit record's path is derived
- **THEN** the path ends in `2026/04/05.jsonl`, because bucketing uses the message's `ts`, not `collected_at`

#### Scenario: Path derivation rejects unsafe IDs

- **GIVEN** a record whose `conversation_id` contains `/` or `..`
- **WHEN** the record's path is derived
- **THEN** derivation returns an error naming the invalid ID
- **AND** no path is produced

### Requirement: Day Bucketing

The day bucket MUST be the UTC calendar day of a message's `ts`, computed from the integer seconds component of the `ts` string. Day bucketing MUST NOT depend on the local timezone of any machine. Thread replies MUST be filed under the day of the reply's own `ts`, not the parent's.

#### Scenario: Late-evening message in a non-UTC timezone buckets by UTC

- **GIVEN** a message with `ts` corresponding to `2026-04-05T23:30:00Z`
- **AND** a collector running in a timezone where that moment is already 2026-04-06
- **WHEN** the day bucket is computed
- **THEN** the bucket is `2026/04/05`

#### Scenario: Thread reply files under its own day

- **GIVEN** a thread whose parent message was posted on 2026-04-05 and a reply posted on 2026-04-07
- **WHEN** both records' paths are derived
- **THEN** the parent record files under `2026/04/05.jsonl`
- **AND** the reply record files under `2026/04/07.jsonl`

### Requirement: Line Encoding

Each day file MUST be UTF-8 newline-delimited JSON: one record object per line, each line terminated by a single `\n` including the final line. Records MUST NOT be pretty-printed, and the file MUST NOT contain a byte-order mark or blank lines.

#### Scenario: Multi-record file is newline-delimited JSON

- **GIVEN** three records appended to one day file
- **WHEN** the file is read
- **THEN** it contains exactly three lines, each parsing as one record object
- **AND** the final line ends with `\n`

#### Scenario: Single-record file is terminated

- **GIVEN** one record appended to a new day file
- **WHEN** the file is read
- **THEN** the file's final byte is `\n`, so a later append starts on a fresh line

### Requirement: Filesystem Permissions

The layout contract MUST expose the permissions that writers use: day files MUST be created with mode `0600` and directories with mode `0700`, following the constitution's approved pattern for plain-text data on user-owned local storage (constitution VI, method b). The package MUST export these values as constants so the ingest receiver (issue #24) applies them without redefining them.

#### Scenario: Permission constants are available to writers

- **GIVEN** the `rawrecord` package
- **WHEN** a writer imports it
- **THEN** the file permission constant is `0600`
- **AND** the directory permission constant is `0700`

#### Scenario: Raw data is owner-only

- **GIVEN** a day file written under the layout contract
- **WHEN** its mode is inspected
- **THEN** only the owning user can read and write it

### Requirement: Torn-Write Handling

Writers MUST append via a single `write()` with
`O_APPEND` (atomic on local filesystems; `write-to-temp
+ rename` is not valid for append-only files as it
replaces the file and loses concurrent appends).
Readers MUST skip a final line that does not parse as
JSON or fails `Validate`, treating it as a torn write
from power loss, and MUST validate every line with
`Validate` before ingestion.

#### Scenario: Reader skips torn final line

- **GIVEN** a day file whose final line is truncated
  JSON from a torn append
- **WHEN** the file is read
- **THEN** all complete prior lines are returned
- **AND** the truncated line is ignored without error

## MODIFIED Requirements

None

## REMOVED Requirements

None
