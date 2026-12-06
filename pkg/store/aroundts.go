package store

import (
	"fmt"
)

// AroundTSOptions carries the window and offset of an around-ts context
// query (store-queries FR-011), which follows the same paging contract as
// search (FR-001) and day context (FR-005). Its zero value is valid and
// means the default window of 50 and the centered window itself. The
// conversation and the centering timestamp are explicit parameters of the
// query, not options.
type AroundTSOptions struct {
	// Window is the maximum number of messages the centered window
	// serves. Zero or negative resolves to the default of 50; a value
	// above 200 clamps to 200.
	Window int `json:"window"`

	// Offset advances the page forward in ts order, from the centered
	// window's starting position. Negative resolves to 0; a value above
	// 10000 yields no rows rather than scanning unbounded.
	Offset int `json:"offset"`
}

// aroundTSCountsSQL heads the centering pass: one conversation's
// non-deleted top-level messages, counted twice in one scan — the size of
// the whole set, and the size of the before-set, the rows whose ts is
// strictly below the requested timestamp (store-queries FR-011). The
// SELECT-list placeholder binds the requested ts first, before the WHERE
// placeholders bind the conversation and the allowlist; the ts comparison
// is lexicographic — chronological — on the canonical form (design
// decision 5). count(*) returns 0 on an empty set while sum(CASE ...) over
// one returns NULL, so COALESCE holds the before-count to the same integer
// shape. The thread_ts IS NULL and deleted predicates match
// aroundTSSelectSQL exactly — the counts and the page must measure the same
// row set — and the view's allowlist predicate composes at render time, so
// an empty allowlist or a scoped-out conversation counts zero of everything
// and the page query then serves nothing (store-access FR-002).
const aroundTSCountsSQL = `SELECT count(*), COALESCE(sum(CASE WHEN messages.ts < ? THEN 1 ELSE 0 END), 0)
FROM messages
WHERE messages.conversation_id = ?
  AND messages.thread_ts IS NULL
  AND ` + deletedExclusionSQL

// aroundTSSelectSQL selects a conversation's non-deleted top-level messages
// — the same row set aroundTSCountsSQL measures, under the same
// predicates, so the count pass and the page pass cannot disagree about
// which rows exist. thread_ts IS NULL is the schema's parent shape (design
// decision 3): a thread reply never appears in an around-ts window, not on
// the parent's side of the split and not on its own. The view's allowlist
// predicate composes at render time after the fixed predicates, the
// structural position every message read uses, so a scoped-out conversation
// returns no rows — indistinguishable from a conversation with no messages
// near the requested ts (store-access FR-002).
const aroundTSSelectSQL = `SELECT ` + messageColumnsSQL + `
FROM messages
WHERE messages.conversation_id = ?
  AND messages.thread_ts IS NULL
  AND ` + deletedExclusionSQL

// aroundTSOrderSQL is the fixed tail of the around-ts page query: ts
// ascending — canonical ts text orders lexicographically as
// chronologically (design decision 5) — with the row id as a tie-break, the
// same explicit-columns rule every query follows (store-queries FR-010).
// The paging window binds as the final two parameters: the resolved window
// size, then the centered window's starting position advanced by the
// caller's offset.
const aroundTSOrderSQL = `
ORDER BY messages.ts ASC, messages.id ASC
LIMIT ? OFFSET ?`

