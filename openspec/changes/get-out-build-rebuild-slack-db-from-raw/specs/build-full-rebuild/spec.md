<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability
  `build-full-rebuild`): FR-001 through FR-010.
  Reserved for future changes of this capability:
  FR-011 and above.
  Sibling capabilities in this change:
  `build-incremental` (delta at
  specs/build-incremental/, FR-001 through FR-007)
  and `build-trigger` (delta at
  specs/build-trigger/, FR-001 through FR-006).
  Requirement-id map: FR-001 Full Rebuild
  Command; FR-002 Raw Tree Walk and
  Deserialization; FR-003 Temp-DB Build;
  FR-004 Atomic Swap; FR-005 Rebuild
  Determinism and Acceptance; FR-006 CLI
  Flags and Paths; FR-007 Error Handling
  and Exit Codes; FR-008 File Permissions
  and Concurrency Invariants; FR-009
  Conversation and User Metadata
  Population; FR-010 Empty and Missing
  Raw Tree Handling.
-->

## ADDED Requirements

### Requirement: Full Rebuild Command

build-full-rebuild-FR-001

The CLI MUST provide `get-out build` as the full
rebuild command. When invoked without
`--incremental`, the command MUST walk the entire
`raw/` tree under the configured archive root,
deserialize every day file, and populate a SQLite
database through `pkg/store`'s transactional write
API. The build MUST be the sole writer to
`slack.db`; readers MUST continue to open the
database read-only via `Store.OpenReadOnly`.

#### Scenario: Full rebuild populates the database

- **GIVEN** a `raw/` tree with day files for
  conversations `C01` and `C02` containing valid
  `MessageRecord` lines
- **WHEN** `get-out build --raw-root <raw> --db
  <db>` runs
- **THEN** the database at `<db>` MUST contain every
  message from every day file queryable through
  `pkg/store`'s search, thread, day-context, and
  listing APIs

#### Scenario: Re-running build is idempotent

- **GIVEN** a database produced by a prior full
  rebuild over the same `raw/` tree
- **WHEN** `get-out build` runs again without
  changes to `raw/`
- **THEN** every query over the resulting database
  MUST return identical results in content and order
  to the prior database

### Requirement: Raw Tree Walk and Deserialization

build-full-rebuild-FR-002

The build MUST discover day files by walking
`raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`
under the configured raw root, matching the layout
contract in `pkg/rawrecord`. The walk MUST use
`lstat(2)` semantics for every discovered entry: a
symbolic link encountered anywhere in the walk — a
team, conversation, year, month, or day directory,
or a day file — MUST be skipped with a warning
naming the link; the walker MUST NOT follow any
symbolic link regardless of its target — the skip
is unconditional, so a link pointing inside the raw
root is skipped exactly like one pointing outside,
and neither traversal beyond the intended scope nor
link loops are possible. Traversal MUST additionally be bounded to the
layout's fixed shape (five directory levels below
the raw root plus the day file) as
defense-in-depth — the unconditional symlink skip
above is the primary cycle guard; the bound
ensures that even a regressed walker that followed
links could not loop indefinitely. Before reading
each day file, the walker MUST acquire a shared
lock on that file — the same per-file lock
`pkg/ingest` holds while appending per #24 —
waiting a bounded interval (default 5s); if the
wait elapses, the walker MUST skip the file for
this pass with a warning naming it (the file is
picked up by the next build), rather than read a
line mid-append and misclassify it as a
malformed-line rejection. It MUST read each file
line-by-line, parse each line as JSON, validate it
with `rawrecord.ValidateBytes`, and treat per-line
validation failures as per-record rejections that
are counted and reported but do not abort the walk.
A day file that is not valid JSONL (e.g., truncated
or containing a non-object line) MUST NOT cause the
build to fail; the offending lines MUST be skipped
with a warning emitted to stderr. The walk MUST be
deterministic: files and records MUST be fed to the
write path in a stable, sorted order (lexicographic
file path, then file order) so equal `collected_at`
tie-breaks reproduce identically.

#### Scenario: Walk discovers all day files

- **GIVEN** a `raw/` tree with 3 teams, 4
  conversations, and 12 day files across different
  months
- **WHEN** the build walks the tree
- **THEN** every `*.jsonl` file matching the layout
  MUST be visited and its records deserialized

#### Scenario: Malformed line is skipped with warning

- **GIVEN** a day file containing 10 valid records
  and 2 malformed lines
- **WHEN** the build processes the file
- **THEN** the 10 valid records MUST be stored
- **AND** a warning naming the file and line numbers
  MUST be written to stderr
