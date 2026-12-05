# Contract: Role-Aware CLI (`init`, `doctor`, `status`)

**Feature**: `007-v2-cli-roles` | **Date**: 2026-12-05 | **Branch**: `007-v2-cli-roles` | **Spec**: [spec.md](../spec.md) | **Research**: [research.md](../research.md) | **Data Model**: [data-model.md](../data-model.md)

This contract is the Phase-1 interface promise for the three commands this feature touches. It is spec-phase, not GoDoc — the implementer must satisfy it, and tests must cover it. It does not change `collect`, `ingest`, or the `pkg/*` packages except through `pkg/config`'s already-landed `CollectorConfig`/`ServerConfig` validators.

---

## 1. `get-out init` — Provision or re-provision a host's role

### 1.1 Purpose

Write or merge `settings.json` for one role (collector or server) with validation before write, atomic 0600 persistence, and idempotent re-run. The inactive role's section is never clobbered.

### 1.2 Invocation

```text
get-out init [--config <dir>] [--role collector|server]
             [--slack-workspace-url <url>]
             # collector-only (honored only when --role collector)
             [--ingest-endpoint <https-url>] [--ssh-target <allow-list>] [--state-dir <path>]
             # server-only (honored only when --role server)
             [--data-dir <path>] [--ingest-bind <host:port>] [--mcp-config <path>]
             # global
             [--chrome-port <port>]

Interactive: get-out init [--config <dir>]         # TTY → huh prompts for role + fields
Non-interactive: get-out init --role <role> [--flag ...]
```

**Flag ownership**:

| Flag | Collector | Server | Both |
|------|-----------|--------|------|
| `--role` | — | — | required in non-interactive; missing → error naming `--role collector\|server`, no file written |
| `--slack-workspace-url` | ✅ | ✅ | common field `slackWorkspaceUrl` |
| `--ingest-endpoint` | ✅ | — | `collector.ingestEndpoint` (must be `https`, non-empty host, no userinfo/whitespace) |
| `--ssh-target` | ✅ | — | `collector.sshTarget` (`[user@]host[:port]` allow-list `a-zA-Z0-9._-`, port 1-65535); default `lap1` when omitted |
| `--state-dir` | ✅ | — | `collector.stateDir` (no `..` traversal); default `~/.get-out/collector-state`; persisted but does not relocate the checkpoint in this slice (see §3.4) |
| `--data-dir` | — | ✅ | `server.dataDir` (no `..`); default `~/.get-out/data` |
| `--ingest-bind` | — | ✅ | `server.ingestBind` (loopback host 127.0.0.1/localhost/[::1] + port 1-65535); default `127.0.0.1:8080` |
| `--mcp-config` | — | ✅ | `server.mcpAccessConfig` (no `..`); empty means MCP not configured |
| `--config` / `--chrome-port` | — | — | pre-existing global flags (unchanged) |

Supplying a role-inactive flag (e.g., `--ingest-bind` with `--role collector`) is either ignored or errors with a message naming the mismatch — implementer chooses, but the behavior must be documented and tested. Role-inactive flags MUST NOT be persisted into the other section.

### 1.3 Interactive flow (TTY)

```
? Which role does this host fill? (collector / server)   [huh.Select]
  → collector: prompts for slackWorkspaceUrl, ingestEndpoint, sshTarget, stateDir
  → server:    prompts for slackWorkspaceUrl, dataDir, ingestBind, mcpAccessConfig
Each field: huh.Input with Validate calling the pkg/config validator for that field;
            existing value pre-filled from LoadSettings (idempotent re-run defaults, FR-005).
            Empty submission keeps current value.
Cancel (Ctrl-C): huh returns error → init exits non-zero, no file written.
```

**Output**: one `✓ <field> = <value>` per accepted field (no secrets), then `✓ settings.json written to {configDir}/settings.json`.

### 1.4 Non-interactive flow

