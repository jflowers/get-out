## Why

`get-out collect` cannot classify anything with the model it is
configured for, so v2.0.0 would redact the whole archive.

- **The default model does not exist.** `DefaultOllamaModel` (and
  `pkg/redact`'s `defaultModel`) is `granite-guardian:8b`; the Ollama
  library has no such model (registry 404). The Granite Guardian 3 model
  is `granite3-guardian:8b`. `ollama pull granite-guardian:8b` fails
  with `pull model manifest: file does not exist` (found bootstrapping
  work-macbook, jflowers/dotfiles#208).
- **The classifier's protocol does not fit Granite Guardian.**
  `ollama.Guardian` sends a numbered batch of messages with a
  free-form instruction prompt and asks for a JSON array of
  `{index, sensitive, category, confidence, reasoning}`. Granite
  Guardian is a judge model: its chat template wraps the input in a
  fixed risk-assessment frame, and it answers only `Yes` or `No`.
  Against `granite3-guardian:8b` on work-macbook, a batch of six
  messages (from "Lunch at noon?" to a salary disclosure) failed to
  parse twice and fell back to "all sensitive"; a direct call returned
  `{ "Yes":{} }`.
- **Ollama's template only knows IBM's preset risks** (harm, violence,
  profanity, …); any other system prompt falls back to "harmful by
  common-sense", so the workplace-sensitivity categories cannot be
  passed through `/api/chat` either.
- **Transport failures do not fail closed.** `Guardian.Classify`
  converts a `Generate` error into the all-sensitive fallback with a nil
  error, so an unreachable Ollama pushes fully redacted records instead
  of aborting the push as constitution VIII requires.

The constitution (VIII) requires Granite Guardian, so the fix is to
call it the way it was trained, not to switch models.

## What Changes

- **Default model** `granite3-guardian:8b` in `pkg/config` and
  `pkg/redact` (and the README, the example settings, doc comments).
- **Native Granite Guardian protocol.** `ollama.Guardian` classifies
  one message at a time through `/api/generate` in raw mode, with a
  prompt in Granite Guardian's own risk-assessment format carrying a
  custom risk definition, and reads a `Yes`/`No` answer:
  1. a gate question with one combined definition of workplace
     sensitivity (individual HR matters, specific people's
     compensation, legal matters, individual health, terminations,
     non-public financials; general policy, announcements, technical
     work and small talk excluded);
  2. only for a `Yes`, one question per category (`hr`, `financial`,
     `legal`, `health`, `termination`); the record carries every
     category answered `Yes`, or `none` when the gate said `Yes` and no
     category did.
- **Long messages are split**, at whitespace, into pieces that fit the
  model's 8,192-token context with the frame; a message is sensitive
  when any piece is, and carries the union of the pieces' categories.
- **Fail-closed on transport errors**: an Ollama error, timeout or
  cancellation is returned to the caller (collect exits with the
  classifier-failure code and does not push). Only an answer that is
  neither `Yes` nor `No` is retried once and then treated as `Yes`
  (err on caution).
- **Per-message budget**: `pkg/redact`'s default classify timeout goes
  from 30 s to 10 min. Collect redacts one record per batch; a typical
  message takes about 3 s on an M1, a flagged one about 10 s, and the
  largest (64 KiB, 8 pieces) up to about 5 min.
- `ollama.SensitivityResult` carries `Categories []string` instead of
  `Category`; `Confidence` and `Reasoning` are removed (Granite
  Guardian produces neither). The batch JSON prompt, its parser and
  the code-fence stripping are removed.

## Capabilities

### New Capabilities

- `guardian-classification`: how a message is classified with Granite
  Guardian (prompt format, gate and category questions, splitting,
  answer parsing, failure handling).

### Modified Capabilities

- `message-redaction` (classify-and-redact-sensitive-messages-b): the
  default model identifier is `granite3-guardian:8b`; the default
  classify timeout is 10 minutes; a classifier result may carry more
  than one category.

### Removed Capabilities

- The batch JSON classification prompt (specs/005-sensitivity-filter
  research Decision 2) and its confidence/reasoning fields.

## Impact

- `pkg/ollama`: `client.go` (raw generate), `guardian.go` (rewritten),
  tests.
- `pkg/redact`: `guardian.go` (categories pass-through), `redact.go`
  (timeout, default model), tests.
- `pkg/config/types.go`, `README.md`, `config/settings.json.example`.
- Throughput: about 3 s per message on an M1 13" (16 GB) with the 8b
  model, so a backfill of ~80K messages takes days, not hours;
  steady-state collection every 15 minutes is unaffected. The fleet
  runbook (jflowers/dotfiles `docs/fleet.md`) is updated to match.
- Records already classified carry `granite-guardian:8b` in
  `redaction.classifier`; none exist in production (collection has not
  run). The ingest guard checks only that the identifier is non-empty.

## Constitution Alignment

### I. Collector Extraction (Chrome CDP) — N/A
Not touched.

### II. Go-First Architecture — PASS
Stdlib `net/http` against the Ollama REST API; no new dependencies.

### III. Stealth & Reliability — N/A
Not touched.

### IV. Browser-Session API Extraction — N/A
Not touched.

### V. Concurrency & Resilience — PASS
Per-message classification is sequential within a batch; the
redactor's timeout and context checks still bound the wall clock.

### VI. Security First — PASS
Message text goes only to the local Ollama on 127.0.0.1; error
strings carry no message text (MR-FR-001 sanitization unchanged).

### VII. WORM Raw JSONL as Source of Truth — N/A
No change to the raw tree.

### VIII. Redaction-Before-Push — PASS
Every message is still classified by Granite Guardian before the push,
now in the protocol the model was trained on, and classifier
unavailability now fails closed as the principle requires.

### IX. Read-Only Agent Access — N/A

### X. Two-Layer Access Control — N/A

### XI. Documentation Maintenance — PASS
README, example settings and doc comments updated with the code.
