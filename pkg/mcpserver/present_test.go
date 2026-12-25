package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jflowers/get-out/pkg/store"
)

// This file is the presentation-layer test surface task 4.1 names
// (openspec/changes/pkg-mcpserver-get-out-serve-read-only-mc): constructor
// and workspace-URL validation, name resolution, redaction marking,
// permalinks, the shared paging contract, the 256 KiB response cap across
// all three envelope assemblies, and the stable JSON response shape.

// presenterFixture opens the shared fixture with an allowlist admitting
// ConvA, the conversation every presenter surface test reads.
func presenterFixture(t *testing.T) (*Fixture, *store.View) {
	t.Helper()
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)
	return f, v
}

// searchOne finds the single search hit at ts within conversationID, so
// each test pins the exact fixture message it presents.
func searchOne(t *testing.T, v *store.View, term, conversationID, ts string) store.Message {
	t.Helper()
	messages, err := v.Search(term, store.SearchOptions{ConversationID: conversationID})
	if err != nil {
		t.Fatalf("search %q: %v", term, err)
	}
	for _, m := range messages {
		if m.TS == ts {
			return m
		}
	}
	t.Fatalf("search %q: no hit at ts %s in %s (got %d hits)", term, ts, conversationID, len(messages))
	return store.Message{}
}

// TestNewPresenter_WorkspaceURLValidation covers the constructor's three
// modes (mcp-presentation FR-003): empty is valid no-permalinks mode, a
// valid URL is retained, and an invalid non-empty URL fails construction
// naming the setting — the startup-validation entry serve calls.
func TestNewPresenter_WorkspaceURLValidation(t *testing.T) {
	t.Run("empty URL is valid no-permalinks mode", func(t *testing.T) {
		p, err := NewPresenter("")
		if err != nil {
			t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
		}
		if got := p.buildPermalink(fixtureConvA, fixturePlainTS); got != "" {
			t.Errorf("permalink in no-permalinks mode = %q, want empty", got)
		}
	})
	t.Run("valid URL is accepted", func(t *testing.T) {
		p, err := NewPresenter("https://acme.slack.com")
		if err != nil {
			t.Fatalf("NewPresenter valid URL error = %v, want nil", err)
		}
		if p.permalinkBase != "https://acme.slack.com" {
			t.Errorf("permalinkBase = %q, want https://acme.slack.com", p.permalinkBase)
		}
	})
	t.Run("wrong scheme fails naming the setting", func(t *testing.T) {
		_, err := NewPresenter("http://evil.example.com")
		if err == nil {
			t.Fatal("NewPresenter(http://evil.example.com) error = nil, want error")
		}
		if !strings.Contains(err.Error(), "slackWorkspaceUrl") {
			t.Errorf("error %q does not name the slackWorkspaceUrl setting", err)
		}
		if !strings.Contains(err.Error(), "https") {
			t.Errorf("error %q does not carry the validation rule", err)
		}
	})
	t.Run("non-slack host fails", func(t *testing.T) {
		if _, err := NewPresenter("https://example.com"); err == nil {
			t.Fatal("NewPresenter(https://example.com) error = nil, want error")
		}
	})
}

// TestPresenter_ResolveUserNames_Degradation covers mcp-presentation
// FR-001: known IDs resolve to display names, unknown IDs and failed
// lookups render as the raw ID, resolution never errors, and duplicate
// IDs are batched to a single lookup each.
func TestPresenter_ResolveUserNames_Degradation(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	names := p.ResolveUserNames(v, []string{
		f.UserAda, f.UserGhost, f.UserAda, f.UserGhost, "",
	})
	if len(names) != 2 {
		t.Errorf("resolved map has %d entries, want 2 (distinct IDs only, empty skipped)", len(names))
	}
	if names[f.UserAda] != "ada" {
		t.Errorf("display name for %s = %q, want ada", f.UserAda, names[f.UserAda])
	}
	if names[f.UserGhost] != f.UserGhost {
		t.Errorf("display name for unknown %s = %q, want the raw ID", f.UserGhost, names[f.UserGhost])
	}

	// A failed lookup (store closed since the view was constructed)
	// degrades to the raw ID too — resolution never fails the tool.
	s, v2 := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	degraded := p.ResolveUserNames(v2, []string{f.UserGrace})
	if degraded[f.UserGrace] != f.UserGrace {
		t.Errorf("display name after failed lookup = %q, want the raw ID %s", degraded[f.UserGrace], f.UserGrace)
	}
}

// TestPresenter_PresentMessage_RedactionMarking covers mcp-presentation
// FR-002: a redacted message carries redacted true, the triggering
// categories, and the store's placeholder text; an unredacted message
// carries redacted false and no categories.
func TestPresenter_PresentMessage_RedactionMarking(t *testing.T) {
	f, v := presenterFixture(t)
	p, _ := NewPresenter("")
	names := p.ResolveUserNames(v, []string{f.UserAda, f.UserGrace})

	redacted := p.PresentMessage(searchOne(t, v, f.TermRedacted, f.ConvA, f.RedactedTS), names)
	if !redacted.Redacted {
		t.Error("Redacted = false for the redacted message, want true")
	}
	if len(redacted.RedactionCategories) != 2 ||
		redacted.RedactionCategories[0] != "hr" || redacted.RedactionCategories[1] != "legal" {
		t.Errorf("RedactionCategories = %v, want [hr legal]", redacted.RedactionCategories)
	}
	// The placeholder is untrusted-content like any other text
	// (mcp-presentation FR-002's modification): sanitized and delimited,
	// so redaction markers cannot be forged by message content.
	if redacted.Text != untrustedFramed(fixtureRedactedPlaceholder) {
		t.Errorf("Text = %q, want the store placeholder %q framed", redacted.Text, fixtureRedactedPlaceholder)
	}

	plain := p.PresentMessage(searchOne(t, v, f.TermPlain, f.ConvA, f.PlainTS), names)
	if plain.Redacted {
		t.Error("Redacted = true for the unredacted message, want false")
	}
	if plain.RedactionCategories != nil {
		t.Errorf("RedactionCategories = %v for unredacted message, want nil", plain.RedactionCategories)
	}
	if !strings.Contains(plain.Text, "alpha kickoff") {
		t.Errorf("Text = %q, want the stored post-redaction text", plain.Text)
	}
}

