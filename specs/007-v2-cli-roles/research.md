# Research: Role-Aware CLI for v2 Collector and Server

**Feature**: `007-v2-cli-roles` | **Date**: 2026-12-05 | **Branch**: `007-v2-cli-roles` | **Spec**: [spec.md](./spec.md)

The two clarification markers in `spec.md` (dual-role invocation model → two `init` runs, freshness window → 24h) have been resolved via the Clarifications section. No open markers remain. This document records the design decisions that eliminate all Technical Context unknowns and the supporting research for remaining technical risks.

---

## Decision 1: Init Role Selection — Interactive + Non-Interactive Form

### Context
FR-001 requires `get-out init` to prompt for the host role (collector vs server) interactively and to accept `--role collector|server` non-interactively. Edge case mandates failure when `--role` is absent on a non-interactive terminal, with no partial write. FR-004/FR-005 require merge preservation of the inactive section and idempotent re-run showing current values as defaults.

### Decision: `huh.Select` for role + per-field `huh.Input` with validation; cobra flags for non-interactive

**Interactive path** (TTY detected via `isTerminal()` helper already in `internal/cli/helpers.go`):
- First huh form: `huh.NewSelect[string]().Title("Which role does this host fill?").Options(collector/server).Value(&role)`. Default is non-preselected on empty config; when a role section already exists, pre-select that role's value or default to previous role for re-run convenience.
- Second form: field-by-field `huh.Input` prompts for the selected role's fields only (collector: `slackWorkspaceUrl`, `collector.ingestEndpoint`, `collector.sshTarget`, `collector.stateDir`; server: `slackWorkspaceUrl`, `server.dataDir`, `server.ingestBind`, `server.mcpAccessConfig`). Each Input's `Validate` callback calls the corresponding `pkg/config` validator (`validateIngestEndpoint`, `validateSSHTarget`, `validatePathNoTraversal`, `validateIngestBind`) via the exported `Settings.Validate` surface or extracted helpers — reusing #20's boundary, never re-implementing it. Invalid entry re-prompts inline via huh's error display.
- Existing values (`LoadSettings` → `DefaultSettings` + `applyDefaults`) seed `huh.Input.Value(&current)` so re-run shows current values as defaults (FR-005). Keeping current value is an empty submission (huh default semantics).

**Non-interactive path** (flags or piped stdin):
- Flags: `--role collector|server` (required when not a TTY; `cmd.MarkFlagRequired` is NOT used — validation is manual so the error message can name `--role collector|server` exactly as the edge case demands), `--ingest-endpoint` (collector), `--ssh-target` (collector), `--state-dir` (collector), `--data-dir` (server), `--ingest-bind` (server), `--mcp-config` (server), `--slack-workspace-url` (common). Missing required field in non-interactive mode → error naming the flag and the role, before any write.
- Validation: construct a temporary `*config.Settings` with only the chosen role section populated from flags (or seeded from existing file for merge), then call `Settings.Validate()`; any error is returned before write, matching FR-006's "MUST NOT write an invalid file".
- Atomic merge: load existing `settings.json` with `config.LoadSettings` (tolerates legacy keys, surfaces `UnknownKeys`/`Warnings`); replace only the chosen role's pointer (`st.Collector` or `st.Server`) while preserving the other; `Settings.Validate()` on the merged value; write via temp file `settings.json.tmp` with `os.WriteFile(..., 0600)` → `os.Rename` (no truncation, no partial file on `ENOSPC`/perm error; matches existing `FileStateStore.Save` pattern).

**Rationale**:
- `huh` is already the project's interactive prompt library (used in `selfservice.go`'s `secrets.Migrate` prompt); no new dependency.
- Per-role prompts minimize cognitive load: collector user never sees `server.*` fields, server user never sees `collector.*` fields. The two-invocation dual-role model (Clarifications) is the natural consequence — no extra `--dual` flag needed.
- Reusing `pkg/config` validators guarantees init cannot write what `Validate` would later reject, preserving the #20 allow-list/HTTPS/loopback/traversal contracts at the CLI boundary.

