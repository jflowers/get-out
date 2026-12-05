package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The determinism dataset's generated bulk block (sqlite-fts5-schema-and-
// queries task 6.1). SeedFixture's records are fixed, so seeding a store and
// appending this block through the write API in the same order is the whole
// dataset: two stores seeded this way hold the same rows with the same
// rowids and the same FTS index state — the precondition #29's rebuild
// equality builds on (design decision 3).
const (
	// determinismTerm is the term the generated bulk block matches.
	determinismTerm = "determinism"

	// determinismTermCount is the number of generated messages, enough to
	// exercise multi-page search windows.
	determinismTermCount = 25
)

// determinismScenario is one read-only query of the determinism matrix: a
// named View operation whose full result — content and order — must be
// identical wherever it runs, whether on the first or the second of two
// identically seeded stores, or twice on the same store. run constructs its
// own view, so a scenario chooses its allowlist — full, scoped, or empty —
// the way real callers do. Anchor values captured when the scenario is
// built are SeedFixture's fixed constants, identical on every seed, so a
// scenario built against one fixture runs unchanged against another.
type determinismScenario struct {
	// name identifies the scenario in subtest output.
	name string

	// kind names the query kind — search, thread, day context, user, or
	// listing — so the runner can prove every kind exercised real content.
	kind string

	// run executes the query against f and returns its full result.
	run func(t *testing.T, f *Fixture) any
}

// seedDeterminismStore seeds one store with the determinism dataset:
// SeedFixture's shared query-surface records, then the generated bulk block,
// both through the write API in a fixed order. Seeding is deterministic, so
// two calls populate two stores that every query must see as identical.
func seedDeterminismStore(t *testing.T) *Fixture {
	t.Helper()
	f := SeedFixture(t)
	f.GenerateTermMessages(t, f.ConvC, determinismTerm, determinismTermCount)
	return f
}

// determinismView constructs a view over f's store restricted to allowlist,
// failing the test on a construction error — the same helper shape the
// phase-5 query test files use, named for this file so a thread or listing
// scenario reads as naturally as a search one.
func determinismView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// determinismSearchScenarios builds the search half of the matrix: every
// fixture term — plain, revision-resolved, superseded, tombstoned, redacted,
// link, code, case, a user-ID mention, a two-term implicit AND, and the
// generated bulk term — under every combination of the four optional filters
// (all 2^4 subsets), plus the paging windows over the bulk term, one
// filtered-and-paged query so filters and the paging contract compose, and
// one search through an empty allowlist (TC-006's table-driven rule).
func determinismSearchScenarios(f *Fixture) []determinismScenario {
	var scenarios []determinismScenario
	runSearch := func(name, query string, opts SearchOptions) {
		scenarios = append(scenarios, determinismScenario{
			name: name,
			kind: "search",
			run: func(t *testing.T, f *Fixture) any {
				results, err := determinismView(t, f, f.ConvA, f.ConvB, f.ConvC).Search(query, opts)
				if err != nil {
					t.Fatalf("search %q with %+v: %v", query, opts, err)
				}
				return results
			},
		})
	}

	terms := []string{
		f.TermPlain,                // three matches across two conversations
		f.TermEdited,               // the winning revision only
		f.TermSuperseded,           // zero matches: revision resolution lost
		f.TermTombstoned,           // zero matches: tombstoned text
		f.TermRedacted,             // the redacted parent's placeholder
		f.TermLinkLabel,            // the labeled link's label token
		f.TermLinkURL,              // the labeled link's URL token
		f.TermCode,                 // the fenced code block's identifier
		f.TermCase,                 // case-insensitive variants
		f.UserAlice,                // a mention by Slack user ID
		f.TermPlain + " checklist", // two terms: FTS5 implicit AND
		determinismTerm,            // the generated bulk term
	}
	filters := []struct {
		name string
		set  func(opts *SearchOptions)
	}{
		{"conversation", func(opts *SearchOptions) { opts.ConversationID = f.ConvA }},
		{"user", func(opts *SearchOptions) { opts.UserID = f.UserAlice }},
		{"since", func(opts *SearchOptions) { opts.Since = f.PlainTS }},
		{"until", func(opts *SearchOptions) { opts.Until = f.PlainFollowUpTS }},
	}
	for _, term := range terms {
		for mask := 0; mask < 1<<len(filters); mask++ {
			var opts SearchOptions
			var active []string
			for i, filter := range filters {
				if mask&(1<<i) != 0 {
					filter.set(&opts)
					active = append(active, filter.name)
				}
			}
			runSearch(fmt.Sprintf("%q with filters [%s]", term, strings.Join(active, " ")), term, opts)
		}
	}

	pages := []struct {
		name string
		opts SearchOptions
	}{
		{"first page of ten", SearchOptions{Limit: 10}},
		{"default limit from an offset", SearchOptions{Offset: 10}},
		{"clamped limit from an offset", SearchOptions{Limit: 500, Offset: 15}},
		{"negative limit and offset", SearchOptions{Limit: -3, Offset: -1}},
		{"offset beyond the cap", SearchOptions{Offset: 10001}},
	}
	for _, page := range pages {
		runSearch(fmt.Sprintf("%q paged as %s", determinismTerm, page.name), determinismTerm, page.opts)
	}
	runSearch("plain filtered and paged", f.TermPlain, SearchOptions{ConversationID: f.ConvA, Limit: 1, Offset: 1})

	scenarios = append(scenarios, determinismScenario{
		name: "plain through an empty allowlist",
		kind: "search",
		run: func(t *testing.T, f *Fixture) any {
			results, err := determinismView(t, f).Search(f.TermPlain, SearchOptions{})
			if err != nil {
				t.Fatalf("search %q through an empty allowlist: %v", f.TermPlain, err)
			}
			return results
		},
	})
	return scenarios
}

