package build

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// writeEquivalenceSidecars writes the archive-root metadata sidecars on f
// with the seeded dataset's display-name overrides — the same setup
// TestRebuild_DeleteAndRebuildIsIdentical seeds — so both fixtures of the
// equivalence test carry identical, non-trivial conversation and user rows
// and the user and listing surfaces compare real content under both the
// sidecar-override and record-derived default paths (FR-009). The ids come
// from the fixture constants — the values every anchored fixture carries —
// so the sidecars track the seed data the scenario matrix anchors on
// (SC-012).
func writeEquivalenceSidecars(t *testing.T, f *Fixture) {
	t.Helper()
	writeSidecar(t, f, conversationsSidecarName, `{"`+fixtureConvA+`":"#general", "`+fixtureConvB+`":"ops"}`)
	writeSidecar(t, f, usersSidecarName, `{"`+fixtureUserAlice+`":"alice"}`)
}

// appendFixtureSpecs builds each spec through f.Record and appends the
// records to f's raw tree in spec order — the subset-seeding counterpart of
// NewSeededFixture's one bulk append, so a fixture can grow toward the
// seeded dataset across build phases while each day file's lines keep the
// seed order (per-file line order is what makes a grown tree byte-identical
// to a seeded one).
func appendFixtureSpecs(t *testing.T, f *Fixture, specs []RecordSpec) {
	t.Helper()
	records := make([]rawrecord.MessageRecord, 0, len(specs))
	for _, spec := range specs {
		records = append(records, mustRecord(t, f, spec))
	}
	if err := f.Append(records...); err != nil {
		t.Fatalf("append %d fixture records: %v", len(records), err)
	}
}

// captureScenarioResults opens the database at dbPath read-only — the
// post-build consumption mode — and captures every scenario's full result
// through it. It is the read half of buildAndCapture, split out so the
// equivalence test can capture from the database the incremental sequence
// built in place rather than the one buildAndCapture's full rebuild
// produces. The captured values are decoded Go values, safe to hold and
// compare after the store closes; the close is deferred so the capture
// returns the moment every scenario has run.
func captureScenarioResults(t *testing.T, dbPath string, scenarios []rebuildScenario) map[string]any {
	t.Helper()
	st, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("open built database read-only %s: %v", dbPath, err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("close read-only store %s: %v", dbPath, err)
		}
	}()
	results := make(map[string]any, len(scenarios))
	for _, scenario := range scenarios {
		results[scenario.name] = scenario.run(t, st)
	}
	return results
}

