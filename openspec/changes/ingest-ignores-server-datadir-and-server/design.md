## Context

`get-out ingest` currently resolves its two
server-role inputs — archive root and listen
address — from flags and hard-coded defaults
that bypass the `server` section of
`settings.json`. Every other server-role
command (`build`, `serve`) delegates through
`build.ResolvePaths` / `build.PathOptions`,
which implements the chain flag >
`server.dataDir` > `GET_OUT_ARCHIVE_ROOT` >
default (`~/.get-out`). Because `ingest`
defaults `--archive-root` to
`config.DefaultConfigDir()` (`~/.get-out`) and
`--addr` to `ingest.DefaultAddr`
(`127.0.0.1:8765`) without consulting settings
or the environment, a default `server` section
(`dataDir: ~/.get-out/data`) causes the three
commands to diverge:

- `ingest` writes `~/.get-out/raw/`
- `build` reads `~/.get-out/data/raw/`
- `serve` opens `~/.get-out/data/slack.db`

`ingest --build` is internally consistent only
because `wireIngestBuildTrigger` forwards the
flag value to `build.ResolvePaths`, but the
comment at that call site already notes the
independent derivation as a risk. A standalone
`build` or `serve` is not consistent with the
receiver.

A second inconsistency is the default listen
port: `config.DefaultServerIngestBind` is
`127.0.0.1:8080`, validated by
`ServerConfig.Validate` but never bound, while
`ingest.DefaultAddr` and the collector's
derived default are `127.0.0.1:8765`. Nothing
binds to `server.ingestBind` today, so the
settings value is dead and its default
disagrees with reality.

The lap1 units in jflowers/dotfiles#136 work
around both divergences by passing explicit
`--archive-root`/`--raw-root`/`--db`/`--addr`
on every command; the goal is to remove that
necessity. This change is the first slice of
epic #18; other slices remain separate and
MUST NOT be pulled into scope.

## Goals / Non-Goals

### Goals

- One documented resolution chain for the
  archive root across `ingest`, `build`, and
  `serve`: flag > `server.dataDir` >
  `GET_OUT_ARCHIVE_ROOT` > `~/.get-out`,
  owned by `build.ResolvePaths`.
- `ingest --addr` resolves flag >
  `server.ingestBind` > `127.0.0.1:8765`,
  and the two defaults (`DefaultServerIngestBind`
  and `ingest.DefaultAddr`) agree on 8765.
- A deterministic integration assertion
  that a single `settings.json` with only a
  `server` section makes all three commands
  touch the same `raw/` and `slack.db`.
- No operator-visible breakage for hosts
  that already pass explicit flags or that
  run with no `server` section.

### Non-Goals

- Changing the collector's behavior
  (`collector.ingestEndpoint` / `SSHTarget`).
- Introducing new config keys or CLI flags;
  only wiring existing keys to existing flags.
- Migrating `server.dataDir` on disk or
  rewriting past records.
- Other epic #18 pieces (additional server
  capabilities, access-control changes,
  systemd units) — they remain separate runs.
- Editing epic #18's body to record
  progress; gh-hud owns the progress comment
  and a body edit MUST stay between its HTML
  comment markers if one is needed at all.

## Decisions

### Decision 1: `build.ResolvePaths` owns the
archive-root chain

`pkg/build/paths.go` already implements the
full chain with injection seams (`Settings`,
`Getenv`, `HomeDir`) and the canonicalization
/ containment guard. The CLI layer
(`internal/cli/ingest.go`), which already
bridges `pkg/ingest` and `pkg/build`, will
call it rather than re-deriving the root;
`pkg/ingest` itself MUST NOT import
`pkg/build` (ingest is the WORM sole writer,
build the derived cache — the dependency must
not invert). This reuses the tested traversal
guard, keeps tilde expansion in one place, and
makes the `ingest --build` trigger path
honest — the trigger already calls
`ResolvePaths`; the receiver's own startup
will call it too.

Alternative considered: add a parallel
`pkg/ingest` resolver. Rejected — second
owner means second place to get the guard
wrong.

Alignment: Composability First — shared path
logic does not create a mandatory dependency
between heroes; `build`'s resolver is a
library helper, not a runtime coupling.

