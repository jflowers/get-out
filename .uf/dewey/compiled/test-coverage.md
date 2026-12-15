---
topic: test-coverage
tier: draft
compiled_at: 2026-12-15T13:15:46Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - test-coverage-20261204T125453-jay-flowers
  - test-coverage-20261204T224504-jay-flowers
  - test-coverage-20261205T080236-jay-flowers
  - test-coverage-20261205T114413-jay-flowers
  - test-coverage-20261205T135657-jay-flowers
  - test-coverage-20261205T151640-jay-flowers
  - test-coverage-20261205T155351-jay-flowers
  - test-coverage-20261206T134842-jay-flowers
---

# test-coverage

## Make each test distinguish the intended behavior from a regression

To verify that a consumer uses a passed structured result rather than rereading its source, make the result disagree with the file on disk [test-coverage-20261204T224504-jay-flowers]. For `checkPlaintextSlackToken`, pass a synthetic result whose `LoadResult.UnknownKeys` names the key while the file omits it, and add a separate case with `Warnings` but no `UnknownKeys` to exercise the forward-compatibility fallback [test-coverage-20261204T224504-jay-flowers].

When a fix changes derived configuration, assert the derived value using inputs for which the transformation is not an identity [test-coverage-20261205T114413-jay-flowers]. In get-out 007, every end-to-end fixture already supplied a loopback HTTP `ingestEndpoint`, so the suite would still pass if the `FR-007` rewrite in `loadPushConfig` regressed to pushing directly to a remote HTTPS endpoint [test-coverage-20261205T114413-jay-flowers]. Use table-driven unit tests to pin the conversion from a non-loopback HTTPS endpoint to the tunnel's loopback push target, along with the default port and default `sshTarget` [test-coverage-20261205T114413-jay-flowers].

Assert exact timeout requirements at the seams that carry them: record the timeout argument in a dial fake, inspect the production default's `http.Client.Timeout`, and check `ctx.Deadline()` in a fake that receives the context [test-coverage-20261205T155351-jay-flowers]. The `FR-008` bounds were Chrome 2s, Slack 5s, token 5s, Ollama 5s, SSH 2s, and ingest 2s, but the dial fakes ignored the timeout argument and the `httpGetter` interface hid the client's timeout [test-coverage-20261205T155351-jay-flowers].

## Cover branches at the layer that can reach them

Before counting a public-API test as coverage for a validation branch, check whether an earlier layer rejects the input first [test-coverage-20261204T125453-jay-flowers]. In `pkg/rawrecord/hash.go`, `json.Decoder` rejects NaN, Infinity, and malformed numbers before `checkNumbers` or `validJSONNumber` can reject them, so the non-finite-number tests pin the decoder error rather than the walk's documented error [test-coverage-20261204T125453-jay-flowers]. If the redundant validator is deliberately retained, table-test the pure grammar helper directly rather than expecting a public-API test to produce an unreachable error [test-coverage-20261204T125453-jay-flowers].

When extracting logic from a TUI that cannot run headlessly, add direct tests for every extracted helper in the same change, and test any documented equivalence with existing logic [test-coverage-20261205T151640-jay-flowers]. The `initInteractive` refactor directly tested only `initPromptError`, leaving the five-branch `promptRolePreselect` and the prompt seed chains uncovered [test-coverage-20261205T151640-jay-flowers]. Pin the requirement that prompt seeds match builder fallback values so the two implementations cannot drift silently [test-coverage-20261205T151640-jay-flowers].

When a strict parser adds another input shape, port the original malformed-input matrix before adding shape-specific cases, and compare the list of required rejections against the test list [test-coverage-20261206T134842-jay-flowers]. In get-out PR #140, task 1.1 required rejection of wrong types and missing conversations inside a profile, but task 1.2 omitted both from its test list; five error branches in `parseProfiles` and `parseProfile` shipped untested [test-coverage-20261206T134842-jay-flowers]. Include a null-profile case: the pointer-decode nil check is the only guard against a nil-map dereference panic [test-coverage-20261206T134842-jay-flowers].

## Verify checked tasks against the tree

Treat each checked validation task as a claim to verify: confirm that every named test file exists at the exact recorded path and that every named test function is present [test-coverage-20261205T080236-jay-flowers, test-coverage-20261205T135657-jay-flowers]. In get-out 007, `T015` claimed final validation of at least 80% coverage for `pkg/push` and `pkg/tunnel` when neither package had test files, and `T013` named a nonexistent `collect_exitcode_test.go` with no classifier-to-exit-6 case elsewhere [test-coverage-20261205T080236-jay-flowers]. A traceability matrix that acknowledges gaps does not make contradictory completion marks accurate [test-coverage-20261205T080236-jay-flowers].

Repeat the exact-path check after remediation, even if the behaviors are now covered [test-coverage-20261205T135657-jay-flowers]. A later pass restored previously missing tests, but `T006` still pointed to `collect_push_test.go` even though the tests landed in `collect_e2e_test.go`, `collect_exitcode_test.go`, and `collect_flags_test.go` [test-coverage-20261205T135657-jay-flowers]. Reconcile stale file references and refresh coverage percentages in the spec's status lines using the measured pre-flight values [test-coverage-20261205T135657-jay-flowers].