// TestEquivalence_IncrementalSequenceMatchesFullRebuild pins
// build-incremental FR-005's acceptance scenario: over the same raw tree, a
// database built by a full-then-incremental sequence — a fallback full
// rebuild over a subset R0, then an in-place incremental apply of the
// remainder R \ R0 — returns query results identical, in content and order,
// to a database built by one full rebuild over the complete tree. The phase
// split puts the edited message's superseded revision and the tombstone's
// live predecessor in R0 and their winning revisions — the greater
// collected_at — in the remainder, so D_incr reaches its final state only
// through the incremental apply's revision-resolving upsert across the phase
// boundary. Every scenario of the rebuild-determinism matrix (search under
// each filter combination, thread retrieval, day context with reply counts,
// user lookup, and conversation listing) compares the two captures by deep
// equality on the full result (TC-006, TC-010).
func TestEquivalence_IncrementalSequenceMatchesFullRebuild(t *testing.T) {
	// D_full: the complete fixture, rebuilt once from scratch with the
	// production archive-metadata resolver plugged into the seam — the
	// wiring buildAndCapture applies and grounds with its metadata counts.
	fFull := newSeededFixture(t)
	writeEquivalenceSidecars(t, fFull)

	scenarios := rebuildScenarios(fFull)
	full := buildAndCapture(t, fFull, scenarios)

	// Ground the full side with the same two literal expectations
	// TestRebuild_DeleteAndRebuildIsIdentical pins (TC-009), so the
	// equality below compares real rows, not matching accidents.
	if messages, ok := full[groundedSearchScenario].([]store.Message); !ok || len(messages) != 6 {
		t.Errorf(`search "the" over the full rebuild = %#v, want the six live seeded messages`,
			full[groundedSearchScenario])
	}
	if items, ok := full[groundedDayContextScenario].([]store.DayContextItem); !ok ||
		len(items) != 1 || items[0].TS != fFull.ParentTS || items[0].ReplyCount != 1 {
		t.Errorf("day context of the thread day over the full rebuild = %#v, want the parent alone with reply count 1",
			full[groundedDayContextScenario])
	}

	// D_incr: a second fixture whose raw tree grows from the subset R0 to
	// the complete tree across the two builds. Its anchors stay zero — the
	// scenario matrix and the sidecars anchor on the fixture constants,
	// which fixtureSeedSpecs' records reproduce — so only RawRoot, DBPath,
	// and ArchiveRoot carry meaning here.
	fIncr := newFixture(t)
	writeEquivalenceSidecars(t, fIncr)

	// The phase split, sliced from the seed specs whose order
	// TestNewSeededFixture_SeedsTheRawTree pins. R0 — everything the first
	// build sees — holds the plain message (0), the edited message's
	// superseded revision (1), the thread pair (3, 4), and the tombstone's
	// live predecessor (5). The remainder R \ R0 — appended before the
	// second build — holds the edited message's winning revision (2), the
	// tombstone revision (6), and the two whole-day-file conversations
	// (7, 8). Every remainder record lands after each same-file record of
	// R0, so the grown tree's day files hold exactly the seeded lines in
	// the seeded order.
	specs := fixtureSeedSpecs()
	if len(specs) != 9 {
		t.Fatalf("seed specs = %d entries, want the pinned 9", len(specs))
	}
	subset := []RecordSpec{specs[0], specs[1], specs[3], specs[4], specs[5]}
	remainder := []RecordSpec{specs[2], specs[6], specs[7], specs[8]}
	appendFixtureSpecs(t, fIncr, subset)

	// Build one: no prior database and no sidecar, so Incremental falls
	// back to a full rebuild over R0 and writes a fresh ModeFull sidecar
	// (FR-001, FR-006) — the "full" half of the full-then-incremental
	// sequence.
	warn := &bytes.Buffer{}
	firstOpts := incrementalOptions(fIncr, warn)
	firstOpts.Metadata = mustNewArchiveMetadata(t, fIncr.ArchiveRoot)
	first := runIncremental(t, firstOpts)
	if !first.Fallback {
		t.Fatalf("first build without prior state: Fallback = false, want true")
	}
	if first.Full == nil {
		t.Fatalf("fallback build: Full result is nil")
	}
	if first.Full.Walk.DayFiles != 2 || first.Full.Walk.Records != 5 {
		t.Errorf("fallback full rebuild over R0 = %d day files, %d records, want 2 and 5",
			first.Full.Walk.DayFiles, first.Full.Walk.Records)
	}

	appendFixtureSpecs(t, fIncr, remainder)

	// Build two: the live database and its sidecar exist, so the build
	// applies the remainder in place (FR-001, FR-007). A fallback here
	// would make the equality below vacuous — a full rebuild over the
	// complete tree also produces identical results — so the apply path
	// and its change classification are asserted, not assumed (TC-009).
	secondOpts := incrementalOptions(fIncr, warn)
	secondOpts.Metadata = mustNewArchiveMetadata(t, fIncr.ArchiveRoot)
	second := runIncremental(t, secondOpts)
	if second.Fallback {
		t.Fatalf("second build with prior state: Fallback = true, want the in-place apply")
	}
	if len(second.ChangeSet.Changed) != 2 {
		t.Errorf("changed files = %d, want 2 (the two ConvA day files the remainder grew)",
			len(second.ChangeSet.Changed))
	}
	if len(second.ChangeSet.New) != 2 {
		t.Errorf("new files = %d, want 2 (the ConvB and ConvC day files)",
			len(second.ChangeSet.New))
	}
	if len(second.ChangeSet.Unchanged) != 0 {
		t.Errorf("unchanged files = %d, want 0 (every R0 day file grew)",
			len(second.ChangeSet.Unchanged))
	}
	if len(second.ChangeSet.Deleted) != 0 {
		t.Errorf("deleted files = %d, want 0 (no day file was removed)",
			len(second.ChangeSet.Deleted))
	}
	if second.Walk.DayFiles != 4 || second.Walk.Records != 9 {
		t.Errorf("apply walk = %d day files, %d records, want 4 and 9",
			second.Walk.DayFiles, second.Walk.Records)
	}
	if second.Conversations != 3 || second.Users != 2 {
		t.Errorf("metadata counts over the apply = %d conversations, %d users, want 3 and 2",
			second.Conversations, second.Users)
	}

	// The two build sequences ran over byte-identical trees — the
	// precondition that makes any query difference below attributable to
	// the build path — checked here rather than assumed, the discipline
	// TestNewSeededFixture_IsDeterministicAcrossFixtures applies.
	if !slices.Equal(fFull.DayFiles, fIncr.DayFiles) {
		t.Fatalf("day-file ledgers differ: %v vs %v", fFull.DayFiles, fIncr.DayFiles)
	}
	for _, rel := range fFull.DayFiles {
		if !bytes.Equal(readDayFile(t, fFull, rel), readDayFile(t, fIncr, rel)) {
			t.Errorf("day file %s differs between the complete tree and the grown tree", rel)
		}
	}

	incr := captureScenarioResults(t, fIncr.DBPath, scenarios)

	// Ground the incremental side with the same two literal expectations:
	// six live messages is exactly what across-the-phase revision
	// resolution produces — charlie, arriving only in the second build,
	// must supersede bravo, and the tombstone, also arriving only in the
	// second build, must remove foxtrot — so a count off in either
	// direction names the broken resolution.
	if messages, ok := incr[groundedSearchScenario].([]store.Message); !ok || len(messages) != 6 {
		t.Errorf(`search "the" over the incremental sequence = %#v, want the six live seeded messages`,
			incr[groundedSearchScenario])
	}
	if items, ok := incr[groundedDayContextScenario].([]store.DayContextItem); !ok ||
		len(items) != 1 || items[0].TS != fFull.ParentTS || items[0].ReplyCount != 1 {
		t.Errorf("day context of the thread day over the incremental sequence = %#v, want the parent alone with reply count 1",
			incr[groundedDayContextScenario])
	}

	// Subtests run sequentially, so the tally needs no synchronization.
	nonEmptyByKind := make(map[string]int)
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			if rebuildResultNonEmpty(full[scenario.name]) {
				nonEmptyByKind[scenario.kind]++
			}
			if !reflect.DeepEqual(full[scenario.name], incr[scenario.name]) {
				t.Errorf("the same raw tree built full and built incrementally returned different results:\nfull rebuild:      %#v\nincremental build: %#v",
					full[scenario.name], incr[scenario.name])
			}
		})
	}

	// The matrix must exercise real content in every query kind on the
	// full side, not just compare empty results: a scenario wired to the
	// wrong allowlist or a dead term would otherwise pass vacuously.
	for _, kind := range []string{"search", "thread", "day context", "user", "listing"} {
		if nonEmptyByKind[kind] == 0 {
			t.Errorf("no %s scenario returned content: the equivalence matrix is vacuous for that query kind", kind)
		}
	}
}