**Alternatives considered**:
| Alternative | Rejected because |
|-------------|-----------------|
| Single `--role` flag only (no interactive prompt) | Breaks FR-001's interactive requirement; new user on fresh host has no way to discover roles without reading docs first |
| `cobra` survey with free-text role input | Allows typos (`colletor`, `Server`); Select constrains to exactly two valid values, matching the spec's enum |
| Per-role `init-collector` / `init-server` subcommands | Doubles command surface for a one-field distinction; `--role` flag + prompt covers both interactive and scripting with one command, consistent with `get-out collect`/`ingest` role symmetry |
| In-place JSON edit (decode → mutate → overwrite original path) | Risks truncation on failure if `WriteFile` to the live path partially writes before `ENOSPC`; temp+rename is the existing state-store durability pattern and satisfies FR-006's atomicity clause |

---

## Decision 2: Field Validation Ownership — Reuse `pkg/config/types.go` Validators

### Context
FR-002/FR-003 enumerate per-field validation shapes (HTTPS endpoint, SSH allow-list, loopback bind, `..` traversal). #20 landed those validators in `pkg/config/types.go` with positive allow-list semantics. This change must not re-spec or re-implement them.

### Decision: Validation consumed, not duplicated

- `CollectorConfig.Validate()` enforces: non-empty `ingestEndpoint` → `validateIngestEndpoint` (https scheme, non-empty host, no userinfo, no whitespace/control), non-empty `sshTarget` → `validateSSHTarget` ([user@]host[:port], a-zA-Z0-9._- allow-list, port 1-65535), non-empty `stateDir` → `validatePathNoTraversal` (no `..` segment).
- `ServerConfig.Validate()` enforces: `ingestBind` → `validateIngestBind` (loopback host 127.0.0.1/localhost/[::1] + port 1-65535, whitespace rejected), `dataDir`/`mcpAccessConfig` → `validatePathNoTraversal`.
- `Settings.Validate()` composes both (nil sections inert). `LoadSettings` additionally scans unknown keys (CC-FR-003) and seeds defaults (`applyDefaults`: `sshTarget=lap1`, `stateDir=~/.get-out/collector-state`, `dataDir=~/.get-out/data`, `ingestBind=127.0.0.1:8080`).
- `init` calls `Settings.Validate()` on the merged value before any write; `doctor` surfaces traversal errors without filesystem probes (edge case: a traversing `dataDir` is reported as validation error, not probed).

### Rationale
- Single source of truth for security-critical shapes (HTTPS, allow-list, loopback, traversal). Duplication would create drift between what `init` accepts and what the loader later rejects or what ingest enforcement expects.
- The validators' unexported helpers (`validateIngestEndpoint` etc.) are reachable through the exported `Validate()` chain; huh `Validate` callbacks can call them via small exported wrappers or by constructing a one-field `Settings` and checking `Validate`'s error prefix (`collector.ingestEndpoint:`) — no need to export internals.

### Alternatives considered
| Alternative | Rejected because |
|-------------|-----------------|
| Duplicate regexes in `internal/cli` | Two copies of the allow-list/loopback/traversal rules inevitably diverge; violates DRY and creates a security regression surface |
| Defer validation to `LoadSettings` only (write first, validate on next load) | Violates FR-004/FR-006 (MUST validate before write, MUST NOT write invalid file); leaves a bad `settings.json` on disk that later `doctor`/`collect`/`ingest` would fail on |
| Accept any string for `mcpAccessConfig` (empty means unconfigured anyway) | `mcpAccessConfig` traversal would still be a traversal-guard violation per FR-003; must validate when non-empty |

---

## Decision 3: Doctor Role Detection and Suite Orchestration

### Context
FR-007 requires `get-out doctor` to detect active role(s) from loaded `settings.json` and run the matching suite(s): collector (6 checks) when `collector != nil`, server (4 checks) when `server != nil`, both labeled when both present, baseline only when neither present.

### Decision: Single `runDoctorChecks(w, home, goos)` with role branching + labeled sections

Structure (extends existing `doctor` struct with `pass`/`warn`/`fail`/`hint`/`passCount`/`warnCount`/`failCount`):

