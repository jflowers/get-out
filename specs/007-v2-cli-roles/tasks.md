# Tasks: Role-Aware CLI for v2 Collector and Server

**Input**: Design documents from `/specs/007-v2-cli-roles/`
**Prerequisites**: plan.md (required), spec.md (required for user stories), research.md, data-model.md, contracts/cli.md, quickstart.md

**Tests**: Tests are explicitly requested in this feature — spec Independent Test paragraphs (US1-US4), quickstart §1-6, and plan Testing strategy require hermetic unit + integration tests with `t.TempDir()` + `--config` override, fakes/stubs (`httptest.Server`, `net.Listen` loopback, `chrome`/`slackapi`/`ollama` stubs), atomic-write, deterministic-sort, read-only mtime, and exit-code assertions. All test tasks are included.

**Organization**: Tasks are grouped by user story to enable independent implementation and testing of each story.

**Active Tech Constraints**: `settings.json` 0600 and
config dir 0700; secrets via `pkg/secrets` only
(never plaintext `slackBotToken`); HTTPS /
allow-list / loopback / traversal enforced by
`pkg/config` reuse (Security First,
FR-001..FR-018); timeouts bounded (Chrome 2s /
Slack 5s / Ollama 5s / SSH 2s / ingest 2s);
dual-role valid (FR-004).

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (e.g., US1, US2, US3)
- Include exact file paths in descriptions

## Path Conventions

- **Single project**: `internal/cli/`, `pkg/` at repository root
- Paths assume single Go binary layout per plan.md Project Structure / AGENTS.md

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Verify toolchain, config surface, and design input readiness before any code changes

- [x] T001 Verify build and prerequisites per plan Technical Context in repo root — run `go build -o get-out ./cmd/get-out && go vet ./...` and confirm Go 1.25.0, cobra v1.10.2, charmbracelet/huh+lipgloss, `pkg/config` CollectorConfig/ServerConfig types are present in `pkg/config/types.go`
- [x] T002 Review feature design inputs in `specs/007-v2-cli-roles/` — confirm spec.md FR-001..FR-018, plan.md Project Structure, data-model.md entities, contracts/cli.md §§1-5, quickstart.md §0 build + clean-dir steps, and research.md Decisions 1-8 are loaded and consistent
- [x] T003 [P] Record active tech constraints in `specs/007-v2-cli-roles/tasks.md` scope — note `settings.json` 0600/0700, secrets via `pkg/secrets` only (never plaintext `slackBotToken`), HTTPS/allow-list/loopback/traversal enforced by `pkg/config` reuse, timeouts bounded (Chrome 2s/Slack 5s/Ollama 5s/SSH 2s/ingest 2s), dual-role valid

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: Shared helpers and role-detection plumbing that every user story depends on — MUST complete before any story phase

**⚠️ CRITICAL**: No user story work can begin until this phase is complete

