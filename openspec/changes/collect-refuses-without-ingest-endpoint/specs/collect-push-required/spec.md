<!--
  Requirement-numbering allocation (convention pack MP-014):
  capability `collect-push-required`: FR-001 through FR-010 in this
  change; FR-011 and above reserved.
  FR-001 Refuse Without Ingest Endpoint; FR-002 Refusal Before Side
  Effects; FR-003 No Local Raw Tree In Production; FR-004 Test-Only
  Emitter Seam; FR-005 Refuse Without Classifier; FR-006 Classifier
  Refusal Before Side Effects; FR-007 Pushing Emitter Fails Closed;
  FR-008 Init Enables The Classifier; FR-009 Doctor Fails Without
  Classifier; FR-010 Doctor Fails Without Ingest Endpoint.
-->

## ADDED Requirements

### Requirement: Refuse Without Ingest Endpoint

**ID: collect-push-required-FR-001**

`get-out collect` MUST refuse to run when
`collector.ingestEndpoint` is not configured in
`<configDir>/settings.json` — the file absent, the
`collector` section absent, or the section present with
an empty `ingestEndpoint`. The refusal MUST exit 3
(`ExitConfigScope`) and its error MUST name the
settings path, the `collector.ingestEndpoint` field,
and the remedy `get-out init --role collector`.

#### Scenario: v1 settings.json with no collector section
- **GIVEN** a `settings.json` with no `collector` section
- **WHEN** `get-out collect` runs
- **THEN** it exits 3 and the error names the settings
  path, `collector.ingestEndpoint`, and
  `get-out init --role collector`

#### Scenario: collector section with an empty endpoint
- **GIVEN** a `collector` section with
  `"ingestEndpoint": ""`
- **WHEN** `get-out collect` runs
- **THEN** it exits 3 with the same error

### Requirement: Refusal Before Side Effects

**ID: collect-push-required-FR-002**

The refusal MUST happen before Slack credential
extraction, tunnel setup, emitter construction, and any
read or write of `collector-state.json`. A refused run
MUST leave the config directory without a
`collector-state.json` it did not already have and
without a `raw/` directory.

#### Scenario: nothing is consumed
- **GIVEN** an unconfigured endpoint and a fake Slack
  client holding messages
- **WHEN** `get-out collect` runs
- **THEN** the Slack client is never wired, no
  `collector-state.json` and no `raw/` exist afterwards

### Requirement: No Local Raw Tree In Production

**ID: collect-push-required-FR-003**

The production binary MUST contain no `RecordEmitter`
that writes records to the collector's local disk. The
raw-tree emitter MUST live only in `_test.go` files.
This supersedes the retention clause of
specs/007 FR-019.

#### Scenario: emitter is not compiled into the binary
- **WHEN** `go build ./...` runs
- **THEN** no non-test file in `internal/cli` defines
  or references `rawTreeEmitter`

### Requirement: Test-Only Emitter Seam

**ID: collect-push-required-FR-004**

`collectRun` MAY accept an injected emitter only
through a seam that is nil in production and set only
from `_test.go` files. When the seam is nil the push
configuration MUST be required per FR-001.

#### Scenario: tests inject a local emitter
- **GIVEN** a test that sets the emitter seam
- **WHEN** it calls `collectRun` with no `collector`
  section
- **THEN** the run uses the injected emitter, and
  resetting the seam restores the FR-001 refusal

### Requirement: Refuse Without Classifier

**ID: collect-push-required-FR-005**

`get-out collect` MUST refuse to run when the redaction
pipeline is not configured — `settings.json` has no
`ollama` section, or its `ollama.enabled` is not `true` —
and MUST NOT push any record that Granite Guardian has not
classified. The refusal MUST exit 3 (`ExitConfigScope`)
and its error MUST name the settings path and the remedy
(`"ollama": {"enabled": true}`, then `get-out doctor`).
This supersedes specs/006 FR-011's nil-Redactor
pass-through on the CLI push path; `pkg/collector`'s own
nil-Redactor seam is unchanged (collect never sets it).

