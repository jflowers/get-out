package build

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// The incremental-embedding integration tests of spec 009's User Story 4
// and User Story 3's backfill story (tasks T033 and T034), landed in this
// file beside build_embeddings_test.go — the same test package, a
// separate file, so the earlier tasks' file stays untouched. What is
// pinned here: a grown day file embeds exactly its new message through
// the per-message prior diff (US4 scenario 1); a rewritten day file
// loses the vector of the message it dropped (US4 scenario 2); an
// incremental chain over one raw/ history converges to a full rebuild's
// exact embedding set and ranked ordering (US4 scenario 3, SC-007,
// FR-005); the disabled path wipes changed buckets and marks the sidecar
// incomplete for the next enabled build to backfill (FR-005, spec-review
// iteration-2 finding 8); a configuration drift forces the full-rebuild
// fallback (FR-013); a partial Ollama-down build is backfilled by the
// next incremental build with Ollama up, and a subsequent ranked query
// finds the vectors (US3 scenario 4); and deleting slack.db plus its
// sidecar and rebuilding reproduces the identical embedding set (FR-016).
// The Ollama side of every test is the deterministic fakeEmbedder or
// unreachableEmbedder of build_embeddings_test.go, so assertions are
// exact: call budgets counted, vectors compared element-wise, rankings
// compared through the store's own Scan + cosine primitives — the ones
// semantic_search serves, with no MCP server involved.

// incrementalBuildWithoutEmbeddings runs one incremental build with the
// embedding pass disabled — Embeddings nil, the FR-005 inert-maintenance
// configuration — failing the test on any build error. The no-error
// return is itself part of the contract: maintenance pruning must never
// fail the build.
func incrementalBuildWithoutEmbeddings(t *testing.T, f *Fixture) *IncrementalResult {
	t.Helper()
	result, err := Incremental(IncrementalOptions{
		RawRoot: f.RawRoot,
		DB:      f.DBPath,
		Warn:    io.Discard,
	})
	if err != nil {
		t.Fatalf("incremental build without embeddings: %v", err)
	}
	return result
}

// openBuiltEmbeddingsAtDims mirrors openBuiltEmbeddings with the
// embeddings-store guard's dimensionality parameterized — the
// dimensions-drift case must read back vectors that no longer live at
// fakeEmbedDims.
func openBuiltEmbeddingsAtDims(t *testing.T, f *Fixture, dims int) (*store.Store, *store.BLOBEmbeddingsStore) {
	t.Helper()
	st, err := store.OpenReadOnly(f.DBPath)
	if err != nil {
		t.Fatalf("open built database read-only %s: %v", f.DBPath, err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close read-only store %s: %v", f.DBPath, err)
		}
	})
	emb, err := store.NewBLOBEmbeddingsStore(st, dims)
	if err != nil {
		t.Fatalf("construct embeddings store over %s at %d dims: %v", f.DBPath, dims, err)
	}
	return st, emb
}

// dayRowID resolves one bucket row's embeddings-store key — the decimal
// text of its row id — by the row's ts, failing the test when the bucket
// holds no such row.
func dayRowID(t *testing.T, st *store.Store, conversation, day, ts string) string {
	t.Helper()
	rows, err := st.MessagesInDay(conversation, day)
	if err != nil {
		t.Fatalf("messages in day %s/%s: %v", conversation, day, err)
	}
	for _, row := range rows {
		if row.TS == ts {
			return idOfRow(row)
		}
	}
	t.Fatalf("day bucket %s/%s holds no row with ts %s", conversation, day, ts)
	return ""
}

// assertVectorMatches reads one message's stored vector back through the
// serving path and requires it to equal the fake's normalized output for
// text, with the fixture's model and dimensionality as provenance.
func assertVectorMatches(t *testing.T, emb *store.BLOBEmbeddingsStore, id, text string) {
	t.Helper()
	vec, model, dims, err := emb.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get embedding for %q: %v", text, err)
	}
	want := normalizedDeterministicVector(text, fakeEmbedDims)
	if !vectorsEqual(vec, want) {
		t.Errorf("vector for %q = %v, want the fake's normalized output %v", text, vec, want)
	}
	if model != fakeEmbedModel || dims != fakeEmbedDims {
		t.Errorf("provenance for %q = (%q, %d), want (%q, %d)", text, model, dims, fakeEmbedModel, fakeEmbedDims)
	}
}

// assertVectorAbsent requires one message's vector to be gone, naming
// label in the failure. Absence is asserted through the sql.ErrNoRows
// sentinel the store's Get contract pins, so a structural read error
// fails the test rather than passing it.
func assertVectorAbsent(t *testing.T, emb *store.BLOBEmbeddingsStore, id, label string) {
	t.Helper()
	if _, _, _, err := emb.Get(context.Background(), id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("%s: get embedding %s = %v, want sql.ErrNoRows", label, id, err)
	}
}

// embeddingsCount reports the built database's stored-vector count.
func embeddingsCount(t *testing.T, emb *store.BLOBEmbeddingsStore) int {
	t.Helper()
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	return count
}

