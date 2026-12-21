---
topic: test-quality
tier: draft
compiled_at: 2026-12-21T23:35:07Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - test-quality-20261203T203903-jay-flowers
  - test-quality-20261204T125452-jay-flowers
  - test-quality-20261204T185300-jay-flowers
  - test-quality-20261204T185302-jay-flowers
  - test-quality-20261204T221949-jay-flowers
  - test-quality-20261204T221950-jay-flowers
  - test-quality-20261205T030552-jay-flowers
  - test-quality-20261205T035228-jay-flowers
  - test-quality-20261205T035229-jay-flowers
  - test-quality-20261205T050048-jay-flowers
  - test-quality-20261205T050049-jay-flowers
  - test-quality-20261205T055326-jay-flowers
  - test-quality-20261205T081216-jay-flowers
  - test-quality-20261205T081217-jay-flowers
  - test-quality-20261205T081226-jay-flowers
  - test-quality-20261205T081227-jay-flowers
  - test-quality-20261205T081228-jay-flowers
  - test-quality-20261205T090623-jay-flowers
  - test-quality-20261205T111237-jay-flowers
  - test-quality-20261205T125157-jay-flowers
  - test-quality-20261205T133113-jay-flowers
  - test-quality-20261206T030021-jay-flowers
  - test-quality-20261206T034007-jay-flowers
  - test-quality-20261206T044755-jay-flowers
  - test-quality-20261206T125929-jay-flowers
  - test-quality-20261207T000055-jay-flowers
  - test-quality-20261207T000058-jay-flowers
  - test-quality-20261207T013529-jay-flowers
  - test-quality-20261207T035442-jay-flowers
  - test-quality-20261207T053107-jay-flowers
  - test-quality-20261207T053109-jay-flowers
  - test-quality-20261208T223030-jay-flowers
---

# test-quality

## Make the test distinguish correct behavior from a plausible regression

Ask what change would break the contract: deleting a branch, reversing two checks, swapping two fields, or consulting the wrong source. Then choose inputs and assertions that would make that change fail, rather than merely reaching the affected code. [test-quality-20261204T185300-jay-flowers, test-quality-20261205T081226-jay-flowers, test-quality-20261205T125157-jay-flowers, test-quality-20261207T035442-jay-flowers]

- **Hit the actual boundary.** For a UTF-8 byte limit, include a multibyte rune whose width does not divide the limit: a budget of 10 bytes against repeated `中` must back off to 9, and a budget of 11 against repeated `é` must back off to 10. [test-quality-20261204T185300-jay-flowers] Even limits against ASCII and two-byte runes can leave the back-off branch untested, even when every fixture appears to exercise truncation. [test-quality-20261204T185300-jay-flowers]
- **Assert the effective default.** A constructor test that checks only for a non-nil result cannot detect missing endpoint or model substitution if downstream constructors accept the original values. [test-quality-20261205T133113-jay-flowers] Test a pure defaulting helper against the default constants, or inspect the effective values on the constructed object. [test-quality-20261205T133113-jay-flowers]
- **Create a case where precedence matters.** If search sorts by relevance and then timestamp, include unequal relevance scores and arrange timestamps so that timestamp-only ordering would pick the wrong winner. [test-quality-20261205T090623-jay-flowers] If an error classifier mixes typed sentinels and text matching, use a realistic error that matches both: an Ollama-down error carrying the classifier sentinel and `connection refused` must yield exit 6, not transport exit 5, through both the run-level and per-conversation branches. [test-quality-20261205T125157-jay-flowers]
- **Use distinguishable payloads.** Round-trip non-empty, distinguishable data through each JSON-backed column; interchangeable empty arrays or nulls cannot expose column-order swaps or JSON-tag drift. [test-quality-20261205T081226-jay-flowers]
- **Make the forbidden source disagree.** To prove a consumer uses an already-loaded result rather than re-reading its source, mutate or delete the source after loading and assert that the decision still follows the loaded value. [test-quality-20261205T050048-jay-flowers]

