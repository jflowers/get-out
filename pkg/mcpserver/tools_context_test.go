package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// callGetContext drives the get_context handler directly against view —
// the per-tool contract-test pattern the transport suite documents (tool
// handlers tested against fixture Views; the protocol surface beneath
// them pinned in transport_test.go). The input carries the tool's entire
// argument surface, and the empty CallToolRequest stands in for the
// SDK's request wrapper, which the handler never reads. The presenter is
// the no-permalinks one (the pre-5.1 presentation mode); the permalink
// activation test below drives the handler with a workspace-URL presenter
// directly.
func callGetContext(t *testing.T, ctx context.Context, view *store.View, in getContextInput) (*ContextResponse, error) {
	t.Helper()
	_, out, err := handleGetContext(ctx, view, testPresenter(t, ""), &mcp.CallToolRequest{}, in)
	return out, err
}

// contextItemTSs collects a response's item timestamps in served order —
// the order-sensitive assertion surface for context listings, whose
// ts-ascending order both modes contract (mcp-tools FR-004) and the tool
// must not re-sort. This mirrors searchResultTSs except for the sort:
// search's bm25 order is the store's to own, while context order is the
// contract's to pin.
func contextItemTSs(out *ContextResponse) []string {
	ts := make([]string, 0, len(out.Messages))
	for _, m := range out.Messages {
		ts = append(ts, m.TS)
	}
	return ts
}

// bulkTopLevelTS renders the ts of ConvP's i-th generated bulk top-level
// message (1-based), the same deterministic canonical text the fixture
// seeds — the expected-value form the day-mode and around-mode paging
// scenarios share.
func bulkTopLevelTS(i int) string {
	return fmt.Sprintf("%d.%06d", fixtureBulkBaseTS, i)
}

// TestGetContext_DayModeListsTheDaysMessages covers mcp-tools FR-004's
// day-context scenario: a day-mode call returns exactly that UTC day's
// top-level messages in ts ascending order — the tombstoned message
// excluded, thread replies never listed, the redacted message included
// with its state — every item carries its cross-day non-deleted reply
// count, and the next day's call returns only the next day's messages.
// A day with no top-level messages is zero items, not an error.
func TestGetContext_DayModeListsTheDaysMessages(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day1})
	if err != nil {
		t.Fatalf("get_context %s %s: %v", f.ConvA, f.Day1, err)
	}
	wantDay1 := []string{f.PlainTS, f.SlackishTS, f.EditedTS, f.RedactedTS, f.ThreadParentTS, f.FollowUpTS}
	if got := contextItemTSs(out); !slices.Equal(got, wantDay1) {
		t.Errorf("day-one context ts = %v, want the day's six non-deleted top-level messages in ts order (tombstone excluded, replies never listed)", got)
	}
	if out.Pagination.HasMore || out.Pagination.NextOffset != 0 {
		t.Errorf("day-one context pagination = %+v, want no more rows", out.Pagination)
	}

	// Every item carries its reply count (store-queries FR-005): the
	// thread parent's spans its cross-day non-deleted replies — the
	// tombstoned reply excluded — and every other day-one message has
	// none.
	for i, m := range out.Messages {
		if m.ReplyCount == nil {
			t.Errorf("day-one item %d (ts %s) carries no reply_count, want the count on every context item", i, m.TS)
		}
	}
	if got := out.Messages[4].ReplyCount; got == nil || *got != 4 {
		t.Errorf("thread parent reply_count = %v, want 4 (cross-day replies included, the tombstoned reply excluded)", out.Messages[4].ReplyCount)
	}
	for _, i := range []int{0, 1, 2, 3, 5} {
		if got := out.Messages[i].ReplyCount; got == nil || *got != 0 {
			t.Errorf("day-one item %d reply_count = %v, want 0", i, out.Messages[i].ReplyCount)
		}
	}

	// The redacted message rides with its state: the placeholder text
	// framed like any untrusted content, the flag, and the categories
	// that triggered it.
	redacted := out.Messages[3]
	if !redacted.Redacted || redacted.Text != untrustedFramed(fixtureRedactedPlaceholder) || !slices.Equal(redacted.RedactionCategories, f.RedactionCategories) {
		t.Errorf("redacted day item = (%t, %q, %v), want (true, the placeholder %q framed, %v)", redacted.Redacted, redacted.Text, redacted.RedactionCategories, fixtureRedactedPlaceholder, f.RedactionCategories)
	}

	// Day two: exactly its one top-level message — the thread's
	// next-day reply stays out of the listing because it is a reply.
	outDay2, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day2})
	if err != nil {
		t.Fatalf("get_context %s %s: %v", f.ConvA, f.Day2, err)
	}
	if got := contextItemTSs(outDay2); !slices.Equal(got, []string{f.Day2TS}) {
		t.Errorf("day-two context ts = %v, want exactly [%s]", got, f.Day2TS)
	}

	// Day three holds only a thread reply, so its day context is empty —
	// zero items, not an error.
	outDay3, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day3})
	if err != nil {
		t.Fatalf("get_context %s %s: %v, want nil (zero items is not an error)", f.ConvA, f.Day3, err)
	}
	if len(outDay3.Messages) != 0 {
		t.Errorf("day-three context = %d items, want 0", len(outDay3.Messages))
	}
}

