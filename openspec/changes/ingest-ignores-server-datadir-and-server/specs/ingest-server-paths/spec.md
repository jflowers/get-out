<!--
  Requirement-numbering allocation
  (convention pack MP-014):
  Allocated to this change
  (capability `ingest-server-paths`):
  FR-001 through FR-005.
  Reserved for future changes of this
  capability: FR-006 and above.
  Sibling capabilities: none in this
  change; `server` settings live in
  pkg/config (config-cleanup-v2) and
  `build` paths live in
  pkg/build/paths.go
  (get-out-build-rebuild-slack-db-from-raw
  FR-006).
  Requirement-id map: FR-001 Unified
  Archive-Root Chain; FR-002 Ingest
  Reads Server Settings; FR-003 Unified
  Ingest Bind Chain; FR-004 Aligned
  Default Port; FR-005 Cross-Command
  Convergence.
-->

## ADDED Requirements

### Requirement: Unified Archive-Root Chain

**ID: ingest-server-paths-FR-001**

Every server-role command (`ingest`, `build`, and
`serve`) MUST resolve its archive root through the
same precedence chain: explicit flag >
`server.dataDir` from `settings.json` >
`GET_OUT_ARCHIVE_ROOT` environment variable >
built-in default (`~/.get-out` via
`config.DefaultConfigDir()`). `build.ResolvePaths`
and `build.PathOptions` MUST be the single code
owner of this chain; the `ingest` command MUST
delegate to it from its CLI wrapper
(`internal/cli/ingest.go`) rather than
duplicating derivation — `pkg/ingest` MUST NOT
import `pkg/build` (ingest is the WORM sole
writer, build the derived cache; the
dependency must not invert). Delegation
MUST also inherit the resolver's security
invariants unchanged — canonicalization,
`..`-traversal rejection, symlink-component
rejection, and absolute-path enforcement — so a
`server.dataDir` value rejected by one
server-role command's resolution MUST be
rejected by all three.

#### Scenario: Ingest archive root from
server.dataDir

- **GIVEN** a `settings.json` with only a `server`
  section `{"server": {"dataDir": "/tmp/data"}}`
  and no flags or `GET_OUT_ARCHIVE_ROOT`
- **WHEN** `ingest` resolves its archive root
- **THEN** the resolved archive root MUST be
  `/tmp/data` and derived paths (`raw/`,
  `slack.db`) MUST be under it

#### Scenario: Flag overrides server.dataDir

- **GIVEN** `settings.json` has
  `server.dataDir: /tmp/from-settings` and the
  operator passes `--archive-root /tmp/flag`
- **WHEN** `ingest` resolves its archive root
- **THEN** the resolved root MUST be `/tmp/flag`,
  not the settings value

#### Scenario: Environment between settings and
default

- **GIVEN** `settings.json` has no `server`
  section and `GET_OUT_ARCHIVE_ROOT=/tmp/env`
  is set with no flags
- **WHEN** any server-role command resolves its
  archive root
- **THEN** the resolved root MUST be `/tmp/env`

#### Scenario: Default when nothing configured

- **GIVEN** no `server` section, no
  `GET_OUT_ARCHIVE_ROOT`, and no flags
- **WHEN** any server-role command resolves its
  archive root
- **THEN** the resolved root MUST be the built-in
  default (`~/.get-out`)

#### Scenario: Guard parity across commands

- **GIVEN** `settings.json` with a
  `server.dataDir` that fails the archive-root
  guards (contains `..`, a symlinked component,
  or is not absolute after `~` expansion)
- **WHEN** `ingest`, `build`, or `serve` resolves
  its archive root
- **THEN** each MUST reject the value with the
  same guard error — no server-role command may
  accept an archive root another rejects

### Requirement: Ingest Reads Server Settings

**ID: ingest-server-paths-FR-002**

