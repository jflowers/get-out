package store

import (
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// Reaction is an emoji reaction on a Slack message. It is an alias for the
// slackapi type so the Slack wire shape is defined exactly once
// (sqlite-fts5-schema-and-queries design decision 14), the same aliasing
// pattern pkg/rawrecord uses for the record contract.
type Reaction = slackapi.Reaction

// File is the metadata of a file uploaded to Slack: identifiers, name,
// mimetype, size, and URLs. It is an alias for the slackapi type; like the
// raw record contract, the store carries file metadata only, never file
// bodies or content.
type File = slackapi.File

// Attachment is a rich Slack attachment such as a link unfurl. It is an
// alias for the slackapi type so the Slack wire shape is defined exactly
// once.
type Attachment = slackapi.Attachment

// Edited is the edit metadata of a Slack message. It is an alias for the
// slackapi type so the Slack wire shape is defined exactly once.
type Edited = slackapi.Edited

// Message is a message row as every message query returns it: search
// results, thread parents and replies, and day-context items share the
// shape. It carries the fields store-queries FR-001 and FR-009 mandate —
// identity, post-redaction text, and redaction state — plus the Slack
// metadata the schema stores as JSON columns. It is shaped for the MCP
// tools rather than mirroring rawrecord.MessageRecord wholesale (design
// decision 14): provenance (collected_at, collector_host, content_sha256)
// and the raw blob stay off the read surface.
type Message struct {
	// ConversationID is the Slack conversation the message belongs to,
	// matching ^[A-Z0-9]+$.
	ConversationID string `json:"conversation_id"`

	// TS is the message's own Slack timestamp in canonical
	// seconds.microseconds text, in which lexicographic order is
	// chronological order (design decision 5).
	TS string `json:"ts"`

	// ThreadTS is the parent message's TS for thread replies, and nil for
	// top-level messages; a pointer keeps the reply/top-level distinction
	// the schema's nullable column carries.
	ThreadTS *string `json:"thread_ts"`

	// UserID is the Slack user ID of the message author, or nil for
	// bot_id-only messages that carry no user.
	UserID *string `json:"user_id"`

	// Text is the message's post-redaction text, or nil when the source
	// message carries none. The store does not un-redact (store-queries
	// FR-009): a redacted message returns the placeholder the record
	// carries, never the original content.
	Text *string `json:"text"`

	// Redacted reports whether the message's text was redacted.
	Redacted bool `json:"redacted"`

	// RedactionCategories lists the sensitivity categories that triggered
	// the redaction, decoded from the redaction_categories JSON column; it
	// is empty for unredacted messages, which report no categories
	// (store-queries FR-009).
	RedactionCategories []string `json:"redaction_categories"`

	// Edited is the Slack edit metadata, or nil for never-edited messages.
	Edited *Edited `json:"edited"`

	// Reactions are the emoji reactions on the message, decoded from the
	// reactions JSON column.
	Reactions []Reaction `json:"reactions"`

	// Files are the metadata of the files attached to the message —
	// never file bodies or content — decoded from the files JSON column.
	Files []File `json:"files"`

	// Attachments are the message's rich attachments, such as link
	// unfurls, decoded from the attachments JSON column.
	Attachments []Attachment `json:"attachments"`
}

// Thread is a Slack thread as thread retrieval returns it (store-queries
// FR-004): the parent message plus every reply whose thread_ts equals the
// parent's ts, ordered by TS ascending regardless of which UTC day the
// replies were posted on. Deleted messages never appear in either part;
// exclusion is a query-time rule, not a property of the type.
type Thread struct {
	// Parent is the thread's top-level message.
	Parent Message `json:"parent"`

	// Replies are the thread's non-deleted replies, ordered by TS
	// ascending.
	Replies []Message `json:"replies"`
}

// Conversation is a Slack conversation known to the store, as the
// conversation listing returns it (store-queries FR-007). It is a
// store-local projection rather than an alias: slackapi.Conversation's
// wire shape carries many fields the archive never collects, so the shapes
// do not match and design decision 14's aliasing rule does not apply.
type Conversation struct {
	// ID is the Slack conversation identifier, matching ^[A-Z0-9]+$.
	ID string `json:"id"`

	// Name is the conversation's human-readable name.
	Name string `json:"name"`

	// Type is the conversation's type, carrying pkg/models.ConversationType
	// values (channel, private_channel, dm, mpim).
	Type models.ConversationType `json:"type"`

	// Members is the conversation's member list as an array of user IDs,
	// decoded from the members JSON column.
	Members []string `json:"members"`
}

// User is a Slack user known to the store, as user retrieval returns it
// (store-queries FR-006). Like Conversation it is a store-local projection
// rather than an alias — slackapi.User's wire shape is far richer than the
// five columns the archive keeps — and it is workspace-level metadata
// deliberately not filtered by a view's conversation allowlist (design
// decision 10).
type User struct {
	// ID is the Slack user identifier, matching ^[A-Z0-9]+$.
	ID string `json:"id"`

	// DisplayName is the user's preferred display name.
	DisplayName string `json:"display_name"`

	// RealName is the user's real name.
	RealName string `json:"real_name"`

	// Deleted reports whether the user is deleted or deactivated.
	Deleted bool `json:"deleted"`

	// IsBot reports whether the user is a bot.
	IsBot bool `json:"is_bot"`
}

// SearchOptions carries the optional filters and paging window of a
// full-text search (store-queries FR-001). Its zero value is valid and
// means: no filters, the default page size, and the first page.
type SearchOptions struct {
	// ConversationID restricts results to one conversation. Empty means no
	// restriction. A non-empty value MUST match ^[A-Z0-9]+$ and is
	// validated before any SQL runs (store-access FR-004).
	ConversationID string `json:"conversation_id"`

	// UserID restricts results to messages authored by one user. Empty
	// means no restriction. A non-empty value MUST match ^[A-Z0-9]+$ and is
	// validated like ConversationID.
	UserID string `json:"user_id"`

	// Since is the inclusive lower time bound: a message matches when its
	// ts is at or after it. Empty means unbounded. The value is canonical
	// Slack seconds.microseconds text, compared lexicographically — which
	// is chronological order on the canonical form (design decision 5). A
	// non-empty value MUST match that canonical shape and is validated
	// before any SQL runs (store-access FR-004).
	Since string `json:"since"`

	// Until is the exclusive upper time bound: a message matches when its
	// ts is strictly before it, so a message whose ts equals the bound is
	// excluded while one a microsecond earlier is not. Empty means
	// unbounded. The value is canonical Slack seconds.microseconds text,
	// like Since, with the same MUST and the same validation.
	Until string `json:"until"`

	// Limit is the maximum number of results. Zero or negative resolves to
	// the default of 50; a value above 200 clamps to 200.
	Limit int `json:"limit"`

	// Offset is the number of results to skip before the page. Negative
	// resolves to 0; a value above 10000 yields no rows rather than
	// scanning unbounded.
	Offset int `json:"offset"`
}

// DayContextOptions carries the paging window of a day-context query
// (store-queries FR-005), which supports the same paging contract as
// search. Its zero value is valid and means the default page size and the
// first page. The conversation and the UTC day are explicit parameters of
// the day-context query, not options.
type DayContextOptions struct {
	// Limit is the maximum number of results. Zero or negative resolves to
	// the default of 50; a value above 200 clamps to 200.
	Limit int `json:"limit"`

	// Offset is the number of top-level messages to skip before the page.
	// Negative resolves to 0; a value above 10000 yields no rows rather
	// than scanning unbounded.
	Offset int `json:"offset"`
}

// The paging contract every paged query shares (store-queries FR-001,
// FR-005): a default and maximum page size, and a maximum offset beyond
// which a query yields no rows rather than scanning unbounded — a consumer
// needing deeper access refines the query with filters instead of paging
// past the cap.
const (
	// defaultPagingLimit is the page size a query resolves to when the
	// caller supplies zero or a negative limit.
	defaultPagingLimit = 50

	// maxPagingLimit is the largest page size a query serves; larger
	// requests clamp to it.
	maxPagingLimit = 200

	// maxPagingOffset is the largest offset a query serves. A larger
	// offset is not clamped but refused: normalizePaging reports the query
	// as not runnable so its caller returns no rows without error.
	maxPagingOffset = 10000
)

// normalizePaging resolves the paging window shared by every paged query.
// A zero or negative limit resolves to defaultPagingLimit; a limit above
// maxPagingLimit clamps to it. A negative offset resolves to 0. An offset
// above maxPagingOffset cannot be served — the query must return no rows
// without error rather than scanning unbounded — so normalizePaging
// reports false and the caller returns an empty result without running
// SQL. The returned offset is meaningful only when the boolean is true.
func normalizePaging(limit, offset int) (int, int, bool) {
	if limit <= 0 {
		limit = defaultPagingLimit
	} else if limit > maxPagingLimit {
		limit = maxPagingLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset, offset <= maxPagingOffset
}