// dropDayFileRecord rewrites the day file at rel — a DayFiles ledger
// key, raw-root-relative — without the lines whose record ts equals
// dropTS: the rewritten-file shape US4 scenario 2 builds its removal
// from. Kept lines pass through byte-for-byte and the file stays
// newline-terminated at the layout's permissions; dropping zero lines or
// emptying the file fails the test, because both mean the caller
// misaddressed the record.
func dropDayFileRecord(t *testing.T, f *Fixture, rel, dropTS string) {
	t.Helper()
	lines := readDayLines(t, f, rel)
	kept := make([]string, 0, len(lines))
	dropped := 0
	for i, line := range lines {
		if record := unmarshalLine(t, rel, i, line); record.TS == dropTS {
			dropped++
			continue
		}
		kept = append(kept, line)
	}
	if dropped == 0 {
		t.Fatalf("day file %s holds no record with ts %s to drop", rel, dropTS)
	}
	if len(kept) == 0 {
		t.Fatalf("day file %s would be emptied by dropping ts %s", rel, dropTS)
	}
	path := filepath.Join(f.RawRoot, filepath.FromSlash(rel))
	content := strings.Join(kept, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), rawrecord.FilePerm); err != nil {
		t.Fatalf("rewrite day file %s without ts %s: %v", rel, dropTS, err)
	}
}

// rewriteSidecar rewrites the fixture's build-state sidecar through the
// package's own writer, starting from the state currently on disk and
// letting mutate adjust the copy the writer consumes. It is how these
// tests construct recorded states production reaches by other roads: a
// normalization marker from a sanitize-version bump, an incomplete flag
// from a prior failed pass. The round trip through WriteBuildState — not
// a hand-written JSON document — keeps the surgery inside the state
// contract the builds consume.
func rewriteSidecar(t *testing.T, f *Fixture, mutate func(*WriteBuildStateOptions)) {
	t.Helper()
	state := readSidecar(t, f)
	opts := WriteBuildStateOptions{
		DB:                      f.DBPath,
		Mode:                    state.Mode,
		Files:                   state.Files,
		EmbeddingsModel:         state.EmbeddingsModel,
		EmbeddingsDimensions:    state.EmbeddingsDimensions,
		EmbeddingsNormalization: state.EmbeddingsNormalization,
		EmbeddingsIncomplete:    state.EmbeddingsIncomplete,
		EmbeddingsError:         state.EmbeddingsError,
		EmbeddingsUpdatedAt:     state.EmbeddingsUpdatedAt,
	}
	mutate(&opts)
	if _, err := WriteBuildState(opts); err != nil {
		t.Fatalf("rewrite build state %s: %v", f.DBPath, err)
	}
}

// messageTextsByID resolves every message row of the fixture's day files
// to its text, keyed by the embeddings store's id form — the bridge from
// a ranked hit or stored vector back to the text that produced it. Both
// builds of a comparison resolve through their own store, so row-id
// differences between a chain and a fresh rebuild never leak into the
// comparison.
func messageTextsByID(t *testing.T, f *Fixture, st *store.Store) map[string]string {
	t.Helper()
	texts := make(map[string]string)
	for _, bucket := range fixtureDayBuckets(t, f) {
		rows, err := st.MessagesInDay(bucket[0], bucket[1])
		if err != nil {
			t.Fatalf("messages in day %s/%s: %v", bucket[0], bucket[1], err)
		}
		for _, row := range rows {
			texts[idOfRow(row)] = row.Text
		}
	}
	return texts
}

// vectorsByText snapshots the built database's embedding set keyed by
// message text, through the serving path's own Scan and Get primitives —
// the membership-and-content view two builds over the same raw/ history
// must agree on (FR-005, FR-016).
func vectorsByText(t *testing.T, f *Fixture, st *store.Store, emb *store.BLOBEmbeddingsStore) map[string][]float32 {
	t.Helper()
	texts := messageTextsByID(t, f, st)
	collected := collectEmbeddings(t, emb, f.ConvA, f.ConvB, f.ConvC)
	set := make(map[string][]float32, len(collected))
	for id, row := range collected {
		text, ok := texts[id]
		if !ok {
			t.Fatalf("stored vector %s resolves to no message row", id)
		}
		set[text] = row.vec
	}
	return set
}

// assertEmbeddingSetsEqual requires two text-keyed embedding sets to
// agree on membership and on every vector, element-wise and exactly —
// the fake's deterministic output makes equality the assertion, not a
// tolerance.
func assertEmbeddingSetsEqual(t *testing.T, got, want map[string][]float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("embedding set holds %d texts, want %d", len(got), len(want))
	}
	for text, wantVec := range want {
		gotVec, ok := got[text]
		if !ok {
			t.Errorf("embedding set is missing the vector for %q", text)
			continue
		}
		if !vectorsEqual(gotVec, wantVec) {
			t.Errorf("vector for %q differs between the two builds", text)
		}
	}
}

// rankedHit is one ranked semantic-search result resolved to the text
// that produced its vector, with the score the scan computed.
type rankedHit struct {
	text  string
	score float64
}

// rankedHitsByText ranks the built database's vectors against probe and
// resolves every hit to its text — the ordering a semantic_search query
// would serve, compared without an MCP server because the store's Scan +
// cosine are exactly the primitives the tool calls.
func rankedHitsByText(t *testing.T, f *Fixture, st *store.Store, emb *store.BLOBEmbeddingsStore, probe []float32) []rankedHit {
	t.Helper()
	texts := messageTextsByID(t, f, st)
	hits := rankEmbeddings(t, emb, probe, f.ConvA, f.ConvB, f.ConvC)
	resolved := make([]rankedHit, 0, len(hits))
	for _, hit := range hits {
		text, ok := texts[hit.MessageID]
		if !ok {
			t.Fatalf("ranked hit %s resolves to no message row", hit.MessageID)
		}
		resolved = append(resolved, rankedHit{text: text, score: hit.Score})
	}
	return resolved
}