// TestPresenter_PresentMessage_UntrustedPayloads covers
// mcp-untrusted-content FR-001 through FR-004 through the presenter over
// DB-seeded hostile payloads (task 3.1): every payload message — a
// prompt-injection imperative, every blocklisted bidi/zero-width/control
// codepoint, invalid UTF-8, and embedded delimiter strings — renders as
// its exact sanitized body between the delimiters, the presented text is
// valid UTF-8, and the outer framing stays the sole parseable boundary
// with exactly one unescaped closing delimiter, so payload text never
// appears outside the framing.
func TestPresenter_PresentMessage_UntrustedPayloads(t *testing.T) {
	f := SeedFixtureDB(t)
	seedUntrustedPayloads(t, f)
	_, v := f.OpenView(t, fixtureConvU)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}
	names := p.ResolveUserNames(v, []string{f.UserAda})

	for _, tc := range untrustedPayloadCases() {
		t.Run(tc.term, func(t *testing.T) {
			results, err := v.Search(tc.term, store.SearchOptions{ConversationID: fixtureConvU})
			if err != nil {
				t.Fatalf("search %q: %v", tc.term, err)
			}
			if len(results) != 1 || results[0].TS != tc.ts {
				t.Fatalf("search %q = %d results, want exactly the payload message at %s", tc.term, len(results), tc.ts)
			}
			presented := p.PresentMessage(results[0], names)
			if want := untrustedFramed(tc.body); presented.Text != want {
				t.Errorf("text = %q, want the exact sanitized body framed:\n%q", presented.Text, want)
			}
			if !utf8.ValidString(presented.Text) {
				t.Error("presented text is not valid UTF-8")
			}
			if n := strings.Count(presented.Text, "<<< end untrusted Slack content >>>"); n != 1 {
				t.Errorf("unescaped closing delimiter appears %d times, want exactly the outer 1", n)
			}
		})
	}
}

// TestPresenter_PresentMessage_PerMessageCap covers
// mcp-untrusted-content FR-004 through the presenter (task 3.2): an
// oversized message truncates to 8,192 content bytes with the truncation
// marker inside the delimiters, truncation never splits a multi-byte
// emoji — kept whole when it fits, dropped whole when it does not — and
// a within-limit message carries no marker.
func TestPresenter_PresentMessage_PerMessageCap(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}
	names := p.ResolveUserNames(v, []string{f.UserAda})

	present := func(text string) string {
		t.Helper()
		return p.PresentMessage(store.Message{
			ConversationID: f.ConvA,
			TS:             fixturePlainTS,
			UserID:         &f.UserAda,
			Text:           &text,
		}, names).Text
	}

	t.Run("oversized message truncates with the marker inside the delimiters", func(t *testing.T) {
		got := present(strings.Repeat("x", 20000))
		want := untrustedFramed(strings.Repeat("x", maxMessageBytes) + " [truncated]")
		if got != want {
			t.Errorf("text = %d bytes, want the %d content bytes plus the truncation marker framed", len(got), maxMessageBytes)
		}
		if n := strings.Count(got, " [truncated]"); n != 1 {
			t.Errorf("truncation marker appears %d times, want exactly 1", n)
		}
	})
	t.Run("truncation keeps a fitting multi-byte emoji whole", func(t *testing.T) {
		// 8,188 ASCII bytes plus one 4-byte emoji = exactly the
		// 8,192-byte cap, so nothing is truncated.
		got := present(strings.Repeat("x", 8188) + "\U0001F600")
		want := untrustedFramed(strings.Repeat("x", 8188) + "\U0001F600")
		if got != want {
			t.Errorf("text = %d bytes, want the emoji kept whole with no marker", len(got))
		}
	})
	t.Run("truncation drops a non-fitting multi-byte emoji whole", func(t *testing.T) {
		// 8,190 ASCII bytes plus the 4-byte emoji would split the emoji
		// at the byte cap; the rune boundary keeps the output valid
		// UTF-8 by dropping the emoji whole.
		got := present(strings.Repeat("x", 8190) + "\U0001F600")
		want := untrustedFramed(strings.Repeat("x", 8190) + " [truncated]")
		if got != want {
			t.Errorf("text = %d bytes, want the 8190 whole ASCII bytes, the emoji dropped unsplit, and the marker", len(got))
		}
		if !utf8.ValidString(got) {
			t.Error("truncated text is not valid UTF-8")
		}
	})
	t.Run("within-limit message carries no marker", func(t *testing.T) {
		got := present(strings.Repeat("x", 100))
		if want := untrustedFramed(strings.Repeat("x", 100)); got != want {
			t.Errorf("text = %q, want the 100 bytes untouched with no marker", got)
		}
		if strings.Contains(got, " [truncated]") {
			t.Error("within-limit text carries the truncation marker, want none")
		}
	})
}

// TestPresenter_PresentMessage_AuthorBlock covers mcp-presentation
// FR-001's response fields: the author block carries the raw user ID
// alongside the resolved display name, and an unmapped author's display
// name renders as the raw ID.
func TestPresenter_PresentMessage_AuthorBlock(t *testing.T) {
	f, v := presenterFixture(t)
	p, _ := NewPresenter("")
	names := p.ResolveUserNames(v, []string{f.UserAda, f.UserGhost})

	plain := p.PresentMessage(searchOne(t, v, f.TermPlain, f.ConvA, f.PlainTS), names)
	if plain.Author.ID != f.UserAda || plain.Author.DisplayName != "ada" {
		t.Errorf("Author = {%s %s}, want {%s ada}", plain.Author.ID, plain.Author.DisplayName, f.UserAda)
	}

	thread, err := v.GetThread(f.ConvA, f.ThreadParentTS)
	if err != nil {
		t.Fatalf("get thread %s: %v", f.ThreadParentTS, err)
	}
	var ghost store.Message
	for _, reply := range thread.Replies {
		if reply.TS == f.ThreadGhostReplyTS {
			ghost = reply
		}
	}
	if ghost.TS == "" {
		t.Fatalf("ghost reply %s not found in thread", f.ThreadGhostReplyTS)
	}
	presentedGhost := p.PresentMessage(ghost, names)
	if presentedGhost.Author.ID != f.UserGhost || presentedGhost.Author.DisplayName != f.UserGhost {
		t.Errorf("Author = {%s %s}, want the raw ID twice for the unmapped author",
			presentedGhost.Author.ID, presentedGhost.Author.DisplayName)
	}
}

// TestPresenter_PresentMessage_Permalink covers mcp-presentation FR-003:
// with a workspace URL the permalink follows Slack's
// archives/<conv>/p<ts-without-dot> form built from the parsed scheme and
// host, and in no-permalinks mode the field is omitted rather than
// malformed.
func TestPresenter_PresentMessage_Permalink(t *testing.T) {
	f, v := presenterFixture(t)
	names := map[string]string{f.UserAda: "ada"}
	plain := searchOne(t, v, f.TermPlain, f.ConvA, f.PlainTS)

	t.Run("present with workspace URL", func(t *testing.T) {
		p, err := NewPresenter("https://acme.slack.com/some/path?x=1#frag")
		if err != nil {
			t.Fatalf("NewPresenter error = %v, want nil", err)
		}
		presented := p.PresentMessage(plain, names)
		want := "https://acme.slack.com/archives/C06SERVA/p1796115600000001"
		if presented.Permalink != want {
			t.Errorf("Permalink = %q, want %q (parsed scheme+host only, ts without the dot)",
				presented.Permalink, want)
		}
	})

	t.Run("absent without workspace URL", func(t *testing.T) {
		p, _ := NewPresenter("")
		presented := p.PresentMessage(plain, names)
		if presented.Permalink != "" {
			t.Errorf("Permalink = %q in no-permalinks mode, want empty", presented.Permalink)
		}
		body, err := json.Marshal(presented)
		if err != nil {
			t.Fatalf("marshal presented message: %v", err)
		}
		if strings.Contains(string(body), "permalink") {
			t.Errorf("JSON %s carries a permalink field, want it omitted", body)
		}
	})
}