// TestGetContext_UntrustedContentPayloads covers mcp-untrusted-content
// FR-001 through FR-004 through the get_context day listing over the
// payload conversation (task 3.1): every payload message of the day —
// prompt injection, every blocklisted codepoint, invalid UTF-8, and
// embedded delimiter strings — returns as its exact sanitized body
// between the delimiters in ts-ascending order, the returned text is
// valid UTF-8, the outer framing stays the sole parseable boundary, and
// the thread parent's reply count rides along through the listing.
func TestGetContext_UntrustedContentPayloads(t *testing.T) {
	f := SeedFixtureDB(t)
	seedUntrustedPayloads(t, f)
	_, v := f.OpenView(t, fixtureConvU)

	out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: fixtureConvU, Date: fixtureUntrustedDay})
	if err != nil {
		t.Fatalf("get_context %s %s: %v", fixtureConvU, fixtureUntrustedDay, err)
	}
	cases := untrustedPayloadCases()
	if len(out.Messages) != len(cases) {
		t.Fatalf("day context = %s, want the %d payload top-level messages (the reply excluded)", contextItemTSs(out), len(cases))
	}
	for i, tc := range cases {
		m := out.Messages[i]
		if m.TS != tc.ts {
			t.Errorf("item %d ts = %s, want %s (ts-ascending payload day)", i, m.TS, tc.ts)
		}
		if m.Text != untrustedFramed(tc.body) {
			t.Errorf("item %d text = %q, want the exact sanitized body framed", i, m.Text)
		}
		if !utf8.ValidString(m.Text) {
			t.Errorf("item %d text is not valid UTF-8", i)
		}
		if n := strings.Count(m.Text, "<<< end untrusted Slack content >>>"); n != 1 {
			t.Errorf("item %d carries %d unescaped closing delimiters, want exactly the outer 1", i, n)
		}
	}
	// The payload thread's parent carries its reply count through the
	// listing (store-queries FR-005): one non-deleted reply.
	if got := out.Messages[4].ReplyCount; got == nil || *got != 1 {
		t.Errorf("payload parent reply_count = %v, want 1 (the payload thread's single reply)", out.Messages[4].ReplyCount)
	}
}

// TestGetContext_AroundTSCentersTheWindow covers mcp-tools FR-004's
// around-ts scenario: a window centered on the requested timestamp takes
// roughly half its messages from before the anchor and fills the rest at
// or after it; an anchor before every message fills forward from the
// first, an anchor after every message extends backward to the last, and
// a window larger than the conversation serves everything. The
// full-page case also pins the beyond-page signal: the thread-parent
// anchor with window 4 fills the page exactly while Day2 lies beyond it,
// so has_more is true — the regression guard for the probe's
// window-preserving shape, which a one-row probe would report false by
// centering at a different position.
func TestGetContext_AroundTSCentersTheWindow(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	// ConvA's seven non-deleted top-level messages order Plain,
	// Slackish, Edited, Redacted, ThreadParent, FollowUp, Day2. A window
	// of 4 centered on the thread parent takes two before it (Edited,
	// Redacted) and two from it onward (ThreadParent, FollowUp).
	out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: f.ThreadParentTS, Window: 4})
	if err != nil {
		t.Fatalf("get_context %s around %s window 4: %v", f.ConvA, f.ThreadParentTS, err)
	}
	if got := contextItemTSs(out); !slices.Equal(got, []string{f.EditedTS, f.RedactedTS, f.ThreadParentTS, f.FollowUpTS}) {
		t.Errorf("centered window ts = %v, want two before the anchor and the anchor plus one after", got)
	}
	if !out.Pagination.HasMore || out.Pagination.NextOffset != 4 {
		t.Errorf("centered window pagination = %+v, want has_more with next_offset 4 (the day-two message lies beyond the page)", out.Pagination)
	}

	// A window at least the conversation's size serves everything, with
	// nothing beyond.
	outAll, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: f.ThreadParentTS, Window: 10})
	if err != nil {
		t.Fatalf("get_context %s around %s window 10: %v", f.ConvA, f.ThreadParentTS, err)
	}
	wantAll := []string{f.PlainTS, f.SlackishTS, f.EditedTS, f.RedactedTS, f.ThreadParentTS, f.FollowUpTS, f.Day2TS}
	if got := contextItemTSs(outAll); !slices.Equal(got, wantAll) {
		t.Errorf("whole-conversation window ts = %v, want all seven messages in ts order", got)
	}
	if outAll.Pagination.HasMore {
		t.Errorf("whole-conversation window pagination = %+v, want no more rows (nothing lies beyond)", outAll.Pagination)
	}

	// An anchor before every message fills forward from the first.
	outHead, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: "1796000000.000000", Window: 3})
	if err != nil {
		t.Fatalf("get_context %s around a pre-history anchor: %v", f.ConvA, err)
	}
	if got := contextItemTSs(outHead); !slices.Equal(got, []string{f.PlainTS, f.SlackishTS, f.EditedTS}) {
		t.Errorf("pre-history anchor ts = %v, want the first three messages", got)
	}

	// An anchor after every message extends backward to the last.
	outTail, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: "1796300000.000000", Window: 3})
	if err != nil {
		t.Fatalf("get_context %s around a post-history anchor: %v", f.ConvA, err)
	}
	if got := contextItemTSs(outTail); !slices.Equal(got, []string{f.ThreadParentTS, f.FollowUpTS, f.Day2TS}) {
		t.Errorf("post-history anchor ts = %v, want the last three messages", got)
	}
}

