<!--
  Requirement-numbering allocation (convention pack MP-014):
  Allocated to this change (capability `mcp-server`):
  FR-007 through FR-010.
  Reserved for future changes of this capability: FR-011
  and above.
  Sibling capabilities: `mcp-profiles` requirements live
  in specs/mcp-profiles/spec.md; `mcp-tools` requirements
  live in specs/mcp-tools/spec.md; inherited FR-001
  through FR-006 from
  openspec/changes/pkg-mcpserver-get-out-serve-read-only-mc
  (Read-Only Open, No Write Tools, Allowlist-Gated View,
  Stdio Transport, Lifecycle, Opencode MCP Config).
  Requirement-id map additions: FR-007 Profile-Aware
  Allowlist Resolution; FR-008 Startup Validation of
  Profile Map; FR-009 Single-Process Profile Isolation;
  FR-010 Credential Rejection Unchanged.
  Archive order: the MODIFIED FR-003 below targets
  the mcp-server spec that
  pkg-mcpserver-get-out-serve-read-only-mc creates
  when it archives — that change MUST archive first.
-->

## ADDED Requirements

### Requirement: Profile-Aware Allowlist Resolution

**ID: mcp-server-FR-007**

The server MUST resolve its `View` allowlist
through the five-step `mcp-profiles` FR-002
precedence chain: ` --allowlist` flag;
` --profile` selection; legacy flat file;
neither flag nor file (empty fail-closed);
new-shape file without ` --profile` (empty
fail-closed with warning). `Server.New` MUST
accept the profile name from `Options.Profile`,
MUST call the profile-aware loader, and MUST
construct the `View` with the resolved list.
An empty resolved list MUST be valid and MUST
cause every content tool to return zero rows
without error (fail-closed, store-access
FR-002). The resolved database path contract
from mcp-server-FR-001 (canonicalize with
`filepath.Clean`/`Join`, reject `..`
segments, resolve symlinks, require a regular
file, enforce the `DataDir` boundary when
derived, exempt ` --db`) MUST still hold
before any `store.OpenReadOnly` call.

#### Scenario: Profile allowlist reaches the View

- **GIVEN** ` --profile herdr` resolving to
  `[C06A]`
- **WHEN** `Server.New` succeeds
- **THEN** every later `Search` through that
  `View` MUST be restricted to `C06A`

#### Scenario: Empty resolved allowlist is
fail-closed

- **GIVEN** ` --profile empty` whose list is
  `[]`
- **WHEN** any content tool is called
- **THEN** it MUST succeed with zero results

### Requirement: Startup Validation of Profile
Map

**ID: mcp-server-FR-008**

Before opening the database, the server MUST
validate the access-config file named by
`ServerConfig.MCPAccessConfig` (after `~`
expansion and `filepath.Clean` / traversal
checks that mcp-server-FR-001 already
requires). A required file that is missing,
unreadable, not valid UTF-8, or not valid
JSON MUST fail startup naming the path. A
well-formed file that carries both
`conversations` and `profiles`, an unknown
field, or a malformed profile name or
conversation ID MUST fail naming the path,
field, and index per mcp-profiles-FR-001. An
unknown ` --profile` MUST fail naming the
name and the available profiles. The server
MUST NOT fall back to a different profile or
to an empty allowlist when validation fails.

#### Scenario: Unknown profile fails naming
alternatives

- **GIVEN** a profile map with `herdr` only
- **WHEN** `get-out serve --profile missing`
  starts
- **THEN** it MUST exit non-zero naming
  `missing` and listing `herdr`

#### Scenario: Malformed conversation ID in
profile fails at startup

- **GIVEN** a profile `herdr` whose
  `conversations` contains `"../raw"`
- **WHEN** `get-out serve --profile herdr`
  starts
- **THEN** startup MUST fail naming the path,
  profile `herdr`, and entry index

### Requirement: Single-Process Profile
Isolation

**ID: mcp-server-FR-009**

A server process MUST be single-profile: it
holds exactly one `store.View` for one
profile's allowlist (or the ` --allowlist`
override) for its entire lifetime. The
`Server` type MUST carry the selected profile
name so the audit logger and error messages
can name it, and the type MUST NOT expose a
method to change the allowlist after
construction. Two server processes for two
profiles MAY run concurrently against the
same `slack.db` file (the store's read-only
open permits concurrent readers), each with
its own `View`.

#### Scenario: Two profiles run concurrently

- **GIVEN** a `slack.db` and a profile map
  with `herdr: [C06A]` and
  `researcher: [C06B]`
- **WHEN** two `get-out serve` processes are
  started, one ` --profile herdr` and one
  ` --profile researcher`
- **THEN** each MUST see only its own
  conversations

### Requirement: Credential Rejection Unchanged

**ID: mcp-server-FR-010**

The mcp-server-FR-002 credential rejection
MUST still hold: the server MUST NOT read,
require, or accept Slack credentials through
any config key, flag, or environment
variable, and a credential-bearing unknown
settings key MUST be a validation error
naming the key. This requirement is restated
in this delta so Divisor review of this
change explicitly re-checks it — no weaken
and no new credential surface is introduced.

#### Scenario: Credential key still rejected

- **GIVEN** a `settings.json` containing an
  unknown key `slackBotToken`
- **WHEN** `get-out serve` validates config
- **THEN** validation MUST fail naming that
  key

## MODIFIED Requirements

### Requirement: Allowlist-Gated View

**ID: mcp-server-FR-003**

The server MUST hold its read state only as a
`store.View` constructed with an explicit
allowlist of conversation IDs. It MUST NOT hold a
writable `*store.Store` handle for queries, and it
MUST NOT expose any query path that bypasses the
view. An empty allowlist MUST be valid and MUST
cause every content tool to return zero rows
without error (fail-closed). Allowlist entries
MUST be validated against `^[A-Z0-9]+$` at
startup, and a malformed entry MUST fail startup
with an error naming the entry and the file, flag,
or profile it came from. The allowlist is resolved
through the five-step `mcp-profiles` FR-002
precedence chain wired by mcp-server-FR-007
(` --allowlist` flag over ` --profile` selection
over the legacy flat access-config file over
empty fail-closed, with the new-shape-file-
without-profile warning). A configured
access-config file that is missing, unreadable,
unparseable, or carries an invalid entry MUST
fail startup naming the path; an absent file
setting and absent flag together mean an empty
allowlist (valid, fail-closed).

#### Scenario: New-shape file without
` --profile` is fail-closed through the View

- **GIVEN** an access-config file in the new
  profile shape `{"profiles": {"herdr":
  {"conversations": ["C06A"]}}}` and a server
  started with no ` --profile` and no
  ` --allowlist`
- **WHEN** any content tool queries through
  the server's `View`
- **THEN** the resolved allowlist is empty
  (valid, fail-closed), every content tool
  succeeds with zero rows, and a warning is
  emitted on stderr naming the file

**Previously**: The baseline #30 contract
resolved the allowlist from exactly two sources —
the access-config file named by
`ServerConfig.MCPAccessConfig` (a UTF-8 JSON
object whose `conversations` array carried the
IDs) or the `--allowlist` flag (comma-separated
IDs; the flag took precedence over the file) —
with an absent file setting and absent flag
together meaning an empty allowlist. This change
inserts profile selection between the flag and
the legacy flat file (the legacy file drops from
precedence 2 to precedence 3), adds unknown-
profile as a startup failure mode, and adds the
new-shape-file-without-`--profile` case (empty
fail-closed with warning).

## REMOVED Requirements

No removals in this change.
