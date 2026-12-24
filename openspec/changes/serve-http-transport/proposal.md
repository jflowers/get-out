## Why

`get-out serve` speaks MCP over stdio only, so an agent
must run on the machine that holds `slack.db`. That was
the plan for lap1, but lap1 will no longer run agents:
every agent that wants the archive is on another machine
on the LAN.

Stdio also makes upgrades and rebuilds awkward. Each
client owns its own `serve` process, so nothing can
restart it without breaking that client, and each process
keeps reading the `slack.db` it opened at startup even
after a full rebuild has replaced the file (#136).

One shared server on lap1 fixes both, provided restarting
it does not disturb the agents connected to it.

## What Changes

- **HTTP mode.** `get-out serve --http <addr>` serves MCP
  over Streamable HTTP at `/mcp`. Stdio stays the default
  and does not change.
- **Stateless.** The server keeps no session between
  requests, so a restart loses nothing a client needs.
- **A token per client.** Every MCP request needs a bearer
  token. The token decides the client's name and its
  profile. The server stores only token hashes.
- **Loopback only.** `serve` listens on loopback and does
  not do TLS. A reverse proxy on the same host terminates
  HTTPS for the LAN.
- **Restarts without refused connections.**
  `--http systemd` takes its listening socket from
  systemd, which keeps it open while `serve` restarts.
  Requests already accepted finish first.
- **Rebuilt databases are picked up.** HTTP mode notices
  that `slack.db` was replaced and reopens it, with no
  restart.
- **Health.** `GET /healthz` reports the running version,
  so a rollout can prove the new binary is serving.
- **Audit.** Audit lines gain a `client` field.

### Constitution amendment

Principle IX said `serve` "speaks MCP over stdio with no
network listener", and principle X bound each agent
session to one allowlist through `--profile`. Both ruled
this change out. Jay Flowers approved the amendment in
design.md on 2026-12-24, and this change carries it as
constitution version 2.2.0.

### Out of scope

- The deployment itself: reverse proxy, certificate,
  firewall, systemd units and agent config live in
  jflowers/dotfiles. design.md states what `get-out`
  needs from them.
- TLS inside `get-out`, OAuth, and access from outside
  the LAN.
- Reopening a replaced database in stdio mode. #136 stays
  open for that.
- New tools, or changes to what the existing tools return.

## Capabilities

### New Capabilities

- `mcp-http`: Streamable HTTP serving, covering the
  listener, statelessness, client authentication, request
  limits, restart behavior, database reopening and health.

### Modified Capabilities

- `mcp-server`: FR-004 allows HTTP beside stdio; FR-005's
  shutdown and snapshot rules are scoped to stdio; FR-009
  allows one process to hold several isolated profiles in
  HTTP mode.
- `mcp-profiles`: FR-003 fixes the profile per client in
  HTTP mode; FR-004 adds `client` to the audit line.

### Removed Capabilities

- None.

## Impact

- `pkg/mcpserver`: an HTTP entry point, the client file
  loader, authentication, and database reopening. Tool
  handlers, `View` and presentation are reused unchanged.
- `internal/cli/serve.go`: the `--http` flag. `doctor`
  gains a check of the client file.
- `pkg/config`: one optional `server` key,
  `mcpClientsFile`. An older `get-out` ignores it with an
  unknown-key warning, so a rollback still starts.
- `go.mod`: no new dependency. The MCP SDK already in use
  has the HTTP handler and bearer-token middleware, and
  socket activation needs only the standard library.
- README, man page, AGENTS.md and `config/` examples.
- Collector, ingest, build, record schema and database
  schema: no change.
- New exposure: the archive becomes reachable from the
  LAN through the proxy. A leaked token exposes its
  profile's conversations until it is revoked.

## Constitution Alignment

Assessed against the org principles, then the project
principles this change touches.

### I. Autonomous Collaboration

**Assessment**: PASS — agents and the archive meet at a
standard protocol, with no shared process or files.

### II. Composability First

**Assessment**: PASS — HTTP is opt-in. Stdio works as
before, without a proxy or systemd, and no dependency is
added.

### III. Observable Quality

**Assessment**: PASS — audit lines stay machine-readable
and now name the client; `/healthz` reports the version.

### IV. Testability

**Assessment**: PASS — listener, client file, clock and
database path are injectable, so restarts, authentication
and reopening are tested in-process on temporary files.

### Project VI. Security First

**Assessment**: PASS — only SHA-256 hashes of client
tokens are stored, in an owner-only file. No Slack
credential is involved, and mcp-server-FR-002 still holds.

### Project IX. Read-Only Agent Access

**Assessment**: PASS under version 2.2.0 — reads stay
read-only and allowlist-gated, the listener is loopback
only, and every MCP request is authenticated.

### Project X. Two-Layer Access Control

**Assessment**: PASS under version 2.2.0 — both layers
remain. Each client's token maps to exactly one profile,
fixed for the process life.

### Project XI. Documentation Maintenance

**Assessment**: PASS — the tasks cover README, man page,
AGENTS.md and the config examples.