// TestGetContext_PagesByWindowAndOffset covers mcp-tools FR-004's
// day-mode paging scenario over the 120-message bulk day: the default
// window serves 50 with has_more and the advancing next_offset, the
// spec's window-50 offset-50 call serves exactly messages 51 through
// 100, consecutive pages are disjoint and together cover the whole day,
// the exact-count window serves everything with no more rows, negative
// window and offset resolve to the defaults, an over-maximum window
// clamps to 200, the day's tail short of a full page reports no more
// rows, an offset exactly at the day's end returns zero items, and an
// offset above the 10000 cap returns zero items without error.
func TestGetContext_PagesByWindowAndOffset(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)

	out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4})
	if err != nil {
		t.Fatalf("get_context %s %s default paging: %v", f.ConvP, f.Day4, err)
	}
	if len(out.Messages) != 50 {
		t.Errorf("default window = %d items, want 50", len(out.Messages))
	}
	if !out.Pagination.HasMore || out.Pagination.NextOffset != 50 {
		t.Errorf("default window pagination = %+v, want has_more with next_offset 50", out.Pagination)
	}

	// The spec's paging scenario: window 50 at offset 50 returns
	// messages 51 through 100 of the day, with has_more and next_offset
	// 100.
	outMid, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: 50, Offset: 50})
	if err != nil {
		t.Fatalf("get_context %s %s window 50 offset 50: %v", f.ConvP, f.Day4, err)
	}
	wantMid := make([]string, 0, 50)
	for i := 51; i <= 100; i++ {
		wantMid = append(wantMid, bulkTopLevelTS(i))
	}
	if got := contextItemTSs(outMid); !slices.Equal(got, wantMid) {
		t.Errorf("window-50 offset-50 page = %d items (first %s, last %s), want the day's messages 51 through 100", len(got), got[0], got[len(got)-1])
	}
	if !outMid.Pagination.HasMore || outMid.Pagination.NextOffset != 100 {
		t.Errorf("window-50 offset-50 pagination = %+v, want has_more with next_offset 100", outMid.Pagination)
	}

	// Two 60-row pages are disjoint and together cover the whole day.
	outPage1, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: 60})
	if err != nil {
		t.Fatalf("get_context %s %s first 60-row page: %v", f.ConvP, f.Day4, err)
	}
	outPage2, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: 60, Offset: 60})
	if err != nil {
		t.Fatalf("get_context %s %s second 60-row page: %v", f.ConvP, f.Day4, err)
	}
	if len(outPage1.Messages) != 60 || len(outPage2.Messages) != 60 {
		t.Fatalf("60-row pages = (%d, %d) items, want (60, 60)", len(outPage1.Messages), len(outPage2.Messages))
	}
	if !outPage1.Pagination.HasMore || outPage1.Pagination.NextOffset != 60 {
		t.Errorf("first 60-row page pagination = %+v, want has_more with next_offset 60", outPage1.Pagination)
	}
	if outPage2.Pagination.HasMore {
		t.Errorf("second 60-row page pagination = %+v, want no more rows (the pair covers the day)", outPage2.Pagination)
	}
	seen := make(map[string]int, f.BulkTopLevel)
	for _, ts := range append(contextItemTSs(outPage1), contextItemTSs(outPage2)...) {
		seen[ts]++
	}
	if len(seen) != f.BulkTopLevel {
		t.Errorf("two 60-row pages covered %d distinct items, want %d", len(seen), f.BulkTopLevel)
	}
	for ts, n := range seen {
		if n != 1 {
			t.Errorf("item %s appears %d times across the two pages, want exactly once", ts, n)
		}
	}

	// A window exactly the day's size serves everything; the probe at
	// the day's end finds nothing, so has_more is false and next_offset
	// reads zero.
	outExact, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: 120})
	if err != nil {
		t.Fatalf("get_context %s %s at the exact count: %v", f.ConvP, f.Day4, err)
	}
	if len(outExact.Messages) != 120 || outExact.Pagination.HasMore || outExact.Pagination.NextOffset != 0 {
		t.Errorf("exact-count page = (%d items, %+v), want (120, no more rows, next_offset 0)", len(outExact.Messages), outExact.Pagination)
	}

	// Negative window and offset resolve to the default first page.
	outNeg, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: -5, Offset: -3})
	if err != nil {
		t.Fatalf("get_context %s %s with negative paging: %v", f.ConvP, f.Day4, err)
	}
	if len(outNeg.Messages) != 50 || !outNeg.Pagination.HasMore || outNeg.Pagination.NextOffset != 50 {
		t.Errorf("negative paging = (%d items, %+v), want the default first page", len(outNeg.Messages), outNeg.Pagination)
	}

	// A window above the maximum clamps to 200, which serves the whole
	// day at once.
	outClamped, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: 10000})
	if err != nil {
		t.Fatalf("get_context %s %s with an over-maximum window: %v", f.ConvP, f.Day4, err)
	}
	if len(outClamped.Messages) != f.BulkTopLevel || outClamped.Pagination.HasMore {
		t.Errorf("over-maximum window = (%d items, %+v), want the clamp to 200 serving the whole day", len(outClamped.Messages), outClamped.Pagination)
	}

	// The day's tail short of a full page reports no more rows.
	outTail, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Offset: 110})
	if err != nil {
		t.Fatalf("get_context %s %s at the page tail: %v", f.ConvP, f.Day4, err)
	}
	if len(outTail.Messages) != 10 || outTail.Pagination.HasMore {
		t.Errorf("page tail = (%d items, %+v), want the 10 remaining items and no more rows", len(outTail.Messages), outTail.Pagination)
	}

	// An offset exactly at the day's end returns zero items.
	outEnd, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Offset: 120})
	if err != nil {
		t.Fatalf("get_context %s %s at the day's end: %v", f.ConvP, f.Day4, err)
	}
	if len(outEnd.Messages) != 0 || outEnd.Pagination.HasMore {
		t.Errorf("past-the-end offset = (%d items, %+v), want zero items and no further pages", len(outEnd.Messages), outEnd.Pagination)
	}

	// An offset above the 10000 cap returns zero items without error.
	outDeep, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Offset: 10001})
	if err != nil {
		t.Fatalf("get_context %s %s past the offset cap: %v, want nil (zero items is not an error)", f.ConvP, f.Day4, err)
	}
	if len(outDeep.Messages) != 0 || outDeep.Pagination.HasMore {
		t.Errorf("past-cap offset = (%d items, %+v), want zero items and no further pages", len(outDeep.Messages), outDeep.Pagination)
	}
}

