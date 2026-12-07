## Why

`get-out ingest` does not read the `server` section of
`settings.json`, while `build` and `serve` do. With
default flags the three server-role commands on lap1
point at different places: `ingest` appends to
`~/.get-out/raw/` (`--archive-root` defaults to
`config.DefaultConfigDir()`), `build` reads
`~/.get-out/data/raw/` and writes
`~/.get-out/data/slack.db` (`server.dataDir` wins over
`GET_OUT_ARCHIVE_ROOT` over `~/.get-out` via
`build.ResolvePaths`), and `serve` reads the database at
`server.dataDir`. With a default `server` section
(`dataDir: ~/.get-out/data`) the archive tree is empty
where `build` and `serve` look, and `serve` opens an
empty database. `ingest --build` is internally
consistent (it passes its own `--archive-root` to
`build.ResolvePaths`), but a standalone `build` or
`serve` diverges.

Separately, `server.ingestBind` is validated but never
bound, and its default port (8080) disagrees with
`ingest.DefaultAddr` (8765) and the collector's derived
default (8765). The lap1 units in jflowers/dotfiles#136
work around the divergence by passing explicit matching
paths; this change removes the need for those overrides.

## What Changes

Make `ingest` resolve its archive root and listen address
through the same settings chain as `build` and `serve`:

- `get-out ingest --archive-root` defaults through the
  same chain as `build`: flag > `server.dataDir` >
  `GET_OUT_ARCHIVE_ROOT` > `~/.get-out` (via
  `build.ResolvePaths` / `build.PathOptions` so the
  derivation stays in one place).
- `get-out ingest --addr` defaults to
  `server.ingestBind` when present, otherwise the same
  built-in default the collector uses. The two defaults
  (`DefaultServerIngestBind` and `ingest.DefaultAddr`)
  agree on port 8765.
- A cross-command integration test runs `ingest`, `build`,
  and `serve` against a single `settings.json` containing
  only a `server` section and asserts they touch the same
  `raw/` and `slack.db`.

No new capabilities, no removed capabilities — the server
role's existing commands become consistent.

## Capabilities

### New Capabilities

(none)

### Modified Capabilities

- `ingest`: archive-root and listen-address resolution
  read `server.dataDir` / `server.ingestBind` from
  `settings.json` with the unified chain described above;
  `DefaultServerIngestBind` aligns to `127.0.0.1:8765`.

### Removed Capabilities

(none)

## Impact

- `pkg/config/types.go`: `DefaultServerIngestBind`
  changes from `127.0.0.1:8080` to `127.0.0.1:8765`.
- `internal/cli/ingest.go` (and `pkg/ingest` flag
  defaults as needed): ingest flag defaults derive
  from settings/env/default chain instead of hard-coded
  built-ins; `wireIngestBuildTrigger` no longer needs
  a separate divergence comment.
- `pkg/build/paths.go` and tests: unchanged contract,
  but now the documented owner of the single resolution
  chain every server-role command uses.
- New integration coverage: settings-only test asserting
  `ingest` / `build` / `serve` converge on the same
  paths.
- No config file migration; existing `settings.json`
  files with explicit `server.dataDir` / `ingestBind`
  keep working. Hosts that relied on the old `ingest`
  default `~/.get-out` with no `server` section keep the
  same behavior (the default layer is still `~/.get-out`).
- Operator-visible change: a fresh `server` section
  without matching explicit flags now changes where
  `ingest` writes; noted in the changelog/release notes.
- `specs/006-ingest-append-only-receiver` FR-015: its
  documented unconditional flag defaults
  (`--archive-root` `~/.get-out`, `--addr`
  `127.0.0.1:8765`) are superseded by this change's
  unified chains; the guards it defines (absolute,
  symlink-clean, loopback, writable) are restated
  unchanged by FR-001/FR-003. FR-015 receives a
  supersession annotation when this change lands.

## Constitution Alignment

Assessed against the Unbound Force org constitution
and the get-out hero constitution.

### I. Autonomous Collaboration

**Assessment**: PASS

This change does not alter the collaboration surface
between heroes. `ingest`, `build`, and `serve` still
communicate through the same artifacts — the `raw/` WORM
tree and `slack.db` — not through runtime coupling. The
fix makes them agree on where those artifacts live,
which reduces operator coordination burden rather than
adding a new cross-process contract.

### II. Composability First

**Assessment**: PASS

Each server-role command remains independently usable.
No new mandatory dependency is introduced; ingest still
runs with no `server` section, and `build`/`serve` still
run with explicit flags overriding settings. The change
only tightens the precedence chain so that settings,
when present, apply uniformly.

### III. Observable Quality

**Assessment**: PASS

Path resolution remains deterministic and loggable via
existing startup lines and validation errors. The new
integration test adds machine-assertable provenance that
the three commands converge on the same paths under one
settings file. No new machine-parseable output format is
required; existing `ingest --build` startup logging
already names the resolved `raw` root and `db` path.

### IV. Testability

**Assessment**: PASS

Resolution stays dependency-injected through
`build.PathOptions` (`Settings`, `Getenv`, `HomeDir`)
and the config loader, so each layer is testable without
touching the real filesystem or environment. The
cross-command integration assertion exercises the full
chain through the same seams the existing `paths_test.go`
and `ingest` package tests already use.

### V. Collector Extraction

**Assessment**: N/A

Collector extraction (`pkg/collector`, Chrome CDP) is not
touched.

### VI. Go-First Architecture

**Assessment**: PASS

Changes remain in Go with no new external dependencies;
single-binary deployment is unaffected.

### VII. Stealth & Reliability

**Assessment**: N/A

No change to browser automation, rate limiting, or
collection resilience.

### VIII. Browser-Session API Extraction

**Assessment**: N/A

Not affected.

### IX. Concurrency & Resilience

**Assessment**: PASS

No change to locking, WAL, ack-gating, or retry policy.

### X. Security First

**Assessment**: PASS

Traversl and loopback validation already applied to
`server.dataDir` / `server.ingestBind` continue to
govern the unified chain; `ingest --addr` still rejects
off-loopback binds, and `build.ResolvePaths` still
canonicalizes and enforces the archive-root boundary.
No credentials are introduced to the server role.

### XI. WORM Raw JSONL as Source of Truth

**Assessment**: PASS

Reinforces this principle: by making `ingest` and `build`
agree on the archive root, raw records are no longer
silently written to a tree `build` does not read. The
WORM guarantees (sole writer, append-only, 0600/0700)
are not relaxed.

### XII. Redaction-Before-Push

**Assessment**: N/A

Not affected; redaction and ingest-side classifier proof
are out of scope.

### XIII. Read-Only Agent Access

**Assessment**: N/A

Not affected; `serve`'s read-only discipline is not
relaxed.

### XIV. Two-Layer Access Control

**Assessment**: N/A

Not affected.

<!-- scaffolded by uf vdev -->
