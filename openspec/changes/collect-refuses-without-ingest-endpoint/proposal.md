## Why

`get-out collect` falls back to `newRawTreeEmitter`
(`internal/cli/collect.go`, the `else` branch after
`loadPushConfig`) whenever `settings.json` has no
`collector` section. That path appends **unredacted**
Slack text to `<configDir>/raw/` with no Granite
Guardian classification, and it advances
`collector-state.json` as if the records had been
delivered. A later, correctly configured run then skips
those messages, so they never reach lap1 at all.

This is not hypothetical. On work-macbook the dotfiles
installed the collect LaunchAgent (every 15 minutes)
before `get-out init --role collector` ran, and the
host's v1 `settings.json` has no `collector` section.
The first scheduled run would have taken exactly this
path; the job was unloaded by hand to prevent it.

The fallback contradicts two documents that already
govern this command:

- Constitution VIII (Redaction-Before-Push): every
  message MUST be classified by Granite Guardian before
  any record leaves the collector, and redaction is
  never skipped. The raw-tree fallback classifies
  nothing and still consumes the checkpoint.
- `specs/007-get-out-collect-collect-redact-and-push`
  FR-017: "An unconfigured `ingestEndpoint` MUST fail
  fast with a config error naming the field before any
  Slack or tunnel work." The implementation only did
  this when a `collector` section existed with an empty
  endpoint; an absent section silently selected the
  fallback. FR-019 also says the raw-tree emitter is
  exercised only below the CLI layer, which the
  production fallback branch violated.

A second pass-through had the same shape. When
`collector.ingestEndpoint` was configured but the
`ollama` section was absent or disabled,
`newSettingsRedactor` returned a nil redactor and the
pushing emitter POSTed records **unclassified**, stamped
`classifier: "unconfigured"`. Constitution VIII says
redaction is never skipped, so this change closes that
path too.

## What Changes

- `collect` refuses to run when
  `collector.ingestEndpoint` is not configured — the
  `collector` section absent, or present with an empty
  endpoint. It exits 3 (`ExitConfigScope`) before any
  Slack, tunnel, emitter, or checkpoint work, with an
  error naming the settings path and the remedy
  `get-out init --role collector`.
- `collect` also refuses (exit 3, before any Slack,
  tunnel, or checkpoint work) when the `ollama` section is
  absent or not enabled, naming the settings path and the
  remedy. `newSettingsRedactor` returns an error instead
  of a nil redactor, and `collectRun` resolves the
  redactor before wiring Slack. A factory returning
  `(nil, nil)` is refused the same way.
- The pushing emitter fails closed on a nil redactor
  (classifier-failure error, exit 6, no POST).
- `init --role collector` enables the `ollama` section
  (writing defaults when it is absent); `doctor` fails on
  a collector with the classifier off or no ingest
  endpoint, instead of passing or warning.
- The raw-tree emitter (`rawTreeEmitter`,
  `newRawTreeEmitter`, `rejectSymlinkComponents`) moves
  out of the production binary into a `_test.go` file.
  No production code path can write a local `raw/` tree
  on the collector.
- `collectRun` gains a test-only emitter seam
  (`collectEmitterOverride`, a package variable in the
  CS-007 deviation style, reset by `resetCollectFlags`).
  It is nil in production; only `_test.go` files set it.
  Tests that relied on the fallback inject the raw-tree
  emitter through it.
- `loadPushConfig` drops its `hasPush` return: success
  now always means a usable push configuration.
- README and AGENTS.md stop describing the fallback.

## Capabilities

### New Capabilities

- `collect-push-required`: `collect` requires a
  configured ingest endpoint and has no local-write
  path.

### Modified Capabilities

- `collect` (specs/007): FR-017's fail-fast rule now
  covers an absent `collector` section; FR-019's
  retained test seam is enforced by build tags of the
  `_test.go` suffix rather than by convention.

### Removed Capabilities

- The pre-v2 local raw-tree collection path.
- specs/006 FR-011's unredacted pass-through on the push
  path (the `classifier: "unconfigured"` provenance is no
  longer produced by `collect`).

## Impact

- `internal/cli/collect.go`: refusal in
  `loadPushConfig`; fallback branch and raw-tree emitter
  removed; test seam added.
- `internal/cli/*_test.go`: tests that ran `collectRun`
  without a `collector` section inject the raw-tree
  emitter; new tests pin the refusal for both the
  absent-section and empty-endpoint cases, and that no
  state file or `raw/` tree appears.
- Operator-visible: a collector without
  `"ollama": {"enabled": true}` now exits 3 instead of
  pushing unclassified records. `get-out init --role
  collector` now enables the `ollama` section, and
  `doctor` fails (exit 1) on a collector whose classifier
  is off or whose ingest endpoint is empty, so init,
  doctor, and collect agree on what a ready collector is.
- Operator-visible: a host with a v1 `settings.json`
  that runs `collect` now exits 3 with a remedy instead
  of writing unredacted local files. launchd keeps
  retrying every interval and keeps failing safely until
  `get-out init --role collector` runs.
- No config migration, no new dependencies.

## Constitution Alignment

### I. Autonomous Collaboration

**Assessment**: PASS — the collector and server still
meet only at `POST /ingest`.

### II. Composability First

**Assessment**: PASS — `collect` was never meaningful
without a server; the refusal states the dependency
instead of hiding it.

### III. Observable Quality

**Assessment**: PASS — the stable exit code 3 and an
error naming the path and remedy make the failure
visible to launchd logs and operators.

### IV. Testability

**Assessment**: PASS — tests keep a deterministic local
emitter through an explicit seam instead of a
production branch.

### V. Collector Extraction / VI. Go-First / VII. Stealth & Reliability

**Assessment**: N/A — not affected.

### VIII. Redaction-Before-Push

**Assessment**: PASS — this is the purpose of the
change. The only remaining emitter on the CLI path is
the pushing emitter, which classifies through Granite
Guardian before each POST.

### IX. Concurrency & Resilience

**Assessment**: PASS — the refusal happens before the
checkpoint is touched, so no messages are consumed by a
run that delivered nothing.

### X. Security First

**Assessment**: PASS — removes a path that wrote
unredacted Slack content to local disk.

### XI. WORM Raw JSONL as Source of Truth

**Assessment**: PASS — lap1's ingest stays the sole
writer of `raw/`.

### XII–XIV

**Assessment**: N/A — not affected.
