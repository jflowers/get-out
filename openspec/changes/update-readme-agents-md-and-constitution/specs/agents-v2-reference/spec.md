# Allocation: ADOC-FR-001..ADOC-FR-010
allocated to `agents-v2-reference` (this
change). Reserved ADOC-FR-011..ADOC-FR-050
for future AGENTS.md documentation
extensions. Sibling capabilities
`readme-v2-overview` (RDOC-FR-xxx) and
`constitution-v2-principles` (CNS2-FR-xxx)
live in this same change.

## ADDED Requirements

### Requirement: AGENTS.md Project
Structure Reflects Landed Tree

AGENTS.md MUST list the v2 project
structure as it exists on main.

#### Scenario: Project structure lists v2
packages

- **GIVEN** a contributor reads AGENTS.md's
  Project Structure section
- **WHEN** the contributor inspects the
  filesystem
- **THEN** every listed path MUST exist on
  main and every v2 package MUST be present:
  `pkg/build`, `pkg/ingest`,
  `pkg/mcpserver`, `pkg/store`,
  `pkg/collector`, `pkg/rawrecord`,
  `pkg/redact`, `pkg/push`, `pkg/tunnel`,
  `pkg/chrome`, `pkg/slackapi`,
  `pkg/ollama`, `pkg/config`, `pkg/secrets`,
  `internal/cli` (with `collect.go`,
  `ingest.go`, `serve.go`, `status.go`,
  `exitcodes.go`)

#### Scenario: Removed packages are absent

- **GIVEN** AGENTS.md after this change
- **WHEN** the reader searches for
  Drive-era packages
- **THEN** `pkg/gdrive`, `pkg/exporter`,
  and any Drive OAuth file reference MUST
  NOT appear

#### Scenario: Config files are accurate

- **GIVEN** AGENTS.md's project structure
- **WHEN** the reader reads it
- **THEN** it MUST reference
  `~/.get-out/` as the config root with
  `settings.json`, `conversations.json`,
  and `collector-state.json`, and the
  server `dataDir`
  (`~/.get-out/data` default) containing
  `raw/` and `slack.db`, plus the example
  files `config/settings.json.example` and
  `config/mcp-profiles.json.example`

### Requirement: AGENTS.md Commands Cover
v2 Surface

AGENTS.md MUST document the v2 command
surface.

#### Scenario: All v2 commands are listed

- **GIVEN** the Commands section of
  AGENTS.md
- **WHEN** the contributor reads it
- **THEN** it MUST list `get-out init`
  (role-aware), `get-out doctor`
  (role-aware), `get-out setup-browser`,
  `get-out collect` (with `--full`/
  `--conversation` and exit codes),
  `get-out status`, `get-out ingest`
  (loopback-only), `get-out build`
  (with `--incremental`/`--watch`/
  `--watch-interval` and
  `--build`/`--build-debounce` via
  ingest), and `get-out serve` (with
  `--db`/`--allowlist`/`--profile` and
  audit log)

#### Scenario: Build and test commands are
accurate

- **GIVEN** AGENTS.md's Build and Test
  sections
- **WHEN** the contributor runs them
- **THEN** the documented commands
  (`go build -o get-out ./cmd/get-out`,
  `go test -race -count=1 ./...`) MUST
  match the Makefile/CI configuration

### Requirement: AGENTS.md Active
Technologies Drops Drive and Adds v2 Stack

AGENTS.md's Active Technologies section MUST
drop the Drive stack and record the landed
v2 dependencies.

#### Scenario: Drive technologies are
removed

- **GIVEN** AGENTS.md's Active Technologies
- **WHEN** the reader inspects it
- **THEN** `pkg/gdrive`, `pkg/exporter`,
  Google Drive API, and Drive OAuth
  entries MUST NOT appear

#### Scenario: v2 technologies are listed
with versions

- **GIVEN** AGENTS.md's Active
  Technologies
- **WHEN** the reader inspects it
- **THEN** it MUST list Go 1.25, SQLite
  via `modernc.org/sqlite` (store),
  the MCP SDK
  `github.com/modelcontextprotocol/go-sdk`
  (serve), `pkg/build` (rebuild pipeline
  with fingerprint sidecar and watch),
  `pkg/ingest` (append-only receiver),
  and `pkg/collector`/`pkg/rawrecord`/
  `pkg/redact`/`pkg/push`/`pkg/tunnel`
  with accurate `go.mod` versions where
  applicable

#### Scenario: Governance sections are
preserved

- **GIVEN** AGENTS.md after the edits
- **WHEN** the reader scrolls past the
  generated sections
- **THEN** the Workflow Phase Boundaries,
  Council Governance Protocol, Spec-First
  Development, and Knowledge Retrieval
  sections MUST remain unchanged

## MODIFIED Requirements

_None._

## REMOVED Requirements

_None._
<!-- scaffolded by uf vdev -->
