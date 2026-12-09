<!--
  Requirement-numbering allocation (convention pack MP-014):
  capability `collect-push-required`: FR-001 through FR-004 in this
  change; FR-005 and above reserved.
  FR-001 Refuse Without Ingest Endpoint; FR-002 Refusal Before Side
  Effects; FR-003 No Local Raw Tree In Production; FR-004 Test-Only
  Emitter Seam.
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
