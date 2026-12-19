# Implementation Plan: Role-Aware CLI for v2 Collector and Server

**Branch**: `007-v2-cli-roles` | **Date**: 2026-12-05 | **Spec**: [spec.md](./spec.md)
**Input**: Feature specification from `/specs/007-v2-cli-roles/spec.md`

## Summary

Update the three self-service CLI commands `init`, `doctor`, and `status` for the v2 two-role model whose config surface (`CollectorConfig`/`ServerConfig` + validation) landed in #20. `init` becomes role-aware — interactive huh select for `collector` vs `server` plus non-interactive `--role`/`--ingest-endpoint` flags, merges the inactive role section, aborts with a clear error when an existing `settings.json` is unreadable or corrupt (never merges from defaults over a file it could not read — FR-004), defaults to current values on re-run, validates merged `Settings` via `Settings.Validate`, and writes atomically with 0600 (FR-001..FR-006). `doctor` detects active role(s) from loaded `settings.json` and runs the six collector checks (Chrome, Slack tab, token via browser credential path, Ollama gated on `enabled`, SSH reachability, ingest health) and/or the four server checks (dataDir writable, ingest listening on loopback bind, `slack.db` fresh/readable, MCP config valid) labeled by role, with pass/warn/fail + remediation hints and exit 1 only on fail (FR-007..FR-011, FR-018). `status` becomes read-only, always exit 0, sourcing per-conversation `last_seen ts` + counts from `collector-state.json` (collector) or `slack.db` (server), deterministic sorted output, handling dual-role with optional `--source` filter and degraded states gracefully (FR-012..FR-016). `setup-browser` is retained unchanged per Decision Record (FR-017).

## Technical Context

