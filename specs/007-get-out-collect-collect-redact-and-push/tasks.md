# Tasks: get-out collect — Collect, Redact, and Push over SSH Tunnel

**Branch**: `007-get-out-collect-collect-redact-and-push` | **Spec**: [spec.md](./spec.md) | **Plan**: [plan.md](./plan.md)

## Phase 1: Foundations — Tunnel and Push Packages

- [x] T001 — Create `pkg/tunnel` with probe and manager [P]
  - Create `pkg/tunnel/manager.go` with `Options{SSHTarget, LocalAddr, RemoteAddr, SSHPath, DialTimeout}` validation (allow-list SSHTarget, loopback local/remote hosts)
  - Implement `Probe()` via `net.DialTimeout` and `Ensure(ctx)` that probes then spawns `ssh -N -L` via injected exec seam when absent
  - Return cleanup func that kills only owned tunnel; reuse when probe succeeds
  - Tests: `tunnel/manager_test.go` with `net.Listen` probe cases, spawn seam, reuse vs spawn

- [x] T002 — Create `pkg/push` HTTP client for POST /ingest [P]
  - Create `pkg/push/client.go` with `Options{IngestURL, Client *http.Client, MaxRetries, Logger}`, `PostBatch(ctx, []MessageRecord) (Result, error)`, bare array POST, 30s timeout, 3 retries on 5xx/network
  - Handle 413/400 as non-retriable transport error, 5xx retriable with backoff, parse `IngestResponse{Accepted,Duplicate,Rejected,Errors}`
  - Tests: `push/client_test.go` with `httptest.Server` cases (200, 200-with-rejected — whole batch is transport failure, no advance per FR-009, 413, 5xx retry, network error, empty batch)

- [x] T003 — Define exit-code contract and helpers
  - Update `pkg/collector/errors.go` or create `internal/cli/exitcodes.go` with `ExitCode{Success=0, BadArgs=2, ConfigScope=3, Auth=4, Transport=5, Classifier=6, Partial=7, Unexpected=1}` constants and `collectExitError(summary, err) error` mapping
  - Document in code comments per FR-015; tests cover each mapping

## Phase 2: Collect Orchestration — Wiring Collector + Redact + Push

- [x] T004 — Refactor `internal/cli/collect.go` to support injection seams for redact and push
  - Extract `collectRun` dependencies: add `pusher` and `tunnelMgr` seams (interfaces `Pusher`, `TunnelManager`) alongside existing `wireBrowserClient`
  - Keep existing scope/state/collector construction; add validation for `ingestEndpoint` unconfigured → fail fast exit 3 before Slack/tunnel
  - Preserve per-conversation `RunSummary` printing; add tunnel ensure/teardown around run

- [x] T005 — Wire redaction: classify, fail-closed, then POST
  - In `collect.go` orchestration, classify and redact each record immediately before its batch-of-1 POST via `redact.Redactor.RedactBatch` through the `Classifier` seam (prod `ollama.Guardian` adapter, tests fake; `pkg/redact`'s batch interface is the adapter's internal shape — no 100-record POST buffer on M1)
  - On `Classify` error: return classifier exit code 6 for that record — its POST is withheld, its conversation's checkpoint does not advance past it, already-acked records earlier in the run stay advanced (FR-005 per-record fail-closed)
  - Tests: `collect_redact_test.go` with fake classifier pass/redact/error cases

- [x] T006 — Wire push: POST batches with ack-gated state advance
  - After redaction, `pusher.PostBatch` each batch; on 200 parse accepted/duplicate/rejected, advance `FileStateStore` checkpoints only for conversations whose records were in accepted batches
  - On transport error (413/5xx/network/unreachable): exit 5, unacked state not advanced; rejected records treated as transport error for this milestone
  - State writes remain atomic 0600 temp+rename; empty run leaves state byte-equal
  - Tests: `collect_e2e_test.go` (httptest ingest + fake Slack, advance on ack), `collect_exitcode_test.go` (state byte-equal on transport failure, exit-5 sub-vectors), `loadpushconfig_test.go` (target derivation) — the planned `collect_push_test.go` name was folded into these files

## Phase 3: Flags — --full and --conversation

- [x] T007 — Implement `--full` flag (re-stream from oldest)
  - Add `--full` bool flag to `collectCmd`; when set, omit `oldest` on history fetch for every conversation (pass `Full` through to `collector.Options`)
  - Extend `pkg/collector.Options` with `Full bool` if needed; adjust `Run` to skip oldest bound when Full
  - Tests: `collect_flags_test.go` — seed state with last_seen, run --full, verify re-fetched from oldest, ingest dedup no duplicates