// TestPresenter_PresentContextItem_ReplyCount covers the additive
// reply_count field the context listing carries (store-queries FR-005):
// the day-context item at the thread parent reports the thread's
// non-deleted reply count, and a plain presented message omits the field.
func TestPresenter_PresentContextItem_ReplyCount(t *testing.T) {
	f, v := presenterFixture(t)
	p, _ := NewPresenter("")
	names := map[string]string{f.UserAda: "ada"}

	items, err := v.GetDayContext(f.ConvA, f.Day1, store.DayContextOptions{})
	if err != nil {
		t.Fatalf("get day context %s: %v", f.Day1, err)
	}
	var parentItem store.DayContextItem
	for _, item := range items {
		if item.TS == f.ThreadParentTS {
			parentItem = item
		}
	}
	if parentItem.TS == "" {
		t.Fatalf("thread parent %s not found in day context", f.ThreadParentTS)
	}
	presented := p.PresentContextItem(parentItem, names)
	if presented.ReplyCount == nil || *presented.ReplyCount != 4 {
		t.Errorf("ReplyCount = %v, want 4 (the thread's non-deleted replies)", presented.ReplyCount)
	}

	plain := p.PresentMessage(searchOne(t, v, f.TermPlain, f.ConvA, f.PlainTS), names)
	if plain.ReplyCount != nil {
		t.Errorf("ReplyCount = %v on a search-shaped message, want nil", *plain.ReplyCount)
	}
}

// TestPresenter_ResponseEnvelopeJSONShape covers mcp-presentation FR-005's
// stable field names: the envelope structs serialize with the exact JSON
// keys the tool contract asserts — messages/pagination, parent/replies,
// has_more/next_offset, and the per-message field set.
func TestPresenter_ResponseEnvelopeJSONShape(t *testing.T) {
	threadTS := "1796129100.000009"
	message := PresentedMessage{
		ConversationID:      fixtureConvA,
		TS:                  fixturePlainTS,
		ThreadTS:            &threadTS,
		Author:              PresentedAuthor{ID: fixtureUserAda, DisplayName: "ada"},
		Text:                "alpha kickoff",
		Redacted:            true,
		RedactionCategories: []string{"hr"},
		Permalink:           "https://acme.slack.com/archives/C06SERVA/p1796115600000001",
	}

	keys := func(t *testing.T, blob string) map[string]bool {
		t.Helper()
		var decoded map[string]any
		if err := json.Unmarshal([]byte(blob), &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", blob, err)
		}
		found := make(map[string]bool, len(decoded))
		for k := range decoded {
			found[k] = true
		}
		return found
	}

	search := SearchResponse{Messages: []PresentedMessage{message}, Pagination: Pagination{HasMore: true, NextOffset: 50}}
	searchKeys := keys(t, mustJSON(t, search))
	for _, k := range []string{"messages", "pagination"} {
		if !searchKeys[k] {
			t.Errorf("SearchResponse JSON %v lacks %q", searchKeys, k)
		}
	}

	context := ContextResponse{Messages: []PresentedMessage{message}, Pagination: Pagination{HasMore: true, NextOffset: 50}}
	contextKeys := keys(t, mustJSON(t, context))
	for _, k := range []string{"messages", "pagination"} {
		if !contextKeys[k] {
			t.Errorf("ContextResponse JSON %v lacks %q", contextKeys, k)
		}
	}

	thread := ThreadResponse{Parent: message, Replies: []PresentedMessage{message}, Pagination: Pagination{HasMore: false}}
	threadKeys := keys(t, mustJSON(t, thread))
	for _, k := range []string{"parent", "replies", "pagination"} {
		if !threadKeys[k] {
			t.Errorf("ThreadResponse JSON %v lacks %q", threadKeys, k)
		}
	}

	pagination := Pagination{HasMore: true, NextOffset: 50}
	paginationKeys := keys(t, mustJSON(t, pagination))
	for _, k := range []string{"has_more", "next_offset"} {
		if !paginationKeys[k] {
			t.Errorf("Pagination JSON %v lacks %q", paginationKeys, k)
		}
	}

	messageKeys := keys(t, mustJSON(t, message))
	for _, k := range []string{"conversation_id", "ts", "thread_ts", "author", "text", "redacted", "redaction_categories", "permalink"} {
		if !messageKeys[k] {
			t.Errorf("PresentedMessage JSON %v lacks %q", messageKeys, k)
		}
	}

	unredacted := PresentedMessage{ConversationID: fixtureConvA, TS: fixturePlainTS, Author: PresentedAuthor{ID: fixtureUserAda, DisplayName: "ada"}}
	unredactedKeys := keys(t, mustJSON(t, unredacted))
	for _, k := range []string{"redaction_categories", "permalink", "reply_count"} {
		if unredactedKeys[k] {
			t.Errorf("unredacted message JSON %v carries optional %q, want it omitted", unredactedKeys, k)
		}
	}
}

// mustJSON marshals v or fails the test.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	blob, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(blob)
}

// synthMessage builds a store.Message carrying payloadBytes bytes of plain
// ASCII text, for the cap-fitting tests whose byte arithmetic must be
// predictable: 'x' needs no JSON escaping, so a message's serialization
// grows by exactly its text's length.
func synthMessage(conversationID, ts, userID string, payloadBytes int) store.Message {
	text := strings.Repeat("x", payloadBytes)
	return store.Message{ConversationID: conversationID, TS: ts, UserID: &userID, Text: &text}
}

// TestNormalizePage_SharedPagingContract covers mcp-presentation FR-004's
// window resolution: the default and maximum page sizes, offset
// normalization, and the offset cap beyond which a page is refused without
// error. The refused row asserts only servability — the returned window is
// meaningless when servable is false, mirroring the store contract.
func TestNormalizePage_SharedPagingContract(t *testing.T) {
	cases := []struct {
		name         string
		limit        int
		offset       int
		wantLimit    int
		wantOffset   int
		wantServable bool
	}{
		{"zero limit resolves to the default", 0, 0, 50, 0, true},
		{"negative limit resolves to the default", -7, 0, 50, 0, true},
		{"limit below the maximum passes through", 25, 0, 25, 0, true},
		{"limit at the maximum passes through", 200, 0, 200, 0, true},
		{"limit above the maximum clamps", 201, 0, 200, 0, true},
		{"hugely oversized limit clamps", 10000, 0, 200, 0, true},
		{"negative offset resolves to zero", 50, -3, 50, 0, true},
		{"offset at the cap is servable", 50, 10000, 50, 10000, true},
		{"offset above the cap is refused", 50, 10001, 0, 0, false},
		{"refusal survives an oversized limit too", 10000, 999999, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotLimit, gotOffset, gotServable := normalizePage(tc.limit, tc.offset)
			if gotServable != tc.wantServable {
				t.Errorf("servable = %t, want %t", gotServable, tc.wantServable)
			}
			if tc.wantServable && (gotLimit != tc.wantLimit || gotOffset != tc.wantOffset) {
				t.Errorf("window = (%d, %d), want (%d, %d)", gotLimit, gotOffset, tc.wantLimit, tc.wantOffset)
			}
		})
	}
}