// assertRankedHitsEqual requires two ranked orderings to agree on every
// position's text and score. Identical vector sets scored against the
// same probe run identical arithmetic, so exact equality is the
// assertion.
func assertRankedHitsEqual(t *testing.T, got, want []rankedHit) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("ranking holds %d hits, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].text != want[i].text {
			t.Errorf("rank %d resolved to %q, want %q", i+1, got[i].text, want[i].text)
		}
		if got[i].score != want[i].score {
			t.Errorf("rank %d (%q) scored %v, want %v", i+1, want[i].text, got[i].score, want[i].score)
		}
	}
}

// TestIncrementalEmbeddings_GrownDayFileEmbedsOnlyTheNewMessage pins US4
// scenario 1's per-message prior diff: after a full build of the seeded
// tree, appending one message to an existing day file and running an
// incremental build embeds exactly that message — one batch, one text —
// while the file's other live rows are verified present through the
// serving path and the tombstoned row keeps no vector. A bucket
// re-embed would cost three texts; the budget proves it does not happen.
func TestIncrementalEmbeddings_GrownDayFileEmbedsOnlyTheNewMessage(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	const (
		grownTS        = "1796126400.000600"
		grownText      = "kilo: grown onto the second day"
		grownCollected = "2026-12-01T12:00:30Z"
	)
	record := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             grownTS,
		User:           f.UserBob,
		Text:           grownText,
		CollectedAt:    grownCollected,
	})
	if err := f.Append(record); err != nil {
		t.Fatalf("append the grown message: %v", err)
	}

	callsBefore, textsBefore := fake.stats()
	result := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result for a changed day file")
	}
	if result.Embeddings.Embedded != 1 {
		t.Errorf("embedded = %d, want 1 (exactly the grown message)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("incomplete = true with a healthy fake (error %q)", result.Embeddings.Error)
	}
	if calls, texts := fake.stats(); calls != callsBefore+1 || texts != textsBefore+1 {
		t.Errorf("embed budget: calls %d→%d, texts %d→%d, want +1 call and +1 text",
			callsBefore, calls, textsBefore, texts)
	}

	st, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 7 {
		t.Errorf("stored vectors = %d, want 7 (6 + the grown message)", got)
	}
	rows, err := st.MessagesInDay(f.ConvA, f.DayTwo)
	if err != nil {
		t.Fatalf("messages in day %s/%s: %v", f.ConvA, f.DayTwo, err)
	}
	if len(rows) != 4 {
		t.Fatalf("the grown day file's bucket holds %d rows, want 4 (parent, reply, tombstone, grown)", len(rows))
	}
	for _, row := range rows {
		switch row.TS {
		case f.ParentTS:
			assertVectorMatches(t, emb, idOfRow(row), f.ParentText)
		case f.ReplyTS:
			assertVectorMatches(t, emb, idOfRow(row), f.ReplyText)
		case f.TombstoneTS:
			assertVectorAbsent(t, emb, idOfRow(row), "the seeded tombstoned row")
		case grownTS:
			assertVectorMatches(t, emb, idOfRow(row), grownText)
		default:
			t.Errorf("unexpected row ts %q in the grown day file's bucket", row.TS)
		}
	}
}

