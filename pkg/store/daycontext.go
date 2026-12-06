package store

import (
	"fmt"
	"strings"
	"time"
)

// DayContextItem is one entry of a context listing: the day-context query
// (store-queries FR-005) and the around-ts context query (FR-011) share
// this one item shape — the two modes of the MCP get_context tool map onto
// those queries, so their presentation treats the results uniformly — a
// top-level message, embedded whole so its fields read directly off the
// item and flatten in JSON — each item serializes as a message object
// carrying one extra reply_count field, the shape the MCP context tool
// renders — plus that message's count of non-deleted replies. The count
// spans all UTC days: a reply filed under a later day bucket than its
// parent still counts, and a tombstoned reply never does (FR-008).
type DayContextItem struct {
	Message
	ReplyCount int `json:"reply_count"`
}

// dayContextSelectSQL selects a conversation's top-level messages whose ts
// falls in one UTC day (store-queries FR-005). thread_ts IS NULL is the
// schema's parent shape (design decision 3): top-level messages and thread
// replies share the messages table and are told apart by thread_ts, so a
// reply never appears in the list — not on the parent's day, not on its own
// posting day. The two ts placeholders are the day's half-open bounds in
// canonical seconds.microseconds text; lexicographic order is chronological
// order on the canonical form (design decision 5), so ts >= dayStart AND
// ts < dayEnd lands a 23:59:59.999999 message in its own day and a
// 00:00:00.000001 message in the next, and the range rides
// idx_messages_conversation_ts (conversation_id, ts). The shared deleted
// exclusion composes at render time so a tombstoned top-level message never
// appears (FR-008), and the view's allowlist predicate composes after that,
// so a scoped-out conversation returns no rows — indistinguishable from a
// day with no messages (store-access FR-002).
const dayContextSelectSQL = `SELECT ` + messageColumnsSQL + `
FROM messages
WHERE messages.conversation_id = ?
  AND messages.thread_ts IS NULL
  AND messages.ts >= ?
  AND messages.ts < ?
  AND ` + deletedExclusionSQL

// dayContextOrderSQL is the fixed tail of the day-context query: ts
// ascending — canonical ts text orders lexicographically as
// chronologically (design decision 5) — with the row id as a tie-break, the
// same explicit-columns rule thread ordering follows (store-queries
// FR-010). The paging window binds as the final two parameters, the same
// contract as search (FR-005).
const dayContextOrderSQL = `
ORDER BY messages.ts ASC, messages.id ASC
LIMIT ? OFFSET ?`

// dayContextCountsSQL heads the reply-count pass: one conversation's
// non-deleted replies grouped by the parent ts they answer. The
// conversation equality is load-bearing exactly as in threadRepliesSQL —
// ts values are unique only within a conversation, and the fixture
// deliberately shares one ts across two, so grouping by thread_ts alone
// could blend threads. No day predicate composes here: the counts span all
// days. The thread_ts IN (...) predicate listing the page's parent
// timestamps and the view's allowlist predicate compose at render time.
const dayContextCountsSQL = `SELECT messages.thread_ts, count(*)
FROM messages
WHERE messages.conversation_id = ?
  AND ` + deletedExclusionSQL

