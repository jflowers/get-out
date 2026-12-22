## Context

`conversations.history` without `oldest` returns newest
messages first. A page boundary is therefore a clean cut:
everything at or above the page's oldest ts has been
served, everything below it has not.

See the proposal for constitution alignment.

## Decisions

### Store a ts range, not a Slack cursor

Cursors are opaque and their lifetime across runs is not
documented. `latest=<oldest_ts>` (exclusive by default)
asks for the same remainder and does not expire.

### Collect new messages before resuming

Restarting from the top, as today, does push new messages
on every run. Resuming alone would hide them until the
backfill ends. A resumed run therefore walks
`oldest=newest_ts` first. That walk is all-or-nothing,
like any incremental walk, and is short.

### `newest_ts` comes from history pages only

The completed-walk candidate also counts thread replies.
A backfill can span days, so a reply fetched late can be
newer than a channel message nobody has collected yet.
Using it as the checkpoint would skip that message.

### `last_seen_ts` stays empty until the walk completes

Its meaning ("everything up to here is collected") does
not change, and an older binary restarts safely.

### Distrust pages that are not newest-first

If a later page holds a message newer than the saved
`oldest_ts`, the range claim is false. The walk drops the
saved position and finishes without one. The cost is
today's behaviour, never a lost message.

### Save failures

A failed save leaves the state dirty. The next save
writes it, and a final attempt runs before `Run` returns.
Only a failure of that last attempt is reported.

## Risks

- One small state write per page. A page takes far longer
  to classify than the file takes to write.
- A page that fails is emitted again on the next run, at
  most 200 messages plus their threads. Ingest dedups.

## Known limit

An author first seen in a run that is killed, or aborted
on authentication, is not tracked in state. If their
conversation stayed saved, the next run does not see them
again, so their profile is not fetched until they post
again. Restarting the walk used to hide this. `collect`
wires no `UserEmitter`, so no profile is emitted today;
whoever adds one must also track first-seen authors.