- Require `--role collector|server` when stdin is not a TTY. Missing → `error: --role collector|server is required in non-interactive mode` (exact wording required), no file written (edge case).
- Require that role-required flags be present or defaultable:
  e.g., `--ingest-endpoint` for collector can be omitted only if
  an existing valid value already exists in `settings.json`;
  otherwise error naming the flag. An explicitly empty
  `--ingest-endpoint ""` behaves like an omitted flag —
  `buildCollectorConfig` (T015) falls back to the existing value;
  the missing-flag error fires only when no existing valid value
  remains. Empty means not-yet-configured per FR-002 and is
  valid at init.
- All flag values validated via `Settings.Validate()` before any write.

### 1.5 Merge semantics (FR-004, FR-005)

```
existing = LoadSettings(settings.json) // tolerant of legacy keys; missing file → defaults
merged = copy(existing)
if role == "collector" { merged.Collector = newCollectorSection } // replace only this pointer
else                   { merged.Server    = newServerSection    }
merged.Validate() // must pass before write
atomicWriteSettings(merged) // MarshalIndent "  " → tmp 0600 → Rename
```

- Inactive section pointer preserved byte-equal.
- Re-running for the same role with identical values is a logical no-op (byte-equal when formatting stable); still valid to rewrite.
- Dual-role host: two invocations (`init --role collector` + `init --role server`) produce `settings.json` with both sections.

### 1.6 Validation gate (FR-006)

- `merged.Validate()` before any write. Any error → returned to cobra with field prefix (`collector.ingestEndpoint: ...`, `server.ingestBind: ...`, etc.), no file created or overwritten.
- HTTPS for `ingestEndpoint`, allow-list for `sshTarget`, loopback-only for `ingestBind`, `..` guard for all path fields (`validatePathNoTraversal`). Empty `ingestEndpoint`/`sshTarget`/`mcpAccessConfig` is valid when the role's feature is not yet configured (per Validate's non-empty checks).

### 1.7 Write contract

- Path: `<configDir>/settings.json` (default `~/.get-out/`).
- Perms: temp file `0600`, directories `0700` (create `configDir` if missing).
- Atomicity: `WriteFile(tmp, 0600)` + `Rename(tmp, target)`. No truncation of target on `ENOSPC`/perm error; missing `--config` not-writable dir → error naming path, no partial file (edge case).
- Secrets: `init` never writes `slackBotToken` plaintext (edge case); only the struct it constructed is marshaled, so stale `slackBotToken` from a pre-#20 file cannot reappear.
- `settings.json` written is valid JSON, round-trippable via `LoadSettings`, with `collector`/`server` keys present only when non-nil.

### 1.8 Exit codes

| Outcome | Code | Output |
|---------|------|--------|
| Success (created or merged) | 0 | `✓` lines + path |
| Validation failure | 1 | validation error with field prefix, no file written |
| Missing `--role` in non-interactive | 1 | error naming `--role collector\|server` required, no file written |
| Unwritable `--config` dir / traversal | 1 | error naming path, no partial file |
| Canceled prompt (Ctrl-C) | 1 | huh error, no file written |

---

## 2. `get-out doctor` — Role-aware health battery

### 2.1 Purpose

Auto-detect active role(s) from `settings.json` and run the matching suite(s). Each failing check prints a hint naming the fix. Failures in one suite never suppress the other.

### 2.2 Invocation

```text
get-out doctor [--config <dir>] [--chrome-port <port>]
No flags for role selection — role derived from settings.json.
```

### 2.3 Role detection

```go
result := LoadSettings(settings.json) // never fatal; defaults on error with warning
if result.Settings.Collector != nil { runCollectorSuite }
if result.Settings.Server    != nil { runServerSuite    }
if both == nil { hint("No role configured — run: get-out init --role collector|server") }
```

- Detection uses pointer presence, not field contents: `collector: {}` (empty object) counts as collector role active (its fields default via `applyDefaults`), even though all fields happen to be empty strings pre-default.
- `collector` and `server` both present → both suites run labeled by role.

### 2.4 Suite composition

