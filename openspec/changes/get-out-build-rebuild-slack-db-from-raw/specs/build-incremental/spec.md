<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability
  `build-incremental`): FR-001 through FR-007.
  Reserved for future changes of this capability:
  FR-008 and above.
  Sibling capabilities in this change:
  `build-full-rebuild` (delta at
  specs/build-full-rebuild/, FR-001 through FR-010)
  and `build-trigger` (delta at
  specs/build-trigger/, FR-001 through FR-006).
  Requirement-id map: FR-001 Incremental
  Build Mode; FR-002 Build-State Sidecar;
  FR-003 Change Detection via Fingerprints;
  FR-004 Incremental Apply and Transaction
  Semantics; FR-005 Incremental-Full
  Equivalence Acceptance; FR-006 Sidecar
  Corruption and Recovery; FR-007 No Swap
  for Incremental.
-->

## ADDED Requirements

### Requirement: Incremental Build Mode

build-incremental-FR-001

`get-out build --incremental` MUST perform an
incremental build. When a live database and its
build-state sidecar exist, the build MUST reprocess
only the day files whose content changed since the
last successful build (full or incremental) and
apply their records into the live database. When no
prior database or sidecar exists, incremental mode
MUST fall back to a full rebuild (temp-DB build and
atomic swap) and exit 0.

#### Scenario: Incremental processes only changed files

- **GIVEN** a `raw/` tree with 10 day files already
  built, and a build-state sidecar recording their
  fingerprints, and 2 day files subsequently appended
  with new records
- **WHEN** `get-out build --incremental` runs
- **THEN** only the 2 changed day files MUST be
  re-read and applied
- **AND** the resulting database MUST contain the new
  records

#### Scenario: Incremental without prior state falls
back to full

- **GIVEN** no existing `slack.db` or
  `slack.db.build.json` at the target path
- **WHEN** `get-out build --incremental` runs
- **THEN** the build MUST perform a full rebuild
  (temp-DB and swap) and exit 0

### Requirement: Build-State Sidecar

build-incremental-FR-002

Every successful build — full or incremental — MUST
write a build-state sidecar file at
`<db>.build.json` (e.g., `slack.db.build.json`
beside `slack.db`). The sidecar MUST be JSON with:

- `version` (integer, currently `1`)
- `last_build_at` (RFC 3339 UTC timestamp of the
  build completion)
- `mode` (`"full"` or `"incremental"`)
- `files` (map from day-file path relative to the
  raw root to a fingerprint object `{mtime, size,
  hash}` — `mtime` as nanoseconds since epoch, `size`
  as bytes, `hash` as hex-encoded SHA-256 of the file
  content)

The sidecar MUST be written atomically with full
durability: write the temporary file, fsync it,
rename it onto the sidecar path, then fsync the
parent directory so the rename survives a crash —
matching the swap discipline in `build-full-rebuild`
FR-004; both the
temporary file and the final sidecar MUST be created
with mode `0600`. It MUST contain an entry for every day file
successfully processed in the build.

#### Scenario: Sidecar is written atomically

- **GIVEN** a build in progress
- **WHEN** the build completes successfully
- **THEN** `<db>.build.json` MUST contain a valid
  JSON object with `version`, `last_build_at`,
  `mode`, and `files` covering every processed day
  file
- **AND** at no point MUST a reader observe a
  half-written sidecar

### Requirement: Change Detection via Fingerprints

build-incremental-FR-003

An incremental build MUST determine the changed file
set by comparing the current `raw/` tree against the
sidecar's fingerprint map:

1. A day file whose path is absent from the sidecar
   is new and MUST be treated as changed.
2. A day file whose `mtime` or `size` differs from
   the sidecar's recorded `mtime`/`size` is a
   candidate; the build MUST hash the file content
   and compare the hash to the sidecar's `hash` — if
   the hash matches, the file is unchanged (mtime
   jitter), otherwise it is changed.
3. A day file whose `mtime`, `size`, and `hash` all
   match is unchanged and MUST be skipped.
4. A day file present in the sidecar but absent from
   the current walk was deleted or moved; the build
   MUST NOT delete messages from the database for
   deleted files — the database retains them (raw
   records are additive; a missing file does not
   imply message deletion; deletions are represented
   by tombstone records with `deleted: true`).

The fingerprint comparison MUST NOT require reading
file content for unchanged files beyond `stat(2)`.

#### Scenario: mtime jitter does not cause reprocessing

- **GIVEN** a day file whose `mtime` changed due to
  a `touch` or filesystem quirk but whose content
  is identical and whose sidecar hash matches
- **WHEN** an incremental build runs
- **THEN** the file MUST be classified as unchanged
  and MUST NOT be re-read

#### Scenario: New file is detected as changed

- **GIVEN** a day file `raw/T01/C03/2026/12/06.jsonl`
  that was not present in the last build and has no
  sidecar entry
- **WHEN** an incremental build runs
- **THEN** the file MUST be classified as changed and
  its records MUST be applied

#### Scenario: Deleted file does not remove messages

- **GIVEN** a prior build that included
  `raw/T01/C01/2026/12/01.jsonl`, and that file is
  subsequently removed from the filesystem