- **AND** the build MUST exit 0

#### Scenario: Walk order is deterministic

- **GIVEN** the same `raw/` tree built twice
- **WHEN** both builds enumerate files and records
- **THEN** the sequence of records passed to the
  write path MUST be identical both times

#### Scenario: Symlink in the raw tree is not followed

- **GIVEN** a `raw/` tree containing a symlink at
  `raw/T01/evil` pointing to `/etc`, a symlinked day
  file whose target resolves outside the raw root, a
  symlinked conversation directory pointing to
  another directory inside the raw root,
  and regular day files alongside them
- **WHEN** the build walks the tree
- **THEN** the walker MUST NOT follow any of the
  links and
  MUST NOT read any file outside the raw root
- **AND** a warning naming each skipped link MUST be
  written to stderr
- **AND** the build MUST still process the regular
  day files and exit 0 when their records are valid

#### Scenario: Day file locked by an in-flight
append is skipped

- **GIVEN** an ingest append in progress holding
  the per-file lock on
  `raw/T01/C01/2026/12/05.jsonl`
- **WHEN** the walker reaches that file and its
  bounded wait for the shared lock elapses
- **THEN** the walker MUST skip the file for this
  pass with a warning naming it
- **AND** the build MUST continue processing the
  other day files and exit 0 when their records
  are valid
- **AND** the next build MUST pick the skipped
  file up and apply its records

### Requirement: Temp-DB Build

build-full-rebuild-FR-003

A full rebuild MUST NOT write directly into the live
database file. It MUST create a temporary database
(`slack.db.building`) in the same directory as the
target `slack.db` (so `rename(2)` is atomic within
one filesystem), created with mode `0600` via an
exclusive create (`O_CREAT|O_EXCL`, or
remove-then-create while holding the build lock) so
no window exists in which the temp database is
readable beyond its owner regardless of umask,
populate it by opening it writable with
`Store.Open`, applying all records via the
transactional batch API, running WAL checkpoint on
close, and fsyncing the directory entry. The live
database at the target path MUST remain untouched
and readable by concurrent readers for the entire
populate phase. If the populate phase fails, the
temporary file MUST be removed and the live database
MUST be unchanged.

#### Scenario: Readers see old data during populate

- **GIVEN** a live `slack.db` serving read-only
  queries and a full rebuild in progress
- **WHEN** a reader queries the database during the
  populate phase
- **THEN** the reader MUST observe the pre-build
  data with no errors and no partial rows

#### Scenario: Populate failure leaves live DB intact

- **GIVEN** a live `slack.db` and a full rebuild
  that fails mid-populate (e.g., disk full)
- **WHEN** the build exits non-zero
- **THEN** the live database MUST remain readable
  and return the same query results as before the
  build started
- **AND** no temporary database file MUST remain

### Requirement: Atomic Swap

build-full-rebuild-FR-004

After the temporary database is fully populated and
its WAL checkpointed, the build MUST atomically
replace the live database with `rename(2)` of the
temporary file onto the target path. The rename
MUST be the only mutation of the live path during a
full rebuild. After the swap, the build MUST fsync
the parent directory so the rename is durable on
crash. Before populate begins — before the
temporary file is created — the build MUST verify
that the directory that will hold the temporary
database and the directory that holds the target
path reside on the same filesystem device (`stat(2)`
device equality) and MUST fail with a clear error
naming both paths on mismatch rather than degrade to
a non-atomic copy. Concurrent readers that opened
the database
before the swap MUST continue to see a consistent
snapshot (WAL semantics); readers that open after the
swap MUST see the new data. The build MUST also
atomically replace the build-state sidecar file
(described in `build-incremental`) to reflect the
new full-build fingerprint set.

#### Scenario: Swap is atomic

- **GIVEN** a temporary database fully populated
  and checkpointed
- **WHEN** the build swaps it into `slack.db`
- **THEN** any reader opening the database after the
  `rename(2)` MUST see the new content
- **AND** at no point MUST a reader observe a
  zero-length or half-written database file

#### Scenario: Directory fsync after swap

- **GIVEN** a successful swap
- **WHEN** the build completes
- **THEN** the parent directory of `slack.db` MUST
  have been fsynced so a power loss after the build
  returns cannot revert to the old database

### Requirement: Rebuild Determinism and Acceptance

build-full-rebuild-FR-005

Deleting `slack.db` (and its build-state sidecar
`slack.db.build.json`) and running `get-out build`
MUST reproduce a database whose every query result
is identical to the prior database's: search with
each filter combination, thread retrieval, day
context with reply counts, user lookup, and
conversation listing MUST return the same rows in
the same order. This property MUST be exercised by
an automated test that builds twice from the same
`raw/` fixture and asserts equality over the entire
query surface.