**Always (baseline, non-role-specific)** — existing checks preserved:
- `configDir` exists/writable, `LoadSettings` warnings (stale keys, orphaned Drive creds, plaintext token), `conversations.json`/`people.json`/`collector-state.json` health, legacy service detection.

**Collector suite** (6 checks, when `collector != nil`):

| # | Check | Probe | Pass | Fail/Skipped | Hint |
|---|-------|-------|------|-------------|------|
| C1 | Chrome debug port | `GET http://127.0.0.1:{chromePort}/json/version` 2s | 200 + version | fail + `get-out setup-browser` | `chromeLaunchCmd({chromePort})` |
| C2 | Slack tab open | `chrome.Connect` + `ListTargets` + `evalSlackTargets` | ≥1 Slack target | warn "no Slack tab open" (skipped if Chrome down, not fail) | open `slackWorkspaceUrl` in Chrome |
| C3 | Token valid | `ExtractCredentials` + `slackapi.NewBrowserClient` + `ValidateAuth` 5s | auth ok | fail on auth error; skipped if no Slack tab (edge case: not fail) | `get-out setup-browser` |
| C4 | Ollama + model | `GET {endpoint}/api/tags` + model check 5s | ping+model ok | fail if missing; skipped if `ollama == nil || !enabled` (edge case) | `ollama serve` / `ollama pull {model}` |
| C5 | SSH reach to lap1 | `net.DialTimeout("tcp", sshAddr(target), 2s)` | dial ok | fail on timeout/refused | check SSH config/keys, `ssh -T {target}` |
| C6 | Ingest health | `GET {ingestEndpoint}/healthz` (path replaced) 2s | 200 | fail on non-200/dial; warn "no ingestEndpoint configured" if empty | start `get-out ingest` + tunnel check |

- C2/C3 are skipped (warn, not fail) when C1 fails — they depend on Chrome.
- C4 gated on `settings.Ollama != nil && Enabled`; defaults from `DefaultOllamaEndpoint`/`DefaultOllamaModel` when endpoint/model empty.
- C5 uses `SSHTarget` with `sshAddr` helper: `[user@]host[:port]` → `host:port` with `:22` default, user segment stripped, allow-list validated before dial. When `SSHTarget == ""`, default `lap1` (edge case).
- C6 derives health URL by parsing `IngestEndpoint`, replacing path with `/healthz`, dropping any query and fragment, keeping scheme/host/port with no scheme downgrade (`https` stays `https`). Redirects are not followed (a 3xx counts as non-200/fail), and the derived URL carries no userinfo (stripped per §2.6). Injectable `httpClient` for tests.

**Server suite** (4 checks, when `server != nil`):

| # | Check | Probe | Pass | Fail/Warn | Hint |
|---|-------|-------|------|-----------|------|
| S1 | Data dir writable | `Stat` isDir + `CreateTemp` probe → write→remove | dir+writable | fail if missing/not-dir/not-writable; traversal → validate before probe | `mkdir -p {dataDir}` / `chmod 700` |
| S2 | Ingest listening | `net.DialTimeout("tcp", ingestBind, 2s)` | dial ok | warn/fail on refused (edge case: warn or fail both acceptable, must include bind addr) | `get-out ingest [--archive-root {dataDir}]` |
| S3 | slack.db present/fresh | `Stat` + mtime vs 24h + `Open` readable probe | exists+fresh+readable with age | warn if missing ("no DB yet"), stale (age+window), fail if unreadable | check SQLite build cron |
| S4 | MCP config valid | `Stat` + `json.Unmarshal`/YAML parse | valid map | warn if missing/invalid (with parse error); skipped if `mcpAccessConfig == ""` (edge case, FR-009) | create/fix file |

- `..` traversal in `dataDir`/`mcpAccessConfig` is reported as validation error, not probed (edge case, FR-003).
- `checkMCPConfig` validates existence + parseable JSON/YAML map shape, not full MCP semantics.

