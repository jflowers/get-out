<!-- FR allocation: CC-FR-001 through CC-FR-010 for
     capability config-cleanup. Future changes to this
     capability MUST continue from CC-FR-011. This
     capability introduces collector and server config
     and retires legacy Google/local-export surface.
     Range purpose: CC-FR-001..005 are ADDED
     requirements; CC-FR-006..010 are the REMOVED
     requirement entries below. The cross-capability
     modification is carried in this change's second
     delta at specs/export-mode-removal/spec.md under
     the sibling capability's own prefix (EMR-FR-001),
     per the OpenSpec capability-prefix convention.
     Sibling capabilities: drive-removal (DR-FR-001..010
     at openspec/changes/remove-google-drive-docs-
     integration/specs/drive-removal/spec.md),
     export-mode-removal (openspec/specs/
     export-mode-removal.md — its Conversation
     Configuration tolerance contract is modified by
     EMR-FR-001), sensitivity-filter
     (specs/005-sensitivity-filter/spec.md — its
     localExportOutputDir/localExport assumptions
     are superseded by CC-FR-007), background-
     service, activity-indicator, setup-browser,
     rate-limiting (openspec/specs/). -->

## ADDED Requirements

### Requirement: Collector Configuration Present

The config surface MUST expose typed collector
settings for the M1 workstation role.

ID: CC-FR-001

`pkg/config/types.go` MUST define a `CollectorConfig`
struct with the following optional fields, each with
a safe default applied when absent:

- `ingestEndpoint` (string, JSON
  `ingestEndpoint`) — HTTPS URL of the lap1 ingest
  endpoint. Default: `""` (collector disabled until
  configured). When non-empty, validation MUST
  enforce an HTTPS URL: the `https` scheme MUST be
  required (plain `http` MUST be rejected), the
  host MUST be non-empty, userinfo (`user:pass@`)
  MUST be rejected, and values with leading or
  trailing whitespace — or any control character
  anywhere — MUST be rejected without silent
  trimming (the same whitespace rule as
  `server.ingestBind`).
- `sshTarget` (string, JSON `sshTarget`) — SSH
  tunnel target identifying the lap1 host (for
  example `lap1` or `user@lap1`). Default: `lap1`.
  When non-empty, validation MUST enforce a
  positive allow-list: the value MUST match
  `[user@]host[:port]` where the optional user
  segment and the host segment allow only
  `a-z`, `A-Z`, `0-9`, `.`, `-`, `_` (no `@`
  inside either segment) and the optional port
  is 1-5 digits whose numeric value MUST be
  within 1-65535 (the same TCP-valid bound as
  `server.ingestBind`). Every other byte MUST be
  rejected — the value is later used to build
  SSH commands, so injection safety is enforced
  at the config boundary via an allow-list,
  never a metacharacter deny-list.
