## Context

`walkHistory` asks Slack for a window and pages through it
newest first. First walks save the range they have
collected after each page, which relies on that order.

See the proposal for constitution alignment.

## Decisions

### 1. A field on the conversation, not a flag

The scheduled job runs `get-out collect` with no flags. A
date in `conversations.json` applies to it and to manual
runs alike, and conversations can differ.

### 2. The walk enforces the date, not the request

Sending the date as `oldest` would be shorter. But a first
walk now sends no `oldest`, and Slack does not document
the page order for a request that has `oldest` and no
`latest`. Pages in another order would make a first walk
drop its saved range every run, and never finish.

So requests stay as they are. The walk drops messages
before the date, and a walk with no `oldest` stops at the
first page that has messages but none on or after the
date. The cost is at most one extra page request, with
nothing on it classified.

A walk that does send `oldest` is short already. It drops
messages before the date but reads its window to the end,
so it does not depend on page order either.

### 3. Dropped messages never count

They are not emitted, their threads are not fetched, their
authors are not refreshed, and they do not extend the
saved range or the checkpoint. If the date is moved back
during a first walk, the next run therefore continues from
the oldest message it kept.

The date is separate from the walk's `oldest`, because
messages at or before `oldest` have exceptions: an edited
one is emitted again, and a late reply re-fetches its
thread. Nothing is excepted from the date.

### 4. Midnight UTC, and the accepted dates

Records and state use UTC, so the date means 00:00 UTC. A
date in the future would silently stop collection, and is
rejected. A date before 2002 is rejected too: Slack ts
values compare as strings, which holds only while seconds
have ten digits (from September 2001).

## Risks

- Replies to a thread that began before the date are not
  collected, because the parent is not served. A
  `thread_broadcast` reply is a channel message and is.
- Moving the date back after a walk completed collects
  nothing by itself, since runs start from the checkpoint.
  `--full --conversation <id>` reads the older part. This
  is documented.
- If Slack served a page wholly before the date ahead of
  newer pages, a walk without `oldest` would stop early.
  Slack pages history newest-first and is not known to do
  this; the checkpoint already relies on it (specs/006).
- A conversation with no message since the date has no
  checkpoint, so every run requests its newest page again.
  It emits nothing.