**Dual-role labeling**: when both suites run, each suite prints a section header (`── Collector ──`, `── Server ──`) so the human can attribute passes/fails to the role. Single-role run omits the header for compactness.

### 2.5 Output + exit codes

| Outcome | Code | Output |
|---------|------|--------|
| All checks pass | 0 | pass lines + `summary: N passed, 0 warnings, 0 failures` |
| At least one warn, no fails | 0 | warn lines + summary (warns do not fail the battery, FR-011) |
| At least one fail (any suite) | 1 | fail lines + summary; process exits 1 (checked via `d.failCount > 0`) |
| No role configured | 0 or 1 | baseline checks as above + hint; exit follows baseline fails (no role hint alone is not a failure) |

**Per-check report**: `✓`/`⚠`/`✗` prefix + check name + one-line detail + optional `→ hint` indented line. Format matches `helpers.go` `lint*` functions.

**Aggregates tested**: exact pass/warn/fail counts per scenario (single-role, dual-role, dual-role with one failure, no-role, Ollama skipped, Chrome down→Slack skipped).

### 2.6 Secrets

No check logs plaintext `slackBotToken`, raw token, `d` cookie value, or `slack.db` content. Only check outcomes and remediation commands are printed.

Diagnostics that echo operator-supplied strings — the SSH target in C5, the ingest endpoint URL in C6 — MUST be sanitized before printing: strip any `user:pass@` or `user@` userinfo and any query/fragment, rendering host[:port] only. This applies even when the value came from a hand-edited `settings.json` that has not yet passed validation; the diagnostic path never assumes a prior validation pass.

---

## 3. `get-out status` — Read-only per-conversation freshness lens

### 3.1 Purpose

Non-blocking freshness report. Reads from the collector's checkpoint when the host's role is collector, from the server's `slack.db` when the host's role is server, from both when dual-role. Never mutates.

### 3.2 Invocation

```text
get-out status [--config <dir>] [--source collector|server]
```

| Flag | Effect |
|------|--------|
| `--config <dir>` | Override config root (honored via NewFileStateStore); `..` traversal rejected with diagnostic |
| `--source collector\|server` | When dual-role, restrict to one source; invalid value → error with allowed values |

### 3.3 Source selection

```
settings := LoadSettings(settings.json) // never fatal
hasCollector := settings.Collector != nil
hasServer    := settings.Server    != nil
if hasCollector && hasServer {
    if sourceFlag == "collector" { collector block only }
    else if sourceFlag == "server" { server block only }
    else { collector block + server block, each labeled }
} else if hasCollector { collector block }
else if hasServer    { server block }
else                 { diagnostic: "no role configured — run get-out init --role ..." }
```

- `--source` ignored (or error) when only one role present — implementer documents choice, must be tested either way.
- `conversations.json` is consulted for scope display names (`ByID[id].Name`) and `InScope` flag; its absence is a warning, not fatal.

### 3.4 Collector-source block

**Source**: `collector.NewFileStateStore(configDir).Path` → `collector-state.json` — the same store/resolution `collect` writes through (spec FR-013). `collector.stateDir` is validated and persisted by `init` but does not relocate the checkpoint in this slice, so an operator who set `--state-dir` still sees the state `collect` wrote at the config root — never a silent "no state yet" from a divergent root.

| Condition | Behavior | Exit |
|-----------|----------|------|
| Missing file (first `collect` not yet run) | `"no state yet — first get-out collect creates collector-state.json"` + scope listing with zero counts (FR-016 first-run diagnostic) | 0 |
| Corrupt/unreadable JSON (FR-016) | diagnostic with `Path` + error + recovery hint (`inspect/fix or remove to restart — collect will re-collect`); scope listing still attempted | 0 |
| `..` traversal in `--config`/`stateDir` | diagnostic with path + error (from `NewFileStateStore`), no probe | 0 |
| Happy path | Sorted IDs → each line `"{id} [{displayName}] last_seen {last_seen_ts} ({threads} thread checkpoints)"` when threads non-empty else `"{id} [{displayName}] last_seen {last_seen_ts}"`; orphaned (not in scope) → `" (not in current scope)"` suffix; sorted by conversation ID (FR-013) | 0 |

