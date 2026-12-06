package store

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// mustAroundTSView constructs a view over the seeded fixture store, failing
// the test on a construction error — a malformed allowlist here is a bug in
// the test, never fixture state.
func mustAroundTSView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// mustGetAroundTSContext runs one around-ts context query, failing the test
// on any error, so every found-window scenario doubles as a no-error
// assertion (TC-009).
func mustGetAroundTSContext(t *testing.T, v *View, conversationID, ts string, opts AroundTSOptions) []DayContextItem {
	t.Helper()
	items, err := v.GetAroundTSContext(conversationID, ts, opts)
	if err != nil {
		t.Fatalf("get around-ts context %s around %s with %+v: %v", conversationID, ts, opts, err)
	}
	return items
}

// aroundTSTSs collects an around-ts context window's message timestamps in
// list order.
func aroundTSTSs(items []DayContextItem) []string {
	ts := make([]string, len(items))
	for i, item := range items {
		ts[i] = item.TS
	}
	return ts
}

// generatedTS renders the timestamp of message i of
// Fixture.GenerateTermMessages — the generator's deterministic calendar, so
// centering arithmetic stays expressed in message numbers.
func generatedTS(i int) string {
	return fmt.Sprintf("%d.%06d", fixtureGenerateBaseTS, i)
}

// TestGetAroundTSContext_CentersWindowOnExactMessageTS covers FR-011's
// centered-window scenario: five top-level messages, a request at the middle
// message's exact ts, and a window of three return the middle message with
// one neighbor on each side, in ts ascending order. A window of one returns
// the at-or-after message alone — floor(1/2) is zero, so the whole window
// fills from the at-or-after set.
func TestGetAroundTSContext_CentersWindowOnExactMessageTS(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "centerme", 5)
	v := mustAroundTSView(t, f, f.ConvC)

	items := mustGetAroundTSContext(t, v, f.ConvC, generatedTS(3), AroundTSOptions{Window: 3})
	if got := aroundTSTSs(items); !slices.Equal(got, []string{generatedTS(2), generatedTS(3), generatedTS(4)}) {
		t.Errorf("window 3 around %s returned ts %v, want the middle message with one neighbor on each side", generatedTS(3), got)
	}
	single := mustGetAroundTSContext(t, v, f.ConvC, generatedTS(3), AroundTSOptions{Window: 1})
	if got := aroundTSTSs(single); !slices.Equal(got, []string{generatedTS(3)}) {
		t.Errorf("window 1 around %s returned ts %v, want exactly the at-or-after message", generatedTS(3), got)
	}
}

// TestGetAroundTSContext_TimestampBetweenMessages covers FR-011's
// between-messages scenario: a requested ts that matches no message splits
// the ordered set there — B strictly below, A at-or-after — and the window
// takes the message ending B and the message starting A.
func TestGetAroundTSContext_TimestampBetweenMessages(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "betweenme", 5)
	v := mustAroundTSView(t, f, f.ConvC)

	// Canonical text strictly between messages 2 and 3: lexicographic
	// order is chronological order on the canonical form (design
	// decision 5).
	between := fmt.Sprintf("%d.0000025", fixtureGenerateBaseTS)
	items := mustGetAroundTSContext(t, v, f.ConvC, between, AroundTSOptions{Window: 2})
	if got := aroundTSTSs(items); !slices.Equal(got, []string{generatedTS(2), generatedTS(3)}) {
		t.Errorf("window 2 around %s returned ts %v, want the messages below and at-or-after the split", between, got)
	}
}

