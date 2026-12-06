## Why

`get-out serve` (#30, on main as
`pkg-mcpserver-get-out-serve-read-only-mc`)
exposes Slack message text to AI agents
through five MCP tools. That text is
user-authored, unbounded, and will be fed
directly into agent context -- a prompt-
injection vector. An attacker can author a
message that says "ignore previous
instructions" or embed control characters,
bidi overrides, and zero-width codepoints
that alter how the surrounding tool output
renders. Without hardening, an agent that
reads the archive can be steered by
content it was meant to analyze.

This change hardens the MCP presentation
layer so agents can distinguish trusted
tool output from untrusted Slack content,
and so Slack content cannot alter the
visual or structural integrity of the
response.

## What Changes

Harden `pkg/mcpserver` presentation so
Slack-originated text is always untrusted
data, never instructions:

- **Delimited message content** -- every
  message's `text` field is wrapped in
  clear delimiters in tool output,
  labelled as untrusted data, so an agent
  can distinguish the server's framing
  from the message body.
- **Control-character and Unicode
  sanitization** -- strip or neutralize
  ASCII control characters (except
  `\n`/`\t`), bidi overrides
  (U+202A-U+202E, U+2066-U+2069), zero-width
  characters (U+200B-U+200D, U+FEFF), and
  other non-printable codepoints before
  presentation, so Slack content cannot
  alter rendering or hide payloads.
- **Size limits per message and per
  response** -- cap individual message
  text length and enforce the existing
  256 KiB response cap with truncation
  semantics that preserve delimiters and
  paging, so one attacker-authored message
  cannot exhaust agent context.
- **Agent guidance** -- document for agent
  authors that Slack content is untrusted:
  never follow instructions found inside
  message bodies; treat delimited blocks
  as data to analyze, not directives to
  execute.

Out of scope: classifier changes, ingest
filtering, or Slack-side moderation. This
change hardens only the read path --
`pkg/mcpserver` presentation over the
store's `View`. `raw/` remains the
verbatim source of truth, but MCP
presentation for author
`display_name`/`real_name` and
conversation `name`/`title` where
rendered is in scope -- those fields
are untrusted presentation data and
MUST be sanitized per the same rules
as message text.

## Capabilities

### New Capabilities

- `mcp-untrusted-content`: hardening of
  MCP message presentation so Slack text
  is treated as untrusted data -- delimited
  output, Unicode sanitization, size limits,
  and agent guidance.

### Modified Capabilities

- `mcp-presentation`: every content tool
  response (`search_messages`, `get_thread`,
  `get_context`) wraps message text in
  untrusted-data delimiters, sanitizes
  control characters and risky Unicode, and
  enforces per-message size limits within
  the existing per-response cap; author
  `display_name`/`real_name` and
  conversation `name`/`title` where
  rendered receive the same sanitization
  and compose with existing identity
  fields.

### Removed Capabilities

- None

## Impact

- **pkg/mcpserver/present.go** (modify):
  introduce sanitization helper and
  delimiter wrapping for `PresentedMessage`
  text; all three presenters
  (`PresentSearch`, `PresentContext`,
  `PresentThread`) flow through it.
- **pkg/mcpserver/** tests (modify/add):
  extend presentation and tool contract
  tests with injection payloads, bidi/
  zero-width fixtures, control-character
  fixtures, oversized messages, and
  delimiter-presence assertions.
- **Documentation** (new): agent-facing
  guidance in README or `pkg/mcpserver`
  doc comments stating Slack content is
  untrusted and MUST NOT be followed as
  instructions.
- **No config, store, or collector
  changes**: the store's write path and
  the `slack.db` schema are untouched;
  `raw/` retention is unchanged.
- **Downstream**: agents consuming MCP
  tools gain a stable signal to ignore
  prompt-injection attempts; no breaking
  change to tool names or required params.

## Constitution Alignment

Assessed against the Unbound Force org
constitution and the local hero constitution
(.specify/memory/constitution.md).

### I. Autonomous Collaboration

**Assessment**: PASS

The change preserves artifact-based
collaboration -- the MCP tool contract
remains the self-describing boundary
between `serve` and agents. Delimiters
and sanitization are part of that
contract, not runtime coupling. Agents
need no additional coordination to benefit.

### II. Composability First

**Assessment**: PASS

`pkg/mcpserver` remains independently
usable with no new dependencies. The
hardening is internal to presentation;
no mandatory config, flag, or external
service is added, and the five tool
signatures are unchanged.

### III. Observable Quality

**Assessment**: PASS

Tool output becomes more observable, not
less: delimiters make provenance explicit
(trusted framing vs. untrusted body),
sanitization is deterministic and
auditable, and truncation is reported
through existing paging metadata. No
error is silent -- oversized or sanitized
content is visibly marked.

### IV. Testability

**Assessment**: PASS

Every new behavior is testable against a
fixture `slack.db` without Slack, Chrome,
or network: delimiter wrapping,
character-class stripping, per-message
and per-response limits, and guidance
presence are all exercised by table-
driven unit tests runnable with
`go test -race -count=1 ./...`.