- **WHEN** an incremental build runs
- **THEN** messages previously stored from that file
  MUST remain in the database

### Requirement: Incremental Apply and Transaction

build-incremental-FR-004

An incremental build MUST open the live database
writable with `Store.Open`, apply the changed day
files' records through the store's transactional
batch API, and close with WAL checkpoint. Each
changed file's records MUST be applied within the
batch transaction semantics of `PutMessages` (and
conversations/users when sidecars changed): the
revision-resolving upsert rule (greatest
`collected_at` wins, file order breaks ties on
equal `collected_at`) MUST be preserved, so
re-applying an unchanged record does not regress
stored state. A failure applying one changed file's
batch MUST abort that file's batch and surface an
error but MUST NOT corrupt previously applied files'
data — the database MUST remain queryable and its
WAL checkpointed on error paths. The sidecar MUST
be updated only after all changed files are
successfully applied; if any file fails, the sidecar
MUST retain its pre-build state. After a partial
failure the database MUST remain queryable and
internally consistent: each changed file's batch is
applied transactionally, so successfully applied
files' data is committed while the failed file's
batch is fully rolled back, and a reader observing
the intermediate state sees a consistent database
containing exactly the pre-build state plus the
successfully applied files. Because the sidecar
retains its pre-build fingerprints, the next build
MUST reprocess every day file whose fingerprint
differs from that pre-build map — the
already-committed files from the failed pass
included, not only the failed one; re-application
is idempotent under the revision-resolving upsert
rule, so no stored state regresses. A build that
ends with any failed file MUST emit a per-file
summary to stderr naming each changed file with
its outcome — committed, failed (with the error
category), or not attempted — so the
committed-versus-failed split is visible to
operators.

#### Scenario: Re-applying does not regress state

- **GIVEN** a message `(C01, ts=123.000100)` stored
  with `collected_at` `2026-12-05T00:00:00Z` and a
  day file re-emitting the same message with an
  older `collected_at`
- **WHEN** an incremental build applies the file
- **THEN** the stored message MUST not regress to the
  older revision

#### Scenario: Sidecar not updated on partial failure

- **GIVEN** an incremental build with 3 changed
  files where the second file's batch fails
- **WHEN** the build exits non-zero
- **THEN** the sidecar MUST still reflect the
  pre-build fingerprint set
- **AND** the database MUST remain readable
- **AND** stderr MUST contain a per-file summary
  naming the first file committed, the second
  failed, and the third not attempted

### Requirement: Incremental-Full Equivalence Acceptance

build-incremental-FR-005

Over the same `raw/` tree, a database produced by
an incremental build sequence MUST contain identical
query results to a database produced by a single full
rebuild. "Identical" means every query surface
returns the same rows in the same order: search with
each filter combination, thread retrieval, day context
with reply counts, user lookup, and conversation
listing. This property MUST be exercised by an
automated test that builds a fixture `raw/` tree
twice — once via full rebuild, once via
full-then-incremental with additional day files and
edits — and asserts equality.

#### Scenario: Incremental equals full rebuild

- **GIVEN** a `raw/` tree `R` and a database `D_full`
  built by a full rebuild over `R`
- **AND** a database `D_incr` built by a full rebuild
  over a subset `R0` of `R` followed by an
  incremental build that processes the remaining files
  `R \ R0`
- **WHEN** every query surface is compared between
  `D_full` and `D_incr`
- **THEN** results MUST be identical in content and
  order

### Requirement: Sidecar Corruption and Recovery

build-incremental-FR-006

If the sidecar file is missing, unreadable, or
contains invalid JSON or an unsupported `version`,
an incremental build MUST treat it as absent and
fall back to a full rebuild, emitting a warning to
stderr naming the problem. The fallback MUST produce
a correct database and a fresh sidecar. The build
MUST NOT fail solely because the sidecar is corrupt.

#### Scenario: Corrupt sidecar falls back to full

- **GIVEN** a valid `slack.db` but a
  `slack.db.build.json` containing truncated JSON
- **WHEN** `get-out build --incremental` runs
- **THEN** the build MUST emit a warning naming the
  sidecar corruption
- **AND** MUST perform a full rebuild and produce a
  correct database with a fresh sidecar
- **AND** MUST exit 0

### Requirement: No Swap for Incremental

build-incremental-FR-007

An incremental build MUST NOT perform the atomic swap
used by full rebuilds. It MUST open the live
database file in place, apply changes, and checkpoint
the WAL. Readers with open read transactions before
the incremental apply MUST continue to see a
consistent snapshot; readers opening after the
checkpoint MUST see the new data. This preserves
WAL snapshot isolation without requiring a swap.

#### Scenario: Incremental does not swap the file

- **GIVEN** a live `slack.db` with inode `I` and
  an incremental build about to apply changes
- **WHEN** the incremental build completes
- **THEN** the live `slack.db` file MUST still be
  inode `I` (no rename occurred)
- **AND** a reader that opened the database before
  the apply MUST still see a consistent pre-apply
  snapshot until it closes and reopens

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