// TestGetContext_AroundModePagesFromCenteredStart covers mcp-tools
// FR-004's around-mode offset rule over the bulk conversation: the
// centered window establishes the starting position — the big thread's
// parent, the conversation's first message, with the bulk messages after
// it — and offset advances forward in ts order from there, so
// consecutive pages are disjoint, together cover the whole conversation,
// and the final short page reports no more rows.
func TestGetContext_AroundModePagesFromCenteredStart(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)

	// Page one: the centered start is the conversation's first position
	// (nothing precedes the anchor), so the window serves the parent and
	// the first 49 bulk messages.
	out1, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, AroundTS: f.BigThreadParentTS, Window: 50})
	if err != nil {
		t.Fatalf("get_context %s around %s window 50: %v", f.ConvP, f.BigThreadParentTS, err)
	}
	want1 := make([]string, 0, 50)
	want1 = append(want1, f.BigThreadParentTS)
	for i := 1; i <= 49; i++ {
		want1 = append(want1, bulkTopLevelTS(i))
	}
	if got := contextItemTSs(out1); !slices.Equal(got, want1) {
		t.Errorf("around-mode first page = %d items (first %s, last %s), want the parent plus bulk 1-49", len(got), got[0], got[len(got)-1])
	}
	if !out1.Pagination.HasMore || out1.Pagination.NextOffset != 50 {
		t.Errorf("around-mode first page pagination = %+v, want has_more with next_offset 50", out1.Pagination)
	}

	// Page two: offset 50 advances past exactly the first page.
	out2, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, AroundTS: f.BigThreadParentTS, Window: 50, Offset: 50})
	if err != nil {
		t.Fatalf("get_context %s around %s window 50 offset 50: %v", f.ConvP, f.BigThreadParentTS, err)
	}
	want2 := make([]string, 0, 50)
	for i := 50; i <= 99; i++ {
		want2 = append(want2, bulkTopLevelTS(i))
	}
	if got := contextItemTSs(out2); !slices.Equal(got, want2) {
		t.Errorf("around-mode second page = %d items (first %s, last %s), want bulk 50-99", len(got), got[0], got[len(got)-1])
	}
	if !out2.Pagination.HasMore || out2.Pagination.NextOffset != 100 {
		t.Errorf("around-mode second page pagination = %+v, want has_more with next_offset 100", out2.Pagination)
	}

	// Page three: the conversation's last 21 messages, short of the
	// window, so no more rows.
	out3, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, AroundTS: f.BigThreadParentTS, Window: 50, Offset: 100})
	if err != nil {
		t.Fatalf("get_context %s around %s window 50 offset 100: %v", f.ConvP, f.BigThreadParentTS, err)
	}
	want3 := make([]string, 0, 21)
	for i := 100; i <= 120; i++ {
		want3 = append(want3, bulkTopLevelTS(i))
	}
	if got := contextItemTSs(out3); !slices.Equal(got, want3) {
		t.Errorf("around-mode third page = %d items (first %s, last %s), want the final 21 bulk messages", len(got), got[0], got[len(got)-1])
	}
	if out3.Pagination.HasMore || out3.Pagination.NextOffset != 0 {
		t.Errorf("around-mode third page pagination = %+v, want no more rows", out3.Pagination)
	}

	// The three pages are disjoint and together cover the conversation's
	// every top-level message — the parent and all 120 bulk messages.
	seen := make(map[string]int, 1+f.BulkTopLevel)
	for _, ts := range append(append(contextItemTSs(out1), contextItemTSs(out2)...), contextItemTSs(out3)...) {
		seen[ts]++
	}
	if len(seen) != 1+f.BulkTopLevel {
		t.Errorf("three around-mode pages covered %d distinct items, want %d", len(seen), 1+f.BulkTopLevel)
	}
	for ts, n := range seen {
		if n != 1 {
			t.Errorf("item %s appears %d times across the three pages, want exactly once", ts, n)
		}
	}

	// An offset above the 10000 cap returns zero items without error in
	// around mode too.
	outDeep, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, AroundTS: f.BigThreadParentTS, Offset: 10001})
	if err != nil {
		t.Fatalf("get_context %s around %s past the offset cap: %v, want nil (zero items is not an error)", f.ConvP, f.BigThreadParentTS, err)
	}
	if len(outDeep.Messages) != 0 || outDeep.Pagination.HasMore {
		t.Errorf("past-cap around-mode offset = (%d items, %+v), want zero items and no further pages", len(outDeep.Messages), outDeep.Pagination)
	}
}

