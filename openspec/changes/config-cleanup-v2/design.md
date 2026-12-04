## Context

After #19 the `Settings` struct retains one
Drive field (`FolderID`/`folder_id`) for a
migration warning that no code ever emits, while
`settings.json.example` still advertises
`googleCredentialsFile`, `googleDriveFolderId`,
`localExportOutputDir`, and a plaintext
`slackBotToken` that no loader reads.
`conversations.json.example` still shows a `mode`
field whose `ExportMode` type was deleted in
6a60cd5, and the legacy
`config/channels.json.example` duplicates
`conversations.json` with an older schema
(`displayName` + `shareMembers` on a channels
array). `PersonConfig.GoogleEmail` is similarly
dead after Drive sharing removal.

Downstream v2 work (#21-#27) needs typed
collector and server config now, so that env-var
sprawl does not accrete. The design must add
those settings without introducing runtime
behavior — this change is config surface only;
the collector `collect` loop, ingest HTTP
handler, and MCP server are wired later. Existing
installs with stale keys MUST keep loading.

Proposal constitution alignment (all PASS) found
this cleanup strengthens composability and
observable quality by shrinking mandatory surface
and turning silent ignores into warnings.

## Goals / Non-Goals

### Goals

- Delete every legacy config field that exists
  only to serve Drive or the out-of-scope local
  markdown export, verified by `grep -r` over
  `pkg/config` and `config/*.example`.
- Add typed `CollectorConfig` and `ServerConfig`
  with safe defaults and load-time validation
  (localhost-only bind with port validation,
  HTTPS URL shape for ingest endpoint, sshTarget
  shape, `..` traversal guard on path fields) —
  each rule grounded in a CC-FR-001/CC-FR-002
  scenario.
- Keep `LoadSettings`/`LoadConversations` green
  on old files: unknown keys produce a warning
  listing stale names, never an error.
- Make `doctor` surface plaintext
  `slackBotToken` as a warning with remediation
  and without leaking the value.
- Leave `config/*.json.example` exactly matching
  the structs, so `go test` can load them as
  fixtures.
- Leave the build green on `go build ./...`,
  `go vet ./...`, `go test -race -count=1 ./...`.

### Non-Goals

- Running the collector, ingest server, or MCP
  server — only the typed config and defaults are
  added; flag parsing and wiring are #21-#27.
- Creating `raw/`, `slack.db`, or state
  directories — loaders return paths, callers
  create them.
- Validating that `dataDir` or `stateDir` exist,
  are writable, or are canonicalized — deeper
  path validation is deferred to the JSONL/SQLite
  contract (same deferral as #19); the load-time
  `..` traversal rejection IS in scope (SC-003).
- Auto-migrating or deleting user files — stale
  keys are warned, not rewritten; user deletes
  them manually.
- Reintroducing markdown export or sensitivity
  filtering — out of scope; `OllamaConfig`
  remains but is not coupled to collector in this
  change.

## Decisions

### D1 — Delete fields entirely, not deprecate

**Decision**: Remove `GoogleCredentialsFile`,
`GoogleDriveFolderID`, `FolderID` (`folder_id`),
`LocalExportOutputDir`, `LocalExport`/`mode`
handling, and `GoogleEmail` from the typed
structs. Stale keys are handled only by the
lenient unknown-field warning path, not by
retained struct fields.

**Rationale**: Retained deprecated fields would
keep dead code and make the `grep` acceptance
check impossible. Deletion guarantees the typed
contract matches the v2 surface and satisfies
Zero-Waste.

**Alternatives considered**: Keep deprecated
fields with `Deprecated` comments (as `FolderID`
is now). Rejected — it leaves the grep check
ambiguous and confuses new users copying examples.

**Constitution tie**: Composability First — dead
fields are mandatory surface for no consumer.

### D2 — Lenient loading via raw-map scan

**Decision**: `LoadSettings` reads the file once
into a byte slice, then unmarshals those same
bytes twice: once into
`map[string]json.RawMessage` to collect key names,
and once into the typed struct (which ignores
unknown keys by default). Any key not in the
known set is added to a warning. Same pattern for
`LoadConversations` (entries) and `LoadPeople` if
needed. The warnings are returned as data in a
typed `LoadResult` per Go pack AP-001 —
`LoadSettings(path) (*LoadResult, error)` where
`LoadResult` embeds `*Settings` and
`Warnings []string` — never a stderr side effect;
callers that want stderr output print the returned
warnings themselves.

**Rationale**: `DisallowUnknownFields` would turn
legacy files into hard errors, violating the
acceptance criterion. A raw-map scan preserves the
lenient `Unmarshal` behavior while surfacing names
for the warning, without reflection or a third-
party decoder.

**Consequence**: Tests MUST tolerate generic
unknown-field names (e.g. `orphanField`) so that
`grep -r "localExport"` verification does not get
false positives from test fixtures — established
pattern from PR #39.

**Constitution tie**: Observable Quality — stale
keys become machine-parseable warnings with the
exact names.

### D3 — Collector and Server as optional pointers

**Decision**: `Settings.Collector` and
`Settings.Server` are `*CollectorConfig` and
`*ServerConfig` with `json:"...omitempty"`. When
absent the pointers are `nil` and the role is
inert. Defaults are applied via `DefaultSettings`
and per-struct `applyDefaults` helpers, not via
JSON defaults. Collector reuses the existing
`OllamaConfig` type rather than duplicating
endpoint/model.

**Rationale**: Pointer+omitempty keeps the config
file minimal for users who only run one role
(M1 vs lap1). Defaults in code mean `settings.json`
can be `{}` and still produce a valid in-memory
config. Reusing `OllamaConfig` avoids divergent
Ollama settings.

**Open note**: `stateDir` default is
`~/.get-out/collector-state`; `dataDir` default is
`~/.get-out/data`. If lap1 provisioning prefers
`/var/lib/get-out`, that path is injected by the
provisioning change, not here — design records
both options.

**Constitution tie**: Autonomous Collaboration —
M1 and lap1 configs are independent artifacts;
neither requires the other's keys.

### D4 — Doctor detects slackBotToken from raw JSON

**Decision**: `checkPlaintextSlackToken` in
`internal/cli/selfservice.go` calls `LoadSettings`
and consumes the returned stale-key warnings —
the loader's unknown-key scan (D2) is the single
detection mechanism for `slackBotToken`. When a
warning names that key, doctor emits the hygiene
warning: `plaintext slackBotToken in
settings.json — code never reads it, SHOULD be
removed`, with the `jq` removal hint. It never
unmarshals into a token-holding struct, never
re-reads or re-parses `settings.json` for this
check, and never prints the value. Warning text
is deduplicated against the loader's own warning
so the user sees the hygiene form, not two
competing messages.

**Rationale**: The struct no longer has a token
field, but the loader's unknown-key scan already
surfaces the key name; a second raw scan in
doctor would duplicate I/O and produce divergent
remediation text (single-owner rule from review).
Not printing the value avoids leaking a
credential that may still be valid for a user's
workspace.

**Constitution tie**: Security First (and
Observable Quality) — hygiene warning is
observable without expanding secret surface.

### D5 — Example files pruned to match structs

**Decision**: `settings.json.example` contains
only `slackWorkspaceUrl`, `logLevel`, optional
`collector`/`server`/`ollama` sections with
placeholder values, and no Google/local-export
keys. `conversations.json.example` entries contain
`id`, `name`, `type`, `export`, `share`,
`shareMembers` only (no `mode`, no `localExport`).
`channels.json.example` is deleted.
`people.json.example` drops `googleEmail`.

**Rationale**: `Acceptance — Example files match
the structs` is verified by loading each example
via `Load*` in tests and by `grep` for legacy
keys over `config/`.

### D6 — No new path handling in this change

**Decision**: `dataDir`, `stateDir`, and
`mcpAccessConfig` are strings with one load-time
guard: a segment-wise traversal check — split the
value on `/` and `\` and reject any segment
exactly equal to `..` (a substring like `a..b`
inside a segment is not a traversal; minimal
guard per SC-003); existence, writability, and
canonicalization stay deferred to the downstream
JSONL/SQLite storage and ingest contracts
(#21-#27), which own the canonicalized,
directory-constrained checks that close SC-003.
`ingestBind` is validated as host:port with
`net.SplitHostPort` semantics — loopback hosts
only (`127.0.0.1`, `localhost` case-insensitive,
`[::1]`), port required and in 1-65535, missing
host/whitespace rejected.
`ingestEndpoint` is validated for the `https`
scheme, non-empty host, no userinfo, and no
surrounding whitespace or control characters
(matching the `ingestBind` whitespace rule).
`sshTarget` is validated against a positive
allow-list — `[user@]host[:port]` with user/host
segments limited to `a-zA-Z0-9.-_` (no `@`
inside segments) and a port within 1-65535; every
other byte is rejected, never a metacharacter
deny-list. No `filepath.Join`,
`MkdirAll`, or `0600`/`0755` handling is added
here. Every validation rule above is grounded in
a Given/When/Then scenario in CC-FR-001 or
CC-FR-002.

**Rationale**: #19 deferred deep path validation
to #20-#27 and reviewers accepted that scope;
this change adds only the minimal `..` rejection
so a poisoned settings.json cannot pre-position a
traversal path for the downstream consumers.
Host/port parsing and URL/sshTarget shape checks
are cheap parse-time validations that remove
ambiguity the ingest server (#22-#24) and
collector (#21) would otherwise inherit — the
review council flagged the unvalidated
network/exec inputs as injection vectors (SC-002,
SC-004).

## Risks / Trade-offs

- **Silent ignore becomes warning**: users who
  relied on a legacy key (e.g. `folder_id`) will
  now see a warning but no behavior change; they
  are told by the doctor stale-key warning (which
  carries the manual-removal hint) that removal
  is manual — `init` migration notes are
  intentionally unchanged in this change; the
  warning text is the communication channel.
- **Two-role config in one file**: `collector`
  and `server` in the same `settings.json` could
  confuse single-role installs; mitigated by
  making both optional and documenting role-
  specific sections in AGENTS.md/README — task
  4.1 makes the role note an explicit,
  grep-verifiable deliverable (the note linking to
  `config/settings.json.example` must exist after
  the change).
- **Test fixture grep noise**: stale-field
  tolerance tests MUST use generic `orphanField`
  names, not `localExport` or `googleDrive`,
  or the `grep` verification for removal will see
  false positives — documented in tasks and in
  learning `test-fixtures-20261204T125537`.
- **Ingest bind validation scope**: host and port
  are both validated (loopback-only, port 1-65535,
  `[::1]` accepted); `mcpAccessConfig` existence
  is not checked. Full ingest validation lands
  with the ingest server (#22-#24).
- **No auto-migration**: warnings only; users
  who ignore them carry stale keys indefinitely —
  acceptable for a Phase 0 cutover where existing
  Docs are out of scope.
