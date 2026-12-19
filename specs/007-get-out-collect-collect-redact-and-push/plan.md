# Implementation Plan: get-out collect — Collect, Redact, and Push over SSH Tunnel

**Branch**: `007-get-out-collect-collect-redact-and-push` | **Date**: 2026-12-05 | **Spec**: [spec.md](./spec.md)
**Input**: Feature specification from `/specs/007-get-out-collect-collect-redact-and-push/spec.md`

## Summary

Wire the three prior milestones into one unattended `get-out collect`
command on M1: incremental streaming collection (`pkg/collector` from
#23), sensitivity redaction (`pkg/redact` from #22 through the
`Classifier` seam), and SSH-tunnel POST to the lap1 ingest receiver
(`pkg/ingest` from #24). The command loads scope, extracts Slack
credentials via `pkg/chrome`, streams history + inline threads +
late-reply re-check + user profiles, classifies/redacts in batches,
opens or reuses an SSH local forward (fleet keys, `collector.sshTarget`),
POSTs bare JSON arrays to `POST /ingest`, and advances
`collector-state.json` only after the ingest ack. Flags `--full` and
`--conversation <id>` and a stable exit-code contract make the 15-minute
launchd run observable for alerting.

## Technical Context

**Language/Version**: Go 1.25.0
**Primary Dependencies**: `pkg/collector` (`Collector`, `WireSlackClient`,
`LoadCollectionScope`, `FileStateStore` — FR-003 thread/oldest/state
semantics), `pkg/redact` (`Classifier` interface, `Redactor` with
batching, fail-closed), `pkg/rawrecord` (`MessageRecord`,
`ValidateBytes`, `DedupKey`, `RecordPath`, `FilePerm` 0600 / `DirPerm`
0700), `pkg/ingest` (server contract consumed as client — `POST /ingest`
bare array, accepted/duplicate/rejected accounting), `pkg/config`
(`CollectorConfig` with `IngestEndpoint` HTTPS, `SSHTarget` allow-list,
`StateDir` traversal guard), `pkg/chrome` CDP credential extraction,
`pkg/slackapi` rate limiting, `cobra` v1.10.2 (CLI), `charmbracelet/log`
(logging)
**Storage**: JSON files in `~/.get-out/` (no database) —
`conversations.json` (scope, read-only), `collector-state.json` (single
JSON object keyed by conversation ID, 0600, atomic temp+rename, honoring
`--config` override). No local `raw/` tree — M1's only durable
artifact after ack is the state file (FR-010, FR-019). Records live on lap1
after ingest O_APPEND+fsync.
**Testing**: `go test -race -count=1 ./...`; fakes for Slack client
(`FakeSlackClient`), classifier (`FakeClassifier`), ingest (`httptest`
server + temp archive root), SSH tunnel (interface), plus per-file exit-code
assertions; e2e test against local ingest with fake Slack + fake classifier,
including interrupted-push resume (SC-001/SC-003)
**Target Platform**: macOS M1 launchd every 15 min (primary), Linux secondary
**Project Type**: Single Go binary (`cmd/get-out/main.go` entry point)
**Performance Goals**: One page + one thread page resident (bounded-memory);
typical 15-min run 5-20 new messages per conversation; M1 posts one record
per POST (batch-of-1, data-model §4) — a per-record POST round-trip
completes in <100ms on loopback; 413 on oversized body within 1s
**Constraints**: Owner-only state file (0600, atomic rename, FR-010),
fail-closed on classifier error (FR-005), ack-gated advance (FR-009),
SSH allow-list injection guard (FR-020), stable exit codes (FR-015), no
concurrent Slack calls bypassing limiter, no local `raw/` writes
**Scale/Scope**: Personal use; <10 conversations in scope, tens to low
hundreds of users in state-tracked set, single M1 collector host per launchd
interval

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Status | Notes |
|-----------|--------|-------|
| I. Session-Driven Extraction | ✅ Pass | Credentials exclusively via `pkg/chrome` CDP `localConfig_v2` `xoxc` + `d` cookie. No manual OAuth tokens (FR-001 of #23, consumed here). |
| II. Go-First Architecture | ✅ Pass | All new code in Go. New packages `pkg/push`, `pkg/tunnel` (or `internal/` equivalents) under existing Go layout. Single static binary, minimal deps (net/http, exec for ssh). |
| III. Stealth & Reliability | ✅ Pass | Reuses existing CDP session + natural headers + shared `ratelimit.go` pacing + 429 backoff. Ingest POST is separate downstream hop behind SSH forward. |
| IV. Two-Tier Extraction Strategy | ✅ Pass | Tier 1 API Mimicry exclusively: `conversations.history`, `conversations.replies`, `users.info`. No DOM scraping. |
| V. Concurrency & Resilience | ✅ Pass | Checkpoint reinstated as `collector-state.json` (FR-010) with per-conversation staging + ack-gated promote (FR-009). Resume on interrupt (SC-003). Failure isolation preserved; auth failure still global abort (FR-016). |
| VI. Security First | ✅ Pass | No hardcoded `xoxc`/cookies. Tokens in-memory only inside Slack client. State file 0600, atomic rename. SSH target validation enforces the exact FR-020 `validateSSHTarget` predicate — exactly `[user@]host[:port]` with non-empty `[a-zA-Z0-9.-_]` user/host segments and port 1-65535 (the earlier `^[a-zA-Z0-9._@:-]+$` summary in this table was strictly looser and is superseded by the spec); record fields never shell-expanded. Fleet keys assumed present, not provisioned here. |
| VII. Output Format | ✅ Pass | Drive retired per #19; v2 local archive contract consumed. Records validated via `rawrecord.ValidateBytes` before POST. |
| VIII. Google Drive Integration | ✅ Pass | Retired per #19. No Drive code. |
| IX. Documentation Maintenance | ✅ Pass | README/AGENTS updates tracked in tasks; CLI flags documented before merge. |

**Initial gate: PASS. No violations — proceeding to Phase 0.**

**Re-check after Phase 1 design: PASS.** Detailed design in `research.md`,
`data-model.md`, `contracts/collect.md` preserves all principles: ack-gated
state + 0600 atomic rename (VI), fail-closed redaction (VII), allow-list
SSH (VI), bounded-memory streaming (V).

**Website Documentation Gate (AGENTS.md)**: this change adds user-facing CLI
flags (`get-out collect --full`, `--conversation`) and a behavioral contract
(exit codes, SSH tunnel reuse). An issue in `unbound-force/website` tracking
required docs MUST be filed before the implementing PR merges (tracked as
task in phase). *(Superseded 2026-12-07: get-out is not an Unbound Force project and has no website; the gate was removed from AGENTS.md and no `unbound-force/website` issue is required.)*

## Project Structure

### Documentation (this feature)

```text
specs/007-get-out-collect-collect-redact-and-push/
├── plan.md              # This file
├── research.md          # Phase 0 output — tunnel, batching, state-advance, exit-code decisions
├── data-model.md        # Phase 1 output — CollectorRun, Batch, Tunnel, ExitCode entities
├── quickstart.md        # Phase 1 output — prerequisites, flags, verification
├── contracts/           # Phase 1 output — CLI + ingest PUSH contracts
│   ├── collect.md       # get-out collect flags, exit codes, stderr contract
│   └── push.md          # POST /ingest client contract (batch shape, retry)
└── tasks.md             # Phase 2 output (created by /speckit.tasks)
```

### Source Code (repository root)

```text
get-out/
├── cmd/get-out/main.go           # CLI entry point (wire collect command update)
├── internal/cli/
│   ├── root.go                   # Base command + global --config, --json-logs flag
│   ├── collect.go                # UPDATED: wire collector + redactor + pusher + tunnel; --full, --conversation, exit codes
│   ├── helpers.go                # Shared formatting helpers
│   ├── spinner.go                # Progress spinner (streaming loop)
│   ├── status.go                 # Show collector checkpoint status (read-only)
│   └── ingest.go                 # Existing get-out ingest (lap1 side, unchanged)
├── pkg/
│   ├── chrome/                   # CDP client — unchanged, reused
│   ├── slackapi/                 # Browser client + ratelimit — unchanged, reused
│   ├── rawrecord/                # Record contract a306e77 — consumed, not modified
│   ├── collector/                # #23 streaming collector — consumed (state, scope, streaming)
│   ├── redact/                   # #22 redaction — Classifier seam, fail-closed batching
│   ├── config/                   # #20 CollectorConfig/ServerConfig — consumed (IngestEndpoint, SSHTarget, StateDir)
│   ├── push/                     # NEW: ingest HTTP client — POST batches, parse response, error mapping
│   ├── tunnel/                   # NEW: SSH local-forward lifecycle — probe, open, reuse, teardown
│   └── ingest/                   # #24 server side — consumed as contract, not modified
└── .specify/memory/constitution.md
```

**Structure Decision**: New business logic in `pkg/push` (HTTP client) and
`pkg/tunnel` (SSH forward manager) — both testable without real Slack or lap1
via injected `http.Client`/`exec` seams. CLI layer `internal/cli/collect.go`
stays thin (flag parsing → `push.Run` / `collector.Run` orchestration).
Follows Go convention pack AP-001/AP-002/AP-007 and existing `pkg/collector`
injection pattern (Options/Result + Run, no global state).

## Phase 0: Research

**Status**: Complete
**Output**: [research.md](./research.md)

Key decisions:

1. SSH tunnel: `ssh -N -L <local>:127.0.0.1:<remotePort>` via `os/exec`,
   local port derived from `collector.ingestEndpoint` URL port (default 8765
   when absent), probe existing forward with `net.DialTimeout` before spawn,
   reuse when present, teardown only when we created it (FR-007/FR-008).
2. Batch POST: M1 posts one record per request — a bare JSON array with
   exactly one `MessageRecord` (batch-of-1, data-model §4) — via
   `net/http`, bounded retries on 5xx with
   backoff, 413/400 surfaced as transport error, per-record errors logged,
   exit code 5 on unreachable, ack-gated advance (FR-006, FR-009, FR-011).
3. Redaction batching: collect per-conversation pages, buffer up to N
   records, classify via `redact.Redactor` chunking, fail closed on error
   (FR-004/FR-005), then POST.
4. State advance: per-conversation checkpoint staged during stream, promoted
   only after batch ack with 0600 temp+rename (FR-009/FR-010), `collectRun`
   owns the `StateStore` lifecycle (injectable for tests via `MemoryStateStore`).
5. Exit codes: 0 success, 2 bad args/unknown conv, 3 config/scope, 4 auth,
   5 transport/lap1, 6 classifier, 7 partial, 1 unexpected (FR-015).

## Phase 1: Design & Contracts

**Status**: Complete
**Output**: [data-model.md](./data-model.md), [contracts/collect.md](./contracts/collect.md), [contracts/push.md](./contracts/push.md), [quickstart.md](./quickstart.md)

Key design decisions:

1. `pkg/push.Options` — canonical in data-model.md §8 (`IngestURL`,
   `HTTPClient`, `MaxRetries`, `Logger`) + `Pusher` interface
   `PostBatch(ctx, records) (Result, error)` with `Result` carrying
   `Accepted/Duplicate/Rejected` counts. Test seam via `httptest.Server`.
2. `pkg/tunnel.Options` — `SSHTarget`, `LocalPort`, `RemotePort`,
   `SSHPath`, `DialTimeout` + `Manager` with `Ensure(ctx) (cleanup func,
   error)` probing then spawning, `Probe()` helper for reuse (FR-007/FR-008).
3. `internal/cli/collect.go` flag wiring: `--full` bool, `--conversation`
   string, existing `--config`, validation before Slack/tunnel work (FR-012/
   FR-013/FR-014), composition `--full --conversation` keeps other checkpoints
   untouched (FR-014).
4. Orchestration order: load scope → validate flags/scope → extract creds →
   ensure tunnel → new collector with redactor → stream → classify → push →
   advance state per batch ack → report summary → exit code (FR-001).
5. Exit code mapping centralized in `collectExitError` helper, preserving the
   prior partial-success vs total-failure distinction and the new
   classifier/transport codes (FR-015).

## Phase 2: Tasks

**Status**: Complete — tasks.md generated (T001–T016); T001, T002,
T005, T007, T008, T010, T013, T015 are reopened with missing
deliverables (unit tests, redaction wiring, flag tests, E2E redaction
assertions, exit-code scenarios, coverage floor — see tasks.md's
traceability matrix) and are to be delivered via the implement step
before code review

## Testing Strategy

### Coverage Floor

- **≥80%** line coverage for `pkg/push/...` and `pkg/tunnel/...` (new code)
- **≥75%** for updated `internal/cli/collect.go` orchestration (thin CLI but
  flags + exit-code paths must be covered)
- Measurement: `go test -race -count=1 -coverprofile=coverage.out ./...`
- **Per-file derivation**: the ≥75% floor for `internal/cli/collect.go` is
  measured on the file itself, not the `internal/cli` package aggregate —
  derive it from the profile via `go tool cover -func=coverage.out` (or
  per-file parsing of `coverage.out`); package-level output alone cannot
  verify this floor.
- **Test-first ordering**: each reopened test task (T001, T002, T005, T007,
  T008, T010) delivers its named test file before or together with the
  implementation it covers — a reopened task is not complete without its
  test deliverable.
- **Coverage ratchet**: a drop below the floors above, or a coverage
  regression in the pre-existing `pkg/collector`, `pkg/redact`, and
  `pkg/ingest` packages, fails T015's validation gate — the floors are
  compared against the measured profile, not eyeballed.

### Test Tiers

| Tier | Scope | Technique |
|------|-------|-----------|
| Unit | `push/client.go` (POST, retry, 413/5xx handling), `tunnel/probe.go` (reuse detection), `tunnel/manager.go` (spawn/teardown) | `httptest.NewServer` + `t.TempDir()` + fake `exec` seam; no real SSH or Slack |
| Integration | `collect.go` flag validation, scope + state advance, full-wired collector → redactor → push loop | Fake Slack client + fake classifier + httptest ingest + temp state file + `MemoryStateStore`; assert state byte-equal on failure, exit code per class |
| E2E | SC-001 (fake Slack + fake classifier → local ingest → day files with redacted placeholder), SC-003 (kill ingest mid-batch → state not advanced → re-run → no duplicates) | Temp archive root ingest server on 127.0.0.1:0, fake Slack/classifier wiring, interrupted-push simulation via closing server or context cancel |
| Security | SSH allow-list, no shell-expand of record fields, 0600 state, traversal guard on `--config` | Assert `sshtarget` rejected on injection strings, `hasTraversalSegments` on `..`, no record text in error strings |

### E2E Isolation Constraints

Every E2E/integration test runs fully isolated — no shared mutable
state, no ambient ports, no writes outside the test's own temp tree:

- Each test creates its own `t.TempDir()` for config dir, archive
  root, and any state files — nothing under the real `~/.get-out/` is
  read or written.
- Ingest servers listen on `127.0.0.1:0` (ephemeral port), so tests
  never contend for a fixed port and cannot collide in `-race` or
  parallel runs.
- Each test writes its own `conversations.json`/`settings.json` and
  uses its own `collector-state.json` path — state assertions compare
  only the file the test created.
- No test depends on another test's execution order or leftovers;
  `collectFull`/`collectConversation`/`collectSSHPath`/`collectTunnelReadyTimeout`
  package variables are reset at test start via the `resetCollectFlags(t)`
  helper (delivered with the reopened T007/T008).

Known deviation (flows to the code-review gate): the `--full` and
`--conversation` flags, the ssh binary path (`collectSSHPath`, the
E2E stub seam that keeps the tunnel spawn path off a real ssh), and the
tunnel readiness window (`collectTunnelReadyTimeout`, the seam that lets
the interrupted-push E2E test shorten the spawn-fail wait below the
production 5s default) are stored in package-level variables in
`internal/cli/collect.go` rather than injected options — shared mutable
state per CS-007. The interim mitigation has landed: a
`resetCollectFlags(t)` helper invoked via `t.Cleanup` in every collect
test resets all four variables to their production defaults at call time
and again at test end, so no test can inherit a previous test's state.
This deviation is the **accepted approach for this change**, decided at
the 007 code-review gate: the isolation-correct fix (injecting an options
struct through `collectRun`, realizing data-model §8's `collectOptions`)
is explicitly deferred to a future change — it is not pending work owed
by 007's tasks.

### Exclusions

- Real SSH tunnel to lap1 with fleet keys excluded; loopback probe/reuse
  contract verified via `net.Listen` on local port and mock `ssh` binary via
  `exec` seam.
- Performance soak (50k messages, 15-min window) excluded from CI; covered
  by bounded-memory unit test (one page resident) and smoke timeout on loopback.

### Documentation & Content Coverage

- README.md (usage, flags `--full`/`--conversation`, exit codes, SSH tunnel)
  and AGENTS.md (project structure `pkg/push`/`pkg/tunnel`, build/run
  commands) are docs of record — tracked as tasks.
- `unbound-force/website` docs gate: file an issue tracking `get-out collect`
  docs before PR merge; blog/tutorial on v2 collector deferred to epic #18
  completion.

## Complexity Tracking

> No constitution violations to justify. All new code follows existing patterns
> (Options/Result + Run, interface injection, atomic state writes, allow-list
> validation).