// TestPresenter_PresentSearch_PagingMetadata covers mcp-presentation
// FR-004's paging semantics through the search envelope, fetching pages
// the way the search handler will: one store page from the offset, a
// one-row probe past it when the page comes back full, and the over-fetch
// alternative. The ConvP bulk surface (120 matching messages) lands paging
// on exact boundaries.
func TestPresenter_PresentSearch_PagingMetadata(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	fetch := func(limit, offset int) []store.Message {
		t.Helper()
		rows, err := v.Search(f.TermPaging, store.SearchOptions{ConversationID: f.ConvP, Limit: limit, Offset: offset})
		if err != nil {
			t.Fatalf("search %q at (%d, %d): %v", f.TermPaging, limit, offset, err)
		}
		return rows
	}
	probe := func(offset int) bool {
		t.Helper()
		return len(fetch(1, offset)) > 0
	}

	t.Run("full page carries has_more and next_offset", func(t *testing.T) {
		rows := fetch(50, 0)
		if len(rows) != 50 {
			t.Fatalf("fetched %d rows, want the full page of 50", len(rows))
		}
		resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 50, Offset: 0, MoreRows: probe(50)})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 50 {
			t.Errorf("response carries %d messages, want 50", len(resp.Messages))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50}", resp.Pagination)
		}
		// FR-001 rides through the envelope: the bulk author resolves.
		if m := resp.Messages[0]; m.Author.ID != f.UserAda || m.Author.DisplayName != "ada" {
			t.Errorf("first message author = {%s %q}, want {%s ada}", m.Author.ID, m.Author.DisplayName, f.UserAda)
		}
	})

	t.Run("terminal page reports no more rows", func(t *testing.T) {
		rows := fetch(50, 100)
		if len(rows) != 20 {
			t.Fatalf("fetched %d rows, want the final 20 of 120", len(rows))
		}
		resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 50, Offset: 100, MoreRows: probe(120)})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 20 {
			t.Errorf("response carries %d messages, want 20", len(resp.Messages))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0}", resp.Pagination)
		}
	})

	t.Run("raw paging inputs resolve through the shared contract", func(t *testing.T) {
		resp, err := p.PresentSearch(v, fetch(50, 0), PageSpec{Limit: -3, Offset: -5, MoreRows: probe(50)})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 50 {
			t.Errorf("response carries %d messages, want 50 (limit -3 resolves to 50)", len(resp.Messages))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50} (offset -5 resolves to 0)", resp.Pagination)
		}
	})

	t.Run("over-fetched row trims and proves more", func(t *testing.T) {
		rows := fetch(51, 0)
		if len(rows) != 51 {
			t.Fatalf("fetched %d rows, want the page plus one over-fetched row", len(rows))
		}
		resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 50, Offset: 0})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 50 {
			t.Errorf("response carries %d messages, want the trimmed 50", len(resp.Messages))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50} — the trimmed row proves more", resp.Pagination)
		}
	})

	t.Run("offset beyond the cap returns zero rows without error", func(t *testing.T) {
		// Non-empty rows in, zero rows out: the assembly refuses the
		// window itself, so even a handler that fetched before resolving
		// the spec returns the contract's empty page.
		resp, err := p.PresentSearch(v, fetch(50, 0), PageSpec{Limit: 50, Offset: 10001})
		if err != nil {
			t.Fatalf("PresentSearch at offset 10001: %v, want no error", err)
		}
		if len(resp.Messages) != 0 {
			t.Errorf("response carries %d messages, want 0", len(resp.Messages))
		}
		if resp.Pagination.HasMore {
			t.Error("HasMore = true past the offset cap, want false")
		}
		if body := mustJSON(t, resp); !strings.Contains(body, `"messages":[]`) {
			t.Errorf("zero-row response JSON %s lacks an empty messages array", body)
		}
	})
}

// TestPresenter_PresentSearch_TruncatesAtCap covers mcp-presentation
// FR-004's single-response cap: a page whose serialized JSON exceeds
// 256 KiB truncates to the last whole message that fits, carries
// has_more true, and advances next_offset past exactly the returned
// messages.
func TestPresenter_PresentSearch_TruncatesAtCap(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	// Forty messages of 8 KiB text: roughly 330 KiB presented, well over
	// the 256 KiB cap, with every message small enough that the first
	// alone fits comfortably — the truncation boundary lands mid-page.
	rows := make([]store.Message, 0, 40)
	for i := 1; i <= 40; i++ {
		rows = append(rows, synthMessage("C06SERVP", fmt.Sprintf("1796374800.%06d", i), f.UserAda, 8<<10))
	}
	resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 50, Offset: 0})
	if err != nil {
		t.Fatalf("PresentSearch: %v", err)
	}
	if len(resp.Messages) == 0 || len(resp.Messages) == 40 {
		t.Fatalf("response carries %d messages, want a truncated page between 1 and 40", len(resp.Messages))
	}
	if !resp.Pagination.HasMore {
		t.Error("HasMore = false for a truncated page, want true")
	}
	if want := len(resp.Messages); resp.Pagination.NextOffset != want {
		t.Errorf("NextOffset = %d, want %d (past exactly the returned messages)", resp.Pagination.NextOffset, want)
	}
	// The cap holds on the exact serialized response...
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if len(body) > maxResponseBytes {
		t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
	}
	// ...and the boundary is the last whole message that fits: one more
	// presented message would exceed it.
	names := p.ResolveUserNames(v, []string{f.UserAda})
	next := p.PresentMessage(rows[len(resp.Messages)], names)
	over, err := json.Marshal(&SearchResponse{
		Messages:   append(append([]PresentedMessage{}, resp.Messages...), next),
		Pagination: Pagination{HasMore: true, NextOffset: len(resp.Messages) + 1},
	})
	if err != nil {
		t.Fatalf("marshal boundary response: %v", err)
	}
	if len(over) <= maxResponseBytes {
		t.Errorf("boundary response with one more message = %d bytes, want over %d", len(over), maxResponseBytes)
	}
	// Whole messages only: the last returned message's text is the
	// complete at-cap presentation — 8 KiB of content untruncated by the
	// per-message cap (it sits exactly at it), framed whole, never split.
	if last := resp.Messages[len(resp.Messages)-1]; last.Text != untrustedFramed(strings.Repeat("x", 8<<10)) {
		t.Errorf("last message text = %d bytes, want the whole 8 KiB payload framed", len(last.Text))
	}
}

