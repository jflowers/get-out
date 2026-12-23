## 1. Config

- [x] 1.1 `pkg/config`: failing tests for parsing and
  validating `collectSince` (FR-001, FR-002).
- [x] 1.2 `ConversationConfig.CollectSince`, its parser,
  validation and the known-key list.

## 2. Collector

- [x] 2.1 `pkg/collector/since_test.go`: failing tests for
  first, resumed, incremental and `--full` walks
  (FR-003, FR-004, FR-005) and hand-built scopes (FR-002).
- [x] 2.2 `pkg/collector`: apply the date in the walk and
  in the scope's validation.

## 3. CLI and docs

- [x] 3.1 `internal/cli`: a test that `--full
  --conversation` keeps the date; help text.
- [x] 3.2 README, AGENTS.md, the example config and the
  specs/006 amendment.

## 4. Verify

- [x] 4.1 CI commands from `.github/workflows/ci.yml`.
- [x] 4.2 Constitution alignment in the proposal still
  holds for the final diff.
