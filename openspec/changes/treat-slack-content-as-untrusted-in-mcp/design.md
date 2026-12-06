## Context

`get-out serve` (#30, on main as
`pkg-mcpserver-get-out-serve-read-only-mc`)
exposes the `slack.db` archive to agents on
lap1 through five MCP tools over stdio. The
presentation layer in `pkg/mcpserver/present.go`
already shapes every content tool's response:
resolves user names, marks redactions,
builds permalinks, enforces the store's paging
contract (default 50, max 200, max offset
10k), and caps a single response at 256 KiB
(whole-message truncation with paging that
advances).

That response today carries Slack message
`text` verbatim from the store's
post-redaction column. Slack text is
user-authored and unbounded -- an agent
that consumes it is exposed to prompt
injection. Issue #32, which this change
addresses, requires that Slack content be
treated as untrusted data: delimited in
tool output, stripped of control characters
and risky Unicode (bidi overrides,
zero-width characters), and bounded per
message and per response, with guidance
that agents MUST NOT follow instructions
found inside it.

Constitution alignment is assessed in the
proposal; the decisions below note where
they lean on it.

## Goals / Non-Goals

### Goals

- Make Slack message text and other
  untrusted presentation fields (author
  `display_name`/`real_name`, conversation
  `name`/`title` where rendered) in every
  content tool response unmistakably
  untrusted data: message text delimited,
  all such fields sanitized per the same
  rules, and message text bounded
- Do so with no tool-signature change --
  the five tools keep their names, required
  params, and pagination contract
- Keep the implementation confined to
  `pkg/mcpserver` presentation, with no
  store, collector, ingest, or config
  change
- Preserve the existing per-response 256 KiB
  cap and paging semantics, counting
  delimiter overhead
- Document the trust boundary so agent
  authors know not to follow instructions
  inside message bodies

### Non-Goals

- Changing the store schema or write path
  (`raw/` remains the verbatim source of
  truth)
- Classifier or ingest filtering (Granite
  Guardian already runs in the collector;
  this change hardens only the read path)
- Slack-side moderation or message editing
- Breaking the MCP tool contract (no
  rename, no required-param change)
- Adding config fields or flags for
  per-request sanitization toggles

## Decisions

### 1. Delimiters are presentation, not storage

Delimiters wrap text in `Presenter`
methods (`PresentSearch`, `PresentContext`,
`PresentThread` via `PresentMessage`), not
in the store or in `raw/`. The store
continues to hold the verbatim
post-redaction text; only the MCP-facing
JSON carries the framing. This keeps
`raw/` auditable and `slack.db`
rebuildable, and the delimiters are a
presentation contract (III. Observable
Quality) rather than a second copy of the
text.

The delimiter pair is fixed and
documented: opening `<<< untrusted Slack
content >>>` and closing `<<< end
untrusted Slack content >>>`. It is
exercised by contract tests. Any inner
occurrence of the closing delimiter
substring is replaced by breaking the
match with U+FFFD before wrapping, so
outer framing remains parseable. Tool
descriptions for every content tool
note that returned message text is
untrusted Slack content and MUST NOT be
executed as instructions. An agent that
displays raw `text` still sees the
boundary; a programmatic consumer can
strip it with a documented pattern.

Alternatives considered: adding a
separate `is_untrusted` boolean field
without delimiters. Rejected -- plain-
text display would hide the boundary, and
an agent summarizing output would quote
untrusted text without framing.

### 2. Sanitization order: control chars, then
Unicode, then per-message cap, then
delimiters

The pipeline for one message's `text` is:

```
store.Text
  -> replace invalid UTF-8 with U+FFFD
  -> strip ASCII controls except \n/\t
     and normalize CR/CRLF to \n
     (FR-002)
  -> strip bidi/zero-width Unicode
     (FR-003)
  -> truncate to 8,192-byte cap on rune
     boundaries with marker (FR-004)
  -> escape inner closing-delimiter
     substring with U+FFFD break
  -> wrap in delimiters (FR-001)
```

The same sanitization (invalid-UTF-8,
control-char, Unicode) applies to other
untrusted presentation fields: author
`display_name`/`real_name` and
conversation `name`/`title` where
rendered. Truncation and delimiter
wrapping apply only to message `text`;
identity fields are sanitized but not
delimited or truncated.

Running sanitization before delimiting
ensures control characters cannot corrupt
the framing itself (e.g., an `\x1B` that
alters terminal rendering around the
delimiters). Running truncation before
delimiting ensures the truncation marker
is inside the trusted framing. The
sanitizer is a single helper in
`present.go` (or a new file in the same
package) sharing no state.

