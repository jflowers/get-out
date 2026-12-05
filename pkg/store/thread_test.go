package store

import (
	"slices"
	"strings"
	"testing"
)

// mustThreadView constructs a view over the seeded fixture store, failing
// the test on a construction error — a malformed allowlist here is a bug in
// the test, never fixture state.
func mustThreadView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// threadReplyTSs collects a thread's reply timestamps in reply order.
func threadReplyTSs(thread *Thread) []string {
	if thread == nil {
		return nil
	}
	ts := make([]string, len(thread.Replies))
	for i, reply := range thread.Replies {
		ts[i] = reply.TS
	}
	return ts
}

// mustGetThread runs one thread retrieval, failing the test on any error,
// so every found-thread scenario doubles as a no-error assertion (TC-009).
func mustGetThread(t *testing.T, v *View, conversationID, threadTS string) *Thread {
	t.Helper()
	thread, err := v.GetThread(conversationID, threadTS)
	if err != nil {
		t.Fatalf("get thread %s at %s: %v", conversationID, threadTS, err)
	}
	if thread == nil {
		t.Fatalf("get thread %s at %s returned not found, want the seeded thread", conversationID, threadTS)
	}
	return thread
}

// TestGetThread_ReturnsParentAndCrossDayRepliesInOrder covers store-queries
// FR-004's order scenario: the parent plus its replies return ordered by ts
// ascending, and the replies — posted on the UTC days after the parent
// (2026-04-07 and 2026-04-09 against the parent's 2026-04-06) — belong to
// the thread regardless of which UTC day they were filed under.
func TestGetThread_ReturnsParentAndCrossDayRepliesInOrder(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	thread := mustGetThread(t, v, f.ConvA, f.ThreadParentTS)

	if thread.Parent.TS != f.ThreadParentTS {
		t.Errorf("parent ts %s, want %s", thread.Parent.TS, f.ThreadParentTS)
	}
	if thread.Parent.ConversationID != f.ConvA {
		t.Errorf("parent conversation %s, want %s", thread.Parent.ConversationID, f.ConvA)
	}
	if thread.Parent.ThreadTS != nil {
		t.Errorf("parent thread_ts %s, want nil: a parent is a top-level message", *thread.Parent.ThreadTS)
	}
	if thread.Parent.UserID == nil || *thread.Parent.UserID != f.UserAlice {
		t.Errorf("parent user %v, want %s", thread.Parent.UserID, f.UserAlice)
	}

	want := []string{f.ThreadReplyNextDayTS, f.ThreadReplyDaysLaterTS}
	if got := threadReplyTSs(thread); !slices.Equal(got, want) {
		t.Errorf("replies = %v, want %v in ts order", got, want)
	}
	for i, reply := range thread.Replies {
		if reply.ConversationID != f.ConvA {
			t.Errorf("reply %d conversation %s, want %s", i, reply.ConversationID, f.ConvA)
		}
		if reply.ThreadTS == nil || *reply.ThreadTS != f.ThreadParentTS {
			t.Errorf("reply %d thread_ts %v, want the parent %s", i, reply.ThreadTS, f.ThreadParentTS)
		}
	}
	if text := thread.Replies[0].Text; text == nil || *text != "quebec reply from the next day" {
		t.Errorf("first reply text %v, want the seeded next-day reply", text)
	}
	if text := thread.Replies[1].Text; text == nil || *text != "romeo reply from days later" {
		t.Errorf("second reply text %v, want the seeded days-later reply", text)
	}
}

// TestGetThread_MissingParentIsNotFound covers FR-004's not-found scenario
// and its edges: a ts with no message, a tombstoned parent (FR-008: deleted
// messages never appear in threads), and a reply's ts — which names no
// parent, since only top-level messages are parents — each return the
// not-found pair, a nil Thread with a nil error.
func TestGetThread_MissingParentIsNotFound(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	cases := []struct {
		name     string
		threadTS string
	}{
		{"a ts with no message", "1775999999.999999"},
		{"a tombstoned parent", f.TombstoneTS},
		{"a reply's ts", f.ThreadReplyNextDayTS},
	}
	for _, tc := range cases {
		thread, err := v.GetThread(f.ConvA, tc.threadTS)
		if err != nil {
			t.Errorf("%s: get thread at %s errored %v, want the nil error of not found", tc.name, tc.threadTS, err)
		}
		if thread != nil {
			t.Errorf("%s: get thread at %s returned %+v, want the nil thread of not found", tc.name, tc.threadTS, thread)
		}
	}
}

// TestGetThread_NonAllowlistedMatchesNonexistent covers the
// indistinguishability store-access FR-002 requires through thread
// retrieval: reading a conversation outside the view's allowlist returns
// exactly what reading a conversation that does not exist returns — the
// same nil-Thread, nil-error pair, never an error naming the conversation —
// and a narrower view never disturbs a scoped-in view's result.
func TestGetThread_NonAllowlistedMatchesNonexistent(t *testing.T) {
	f := SeedFixture(t)
	viewA := mustThreadView(t, f, f.ConvA)
	viewB := mustThreadView(t, f, f.ConvB)

	// The seeded thread lives in ConvA; a view scoped to ConvB cannot read
	// it, and the result must not reveal whether ConvA exists.
	scopedOut, scopedOutErr := viewB.GetThread(f.ConvA, f.ThreadParentTS)

	// A conversation that does not exist, read through a view whose
	// allowlist scopes it in — so nonexistence alone causes not-found.
	viewNope := mustThreadView(t, f, "C06NOPE")
	nonexistent, nonexistentErr := viewNope.GetThread("C06NOPE", f.ThreadParentTS)

	if scopedOutErr != nil || nonexistentErr != nil {
		t.Fatalf("non-allowlisted error %v, nonexistent error %v, want both nil", scopedOutErr, nonexistentErr)
	}
	if scopedOut != nil || nonexistent != nil {
		t.Errorf("non-allowlisted thread %+v, nonexistent thread %+v, want both nil and indistinguishable", scopedOut, nonexistent)
	}

	// Isolation: the narrow view's refusal leaves the scoped-in view's
	// result unchanged.
	thread := mustGetThread(t, viewA, f.ConvA, f.ThreadParentTS)
	if thread.Parent.TS != f.ThreadParentTS {
		t.Errorf("scoped-in view returned parent ts %s after the scoped-out read, want the thread unchanged", thread.Parent.TS)
	}
}

