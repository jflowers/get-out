package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// mustSearchView constructs a view over the seeded fixture store, failing
// the test on a construction error — a malformed allowlist here is a bug in
// the test, never fixture state.
func mustSearchView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// mustSearch runs one search, failing the test on any error, so every
// scenario doubles as a no-error assertion (TC-009).
func mustSearch(t *testing.T, v *View, query string, opts SearchOptions) []Message {
	t.Helper()
	results, err := v.Search(query, opts)
	if err != nil {
		t.Fatalf("search %q with %+v: %v", query, opts, err)
	}
	return results
}

// searchResultTSs collects a result page's timestamps in result order.
func searchResultTSs(results []Message) []string {
	ts := make([]string, len(results))
	for i, message := range results {
		ts[i] = message.TS
	}
	return ts
}

// TestSearch_PlainTermWithConversationFilter covers store-queries FR-001's
// conversation-filter scenario: only the filtered conversation's matching
// messages return. The two matches tie on bm25 (equal term frequency and
// document length), so the ts tie-break orders the later message first —
// pinning the deterministic order FR-010 requires — and both results report
// no redaction state, FR-009's unredacted scenario.
func TestSearch_PlainTermWithConversationFilter(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA, f.ConvB)

	results := mustSearch(t, v, f.TermPlain, SearchOptions{ConversationID: f.ConvA})
	want := []string{f.PlainFollowUpTS, f.PlainTS}
	if got := searchResultTSs(results); !slices.Equal(got, want) {
		t.Errorf("search %q filtered to %s returned ts %v, want %v", f.TermPlain, f.ConvA, got, want)
	}
	for _, message := range results {
		if message.ConversationID != f.ConvA {
			t.Errorf("result ts %s conversation %s, want %s", message.TS, message.ConversationID, f.ConvA)
		}
		if message.Redacted {
			t.Errorf("result ts %s redacted, want false", message.TS)
		}
		if len(message.RedactionCategories) != 0 {
			t.Errorf("result ts %s redaction categories %v, want none", message.TS, message.RedactionCategories)
		}
	}
}

// TestSearch_AuthorAndTimeFiltersCompose covers FR-001's author-and-time
// scenario: the user filter and the inclusive since bound compose with the
// term match on the same query.
func TestSearch_AuthorAndTimeFiltersCompose(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA, f.ConvB)

	// The author filter alone: Bob's only alpha message is ConvB's.
	got := searchResultTSs(mustSearch(t, v, f.TermPlain, SearchOptions{UserID: f.UserBob}))
	if want := []string{f.PlainConvBTS}; !slices.Equal(got, want) {
		t.Errorf("author filter %s returned ts %v, want %v", f.UserBob, got, want)
	}

	// Author and since compose: Alice's alpha messages are the day-one
	// original and the day-four follow-up, so the bound at the follow-up's
	// ts keeps only the follow-up.
	opts := SearchOptions{UserID: f.UserAlice, Since: f.PlainFollowUpTS}
	got = searchResultTSs(mustSearch(t, v, f.TermPlain, opts))
	if want := []string{f.PlainFollowUpTS}; !slices.Equal(got, want) {
		t.Errorf("author %s since %s returned ts %v, want %v", f.UserAlice, f.PlainFollowUpTS, got, want)
	}

	// Since is inclusive at an exact ts: Alice's day-one message at the
	// bound survives it.
	opts.Since = f.PlainTS
	got = searchResultTSs(mustSearch(t, v, f.TermPlain, opts))
	if want := []string{f.PlainFollowUpTS, f.PlainTS}; !slices.Equal(got, want) {
		t.Errorf("author %s since %s returned ts %v, want %v", f.UserAlice, f.PlainTS, got, want)
	}
}

// TestSearch_UntilIsExclusive covers FR-001's exclusivity scenario: a
// message whose ts equals the until bound is excluded, while one a
// microsecond earlier is not.
func TestSearch_UntilIsExclusive(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	got := searchResultTSs(mustSearch(t, v, f.TermPlain, SearchOptions{Until: f.PlainFollowUpTS}))
	if want := []string{f.PlainTS}; !slices.Equal(got, want) {
		t.Errorf("until %s returned ts %v, want %v: the bound's own message must be excluded", f.PlainFollowUpTS, got, want)
	}

	// The follow-up is one microsecond earlier than this bound, so it
	// survives: exclusivity cuts only at the bound itself.
	const microsecondAfterFollowUp = "1775638800.001101"
	got = searchResultTSs(mustSearch(t, v, f.TermPlain, SearchOptions{Until: microsecondAfterFollowUp}))
	if want := []string{f.PlainFollowUpTS, f.PlainTS}; !slices.Equal(got, want) {
		t.Errorf("until %s returned ts %v, want %v", microsecondAfterFollowUp, got, want)
	}
}