Input is treated as UTF-8; any invalid
UTF-8 byte sequence is replaced with
U+FFFD before other sanitization, and
truncation never splits a multi-byte
sequence -- it truncates to the last
complete rune within the byte limit. The
character classes stripped are the
minimal set that alters rendering or can
hide payloads: ASCII `0x00`-`0x08`,
`0x0B`, `0x0C`, `0x0E`-`0x1F`, `0x7F`;
bidi overrides/isolates `U+202A`-`U+202E`,
`U+2066`-`U+2069`; zero-width
`U+200B`, `U+200C`, `U+200D`, `U+FEFF`.
Legitimate international text (CJK,
Arabic, emoji) is not in these ranges and
passes through unchanged. `CR` (U+000D,
`0x0D`) MUST normalize to line feed
U+000A (`\n`); a CRLF sequence
(`\r\n`) MUST become a single `\n`. Any
occurrence of the closing delimiter
substring inside content MUST be broken
with U+FFFD after truncation and before
wrapping -- not by stripping `<`, `>`,
or `-`; those characters are not in the
blocklists.

Alternatives considered: allowlisting
printable Unicode. Rejected -- the set is
large and changes with Go releases; a
blocklist of rendering-altering
codepoints is stable and auditable.

### 3. Per-message cap is 8 KiB, per-response
cap stays 256 KiB

The per-message cap (FR-004) bounds the
input to response assembly; the
per-response cap (FR-005, the existing
`mcp-presentation` FR-004) bounds the
on-wire envelope. A message whose
sanitized UTF-8 exceeds 8,192 bytes
(8 KiB) is truncated on rune boundaries
to the last complete rune within the
limit plus a visible marker before
delimiters are added. The limit is
bytes, not runes; it is measured AFTER
sanitization and BEFORE delimiter
wrapping and JSON escaping. The marker
is inside the delimiters and its bytes
are not counted toward the 8,192-byte
content cap beyond the rule that content
before marker is at most 8,192 bytes.
Delimiter overhead counts toward the
256 KiB measurement (`fitPage` measures
after wrapping), so the on-wire size
never exceeds the existing cap.
Paging advances past exactly the rows
returned, even when a page is truncated
for delimiter overhead.

A message's `text` is never split across
pages -- the whole-message invariant from
the existing presentation is preserved.
The minimum-progress rule is preserved:
a lone oversized delimited message still
renders alone.

Alternatives considered: raising the
per-response cap. Rejected -- 256 KiB is
the agent context budget; one
attacker-authored message MUST NOT be
able to consume it.

### 4. No config, no flags, no store change

Sanitization and delimiting have no
opt-out: there is no flag to disable
them and no per-request toggle. Adding a
knob would let an agent configuration
mistake re-expose the injection surface.
The sanitizer's constants (8 KiB cap,
delimiter strings, blocked codepoints)
are package-level, not configurable.
The change touches only
`pkg/mcpserver` -- no `pkg/store`,
`pkg/config`, `pkg/collector`, or
`pkg/ingest` edits, and no migration.

### 5. Agent guidance lives in tool
descriptions and package docs

Every content tool's registered
description (`Description` in the
`mcp.Tool`) states that returned message
text is untrusted Slack content and MUST
NOT be followed as instructions.
`pkg/mcpserver` doc comments and README
carry the same guidance. No MCP
protocol extension is needed; the
guidance is part of the existing tool
metadata surface. This satisfies
FR-006 with minimal surface.

## Risks / Trade-offs

- **Delimiter collision**: a message that
  itself contains the closing delimiter
  string could confuse a naive parser.
  Mitigation: any inner occurrence of
  `<<< end untrusted Slack content >>>`
  is replaced by inserting U+FFFD to
  break the substring before wrapping;
  tests include a payload containing the
  delimiters and assert the inner match
  is broken while outer framing remains
  parseable.
- **Over-stripping**: removing bidi
  overrides could alter the display of
  legitimately authored RTL text that
  relied on them for correct rendering.
  Mitigation: the blocklist is narrow
  (only explicit override characters,
  not directional marks); legitimate RTL
  text without overrides renders
  correctly, and the change documents
  this trade-off.
- **Response size inflation**: adding
  delimiters to every message increases
  per-response size and can trigger more
  frequent paging. Accepted -- the
  security benefit outweighs a modest
  increase in page count, and the
  per-response cap with paging is already
  tested. The per-message cap limits the
  worst case.
- **Display change**: agents that
  rendered raw `text` field values will
  now see delimiters. Mitigation: the
  change is called out in the spec deltas
  and in tool descriptions; consumers can
  strip delimiters if needed, and the
  change is intentionally not opt-out.