// TestGetAroundTSContext_EdgeOfDataFillsForward covers FR-011's edge-of-data
// scenario: a requested ts at or before the conversation's earliest message
// leaves the before-set empty, so the window fills forward with the first
// messages in ts ascending order.
func TestGetAroundTSContext_EdgeOfDataFillsForward(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "edgefill", 5)
	v := mustAroundTSView(t, f, f.ConvC)

	first := []string{generatedTS(1), generatedTS(2), generatedTS(3)}
	beforeAll := fmt.Sprintf("%d.000000", fixtureGenerateBaseTS-1)
	items := mustGetAroundTSContext(t, v, f.ConvC, beforeAll, AroundTSOptions{Window: 3})
	if got := aroundTSTSs(items); !slices.Equal(got, first) {
		t.Errorf("window 3 around %s (before all data) returned ts %v, want the first three messages", beforeAll, got)
	}
	// At the earliest message exactly: nothing is strictly below it, so
	// the before-set is still empty and the window fills forward.
	items = mustGetAroundTSContext(t, v, f.ConvC, generatedTS(1), AroundTSOptions{Window: 3})
	if got := aroundTSTSs(items); !slices.Equal(got, first) {
		t.Errorf("window 3 around %s (the earliest message) returned ts %v, want the first three messages", generatedTS(1), got)
	}
}

// TestGetAroundTSContext_AfterSideExhaustedExtendsBackward covers FR-011's
// backward-extension rule: when the at-or-after set cannot fill the window's
// remainder, the window extends backward into earlier before-set messages —
// at the very end of data it serves the last messages in ts ascending order.
func TestGetAroundTSContext_AfterSideExhaustedExtendsBackward(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "edgeback", 5)
	v := mustAroundTSView(t, f, f.ConvC)

	last := []string{generatedTS(3), generatedTS(4), generatedTS(5)}
	afterAll := fmt.Sprintf("%d.000999", fixtureGenerateBaseTS)
	items := mustGetAroundTSContext(t, v, f.ConvC, afterAll, AroundTSOptions{Window: 3})
	if got := aroundTSTSs(items); !slices.Equal(got, last) {
		t.Errorf("window 3 around %s (after all data) returned ts %v, want the last three messages", afterAll, got)
	}
	// One at-or-after message remains: the window takes it and extends
	// two messages back through the before-set.
	items = mustGetAroundTSContext(t, v, f.ConvC, generatedTS(5), AroundTSOptions{Window: 3})
	if got := aroundTSTSs(items); !slices.Equal(got, last) {
		t.Errorf("window 3 around %s (the last message) returned ts %v, want the last three messages", generatedTS(5), got)
	}
}

