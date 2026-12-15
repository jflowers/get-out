---
topic: uf-unleash
tier: draft
compiled_at: 2026-12-15T13:17:00Z
compiled_by: dewey-distill-auto
synthesis_model: gpt-6.2-sol
sources:
  - uf-unleash-20261204T214730-jay-flowers
  - uf-unleash-20261206T030023-jay-flowers
  - uf-unleash-20261206T030024-jay-flowers
  - uf-unleash-20261206T061934-jay-flowers
  - uf-unleash-20261206T061936-jay-flowers
  - uf-unleash-20261206T061939-jay-flowers
  - uf-unleash-20261206T235318-jay-flowers
  - uf-unleash-20261207T000102-jay-flowers
  - uf-unleash-20261207T000105-jay-flowers
---

# uf-unleash

## Track tasks by the parsed ID

In this repo’s speckit/openspec `tasks.md` files, parallel tasks in phase 3 and later can put `[P]` before the task number, as in `- [ ] [P] 3.3 Update ...`, so `parse_tasks` reports the ID as `"[P]"`, not `"3.3"` [uf-unleash-20261204T214730-jay-flowers]. Passing `"3.3"` to `mark_task_complete` returns `TASK_NOT_FOUND`; pass the ID exactly as parsed [uf-unleash-20261204T214730-jay-flowers]. Because `"[P]"` marks the first unchecked line with that ID, verify that the intended task is the earliest unchecked match before calling it [uf-unleash-20261204T214730-jay-flowers]. This worked for tasks 3.1 and 3.2 in `config-cleanup-v2`; task 3.4 needs the same handling [uf-unleash-20261204T214730-jay-flowers].

## Keep implementation delegations small

On `enmaas/rits/zai-org/glm-5-3`, `cobalt-crush-dev` children repeatedly returned `child_empty_response` with finish reason `length`: they exhausted the output budget on reasoning before writing a response [uf-unleash-20261206T030023-jay-flowers]. The preferred recovery is a zero-read prompt: extract the exact declarations the child needs, such as types and function signatures, with `awk` or `grep`, embed them in the prompt, and forbid further reads [uf-unleash-20261206T030023-jay-flowers].

If the scope is still too large, delegate implementation first with tests explicitly out of scope, then delegate test authorship against the resulting implementation [uf-unleash-20261206T030023-jay-flowers, uf-unleash-20261207T000102-jay-flowers]. Give each child only its half of the contract and put new tests in a fresh file rather than appending to a large suite, reducing the context the test author needs and avoiding assumptions baked into existing helpers [uf-unleash-20261207T000102-jay-flowers]. On get-out 009 phase 6, both halves passed on their first attempt after two combined delegations thrashed [uf-unleash-20261207T000102-jay-flowers].

A third attempt often succeeds, but after three consecutive empty responses, the orchestrator can implement directly using the same persona and Go convention pack, verify through the phase gate, and record the fallback as an environmental entry in the phase checkpoint inventory [uf-unleash-20261206T030023-jay-flowers]. The review council accepted this fallback for tasks 3.3 and 4.2a [uf-unleash-20261206T030023-jay-flowers].

## Resume from durable state and preserve work on disk

When resuming after pipeline-wide `context_thrash`, read the resume playbook note `dcb0e40c-6ac6-49cc-a5e7-826b287fbe9e` first, then re-anchor on `get_progress` and the dispatch artifacts [uf-unleash-20261206T030024-jay-flowers]. Use durable state and one authoritative detection call rather than reconstructing completed work; prefer `parse_tasks` and targeted greps over rereading the full spec, design, and task files [uf-unleash-20261206T030024-jay-flowers]. After two sessions stalled on issue #29, the successful rerun did only the missing completion checkpoint, retrospective, and demo [uf-unleash-20261206T030024-jay-flowers].

