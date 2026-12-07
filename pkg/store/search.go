package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// messageColumnsSQL is the column projection every message query selects —
// search results, thread parents and replies — and therefore the decode
// contract of scanMessageRows: any query selecting these columns in this
// order decodes through that one scanner into Message values (design
// decision 14's read shape). Provenance columns (collected_at,
// collector_host, content_sha256) and the raw blob stay off the read
// surface (design decision 4).
const messageColumnsSQL = `messages.conversation_id, messages.ts, messages.thread_ts, messages.user_id,
       messages.text, messages.redacted, messages.redaction_categories, messages.edited,
       messages.reactions, messages.files, messages.attachments`

// searchSelectSQL is the fixed head of every full-text search: the messages
// row joined to its FTS5 index entry, so the MATCH predicate and every row
// filter — allowlist scope, deleted exclusion, caller filters — apply to the
// same joined row (sqlite-fts5-schema-and-queries design decision 11,
// store-queries FR-001). The join keys the external-content table's
// content_rowid to messages.id, the canonical FTS5 external-content pattern.
const searchSelectSQL = `SELECT ` + messageColumnsSQL + `
FROM messages
JOIN messages_fts ON messages_fts.rowid = messages.id
WHERE messages_fts MATCH ?`

// searchOrderSQL is the fixed tail of every full-text search: descending
// bm25 relevance — bm25() scores more relevant rows more negative, so the
// ascending sort is descending relevance — then ts and id tie-breaks, so
// equally relevant rows order newest first and never by storage accident
// (store-queries FR-001, FR-010). The paging window binds as the final two
// parameters.
const searchOrderSQL = `
ORDER BY bm25(messages_fts), messages.ts DESC, messages.id DESC
LIMIT ? OFFSET ?`

// Search runs a full-text search over message text (store-queries FR-001)
// and returns the matching messages, restricted to the view's allowlisted
// conversations. query is the required search text: it is split on
// whitespace and every term is FTS5-phrase-quoted with internal double
// quotes doubled, so FTS5 operators, wildcards, and unbalanced quotes in
// caller input are inert literals that can never raise a query-syntax
// error (store-queries FR-002); the quoted terms join with FTS5's implicit
// AND, so every term must appear in a matching message. An empty or
// whitespace-only query is a validation error rather than a
// match-everything query. opts carries the optional filters —
// ConversationID and UserID, validated against the rawrecord-safe charset
// before any SQL runs, and Since as the inclusive and Until as the
// exclusive ts bound in canonical seconds.microseconds text — validated
// against that canonical shape like the identifiers, so a non-canonical
// bound fails the query rather than silently emptying (Since) or
// unbounding (Until) the result — and compared lexicographically, which
// is chronological order (design decision 5) — and the paging window,
// resolved through the shared paging contract: a zero or negative limit
// to 50, a limit above 200 clamped to 200, a negative offset to 0, and an
// offset above 10,000 returning no rows. Results order by descending bm25
// relevance with ts and id tie-breaks. Deleted messages never appear
// (FR-008), and every result carries its redaction state (FR-009). A
// store closed since the view was constructed fails loudly.
func (v *View) Search(query string, opts SearchOptions) ([]Message, error) {
	matchExpr, err := fts5PhraseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if err := validateFilterID("conversation", opts.ConversationID); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if err := validateFilterID("user", opts.UserID); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if err := validateTimeBound("since", opts.Since); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	if err := validateTimeBound("until", opts.Until); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	limit, offset, runnable := normalizePaging(opts.Limit, opts.Offset)
	if !runnable {
		// The offset exceeds the paging contract's cap: no rows, no
		// error, and no unbounded scan (store-queries FR-001).
		return nil, nil
	}
	db, err := v.readDB("search")
	if err != nil {
		return nil, err
	}
	sqlText, args := v.searchSQL(matchExpr, opts, limit, offset)
	rows, err := db.Query(sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("search: query: %w", err)
	}
	defer rows.Close()
	results, err := scanMessageRows(rows)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	return results, nil
}