// determinismThreadScenarios builds the thread half of the matrix: the
// redacted parent's cross-day thread, a reply-less top-level message's
// thread, a reply ts that resolves to no parent, and a thread scoped out by
// the allowlist — found threads with replies, found threads without, and
// both not-found shapes.
func determinismThreadScenarios(f *Fixture) []determinismScenario {
	lookups := []struct {
		name string
		conv string
		ts   string
	}{
		{"of the redacted parent", f.ConvA, f.ThreadParentTS},
		{"of a reply-less top-level message", f.ConvB, f.PlainConvBTS},
		{"of a reply ts with no parent", f.ConvA, f.ThreadReplyNextDayTS},
	}
	var scenarios []determinismScenario
	for _, lookup := range lookups {
		scenarios = append(scenarios, determinismScenario{
			name: "thread " + lookup.name,
			kind: "thread",
			run: func(t *testing.T, f *Fixture) any {
				thread, err := determinismView(t, f, f.ConvA, f.ConvB, f.ConvC).GetThread(lookup.conv, lookup.ts)
				if err != nil {
					t.Fatalf("get thread %s at %s: %v", lookup.conv, lookup.ts, err)
				}
				return thread
			},
		})
	}
	scenarios = append(scenarios, determinismScenario{
		name: "thread scoped out by the allowlist",
		kind: "thread",
		run: func(t *testing.T, f *Fixture) any {
			thread, err := determinismView(t, f, f.ConvB).GetThread(f.ConvA, f.ThreadParentTS)
			if err != nil {
				t.Fatalf("get the scoped-out thread: %v", err)
			}
			return thread
		},
	})
	return scenarios
}