// TestSearch_PagesAreDisjoint covers FR-001's paging scenario: limit and
// offset page one deterministic ordering in disjoint pages that together
// cover every match; a zero limit resolves to the default page size, a
// negative offset to zero, and an offset beyond the cap returns no rows
// without error.
func TestSearch_PagesAreDisjoint(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "pager", 120)
	v := mustSearchView(t, f, f.ConvC)

	page := func(limit, offset int) []string {
		return searchResultTSs(mustSearch(t, v, "pager", SearchOptions{Limit: limit, Offset: offset}))
	}

	first := page(0, 0) // zero limit resolves to the default of 50
	second := page(50, 50)
	last := page(50, 100)
	if len(first) != 50 || len(second) != 50 || len(last) != 20 {
		t.Fatalf("page sizes = %d/%d/%d, want 50/50/20", len(first), len(second), len(last))
	}

	seen := make(map[string]bool, 120)
	for i, page := range [][]string{first, second, last} {
		for _, ts := range page {
			if seen[ts] {
				t.Errorf("ts %s appears on page %d and an earlier page: pages must be disjoint", ts, i+1)
			}
			seen[ts] = true
		}
	}
	if len(seen) != 120 {
		t.Errorf("pages cover %d unique messages, want 120", len(seen))
	}

	if got := page(50, -7); !slices.Equal(got, first) {
		t.Errorf("offset -7 returned ts %v, want the offset-0 page %v", got, first)
	}
	if got := page(50, 10001); len(got) != 0 {
		t.Errorf("offset 10001 returned %d results, want 0", len(got))
	}
}

// TestSearch_LimitClampsAt200 covers FR-001's clamp scenario: a limit above
// the maximum serves at most the maximum page of 200.
func TestSearch_LimitClampsAt200(t *testing.T) {
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, "clampzone", 300)
	v := mustSearchView(t, f, f.ConvC)

	results := mustSearch(t, v, "clampzone", SearchOptions{Limit: 10000})
	if len(results) != 200 {
		t.Errorf("limit 10000 returned %d results, want the clamped 200", len(results))
	}
}

// TestSearch_OperatorsAndQuotesAreInertText covers FR-002: the literal
// string NEAR(a b) OR * — FTS5 operators and a wildcard — searches as
// plain text and matches its message, unbalanced double quotes in the
// query succeed as literal text rather than raising syntax errors, and a
// pure-punctuation query — every term tokenless — matches nothing without
// ever raising a syntax error.
func TestSearch_OperatorsAndQuotesAreInertText(t *testing.T) {
	f := SeedFixture(t)
	const (
		operatorTS = "1775050000.000001"
		quotedTS   = "1775050000.000002"
	)
	seed := []rawrecord.MessageRecord{
		validMessage(f.ConvA, operatorTS, `retry policy NEAR(a b) OR * applies`, "2026-04-01T00:00:00Z"),
		validMessage(f.ConvA, quotedTS, `mike says "hello there" loudly`, "2026-04-01T00:00:01Z"),
	}
	if err := f.Store.PutMessages(seed); err != nil {
		t.Fatalf("seed operator and quote messages: %v", err)
	}
	v := mustSearchView(t, f, f.ConvA)

	results := mustSearch(t, v, `NEAR(a b) OR *`, SearchOptions{})
	if len(results) != 1 || results[0].TS != operatorTS {
		t.Errorf("search %q returned %v, want exactly ts %s", `NEAR(a b) OR *`, searchResultTSs(results), operatorTS)
	}

	// The unbalanced quote doubles away inside the rendered phrase, so the
	// surrounding tokens still match as text.
	results = mustSearch(t, v, `says "hello`, SearchOptions{})
	if len(results) != 1 || results[0].TS != quotedTS {
		t.Errorf("search %q returned %v, want exactly ts %s", `says "hello`, searchResultTSs(results), quotedTS)
	}

	// A pure-punctuation query contributes no tokens to the rendered
	// phrase, so it matches nothing — never a syntax error (mustSearch
	// fails the test on any error).
	results = mustSearch(t, v, `*`, SearchOptions{})
	if len(results) != 0 {
		t.Errorf("search %q returned %v, want no results: a query whose terms are all tokenless matches nothing", `*`, searchResultTSs(results))
	}
}

