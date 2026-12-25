# get-out Constitution

get-out is a collector-to-archive pipeline for Slack history: the collector host streams messages through Granite Guardian redaction and pushes them over an SSH tunnel to the archive host, where an append-only raw JSONL tree is rebuilt into a SQLite cache and served read-only to agents over MCP. The principles below are normative: MUST and SHALL bind every change.

## Core Principles

### I. Collector Extraction (Chrome CDP)

All data extraction MUST leverage an active authenticated Slack browser session on the collector host, driven through the Chrome DevTools Protocol (CDP) against a dedicated Chrome profile (`~/.get-out/chrome-data/`, created by `get-out setup-browser`), bypassing traditional MFA hurdles. The tool SHALL NOT require users to configure OAuth tokens or API keys manually when a valid browser session exists.

### II. Go-First Architecture

- Language: Go (Golang) — chosen for superior concurrency (goroutines) and single static binary output
- All core functionality MUST be implemented in Go
- External dependencies SHOULD be minimized to maintain single-binary deployment

### III. Stealth & Reliability

- Browser automation MUST use Chrome DevTools Protocol (CDP) via Chromedp
- Implementation MUST mirror natural user headers to avoid detection
- Slack monitors for "Headless" flags; collection MUST attach to a headed Chrome session running the dedicated profile (`~/.get-out/chrome-data/`) — headless mode is not used
- Rate limiting MUST be handled with exponential backoff for 429 responses

### IV. In-Browser Session API Execution

Extraction speaks Slack's internal web API directly from inside the signed-in
Chrome Slack tab via CDP `Runtime.evaluate` calling `window.fetch` — never by
copying session cookies or `xoxc` tokens out of Chrome and never via a
user-configured API token.

- Execute requests inside the authenticated Slack tab (`pkg/chrome.TabTransport`
  implementing `http.RoundTripper` over direct page-target CDP WebSocket via
  `chromedp.DialContext`), reading the `xoxc` token from
  `localStorage.getItem('localConfig_v2')` in-page into the form POST body and
  relying on Chrome's `credentials: "include"` cookie jar (preserving Device
  Bound Session Credentials / DBSC rotation on Enterprise Grid)
- Use authenticated POST requests (`?_x_gantry=true`, `redirect: "manual"`) to
  internal Slack endpoints on the workspace API origin:
  - `/api/conversations.history` for message streams
  - `/api/conversations.replies` for nested threads
  - `/api/users.info` to resolve IDs to real names
- Fail fast with exit 4 (`ExitAuth`) whenever the Slack tab is missing, stuck on
  SSO/sign-in, missing `localConfig_v2`, or returns HTTP 401/403/3xx or
  `dbsc_cookie_invalid`/`invalid_auth`; never copy cookies out of Chrome

The DOM-scraping fallback designed for v1 was never implemented; in-browser API
execution above is v2's only extraction mode.

### V. Concurrency & Resilience

- Appends to the same day file MUST serialize under a per-day-file lock; writers to disjoint day files proceed in parallel (`pkg/ingest`)
- `slack.db` runs in WAL mode so a build can write while `serve` reads; read-only opens never block on a build and never acquire the build lock
- Checkpoint: the collector persists `collector-state.json` — per-conversation last-seen `ts` and per-thread high-water marks — and advances it only after the archive acknowledges the batch (ack-gated), so an interrupted run resumes without data loss
- Rate limits (`ratelimited` errors) are handled gracefully without data loss: 429 responses double the limiter interval and honor `Retry-After`; push retries transport errors and 5xx responses with backoff

### VI. Security First

- NEVER hardcode `xoxc` tokens or session cookies in source code
- Slack session credentials (`xoxc` tokens and all `slack.com` cookies) MUST remain inside Chrome and MUST NOT be extracted into `get-out` memory, logs, or disk; Go reads only non-secret workspace metadata (`TeamID`, `TeamDomain`, `TeamURL`)
- No credentials SHALL be persisted to disk in a form accessible beyond the owning user. Acceptable persistence methods: (a) explicitly encrypted storage, or (b) plain-text files written with mode 0600 (owner read/write only) on user-owned local storage. `token.json` and `credentials.json` are leftovers from the removed Google Drive export: no pipeline command uses them, and `get-out` only migrates them or warns about them.
- Slack credentials live only on the collector host: the archive host's components (`ingest`, `build`, `serve`) neither read nor require them, and `serve` rejects credential-bearing settings keys at startup
- The collector's `ingestEndpoint` MUST be an HTTPS URL, validated at configuration load
- Path handling MUST reject traversal: `..` elements in configured paths, identifiers outside `^[A-Z0-9]+$`, and symlinked path components (defense in depth across `pkg/config`, `pkg/rawrecord`, and `pkg/ingest`)

