## Context

`pkg/mcpserver.New` opens `slack.db` read-only, resolves
one profile and returns a `Server` holding one `View`.
`Serve` connects that `Server` to stdio. Tool handlers
know nothing about the transport.

The intended deployment, with only `serve` in this repo:

```
agents ──HTTPS + token──▶ reverse proxy on lap1
                                │ loopback
                                ▼
                        serve --http systemd ──▶ slack.db
                                                    ▲
                        ingest --build, nightly build
```

Constitution alignment is assessed in the proposal. Two
principles needed an amendment; see below.

## Goals / Non-Goals

### Goals

- Agents on other machines can query the archive.
- Updating `get-out` does not require restarting opencode
  or Claude Code on any agent machine.
- Each client sees only its own profile's conversations.
- Queries follow the current database after a rebuild.

### Non-Goals

- Changing stdio mode.
- TLS, OAuth, per-user identity or internet exposure.
- Zero failures: a query that outlives the drain window
  still fails, and its caller must retry.

## Decisions

### 1. Streamable HTTP, stateless

Use the SDK's `NewStreamableHTTPHandler` with
`Stateless: true` and `JSONResponse: true`.

A stateful server gives each client a session ID held in
memory. A restart would forget them, and recovery would
depend on each client noticing and starting again. The
tools are independent read-only queries, so sessions
would buy nothing.

The cost is that the server cannot push messages, such as
"the tool list changed". Clients cache the tool list when
they connect, so tool changes must stay compatible with
running sessions: add tools or optional arguments freely,
but treat a rename or removal as a breaking change.

### 2. Loopback listener behind a proxy

`serve` accepts only a loopback address, as `ingest`
does. The proxy owns TLS and the LAN-facing port. This
keeps certificates out of `get-out`, and a mistake in its
flags cannot expose the archive in plain text.

Two proxy settings matter:

- **Rewrite `Host` to the upstream address.** The SDK
  answers 403 when a request arrives on loopback with a
  non-loopback `Host`. That guards against DNS rebinding,
  so it stays on.
- **Do not reuse upstream connections.** A request sent on
  an idle connection just as `serve` closes it would fail,
  and proxies do not generally retry a POST. On loopback a
  fresh connection costs almost nothing.

### 3. A client file with hashed tokens

`server.mcpClientsFile` names a JSON file:

```json
{
  "clients": {
    "workstation": {
      "tokenSha256": "<64 lowercase hex characters>",
      "profile": "agents"
    }
  }
}
```

One entry per agent machine lets a machine be revoked
alone and shows up in the audit log. Profiles stay in the
existing profile map, so several clients can share one.

Plain SHA-256 is enough because tokens are random 256-bit
values, not passwords. The docs generate one with
`openssl rand -hex 32`. The server cannot tell from a hash
whether a token was strong, so this is a documented rule.

The settings key avoids the word "token" on purpose:
`serve` rejects unknown settings keys that look like
credentials, so an older binary would refuse to start
after a rollback.

The file is read at startup. Adding or revoking a client
means a restart, which decision 5 makes cheap.

Alternatives: tokens in `mcp-profiles.json` would break
its strict one-key-per-profile format. Client certificates
are stronger, but harder to set up in each MCP client.

### 4. One `Server` per client

At startup, HTTP mode builds one existing `Server` per
client, each with its own profile, `View` and audit name.
The handler picks one using the authenticated token.

This keeps the property that matters: a `Server` never
changes profile. No tool handler has to choose an
allowlist per request, so there is no new code path where
the wrong one could be used. The cost is one read-only
database handle per client, for a handful of clients.

### 5. Restart through a systemd socket

With `--http systemd`, `serve` uses the socket systemd
passes in (`LISTEN_PID`, `LISTEN_FDS`). The socket belongs
to the socket unit, so it stays open while the service
restarts and new connections wait in its queue.

On SIGTERM, HTTP mode differs from stdio in one way. Stdio
refuses new tool calls at once. HTTP stops accepting
connections but completes every request it has already
accepted, for up to 10 seconds, because refusing them
would turn each restart into tool errors.

`--http 127.0.0.1:8766` binds directly, for development
and for hosts without systemd. Restarts there refuse
connections briefly.

### 6. Reopen a replaced database

A full rebuild renames a new file over `slack.db`. A
long-running server must notice, or it serves the old
data indefinitely.

Restarting `serve` after the nightly build is not enough.
`ingest --build` also falls back to a full rebuild, for
example when its state file is missing or the embeddings
configuration changed, and nothing would trigger a restart
then.

Before dispatching a request, the server compares the
path's device and inode with those recorded just before
the current database was opened. If they differ, it opens
the new file, builds a new set of client `Server`s and
switches to it. Requests already running keep the old set,
which closes when the last one finishes.

If the new file cannot be opened, the server keeps the old
set, logs a warning and tries again later, at most once a
second. Incremental builds write in place and are already
visible.

### 7. Health reports the version

`GET /healthz` needs no token, like `ingest`'s. It returns
`{"status":"ok","version":"..."}`, or 503 when the
database cannot be read. It is not under `/mcp`, so the
proxy need not publish it.

It proves the process is up, not that tools work. The
rollout check should also make one authenticated
`tools/list` call.

### Constitution amendment

Approved by Jay Flowers on 2026-12-24 and applied as
version 2.2.0.

**Principle IX**, replacing "and speaks MCP over stdio
with no network listener":

> and speaks MCP over stdio, or over HTTP on a loopback
> listener that authenticates every MCP request. It MUST
> NOT bind a non-loopback address; remote access goes
> through a TLS-terminating proxy on the archive host.

**Principle X, Layer 2**, replacing its first two
sentences up to "process life":

> Each agent session is bound to one allowlist: in stdio
> mode via `mcp-profiles.json` and `--profile` (or the
> `--allowlist` override), and in HTTP mode by the
> client's bearer token, which maps to exactly one
> profile. The mapping is immutable for the process life

Under **Audit**, add `client` to the listed fields.

## Risks / Trade-offs

- **The archive becomes reachable from the LAN.** Tokens,
  TLS at the proxy, a LAN-only firewall rule and
  per-client revocation limit this. A stolen token still
  works until it is revoked.
- **One process serves everyone.** A crash or a bad
  release affects all agents at once. systemd restarts it,
  and the rollout's health check should catch a release
  that does not start.
- **A server that keeps failing to start** can make
  systemd stop the socket too, so clients get refused
  connections rather than waiting.
- **Clients may time out while queued.** A normal restart
  should be far shorter than client timeouts, but this is
  an assumption until task 6.2 tests it.
- **Semantic search may exceed the drain window.** Its
  embedding call may take up to 30 seconds; the drain
  allows 10. Such a call fails and can be retried.
- **opencode starts an OAuth flow on a 401** unless
  `oauth` is `false`, so a bad token would look like a
  login problem. The documented config sets it.

## Rollout

1. Ship `get-out` with HTTP mode. Nothing changes until it
   is enabled.
2. In dotfiles, add the client file, socket and service
   units, proxy and firewall rule on lap1.
3. Add the remote MCP entry on one agent machine and run
   the restart test (task 6.2) against it.
4. Add the other machines and remove lap1's stdio entry.

To roll back, remove the remote entries and stop the
units. No data changes.
