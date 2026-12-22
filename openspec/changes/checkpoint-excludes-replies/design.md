## Context

A walk fetches the newest history page first. Everything
posted later is newer than that page, so the page's
greatest ts is a safe boundary for the next run. A reply
fetched later in the walk is not.

See the proposal for constitution alignment.

## Decisions

### 1. Use the history extent as the candidate

`historyExtent.newest` already holds the greatest ts of
the fully emitted pages, and resumed walks use it. Every
walk now does, so the separate greatest-emitted value and
the ts the thread functions returned are removed.

### 2. Replies broadcast to the channel

Slack serves a `thread_broadcast` reply in channel
history too. It advances the checkpoint when history
serves it, and not when only the thread fetch did. The
next run can then emit it a second time, as already
happens when one walk meets it on both paths. Ingest
deduplicates.

### 3. No migration

A stored checkpoint cannot be told apart from one set by a
reply, and rewinding every conversation would re-classify
history on every collector. Recovery is one `--full` run,
at the operator's choice.

## Risks

- A thread-only advancement no longer moves
  `last_seen_ts`, so the next run asks for a slightly
  larger window. It holds only messages not collected yet.
- specs/006 derives the checkpoint from the greatest ts of
  all pages, even when a later page is newer. If Slack
  served a message posted mid-walk on a later page and
  left out another, that one would be skipped. Slack pages
  history newest-first and is not known to do this, so the
  rule stays. Only a saved range is guarded
  (collect-resumable-walks FR-006).