// TestSearch_EmptyQueryIsRejected covers FR-002's empty-query scenario: an
// empty or whitespace-only query is a validation error that matches
// nothing.
func TestSearch_EmptyQueryIsRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	for _, query := range []string{"", "   ", "\t\n "} {
		results, err := v.Search(query, SearchOptions{})
		if err == nil {
			t.Errorf("search %q succeeded, want a validation error", query)
		}
		if results != nil {
			t.Errorf("search %q returned %d results alongside the error, want none", query, len(results))
		}
		if err != nil && !strings.Contains(err.Error(), "query") {
			t.Errorf("search %q error %q does not name the query", query, err)
		}
	}
}

// TestSearch_SlackTextIsFindable covers FR-003: a mention matches by user
// ID, a labeled link matches by label and by URL token, a code-block
// identifier matches, and matching is case-insensitive.
func TestSearch_SlackTextIsFindable(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	cases := []struct {
		name   string
		query  string
		wantTS string
	}{
		{"mention by user ID", f.UserAlice, fixtureSlackishTS},
		{"link by label", f.TermLinkLabel, fixtureSlackishTS},
		{"link by URL token", f.TermLinkURL, fixtureSlackishTS},
		{"code block identifier", f.TermCode, fixtureSlackishTS},
		{"case-insensitive lowercase", f.TermCase, fixtureCaseTS},
		{"case-insensitive uppercase", strings.ToUpper(f.TermCase), fixtureCaseTS},
		{"case-insensitive mixed case", "WhIsKeY", fixtureCaseTS},
	}
	for _, tc := range cases {
		results := mustSearch(t, v, tc.query, SearchOptions{})
		if len(results) != 1 || results[0].TS != tc.wantTS {
			t.Errorf("%s: search %q returned %v, want exactly ts %s", tc.name, tc.query, searchResultTSs(results), tc.wantTS)
		}
	}
}

// TestSearch_TombstonedMessagesAreExcluded covers FR-008 through search: a
// tombstoned message's live text and a deleted reply's live text never
// match.
func TestSearch_TombstonedMessagesAreExcluded(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	// "papa" is the deleted thread reply's live text before its tombstone.
	for _, query := range []string{f.TermTombstoned, "papa"} {
		if results := mustSearch(t, v, query, SearchOptions{}); len(results) != 0 {
			t.Errorf("search %q returned %v, want no results: deleted messages must be excluded", query, searchResultTSs(results))
		}
	}
}

// TestSearch_NonAllowlistedConversationsNeverLeak covers the fail-closed
// scoping of store-access FR-002 through search: results never include a
// conversation outside the view's allowlist.
func TestSearch_NonAllowlistedConversationsNeverLeak(t *testing.T) {
	f := SeedFixture(t)

	viewA := mustSearchView(t, f, f.ConvA)
	got := searchResultTSs(mustSearch(t, viewA, f.TermPlain, SearchOptions{}))
	if want := []string{f.PlainFollowUpTS, f.PlainTS}; !slices.Equal(got, want) {
		t.Errorf("allowlist [%s] returned ts %v, want %v: ConvB's alpha message must not leak", f.ConvA, got, want)
	}

	viewB := mustSearchView(t, f, f.ConvB)
	got = searchResultTSs(mustSearch(t, viewB, f.TermPlain, SearchOptions{}))
	if want := []string{f.PlainConvBTS}; !slices.Equal(got, want) {
		t.Errorf("allowlist [%s] returned ts %v, want %v", f.ConvB, got, want)
	}
}

// TestSearch_EmptyAllowlistReturnsZeroResults covers the empty-allowlist
// half of store-access FR-002: a view authorized to read nothing succeeds
// with zero rows, never an error.
func TestSearch_EmptyAllowlistReturnsZeroResults(t *testing.T) {
	f := SeedFixture(t)
	for _, allowlist := range [][]string{nil, {}} {
		v := mustSearchView(t, f, allowlist...)
		if results := mustSearch(t, v, f.TermPlain, SearchOptions{}); len(results) != 0 {
			t.Errorf("allowlist %v returned %d results, want 0", allowlist, len(results))
		}
	}
}

// TestSearch_TwoViewsScopeIndependently covers the isolation half of
// store-access FR-002: two views over one store keep their own scopes and
// never interfere.
func TestSearch_TwoViewsScopeIndependently(t *testing.T) {
	f := SeedFixture(t)
	viewA := mustSearchView(t, f, f.ConvA)
	viewAB := mustSearchView(t, f, f.ConvA, f.ConvB)

	aBefore := mustSearch(t, viewA, f.TermPlain, SearchOptions{})
	ab := mustSearch(t, viewAB, f.TermPlain, SearchOptions{})
	aAfter := mustSearch(t, viewA, f.TermPlain, SearchOptions{})

	if len(aBefore) != 2 || len(ab) != 3 || len(aAfter) != 2 {
		t.Fatalf("result counts narrow/wide/narrow = %d/%d/%d, want 2/3/2", len(aBefore), len(ab), len(aAfter))
	}
	for _, message := range ab {
		if message.ConversationID != f.ConvA && message.ConversationID != f.ConvB {
			t.Errorf("view [%s %s] returned conversation %s", f.ConvA, f.ConvB, message.ConversationID)
		}
	}
	if !slices.Equal(searchResultTSs(aBefore), searchResultTSs(aAfter)) {
		t.Errorf("narrow view's results changed after the wide view queried: %v then %v", searchResultTSs(aBefore), searchResultTSs(aAfter))
	}
}