- `displayName` resolved via `conversations.json` `ByID[id].Name`; unresolvable → ID-only.
- Message count: checkpoint stores `last_seen_ts` + `lastSeenAt` + `Threads`, not a per-conversation cumulative count. Collector block therefore reports `last_seen_ts` (and thread-checkpoint count when meaningful) — see `data-model.md` trade-off. Server block is the authoritative counter. Implementer may optionally display `—` or omit count rather than invent one.

### 3.5 Server-source block

**Source**: `filepath.Join(dataDir, "slack.db")`.

| Condition | Behavior | Exit |
|-----------|----------|------|
| Missing file | `"no database yet — run ingest + SQLite build"` + scope listing with zero counts | 0 |
| Unreadable / corrupt | diagnostic with `Path` + error + recovery hint (`inspect database or rebuild from ingest raw/`) | 0 |
| `..` in `dataDir` | traversal diagnostic, no probe | 0 |
| Happy path (DB present) | `sql.Open` with `?mode=ro` (if driver linked; fallback to `Stat` existence probe without query — documented degradation) → `SELECT conversation_id, max(ts), count(*) GROUP BY ORDER BY conversation_id` → each row `"{id} [{name}] last {maxTs} — {count} messages"` sorted (FR-014); orphaned → `(not in current scope)`; display name from DB `conversations.name` or `conversations.json` fallback | 0 |

- `last` `ts` uses Slack's `seconds.microseconds` lexicographic max = chronological max.

### 3.6 Degraded states summary (FR-012 hard gate, spec edge cases)

- Missing/corrupt/traversal: never block with an error screen — always print the diagnostic line, the path, and the actionable next step (`inspect/fix/remove`, `run ingest + SQLite build`, `--source` filter, etc.), then continue to the next source or exit.
- Always exit 0 regardless of source health (FR-012, FR-016). The only non-zero exit from `status` is flag misuse (invalid `--source`, unknown flag).
- Read-only: no `WriteFile`/`Save`/`Create` in any status path; tests assert mtimes of state file/DB/config dir unchanged.

### 3.7 Output shape

Collector-only host:
```text
collector state (/Users/…/.get-out/collector-state.json): 12 conversation(s), 4 in scope
  C012ABC34 [DM Jane Doe] last_seen 1712150400.000100 (3 thread checkpoints)
  G098XYZ [private ops]   last_seen 1712000000.000500
  C999ORPH (not in current scope) last_seen 1711990000.000200
```

Server-only host:
```text
server database (/data/slack.db — 2.4 GB, fresh 3h ago): 12 conversation(s)
  C012ABC34 [DM Jane Doe] last 1712150400.000100 — 3421 messages
  G098XYZ [private ops]   last 1712000000.000500 — 612 messages
```

Dual-role host (both sections):
```text
── collector state ──
  …
── server database ──
  …
```

`--source collector` on dual-role: only the first block. `--source server`: only the second.

### 3.8 Exit codes

| Outcome | Code |
|---------|------|
| Success (any combination including degraded with diagnostic) | 0 |
| Invalid flag / unknown `--source` value | 1 (cobra) |
| Never non-zero for missing/corrupt state/DB (FR-012) | 0 |

---

## 4. Cross-cutting file contracts

### 4.1 `settings.json`

- Written only by `init` (never by `doctor`/`status`).
- Perms 0600 (0400 is not needed — owner-only suffices), dirs 0700.
- JSON shape: `slackWorkspaceUrl`, `collector{ingestEndpoint,sshTarget,stateDir}`, `server{dataDir,ingestBind,mcpAccessConfig}`, `ollama{enabled,endpoint,model}`. Nil sections omitted (`omitempty`). No `gdrive`, `exportDir`, `localExport` reintroduced.
- Validated before write via `Settings.Validate()` (reuses `pkg/config` validators).