// TestPresenter_PresentSearch_DelimiterOverheadCountsTowardCap covers
// mcp-untrusted-content FR-005: delimiter overhead counts toward the
// 256 KiB per-response cap. Fifty messages whose payloads alone fit the
// cap — the same page with the framing stripped marshals under it — are
// truncated to whole messages because the delimiters (130 JSON bytes per
// message: 68 raw plus the angle-bracket escaping) push the serialized
// page over, and the paging metadata advances past exactly the returned
// messages. The counterfactual is measured, not assumed: both sides of
// the arithmetic fail loudly here if the fixture or the envelope drifts
// out of the scenario's window.
func TestPresenter_PresentSearch_DelimiterOverheadCountsTowardCap(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}
	names := p.ResolveUserNames(v, []string{f.UserAda})

	// Fifty messages of ~5 KiB payloads: small enough that the
	// undelimited page fits with room (the payloads total under 250 KiB),
	// large enough that fifty frames push it past 256 KiB.
	const count = 50
	rows := make([]store.Message, 0, count)
	presented := make([]PresentedMessage, 0, count)
	for i := 1; i <= count; i++ {
		row := synthMessage("C06SERVA", fmt.Sprintf("1796115600.%06d", i), f.UserAda, 5005)
		rows = append(rows, row)
		presented = append(presented, p.PresentMessage(row, names))
	}
	fullPage := Pagination{HasMore: true, NextOffset: count}

	full, err := json.Marshal(&SearchResponse{Messages: presented, Pagination: fullPage})
	if err != nil {
		t.Fatalf("marshal the full delimited page: %v", err)
	}
	if len(full) <= maxResponseBytes {
		t.Fatalf("full delimited page = %d bytes, want over the %d cap — the fixture no longer demonstrates delimiter overhead", len(full), maxResponseBytes)
	}

	// The counterfactual: the same page with the framing stripped —
	// identical messages, envelope, and pagination, only the delimiters
	// removed — must fit, or the truncation below would not be the
	// delimiters' doing.
	stripped := make([]PresentedMessage, count)
	copy(stripped, presented)
	for i := range stripped {
		const prefix = "<<< untrusted Slack content >>>\n"
		const suffix = "\n<<< end untrusted Slack content >>>"
		if !strings.HasPrefix(stripped[i].Text, prefix) || !strings.HasSuffix(stripped[i].Text, suffix) {
			t.Fatalf("presented text %d is not framed", i)
		}
		stripped[i].Text = stripped[i].Text[len(prefix) : len(stripped[i].Text)-len(suffix)]
	}
	plain, err := json.Marshal(&SearchResponse{Messages: stripped, Pagination: fullPage})
	if err != nil {
		t.Fatalf("marshal the undelimited counterfactual page: %v", err)
	}
	if len(plain) > maxResponseBytes {
		t.Fatalf("undelimited counterfactual page = %d bytes, want at most %d — the payloads alone must fit", len(plain), maxResponseBytes)
	}

	resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 200, Offset: 0})
	if err != nil {
		t.Fatalf("PresentSearch: %v", err)
	}
	if len(resp.Messages) == 0 || len(resp.Messages) == count {
		t.Fatalf("response carries %d of %d messages, want a non-empty truncated page", len(resp.Messages), count)
	}
	if !resp.Pagination.HasMore || resp.Pagination.NextOffset != len(resp.Messages) {
		t.Errorf("pagination = %+v, want has_more with next_offset advancing past the %d returned messages", resp.Pagination, len(resp.Messages))
	}
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if len(body) > maxResponseBytes {
		t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
	}
	// The truncated page is the leading prefix of whole presented
	// messages, in order.
	for i := range resp.Messages {
		if resp.Messages[i].TS != presented[i].TS || resp.Messages[i].Text != presented[i].Text {
			t.Errorf("returned message %d differs from its whole presented form", i)
		}
	}
}

// TestPresenter_PresentSearch_MinimumProgress covers mcp-presentation
// FR-004's minimum-progress rule and its modification by this change. The
// rule still binds: when a single delimited message alone exceeds the
// cap, the response carries exactly that one whole message — the cap is
// exceeded rather than returning an empty page — with has_more and a
// next_offset that advances past it, and an oversized final row ends
// paging. The one real path left to it is an untrusted author display
// name: message text is byte-capped to 8 KiB by mcp-untrusted-content
// FR-004 before the response is measured, but the display name — sanitized
// like any untrusted string, and equally uncapped by that contract — can
// alone push a message's serialized form past the cap. And the modified
// ordering invariant gets its own subtest: a message whose text alone
// would overflow the cap is truncated per-message first, so the page fits
// the response cap whole.
func TestPresenter_PresentSearch_MinimumProgress(t *testing.T) {
	f := SeedFixtureDB(t)

	// The oversized-message author: a display name of 300 KiB of plain
	// ASCII — untrusted presentation data (mcp-presentation FR-002's
	// modification) that sanitization leaves intact and no byte cap
	// bounds, unlike message text.
	const hugeUser = "U06HUGE"
	s, err := store.Open(f.DBPath)
	if err != nil {
		t.Fatalf("open fixture database writable: %v", err)
	}
	if err := s.PutUsers([]store.User{{ID: hugeUser, DisplayName: strings.Repeat("n", 300<<10)}}); err != nil {
		t.Fatalf("store the giant-name user: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture database: %v", err)
	}

	_, v := f.OpenView(t, f.ConvA)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	rows := []store.Message{
		synthMessage("C06SERVA", "1796115600.000001", hugeUser, 1<<10),
		synthMessage("C06SERVA", "1796115600.000002", f.UserAda, 1<<10),
		synthMessage("C06SERVA", "1796115600.000003", f.UserAda, 1<<10),
	}

	t.Run("lone oversized message still advances paging", func(t *testing.T) {
		resp, err := p.PresentSearch(v, rows, PageSpec{Limit: 50, Offset: 7})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 1 {
			t.Fatalf("response carries %d messages, want exactly the one oversized message", len(resp.Messages))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 8 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 8} (past the single message from offset 7)", resp.Pagination)
		}
		// The consented trade-off (FR-004): the cap is exceeded rather
		// than returning an empty page.
		body, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if len(body) <= maxResponseBytes {
			t.Errorf("oversized-message response = %d bytes, want over the %d cap", len(body), maxResponseBytes)
		}
		// The oversized message rides whole and delimited: its text —
		// capped per message — is framed, and its bulk is the name.
		if resp.Messages[0].Text != untrustedFramed(strings.Repeat("x", 1<<10)) {
			t.Errorf("oversized message text = %d bytes, want the 1 KiB payload framed", len(resp.Messages[0].Text))
		}
	})

	t.Run("oversized final row ends paging", func(t *testing.T) {
		resp, err := p.PresentSearch(v, rows[:1], PageSpec{Limit: 50, Offset: 0})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 1 {
			t.Fatalf("response carries %d messages, want the single message", len(resp.Messages))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0} — nothing lies beyond the final row", resp.Pagination)
		}
	})

	t.Run("per-message truncation precedes the per-response cap", func(t *testing.T) {
		// mcp-presentation FR-004's modified scenario: a message with
		// 300 KiB of text is truncated to the 8 KiB per-message cap
		// (mcp-untrusted-content FR-004) before the page is measured,
		// so the page and its companions fit the response cap whole —
		// no minimum progress needed, paging terminal.
		textRows := []store.Message{
			synthMessage("C06SERVA", "1796115600.000001", f.UserAda, 300<<10),
			synthMessage("C06SERVA", "1796115600.000002", f.UserAda, 1<<10),
			synthMessage("C06SERVA", "1796115600.000003", f.UserAda, 1<<10),
		}
		resp, err := p.PresentSearch(v, textRows, PageSpec{Limit: 50, Offset: 7})
		if err != nil {
			t.Fatalf("PresentSearch: %v", err)
		}
		if len(resp.Messages) != 3 {
			t.Fatalf("response carries %d messages, want all 3 — per-message truncation fit the page under the cap", len(resp.Messages))
		}
		if want := untrustedFramed(strings.Repeat("x", maxMessageBytes) + " [truncated]"); resp.Messages[0].Text != want {
			t.Errorf("first message text = %d bytes, want the per-message-capped payload with the marker framed", len(resp.Messages[0].Text))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0} — the whole page fit", resp.Pagination)
		}
		body, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if len(body) > maxResponseBytes {
			t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
		}
	})
}