// validateTimeBound checks an optional ts bound — SearchOptions.Since or
// SearchOptions.Until — against the canonical seconds.microseconds shape
// the write path enforces on every stored ts (store-access FR-004). An
// empty value is valid and means "no bound": the calling query treats it
// as absent, mirroring the write path's optional thread_ts. A non-canonical
// value — an RFC 3339 timestamp, for example — would compare
// lexicographically against canonical ts text and silently empty (Since)
// or unbound (Until) the result, so it fails the query with a validation
// error naming it before any SQL runs. kind names the bound in the error,
// for example "since" or "until".
func validateTimeBound(kind, bound string) error {
	if bound == "" {
		return nil
	}
	if !tsPattern.MatchString(bound) {
		return fmt.Errorf("%s bound %q does not match %s", kind, bound, canonicalTSShape)
	}
	return nil
}

// messageFilterPredicates renders SearchOptions' optional message-row
// filters as SQL text plus the arguments to bind to them, in the fixed
// order conversation, user, since (inclusive), until (exclusive). The
// values travel exclusively as bound parameters; each predicate uses the
// canonical ts text's lexicographic comparison, which canonical
// seconds.microseconds ordering makes exact. Both filtered read paths —
// full-text searchSQL and the embeddings scan — render through this one
// helper so the two paths cannot disagree about what a filter means
// (SC-004).
func messageFilterPredicates(opts SearchOptions) (string, []any) {
	filters := []struct {
		active bool
		sql    string
		value  string
	}{
		{opts.ConversationID != "", "messages.conversation_id = ?", opts.ConversationID},
		{opts.UserID != "", "messages.user_id = ?", opts.UserID},
		{opts.Since != "", "messages.ts >= ?", opts.Since},
		{opts.Until != "", "messages.ts < ?", opts.Until},
	}
	var predicates strings.Builder
	var args []any
	for _, filter := range filters {
		if !filter.active {
			continue
		}
		predicates.WriteString("\n  AND ")
		predicates.WriteString(filter.sql)
		args = append(args, filter.value)
	}
	return predicates.String(), args
}

// searchSQL renders the full search statement for matchExpr and opts:
// searchSelectSQL, then the allowlist scope (one bound placeholder per
// allowlisted ID, never interpolation), the shared deleted exclusion, the
// optional filters, and searchOrderSQL. The returned arguments match the
// rendered placeholders in order — the MATCH expression first, then scope
// and filter values, then the paging window.
func (v *View) searchSQL(matchExpr string, opts SearchOptions, limit, offset int) (string, []any) {
	var where strings.Builder
	where.WriteString(searchSelectSQL)
	args := []any{matchExpr}

	scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")
	where.WriteString("\n  AND ")
	where.WriteString(scope)
	args = append(args, scopeArgs...)
	where.WriteString("\n  AND ")
	where.WriteString(deletedExclusionSQL)

	filterSQL, filterArgs := messageFilterPredicates(opts)
	where.WriteString(filterSQL)
	args = append(args, filterArgs...)

	where.WriteString(searchOrderSQL)
	args = append(args, limit, offset)
	return where.String(), args
}

// fts5PhraseQuery renders an agent-supplied query as an FTS5 MATCH
// expression (store-queries FR-002): the query splits on whitespace, every
// term is wrapped in double quotes with internal double quotes doubled,
// and the quoted terms join with single spaces — FTS5's implicit AND, so
// every term must appear in a matching message. Inside a quoted string an
// FTS5 operator (NEAR, AND, OR, NOT), wildcard, parenthesis, or quote
// tokenizes as plain phrase text, so no caller input can raise a
// query-syntax error or restructure the match; doubling the internal
// quotes is what renders an unbalanced quote in the query inert. A term of
// pure punctuation (for example "*") contributes no tokens: FTS5 drops
// such a phrase from an implicit AND, and a query whose terms are all
// tokenless matches nothing — never a syntax error. An empty or
// whitespace-only query has no terms and is a validation error: an empty
// MATCH expression would be a syntax error, and silently matching
// everything is exactly what a required query term must prevent.
func fts5PhraseQuery(query string) (string, error) {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		return "", fmt.Errorf("query is empty or whitespace-only")
	}
	var rendered strings.Builder
	for i, term := range terms {
		if i > 0 {
			rendered.WriteByte(' ')
		}
		rendered.WriteByte('"')
		rendered.WriteString(strings.ReplaceAll(term, `"`, `""`))
		rendered.WriteByte('"')
	}
	return rendered.String(), nil
}