When a `uf_delegate_command` child aborts with retryable `context_thrash` after three consecutive compactions without substantive progress, inspect the working tree before assuming implementation failed: check `git status`, read the new files, build, and run targeted package tests [uf-unleash-20261206T061936-jay-flowers]. If the implementation is already there, preserve it and re-delegate the same task with a narrow verify-and-complete prompt that states what exists and what passes, requests an audit against the contract and full CI parity, and rules out a rewrite [uf-unleash-20261206T061936-jay-flowers]. This recovered task 5.1 on `opsx/pkg-mcpserver-get-out-serve-read-only-mc` with zero code changes [uf-unleash-20261206T061936-jay-flowers].

If only verification remains, the parent can run it directly instead of paying for another delegation [uf-unleash-20261207T000105-jay-flowers]. In get-out 009, all four fixes were already on disk when the fix child hit the 600 s wall-clock limit, so the parent ran `gofmt`, vet, `go test -race -count=1`, and the coverage checks before re-dispatching; the review consolidated to `APPROVE WITH ADVISORIES` with 6/6 reviewers and pre-flight 4/4 PASS [uf-unleash-20261207T000105-jay-flowers].

## Advance past a covered spec-review advisory

A final spec-review verdict of `APPROVE WITH ADVISORIES` is persisted as the canonical decision `ESCALATED` [uf-unleash-20261206T061939-jay-flowers, uf-unleash-20261206T235318-jay-flowers]. Even after a covering human decision is recorded, `relay_spec_review_gate` can still report `gate_paused: true` because it cannot see that record, and `uf_unleash_detect_resume` can still report spec review as incomplete [uf-unleash-20261206T061939-jay-flowers]. Do not re-dispatch the sealed iteration to seek a different verdict [uf-unleash-20261206T061939-jay-flowers].

Pass the recorded decision’s `decision_id` as `human_decision_ref` on **every** `implement` and `implement-phase-N` advancement checkpoint; a covered call does not lift the hold globally, and omitting the reference on a later call still triggers `escalated_advisory_unrelayed` [uf-unleash-20261206T061939-jay-flowers, uf-unleash-20261206T235318-jay-flowers]. The cleanest path is to pass the proceed decision through `uf_delegate_command`’s `human_decisions` on the first implementation delegation, so the stamped `decision_id` covers the wrapper’s auto-checkpoint and is available for later phase checkpoints [uf-unleash-20261206T235318-jay-flowers]. If the question tool’s automated decision engine defers with `NO_SECOND_OPINION` because confidence is low and no context was gathered, re-ask as a simple binary choice with a clear Recommended option [uf-unleash-20261206T235318-jay-flowers].

## Make sure the review covers the implementation

`capture_review_diff` includes untracked files only if they are under the feature directory, so new implementation files elsewhere can be silently omitted and leave reviewers looking at only docs and spec artifacts [uf-unleash-20261206T061934-jay-flowers]. Stage those implementation files with `git add` before capture so they appear in the base-vs-worktree diff, then compare the captured file list against `git status` before dispatching review [uf-unleash-20261206T061934-jay-flowers]. Staging changes no content, so it preserves the no-changes-between-APPROVE-and-PR invariant [uf-unleash-20261206T061934-jay-flowers]. In `opsx/pkg-mcpserver-get-out-serve-read-only-mc`, staging brought the capture from 15 files and +1,883 lines to 40 files and +12,778 lines, including code under `pkg/mcpserver/` and `internal/cli/serve.go` [uf-unleash-20261206T061934-jay-flowers].

Treat Website Documentation Gate findings under `AGENTS.md` as process findings: check for duplicate tracking issues, file any missing ones before merge, and resolve the findings with issue references rather than a code diff [uf-unleash-20261207T000105-jay-flowers]. For the user-facing `semantic_search` MCP tool, the parent found no duplicates and filed `unbound-force/website` issues #534 for docs, #535 for the blog, and #536 for the tutorial [uf-unleash-20261207T000105-jay-flowers].
