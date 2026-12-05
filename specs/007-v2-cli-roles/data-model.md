# Data Model: Role-Aware CLI for v2 Collector and Server

**Feature**: `007-v2-cli-roles` | **Date**: 2026-12-05 | **Branch**: `007-v2-cli-roles` | **Spec**: [spec.md](./spec.md) | **Research**: [research.md](./research.md)

---

## Entity Overview

```text
Settings (settings.json, ~/.get-out/)
├── SlackWorkspaceURL  string
├── LogLevel           string
├── Ollama             *OllamaConfig      (optional, gate for doctor Ollama checks)
├── Collector          *CollectorConfig   (optional — present means host is collector)
└── Server             *ServerConfig      (optional — present means host is archive server)

CollectorConfig
├── IngestEndpoint  string  (HTTPS, non-empty host, no userinfo, no whitespace)
├── SSHTarget       string  ([user@]host[:port] allow-list a-zA-Z0-9._-, default lap1)
└── StateDir        string  (no ".." segment, default ~/.get-out/collector-state)

ServerConfig
├── DataDir          string (no ".." segment, default ~/.get-out/data)
├── IngestBind       string (loopback host 127.0.0.1/localhost/[::1] + port 1-65535, default 127.0.0.1:8080)
└── MCPAccessConfig  string (no ".." segment, empty means MCP not configured)

DoctorCheck (per-check result in a suite)
├── Name         string  (e.g., "Chrome debug port", "data dir writable")
├── Role         string  ("collector" | "server" | "baseline")
├── Outcome      string  ("pass" | "warn" | "fail" | "skipped")
├── Message      string  (one-line human summary)
└── Hint         string  (remediation command or URL, empty when pass)

DoctorSuite (one role's battery)
├── Role     string
├── Checks   []DoctorCheck
├── Passed   int
├── Warned   int
└── Failed   int

StatusRow (one conversation's freshness line)
├── ConversationID   string  (Slack ID ^[CDGW][A-Z0-9]+$)
├── DisplayName      string  (from conversations.json ByID[id].Name or DB conversations table; empty falls back to ID)
├── Source           string  ("collector" | "server")
├── LastSeenTS       string  (Slack ts ^[0-9]+\.[0-9]+$, greatest observed)
├── MessageCount     *int    (nil on the collector path — checkpoint stores no cumulative count, spec FR-013; non-nil on the server DB path — spec FR-014 requires exact counts)
├── InScope          bool    (true when ID ∈ conversations.json scope; false → "not in current scope" marker)
└── Diagnostics      string  (empty on happy path; holds degraded-state message)

CollectorCheckpoint (read-only view of collector-state.json for status)
├── Path            string  (derived via collector.NewFileStateStore(configDir).Path — the same store/resolution collect writes through; collector.stateDir does not relocate the checkpoint in this slice, spec FR-013)
├── State           *collector.CollectorState (Conversations: map[id]*ConversationState, Users: UserState)
└── Scope           *collector.CollectionScope (IDs []string + ByID map for display-name resolution)

ServerDatabase (read-only view of server.dataDir/slack.db for status + doctor)
├── Path            string  (filepath.Join(dataDir, "slack.db"))
├── Exists          bool
├── Mtime           time.Time
├── Age             time.Duration (time.Since(Mtime), freshness vs 24h window)
├── Fresh           bool   (Age < 24h)
├── Readable        bool   (os.Open probe; SQL open only for status query path)
└── RowsByConversation []StatusRow (when status query succeeds)

InitWrite (init's validated merge outcome)
├── ConfigDir       string
├── Role            string  ("collector" | "server")
├── PreviousSettings *config.Settings (loaded pre-write for merge)
├── MergedSettings   *config.Settings (merged, Settings.Validate() == nil)
├── NonInteractive   bool
└── WrotePath       string  (configDir/settings.json, 0600 via temp+rename)
```

---

## Settings (pkg/config — existing, consumed)

**Package**: `pkg/config` (`types.go`, `load.go`)
**Persisted in**: `settings.json` at `<configDir>/settings.json` (default `~/.get-out/`, honoring global `--config`).

```go
// Settings is the root structure for settings.json.
type Settings struct {
    SlackWorkspaceURL string          `json:"slackWorkspaceUrl,omitempty"`
    LogLevel          string          `json:"logLevel,omitempty"`
    Ollama            *OllamaConfig   `json:"ollama,omitempty"`   // gate for doctor Ollama checks
    Collector         *CollectorConfig `json:"collector,omitempty"` // present ⇔ collector role active
    Server            *ServerConfig    `json:"server,omitempty"`   // present ⇔ server role active
}
func DefaultSettings() *Settings { /* SlackWorkspaceURL=https://app.slack.com, LogLevel=INFO, both roles nil */ }
func (s *Settings) Validate() error // delegates to Collector.Validate / Server.Validate; nil sections inert
```

