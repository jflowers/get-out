# Feature Specification: Role-Aware CLI for v2
# Collector and Server

**Feature Branch**: `007-v2-cli-roles`  
**Created**: 2026-12-05  
**Status**: Draft  
**Input**: User description: "Update init, doctor, status for v2
roles"  
**Originating Issue**: jflowers/get-out#26  
**Epic**: jflowers/get-out#18 — get-out v2: Slack archive for AI
agents  
**Depends On**: jflowers/get-out#20 (closed as
020-config-cleanup-v2) — CollectorConfig and ServerConfig surface
in pkg/config/types.go and config/settings.json.example  
**Change Type**: Speckit — tactical slice (CLI self-service
surface only; no collector or ingest logic)

## Context and Scope

This spec covers ONLY issue #26 — updating the three
self-service CLI commands `init`, `doctor`, and `status` for the
v2 two-role model introduced in #20.

The v2 model has two roles: `collector` (M1 workstation that
pulls from Slack via Chrome CDP and pushes to lap1 ingest) and
`server` (lap1 host that stores `raw/` and `slack.db` and
serves MCP). Settings carry optional `collector` and `server`
sections; an absent section means that role is inert. Validation
rules for the new sections (HTTPS `IngestEndpoint`, SSH
`SSHTarget` allow-list, loopback-only `IngestBind`, `..`
traversal guard) are already landed in #20. This change does
NOT re-spec them — it consumes them.