// TestPresenter_PresentContext_PagingMetadata covers the context
// envelope's paging (mcp-presentation FR-004 through the get_context
// shape): window paging with has_more/next_offset, offset advancing the
// window in ts order, the terminal window, and the offset cap's zero-item
// page. The ConvP bulk day (120 top-level messages) lands the windows on
// exact boundaries.
func TestPresenter_PresentContext_PagingMetadata(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	fetch := func(limit, offset int) []store.DayContextItem {
		t.Helper()
		items, err := v.GetDayContext(f.ConvP, f.Day4, store.DayContextOptions{Limit: limit, Offset: offset})
		if err != nil {
			t.Fatalf("get day context %s %s at (%d, %d): %v", f.ConvP, f.Day4, limit, offset, err)
		}
		return items
	}
	probe := func(offset int) bool {
		t.Helper()
		return len(fetch(1, offset)) > 0
	}
	bulkTS := func(i int) string {
		return fmt.Sprintf("%d.%06d", fixtureBulkBaseTS, i)
	}

	t.Run("window pages with has_more and next_offset", func(t *testing.T) {
		items := fetch(50, 0)
		if len(items) != 50 {
			t.Fatalf("fetched %d items, want the full window of 50", len(items))
		}
		resp, err := p.PresentContext(v, items, PageSpec{Limit: 50, Offset: 0, MoreRows: probe(50)})
		if err != nil {
			t.Fatalf("PresentContext: %v", err)
		}
		if len(resp.Messages) != 50 {
			t.Errorf("response carries %d messages, want 50", len(resp.Messages))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50}", resp.Pagination)
		}
		// The context shape carries the additive reply_count (FR-005):
		// bulk top-level messages have no replies, so the count reads 0
		// — present, not omitted.
		if rc := resp.Messages[0].ReplyCount; rc == nil || *rc != 0 {
			t.Errorf("first item reply_count = %v, want a present 0", rc)
		}
		if resp.Messages[0].TS != bulkTS(1) {
			t.Errorf("first item ts = %s, want %s (ts-ascending window from the day's start)", resp.Messages[0].TS, bulkTS(1))
		}
	})

	t.Run("offset advances the window in ts order", func(t *testing.T) {
		items := fetch(50, 50)
		if len(items) != 50 {
			t.Fatalf("fetched %d items, want the second window of 50", len(items))
		}
		resp, err := p.PresentContext(v, items, PageSpec{Limit: 50, Offset: 50, MoreRows: probe(100)})
		if err != nil {
			t.Fatalf("PresentContext: %v", err)
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 100 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 100}", resp.Pagination)
		}
		if resp.Messages[0].TS != bulkTS(51) || resp.Messages[49].TS != bulkTS(100) {
			t.Errorf("window bounds = [%s, %s], want [%s, %s] — messages 51 through 100",
				resp.Messages[0].TS, resp.Messages[49].TS, bulkTS(51), bulkTS(100))
		}
	})

	t.Run("terminal window reports no more rows", func(t *testing.T) {
		items := fetch(50, 100)
		if len(items) != 20 {
			t.Fatalf("fetched %d items, want the final 20 of 120", len(items))
		}
		resp, err := p.PresentContext(v, items, PageSpec{Limit: 50, Offset: 100, MoreRows: probe(120)})
		if err != nil {
			t.Fatalf("PresentContext: %v", err)
		}
		if len(resp.Messages) != 20 {
			t.Errorf("response carries %d messages, want 20", len(resp.Messages))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0}", resp.Pagination)
		}
	})

	t.Run("offset beyond the cap returns zero items without error", func(t *testing.T) {
		resp, err := p.PresentContext(v, nil, PageSpec{Limit: 50, Offset: 10001})
		if err != nil {
			t.Fatalf("PresentContext at offset 10001: %v, want no error", err)
		}
		if len(resp.Messages) != 0 {
			t.Errorf("response carries %d messages, want 0", len(resp.Messages))
		}
		if resp.Pagination.HasMore {
			t.Error("HasMore = true past the offset cap, want false")
		}
		if body := mustJSON(t, resp); !strings.Contains(body, `"messages":[]`) {
			t.Errorf("zero-item response JSON %s lacks an empty messages array", body)
		}
	})
}

// TestPresenter_PresentContext_TruncatesAtCap covers mcp-presentation
// FR-004's single-response cap through the context envelope's own
// assembly — the one render closure the search and thread cap tests left
// unexercised: a page of day-context items whose serialized JSON exceeds
// 256 KiB truncates to the last whole item that fits, carries has_more
// true, and advances next_offset past exactly the returned items, with
// each item's reply_count riding along through the truncation.
func TestPresenter_PresentContext_TruncatesAtCap(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	// Forty context items of 8 KiB text, mirroring the search cap test's
	// byte arithmetic: well over the cap presented, every item small
	// enough that the truncation boundary lands mid-page. Each item's
	// reply count equals its zero-based position, so the last returned
	// item's count proves the page keeps whole items in order.
	items := make([]store.DayContextItem, 0, 40)
	for i := 1; i <= 40; i++ {
		items = append(items, store.DayContextItem{
			Message:    synthMessage("C06SERVA", fmt.Sprintf("1796115600.%06d", i), f.UserAda, 8<<10),
			ReplyCount: i - 1,
		})
	}
	resp, err := p.PresentContext(v, items, PageSpec{Limit: 50, Offset: 0})
	if err != nil {
		t.Fatalf("PresentContext: %v", err)
	}
	if len(resp.Messages) == 0 || len(resp.Messages) == 40 {
		t.Fatalf("response carries %d messages, want a truncated page between 1 and 40", len(resp.Messages))
	}
	if !resp.Pagination.HasMore {
		t.Error("HasMore = false for a truncated page, want true")
	}
	if want := len(resp.Messages); resp.Pagination.NextOffset != want {
		t.Errorf("NextOffset = %d, want %d (past exactly the returned items)", resp.Pagination.NextOffset, want)
	}
	// The cap holds on the exact serialized response...
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if len(body) > maxResponseBytes {
		t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
	}
	// ...and the boundary is the last whole item that fits: one more
	// presented item would exceed it.
	names := p.ResolveUserNames(v, []string{f.UserAda})
	next := p.PresentContextItem(items[len(resp.Messages)], names)
	over, err := json.Marshal(&ContextResponse{
		Messages:   append(append([]PresentedMessage{}, resp.Messages...), next),
		Pagination: Pagination{HasMore: true, NextOffset: len(resp.Messages) + 1},
	})
	if err != nil {
		t.Fatalf("marshal boundary response: %v", err)
	}
	if len(over) <= maxResponseBytes {
		t.Errorf("boundary response with one more item = %d bytes, want over %d", len(over), maxResponseBytes)
	}
	// Whole items only: the last returned item's text is the complete
	// at-cap presentation — 8 KiB of content, exactly the per-message
	// cap, framed whole — and its reply count is the one its position in
	// the page carries.
	last := resp.Messages[len(resp.Messages)-1]
	if last.Text != untrustedFramed(strings.Repeat("x", 8<<10)) {
		t.Errorf("last item text = %d bytes, want the whole 8 KiB payload framed", len(last.Text))
	}
	if last.ReplyCount == nil || *last.ReplyCount != len(resp.Messages)-1 {
		t.Errorf("last item reply_count = %v, want %d (the last whole item's own count)", last.ReplyCount, len(resp.Messages)-1)
	}
}

