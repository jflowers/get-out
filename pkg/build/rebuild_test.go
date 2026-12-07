package build

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// The two matrix scenarios TestRebuild_DeleteAndRebuildIsIdentical grounds
// with literal expectations, named as constants so the grounding lookups
// cannot drift from the scenario keys they name.
const (
	groundedSearchScenario     = `search "the" unfiltered`
	groundedDayContextScenario = "day context of the thread-and-tombstone day"
)

// rebuildScenario is one read-only query of the rebuild-determinism matrix
// (build-full-rebuild FR-005): a named View operation whose full result —
// content and order — must be identical across two from-scratch rebuilds of
// the same raw tree. run receives the read-only store of whichever rebuild
// is being captured; the anchors it queries were fixed when the scenario
// was built, and the fixture's constants are the same for both rebuilds.
type rebuildScenario struct {
	// name identifies the scenario in subtest output and as its captured
	// result's map key.
	name string

	// kind names the query kind — search, thread, day context, user, or
	// listing — so the runner can prove every kind exercised real content.
	kind string

	// run executes the query against st and returns its full result.
	run func(t *testing.T, st *store.Store) any
}

// rebuildView constructs a view over st restricted to allowlist, failing
// the test on a construction error — the same helper shape the store
// package's determinism matrix uses, so a thread or listing scenario reads
// as naturally as a search one.
func rebuildView(t *testing.T, st *store.Store, allowlist ...string) *store.View {
	t.Helper()
	v, err := st.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// rebuildScenarios assembles the rebuild-determinism query matrix
// (build-full-rebuild FR-005): search under every filter combination plus
// the paging windows, thread retrieval in every found and not-found shape,
// day context with reply counts across the seeded calendar, user lookup
// under both metadata paths, and the conversation listing under every
// allowlist scoping — one declarative table, the same readability trade the
// store package's determinism matrix makes (CS-010's ~50-line guidance
// yields to a table whose value is reading it whole). Anchors are the
// fixture's fixed constants, so one scenario slice runs identically against
// both rebuilds.
func rebuildScenarios(f *Fixture) []rebuildScenario {
	full := fixtureAllowlist(f)
	var scenarios []rebuildScenario

	runSearch := func(name, query string, opts store.SearchOptions) {
		scenarios = append(scenarios, rebuildScenario{
			name: name,
			kind: "search",
			run: func(t *testing.T, st *store.Store) any {
				results, err := rebuildView(t, st, full...).Search(query, opts)
				if err != nil {
					t.Fatalf("search %q with %+v: %v", query, opts, err)
				}
				return results
			},
		})
	}

	// A term matching six live messages across all three conversations, so
	// every filter combination has rows to remove and the paging windows
	// have rows to skip (store-queries FR-001).
	runSearch(groundedSearchScenario, "the", store.SearchOptions{})

	// Every combination of the four optional search filters — the 2^4
	// subsets minus the empty one the unfiltered scenario above already
	// covers — with bounds chosen so each combination keeps rows: the
	// conversation and user filters select real subsets, and the since and
	// until bounds split the dataset's calendar (store-queries FR-001).
	filters := []struct {
		name string
		set  func(opts *store.SearchOptions)
	}{
		{"conversation", func(opts *store.SearchOptions) { opts.ConversationID = f.ConvA }},
		{"user", func(opts *store.SearchOptions) { opts.UserID = f.UserAlice }},
		{"since", func(opts *store.SearchOptions) { opts.Since = f.ParentTS }},
		{"until", func(opts *store.SearchOptions) { opts.Until = f.ConvBTS }},
	}
	for mask := 1; mask < 1<<len(filters); mask++ {
		var opts store.SearchOptions
		var active []string
		for i, filter := range filters {
			if mask&(1<<i) != 0 {
				filter.set(&opts)
				active = append(active, filter.name)
			}
		}
		runSearch(fmt.Sprintf(`search "the" with filters [%s]`, strings.Join(active, " ")), "the", opts)
	}

	runSearch(`search "the" paged to two rows`, "the", store.SearchOptions{Limit: 2})
	runSearch(`search "the" paged past the first rows`, "the", store.SearchOptions{Offset: 3})
	runSearch(`search "the" filtered and paged`, "the", store.SearchOptions{ConversationID: f.ConvA, Limit: 1, Offset: 1})
	runSearch(`search "the rollout" as a two-term AND`, "the rollout", store.SearchOptions{})
	// Revision resolution must reproduce identically: the superseded and
	// tombstoned revisions never surface from either rebuild.
	runSearch(`search "bravo", the superseded revision`, "bravo", store.SearchOptions{})
	runSearch(`search "foxtrot", the tombstoned revision`, "foxtrot", store.SearchOptions{})

	scenarios = append(scenarios,
		rebuildScenario{
			name: `search "the" through an empty allowlist`,
			kind: "search",
			run: func(t *testing.T, st *store.Store) any {
				results, err := rebuildView(t, st).Search("the", store.SearchOptions{})
				if err != nil {
					t.Fatalf("search through an empty allowlist: %v", err)
				}
				return results
			},
		},
		rebuildScenario{
			name: `search "the" scoped to one conversation`,
			kind: "search",
			run: func(t *testing.T, st *store.Store) any {
				results, err := rebuildView(t, st, f.ConvB).Search("the", store.SearchOptions{})
				if err != nil {
					t.Fatalf("search scoped to %s: %v", f.ConvB, err)
				}
				return results
			},
		},
	)

	threads := []struct {
		name string
		conv string
		ts   string
	}{
		{"thread of the seeded parent", f.ConvA, f.ParentTS},
		{"thread of a reply-less top-level message", f.ConvA, f.PlainTS},
		{"thread of a reply ts with no parent", f.ConvA, f.ReplyTS},
	}
	for _, lookup := range threads {
		scenarios = append(scenarios, rebuildScenario{
			name: lookup.name,
			kind: "thread",
			run: func(t *testing.T, st *store.Store) any {
				thread, err := rebuildView(t, st, full...).GetThread(lookup.conv, lookup.ts)
				if err != nil {
					t.Fatalf("get thread %s at %s: %v", lookup.conv, lookup.ts, err)
				}
				return thread
			},
		})
	}
	scenarios = append(scenarios, rebuildScenario{
		name: "thread scoped out by the allowlist",
		kind: "thread",
		run: func(t *testing.T, st *store.Store) any {
			thread, err := rebuildView(t, st, f.ConvB).GetThread(f.ConvA, f.ParentTS)
			if err != nil {
				t.Fatalf("get the scoped-out thread: %v", err)
			}
			return thread
		},
	})

	days := []struct {
		name string
		conv string
		day  string
		opts store.DayContextOptions
	}{
		{"day context of the plain-and-edited day", f.ConvA, f.DayOne, store.DayContextOptions{}},
		{groundedDayContextScenario, f.ConvA, f.DayTwo, store.DayContextOptions{}},
		{"day context of the second conversation's day", f.ConvB, f.DayTwo, store.DayContextOptions{}},
		{"day context of the second team's day", f.ConvC, f.DayThree, store.DayContextOptions{}},
		{"day context of a day with no messages", f.ConvA, "2026-12-03", store.DayContextOptions{}},
		{"day context of the plain-and-edited day paged to its second item", f.ConvA, f.DayOne, store.DayContextOptions{Limit: 1, Offset: 1}},
	}
	for _, lookup := range days {
		scenarios = append(scenarios, rebuildScenario{
			name: lookup.name,
			kind: "day context",
			run: func(t *testing.T, st *store.Store) any {
				items, err := rebuildView(t, st, full...).GetDayContext(lookup.conv, lookup.day, lookup.opts)
				if err != nil {
					t.Fatalf("get day context %s on %s with %+v: %v", lookup.conv, lookup.day, lookup.opts, err)
				}
				return items
			},
		})
	}
	scenarios = append(scenarios, rebuildScenario{
		name: "day context scoped out by the allowlist",
		kind: "day context",
		run: func(t *testing.T, st *store.Store) any {
			items, err := rebuildView(t, st, f.ConvB).GetDayContext(f.ConvA, f.DayTwo, store.DayContextOptions{})
			if err != nil {
				t.Fatalf("get the scoped-out day context: %v", err)
			}
			return items
		},
	})

	users := []struct {
		name string
		id   string
	}{
		{"user with a sidecar display name", f.UserAlice},
		{"user with the record-derived empty display name", f.UserBob},
		{"user lookup of an unknown id", "U07NOBODY"},
	}
	for _, lookup := range users {
		scenarios = append(scenarios, rebuildScenario{
			name: lookup.name,
			kind: "user",
			run: func(t *testing.T, st *store.Store) any {
				user, err := rebuildView(t, st, f.ConvA).GetUser(lookup.id)
				if err != nil {
					t.Fatalf("get user %s: %v", lookup.id, err)
				}
				return user
			},
		})
	}
	scenarios = append(scenarios, rebuildScenario{
		name: "user through an empty allowlist",
		kind: "user",
		run: func(t *testing.T, st *store.Store) any {
			// User rows are workspace-level metadata the allowlist never
			// gates (store design decision 10), so this lookup resolves
			// through a view authorized to read nothing.
			user, err := rebuildView(t, st).GetUser(f.UserAlice)
			if err != nil {
				t.Fatalf("get user %s through an empty allowlist: %v", f.UserAlice, err)
			}
			return user
		},
	})

	listings := []struct {
		name      string
		allowlist []string
	}{
		{"listing over the full allowlist", full},
		{"listing over a single-conversation allowlist", []string{f.ConvA}},
		{"listing over an empty allowlist", nil},
	}
	for _, listing := range listings {
		scenarios = append(scenarios, rebuildScenario{
			name: listing.name,
			kind: "listing",
			run: func(t *testing.T, st *store.Store) any {
				conversations, err := rebuildView(t, st, listing.allowlist...).ListConversations()
				if err != nil {
					t.Fatalf("list conversations over %v: %v", listing.allowlist, err)
				}
				return conversations
			},
		})
	}

	return scenarios
}

// rebuildResultNonEmpty reports whether a scenario result carries content,
// guarding the matrix against vacuous equality: a table whose every query
// silently returned nothing would compare equal on empty results (TC-009's
// specific-values rule applied to the matrix as a whole). A nil pointer —
// the not-found shape of GetThread and GetUser — and a nil slice both count
// as empty.
func rebuildResultNonEmpty(result any) bool {
	switch value := result.(type) {
	case []store.Message:
		return len(value) > 0
	case *store.Thread:
		return value != nil
	case []store.DayContextItem:
		return len(value) > 0
	case *store.User:
		return value != nil
	case []store.Conversation:
		return len(value) > 0
	}
	return false
}

// buildAndCapture runs one full rebuild of f's raw tree with the production
// archive-metadata resolver plugged into the seam — the wiring the CLI uses
// — and captures every scenario's full result from the rebuilt database
// through a read-only store, the post-swap consumption mode. The captured
// values are decoded Go values, safe to hold and compare after the store
// closes; the close is deferred so the caller may delete the database the
// moment the capture returns.
func buildAndCapture(t *testing.T, f *Fixture, scenarios []rebuildScenario) map[string]any {
	t.Helper()
	opts := fullOptions(f)
	opts.Metadata = mustNewArchiveMetadata(t, f.ArchiveRoot)
	result := runFull(t, opts)
	// Three record-derived conversations and two record-derived users; the
	// sidecar overrides refine display names without adding rows (FR-009).
	if result.Conversations != 3 || result.Users != 2 {
		t.Errorf("metadata counts = %d conversations, %d users, want 3 and 2",
			result.Conversations, result.Users)
	}

	st, err := store.OpenReadOnly(f.DBPath)
	if err != nil {
		t.Fatalf("open rebuilt database read-only %s: %v", f.DBPath, err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("close read-only store %s: %v", f.DBPath, err)
		}
	}()

	results := make(map[string]any, len(scenarios))
	for _, scenario := range scenarios {
		results[scenario.name] = scenario.run(t, st)
	}
	return results
}

// deleteLiveDatabase removes the live database and everything the build and
// pkg/store write beside it — slack.db plus the empty -wal/-shm pair the
// swap leaves — asserting each existed first and that the target directory
// is empty afterward, so the next rebuild genuinely starts from scratch
// (FR-005's delete-and-rebuild scenario). The empty-directory check fails
// closed when a later change writes more beside the database — the
// build-state sidecar of build-incremental, for example — forcing this
// helper to account for it, exactly as FR-005 demands that sidecar be
// deleted too.
func deleteLiveDatabase(t *testing.T, f *Fixture) {
	t.Helper()
	// The sidecar names are spelled out rather than derived from the
	// production helpers, so a drifted suffix fails this contract instead
	// of silently following it — the same discipline full_test.go applies.
	// The build-state sidecar joined the live database's footprint when
	// Full began writing it (009 T011): a full rebuild now leaves the
	// state a follow-up incremental builds on, so a genuinely clean slate
	// removes it alongside the WAL pair.
	for _, path := range []string{
		f.DBPath,
		filepath.Join(f.TargetDir, "slack.db-wal"),
		filepath.Join(f.TargetDir, "slack.db-shm"),
		filepath.Join(f.TargetDir, "slack.db.build.json"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("stat %s before deletion: %v", path, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove %s: %v", path, err)
		}
	}
	entries, err := os.ReadDir(f.TargetDir)
	if err != nil {
		t.Fatalf("read target directory %s: %v", f.TargetDir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("target directory still holds %v after deletion", names)
	}
}

// TestRebuild_DeleteAndRebuildIsIdentical pins build-full-rebuild FR-005's
// acceptance scenario: deleting slack.db and its sidecars and rebuilding
// from the same raw tree reproduces a database whose every query result —
// search under each filter combination, thread retrieval, day context with
// reply counts, user lookup, and conversation listing — is identical to the
// prior database's, in content and in order. The first rebuild's results
// are captured before deletion (the old database's answers), the second
// rebuild runs against a genuinely empty target directory, and every
// scenario of the matrix compares the two captures by deep equality on the
// full result (TC-006, TC-010).
func TestRebuild_DeleteAndRebuildIsIdentical(t *testing.T) {
	f := newSeededFixture(t)

	// Sidecars make the metadata rows non-trivial: display-name overrides
	// for one conversation and one user while the others keep their
	// record-derived empty names, so the user and listing surfaces compare
	// real content under both the override and the default paths (FR-009).
	writeSidecar(t, f, conversationsSidecarName, `{"`+f.ConvA+`":"#general", "`+f.ConvB+`":"ops"}`)
	writeSidecar(t, f, usersSidecarName, `{"`+f.UserAlice+`":"alice"}`)

	scenarios := rebuildScenarios(f)
	first := buildAndCapture(t, f, scenarios)

	// Ground the matrix with two literal expectations (TC-009): the widest
	// search returns the six live seeded messages, and the thread day's
	// context returns the parent alone carrying exactly one reply — so the
	// equality below compares real rows, not matching accidents.
	if messages, ok := first[groundedSearchScenario].([]store.Message); !ok || len(messages) != 6 {
		t.Errorf(`search "the" over the first rebuild = %#v, want the six live seeded messages`,
			first[groundedSearchScenario])
	}
	if items, ok := first[groundedDayContextScenario].([]store.DayContextItem); !ok ||
		len(items) != 1 || items[0].TS != f.ParentTS || items[0].ReplyCount != 1 {
		t.Errorf("day context of the thread day over the first rebuild = %#v, want the parent alone with reply count 1",
			first[groundedDayContextScenario])
	}

	deleteLiveDatabase(t, f)
	second := buildAndCapture(t, f, scenarios)

	// Subtests run sequentially, so the tally needs no synchronization.
	nonEmptyByKind := make(map[string]int)
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			if rebuildResultNonEmpty(first[scenario.name]) {
				nonEmptyByKind[scenario.kind]++
			}
			if !reflect.DeepEqual(first[scenario.name], second[scenario.name]) {
				t.Errorf("the same raw tree built twice returned different results:\nfirst rebuild:  %#v\nsecond rebuild: %#v",
					first[scenario.name], second[scenario.name])
			}
		})
	}

	// The matrix must exercise real content in every query kind, not just
	// compare empty results: a scenario wired to the wrong allowlist or a
	// dead term would otherwise pass vacuously.
	for _, kind := range []string{"search", "thread", "day context", "user", "listing"} {
		if nonEmptyByKind[kind] == 0 {
			t.Errorf("no %s scenario returned content: the rebuild-determinism matrix is vacuous for that query kind", kind)
		}
	}
}