- [x] T008 — Implement `--conversation <id>` flag (single-conversation restriction)
  - Add `--conversation` string flag; after scope load, validate ID in scope before any Slack/tunnel, filter scope to that one ID, advance only its checkpoint (others untouched)
  - Unknown ID → exit 2 fast with usage error
  - Composing `--full --conversation` re-streams that one ID from oldest
  - Tests: same `collect_flags_test.go` — scope filtering, unknown ID exit 2, composition, other checkpoints untouched

- [x] T009 — Update `internal/cli/collect.go` help text and flag wiring
  - Long help documents both flags, exit codes, and tunnel behavior; short help updated
  - Ensure `collectCmd` flags appear in `get-out --help` and `get-out collect --help`

## Phase 4: E2E and Resilience — Interrupted Push Resume

- [x] T010 — E2E test: fake Slack + fake classifier → local ingest → no duplicates [P]
  - Create `internal/cli/collect_e2e_test.go` (or `pkg/push/e2e_test.go`) that starts local ingest server on temp archive root (real `pkg/ingest.Server` on 127.0.0.1:0), seeds `FakeSlackClient` with paginated history + threads and `FakeClassifier` (one sensitive/one clean per conv), runs full collect→redact→push, verifies day files hold redacted placeholder + classifier provenance

- [x] T011 — E2E test: interrupted push resumes without loss or duplicates
  - Extend e2e suite: kill ingest mid-batch (close server before ack), verify state not advanced for interrupted conversations, restore ingest, re-run collector, verify archive holds every expected record exactly once and state advanced
  - Also test empty re-run: second immediate run emits zero ingest lines, state byte-equal
  - Sequencing: extends T010's suite file — MUST land after T010 (same file, no [P])

- [x] T012 — Gate the local `raw/` tree path out of M1 and retain the legacy emitter as a test seam
  - Gate `newRawTreeEmitter` / `rawTreeEmitter` behind the no-endpoint path only (retained per FR-019 as the test/pre-v2 seam — deletion would violate the retention requirement); M1 never writes `raw/` locally when an endpoint is configured — only `collector-state.json` is durable
  - Update `internal/cli/status.go` / `doctor` notes if they referenced local raw tree

## Phase 5: Polish — Exit Codes, Docs, and CI

- [x] T013 — Wire exit codes in `collectRun` and `main.go`
  - `collectRun` returns typed errors that `main.go` maps to `os.Exit(code)`; ensure `collectExitError` covers all FR-015 classes (auth global abort, transport, classifier, partial, bad args, config/scope, unexpected)
  - Tests: `collect_exitcode_test.go` exercises auth → 4, transport → 5, classifier → 6, bad arg → 2, partial → 7, success → 0 — reopened: the named file does not exist (mapping is covered by `TestCollectExitError` in collect_test.go, but the classifier → 6 case is unreachable until T005 lands, and the precedence combinatorial case is undelivered)

- [x] T014 — Update README.md and AGENTS.md
  - README: `collect` usage, flags `--full`/`--conversation`, exit codes table, SSH tunnel prerequisite (`collector.sshTarget`, fleet keys), verify `doctor` checks
  - AGENTS.md: project structure `pkg/push`/`pkg/tunnel`, build/run commands, active technologies line for this spec

- [x] T015 — Final validation: `go test -race -count=1 ./...` and `go vet`
  - Run full suite, fix any flakes, ensure ≥80% for `pkg/push`/`pkg/tunnel` and existing `pkg/collector`/`pkg/redact`/`pkg/ingest` not regressed — reopened: the ≥80% floor for `pkg/push`/`pkg/tunnel` provably fails while both packages have zero test files; the suite itself currently passes
  - Run `gaze` if available (informational)

- [x] T016 — File website documentation issue (governance gate)
  - File a docs-tracking issue in `unbound-force/website` covering the new `--full`/`--conversation` flags, the exit-code table 0–7, and the SSH tunnel prerequisite — filed as unbound-force/website#511

## Dependencies