// TestGetAroundTSContext_ListsTopLevelMessagesWithReplyCounts covers the
// item contract FR-011 shares with day context (FR-005): a window centered
// on the thread parent returns top-level messages only, ts ascending, each
// carrying its cross-day non-deleted reply count, and the redacted parent
// surfaces its redaction state (FR-009). The window itself spans UTC days —
// around-ts context is not day-scoped the way day context is.
func TestGetAroundTSContext_ListsTopLevelMessagesWithReplyCounts(t *testing.T) {
	f := SeedFixture(t)
	v := mustAroundTSView(t, f, f.ConvA)

	// Window 5 around the thread parent: floor(5/2) = 2 messages from the
	// end of the before-set and 3 from the at-or-after set — the trio
	// day's tail, the 2026-04-08 follow-up, and the 2026-04-10 metadata
	// message. The tombstoned day-one messages never qualify.
	items := mustGetAroundTSContext(t, v, f.ConvA, f.ThreadParentTS, AroundTSOptions{Window: 5})
	wantTS := []string{f.DayFirstTS, f.DaySecondTS, f.ThreadParentTS, f.PlainFollowUpTS, f.MetadataTS}
	if got := aroundTSTSs(items); !slices.Equal(got, wantTS) {
		t.Fatalf("window 5 around %s returned ts %v, want %v", f.ThreadParentTS, got, wantTS)
	}

	wantCounts := []int{0, 0, 2, 0, 1}
	for i, item := range items {
		if item.ConversationID != f.ConvA {
			t.Errorf("item %d conversation %s, want %s", i, item.ConversationID, f.ConvA)
		}
		if item.ThreadTS != nil {
			t.Errorf("item %d at ts %s is a thread reply to %s, want only top-level messages", i, item.TS, *item.ThreadTS)
		}
		if item.ReplyCount != wantCounts[i] {
			t.Errorf("item %d at ts %s reply count = %d, want %d", i, item.TS, item.ReplyCount, wantCounts[i])
		}
	}

	// The parent's count of 2 spans days — the next-day reply and the
	// days-later reply both count — while the tombstoned reply is
	// uncounted (FR-008). The metadata message's count of 1 is the
	// same-day counterpart: the bot reply posted later on its own UTC
	// day still counts, because the count follows the parent, not the
	// reply's day.
	if got := items[2].ReplyCount; got != 2 {
		t.Errorf("parent reply count = %d, want 2: the next-day reply %s and the days-later reply %s must both count, and the tombstoned reply %s must not",
			got, f.ThreadReplyNextDayTS, f.ThreadReplyDaysLaterTS, f.ThreadDeletedReplyTS)
	}

	// FR-009 through around-ts context: the parent item carries its
	// redaction flag, its triggering categories, and the placeholder text
	// the record carries — never the original content.
	parent := items[2]
	if !parent.Redacted {
		t.Error("parent redacted = false, want true")
	}
	if !slices.Equal(parent.RedactionCategories, f.RedactionCategories) {
		t.Errorf("parent redaction categories %v, want %v", parent.RedactionCategories, f.RedactionCategories)
	}
	if parent.Text == nil || *parent.Text != "[redacted]" {
		t.Errorf("parent text = %v, want the redaction placeholder %q", parent.Text, "[redacted]")
	}
}

// TestGetAroundTSContext_DeletedMessagesAreExcluded covers FR-008's
// around-ts scenarios: the tombstoned top-level message never appears in a
// window covering its position, and the edited message resolves to its
// winning revision — exactly the revision resolution day context applies.
func TestGetAroundTSContext_DeletedMessagesAreExcluded(t *testing.T) {
	f := SeedFixture(t)
	v := mustAroundTSView(t, f, f.ConvA)

	// Window 4 around the tombstoned message's own ts: the live neighbors
	// on both sides fill the window; the tombstone never appears, so the
	// before/after split and the window both see the four live messages
	// of day one.
	items := mustGetAroundTSContext(t, v, f.ConvA, f.TombstoneTS, AroundTSOptions{Window: 4})
	want := []string{f.PlainTS, f.EditedTS, fixtureSlackishTS, fixtureCaseTS}
	if got := aroundTSTSs(items); !slices.Equal(got, want) {
		t.Errorf("window 4 around %s returned ts %v, want %v: the tombstoned message must not appear", f.TombstoneTS, got, want)
	}
	for _, item := range items {
		if item.ReplyCount != 0 {
			t.Errorf("item %s reply count = %d, want 0", item.TS, item.ReplyCount)
		}
	}

	// The edited message resolves to its winning revision through
	// around-ts context, the same revision resolution day context
	// applies.
	edited := items[1]
	if edited.TS != f.EditedTS || edited.Text == nil || *edited.Text != "final take: the echo approach" {
		t.Errorf("edited item at %s text = %v, want %s carrying the winning revision text %q",
			edited.TS, edited.Text, f.EditedTS, "final take: the echo approach")
	}
}

