package mcpserver

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// Presenter shapes store rows into the stable JSON response surface every
// content tool returns (mcp-presentation FR-001 through FR-005): user IDs
// resolved to display names, redaction state carried without ever
// un-redacting, and permalinks built from the validated workspace URL. It
// holds no database handle — callers pass the View per response — so a
// Presenter is safe to share across responses. The response-envelope
// assembly (paging metadata and the 256 KiB result cap) composes the
// per-message output this type renders.
type Presenter struct {
	// permalinkBase is "<scheme>://<host>" of the configured workspace
	// URL, or empty for no-permalinks mode. It is derived from the parsed
	// URL only, never raw settings text, so path/query/fragment
	// components in the setting cannot inject into a permalink
	// (mcp-presentation FR-003).
	permalinkBase string
}

// NewPresenter constructs the presentation layer from the Slack workspace
// URL (mcp-presentation FR-003). An empty URL is valid and selects
// no-permalinks mode: message presentation omits the permalink field. A
// non-empty URL MUST pass pkg/config's ValidateSlackURL — https scheme,
// slack.com or *.slack.com host — and a value that fails fails
// construction, which is the startup validation the serve command
// surfaces (mcp-presentation FR-003: a malformed workspace URL must fail
// startup naming the setting and the rule). Only the parsed URL's scheme
// and host are retained.
func NewPresenter(workspaceURL string) (*Presenter, error) {
	if workspaceURL == "" {
		return &Presenter{}, nil
	}
	if err := config.ValidateSlackURL(workspaceURL); err != nil {
		return nil, fmt.Errorf("settings slackWorkspaceUrl %q: %w", workspaceURL, err)
	}
	parsed, err := url.Parse(workspaceURL)
	if err != nil {
		// Unreachable in practice — ValidateSlackURL parses first — but
		// the double parse must still fail loudly rather than guess.
		return nil, fmt.Errorf("settings slackWorkspaceUrl %q: parse: %w", workspaceURL, err)
	}
	return &Presenter{permalinkBase: parsed.Scheme + "://" + parsed.Host}, nil
}

// ResolveUserNames resolves each distinct user ID in userIDs to a display
// name through View.GetUser (mcp-presentation FR-001). Resolution is
// batched per response — each distinct ID is looked up once, not once per
// message — and never fails: an unknown user (no users row) or a failed
// lookup (store error) renders as the raw ID, so one bad author never
// prevents other messages from being returned. Empty IDs are skipped; a
// message with no author never consults the map. The returned map carries
// an entry for every non-empty input ID, resolved or not.
func (p *Presenter) ResolveUserNames(v *store.View, userIDs []string) map[string]string {
	names := make(map[string]string, len(userIDs))
	for _, id := range userIDs {
		if id == "" {
			continue
		}
		if _, seen := names[id]; seen {
			continue
		}
		user, err := v.GetUser(id)
		if err != nil || user == nil {
			// Degradation, not failure (FR-001): the raw ID is the
			// render for both the unknown user and the failed lookup.
			names[id] = id
			continue
		}
		names[id] = user.DisplayName
	}
	return names
}

// PresentedAuthor is the author block of a presented message
// (mcp-presentation FR-001): the raw user ID alongside the resolved
// display name, so consumers can correlate archive rows with Slack
// identities. A display name equal to the ID is the not-resolved render.
type PresentedAuthor struct {
	// ID is the raw Slack user ID of the message author, empty for
	// bot_id-only messages that carry no user.
	ID string `json:"id"`

	// DisplayName is the author's resolved display name, or the raw ID
	// when resolution found no user. It is empty only when the message
	// carries no user ID at all. The name is Slack-authored untrusted
	// content, so presentation sanitizes it under the same rules as
	// message text (mcp-untrusted-content FR-001 through FR-003) — one
	// whose every codepoint the blocklist removes degrades to the raw
	// ID rather than rendering empty.
	DisplayName string `json:"display_name"`
}

