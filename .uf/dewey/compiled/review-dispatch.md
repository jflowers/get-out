---
topic: review-dispatch
tier: draft
compiled_at: 2026-12-21T23:34:35Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - review-dispatch-20261207T015909-jay-flowers
  - review-dispatch-20261208T223021-jay-flowers
  - review-dispatch-20261209T204532-jay-flowers
---

# review-dispatch

## Verify absence claims against the diff manifest

When a diff exceeds the 1500-line inline threshold (RD-FR-032), an unretrieved manifest chunk can make a changed file look absent [review-dispatch-20261207T015909-jay-flowers]. On get-out PR 150, a HIGH finding claimed the diff added no tests for `pkg/sanitize`, but the manifest at the reviewed head listed `pkg/sanitize/sanitize_test.go` in an unretrieved chunk: the file added 126 lines and five tests, including the exact table-driven rune-class coverage and Version-literal assertion the finding requested [review-dispatch-20261207T015909-jay-flowers].

Before filing a finding that the diff adds no file of a given kind, check the diff manifest or PR file inventory for the path and retrieve its chunk if listed [review-dispatch-20261207T015909-jay-flowers]. A HIGH-severity missing-tests finding should state which inventory was checked [review-dispatch-20261207T015909-jay-flowers].

## Verify the worktree before reporting stale references

In review-council and related dispatches, a child reviewer's worktree can be at the PR base even though pre-flight gates ran in a separate head worktree [review-dispatch-20261208T223021-jay-flowers, review-dispatch-20261209T204532-jay-flowers]. Before treating grep or read results as evidence about head, check for a token introduced by the diff, such as a new constant value [review-dispatch-20261208T223021-jay-flowers]. On get-out PR #177, the review worktree still showed `granite-guardian:8b` everywhere while the diff introduced `granite3-guardian:8b` [review-dispatch-20261208T223021-jay-flowers].

For each base-tree hit, check whether the diff updates that occurrence: confirm in-diff replacements in the relevant hunk and flag only references that remain stale at head, including in documentation [review-dispatch-20261208T223021-jay-flowers, review-dispatch-20261209T204532-jay-flowers].

## Hand off documentation issues from read-only reviews

Divisor-curator runs read-only inside review-council: dispatch prohibitions on issue creation in any tracker and on access to external services not provided in context override the persona's standalone `gh issue create` and `gh issue list` capabilities [review-dispatch-20261209T204532-jay-flowers].

On get-out PR #188, the reviewer verified a website documentation gap using in-context evidence and Dewey prior knowledge, then applied the persona's graceful-degradation guidance by putting the full suggested issue title and body, the duplicate-check command, and the `gh issue create` command in the finding so the parent reviewer or author could file it manually before merge [review-dispatch-20261209T204532-jay-flowers].