#### Scenario: ingest configured, ollama absent
- **GIVEN** a valid `collector.ingestEndpoint` and no
  `ollama` section
- **WHEN** `get-out collect` runs
- **THEN** it exits 3 naming `ollama.enabled` and the
  settings path, and the ingest receiver receives nothing

#### Scenario: ollama present but disabled
- **GIVEN** `"ollama": {"enabled": false}`
- **WHEN** `get-out collect` runs
- **THEN** it exits 3 with the same error

### Requirement: Classifier Refusal Before Side Effects

**ID: collect-push-required-FR-006**

The FR-005 refusal MUST happen before Slack credential
extraction, tunnel setup, and any read or write of
`collector-state.json`. A redaction factory that returns
neither a redactor nor an error MUST be treated as
unconfigured, not as pass-through.

#### Scenario: nothing is consumed
- **GIVEN** a valid endpoint and no `ollama` section
- **WHEN** `get-out collect` runs
- **THEN** the Slack client is never wired, no tunnel is
  opened, and no `collector-state.json` exists afterwards

### Requirement: Pushing Emitter Fails Closed

**ID: collect-push-required-FR-007**

The pushing emitter MUST refuse to POST when it holds no
redactor, returning an error classified as a classifier
failure (exit 6), so no code path can push an
unclassified record even if the CLI check is bypassed.

#### Scenario: emitter built without a redactor
- **GIVEN** a pushing emitter constructed with a nil
  redactor
- **WHEN** it emits a record
- **THEN** it returns a classifier-failure error and makes
  no POST

### Requirement: Init Enables The Classifier

**ID: collect-push-required-FR-008**

`get-out init --role collector` MUST leave `settings.json`
with `ollama.enabled` set to `true`. When the `ollama`
section is absent, init MUST write one with `enabled:
true` and the default `endpoint` and `model`. When it is
present but disabled, init MUST set `enabled` to `true`
and keep the configured `endpoint` and `model`. When it is
already enabled, init MUST leave it byte-equal. Init MUST
print the resulting `ollama.*` values. `init --role
server` MUST NOT touch the `ollama` section.

#### Scenario: v1 settings without an ollama section
- **GIVEN** a `settings.json` with no `ollama` section
- **WHEN** `get-out init --role collector` runs
- **THEN** the written file has `ollama.enabled: true`,
  `endpoint` `http://localhost:11434`, and `model`
  `granite3-guardian:8b`

#### Scenario: disabled section keeps its endpoint
- **GIVEN** `"ollama": {"enabled": false, "endpoint": "http://gpu:11434"}`
- **WHEN** `get-out init --role collector` runs
- **THEN** the written file has `enabled: true` and
  `endpoint` `http://gpu:11434`

### Requirement: Doctor Fails Without Classifier

**ID: collect-push-required-FR-009**

On a host with a `collector` section, `doctor` MUST
report a failure (exit 1) when the `ollama` section is
absent or not enabled, naming why `collect` will refuse
and the remedy `get-out init --role collector`. This
supersedes specs/007-v2-cli-roles FR-010 for the
collector suite; the reachability and model checks still
run only when enabled.

#### Scenario: collector with ollama disabled
- **GIVEN** a `collector` section and
  `"ollama": {"enabled": false}`
- **WHEN** `get-out doctor` runs
- **THEN** it reports an Ollama failure, does not probe
  Ollama, and exits 1

### Requirement: Doctor Fails Without Ingest Endpoint

**ID: collect-push-required-FR-010**

On a host with a `collector` section and an empty
`collector.ingestEndpoint`, `doctor`'s ingest check MUST
be a failure rather than a warning, because `collect`
refuses to run (FR-001).

#### Scenario: collector section without an endpoint
- **GIVEN** `"collector": {}`
- **WHEN** `get-out doctor` runs
- **THEN** the ingest row is a failure and doctor exits 1