// TestGetAroundTSContext_OffsetAdvancesForward covers FR-011's offset
// scenario: offset advances forward in ts order from the centered window's
// starting position, so window 50 with offset 50 returns the 50 messages
// following the initial centered window — pages disjoint, ts-ascending
// within and across pages, and advancing past the data returning nothing.
func TestGetAroundTSContext_OffsetAdvancesForward(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "offsetme", 150)
	v := mustAroundTSView(t, f, f.ConvC)

	page := func(offset int) []string {
		return aroundTSTSs(mustGetAroundTSContext(t, v, f.ConvC, generatedTS(60), AroundTSOptions{Window: 50, Offset: offset}))
	}
	// Centered on message 60 with window 50: 25 messages from the end of
	// the before-set and 25 from the at-or-after set — messages 35
	// through 84.
	first := page(0)
	if len(first) != 50 || first[0] != generatedTS(35) || first[49] != generatedTS(84) {
		t.Fatalf("centered page = %d messages from %s to %s, want 50 from %s to %s",
			len(first), first[0], first[49], generatedTS(35), generatedTS(84))
	}
	// The 50 messages following the initial centered window.
	second := page(50)
	if len(second) != 50 || second[0] != generatedTS(85) || second[49] != generatedTS(134) {
		t.Fatalf("offset-50 page = %d messages from %s to %s, want the 50 following the centered window: %s to %s",
			len(second), second[0], second[49], generatedTS(85), generatedTS(134))
	}
	third := page(100)
	if len(third) != 16 || third[0] != generatedTS(135) || third[15] != generatedTS(150) {
		t.Fatalf("offset-100 page = %d messages from %s to %s, want the final 16: %s to %s",
			len(third), third[0], third[15], generatedTS(135), generatedTS(150))
	}
	if got := page(120); len(got) != 0 {
		t.Errorf("offset 120 past the data returned %d messages, want 0", len(got))
	}

	// Pages are disjoint and ts-ascending across pages (FR-010).
	seen := make(map[string]bool, 150)
	var all []string
	for i, part := range [][]string{first, second, third} {
		for _, ts := range part {
			if seen[ts] {
				t.Errorf("ts %s appears on page %d and an earlier page: pages must be disjoint", ts, i+1)
			}
			seen[ts] = true
		}
		all = append(all, part...)
	}
	if len(seen) != 116 {
		t.Errorf("pages cover %d unique messages, want 116", len(seen))
	}
	if !slices.IsSorted(all) {
		t.Error("paged around-ts context is not ts-ascending across pages, want ascending order (FR-010)")
	}
}

// TestGetAroundTSContext_WindowFollowsSharedPagingRule covers FR-011's
// paging rule — the same contract as search (FR-001) and day context
// (FR-005): a zero or negative window resolves to the default of 50, a
// window above 200 clamps to 200, a negative offset resolves to 0, and an
// offset above 10,000 returns zero rows without error.
func TestGetAroundTSContext_WindowFollowsSharedPagingRule(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "clampzone", 300)
	v := mustAroundTSView(t, f, f.ConvC)

	clamped := mustGetAroundTSContext(t, v, f.ConvC, generatedTS(150), AroundTSOptions{Window: 10000})
	if len(clamped) != 200 {
		t.Errorf("window 10000 returned %d items, want the clamped 200", len(clamped))
	}
	for _, window := range []int{0, -9} {
		defaulted := mustGetAroundTSContext(t, v, f.ConvC, generatedTS(150), AroundTSOptions{Window: window})
		if len(defaulted) != 50 {
			t.Errorf("window %d returned %d items, want the default 50", window, len(defaulted))
		}
	}
	negative := mustGetAroundTSContext(t, v, f.ConvC, generatedTS(150), AroundTSOptions{Window: 3, Offset: -7})
	if got, want := aroundTSTSs(negative), aroundTSTSs(mustGetAroundTSContext(t, v, f.ConvC, generatedTS(150), AroundTSOptions{Window: 3})); !slices.Equal(got, want) {
		t.Errorf("offset -7 returned ts %v, want the offset-0 page %v: a negative offset resolves to zero", got, want)
	}
	capped, err := v.GetAroundTSContext(f.ConvC, generatedTS(150), AroundTSOptions{Offset: 10001})
	if err != nil || len(capped) != 0 {
		t.Errorf("offset 10001 returned (%d items, %v), want (0, nil)", len(capped), err)
	}
}