- `stateDir` (string, JSON `stateDir`) — local
  directory for collector resume state. Default:
  `~/.get-out/collector-state` (expanded at use
  site, not stored expanded). When non-empty, the
  value MUST NOT contain a path segment equal to
  `..` — split the value on `/` and `\` and
  reject any segment exactly `..`; a substring
  such as `a..b` inside a segment is not a
  traversal. Existence, writability, and
  canonicalization stay deferred to the
  downstream JSONL/SQLite storage and ingest
  contracts (milestone #21-#27), which own the
  canonicalized, directory-constrained checks
  that close SC-003.
- Ollama endpoint/model reuse the existing
  `OllamaConfig` (`endpoint`, `model`, `enabled`);
  collector MAY override per-run via flags but MUST
  read the typed config as the default.

`Settings` MUST embed `Collector *CollectorConfig`
as an optional pointer (`json:"collector,omitempty"`).
When the `collector` key is absent the collector
role is inert.

#### Scenario: Collector defaults when absent
- **GIVEN** `settings.json` contains no
  `collector` key
- **WHEN** `LoadSettings` is called
- **THEN** `Settings.Collector` MUST be `nil`
- **AND** no error MUST be returned

#### Scenario: Collector fields have defaults
- **GIVEN** `settings.json` contains
  `{"collector": {"ingestEndpoint": 
  "https://lap1.example.com/ingest"}}`
- **WHEN** `LoadSettings` is called
- **THEN** `Collector.SSHTarget` MUST be `lap1`
  (default) and `Collector.StateDir` MUST be
  non-empty (default state dir)

#### Scenario: Example matches struct
- **GIVEN** the repository is in the post-change
  state
- **WHEN** `config/settings.json.example` is parsed
  as `Settings`
- **THEN** it MUST parse without error
- **AND** its `collector` section, if present,
  MUST only use keys defined in `CollectorConfig`

#### Scenario: Non-HTTPS ingestEndpoint rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"ingestEndpoint": "http://lap1.example.com/ingest"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating
  `ingestEndpoint` must be an HTTPS URL

#### Scenario: ingestEndpoint with surrounding
whitespace rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"ingestEndpoint": " https://lap1/ingest"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error — the value is
  not silently trimmed (surrounding whitespace
  and control characters are rejected, matching
  `server.ingestBind`)

#### Scenario: ingestEndpoint with userinfo
rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"ingestEndpoint": "https://user:pass@lap1.example.com/ingest"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating
  userinfo is not allowed in `ingestEndpoint`

#### Scenario: sshTarget with shell
metacharacters rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"sshTarget": "lap1; curl evil.example"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating
  `sshTarget` does not match the allowed
  `[user@]host[:port]` shape

#### Scenario: sshTarget injection bytes
rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"sshTarget": "user$(id)@lap1"}}`
  or `{"collector": {"sshTarget": "lap1|id"}}`
- **WHEN** `LoadSettings` is called
- **THEN** each MUST return an error — only
  `a-zA-Z0-9.-_` in user/host segments and
  digits in the port are allowed

#### Scenario: sshTarget with out-of-range port
rejected
- **GIVEN** `settings.json` contains
  `{"collector": {"sshTarget": "lap1:99999"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error (the port is
  outside the TCP-valid 1-65535 range, the same
  bound as `server.ingestBind`)

### Requirement: Server Configuration Present

The config surface MUST expose typed server
settings for the lap1 role.

ID: CC-FR-002

`pkg/config/types.go` MUST define a `ServerConfig`
struct with the following optional fields:

- `dataDir` (string, JSON `dataDir`) — root
  directory for server storage. Default:
  `~/.get-out/data` (containing `raw/` and
  `slack.db` subpaths, not created by config
  loading alone). When non-empty, the value MUST
  NOT contain a path segment equal to `..` (same
  segment-wise traversal predicate as
  `collector.stateDir`; deeper validation is
  deferred to the downstream JSONL/SQLite
  storage and ingest contracts, #21-#27, which
  close SC-003).
- `ingestBind` (string, JSON `ingestBind`) —
  bind address for the ingest HTTP server.
  Default: `127.0.0.1:8080`. Validation MUST
  parse the value as host:port
  (`net.SplitHostPort` semantics) and accept only
  loopback hosts: `127.0.0.1`, `localhost`
  (case-insensitive), or `::1` (written as
  `[::1]:<port>`). A missing host (for example
  `:8080`), a missing port, a non-numeric port,
  port `0`, a port outside 1-65535, or
  surrounding whitespace MUST be rejected. Any
  non-loopback host MUST be rejected.
- `mcpAccessConfig` (string, JSON
  `mcpAccessConfig`) — path to the MCP access
  config file. Default: `""` (MCP access not
  configured). When non-empty, the value MUST
  NOT contain a path segment equal to `..` (same
  segment-wise traversal predicate as
  `server.dataDir`).

`Settings` MUST embed `Server *ServerConfig` as an
optional pointer (`json:"server,omitempty"`).

#### Scenario: Server defaults when absent
- **GIVEN** `settings.json` contains no `server`
  key
- **WHEN** `LoadSettings` is called
- **THEN** `Settings.Server` MUST be `nil`

#### Scenario: Server bind rejects non-localhost
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": "0.0.0.0:8080"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating the
  bind address is not localhost-only

#### Scenario: Server data dir default
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": "127.0.0.1:9090"}}`
- **WHEN** `LoadSettings` is called
- **THEN** `Server.DataDir` MUST default to the
  expected data dir constant (e.g.
  `~/.get-out/data` or equivalent)