// TestSearch_RedactionStateIsSurfaced covers FR-009: a redacted result
// reports the flag, the triggering categories, and the placeholder text,
// while unredacted results report no redaction state.
func TestSearch_RedactionStateIsSurfaced(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	results := mustSearch(t, v, f.TermRedacted, SearchOptions{})
	if len(results) != 1 {
		t.Fatalf("search %q returned %d results, want exactly the redacted thread parent", f.TermRedacted, len(results))
	}
	redacted := results[0]
	if redacted.TS != f.ThreadParentTS {
		t.Errorf("redacted result ts %s, want %s", redacted.TS, f.ThreadParentTS)
	}
	if !redacted.Redacted {
		t.Error("redacted result reports redacted false, want true")
	}
	if !slices.Equal(redacted.RedactionCategories, f.RedactionCategories) {
		t.Errorf("redacted result categories %v, want %v", redacted.RedactionCategories, f.RedactionCategories)
	}
	if redacted.Text == nil || *redacted.Text != "[redacted]" {
		t.Errorf("redacted result text %v, want the placeholder %q", redacted.Text, "[redacted]")
	}

	for _, message := range mustSearch(t, v, f.TermPlain, SearchOptions{}) {
		if message.Redacted || len(message.RedactionCategories) != 0 {
			t.Errorf("unredacted result ts %s reports redaction state, want none", message.TS)
		}
	}
}

// TestSearch_RevisionResolvedTextIsSearchable pins revision resolution
// through the read surface: the winning edit's term matches while the
// superseded revision's term does not, and the result carries the edit
// metadata the schema stores.
func TestSearch_RevisionResolvedTextIsSearchable(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	results := mustSearch(t, v, f.TermEdited, SearchOptions{})
	if len(results) != 1 {
		t.Fatalf("search %q returned %d results, want the winning revision", f.TermEdited, len(results))
	}
	winner := results[0]
	if winner.TS != f.EditedTS {
		t.Errorf("winning result ts %s, want %s", winner.TS, f.EditedTS)
	}
	if winner.Text == nil || *winner.Text != "final take: the echo approach" {
		t.Errorf("winning result text %v, want the winning revision's text", winner.Text)
	}
	if winner.Edited == nil || winner.Edited.User != f.UserAlice {
		t.Errorf("winning result edited %v, want edit metadata by %s", winner.Edited, f.UserAlice)
	}

	if results := mustSearch(t, v, f.TermSuperseded, SearchOptions{}); len(results) != 0 {
		t.Errorf("search %q returned %v, want no results: the superseded revision must not match", f.TermSuperseded, searchResultTSs(results))
	}
}

// TestSearch_MalformedFiltersAreRejected covers the search half of
// store-access FR-004: filter identifiers that miss the rawrecord-safe
// charset fail as validation errors before any SQL runs, and so do
// non-canonical time bounds — an RFC 3339 timestamp or a fractionless ts
// would compare lexicographically against canonical ts text and silently
// empty (Since) or unbound (Until) the result.
func TestSearch_MalformedFiltersAreRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	for _, tc := range []struct {
		kind string
		opts SearchOptions
	}{
		{"conversation", SearchOptions{ConversationID: "../raw"}},
		{"conversation", SearchOptions{ConversationID: `C06'; DROP TABLE messages; --`}},
		{"user", SearchOptions{UserID: "x' OR '1'='1"}},
		{"since", SearchOptions{Since: "2026-04-06T00:00:00Z"}},
		{"since", SearchOptions{Since: "1775383200"}},
		{"until", SearchOptions{Until: "2026-04-06T00:00:00Z"}},
		{"until", SearchOptions{Until: "not-a-ts"}},
	} {
		results, err := v.Search(f.TermPlain, tc.opts)
		if err == nil {
			t.Errorf("%s filter %+v succeeded, want a validation error", tc.kind, tc.opts)
		}
		if results != nil {
			t.Errorf("%s filter %+v returned results alongside the error", tc.kind, tc.opts)
		}
	}
}