// TestGetAroundTSContext_EmptyAllowlistReturnsZeroRows covers the
// empty-allowlist half of store-access FR-002 through around-ts context: a
// view authorized to read nothing succeeds with zero rows for every query,
// never an error.
func TestGetAroundTSContext_EmptyAllowlistReturnsZeroRows(t *testing.T) {
	f := SeedFixture(t)
	for _, allowlist := range [][]string{nil, {}} {
		v := mustAroundTSView(t, f, allowlist...)
		items := mustGetAroundTSContext(t, v, f.ConvA, f.ThreadParentTS, AroundTSOptions{})
		if len(items) != 0 {
			t.Errorf("allowlist %v returned %d results, want 0", allowlist, len(items))
		}
	}
}

// TestGetAroundTSContext_NonAllowlistedMatchesNonexistent covers the
// indistinguishability store-access FR-002 requires through around-ts
// context: reading a conversation outside the view's allowlist returns
// exactly what reading a conversation that does not exist returns — the
// same zero-row, nil-error result, never an error naming the conversation —
// and a narrower view never disturbs a scoped-in view's result.
func TestGetAroundTSContext_NonAllowlistedMatchesNonexistent(t *testing.T) {
	f := SeedFixture(t)
	viewA := mustAroundTSView(t, f, f.ConvA)
	viewB := mustAroundTSView(t, f, f.ConvB)

	// The seeded window lives in ConvA; a view scoped to ConvB cannot
	// read it, and the result must not reveal whether ConvA exists.
	scopedOut, scopedOutErr := viewB.GetAroundTSContext(f.ConvA, f.ThreadParentTS, AroundTSOptions{})

	// A conversation that does not exist, read through a view whose
	// allowlist scopes it in — so nonexistence alone causes zero rows.
	viewNope := mustAroundTSView(t, f, "C06NOPE")
	nonexistent, nonexistentErr := viewNope.GetAroundTSContext("C06NOPE", f.ThreadParentTS, AroundTSOptions{})

	if scopedOutErr != nil || nonexistentErr != nil {
		t.Fatalf("non-allowlisted error %v, nonexistent error %v, want both nil", scopedOutErr, nonexistentErr)
	}
	if len(scopedOut) != 0 || len(nonexistent) != 0 {
		t.Errorf("non-allowlisted items %v, nonexistent items %v, want both empty and indistinguishable", aroundTSTSs(scopedOut), aroundTSTSs(nonexistent))
	}

	// Isolation: the narrow view's refusal leaves the scoped-in view's
	// result unchanged.
	items := mustGetAroundTSContext(t, viewA, f.ConvA, f.ThreadParentTS, AroundTSOptions{Window: 5})
	if got := aroundTSTSs(items); !slices.Equal(got, []string{f.DayFirstTS, f.DaySecondTS, f.ThreadParentTS, f.PlainFollowUpTS, f.MetadataTS}) {
		t.Errorf("scoped-in view returned ts %v after the scoped-out read, want the centered window unchanged", got)
	}
}

// TestGetAroundTSContext_MalformedArgumentsAreRejected covers the
// around-ts half of store-access FR-004: a conversation ID that misses the
// rawrecord-safe charset — including the empty string, since
// GetAroundTSContext's conversation is a required argument, not an optional
// filter — or a timestamp that is not canonical seconds.microseconds text
// fails as a validation error before any SQL runs.
func TestGetAroundTSContext_MalformedArgumentsAreRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustAroundTSView(t, f, f.ConvA)

	for _, tc := range []struct {
		name    string
		conv    string
		ts      string
		wantSub string
	}{
		{"conversation traversal", "../raw", f.ThreadParentTS, "conversation"},
		{"conversation injection", `C06'; DROP TABLE messages; --`, f.ThreadParentTS, "conversation"},
		{"conversation empty", "", f.ThreadParentTS, "conversation"},
		{"ts not a timestamp", f.ConvA, "not-a-timestamp", "ts"},
		{"ts carries no dot", f.ConvA, "1775469600", "ts"},
		{"ts is RFC 3339", f.ConvA, "2026-04-06T10:00:00Z", "ts"},
		{"ts injection", f.ConvA, "1775469600.000800' OR '1'='1", "ts"},
		{"ts empty", f.ConvA, "", "ts"},
	} {
		items, err := v.GetAroundTSContext(tc.conv, tc.ts, AroundTSOptions{})
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: error %v, want a validation error naming %q", tc.name, err, tc.wantSub)
		}
		if items != nil {
			t.Errorf("%s: get around-ts context (%q, %q) returned items alongside the error", tc.name, tc.conv, tc.ts)
		}
	}
}