// TestIncrementalEmbeddings_RewrittenFilePrunesRemovedMessageVector pins
// US4 scenario 2 through the enabled path: after a full build, rewriting
// a day file to drop one message and running an incremental build
// removes that message's vector from the database while the file's
// surviving rows keep theirs, and the build embeds nothing — the removed
// message is a prune, not a re-embed. The additive messages table keeps
// the dropped message's row, so the assertion is specifically that its
// vector is gone while the row lives on vectorless.
func TestIncrementalEmbeddings_RewrittenFilePrunesRemovedMessageVector(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	st, emb := openBuiltEmbeddings(t, f)
	alphaID := dayRowID(t, st, f.ConvA, f.DayOne, f.PlainTS)
	editedID := dayRowID(t, st, f.ConvA, f.DayOne, f.EditedTS)
	assertVectorMatches(t, emb, alphaID, f.PlainText)
	assertVectorMatches(t, emb, editedID, f.EditedFinalText)

	dropDayFileRecord(t, f, "T07FIXA/C07FIXA/2026/11/30.jsonl", f.PlainTS)

	callsBefore, textsBefore := fake.stats()
	result := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result for a rewritten day file")
	}
	if result.Embeddings.Embedded != 0 {
		t.Errorf("embedded = %d, want 0 (the rewrite is a prune, not a re-embed)", result.Embeddings.Embedded)
	}
	if calls, texts := fake.stats(); calls != callsBefore || texts != textsBefore {
		t.Errorf("embed budget: calls %d→%d, texts %d→%d, want no change (nothing to embed)",
			callsBefore, calls, textsBefore, texts)
	}
	_, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 5 {
		t.Errorf("stored vectors = %d, want 5 (6 − the removed message)", got)
	}
	assertVectorAbsent(t, emb, alphaID, "the message the rewritten file dropped")
	assertVectorMatches(t, emb, editedID, f.EditedFinalText)

	state := readSidecar(t, f)
	if state.EmbeddingsIncomplete {
		t.Errorf("sidecar incomplete = true, want false (the pass completed)")
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("sidecar group = (%q, %d), want (%q, %d)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
}

// TestIncrementalEmbeddings_ChainMatchesFullRebuild pins US4 scenario 3,
// SC-007, and FR-005's parity rule: an incremental chain — a full build
// of the seed, then a wave carrying an edited revision, a message grown
// onto an existing day file, and a message on a fresh day; then a
// tombstone for the grown message; then a no-change build — converges to
// exactly a fresh full rebuild's embedding set over the same raw/
// history: the same vector count, the same vector for every text, and
// the same ranked ordering for a fixed query. Along the way the chain
// pins the edited row carrying its winning revision's vector, the
// tombstoned row's vector pruned, and the no-change build costing zero
// embed calls and zero vector writes.
func TestIncrementalEmbeddings_ChainMatchesFullRebuild(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	const (
		editText       = "alpha re-edited: the queue grew overnight"
		editCollected  = "2026-11-30T11:00:30Z"
		grownTS        = "1796126400.000600"
		grownText      = "kilo: grown onto the second day"
		grownCollected = "2026-12-01T12:00:30Z"
		grownTombAt    = "2026-12-01T13:00:30Z"
		freshTS        = "1796288400.000100"
		freshText      = "lima: the day after the dataset"
		freshCollected = "2026-12-03T10:00:30Z"
	)
	edited := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             f.PlainTS,
		User:           f.UserAlice,
		Text:           editText,
		CollectedAt:    editCollected,
	})
	grown := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             grownTS,
		User:           f.UserBob,
		Text:           grownText,
		CollectedAt:    grownCollected,
	})
	fresh := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             freshTS,
		User:           f.UserAlice,
		Text:           freshText,
		CollectedAt:    freshCollected,
	})
	for _, record := range []rawrecord.MessageRecord{edited, grown, fresh} {
		if err := f.Append(record); err != nil {
			t.Fatalf("append the chain's first wave (%s): %v", record.TS, err)
		}
	}

	// Increment 1: exactly the three changed texts embed — the edited
	// revision (its prior text no longer matches), the grown message,
	// and the fresh day's message — for six prior vectors plus two new
	// ones; the edit replaces the plain message's vector in place.
	result := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if result.Embeddings == nil {
		t.Fatalf("increment 1: no embedding pass for a changed tree")
	}
	if result.Embeddings.Embedded != 3 {
		t.Errorf("increment 1: embedded %d messages, want 3 (the edit, the grown message, the fresh day's)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("increment 1: incomplete = true with a healthy fake (error %q)", result.Embeddings.Error)
	}
	st, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 8 {
		t.Errorf("increment 1: stored vectors = %d, want 8", got)
	}
	// The edited row carries its winning revision's vector — the text
	// the revision upsert settled on, never the superseded first take.
	assertVectorMatches(t, emb, dayRowID(t, st, f.ConvA, f.DayOne, f.PlainTS), editText)
	grownID := dayRowID(t, st, f.ConvA, f.DayTwo, grownTS)

	// Increment 2: a tombstone arrives for the grown message, flipping
	// its row deleted. The pass prunes its vector and embeds nothing.
	tombstone := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             grownTS,
		User:           f.UserBob,
		Deleted:        true,
		CollectedAt:    grownTombAt,
	})
	if err := f.Append(tombstone); err != nil {
		t.Fatalf("append the grown message's tombstone: %v", err)
	}
	result = incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if result.Embeddings == nil {
		t.Fatalf("increment 2: no embedding pass for a changed tree")
	}
	if result.Embeddings.Embedded != 0 {
		t.Errorf("increment 2: embedded %d messages, want 0 (only a prune)", result.Embeddings.Embedded)
	}
	_, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 7 {
		t.Errorf("increment 2: stored vectors = %d, want 7 (8 − the tombstoned message)", got)
	}
	assertVectorAbsent(t, emb, grownID, "the tombstoned grown message")

	// Increment 3: nothing changed — zero embed calls, zero vector
	// writes, the vector set carried verbatim.
	callsBefore, textsBefore := fake.stats()
	result = incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if calls, texts := fake.stats(); calls != callsBefore || texts != textsBefore {
		t.Errorf("increment 3 (no change): embed calls %d→%d, texts %d→%d, want no change",
			callsBefore, calls, textsBefore, texts)
	}
	if result.Embeddings != nil {
		t.Errorf("increment 3 (no change): embedding pass ran: %+v, want no pass", result.Embeddings)
	}
	if result.Fallback {
		t.Fatalf("increment 3 (no change): fell back to a full rebuild")
	}

	// The chain's converged state, captured through the serving path.
	chainSt, chainEmb := openBuiltEmbeddings(t, f)
	chainCount := embeddingsCount(t, chainEmb)
	if chainCount != 7 {
		t.Fatalf("the chain stored %d vectors, want 7 live messages", chainCount)
	}
	chainVectors := vectorsByText(t, f, chainSt, chainEmb)
	probe := normalizedDeterministicVector(f.ParentText, fakeEmbedDims)
	chainRanking := rankedHitsByText(t, f, chainSt, chainEmb, probe)
	if len(chainRanking) != 7 {
		t.Fatalf("the chain's ranking holds %d hits, want 7", len(chainRanking))
	}

	// A fresh full rebuild of the same tree must reproduce exactly that
	// set and ordering (SC-007).
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	rebuiltSt, rebuiltEmb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, rebuiltEmb); got != chainCount {
		t.Errorf("full rebuild stored %d vectors, want the chain's %d", got, chainCount)
	}
	assertEmbeddingSetsEqual(t, vectorsByText(t, f, rebuiltSt, rebuiltEmb), chainVectors)
	assertRankedHitsEqual(t, rankedHitsByText(t, f, rebuiltSt, rebuiltEmb, probe), chainRanking)
}