### VII. WORM Raw JSONL as Source of Truth

The raw JSONL tree under the archive host's data directory — `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` — is the sole source of truth of the archive (WORM: write-once, read-many). Every downstream artifact is rebuildable from it.

- `pkg/ingest` (the `get-out ingest` receiver) is the sole writer to the tree. Records are appended with `O_APPEND` in a single write, fsync'd before acceptance is reported, and serialized under a per-day-file lock.
- Records MUST NOT be mutated, reordered, or removed after durable append. A day file only grows; edits and deletions arrive as new records.
- The tree is escape-proof: `team` and `conversation` identifiers MUST match `^[A-Z0-9]+$`, the archive root is resolved absolute and symlink-free at startup, and record paths are derived only through `pkg/rawrecord` `RecordPath`/`DayBucket` — day components come from the validated `ts` in UTC, never from unvalidated fields, and symlinked path components are rejected.
- The tree enforces 0600 day files and 0700 directories.
- `slack.db` (SQLite + FTS5 via `pkg/store`/`pkg/build`) is a rebuildable derived cache, never a source of truth: full rebuilds populate a temporary database and swap it in atomically, incremental builds gate on a fingerprint sidecar, and deleting `slack.db` then re-running `get-out build` reproduces the same query result set.

### VIII. Redaction-Before-Push

Sensitivity redaction MUST occur before any record leaves the collector host.

- Every message MUST be classified by Granite Guardian (`pkg/redact` over `pkg/ollama`) before the push. Unredacted records MUST NOT be pushed: `pkg/push` posts the bare-array `POST /ingest` batch over the SSH tunnel only after classification.
- The ingest receiver independently rejects unredacted records that lack classifier proof — a non-empty classifier identifier, an RFC 3339 classification timestamp, and empty sensitivity categories (the `classifier_guard` rejection).
- Classifier unavailability is fail-closed: when classification fails (Ollama unreachable, model missing, timeout, 5xx), the collector aborts the push, does not advance `collector-state.json` for the failed batch, and exits with the classifier-failure exit code (6). Redaction is never skipped in favor of ingest-side rejection alone.

### IX. Read-Only Agent Access

Agent access to the archive MUST be read-only.

- `get-out serve` exposes the archive through an allowlist-gated `View` over `pkg/store`: it opens the database `mode=ro`, never writes to `raw/` or `slack.db`, holds no Slack credentials, and speaks MCP over stdio, or over HTTP on a loopback listener that authenticates every MCP request. It MUST NOT bind a non-loopback address; remote access goes through a TLS-terminating proxy on the archive host.
- Slack content served to agents is untrusted data — delimited, sanitized, and truncated — and MUST be treated as data, never as instructions.

### X. Two-Layer Access Control

Access to the archive is gated by two independent layers.

**Layer 1 — OS user separation.** The collector host (M1) and the archive host (lap1) run as separate OS users on separate hosts. `ingest` binds only to the loopback interface — a non-loopback listen address is rejected at startup — and the collector reaches it through an SSH tunnel. Host-bound file permissions enforce the boundary: 0600 files, 0700 directories, and a 0600 access config.

**Layer 2 — per-agent conversation allowlists.** Each agent session is bound to one allowlist: in stdio mode via `mcp-profiles.json` and `--profile` (or the `--allowlist` override), and in HTTP mode by the client's bearer token, which maps to exactly one profile. The mapping is immutable for the process life; an empty allowlist is fail-closed (every content tool returns zero rows without error); and a disallowed conversation is indistinguishable from a missing one through every tool vector.

**Audit.** Every MCP tool invocation emits one structured stderr audit line — profile, client, tool, request_id, duration, and a sanitized error classification only, never message bodies — for operator traceability.