// determinismDayScenarios builds the day-context half of the matrix: the
// trio day, day one with its revision and tombstone, both sides of the UTC
// day boundary, the generated bulk day, a day with no messages, the paging
// windows, and a day scoped out by the allowlist.
func determinismDayScenarios(f *Fixture) []determinismScenario {
	lookups := []struct {
		name string
		conv string
		day  string
		opts DayContextOptions
	}{
		{"of the trio day", f.ConvA, f.DayContextDay, DayContextOptions{}},
		{"of day one with a revision and a tombstone", f.ConvA, "2026-04-05", DayContextOptions{}},
		{"of the late side of the day boundary", f.ConvB, f.BoundaryLateDay, DayContextOptions{}},
		{"of the early side of the day boundary", f.ConvB, f.BoundaryEarlyDay, DayContextOptions{}},
		{"of the generated bulk day", f.ConvC, "2026-03-31", DayContextOptions{}},
		{"of a day with no messages", f.ConvA, "2026-04-01", DayContextOptions{}},
		{"of the trio day paged to its second item", f.ConvA, f.DayContextDay, DayContextOptions{Limit: 1, Offset: 1}},
		{"of the bulk day under a clamped limit", f.ConvC, "2026-03-31", DayContextOptions{Limit: 500}},
		{"of the trio day from an offset beyond the cap", f.ConvA, f.DayContextDay, DayContextOptions{Offset: 10001}},
	}
	var scenarios []determinismScenario
	for _, lookup := range lookups {
		scenarios = append(scenarios, determinismScenario{
			name: "day context " + lookup.name,
			kind: "day context",
			run: func(t *testing.T, f *Fixture) any {
				items, err := determinismView(t, f, f.ConvA, f.ConvB, f.ConvC).GetDayContext(lookup.conv, lookup.day, lookup.opts)
				if err != nil {
					t.Fatalf("get day context %s on %s with %+v: %v", lookup.conv, lookup.day, lookup.opts, err)
				}
				return items
			},
		})
	}
	scenarios = append(scenarios, determinismScenario{
		name: "day context scoped out by the allowlist",
		kind: "day context",
		run: func(t *testing.T, f *Fixture) any {
			items, err := determinismView(t, f, f.ConvB).GetDayContext(f.ConvA, f.DayContextDay, DayContextOptions{})
			if err != nil {
				t.Fatalf("get the scoped-out day context: %v", err)
			}
			return items
		},
	})
	return scenarios
}

// determinismUserScenarios builds the user half of the matrix: all four
// seeded users — human, second human, deleted, and bot — an unknown ID, and
// one lookup through an empty allowlist, which user resolution permits
// because user records are workspace-level metadata (design decision 10).
func determinismUserScenarios(f *Fixture) []determinismScenario {
	ids := []string{f.UserAlice, f.UserBob, f.UserGone, f.UserBot, "U06NOBODY"}
	var scenarios []determinismScenario
	for _, id := range ids {
		scenarios = append(scenarios, determinismScenario{
			name: "user " + id,
			kind: "user",
			run: func(t *testing.T, f *Fixture) any {
				user, err := determinismView(t, f, f.ConvA).GetUser(id)
				if err != nil {
					t.Fatalf("get user %s: %v", id, err)
				}
				return user
			},
		})
	}
	scenarios = append(scenarios, determinismScenario{
		name: "user through an empty allowlist",
		kind: "user",
		run: func(t *testing.T, f *Fixture) any {
			user, err := determinismView(t, f).GetUser(f.UserAlice)
			if err != nil {
				t.Fatalf("get user %s through an empty allowlist: %v", f.UserAlice, err)
			}
			return user
		},
	})
	return scenarios
}

// determinismListingScenarios builds the listing half of the matrix: the
// full allowlist, a single-conversation allowlist, and an empty allowlist —
// the name-then-id order that makes identical data list identically
// (store-queries FR-007, FR-010) under every scoping.
func determinismListingScenarios(f *Fixture) []determinismScenario {
	listings := []struct {
		name      string
		allowlist []string
	}{
		{"over the full allowlist", []string{f.ConvA, f.ConvB, f.ConvC}},
		{"over a single-conversation allowlist", []string{f.ConvA}},
		{"over an empty allowlist", nil},
	}
	var scenarios []determinismScenario
	for _, listing := range listings {
		scenarios = append(scenarios, determinismScenario{
			name: "listing " + listing.name,
			kind: "listing",
			run: func(t *testing.T, f *Fixture) any {
				conversations, err := determinismView(t, f, listing.allowlist...).ListConversations()
				if err != nil {
					t.Fatalf("list conversations over %v: %v", listing.allowlist, err)
				}
				return conversations
			},
		})
	}
	return scenarios
}