// TestIncrementalEmbeddings_DisabledBuildWipesChangedBucketAndBackfillsOnReEnable
// pins FR-005's disabled path (spec-review iteration-2 finding 8): with
// embeddings disabled, an incremental build over a changed day file
// wipes that file's whole conversation-and-day bucket — there is no
// configured dimensionality to diff through, so a rewritten file's stale
// vectors must not stay searchable — while unchanged buckets keep their
// vectors and the sidecar records the gap: embeddingsIncomplete with the
// model, dimensions, and normalization carried forward. Re-enabling with
// no further tree change runs the backfill scan, which re-embeds exactly
// the wiped rows plus the message that arrived while disabled, and the
// sidecar self-heals complete.
func TestIncrementalEmbeddings_DisabledBuildWipesChangedBucketAndBackfillsOnReEnable(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	const (
		grownTS        = "1796126400.000600"
		grownText      = "kilo: grown while embeddings were off"
		grownCollected = "2026-12-01T12:00:30Z"
	)
	record := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             grownTS,
		User:           f.UserBob,
		Text:           grownText,
		CollectedAt:    grownCollected,
	})
	if err := f.Append(record); err != nil {
		t.Fatalf("append the message grown while disabled: %v", err)
	}

	result := incrementalBuildWithoutEmbeddings(t, f)
	if result.Embeddings != nil {
		t.Errorf("disabled build reported an embedding pass: %+v, want none", result.Embeddings)
	}
	if result.Fallback {
		t.Fatalf("disabled build fell back to a full rebuild")
	}

	st, emb := openBuiltEmbeddings(t, f)
	alphaID := dayRowID(t, st, f.ConvA, f.DayOne, f.PlainTS)
	parentID := dayRowID(t, st, f.ConvA, f.DayTwo, f.ParentTS)
	replyID := dayRowID(t, st, f.ConvA, f.DayTwo, f.ReplyTS)
	golfID := dayRowID(t, st, f.ConvB, f.DayTwo, f.ConvBTS)
	hotelID := dayRowID(t, st, f.ConvC, f.DayThree, f.ConvCTS)
	grownID := dayRowID(t, st, f.ConvA, f.DayTwo, grownTS)
	if got := embeddingsCount(t, emb); got != 4 {
		t.Errorf("after the disabled build: stored vectors = %d, want 4 (the changed bucket's two wiped, the rest intact)", got)
	}
	assertVectorAbsent(t, emb, parentID, "the changed bucket's parent")
	assertVectorAbsent(t, emb, replyID, "the changed bucket's reply")
	assertVectorMatches(t, emb, alphaID, f.PlainText)
	assertVectorMatches(t, emb, golfID, f.ConvBText)
	assertVectorMatches(t, emb, hotelID, f.ConvCText)

	state := readSidecar(t, f)
	if !state.EmbeddingsIncomplete {
		t.Error("disabled build left the sidecar complete, want embeddingsIncomplete marking the wiped bucket")
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("carried group = (%q, %d), want (%q, %d)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
	if state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("carried normalization = %q, want %q", state.EmbeddingsNormalization, sanitize.Version)
	}
	if state.EmbeddingsError == "" {
		t.Error("carried embeddings error is empty, want a content-free cause")
	}

	// Re-enabling with no further tree change runs the backfill scan
	// over the carried, vectorless rows: the two wiped vectors plus the
	// message that arrived while disabled.
	callsBefore, textsBefore := fake.stats()
	inc := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if inc.Fallback {
		t.Fatalf("re-enabled build fell back to a full rebuild, want the backfill scan")
	}
	if inc.Embeddings == nil {
		t.Fatalf("re-enabled build ran no embedding pass, want the backfill")
	}
	if inc.Embeddings.Embedded != 3 {
		t.Errorf("re-enabled build embedded %d messages, want 3 (the wiped pair and the grown message)", inc.Embeddings.Embedded)
	}
	if inc.Embeddings.Incomplete {
		t.Errorf("re-enabled backfill incomplete = true (error %q)", inc.Embeddings.Error)
	}
	if calls, texts := fake.stats(); calls != callsBefore+1 || texts != textsBefore+3 {
		t.Errorf("re-enabled embed budget: calls %d→%d, texts %d→%d, want +1 call and +3 texts",
			callsBefore, calls, textsBefore, texts)
	}
	_, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 7 {
		t.Errorf("after the re-enabled build: stored vectors = %d, want 7", got)
	}
	assertVectorMatches(t, emb, parentID, f.ParentText)
	assertVectorMatches(t, emb, replyID, f.ReplyText)
	assertVectorMatches(t, emb, grownID, grownText)

	state = readSidecar(t, f)
	if state.EmbeddingsIncomplete {
		t.Error("sidecar incomplete = true after the backfill, want the self-healed complete group")
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims || state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("healed group = (%q, %d, %q), want (%q, %d, %q)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, state.EmbeddingsNormalization,
			fakeEmbedModel, fakeEmbedDims, sanitize.Version)
	}
}