When changing a behavioral constant such as a timeout or default model name, assert the new value as a literal in the defaults test: comparing the effective value only to the production constant can verify that the default is applied, but it cannot catch drift in the constant itself. [test-quality-20261208T223030-jay-flowers] In get-out PR #177, the classify timeout changed from 30 s to 10 min and the default model from `granite-guardian` to `granite3-guardian`, but the defaults test had no classify-timeout assertion despite the test claim in `tasks.md`. [test-quality-20261208T223030-jay-flowers] Grep the package for every spelling of the old value, including hyphenated and adjectival forms: the PR updated references to “30 seconds” and “30 s” but missed `RedactBatch`’s error-taxonomy comment about “the 30-second wall clock.” [test-quality-20261208T223030-jay-flowers] A literal expectation such as `want: 10 * time.Minute` makes the mismatch with a comment still describing 30 seconds easy to spot. [test-quality-20261208T223030-jay-flowers]

## Audit the whole contract, not just the branch under review

After adding regression tests for reported constructor failures, enumerate the sibling validation exits and check that each documented failure mode has an assertion. [test-quality-20261204T185302-jay-flowers] Grepping for the constructor’s error strings in tests is a quick way to spot missing cases, such as positivity checks left untouched by a fix for nil checks. [test-quality-20261204T185302-jay-flowers]

Give pure allow-list validators direct table-driven tests rather than relying only on a composite `Validate` call; include boundary cases such as 0, 65535, `+22`, empty segments, and multibyte UTF-8 where applicable. [test-quality-20261204T221950-jay-flowers] Audit shape constraints on optional fields as well as required inputs: every documented format should have a validation site and a malformed-input test. [test-quality-20261205T081217-jay-flowers] For example, an RFC 3339 value in `SearchOptions.Since` or `SearchOptions.Until` can silently exclude everything or leave the range effectively unbounded when SQLite compares canonical seconds.microseconds timestamps as text. [test-quality-20261205T081217-jay-flowers]

When a loader returns typed settings plus `Warnings` and `UnknownKeys`, assert both the settings and the diagnostics on missing-file, defaults, valid-file, and invalid-file paths. [test-quality-20261204T221949-jay-flowers] Explicitly assert empty diagnostics where expected; checking settings alone says nothing about the warning contract. [test-quality-20261204T221949-jay-flowers]

For a closed set of exit codes, error classes, or status values, check test-table completeness against the declared set or make the cases mechanically enumerable from the spec. [test-quality-20261205T111237-jay-flowers] Pay special attention to the fallthrough: a test that reaches a generic error and checks only `errors.Is` does not pin its classification as `ExitUnexpected`. [test-quality-20261205T111237-jay-flowers]

## Test negative guarantees with positive controls

Before claiming a command *never* creates a file, audit its migration, copy, scaffolding, and restore paths and cross-check existing tests for the shared helpers it calls. [test-quality-20261203T203903-jay-flowers] A fresh home or empty temp directory can omit the legacy state needed to reproduce the bug: `init` could still copy `credentials.json` via `migrateFiles` even though the fresh-install test passed. [test-quality-20261203T203903-jay-flowers] For an artifact that must not exist at all, put an `os.Stat` absence assertion beside the positive example-parsing tests so a merge or scaffolding change cannot silently restore it. [test-quality-20261205T050049-jay-flowers]

For authorization gates, compare the marshaled responses for a disallowed resource and a missing resource byte for byte, and assert the expected empty or not-found envelope. [test-quality-20261206T125929-jay-flowers] Cover direct IDs, cross-record dereferences, unfiltered search, enumeration, and lookup of records whose only membership is gated; for each vector, use an allowed view to prove that the hidden data actually exists. [test-quality-20261206T125929-jay-flowers]

For determinism tests, equality across two stores or runs is not enough: both sides may return the same empty result. [test-quality-20261205T081228-jay-flowers] Require at least one non-empty scenario per query kind so that each kind compares real content. [test-quality-20261205T081228-jay-flowers]

When intentionally pinning behavior that is wrong but tracked, cite the follow-up issue in a characterization test and say that the eventual fix should deliberately flip the expectation. [test-quality-20261205T055326-jay-flowers] Include a positive control: a mixed batch that increments counters proves that zero counts for empty and fully rejected batches represent skipped observation, not broken counter wiring. [test-quality-20261205T055326-jay-flowers]

## Observe the outcome at the layer that owns it

Map each spec scenario’s THEN clause to the layer it observes. [test-quality-20261206T034007-jay-flowers] If the guarantee is that stored messages survive a source deletion, run the apply path and query the database; checking only that the path entered the `Deleted` bucket does not test what the apply loop does with it. [test-quality-20261206T034007-jay-flowers]