`get-out ingest` MUST load `settings.json` at
startup and use its `server` section to supply
defaults for `--archive-root` and `--addr` when
those flags are not explicitly passed. A flag
counts as explicitly passed only when it was
provided on the command line (Cobra `Changed`
semantics); `--archive-root ""` is an explicit
pass of an empty value and MUST be rejected by
the existing absolute-path guard rather than
treated as absent, so the settings and
environment layers are not consulted. The settings
file MUST be located via the same config-directory
resolution every other server-role command uses
(`--config` flag > `~/.get-out`). A missing
settings file MUST fall
through to the next layer in the chain rather than
failing startup. A settings file that exists but
cannot be read (for example `EACCES`, `EPERM`, or
a directory in place of the file) MUST fail
startup non-zero naming the settings path and the
underlying OS error, and a file that exists but
contains invalid JSON or a failing validation MUST
fail startup non-zero naming the path and the
cause. Settings warnings (unknown keys) MUST
not block startup. After resolution, `ingest`
MUST verify at startup that the resolved archive
root can be created and written, exiting
non-zero with the resolved path and the
underlying OS error when it cannot — before
listening for any pushes. Startup errors and
warnings MUST name the settings path and the
failing rule but MUST NOT include raw file
content or field values — `settings.json` on
dual-role hosts can carry collector credentials,
so no error path, log line, or unknown-key
warning may echo file content (unknown-key
warnings name the key, never its value).

#### Scenario: Ingest loads server section

- **GIVEN** `settings.json` at `~/.get-out/`
  with `{"server": {"dataDir": "/tmp/srv"}}`
- **WHEN** `get-out ingest` starts with no
  `--archive-root` flag
- **THEN** it MUST load the file, read
  `server.dataDir`, and serve with archive root
  `/tmp/srv`

#### Scenario: Missing settings file is not
fatal

- **GIVEN** no `settings.json` exists and no
  `--archive-root` was passed
- **WHEN** `get-out ingest` starts
- **THEN** it MUST fall through to the environment
  / default layers and start normally

#### Scenario: Invalid settings JSON fails
startup

- **GIVEN** `settings.json` exists with malformed
  JSON
- **WHEN** `get-out ingest` starts
- **THEN** it MUST exit non-zero with an error
  naming the settings path and the parse failure

#### Scenario: Unreadable settings file fails
startup

- **GIVEN** `settings.json` exists but cannot be
  read (mode `0000`)
- **WHEN** `get-out ingest` starts
- **THEN** it MUST exit non-zero with an error
  naming the settings path and the read failure
  rather than silently falling through to the
  environment / default layers

#### Scenario: Non-writable archive root fails
startup

- **GIVEN** a resolved archive root whose parent
  directory is not writable (read-only mount or
  restrictive permissions)
- **WHEN** `get-out ingest` starts
- **THEN** it MUST exit non-zero with an error
  naming the resolved archive-root path and the
  underlying OS error, before listening for any
  pushes

#### Scenario: Errors never echo settings content

- **GIVEN** `settings.json` exists with invalid
  JSON containing a secret-looking token
- **WHEN** `get-out ingest` starts and fails
- **THEN** the error output MUST name the
  settings path and the parse failure WITHOUT
  including any raw file content or field values

#### Scenario: Empty flag value is explicit

- **GIVEN** the operator starts `get-out ingest`
  with `--archive-root ""`
- **WHEN** startup resolves the archive root
- **THEN** the empty value MUST be treated as an
  explicit pass and rejected by the
  absolute-path guard — the `server.dataDir` /
  `GET_OUT_ARCHIVE_ROOT` layers MUST NOT be
  consulted

### Requirement: Unified Ingest Bind Chain

**ID: ingest-server-paths-FR-003**

`get-out ingest --addr` MUST resolve through the
chain: explicit `--addr` flag >
`server.ingestBind` from `settings.json` > built-in
default (`ingest.DefaultAddr`). The resolved address
MUST still satisfy the existing loopback and port
validation (host MUST be `127.0.0.1`, `localhost`,
or `[::1]`; port MUST be 1-65535). An invalid
`server.ingestBind` in `settings.json` MUST fail
startup at the config-validation layer before any
bind is attempted. A bind failure at listen time
MUST exit non-zero naming the resolved address
and the underlying OS error.