// TestIncrementalEmbeddings_DisabledBuildPrunesRemovedVectorWithoutResurrect
// pins FR-005's removal clause on the disabled path and the backfill
// scan's carried filter: with embeddings disabled, an incremental build
// over a day file rewritten to drop a message still deletes that
// message's vector (through the whole-bucket wipe), and when embeddings
// are re-enabled the backfill scan sees the dropped message's live,
// vectorless row but does not resurrect it — no current day file carries
// the message, so it is not backfill work. Only the rows the file still
// carries come back.
func TestIncrementalEmbeddings_DisabledBuildPrunesRemovedVectorWithoutResurrect(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	st, emb := openBuiltEmbeddings(t, f)
	alphaID := dayRowID(t, st, f.ConvA, f.DayOne, f.PlainTS)
	editedID := dayRowID(t, st, f.ConvA, f.DayOne, f.EditedTS)
	assertVectorMatches(t, emb, alphaID, f.PlainText)
	assertVectorMatches(t, emb, editedID, f.EditedFinalText)

	dropDayFileRecord(t, f, "T07FIXA/C07FIXA/2026/11/30.jsonl", f.PlainTS)

	result := incrementalBuildWithoutEmbeddings(t, f)
	if result.Embeddings != nil {
		t.Errorf("disabled build reported an embedding pass: %+v, want none", result.Embeddings)
	}
	_, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 4 {
		t.Errorf("after the disabled build: stored vectors = %d, want 4 (the rewritten bucket wiped, the rest intact)", got)
	}
	assertVectorAbsent(t, emb, alphaID, "the message removed from raw/ while disabled")
	assertVectorAbsent(t, emb, editedID, "the rewritten bucket's surviving message (wiped with the bucket)")
	if state := readSidecar(t, f); !state.EmbeddingsIncomplete {
		t.Error("disabled build left the sidecar complete, want embeddingsIncomplete marking the wiped bucket")
	}

	inc := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if inc.Embeddings == nil {
		t.Fatalf("re-enabled build ran no embedding pass, want the backfill")
	}
	if inc.Embeddings.Embedded != 1 {
		t.Errorf("re-enabled build embedded %d messages, want 1 (only the row the file still carries)", inc.Embeddings.Embedded)
	}
	_, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 5 {
		t.Errorf("after the re-enabled build: stored vectors = %d, want 5", got)
	}
	assertVectorAbsent(t, emb, alphaID, "the removed message after the backfill (not resurrected)")
	assertVectorMatches(t, emb, editedID, f.EditedFinalText)
	if state := readSidecar(t, f); state.EmbeddingsIncomplete {
		t.Error("sidecar incomplete = true after the backfill, want the self-healed complete group")
	}
}

// TestIncrementalEmbeddings_ConfigDriftFallsBackToFullRebuild pins
// FR-013's drift detection on the incremental path: when the sidecar's
// recorded embeddings group disagrees with the configured pass — the
// model, the dimensions, or the normalization marker — the build cannot
// reconcile the stored vectors incrementally and MUST run the
// full-rebuild fallback, re-deriving every vector under the new
// configuration and recording the fresh ModeFull group. An empty
// recorded group is not drift, so the healthy build's complete group is
// asserted first (TC-006: one table, three drift axes).
func TestIncrementalEmbeddings_ConfigDriftFallsBackToFullRebuild(t *testing.T) {
	cases := []struct {
		name      string
		prepare   func(t *testing.T, f *Fixture) *EmbeddingsOptions
		wantModel string
		wantDims  int
	}{
		{
			name: "model drift",
			prepare: func(t *testing.T, f *Fixture) *EmbeddingsOptions {
				opts := fixtureEmbeddings(newFakeEmbedder(fakeEmbedDims))
				opts.Model = "fake-embedding-drifted"
				return opts
			},
			wantModel: "fake-embedding-drifted",
			wantDims:  fakeEmbedDims,
		},
		{
			name: "dimensions drift",
			prepare: func(t *testing.T, f *Fixture) *EmbeddingsOptions {
				drifted := fakeEmbedDims + 1
				opts := fixtureEmbeddings(newFakeEmbedder(drifted))
				opts.Dimensions = drifted
				return opts
			},
			wantModel: fakeEmbedModel,
			wantDims:  fakeEmbedDims + 1,
		},
		{
			name: "normalization drift",
			prepare: func(t *testing.T, f *Fixture) *EmbeddingsOptions {
				rewriteSidecar(t, f, func(o *WriteBuildStateOptions) {
					o.EmbeddingsNormalization = "sanitize-v0"
				})
				return fixtureEmbeddings(newFakeEmbedder(fakeEmbedDims))
			},
			wantModel: fakeEmbedModel,
			wantDims:  fakeEmbedDims,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSeededFixture(t)
			fake := newFakeEmbedder(fakeEmbedDims)
			fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

			if state := readSidecar(t, f); state.EmbeddingsIncomplete ||
				state.EmbeddingsModel != fakeEmbedModel ||
				state.EmbeddingsDimensions != fakeEmbedDims ||
				state.EmbeddingsNormalization != sanitize.Version {
				t.Fatalf("healthy build recorded group (%q, %d, %q, incomplete %t), want a complete group under (%q, %d, %q)",
					state.EmbeddingsModel, state.EmbeddingsDimensions, state.EmbeddingsNormalization, state.EmbeddingsIncomplete,
					fakeEmbedModel, fakeEmbedDims, sanitize.Version)
			}

			result := incrementalBuildWithEmbeddings(t, f, tc.prepare(t, f))

			if !result.Fallback {
				t.Fatalf("drifted configuration built incrementally, want the full-rebuild fallback")
			}
			if result.Full == nil {
				t.Fatalf("fallback result carries no Full outcome")
			}
			if result.Embeddings != nil {
				t.Errorf("fallback path reported an incremental embedding pass: %+v, want none", result.Embeddings)
			}
			if result.Full.Embeddings == nil || result.Full.Embeddings.Incomplete {
				t.Errorf("fallback rebuild's embedding pass: %+v, want a complete re-derivation", result.Full.Embeddings)
			}
			if result.Full.Embeddings.Embedded != 6 {
				t.Errorf("fallback re-embedded %d messages, want all 6 live ones", result.Full.Embeddings.Embedded)
			}

			state := readSidecar(t, f)
			if state.Mode != ModeFull {
				t.Errorf("post-fallback sidecar mode = %q, want %q", state.Mode, ModeFull)
			}
			if state.EmbeddingsModel != tc.wantModel || state.EmbeddingsDimensions != tc.wantDims {
				t.Errorf("post-fallback group = (%q, %d), want (%q, %d)",
					state.EmbeddingsModel, state.EmbeddingsDimensions, tc.wantModel, tc.wantDims)
			}
			if state.EmbeddingsNormalization != sanitize.Version {
				t.Errorf("post-fallback normalization = %q, want the compiled-in %q", state.EmbeddingsNormalization, sanitize.Version)
			}
			if state.EmbeddingsIncomplete {
				t.Error("post-fallback sidecar is incomplete, want the re-derivation complete")
			}

			_, emb := openBuiltEmbeddingsAtDims(t, f, tc.wantDims)
			if got := embeddingsCount(t, emb); got != 6 {
				t.Errorf("post-fallback vectors = %d, want all 6 live messages re-derived", got)
			}
			if tc.wantDims == fakeEmbedDims {
				for id, row := range collectEmbeddings(t, emb, f.ConvA, f.ConvB, f.ConvC) {
					if row.model != tc.wantModel || row.dims != tc.wantDims {
						t.Errorf("vector %s provenance = (%q, %d), want (%q, %d)", id, row.model, row.dims, tc.wantModel, tc.wantDims)
					}
				}
			}
		})
	}
}

