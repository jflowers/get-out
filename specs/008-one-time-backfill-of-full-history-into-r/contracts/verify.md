# Contract: get-out verify CLI

**Feature**: `008-one-time-backfill-of-full-history-into-r`

## Command

```
get-out verify [--config <dir>] [--archive-root <path>] [--baseline <path>] [--output <format>]
```

## Flags

| Flag | Type | Default | Description |
|------|------|---------|-------------|
| --config | string | `~/.get-out` | Config dir (read `server.dataDir` for default --archive-root) |
| --archive-root | string | `server.dataDir` from settings.json or `~/.get-out` | lap1 `raw/` parent dir (contains `raw/{team}/{conv}/yyyy/mm/dd.jsonl`) |
| --baseline | string | "" | Path to old `export-index.json` on collector machine. Empty → census-only mode (no diff). Unreadable/missing/corrupt → census-only with `baseline unavailable` |
| --output | string | `text` | `text` (human table on stdout) or `json` (machine-readable report on stdout). Other values → exit 2 |

Flags validated before any archive walk (bad --output → exit 2; unwritable stdout is unexpected → exit 1).

## Behavior

### Census (always)

Walk `raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl` day files via `filepath.WalkDir` under `<archive-root>/raw`. The archive root is canonicalized first (`filepath.Abs` + `filepath.EvalSymlinks`) and the canonical path is the walk root; `WalkDir` does not follow symlinked directories, and day-file entries that are symlinks are skipped via `os.Lstat` before open (warned on stderr, never read through) — a planted symlink cannot widen reads beyond the archive root. For each JSONL line:

- Parse via `rawrecord.ValidateBytes` (the wire/JSONL boundary check; malformed lines counted as `malformed` and skipped, not fatal).
- Per conversation: `backfillCount` (all records), `backfillThreads` (`thread_ts != nil`), `backfillUsers` (`users/` path if present), `redactedCount` (`redaction.redacted == true`), `cleanCount` = remainder.

Also count per-archive totals: `censusTotals{ conversations, messages, threadReplies, redacted, clean, malformedLines, dayFiles }`.

No Slack, Ollama, or tunnel contact. No checkpoint mutation. Read-only walk.

### Baseline (when --baseline given and readable)

Load `export-index.json` from `--baseline` path (external file, not in repo; JSON with per-conversation `message_count`, `last_message_ts`, plus optional per-thread / daily-doc counts). Handle whatever subset is present — missing fields default to 0/"".

When baseline missing/corrupt/unreadable: do NOT fail; emit census only with `baseline unavailable` flag (FR-007 graceful). Corrupt JSON → `verify: baseline unreadable: <path>: <reason> — emitting census only` on stderr, continue.

### Diff

For each conversation in the union of census IDs + baseline IDs (all 39 when both present, SC-005):

- `delta = backfillCount - oldIndexCount`
- `status`: `pass` when `delta >= 0` (higher counts expected due to new messages since 2026-08, FR-007), `flag` when `delta < 0`.
- `reason` (when `flag`): explain shortfall where Slack no longer serves (e.g., `archived in Slack (old history not served)`, `deleted conversation`, `messages removed since old export`). When baseline absent, reason is `baseline unavailable — census only`.

Census-only mode (`--baseline` omitted or unavailable) emits per-conversation census without delta/status; totals still reported.

## Output

### stdout — text (default, human-readable)

```
verify: census of <archive-root>/raw — <N> conversations, <M> messages (<T> thread replies, <R> redacted / <C> clean) in <F> day files
verify: baseline: <path> — <K> conversations (or: baseline unavailable — census only)
verify: conversation          backfill  old  delta  status  reason
verify: C01ABCD [general]          842  801    +41  pass
verify: C02EFGH [random]           120  140    -20  flag    archived — Slack history no longer served for this conversation
verify: C03IJKL [secret-proj]        0    5     -5  flag    deleted in Slack since old export
verify: totals: backfill <M> vs old <O> delta <D> — <passes> pass, <flags> flag
```

Sorted by conversation ID. No message text or raw JSON in output (MR-FR-001).

### stdout — json (when --output json)

Machine-readable report on stdout (pretty-printed):

```json
{
  "generatedAt": "2026-12-05T10:00:00Z",
  "archiveRoot": "/home/user/.get-out",
  "baselinePath": "/home/user/export-index.json",
  "baselineAvailable": true,
  "entries": [
    {
      "conversationId": "C01ABCD",
      "backfillCount": 842,
      "backfillThreads": 120,
      "backfillUsers": 5,
      "oldIndexCount": 801,
      "oldIndexTs": "2026-08-15T12:00:00Z",
      "delta": 41,
      "status": "pass",
      "reason": "",
      "redactedCount": 12,
      "cleanCount": 830
    }
  ],
  "censusTotals": {"conversations": 39, "messages": 42000, "threadReplies": 37000, "redacted": 120, "clean": 78880, "dayFiles": 900},
  "passCount": 37,
  "flagCount": 2
}
```

When baseline unavailable: `baselineAvailable: false`, `baselinePath` is the given `--baseline` value, `oldIndexCount/oldIndexTs` zeroed, `status` is `flag` with `reason: "baseline unavailable — census only"` or omitted when census-only without `--baseline`.

### stderr

- `verify: baseline unreadable: <path>: <reason> — emitting census only` when baseline corrupt/missing.
- `verify: warning: <N> malformed lines skipped in <path>` when JSONL contains non-MessageRecord lines.
- `verify: warning: symlink skipped in <path>` when a day-file entry is a symlink (not opened; read stays inside the canonical archive root).

## Exit Codes

| Code | Condition |
|------|-----------|
| 0 | census complete (and baseline diff complete when baseline available); flags in report do NOT change exit code (FR-007: shortfall is explained, not failed) |
| 1 | unexpected (panic, nil config) |
| 2 | bad args (unknown --output format, flag parse) |
| 3 | config / archive (archive-root missing/unreadable, census walk error) |

Note: a report with `flag` entries is still exit 0 — `flag` means "investigate reason", not "verification failed". Only missing/unreadable archive is exit 3.

## Errors

- `--archive-root` missing or not a directory → `verify: archive root not found: <path>` exit 3.
- `--baseline` path given but directory, not file → `verify: baseline not a file: <path>` exit 3 (treated as census-only is not correct — the operator typoed the path; fail so they fix it; omitting --baseline is the census-only signal).
- `--output` not `text`|`json` → `verify: --output must be text or json: got <v>` exit 2.
- Census walk I/O error (permission denied on day file) → `verify: census walk failed: <err>` exit 3.
- Baseline corrupt JSON → stderr warning, continue with census-only, exit 0 (graceful per FR-007).
