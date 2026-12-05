package store

import (
	"fmt"
)

// threadParentSQL selects a thread's parent: the conversation's top-level
// message at the requested ts. thread_ts IS NULL is the schema's parent
// shape — top-level messages and thread replies share the messages table
// and are told apart by thread_ts (design decision 3), and the rawrecord
// contract carries thread_ts only on replies because the collector
// normalizes a parent whose Slack wire form self-references its own ts to
// NULL — so a reply's ts never resolves to a parent and a thread keyed by
// it is not found. The shared deleted exclusion composes after this const
// at render time, so a tombstoned parent renders the whole thread not found
// (store-queries FR-008), and the view's allowlist predicate composes after
// that, so a scoped-out conversation returns no row — indistinguishable
// from a missing parent (store-queries FR-004, store-access FR-002).
const threadParentSQL = `SELECT ` + messageColumnsSQL + `
FROM messages
WHERE messages.conversation_id = ?
  AND messages.ts = ?
  AND messages.thread_ts IS NULL
  AND ` + deletedExclusionSQL

// threadRepliesSQL selects a thread's replies: every message in the same
// conversation whose thread_ts equals the parent's ts, from any UTC day.
// The conversation equality is load-bearing — ts values are unique only
// within a conversation (the fixture deliberately shares one ts across
// two), so thread_ts alone cannot identify a thread's replies. The shared
// deleted exclusion composes at render time so tombstoned replies never
// appear (store-queries FR-008).
const threadRepliesSQL = `SELECT ` + messageColumnsSQL + `
FROM messages
WHERE messages.conversation_id = ?
  AND messages.thread_ts = ?
  AND ` + deletedExclusionSQL

// threadOrderSQL is the fixed tail of the replies query: ts ascending —
// canonical ts text orders lexicographically as chronologically (design
// decision 5) — with the row id as a tie-break. The UNIQUE
// (conversation_id, ts) constraint already makes ts a total order within
// one conversation; the id tie-break keeps the ordering explicit in columns
// alone (store-queries FR-010) even if that constraint ever relaxes.
const threadOrderSQL = `
ORDER BY messages.ts ASC, messages.id ASC`

// GetThread returns the thread of conversationID whose parent message is at
// threadTS (store-queries FR-004): the parent message plus every reply whose
// thread_ts equals it, ordered by ts ascending regardless of which UTC day
// the replies were posted on — replies filed under later UTC day buckets
// belong to the same thread. Deleted messages appear in neither part
// (FR-008): a tombstoned parent renders the thread not found, and
// tombstoned replies are excluded. The result is not found — a nil *Thread
// with a nil error — when the parent does not exist or the conversation is
// outside the view's allowlist, and the two causes are indistinguishable:
// the parent lookup composes the allowlist predicate, so both return the
// same no-row outcome and neither names the conversation (store-access
// FR-002); an empty allowlist is not found for every thread. conversationID
// MUST match the rawrecord-safe charset and threadTS the canonical ts
// shape; both are validated before any SQL runs (store-access FR-004) —
// unlike a search filter, GetThread's conversation is a required argument,
// so the empty string fails validation rather than meaning "no filter".
// Every result carries its redaction state (store-queries FR-009). A store
// closed since the view was constructed fails loudly.
func (v *View) GetThread(conversationID, threadTS string) (*Thread, error) {
	// GetThread's conversation is a required argument, not an optional
	// filter: the charset check rejects the empty string along with every
	// other malformed value (store-access FR-004).
	if !idPattern.MatchString(conversationID) {
		return nil, fmt.Errorf("get thread: conversation %q does not match %s", conversationID, idCharset)
	}
	if !tsPattern.MatchString(threadTS) {
		return nil, fmt.Errorf("get thread: thread_ts %q does not match %s", threadTS, canonicalTSShape)
	}

	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")

	parents, err := v.queryMessages("get thread parent", threadParentSQL+"\n  AND "+scope,
		append([]any{conversationID, threadTS}, scopeArgs...)...)
	if err != nil {
		return nil, err
	}
	if len(parents) == 0 {
		// Not found: a missing parent and a non-allowlisted conversation
		// render the same scoped no-row outcome, so the caller cannot tell
		// them apart — and neither is an error (store-queries FR-004,
		// store-access FR-002).
		return nil, nil
	}

	// The parent already proved the conversation is allowlisted, so the
	// scope predicate here is redundant — it composes anyway, the same
	// structural rule every message read follows: no ungated statement
	// exists to forget (design decision 9).
	replies, err := v.queryMessages("get thread replies", threadRepliesSQL+"\n  AND "+scope+threadOrderSQL,
		append([]any{conversationID, threadTS}, scopeArgs...)...)
	if err != nil {
		return nil, err
	}
	return &Thread{Parent: parents[0], Replies: replies}, nil
}

// queryMessages runs one message query and decodes its rows through the
// shared scanner: the read handle resolves through readDB so a store closed
// since the view was constructed fails loudly, and any query projecting
// messageColumnsSQL decodes through scanMessageRows. op names the operation
// in every wrapped error (CS-006).
func (v *View) queryMessages(op, sqlText string, args ...any) ([]Message, error) {
	db, err := v.readDB(op)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: query: %w", op, err)
	}
	defer rows.Close()
	results, err := scanMessageRows(rows)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return results, nil
}