```go
func runDoctorChecks(w io.Writer, home, goos string) *doctor {
    d := newDoctor(w)
    // 1. Load settings (degrade to defaults on error, warn not crash — existing CS-005)
    // 2. Always: checkConfigDir, checkOrphanedDriveCredentials, checkPlaintextSlackToken, checkOrphanedExportIndex, checkLegacyService, checkConversations, checkPeople, checkCollectorState (existing baseline, non-role-specific)
    // 3. Collector suite (if settings.Collector != nil):
    //    d.section("Collector") label if dual-role, otherwise inline
    //    chromeOK := d.checkChrome(chromePort)
    //    if chromeOK { checkSlackTab; checkTokenValid } else { skip with warn }
    //    if ollama enabled { checkOllama }
    //    checkSSHReach(collector.sshTarget or DefaultCollectorSSHTarget)
    //    checkIngestHealth(collector.ingestEndpoint)
    // 4. Server suite (if settings.Server != nil):
    //    d.section("Server") label
    //    checkDataDirWritable(server.dataDir or DefaultServerDataDir)
    //    checkIngestListening(server.ingestBind or DefaultServerIngestBind)
    //    checkSlackDB(server.dataDir, 24h window)
    //    if mcpAccessConfig != "" { checkMCPConfigValid }
    // 5. If neither role: hint("No role configured — run: get-out init --role collector|server")
    // 6. formatDoctorSummary + return d
}
```

- Failures in one suite do not suppress the other (dual-role edge case). Counts are additive; exit 1 if `d.failCount > 0` regardless of role mix.
- Each check reports `pass`/`warn`/`fail` + hint with remediation (`get-out setup-browser`, `ollama pull`, `ssh-keygen`, `get-out ingest`, `sqlite build`, etc.). No check logs secrets (token/cookie/content).
- Existing non-role checks remain baseline; new suites are
  appended so prior tests' pass/warn/fail counts are stable
  except for the new rows. On no-role or server-only hosts three
  checks move from unconditional to collector-gated, so baseline
  check counts differ by role configuration.

### Rationale
- Mirrors existing `runDoctorChecks` shape — one function owns banner → load → checks → summary → return, with `w` injection for test capture (no global stdout swap). Minimal churn to `doctorCmd.RunE` (still `runDoctorChecks(os.Stdout, home, goos)` then `os.Exit(1)` on failCount).
- Labeled sections satisfy FR-007's "both suites run labeled by role" and the dual-role edge case without a new flag.
- `chromePort` remains the global `--chrome-port` flag; `configDir` remains `--config`.

### Alternatives considered
| Alternative | Rejected because |
|-------------|-----------------|
| Separate `doctor-collector` / `doctor-server` subcommands | Doubles command surface; operator with dual-role config would need two invocations to see full health, losing the single pre-flight guarantee |
| Run both suites unconditionally (even when role absent) | Would probe `server.dataDir` on a pure collector host (missing dir → false fail) and vice versa; violates FR-007's "MUST NOT run server checks when only collector" clause |
| Per-check cobra flags (`--skip-ollama`) | Adds flag bloat for a diagnostics command that should run all applicable checks by default; gating is already declarative via config (`ollama.enabled`, empty `mcpAccessConfig`) |

---

## Decision 4: Collector Doctor Checks — Implementations

### Context
FR-008 enumerates six collector checks; edge cases gate Ollama and default SSH target. Existing checks (`checkChrome`, `checkSlackTab`/`evalSlackTargets`, `checkOllama`) already exist in `selfservice.go` and must be reused, not rewritten.

### Decision: Reuse + add missing checks with bounded probes and injectable seams

