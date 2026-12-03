# get-out Constitution

## Core Principles

### I. Session-Driven Extraction

All data extraction MUST leverage an active browser session (via Zen/OpenCode environment) to bypass traditional MFA hurdles. The tool SHALL NOT require users to configure OAuth tokens or API keys manually when a valid browser session exists.

### II. Go-First Architecture

- Language: Go (Golang) — chosen for superior concurrency (goroutines) and single static binary output
- All core functionality MUST be implemented in Go
- External dependencies SHOULD be minimized to maintain single-binary deployment

### III. Stealth & Reliability

- Browser automation MUST use Chrome DevTools Protocol (CDP) via Chromedp or Rod
- Implementation MUST mirror natural user headers to avoid detection
- Slack monitors for "Headless" flags; use headed profile state from Zen environment
- Rate limiting MUST be handled with exponential backoff for 429 responses

### IV. Two-Tier Extraction Strategy

**Tier 1: API Mimicry (Preferred)**
- Extract `xoxc` token from `localStorage.getItem('localConfig_v2')`
- Use authenticated POST requests to internal Slack endpoints:
  - `/api/conversations.history` for message streams
  - `/api/conversations.replies` for nested threads
  - `/api/users.info` to resolve IDs to real names

**Tier 2: DOM Scraping (Fallback)**
- If API access is restricted, use DOM selectors targeting virtual list
- Key selectors: `[role="message"]` or `[data-qa="message_container"]`
- Scroll logic: set `scrollTop = 0` on `.c-scrollbar__hider` container to lazy load history

### V. Concurrency & Resilience (Phase 0 suspended — export removed, no resume path in this phase; checkpoint reinstated with JSONL in #20-#27 [#34])

- Use Go's `errgroup` for parallel fetching of user profiles and message history
- Implement checkpoint system: save last `ts` (timestamp) so export can resume if interrupted
- Handle rate limits (`ratelimited` error) gracefully without data loss

### VI. Security First

- NEVER hardcode `xoxc` tokens or session cookies in source code
- Tokens MUST be read from active browser session or environment variables at runtime
- No credentials SHALL be persisted to disk in a form accessible beyond the owning user. Acceptable persistence methods: (a) explicitly encrypted storage, or (b) plain-text files written with mode 0600 (owner read/write only) on user-owned local storage. `token.json` and `credentials.json` use method (b); this is the approved pattern for this CLI tool.

### VII. Output Format (RETIRED in #19 — Drive removal Phase 0; v2 local archive contract in #34)

- (Retired) All exported messages were uploaded as Google Docs to Google Drive. v2 uses local JSONL/SQLite/MCP (see #34).

### VIII. Google Drive Integration (RETIRED in #19 — Drive removal Phase 0; v2 local archive contract in #34)

- (Retired) Google Drive API was used to create and upload documents. Removed in #19.

## Technical Constraints

### Technology Stack
- **Primary Language**: Go 1.21+
- **Browser Automation**: Chromedp or Rod (CDP-based)
- **Environment**: OpenCode.ai with Zen subscription
- **Output Format**: Local archive (JSONL/SQLite/MCP) post-#19 (Drive retired per #34)

### Project Structure
```
/get-out
├── main.go          # Entry point and CLI flags
├── pkg/
│   ├── chrome/      # Chromedp/Rod initialization logic
│   ├── slackapi/    # API request structures & mimicry

│   ├── parser/      # Content conversion logic
│   └── util/        # Rate limiting and helpers
├── go.mod
└── README.md
```

## Development Workflow

1. **Test-Driven**: Write tests for API response parsing before implementation
2. **Incremental**: Build Tier 1 (API) first, Tier 2 (DOM) as fallback
3. **Checkpoint-First**: Implement resume capability early to handle long exports
4. **Security Review**: All credential handling reviewed before merge

## Documentation Requirements

### IX. Documentation Maintenance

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

**Version**: 1.3.0 | **Ratified**: 2026-02-03 | **Last Amended**: 2026-12-03 (#19 Drive removal Phase 0)