// GetDayContext returns the day context of conversationID on a UTC calendar
// day (store-queries FR-005): the conversation's top-level messages whose
// ts falls on that day, ordered by ts ascending, each carrying its count of
// non-deleted replies counted across all days. Thread replies never appear
// in the list; deleted messages never appear either, and deleted replies
// never count (FR-008); every message carries its redaction state
// (FR-009). day is a UTC calendar day in time.DateOnly form (for example
// 2026-04-06): its midnight and the next day's render as canonical ts text,
// and the half-open range ts >= dayStart AND ts < dayEnd compares
// lexicographically — chronologically — through idx_messages_conversation_ts
// (design decision 5). conversationID MUST match the rawrecord-safe charset
// and day the DateOnly shape; both are validated before any SQL runs
// (store-access FR-004) — unlike a search filter, GetDayContext's
// conversation is a required argument, so the empty string fails validation
// rather than meaning "no filter". opts carries the paging window through
// the shared contract: a zero or negative limit resolves to 50, a limit
// above 200 clamps to 200, a negative offset resolves to 0, and an offset
// above 10,000 returns no rows. A conversation outside the view's allowlist
// returns zero rows without error — indistinguishable from a day with no
// messages — and an empty allowlist returns zero rows for every day
// (store-access FR-002). A store closed since the view was constructed
// fails loudly.
func (v *View) GetDayContext(conversationID, day string, opts DayContextOptions) ([]DayContextItem, error) {
	// GetDayContext's conversation is a required argument, not an optional
	// filter: the charset check rejects the empty string along with every
	// other malformed value (store-access FR-004).
	if !idPattern.MatchString(conversationID) {
		return nil, fmt.Errorf("get day context: conversation %q does not match %s", conversationID, idCharset)
	}
	// The day is required too, and must be a UTC calendar day in DateOnly
	// form: a malformed day fails before any SQL runs rather than silently
	// matching nothing or everything. DateOnly carries no zone, so the
	// parse is UTC by construction.
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, fmt.Errorf("get day context: parse day %q as %s: %w", day, time.DateOnly, err)
	}
	limit, offset, runnable := normalizePaging(opts.Limit, opts.Offset)
	if !runnable {
		// The offset exceeds the paging contract's cap: no rows, no
		// error, and no unbounded scan (store-queries FR-001, FR-005).
		return nil, nil
	}
	// The day's half-open bounds as canonical ts text: AddDate crosses
	// month and year ends correctly, and the .000000 suffix keeps the
	// bounds in the same canonical shape the column stores.
	dayStart := fmt.Sprintf("%d.000000", start.Unix())
	dayEnd := fmt.Sprintf("%d.000000", start.AddDate(0, 0, 1).Unix())

	// The page query: the day's top-level messages through the shared
	// scanner, paged by the same window search uses. The allowlist
	// predicate composes as bound parameters after the fixed predicates,
	// the structural position every message read uses.
	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")
	pageArgs := append([]any{conversationID, dayStart, dayEnd}, scopeArgs...)
	pageArgs = append(pageArgs, limit, offset)
	messages, err := v.queryMessages("get day context", dayContextSelectSQL+"\n  AND "+scope+dayContextOrderSQL, pageArgs...)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		// A day with no top-level messages, a scoped-out conversation,
		// and an empty allowlist all render this same zero-row outcome,
		// and none is an error (store-queries FR-005, store-access
		// FR-002).
		return nil, nil
	}

	counts, err := v.messageReplyCounts("get day context reply counts", conversationID, messages)
	if err != nil {
		return nil, err
	}
	items := make([]DayContextItem, len(messages))
	for i, message := range messages {
		items[i] = DayContextItem{Message: message, ReplyCount: counts[message.TS]}
	}
	return items, nil
}

// messageReplyCounts counts the non-deleted replies of every parent in a
// returned page, in one grouped query whose IN list carries the page's
// parent timestamps as bound parameters — never interpolated into the SQL
// text — and whose conversation equality keeps two conversations sharing
// a ts from blending threads. It returns a map from parent ts to reply
// count; a parent with no replies has no entry, so the caller's zero
// value is the count. The view's allowlist predicate composes here too,
// although the calling page query already proved the conversation
// allowlisted — the same structural rule every message read follows: no
// ungated statement exists to forget (design decision 9). op names the
// calling query in every wrapped error (CS-006): the day-context and
// around-ts context queries share this pass.
func (v *View) messageReplyCounts(op, conversationID string, parents []Message) (map[string]int, error) {
	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")

	var where strings.Builder
	where.WriteString(dayContextCountsSQL)
	where.WriteString("\n  AND messages.thread_ts IN (")
	args := make([]any, 0, 1+len(parents)+len(scopeArgs))
	args = append(args, conversationID)
	for i, parent := range parents {
		if i > 0 {
			where.WriteString(", ")
		}
		where.WriteString("?")
		args = append(args, parent.TS)
	}
	where.WriteString(")")
	where.WriteString("\n  AND ")
	where.WriteString(scope)
	where.WriteString("\nGROUP BY messages.thread_ts")
	args = append(args, scopeArgs...)

	db, err := v.readDB(op)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(where.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("%s: query: %w", op, err)
	}
	defer rows.Close()
	counts := make(map[string]int, len(parents))
	for rows.Next() {
		var parentTS string
		var count int
		if err := rows.Scan(&parentTS, &count); err != nil {
			return nil, fmt.Errorf("%s: scan reply count row: %w", op, err)
		}
		counts[parentTS] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: iterate reply count rows: %w", op, err)
	}
	return counts, nil
}