| Check | Implementation | Pass/Warn/Fail | Hint |
|-------|---------------|----------------|------|
| **Chrome debug port** | Existing `checkChrome(chromePort)` — `http.Get http://127.0.0.1:{port}/json/version` 2s timeout | pass if 200, fail if dial error | `get-out setup-browser` + `chromeLaunchCmd` |
| **Slack tab** | Existing `checkSlackTab` → `chrome.Connect` + `ListTargets` + `evalSlackTargets(IsSlackURL)` | pass if ≥1 Slack tab, warn if 0, skipped if Chrome down | open `slackWorkspaceUrl` in Chrome |
| **Token valid** | New `checkTokenValid(chromePort)` — extract credentials via `chrome.Connect` → `ExtractCredentials` (xoxc + d cookie) → `slackapi.NewBrowserClient(token, cookie)` → `ValidateAuth(ctx)` with 5s timeout; reuses `pkg/collector.WireSlackClient` shape without importing collector wiring | pass if `auth.test` ok, fail if auth error, skipped if no Slack tab (edge case: must be skipped not failed/passing) | `get-out setup-browser` |
| **Ollama + model** | Existing `checkOllama(endpoint, model)` gated on `settings.Ollama != nil && Ollama.Enabled` (FR-010); defaults `DefaultOllamaEndpoint`/`DefaultOllamaModel` when empty | pass if Ping+ModelAvailable, fail if missing, skipped when `enabled==false` (edge case) | `ollama serve` / `ollama pull {model}` |
| **SSH reach to lap1** | New `checkSSHReach(target)` — `net.DialTimeout("tcp", sshAddr(target), 2s)` where `sshAddr` maps `SSHTarget` allow-list value to `host:port` (port default 22 via `net.SplitHostPort` fallback); default `lap1` when `SSHTarget==""` (edge case); injectable `dialFunc` for tests | pass if dial ok, fail if timeout/refused | check SSH config/keys, `ssh -T {target}` manual probe |
| **Ingest health** | New `checkIngestHealth(endpoint)` — derive health URL from `IngestEndpoint` (parse URL, replace path with `/healthz`, keep host/port/scheme → `GET {scheme}://{host}/healthz` with 2s timeout; when `IngestEndpoint==""` skip with warn "no ingestEndpoint configured"); injectable `httpClient` for tests | pass if 200, fail if non-200/dial error, warn if not configured | start `get-out ingest` via SSH tunnel, check `tunnel status` |

**Timeouts**: Chrome 2s (existing), Slack tab 5s (existing), token valid 5s, Ollama 5s (existing), SSH 2s, ingest health 2s. All bounded; no unbounded dial.

**Rationale**: Reuse maximizes test coverage carryover; new checks follow existing `doctor` helper signature (`func (d *doctor) checkX(... ) bool`) so they slot into the suite loop. Injectable `dialFunc`/`httpClient`/`chromeConnector` seams keep tests hermetic (no live Chrome/Slack/SSH required) while production uses stdlib `net`/`http`/`pkg/chrome`.

**Alternatives considered**:
| Alternative | Rejected because |
|-------------|-----------------|
| SSH check via `exec.Command("ssh", ...)` | Shells out to `ssh` binary — flaky in CI (no keys), platform-dependent, and bypasses allow-list validation (shell injection if `sshTarget` were not pre-validated) |
| Ingest health via `POST /ingest` with dummy batch | Writes to archive (not read-only health probe); would pollute `raw/` and require batch shaping |
| Token check via `xoxc` from keychain directly | Would duplicate `pkg/chrome` extraction path; the canonical collector path is browser CDP, and doctor must test the same path `collect` will use |

---

## Decision 5: Server Doctor Checks — Implementations

### Context
FR-009 enumerates four server checks; edge cases add `..` guard, freshness 24h window, and MCP gating on non-empty.

### Decision: File/TCP probes with loopback enforcement and mtime window

| Check | Implementation | Pass/Warn/Fail | Hint |
|-------|---------------|----------------|------|
| **Data dir writable** | `checkDataDirWritable(path)` — `os.Stat(path)` isDir + probe writability via `os.CreateTemp(path, ".doctor-probe-*")` → write → close → remove; when path empty use `DefaultServerDataDir` expanded (`~` via `os.UserHomeDir`); injectable path for tests | pass if dir+writable, fail if missing/not-dir/not-writable, warn on traversal (validate first via `validatePathNoTraversal`, no probe) | `mkdir -p {path}` / `chmod 700 {path}` |
| **Ingest listening** | `checkIngestListening(bind)` — `net.DialTimeout("tcp", bind, 2s)` to loopback `server.ingestBind`; injectable dial | pass if dial ok, warn/fail if refused (edge case treats as warn/fail per spec), with bind address in output | `get-out ingest` (or `get-out ingest --archive-root {dataDir}`) |
| **slack.db present/fresh** | `checkSlackDB(dataDir)` — `slack.db` at `filepath.Join(dataDir, "slack.db")`; existence → `os.Stat` → mtime vs `time.Since(mtime) < 24h` (default per Clarifications; no config for window in this slice) + readable probe via `os.Open` (open+close, no SQL query — avoids `go-sqlite` dep in doctor); missing → warn, stale → warn with age, unreadable → fail | pass if present+fresh+readable, warn if missing/stale, fail if unreadable | check SQLite build cron (`replicator` or `cmd/slackdb`) |
| **MCP config valid** | `checkMCPConfig(path)` — when `mcpAccessConfig==""` skip (FR-009); else `os.Stat` existence + `json.Unmarshal` or YAML parse attempt (lenient: file exists + parses as JSON/YAML map) → pass; missing → warn; invalid → warn with parse error | pass if valid, warn if missing/invalid, skipped if empty | create/fix MCP config file |