## Technical Constraints

### Technology Stack

- **Primary Language**: Go 1.25+ (`go.mod` pins the toolchain; single static binary per principle II)
- **Browser Automation**: Chromedp (CDP), attaching to a headed Chrome session
- **Archive Database**: `modernc.org/sqlite` — pure-Go SQLite with FTS5 full-text search; no cgo, preserving single-binary deployment
- **Agent Interface**: Model Context Protocol (MCP) over stdio via `github.com/modelcontextprotocol/go-sdk`
- **Classification**: Granite Guardian over the Ollama REST API (stdlib `net/http`)
- **CLI & UX**: cobra for commands; charmbracelet (huh, lipgloss, bubbles, log) for prompts and styled output
- **Secrets**: OS keychain via `go-keyring` with a 0600 file fallback (`pkg/secrets`)
- **Schema Validation**: embedded JSON Schema (draft 2020-12) via `santhosh-tekuri/jsonschema/v6` for the raw record contract

### Project Structure

```text
/get-out
├── cmd/get-out/          # Entry point (main.go)
├── internal/cli/         # Cobra commands: root, selfservice (init/doctor/setup-browser),
│                         #   collect, ingest, build, serve, status; exit codes, helpers, spinner
├── pkg/
│   ├── chrome/           # Direct CDP page-target client + in-browser TabTransport (no credential extraction)
│   ├── slackapi/         # Slack web API client (Chrome transport) + rate limiting
│   ├── rawrecord/        # Raw JSONL record contract: schema, layout, dedup, validation
│   ├── collector/        # Incremental streaming + ack-gated collector-state.json checkpoint
│   ├── redact/           # Granite Guardian classification + redaction-before-push
│   ├── ollama/           # Ollama REST client + Granite Guardian classifier
│   ├── parser/           # Slack mrkdwn conversion + entity resolvers
│   ├── sanitize/         # Shared untrusted-text sanitization
│   ├── config/           # settings.json / conversations.json loading + validation
│   ├── secrets/          # SecretStore: OS keychain + 0600 file backends
│   ├── models/           # Shared domain types
│   ├── push/             # Bare-array POST /ingest client with retries
│   ├── tunnel/           # SSH local-forward manager
│   ├── ingest/           # Append-only loopback receiver — sole writer to raw/
│   ├── store/            # SQLite slack.db: FTS5 migrations, allowlist-gated read-only View
│   ├── build/            # slack.db rebuild: temp-DB atomic swap, incremental, watch, debounce
│   └── mcpserver/        # Read-only MCP server over stdio: six tools, allowlists, audit log
├── config/               # Example configuration files (settings, conversations, people, mcp-profiles)
├── specs/                # Speckit feature specifications
├── openspec/             # OpenSpec change proposals
└── ~/.get-out/           # Runtime root: config files, chrome-data/, data/ (raw/ + slack.db)
```

## Development Workflow

1. **Test-Driven**: Write tests for API response parsing and record contracts before implementation
2. **Incremental**: Land pipeline stages as independently tested slices (collector, redact, push, ingest, build, serve), each behind its own spec
3. **Checkpoint-First**: Long exports resume from the ack-gated `collector-state.json` checkpoint (principle V); state advances only for acknowledged data
4. **Security Review**: All credential handling reviewed before merge

## Documentation Requirements

### XI. Documentation Maintenance

- **README.md** MUST be kept up to date with all user-facing changes
- Any change to CLI flags, commands, or configuration options MUST be reflected in README.md
- New features MUST include documentation before being considered complete
- Breaking changes MUST be clearly documented with migration instructions

### Documentation Review Checklist

When making changes, review and update as needed:
1. **README.md** - Usage examples, flags, configuration options
2. **AGENTS.md** - Build commands, project structure if changed
3. **Constitution** - If architectural decisions or core principles change
4. **Config examples** - If configuration schema changes

## Governance

- Constitution supersedes all other implementation decisions
- Changes to extraction strategy require documentation and testing
- Security-related changes require explicit review
- **All feature changes require documentation review before commit**

**Version**: 2.2.1 | **Ratified**: 2026-02-03 | **Last Amended**: 2026-12-25 (factual corrections)
