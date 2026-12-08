<!--
  Requirement-numbering allocation (convention pack MP-014):
  capability `guardian-classification`: FR-001 through FR-007 in this
  change; FR-008 and above reserved.
  FR-001 Default Model; FR-002 Native Prompt Format; FR-003 Gate Then
  Categories; FR-004 Long-Message Splitting; FR-005 Answer Parsing;
  FR-006 Fail-Closed Transport; FR-007 Per-Message Budget.
-->

## ADDED Requirements

### Requirement: Default Model

**ID: guardian-classification-FR-001**

The default classifier model MUST be `granite3-guardian:8b`
(`config.DefaultOllamaModel` and `pkg/redact`'s default model
identifier, kept equal by value).

#### Scenario: no model configured
- **WHEN** `settings.json` has no `ollama.model`
- **THEN** collect classifies with `granite3-guardian:8b` and stamps it
  into each record's `redaction.classifier`

### Requirement: Native Prompt Format

**ID: guardian-classification-FR-002**

The classifier MUST send each question to Ollama's `/api/generate` in
raw mode (no chat template), with temperature 0, a context window of
8,192 tokens, and a prompt in Granite Guardian's user-message
risk-assessment format: the safety-agent preamble, the message between
`<start_of_turn>` and `<end_of_turn>` as `User Message:`, one risk
definition between `<start_of_risk_definition>` and
`<end_of_risk_definition>`, and the closing question requiring `Yes`
or `No`.

#### Scenario: one message, one question
- **WHEN** a message is classified
- **THEN** each request carries exactly one message and one risk
  definition, and no request asks for JSON output

### Requirement: Gate Then Categories

**ID: guardian-classification-FR-003**

Each message (or piece, FR-004) MUST first be asked a gate question
with a combined workplace-sensitivity definition. When every answer is
`No`, the message is not sensitive with categories `[none]`, and no
category question is sent. When any answer is `Yes`, each flagged piece
MUST be asked one question per category (`hr`, `financial`, `legal`,
`health`, `termination`); the message is sensitive with the categories
answered `Yes` in that fixed order, de-duplicated across pieces, or
`[none]` when none was.

#### Scenario: technical chatter
- **WHEN** the message is "The deploy failed because the disk on lap1
  is full"
- **THEN** one request is sent and the result is not sensitive

#### Scenario: layoff
- **WHEN** the gate answers `Yes` and the `hr` and `termination`
  questions answer `Yes`
- **THEN** the result is sensitive with categories
  `[hr, termination]`

### Requirement: Long-Message Splitting

**ID: guardian-classification-FR-004**

A message longer than the piece budget MUST be split into pieces no
longer than the budget, preferring the last whitespace before the
limit and never splitting a UTF-8 sequence; every piece is classified,
so text past the first piece is never left unread.

#### Scenario: sensitive sentence at the end
- **WHEN** a message's only sensitive sentence is in its last piece
- **THEN** the message is sensitive

### Requirement: Answer Parsing

**ID: guardian-classification-FR-005**

An answer whose trimmed text starts with `yes` or `no`
(case-insensitive) is that answer. Any other answer MUST be asked once
more; a second unparseable answer MUST be treated as `Yes` (err on
caution).

#### Scenario: garbage twice
- **WHEN** the gate question answers `maybe` twice
- **THEN** the message is treated as flagged and its categories are
  asked

### Requirement: Fail-Closed Transport

**ID: guardian-classification-FR-006**

A transport error, non-200 status, timeout or context cancellation
MUST be returned to the caller as an error, never converted into a
verdict, so collect aborts the push (constitution VIII).

#### Scenario: Ollama down
- **WHEN** Ollama refuses the connection
- **THEN** `Classify` returns an error and no result

### Requirement: Per-Message Budget

**ID: guardian-classification-FR-007**

The redactor's default classification timeout MUST be 10 minutes, so
the largest message the redactor admits (64 KiB) can finish on
collector hardware.

#### Scenario: default redactor
- **WHEN** `redact.NewRedactor` is built without `WithClassifyTimeout`
- **THEN** its classify timeout is 10 minutes