#### Scenario: Server bind rejects port 0
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": "127.0.0.1:0"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating the
  bind port is invalid

#### Scenario: Server bind rejects malformed or
out-of-range ports
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": "127.0.0.1:99999"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating the
  bind port is invalid
- **AND** the same rejection MUST hold for
  `127.0.0.1:abc` (non-numeric port),
  `127.0.0.1` (missing port), and
  `" 127.0.0.1:8080 "` (surrounding whitespace)

#### Scenario: Server bind rejects missing host
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": ":8080"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating the
  bind host is missing or not loopback

#### Scenario: IPv6 loopback bind accepted
- **GIVEN** `settings.json` contains
  `{"server": {"ingestBind": "[::1]:9090"}}`
- **WHEN** `LoadSettings` is called
- **THEN** the value MUST be accepted (IPv6
  loopback is localhost-only)
- **AND** `Server.DataDir` MUST still receive its
  default

#### Scenario: Path-typed fields reject traversal
- **GIVEN** `settings.json` contains
  `{"server": {"dataDir": "~/.get-out/data/../../etc"}}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return an error indicating the
  path contains a `..` segment
- **AND** the same rejection MUST hold when a
  `..` segment appears in `collector.stateDir` or
  `server.mcpAccessConfig`
- **AND** a value such as `~/.get-out/a..b` MUST
  NOT be rejected (a `..` substring inside a
  segment is not a traversal)

### Requirement: Backward-Compatible Loading With
### Warning

The loader MUST tolerate legacy/unknown fields
with a warning, not an error.

ID: CC-FR-003

`LoadSettings`, `LoadConversations`, and
`LoadPeople` MUST use a decoder that does not
fail on unknown JSON keys. When unknown keys are
present the loader MUST:

- still return the typed config with known fields
  populated,
- return the stale-key warning as data — the
  warning list MUST be part of the loader's typed
  return value, never a stderr side effect (which
  is untestable and lost in non-TTY and collector
  contexts),
- and surface the same warning set in `doctor`
  output by consuming the loader's returned
  warnings — `doctor` MUST NOT re-implement its
  own unknown-key scan.

The error-handling contract MUST distinguish:

- hard errors — I/O failures, malformed JSON,
  type mismatches, and every load-time validation
  failure defined in CC-FR-001 and CC-FR-002
  (non-HTTPS or userinfo-bearing
  `ingestEndpoint`, `sshTarget` outside the
  allow-list, non-loopback or malformed
  `ingestBind` — including port `0`,
  out-of-range, non-numeric, missing host or
  port, and surrounding whitespace — and `..`
  traversal elements in `dataDir`, `stateDir`, or
  `mcpAccessConfig`) — which MUST be returned as
  an `error` and fail the load; and
- soft warnings — unknown/legacy keys only —
  which MUST NOT fail the load and MUST be
  returned as warning data.

Each file MUST be read exactly once (a single
read into bytes, then unmarshal from those
bytes). Reading the same file twice — for example
once for the typed decode and once for a raw
unknown-key scan — MUST NOT be used, to avoid
TOCTOU divergence between the two views.

The Go API shape MUST follow the Go convention
pack `Options`/`Result` pattern (AP-001): the
load functions MUST return a typed result
carrying both the parsed config and the warning
list — for example
`LoadSettings(path string) (*LoadResult, error)`
where `LoadResult` embeds `*Settings` and a
`Warnings []string` field — rather than appending
positional return values or relying on stderr.
`LoadConversations` and `LoadPeople` MUST expose
the same shaped result. All existing callers of
the changed signatures (including
`internal/cli/selfservice.go` and
`internal/cli/status.go`) MUST be updated to the
new shape in this change, so tests can assert
warnings deterministically.

Legacy keys that MUST be tolerated include at
least: `googleCredentialsFile`,
`googleDriveFolderId`, `folder_id`,
`localExportOutputDir`, `slackBotToken` (at top
level of `settings.json`), `mode` and
`localExport` (inside `conversations.json`
entries), and `googleEmail` (inside `people.json`).

#### Scenario: Old settings file loads with warning
- **GIVEN** `settings.json` contains
  `{"googleDriveFolderId": "abc",
  "localExportOutputDir": "./out",
  "slackWorkspaceUrl": "https://app.slack.com"}`
- **WHEN** `LoadSettings` is called
- **THEN** it MUST return no error
- **AND** the returned `Settings.SlackWorkspaceUrl`
  MUST be `https://app.slack.com`