// TestGetThread_DeletedReplyIsExcluded covers FR-008's thread scenario: the
// thread's tombstoned reply — live text "papa reply: see you tuesday" —
// never appears among the replies.
func TestGetThread_DeletedReplyIsExcluded(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	thread := mustGetThread(t, v, f.ConvA, f.ThreadParentTS)
	if len(thread.Replies) != 2 {
		t.Fatalf("thread replies = %d (%v), want 2: the deleted reply must be excluded", len(thread.Replies), threadReplyTSs(thread))
	}
	for _, reply := range thread.Replies {
		if reply.TS == f.ThreadDeletedReplyTS {
			t.Errorf("reply %s appears in the thread, want it excluded: deleted replies never appear (FR-008)", f.ThreadDeletedReplyTS)
		}
	}
}

// TestGetThread_EmptyAllowlistReturnsNothing covers the empty-allowlist half
// of store-access FR-002 through thread retrieval: a view authorized to read
// nothing returns the not-found pair for every thread, never an error.
func TestGetThread_EmptyAllowlistReturnsNothing(t *testing.T) {
	f := SeedFixture(t)
	for _, allowlist := range [][]string{nil, {}} {
		v := mustThreadView(t, f, allowlist...)
		thread, err := v.GetThread(f.ConvA, f.ThreadParentTS)
		if err != nil {
			t.Errorf("allowlist %v: get thread errored %v, want the nil error of not found", allowlist, err)
		}
		if thread != nil {
			t.Errorf("allowlist %v: get thread returned %+v, want the nil thread of not found", allowlist, thread)
		}
	}
}

// TestGetThread_RedactionStateIsSurfaced covers FR-009 through thread
// retrieval: the redacted parent reports the flag, its triggering
// categories, and the placeholder text, while the unredacted replies report
// no redaction state.
func TestGetThread_RedactionStateIsSurfaced(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	thread := mustGetThread(t, v, f.ConvA, f.ThreadParentTS)
	if !thread.Parent.Redacted {
		t.Error("parent redacted = false, want true")
	}
	if !slices.Equal(thread.Parent.RedactionCategories, f.RedactionCategories) {
		t.Errorf("parent redaction categories %v, want %v", thread.Parent.RedactionCategories, f.RedactionCategories)
	}
	if text := thread.Parent.Text; text == nil || *text != "[redacted]" {
		t.Errorf("parent text %v, want the redaction placeholder %q", text, "[redacted]")
	}
	for _, reply := range thread.Replies {
		if reply.Redacted || len(reply.RedactionCategories) != 0 {
			t.Errorf("reply %s reports redaction state, want none", reply.TS)
		}
	}
}

// TestGetThread_ReplyLessParentReturnsEmptyThread pins the zero-reply shape:
// a top-level message with no replies is its own thread — the parent with an
// empty reply list, not not-found.
func TestGetThread_ReplyLessParentReturnsEmptyThread(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	thread := mustGetThread(t, v, f.ConvA, f.DayFirstTS)
	if thread.Parent.TS != f.DayFirstTS {
		t.Errorf("parent ts %s, want %s", thread.Parent.TS, f.DayFirstTS)
	}
	if len(thread.Replies) != 0 {
		t.Errorf("replies = %v, want none: the day-first message has no replies", threadReplyTSs(thread))
	}
}

// TestGetThread_MalformedArgumentsAreRejected covers the thread half of
// store-access FR-004: a conversation ID that misses the rawrecord-safe
// charset — including the empty string, since GetThread's conversation is a
// required argument, not an optional filter — or a thread_ts that misses the
// canonical ts shape fails as a validation error before any SQL runs.
func TestGetThread_MalformedArgumentsAreRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustThreadView(t, f, f.ConvA)

	for _, tc := range []struct {
		name    string
		conv    string
		ts      string
		wantSub string
	}{
		{"conversation traversal", "../raw", f.ThreadParentTS, "conversation"},
		{"conversation injection", `C06'; DROP TABLE messages; --`, f.ThreadParentTS, "conversation"},
		{"conversation empty", "", f.ThreadParentTS, "conversation"},
		{"thread_ts missing fraction", f.ConvA, "1775383200", "thread_ts"},
		{"thread_ts empty", f.ConvA, "", "thread_ts"},
		{"thread_ts not a timestamp", f.ConvA, "soon", "thread_ts"},
	} {
		thread, err := v.GetThread(tc.conv, tc.ts)
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: error %v, want a validation error naming %q", tc.name, err, tc.wantSub)
		}
		if thread != nil {
			t.Errorf("%s: get thread (%q, %q) returned a thread alongside the error", tc.name, tc.conv, tc.ts)
		}
	}
}