- [x] T004 Add or centralize `hasTraversalSegments` helper for `--config`/`stateDir`/`dataDir` traversal guard in `internal/cli/helpers.go` (currently in `internal/cli/collect.go`; expose for reuse by `init`/`doctor`/`status` without stat'ing traversing paths) — preserves SC-003/FR-003 boundary
- [x] T005 Add injectable seams and interface types for hermetic doctor/status tests in `internal/cli/selfservice.go` (declare `dialFunc = net.DialTimeout` var, `httpClient` interface var, `chromeConnector` interface for `chrome.Connect`/`ListTargets`/`ExtractCredentials`, `ollamaClient` seam) and document seam usage per research.md Decisions 4-5
- [x] T006 Extend `doctor` struct with `section(title string)` labeled header helper in `internal/cli/selfservice.go` — prints `── <Title> ──` separator when dual-role detected, no-op when single-role; keep existing `pass`/`warn`/`fail`/`hint` counters and `formatDoctorSummary` behavior unchanged
- [x] T007 Add `StatusRow` shared model and `resolveDisplayName` + sorted-ID helper in `internal/cli/status.go` per data-model.md StatusRow — `ConversationID`, `DisplayName` resolved via `collector.CollectionScope.ByID[id].Name` or DB `conversations.name` with fallback to ID-only, `Source`, `LastSeenTS`, `MessageCount *int`, `InScope` bool, sorted by `ConversationID`
- [x] T008 Register `--source collector|server` flag on `statusCmd` in `internal/cli/status.go` (validate against allow-list, error naming allowed values; ignored with documented behavior when only one role present per contracts/cli.md §3.2)

**Checkpoint**: Foundation ready — user story implementation can now begin in parallel

---

## Phase 3: User Story 1 — Init Asks Role and Writes Correct Settings (Priority: P1) 🎯 MVP

**Goal**: `get-out init` prompts for host role (collector vs server) and writes the matching validated section to `settings.json` with merge preservation, atomic 0600 write, non-interactive `--role` path, and idempotent re-run

**Independent Test**: Run `get-out init --role collector --ingest-endpoint https://ingest.example.invalid --ssh-target lap1 --state-dir <tmp>/state --slack-workspace-url https://app.slack.com --config <tmp>` and verify `settings.json` contains `collector` section passing `Settings.Validate` with no `server` section; repeat for `--role server --data-dir <tmp>/data --ingest-bind 127.0.0.1:8080`

**Acceptance Scenarios**: spec.md US1 §1-5, FR-001..FR-006, contracts/cli.md §1, quickstart §1-2, Edge Cases (missing --role / plaintext slackBotToken / Ctrl-C / unwritable dir)

### Tests for User Story 1

- [x] T009 [US1] Add table tests for new-collector init (empty dir → collector section created with HTTPS/allow-list values, 0600, no server key, `LoadSettings` round-trips) in `internal/cli/selfservice_test.go`
- [x] T010 [US1] Add table tests for add-server-to-existing-collector merge (existing collector byte-equal after add, merged `Settings.Validate` passes, both roles present) in `internal/cli/selfservice_test.go`
- [x] T011 [US1] Add table tests for idempotent re-run (same role keep-or-change via flag keep vs endpoint B change, server section preserved, invalid-merge blocked) in `internal/cli/selfservice_test.go`
- [x] T012 [US1] Add failure-path tests for non-interactive guard per FR-006 and contracts/cli.md §1.4/§1.6 in `internal/cli/selfservice_test.go` — missing `--role` names `--role collector|server` with no file, `http://` ingestEndpoint names `collector.ingestEndpoint`, `lap1; rm -rf` sshTarget names allow-list, `../escape` stateDir names traversal, `0.0.0.0:8080` binds names loopback; all with no partial `settings.json` written (atomicity: original file unchanged or absent, tmp cleaned)

### Implementation for User Story 1

- [x] T013 [US1] Define `initFlags` struct and register new init flags in `internal/cli/selfservice.go` — `--role collector|server`, `--slack-workspace-url`, `--ingest-endpoint`, `--ssh-target`, `--state-dir` (collector), `--data-dir`, `--ingest-bind`, `--mcp-config` (server); remove `initNonInteractive` `--non-interactive` legacy flag; wire `cmd.MarkFlagRequired` NOT used — manual validation naming `--role collector|server` exactly per spec edge case
- [x] T014 [US1] Implement non-interactive guard and role validation in `internal/cli/selfservice.go` — when stdin not TTY and `--role` absent → error naming `--role collector|server`, MUST NOT write file (spec Edge Case 1); when `--role` present but role-inactive flag supplied (e.g., `--ingest-bind` with collector) either error naming mismatch or ignore per contracts/cli.md §1.2, MUST NOT persist into wrong section
- [x] T015 [US1] Implement collector flag-to-config builder `buildCollectorConfig(flags, existing *config.Settings)` in `internal/cli/selfservice.go` — populate `CollectorConfig{IngestEndpoint, SSHTarget, StateDir}` from flags with fallback to existing value when flag empty; empty `IngestEndpoint` valid per `CollectorConfig.Validate` non-empty check; validate via temporary `Settings{Collector: built}` before merge
- [x] T016 [US1] Implement server flag-to-config builder `buildServerConfig(flags, existing *config.Settings)` in `internal/cli/selfservice.go` — populate `ServerConfig{DataDir, IngestBind, MCPAccessConfig}` similarly; empty `MCPAccessConfig` means unconfigured per FR-003; validate via temporary `Settings{Server: built}`
- [ ] T017 [US1] Implement merge semantics `mergeSettings(existing, role, newSection)` in `internal/cli/selfservice.go` — `LoadSettings` tolerant of legacy keys → copy top-level `Settings` → replace only chosen role pointer (`st.Collector` or `st.Server`) preserving inactive pointer byte-equal → `Merged.Validate()` before any write (FR-004/FR-006); document that dual-role requires two invocations per spec Clarifications
- [ ] T018 [US1] Implement `atomicWriteSettings(path string, s *config.Settings)` helper in `internal/cli/selfservice.go` — `json.MarshalIndent(s, "", "  ")` → `os.WriteFile(tmp, 0600)` → `os.Rename(tmp, target)` per research.md Decision 7; create `configDir` with 0700 when missing; pre-check `os.Stat(configDir)` writability naming path with no truncated file on edge case; never re-emit legacy `slackBotToken` (only struct-constructed merge is marshaled)
- [ ] T019 [US1] Implement interactive huh prompt flow `initInteractive(existing, role)` in `internal/cli/selfservice.go` — first form `huh.NewSelect[string]().Title("Which role does this host fill?").Options(collector/server).Value(&role)` with preselect on existing role; second form per-role field `huh.Input` prompts seeded with `existing` values as defaults (empty submit keeps current), each `Validate` calling the `pkg/config` validator chain via one-field `Settings.Validate` (reuse, never duplicate regexes per research.md Decision 2); invalid re-prompts inline; `slackWorkspaceUrl` common to both roles
- [ ] T020 [US1] Wire Ctrl-C and idempotency handling in `internal/cli/selfservice.go` — huh error → return error, no write, exit non-zero per spec Edge Case 9; identical re-run values produce byte-equal file on stable `MarshalIndent` formatting; update `initCmd.Long` to document new flags, per-role prompts, merge behavior, and HTTPS/allow-list/loopback/traversal validation via reusing `pkg/config` validators
- [ ] T021 [US1] Update `runInit` orchestration to call flag builders or interactive flow based on TTY in `internal/cli/selfservice.go` — detect via `isTerminal()` (helpers.go); sequence: `scaffoldConfigDir` → `migrateFiles` → branch: flags present ? `buildCollector/ServerConfig` + `mergeSettings` + `atomicWriteSettings` : `initInteractive` + same merge/write path → `secrets.Migrate` → next-steps box; all validation errors return with field prefix (`collector.ingestEndpoint:`) before I/O beyond read
- [ ] T022 [US1] Add traversal guard for `--config` path itself before any probe in `internal/cli/selfservice.go` — `hasTraversalSegments(configDir)` or `validatePathNoTraversal` → error naming path with `..`, no `Stat` on traversing path per SC-003; propagate same guard to `scaffoldConfigDir` and `atomicWriteSettings`

**Checkpoint**: At this point, User Story 1 should be fully functional and testable independently — a fresh host can produce a valid `settings.json` for either role via interactive or non-interactive invocations, and a dual-role host via two invocations, with no partial writes

---

## Phase 4: User Story 2 — Doctor Diagnoses Collector Health (Priority: P1)

**Goal**: `get-out doctor` on a collector host runs six collector checks plus baseline checks, labeled by role, with pass/warn/fail per check, remediation hints, bounded timeouts, and correct exit codes

**Independent Test**: Seed `settings.json` with `collector` section, stub Chrome reachability / Slack tabs / token valid / Ollama / SSH dial / ingest health, and verify six collector checks produce expected pass/fail output; dual-role labels and Ollama gating also verified

**Acceptance Scenarios**: spec.md US2 §1-7, FR-007..FR-011 (collector), FR-018 baseline, contracts/cli.md §2, quickstart §3+§5, Edge Cases (Chrome missing→token skipped, Ollama disabled, sshTarget unset→lap1)

### Tests for User Story 2

- [ ] T023 [P] [US2] Add doctor harness tests for collector-only matrix in `internal/cli/selfservice_test.go` — cases: all-pass (6 collector + baseline pass), Chrome down (Slack/tab skipped as warn not pass/fail, token skipped), Ollama enabled vs disabled (when `ollama.enabled==true` run checks else skipped), `sshTarget==""` defaults to `lap1`, `ingestEndpoint==""` warns not fails; assert pass/warn/fail counts, labeled sections absent on single-role, exit follows `failCount>0`

### Implementation for User Story 2

- [ ] T024 [US2] Implement role detection and suite orchestration in `internal/cli/selfservice.go` — extend `runDoctorChecks(w, home, goos)` per research.md Decision 3 skeleton: `LoadSettings` degrade to defaults on error (warn not crash per CS-005) → baseline checks (existing `checkConfigDir`, `checkOrphanedDriveCredentials`, `checkPlaintextSlackToken`, `checkOrphanedExportIndex`, `checkLegacyService`, `checkConversations`, `checkPeople`, `checkCollectorState`) → if `settings.Collector != nil` run collector suite labeled `── Collector ──` only when dual-role else inline; each suite failure MUST NOT suppress other suite's results
- [ ] T025 [US2] Reuse and preserve existing collector checks as-is in `internal/cli/selfservice.go` — `checkChrome(chromePort)` 2s `GET http://127.0.0.1:{port}/json/version`, `checkSlackTab`/`evalSlackTargets` via `chrome.Connect`+`ListTargets` (5s) + `IsSlackURL` counting, `checkOllama(endpoint, model)` 5s Ping+ModelAvailable; ensure baseline pass/warn/fail counts remain stable except for newly added rows
- [ ] T026 [US2] Implement `checkTokenValid(port)` in `internal/cli/selfservice.go` — `chrome.Connect` → `ExtractCredentials` (xoxc + d cookie) → `slackapi.NewBrowserClient(token, cookie)` → `ValidateAuth(ctx)` 5s timeout; pass on auth ok, fail on auth error with hint `get-out setup-browser`, skipped as warn when no Slack tab (edge case: MUST be skipped not reported as pass per spec) — reuse `setup-browser` credential path, never log secrets
- [ ] T027 [US2] Implement `checkSSHReach(target)` in `internal/cli/selfservice.go` — map `SSHTarget` allow-list value to `host:port` via helper `sshAddr(target)` that strips `user@` prefix, applies `net.SplitHostPort` with `:22` default when port absent, handles `user@host` per research.md Open Risks; `net.DialTimeout("tcp", sshAddr, 2s)` injectable via `dialFunc` var for tests; when `target==""` use `config.DefaultCollectorSSHTarget` (`lap1`); pass if dial ok, fail with target + hint to check SSH config/keys
- [ ] T028 [US2] Implement `checkIngestHealth(endpoint)` in `internal/cli/selfservice.go` — derive health URL per research.md Decision 4: `url.Parse(IngestEndpoint)` → replace path with `/healthz` keeping scheme/host/port → `GET {scheme}://{host}/healthz` 2s injectable `httpClient`; when `IngestEndpoint==""` skip with warn "no ingestEndpoint configured"; pass 200, fail non-200/dial error with endpoint URL + tunnel hint; never POST a batch
- [ ] T029 [US2] Gate Ollama checks on `ollama.enabled` in `internal/cli/selfservice.go` — condition `doctorSettings.Ollama != nil && Ollama.Enabled` per FR-010 before any Ollama probe; when false/MISSING no Ollama pass/fail counted (spec Edge Case 5); when true, apply defaults `DefaultOllamaEndpoint`/`DefaultOllamaModel` when fields empty before calling `checkOllama`
- [ ] T030 [US2] Enforce traversal guard before any filesystem probe for collector doctor paths in `internal/cli/selfservice.go` — `validatePathNoTraversal` on `collector.stateDir` before state probe; `..` traversal reports validation error diagnostic, no probe, per spec Edge Case 7

**Checkpoint**: At this point, User Stories 1 AND 2 should both work independently — a collector host passes six collector checks on a healthy M1 and fails visibly when Chrome/SSH/ingest are unreachable, with dual-role hosts labeled and baseline warnings preserved

---

## Phase 5: User Story 3 — Doctor Diagnoses Server Health (Priority: P1)

**Goal**: `get-out doctor` on a server host runs four server checks (dataDir writable, ingest listening, slack.db fresh, MCP config valid) plus baseline, labeled by role, with pass/warn/fail and correct exit codes

**Independent Test**: Seed `settings.json` with `server` section, create `slack.db` fixture with mtime, stub ingest bind port via `net.Listen`, provide/omit MCP config, and verify four server checks produce expected pass/warn/fail output with freshness window and bind address named

**Acceptance Scenarios**: spec.md US3 §1-5, FR-007 (server)..FR-009, FR-011 (server), contracts/cli.md §2.4 server suite, quickstart §4+§5, Edge Cases (traversal, stale DB warn, MCP empty→skip)

### Tests for User Story 3

- [ ] T031 [P] [US3] Add doctor harness tests for server-only matrix in `internal/cli/selfservice_test.go` — cases: all-pass (dataDir writable, ingest listening on 127.0.0.1:0 listener, slack.db fresh, MCP valid), dataDir missing/not-writable→fail, ingest down→warn/fail with bind addr, slack.db missing→warn, stale (mtime -30h) warn naming 24h window, unreadable→fail, MCP missing/invalid→warn, MCP empty→skipped; no traversal probe on `..` paths; assert four server check outcomes, labeled section absent on single-role

### Implementation for User Story 3

- [ ] T032 [US3] Extend `runDoctorChecks` server suite branch in `internal/cli/selfservice.go` — when `settings.Server != nil` run server suite labeled `── Server ──` only when dual-role (otherwise inline) per research.md Decision 5; ensure dual-role hosts run both collector and server suites independently with additive `pass/warn/fail` counts and `os.Exit(1)` iff `failCount>0`
- [ ] T033 [US3] Implement `checkDataDirWritable(path)` in `internal/cli/selfservice.go` — `validatePathNoTraversal` first (spec Edge Case traversal, no probe on failure); else `os.Stat` isDir + `os.CreateTemp(path, ".doctor-probe-*")` write→close→remove; when `path==""` use `DefaultServerDataDir` with `~` via `os.UserHomeDir`; pass dir+writable, fail missing/not-dir/not-writable with path + hint `mkdir -p`/`chmod 700`
- [ ] T034 [US3] Implement `checkIngestListening(bind)` in `internal/cli/selfservice.go` — `net.DialTimeout("tcp", server.ingestBind, 2s)` injectable dial; pass dial ok, warn/fail on refused per spec US3 scenario 3 (either warn or fail acceptable but MUST name bind addr and hint `get-out ingest`); when `bind==""` use `DefaultServerIngestBind` 127.0.0.1:8080; no HTTP probe — TCP dial suffices for "listening"
- [ ] T035 [US3] Implement `checkSlackDB(dataDir)` in `internal/cli/selfservice.go` — path `filepath.Join(dataDir, "slack.db")` per data-model.md ServerDatabase; `validatePathNoTraversal` on `dataDir` before Stat; then `os.Stat` missing→warn "no DB yet — run ingest+SQLite build"; else mtime `age = time.Since(mtime)` `fresh = age < 24h` (Clarifications 24h cadence) + `os.Open` readable probe (not SQL, avoids `go-sqlite` CGO in doctor); pass present+fresh+readable with age, warn if missing/stale naming age+window, fail if unreadable with error; no SQL query
- [ ] T036 [US3] Implement `checkMCPConfig(path)` in `internal/cli/selfservice.go` — when `mcpAccessConfig==""` skip (FR-009 gating, Edge Case MCP empty); else `os.Stat` existence + lenient parse (`json.Unmarshal` or YAML map attempt) → pass when valid map; missing→warn, invalid→warn with parse error; always report path in diagnostic per contracts/cli.md §2.4 S4
- [ ] T037 [US3] Handle no-role baseline state in `internal/cli/selfservice.go` — when both `Collector==nil && Server==nil` skip both suites, run only baseline checks (`configDir`, legacy/orphans, conversations/people/collectorState) and add hint `No role configured — run: get-out init --role collector|server` per FR-007 and contracts/cli.md §2.3; ensure baseline exit follows its own `failCount`
- [ ] T038 [US3] Preserve non-role hygiene warnings and never log secrets in `internal/cli/selfservice.go` — `checkPlaintextSlackToken` (CC-FR-004) warn-only key name, never value; orphaned Drive/service warnings stay warn-only; no check outputs token/cookie/`slack.db` rows per research.md Decision 2 and plan Security First constraint
- [ ] T039 [US3] Add dual-role combined integration test for doctor exit independence in `internal/cli/selfservice_test.go` — seed both roles, collector ingest health fail, server checks pass, verify both `── Collector ──`/`── Server ──` headers present, `failCount` includes collector failure → exit 1 and server rows still printed; plus baseline-only test `settings.json {}` yields only baseline + no-role hint

**Checkpoint**: All doctor role-aware behavior complete — collector-only, server-only, dual-role labeled, and baseline-only hosts all report the correct suite subset with bounded timeouts and proper warn/fail/hint semantics

---

## Phase 6: User Story 4 — Status Shows Per-Conversation Progress (Priority: P2)

**Goal**: `get-out status` is read-only, always exit 0, and reports per-conversation `last_seen ts` + counts sorted deterministically from `collector-state.json` (collector) or `slack.db` (server), handling dual-role with `--source` filter and all degraded states

**Independent Test**: Seed fake `collector-state.json` (collector) or temp `slack.db` with two conversations and rows, run `get-out status`, and verify per-conversation `last_seen ts` and counts sorted deterministically; verify missing/corrupt/traversal degraded diagnostics still exit 0 and mtimes unchanged

**Acceptance Scenarios**: spec.md US4 §1-6, FR-012..FR-016, contracts/cli.md §3, quickstart §6, Edge Cases (missing state=healthy first-run, corrupt→diagnostic+recovery, traversal, orphan not-in-scope marker, dual-role --source filter)

### Tests for User Story 4

- [ ] T040 [US4] Add collector-source status tests in `internal/cli/status_test.go` — missing `collector-state.json` → "no state yet" + `conversations.json` scope listing with zero counts exit 0; happy sorted IDs `[C012ABC34, G098WXYZ1]` with displayName from `conversations.json`, `last_seen ts` line and thread-count annotation, orphan `(not in current scope)` marker; `..` traversal diagnostic with no probe; all exit 0
- [ ] T041 [US4] Add degraded-state read-only tests in `internal/cli/status_test.go` — corrupt JSON/DB (inject `{ not valid json}`) → diagnostic naming path + error + recovery hint (`inspect/fix or remove`, `rebuild from ingest`) exit 0; capture mtimes of state file/DB/configDir before/after `statusCore` call and assert unchanged (FR-012/SC-005); `slack.db` missing → "no database yet" + scope zero counts
- [ ] T042 [US4] Add server-source and dual-role status tests in `internal/cli/status_test.go` — server missing DB → diagnostic exit 0; server present (file-probe mode without SQL driver reports file presence/size/freshness, with driver reports `SELECT max(ts), count(*)` rows per data-model.md ServerDatabase query sorted); dual-role → both blocks labeled `── collector state ──`/`── server database ──`; `--source collector|server` filter restricts to one block, invalid `--source` value errors with allowed values

### Implementation for User Story 4

- [ ] T043 [US4] Implement role-aware dispatch `statusCore(w io.Writer)` in `internal/cli/status.go` — `config.LoadSettings(settings.json)` never fatal (degrade to defaults) → `hasCollector = settings.Collector != nil`, `hasServer = settings.Server != nil` → switch: dual ? dispatch by `sourceFlag` (`""` → both blocks labeled, `"collector"` → collector only, `"server"` → server only) : single → its block : neither → diagnostic `no role configured — run get-out init --role`; always `return nil` (exit 0) per FR-012 except flag misuse; keep existing `os.Stat(configDir)` context line at end
- [ ] T044 [US4] Implement `statusFromCollector(w, configDir, sourceFilter)` in `internal/cli/status.go` — `collector.NewFileStateStore(configDir)` (the same store/resolution `collect` writes through; `collector.stateDir` does not relocate the checkpoint in this slice — spec FR-013, keep this resolution identical to collect's so `--state-dir` operators never get a silent "no state yet") → traversal `..` error → diagnostic named per contracts/cli.md §3.4 no probe; else `os.Stat(store.Path)` missing → `"no state yet — first get-out collect creates collector-state.json"` + scope listing from `config.LoadConversations` with zero counts; else `store.Load()` corrupt → diagnostic with `Path`+error+recovery hint; happy path → sorted IDs via `sort.Strings` → each line `"{id} [{DisplayName}] last_seen {LastSeenTS} ({len(Threads)} thread checkpoints)"` or without threads suffix; `InScope` false → `(not in current scope)` suffix; `conversations.json` absence is warning not fatal
- [ ] T045 [US4] Implement `writeDBSummary(w, dbPath string)` server block in `internal/cli/status.go` — derive `dataDir = settings.Server.DataDir` with `DefaultServerDataDir` fallback and `configDir` override handling; traversal guard on `dataDir`; `filepath.Join(dataDir, "slack.db")` → `os.Stat` missing → diagnostic `no database yet — run ingest + SQLite build` + scope listing; else readable `os.Open` probe; when SQLite driver linked (`modernc.org/sqlite` or `mattn/go-sqlite3` matching #28/#29 choice) `sql.Open("...?mode=ro")` → `SELECT conversation_id, max(ts), count(*) FROM messages GROUP BY conversation_id ORDER BY conversation_id`; each row maps to `StatusRow{ConversationID, LastSeenTS: maxTs, MessageCount: &count, Source: "server"}` sorted; displayName from DB `conversations.name` or `conversations.json` fallback; orphan marking same as collector; print header `server database (<dbPath> — {size} bytes, fresh {age} ago): N conversation(s)` per contracts/cli.md §3.7
- [ ] T046 [US4] Implement graceful degraded-state coverage for traversal/corrupt paths across all sources in `internal/cli/status.go` — `..` in `--config`/`stateDir`/`dataDir` → surfaced as `contains ".." traversal segments —` diagnostic line matching collector loader refusal (spec Edge Case 10), no `Stat`/`Open` on traversing path; corrupt/unreadable state or DB → `Path`+error+recovery action, always exit 0; scope `conversations.json` missing or containing conversation not in state/DB still renders orphan marker (spec Edge Case 11)
- [ ] T047 [US4] Enforce read-only invariant and deterministic sort in `internal/cli/status.go` — status may never call `os.WriteFile`/`Create`/`Save` on state, DB, or configDir; assert in-code comment per plan Constitution V; every happy-path row output sorted by `ConversationID` (`sort.Strings`) per FR-013/FR-014; SC-004/SC-005 200-conversation <1s budget via O(N log N) sort and no `raw/` scan
- [ ] T048 [US4] Wire `statusCmd` help and `--source` validation in `internal/cli/status.go` — `Use: "status"`, `Short: "Show per-conversation freshness (read-only, always exits 0)"`, Long describing collector vs server sources, dual-role `──` labels, degraded diagnostics, read-only guarantee; `PersistentPreRunE` style not needed beyond flag; `RunE: runStatus` still `statusCore(os.Stdout); return nil`

**Checkpoint**: All user stories should now be independently functional — status renders collector, server, dual-role labeled, and degraded states in deterministic order with zero filesystem writes

---

## Phase 7: Polish & Cross-Cutting Concerns

**Purpose**: Cross-story invariants, documentation, verification, and the retained `setup-browser` decision

- [ ] T049 Retain `setup-browser` unchanged and verify command still registered per FR-017 in `internal/cli/selfservice.go` — ensure `rootCmd.AddCommand(setupBrowserCmd)` present, `get-out --help` and `get-out setup-browser --help` list the 5-step wizard, no new checks added to it (orthogonal to `doctor`); add smoke assertion to `internal/cli/selfservice_test.go` that `setup-browser` command exists and short still references dedicated Chrome profile `~/.get-out/chrome-data`
- [ ] T050 Verify doctor hygiene warning retention in `internal/cli/selfservice.go` — confirm `checkOrphanedDriveCredentials`, `checkOrphanedExportIndex`, `checkLegacyService`, `checkPlaintextSlackToken` (CC-FR-004), and `checkCollectorState` non-blocking behavior still run as baseline in every doctor invocation regardless of role; each warns only never fails, matching plan Constraints and spec FR-018
- [ ] T051 Verify no secret leakage across init/doctor/status in `internal/cli/selfservice.go` and `internal/cli/status.go` — audit: init never writes plaintext `slackBotToken` (only constructed `Settings` → Marshal), init output shows `✓ <field> = <value>` with no raw token/cookie, doctor never logs token/cookie/`slack.db` rows, helpers `safePreview`/`truncateURL` used wherever credential context is shown
- [ ] T052 Update user-facing CLI docs per plan IX in `README.md` and `AGENTS.md` — document `get-out init --role collector|server` flags (including `--slack-workspace-url`), non-interactive `--role collector|server` requirement, per-role fields with HTTPS/allow-list/loopback/traversal semantics (noting `pkg/config` reuse), `get-out doctor` role-aware suites with 6+4 check tables and dual-role labels, `get-out status --source collector|server` filter and degraded diagnostics, `~/.get-out/{settings.json,data/slack.db,collector-state.json}` paths honoring `--config`, and `setup-browser` retention note
- [ ] T053 Validate permission invariants in repo — verify `settings.json` written 0600 (temp 0600 before rename), config dir 0700, `raw/` 0600/0700 per pkg/rawrecord unchanged, doctor `checkConfigDir` permissions-broader-than-0700 warn preserved, and no new secret file with weaker perms
- [ ] T054 Run quickstart.md validation for all roles in repo root per `specs/007-v2-cli-roles/quickstart.md` — execute §0 build, §1 new collector (interactive + non-interactive + validation gates), §2 add server via merge + idempotent re-run + loopback guard, §3-4 collector/server doctor checks, §5 dual-role labeled suites, §6 collector first-run / happy sorted / corrupt / orphan / traversal / dual-role + --source filter; capture `get-out doctor` and `get-out status` outputs and exit codes
- [ ] T055 Run full CI parity gate in repo root — `go vet ./...` clean, `go test -race -count=1 ./...` pass, `go build -o get-out ./cmd/get-out && ./get-out --help | grep -E 'init|doctor|status|collect|ingest|setup-browser'` all present, and verify `go vet`/`go test` cover the new `init`/`doctor`/`status` tests with pass/warn/fail counts, traversal rejections, atomic no-partial, deterministic sort, and mtime-stable read-only assertions

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: No dependencies — can start immediately
- **Foundational (Phase 2)**: Depends on Setup completion — BLOCKS all user stories
- **User Stories (Phase 3+)**: All depend on Foundational phase completion
  - User stories can then proceed in parallel (if staffed)
  - Or sequentially in priority order (P1 → P1 → P1 → P2)
- **Polish (Final Phase)**: Depends on all desired user stories being complete

### User Story Dependencies

- **User Story 1 (P1) Init** (Phase 3): Can start after Foundational (Phase 2) — No dependencies on other stories; but all later stories (doctor needs settings.json fixture, status needs checkpoint/DB fixture) benefit from its presence in tests
- **User Story 2 (P1) Collector Doctor** (Phase 4): Can start after Foundational (Phase 2) — Depends on T006 doctor `section()` seam and T005 injectable dial/client seams; logically after US1 for fixtures but mechanically independent (fakes substitute for live init)
- **User Story 3 (P1) Server Doctor** (Phase 5): Can start after Foundational (Phase 2) — Shares T006 `section()` and T005 seams with US2; extends same `runDoctorChecks` orchestration — can be staffed in parallel with US2 on different helpers or sequentially after US2 to avoid same-file merge conflicts
- **User Story 4 (P2) Status** (Phase 6): Can start after Foundational (Phase 2) — Depends on T007 StatusRow model and T008 --source flag; independent of doctor (read-only, never calls doctor helpers) and of init (uses `config.LoadSettings` fixtures); can be staffed in parallel with doctor stories on separate files (`internal/cli/status.go` vs `internal/cli/selfservice.go`)

### Within Each User Story

- Tests (if included) MUST be written and FAIL before implementation (TDD expectation per research.md Decision 8; optional-but-included here because spec/plan explicitly request them)
- Flag registrations and helpers before orchestration wiring (`runInit`/`runDoctorChecks`/`statusCore`)
- Builders/validators before merge/write paths (init)
- Single-check helpers (`checkSSHReach`/`checkIngestHealth`/etc.) before suite orchestration branches
- Core implementation before edge-case/traversal coverage
- Story complete before moving to next priority

### Parallel Opportunities

- All Setup tasks marked [P] can run in parallel
- Foundational tasks on independent files ([P] where different files, no same-file edits) can run in parallel — but T005-T006 both touch `internal/cli/selfservice.go`, so they MUST be sequential; T007 (status.go) and T008 (status.go) are sequential with each other but parallelizable against T004 (helpers.go) when file sets don't overlap
- Once Foundational completes, US2 (selfservice.go) and US4 (status.go) can run in parallel on separate files; US2 and US3 both touch selfservice.go, so only one should own the doctor file at a time — prefer US2 then US3 sequentially, or split by helper functions with careful merge
- All tests for a user story marked [P] can run in parallel against each other once that story's test file scaffolding exists, but not against the implementation that must still FAIL first
- Different user stories can be staffed in parallel by different team members on different files: US4 (`internal/cli/status.go` + `internal/cli/status_test.go`) parallelizes cleanly against US2/US3 (`internal/cli/selfservice.go` + `internal/cli/selfservice_test.go`)
- T009-T012 tests and T013-T022 implementation within US1 are NOT parallel against each other (tests verify implementation), and T009-T012 all write `internal/cli/selfservice_test.go` so they are sequential among themselves too (MP-017) — authored as independent table cases within one sequential pass of the test file

---

## Parallel Example: User Story 1

```bash
# Sequence all tests for User Story 1 (T009-T012 all write internal/cli/selfservice_test.go — NOT parallel, MP-017):
Task: "Add table tests for new-collector init in internal/cli/selfservice_test.go" [T009]
Task: "Add table tests for add-server-to-existing-collector merge in internal/cli/selfservice_test.go" [T010]
Task: "Add table tests for idempotent re-run in internal/cli/selfservice_test.go" [T011]
Task: "Add failure-path tests for non-interactive guard in internal/cli/selfservice_test.go" [T012]
# All four write the same file — run them sequentially (or in one editing pass), never as parallel workers.

# Launch all test helpers for User Story 2 together (different file path, parallelizable):
Task: "Add doctor harness tests for collector-only matrix in internal/cli/selfservice_test.go" [T023 covers all cases sequentially]
```

## Parallel Example: User Story 4 (status — parallelizes against doctor on a different file)

```bash
# US4 touches internal/cli/status.go and internal/cli/status_test.go, NOT selfservice.go —
# the US4 story as a whole is safe to run in parallel with US2/US3 doctor work (different files).
# But T040-T042 all write internal/cli/status_test.go — NOT parallel among themselves (MP-017);
# run them sequentially (or in one editing pass), never as parallel workers:
Task: "Add collector-source status tests in internal/cli/status_test.go" [T040]
Task: "Add degraded-state read-only tests in internal/cli/status_test.go" [T041]
Task: "Add server-source and dual-role status tests in internal/cli/status_test.go" [T042]
Task: "Implement statusCore dispatch in internal/cli/status.go" [T043]
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Complete Phase 1: Setup (T001-T003) — prerequisites and design input gated
2. Complete Phase 2: Foundational (T004-T008) — CRITICAL: `hasTraversalSegments` seam, injectable dial/client seams, `section()` helper, `StatusRow` type, `--source` flag
3. Complete Phase 3: User Story 1 (T009-T022) — role-aware `init` with both interactive and non-interactive paths, merge, atomic write
4. **STOP and VALIDATE**: Test US1 independently — run T009-T012 tests with `go test -race -count=1 ./...`, then manual quickstart §1-2 on temp dirs
5. Deploy/demo if ready — a valid `settings.json` for either role already unblocks later doctor/status demos even before those stories land

### Incremental Delivery

1. Complete Setup + Foundational → Foundation ready (Phases 1-2, T001-T008)
2. Add User Story 1 → Test independently → Deploy/Demo (MVP! Phase 3, T009-T022)
3. Add User Story 2 → Test independently → Deploy/Demo (Collector doctor: 6 checks, Phase 4, T023-T030)
4. Add User Story 3 → Test independently → Deploy/Demo (Server doctor: 4 checks, dual-role labels, Phase 5, T031-T039) — can be merged with US2 for one doctor release
5. Add User Story 4 → Test independently → Deploy/Demo (P2 Status: collector/DB/dual-role/--source/degraded read-only, Phase 6, T040-T048)
6. Each story adds value without breaking previous stories — earlier stories' tests (init merge/idempotency, doctor baseline-only, status first-run) guard against regression
7. Polish → quickstart §§0-7 + CI gate + docs (Phase 7, T049-T055)

### Parallel Team Strategy

With multiple developers:

1. Team completes Setup + Foundational together (T001-T008) — agree on seam names (`dialFunc`, `httpClient`, `sshAddr`, `deriveIngestHealthURL`, `section`) and `StatusRow` shape before branching
2. Once Foundational is done:
   - Developer A: User Story 1 (T009-T022, owns `internal/cli/selfservice.go` init half) — blocks other doctor work on that file, so announce file ownership
   - Developer B: User Story 2 (T023-T030, owns same `selfservice.go` doctor-collector half) — coordinate with A via branch-then-merge or by splitting init vs doctor helpers into distinct functions/files
   - Developer C: User Story 4 (T040-T048, owns `internal/cli/status.go` + `status_test.go`) — runs fully in parallel, no file conflict with A/B
3. After A delivers init, B delivers collector doctor; C delivers status in parallel
4. Developer B continues to US3 (T031-T039, extends doctor file B already owns) while whoever is free polishes (T049-T055)
5. Stories complete and integrate independently — integration risk concentrated only in `internal/cli/selfservice.go` (`init` + `doctor` sharing one file), mitigated by the foundational seam agreement and by keeping `runInit` vs `runDoctorChecks` helper sets disjoint

---

## Notes

- [P] tasks = different files, no dependencies — within this feature many tasks share `internal/cli/selfservice.go`, so most are sequential; [P] applies only to setup/foundational tasks on genuinely independent files — status test tasks T040-T042 all write `internal/cli/status_test.go` and are sequential among themselves (MP-017), and US4 parallelizes against doctor stories only at story level (different files), not task level
- [Story] label maps task to specific user story for traceability (FRs → Tasks: FR-001..FR-006 → T009-T022, FR-007/FR-008/FR-010/FR-011/FR-018 → T023-T030, FR-007/FR-009/FR-011 → T031-T039, FR-012..FR-016 → T040-T048)
- Each user story should be independently completable and testable per its Independent Test paragraph — use `--config <t.TempDir()>` and `--chrome-port` overrides, fakes (`httptest.Server` for `/healthz`, `net.Listen` for bind/SSH), and mtime assertions
- Verify tests fail before implementing (research.md Decision 8 TDD posture) — contract test for ingest health URL derivation, table tests for merge preservation, etc., exist to catch the "wrong health path" or "inactive section clobbered" regressions that manual review misses
- Commit after each task or logical group (e.g., T013→T014, T024→T026) — small commits ease the `research.md` Open Risk review (SQLite driver choice vs file-probe fallback, `ExtractCredentials` timeout tuning, `sshAddr` port default handling)
- Stop at any checkpoint to validate story independently — US1 checkpoint means `settings.json` already validates for doctor fixtures; US2+US3 checkpoint means `get-out doctor` output + exit codes are the daily pre-flight lens
- Avoid: vague tasks, same-file parallel ownership without coordination, cross-story dependencies that break independence (doctor MUST NOT depend on status's DB wiring, status MUST NOT call doctor checks, both MUST NOT re-implement `pkg/config` validators — reuse `Settings.Validate` per research.md Decision 2)