// PresentedMessage is one message as every content tool response carries
// it (mcp-presentation FR-002 and FR-005): identity, author, text,
// redaction state, and permalink — only the defined post-redaction shape.
// The raw record blob and pre-redaction fields are structurally absent:
// the type has no field that could carry them, so the response can never
// un-redact or leak the pre-redaction payload.
type PresentedMessage struct {
	// ConversationID is the Slack conversation the message belongs to.
	ConversationID string `json:"conversation_id"`

	// TS is the message's canonical Slack timestamp.
	TS string `json:"ts"`

	// ThreadTS is the parent message's TS for thread replies, and nil
	// for top-level messages.
	ThreadTS *string `json:"thread_ts"`

	// Author is the message's author block: raw ID plus resolved
	// display name.
	Author PresentedAuthor `json:"author"`

	// Text is the store's post-redaction text — the placeholder when
	// the message was redacted — never the pre-redaction original,
	// rendered in its untrusted form (mcp-untrusted-content FR-001
	// through FR-004): sanitized, capped at 8 KiB, and wrapped in the
	// untrusted-content delimiters. A message whose stored text is nil
	// presents as empty content inside the delimiters.
	Text string `json:"text"`

	// Redacted reports whether the message's text was redacted.
	Redacted bool `json:"redacted"`

	// RedactionCategories lists the categories that triggered the
	// redaction. It is nil — and omitted from the JSON — for
	// unredacted messages, which MUST NOT carry categories (FR-002).
	RedactionCategories []string `json:"redaction_categories,omitempty"`

	// Permalink is the Slack permalink for the message, built from the
	// workspace URL's parsed scheme and host. It is empty — and
	// omitted from the JSON — in no-permalinks mode (FR-003).
	Permalink string `json:"permalink,omitempty"`

	// ReplyCount carries the context listing's reply count for
	// top-level messages (store-queries FR-005); it is nil — and
	// omitted from the JSON — for search results and thread items,
	// which have no count. Additive per FR-005's compatibility rule.
	ReplyCount *int `json:"reply_count,omitempty"`
}

// Pagination is the paging metadata every paged response carries
// (mcp-presentation FR-004): whether more rows exist beyond this page and
// the offset at which the next page begins, so an agent pages without
// guessing. When HasMore is false, NextOffset carries no meaning and
// reads zero.
type Pagination struct {
	// HasMore reports whether rows exist beyond this page.
	HasMore bool `json:"has_more"`

	// NextOffset is the offset that fetches the page after this one.
	// It advances only past the rows actually returned.
	NextOffset int `json:"next_offset"`
}

// SearchResponse is the envelope of the search_messages tool
// (mcp-presentation FR-005): the page of presented messages plus paging
// metadata.
type SearchResponse struct {
	// Messages is the page of matching messages, presented per message.
	Messages []PresentedMessage `json:"messages"`

	// Pagination describes this page and how to fetch the next.
	Pagination Pagination `json:"pagination"`
}

// ContextResponse is the envelope of the get_context tool
// (mcp-presentation FR-005): the page of presented context items — each
// carrying the additive reply_count — plus paging metadata. It shares
// SearchResponse's shape so consumers read both tools uniformly.
type ContextResponse struct {
	// Messages is the page of context items, presented per message.
	Messages []PresentedMessage `json:"messages"`

	// Pagination describes this page and how to fetch the next.
	Pagination Pagination `json:"pagination"`
}

// ThreadResponse is the envelope of the get_thread tool
// (mcp-presentation FR-005): the whole parent message plus the paged
// slice of replies, each presented per message.
type ThreadResponse struct {
	// Parent is the thread's top-level message, presented whole.
	Parent PresentedMessage `json:"parent"`

	// Replies is the page of the thread's replies in ts-ascending
	// order, presented per message.
	Replies []PresentedMessage `json:"replies"`

	// Pagination describes the replies page and how to fetch the next.
	Pagination Pagination `json:"pagination"`
}

