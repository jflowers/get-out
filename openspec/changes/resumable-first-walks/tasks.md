## 1. State

- [x] 1.1 `pkg/collector/state.go`: `BackfillState` on
  `ConversationState`, with
  validation, deep copy, and promotion (FR-001, FR-003).

## 2. Walk

- [x] 2.1 `pkg/collector/collector.go` (2.1 to 3.2):
  extract the history pagination loop with a
  window and a per-page hook (FR-001).
- [x] 2.2 Resume: newer messages, then the remainder
  (FR-002, FR-003).
- [x] 2.3 Drop the range on out-of-order pages (FR-006).

## 3. Run

- [x] 3.1 Save on each page and each completed
  conversation; retry a failed save (FR-004).
- [x] 3.2 Keep advancements on an authentication abort
  (FR-005).

## 4. Status and docs

- [x] 4.1 `internal/cli/status.go`: in-progress row.
- [x] 4.2 README, AGENTS.md, man page, specs/006 and
  specs/007 amendments.

## 5. Verify

- [x] 5.1 `pkg/collector/resume_test.go`,
  `internal/cli/collect_exitcode_test.go`,
  `internal/cli/status_test.go`: tests for each
  requirement; auth-abort tests
  updated to FR-005.
- [x] 5.2 CI commands from `.github/workflows/ci.yml`.
- [x] 5.3 Constitution alignment in the proposal still
  holds for the final diff.