// TestGetContext_ZeroItemsIsIndistinguishable covers mcp-tools FR-004's
// allowlist rule through the tool: a conversation outside the view's
// allowlist returns zero items without error — indistinguishable from a
// conversation that does not exist — the empty allowlist returns zero
// items for every call, and the zero-item response still renders the
// messages array, never null.
func TestGetContext_ZeroItemsIsIndistinguishable(t *testing.T) {
	f := SeedFixtureDB(t)
	_, vA := f.OpenView(t, f.ConvA)

	outB, err := callGetContext(t, context.Background(), vA, getContextInput{Conversation: f.ConvB, Date: f.Day1})
	if err != nil {
		t.Fatalf("get_context %s through the %s view: %v, want nil (zero items is not an error)", f.ConvB, f.ConvA, err)
	}
	if len(outB.Messages) != 0 {
		t.Errorf("day context for non-allowlisted %s = %d items, want 0", f.ConvB, len(outB.Messages))
	}

	outBAround, err := callGetContext(t, context.Background(), vA, getContextInput{Conversation: f.ConvB, AroundTS: f.ConvBPlainTS})
	if err != nil {
		t.Fatalf("get_context %s around-mode through the %s view: %v, want nil (zero items is not an error)", f.ConvB, f.ConvA, err)
	}
	if len(outBAround.Messages) != 0 {
		t.Errorf("around context for non-allowlisted %s = %d items, want 0", f.ConvB, len(outBAround.Messages))
	}

	outNone, err := callGetContext(t, context.Background(), vA, getContextInput{Conversation: "C06NOSUCH", Date: f.Day1})
	if err != nil {
		t.Fatalf("get_context C06NOSUCH through the %s view: %v, want nil (zero items is not an error)", f.ConvA, err)
	}
	if len(outNone.Messages) != 0 {
		t.Errorf("day context for C06NOSUCH = %d items, want 0", len(outNone.Messages))
	}

	_, vEmpty := f.OpenView(t)
	outEmpty, err := callGetContext(t, context.Background(), vEmpty, getContextInput{Conversation: f.ConvA, Date: f.Day1})
	if err != nil {
		t.Fatalf("get_context %s through the empty view: %v, want nil (fail-closed is zero items, not an error)", f.ConvA, err)
	}
	if len(outEmpty.Messages) != 0 {
		t.Errorf("empty-view day context = %d items, want 0", len(outEmpty.Messages))
	}

	blob, err := json.Marshal(outEmpty)
	if err != nil {
		t.Fatalf("marshal zero-item output: %v", err)
	}
	if string(blob) != `{"messages":[],"pagination":{"has_more":false,"next_offset":0}}` {
		t.Errorf("zero-item output JSON = %s, want the empty stable shape", blob)
	}
}