// PresentedSearchResult is one semantic_search hit: the presented message
// — identical per-message rendering to search_messages (untrusted-content
// pipeline, author names, permalinks, redaction state) — plus the
// additive similarity score (009 contracts/semantic-search.md). Embedding
// PresentedMessage keeps the result's JSON the message shape with one
// added field, so consumers read both tools' results uniformly.
type PresentedSearchResult struct {
	PresentedMessage

	// Score is the hit's cosine similarity — the dot product of the
	// L2-normalized query and document vectors, in [-1, 1]; higher is
	// more similar. The scan's deterministic ordering (descending score,
	// ascending message-id tie-break) is preserved as given.
	Score float64 `json:"score"`
}

// SemanticSearchResponse is the envelope of the semantic_search tool
// (009 contracts/semantic-search.md): the ranked page of presented hits
// plus paging metadata, sharing SearchResponse's shape so consumers page
// both tools uniformly. The envelope carries no total count — like
// search_messages, has_more comes from the one-row probe and next_offset
// advances only past the rows actually returned.
type SemanticSearchResponse struct {
	// Results is the page of hits, most-similar first.
	Results []PresentedSearchResult `json:"results"`

	// Pagination describes this page and how to fetch the next.
	Pagination Pagination `json:"pagination"`
}

// PresentMessage renders one store message as a PresentedMessage
// (mcp-presentation FR-002 and FR-003) using the response's resolved
// display names. Redaction state and categories pass through from the
// store unchanged — the store never un-redacts, and neither does the
// presentation. The message's text is Slack-authored untrusted content,
// so it renders through the untrusted-content pipeline
// (mcp-untrusted-content FR-001 through FR-004): sanitized, capped, and
// delimited, with a redaction placeholder framed identically to
// unredacted text. The author's display name receives the same
// sanitization. The permalink is omitted when the Presenter has no
// workspace URL.
func (p *Presenter) PresentMessage(m store.Message, names map[string]string) PresentedMessage {
	var author PresentedAuthor
	if m.UserID != nil {
		author.ID = *m.UserID
		// An ID absent from the map renders as the raw ID (FR-001):
		// unknown users and failed lookups degrade to the identifier.
		// The display name is untrusted Slack content
		// (mcp-untrusted-content FR-001), so it is sanitized under the
		// same rules as message text — one whose every codepoint the
		// blocklist removes degrades to the raw ID like any other
		// empty render.
		name := sanitizeUntrustedString(names[author.ID])
		if name == "" {
			name = author.ID
		}
		author.DisplayName = name
	}
	var rawText string
	if m.Text != nil {
		rawText = *m.Text
	}
	// Message text is untrusted Slack content (mcp-untrusted-content
	// FR-001): sanitized, capped, and delimited — the redaction
	// placeholder included, so delimiting never depends on content and
	// redaction markers cannot be forged by message bodies.
	text := formatUntrustedText(rawText)
	categories := m.RedactionCategories
	if !m.Redacted {
		// An unredacted message MUST NOT carry categories (FR-002); the
		// store's JSON decode may hand back an empty non-nil slice, so
		// the presentation normalizes it to nil, which the JSON tag
		// omits.
		categories = nil
	}
	return PresentedMessage{
		ConversationID:      m.ConversationID,
		TS:                  m.TS,
		ThreadTS:            m.ThreadTS,
		Author:              author,
		Text:                text,
		Redacted:            m.Redacted,
		RedactionCategories: categories,
		Permalink:           p.buildPermalink(m.ConversationID, m.TS),
	}
}

// PresentContextItem renders one context-listing item — a top-level
// message plus its whole-thread reply count (store-queries FR-005) — as a
// PresentedMessage carrying the additive reply_count field.
func (p *Presenter) PresentContextItem(item store.DayContextItem, names map[string]string) PresentedMessage {
	presented := p.PresentMessage(item.Message, names)
	replyCount := item.ReplyCount
	presented.ReplyCount = &replyCount
	return presented
}

// formatUntrustedText runs the full untrusted-content pipeline over one
// message's stored text (mcp-untrusted-content FR-001 through FR-004, in
// the order the requirements fix): sanitize invalid UTF-8, control
// characters, and bidi/zero-width codepoints; truncate to the per-message
// byte cap on rune boundaries, appending the truncation marker; break
// inner closing-delimiter substrings; and wrap in the delimiters.
// Sanitizing before delimiting keeps control characters away from the
// framing itself, truncating before delimiting keeps the marker inside
// the trusted frame, and escaping last keeps the outer delimiters the
// sole parseable boundary.
func formatUntrustedText(raw string) string {
	text := sanitizeUntrustedString(raw)
	text, truncated := truncateToBytes(text, maxMessageBytes)
	if truncated {
		text += truncationMarker
	}
	return wrapDelimited(escapeClosingDelimiter(text))
}

