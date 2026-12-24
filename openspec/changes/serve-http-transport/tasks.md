<!--
  [P] marks tasks eligible for parallel execution: they
  touch different files and do not depend on other tasks
  in the group. Tasks without [P] run first, in order.
-->

## 1. Constitution gate

- [x] 1.1 **Human decision:** approve, change or reject
  the amendment to principles IX and X proposed in
  design.md. No later task starts before this.
  Approved by Jay Flowers, 2026-12-24
- [x] 1.2 Apply the approved wording and update the
  constitution's version and amendment date

## 2. Client file (pkg/config, pkg/mcpserver)

- [ ] 2.1 Add `server.mcpClientsFile` to `ServerConfig`
  with the same traversal rule as `mcpAccessConfig`; test
  that it loads, validates and survives `init`'s merge
- [ ] 2.2 Add the client file loader, sharing the profile
  map's path, size and permission checks
  (mcp-http-FR-004)
- [ ] 2.3 Test the loader: valid file, bad name, bad hash,
  repeated hash, unknown profile, unknown key, empty list,
  0644 file, and that no error prints a hash or token

## 3. HTTP serving (pkg/mcpserver)

- [ ] 3.1 Add the `client` field to the audit line, null in
  stdio mode (mcp-profiles-FR-004)
- [ ] 3.2 Build one `Server` per client and serve them
  through the SDK's stateless handler at `/mcp`
  (mcp-http-FR-003, FR-006)
- [ ] 3.3 Add bearer authentication with constant-time
  comparison in front of the handler (mcp-http-FR-005)
- [ ] 3.4 Add the loopback check, body limit and timeouts
  (mcp-http-FR-002, FR-007)
- [ ] 3.5 Add `GET /healthz` with the version passed in
  from the CLI's build variables (mcp-http-FR-011)
- [ ] 3.6 Test two clients concurrently under `-race`, a
  token change within one connection, 401, 403 and 413
  responses, and that no output contains a token or hash

## 4. Restart and reopen (pkg/mcpserver)

- [ ] 4.1 Add the systemd socket listener using only the
  standard library (mcp-http-FR-008)
- [ ] 4.2 Add HTTP shutdown: finish accepted requests, then
  cancel at 10 seconds; a second signal skips the wait
  (mcp-http-FR-009)
- [ ] 4.3 Reopen a replaced database and close the old one
  after its last request (mcp-http-FR-010)
- [ ] 4.4 Test a restart on a shared socket with calls in
  flight and calls made between the two processes, and
  that a stuck call does not block exit
- [ ] 4.5 Test reopening under `-race`: a real
  `build.Full` during queries, an unusable replacement
  file, and that old handles are closed

## 5. CLI and documentation

- [ ] 5.1 Add `--http` to `serve`, reject it with
  `--profile` or `--allowlist`, and test both modes
  (mcp-http-FR-001)
- [ ] 5.2 Add a `doctor` check that validates the client
  file when it is configured
- [ ] 5.3 [P] README: HTTP mode, making and revoking a
  token, systemd socket and service examples, the proxy's
  `Host` and connection-reuse settings, and client config
  for opencode (with `"oauth": false`) and Claude Code.
  Replace any statement that `serve` has no listener
- [ ] 5.4 [P] Update `man/get-out.1`
- [ ] 5.5 [P] Add `config/mcp-clients.json.example` and the
  new key in `config/settings.json.example`
- [ ] 5.6 [P] Update AGENTS.md, and the constitution's two
  descriptions of the MCP server as stdio-only (Technology
  Stack and Project Structure)

## 6. Verification

- [ ] 6.1 Run the CI checks locally, as the CI Parity Gate
  in AGENTS.md requires
- [ ] 6.2 With opencode and Claude Code connected through
  the proxy from another machine, restart `serve` while
  idle and during a tool call. Both MUST keep working
  without restarting or reconnecting. Record client
  versions and the longest pause
- [ ] 6.3 Confirm stdio mode is unchanged: the existing
  tests pass, with only the audit line's new field updated
- [ ] 6.4 Verify constitution alignment against the amended
  principles IX and X, and VI and XI
