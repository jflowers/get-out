package store

import (
	"slices"
	"strings"
	"testing"
)

// mustDayContextView constructs a view over the seeded fixture store, failing
// the test on a construction error — a malformed allowlist here is a bug in
// the test, never fixture state.
func mustDayContextView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// mustGetDayContext runs one day-context query, failing the test on any
// error, so every found-day scenario doubles as a no-error assertion
// (TC-009).
func mustGetDayContext(t *testing.T, v *View, conversationID, day string, opts DayContextOptions) []DayContextItem {
	t.Helper()
	items, err := v.GetDayContext(conversationID, day, opts)
	if err != nil {
		t.Fatalf("get day context %s on %s with %+v: %v", conversationID, day, opts, err)
	}
	return items
}

// dayContextTSs collects a day context's message timestamps in list order.
func dayContextTSs(items []DayContextItem) []string {
	ts := make([]string, len(items))
	for i, item := range items {
		ts[i] = item.TS
	}
	return ts
}

// TestGetDayContext_ListsTopLevelMessagesWithReplyCounts covers store-queries
// FR-005's listing scenario: the day-context trio on DayContextDay returns
// exactly three top-level messages in ts order carrying reply counts 0, 0,
// and 2, and thread replies never appear in the list. The redacted parent
// surfaces its redaction state (FR-009).
func TestGetDayContext_ListsTopLevelMessagesWithReplyCounts(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvA)

	items := mustGetDayContext(t, v, f.ConvA, f.DayContextDay, DayContextOptions{})
	wantTS := []string{f.DayFirstTS, f.DaySecondTS, f.ThreadParentTS}
	if got := dayContextTSs(items); !slices.Equal(got, wantTS) {
		t.Fatalf("day context on %s returned ts %v, want %v in ts order", f.DayContextDay, got, wantTS)
	}

	wantCounts := []int{0, 0, 2}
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

	// FR-009 through day context: the parent item carries its redaction
	// flag and triggering categories.
	parent := items[2]
	if !parent.Redacted {
		t.Error("parent redacted = false, want true")
	}
	if !slices.Equal(parent.RedactionCategories, f.RedactionCategories) {
		t.Errorf("parent redaction categories %v, want %v", parent.RedactionCategories, f.RedactionCategories)
	}
}

// TestGetDayContext_CrossDayRepliesStillCount covers FR-005's cross-day
// scenario: the parent's reply count spans all days, so the replies posted
// one and three UTC days after the parent both count — while the days the
// replies were posted on list nothing for them, because a reply never
// appears in any day's top-level list.
func TestGetDayContext_CrossDayRepliesStillCount(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvA)

	items := mustGetDayContext(t, v, f.ConvA, f.DayContextDay, DayContextOptions{})
	if len(items) != 3 {
		t.Fatalf("day context on %s returned %d items, want 3", f.DayContextDay, len(items))
	}
	parent := items[2]
	if parent.TS != f.ThreadParentTS || parent.ReplyCount != 2 {
		t.Errorf("parent %s reply count = %d, want %s with 2: the next-day reply %s and the days-later reply %s must both count",
			parent.TS, parent.ReplyCount, f.ThreadParentTS, f.ThreadReplyNextDayTS, f.ThreadReplyDaysLaterTS)
	}

	// The replies' own posting days list nothing for them: a reply is
	// never a top-level message, on any day.
	for _, day := range []string{"2026-04-07", "2026-04-09"} {
		if items := mustGetDayContext(t, v, f.ConvA, day, DayContextOptions{}); len(items) != 0 {
			t.Errorf("day context on %s returned ts %v, want none: thread replies never appear in the list", day, dayContextTSs(items))
		}
	}
}

// TestGetDayContext_DayBoundariesFollowUTC covers FR-005's boundary
// scenario: ConvB's pair straddling midnight — 23:59:59Z on 2026-04-06 and
// 00:00:01Z on 2026-04-07 — lands in different days, each message appearing
// only in its own day's context.
func TestGetDayContext_DayBoundariesFollowUTC(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvB)

	late := mustGetDayContext(t, v, f.ConvB, f.BoundaryLateDay, DayContextOptions{})
	if got := dayContextTSs(late); !slices.Equal(got, []string{f.BoundaryLateTS}) {
		t.Errorf("day context on %s returned ts %v, want exactly the 23:59:59Z message %s", f.BoundaryLateDay, got, f.BoundaryLateTS)
	}
	early := mustGetDayContext(t, v, f.ConvB, f.BoundaryEarlyDay, DayContextOptions{})
	if got := dayContextTSs(early); !slices.Equal(got, []string{f.BoundaryEarlyTS}) {
		t.Errorf("day context on %s returned ts %v, want exactly the 00:00:01Z message %s", f.BoundaryEarlyDay, got, f.BoundaryEarlyTS)
	}
}