// messageRowScan decodes one row of any query projecting
// messageColumnsSQL into a Message (design decision 14's read shape). It
// is a struct rather than inline locals so queries that select additional
// columns alongside the projection — View.GetMessagesByIDs prepends
// messages.id — decode through the same field order and post-scan
// promotion: one definition of the projection's decode, so two read paths
// cannot drift about what a column means (SC-004). Nullable columns go
// through sql.NullString so SQL NULL stays distinct from empty text and
// "never edited" stays distinct from an empty edit object; the JSON
// columns decode through encoding/json.
type messageRowScan struct {
	message     Message
	threadTS    sql.NullString
	userID      sql.NullString
	text        sql.NullString
	edited      sql.NullString
	redacted    bool
	categories  string
	reactions   string
	files       string
	attachments string
}

// dests returns the scan destinations for messageColumnsSQL's columns, in
// projection order.
func (m *messageRowScan) dests() []any {
	return []any{
		&m.message.ConversationID,
		&m.message.TS,
		&m.threadTS,
		&m.userID,
		&m.text,
		&m.redacted,
		&m.categories,
		&m.edited,
		&m.reactions,
		&m.files,
		&m.attachments,
	}
}

// finish promotes the scanned nullable columns onto the Message and
// decodes the JSON columns, failing on a malformed payload.
func (m *messageRowScan) finish() error {
	if m.threadTS.Valid {
		ts := m.threadTS.String
		m.message.ThreadTS = &ts
	}
	if m.userID.Valid {
		id := m.userID.String
		m.message.UserID = &id
	}
	if m.text.Valid {
		body := m.text.String
		m.message.Text = &body
	}
	m.message.Redacted = m.redacted
	if err := json.Unmarshal([]byte(m.categories), &m.message.RedactionCategories); err != nil {
		return fmt.Errorf("decode redaction_categories: %w", err)
	}
	if m.edited.Valid {
		var metadata Edited
		if err := json.Unmarshal([]byte(m.edited.String), &metadata); err != nil {
			return fmt.Errorf("decode edited: %w", err)
		}
		m.message.Edited = &metadata
	}
	if err := json.Unmarshal([]byte(m.reactions), &m.message.Reactions); err != nil {
		return fmt.Errorf("decode reactions: %w", err)
	}
	if err := json.Unmarshal([]byte(m.files), &m.message.Files); err != nil {
		return fmt.Errorf("decode files: %w", err)
	}
	if err := json.Unmarshal([]byte(m.attachments), &m.message.Attachments); err != nil {
		return fmt.Errorf("decode attachments: %w", err)
	}
	return nil
}

// scanMessageRows decodes the message rows of any query projecting
// messageColumnsSQL — search results, thread parents and replies — into
// Message values, through the shared messageRowScan. An empty result is a
// nil slice.
func scanMessageRows(rows *sql.Rows) ([]Message, error) {
	var results []Message
	for rows.Next() {
		var scan messageRowScan
		if err := rows.Scan(scan.dests()...); err != nil {
			return nil, fmt.Errorf("scan message row: %w", err)
		}
		if err := scan.finish(); err != nil {
			return nil, err
		}
		results = append(results, scan.message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate message rows: %w", err)
	}
	return results, nil
}