**Defaults** (applied by `LoadSettings` when section present via `applyDefaults`):
- `Collector.SSHTarget = "lap1"` when `""`
- `Collector.StateDir = "~/.get-out/collector-state"` when `""`
- `Server.DataDir = "~/.get-out/data"` when `""`
- `Server.IngestBind = "127.0.0.1:8080"` when `""`
- `Ollama.Endpoint = "http://localhost:11434"`, `Ollama.Model = "granite-guardian:8b"` when section present but fields empty (doctor falls back; collector ingest reuses via top-level OllamaConfig)

**Validation** (FR-002/FR-003):
- `Collector.IngestEndpoint`: `validateIngestEndpoint` — non-empty must be `https` scheme, non-empty host, no userinfo, no whitespace/control. Empty is valid (collector disabled until configured).
- `Collector.SSHTarget`: `validateSSHTarget` — `[user@]host[:port]` allow-list `a-zA-Z0-9.-_` for user/host, port 1-65535.
- `Collector.StateDir`, `Server.DataDir`, `Server.MCPAccessConfig`: `validatePathNoTraversal` — the value is first `filepath.Clean`ed, then rejected when the cleaned value is not local (absolute, UNC, or volume-relative — `filepath.IsLocal` semantics), when either the raw or the cleaned form contains a `..` segment (split on `/` and `\`), or when cleaning materially rewrites the path (segment-count change). The guard is lexical and runs before any `Stat`/probe; symlink-resolved containment is explicitly out of scope for this slice (single-user local CLI) and documented as such. Empty is valid via omitempty.
- `Server.IngestBind`: `validateIngestBind` — `host:port` with `net.SplitHostPort`, host loopback (`127.0.0.1`, `localhost` case-insensitive, `[::1]`), port 1-65535, no whitespace.

**Invariants**:
- Absent section (`nil`) is inert and valid — doctor skips that role's suite; status skips that source.
- Both sections present is valid (dual-role host).
- Neither section present → doctor runs baseline only (config dir, conversations.json, people.json, checkpoint health, Drive orphans, legacy service, plaintext token warning) and reports "no role configured".
- `LoadSettings` is tolerant of unknown/legacy keys (stale-key warnings via `LoadResult.Warnings`/`UnknownKeys`); `init` preserves only the constructed merge, never re-emits stale keys like `slackBotToken`.

---

## CollectorConfig / ServerConfig (pkg/config — existing, consumed)

```go
type CollectorConfig struct {
    IngestEndpoint string `json:"ingestEndpoint,omitempty"`
    SSHTarget      string `json:"sshTarget,omitempty"`
    StateDir       string `json:"stateDir,omitempty"`
}
func (c *CollectorConfig) Validate() error
func (c *CollectorConfig) applyDefaults() // SSHTarget, StateDir

type ServerConfig struct {
    DataDir          string `json:"dataDir,omitempty"`
    IngestBind       string `json:"ingestBind,omitempty"`
    MCPAccessConfig  string `json:"mcpAccessConfig,omitempty"`
}
func (s *ServerConfig) Validate() error
func (s *ServerConfig) applyDefaults() // DataDir, IngestBind
```

- Validation delegations as in Settings above.
- `init` populates per-role fields from huh prompts or cobra flags; empty `IngestEndpoint`/non-empty `IngestBind` follows per-field Validate semantics.

---

## OllamaConfig (pkg/config — existing, consumed for doctor gating)

```go
type OllamaConfig struct {
    Enabled  bool   `json:"enabled"`            // default false, opt-in
    Endpoint string `json:"endpoint,omitempty"` // default http://localhost:11434
    Model    string `json:"model,omitempty"`    // default granite-guardian:8b
}
```

- `doctor` runs Ollama checks iff `settings.Ollama != nil && Ollama.Enabled == true` (FR-010). Edge case: `enabled==false` with server down → no Ollama checks, no false failures.

---

## CollectorCheckpoint (pkg/collector/state.go — existing, read-only for status)

**Entity**: `CollectorState` + `ConversationState` + `ThreadState` + `UserState` + `FileStateStore` per `data-model.md` of `006-collector-incremental-streaming` and `pkg/collector/state.go`.

```go
type CollectorState struct {
    Conversations map[string]*ConversationState `json:"-"`
    Users         UserState                    `json:"-"`
}
type ConversationState struct {
    LastSeenTS string            `json:"last_seen_ts"`
    LastSeenAt string            `json:"last_seen_at,omitempty"`
    Threads    map[string]string `json:"threads,omitempty"` // thread_ts -> greatest latest_reply
}
type UserState map[string]int64 // userID -> Updated
const StateFileName = "collector-state.json" // under configDir
type FileStateStore struct { Path string }
func NewFileStateStore(configDir string) (*FileStateStore, error) // rejects ".." traversal, "" → DefaultConfigDir
func (s *FileStateStore) Load() (*CollectorState, error)          // missing → empty state, corrupt → fail fast with path, never deletes
```

- `status` resolves the checkpoint through the same store `collect` writes — `NewFileStateStore(configDir)` (spec FR-013; `collector.stateDir` is persisted config but does not relocate the checkpoint in this slice) → `os.Stat(Path)` → `Load()` following the same three branches as `checkCollectorState` in doctor: missing is healthy first-run ("no state yet" + scope listing with zero counts), corrupt is diagnostic with path+error+recovery hint, happy path yields sorted IDs for `StatusRow` derivation.
- `LastSeenTS` is the ground truth for `StatusRow.LastSeenTS`; `Threads` size hints whether thread replies contributed to progress.
- `WriteCheckpointSummary` (existing helper in `status.go`) is the shared formatter for the collector block.

---

## ServerDatabase (server.dataDir/slack.db — read-only for status + doctor)

**Assumption**: `server.dataDir/slack.db` is a SQLite database built by `#28/#29` from the `raw/` tree. Its schema is not owned by this change (out of scope per spec Out of Scope), but the expected read surface for `status` and the freshness contract for `doctor` are stable:

| Table | Columns relevant to this feature | Notes |
|-------|----------------------------------|-------|
| `messages` | `conversation_id TEXT`, `ts TEXT`, `team_id TEXT`, `deleted INT`, `redacted INT`, `collected_at TEXT`, `content_sha256 TEXT`, `reactions/files/attachments/edited JSON` | One row per `(conversation_id, ts)`; `team_id` not `team`; no `payload` column — raw blob deliberately not duplicated |
| `conversations` | `id TEXT PK`, `name TEXT`, `type TEXT` | Denormalized conversation metadata for display-name resolution (when present; fallback to `conversations.json`) |

No `payload` column — the raw blob is deliberately not
duplicated; queryable record fields are real columns and richer
Slack metadata rides as JSON columns (`reactions`, `files`,
`attachments`, `edited`, `redaction_categories`).

`modernc.org/sqlite v1.59.0` is linked into the binary
(`go.mod`), so the driver-absent `Stat`-only degradation is
moot; `pkg/store.OpenReadOnly` provides the read-only open with
version-skew and WAL-recovery diagnostics.

**Schema for status query** (authoritative):
```sql
SELECT conversation_id, max(ts) AS last_ts, count(*) AS msg_count
FROM messages
WHERE deleted = 0
GROUP BY conversation_id
ORDER BY conversation_id;
```
- `max(ts)` yields the latest Slack `ts` per conversation —
  lexicographic max equals chronological max because Slack ts is
  fixed-width `seconds.microseconds` (`research.md` Decision 4).
- `count(*)` yields the exact per-conversation message total
  (server path's advantage over collector-checkpoint
  approximation).
- `WHERE deleted = 0` is the tombstone predicate the store
  applies on every read; status's single read-only aggregate
  query (tasks T042/T045, contracts §3.7) composes the same
  predicate directly rather than routing through `pkg/store`'s
  `View` allowlist. An additive `View` summary method is noted
  as a possible follow-up, out of scope this slice.

**Doctor freshness contract** (FR-009, Clarifications 24h):
- `checkSlackDB` probes: `os.Stat(path)` → mtime → `age = time.Since(mtime)` → `fresh = age < 24*time.Hour` → readable via `os.Open` (not SQL). Pass if exists+fresh+readable with age printed; warn if missing ("no DB yet — run ingest+SQLite build"), stale (age + window printed), unreadable (error printed). No SQL query needed for doctor.
- Traversal: `dataDir` containing `..` is rejected via `validatePathNoTraversal` before any `Stat` or SQL open (spec edge case).

**Constraints**:
- Status never writes to `slack.db` (read-only `?mode=ro` open if driver is present; otherwise `os.Stat` probe).
- Corrupt DB is diagnostic with path+error+recovery action, always exit 0 (FR-012).

---

## DoctorCheck / DoctorSuite

**Package**: `internal/cli/selfservice.go` (extends existing `doctor` struct)

```go
type doctor struct {
    w         io.Writer
    passCount int
    warnCount int
    failCount int
}
func newDoctor(w io.Writer) *doctor
func (d *doctor) pass(msg string) // ✓ line + passCount++
func (d *doctor) warn(msg string) // ⚠ line + warnCount++
func (d *doctor) fail(msg string) // ✗ line + failCount++
func (d *doctor) hint(msg string) // → dim line, no counter
func (d *doctor) section(title string) // "── Collector ──" / "── Server ──" label when dual-role
func formatDoctorSummary(w io.Writer, pass, warn, fail int)
```

**Per-check helpers** (all `func (d *doctor) checkX(... )` returning bool or void; injectable seams for tests):

| Helper | Trigger | Returns | Outcome |
|--------|---------|---------|---------|
| `checkConfigDir(dir, backend)` | always | void | pass/warn/fail per existing logic |
| `checkOrphanedDriveCredentials` | always | void | warn only (DR-FR-004) |
| `checkPlaintextSlackToken(result, dir)` | always | void | warn only (CC-FR-004) |
| `checkOrphanedExportIndex` | always | void | warn only |
| `checkLegacyService(home, goos)` | always | void | warn only |
| `checkConversations(dir)` | always | void | pass/warn/fail |
| `checkPeople(dir)` | always | void | pass/warn |
| `checkCollectorState(dir)` | always | void | pass/warn (non-blocking, contracts/collector.md) |
| `checkChrome(port)` | when collector role present | bool (ok) | pass/fail |
| `checkSlackTab(port, slackURL)` | when collector role present (skipped when Chrome down) | void | pass/warn, skipped when Chrome down |
| `checkTokenValid(port)` | when collector role present (skipped when no Slack tab) | void | pass/fail, skipped when no Slack tab |
| `checkOllama(endpoint, model)` | when collector role present && `ollama.enabled==true` | void | pass/fail, skipped otherwise |
| `checkSSHReach(target)` | when collector role present | bool | pass/fail with target + hint |
| `checkIngestHealth(endpoint)` | when collector role present | void | pass/warn/fail with endpoint URL |
| `checkDataDirWritable(path)` | when server role present | void | pass/fail |
| `checkIngestListening(bind)` | when server role present | void | pass/warn with bind addr |
| `checkSlackDB(dataDir)` | when server role present | void | pass/warn/fail with age |
| `checkMCPConfig(path)` | when server role present && `mcpAccessConfig != ""` | void | pass/warn, skipped when empty |

**Invariants**:
- No check logs secrets (token, cookie, raw content).
- Each check reports exactly one of pass/warn/fail (or skipped as warn with reason) and at most one hint.
- Exit 1 if `failCount>0`, exit 0 on pass/warn (FR-011).

---

## StatusRow / StatusSource

**Package**: `internal/cli/status.go` (extended)

```go
type StatusRow struct {
    ConversationID string
    DisplayName    string // resolved via conversations.json ByID[id].Name or DB conversations.name; "" → ID-only
    Source         string // "collector" | "server"
    LastSeenTS     string // Slack ts
    MessageCount   *int   // nil → "—" when count not deterministically derivable from checkpoint (collector path); non-nil on server DB path
    InScope        bool   // false → " (not in current scope)" suffix
    Diagnostics    string // empty on happy path; holds degraded-state message
}
func statusCore(w io.Writer) // top-level: role detection → dispatch → always return nil
func statusFromCollector(w io.Writer, configDir string, sourceFilter string)
func statusFromServer(w io.Writer, dataDir string, sourceFilter string)
func writeCheckpointSummary(w io.Writer, dir string) // existing, reused for collector block
func writeDBSummary(w io.Writer, dbPath string)      // new for server block
func resolveDisplayName(scope *collector.CollectionScope, id string, dbFallback string) string
```

**Output shape** (per row, deterministic sorted by `ConversationID`):

```
collector state: C012ABC34 [DM Jane Doe] last_seen 1712150400.000100 (3 thread checkpoints)
server database: C012ABC34 [DM Jane Doe] last 1712150400.000100 — 3421 messages
collector state: C056DEF78 (not in current scope) last_seen 1712000000.000500
```

- Collector row: `ConversationID` + `[DisplayName]` when available + `last_seen {LastSeenTS}` + `(N thread checkpoints)` when Threads non-empty; no cumulative count when not stored.
- Server row: `ConversationID` + `[DisplayName]` + `last {max(ts)} — {count} messages`.
- Degraded: missing file → `"no state yet (first get-out collect creates collector-state.json)"` (collector) / `"no database yet (run ingest + SQLite build)"` (server) plus scope listing with zero counts; corrupt → `"corrupt or unreadable — ..."` with path+error+recovery hint; `..` traversal → `"contains \"..\" traversal segments — ..."` diagnostic, always exit 0.

---

## InitWrite (internal/cli/selfservice.go)

```go
type InitWrite struct {
    ConfigDir        string // effective configDir (DefaultConfigDir when "" flag)
    Role             string // "collector" | "server"
    NonInteractive   bool   // true when --role flag present or TTY absent
    PreviousSettings *config.Settings // pre-write LoadSettings (may be defaults on new dir)
    MergedSettings   *config.Settings // post-merge, Validate() == nil
    WrotePath        string // configDir/settings.json (0600, temp+rename)
}
func runInit(cmd *cobra.Command, args []string) error // existing entry, now role-aware
func initInteractive(existing *config.Settings, role string) (*config.Settings, error) // huh forms per role
func initNonInteractive(existing *config.Settings, flags initFlags) (*config.Settings, error) // flag-driven
func atomicWriteSettings(path string, s *config.Settings) error // MarshalIndent → tmp 0600 → Rename
type initFlags struct { Role, SlackWorkspaceURL, IngestEndpoint, SSHTarget, StateDir, DataDir, IngestBind, MCPAccessConfig string }
```

**Merge invariant** (FR-004): only the chosen role's pointer is replaced; the inactive role's pointer (when non-nil) is carried forward byte-equal from `PreviousSettings`. No other field is reset.

**Validation gate** (FR-006): `MergedSettings.Validate()` must succeed
before any write; any validation error is returned with the field
prefix (`collector.ingestEndpoint: ...`) as the user-facing
message, and no file is touched. The `--role` guard (T014) and
traversal guard (T022) run before `scaffoldConfigDir` creates
anything; the scaffold's empty `settings.json` template is only
reached after validation passes and the role-aware atomic write
(T018) supersedes it (contracts §1.8).

**Idempotency** (FR-005): re-running with the same role seeds huh Inputs with current values; submitting unchanged values produces a merged file where only that section is re-marshaled with identical content — logical idempotency; byte equality holds when formatting is stable (`json.MarshalIndent` with `  ` indent).

---

## Validation Rules Summary

| Rule | Enforced by | Failure surface |
|------|-------------|-----------------|
| HTTPS ingestEndpoint, allow-list sshTarget, traversal-free stateDir | `CollectorConfig.Validate` → `validateIngestEndpoint`/`validateSSHTarget`/`validatePathNoTraversal` | `init` blocks write; `doctor` reports fail with field prefix |
| Loopback ingestBind, traversal-free dataDir/mcpAccessConfig | `ServerConfig.Validate` → `validateIngestBind`/`validatePathNoTraversal` | same |
| No `..`/absolute/UNC in --config or path fields | `collector.NewFileStateStore` / `config.LoadSettings` / `atomicWriteSettings` guard (Clean + IsLocal + `..` segment check on raw and cleaned forms, pre-Stat) | `doctor`/`status` report traversal diagnostic, `init` fails with path error |
| Missing --role on non-TTY | `init` flag check before write | error naming `--role collector|server` required, no partial file |
| Ollama gated on enabled | `doctor` conditional `if ollama != nil && enabled` | no false probe |
| SSH target default lap1 when unset | `CollectorConfig.applyDefaults` | doctor dials `lap1:22` when `SSHTarget==""` |
| slack.db freshness 24h | `checkSlackDB` mtime vs window | warn with age when stale |
| MCP config gated on non-empty | `doctor` `if mcpAccessConfig != ""` | skipped when empty |

---

## State Transitions

```text
Init — first run (no settings.json)
  configDir empty ──> prompt role ──> collect role fields ──> Validate ──> tmp+rename ──> settings.json with one role

Init — second role
  settings.json has collector ──> prompt server ──> Validate merged {collector+server} ──> write merged

Init — idempotent re-run
  settings.json has collector ──> defaults seeded ──> keep or change ──> Validate ──> overwrite collector only

Doctor — collector-only host
  collector != nil → 6 collector + 7/8 baseline checks → exit 0/1
Doctor — dual-role
  both != nil → both suites labeled → counts additive → exit 0/1 (no suite suppresses other)
Doctor — no role
  both nil → baseline only + "no role configured" hint → exit 0/1 on baseline failures

Status — collector first-run
  collector != nil, state missing → "no state yet" + scope zero-count listing → exit 0
Status — dual-role
  both != nil → collector block + server block labeled → --source filter limits to one → exit 0
Status — degraded (missing/corrupt/traversal)
  diagnostic line per FR-016 + recovery hint → exit 0 always
```
