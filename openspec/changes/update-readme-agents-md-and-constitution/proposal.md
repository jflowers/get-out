## Why

README, AGENTS.md, and the constitution still
describe the Phase 0 world: the removed Google
Drive export, the retired `export`/`auth`/`list`
surface, and a single-host browser-scraping
model. The v2 pipeline has landed across seven
shipped changes (#19, 006, 005/022, 007,
006-ingest, get-out-build, #30-#32,
007-v2-cli-roles) and is documented only in
per-change `openspec/changes/` archives and
inline README sections appended as each phase
shipped. A new operator or contributor reading
the top-level docs today meets stale
architecture, missing setup paths, and a
constitution that does not name the principles
that actually govern the codebase.

The constitution at
`.specify/memory/constitution.md` (v1.3.0,
2026-12-03) still carries Phase 0 extraction
tiers, Drive integration, and a project
structure rooted in `main.go`/`pkg/util`. Its
Governance section requires that constitution
amendments follow the prescribed process before
implementation. The four v2 product principles
— WORM raw JSONL as the source of truth,
redaction-before-push, read-only agent access,
and two-layer access control (OS user
separation plus per-agent conversation
allowlists) — are implemented in code but have
no constitutional home.

AGENTS.md is auto-generated from feature plans;
per-change doc updates already landed most of
the v2 surface — the structure tree and
commands list `pkg/build`, `pkg/ingest`,
`pkg/mcpserver`, `pkg/push`, `pkg/tunnel`,
`pkg/collector`, and `get-out build`/`ingest`/
`serve`. Phase-0-era residue remains: the
structure tree omits `pkg/store`, the config/
tree omits `config/mcp-profiles.json.example`,
active-technologies entries still describe the
retired `auth login`/`export` surface, and
Drive references survive as historical
parentheticals. README has grown by accretion: the
breaking-change banner, collector/ingest/build/
serve sections, and role-aware `init`/`doctor`/
`status` docs are present, but the top-level
Features, Prerequisites, Installation, and
Architecture overview do not present the v2
collector-on-M1 / ingest+build+serve-on-lap1
shape, per-role setup instructions are
scattered, and agent operators have no MCP
config example to copy.

This change is the doc companion to epic
jflowers/get-out#18 (get-out v2: Slack archive
for AI agents) and lands alongside #19. It
updates only the three documents; the v2
runtime is already on main. Epic #18's body is
not edited — gh-hud owns its progress
comment.

## What Changes

Update the three top-level documents to
reflect the landed v2 reality. No new runtime
behavior, no new dependencies, no schema
migrations.

- **README.md** — rewrite the top matter to
  present the v2 architecture
  (collector on M1, ingest/build/serve on
  lap1), add per-role setup instructions,
  and provide an opencode MCP config example
  for `get-out serve`. Remove Drive-era
  language and stale `export` references from
  the overview. Preserve the detailed command
  reference already appended by each phase;
  restructure only the entry points that a
  new reader meets first.

- **AGENTS.md** — regenerate the project
  structure, commands, and active
  technologies from the landed codebase: drop
  `pkg/gdrive`/`pkg/exporter`/Drive
  dependencies, add `pkg/build`,
  `pkg/ingest`, `pkg/mcpserver`, `pkg/push`,
  `pkg/tunnel`, `pkg/store`,
  `pkg/collector`, SQLite via
  `modernc.org/sqlite`, and the MCP SDK
  `github.com/modelcontextprotocol/go-sdk`.
  Record `get-out build`, `ingest`, and
  `serve` in the commands table.

- **Constitution
  (`.specify/memory/constitution.md`)** —
  amend through the Governance-prescribed
  process to replace superseded principles
  (Drive output, export-mode tiers) with the
  four v2 principles as normative text: WORM
  raw JSONL tree as the sole source of truth,
  redaction-before-push over the SSH tunnel,
  read-only agent access through the MCP
  `View`, and two-layer access control (OS-
  level user separation plus per-agent
  conversation allowlists via
  `mcp-profiles.json` / `--profile`). Bump the
  version and Last Amended line.

## Capabilities

### New Capabilities
- `readme-v2-overview`: v2 architecture
  overview, per-role setup guide, and MCP
  client config example in README
- `agents-v2-reference`: regenerated
  AGENTS.md project structure, commands, and
  active technologies for the v2 pipeline
- `constitution-v2-principles`: four v2
  constitutional principles (WORM source of
  truth, redaction-before-push, read-only
  agent access, two-layer access control)

### Modified Capabilities
- `export-mode-removal`: clarify that the
  Drive removal Phase 0 notice remains as
  historical context while the README's
  primary narrative becomes the v2 pipeline

### Removed Capabilities
- _None_ — no runtime capabilities are
  removed; Drive removal already landed in
  #19 and is not re-litigated here.

## Impact

- **README.md** — top matter and setup
  sections rewritten; command reference
  retained and cross-linked.
- **AGENTS.md** — project structure,
  commands, and active technologies
  regenerated.
- **`.specify/memory/constitution.md`** —
  amended per Governance; version bumped.
- **No runtime files** — `pkg/*`,
  `internal/cli/*`, `cmd/*`, `go.mod`,
  workflows, or config schemas are not
  touched.
- **Epic #18** — not edited. Progress
  continues to be tracked in gh-hud's
  comment.
- **Risk** — doc drift if future phases
  ship without updating the new overview;
  mitigated by checklist tasks and by
  keeping the authoritative per-command
  detail in the existing appended sections.

## Constitution Alignment

Assessed against the Unbound Force org
constitution
(`.specify/memory/constitution.md`) and the
four project principles it will carry after
this amendment.

### I. Autonomous Collaboration

**Assessment**: PASS

This change documents the artifact-based
collaboration the v2 pipeline already
implements: `raw/*.jsonl` as the WORM source
of truth, the append-only `POST /ingest`
contract, the SQLite rebuild as a derived
cache, and the read-only MCP `View`. No new
runtime coupling is introduced; docs make the
existing artifact boundaries discoverable for
cross-hero consumers.

### II. Composability First

**Assessment**: PASS

Collector (M1), ingest (lap1 loopback),
build (lap1 offline), and serve (lap1 stdio)
are independently installable and operable
— the README's per-role setup instructions
make that composability explicit. No mandatory
cross-role dependency is added; each role's
`init` works standalone, `doctor` probes only
its role's suite.

### III. Observable Quality

**Assessment**: PASS

No new runtime output. The change preserves
existing machine-parseable contracts
(`rawrecord`, `collector-state.json`,
`POST /ingest` envelope, MCP tool schemas,
stderr audit log) and adds no untyped
narrative. Constitution principles become
auditable gates for future reviews.

### IV. Testability

**Assessment**: N/A

Documentation-only change with no runtime code.
No test surface is added or removed. Future
implementations of the documented behavior
remain testable in isolation as before
(`pkg/rawrecord`, `pkg/ingest`, `pkg/build`,
`pkg/mcpserver` each have isolated test
suites).
<!-- scaffolded by uf vdev -->