// TestIncrementalEmbeddings_BackfillsAfterPartialBuild pins US3
// scenario 4 and SC-007's recovery half: a full build with the endpoint
// dead succeeds (exit 0 — the helper fatals on any build error), stores
// the message tables intact, stores no vectors, and records the
// incomplete group; then an incremental build with the endpoint healthy
// — over an unchanged tree, the recovery build's normal shape — runs the
// no-change path's backfill scan, embeds every live message, and heals
// the sidecar; and a subsequent ranked query finds the backfilled
// vectors, with the probe's own text on top.
func TestIncrementalEmbeddings_BackfillsAfterPartialBuild(t *testing.T) {
	f := newSeededFixture(t)
	dead := &unreachableEmbedder{cause: errors.New("connection refused")}

	result := fullBuildWithEmbeddings(t, f, &EmbeddingsOptions{
		Embedder:   dead,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
	})
	if result.Embeddings == nil || !result.Embeddings.Incomplete {
		t.Fatalf("dead-endpoint build: pass outcome %+v, want an incomplete pass", result.Embeddings)
	}
	if result.Embeddings.Error == "" {
		t.Error("dead-endpoint pass carried no content-free cause, want one")
	}
	assertSeededMessagesIntact(t, f)

	_, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 0 {
		t.Fatalf("dead-endpoint build stored %d vectors, want 0", got)
	}
	state := readSidecar(t, f)
	if !state.EmbeddingsIncomplete {
		t.Error("dead-endpoint sidecar is complete, want embeddingsIncomplete")
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims || state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("dead-endpoint group = (%q, %d, %q), want (%q, %d, %q)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, state.EmbeddingsNormalization,
			fakeEmbedModel, fakeEmbedDims, sanitize.Version)
	}

	fake := newFakeEmbedder(fakeEmbedDims)
	inc := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	if inc.Fallback {
		t.Fatalf("recovery build fell back to a full rebuild, want the backfill scan")
	}
	if inc.Embeddings == nil {
		t.Fatalf("recovery build ran no embedding pass, want the backfill on the no-change path")
	}
	if inc.Embeddings.Embedded != 6 {
		t.Errorf("recovery backfill embedded %d messages, want all 6 live ones", inc.Embeddings.Embedded)
	}
	if inc.Embeddings.Incomplete {
		t.Errorf("recovery backfill incomplete = true (error %q)", inc.Embeddings.Error)
	}
	if _, texts := fake.stats(); texts != 6 {
		t.Errorf("recovery backfill received %d texts, want 6", texts)
	}
	st, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 6 {
		t.Errorf("after the recovery build: stored vectors = %d, want 6", got)
	}
	assertVectorMatches(t, emb, dayRowID(t, st, f.ConvA, f.DayTwo, f.ParentTS), f.ParentText)
	state = readSidecar(t, f)
	if state.EmbeddingsIncomplete {
		t.Error("sidecar incomplete = true after the recovery build, want the self-healed complete group")
	}

	// The subsequent ranked query finds them: the probe built from the
	// parent's text ranks the parent first, and every live message is
	// reachable.
	probe := normalizedDeterministicVector(f.ParentText, fakeEmbedDims)
	hits := rankedHitsByText(t, f, st, emb, probe)
	if len(hits) != 6 {
		t.Fatalf("ranked query holds %d hits, want all 6 live messages", len(hits))
	}
	if hits[0].text != f.ParentText {
		t.Errorf("top hit is %q, want the probe's own text %q", hits[0].text, f.ParentText)
	}
	if hits[0].score <= 0.99 {
		t.Errorf("top hit scored %v against its own text's probe, want ~1", hits[0].score)
	}
}

