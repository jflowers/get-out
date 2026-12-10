<!-- scaffolded by uf vdev -->

## 1. Refusal

- [x] 1.1 `loadPushConfig` returns an error naming the
  settings path, `collector.ingestEndpoint`, and
  `get-out init --role collector` when the `collector`
  section is absent or its endpoint is empty; drop the
  `hasPush` return (FR-001).
- [x] 1.2 `collectRun` maps the error to exit 3 before
  wiring Slack, the tunnel, or the collector (FR-002).

## 2. Remove the fallback

- [x] 2.1 Delete the `else` raw-tree branch from
  `collectRun`; move `rawTreeEmitter`,
  `newRawTreeEmitter`, and `rejectSymlinkComponents` to
  `internal/cli/rawtree_emitter_test.go` (FR-003).
- [x] 2.2 Add the `collectEmitterOverride` test seam,
  reset by `resetCollectFlags` (FR-004).

## 3. Tests

- [x] 3.1 Tests that ran `collectRun` without a
  `collector` section inject the raw-tree emitter.
- [x] 3.2 `loadPushConfig` derivation table: the
  absent-section row expects the refusal.
- [x] 3.3 New tests: absent section and empty endpoint
  both exit 3 with the remedy, never wire Slack, and
  leave no state file and no `raw/` (FR-001, FR-002).

## 4. Classifier required

- [x] 4.1 `newSettingsRedactor` returns
  `errRedactionUnconfigured` when the `ollama` section is
  absent or not enabled (FR-005).
- [x] 4.2 `collectRun` resolves the redactor right after
  `loadPushConfig`, before wiring Slack or the tunnel,
  and refuses `(nil, nil)` with exit 3 naming the
  settings path and remedy (FR-005, FR-006).
- [x] 4.3 `pushingEmitter.Emit` returns a
  classifier-failure error when its redactor is nil
  (FR-007).
- [x] 4.4 Tests that pushed with a nil factory inject a
  clean fake classifier; the unredacted-pass-through test
  becomes a refusal test; `newSettingsRedactor` table
  expects the error for absent/disabled rows.

## 5. Init and doctor agree with collect

- [x] 5.1 `mergeSettings` (collector role) enables
  `ollama` — new section with defaults when absent,
  `enabled: true` with endpoint/model kept when disabled,
  untouched when enabled; `printProvisionedSettings`
  echoes the `ollama.*` values (FR-008).
- [x] 5.2 Doctor collector suite fails when `ollama` is
  absent or disabled, with the init remedy (FR-009).
- [x] 5.3 Doctor ingest check fails on an empty
  `collector.ingestEndpoint` (FR-010).
- [x] 5.4 Init and doctor tests updated.

## 6. Docs

- [x] 4.1 README: drop the "tests / pre-v2" fallback
  sentences; exit code 3 row names the remedy.
- [x] 4.2 AGENTS.md Recent Changes entry.

## 7. Verify

- [x] 5.1 `go build -v ./...`, `go vet ./...`,
  `go test -race -v -count=1 -coverprofile=coverage.out ./...`.