// TestGetDayContext_DeletedMessagesAreExcluded covers FR-008's day-context
// scenarios: the tombstoned top-level message never appears in its day's
// list, and the tombstoned reply never counts toward its parent's reply
// count — the parent on DayContextDay counts 2, not 3.
func TestGetDayContext_DeletedMessagesAreExcluded(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvA)

	// Day one of ConvA holds five top-level messages, one tombstoned: the
	// list returns the four live ones only, all reply-less.
	dayOne := mustGetDayContext(t, v, f.ConvA, "2026-04-05", DayContextOptions{})
	want := []string{f.PlainTS, f.EditedTS, fixtureSlackishTS, fixtureCaseTS}
	if got := dayContextTSs(dayOne); !slices.Equal(got, want) {
		t.Errorf("day context on 2026-04-05 returned ts %v, want %v: the tombstoned message %s must not appear", got, want, f.TombstoneTS)
	}
	for _, item := range dayOne {
		if item.ReplyCount != 0 {
			t.Errorf("item %s reply count = %d, want 0", item.TS, item.ReplyCount)
		}
	}

	// The thread's deleted reply — live text "papa reply: see you
	// tuesday" — is uncounted: the parent's count stays at its two live
	// cross-day replies.
	items := mustGetDayContext(t, v, f.ConvA, f.DayContextDay, DayContextOptions{})
	if len(items) != 3 || items[2].TS != f.ThreadParentTS {
		t.Fatalf("day context on %s = %v, want the trio ending at the parent", f.DayContextDay, dayContextTSs(items))
	}
	if got := items[2].ReplyCount; got != 2 {
		t.Errorf("parent reply count = %d, want 2: the deleted reply %s must be uncounted", got, f.ThreadDeletedReplyTS)
	}
}

// TestGetDayContext_PagesAreDisjoint covers FR-005's paging scenario — the
// same contract as search (FR-001): limit and offset page the day's ts
// ordering in disjoint pages that together cover the day, a zero limit
// resolves to the default page size, a negative offset to zero, and an
// offset beyond the cap returns no rows without error.
func TestGetDayContext_PagesAreDisjoint(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvA, f.ConvC)

	// The trio day pages in identity-preserving pages: two and one, then
	// nothing past the day's end.
	trioPage := func(limit, offset int) []string {
		return dayContextTSs(mustGetDayContext(t, v, f.ConvA, f.DayContextDay, DayContextOptions{Limit: limit, Offset: offset}))
	}
	if got := trioPage(2, 0); !slices.Equal(got, []string{f.DayFirstTS, f.DaySecondTS}) {
		t.Errorf("page (2, 0) = %v, want the day's first two messages", got)
	}
	if got := trioPage(2, 2); !slices.Equal(got, []string{f.ThreadParentTS}) {
		t.Errorf("page (2, 2) = %v, want the parent alone", got)
	}
	if got := trioPage(2, 3); len(got) != 0 {
		t.Errorf("page (2, 3) = %v, want no rows past the day's end", got)
	}
	if got := trioPage(2, -7); !slices.Equal(got, []string{f.DayFirstTS, f.DaySecondTS}) {
		t.Errorf("page (2, -7) = %v, want the offset-0 page: a negative offset resolves to zero", got)
	}

	// The generated bulk day pages exactly as search does: 120 top-level
	// messages in disjoint 50/50/20 pages, ts-ascending across pages.
	f.GenerateTermMessages(t, f.ConvC, "pager", 120)
	const bulkDay = "2026-03-31" // fixtureGenerateBaseTS's UTC day
	bulkPage := func(limit, offset int) []string {
		return dayContextTSs(mustGetDayContext(t, v, f.ConvC, bulkDay, DayContextOptions{Limit: limit, Offset: offset}))
	}
	first := bulkPage(0, 0) // zero limit resolves to the default of 50
	second := bulkPage(50, 50)
	last := bulkPage(50, 100)
	if len(first) != 50 || len(second) != 50 || len(last) != 20 {
		t.Fatalf("bulk page sizes = %d/%d/%d, want 50/50/20", len(first), len(second), len(last))
	}
	seen := make(map[string]bool, 120)
	var all []string
	for i, part := range [][]string{first, second, last} {
		for _, ts := range part {
			if seen[ts] {
				t.Errorf("ts %s appears on page %d and an earlier page: pages must be disjoint", ts, i+1)
			}
			seen[ts] = true
		}
		all = append(all, part...)
	}
	if len(seen) != 120 {
		t.Errorf("pages cover %d unique messages, want 120", len(seen))
	}
	if !slices.IsSorted(all) {
		t.Error("paged day context is not ts-ascending across pages, want ascending order (FR-010)")
	}
	if got := bulkPage(50, 10001); len(got) != 0 {
		t.Errorf("offset 10001 returned %d results, want 0", len(got))
	}

	// The generated messages carry no replies: their items count 0.
	for _, item := range mustGetDayContext(t, v, f.ConvC, bulkDay, DayContextOptions{Limit: 10}) {
		if item.ReplyCount != 0 {
			t.Errorf("generated item %s reply count = %d, want 0", item.TS, item.ReplyCount)
		}
	}
}