- T001 and T002 are parallel foundations [P]
- T003 before T004-T006 (exit codes used by orchestration)
- T004 before T005/T006 (seams needed)
- T005 before T006 (redact before push)
- T007/T008 after T004 (flags in same file)
- T010 before T011 (T011 extends T010's suite file; same file, sequential)
- T012 after T006 (remove legacy after new path works)
- T013 after T004-T008 (exit codes finalized; T013's classifier→6 case needs T005)
- T014/T015 last (docs + validation; T015's coverage floor needs T001/T002)

## Test Traceability Matrix

Requirement-level edge cases and their covering tests, as verified at
review time. Gaps are recorded, not hidden: they flow to the code-review
gate as expected findings.

| Edge case / requirement | Covering tests |
|---|---|
| has_more empty page, thread_not_found, message-edit revision, per-thread latest_reply | `pkg/collector/collector_test.go`, `pkg/collector/state_test.go`, `pkg/collector/scope_test.go` (from #23) |
| Server-side duplicate dedup (re-run idempotence) | `pkg/ingest/append_test.go`, `pkg/ingest/handler_test.go`; E2E `TestCollect_E2E_FakeSlackToLocalIngest_NoDuplicates` (day files hold exactly one line per record) |
| Corrupt state → exit 3 fail-fast, no repair | `TestCollectRun_CorruptStateFailsFastWithoutRepair` |
| Missing scope → exit 3 | `TestCollectRun_MissingScopeFailsFast` |
| Partial failure → exit 7; all-failed → nonzero | `TestCollectRun_PartialFailureExitsSeven`, `TestCollectRun_EveryConversationFailedExitsNonZero` |
| Exit-code mapping (all FR-015 classes) | `TestCollectExitError` |
| Interrupted push resumes without loss | `TestCollect_E2E_InterruptedPushResumesWithoutLoss` |
| First run then idempotent re-run (state byte-equal) | `TestCollectRun_FirstRunThenIdempotentReRun` |
| Redaction placeholder + provenance values | `pkg/redact/redact_batch_test.go`, `pkg/redact/redact_test.go`, `pkg/redact/guardian_test.go` (fixture contract: data-model §9) |

Contractual behaviors with no covering test yet — each row
names the test to be delivered with the reopened tasks and
is blocking at the code-review gate:

| Behavior | Deliverable |
|---|---|
| FR-016 mid-run auth abort (acked predecessor stays durable, in-flight staged state discarded, exit 4) | behavioral scenario test alongside T013 (synthetic mapping in `TestCollectExitError` is not the scenario) |
| State-save failure (read-only state dir → exit 3, staged checkpoints not promoted, no false success) | T013-scope test via read-only state dir |
| Unconfigured-ingestEndpoint fail-fast (empty endpoint → exit 3 before Slack/tunnel) | T004-scope test; no current test covers it (every E2E configures an endpoint) |
| FR-017 non-loopback-http ingestEndpoint (`http://lap1.example.com/ingest`) → fail fast exit 3 before Slack/tunnel | T004-scope negative test alongside the unconfigured case — `pkg/config` covers config-load rejection, but no `internal/cli` test exercises the command-level fail-fast (every E2E uses a valid loopback endpoint) |
| 200-with-rejected response (whole batch transport failure, no advance — FR-009) | T002 `push/client_test.go` case |
| FR-012 Full non-regression (`greatestSeen := storedLastSeen` — checkpoint never moves backward) | `pkg/collector` Full re-stream test alongside T007 |
| FR-019 negative assertion (endpoint configured → no local `raw/` tree written) | T012-scope positive+negative control pair |
| FR-021 credential hygiene (no Slack tokens, Authorization headers, or raw record text in errors/logs) | negative test alongside T001/T002 (assert error strings never contain token material) |

Known open gaps — reopened as tasks (delivered via the implement step,
then validated by the code-review gate):

- T001 is reopened: `pkg/tunnel/manager_test.go` was never written —
  probe/reuse/spawn/teardown behavior is untested at unit level.
- T002 is reopened: `pkg/push/client_test.go` was never written —
  200/413/5xx-retry/network-error paths are exercised only indirectly
  via the E2E happy path and interrupted-push test.
- T005 is reopened: redaction is not wired into the collect path —
  `tryRedactor` in `internal/cli/collect.go` is a placeholder returning
  nil (unconfigured) and its result is discarded; records POST
  unredacted and exit code 6 is unreachable from the redaction stage.
- T007/T008 are reopened: `--full` and `--conversation` have no test
  coverage (`collectFull = true` and a non-empty `collectConversation`
  appear in no test); the unknown `--conversation` → exit 2 path has no
  direct test.
- T010 is reopened: the E2E does not configure a classifier or assert
  redaction outcomes (placeholder + provenance in day files) — only
  line-count/no-duplicate and interrupted-push assertions exist.
- Exit-code precedence combinatorial coverage (auth 4 > transport 5 >
  classifier 6 > partial 7 > config/scope 3, FR-015) is a T013-scope
  follow-up deliverable once T005 makes exit 6 reachable.
- SC-001 (redaction placeholder + provenance in day files) and SC-006
  (classifier-down exits 6) are blocking at the code-review gate
  regardless of the spec-review outcome: they cannot pass until T005
  and T010 land.