// determinismScenarios assembles the full query matrix — every View query
// kind, every search filter combination, and the paging windows — as one
// declarative table (CS-010's ~50-line guidance yields to a matrix whose
// value is reading as one table, the same trade the fixture's calendar
// makes).
func determinismScenarios(f *Fixture) []determinismScenario {
	scenarios := determinismSearchScenarios(f)
	scenarios = append(scenarios, determinismThreadScenarios(f)...)
	scenarios = append(scenarios, determinismDayScenarios(f)...)
	scenarios = append(scenarios, determinismUserScenarios(f)...)
	scenarios = append(scenarios, determinismListingScenarios(f)...)
	return scenarios
}

// resultNonEmpty reports whether a scenario result carries content, so the
// runner can guard against a vacuous matrix: a table whose every query
// silently returned nothing would compare equal on empty results (TC-009's
// specific-values rule applied to the matrix as a whole). A nil pointer —
// the not-found shape of GetThread and GetUser — and a nil slice both count
// as empty.
func resultNonEmpty(result any) bool {
	switch value := result.(type) {
	case []Message:
		return len(value) > 0
	case *Thread:
		return value != nil
	case []DayContextItem:
		return len(value) > 0
	case *User:
		return value != nil
	case []Conversation:
		return len(value) > 0
	}
	return false
}

// TestDeterminism_RebuildEqualityAcrossTwoStores pins the rebuild-equality
// prerequisite for #29 (store-queries FR-010, design decision 3): two stores
// populated through the write API with the same records in the same order
// answer every View query identically — same content, same order — because
// row content, rowids, and FTS index state all derive from the deterministic
// write sequence, never from storage accident. Every scenario of the matrix
// runs as its own subtest against both stores, compared by deep equality on
// the full result (TC-010).
func TestDeterminism_RebuildEqualityAcrossTwoStores(t *testing.T) {
	first := seedDeterminismStore(t)
	second := seedDeterminismStore(t)

	// Subtests run sequentially, so the tally needs no synchronization.
	nonEmptyByKind := make(map[string]int)
	for _, scenario := range determinismScenarios(first) {
		t.Run(scenario.name, func(t *testing.T) {
			fromFirst := scenario.run(t, first)
			fromSecond := scenario.run(t, second)
			if resultNonEmpty(fromFirst) {
				nonEmptyByKind[scenario.kind]++
			}
			if !reflect.DeepEqual(fromFirst, fromSecond) {
				t.Errorf("two stores seeded with the same records in the same order returned different results:\nfirst store:  %#v\nsecond store: %#v", fromFirst, fromSecond)
			}
		})
	}

	// The matrix must exercise real content in every query kind, not just
	// compare empty results: a scenario table wired to the wrong allowlist
	// or a dead term would otherwise pass vacuously.
	for _, kind := range []string{"search", "thread", "day context", "user", "listing"} {
		if nonEmptyByKind[kind] == 0 {
			t.Errorf("no %s scenario returned content: the determinism matrix is vacuous for that query kind", kind)
		}
	}
}

// TestDeterminism_RepeatedQueriesWithinOneStore pins the other half of
// deterministic queries: running the same query twice against one store —
// same view, same arguments — returns the identical result, content and
// order, so no query path carries call-order state (a cache warming into a
// different order, a cursor left behind) that #29's rebuild equality would
// then have to reproduce.
func TestDeterminism_RepeatedQueriesWithinOneStore(t *testing.T) {
	f := seedDeterminismStore(t)

	for _, scenario := range determinismScenarios(f) {
		t.Run(scenario.name, func(t *testing.T) {
			once := scenario.run(t, f)
			again := scenario.run(t, f)
			if !reflect.DeepEqual(once, again) {
				t.Errorf("the same query run twice on one store returned different results:\nfirst run:  %#v\nsecond run: %#v", once, again)
			}
		})
	}
}
