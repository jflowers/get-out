# Quickstart: Incremental Streaming
# Collector with Inline Threads

**Feature**: `006-collector-incremental-streaming`
| **Date**: 2026-12-04
| **Branch**: `006-collector-incremental-streaming`
| **Spec**: [spec.md](./spec.md)

---

## What this is

`pkg/collector` is the v2 collector
that replaces the v1 export path. It
streams `conversations.history` one
page at a time, fetches thread replies
inline via `conversations.replies`,
re-checks late threads, picks up user
profile changes, and emits
`pkg/rawrecord.MessageRecord` records
valid for the #24 ingest receiver.

Scope is `conversations.json`. State is
`~/.get-out/collector-state.json`
(honoring `--config`). The collector
runs on M1 every 15 minutes via launchd
and pushes to the archive host ingest.

---

## Prerequisites

- Go 1.25+
- `~/.get-out/` config dir initialized
  (`./get-out init`)
- Chrome profile with a logged-in Slack
  session (`./get-out setup-browser`)
- `conversations.json` listing the
  conversations to collect, with at
  least one `export: true` entry
- No other prerequisites — credentials
  come from `pkg/chrome` CDP extraction
  (FR-001/FR-002) and rate limiting
  comes from the existing
  `pkg/slackapi/ratelimit.go` (FR-016)

---

## Setup

### 1. Verify scope

```bash
cat ~/.get-out/conversations.json | jq .
# Expect at least one:
# { "id": "D...", "name": "...", "type": "im", "export": true }
```

If `conversations.json` is missing or
contains no `export: true` entries, the
collector fails fast naming the missing
scope (US-5 / FR-003).

Dedup is automatic — duplicate IDs
collapse to one.

### 2. First run (full history)

```bash
go build -o get-out ./cmd/get-out
./get-out collect
# or, during development:
go run ./cmd/get-out collect --config ~/.get-out
```

On first run with no state file, the
collector treats every in-scope
conversation as unseen and streams from
its oldest history (no `oldest` param).
Expect:

```text
collect: 2 conversation(s) in scope
collect: C012ABC34 [DM Jane Doe] — 18 pages, 3421 messages, 14 threads
collect: G098WXYZ1 [private channel ops] — 4 pages, 612 messages, 2 threads
collect: users refreshed: 12 checked, 1 updated
collect: run complete — 4033 records, state advanced
```

State is written atomically to
`~/.get-out/collector-state.json` with
0600 perms after each conversation's
pages and threads are fully emitted.
A partial failure in one conversation
does not abort others.

### 3. Incremental re-run

```bash
./get-out collect
```

The collector loads `last_seen_ts` per
conversation and passes
`oldest=last_seen_ts` to
`conversations.history`. If nothing is
new, it emits zero records and leaves
the state file byte-equal (SC-002):

```text
collect: 2 conversation(s) in scope
collect: C012ABC34 — 0 pages, 0 messages (no new data)
collect: G098WXYZ1 — 0 pages, 0 messages (no new data)
collect: users refreshed: 12 checked, 0 updated
collect: run complete — 0 records, no state change
```

### 4. Launchd (M1, every 15 min)

Transport and ingest receipt are in
#24; the collector itself is a single
binary invocation suitable for launchd:

```xml
<!-- ~/Library/LaunchAgents/com.get-out.collector.plist -->
<key>ProgramArguments</key>
<array>
  <string>/opt/homebrew/bin/get-out</string>
  <string>collect</string>
</array>
<key>StartInterval</key><integer>900</integer>
```

Logs go to launchd's stdout/stderr
capture. The per-conversation summary
in `RunSummary` is the human-readable
log line.

---

## State file

**Path**: `~/.get-out/collector-state.json`
(or `<configDir>/collector-state.json`
when `--config` is set).

**Permissions**: 0600. Written atomically
(temp file + rename) so a torn write
cannot corrupt the checkpoint.

**Shape** (see `data-model.md` for the
Go type):

