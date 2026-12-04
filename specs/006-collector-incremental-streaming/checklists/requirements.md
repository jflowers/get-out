# Specification Quality Checklist:
# Incremental Streaming Collector with Inline Threads

**Purpose**: Validate specification completeness and
quality before proceeding to planning  
**Created**: 2026-12-04  
**Feature**: [spec.md](../spec.md)  
**Branch**: `006-collector-incremental-streaming`  
**Originating Issue**: jflowers/get-out#23

## Content Quality

- [x] No implementation details (languages, frameworks,
  APIs) — spec names existing packages only as reuse
  constraints from #23; no new tech choices leaked
- [x] Focused on user value and business needs —
  stories framed as collector runs and archive
  completeness, not code structure
- [x] Written for non-technical stakeholders —
  collection cadence, idempotency, and thread
  catch-up described in user-visible terms
- [x] All mandatory sections completed — User
  Scenarios, Requirements, Success Criteria present;
  Key Entities and non-functional requirements added

## Requirement Completeness

- [x] No [NEEDS CLARIFICATION] markers remain —
  both markers (FR-012 state file path/format,
  FR-015 user refresh scope) resolved via
  `/uf.unleash` clarify; answers recorded in
  spec.md ## Clarifications
- [x] Requirements are testable and unambiguous —
  each FR uses RFC 2119 MUST and is verifiable via
  fake Slack client or state-file inspection
- [x] Success criteria are measurable — SC-001
  through SC-008 carry concrete counts, sizes, and
  pass/fail predicates
- [x] Success criteria are technology-agnostic (no
  implementation details) — SCs describe observable
  collector behavior, not Go internals
- [x] All acceptance scenarios are defined — each
  user story carries 2–4 Given/When/Then scenarios
  with concrete outcomes
- [x] Edge cases are identified — 13 edge cases
  covering empty pages, deleted threads, out-of-order
  ts, corrupt state, edits, tombstones, tombstones,
  interruption, pagination, and failure isolation
- [x] Scope is clearly bounded — Out of Scope
  enumerates SSH transport, ingest (#24), backfill
  (#27), SQLite (#28/#29), MCP (#30–#32),
  embeddings (#33), and removed Drive/Markdown paths
- [x] Dependencies and assumptions identified —
  Dependencies list #21 (a306e77), #22, #24, and
  pkg/chrome+slackapi; Assumptions cover session,
  scope curation, append-only raw store, and
  `updated` monotonicity

## Feature Readiness

- [x] All functional requirements have clear
  acceptance criteria — FR-001 through FR-021 map
  to stories 1–6 and edge cases; FR-021 pins the
  fake-client test gate
- [x] User scenarios cover primary flows — P1s cover
  streaming, idempotency, and threads; P2s cover
  profiles and scope; P3 covers rate limiting
- [x] Feature meets measurable outcomes defined in
  Success Criteria — SC-001 (memory bound), SC-002
  (idempotent re-run), SC-003 (late reply), SC-004
  (thread pagination), SC-005 (edits), SC-006
  (fake-client tests), SC-007 (profile refresh),
  SC-008 (429 backoff) directly mirror acceptance
- [x] No implementation details leak into
  specification — no new interfaces, structs, or
  algorithm choices prescribed beyond #23 mandates

## Validation Notes

### Passing Items Detail

- **MP-001 (RFC 2119)**: Every FR uses MUST/MUST NOT
  in uppercase with RFC 2119 meaning; advisory prose
  avoids the keywords.
- **MP-002 (FR-NNN)**: FR-001 through FR-021 are
  sequential and stable; SC-001 through SC-008 are
  numbered per template.
- **MP-003 (Given/When/Then)**: All acceptance
  scenarios use Given/When/Then with concrete,
  verifiable outcomes; no scenario is tautological.
- **MP-004 (72-char wrap)**: All prose lines wrap
  under 72 characters (verified via script).
- **MP-005 (marker hygiene)**: The 2 genuine
  need-clarification markers were resolved during
  clarify; no example or documentation prose
  contains the marker grammar.
- **MP-006 (boundary behavior)**: Edge Cases and
  FR-013/FR-014/FR-016 capture invalid input, absent
  config, concurrent/interrupted use, and malformed
  `latest_reply`.

### Failing Items

None. The previously failing item (NEEDS
CLARIFICATION markers) was resolved during
`/uf.unleash` clarify:

- FR-012: state file = single JSON at
  `~/.get-out/collector-state.json` honoring
  `--config` (see Clarifications; research.md
  Decision 1).
- FR-015: user refresh set = full state-tracked
  set, emission change-gated on `updated`
  advancing (see Clarifications).

### Readiness Assessment

Spec is clarified, planned, and tasked. All
checklist items pass; the previously open markers
are resolved in spec.md ## Clarifications.

## Traceability

- **Epic**: jflowers/get-out#18 (get-out v2: Slack
  archive for AI agents)
- **This change**: jflowers/get-out#23
  (pkg/collector: incremental streaming collection
  with inline threads)
- **Foundation**: jflowers/get-out#21 (a306e77) —
  raw JSONL record schema and on-disk layout
- **Downstream**: jflowers/get-out#24 (ingest
  receiver) consumes emitted records; #22 (redaction)
  provides the redaction policy invoked by FR-011
