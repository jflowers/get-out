<!-- originating_issue: 19 -->

## Why

v2 stops exporting to Google Drive entirely. The
Drive path brings OAuth setup (credentials.json,
token.json, OS keychain storage), a second
cross-link pass that rewrites every doc to resolve
forward Slack links, and an 8 MB JSON checkpoint
index rewritten on each checkpoint. None of these
serve agent access to Slack archives.

The v2 architecture (epic #18) replaces the Drive
sink with a local collector pipeline:
append-only JSONL on lap1, a rebuildable SQLite +
FTS5 cache, and a read-only MCP server. Removing
the Drive layer first unblocks the collector work
and eliminates the OAuth, cross-link, and Drive
quota failure modes.

Existing Docs already in Drive are out of scope;
deleting them is the owner's decision, not this
project's.

## What Changes

Delete all Google Drive/Docs integration and its
consumers:

- `pkg/gdrive/` — auth, client, folder, docs (and
  tests)
- `pkg/exporter/docwriter.go` and `structure.go` —
  Drive doc creation, batching, cross-link
  resolution, folder hierarchy
- `pkg/exporter/mdwriter.go` and `mdfile.go` —
  markdown/Dewey local-export layer (explicitly
  out of scope for v2)
- `internal/cli/auth.go` — `auth login` and
  `auth status` OAuth commands
- `export`, `list`, `discover`, `service
  install/uninstall` CLI commands and their helpers
  (replaced by `collect`, `status`, and MCP in
  subsequent v2 changes)
- Google OAuth scopes, `credentials.json` and
  `token.json` handling (local `~/.get-out/credentials.json`,
  `token.json` and OS keychain entries become orphaned; user SHOULD
  delete them — not auto-deleted per Non-Goals; `doctor` warns and
  `init` migration note guide cleanup, no new path traversal introduced —
  path validation deferred to #20-#27), Drive cross-link
  resolution, and the Drive-backed checkpoint index
- Unused Google dependencies in `go.mod` followed
  by `go mod tidy` (google.golang.org/api/drive,
  docs, oauth2, and transitive deps no longer
  referenced)

Keep for downstream v2 work: `pkg/chrome/`,
`pkg/slackapi/`, `pkg/ollama/`, `pkg/secrets/`,
and the useful parts of `pkg/parser/` (mrkdwn
conversion not coupled to Docs). `pkg/exporter/sensitivity.go`
and `sensitivity_test.go` are deleted with the markdown/Dewey layer
(they have no caller after `exporter.go` Drive loop removal;
reintroduced with JSONL enrichment in #22).

Update documentation and project contract:

- `README.md` and `AGENTS.md` no longer describe
  Drive export, OAuth setup, or Drive folder
  configuration
- `.specify/memory/constitution.md` principles VII
  (Output Format) and VIII (Google Drive
  Integration) are retired in this change; the v2
  collector/archive contract is documented in a
  companion update (tracked as #34)
- `go.mod` reflects the reduced dependency set

## Capabilities

### New Capabilities

- _None in this change_ — this change is a pure
  removal. v2 collection (`collect`, `ingest`,
  `build`, `serve`) is introduced by subsequent
  changes (#20-#27).

### Modified Capabilities

- `project-docs`: README, AGENTS.md, and
  constitution are updated to describe the local
  archive sink instead of Google Drive.
- `dependency-set`: `go.mod`/`go.sum` are trimmed to
  remove google.golang.org/api and related OAuth
  deps.
- `config-surface`: `credentials.json`,
  `token.json`, and Drive folder-id settings are no
  longer read or documented.

### Removed Capabilities

- `drive-export`: Creating and updating Google Docs
  in Drive, including OAuth authentication, folder
  creation, and Drive/Docs API calls.
- `drive-cli-auth`: `auth login` and `auth status`
  commands and the OAuth browser flow they invoke.
- `cross-link-resolution`: Second-pass rewriting of
  every exported doc to replace Slack URLs with
  Drive doc links.
- `drive-checkpoint-index`: 8 MB JSON checkpoint
  index on Drive; replaced by the JSONL/SQLite
  contract in later changes.
- `export-commands`: `export`, `list`, and
  `discover` commands (and `service
  install/uninstall` where present) as currently
  implemented against Drive.
- `markdown-export`: `mdwriter`/`mdfile` local
  markdown export path.

## Impact

Affected areas:

- `pkg/gdrive/**` — deleted
- `pkg/exporter/docwriter.go`, `structure.go`,
  `mdwriter.go`, `mdfile.go` (and their tests) —
  deleted
- `internal/cli/auth.go`, `export.go`, `list.go`,
  `discover.go`, `service.go` (where present) —
  deleted
- `pkg/config/` — Drive-related fields removed from
  settings types
- `go.mod`/`go.sum` — Google API deps removed
- `README.md`, `AGENTS.md`,
  `.specify/memory/constitution.md` — Drive
  references removed or replaced with v2 contract
- Tests — Drive-dependent tests are removed; shared
  test helpers that only served Drive tests are
  removed

Not affected:

- Chrome/CDP session management, Slack API
  extraction, Ollama/Granite Guardian filtering,
  secrets abstraction, and mrkdwn parsing retain
  their current behavior.
- Existing Google Docs already stored in Drive
  remain untouched.

Breaking change: any workflow that invoked
`get-out export`, `auth login`, `list`, or
`discover` will fail after this change until the
replacement `collect` pipeline lands. This is
intentional for the v2 Phase 0 cutover and is
coordinated under epic #18.

## Constitution Alignment

Assessed against the Unbound Force org constitution.

### I. Autonomous Collaboration

**Assessment**: PASS

This change removes runtime coupling to Google Drive
and OAuth. The Drive path required shared external
state (Drive folder hierarchy, checkpoint index JSON
in Drive) that acted as implicit coupling between
export runs. The successor JSONL + SQLite contract
uses well-defined, self-describing local artifacts
(raw JSONL as source of truth, rebuildable SQLite
cache) with no runtime dependency on an external
service's mutable state. No new cross-system
coupling is introduced.

### II. Composability First

**Assessment**: PASS

Removing Drive makes the binary more composable:
the Google API client, OAuth, and Docs formatting
deps are eliminated, shrinking the mandatory
dependency set and install surface. `pkg/chrome`,
`pkg/slackapi`, `pkg/ollama`, `pkg/secrets`, and
`pkg/parser` remain independently usable. No new
mandatory dependency is added; subsequent v2 work
adds storage back through local packages.

### III. Observable Quality

**Assessment**: PASS

The Drive path's observable output was Google Docs
in a user's Drive — not machine-parseable and
without stable provenance for agents. The local
archive contract it enables (append-only JSONL with
provenance per record, then SQLite/FTS5) is
explicitly designed for machine-parseable output.
This change preserves the progress/status callbacks
needed for observability; the status surface is
redefined in the following changes rather than
removed silently.

### IV. Testability

**Assessment**: PASS

Drive integration required live Google API
credentials and was the dominant source of
non-hermetic tests and integration-only coverage.
Deleting it reduces the set of components that can
only be tested against external services. Pure
logic (mrkdwn parsing, config, rate limiting) that
is currently testable in isolation is retained.
No new untestable surface is introduced.

### V. Concurrency & Resilience

**Assessment**: PASS with explicit Phase 0 waiver — The Drive-backed checkpoint index (`pkg/exporter/index.go`, 8 MB JSON on Drive) is deleted with no interim checkpoint. This creates a temporary window with no resume capability, which is explicitly deferred to the v2 JSONL/SQLite contract in follow-on changes (#20-#27) per Design Non-Goals and approved as Phase 0 interim waiver. No silent data loss is introduced: `export` no longer exists after deletion so no in-flight export can lose data, `status` reports checkpoint unavailable with deterministic output per DR-FR-009 Scenario 2, and future `collect` will implement checkpoint per Constitution V then.

### VI. Security First

**Assessment**: PASS — Deleting `pkg/gdrive/auth.go` and OAuth handling removes the long-lived Google refresh-token surface. Existing `~/.get-out/credentials.json`, `token.json` (0600) and OS keychain entries become orphaned and are not auto-deleted (deleting user files is out-of-scope per Non-Goals); users SHOULD delete them and are guided by `doctor` warning, `init` migration note, and README breaking-change migration guidance (tasks 4.2-4.3 cover migration note, doctor check, and CLI help cleanup). No new credential persistence is added, no new local path handling is introduced, and no hard-coded secrets remain.

### VII. Output Format

**Assessment**: RETIRED — "All exported messages MUST be uploaded as Google Docs" is removed in this change. The v2 local archive contract (JSONL/SQLite/MCP) is introduced separately (tracked as #34).

### VIII. Google Drive Integration

**Assessment**: RETIRED — "Google Drive API MUST be used" is removed in this change. No Drive/Docs API calls remain; see VII for replacement.

### IX. Documentation Maintenance

**Assessment**: PASS — README, AGENTS.md, and constitution are updated in this change (tasks 4.2-4.3) to remove Drive export documentation and mandate. Website docs update is an implementation gate filed during implementation.

<!-- scaffolded by uf vdev -->
