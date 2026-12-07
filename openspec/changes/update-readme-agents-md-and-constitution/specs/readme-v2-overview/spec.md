# Allocation: RDOC-FR-001..RDOC-FR-010
allocated to `readme-v2-overview` (this
change). Reserved RDOC-FR-011..RDOC-FR-050
for future README documentation extensions.
Sibling capabilities `agents-v2-reference`
(ADOC-FR-xxx) and
`constitution-v2-principles` (CNS2-FR-xxx)
live in this same change.

## ADDED Requirements

### Requirement: README v2 Architecture
Overview

README MUST present the v2 architecture as
the primary narrative before any historical
Phase 0 content.

#### Scenario: New reader sees collector vs
server topology first

- **GIVEN** a reader opens README.md at its
  top
- **WHEN** the reader scans the first two
  sections below the header
- **THEN** the README MUST describe the
  collector-on-M1 and ingest/build/serve-on-
  lap1 split
- **AND** MUST state the data-flow chain
  `collector -> POST /ingest -> raw/ ->
  build -> slack.db -> serve (MCP)`

#### Scenario: Architecture names the four
v2 components

- **GIVEN** the v2 overview section
- **WHEN** the reader reads it
- **THEN** it MUST name each of `collect`
  (incremental Chrome CDP streaming),
  `ingest` (loopback-only append to raw
  JSONL), `build` (SQLite rebuild), and
  `serve` (read-only MCP) and the host
  each runs on

#### Scenario: Historical Drive banner is
demoted not deleted

- **GIVEN** the existing breaking-change
  banner dated 2026-12-03 referencing #19
- **WHEN** README is rendered
- **THEN** the banner MUST remain verbatim
  for migration provenance
- **AND** MUST appear after the v2 overview
- **AND** MUST NOT be the first narrative
  paragraph

### Requirement: README Per-Role Setup
Instructions

README MUST provide per-role setup
instructions that let an operator configure
each host without inferring steps from
scattered flag documentation.

#### Scenario: Collector host setup is
self-contained

- **GIVEN** an operator setting up the
  collector host (M1)
- **WHEN** the operator follows the
  Collector setup section
- **THEN** the section MUST list
  prerequisites (Chrome/CDP, active Slack
  session), the `get-out init --role
  collector` invocation with required flags
  (`--ingest-endpoint` HTTPS,
  `--ssh-target` allow-list), and the
  commands to verify (`get-out doctor`) and
  run collection (`get-out collect`)

#### Scenario: Server host setup is
self-contained

- **GIVEN** an operator setting up the
  archive host (lap1)
- **WHEN** the operator follows the Server
  setup section
- **THEN** the section MUST list
  prerequisites (writable `dataDir`,
  `ingestBind` loopback), the `get-out init
  --role server` invocation, and the
  long-running commands (`get-out ingest`,
  `get-out build`, `get-out serve`) with
  links to their detailed reference
  sections

#### Scenario: Dual-role host is addressed

- **GIVEN** an operator running both roles
  on one host
- **WHEN** the operator reads the per-role
  setup sections
- **THEN** README MUST state that `init`
  is run once per role and that settings
  preserve the inactive role byte-equal

### Requirement: README MCP Config Example

README MUST include a copy-pasteable
opencode MCP config example for
`get-out serve`.

#### Scenario: Operator copies MCP example

- **GIVEN** the Server setup or Serve
  reference area
- **WHEN** the operator copies the
  opencode config example
- **THEN** the example MUST show an
  `opencode.json`/`opencode.jsonc`
  `mcp.servers` entry invoking
  `get-out serve --profile <name>`
- **AND** MUST show the `--db` override
  form and the `--allowlist` debugging
  form as variants
- **AND** MUST note that `serve` speaks
  MCP over stdio (no network listener) and
  that stdout is the MCP wire

#### Scenario: MCP example links to full
precedence docs

- **GIVEN** the MCP config example
- **WHEN** the reader needs the allowlist
  precedence chain
- **THEN** README MUST link to the
  existing Per-Agent Profiles section that
  documents the five-step chain
  (`--allowlist` over `--profile` over
  legacy flat file over empty fail-closed
  over new-shape without `--profile`)

#### Scenario: Audit persistence hint is
present

- **GIVEN** the MCP config example or
  adjacent Server docs
- **WHEN** the reader configures `serve`
- **THEN** README MUST state that audit
  logs emit on stderr and are discarded by
  opencode by default, and MUST show the
  `2>> ~/.get-out/serve-audit.log`
  redirection or supervisor alternative

### Requirement: README Reflects Landed
Behavior Only

README MUST NOT invent or promise unshipped
behavior.

#### Scenario: No unshipped feature
appears in the overview

- **GIVEN** the v2 overview and per-role
  setup sections
- **WHEN** the reader compares them to the
  landed codebase
- **THEN** every named command, flag, and
  contract MUST correspond to code on main
  (including `rawrecord`, `collector`,
  `redact`/`ollama`, `push`/`tunnel`,
  `ingest`, `build`, `mcpserver`,
  `init`/`doctor`/`status` roles)

#### Scenario: Existing command reference
is preserved

- **GIVEN** the detailed per-command
  reference sections already on main
  (Ingest, Build, Serve, Profiles, Audit
  Log, Collect, Status, Doctor, etc.)
- **WHEN** README is updated
- **THEN** those sections MUST remain
  intact and the new overview/setup
  sections MUST cross-link to them rather
  than duplicate them

## MODIFIED Requirements

_None._

## REMOVED Requirements

_None._
<!-- scaffolded by uf vdev -->