### Decision 2: Settings load in
`internal/cli/ingest.go` startup path

`ingest` will load `settings.json` at startup
in the same way `build` and `serve` do:
`resolveConfigDir(configDir)` →
`settings.json` → `config.LoadSettings`. A
missing file falls through; a file that exists
but cannot be read, contains invalid JSON, or
fails a validation check (bad
`server.ingestBind`) fails startup with a
wrapped error naming the path. Unknown keys
produce warnings but do
not block startup, matching `doctor`'s
stale-key contract (CC-FR-003).

`newIngestCmd` will gain the standard
`--config` / config-dir plumbing if it does
not already have it, so an operator can
point ingest at a non-default config tree
exactly as they can for every other command.

Alternative considered: load settings lazily
on first request. Rejected — validation
should fail fast at startup, and the debounced
trigger needs paths at wire time anyway.

Alignment: Observable Quality — startup errors
name the failing file and rule, matching the
existing `build`/`serve` error discipline.

### Decision 3: `DefaultServerIngestBind`
becomes `127.0.0.1:8765`

The only sane default is the port the
collector already targets and `ingest` already
listens on when unconstrained. Changing
`DefaultServerIngestBind` from 8080 to 8765
is not a breaking migration: any explicit
`server.ingestBind` in an existing file
overrides the default, and any host with no
`server` section already gets 8765 through
the default layer. Existing tests that assert
on `127.0.0.1:8080` as the default will be
updated to 8765 and will continue to cover
the validation rules (off-loopback rejection,
port range) with non-default values.

Alternative considered: keep 8080 and make
`ingest` prefer it. Rejected — it would break
the collector/server handshake on fresh hosts.

### Decision 4: `--addr` flag reads
`server.ingestBind` as its settings layer

The bind chain is simpler than the archive
chain (no environment layer): flag >
`server.ingestBind` > `ingest.DefaultAddr`.
This mirrors the archive chain's layering
principle without inventing an environment
variable for the bind. The flag name stays
`--addr` to avoid churn; its help text will
note the settings layer.

### Decision 5: Cross-command assertion via
shared `Settings` in tests

The convergence test will live where it can
exercise all three constructors without
import cycles — most naturally in
`pkg/build` or `internal/cli` — by loading
a synthetic `Settings{Server: &ServerConfig{
DataDir: ...}}` and calling the same
resolution paths the CLI uses. It asserts
`ArchiveRoot`, `RawRoot`, and `DB` equal
across `ingest`'s startup path and
`build`/`serve`'s `ResolvePaths`-derived
paths. A live-HTTP variant is not needed;
the wire behavior is already covered by
`pkg/ingest`'s own tests.

## Risks / Trade-offs

- **Risk: hosts that relied on the old
  `ingest` default `~/.get-out` with a
  `server` section present will now write to
  `server.dataDir`.** Mitigated: every host
  in the fleet already passes explicit flags
  in its units (dotfiles#136); the changelog
  will call out the new precedence so an
  operator can add `--archive-root ~/.get-out`
  if they intentionally want the old split.
  No silent data loss — old `raw/` files
  remain, and `build` can still target either
  root with `--raw-root`.

- **Risk: port 8080 users.** A small
  population may have configured their
  collector to target 8080 to match the old
  `DefaultServerIngestBind`. Mitigated: an
  explicit `server.ingestBind: 127.0.0.1:8080`
  in settings keeps port 8080; only the
  absent-section default moves. Documented in
  release notes.

- **Risk: settings-load ordering vs.
  `--archive-root` flag.** The flag MUST be
  parsed before settings are consulted so
  that Cobra's explicit-set detection (was
  `--archive-root` passed?) is authoritative.
  Implementation will check flag presence via
  `cmd.Flags().Changed("archive-root")`
  rather than empty-string semantics, to
  distinguish `--archive-root ""` from absent.

- **Risk: test flakiness from real
  `~/.get-out` on CI.** Mitigated: tests use
  injected `Settings`/`Getenv`/`HomeDir`
  and temp directories, never the operator's
  home.

<!-- scaffolded by uf vdev -->