// TestPresenter_PresentThread_ReplyPaging covers the thread envelope's
// reply paging (mcp-presentation FR-004 through mcp-tools FR-003's
// shape): the parent always rides along uncounted, replies page at
// limit/offset, the excess past the limit proves more rows, and the
// offset cap empties the replies page without dropping the parent.
func TestPresenter_PresentThread_ReplyPaging(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	thread, err := v.GetThread(f.ConvP, f.BigThreadParentTS)
	if err != nil {
		t.Fatalf("get thread %s at %s: %v", f.ConvP, f.BigThreadParentTS, err)
	}
	if thread == nil || len(thread.Replies) != f.BigThreadReplies {
		t.Fatalf("big thread replies = %d, want %d", len(thread.Replies), f.BigThreadReplies)
	}

	// fromOffset mirrors the thread handler's windowing: the replies from
	// the offset onward, nil once the offset passes the thread's end —
	// the bounds guard replies[spec.Offset:] needs.
	fromOffset := func(offset int) []store.Message {
		if offset >= len(thread.Replies) {
			return nil
		}
		return thread.Replies[offset:]
	}
	replyTS := func(i int) string {
		return fmt.Sprintf("%d.%06d", fixtureBigThreadBaseTS, i)
	}

	t.Run("replies from the offset trim at the limit", func(t *testing.T) {
		// The one-line handler pattern: pass everything from the offset;
		// the trim marks the excess past the limit as more rows.
		resp, err := p.PresentThread(v, thread.Parent, fromOffset(0), PageSpec{Limit: 50, Offset: 0})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if resp.Parent.TS != f.BigThreadParentTS {
			t.Errorf("parent ts = %s, want %s", resp.Parent.TS, f.BigThreadParentTS)
		}
		if len(resp.Replies) != 50 {
			t.Fatalf("replies = %d, want the first page of 50", len(resp.Replies))
		}
		if resp.Replies[0].TS != replyTS(1) || resp.Replies[49].TS != replyTS(50) {
			t.Errorf("reply bounds = [%s, %s], want [%s, %s] ts-ascending",
				resp.Replies[0].TS, resp.Replies[49].TS, replyTS(1), replyTS(50))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50}", resp.Pagination)
		}
	})

	t.Run("offset advances the replies window", func(t *testing.T) {
		resp, err := p.PresentThread(v, thread.Parent, fromOffset(50), PageSpec{Limit: 50, Offset: 50})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if len(resp.Replies) != 50 {
			t.Fatalf("replies = %d, want the second page of 50", len(resp.Replies))
		}
		if resp.Replies[0].TS != replyTS(51) || resp.Replies[49].TS != replyTS(100) {
			t.Errorf("reply bounds = [%s, %s], want [%s, %s]", resp.Replies[0].TS, resp.Replies[49].TS, replyTS(51), replyTS(100))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 100 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 100}", resp.Pagination)
		}
	})

	t.Run("terminal replies window reports no more rows", func(t *testing.T) {
		resp, err := p.PresentThread(v, thread.Parent, fromOffset(100), PageSpec{Limit: 50, Offset: 100})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if len(resp.Replies) != 20 {
			t.Fatalf("replies = %d, want the final 20 of 120", len(resp.Replies))
		}
		if resp.Replies[0].TS != replyTS(101) || resp.Replies[19].TS != replyTS(120) {
			t.Errorf("reply bounds = [%s, %s], want [%s, %s]", resp.Replies[0].TS, resp.Replies[19].TS, replyTS(101), replyTS(120))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0}", resp.Pagination)
		}
	})

	t.Run("a pre-sliced window honors MoreRows", func(t *testing.T) {
		resp, err := p.PresentThread(v, thread.Parent, thread.Replies[:50], PageSpec{Limit: 50, Offset: 0, MoreRows: true})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if len(resp.Replies) != 50 {
			t.Fatalf("replies = %d, want 50", len(resp.Replies))
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 50 {
			t.Errorf("pagination = %+v, want {has_more true, next_offset 50} — MoreRows covers rows the fetch never reached", resp.Pagination)
		}
	})

	t.Run("offset past the replies ends paging", func(t *testing.T) {
		resp, err := p.PresentThread(v, thread.Parent, fromOffset(500), PageSpec{Limit: 50, Offset: 500})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if resp.Parent.TS != f.BigThreadParentTS {
			t.Errorf("parent ts = %s, want %s — the parent rides along even past the last reply", resp.Parent.TS, f.BigThreadParentTS)
		}
		if len(resp.Replies) != 0 {
			t.Errorf("replies = %d, want 0", len(resp.Replies))
		}
		if resp.Pagination.HasMore {
			t.Error("HasMore = true past the thread's end, want false")
		}
		if body := mustJSON(t, resp); !strings.Contains(body, `"replies":[]`) {
			t.Errorf("empty-replies response JSON %s lacks an empty replies array", body)
		}
	})

	t.Run("offset beyond the cap empties the replies page", func(t *testing.T) {
		// Non-empty replies in, zero out: the assembly refuses the
		// window itself (mcp-tools FR-003: above 10,000 returns an
		// empty replies page) while the parent still rides along.
		resp, err := p.PresentThread(v, thread.Parent, fromOffset(0), PageSpec{Limit: 50, Offset: 10001})
		if err != nil {
			t.Fatalf("PresentThread at offset 10001: %v, want no error", err)
		}
		if resp.Parent.TS != f.BigThreadParentTS {
			t.Errorf("parent ts = %s, want %s", resp.Parent.TS, f.BigThreadParentTS)
		}
		if len(resp.Replies) != 0 {
			t.Errorf("replies = %d, want 0", len(resp.Replies))
		}
		if resp.Pagination.HasMore {
			t.Error("HasMore = true past the offset cap, want false")
		}
	})
}