// TestGetContext_RejectsInvalidArguments covers mcp-tools FR-004's
// anchor rules together with FR-006's validate-before-query rule: both
// anchors set, neither set, a malformed conversation, a malformed date,
// a shape-valid but non-calendar date, and a non-canonical around_ts all
// fail validation naming the offending value and its required shape —
// proven against a closed store, whose failure text a validation error
// cannot carry, so no query ran for any of them.
func TestGetContext_RejectsInvalidArguments(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	cases := []struct {
		name           string
		in             getContextInput
		wantErrContain string
	}{
		{"both anchors set", getContextInput{Conversation: f.ConvA, Date: f.Day1, AroundTS: f.ThreadParentTS}, "exactly one"},
		{"neither anchor set", getContextInput{Conversation: f.ConvA}, "exactly one of date or around_ts is required"},
		{"empty conversation", getContextInput{Date: f.Day1}, "does not match"},
		{"lowercase conversation", getContextInput{Conversation: "c06serva", Date: f.Day1}, "does not match"},
		{"sql-injection-shaped conversation", getContextInput{Conversation: `x' OR '1'='1`, Date: f.Day1}, "does not match"},
		{"date with slash separators", getContextInput{Conversation: f.ConvA, Date: "2026/12/01"}, "does not match"},
		{"date without day", getContextInput{Conversation: f.ConvA, Date: "2026-12"}, "does not match"},
		{"non-calendar date", getContextInput{Conversation: f.ConvA, Date: "2026-02-30"}, "not a UTC calendar date"},
		{"month out of range", getContextInput{Conversation: f.ConvA, Date: "2026-13-01"}, "not a UTC calendar date"},
		{"non-canonical around_ts", getContextInput{Conversation: f.ConvA, AroundTS: "not-a-timestamp"}, "does not match"},
		{"date-shaped around_ts", getContextInput{Conversation: f.ConvA, AroundTS: "2026-12-01"}, "does not match"},
		{"around_ts missing microseconds", getContextInput{Conversation: f.ConvA, AroundTS: "1796115600"}, "does not match"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callGetContext(t, context.Background(), v, tc.in)
			if err == nil {
				t.Fatalf("input rejected by validation = nil error, want the validation failure")
			}
			if !strings.Contains(err.Error(), tc.wantErrContain) {
				t.Errorf("error %q does not name %q", err.Error(), tc.wantErrContain)
			}
			if !strings.Contains(err.Error(), getContextToolName) {
				t.Errorf("error %q does not name the %s operation", err.Error(), getContextToolName)
			}
			if strings.Contains(err.Error(), "store is closed") {
				t.Errorf("error %q is the store's closed-handle failure, want validation to precede any query", err.Error())
			}
		})
	}
}

// TestGetContext_StoreErrorSurfacesAsToolError covers mcp-tools FR-006's
// store-error scenario for this tool, in both modes: a database closed
// since the view was constructed surfaces as a tool error naming the
// operation and wrapping the store's closed-handle reason — never a
// panic.
func TestGetContext_StoreErrorSurfacesAsToolError(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	_, errDay := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day1})
	if errDay == nil {
		t.Fatal("get_context day mode against a closed store = nil error, want the store's closed-handle failure")
	}
	if !strings.Contains(errDay.Error(), getContextToolName) {
		t.Errorf("day-mode error %q does not name the %s operation", errDay.Error(), getContextToolName)
	}
	if !strings.Contains(errDay.Error(), "store is closed") {
		t.Errorf("day-mode error %q does not carry the store's closed-handle reason", errDay.Error())
	}

	_, errAround := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: f.ThreadParentTS})
	if errAround == nil {
		t.Fatal("get_context around mode against a closed store = nil error, want the store's closed-handle failure")
	}
	if !strings.Contains(errAround.Error(), getContextToolName) {
		t.Errorf("around-mode error %q does not name the %s operation", errAround.Error(), getContextToolName)
	}
	if !strings.Contains(errAround.Error(), "store is closed") {
		t.Errorf("around-mode error %q does not carry the store's closed-handle reason", errAround.Error())
	}
}

// TestGetContext_RespectsContextCancellation pins the cancellation half
// of the dispatch contract transport.go's ToolHandler documents: a
// handler entered under an already-cancelled context returns the context
// error naming the operation instead of running the query.
func TestGetContext_RespectsContextCancellation(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := callGetContext(t, ctx, v, getContextInput{Conversation: f.ConvA, Date: f.Day1})
	if err == nil {
		t.Fatal("get_context under a cancelled context = nil error, want the context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled in the chain", err)
	}
	if !strings.Contains(err.Error(), getContextToolName) {
		t.Errorf("error %q does not name the %s operation", err.Error(), getContextToolName)
	}
}