**Language/Version**: Go 1.25.0 (go.mod; single static binary per constitution II)  
**Primary Dependencies**: cobra v1.10.2 (CLI), charmbracelet/huh + lipgloss (interactive prompts + styled output), `pkg/config` (`CollectorConfig`/`ServerConfig`, `DefaultCollector*`/`DefaultServer*`, `Settings.Validate`, `LoadSettings`, `DefaultConfigDir`, traversal/HTTPS/allow-list/loopback validators from #20), `pkg/collector/state.go` (`CollectorState`, `FileStateStore`, `StateFileName`, collector-state JSON shape from #23/006), `pkg/chrome` (CDP via `pkg/chrome/chrome.go`, `IsSlackURL`, `ExtractCredentials`), `pkg/slackapi` (`BrowserClient`, `ValidateAuth`, `auth.test`), `pkg/ollama` (`NewClient`, `Ping`, `ModelAvailable`), `pkg/secrets` (secretStore plumbing already in selfservice.go), stdlib `net/http`/`net`/`net/url`/`os`/`path/filepath` for SSH dial + ingest health + dataDir/MCP/`slack.db` probes, `github.com/zalando/go-keyring` (existing, not new)  
**Storage**: JSON files in `~/.get-out/` (config root per 003-distribution, honoring global `--config` override) — `settings.json` (0600, optional `collector`/`server` sections), `conversations.json` (scope, read-only for status collector path), `collector-state.json` (new shape per 006: flat JSON object keyed by conversation ID + reserved `users` key; read-only for status), plus server `dataDir` (`~/.get-out/data` default) containing `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` (0600/0700, not directly read by this change) and `slack.db` (SQLite, read-only for server status/doctor; existence assumed per #28/#29, out of scope to build); secrets in OS keychain via `pkg/secrets` (doctor hints secrets, never logs them); no database for init (file I/O only; no DB)  
**Testing**: `go test -race -count=1 ./...` (project standard per AGENTS.md); unit + integration with temp config dirs via `t.TempDir()` + `--config` override, `collector.MemoryStateStore`/`FileStateStore` for status collector path, fakes/stubs for `chrome.Connect`/`slackapi.ValidateAuth`/`ollama.Client` (via `httptest.Server`), `net.Listen` loopback stubs for SSH `collector.sshTarget` + `server.ingestBind` + ingest health, file fixtures for `server.dataDir`/`slack.db` (mtime freshness) + MCP config; verify atomic write (no partial `settings.json`), deterministic sort, read-only status (mtimes unchanged), exit codes, traversal rejection, non-interactive error paths  
**Target Platform**: macOS (M1 collector primary, launchd-capable) + Linux (lap1 server secondary); single Go CLI binary on both hosts; dual-role host (both sections present) supported  
**Project Type**: Single Go binary (CLI) — single-project layout per constitution II + AGENTS.md Project Structure  
**Performance Goals**: SC-001: `get-out init` interactive flow completes in <2 min and produces a file passing `Settings.Validate`; SC-004/SC-005: `get-out status` renders deterministic per-conversation output for up to 200 conversations in <1s with zero filesystem writes (mtime-stable) and always exits 0; `get-out doctor` completes local battery in <5s (Chrome 2s, Slack tab 5s, Ollama 5s, SSH dial 2s, ingest health 2s, dataDir/slack.db probes <100ms; timeouts bounded, not unbounded); writes are atomic (rename, no truncation)  
**Constraints**: Security First (constitution VI): never hardcode tokens; secrets via browser session or `pkg/secrets` only; `settings.json` 0600 + config dir 0700; never log token/cookie/raw content; traversal guard (`..` segment rejected, no probe on traversing path); HTTPS `ingestEndpoint` (non-empty host, no userinfo), SSH `sshTarget` allow-list `[user@]host[:port]`, loopback-only `ingestBind` (127.0.0.1/localhost/[::1] + port 1-65535) — all enforced by `pkg/config` validators consumed, not re-implemented; `doctor` non-blocking hygiene warnings (plaintext `slackBotToken` CC-FR-004, orphaned Drive files) preserved; `doctor` exits 0 on pass/warn, 1 on fail; missing `slack.db` is warn/fail not panic; Ollama checks gated on `ollama.enabled==true`; `status` degraded states are diagnostic lines, never failure exits; `setup-browser` retained unchanged per FR-017  
**Scale/Scope**: Personal v2: operator-curated `conversations.json` typically <10 conversations (DMs/group DMs/channels), tens to low-hundreds users in collector state, hundreds of entries; doctor covers 6 collector + 4 server checks; status supports 200-conversation deterministic output; dual-role (`collector`+`server` in same `settings.json`) valid but secondary

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | ✅ Pass | This slice is CLI self-service only (no collector logic). Doctor's token-valid check reuses the existing browser credential path (`pkg/chrome` ExtractCredentials + `slackapi.ValidateAuth` via `auth.test`) — no manual OAuth/API keys required; no new extraction surface. |
| II. Go-First Architecture | ✅ Pass | All `internal/cli` changes are pure Go; single binary; no new non-Go runtime. Dependencies are existing (huh/lipgloss/cobra/config/chrome/slackapi/ollama) or stdlib `net`/`http` for health probes — no external service SDK beyond already-present stacks. |
| III. Stealth & Reliability | ✅ Pass | Chrome CDP via `pkg/chrome` unchanged; natural headers preserved; rate-limit handling not touched. Doctor SSH/ingest probes are one-shot TCP/HTTP dials with bounded timeouts, not bulk Slack API calls — no new headless flags. |
| IV. Two-Tier Extraction Strategy | ✅ Pass | Collector Tier 1 (API Mimicry) / Tier 2 (DOM fallback) unchanged. This change only diagnoses health and writes config; no extraction strategy change. |
| V. Concurrency & Resilience | ✅ Pass | Phase 0 suspension refers to removed Drive export, not to `collector-state.json` checkpoint (reinstated #20-#27/#34). Init's atomic write + merge preserves checkpoint-resume capability (FR-014, #34): no partial file, no inactive-role clobber. Status's read-only contract preserves non-blocking lens for `#23` contract. |
| VI. Security First | ✅ Pass | No hardcoded `xoxc`/cookies. Tokens read from browser session at runtime via existing seam; init never writes `slackBotToken` plaintext (edge case); doctor never logs secrets; files 0600/0700; traversal/HTTPS/allow-list/loopback enforced at `pkg/config` boundary — not weakened. |
| VII. Output Format (retired per #19/#34) | ✅ Pass | Drive retired; v2 local archive contract (`raw/` JSONL + `slack.db` + ingest) applies. This slice consumes `collector-state.json` and `slack.db` as read-only sources, does not reintroduce Drive/Markdown export. |
| VIII. Google Drive Integration (retired per #19) | ✅ Pass | No Drive dependency — fully removed in #19; doctor's orphaned-Drive warnings are retained warnings-only per plan decision, not new Drive I/O. |
| IX. Documentation Maintenance | ✅ Pass | AGENTS.md/README.md/config examples updates required for new `init` flags and `doctor`/`status` role-aware behavior are tracked as tasks; no doc gate bypass. |

**Initial gate: PASS. No violations — proceeding to Phase 0.**

**Re-check after Phase 1 design: PASS.** Detailed design in `research.md`, `data-model.md`, and `contracts/cli.md` preserves all principles: browser-only token path (I), Go single binary (II), bounded probe timeouts without new stealth surface (III), no extraction change (IV), atomic init + non-blocking status preserving checkpoint contract (V), 0600/no-secret-log/traversal/HTTPS/allow-list/loopback enforced by reusing `pkg/config` validators (VI), retired output surfaces stay retired (VII/VIII), docs tracked.

**Website Documentation Gate (AGENTS.md)**: This change updates user-facing CLI commands (`get-out init --role`, role-aware `get-out doctor`, `get-out status --source`) and the onboarding flow for both v2 roles. A GitHub issue in `unbound-force/website` tracking required documentation updates MUST be filed before the implementing PR merges. *(Superseded 2026-12-07: get-out is not an Unbound Force project and has no website; the gate was removed from AGENTS.md and no `unbound-force/website` issue is required.)*

## Project Structure

### Documentation (this feature)

```text
specs/007-v2-cli-roles/
├── plan.md              # This file (/speckit.plan command output)
├── research.md          # Phase 0 output — role-aware init, doctor suites, ingest/SSH probes, status sources
├── data-model.md        # Phase 1 output — Settings roles, HealthCheck, StatusRow, CollectorState/slack.db entities
├── quickstart.md        # Phase 1 output — init/doctor/status verification per role
├── contracts/           # Phase 1 output — CLI command contracts
│   └── cli.md           # init, doctor, status, setup-browser command schemas + exit codes
└── tasks.md             # Phase 2 output (/speckit.tasks command — NOT created by /speckit.plan)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go       # CLI entry point (register commands via internal/cli)
├── internal/cli/
│   ├── root.go               # Base command + global flags (--config, --chrome-port, verbose, no-keyring)
│   ├── selfservice.go        # CHANGED: role-aware init (huh select, --role/non-interactive flags, load-error abort, merge + atomic write + validate) + role-aware doctor (6 collector + 4 server checks, labeled suites)
│   ├── collect.go            # collect command (unchanged by this change; load-bearing for status/doctor deps)
│   ├── status.go             # CHANGED: read-only per-conversation status — collector-state.json vs slack.db, deterministic sort, --source filter, degraded states, always exit 0
│   ├── ingest.go             # ingest receiver cobra wrapper (unchanged; health endpoint contract consumed by doctor)
│   ├── helpers.go            # Shared formatting helpers (shared)
│   └── spinner.go            # Progress spinner (shared)
├── pkg/
│   ├── chrome/               # Chrome DevTools Protocol client (Connect, ListTargets, ExtractCredentials, IsSlackURL) — unchanged, reused by doctor
│   ├── slackapi/             # Slack API client (BrowserClient ValidateAuth/auth.test, ratelimit, errors) — unchanged, reused by doctor
│   ├── rawrecord/            # Raw JSONL record contract (RecordPath, FilePerm/DirPerm) — unchanged, not directly touched
│   ├── collector/            # Incremental streaming collector (state.go CollectorState/FileStateStore, scope.go) — unchanged, read by status/doctor
│   ├── ollama/               # Ollama REST client + Granite Guardian (NewClient Ping ModelAvailable) — unchanged, reused by doctor gated on enabled
│   ├── config/               # Configuration loading (types.go Settings/CollectorConfig/ServerConfig + Validate + applyDefaults + DefaultConfigDir, load.go LoadSettings/LoadConversations) — unchanged, consumed for role detection + validation
│   ├── secrets/              # SecretStore interface + KeychainStore/FileStore — unchanged (doctor hints only)
│   ├── models/               # Shared domain types (ConversationType)
│   └── ingest/               # Append-only HTTP ingest receiver (appender, opts, Server Run, /healthz) — unchanged, health contract consumed by doctor
├── config/                   # Configuration files (gitignored except examples)
│   ├── settings.json.example # Application settings with optional collector/server sections — reference for init field set
│   ├── conversations.json    # Conversations to export (scope source for status display names)
│   └── people.json           # User ID → name mappings (optional for status display names; not authoritative)
└── ~/.get-out/               # Runtime config dir (default per DefaultConfigDir, honoring --config override)
    ├── settings.json         # Role-aware config (0600, collector and/or server present)
    ├── conversations.json    # Scope source (status display names, scope listing on degraded status)
    ├── collector-state.json  # Collector checkpoint (flat JSON object by conversation ID + reserved users key; 0600; lives directly in configDir — the root NewFileStateStore(configDir) defines; collector.stateDir does not relocate it in this slice)
    ├── chrome-data/          # Dedicated Chrome profile (setup-browser, collector)
    └── data/                 # Server dataDir (default) — raw/ JSONL tree + slack.db (SQLite, freshness window 24h)
```

**Structure Decision**: Single-project CLI layout per constitution II + AGENTS.md (Go 1.25 single binary). This slice reuses existing packages (`pkg/config`, `pkg/collector/state.go`, `pkg/chrome`, `pkg/slackapi`, `pkg/ollama`, `pkg/ingest`, `pkg/secrets`) without adding new packages — new logic lives in `internal/cli/selfservice.go` (role-aware init + role-aware doctor) and `internal/cli/status.go` (role-aware status), keeping the seam count low. `init` consumes `pkg/config/types.go` validators (HTTPS, allow-list, loopback, traversal) rather than re-implementing them; `doctor` maps each check to a testable `func(*doctor) checkX(...)` helper with injectable dialers/clients (net.DialTimeout, http.Client, ollama.Client) so every pass/warn/fail path is unit-testable with temp dirs + loopback listeners + httptest.

## Complexity Tracking

> **Fill ONLY if Constitution Check has violations that must be justified**

| Violation | Why Needed | Simpler Alternative Rejected Because |
|-----------|------------|-------------------------------------|
| — | — | — |

No constitution violations to justify. All new code follows existing `internal/cli` patterns (cobra + huh/lipgloss + `doctor` struct with `pass`/`warn`/`fail`/`hint` helpers + `runDoctorChecks(w, home, goos)` test seam; `statusCore(w)` test seam; atomic file writes via temp+rename).