#### Scenario: Ingest bind from
server.ingestBind

- **GIVEN** `settings.json` with
  `{"server": {"ingestBind": "127.0.0.1:9876"}}`
  and no `--addr` flag
- **WHEN** `get-out ingest` starts
- **THEN** it MUST listen on `127.0.0.1:9876`

#### Scenario: Flag overrides
server.ingestBind

- **GIVEN** `settings.json` has
  `server.ingestBind: 127.0.0.1:9876` and the
  operator passes `--addr 127.0.0.1:5555`
- **WHEN** `get-out ingest` starts
- **THEN** it MUST listen on `127.0.0.1:5555`

#### Scenario: Invalid server.ingestBind
fails startup

- **GIVEN** `settings.json` with
  `{"server": {"ingestBind": "0.0.0.0:8765"}}`
- **WHEN** `get-out ingest` starts
- **THEN** startup MUST fail with a validation
  error naming `server.ingestBind`

### Requirement: Aligned Default Port

**ID: ingest-server-paths-FR-004**

`config.DefaultServerIngestBind` and
`ingest.DefaultAddr` MUST both be
`127.0.0.1:8765`, matching the port the collector
derives from `collector.ingestEndpoint` when no
explicit port is configured. The previous value
`127.0.0.1:8080` for `DefaultServerIngestBind` is
superseded; no migration is required because the
field is fully overridden by any explicit
`server.ingestBind` in an existing settings file,
and hosts with no `server` section now converge on
the same default the collector already uses.

#### Scenario: Default bind port is 8765

- **GIVEN** no `server` section, no
  `GET_OUT_ARCHIVE_ROOT`, and no flags
- **WHEN** `DefaultServerIngestBind` and
  `ingest.DefaultAddr` are read
- **THEN** each MUST equal `127.0.0.1:8765`

#### Scenario: Collector and server defaults
align

- **GIVEN** a fresh install with default settings
  on both collector and server hosts
- **WHEN** the collector derives its target port
  and the server starts `ingest` with no overrides
- **THEN** both MUST target/listen on port 8765
  without additional configuration

### Requirement: Cross-Command Convergence

**ID: ingest-server-paths-FR-005**

A single `settings.json` containing only
`{"server": {"dataDir": "<dir>"}}` MUST cause
`ingest`, `build`, and `serve` to converge on the
same `raw/` tree and `slack.db` without any
explicit flags. This MUST be covered by an
integration test that creates a temporary config
directory with that minimal settings file, resolves
paths through each command's normal path (or
directly through `build.ResolvePaths` and the
ingest options constructor sharing the same
`Settings`), and asserts the derived `raw/` and
`slack.db` paths are identical across all three.

#### Scenario: Three commands agree on paths

- **GIVEN** a temp directory `<tmp>` with
  `settings.json = {"server": {"dataDir":
  "<tmp>/data"}}` and no flags or environment
  overrides
- **WHEN** `ingest`'s archive root, `build`'s
  raw/db paths, and `serve`'s database path are
  each resolved through their normal settings-
  aware constructors
- **THEN** all three MUST resolve to
  `<tmp>/data` as archive root,
  `<tmp>/data/raw` as raw root, and
  `<tmp>/data/slack.db` as the database path

#### Scenario: Tilde in server.dataDir
expands consistently

- **GIVEN** `settings.json` with
  `{"server": {"dataDir": "~/my-data"}}`
- **WHEN** each server-role command resolves
  paths
- **THEN** all three MUST expand `~` identically
  and agree on the resulting paths

## MODIFIED Requirements

(none)

## REMOVED Requirements

(none)

<!-- scaffolded by uf vdev -->
