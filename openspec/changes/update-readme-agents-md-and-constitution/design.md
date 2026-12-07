## Context

README, AGENTS.md, and
`.specify/memory/constitution.md` describe a
product that no longer exists. Drive export,
`auth login`/`list`/`discover`/`export`, and
the single-host scraping model were removed in
#19. In their place seven changes landed on
main:

- **Collector** — 006
  (`pkg/chrome`, `pkg/slackapi`,
  `pkg/rawrecord`, `pkg/collector`,
  incremental streaming with inline threads,
  `collector-state.json` checkpoint).
- **Redaction** — 005/022 (`pkg/redact`,
  `pkg/ollama`, Granite Guardian
  classification, redaction-before-push).
- **Collect wiring** — 007 (`pkg/push`,
  `pkg/tunnel`, SSH local-forward,
  bare-array `POST /ingest`, exit codes
  0/1/2/3/4/5/6/7, ack-gated checkpoint).
- **Ingest** — 006-ingest (`pkg/ingest`,
  loopback-only bind, append-only
  `raw/{team}/{conversation}/{yyyy}/{mm}/
  {dd}.jsonl` with per-day lock and fsync).
- **Build** — get-out-build
  (`pkg/build` over `pkg/store`'s
  `modernc.org/sqlite`, temp-DB atomic
  swap, fingerprint sidecar incremental,
  watch timer, post-ingest debounce, build
  lock).
- **Serve/MCP** — #30-#32 (`pkg/mcpserver`,
  five tools over the store `View`,
  per-agent allowlists via
  `mcp-profiles.json` + `--profile`,
  untrusted-content delimiters/
  sanitization/truncation, stderr audit
  log).
- **V2 CLI roles** — 007-v2-cli-roles
  (role-aware `init`/`doctor`/`status`,
  `CollectorConfig`/`ServerConfig`,
  validation reused from `pkg/config`).

Inventory note: `config/mcp-profiles.json.example`
is verified present and git-tracked on main
(as is `config/settings.json.example`), so the
ADOC config-file scenario and task 1.1's
existence check describe landed reality.

Each appended its own section to README and
touched AGENTS.md's active-technologies
list, but the entry points (Features,
Architecture, Quick Start, Prerequisites,
Installation) still narrate Phase 0. The
constitution (v1.3.0) still carries
Session-Driven Extraction, Stealth, Two-Tier
Extraction, and Drive integration as
normative principles.

The task is strictly documentation: make the
landed code and the top-level docs agree. No
code paths are added or changed.

The constitution's Governance section states
that it supersedes all other decisions and
that extraction-strategy and security
changes require documentation and review. All
feature changes require a documentation
review. This change follows that gate: the
doc edits are proposed, reviewed, and then
applied as a docs-only delta with a version
bump.

## Goals / Non-Goals

### Goals

- Present the v2 architecture (collector on
  M1, ingest/build/serve on lap1) as the
  primary README narrative.
- Provide per-role (`collector` vs `server`)
  setup instructions that an operator can
  follow without inferring steps from
  scattered flag docs.
- Include a copy-pasteable opencode MCP
  config example for `get-out serve`.
- Regenerate AGENTS.md's project structure,
  commands, and active technologies from the
  landed tree (drop Drive, add SQLite and
  MCP).
- Amend the constitution to name the four v2
  principles as normative, retire superseded
  Phase 0 sections, bump the version, and
  record Last Amended.

### Non-Goals

- No runtime behavior, config schema,
  package layout, or workflow changes.
- No new ingest, build, store, or MCP
  semantics — the existing phase specs are
  authoritative.
- No edits to epic #18's body or gh-hud's
  progress comment.
- No invention of unshipped features or
  roadmap promises.
- No website-issue filing — this change does
  not add a user-facing CLI flag or hero
  capability; later phases that add flags
  must file separately. The broader v2
  content-pipeline surface (website docs,
  blog, tutorial for the architectural
  migration this change documents) remains
  tracked on epic #18, not denied by this
  exemption.

## Decisions

