# get-out

A CLI tool to export Slack messages (DMs, groups, channels) to a local archive (Drive removal Phase 0 — see Breaking Change notice below).

## Features

> **Breaking Change (2026-12-03, #19 Drive removal Phase 0):** `get-out export`, `auth login`, `list`, `discover`, `service install/uninstall` and Google Drive/OAuth integration have been removed. Existing Docs in Drive are untouched (owner's decision). Replacement `collect`/`status`/MCP pipeline lands in #20-#27 under epic #18. Orphaned credentials (`~/.get-out/credentials.json`, `token.json` 0600, OS keychain entries) and the v1 checkpoint (`~/.get-out/export-index.json`, replaced by `collector-state.json`) should be manually deleted — `doctor` warns and `init` shows migration notes. If you installed the v1 background service, remove it manually (its hourly job now fails): on macOS run `launchctl bootout gui/$(id -u) ~/Library/LaunchAgents/com.jflowers.get-out.plist`, then delete that plist and `~/.local/bin/get-out-wrapper.sh`; on Linux run `systemctl --user disable --now get-out.timer`, delete `~/.config/systemd/user/get-out.service`, `get-out.timer`, and the wrapper, then run `systemctl --user daemon-reload`. `doctor` detects the leftovers and prints these commands.

- **Browser-based extraction**: Access DMs and private group messages via Chrome DevTools Protocol
- **API-based extraction**: Access public/private channels via Slack bot token
- **Pre-export validation**: Verifies Slack session before starting exports
- **Name resolution**: Converts Slack user IDs to real names in exported documents
- **People discovery**: Auto-populate user mappings from configured conversations
- **Sensitivity filtering**: Paused in Phase 0 — markdown/sensitivity layer removed with `pkg/exporter` in #19; reintroduced in #22 with JSONL enrichment (Ollama + Granite Guardian)

## Prerequisites

1. **Go 1.24+** - For building the binary
2. **Chrome/Chromium** running with remote debugging enabled (for browser mode)
3. **Slack workspace access** - Active session in browser or bot token

## Installation

### Homebrew (macOS — recommended)

```bash
brew tap jflowers/tools
brew install get-out
```

### Pre-built Binaries

Download the latest release from [GitHub Releases](https://github.com/jflowers/get-out/releases):

- macOS (Apple Silicon): `get-out_darwin_arm64.tar.gz`
- macOS (Intel): `get-out_darwin_amd64.tar.gz`
- Linux (x86_64): `get-out_linux_amd64.tar.gz`
- Linux (ARM64): `get-out_linux_arm64.tar.gz`

### Build from Source

```bash
# Clone the repository
git clone https://github.com/jflowers/get-out.git
cd get-out

# Build the binary
go build -o get-out ./cmd/get-out

# Verify installation
./get-out --help
```

## Configuration

### 1. Initialize Configuration

Run `init` to scaffold the config directory (`~/.get-out/`):

```bash
get-out init
```

This creates `~/.get-out/` and migrates any existing `~/.config/get-out/` files.

Or use a local config directory with `--config ./config`.

### 2. conversations.json

Define which conversations to export:

```json
{
    "conversations": [
        {
            "id": "C04KFBJTDJR",
            "name": "team-engineering",
            "type": "channel",
            "export": true,
            "share": true,
            "shareMembers": []
        },
        {
            "id": "D06DDJ2UH2M",
            "name": "John Smith",
            "type": "dm",
            "export": true,
            "share": true
        }
    ]
}
```

**Fields:**
- `id`: Slack conversation ID (C=channel, D=DM, G=group)
- `name`: Display name for the export folder
- `type`: `channel`, `private_channel`, `dm`, or `mpim`
- `export`: Set to `true` to include in export
- `share`: Whether to share the exported folder (future feature)
- `shareMembers`: Optional list of emails to share with


### 3. settings.json (Optional)

Application-wide settings:

```json
{
    "slackWorkspaceUrl": "https://app.slack.com",
    "logLevel": "INFO",
    "ollama": {
        "enabled": true,
        "endpoint": "http://localhost:11434",
        "model": "granite-guardian:8b"
    },
    "collector": {
        "ingestEndpoint": "https://lap1.example.com/ingest",
        "sshTarget": "lap1",
        "stateDir": "~/.get-out/collector-state"
    },
    "server": {
        "dataDir": "~/.get-out/data",
        "ingestBind": "127.0.0.1:8080"
    }
}
```

**Fields:**
- `slackWorkspaceUrl`: Slack URL to open when Chrome launches (default: `https://app.slack.com`). Must be `https` and a `*.slack.com` domain. Use your workspace URL (e.g., `https://mycompany.slack.com`) to land directly in your workspace.
- `logLevel`: Logging verbosity (`DEBUG`, `INFO`, `WARN`, `ERROR`)
- `ollama` (optional): Sensitivity filtering config — `enabled`, `endpoint`, `model`. See `config/settings.json.example`.
- `collector` (optional, M1): Collector role settings — `ingestEndpoint` (HTTPS URL), `sshTarget` (`[user@]host[:port]`), `stateDir` (resume directory). When absent the collector role is inert. See `config/settings.json.example`.
- `server` (optional, lap1): Server role settings — `dataDir` (contains `raw/` and `slack.db`), `ingestBind` (loopback-only `127.0.0.1:8080`), `mcpAccessConfig` (MCP access config path). When absent the server role is inert. See `config/settings.json.example`.

All fields are optional. CLI flags override settings values. Existing `settings.json` files from earlier releases load with warnings rather than errors when they contain removed legacy keys (for example `slackBotToken`, `googleCredentialsFile`, `googleDriveFolderId`); remove the stale keys when convenient and re-run `get-out doctor` to confirm the hygiene warning is gone.

### 4. people.json (Optional)

Map Slack user IDs to display names and preferences:

```json
{
    "people": [
        {
            "slackId": "U1234567890",
            "email": "user@example.com",
            "displayName": "John Doe"
        },
        {
            "slackId": "U0987654321",
            "displayName": "Jane Smith",
            "noNotifications": true
        }
    ]
}
```

## Usage

### Quick Start

```bash
# 1. Initialize config directory
get-out init

# 2. Verify Chrome + Slack setup
get-out setup-browser

# 3. Run one incremental collection pass
get-out collect

# 4. Show collector checkpoint status (read-only)
get-out status
```

### Ingest Receiver (`get-out ingest`, #24)

Run the append-only ingest receiver on the archive machine (lap1): an HTTP
server bound to `127.0.0.1` that accepts batches of raw records and appends
them durably to the local archive's `raw/` tree — one JSONL line per record,
fsync'd, under a per-day-file lock. It is the sole writer to `raw/`.

```bash
# Start with defaults: listens on 127.0.0.1:8765, archive at ~/.get-out
get-out ingest

# Custom archive root, address, larger batches, with metrics
get-out ingest --archive-root /data/archive --addr 127.0.0.1:9090 \
  --max-request-bytes 20971520 --metrics
```

The collector reaches the receiver through an SSH tunnel — no port is
exposed on the LAN. The host component of `--addr` must be `127.0.0.1`
(anything else fails at startup).

Posting a batch (schema from `pkg/rawrecord`):

```bash
# Health check
curl -s http://127.0.0.1:8765/healthz
# {"status":"ok"}

# Post a batch of records (one JSON object per array element)
curl -s -X POST http://127.0.0.1:8765/ingest \
  -H 'Content-Type: application/json' \
  --data '[<record>, <record>, ...]'
# {"accepted":2,"duplicate":0,"rejected":0,"errors":[]}

# Replaying the same batch writes nothing the second time
# {"accepted":0,"duplicate":2,"rejected":0,"errors":[{"index":0,...,"code":"duplicate"},...]}
```

Flags: `--addr` (loopback only), `--archive-root` (default `~/.get-out`),
`--max-request-bytes` (default 10 MiB; larger bodies get `413`), `--metrics`
(optional Prometheus counters at `GET /metrics`). Records rejected by
schema validation, the classifier guard (unredacted records without
classifier proof), or path checks are counted in `rejected` with per-record
`errors` entries — the batch still answers `200`. Malformed envelopes
answer `400`, oversized bodies `413`, and durable-write failures `500` with
per-file durable progress. `SIGINT`/`SIGTERM` drain in-flight requests and
exit 0.

### Discover People (removed in #19 — to be reintroduced via `collect` pipeline)

Populate `people.json` with users from your configured conversations:

```bash
# Requires Chrome with Slack open (browser mode)
./get-out discover --config ./config

# Overwrite existing people.json instead of merging
./get-out discover --no-merge --config ./config
```

This will:
- Read `conversations.json` to get your configured conversations
- Fetch member lists for each conversation from Slack
- Look up user details (name, email, display name) for all members
- Generate/update `people.json` with user mappings
- Skip bots, app users, and deleted users

By default, new users are merged with existing `people.json` entries. Use `--no-merge` to overwrite.

### List Configured Conversations (removed in #19)

```bash
./get-out list --config ./config
```

### Browser Setup Wizard

The setup wizard automatically launches Chrome with a dedicated profile and guides you through Slack authentication:

```bash
# Launch Chrome, authenticate with Slack, and verify setup
get-out setup-browser
```

The wizard will:
1. Create a dedicated Chrome profile at `~/.get-out/chrome-data/`
2. Launch Chrome with remote debugging enabled (or detect an existing instance)
3. Open `https://app.slack.com` for you to sign in
4. Wait for you to authenticate, then verify credentials
5. Validate against the Slack API

On subsequent runs, Chrome reuses the dedicated profile so you're already signed in.

### Collect Messages

Run one incremental collection pass over every conversation `conversations.json` marks `"export": true`:

```bash
# Uses ~/.get-out/ as the config directory
get-out collect

# Or point at a specific config directory
./get-out collect --config ./config
```

Each pass streams message history, thread replies, and user profiles through the existing Chrome session (`setup-browser` must have run first), appends raw records under `<configDir>/raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl`, prints a per-conversation summary to stdout (failures to stderr), and advances the checkpoint atomically only when something was collected. A re-run with no new activity emits no records and leaves the checkpoint byte-equal.

Example output:

```text
collect: 2 conversation(s) in scope
collect: C012ABC34 [DM Jane Doe] — 18 pages, 3421 messages, 14 threads
collect: G098WXYZ1 — 0 pages, 0 messages (no new data)
collect: users refreshed: 12 checked, 1 updated
collect: run complete — 3421 records, state advanced
```

Exit codes: `0` on success or partial success (at least one conversation succeeded); non-zero only when the scope is missing, the state file is corrupt, or every conversation failed — safe to schedule.

#### Collector state file

The checkpoint lives at `<configDir>/collector-state.json` (default `~/.get-out/`, honoring `--config`). It is written `0600` and advanced by atomic rename, so a crash mid-write never truncates it. It holds one entry per tracked conversation — the greatest `last_seen_ts` successfully emitted plus open-thread cursors — and a users map that drives profile-refresh change detection.

`get-out status` reports its summary read-only; `get-out doctor` warns when it is corrupt; `get-out collect` fails fast on a corrupt state file rather than deleting or overwriting it.

#### Schedule with launchd (every 15 minutes)

`collect` is a single binary invocation, so a LaunchAgent is all the scheduling it needs:

```xml
<!-- ~/Library/LaunchAgents/com.get-out.collector.plist -->
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>com.get-out.collector</string>
    <key>ProgramArguments</key>
    <array>
        <string>/opt/homebrew/bin/get-out</string>
        <string>collect</string>
    </array>
    <key>StartInterval</key><integer>900</integer>
</dict>
</plist>
```

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.get-out.collector.plist
```

`StartInterval: 900` runs the pass every 15 minutes. Logs go to launchd's stdout/stderr capture; the per-conversation `collect:` summary lines above are the human-readable log.

### Check Collector Status

```bash
./get-out status --config ./config
```

Reports the collector checkpoint summary read-only — tracked conversation count and each conversation's `last_seen_ts` — with zero filesystem writes and exit 0:

```text
checkpoint: 2 conversation(s) tracked in collector-state.json
  C012ABC34 last_seen 1712150400.000100
  G098WXYZ1 last_seen 1712150400.000400
```

A missing state file is the healthy pre-collect state; a corrupt one is a warning (`collect` is the hard gate that fails fast).

### Global Flags

```
--config string      Config directory path (default "~/.get-out")
--no-keyring         Disable OS keychain; store secrets in plaintext files (0600)
--chrome-port int    Chrome DevTools Protocol port (default 9222)
-v, --verbose        Verbose output
--debug              Enable debug output
```

### Export Flags (removed in #19)

> All export flags removed with `export` command. `collect` takes no command-specific flags — it uses the global `--config` flag above.


## Output Structure

Collected messages land in a day-bucketed local archive under the config directory:

```text
<configDir>/raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl
```

Each JSONL line is one raw `MessageRecord` (message, thread reply, edit revision, or deletion tombstone) with a content hash for deduplication. Transport to the archive host and ingest receipts are #24; Docs export remains removed.


### Sensitivity Filtering (removed in #19 — `sensitivity.go` deleted with markdown layer; reintroduced in #22 with JSONL enrichment)

> Sensitivity filtering is paused in Phase 0. The Ollama client (`pkg/ollama/`) remains for doctor checks; filtering logic returns in #22.



## Project Structure

```
get-out/
├── cmd/get-out/          # CLI entry point
├── internal/cli/         # Command implementations
│   ├── root.go           # Base command and global flags
│   ├── selfservice.go    # Self-service commands (init, doctor, setup-browser)
│   ├── collect.go        # collect command — one incremental pass, per-conversation RunSummary (006)
│   ├── helpers.go        # Shared formatting helpers
│   ├── spinner.go        # Progress spinner used by collect's streaming loop
│   └── status.go         # Show collector checkpoint status (read-only, exit 0)
├── pkg/
│   ├── chrome/           # Chrome DevTools Protocol client
│   ├── slackapi/         # Slack API client (browser + bot modes)
│   ├── rawrecord/        # Raw JSONL record schema + on-disk layout (#21)
│   ├── collector/        # Incremental streaming collection with inline threads (006)
│   ├── ollama/           # Ollama REST API client and Granite Guardian classifier
│   ├── parser/           # Slack mrkdwn, user/person resolution (Docs-neutral)
│   ├── config/           # Configuration loading
│   ├── secrets/          # SecretStore (OS keychain + file fallback)
│   └── models/           # Shared domain types
├── config/               # Example configuration files (gitignored except examples)
│   ├── settings.json     # Application settings (Slack workspace URL, etc.) with optional `collector` (M1) and `server` (lap1) sections — see `config/settings.json.example`
│   ├── conversations.json # Collector scope — export-enabled entries drive collect
│   └── people.json       # User ID to name mappings
└── specs/                # Feature specifications
```

## CI / Quality Gates

Every push and pull request runs the full CI pipeline defined in `.github/workflows/ci.yml`. The pipeline includes automated code quality analysis via [gaze](https://github.com/unbound-force/gaze), which enforces hard quality gates on every PR targeting `main`.

### Pipeline Steps

| Step | What it does |
|---|---|
| Build | Compiles all packages — fails fast on build errors |
| Vet | Runs `go vet` — catches common correctness issues |
| Test | Runs the full test suite with race detection and generates a coverage profile |
| Install gaze | Installs the gaze quality analysis tool |
| Install OpenCode | Installs the OpenCode CLI (used by gaze as its AI backend) |
| Gaze quality report | Analyses CRAP scores and contract coverage; writes a formatted report to the Step Summary tab |

### Quality Gates

The `Gaze quality report` step enforces three hard gates. A PR is **blocked** if any gate is breached:

| Gate | Threshold | What it measures |
|---|---|---|
| `--max-crapload` | 20 | Maximum number of functions exceeding the CRAP score threshold (complexity × lack of coverage) |
| `--max-gaze-crapload` | 8 | Maximum number of functions exceeding the GazeCRAP threshold (complexity × lack of contract coverage) |
| `--min-contract-coverage` | 16% | Minimum average contract coverage — the percentage of contractual side effects that tests actually assert on |

### Reading a Gate Failure

When a gate is breached, the CI step exits non-zero and the PR check fails. To understand why:

1. Open the failed GitHub Actions run
2. Click the **Summary** tab at the top of the run page
3. The gaze quality report is there in plain language, showing which functions exceeded their thresholds and why

No log parsing or artifact downloads needed — the full report is in the Step Summary.

### Changing Thresholds

All threshold values live in `.github/workflows/ci.yml` in the `Gaze quality report` step's `run:` block. Edit that file to tighten or loosen any gate. No changes to source code or tool configuration are required.

To disable a specific gate entirely, remove its flag from the `run:` block. To enforce zero tolerance, set the flag to `0` (e.g. `--max-crapload=0`).

### Required Secret

The `Gaze quality report` step requires an `OPENCODE_API_KEY` secret set in the repository's GitHub Actions secrets (`Settings → Secrets and variables → Actions`). This key authenticates the OpenCode CLI against the [OpenCode Zen](https://opencode.ai/docs/zen) model tier. Without it, the step will fail.

## How It Works

### Browser Mode (for DMs/Groups)

1. Connects to Chrome via DevTools Protocol (port 9222)
2. Finds active Slack tab and extracts `xoxc` token from localStorage
3. Extracts `xoxd` cookie for authentication
4. Makes authenticated API calls to Slack's internal endpoints

### API Mode (for Channels)

1. Uses `xoxb` bot token (configured via environment or config)
2. Makes standard Slack API calls
3. Requires bot to be installed in the workspace

### Collection Process

1. Loads the scope from `conversations.json` (export-enabled entries only)
2. Reads the checkpoint (`collector-state.json`) — a corrupt file fails fast naming the path
3. Extracts Slack credentials from the Chrome session (`xoxc` token + `d` cookie)
4. Streams each conversation's history forward from its `last_seen_ts`, fetching thread replies inline
5. Refreshes user profiles (full state-tracked set) and emits a snapshot only when a user's `updated` advances
6. Appends raw records to the day-bucketed JSONL archive and advances the checkpoint atomically

## Security Notes

- Tokens are extracted at runtime from active browser sessions
- Slack tokens and secrets are stored in the OS keychain (macOS Keychain, Linux Secret Service) by default; use `--no-keyring` to fall back to 0600 plaintext files in `~/.get-out/`
- Never commit `conversations.json` with real data; orphaned `credentials.json`/`token.json` from pre-#19 should be deleted (see Breaking Change notice)
- The `.gitignore` excludes sensitive files by default

## Troubleshooting

Run `get-out doctor` to check all common setup issues at once. It prints actionable fixes for each failing check.

### "No Slack tab found in browser"
Run `get-out setup-browser` — it will launch Chrome and guide you through Slack authentication.
If Chrome is already running, make sure you have a Slack tab open at `https://app.slack.com`.

### "Failed to connect to browser"
Run `get-out setup-browser` to launch Chrome with the correct debugging flags.
If you prefer manual control, check that Chrome is running with `--remote-debugging-port=9222` and the port matches `--chrome-port`.

### "No valid xoxc token found"
Ensure you're logged into Slack in the browser. Try refreshing the Slack tab.


## License

MIT