Out of scope (epic siblings): the collector run itself (#23),
ingest receiver (#24), SQLite build (#28/#29), MCP server
(#30-#32), embeddings (#33), and redaction. This change also
does NOT add new config fields — only the CLI that writes and
diagnoses the fields #20 defined.

A decision on `setup-browser` is recorded in this spec (see
Decision Record).

## User Scenarios & Testing *(mandatory)*

### User Story 1 — Init Asks Role and Writes Correct
### Settings (Priority: P1)

A new user installs get-out on either host and runs
`get-out init`. The command asks which role this host fills —
collector (M1) or server (lap1) — then writes the matching
section to `settings.json` with validated values and leaves the
other role absent.

**Why this priority**: Without role-aware init, a user cannot
produce a valid v2 config. Every later command (`collect`,
`ingest`, `doctor`, `status`) depends on settings matching the
host's role. This is the entry gate for both roles.

**Independent Test**: Can be fully tested by running
`get-out init --role collector` with a temp config dir, then
verifying `settings.json` contains a `collector` section that
passes `Settings.Validate` and contains no `server` section;
repeat for `--role server`.

**Acceptance Scenarios**:

1. **Given** an empty config dir, **When** the user runs
   `get-out init` interactively and chooses "collector",
   **Then** the command prompts for `slackWorkspaceUrl`,
   `collector.ingestEndpoint`, `collector.sshTarget`, and
   `collector.stateDir`, validates each value per #20 rules,
   and writes `settings.json` with a `collector` section and
   no `server` section.

2. **Given** an empty config dir, **When** the user runs
   `get-out init` interactively and chooses "server",
   **Then** the command prompts for `slackWorkspaceUrl`,
   `server.dataDir`, `server.ingestBind`, and
   `server.mcpAccessConfig`, validates each value per #20
   rules, and writes `settings.json` with a `server` section
   and no `collector` section.

3. **Given** a terminal that is not interactive,
   **When** the user runs
   `get-out init --role collector --ingest-endpoint URL`,
   **Then** the command writes the same `collector` section
   without prompting and exits 0 when validation passes.

4. **Given** `settings.json` already contains a `collector`
   section, **When** the user runs `get-out init --role server`,
   **Then** the command preserves the existing `collector`
   section, adds the `server` section, and writes the merged
   file (both roles present is valid).

5. **Given** any prior `settings.json`, **When** the user
   re-runs `get-out init` and selects a role already present,
   **Then** the command shows current values as defaults,
   allows keeping or changing them, and overwrites only the
   chosen role's section.

---

### User Story 2 — Doctor Diagnoses Collector Health
### (Priority: P1)

A collector operator runs `get-out doctor` on M1 to confirm
the host can collect. The command detects the active role is
`collector` and runs the six collector checks, reporting
pass/warn/fail per check with remediation hints.

**Why this priority**: Collector health is the most common
pre-flight failure (Chrome not running, Slack logged out,
token expired, SSH tunnel down). Without role-aware doctor,
the operator gets irrelevant server checks or misses the SSH
and ingest checks entirely.

**Independent Test**: Can be fully tested with fakes and a
temp config: seed `settings.json` with a `collector` section,
stub Chrome reachability, Slack tabs, token validation, Ollama
reachability, SSH dial, and ingest health, then verify the
six collector checks produce the expected pass/fail output.

**Acceptance Scenarios**:

1. **Given** the config has a `collector` section,
   **When** the user runs `get-out doctor`,
   **Then** the command runs collector checks and does not run
   server-only checks (`dataDir` writable, `slack.db` fresh,
   MCP config).

2. **Given** collector role, **When** Chrome debug port
   (from `--chrome-port` or default) is reachable,
   **Then** doctor reports pass for "Chrome debug port" and
   proceeds to Slack tab and token checks.

3. **Given** collector role and Chrome is reachable,
   **When** a Slack tab for `slackWorkspaceUrl` exists,
   **Then** doctor reports pass for "Slack tab"; when none
   exists, it reports warn/fail with a hint to open Slack in
   Chrome.

4. **Given** collector role and a Slack session is present,
   **When** Slack `auth.test` (via browser credential path)
   succeeds, **Then** doctor reports pass for "token valid";
   when auth fails, it reports fail with a hint to run
   `setup-browser`.

5. **Given** collector role and
   `ollama.enabled == true` in settings,
   **When** Ollama endpoint is reachable and the configured
   `ollama.model` is present, **Then** doctor reports pass for
   "Ollama" and "model"; when Ollama or the model is absent,
   it reports fail with pull/serve hints. When
   `ollama.enabled == false` or absent, no Ollama checks run.

6. **Given** collector role with `collector.sshTarget` set,
   **When** TCP dial to the SSH target succeeds within the
   timeout, **Then** doctor reports pass for "SSH reach to
   lap1"; when it fails, it reports fail with the target and
   a hint to check SSH config and keys.

7. **Given** collector role with
   `collector.ingestEndpoint` set,
   **When** the ingest health endpoint (derived from
   `ingestEndpoint`, e.g. `GET /healthz`) returns 200,
   **Then** doctor reports pass for "ingest health"; when it
   fails, it reports warn/fail with the endpoint URL and
   tunnel status.

---

### User Story 3 — Doctor Diagnoses Server Health
### (Priority: P1)

A server operator runs `get-out doctor` on lap1 to confirm
the archive host can receive and serve. The command detects
the active role is `server` and runs the four server checks.

**Why this priority**: Server health failures are silent until
a collector push fails or MCP serves stale data. Role-aware
doctor gives the server operator a single command to verify
disk, listener, database, and MCP wiring.

**Independent Test**: Can be fully tested with a temp data dir
and stubbed files: seed `settings.json` with a `server`
section, create `slack.db` and MCP config fixtures, stub the
ingest bind port, then verify the four server checks produce
the expected output.

**Acceptance Scenarios**:

1. **Given** the config has a `server` section,
   **When** the user runs `get-out doctor`,
   **Then** the command runs server checks and does not run
   collector-only checks (Chrome, Slack tab, token, Ollama,
   SSH).

2. **Given** server role with `server.dataDir` set,
   **When** the data dir exists, is a directory, and is
   writable (probe via temp file), **Then** doctor reports
   pass for "data dir writable"; when it is missing or not
   writable, it reports fail with the path and a hint to
   create or chmod it.

3. **Given** server role with `server.ingestBind` set,
   **When** TCP dial to the loopback ingest bind succeeds,
   **Then** doctor reports pass for "ingest listening on
   localhost"; when it fails, it reports warn/fail with the
   bind address and a hint to start `get-out ingest`.

4. **Given** server role with `server.dataDir` set,
   **When** `slack.db` exists under `dataDir` and its mtime
   is within the freshness window and it is readable,
   **Then** doctor reports pass for "slack.db present and
   fresh" with its age; when it is missing or too old, it
   reports warn/fail with age and a hint to check the SQLite
   build.

5. **Given** server role with `server.mcpAccessConfig` set,
   **When** the MCP config file exists and parses as valid
   config, **Then** doctor reports pass for "MCP config
   valid"; when it is missing or invalid, it reports warn
   with the parse error and a hint. When the field is empty
   (not configured), no MCP check runs.

---

### User Story 4 — Status Shows Per-Conversation Progress
### (Priority: P2)

An operator on either host runs `get-out status` to see what
has been collected. On M1 (collector role), the command reads
the local collector state; on lap1 (server role), it reads
`slack.db`. In both cases it shows, per conversation, the last
collected Slack `ts` and message counts.

**Why this priority**: This is the operator's daily lens on
the archive. Without per-conversation ts and counts, the only
way to judge freshness is to inspect raw JSONL or query
SQLite by hand.

**Independent Test**: Can be fully tested without live Slack:
seed a fake `collector-state.json` (collector path) or a
temp `slack.db` with two conversations and message rows, run
`get-out status`, and verify the output lists each
conversation with its `last_seen ts` and counts sorted
deterministically.

**Acceptance Scenarios**:

1. **Given** collector role with a populated
   `collector-state.json` (at the config root — the same
   location `collect` writes, honoring `--config`), **When**
   the user runs `get-out status`, **Then** the command
   prints one line per conversation with at least
   `conversation_id` (or name when resolvable via
   `conversations.json`) and `last_seen ts`, sorted by
   conversation ID. A message count MAY be shown when
   derivable from the checkpoint (e.g. thread-checkpoint
   count) and is otherwise omitted — the server path
   (scenario 2) owns exact counts.

2. **Given** server role with a populated `slack.db` under
   `server.dataDir`, **When** the user runs
   `get-out status`, **Then** the command queries the
   database and prints one line per conversation with at
   least `conversation_id` (or name), last message `ts`, and
   total message count from the DB, sorted by conversation
   ID.

3. **Given** collector role and `collector-state.json` is
   missing (healthy first-run state per #23 contract),
   **When** the user runs `get-out status`,
   **Then** the command reports "no state yet" and lists the
   scope from `conversations.json` with zero counts; it
   exits 0.

4. **Given** server role and `slack.db` is missing,
   **When** the user runs `get-out status`,
   **Then** the command reports that the DB is absent and
   suggests running the ingest and SQLite build; it exits 0.

5. **Given** either role and the backing store is corrupt
   or unreadable, **When** the user runs
   `get-out status`, **Then** the command reports the error
   with the path, names the recovery action (repair or
   remove the corrupt state file, or rebuild the DB), and
   exits 0 — status is the non-blocking lens, never the
   hard gate.

6. **Given** both `collector` and `server` sections are
   present (dual-role host), **When** the user runs
   `get-out status`, **Then** the command reports both
   sources, clearly labeled "collector state" and "server
   database", and it MAY accept `--source collector|server`
   to limit output to one source.

---

### Edge Cases

- What happens when the user runs `get-out init` with no
  `--role` on a non-interactive terminal? The command MUST
  fail with an error naming `--role collector|server` as
  required and MUST NOT write a partial settings file.

- What happens when `settings.json` contains a legacy
  `slackBotToken` plaintext key? The command MUST keep the
  existing CC-FR-004 warning via `doctor` (warning only,
  never fail) and `init` MUST NOT write `slackBotToken`
  — secrets are stored via `pkg/secrets` only.

- What happens when `settings.json` contains both roles and
  the user runs `get-out doctor`? The command MUST run both
  role suites (collector checks plus server checks) and
  label each section in its output. A failure in one role's
  suite MUST NOT suppress the other's results.

- What happens when Chrome is running but no Slack tab is
  open? The token-valid check MUST be skipped, reported as
  warn/skipped, and MUST NOT be reported as pass.

- What happens when `ollama.enabled == false` and Ollama is
  down? The collector doctor MUST NOT report Ollama or model
  failures — the checks are gated on `ollama.enabled`.

- What happens when `collector.sshTarget` is unset? The
  command MUST fall back to the default allow-listed target
  (`lap1` per #20) and perform the reachability check; only
  a hard SSH dial failure is a fail.

- What happens when `server.dataDir` contains `..`? The
  command MUST reject the value per #20 validation and
  report the traversal error — no filesystem probe is done
  on a traversing path.

- What happens when `slack.db` freshness threshold is not
  met? Doctor MUST treat a stale DB as warn (not fail),
  naming its age and the window, because a stale DB is not
  a crash but deserves attention.

- What happens when the operator cancels an interactive
  `init` prompt (Ctrl-C)? The command MUST exit non-zero and
  MUST NOT write `settings.json`.

- What happens when an existing `settings.json` is corrupt
  or unreadable (e.g. truncated by power loss mid-write)?
  `init` MUST abort the merge with an error naming the file
  and the load error, suggest remediation (back the file up
  or rename it aside, then re-run `init`), and MUST NOT
  overwrite the file — the other role's valid section must
  never be silently discarded by merging from defaults
  (FR-004).

- What happens when `init` is asked to write settings but the
  config dir is not writable? The command MUST fail fast
  with an error naming the path and MUST NOT leave a
  truncated `settings.json`.

- What happens when `status` is run with `--config` pointing
  to a dir with `..` segments? The command MUST surface the
  path traversal error as its diagnostic line, matching the
  collector loader's refusal boundary.

- What happens when `collector-state.json` records a
  conversation that is no longer in `conversations.json`?
  Status MUST still list it, marked as "not in current
  scope", so removals are visible.

## Requirements *(mandatory)*

### Functional Requirements

- **FR-001**: The `get-out init` command MUST prompt for the
  host role — `collector` or `server` — when run
  interactively, and MUST accept `--role collector|server` to
  set the role non-interactively.

- **FR-002**: When the chosen role is `collector`, `init`
  MUST collect and validate the `collector` section fields:
  `slackWorkspaceUrl`, `collector.ingestEndpoint` (HTTPS,
  non-empty host, no userinfo), `collector.sshTarget`
  (allow-list `[user@]host[:port]`), and `collector.stateDir`
  (no `..` segment), per `pkg/config/types.go` rules. It
  MUST write the `collector` section to `settings.json`.
  Empty-field semantics follow #20's `Validate` exactly: an
  empty `ingestEndpoint` is VALID at init time (it means
  the push target is not yet configured — the collector
  stays local-only until it is set), so interactive `init`
  MUST NOT treat empty as a required-field error; in
  non-interactive mode a missing-flag error is raised only
  when no existing valid value remains in `settings.json`
  (contracts/cli.md §1.4).

- **FR-003**: When the chosen role is `server`, `init` MUST
  collect and validate the `server` section fields:
  `slackWorkspaceUrl`, `server.dataDir` (no `..` segment),
  `server.ingestBind` (loopback host, port 1–65535), and
  `server.mcpAccessConfig` (no `..` segment), per
  `pkg/config/types.go` rules. It MUST write the `server`
  section to `settings.json`.

- **FR-004**: `init` MUST preserve any existing role section
  it is not currently writing. Re-running `init` to add a
  second role MUST merge sections, not replace the file.
  `init` MUST validate the merged `Settings` via
  `Settings.Validate` before writing and MUST NOT write an
  invalid file. When an existing `settings.json` is present
  but unreadable or corrupt (load error, e.g. truncated by
  power loss), `init` MUST abort the merge with a clear
  error naming the file and the load error and suggesting
  remediation (back the file up or rename it aside, then
  re-run); it MUST NOT overwrite the unreadable file or
  merge from silently-degraded defaults, which would
  discard the other role's valid section.

- **FR-005**: `init` MUST be idempotent: re-running it for
  the already-present role MUST show current values as
  defaults, allow keep-or-change, and overwrite only that
  role's section.

- **FR-006**: `init` MUST fail with an actionable error when
  required flags are missing in non-interactive mode or
  when any field fails #20 validation. It MUST NOT write a
  partial `settings.json` on failure, and it MUST NOT
  proceed from a load error on an existing
  `settings.json` — per FR-004 it aborts rather than
  merging from defaults over a file it could not read.

- **FR-007**: The `get-out doctor` command MUST detect the
  active role(s) from the loaded `settings.json`:
  `collector` section present means collector checks run,
  `server` section present means server checks run, both
  present means both suites run labeled by role. A config
  with neither role present MUST run only the role-agnostic
  baseline checks (config dir, `conversations.json`,
  `people.json`, legacy orphan warnings) and report that no
  role is configured.

- **FR-008**: When collector checks run, `doctor` MUST check
  all of: Chrome debug port reachable, Slack tab present for
  the configured `slackWorkspaceUrl`, token valid via the
  browser credential path, Ollama reachable plus model
  present when `ollama.enabled == true`, SSH reachability to
  `collector.sshTarget` (defaulting to `lap1` when unset),
  and ingest health via `collector.ingestEndpoint`. Each
  check MUST be reported as pass, warn, or fail with a
  remediation hint, and no check MUST log secrets. Every
  network probe MUST be bounded by a timeout — Chrome 2s,
  Slack tab 5s, token 5s, Ollama 5s, SSH 2s, ingest health
  2s (contracts/cli.md §2.4); unbounded dials and requests
  are forbidden, and a timed-out probe reports its outcome
  rather than hanging the battery.

- **FR-009**: When server checks run, `doctor` MUST check
  all of: `server.dataDir` exists and is writable, ingest is
  listening on the loopback `server.ingestBind` address,
  `slack.db` exists under `server.dataDir` and is
  sufficiently fresh and readable, and `server.mcpAccessConfig`
  is valid when the field is non-empty (file exists and
  parses). Each check MUST be reported as pass, warn, or
  fail with a hint. Every probe MUST be bounded — the TCP
  dial to `ingestBind` completes within 2s and filesystem
  probes (stat, temp-file write, open) are synchronous
  local operations expected to finish well under 100ms; no
  unbounded operation is permitted.

- **FR-010**: `doctor` MUST gate the Ollama checks on
  `ollama.enabled == true`. When the filter is not enabled,
  the command MUST NOT check Ollama reachability or model
  presence.
  *Amended by
  `openspec/changes/collect-refuses-without-ingest-endpoint`
  (collect-push-required FR-009/FR-010): on a collector,
  a disabled or absent `ollama` section is reported as a
  failure (still without probing), and an empty
  `collector.ingestEndpoint` fails rather than warns,
  because `collect` refuses to run in both cases.*

- **FR-011**: `doctor` MUST exit 0 when all checks pass or
  only warnings exist, and MUST exit 1 when any check fails.
  A missing `slack.db` or a stale DB MUST be warn/fail per
  FR-009, not a panic, and `doctor` MUST NOT leak token,
  cookie, or raw message content in its output.

- **FR-012**: The `get-out status` command MUST be read-only
  with zero filesystem writes and MUST always exit 0. It
  MUST be non-blocking: a missing or corrupt backing store
  is a diagnostic line, not a failure exit.

- **FR-013**: When collector role is active, `status` MUST
  read the collector checkpoint through the same resolution
  `collect` uses to write it —
  `collector.NewFileStateStore(root).Path` with `root` the
  config dir (`--config`, default `~/.get-out/`) — so
  status never reads a root collect does not write.
  (`collector.stateDir` is validated and persisted by
  `init` but does not relocate the checkpoint in this
  slice; the single shared resolution rule means a future
  slice that honors `stateDir` moves collect and status
  together.) `status` MUST report per conversation at
  least: `conversation_id` (plus display name when
  resolvable via `conversations.json`) and the last
  collected Slack `ts` (the greatest `ts` emitted for that
  conversation). A per-conversation message count is
  REQUIRED only on the server path (FR-014 — `slack.db` is
  the authoritative counter); on the collector path the
  checkpoint stores no cumulative count, so `status` MAY
  show a derivable proxy (thread-checkpoint count) or omit
  the count (render `—`) rather than invent one. Output
  MUST be sorted deterministically by conversation ID.

- **FR-014**: When server role is active, `status` MUST read
  the server database (`server.dataDir/slack.db`) and MUST
  report per conversation at least: `conversation_id` (plus
  name when available in the DB), last message `ts`, and
  total message count. Output MUST be sorted
  deterministically by conversation ID.

- **FR-015**: When both roles are present, `status` MUST
  report both sources, clearly labeled by origin
  ("collector state" vs "server database"), and MUST
  support `--source collector|server` to limit output to
  one source; an invalid `--source` value MUST fail fast
  with an error naming the allowed values (exit 1, matching
  contracts/cli.md §3.8). When neither role is present,
  `status` MUST report that no role is configured.

- **FR-016**: `status` MUST handle degraded states
  gracefully: a missing checkpoint/DB is the healthy
  first-run diagnostic, a corrupt file reports the path and
  error plus the recovery action, and a traversal-guarded
  path reports the validation error — all as diagnostic
  lines with exit 0.

- **FR-017**: The `setup-browser` command MUST be retained.
  It is the only supported path to provision the M1
  dedicated Chrome profile (`~/.get-out/chrome-data`) and to
  obtain the browser session cookies that
  `pkg/chrome` extracts for collector auth. Removing it would
  strand collector setup with no replacement.

- **FR-018**: `doctor` MUST continue to surface the existing
  hygiene warnings that are not role-specific:
  `slackBotToken` plaintext warning (loader-driven,
  CC-FR-004) and orphaned Drive/service warnings, as
  warnings only, with the same semantics landed in #20.

### Key Entities

- **Collector Role Settings**: The `collector` section of
  `settings.json` per `pkg/config/types.go`:
  `CollectorConfig` with `ingestEndpoint`, `sshTarget`, and
  `stateDir`. Present means the host is a collector.

- **Server Role Settings**: The `server` section of
  `settings.json` per `pkg/config/types.go`: `ServerConfig`
  with `dataDir`, `ingestBind`, and `mcpAccessConfig`.
  Present means the host is an archive server.

- **Collector Health Checks**: The six collector checks
  doctor runs when the `collector` section is present:
  Chrome debug port, Slack tab, token valid, Ollama plus
  model (gated on `ollama.enabled`), SSH reach to lap1,
  ingest health.

- **Server Health Checks**: The four server checks doctor
  runs when the `server` section is present: data dir
  writable, ingest listening on localhost, `slack.db`
  present and fresh, MCP config valid (when configured).

- **Collector Checkpoint**: The local JSON file
  `~/.get-out/collector-state.json` (honoring `--config`;
  `collector.stateDir` is persisted config but does not
  relocate the checkpoint in this slice — see FR-013) that
  records per-conversation `last_seen_ts`, per-thread
  `latest_reply` map, and a top-level `users` map (per #23
  Clarifications and `pkg/collector/state.go`).

- **Server Database**: The SQLite database at
  `server.dataDir/slack.db` built from the `raw/` tree in
  #28/#29, the source of truth for server-side counts and
  freshness.

### Assumptions

- `#20` validation helpers are the sole validators for
  role fields. This change does not re-implement or
  weaken HTTPS, allow-list, loopback, or traversal
  checks.

- `server.dataDir/slack.db` exists when the server is
  healthy. Its freshness window (age considered fresh) is
  set during planning; a default suggestion is 24 hours,
  consistent with daily SQLite rebuild cadence.

- Collector `IngestEndpoint` health is probed via its
  health endpoint derived from the endpoint URL (for
  example `GET /healthz` on the host/port of the
  configured URL), not by posting a batch.

- Token validity is checked via the existing browser
  credential extraction plus a lightweight Slack `auth.test`
  (or the credential helper already used by `collect`).

- `get-out status` on the collector path reports
  `last_seen ts` always; the collector checkpoint stores no
  cumulative message count, so a count is shown only when
  derivable (thread-checkpoint count) and is otherwise
  omitted. The server path (`slack.db`) is the
  authoritative per-conversation counter (FR-014); this
  reconciles FR-013 with the data-model and contracts.

- The operator configures `conversations.json` scope
  separately. This change does not create or discover scope.

## Dependencies

- **#20 (closed)** — `CollectorConfig`/`ServerConfig` types,
  defaults, validation, example file, and loader tolerance
  for legacy fields. This change assumes #20 is on `main`.

- **#21 (closed, a306e77)** — `pkg/rawrecord` contract and
  `raw/` layout, consumed by collector and ingest (not
  directly by this change, but status counts are downstream
  of it).

- **#23/#24** — collector state shape and ingest health
  endpoint contract. This change does not modify either, but
  `doctor` and `status` read from them, so their contracts
  are load-bearing.

## Out of Scope

- The collection run itself (`get-out collect` loop and
  incremental streaming), the ingest append-only receiver
  (`get-out ingest` write path), SQLite build, MCP server,
  redaction, embeddings, and any new config fields.

- Automation of SSH tunnel or launchd setup (tracked in
  `jflowers/dotfiles#135/#136`).

- Removal or rewrite of `setup-browser` beyond the retain
  decision recorded here.

## Decision Record

### `setup-browser` stays

Decision: retain `setup-browser` unchanged in scope (no new
checks added to it in this change).

Rationale: `setup-browser` is the only command that
provisions the M1 dedicated Chrome profile at
`~/.get-out/chrome-data` and walks the operator through
Slack login and credential verification. The collector
(`pkg/chrome` CDP extraction) depends on that profile. No
other command creates it, and no planned epic issue replaces
it. Removing it would leave collector onboarding with no
browser-setup path. It is orthogonal to `doctor` — doctor
diagnoses, `setup-browser` provisions — and its 5-step
wizard has no lap1 equivalent, so it is harmless on the
server role (a no-op or a hint that it is collector-only).

Alternative considered: drop `setup-browser` and fold Chrome
setup into `init` or `doctor`. Rejected — it would bloat
`init` with Chrome provisioning and conflate `doctor`'s
read-only contract. Keeping `setup-browser` separate
preserves the single-responsibility boundary.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: A new user can run `get-out init` for either
  role and produce a valid `settings.json` in under 2
  minutes of interactive prompting, verifiable by the
  resulting file passing `Settings.Validate` and the
  selected role section being present with no role it did
  not choose.

- **SC-002**: `get-out doctor` on a collector host with a
  valid config, reachable Chrome, active Slack session, and
  reachable SSH and ingest endpoints reports 6 passed
  collector checks and exits 0; stopping Chrome turns the
  Chrome check to fail and the command exits 1.

- **SC-003**: `get-out doctor` on a server host with a
  valid `dataDir`, a listening ingest bind, a fresh
  `slack.db`, and a valid MCP config reports 4 passed server
  checks and exits 0; removing `slack.db` turns the DB
  check to warn/fail.

- **SC-004**: `get-out status` on a host that has completed
  at least one collection cycle prints one line per
  conversation in scope, each carrying the last collected
  Slack `ts`, in deterministic sort order; on the server
  path each line also carries the exact message count, and
  on the collector path the count is optional (shown when
  derivable, else omitted per FR-013); the output is
  produced in under 1 second for up to 200 conversations.

- **SC-005**: `get-out status` is read-only: running it
  never modifies `collector-state.json`, `slack.db`, or any
  file under `--config` or `server.dataDir`, verifiable by
  comparing file mtimes before and after the command.

- **SC-006**: The `setup-browser` retention decision is
  explicitly recorded in the spec and the shipped
  implementation still exposes `get-out setup-browser`
  without regression, verifiable by `get-out --help`
  listing the command.

## Documentation Impact

- `README.md` and `AGENTS.md` MUST document the new
  `get-out init --role collector|server` flags, the
  role-aware `doctor` suites (6 collector + 4 server
  checks, dual-role labels), and `get-out status --source`
  with its degraded-state diagnostics (tasks T052).
- `config/settings.json.example` remains the reference
  shape for both role sections (landed in #20; no example
  changes expected).
- Per the Website Documentation Gate (AGENTS.md), a GitHub
  issue in `unbound-force/website` MUST be filed before the
  implementing PR merges: the onboarding CLI surface for
  both v2 roles changed.
  *(Superseded 2026-12-07: get-out is not an Unbound Force project and has no website; the gate was removed from AGENTS.md and no `unbound-force/website` issue is required.)*
- Content opportunity acknowledgment (curator
  thresholds): the role-aware init wizard and two-host v2
  onboarding flow are tutorial-eligible (multi-step
  operator workflow). A tutorial MAY follow after merge —
  tracked via the website issue, not a spec task; this
  slice alone does not meet the blog-significance
  threshold.

## References

- `pkg/config/types.go` — `CollectorConfig`, `ServerConfig`,
  validation, defaults (#20)
- `config/settings.json.example` — role sections for M1 and
  lap1 (#20)
- `internal/cli/selfservice.go` — `init`, `doctor`,
  `setup-browser` (current)
- `internal/cli/status.go` — `status` (current checkpoint
  summary)
- `pkg/collector/state.go` — `collector-state.json` store
  and `StateStore` contract
- `pkg/ingest` — ingest health endpoint consumed by collector
  doctor (`GET /healthz` from #24)
- GitHub issues: #26 (this change), #20 (done), epic #18

## Clarifications

- Q: Should `get-out init` support writing both roles in a
  single run, or require two invocations to create a
  dual-role `settings.json`? -> A: Two invocations — run
  `init` once per role, merging sections. A single-run
  dual-role flag is not required for the two-host model and
  would complicate the interactive flow for little gain.
  Recorded here to avoid re-asking.

- Q: What is the freshness window for `slack.db` in server
  doctor and status? -> A: 24 hours by default (daily
  SQLite rebuild cadence), configurable in planning. A DB
  older than the window is warn, not fail.