### Decision 1 — Retain, don't delete, the
Drive-removal banner as historical context

- **Context**: README's breaking-change banner
  (2026-12-03, #19) explains what happened to
  Drive data and how to clean orphaned
  credentials. Deleting it would hide a
  migration operators may still need.
- **Decision**: Keep the banner verbatim but
  demote it from the primary narrative.
  Move it below the v2 overview so the
  first screen describes the v2 pipeline,
  not the v1 removal. The constitution,
  unlike README,
  does retire Drive sections — its role is
  normative, not historical.
- **Alternatives**: Delete the banner
  (loses migration context). Keep it as the
  first paragraph (perpetuates Phase 0 as
  the primary story).
- **Principle**: Observable Quality — the
  banner's provenance (date, change id,
  affected files) stays machine-findable.

### Decision 2 — One README architecture
diagram plus per-role setup sections

- **Context**: Operators run on two hosts.
  M1 needs Chrome/CDP, `conversations.json`,
  Ollama/Granite Guardian, `ingestEndpoint` +
  `sshTarget`. Lap1 needs `dataDir`/`raw/` +
  `slack.db`, `ingestBind`, `build`, and
  `mcp-profiles.json` + `serve`. Today the
  per-role flags are documented only in the
  Configuration reference deep in the file.
- **Decision**: Add a short architecture
  section near the top that names the four
  v2 components and their hosts, with the
  data-flow arrow
  `collector -> POST /ingest -> raw/ ->
  build -> slack.db -> serve`. Follow with
  two setup sections (Collector host, Server
  host) that each list prerequisites,
  `init --role` invocation, `doctor` checks,
  and the relevant long-running command
  (`collect` on M1; `ingest`/`build`/`serve`
  on lap1). The detailed per-command
  reference already on main stays where it
  is; the new setup sections link to it.
- **Alternatives**: Single setup section
  with role branches (harder to follow;
  operators skim for their host). Two
  separate READMEs (splits discoverability).
- **Principle**: Composability First — each
  host is independently set up; docs mirror
  the deployment boundary.

### Decision 3 — MCP config example taken
from the landed `serve` docs

- **Context**: Agents on lap1 connect to
  `get-out serve` via opencode's
  `opencode.json`/`opencode.jsonc` `mcp`.
  `servers` key (MCP stdio, no URL). The
  example already in README (under Serve)
  shows the three flag forms and the
  precedence chain; operators still need a
  complete file they can paste.
- **Decision**: Add an MCP config example
  in the Server-host setup section
  (or adjacent) that shows an
  `opencode.json` `mcp.servers.get-out`
  entry for `get-out serve --profile herdr`,
  the `--db` override form, and the
  `--allowlist` debugging form. Cite the
  existing Serve/Per-Agent Profiles sections
  for the full precedence chain; do not
  duplicate the entire chain. Note that
  stdout is the MCP wire and stderr carries
  diagnostics/audit, and that audit
  persistence requires `2>>` redirection.
- **Alternatives**: Link to external opencode
  docs only (forces context switch). Embed
  the full precedence table again
  (duplication drift).
- **Principle**: Autonomous Collaboration —
  artifacts (`mcp-profiles.json`,
  `slack.db`) are described where the
  consumer (opencode agent) meets them.

### Decision 4 — AGENTS.md as a full
regeneration from the landed tree, not a
patch

- **Context**: AGENTS.md's structure is
  mechanically derived from feature plans;
  per-change doc updates already landed
  most of the v2 surface — the structure
  tree and commands list `pkg/build`,
  `pkg/ingest`, `pkg/mcpserver`, `pkg/push`,
  `pkg/tunnel` and `get-out build`/`ingest`/
  `serve`. Phase-0-era residue remains: the
  structure tree omits `pkg/store`, the
  config/ tree omits
  `config/mcp-profiles.json.example`,
  active-technologies entries describe the
  retired `auth login`/`export` surface,
  and Drive references survive as
  historical parentheticals.