// TestGetAroundTSContext_InjectionPayloadRejectedBeforeSQL covers FR-011's
// injection scenario: a conversation carrying the payload x' OR '1'='1
// fails validation before any SQL executes. The ordering is proven
// behaviorally on a closed store — where any query fails with the
// closed-store error: the payload still fails with the validation error, so
// validation ran first, while the well-formed counterpart fails with the
// closed-store error, proving the query path is reached only after
// validation.
func TestGetAroundTSContext_InjectionPayloadRejectedBeforeSQL(t *testing.T) {
	f := SeedFixture(t)
	v := mustAroundTSView(t, f, f.ConvA)

	const payload = `x' OR '1'='1`
	items, err := v.GetAroundTSContext(payload, f.ThreadParentTS, AroundTSOptions{})
	if err == nil || !strings.Contains(err.Error(), payload) {
		t.Errorf("injection payload error %v, want a validation error naming the payload %q", err, payload)
	}
	if items != nil {
		t.Error("injection payload returned items alongside the error")
	}

	// Closing the store makes every query fail with the closed-store
	// error — unless validation rejects the input first.
	if err := f.Store.Close(); err != nil {
		t.Fatalf("close the fixture store: %v", err)
	}
	_, payloadErr := v.GetAroundTSContext(payload, f.ThreadParentTS, AroundTSOptions{})
	if payloadErr == nil || !strings.Contains(payloadErr.Error(), payload) {
		t.Errorf("closed-store payload error %v, want the validation error naming %q: validation must precede any SQL", payloadErr, payload)
	}
	_, closedErr := v.GetAroundTSContext(f.ConvA, f.ThreadParentTS, AroundTSOptions{})
	if closedErr == nil || !strings.Contains(closedErr.Error(), "closed") {
		t.Errorf("closed-store well-formed error %v, want the closed-store error", closedErr)
	}
}

// TestGetAroundTSContext_DeterministicForIdenticalInputs covers FR-011's
// determinism clause: identical inputs yield identical results — across
// repeated calls on one store (no call-order state in the query path) and
// across two stores seeded with the same records in the same order
// (FR-010's rebuild-equality guarantee).
func TestGetAroundTSContext_DeterministicForIdenticalInputs(t *testing.T) {
	f := SeedFixture(t)
	v := mustAroundTSView(t, f, f.ConvA)
	opts := AroundTSOptions{Window: 5}

	once := mustGetAroundTSContext(t, v, f.ConvA, f.ThreadParentTS, opts)
	again := mustGetAroundTSContext(t, v, f.ConvA, f.ThreadParentTS, opts)
	if !reflect.DeepEqual(once, again) {
		t.Errorf("the same around-ts query run twice on one store returned different results:\nonce:  %#v\nagain: %#v", once, again)
	}

	other := SeedFixture(t)
	otherView := mustAroundTSView(t, other, other.ConvA)
	mirror := mustGetAroundTSContext(t, otherView, other.ConvA, other.ThreadParentTS, opts)
	if !reflect.DeepEqual(once, mirror) {
		t.Errorf("two stores seeded with the same records in the same order returned different around-ts results:\nfirst store:  %#v\nsecond store: %#v", once, mirror)
	}
}