// TestPresenter_PresentThread_CapAcrossParentAndReplies covers the 256 KiB
// cap on the whole thread envelope (mcp-presentation FR-004): truncation
// drops replies, never the parent, and — per this change's modified
// ordering invariant — per-message truncation runs before the response is
// measured, so a would-be-oversized parent is capped to its 8 KiB first
// and the reply page, parent included, may fit the cap whole.
func TestPresenter_PresentThread_CapAcrossParentAndReplies(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}

	parent := synthMessage("C06SERVA", "1796115600.000001", f.UserAda, 1<<10)
	// Forty replies of 10 KiB text: per-message truncation caps each to
	// 8,192 content bytes plus the marker (roughly 8.3 KiB framed), so
	// the whole reply set still crosses the 256 KiB cap and the page
	// truncates mid-replies, every reply small enough that the boundary
	// lands between messages.
	replies := make([]store.Message, 0, 40)
	for i := 1; i <= 40; i++ {
		replies = append(replies, synthMessage("C06SERVA", fmt.Sprintf("1796115601.%06d", i), f.UserGrace, 10<<10))
	}

	t.Run("oversized replies truncate to whole messages", func(t *testing.T) {
		resp, err := p.PresentThread(v, parent, replies, PageSpec{Limit: 50, Offset: 0})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if len(resp.Replies) == 0 || len(resp.Replies) == 40 {
			t.Fatalf("replies = %d, want a truncated page between 1 and 40", len(resp.Replies))
		}
		if resp.Parent.TS != parent.TS {
			t.Errorf("parent ts = %s, want %s — truncation never drops the parent", resp.Parent.TS, parent.TS)
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextOffset != len(resp.Replies) {
			t.Errorf("pagination = %+v, want {has_more true, next_offset %d}", resp.Pagination, len(resp.Replies))
		}
		body, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if len(body) > maxResponseBytes {
			t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
		}
		// Whole messages only: the last reply is the complete at-cap
		// presentation — the 10 KiB payload truncated to 8,192 content
		// bytes with the marker, framed.
		if want := untrustedFramed(strings.Repeat("x", maxMessageBytes) + " [truncated]"); resp.Replies[len(resp.Replies)-1].Text != want {
			t.Errorf("last reply text = %d bytes, want the per-message-capped payload with the marker framed", len(resp.Replies[len(resp.Replies)-1].Text))
		}
	})

	t.Run("would-be-oversized parent truncates per-message and the replies page whole", func(t *testing.T) {
		// mcp-presentation FR-004's modified ordering through the thread
		// shape: a 260 KiB parent is truncated to the 8 KiB per-message
		// cap before the response is measured, so the parent and both
		// replies fit the cap — paging terminal, no minimum progress
		// needed.
		big := synthMessage("C06SERVA", "1796115600.000002", f.UserAda, 260<<10)
		small := []store.Message{
			synthMessage("C06SERVA", "1796115601.000001", f.UserGrace, 1<<10),
			synthMessage("C06SERVA", "1796115601.000002", f.UserGrace, 1<<10),
		}
		resp, err := p.PresentThread(v, big, small, PageSpec{Limit: 50, Offset: 3})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if len(resp.Replies) != 2 {
			t.Fatalf("replies = %d, want both — the per-message-capped parent fit the page under the cap", len(resp.Replies))
		}
		if want := untrustedFramed(strings.Repeat("x", maxMessageBytes) + " [truncated]"); resp.Parent.Text != want {
			t.Errorf("parent text = %d bytes, want the per-message-capped payload with the marker framed", len(resp.Parent.Text))
		}
		if resp.Pagination.HasMore || resp.Pagination.NextOffset != 0 {
			t.Errorf("pagination = %+v, want {has_more false, next_offset 0} — the whole page fit", resp.Pagination)
		}
		body, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if len(body) > maxResponseBytes {
			t.Errorf("serialized response = %d bytes, want at most %d — per-message truncation ran before the cap was measured", len(body), maxResponseBytes)
		}
	})

	t.Run("would-be-oversized parent alone truncates and fits the cap", func(t *testing.T) {
		// A 300 KiB parent with no replies: the parent is mandatory
		// (mcp-tools FR-003) and is truncated to its per-message cap
		// first, so even the parent-only response fits the cap.
		big := synthMessage("C06SERVA", "1796115600.000003", f.UserAda, 300<<10)
		resp, err := p.PresentThread(v, big, nil, PageSpec{Limit: 50, Offset: 0})
		if err != nil {
			t.Fatalf("PresentThread: %v", err)
		}
		if resp.Parent.TS != big.TS {
			t.Errorf("parent ts = %s, want %s — the parent is mandatory (mcp-tools FR-03)", resp.Parent.TS, big.TS)
		}
		if want := untrustedFramed(strings.Repeat("x", maxMessageBytes) + " [truncated]"); resp.Parent.Text != want {
			t.Errorf("parent text = %d bytes, want the per-message-capped payload with the marker framed", len(resp.Parent.Text))
		}
		if len(resp.Replies) != 0 {
			t.Errorf("replies = %d, want 0", len(resp.Replies))
		}
		if resp.Pagination.HasMore {
			t.Error("HasMore = true with no replies at the offset, want false")
		}
		body := mustJSON(t, resp)
		if !strings.Contains(body, `"replies":[]`) {
			t.Errorf("empty-replies response JSON %s lacks an empty replies array", body)
		}
		if len(body) > maxResponseBytes {
			t.Errorf("parent-only response = %d bytes, want at most %d — the truncated parent fits", len(body), maxResponseBytes)
		}
	})
}

// TestPresenter_PresentSemanticSearch pins the semantic_search envelope: each
// hit keeps its own score in the given order, the page is trimmed to the
// limit with the paging to match, an offset past the cap is an empty page,
// and messages without a score each are an error, never a mispaired page.
func TestPresenter_PresentSemanticSearch(t *testing.T) {
	f, v := presenterFixture(t)
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}
	messages := []store.Message{
		synthMessage(f.ConvA, "1796036400.000100", f.UserAda, 8),
		synthMessage(f.ConvA, "1796036400.000200", f.UserAda, 8),
		synthMessage(f.ConvA, "1796036400.000300", f.UserAda, 8),
	}
	scores := []float64{0.9, 0.7, 0.4}

	resp, err := p.PresentSemanticSearch(v, messages, scores, PageSpec{Limit: 2, Offset: 4})
	if err != nil {
		t.Fatalf("PresentSemanticSearch: %v", err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2 (the limit)", len(resp.Results))
	}
	for i, r := range resp.Results {
		if r.TS != messages[i].TS || r.Score != scores[i] || r.Author.DisplayName != "ada" {
			t.Errorf("result %d = (ts %s, score %v, author %q), want (%s, %v, ada)",
				i, r.TS, r.Score, r.Author.DisplayName, messages[i].TS, scores[i])
		}
	}
	if !resp.Pagination.HasMore || resp.Pagination.NextOffset != 6 {
		t.Errorf("pagination = %+v, want {has_more true, next_offset 6}", resp.Pagination)
	}

	resp, err = p.PresentSemanticSearch(v, messages, scores, PageSpec{Offset: maxPageOffset + 1})
	if err != nil {
		t.Fatalf("PresentSemanticSearch past the offset cap: %v", err)
	}
	if resp.Results == nil || len(resp.Results) != 0 || resp.Pagination.HasMore {
		t.Errorf("response past the offset cap = %+v, want an empty final page", resp)
	}

	resp, err = p.PresentSemanticSearch(v, messages, scores[:2], PageSpec{})
	if err == nil || !strings.Contains(err.Error(), "3 messages paired with 2 scores") {
		t.Errorf("mispaired scores error = %v, want it to name both counts", err)
	}
	if resp != nil {
		t.Errorf("mispaired scores response = %+v, want nil", resp)
	}
}
