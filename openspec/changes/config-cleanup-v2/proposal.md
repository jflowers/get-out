<!-- originating_issue: 20 -->

## Why

`settings.json` still carries Google-era fields
(`googleCredentialsFile`, `googleDriveFolderId`, the
duplicate `folder_id`), a stale
`localExportOutputDir`, and a plaintext
`slackBotToken` that no code path reads. After
#19 removed Drive/Docs integration these keys are
dead surface that misleads users copying
`*.json.example` and inflates the config contract.

The v2 archive (epic #18) needs the config
surface to describe the collector/ingest
pipeline instead: an M1 collector that pulls
from Slack and posts to an ingest endpoint,
and a lap1 server that stores raw JSONL/SQLite
and serves MCP. No typed settings exist for
either role today, so downstream changes would
be forced to invent ad-hoc env vars or flags.

Cleaning the config now unblocks #21-#27 and
removes a plaintext-token footgun in one
reviewable step. Old `~/.get-out/settings.json`
files MUST keep loading with warnings, not
errors, so existing installs are not broken.

## What Changes

- **Strip dead fields from `pkg/config/types.go`:**
  remove `GoogleCredentialsFile`,
  `GoogleDriveFolderId`, `FolderID` (`folder_id`),
  `LocalExportOutputDir`, `SlackBotToken` handling,
  `ConversationConfig.LocalExport`, `ExportMode`
  `mode`, and `PersonConfig.GoogleEmail` (already
  partially removed in #19; this change finishes
  the sweep verified by grep).
- **Prune examples:** update
  `config/settings.json.example`,
  `config/conversations.json.example`, and
  `config/people.json.example` to match the
  structs (dropping `googleEmail` from
  `people.json.example`); delete the legacy
  `config/channels.json.example` (superseded by
  `conversations.json`); remove the unused `mode`
  field from conversation examples.
- **Add collector settings (M1 workstation):**
  typed `CollectorConfig` with ingest endpoint URL,
  SSH tunnel target (`lap1` host), and local state
  directory for collector resume; Ollama
  endpoint/model are reused from the existing
  top-level `OllamaConfig` (no per-collector
  duplication).
- **Add server settings (lap1):** typed
  `ServerConfig` with data directory (containing
  `raw/` and `slack.db`), ingest bind address
  locked to localhost, and MCP access config path.
  These fields are optional with safe defaults.
- **Backward-compatible loading:** `LoadSettings`
  and `LoadConversations` tolerate unknown fields
  via a lenient decoder, collect their names, and
  emit a warning listing stale keys so the user
  can clean them up. No error is returned for
  legacy files.
- **Doctor hygiene check:** `doctor` surfaces the
  loader's stale-key warning for `slackBotToken`
  as a dedicated hygiene warning recommending
  removal (the loader's unknown-key scan is the
  single detection mechanism), without failing
  the check.

Depends on #19 (merged). No new credential
persistence is added; no path traversal is
introduced — load-time validation rejects `..`
path elements in the new dir fields, and deeper
path validation (existence, writability,
canonicalization) is deferred to the
collector/ingest contracts (#21-#27).

## Capabilities

### New Capabilities
- `collector-config`: Typed collector settings
  for M1 — ingest endpoint, SSH tunnel target
  (`lap1`), and state directory; Ollama
  endpoint/model are reused from the existing
  top-level `OllamaConfig`.
- `server-config`: Typed server settings for
  lap1 — data directory, ingest bind address
  (localhost-only), and MCP access config path.
- `orphan-field-warning`: Loader warns on
  unknown/stale fields instead of failing.
- `secret-hygiene-doctor`: Doctor warns on
  plaintext `slackBotToken` in settings.json.

### Modified Capabilities
- `config-surface`: `pkg/config/types.go` and
  `pkg/config/config.go` now expose only v2-relevant
  fields; legacy Google/local-export fields are
  no longer part of the typed contract.
- `config-examples`: `config/*.json.example`
  files are trimmed to match the new structs.
- `doctor-checks`: Doctor gains the
  `slackBotToken` plaintext warning and retains
  orphaned Drive credential warnings.

### Removed Capabilities
- `google-settings`: `googleCredentialsFile`,
  `googleDriveFolderId`, `folder_id` — Drive
  folder configuration is gone with #19.
- `local-export-settings`: `localExportOutputDir`
  and per-conversation `localExport`/`mode`
  flags — local markdown export is out of scope
  for the v2 JSONL archive.
- `channels-example`: `channels.json.example`
  legacy file — superseded by
  `conversations.json` since 003-distribution.
- `googleemail-mapping`: `PersonConfig.GoogleEmail`
  — Drive sharing address mapping is unused.

## Impact

Affected:

- `pkg/config/types.go` — struct definitions and
  defaults
- `pkg/config/config.go` — loaders with
  unknown-field warning collection
- `pkg/config/config_test.go` — updated to cover
  new fields and orphan tolerance
- `config/*.json.example` — pruned to match structs
  (`settings.json.example`,
  `conversations.json.example` edited;
  `channels.json.example` deleted)
- `internal/cli/selfservice.go` — doctor gains
  `slackBotToken` warning; init migration note
  unchanged
- `internal/cli/status.go` — caller updated to
  the new `LoadSettings` result shape (CC-FR-003)
- `README.md`, `AGENTS.md` — legacy field
  references removed (README.md verifiably still
  documents `mode` and `slackBotToken` today);
  a brief role note for the optional
  `collector`/`server` sections is added, linking
  to `config/settings.json.example`

Not affected:

- `pkg/chrome/`, `pkg/slackapi/`,
  `pkg/ollama/`, `pkg/secrets/`, `pkg/parser/`
  — retain current behavior
- OAuth/token handling — already removed in #19;
  no new secret paths added here
- JSONL/ingest/collector implementation — typed
  config only; runtime wiring is #21-#27

Breaking surface is limited to typed removal
with runtime tolerance: old files still load.

## Constitution Alignment

Assessed against the Unbound Force org
constitution and `.specify/memory/constitution.md`.

### I. Autonomous Collaboration

**Assessment**: PASS

This change removes implicit coupling to a retired
external service (Drive) that left stale keys in
the shared config artifact. The new collector and
server settings are self-describing, file-scoped
artifacts with no runtime coupling between
heroes; each side reads only its own section.
No cross-hero network call is added.

### II. Composability First

**Assessment**: PASS

The config package remains independently usable
and gains no mandatory dependencies. New fields
are optional with safe defaults; downstream v2
work can depend on the typed structs without
pulling in collector or server runtime deps.
Dead fields and the legacy `channels.json`
example are deleted, shrinking mandatory surface.

### III. Observable Quality

**Assessment**: PASS

Old files produce a machine-parseable warning
listing stale keys instead of a silent ignore or
a hard error, preserving provenance of the
migration. Doctor emits a warning with the exact
key and remediation for `slackBotToken`. New
example files match the structs exactly, so the
observable contract is verifiable by
`diff`/`go vet` and by loading the examples in
tests.

### IV. Testability

**Assessment**: PASS

Config loading remains pure file I/O with no
external service. Backward-compat tolerance and
the `slackBotToken` doctor check are testable via
temp-file fixtures and captured output, without
Chrome/Slack/Ollama. Tasks include table-driven
tests for stale-field warnings and for the new
collector/server defaults.

## Decision Notes

- **Collector `stateDir` default**: chosen as
  `~/.get-out/collector-state` to stay inside the
  existing config home rather than a system temp
  dir; revisit if lap1 vs M1 state needs
  separation.
- **Server `dataDir` default**: `~/.get-out/data`
  (or `/var/lib/get-out` when running as service)
  — actual service path is deferred to the lap1
  provisioning change; design records the option.
- **Ingest bind address lock**: `127.0.0.1:0` is
  rejected; only loopback hosts (`127.0.0.1`,
  `localhost`, `[::1]`) with an explicit port in
  1-65535 are accepted — remote exposure is
  intentionally out of scope.
- **Ollama reuse**: collector reuses the existing
  `OllamaConfig` type for endpoint/model; no new
  duplication is introduced.

<!-- scaffolded by uf vdev -->