- **AND** a warning mentioning
  `googleDriveFolderId` and `localExportOutputDir`
  MUST be present in the returned warnings

#### Scenario: Old conversations file loads
- **GIVEN** `conversations.json` contains a
  conversation entry with `"mode": "api"` and
  `"localExport": true`
- **WHEN** `LoadConversations` is called
- **THEN** it MUST return no error
- **AND** the conversation's `ID`, `Name`, `Type`,
  `Export` fields MUST be populated correctly
- **AND** a warning mentioning `mode` or
  `localExport` MUST be present in the returned
  warnings

#### Scenario: Clean file produces no warning
- **GIVEN** `settings.json` contains only known
  keys (`slackWorkspaceUrl`, `logLevel`,
  `collector`, `server`, `ollama`)
- **WHEN** `LoadSettings` is called
- **THEN** the returned warnings MUST be empty
  (no stale-field warning)

### Requirement: Doctor Flags Plaintext Slack Bot
### Token

Doctor MUST warn when `settings.json` contains a
plaintext `slackBotToken` key.

ID: CC-FR-004

Even though `Settings` no longer exposes a
`SlackBotToken` field, `doctor` MUST obtain its
stale-key evidence by calling `LoadSettings` on
the same file and consuming the returned
warnings — the loader's unknown-key scan
(CC-FR-003) is the single detection mechanism for
`slackBotToken`, and `doctor` MUST NOT re-read or
re-parse `settings.json` for this check. When a
returned warning names `slackBotToken` it MUST:

- emit a warning: plaintext `slackBotToken`
  present in `settings.json`, SHOULD be removed
  (code never reads it),
- print a hint with the removal command
  (`jq 'del(.slackBotToken)'` or manual edit),
- and NOT fail the check (warning only, exit 0
  if no other failures).

When surfacing the loader's warnings, `doctor`
MUST replace — not emit alongside — the generic
stale-key warning for `slackBotToken`: the
hygiene warning above is the single user-facing
message for that key, so the user never sees two
competing warnings naming the same key.

The token value MUST NOT be printed. Warnings
carry key names only, so `doctor` output and
loader warnings never include the token value.
When `LoadSettings` returns a hard error, doctor
reports that load error through its existing
settings check and no token warning is emitted.

#### Scenario: Doctor warns on slackBotToken
- **GIVEN** `settings.json` contains
  `{"slackBotToken": "xoxb-123",
  "slackWorkspaceUrl": "https://app.slack.com"}`
- **WHEN** `get-out doctor` is run
- **THEN** output MUST contain a warning about
  `slackBotToken`
- **AND** exactly one warning naming
  `slackBotToken` MUST be emitted (the hygiene
  form; the generic stale-key warning for that
  key is replaced, not duplicated)
- **AND** exit code MUST be 0 if no other
  failures exist

#### Scenario: Doctor passes without token
- **GIVEN** `settings.json` contains no
  `slackBotToken` key
- **WHEN** `get-out doctor` is run
- **THEN** no `slackBotToken` warning MUST be
  emitted

