package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// getUserSQL selects one user row by ID. User metadata is workspace-level
// and already scoped by collection, so no allowlist predicate composes here
// (design decision 10, store-queries FR-006): a user resolves through a view
// regardless of which conversations that view may read — even through an
// empty allowlist — because a view's authorization governs conversation
// content, not workspace membership. There is no deleted exclusion either:
// a deleted user's metadata stays meaningful (messages authored before
// deletion still resolve against it), so the deleted flag rides as row
// state, like tombstones on the message path.
const getUserSQL = `SELECT users.id, users.display_name, users.real_name, users.deleted, users.is_bot
FROM users
WHERE users.id = ?`

// listConversationsSelectSQL heads the conversation listing. The view's
// allowlist predicate composes at render time as bound parameters on
// conversations.id — the same structural position every gated read uses, so
// a scoped-out conversation is absent from the listing and an empty
// allowlist renders the always-false "1 = 0", listing nothing without error
// (store-access FR-002).
const listConversationsSelectSQL = `SELECT conversations.id, conversations.name, conversations.type, conversations.members
FROM conversations
WHERE `

// listConversationsOrderSQL is the fixed tail of the listing: name then id,
// both ascending — the deterministic order store-queries FR-007 mandates so
// identical data always yields an identical listing (FR-010). The id
// tie-break totally orders same-named conversations, which name alone
// cannot.
const listConversationsOrderSQL = `
ORDER BY conversations.name ASC, conversations.id ASC`

// GetUser returns the workspace-level metadata of the user with userID
// (store-queries FR-006): display name, real name, deleted, and is_bot. The
// result is not allowlist-gated (design decision 10) — user records are
// workspace-level metadata already scoped by collection, so a user resolves
// through any view, including one authorized to read nothing. An unknown
// userID is not found: a nil *User with a nil error. userID MUST match the
// rawrecord-safe charset and is validated before any SQL runs (store-access
// FR-004) — unlike a search filter, GetUser's user is a required argument,
// so the empty string fails validation rather than meaning "no filter". A
// store closed since the view was constructed fails loudly.
func (v *View) GetUser(userID string) (*User, error) {
	// GetUser's user is a required argument, not an optional filter: the
	// charset check rejects the empty string along with every other
	// malformed value (store-access FR-004).
	if !idPattern.MatchString(userID) {
		return nil, fmt.Errorf("get user: user %q does not match %s", userID, idCharset)
	}

	const op = "get user"
	db, err := v.readDB(op)
	if err != nil {
		return nil, err
	}
	var user User
	err = db.QueryRow(getUserSQL, userID).Scan(
		&user.ID,
		&user.DisplayName,
		&user.RealName,
		&user.Deleted,
		&user.IsBot,
	)
	if errors.Is(err, sql.ErrNoRows) {
		// Not found: a nil User with a nil error, the same pair GetThread
		// returns for a missing parent (store-queries FR-006).
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: query user %s: %w", op, userID, err)
	}
	return &user, nil
}

// ListConversations returns every conversation the view is authorized to
// read (store-queries FR-007), each with id, name, type, and members, ordered
// by name then id — the deterministic order that makes identical data always
// yield an identical listing (FR-010). Conversations outside the view's
// allowlist never appear, and an empty allowlist lists nothing without error
// (store-access FR-002). An empty result is a nil slice. A store closed
// since the view was constructed fails loudly.
func (v *View) ListConversations() ([]Conversation, error) {
	const op = "list conversations"
	db, err := v.readDB(op)
	if err != nil {
		return nil, err
	}

	scope, scopeArgs := v.allowlistPredicate("conversations.id")
	rows, err := db.Query(listConversationsSelectSQL+scope+listConversationsOrderSQL, scopeArgs...)
	if err != nil {
		return nil, fmt.Errorf("%s: query: %w", op, err)
	}
	defer rows.Close()

	var results []Conversation
	for rows.Next() {
		var (
			conversation Conversation
			members      string
		)
		if err := rows.Scan(
			&conversation.ID,
			&conversation.Name,
			&conversation.Type,
			&members,
		); err != nil {
			return nil, fmt.Errorf("%s: scan conversation row: %w", op, err)
		}
		if err := json.Unmarshal([]byte(members), &conversation.Members); err != nil {
			return nil, fmt.Errorf("%s: decode members of %s: %w", op, conversation.ID, err)
		}
		results = append(results, conversation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: iterate conversation rows: %w", op, err)
	}
	return results, nil
}