// TestIncrementalEmbeddings_NoWorkBackfillSelfHealsSidecar pins the
// backfill scan's zero-work shape: a sidecar that records an incomplete
// pass over a store with nothing actually missing still triggers the
// scan on the next enabled build, and the pass over zero messages —
// valid and complete by contract — must heal the marker rather than
// wedge the archive in permanent-incomplete. Nothing embeds and nothing
// changes in the vector set.
func TestIncrementalEmbeddings_NoWorkBackfillSelfHealsSidecar(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	rewriteSidecar(t, f, func(o *WriteBuildStateOptions) {
		o.EmbeddingsIncomplete = true
		o.EmbeddingsError = "prior pass incomplete (injected for the test)"
	})

	callsBefore, textsBefore := fake.stats()
	inc := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	if inc.Fallback {
		t.Fatalf("no-work backfill fell back to a full rebuild")
	}
	if inc.Embeddings == nil {
		t.Fatalf("no-work backfill ran no embedding pass, want the scan's zero-work pass")
	}
	if inc.Embeddings.Embedded != 0 {
		t.Errorf("no-work backfill embedded %d messages, want 0", inc.Embeddings.Embedded)
	}
	if inc.Embeddings.Incomplete {
		t.Errorf("no-work backfill incomplete = true (error %q), want the healed complete group", inc.Embeddings.Error)
	}
	if calls, texts := fake.stats(); calls != callsBefore || texts != textsBefore {
		t.Errorf("no-work backfill embed budget: calls %d→%d, texts %d→%d, want no change",
			callsBefore, calls, textsBefore, texts)
	}
	_, emb := openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != 6 {
		t.Errorf("stored vectors = %d, want 6 (unchanged)", got)
	}
	state := readSidecar(t, f)
	if state.EmbeddingsIncomplete {
		t.Error("sidecar incomplete = true after the no-work backfill, want the healed complete group")
	}
	if state.EmbeddingsError != "" {
		t.Errorf("sidecar embeddings error = %q, want empty after the heal", state.EmbeddingsError)
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims || state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("healed group = (%q, %d, %q), want (%q, %d, %q)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, state.EmbeddingsNormalization,
			fakeEmbedModel, fakeEmbedDims, sanitize.Version)
	}
}

// TestIncrementalEmbeddings_DeleteAndRebuildReproducesEmbeddingSet pins
// FR-016: deleting slack.db and its build-state sidecar — through
// deleteLiveDatabase, which also removes the WAL pair and verifies the
// target directory is genuinely empty — and running a full rebuild over
// the same raw/ tree reproduces the identical embedding set: the same
// count, the same vector for every text, and the same ranked ordering
// for a fixed query. The history under test is grown through the real
// pipeline — a full build, then an incremental build carrying an edited
// revision and a fresh day — so the pre-deletion database is the
// pipeline's product, not only a seed-shaped one. Rebuilding costs no
// re-collection of raw/.
func TestIncrementalEmbeddings_DeleteAndRebuildReproducesEmbeddingSet(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	const (
		editText       = "alpha re-edited: the queue grew overnight"
		editCollected  = "2026-11-30T11:00:30Z"
		freshTS        = "1796288400.000100"
		freshText      = "lima: the day after the dataset"
		freshCollected = "2026-12-03T10:00:30Z"
	)
	edited := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             f.PlainTS,
		User:           f.UserAlice,
		Text:           editText,
		CollectedAt:    editCollected,
	})
	fresh := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             freshTS,
		User:           f.UserAlice,
		Text:           freshText,
		CollectedAt:    freshCollected,
	})
	for _, record := range []rawrecord.MessageRecord{edited, fresh} {
		if err := f.Append(record); err != nil {
			t.Fatalf("append the grown history (%s): %v", record.TS, err)
		}
	}
	incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	st, emb := openBuiltEmbeddings(t, f)
	priorCount := embeddingsCount(t, emb)
	if priorCount != 7 {
		t.Fatalf("the grown history stored %d vectors, want 7 live messages", priorCount)
	}
	priorVectors := vectorsByText(t, f, st, emb)
	probe := normalizedDeterministicVector(f.ParentText, fakeEmbedDims)
	priorRanking := rankedHitsByText(t, f, st, emb, probe)

	deleteLiveDatabase(t, f)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	st, emb = openBuiltEmbeddings(t, f)
	if got := embeddingsCount(t, emb); got != priorCount {
		t.Errorf("rebuilt vectors = %d, want the prior %d", got, priorCount)
	}
	assertEmbeddingSetsEqual(t, vectorsByText(t, f, st, emb), priorVectors)
	assertRankedHitsEqual(t, rankedHitsByText(t, f, st, emb, probe), priorRanking)
}