### 4.2 `conversations.json` / `people.json`

- Read by `doctor` (scope/existence checks) and `status` (display-name resolution, `InScope` flag). Missing scope file → doctor warn/fail (existing `checkConversations`), status scope listing attempts but does not hard-fail.

### 4.3 `collector-state.json` / `slack.db` paths

- Derived via `collector.NewFileStateStore(configDir).Path` (the resolution `collect` writes through; `stateDir` does not relocate the checkpoint in this slice — spec FR-013) and `filepath.Join(dataDir, "slack.db")`; `..` traversal in either `configDir`/`dataDir` rejected with path-bearing error (not probed).

### 4.4 Secrets

- `init` never writes raw `slackBotToken` plaintext (edge case under `--config` unwritable).
- `doctor`/`status` never log raw token/cookie/`slack.db` rows.
- Keychain remains write path for tokens (Phase 0 stub; full rotation in #27 — status/doctor never read keychain as a side effect of reporting).

---

## 5. Behavioral scenarios

Each scenario is a contract test (table test with temp config dir, no live Slack/Chrome/SSH required except where a fake server is wired).

### 5.1 Init — new collector (interactive, empty dir)

```
Given no settings.json, TTY
When init prompts role=collector with valid endpoint/https + SSH allow-list target + stateDir
Then settings.json exists with 0600, contains collector section (validated) and no server section,
     LoadSettings round-trips, second prompt defaults are the just-written values
```

### 5.2 Init — add server to existing collector (merge)

```
Given settings.json with collector (valid)
When init role=server with valid dataDir/binds
Then settings.json contains both collector (byte-equal to prior) and server (new), both validated
```

### 5.3 Init — idempotent re-run (FR-005)

```
Given settings.json with collector (endpoint A)
When init role=collector keeping defaults (empty submission) → endpoint A unchanged
And  init role=collector changing endpoint to B → settings.json now has endpoint B, server section preserved
```

### 5.4 Init — non-interactive + validation gate (FR-006)

```
Given no TTY, no --role → error naming --role collector|server, no file created
Given --role collector with ingestEndpoint=http://… (not https) → validation fail naming collector.ingestEndpoint, no file written
Given --role server  with ingestBind=0.0.0.0:8080 (not loopback) → fail naming server.ingestBind, no file written
Given path with ".." in --state-dir → fail naming traversal, no probe
```

### 5.5 Doctor — collector-only

```
Given settings.json with collector only, ollama disabled, Chrome unreachable, all baseline ok
Then checkConfigDir pass, checkChrome fail, checkSlackTab/checkTokenValid skipped (warn not fail),
     checkSSHReach + checkIngestHealth run, Ollama suite skipped entirely
```

### 5.6 Doctor — server-only

```
Given settings.json with server only, dataDir missing, ingest down, slack.db missing, mcpAccessConfig empty
Then checkDataDirWritable fail, checkIngestListening fail/warn, checkSlackDB warn (no DB), checkMCPConfig skipped
```

### 5.7 Doctor — dual-role, one failure

```
Given both roles, collector ingest health fail, server checks pass
Then both suites labeled (── Collector ── / ── Server ──), failCount includes collector failure, exit 1, server checks still run
```

### 5.8 Status — first-run (collector, no state)

```
Given collector role, no collector-state.json, conversations.json with 2 scopes
Then status exits 0, prints "no state yet" + lists 2 scopes with zero counts, no stack trace
```

### 5.9 Status — happy, sorted

```
Given collector role with state {C2, C1}, server role with DB {C1, C2}
Then status (dual-role default) prints collector block sorted [C1,C2] + server block sorted [C1,C2], each with display names
And  status --source collector prints only collector block, still sorted, still exit 0
```

### 5.10 Status — degraded (never blocks)

```
Given missing/corrupt/traversal in either source
Then status diagnostics name path + error + recovery step, list other source normally, always exit 0
And  mtimes of state file / DB are unchanged (read-only assertion)
```
