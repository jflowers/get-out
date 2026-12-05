# Contract: get-out collect CLI

**Feature**: `007-get-out-collect-collect-redact-and-push`

## Command

```
get-out collect [--config <dir>] [--full] [--conversation <id>]
```

## Flags

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| --config | string | `~/.get-out` | Config dir (conversations.json, settings.json, collector-state.json) |
| --full | bool | false | Ignore stored last_seen_ts, re-stream from oldest |
| --conversation | string | "" | Restrict to one conversation ID (must be in scope) |

Composition: `--full` and `--conversation` may be combined.

## Exit Codes

See spec FR-015. Stable contract for launchd/alerting.

Precedence when failure classes coincide in one run: auth (4) >
transport (5) > classifier (6) > partial (7) > all-failed config/scope
(3). The run-level error is classified before per-conversation
aggregation; a state-save failure maps to config/scope (3). Exit code
1 is reserved for unexpected errors.

## Output

- stdout: `collect: N conversation(s) in scope`; per-conversation `collect: C1 [name] — 2 pages, 14 messages, 1 threads` (or `collect: C1 — 1 pages, 0 messages (no new data)`); `collect: users refreshed: 12 checked, 1 updated`; `collect: run complete — 3421 records, state advanced` (or `no state change`)
- stderr: per-conversation failure lines `collect: C1 [name] — failed: <error>` and global failures
- `--full` and `--conversation` announce themselves at start: `collect: --full: re-streaming from oldest (ignoring stored checkpoint)` and `collect: filtered to conversation C1 (--conversation)`

## Errors

- Unknown --conversation → exit 2, no Slack/tunnel
- Missing scope → exit 3, no Slack/tunnel
- Unconfigured ingestEndpoint → exit 3
- Auth failure anywhere → global abort, exit 4, in-flight staged state discarded
- Transport failure → exit 5, unacked state not advanced
- Classifier failure → exit 6, unacked batch not posted

## State

`collector-state.json` at StateDir (0600, temp+rename). Advance only after ingest ack (per FR-009). Byte-equal on empty run.