// TestGetDayContext_LimitClampsAt200 covers FR-005's clamp scenario — the
// same maximum as search: a limit above the maximum serves at most the
// maximum page of 200.
func TestGetDayContext_LimitClampsAt200(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "clampzone", 300)
	v := mustDayContextView(t, f, f.ConvC)

	items := mustGetDayContext(t, v, f.ConvC, "2026-03-31", DayContextOptions{Limit: 10000})
	if len(items) != 200 {
		t.Errorf("limit 10000 returned %d results, want the clamped 200", len(items))
	}
}

// TestGetDayContext_EmptyAllowlistReturnsZeroResults covers the
// empty-allowlist half of store-access FR-002 through day context: a view
// authorized to read nothing succeeds with zero rows for every day, never
// an error.
func TestGetDayContext_EmptyAllowlistReturnsZeroResults(t *testing.T) {
	f := SeedFixture(t)
	for _, allowlist := range [][]string{nil, {}} {
		v := mustDayContextView(t, f, allowlist...)
		items := mustGetDayContext(t, v, f.ConvA, f.DayContextDay, DayContextOptions{})
		if len(items) != 0 {
			t.Errorf("allowlist %v returned %d results, want 0", allowlist, len(items))
		}
	}
}

// TestGetDayContext_NonAllowlistedMatchesNonexistent covers the
// indistinguishability store-access FR-002 requires through day context:
// reading a conversation outside the view's allowlist returns exactly what
// reading a conversation that does not exist returns — the same zero-row,
// nil-error result, never an error naming the conversation — and a narrower
// view never disturbs a scoped-in view's result.
func TestGetDayContext_NonAllowlistedMatchesNonexistent(t *testing.T) {
	f := SeedFixture(t)
	viewA := mustDayContextView(t, f, f.ConvA)
	viewB := mustDayContextView(t, f, f.ConvB)

	// The seeded trio lives in ConvA; a view scoped to ConvB cannot read
	// it, and the result must not reveal whether ConvA exists.
	scopedOut, scopedOutErr := viewB.GetDayContext(f.ConvA, f.DayContextDay, DayContextOptions{})

	// A conversation that does not exist, read through a view whose
	// allowlist scopes it in — so nonexistence alone causes zero rows.
	viewNope := mustDayContextView(t, f, "C06NOPE")
	nonexistent, nonexistentErr := viewNope.GetDayContext("C06NOPE", f.DayContextDay, DayContextOptions{})

	if scopedOutErr != nil || nonexistentErr != nil {
		t.Fatalf("non-allowlisted error %v, nonexistent error %v, want both nil", scopedOutErr, nonexistentErr)
	}
	if len(scopedOut) != 0 || len(nonexistent) != 0 {
		t.Errorf("non-allowlisted items %v, nonexistent items %v, want both empty and indistinguishable", dayContextTSs(scopedOut), dayContextTSs(nonexistent))
	}

	// Isolation: the narrow view's refusal leaves the scoped-in view's
	// result unchanged.
	items := mustGetDayContext(t, viewA, f.ConvA, f.DayContextDay, DayContextOptions{})
	if got := dayContextTSs(items); !slices.Equal(got, []string{f.DayFirstTS, f.DaySecondTS, f.ThreadParentTS}) {
		t.Errorf("scoped-in view returned ts %v after the scoped-out read, want the trio unchanged", got)
	}
}

// TestGetDayContext_MalformedArgumentsAreRejected covers the day-context
// half of store-access FR-004: a conversation ID that misses the
// rawrecord-safe charset — including the empty string, since
// GetDayContext's conversation is a required argument, not an optional
// filter — or a day that is not a UTC calendar day in DateOnly form fails
// as a validation error before any SQL runs.
func TestGetDayContext_MalformedArgumentsAreRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustDayContextView(t, f, f.ConvA)

	for _, tc := range []struct {
		name    string
		conv    string
		day     string
		wantSub string
	}{
		{"conversation traversal", "../raw", f.DayContextDay, "conversation"},
		{"conversation injection", `C06'; DROP TABLE messages; --`, f.DayContextDay, "conversation"},
		{"conversation empty", "", f.DayContextDay, "conversation"},
		{"day not a date", f.ConvA, "yesterday", "day"},
		{"day month out of range", f.ConvA, "2026-13-01", "day"},
		{"day carries a time", f.ConvA, "2026-04-06T12:00:00Z", "day"},
		{"day empty", f.ConvA, "", "day"},
	} {
		items, err := v.GetDayContext(tc.conv, tc.day, DayContextOptions{})
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: error %v, want a validation error naming %q", tc.name, err, tc.wantSub)
		}
		if items != nil {
			t.Errorf("%s: get day context (%q, %q) returned items alongside the error", tc.name, tc.conv, tc.day)
		}
	}
}
