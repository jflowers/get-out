---
topic: go-testing
tier: draft
compiled_at: 2026-12-15T13:14:54Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - go-testing-20261204T125535-jay-flowers
  - go-testing-20261205T024800-jay-flowers
  - go-testing-20261205T030549-jay-flowers
  - go-testing-20261205T114415-jay-flowers
  - go-testing-20261205T133115-jay-flowers
  - go-testing-20261205T144654-jay-flowers
  - go-testing-20261205T144656-jay-flowers
  - go-testing-20261205T151642-jay-flowers
  - go-testing-20261205T155807-jay-flowers
  - go-testing-20261205T155809-jay-flowers
  - go-testing-20261207T044630-jay-flowers
---

# go-testing

## Test CLI exit codes at the command boundary

Keep core-function tests, but add a table-driven `RunE` regression test with a separate row for every documented fixture state, including healthy, missing, and unreadable configuration directories where the spec distinguishes them; a core function with no error return cannot catch a runner that starts returning errors [go-testing-20261204T125535-jay-flowers]. In get-out PR #39, `TestRunStatus_ExitsZero` claimed degraded-mode coverage but exercised only the healthy path, leaving the exit-0-or-2 contract in DR-FR-009 Scenario 3 unguarded [go-testing-20261204T125535-jay-flowers].

Test argument parsing separately: pass an unknown flag to `Execute()` and check the exit code produced by `ExitCode(err)`, since a Cobra parse error that is not an `ExitError` can otherwise turn a documented bad-arguments exit of 2 into a generic exit of 1 [go-testing-20261205T114415-jay-flowers]. Use `Flags().Lookup` to pin the documented flag names, then parse representative values and verify that they reach the variables the core function reads; checking registration alone does not catch a wrong-variable binding [go-testing-20261205T114415-jay-flowers].

## Isolate package-level test state

When Cobra flag bindings or runtime seams require package-level variables, use a reset helper that zeroes them immediately to clear inherited state and again in `t.Cleanup` to prevent mid-test changes from leaking, even if the test fails [go-testing-20261205T133115-jay-flowers, go-testing-20261205T144654-jay-flowers, go-testing-20261205T155807-jay-flowers]. Regression-test the helper itself: seed stale values before calling it, mutate the globals again inside a subtest, and verify that they are clear both after the immediate reset and after the subtest’s cleanup [go-testing-20261205T133115-jay-flowers, go-testing-20261205T144654-jay-flowers, go-testing-20261205T155807-jay-flowers]. Keep every test that touches those globals non-parallel and document that constraint in the helper; passing options as parameters rather than storing them in globals is the structural fix [go-testing-20261205T155807-jay-flowers].

## Synchronize on observable state

Replace fixed synchronization sleeps with bounded polls that check the state the test needs: a successful TCP dial for readiness, a refused dial for shutdown, or an observed spawn at the exec seam before starting a listener [go-testing-20261205T144656-jay-flowers]. A short interval between probes and a deadline with a message naming the unmet condition make failures easier to diagnose without guessing how long startup or shutdown takes [go-testing-20261205T144656-jay-flowers].

If a poll can run off the test goroutine, report failure with `t.Errorf` and return false so the test goroutine can decide whether to stop; `t.Fatalf` calls `runtime.Goexit`, which stops only the goroutine that called it [go-testing-20261205T144656-jay-flowers]. When introducing a fixture helper that does not take `t`, search the entire package for calls to the original helper from goroutine bodies, including in sibling test files, and repeat the search when new test files land; a missed call may go unnoticed until the fixture fails [go-testing-20261205T024800-jay-flowers].

## Assert pacing and retry behavior directly

For rate-limiter tests, assert that paced gaps are at least the tier interval minus a small tolerance, then compare the runs: the largest unpaced gap should be smaller than the smallest paced gap [go-testing-20261205T030549-jay-flowers]. Drop redundant absolute upper bounds on unpaced localhost round trips: a CI stall can violate a fixed wall-clock budget without any change in limiter behavior [go-testing-20261205T030549-jay-flowers].

For retry tests, assert the attempt count alongside the returned error: one request for terminal failures such as 413, and `MaxRetries+1` attempts when retries are exhausted [go-testing-20261205T155809-jay-flowers]. Count requests at the test server for HTTP responses and count calls in the failing closure for network-error paths; error text alone cannot distinguish a terminal failure from an unintended retry or a loop that makes no attempts [go-testing-20261205T155809-jay-flowers]. Test negative `MaxRetries` explicitly, since defaulting only zero can let a negative value silently produce a zero-attempt loop [go-testing-20261205T155809-jay-flowers].

## Make headless and unusable-file fixtures deterministic

A `ModeCharDevice` check alone can misclassify headless stdin: `os/exec` attaches `/dev/null` when `Stdin` is nil, and `/dev/null` is a character device [go-testing-20261205T151642-jay-flowers]. Before reporting a character device as a terminal, exclude `os.DevNull` by file identity with `os.SameFile` against `os.Stat(os.DevNull)`; pipes, regular files, and `/dev/null` should be non-terminals, while real PTYs and `/dev/tty` should still qualify [go-testing-20261205T151642-jay-flowers].

To exercise a file-read failure, create a directory at the expected file path with `os.Mkdir` instead of using `chmod 0000`; a root-run test can bypass permission bits, but a directory still cannot be read as the expected file [go-testing-20261207T044630-jay-flowers].
