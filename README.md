# get-out

A CLI tool to export Slack messages (DMs, groups, channels) to a local archive (Drive removal Phase 0 — see Breaking Change notice below).

## Features

> **Breaking Change (2026-12-03, #19 Drive removal Phase 0):** `get-out export`, `auth login`, `list`, `discover`, `service install/uninstall` and Google Drive/OAuth integration have been removed. Existing Docs in Drive are untouched (owner's decision). Replacement `collect`/`status`/MCP pipeline lands in #20-#27 under epic #18. Orphaned credentials (`~/.get-out/credentials.json`, `token.json` 0600, OS keychain entries) should be manually deleted — `doctor` warns and `init` shows migration notes. If you installed the v1 background service, remove it manually (its hourly job now fails): on macOS run `launchctl bootout gui/$(id -u) ~/Library/LaunchAgents/com.jflowers.get-out.plist`, then delete that plist and `~/.local/bin/get-out-wrapper.sh`; on Linux run `systemctl --user disable --now get-out.timer`, delete `~/.config/systemd/user/get-out.service`, `get-out.timer`, and the wrapper, then run `systemctl --user daemon-reload`. `doctor` detects the leftovers and prints these commands.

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
            "mode": "api",
            "export": true,
            "share": true,
            "shareMembers": []
        },
        {
            "id": "D06DDJ2UH2M",
            "name": "John Smith",
            "type": "dm",
            "mode": "browser",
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
- `mode`: `browser` (uses Chrome session) or `api` (uses bot token)
- `export`: Set to `true` to include in export
- `share`: Whether to share the exported folder (future feature)
- `shareMembers`: Optional list of emails to share with


### 3. settings.json (Optional)

Application-wide settings:

```json
{
    "slackBotToken": "xoxb-your-bot-token-here",
    "slackWorkspaceUrl": "https://app.slack.com",
    "logLevel": "INFO"
}
```

**Fields:**
- `slackBotToken`: Slack bot token for API mode (future use)
- `slackWorkspaceUrl`: Slack URL to open when Chrome launches (default: `https://app.slack.com`). Must be `https` and a `*.slack.com` domain. Use your workspace URL (e.g., `https://mycompany.slack.com`) to land directly in your workspace.

- `logLevel`: Logging verbosity (`DEBUG`, `INFO`, `WARN`, `ERROR`)

All fields are optional. CLI flags override settings values.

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

# 3. Show status (checkpoint unavailable Phase 0)
get-out status
```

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

### List Configured Conversations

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

### Export Messages (removed in #19 — `export` command deleted; replacement `collect` lands in #20-#27)

> See Breaking Change notice above. `get-out status` now reports `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)`.


### Check Export Status

```bash
./get-out status --config ./config
```

In Phase 0, reports `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)` deterministically with zero filesystem writes (DR-FR-009). Conversation-level progress resumes in #20-#27.

### Global Flags

```
--config string      Config directory path (default "~/.get-out")
--no-keyring         Disable OS keychain; store secrets in plaintext files (0600)
--chrome-port int    Chrome DevTools Protocol port (default 9222)
-v, --verbose        Verbose output
--debug              Enable debug output
```

### Export Flags (removed in #19)

> All export flags removed with `export` command. See #20-#27 for `collect` flags.


## Output Structure (removed in #19)

> Drive output structure removed. v2 local archive (JSONL/SQLite/MCP) defined in #34 — see `openspec/changes/remove-google-drive-docs-integration/design.md`.


### Sensitivity Filtering (removed in #19 — `sensitivity.go` deleted with markdown layer; reintroduced in #22 with JSONL enrichment)

> Sensitivity filtering is paused in Phase 0. The Ollama client (`pkg/ollama/`) remains for doctor checks; filtering logic returns in #22.



## Project Structure

```
get-out/
├── cmd/get-out/          # CLI entry point
├── internal/cli/         # Command implementations
│   ├── root.go           # Base command and global flags
│   ├── selfservice.go    # Self-service commands (init, doctor, setup-browser)
│   ├── helpers.go        # Shared formatting helpers
│   └── status.go         # Show export status (Phase 0: checkpoint unavailable)
├── pkg/
│   ├── chrome/           # Chrome DevTools Protocol client
│   ├── slackapi/         # Slack API client (browser + bot modes)
│   ├── ollama/           # Ollama REST API client and Granite Guardian classifier
│   ├── parser/           # Slack mrkdwn, user/person resolution (Docs-neutral)
│   ├── config/           # Configuration loading
│   ├── secrets/          # SecretStore (OS keychain + file fallback)
│   └── models/           # Shared domain types
├── config/               # Example configuration files (gitignored except examples)
│   ├── settings.json     # Application settings (Slack workspace URL, etc.)
│   ├── conversations.json # Conversations to export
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

### Export Process (removed in #19 — Drive export deleted; v2 `collect` pipeline lands in #20-#27)

Phase 0 has no export path. `get-out status` reports `checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)` per DR-FR-009. Future `collect` will fetch via Chrome/Slack API, group by date, and write JSONL/SQLite.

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
