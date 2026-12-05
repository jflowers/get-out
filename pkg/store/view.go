package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// View is the allowlist-gated read surface of a Store (design decision 1,
// store-access FR-001). Every query that returns message or conversation
// content is a method on View, and a View exists only through Store.View
// with an explicit conversation-ID allowlist — the Store itself exposes no
// method returning message or conversation content — so access control
// cannot be bypassed by a caller who forgets it: there is no ungated read
// path to forget. The allowlist is validated against the rawrecord-safe
// charset at construction, failing before any SQL runs, and snapshotted,
// so mutating the caller's slice afterward cannot change what the view is
// authorized to read. An empty allowlist is valid and means "nothing
// authorized": every content query through it succeeds and returns zero
// rows, never an error (store-access FR-002).
type View struct {
	// store is the handle queries run against; it was open at
	// construction, and every query re-resolves it through readDB so a
	// store closed afterward fails loudly.
	store *Store

	// allowlist is the validated, order-preserving snapshot of the
	// conversation IDs this view is authorized to read.
	allowlist []string
}

// View returns a read view over the store restricted to the conversation
// IDs in allowlist (store-access FR-001); it is the only constructor of
// View and the only read surface a Store offers. Every allowlist entry
// MUST match the rawrecord-safe charset ^[A-Z0-9]+$ (store-access FR-003):
// a malformed ID fails construction with an error naming it, before any
// SQL runs, so unsafe values never reach a query. An empty or nil
// allowlist is valid and constructs a view authorized to read nothing —
// its queries succeed and return zero rows (store-access FR-002). The
// allowlist is snapshotted, so later mutation of the caller's slice does
// not alter the view's authorization. A view serves both writable and
// read-only stores; constructing one on a closed store fails.
func (s *Store) View(allowlist []string) (*View, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("construct view: store is closed")
	}
	snapshot := make([]string, len(allowlist))
	for i, id := range allowlist {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("construct view: allowlist entry %d %q does not match %s", i, id, idCharset)
		}
		snapshot[i] = id
	}
	return &View{store: s, allowlist: snapshot}, nil
}

// deletedExclusionSQL is the predicate every message read composes to
// exclude tombstoned rows (store-queries FR-008, design decision 12).
// Deletion is revision state the write path resolves — rows persist so a
// later un-delete revision supersedes naturally through the same upsert —
// so reads exclude at query time rather than deleting physically.
const deletedExclusionSQL = "messages.deleted = 0"

// allowlistPredicate renders the view's conversation restriction for the
// given qualified column as SQL text plus the arguments to bind to it
// (store-access FR-004): one ? placeholder per allowlisted ID, with the
// IDs themselves traveling only as bound parameters — never interpolated
// into the SQL text. column is a compile-time constant chosen by the
// calling query (for example messages.conversation_id or
// conversations.id); it is never caller-supplied. An empty allowlist
// renders the always-false predicate "1 = 0" with no arguments, so every
// query composing the predicate fails closed — zero rows, no error, no
// per-query special case — expressing "nothing is authorized"
// (store-access FR-002).
func (v *View) allowlistPredicate(column string) (string, []any) {
	if len(v.allowlist) == 0 {
		return "1 = 0", nil
	}
	var predicate strings.Builder
	predicate.WriteString(column)
	predicate.WriteString(" IN (")
	args := make([]any, len(v.allowlist))
	for i, id := range v.allowlist {
		if i > 0 {
			predicate.WriteString(", ")
		}
		predicate.WriteString("?")
		args[i] = id
	}
	predicate.WriteString(")")
	return predicate.String(), args
}

// validateFilterID checks an optional query-filter identifier — a
// conversation or user ID supplied to a search, thread, or day-context
// query — against the same rawrecord-safe charset the allowlist and the
// write path enforce (store-access FR-004). An empty value is valid and
// means "no filter": the calling query treats it as absent. A malformed
// value fails the query with a validation error naming it, before any SQL
// runs, so a filter such as x' OR '1'='1 is rejected rather than
// injected. kind names the filter in the error, for example "conversation"
// or "user".
func validateFilterID(kind, id string) error {
	if id == "" {
		return nil
	}
	if !idPattern.MatchString(id) {
		return fmt.Errorf("%s filter %q does not match %s", kind, id, idCharset)
	}
	return nil
}

// readDB resolves the database handle a view query runs against, failing
// when the store has been closed since the view was constructed — the
// same closed-store rule the write path's runWriteTx enforces. Every view
// query begins here, so a view held across Close fails loudly at the
// query rather than dereferencing a retired handle.
func (v *View) readDB(op string) (*sql.DB, error) {
	if v == nil || v.store == nil || v.store.db == nil {
		return nil, fmt.Errorf("%s: store is closed", op)
	}
	return v.store.db, nil
}