// buildPermalink renders the Slack permalink for (conversationID, ts) in
// Slack's https://<workspace>.slack.com/archives/<conv>/p<ts> form with
// the canonical ts stripped of its dot (mcp-presentation FR-003). It is
// built from the Presenter's parsed scheme+host base only — never raw
// settings text — and returns the empty string, which the JSON tags
// omit, in no-permalinks mode.
func (p *Presenter) buildPermalink(conversationID, ts string) string {
	if p.permalinkBase == "" {
		return ""
	}
	return p.permalinkBase + "/archives/" + conversationID + "/p" + strings.ReplaceAll(ts, ".", "")
}

// The paging contract every paged presentation shares (mcp-presentation
// FR-004). pkg/store resolves its own queries through the same numbers
// (store-queries FR-001), so this layer mirrors the values here rather
// than importing the store's unexported constants: the numbers are fixed
// by both capabilities' specs, and changing either is a deliberate
// contract change, never a silent refactor.
const (
	// defaultPageLimit is the page size a paged tool resolves to when the
	// caller supplies zero or a negative limit.
	defaultPageLimit = 50

	// maxPageLimit is the largest page size a paged tool serves; larger
	// requests clamp to it.
	maxPageLimit = 200

	// maxPageOffset is the largest offset a paged tool serves. A larger
	// offset is not clamped but refused — the response carries zero rows
	// without error and reports no further pages — because a consumer
	// needing deeper access refines the query with filters instead of
	// paging past the cap.
	maxPageOffset = 10000

	// maxResponseBytes is the serialized-JSON ceiling of one tool
	// response (mcp-presentation FR-004): 256 KiB. The response
	// assemblies measure the exact bytes encoding/json produces for a
	// candidate envelope — pagination metadata included — and truncate
	// to whole messages to stay under it, with one consented exception:
	// fitPage's minimum-progress rule lets a lone oversized message
	// exceed the cap so a non-empty page never renders empty.
	maxResponseBytes = 262_144
)