#### Scenario: Delete and rebuild is identical

- **GIVEN** a `raw/` tree and a database built from
  it
- **WHEN** the database and its sidecar are deleted
  and `get-out build` runs again over the same
  `raw/` tree
- **THEN** every query over the new database MUST
  return identical results to every query over the
  old database (captured before deletion)

### Requirement: CLI Flags and Paths

build-full-rebuild-FR-006

`get-out build` MUST accept `--raw-root` (path to
the `raw/` tree, default `<archive-root>/raw` or
`~/.get-out/raw` when no archive root is
configured) and `--db` (path to the target
`slack.db`, default `<archive-root>/slack.db` or
`~/.get-out/slack.db`). It MUST also accept
`--incremental` (select incremental mode) and
`--watch` with optional `--watch-interval` (timer
trigger; see `build-trigger`). Flag defaults MUST
resolve through `pkg/config`'s archive-root
resolution so CLI flags, config file, and
environment overrides compose consistently. Every
path-valued flag (`--raw-root`, `--db`) MUST be
validated before any file I/O: a path that is
empty, whose `filepath.Clean` form still contains
`..`, or that resolves outside the configured
archive root MUST be rejected with an error naming
the invalid path. Resolution MUST be canonical —
`filepath.Abs` followed by `filepath.EvalSymlinks`
applied to the longest existing prefix — and
containment MUST be verified as a resolved-path
prefix check against the archive root, never a
substring check. Absolute paths are accepted only
when they canonically resolve within the archive
root.

#### Scenario: Default flag resolution

- **GIVEN** no `--raw-root` or `--db` flag is
  passed and `~/.get-out` is the archive root
- **WHEN** `get-out build` runs
- **THEN** the build MUST read from
  `~/.get-out/raw` and write to
  `~/.get-out/slack.db`

#### Scenario: Traversal path is rejected

- **GIVEN** `--db ../../../etc/slack.db` is passed
- **WHEN** the command validates flags
- **THEN** it MUST exit non-zero with an error naming
  the traversal path
- **AND** no file MUST be created outside the
  archive root

#### Scenario: Path escaping the archive root is rejected

- **GIVEN** `--db /etc/slack.db` is passed, or a
  path under the archive root is a symlink whose
  target resolves outside the archive root
- **WHEN** the command validates flags
- **THEN** it MUST exit non-zero with an error naming
  the rejected path and the archive root boundary
- **AND** no file MUST be created or read outside the
  archive root

### Requirement: Error Handling and Exit Codes

build-full-rebuild-FR-007

`get-out build` MUST exit 0 on success and non-zero
on failure, with stderr carrying the operation
context: the failing file path and, when applicable,
the record index or validation error. Per-line
record validation failures MUST NOT cause a non-zero
exit when at least one valid record was stored;
they MUST be reported as warnings with counts,
bounded in volume: at most the first 10 per-line
warnings per file are emitted individually, followed
by one per-file summary line naming that file's total
rejected-line count and one build-wide summary at
completion. A
failure that prevents any database from being
produced (unreadable raw root, unwritable database
directory, SQLite open failure, lock contention
timeout) MUST exit non-zero and name the failing
operation. Errors MUST be wrapped with
`fmt.Errorf("...: %w", err)` so callers can inspect
causes. Warnings and errors MUST NOT include record
content: no message text, user content, or raw file
lines may appear on stderr or in logs — only the
file path, line or record index, and the validation
error category.

#### Scenario: Warnings do not fail the build

- **GIVEN** a `raw/` tree with 100 valid records
  and 3 invalid lines across two files
- **WHEN** `get-out build` runs
- **THEN** the build MUST exit 0 with the 100
  records stored
- **AND** stderr MUST contain warnings for the 3
  invalid lines with file paths and line numbers
- **AND** the warnings MUST NOT contain record
  content — no message text, user content, or raw
  line text — only file paths, line numbers, and
  error categories

#### Scenario: Unwritable directory fails loudly

- **GIVEN** `--db /no/such/dir/slack.db` where the
  parent cannot be created
- **WHEN** `get-out build` runs
- **THEN** it MUST exit non-zero with an error
  naming the unwritable directory

### Requirement: File Permissions and Concurrency

build-full-rebuild-FR-008