```json
{
  "C012ABC34D": {
    "last_seen_ts": "1712150400.000100",
    "last_seen_at": "2026-12-04T12:00:00Z",
    "threads": {
      "1712140000.000200": "1712150399.000300"
    }
  },
  "users": {
    "U012ABCDE": 1712150400
  }
}
```

- Missing file on first run: every
  conversation is collected from oldest
  history (edge case).
- Corrupt/unreadable file: fail fast
  with an error naming the path; do not
  delete or overwrite (edge case).
- Interrupted mid-run: state advances
  only after a conversation's pages and
  threads are fully emitted; a partial
  conversation resumes from its prior
  checkpoint (edge case).

Inspect or validate:

```bash
jq . ~/.get-out/collector-state.json
# or with a custom config dir:
jq . /tmp/test-config/collector-state.json
```

---

## Threads

Parents with `reply_count > 0`,
`reply_users` present, or `thread_ts ==
ts` are fetched inline via
`conversations.replies` with cursor
pagination to exhaustion (FR-008).

Re-check: if `latest_reply` from Slack
is lexicographically greater than the
stored `latest_reply` for that
`thread_ts`, the thread is re-fetched
even when the parent is old. Only new
replies are emitted (FR-007). Malformed
`latest_reply` values are treated as
newer than stored and trigger a
re-check without crashing (edge case).

---

## User refresh

Each run fetches `users.info` for the
full state-tracked set:
`encountered_this_run ∪
state.users`, deduplicated, sequentially
through the Tier 4 limiter (600ms).
A snapshot is emitted only when
`updated` advances (FR-015). Fetch
failures for one user do not abort
message collection (edge case).

---

## Verification

### Automated tests (no live Slack)

```bash
go test -race -count=1 ./...
# Focused:
go test -race -count=1 ./pkg/collector/... -coverprofile=coverage.out
go tool cover -func=coverage.out
# Fast local iteration skips the suite's heaviest
# measurement (the SC-001 bounded-memory run):
go test -short ./...
```

Required coverage (FR-021/SC-006):

- History pagination across multiple
  cursors
- Thread inline fetch and late-reply
  re-check
- Edits producing new revisions (same
  `ts`, new `content_sha256`)
- Idempotent re-run (zero records,
  byte-equal state)
- Rate-limit: fake client returns 429
  with `Retry-After`, collector backs
  off and completes

### Manual smoke test

1. First run: confirm non-zero records
   and a new `collector-state.json`.
2. Immediate re-run: confirm zero new
   records and byte-equal state file:
   ```bash
   cp ~/.get-out/collector-state.json /tmp/before.json
   ./get-out collect
   diff ~/.get-out/collector-state.json /tmp/before.json
   # expect no diff on empty run
   ```
3. Post a late reply to an old thread,
   re-run: confirm exactly that thread
   is re-fetched and the reply is
   emitted with correct `thread_ts`.
4. Change a user's display name in
   Slack, re-run: confirm a user
   snapshot with the new name is
   emitted.

### Rate-limit smoke test

Point the fake client at a 429 scenario
or use the unit test that injects one:

```bash
go test -race -count=1 -run TestCollect_RateLimit ./pkg/collector/...
```

Expected: the collector backs off for
the `Retry-After` duration, retries,
and completes (SC-008).

---

## Troubleshooting

### Scope errors

```text
error: no conversations in scope — conversations.json is missing or has no export:true entries
```

Fix: populate `conversations.json` with
at least one `export: true` entry.

### State file errors

```text
error: failed to load collector state at /Users/you/.get-out/collector-state.json: invalid character ...
```

The file is corrupt. Do not delete it
manually — inspect with `jq .` and fix
the JSON, or restore from backup. The
collector will not overwrite a corrupt
file.

### Auth errors

Auth failures are typed as `*AuthError`
and fail the run fast. Re-run
`./get-out setup-browser` to refresh
the Chrome session.

### Thread-not-found

A `thread_not_found` response when
re-fetching a thread is a no-op — the
parent was deleted between history
pagination and the replies call (edge
case). The collector continues.