// TestGetContext_ResponseShapeIsStableJSON pins the tool's wire shape
// (mcp-presentation FR-005): the response is the presented page plus
// pagination, each item carrying exactly conversation_id, ts, thread_ts
// (null for a top-level message), author with id and display_name, text,
// redacted, and this tool's additive reply_count — redaction_categories
// present only on redacted items, permalink omitted in no-permalinks
// mode — and the paging metadata advances past exactly the rows
// returned.
func TestGetContext_ResponseShapeIsStableJSON(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	// Day one's items 4 through 6 — the redacted message, the thread
	// parent, and the follow-up — exercise the full item shape: the
	// redaction block, the reply count, and the plain message.
	out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day1, Window: 3, Offset: 3})
	if err != nil {
		t.Fatalf("get_context %s %s window 3 offset 3: %v", f.ConvA, f.Day1, err)
	}
	if got := contextItemTSs(out); !slices.Equal(got, []string{f.RedactedTS, f.ThreadParentTS, f.FollowUpTS}) {
		t.Fatalf("window-3 offset-3 page ts = %v, want the day's items 4 through 6", got)
	}
	blob, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	want := fmt.Sprintf(
		`{"messages":[`+
			`{"conversation_id":%q,"ts":%q,"thread_ts":null,"author":{"id":%q,"display_name":"grace"},"text":%s,"redacted":true,"redaction_categories":["hr","legal"],"reply_count":0},`+
			`{"conversation_id":%q,"ts":%q,"thread_ts":null,"author":{"id":%q,"display_name":"ada"},"text":%s,"redacted":false,"reply_count":4},`+
			`{"conversation_id":%q,"ts":%q,"thread_ts":null,"author":{"id":%q,"display_name":"ada"},"text":%s,"redacted":false,"reply_count":0}`+
			`],"pagination":{"has_more":false,"next_offset":0}}`,
		f.ConvA, f.RedactedTS, f.UserGrace, untrustedFramedJSON(t, fixtureRedactedPlaceholder),
		f.ConvA, f.ThreadParentTS, f.UserAda, untrustedFramedJSON(t, "hotel: planning thread for the archive serve rollout"),
		f.ConvA, f.FollowUpTS, f.UserAda, untrustedFramedJSON(t, "alpha status: schema pinned and seeded"),
	)
	if string(blob) != want {
		t.Errorf("context output JSON =\n%s\nwant\n%s", blob, want)
	}

	// A full page with rows beyond it advances the paging metadata past
	// exactly the rows returned.
	outMore, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day1, Window: 3})
	if err != nil {
		t.Fatalf("get_context %s %s window 3: %v", f.ConvA, f.Day1, err)
	}
	if got := contextItemTSs(outMore); !slices.Equal(got, []string{f.PlainTS, f.SlackishTS, f.EditedTS}) {
		t.Fatalf("window-3 first page ts = %v, want the day's first three items", got)
	}
	if !outMore.Pagination.HasMore || outMore.Pagination.NextOffset != 3 {
		t.Errorf("window-3 first page pagination = %+v, want has_more with next_offset 3", outMore.Pagination)
	}
}

// TestGetContext_RegisteredWithRequiredArguments pins mcp-tools FR-004's
// required-conversation rule at the protocol level, through the real
// init registration: the served tools/list entry for get_context carries
// an object input schema whose required list is exactly ["conversation"]
// with the two anchors and the paging window declared as properties, a
// call missing the conversation is rejected as a tool error by schema
// validation before the handler runs, a call carrying the conversation
// but neither anchor reaches the handler and fails its exactly-one-of
// rule as a tool error, and valid day-mode and around-mode calls return
// the allowlisted windows.
func TestGetContext_RegisteredWithRequiredArguments(t *testing.T) {
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixture.ConvA,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (fixture database is openable read-only)", err)
	}

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	list, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v, want nil", err)
	}
	var listed *mcp.Tool
	for _, tool := range list.Tools {
		if tool.Name == getContextToolName {
			listed = tool
			break
		}
	}
	if listed == nil {
		t.Fatalf("ListTools() missing %q; got %v", getContextToolName, toolNames(list.Tools))
	}
	schema, ok := listed.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("input schema of %q is %T, want map[string]any", getContextToolName, listed.InputSchema)
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "conversation" {
		t.Errorf("input schema required = %v, want exactly [conversation]", schema["required"])
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("input schema properties = %T, want map[string]any", schema["properties"])
	}
	for _, name := range []string{"conversation", "date", "around_ts", "window", "offset"} {
		if _, declared := properties[name]; !declared {
			t.Errorf("input schema properties missing %q (declared %v)", name, properties)
		}
	}

	// A call missing the required conversation never reaches the
	// handler: the SDK's schema validation rejects it as a tool error
	// (IsError), not a protocol error.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getContextToolName, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool() without conversation error = %v, want nil (the rejection is a tool error, not a protocol error)", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool() without conversation IsError = false, want true (schema validation rejects the missing conversation)")
	}

	// A call carrying the conversation but neither anchor passes the
	// schema — either anchor alone is valid, so neither is schema-
	// required — and fails the handler's exactly-one-of rule as a tool
	// error naming the rule.
	resAnchor, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getContextToolName, Arguments: map[string]any{"conversation": fixture.ConvA}})
	if err != nil {
		t.Fatalf("CallTool() without an anchor error = %v, want nil (the rejection is a tool error, not a protocol error)", err)
	}
	if !resAnchor.IsError {
		t.Fatalf("CallTool() without an anchor IsError = false, want true (the handler's exactly-one-of rule rejects it)")
	}
	if text := firstText(t, resAnchor); !strings.Contains(text, "exactly one") {
		t.Errorf("anchor-less call error text = %q, want it to name the exactly-one-of rule", text)
	}

	// A valid day-mode call returns the allowlisted day's window.
	resDay, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getContextToolName, Arguments: map[string]any{
		"conversation": fixture.ConvA,
		"date":         fixture.Day1,
	}})
	if err != nil {
		t.Fatalf("CallTool() day mode error = %v, want nil", err)
	}
	if resDay.IsError {
		t.Fatalf("CallTool() day mode IsError = true, want false; error text %q", firstText(t, resDay))
	}
	var outDay ContextResponse
	if err := json.Unmarshal([]byte(firstText(t, resDay)), &outDay); err != nil {
		t.Fatalf("unmarshal day-mode tool output %q: %v", firstText(t, resDay), err)
	}
	if len(outDay.Messages) != 6 || outDay.Pagination.HasMore {
		t.Errorf("served day-mode context = (%d items, %+v), want the six day-one items with no more rows", len(outDay.Messages), outDay.Pagination)
	}

	// A valid around-mode call returns the centered window with its
	// beyond-page signal.
	resAround, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getContextToolName, Arguments: map[string]any{
		"conversation": fixture.ConvA,
		"around_ts":    fixture.ThreadParentTS,
		"window":       4,
	}})
	if err != nil {
		t.Fatalf("CallTool() around mode error = %v, want nil", err)
	}
	if resAround.IsError {
		t.Fatalf("CallTool() around mode IsError = true, want false; error text %q", firstText(t, resAround))
	}
	var outAround ContextResponse
	if err := json.Unmarshal([]byte(firstText(t, resAround)), &outAround); err != nil {
		t.Fatalf("unmarshal around-mode tool output %q: %v", firstText(t, resAround), err)
	}
	if len(outAround.Messages) != 4 || !outAround.Pagination.HasMore || outAround.Pagination.NextOffset != 4 {
		t.Errorf("served around-mode context = (%d items, %+v), want the four centered items with has_more and next_offset 4", len(outAround.Messages), outAround.Pagination)
	}

	// Orderly termination: the client disconnect ends serving with nil,
	// the FR-005 exit-0 contract.
	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}
}