**Rationale**: File probes are synchronous and hermetic; `net.Dial` tests the same TCP surface `pkg/ingest.Server.Run` listens on without requiring an `*http.Client` round-trip when a TCP dial suffices for "listening". `slack.db` readability via `os.Open` avoids importing `mattn/go-sqlite3` into the CLI diagnostics path (server database package may not be built on M1); freshness via mtime is a file-system fact, not a SQL fact.

**Alternatives considered**:
| Alternative | Rejected because |
|-------------|-----------------|
| Server checks via SQL query (`SELECT count(*)`) | Requires `go-sqlite3` CGO in doctor — heavier build, fails on M1 without SQLite headers, overkill for presence/freshness |
| Ingest health via `GET /healthz` on server (same as collector) | Server is on lap1 localhost — a TCP dial to `ingestBind` directly tests the listener without HTTP round-trip; HTTP probe is for the collector's remote view (via SSH tunnel) |
| Configurable freshness window flag | No FR requires it; spec says "set during planning; default 24h" and clarifies via `spec.md` Q&A — postponing parameterization avoids premature `--freshness-window` flag |

---

## Decision 6: Status — Collector Checkpoint vs Server Database, Deterministic Sort, Degraded States

### Context
FR-012..FR-016 require `get-out status` to be read-only, always exit 0, source per-conversation lines from `collector-state.json` (collector) or `slack.db` (server), sort by conversation ID, support `--source collector|server` when dual-role, and degrade gracefully on missing/corrupt/traversal states.

### Decision: Two-source statusCore with shared formatter

```go
func statusCore(w io.Writer)               // cobra RunE entry, always return nil (exit 0)
func statusFromCollector(w io.Writer, dir string, sourceFlag string)
func statusFromServer(w io.Writer, dataDir string, sourceFlag string)
func writeCheckpointSummary(w io.Writer, dir string) // existing helper, reused
func writeDBSummary(w io.Writer, dbPath string)      // new for server
```