Likewise, marshaling a hand-built error envelope proves its wire shape, not that real failures produce correct per-file durable progress. [test-quality-20261205T035229-jay-flowers] Exercise a partial write failure through the real writer and assert the resulting response contains both durable and non-durable progress. [test-quality-20261205T035228-jay-flowers, test-quality-20261205T035229-jay-flowers] With deterministic sorted writes, making the later file’s parent read-only can let earlier files append and sync before the later open fails. [test-quality-20261205T035228-jay-flowers] That permission-based test must skip under root; use a fault-injection seam when root CI needs deterministic coverage or when the contract requires counting `fsync` calls. [test-quality-20261205T035228-jay-flowers]

When a fake cannot perform the behavior under test, use the production component with a scripted dependency and document why the fake is insufficient. [test-quality-20261205T030552-jay-flowers] For HTTP retries, run the real client against a scripted `httptest.Server`, assert the served `Retry-After` floor and identical encoded retry requests, and leave the exact backoff curve to client unit tests. [test-quality-20261205T030552-jay-flowers] Use a short limiter interval to isolate the retry wait; test production pacing separately against the same fixture with a no-op limiter, deriving the lower bound from production constants and checking that the slowest unpaced gap is shorter than the quickest paced gap. [test-quality-20261205T030552-jay-flowers]

## Make test seams observable

A captured dependency is not an assertion: if a test injects a stderr buffer to verify wiring, check what the exercised path writes to it. [test-quality-20261206T030021-jay-flowers] When a fake receives a contract-bearing parameter such as a timeout, deadline, or retry count, record and assert that argument alongside call counts; recording only a dial address leaves the timeout untested. [test-quality-20261206T044755-jay-flowers] A source-scan guard can pin an inline literal when there is no argument to observe. [test-quality-20261206T044755-jay-flowers]

Injecting `context.DeadlineExceeded` tests error translation, not whether the caller established the timeout. [test-quality-20261207T013529-jay-flowers] Have the fake record the context and assert that `Deadline()` is present and bounded, or have it wait on cancellation under a canceled parent to verify propagation without waiting for the real timeout. [test-quality-20261207T013529-jay-flowers]

For CLI precedence, populate the flag value with its real inert default even when the flag is absent, and assert that settings or environment still win. [test-quality-20261207T035442-jay-flowers, test-quality-20261207T053107-jay-flowers] Where startup prints paths or creates a data tree, also check that the decoy does not appear in the output or on disk and that the durable effect lands at the settings path. [test-quality-20261207T035442-jay-flowers, test-quality-20261207T053107-jay-flowers] Resolver tests cannot establish which `Flags().Changed()` boolean `RunE` forwards, so test each flag alone at the command level as well as both and neither; otherwise coupled gates can pass the suite. [test-quality-20261207T053109-jay-flowers]

## Pin fixtures, schemas, and shared invariants

Give shared seed data its own fixture-contract test so drift fails at the source rather than across downstream query tests. [test-quality-20261205T081216-jay-flowers, test-quality-20261205T081227-jay-flowers] Pin row counts, revision resolution, tombstones, redaction categories, exact full-text match counts for exposed terms, day-context counts, and UTC day-boundary placement; downstream tests can then assert exact counts, times, and orderings rather than mere presence. [test-quality-20261205T081216-jay-flowers, test-quality-20261205T081227-jay-flowers]

For upgrade tests, construct the older database by applying the real embedded historical migration through the production loader, with a filesystem exposing only the relevant historical script, then seed through normal helpers. [test-quality-20261207T000058-jay-flowers] This tests the shipped schema and migration path instead of a hand-written approximation. [test-quality-20261207T000058-jay-flowers]

Pin a versioned wire contract independently at the byte, structure, and validation levels: compare marshaled fixtures byte for byte against committed goldens, re-read those goldens to check key sets, null versus empty-array encoding, and schema validity, and run `Validate` and `ValidateBytes` over every fixture. [test-quality-20261204T125452-jay-flowers] Keep normal CI comparisons read-only with explicit `-update` regeneration, and use a per-enum-value fixture table so values omitted from the examples cannot escape all three checks. [test-quality-20261204T125452-jay-flowers]

At presentation call sites, assert the fixed point `sanitize.Sanitize(presented) == presented` rather than maintaining a separate list of blocked runes. [test-quality-20261207T000055-jay-flowers] For an idempotent sanitizer, this detects any content the shared normalizer would still change, including newly blocked codepoints, invalid UTF-8, and leftover carriage returns, without duplicating the normalization rules in every caller test. [test-quality-20261207T000055-jay-flowers]