// TestRebuild_ReaderSeesOldDataDuringPopulateAndNewDataAfterSwap pins
// build-full-rebuild FR-004's reader guarantees around the atomic swap: a
// reader serving from the live database observes the pre-build data — no
// errors, no partial rows — while the rebuild populates the temp database,
// a reader opening after the rename sees the new content, and the reader
// that opened before the rename keeps serving its consistent pre-build
// snapshot (WAL semantics). The mid-populate window is observed through the
// metadata seam, the technique TestFull_TempDatabaseLivesBesideTarget
// uses: the first ObserveRecords call blocks until the test releases it,
// holding the rebuild inside the populate phase while the readers query.
func TestRebuild_ReaderSeesOldDataDuringPopulateAndNewDataAfterSwap(t *testing.T) {
	f := newSeededFixture(t)

	// Build one establishes the live database: the OLD rows every reader
	// must keep seeing until the swap renames them away.
	runFull(t, fullOptions(f))

	// The raw tree then grows a record build two will carry and build one
	// never did — the marker distinguishing NEW rows from OLD.
	marker := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             "1796216400.000800",
		User:           f.UserAlice,
		Text:           "zulu: the post-swap marker",
		CollectedAt:    "2026-12-02T13:00:30Z",
	})
	if err := f.Append(marker); err != nil {
		t.Fatalf("append the post-swap marker: %v", err)
	}

	// The reader FR-004 protects: opened on the live database before the
	// second build starts.
	reader := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, reader, "zulu"); len(got) != 0 {
		t.Fatalf("the pre-build reader already sees the marker: %v", got)
	}

	// Build two, blocked inside the populate phase through the seam. The
	// blocking state is confined to the Full goroutine; the channels are
	// the only synchronization the readers below need.
	entered := make(chan struct{})
	release := make(chan struct{})
	var blocked bool
	stub := &stubMetadata{
		onObserve: func([]rawrecord.MessageRecord) {
			if blocked {
				return
			}
			blocked = true
			close(entered)
			<-release
		},
	}
	opts := fullOptions(f)
	opts.Metadata = stub
	done := make(chan error, 1)
	go func() {
		_, err := Full(opts)
		done <- err
	}()
	// A Full that failed before ever observing a file would otherwise hang
	// the test on entered, so its early return fails loudly instead.
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("second Full returned before populating: %v", err)
	}

	// During populate (FR-004's readers-see-old-data scenario): the
	// pre-opened reader observes the pre-build data with no errors and no
	// partial rows...
	if got := searchTexts(t, reader, "alpha"); len(got) != 1 {
		t.Errorf("the pre-opened reader lost old data mid-populate: %v", got)
	}
	if got := searchTexts(t, reader, "zulu"); len(got) != 0 {
		t.Errorf("the pre-opened reader saw new data mid-populate: %v", got)
	}
	thread, err := reader.GetThread(f.ConvA, f.ParentTS)
	if err != nil {
		t.Errorf("the pre-opened reader's thread lookup failed mid-populate: %v", err)
	} else if thread == nil || len(thread.Replies) != 1 {
		t.Errorf("the pre-opened reader's thread mid-populate = %+v, want the parent with its one reply", thread)
	}
	// ...and a reader opening in this window resolves the live path to the
	// same old rows, because the database rename has not happened yet.
	fresh := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, fresh, "zulu"); len(got) != 0 {
		t.Errorf("a reader opening mid-populate saw new data: %v", got)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("second Full: %v", err)
	}

	// After the swap: a reader opening the live database sees the new
	// content (FR-004's swap-is-atomic scenario)...
	after := openReadView(t, f.DBPath, fixtureAllowlist(f))
	if got := searchTexts(t, after, "zulu"); len(got) != 1 {
		t.Errorf("a reader opening after the swap did not see the new data: %v", got)
	}
	if got := searchTexts(t, after, "alpha"); len(got) != 1 {
		t.Errorf("a reader opening after the swap lost the old data: %v", got)
	}
	// ...while the reader that opened before the swap keeps serving its
	// consistent pre-build snapshot — the WAL-semantics guarantee FR-004
	// states for concurrent readers.
	if got := searchTexts(t, reader, "zulu"); len(got) != 0 {
		t.Errorf("the pre-opened reader saw new data after the swap: %v", got)
	}
	if got := searchTexts(t, reader, "alpha"); len(got) != 1 {
		t.Errorf("the pre-opened reader lost its pre-build snapshot after the swap: %v", got)
	}
}