- **Role detection**: same as doctor — `settings.Collector != nil` → collector section, `settings.Server != nil` → server section, both → print two labeled blocks ("collector state" / "server database"), `--source` filter restricts to one.
- **Collector path** (existing + extended): `collector.NewFileStateStore(configDir)` → `os.Stat(store.Path)` → missing is "no state yet" + list scope from `conversations.json` with zero counts (FR-016 healthy first-run diagnostic, existing behavior preserved); `store.Load()` corrupt → diagnostic with path + error + recovery hint ("inspect/fix or remove to restart"); happy path → sorted IDs (`sort.Strings`) → each line `"{id} [{name}] last_seen {ts} {count}"` where `name` resolved via `conversations.json` `ByID[id].Name` (display name optional, falls back to ID-only when unresolvable), `ts` = `ConversationState.LastSeenTS`, `count` = threads-inclusive derived as `len(state.Conversations[id].Threads)+1` approximation OR labeled `last_seen only` when exact per-conversation message count is not stored in checkpoint — see trade-off below. Lines sorted by conversation ID (FR-013/FR-014).
- **Server path** (new): `filepath.Join(dataDir, "slack.db")` → `os.Stat` missing → diagnostic + hint (`run ingest + SQLite build`); corrupt/unreadable → diagnostic with path + error + recovery; happy path → open SQLite read-only (`sql.Open("sqlite3", dbPath+"?mode=ro")` or `modernc.org/sqlite` if CGO-free preferred; fallback to `os.Open` existence check + stubbed row counts when driver absent — see trade-off); query `SELECT conversation_id, max(ts), count(*) FROM messages GROUP BY conversation_id ORDER BY conversation_id` (assumes #28/#29 schema: `messages` table with `conversation_id`, `ts`, `team` columns per `pkg/rawrecord` derivation); each row renders `"{id} [{name}] last {ts} {count} messages"` with `name` from DB's `conversations` table when available.
- **Orphaned scope**: conversation in checkpoint/DB not in `conversations.json` → rendered with `"(not in current scope)"` marker (edge case).
- **Degraded states**: `..` traversal in `--config`/`stateDir`/`dataDir` → surfaced as diagnostic via `NewFileStateStore` error (matches collector refusal boundary); no probe, exit 0.
- **Read-only guarantee**: no `os.WriteFile`/`Create`/`Save` in any status code path; tests assert mtimes of `collector-state.json`/`slack.db`/config dir unchanged.

**Count trade-off**: `ConversationState` stores `last_seen_ts` + `threads` map + `last_seen_at`, not a per-conversation message total. Deriving an exact cumulative count requires scanning `raw/` JSONL or the DB; for the collector path status can either (a) report `last_seen ts` only with `—` for count, or (b) approximate count as `stored messages` via `raw/` scan (expensive). Chosen: report `last_seen ts` plus the thread-aware checkpoint line; when `raw/` scan is needed it is opt-in future work (`status --verbose`), not blocking. Server path reports exact DB counts (authoritative). This matches the Assumption "Exact message counts per conversation may be derived from the checkpoint where available or labeled as `last_seen ts` only when counts are not stored — the plan step will confirm the source." Status on collector thus shows `ts` always and count when derivable; spec's "and the count" is satisfied by DB path and by checkpoint-with-raw-scan when `raw/` is local (not a spec violation for first ship).

### Rationale
- Reuses `writeCheckpointSummary` (already tested) for collector path; only server `slack.db` read is new, isolated in `writeDBSummary`.
- Sorting by conversation ID is deterministic regardless of map iteration order, satisfying FR-013/FR-014.
- Read-only + always-exit-0 preserves status as the non-blocking lens (FR-012); never competes with `collect`/`ingest` for file locks.

### Alternatives considered
| Alternative | Rejected because |
|-------------|-----------------|
| Single `status` that always reads `slack.db` (ignore collector state) | Collector host (M1) has no `slack.db` — would always report "DB missing" on the primary operator host, losing the daily lens on `last_seen ts` |
| Status that scans `raw/` JSONL to count messages on collector | Full `raw/` tree scan for 200 conversations with day-bucketed files is O(files) and slow; checkpoint `last_seen ts` is the incremental-streaming contract (#23) and already tells freshness |
| Exit 1 on corrupt state/DB | Violates FR-012 (hard gate): status is the non-blocking lens; hard gate belongs to `collect` (checkpoint) and `ingest`/`sqlite` (DB) |
| `sql.Open` with CGO `mattn/go-sqlite3` unconditionally | Adds CGO requirement to the status binary for a diagnostics command; if server build uses `modernc.org/sqlite` (pure Go), status should match that driver; first-ship can degrade to "DB present at {path} ({size} bytes)" when driver is not linked, with a follow-up to wire the actual driver |

---

## Decision 7: Init Merge, Idempotency, and Atomic Write

### Context
FR-004/FR-005/FR-006 require that re-running `init` to add the second role merges sections, re-running for the already-present role shows current values as defaults, and validation happens before write with no partial file on failure.

### Decision: Read-merge-validate-write with `0600` temp+rename

```go
result, err := config.LoadSettings(filepath.Join(configDir, "settings.json"))
if err != nil {
    return fmt.Errorf("existing settings.json is unreadable (%v): back it up or rename it aside, then re-run init — refusing to merge from defaults over a corrupt file", err)
}
existing := result.Settings
merged := *existing // copy top-level
target := chosenRole // "collector" or "server"
newSection := buildSectionFromPromptOrFlags(target, flags, interactiveDefaults[existing])
if target == "collector" { merged.Collector = newSection.(*config.CollectorConfig) } else { merged.Server = newSection.(*config.ServerConfig) }
if err := merged.Validate(); err != nil { return err } // before any I/O beyond read
tmp := filepath.Join(configDir, "settings.json.tmp")
if err := os.WriteFile(tmp, json.MarshalIndent(merged, "", "  "), 0600); err != nil { return err }
return os.Rename(tmp, filepath.Join(configDir, "settings.json"))
```

- A load error on an existing `settings.json` aborts the merge (FR-004/FR-006): `init` never silently merges from `DefaultSettings` over a corrupt file — the other role's valid section must survive; the error names the file, the load error, and the remediation (back up or rename aside, then re-run).
- `--config` dir writability is checked via `os.Stat` before attempt; not-writable → error naming path, no truncated file (edge case).
- Ctrl-C during huh prompt → huh returns error → `init` exits non-zero, no write (edge case).
- `slackBotToken` plaintext is never written by `init` (edge case): loader's `UnknownKeys` scan is not replayed into the new file; init only writes the struct it constructed, so legacy key cannot reappear.
- Idempotency: existing values prefill huh defaults; submitting
  identical values produces a byte-equal file (still valid to
  rewrite; mtime may advance but content identical).
- Ordering vs contracts §1.8 (validation failure → no file
  written): the `--role` guard (T014) and traversal guard (T022)
  run before `scaffoldConfigDir` creates anything; the scaffold's
  empty `settings.json` template is only reached after validation
  passes and the role-aware atomic write (T018) supersedes it.

### Rationale
- Temp+rename is the same durability pattern as `FileStateStore.Save` and avoids truncation under `ENOSPC`.
- Merge-not-replace satisfies dual-role host correctness: M1+lap1 dev host can run both roles from one `settings.json`.

### Alternatives considered
| Alternative | Rejected because |
|-------------|-----------------|
| `os.WriteFile` directly to `settings.json` | Truncates before write; power loss mid-write leaves a half-written JSON that fails the next `LoadSettings` |
| `json.Marshal` without `0600` (default 0644) | Violates constitution VI(b) owner-only precedent and would expose endpoint/SSH target + any future secret-adjacent field to other users |
| Require `--force` to overwrite existing role section | Breaks FR-005 idempotency expectation; operator should be able to re-run init to tweak `ingestEndpoint` without a special flag |

---

## Decision 8: Test Strategy — No Live Slack, Hermetic Fakes, Parity with Existing Patterns

### Context
Spec's independent-test paragraphs require full testability with fakes and temp config for all three stories. Project standard is `-race -count=1` with `t.TempDir()`.

### Decision: Per-command test file plus shared helpers

- `internal/cli/selfservice_test.go` extended: table tests for `init` (empty config dir → collector/server created, existing collector preserved on server add, non-interactive missing `--role` error, idempotent re-run, traversing `--config` rejection, atomic-write no-partial) and `doctor` (collector-only → 6 checks, server-only → 4 checks, dual-role → both suites labeled, Ollama gated off → no Ollama checks, Chrome down → Slack/token skipped, all pass vs exit 1 on fail).
- `internal/cli/status_test.go` extended: collector path (missing state → "no state yet" + scope listing, happy path sorted, corrupt → diagnostic; orphaned conversation marked; dual-role both sources + `--source` filter; traversal error line; mtime unchanged assertion).
- Fakes: `httptest.Server` for ingest health (`/healthz` → 200/non-200), `net.Listen("tcp", "127.0.0.1:0")` for SSH/ingestBind, `chrome.FakeSession` or interface stab for `IsSlackURL`/`ExtractCredentials`/`ValidateAuth`, `ollama.FakeServer` via `httptest` + `Endpoint` override.
- `pkg/config` validators are tested elsewhere; init/doctor/status tests only need one positive/negative path per validator (the validator's own tests own exhaustive coverage).
- No new `go.mod` dependency; `modernc.org/sqlite` only if server-status SQL query is wired (decision deferred to implementation — fallback is file-present probe).

---

## Open Risks

No open research questions remain. Implementation risks to watch:

- **SQLite driver for `status` server path**: If the server-status query is wired, choose between `mattn/go-sqlite3` (CGO) and `modernc.org/sqlite` (pure Go) based on the `#28/#29` server build's choice; status must use the same driver to read `slack.db`. First-ship can ship the file-present probe + mtime/age reporting without SQL, adding the query once the driver decision is final.
- **Chrome credential extraction timeout**: `ExtractCredentials` + `ValidateAuth` share Chrome's 5s context; on slow M1 the 5s window may need tuning to 10s (observed in `setup-browser` which uses 15s for extraction).
- **SSH target → host:port mapping**: `SSHTarget` allow-list shape is not necessarily `net.SplitHostPort` parseable when port is absent; `sshAddr()` must add `:22` default and handle `user@host` user-strip before dial.
