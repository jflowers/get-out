<!--
  [P] marks tasks eligible for parallel
  execution. Add [P] when a task: (a) touches
  different files from other [P] tasks in the
  group, (b) has no dependency on prior tasks
  in the group, (c) can safely execute without
  ordering constraints. Do NOT add [P] when
  tasks modify the same file — parallel
  workers will cause merge conflicts. Tasks
  without [P] run sequentially first, then [P]
  tasks run in parallel.
-->

## 1. Preparation and inventory

- [x] 1.1 Verify the landed codebase matches
  the design's inventory (check
  `pkg/build`, `pkg/ingest`,
  `pkg/mcpserver`, `pkg/store`,
  `pkg/collector`, `pkg/rawrecord`,
  `pkg/redact`, `pkg/push`, `pkg/tunnel`,
  `pkg/chrome`, `pkg/slackapi`, `pkg/ollama`,
  `pkg/config`, `pkg/secrets`,
  `internal/cli/collect.go|ingest.go|serve.go|
  status.go|exitcodes.go`, and
  `config/settings.json.example` +
  `config/mcp-profiles.json.example` exist
  on main; record any discrepancy as a
  task-blocker note in the change dir)

- [x] 1.2 Read current `README.md` (864
  lines), `AGENTS.md`, and
  `.specify/memory/constitution.md` (v1.3.0)
  and note the exact anchor lines for the
  Drive banner, Features, Prerequisites,
  Installation, Configuration, and Usage
  sections that will be restructured vs
  preserved (no file writes in this phase)

## 2. README — v2 architecture, per-role
setup, MCP example

- [x] 2.1 Update `README.md` top matter:
  rewrite the header tagline and Features
  list to present the v2 pipeline first
  (collector on M1,
  ingest/build/serve on lap1), keep the
  2026-12-03 #19 breaking-change banner
  verbatim but demote it below the v2
  overview, and satisfy
  RDOC-FR-001..RDOC-FR-003 — verify every
  named command/flag in the new overview
  corresponds to code on main

- [x] 2.2 Add per-role setup sections to
  `README.md` (Collector host on M1 and
  Server host on lap1) covering
  prerequisites, `get-out init --role`
  invocations, `doctor` checks, and the
  long-running commands each host runs,
  with cross-links to the existing detailed
  command reference, satisfying
  RDOC-FR-004..RDOC-FR-006

- [x] 2.3 Add the opencode MCP config
  example to `README.md` in the Server
  setup area: a complete
  `opencode.json`/`opencode.jsonc`
  `mcp.servers.get-out` entry for
  `get-out serve --profile <name>` plus the
  `--db` override and `--allowlist`
  debugging variants, the stdio/no-listener
  note, the audit `2>>` redirection hint,
  and a link to the Per-Agent Profiles
  precedence chain, satisfying
  RDOC-FR-007..RDOC-FR-010 — keep prose
  lines wrapped under 80 chars and do not
  duplicate the full five-step chain

- [x] 2.4 Update the `README.md` Project
  Structure tree to the landed v2 tree:
  add `pkg/build`, `pkg/mcpserver`,
  `pkg/store`, `internal/cli/ingest.go`,
  `internal/cli/serve.go`, and the
  `config/mcp-profiles.json.example`
  reference so the README tree agrees with
  AGENTS.md and the landed code (structure
  only — no behavioral claims)

## 3. AGENTS.md and constitution

- [x] 3.1 Regenerate `AGENTS.md` Project
  Structure, Commands, and Active
  Technologies from the landed tree:
  drop `pkg/gdrive`/`pkg/exporter`/Drive
  OAuth, add `pkg/build`, `pkg/ingest`,
  `pkg/mcpserver`, `pkg/store`, `pkg/push`,
  `pkg/tunnel` (and retain
  `pkg/collector`, `pkg/rawrecord`,
  `pkg/redact`, `pkg/chrome`,
  `pkg/slackapi`, `pkg/ollama`,
  `pkg/config`, `pkg/secrets`), list
  `internal/cli` files, reference
  `~/.get-out/` with `dataDir`/`raw/`/
  `slack.db` and both example config files,
  and add `get-out build`/`ingest`/`serve`
  to Commands with flags and
  `go build -o get-out ./cmd/get-out` /
  `go test -race -count=1 ./...` build
  commands, satisfying
  ADOC-FR-001..ADOC-FR-010 — preserve all
  governance/council/workflow sections
  byte-equal

- [x] 3.2 Amend
  `.specify/memory/constitution.md` per
  the Governance gate: replace superseded
  Drive-era principles (VII Output Format,
  VIII Drive Integration, and superseded
  Technical Constraints / Project Structure)
  with the four v2 principles (WORM raw
  JSONL as source of truth with
  `pkg/ingest` sole writer and `slack.db`
  as rebuildable cache; redaction-before-
  push with Granite Guardian gate;
  read-only MCP `View`; two-layer access
  control with OS separation + per-agent
  allowlists, fail-closed, indistinguishable
  from missing, plus stderr audit log),
  reframe retained session-driven extraction
  as collector Chrome CDP if kept, and
  update Technical Constraints and Project
  Structure to the landed tree, satisfying
  CNS2-FR-001..CNS2-FR-009

- [x] 3.3 Bump the amended constitution's
  footer to Version 2.0.0 with Last
  Amended naming this change and
  originating issue #34, satisfying
  CNS2-FR-010

## 4. Verification and doc hygiene

- [x] 4.1 Run doc hygiene checks: `go vet
  ./...` and `go test -race -count=1 ./...`
  still pass (docs-only change must not
  break the build), and run a markdown
  linter / link checker over `README.md`,
  `AGENTS.md`, and
  `.specify/memory/constitution.md`
  (e.g., `markdownlint` or `lychee` if
  available; otherwise manual review for
  broken anchors and missing links)

- [x] 4.2 Verify constitution alignment:
  confirm each of the four org principles
  (Autonomous Collaboration, Composability
  First, Observable Quality, Testability)
  still assesses as PASS/N/A per the
  proposal, that no new runtime coupling
  or mandatory dependency was introduced,
  and that the epic #18 body was not
  edited (check `git diff origin/main`
  touches only `README.md`, `AGENTS.md`,
  and `.specify/memory/constitution.md`
  plus `openspec/changes/` artifacts)

- [x] 4.3 Do a cold-reader pass: have one
  reviewer (or self with fresh checkout)
  follow the new README from top to bottom
  and confirm the v2 architecture is clear
  in the first screen, the collector and
  server setup sections are independently
  followable, the MCP example is
  copy-pasteable, and no Phase 0 `export`/
  `auth login` claim remains as the
  primary narrative (banner excepted)
<!-- scaffolded by uf vdev -->