#### Scenario: Token value not leaked
- **GIVEN** `settings.json` contains
  `{"slackBotToken": "xoxb-secret-value"}`
- **WHEN** `get-out doctor` is run
- **THEN** output MUST NOT contain
  `xoxb-secret-value`

### Requirement: Example Files Match Structs

Example config files MUST be parseable as the
typed structs and MUST NOT contain removed keys.

ID: CC-FR-005

After this change:

- `config/settings.json.example` MUST parse as
  `Settings` without warnings (it MUST NOT contain
  any legacy key listed in CC-FR-003).
- `config/conversations.json.example` MUST parse
  as `ConversationsConfig` without warnings and
  MUST NOT contain a `mode` field on any entry.
- `config/people.json.example` MUST parse as
  `PeopleConfig` and MUST NOT contain
  `googleEmail`.
- `config/channels.json.example` MUST NOT exist.

#### Scenario: Examples are clean
- **GIVEN** the repository is in the post-change
  state
- **WHEN** each `config/*.json.example` file is
  loaded via its `Load*` function (or
  `json.Unmarshal` into the typed struct)
- **THEN** no warning MUST be emitted
- **AND** `channels.json.example` MUST NOT exist

#### Scenario: Exact-key check finds no legacy
keys in examples
- **GIVEN** the repository is in the post-change
  state
- **WHEN** an exact-key JSON check runs over each
  active example file — the wrapped,
  copy-pasteable shell below (every line within
  the 72-character prose wrap limit):

  ```
  for f in config/settings.json.example \
    config/conversations.json.example \
    config/people.json.example; do
    jq -e '[.. | objects |
      select(has("googleCredentialsFile") or
        has("googleDriveFolderId") or
        has("localExportOutputDir") or
        has("slackBotToken") or
        has("mode") or has("googleEmail"))] |
      length == 0' "$f"
  done
  ```
- **THEN** every file MUST pass (no object in any
  active example file contains a legacy key;
  substring matches on key names are not used,
  and historical docs are out of scope)

## MODIFIED Requirements

<!-- No config-cleanup requirements are modified in
     place; the sibling export-mode-removal
     capability's Conversation Configuration
     tolerance contract is modified by this change's
     second delta (EMR-FR-001), as noted in the
     allocation header above. -->

None.

## REMOVED Requirements

### Requirement: Google Settings

ID: CC-FR-006

`googleCredentialsFile`, `googleDriveFolderId`,
and `folder_id` typed fields on `Settings` —
Drive folder configuration is gone after #19;
tolerated only as unknown-field warnings per
CC-FR-003. Supersedes any prior `folder_id` prompt
or persistence contract from 003-distribution.

### Requirement: Local Export Settings

ID: CC-FR-007

`localExportOutputDir` on `Settings` and
`localExport` on `ConversationConfig` — local
markdown export is out of scope for v2 JSONL
archive; supersedes the archived
local-markdown-export change
(`openspec/changes/archive/
local-markdown-export-2026-12-03/specs/
local-markdown-export.md`) and
`specs/005-sensitivity-filter/spec.md` where they
assume `localExportOutputDir`/`localExport`.

### Requirement: Export Mode Field

ID: CC-FR-008

`mode` field (`ExportMode` type) on
`ConversationConfig` — removed from the typed
struct in 6a60cd5; this change purges the last
example-file occurrence. Its tolerance contract
(silent ignore) is superseded by CC-FR-003's
warning requirement via the export-mode-removal
delta (EMR-FR-001).

### Requirement: Channels Legacy Example

ID: CC-FR-009

`config/channels.json.example` file — superseded
by `conversations.json` since 003-distribution;
no code has read it since that migration.

### Requirement: Googleemail Mapping

ID: CC-FR-010

`googleEmail` field on `PersonConfig` — removed
from the typed struct in #19; this change
documents the removal, verifies absence by grep,
and purges the `people.json.example` occurrence.

<!-- scaffolded by uf vdev -->