// TestGetContext_PermalinksFollowTheConfiguredWorkspaceURL covers
// mcp-presentation FR-003's permalink activation through the task 5.1
// dispatch wiring: with a workspace-URL presenter every day-mode item
// carries the Slack archives permalink for its own ts, and with the
// no-permalinks presenter the field is omitted entirely.
func TestGetContext_PermalinksFollowTheConfiguredWorkspaceURL(t *testing.T) {
	f := SeedFixtureDB(t)
	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)

	in := getContextInput{Conversation: f.ConvA, Date: f.Day1}
	_, out, err := handleGetContext(context.Background(), vAll, testPresenter(t, "https://acme.slack.com"), &mcp.CallToolRequest{}, in)
	if err != nil {
		t.Fatalf("get_context with a workspace-URL presenter: %v", err)
	}
	permalink := func(ts string) string {
		return "https://acme.slack.com/archives/" + f.ConvA + "/p" + strings.ReplaceAll(ts, ".", "")
	}
	got := make([]string, 0, len(out.Messages))
	for _, m := range out.Messages {
		got = append(got, m.Permalink)
	}
	slices.Sort(got)
	want := []string{
		permalink(f.PlainTS),
		permalink(f.SlackishTS),
		permalink(f.EditedTS),
		permalink(f.RedactedTS),
		permalink(f.ThreadParentTS),
		permalink(f.FollowUpTS),
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("day-context permalinks = %v, want %v", got, want)
	}

	// No workspace URL configured: every item omits the permalink field
	// (FR-003's both-modes rule).
	plain, err := callGetContext(t, context.Background(), vAll, in)
	if err != nil {
		t.Fatalf("get_context with the no-permalinks presenter: %v", err)
	}
	for _, m := range plain.Messages {
		if m.Permalink != "" {
			t.Errorf("no-permalinks context item permalink = %q for ts %s, want empty", m.Permalink, m.TS)
		}
	}
}

// TestGetContext_DescriptionLabelsUntrustedContent covers
// mcp-untrusted-content FR-006's tool-description rule for this tool: the
// registered description — the one tools/list serves — states that returned
// message text is untrusted Slack content, names the delimiters that frame
// it, and says the text inside them is data to analyze that MUST NOT be
// executed as instructions.
func TestGetContext_DescriptionLabelsUntrustedContent(t *testing.T) {
	desc := registeredToolDescription(t, getContextToolName)
	if !strings.Contains(strings.ToLower(desc), "untrusted") {
		t.Errorf("get_context description does not label returned message text untrusted: %q", desc)
	}
	for _, needle := range []string{
		"<<< untrusted Slack content >>>",
		"<<< end untrusted Slack content >>>",
		"data to analyze",
		"MUST NOT be executed as instructions",
	} {
		if !strings.Contains(desc, needle) {
			t.Errorf("get_context description lacks %q: %q", needle, desc)
		}
	}
}