// GetAroundTSContext returns the around-ts context window of conversationID
// centered on ts (store-queries FR-011): the conversation's non-deleted
// top-level messages centered on the requested timestamp, ordered by ts
// ascending, each carrying its count of non-deleted replies counted across
// all days — the same DayContextItem shape GetDayContext returns, because
// the two modes of the MCP get_context tool map onto these two queries and
// their presentation treats the results uniformly. Centering is
// deterministic: the conversation's non-deleted top-level messages order by
// ts ascending; the messages with ts strictly below the requested timestamp
// form the before-set B and the messages at-or-after it the after-set A; a
// window of N takes at most floor(N/2) messages from the end of B and fills
// the remainder from the start of A — when B is shorter than floor(N/2) the
// window fills forward with more of A, and when A is exhausted the window
// extends backward into earlier B messages — so the centered window is one
// contiguous run of the ts-ordered list. Thread replies never appear in the
// window; deleted messages never appear either, and deleted replies never
// count (FR-008); every message carries its redaction state (FR-009).
// conversationID MUST match the rawrecord-safe charset and ts the canonical
// seconds.microseconds shape; both are validated before any SQL runs
// (store-access FR-004) — unlike a search filter, GetAroundTSContext's
// conversation is a required argument, so the empty string fails validation
// rather than meaning "no filter". opts carries the window and offset
// through the shared paging contract: a zero or negative window resolves to
// 50, a window above 200 clamps to 200, a negative offset resolves to 0,
// and an offset above 10,000 returns no rows. The offset advances forward
// in ts order from the centered window's starting position. A conversation
// outside the view's allowlist returns zero rows without error —
// indistinguishable from a conversation with no messages near ts — and an
// empty allowlist returns zero rows for every query (store-access FR-002).
// Results are deterministic for identical inputs (FR-010). A store closed
// since the view was constructed fails loudly.
func (v *View) GetAroundTSContext(conversationID, ts string, opts AroundTSOptions) ([]DayContextItem, error) {
	// GetAroundTSContext's conversation is a required argument, not an
	// optional filter: the charset check rejects the empty string along
	// with every other malformed value (store-access FR-004).
	if !idPattern.MatchString(conversationID) {
		return nil, fmt.Errorf("get around-ts context: conversation %q does not match %s", conversationID, idCharset)
	}
	if !tsPattern.MatchString(ts) {
		return nil, fmt.Errorf("get around-ts context: ts %q does not match %s", ts, canonicalTSShape)
	}
	window, offset, runnable := normalizePaging(opts.Window, opts.Offset)
	if !runnable {
		// The offset exceeds the paging contract's cap: no rows, no
		// error, and no unbounded scan (store-queries FR-011).
		return nil, nil
	}

	// The before/after split the centering rule measures against. The
	// counts run under the same predicates as the page query below, so
	// the split cannot describe a row set the page then misses.
	before, atOrAfter, err := v.aroundTSSplitCounts(conversationID, ts)
	if err != nil {
		return nil, err
	}

	// FR-011's centering rule over the split: a window of N takes at
	// most floor(N/2) messages from the end of the before-set, fills the
	// remainder from the start of the after-set, and — when the
	// after-set is exhausted — extends backward into earlier before-set
	// messages. Composing the three bounds leaves the window one
	// contiguous run of the ts-ordered list starting at `start`, which
	// the page query serves directly; the caller's offset then advances
	// forward from that starting position.
	beforeCount := min(before, window/2)
	afterCount := min(atOrAfter, window-beforeCount)
	beforeFinal := min(before, window-afterCount)
	start := before - beforeFinal

	// The page query: the window's contiguous run through the shared
	// scanner, paged by LIMIT/OFFSET like every other query. The
	// allowlist predicate composes as bound parameters after the fixed
	// predicates, the structural position every message read uses.
	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")
	pageArgs := append([]any{conversationID}, scopeArgs...)
	pageArgs = append(pageArgs, window, start+offset)
	messages, err := v.queryMessages("get around-ts context", aroundTSSelectSQL+"\n  AND "+scope+aroundTSOrderSQL, pageArgs...)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		// No messages near the requested ts, a scoped-out
		// conversation, and an empty allowlist all render this same
		// zero-row outcome, and none is an error (store-queries
		// FR-011, store-access FR-002).
		return nil, nil
	}

	counts, err := v.messageReplyCounts("get around-ts context reply counts", conversationID, messages)
	if err != nil {
		return nil, err
	}
	items := make([]DayContextItem, len(messages))
	for i, message := range messages {
		items[i] = DayContextItem{Message: message, ReplyCount: counts[message.TS]}
	}
	return items, nil
}

// aroundTSSplitCounts measures FR-011's before/after split for one
// conversation: the number of non-deleted top-level messages whose ts is
// strictly below the requested timestamp (the before-set B), and the number
// at-or-after it (the after-set A). The two counts come from one grouped
// scan of the same row set the page query selects — same conversation
// equality, same top-level and deleted predicates, same allowlist — so the
// split and the page cannot disagree about which rows exist (store-queries
// FR-010). The conversation equality is load-bearing exactly as in
// threadRepliesSQL: ts values are unique only within a conversation, and
// the fixture deliberately shares one ts across two.
func (v *View) aroundTSSplitCounts(conversationID, ts string) (before, atOrAfter int, err error) {
	const op = "get around-ts context counts"
	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")
	db, err := v.readDB(op)
	if err != nil {
		return 0, 0, err
	}
	var total, below int
	if err := db.QueryRow(
		aroundTSCountsSQL+"\n  AND "+scope,
		append([]any{ts, conversationID}, scopeArgs...)...,
	).Scan(&total, &below); err != nil {
		return 0, 0, fmt.Errorf("%s: query: %w", op, err)
	}
	return below, total - below, nil
}