- **Decision**: Regenerate the three
  AGENTS.md sections from the actual tree:
  `internal/cli/` (`collect.go`,
  `exitcodes.go`, `ingest.go`, `serve.go`,
  `status.go`), `pkg/` entries above plus
  retained `pkg/chrome`, `pkg/slackapi`,
  `pkg/rawrecord`, `pkg/collector`,
  `pkg/redact`, `pkg/ollama`,
  `pkg/secrets`, `pkg/config`; active
  technologies adding SQLite
  (`modernc.org/sqlite`) and the MCP SDK
  (`modelcontextprotocol/go-sdk`) with their
  landed versions; commands consolidating
  `get-out build`/`ingest`/`serve` with
  flags. Drop the Phase-0-era residue
  entirely. Preserve the
  governance/council/workflow
  sections unchanged.
- **Alternatives**: Minimal patch adding
  missing lines (leaves Phase-0-era
  framing and residue; inconsistent).
  Auto-generate via tooling
  (no tool exists; hand edit is small).
- **Principle**: Composability — agents
  reading AGENTS.md must see the true
  dependency surface for the code they
  will touch.

### Decision 5 — Constitution amendment:
four principles, archival of Phase 0,
version bump

- **Context**: The Governance clause says the
  constitution supersedes all decisions and
  that security and extraction changes need
  documentation and review. All feature
  changes require a documentation review.
  The four v2 principles map directly to
  landed code:
  - WORM raw JSONL tree: `pkg/ingest` is the
    sole writer; `raw/` is never mutated.
  - Redaction-before-push: `pkg/redact`
    enrichment before `pkg/push` over the
    SSH tunnel.
  - Read-only agent access: `pkg/mcpserver`
    opens the `View` read-only, no
    credentials, no writes.
  - Two-layer access control: OS user
    separation (collector vs server hosts)
    plus per-agent conversation allowlists
    (`mcp-profiles.json`, `--profile`,
    fail-closed, disallowed indistinguishable
    from missing).
- **Decision**: Replace superseded
  principles (VII Output Format, VIII Drive
  Integration, and the superseded Technical
  Constraints / Project Structure)
  with the four v2 principles as normative
  sections, retaining I Session-Driven
  Extraction only insofar as it describes the
  collector's browser session (Chrome CDP)
  — or reframe it as Collector Extraction
  with the same CDP contract. Keep IV-VI
  (concurrency/checkpoint, security) with v2
  framing (checkpoint is
  `collector-state.json`; security includes
  loopback-only ingest, HTTPS ingest
  endpoint, traversal guards, owner-only
  `0600` access config). Update Technical
  Constraints and Project Structure to the
  landed tree. Bump Version to 2.0.0 (major:
  principle replacement) and set Last
  Amended to this change's merge date with
  issue #34.
- **Alternatives**: Append the four
  principles as an addendum without retiring
  old sections (leaves contradictory
  normative text). Bump minor only (a major
  principle replacement warrants a major).
- **Principle**: The constitution is the
  highest-authority document; its amendment
  is the mechanism that makes the v2
  principles auditable.

## Risks / Trade-offs

- **Doc drift after future phases** — later
  phases (e.g., new `collect` flags, new MCP
  tools) could ship without updating the new
  overview. Mitigation: tasks include a
  Review Checklist and contributor guidance;
  the per-command reference stays the
  authoritative detail, the overview stays
  short and cross-links to it.

- **README growth** — the file is already
  864 lines. Added overview + per-role setup
  adds length. Mitigation: new sections are
  concise, reuse existing detail via links,
  and the Drive banner is demoted rather
  than expanded.

- **Constitution wording bikeshed** — the
  four principles could be phrased many
  ways. Mitigation: take the wording from
  the landed code's own contracts (`ingest`
  is sole writer, `redact` before `push`,
  `View` is read-only, two-layer allowlist
  with fail-closed semantics) rather than
  inventing new language.

- **No runtime validation** — doc edits
  cannot be tested with `go test`.
  Mitigation: tasks include a markdown lint/
  link check and a manual review step; CI
  still gates on `go vet`/`go test`.
<!-- scaffolded by uf vdev -->
