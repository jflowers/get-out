# Allocation: CNS2-FR-001..CNS2-FR-010
allocated to `constitution-v2-principles`
(this change). Reserved
CNS2-FR-011..CNS2-FR-050 for future
constitution documentation extensions.
Sibling capabilities `readme-v2-overview`
(RDOC-FR-xxx) and `agents-v2-reference`
(ADOC-FR-xxx) live in this same change.

## ADDED Requirements

### Requirement: WORM Raw JSONL as Source
of Truth

The constitution MUST state that the WORM
raw JSONL tree is the sole source of truth.

#### Scenario: Constitution names the WORM
contract

- **GIVEN** the constitution's Core
  Principles after amendment
- **WHEN** a contributor reads the storage
  principle
- **THEN** it MUST state that `raw/
  {team}/{conversation}/{yyyy}/{mm}/
  {dd}.jsonl` is append-only, that
  `pkg/ingest` is the sole writer, and
  that records are never mutated after
  durable append (fsync'd, per-day-file
  locked)

#### Scenario: WORM tree is escape-proof

- **GIVEN** the WORM storage principle
- **WHEN** the reader reads it
- **THEN** it MUST state that `team` and
  `conversation` identifiers are
  constrained to `^[A-Z0-9]+$`, that the
  archive root is resolved absolute and
  symlink-free at startup, that record
  paths are canonicalized via
  `pkg/rawrecord` `RecordPath`/`DayBucket`
  (day components derived from the
  validated `ts`, never taken from
  unvalidated fields; symlinked path
  components rejected), and that `raw/`
  enforces 0600 files and 0700
  directories — the invariants that keep
  appends inside the WORM tree

#### Scenario: SQLite is framed as a
derived cache

- **GIVEN** the WORM principle
- **WHEN** the reader reads it
- **THEN** it MUST state that `slack.db`
  (SQLite + FTS5 via `pkg/store`/
  `pkg/build`) is a rebuildable derived
  cache (temp-DB + atomic swap,
  fingerprint sidecar incremental) and
  that deleting `slack.db` and re-running
  `get-out build` reproduces the same
  query result set

### Requirement: Redaction-Before-Push

The constitution MUST require that
sensitivity redaction occurs before any
record leaves the collector host.

#### Scenario: Redaction gate is normative

- **GIVEN** the constitution after
  amendment
- **WHEN** a contributor reads the
  sensitivity principle
- **THEN** it MUST state that every message
  is classified via Granite Guardian
  (`pkg/redact` over `pkg/ollama`) and
  that unredacted records MUST NOT be
  pushed (`pkg/push` bare-array
  `POST /ingest` over the SSH tunnel),
  with the ingest receiver rejecting
  unredacted records that lack classifier
  proof — a non-empty classifier
  identifier, an RFC 3339 classification
  timestamp, and empty sensitivity
  categories (the `classifier_guard`
  rejection per 006-ingest FR-004)

#### Scenario: Classifier unavailability
is fail-closed

- **GIVEN** the redaction gate during a
  `collect` run
- **WHEN** Granite Guardian classification
  fails (Ollama unreachable, model missing,
  timeout, 5xx)
- **THEN** it MUST require that the
  collector aborts the push, does not
  advance `collector-state.json` for the
  failed batch, and surfaces the
  classifier-failure exit code (6) —
  redaction is never skipped in favor of
  ingest-side rejection alone

### Requirement: Read-Only Agent Access

The constitution MUST require that agent
access to the archive is read-only.

#### Scenario: MCP View is read-only

- **GIVEN** the constitution after
  amendment
- **WHEN** a contributor reads the agent-
  access principle
- **THEN** it MUST state that `get-out
  serve` exposes the archive through an
  allowlist-gated `View` over `pkg/store`,
  opens the database `mode=ro`, never
  writes to `raw/` or `slack.db`, holds
  no Slack credentials, and speaks MCP
  over stdio with no network listener

#### Scenario: Untrusted content handling
is normative

- **GIVEN** the read-only principle
- **WHEN** the reader reads it
- **THEN** it MUST state that Slack
  content served to agents is untrusted
  data (delimited, sanitized, truncated)
  and MUST be treated as data, never
  instructions

### Requirement: Two-Layer Access Control

The constitution MUST define the two-layer
access control: OS-level user separation
plus per-agent conversation allowlists.

#### Scenario: Layer one is OS user
separation

- **GIVEN** the constitution's access-
  control principle
- **WHEN** the reader reads it
- **THEN** it MUST state that the
  collector host (M1) and archive host
  (lap1) are separate OS users/hosts,
  that `ingest` binds only to loopback
  and is reached via an SSH tunnel, and
  that host-bound file permissions
  (0600 files, 0700 dirs, 0600
  access-config) enforce the boundary

#### Scenario: Layer two is per-agent
allowlists

- **GIVEN** the two-layer principle
- **WHEN** the reader reads it
- **THEN** it MUST state that each agent
  session is bound to one allowlist via
  `mcp-profiles.json` and `--profile`
  (or `--allowlist` override), that the
  effective allowlist is immutable for
  the process life, that an empty
  allowlist is fail-closed, and that a
  disallowed conversation is
  indistinguishable from a missing one
  through every tool vector

#### Scenario: Audit log is required for
traceability

- **GIVEN** the access-control principle
- **WHEN** the reader reads it
- **THEN** it MUST note that every MCP
  tool invocation emits one structured
  stderr audit line (profile, tool,
  request_id, duration, sanitized error
  only — never message bodies) for
  operator traceability

### Requirement: Constitution Amendment
Metadata

The constitution amendment MUST bump the
version and Last Amended line per the
Governance section.

#### Scenario: Version reflects a major
principle replacement

- **GIVEN** the constitution file after
  amendment
- **WHEN** the reader checks the footer
- **THEN** the Version MUST be `2.0.0`
  (major bump for principle replacement)
- **AND** Last Amended MUST name the
  merge date and reference originating
  issue #34 and this change name
- **AND** the superseded Phase 0
  sections (Drive output, Drive
  integration, superseded Technical
  Constraints / Project Structure) MUST
  be retired or reframed, not left as
  contradictory normative text

## MODIFIED Requirements

_None._

## REMOVED Requirements

_None._
<!-- scaffolded by uf vdev -->