The database file and its WAL sidecars (`-wal`,
`-shm`) MUST be created or tightened to `0600` on
every writable open, delegating to `pkg/store`'s
existing permission discipline
(`store-schema` FR-008). Parent directories created
by the build MUST be `0700`. The build-state sidecar
`slack.db.build.json`, its write-temp file, and the
lock file `slack.db.lock` MUST also be `0600` at
creation. A build
MUST acquire an exclusive file lock (`slack.db.lock`)
before any write, following the authoritative
lock-acquisition contract in `build-trigger` FR-005:
kernel-atomic `flock(2)` acquisition with a bounded,
configurable timeout (default 5s), the holder PID
reported on timeout as diagnostics; a manual
build that times out MUST exit non-zero with an
error naming the lock file and the holding PID when
discoverable. Read-only opens by `serve` MUST NOT be
blocked by the build lock.

#### Scenario: Permissions are owner-only

- **GIVEN** a full rebuild creating the database
- **WHEN** the build completes
- **THEN** `slack.db`, `slack.db-wal`,
  `slack.db-shm`, `slack.db.build.json`,
  `slack.db.building` (while it exists), and
  `slack.db.lock` MUST be `0600` and their parent
  directory `0700`

#### Scenario: Concurrent builds serialize via lock

- **GIVEN** a build holding `slack.db.lock` in
  progress
- **WHEN** a second manual `get-out build` starts for
  the same target and its lock-acquisition timeout
  (default 5s) elapses
- **THEN** the second build MUST exit non-zero with
  an error naming `slack.db.lock` as held and the
  holder PID when discoverable
- **AND** the live database MUST remain readable

### Requirement: Conversation and User Metadata Population

build-full-rebuild-FR-009

The build MUST populate `conversations` and `users`
tables in addition to `messages`. The source of
conversation and user metadata at build time is the
raw records themselves (their `team_id`,
`conversation_id`, and `user_id` fields) combined
with optional sidecar files `conversations.meta.json`
and `users.meta.json` under the archive root when
present (maintained by the collector or by manual
curation). The `.meta.json` suffix is deliberate:
these archive-host build inputs are distinct from —
and MUST NOT be confused with — the collector-scope
config `~/.get-out/conversations.json` on the
laptop, which has a different schema and purpose;
the build MUST NOT read collector-scope config files
as metadata sources. Sidecar input is validated
before use: a present sidecar MUST resolve, via the
same canonical validation as `--raw-root`/`--db`
(FR-006), to a regular file — not a symbolic link —
under the archive root, MUST NOT exceed 1 MiB, and
MUST parse as a JSON object mapping ids to
display-name string values. A sidecar that is
present but invalid — symlinked, oversized,
unparseable, or of the wrong shape — MUST fail the
build with a non-zero exit naming the file and the
validation failure; this is distinct from a
sidecar's absence, which never fails the build.
When sidecars are present, their
entries MUST
override record-derived metadata; when absent, the
build MUST still populate the database with
record-derived identities alone. The build MUST NOT
require sidecar files to succeed.

#### Scenario: Build without sidecars succeeds

- **GIVEN** a `raw/` tree with messages referencing
  conversations `C01`, `C02` and users `U01`, `U02`
  but no sidecar files
- **WHEN** `get-out build` runs
- **THEN** the database MUST contain the messages
  and synthetic conversation/user rows derived from
  the records, and all queries MUST succeed

#### Scenario: Sidecar metadata overrides records

- **GIVEN** a `raw/` tree and a
  `conversations.meta.json`
  naming `C01` as `#general`
- **WHEN** `get-out build` runs
- **THEN** the conversation listing MUST show `#general`
  for `C01`

### Requirement: Empty and Missing Raw Tree Handling

build-full-rebuild-FR-010

If the raw root does not exist or contains no day
files, `get-out build` MUST create an empty but
valid database (schema migrated, no messages) at the
target path and exit 0. An empty database MUST be
openable read-only and MUST return zero rows for
every query. This ensures a fresh archive host can
run `build` before any ingest has landed without
error. The build MUST still write the build-state
sidecar (`<db>.build.json`, per `build-incremental`
FR-002) with an empty `files` map — the
every-successful-build-writes-its-sidecar
invariant holds for the empty case too, so a
subsequent `build --incremental` detects a newly
ingested day file as new rather than falling back
to a full rebuild.

#### Scenario: Build over empty raw tree

- **GIVEN** an archive root with no `raw/` directory
- **WHEN** `get-out build` runs
- **THEN** the build MUST exit 0 and create a valid
  database at the target path
- **AND** a read-only open of that database MUST
  succeed and return zero rows for every query
- **AND** a valid `<db>.build.json` MUST exist
  beside it with an empty `files` map

## MODIFIED Requirements

None.

## REMOVED Requirements

None.