// normalizePage resolves the paging window every paged tool shares
// (mcp-presentation FR-004), mirroring pkg/store's shared paging contract:
// a zero or negative limit resolves to defaultPageLimit, a limit above
// maxPageLimit clamps to it, a negative offset resolves to 0, and an
// offset above maxPageOffset cannot be served — servable reports false so
// the caller returns an empty page without error rather than scanning
// unbounded. Handlers call this before querying the View so a refused
// window never reaches the store; the response assemblies apply the same
// resolution defensively. The resolution is idempotent, so raw tool inputs
// and already-normalized values are equally correct, and the returned
// window is meaningful only when servable is true.
func normalizePage(limit, offset int) (int, int, bool) {
	if limit <= 0 {
		limit = defaultPageLimit
	} else if limit > maxPageLimit {
		limit = maxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset, offset <= maxPageOffset
}

// PageSpec describes one paged response's window and what lies beyond it
// (mcp-presentation FR-004). Limit and Offset carry the tool's paging
// inputs, raw or already resolved through NormalizePage — the assemblies
// resolve them the same way, and the resolution is idempotent. MoreRows
// reports whether rows exist beyond the rows the caller passes in: a
// handler fetching a store-paged window reports its probe's finding, and
// a handler holding every row from Offset onward (thread replies) leaves
// it false because nothing lies beyond what it passed.
type PageSpec struct {
	// Limit is the page size: zero or negative resolves to 50, a value
	// above 200 clamps to 200.
	Limit int

	// Offset is the page position: negative resolves to 0, and a value
	// above 10,000 makes the response carry zero rows without error.
	Offset int

	// MoreRows reports whether rows exist beyond the rows the caller
	// passes to the assembly.
	MoreRows bool
}

// PresentSearch assembles the search_messages response envelope
// (mcp-presentation FR-001, FR-004, FR-005) from one fetched page of
// search results. rows are the matching messages from spec.Offset onward
// — the store pages the search itself, so a handler passes the page it
// fetched, optionally with one over-fetched row past the resolved limit,
// which the trim treats as proof of more rows; spec.MoreRows covers what
// the fetch never reached, a probe's finding. Author display names
// resolve once for the whole response — one GetUser per distinct author,
// unknown authors rendering as their raw IDs (FR-001) — and the 256 KiB
// cap then truncates the page to whole messages with paging metadata that
// advances past exactly the rows returned (FR-004). An offset above the
// paging contract's cap returns zero rows without error. The error return
// carries only the size measurement's marshal, which the plain-data
// response type cannot produce — the assembly never fails for content.
func (p *Presenter) PresentSearch(v *store.View, rows []store.Message, spec PageSpec) (*SearchResponse, error) {
	limit, offset, servable := normalizePage(spec.Limit, spec.Offset)
	if !servable {
		// The offset exceeds the paging contract's cap: zero rows, no
		// error, and no further pages to fetch (mcp-presentation FR-004).
		return &SearchResponse{Messages: []PresentedMessage{}}, nil
	}
	rows, more := trimFetched(rows, limit, spec.MoreRows)
	names := p.ResolveUserNames(v, messageAuthorIDs(rows))
	presented := make([]PresentedMessage, 0, len(rows))
	for _, m := range rows {
		presented = append(presented, p.PresentMessage(m, names))
	}
	render := func(k int) ([]byte, error) {
		return json.Marshal(&SearchResponse{
			Messages:   presented[:k],
			Pagination: pagePagination(k, len(presented), offset, more),
		})
	}
	k, err := fitPage(len(presented), render)
	if err != nil {
		return nil, fmt.Errorf("present search response: %w", err)
	}
	return &SearchResponse{
		Messages:   presented[:k],
		Pagination: pagePagination(k, len(presented), offset, more),
	}, nil
}

// PresentContext assembles the get_context response envelope
// (mcp-presentation FR-001, FR-004, FR-005) from one fetched page of
// context items — day-mode GetDayContext results or around-mode
// GetAroundTSContext results, which share the DayContextItem shape.
// items are the context rows from spec.Offset onward, optionally
// over-fetched past the resolved limit like search rows, and every item
// carries its additive reply_count. Name resolution, the 256 KiB cap, and
// the paging metadata follow PresentSearch's contract exactly; the two
// envelopes share a JSON shape so consumers read both tools uniformly.
func (p *Presenter) PresentContext(v *store.View, items []store.DayContextItem, spec PageSpec) (*ContextResponse, error) {
	limit, offset, servable := normalizePage(spec.Limit, spec.Offset)
	if !servable {
		// The offset exceeds the paging contract's cap: zero rows, no
		// error, and no further pages to fetch (mcp-presentation FR-004).
		return &ContextResponse{Messages: []PresentedMessage{}}, nil
	}
	items, more := trimFetched(items, limit, spec.MoreRows)
	names := p.ResolveUserNames(v, contextItemAuthorIDs(items))
	presented := make([]PresentedMessage, 0, len(items))
	for _, item := range items {
		presented = append(presented, p.PresentContextItem(item, names))
	}
	render := func(k int) ([]byte, error) {
		return json.Marshal(&ContextResponse{
			Messages:   presented[:k],
			Pagination: pagePagination(k, len(presented), offset, more),
		})
	}
	k, err := fitPage(len(presented), render)
	if err != nil {
		return nil, fmt.Errorf("present context response: %w", err)
	}
	return &ContextResponse{
		Messages:   presented[:k],
		Pagination: pagePagination(k, len(presented), offset, more),
	}, nil
}

// PresentThread assembles the get_thread response envelope
// (mcp-presentation FR-001, FR-002, FR-004, FR-005): the parent message
// whole — mcp-tools FR-003 exempts it from the page — plus the paged
// slice of replies. replies are the thread's non-deleted replies from
// spec.Offset onward in ts-ascending order, as GetThread returns them;
// because the store returns the whole thread, a handler typically passes
// every reply from the offset onward and lets the trim at the resolved
// limit mark the excess as more rows. The caller bounds-guards the slice
// — replies[spec.Offset:] panics once the offset passes the thread's end,
// so the handler passes nil there. The 256 KiB cap measures the whole
// serialized response, parent included: truncation drops replies, never
// the parent, and the minimum-progress rule keeps a non-empty replies
// window carrying at least one whole reply even when the parent alone
// crowds the cap, so reply paging always advances. The parent's and the
// replies' author names resolve once for the whole response.
func (p *Presenter) PresentThread(v *store.View, parent store.Message, replies []store.Message, spec PageSpec) (*ThreadResponse, error) {
	limit, offset, servable := normalizePage(spec.Limit, spec.Offset)
	var window []store.Message
	var more bool
	if servable {
		// A refused offset empties the replies page (mcp-tools FR-003)
		// while the parent still rides along, whole.
		window, more = trimFetched(replies, limit, spec.MoreRows)
	}
	authors := messageAuthorIDs(window)
	if parent.UserID != nil {
		authors = append(authors, *parent.UserID)
	}
	names := p.ResolveUserNames(v, authors)
	presentedParent := p.PresentMessage(parent, names)
	presented := make([]PresentedMessage, 0, len(window))
	for _, m := range window {
		presented = append(presented, p.PresentMessage(m, names))
	}
	render := func(k int) ([]byte, error) {
		return json.Marshal(&ThreadResponse{
			Parent:     presentedParent,
			Replies:    presented[:k],
			Pagination: pagePagination(k, len(presented), offset, more),
		})
	}
	k, err := fitPage(len(presented), render)
	if err != nil {
		return nil, fmt.Errorf("present thread response: %w", err)
	}
	return &ThreadResponse{
		Parent:     presentedParent,
		Replies:    presented[:k],
		Pagination: pagePagination(k, len(presented), offset, more),
	}, nil
}

// PresentSemanticSearch assembles the semantic_search response envelope
// (009 contracts/semantic-search.md) from one fetched page of scored
// hits. messages and scores are parallel — messages[i]'s similarity is
// scores[i], the invariant the handler establishes when it pairs
// hydrated rows with their scan scores, and a length mismatch is a
// caller bug that fails the assembly rather than silently mis-pairing.
// The handler trims the page before hydrating (the probe row is scored
// by the scan but never hydrated); the trim here is the defensive
// idempotence every assembly applies, and rows over-fetched past the
// resolved limit still count as proof of more rows. Author display names
// resolve once for the whole response, the 256 KiB cap truncates to whole
// results with paging metadata that advances past exactly the rows
// returned, and an offset above the paging contract's cap returns zero
// rows without error — each following PresentSearch's contract exactly.
// The error return carries only the size measurement's marshal; the
// assembly never fails for content.
func (p *Presenter) PresentSemanticSearch(v *store.View, messages []store.Message, scores []float64, spec PageSpec) (*SemanticSearchResponse, error) {
	limit, offset, servable := normalizePage(spec.Limit, spec.Offset)
	if !servable {
		// The offset exceeds the paging contract's cap: zero rows, no
		// error, and no further pages to fetch (mcp-presentation FR-004).
		return &SemanticSearchResponse{Results: []PresentedSearchResult{}}, nil
	}
	if len(messages) != len(scores) {
		return nil, fmt.Errorf("present semantic search response: %d messages paired with %d scores", len(messages), len(scores))
	}
	names := p.ResolveUserNames(v, messageAuthorIDs(messages))
	presented := make([]PresentedSearchResult, 0, len(messages))
	for i, m := range messages {
		presented = append(presented, PresentedSearchResult{
			PresentedMessage: p.PresentMessage(m, names),
			Score:            scores[i],
		})
	}
	presented, more := trimFetched(presented, limit, spec.MoreRows)
	render := func(k int) ([]byte, error) {
		return json.Marshal(&SemanticSearchResponse{
			Results:    presented[:k],
			Pagination: pagePagination(k, len(presented), offset, more),
		})
	}
	k, err := fitPage(len(presented), render)
	if err != nil {
		return nil, fmt.Errorf("present semantic search response: %w", err)
	}
	return &SemanticSearchResponse{
		Results:    presented[:k],
		Pagination: pagePagination(k, len(presented), offset, more),
	}, nil
}

// trimFetched resolves the effective page and beyond-page signal from a
// fetched window (mcp-presentation FR-004): rows longer than the resolved
// limit carry the caller's over-fetch — rows that exist past the page —
// so the excess is dropped and more reports it; otherwise more is the
// caller's own signal about rows the fetch never reached. Both handler
// patterns flow through the one rule: a store-paged handler over-fetches
// by one row to prove more, and a thread handler passes every reply from
// the offset onward so the excess past the limit is the proof.
func trimFetched[T any](rows []T, limit int, more bool) ([]T, bool) {
	if len(rows) > limit {
		return rows[:limit], true
	}
	return rows, more
}

// fitPage returns how many leading messages of a fetched page one response
// may carry under the 256 KiB serialized-JSON cap (mcp-presentation
// FR-004): the largest prefix whose rendered response measures at most
// maxResponseBytes, assembled from whole messages only — a message is
// never split. render marshals the candidate response carrying k
// presented messages, pagination included, so the cap measures exactly
// the bytes the tool returns. Rendered size grows strictly with k — one
// more message adds at least its own encoding plus a separator, far more
// than the few bytes the pagination tail can shed when has_more flips —
// so a binary search finds the boundary. The minimum-progress rule lives
// at the search's floor of one: a non-empty page always yields at least
// one whole message, so when even a single message exceeds the cap the
// response carries that one message — the cap is exceeded rather than
// returning an empty page — and the paging metadata advances past it. An
// empty fetched page fits zero messages by definition.
func fitPage(fetched int, render func(k int) ([]byte, error)) (int, error) {
	if fetched == 0 {
		return 0, nil
	}
	full, err := render(fetched)
	if err != nil {
		return 0, err
	}
	if len(full) <= maxResponseBytes {
		return fetched, nil
	}
	// The full page overflows the cap. Find the largest prefix in
	// [1, fetched-1] whose response fits; the floor of one is the
	// minimum-progress page when nothing fits at all.
	lo, hi := 1, fetched-1
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		blob, err := render(mid)
		if err != nil {
			return 0, err
		}
		if len(blob) <= maxResponseBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo, nil
}

// pagePagination computes the paging metadata of a response that returns
// the first returned rows of the fetched page (mcp-presentation FR-004):
// has_more reports whether rows exist beyond the response — messages the
// cap truncated out, or rows the fetch never reached — and next_offset
// advances only past the rows actually returned, so an agent pages
// without guessing and never re-fetches a row it has seen. When no rows
// remain beyond the page, HasMore is false and NextOffset reads zero:
// there is no next page to name.
func pagePagination(returned, fetched, offset int, more bool) Pagination {
	if returned < fetched || more {
		return Pagination{HasMore: true, NextOffset: offset + returned}
	}
	return Pagination{}
}

// messageAuthorIDs collects the non-nil author IDs of a page of messages —
// the batched input the response assemblies resolve per response
// (mcp-presentation FR-001). Duplicate IDs pass through; ResolveUserNames
// owns distinctness.
func messageAuthorIDs(messages []store.Message) []string {
	ids := make([]string, 0, len(messages))
	for _, m := range messages {
		if m.UserID != nil {
			ids = append(ids, *m.UserID)
		}
	}
	return ids
}

// contextItemAuthorIDs collects the non-nil author IDs of a context
// listing's items — the batched input PresentContext resolves per
// response (mcp-presentation FR-001). DayContextItem embeds Message, so
// the collection mirrors messageAuthorIDs over the item shape; the two
// helpers stay separate because Go generics cannot constrain an embedded
// field.
func contextItemAuthorIDs(items []store.DayContextItem) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if item.UserID != nil {
			ids = append(ids, *item.UserID)
		}
	}
	return ids
}
