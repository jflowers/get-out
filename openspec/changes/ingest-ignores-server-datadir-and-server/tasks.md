<!--
  [P] marks tasks eligible for parallel
  execution. Add [P] when a task:
  (a) touches different files from other [P]
  tasks in the same group, (b) has no
  dependency on prior tasks in the group,
  (c) can safely execute without ordering
  constraints. Do NOT add [P] when tasks
  modify the same file — parallel workers
  will cause merge conflicts. Tasks without
  [P] run sequentially first, then [P] tasks
  run in parallel.
-->

## 1. Align the default ingest bind port

- [x] 1.1 Change `pkg/config/types.go`
  `DefaultServerIngestBind` from
  `127.0.0.1:8080` to `127.0.0.1:8765` and
  update its doc comment; verify
  `ServerConfig.Validate` tests still cover
  off-loopback and port-range rejection with
  non-default values.

- [x] 1.2 Update `config/settings.json.example`
  `server.ingestBind` example from
  `127.0.0.1:8080` to `127.0.0.1:8765`; update
  any stale `8080` references in README or
  doc comments that name the default bind.

- [x] 1.3 Update tests that assert the old
  default `127.0.0.1:8080` (e.g.
  `pkg/config`, `internal/cli/selfservice`
  where `DefaultServerIngestBind` is
  expected) to expect `127.0.0.1:8765`.

## 2. Make `ingest` resolve through settings

- [x] 2.1 Wire `internal/cli/ingest.go` to
  load `settings.json` at startup via the
  same config-directory resolution
  (`resolveConfigDir` / `--config`) used by
  `build` and `serve`; the `ingest --archive-root`
  flag presence gates whether settings are
  consulted, checked via
  `cmd.Flags().Changed("archive-root")`; a
  missing file falls through, invalid JSON
  or failed `Validate` exits non-zero naming
  the path.

- [x] 2.2 Make `internal/cli/ingest.go` pass
  the loaded `Settings` (and the
  `--archive-root` flag when present) into
  `build.ResolvePaths` so the archive root
  and derived `raw/` / `slack.db` paths
  follow the unified chain: flag >
  `server.dataDir` > `GET_OUT_ARCHIVE_ROOT` >
  default; remove the divergence comment at
  the `ResolvePaths` call in
  `wireIngestBuildTrigger` and make both
  paths consistent.

- [x] 2.3 Make `internal/cli/ingest.go`
  `--addr` default to `server.ingestBind`
  when the flag was not explicitly passed
  (chain: flag > `server.ingestBind` >
  `ingest.DefaultAddr`), validated by the
  existing loopback/port rules; document the
  settings layer in the flag help.

## 3. Cross-command convergence coverage

- [x] 3.1 Add an integration test (in
  `pkg/build` or `internal/cli`) that
  creates a temp config directory with a
  minimal `settings.json` containing only
  `{"server": {"dataDir": "<tmp>/data"}}`
  with no flags or `GET_OUT_ARCHIVE_ROOT`,
  resolves archive/`raw`/`db` paths through
  `build.ResolvePaths` and the ingest startup
  path sharing the same `Settings`, and
  asserts all three commands agree on
  `<tmp>/data`, `<tmp>/data/raw`, and
  `<tmp>/data/slack.db` (cover tilde
  expansion consistently as a second case).

## 4. Documentation and verification

- [x] 4.1 Update `README.md` and
  `AGENTS.md` server-role examples and the
  `ingest` / `build` / `serve` flag tables to
  describe the unified resolution chain and
  the `server.dataDir` / `server.ingestBind`
  precedence.

- [x] 4.2 Run `go vet ./...` and
  `go test -race -count=1 ./...`; confirm no
  regressions and that the new cross-command
  test passes.

- [x] 4.3 Verify constitution alignment for
  PASS principles from the proposal: confirm
  no new cross-hero runtime coupling beyond
  path derivation, no relaxation of WORM /
  loopback / traversal guards, and that the
  unified chain preserves the `--archive-root`
  / `--raw-root` / `--db` / `--addr` flag
  overrides.

- [x] 4.4 Annotate
  `specs/006-ingest-append-only-receiver`
  FR-015 with a supersession pointer: its
  documented unconditional `--archive-root` /
  `--addr` defaults are superseded by this
  change's unified chains (FR-001 / FR-003);
  the path guards it defines are unchanged.

- [x] 4.5 Draft the changelog / release-notes
  entry promised by the proposal Impact and
  design Risks: (a) a fresh `server` section
  now moves where `ingest` writes — recovery
  via `--archive-root ~/.get-out`; (b)
  `DefaultServerIngestBind` moves 8080 → 8765
  — recovery via an explicit
  `server.ingestBind: 127.0.0.1:8080`.

- [x] 4.6 File the website documentation issue
  required by AGENTS.md's Website
  Documentation Gate (user-facing change):
  `gh issue create --repo
  unbound-force/website` covering the ingest
  settings chain (`server.dataDir` /
  `server.ingestBind` precedence) and the
  8080 → 8765 default-port move, before the
  implementing PR merges.

<!-- scaffolded by uf vdev -->
