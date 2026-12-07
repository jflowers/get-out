package build

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// The embedding integration tests of spec 009's User Story 1 (tasks T015
// and T016): a full rebuild embeds every stored message and stamps the
// sidecar's completeness group, a rebuild over the same tree reproduces
// the identical embedding set, an unchanged tree costs zero embed calls,
// and one new day file embeds exactly its own bucket. The Ollama side of
// every test is fakeEmbedder — the deterministic stand-in US1's
// independent test names — so the assertions are exact: N messages → N
// vectors, vectors matching the fake, and call budgets counted.

const (
	// fakeEmbedModel names the embedding model the test pass runs under;
	// it lands verbatim in every stored row and the sidecar.
	fakeEmbedModel = "fake-embedding-test"

	// fakeEmbedDims is the vector dimensionality the test pass enforces.
	fakeEmbedDims = 8
)

// fakeEmbedder is the deterministic Ollama stand-in (009 US1's independent
// test): every input text maps to a vector derived from its own bytes, so
// the same text always embeds to the same vector and two builds over the
// same tree produce identical embedding sets. It counts EmbedBatch calls
// and records every text it receives, so tests can pin FR-005's call
// budgets — an unchanged tree makes zero calls, one new day file makes
// exactly one batch. EmbedBatch is safe for concurrent use; the builds
// under test call it from one goroutine, but the counter is shared across
// a test's sequential builds and guarded anyway (CS-007).
type fakeEmbedder struct {
	mu    sync.Mutex
	dims  int
	calls int
	texts []string
}

// newFakeEmbedder returns a fake over dims-dimensional vectors.
func newFakeEmbedder(dims int) *fakeEmbedder {
	return &fakeEmbedder{dims: dims}
}

// EmbedBatch implements Embedder, returning one deterministic vector per
// input, in input order.
func (f *fakeEmbedder) EmbedBatch(_ context.Context, inputs []string) ([][]float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.texts = append(f.texts, inputs...)
	vecs := make([][]float32, len(inputs))
	for i, text := range inputs {
		vecs[i] = deterministicVector(text, f.dims)
	}
	return vecs, nil
}

// stats reports the number of EmbedBatch calls and total texts received.
func (f *fakeEmbedder) stats() (calls, texts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, len(f.texts)
}

// deterministicVector derives one stable, strictly positive vector from
// text: dimension i is seeded by the FNV-64a digest of the text plus the
// dimension index, so distinct texts diverge and equal texts agree in
// every dimension. Strictly positive elements guarantee a non-zero norm,
// which the store's L2 normalization requires.
func deterministicVector(text string, dims int) []float32 {
	vec := make([]float32, dims)
	for i := range vec {
		h := fnv.New64a()
		_, _ = h.Write([]byte(text))
		_, _ = h.Write([]byte{byte(i)})
		vec[i] = float32(h.Sum64()%251) + 1
	}
	return vec
}

// normalizedDeterministicVector returns deterministicVector in the exact
// form BLOBEmbeddingsStore persists: L2-normalized with a float64
// accumulator and cast per element, replicating the store's own
// arithmetic so the comparison is exact, not approximate.
func normalizedDeterministicVector(text string, dims int) []float32 {
	vec := deterministicVector(text, dims)
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	norm := math.Sqrt(sum)
	for i, v := range vec {
		vec[i] = float32(float64(v) / norm)
	}
	return vec
}

// fixtureEmbeddings returns the embedding options every build in this
// file runs under. BatchSize 4 sits below the seeded message count (6), so
// a full pass exercises multiple batches — the boundary the fail-whole
// semantics of the orchestrator guard.
func fixtureEmbeddings(fake *fakeEmbedder) *EmbeddingsOptions {
	return &EmbeddingsOptions{
		Embedder:   fake,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
	}
}

// fullBuildWithEmbeddings runs one full rebuild of the fixture's tree with
// the embedding pass enabled, failing the test on any build error. Warnings
// go to io.Discard: the tests assert outcomes, not warning prose.
func fullBuildWithEmbeddings(t *testing.T, f *Fixture, emb *EmbeddingsOptions) *FullResult {
	t.Helper()
	return fullBuildWithEmbeddingsWarn(t, f, emb, io.Discard)
}

// fullBuildWithEmbeddingsWarn runs one full rebuild with the embedding pass
// enabled, directing warnings to warn — the degradation tests' assertion
// surface — and failing the test on any build error. That no-error return is
// itself the FR-006 exit-0 assertion: a degraded build must succeed.
func fullBuildWithEmbeddingsWarn(t *testing.T, f *Fixture, emb *EmbeddingsOptions, warn io.Writer) *FullResult {
	t.Helper()
	result, err := Full(FullOptions{
		RawRoot:    f.RawRoot,
		DB:         f.DBPath,
		Warn:       warn,
		Embeddings: emb,
	})
	if err != nil {
		t.Fatalf("full rebuild with embeddings: %v", err)
	}
	return result
}

// incrementalBuildWithEmbeddings runs one incremental build with the
// embedding pass enabled, failing the test on any build error.
func incrementalBuildWithEmbeddings(t *testing.T, f *Fixture, emb *EmbeddingsOptions) *IncrementalResult {
	t.Helper()
	result, err := Incremental(IncrementalOptions{
		RawRoot:    f.RawRoot,
		DB:         f.DBPath,
		Warn:       io.Discard,
		Embeddings: emb,
	})
	if err != nil {
		t.Fatalf("incremental build with embeddings: %v", err)
	}
	return result
}

// openBuiltEmbeddings opens the fixture's built database read-only and
// wraps its embeddings store, closing both through t.Cleanup (TC-004: no
// test state outlives the test).
func openBuiltEmbeddings(t *testing.T, f *Fixture) (*store.Store, *store.BLOBEmbeddingsStore) {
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
	emb, err := store.NewBLOBEmbeddingsStore(st, fakeEmbedDims)
	if err != nil {
		t.Fatalf("construct embeddings store over %s: %v", f.DBPath, err)
	}
	return st, emb
}

// storedEmbedding is one collected vector row: the message id with the
// stored vector and its provenance.
type storedEmbedding struct {
	id    string
	vec   []float32
	model string
	dims  int
}

// collectEmbeddings reads every allowlisted stored vector through the
// serving path's own primitives — Scan for the id set (ties break by
// MessageID, so paging is deterministic), Get for each vector — returning
// rows keyed by message id. The zero query vector scores every row
// equally, which is fine here: the collection wants membership and
// content, not ranking.
func collectEmbeddings(t *testing.T, emb *store.BLOBEmbeddingsStore, allowlist ...string) map[string]storedEmbedding {
	t.Helper()
	collected := make(map[string]storedEmbedding)
	const page = 50
	for offset := 0; ; offset += page {
		hits, err := emb.Scan(context.Background(), allowlist, make([]float32, fakeEmbedDims), page, offset)
		if err != nil {
			t.Fatalf("scan embeddings: %v", err)
		}
		for _, hit := range hits {
			vec, model, dims, err := emb.Get(context.Background(), hit.MessageID)
			if err != nil {
				t.Fatalf("get embedding %s: %v", hit.MessageID, err)
			}
			collected[hit.MessageID] = storedEmbedding{id: hit.MessageID, vec: vec, model: model, dims: dims}
		}
		// Scan returns at most limit+1 rows — the page plus one probe —
		// so a full page means at least one more row may remain.
		if len(hits) <= page {
			return collected
		}
	}
}

// fixtureDayBuckets returns the seeded dataset's (conversation, day)
// buckets — every day file the fixture wrote, in ledger order.
func fixtureDayBuckets(t *testing.T, f *Fixture) [][2]string {
	t.Helper()
	buckets := make([][2]string, 0, len(f.DayFiles))
	for _, rel := range f.DayFiles {
		conversation, day, err := dayFileScope(rel)
		if err != nil {
			t.Fatalf("day file scope %s: %v", rel, err)
		}
		buckets = append(buckets, [2]string{conversation, day})
	}
	return buckets
}

// readSidecar returns the build-state sidecar of the fixture's database,
// failing the test when it cannot be read — after a successful build it
// always exists.
func readSidecar(t *testing.T, f *Fixture) *BuildState {
	t.Helper()
	state, err := ReadBuildState(ReadBuildStateOptions{DB: f.DBPath, Warn: io.Discard})
	if err != nil {
		t.Fatalf("read build state %s: %v", f.DBPath, err)
	}
	if state == nil {
		t.Fatalf("read build state %s: no sidecar after a successful build", f.DBPath)
	}
	return state
}

// TestFullEmbeddings_EmbedsEveryStoredMessage pins US1's acceptance
// scenario 1 and its independent test: with the pass enabled, a full
// rebuild of the seeded tree — 9 appended records resolving to 7 stored
// message rows, one of them a tombstone — embeds the 6 live messages,
// stores vectors that match the fake's normalized output exactly, never
// stores a vector for the deleted row, and stamps the sidecar's
// completeness group with the model, dimensions, and normalization
// marker the pass ran under (009 FR-002, data-model §4).
func TestFullEmbeddings_EmbedsEveryStoredMessage(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	result := fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result for an enabled pass")
	}
	if result.Embeddings.Embedded != 6 {
		t.Errorf("embedded = %d, want 6 (7 stored rows minus the deleted tombstone)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Skipped != 0 {
		t.Errorf("skipped = %d, want 0 (every seeded text carries content)", result.Embeddings.Skipped)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("incomplete = true with a healthy fake, want false (error %q)", result.Embeddings.Error)
	}

	st, emb := openBuiltEmbeddings(t, f)
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 6 {
		t.Errorf("stored vectors = %d, want 6", count)
	}

	// Every stored row's vector matches the fake's normalized output for
	// that row's text; the deleted row has no vector at all. The read-back
	// rows are the authority on ids and texts — the same authority the
	// embedding pass itself used.
	totalRows, liveRows := 0, 0
	for _, bucket := range fixtureDayBuckets(t, f) {
		rows, err := st.MessagesInDay(bucket[0], bucket[1])
		if err != nil {
			t.Fatalf("messages in day %s/%s: %v", bucket[0], bucket[1], err)
		}
		for _, row := range rows {
			totalRows++
			if row.Deleted {
				if _, _, _, err := emb.Get(context.Background(), idOfRow(row)); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("deleted row %s: get embedding err = %v, want sql.ErrNoRows", idOfRow(row), err)
				}
				continue
			}
			liveRows++
			vec, model, dims, err := emb.Get(context.Background(), idOfRow(row))
			if err != nil {
				t.Fatalf("get embedding %s: %v", idOfRow(row), err)
			}
			want := normalizedDeterministicVector(row.Text, fakeEmbedDims)
			if len(vec) != len(want) {
				t.Fatalf("row %s: vector dims = %d, want %d", idOfRow(row), len(vec), len(want))
			}
			for i := range want {
				if vec[i] != want[i] {
					t.Errorf("row %s: vector[%d] = %v, want %v (the fake's normalized output)", idOfRow(row), i, vec[i], want[i])
				}
			}
			if model != fakeEmbedModel {
				t.Errorf("row %s: model = %q, want %q", idOfRow(row), model, fakeEmbedModel)
			}
			if dims != fakeEmbedDims {
				t.Errorf("row %s: dims = %d, want %d", idOfRow(row), dims, fakeEmbedDims)
			}
		}
	}
	if totalRows != 7 || liveRows != 6 {
		t.Errorf("stored rows = %d total / %d live, want 7 total / 6 live", totalRows, liveRows)
	}

	state := readSidecar(t, f)
	if state.EmbeddingsModel != fakeEmbedModel {
		t.Errorf("sidecar embeddings model = %q, want %q", state.EmbeddingsModel, fakeEmbedModel)
	}
	if state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("sidecar embeddings dimensions = %d, want %d", state.EmbeddingsDimensions, fakeEmbedDims)
	}
	if state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("sidecar embeddings normalization = %q, want %q", state.EmbeddingsNormalization, sanitize.Version)
	}
	if state.EmbeddingsIncomplete {
		t.Errorf("sidecar embeddings incomplete = true, want false")
	}
}

// TestFullEmbeddings_RebuildReproducesIdenticalEmbeddingSet pins US1's
// "identical embedding sets" guarantee and T015's byte-equivalent rebuild
// check: two full rebuilds over byte-identical trees store the same
// vectors under the same ids with the same provenance, and rank a fixed
// query identically. The comparison is over the collected embedding sets
// — the durable content — because updated_at bookkeeping is per-build
// time, not content.
func TestFullEmbeddings_RebuildReproducesIdenticalEmbeddingSet(t *testing.T) {
	fOne := newSeededFixture(t)
	fTwo := newSeededFixture(t)
	fullBuildWithEmbeddings(t, fOne, fixtureEmbeddings(newFakeEmbedder(fakeEmbedDims)))
	fullBuildWithEmbeddings(t, fTwo, fixtureEmbeddings(newFakeEmbedder(fakeEmbedDims)))

	_, embOne := openBuiltEmbeddings(t, fOne)
	_, embTwo := openBuiltEmbeddings(t, fTwo)
	setOne := collectEmbeddings(t, embOne, fOne.ConvA, fOne.ConvB, fOne.ConvC)
	setTwo := collectEmbeddings(t, embTwo, fTwo.ConvA, fTwo.ConvB, fTwo.ConvC)

	if len(setOne) != 6 || len(setTwo) != 6 {
		t.Fatalf("embedding set sizes = %d and %d, want 6 and 6", len(setOne), len(setTwo))
	}
	for id, got := range setOne {
		want, ok := setTwo[id]
		if !ok {
			t.Errorf("rebuild lost message %s's vector", id)
			continue
		}
		if !vectorsEqual(got.vec, want.vec) {
			t.Errorf("message %s: rebuilt vector differs from the first build's", id)
		}
		if got.model != want.model || got.dims != want.dims {
			t.Errorf("message %s: provenance = (%q, %d), want (%q, %d)", id, got.model, got.dims, want.model, want.dims)
		}
	}

	// A fixed, non-zero query vector ranks both sets identically — the
	// property semantic_search's determinism rests on (US4 scenario 3).
	probe := deterministicVector("rebuild equivalence probe", fakeEmbedDims)
	rankOne := rankEmbeddings(t, embOne, probe, fOne.ConvA, fOne.ConvB, fOne.ConvC)
	rankTwo := rankEmbeddings(t, embTwo, probe, fTwo.ConvA, fTwo.ConvB, fTwo.ConvC)
	if len(rankOne) != len(rankTwo) {
		t.Fatalf("ranked result counts = %d and %d, want equal", len(rankOne), len(rankTwo))
	}
	for i := range rankOne {
		if rankOne[i].MessageID != rankTwo[i].MessageID || rankOne[i].Score != rankTwo[i].Score {
			t.Errorf("rank %d: (%s, %v) vs (%s, %v), want identical",
				i, rankOne[i].MessageID, rankOne[i].Score, rankTwo[i].MessageID, rankTwo[i].Score)
		}
	}
}

// The graceful-degradation tests of spec 009's User Story 3 (tasks T024
// and T028): Ollama down, or returning wrong-dimensionality vectors, must
// never fail the build. Two embedder stand-ins drive the failures — every
// assertion below runs through the real Full wiring, because the sidecar
// stamps and the message-table integrity FR-006 protects are observable
// only end to end.

// unreachableEmbedder is the dead-endpoint stand-in: every EmbedBatch
// fails with the fixed cause, counting calls so the tests can pin the
// pass's stop-at-first-failed-batch bound — a dead Ollama costs one
// batch's retry window, not one per remaining batch.
type unreachableEmbedder struct {
	cause error
	calls int
}

// EmbedBatch implements Embedder, always failing.
func (u *unreachableEmbedder) EmbedBatch(_ context.Context, _ []string) ([][]float32, error) {
	u.calls++
	return nil, u.cause
}

// dimsFlipEmbedder is the model-drift stand-in (009 research §9): calls
// before failFrom return correct-dimensionality vectors, and the
// failFrom-th call onward returns wrong-dimensionality ones, so a test can
// place the failure after a healthy batch and pin that the healthy batch's
// vectors persist while the failed batch's never store.
type dimsFlipEmbedder struct {
	wrongDims int
	failFrom  int
	calls     int
}

// EmbedBatch implements Embedder, deriving every vector from its own text
// through deterministicVector at the call's dimensionality.
func (d *dimsFlipEmbedder) EmbedBatch(_ context.Context, inputs []string) ([][]float32, error) {
	d.calls++
	dims := fakeEmbedDims
	if d.calls >= d.failFrom {
		dims = d.wrongDims
	}
	vecs := make([][]float32, len(inputs))
	for i, text := range inputs {
		vecs[i] = deterministicVector(text, dims)
	}
	return vecs, nil
}

// assertSeededMessagesIntact reads the seeded dataset back through the
// serving path's day buckets and asserts the message tables survived a
// degraded embedding pass unharmed: 7 stored rows, 6 live, one tombstone —
// the FR-006 guarantee that the non-embedding tables of a degraded build
// are exactly a healthy build's.
func assertSeededMessagesIntact(t *testing.T, f *Fixture) {
	t.Helper()
	st, _ := openBuiltEmbeddings(t, f)
	rows, live := 0, 0
	for _, bucket := range fixtureDayBuckets(t, f) {
		dayRows, err := st.MessagesInDay(bucket[0], bucket[1])
		if err != nil {
			t.Fatalf("messages in day %s/%s: %v", bucket[0], bucket[1], err)
		}
		rows += len(dayRows)
		for _, row := range dayRows {
			if !row.Deleted {
				live++
			}
		}
	}
	if rows != 7 || live != 6 {
		t.Errorf("message tables after a degraded pass: %d rows, %d live, want 7 rows and 6 live (the healthy build's shape)", rows, live)
	}
}

// TestFullEmbeddings_OllamaDownDegradesGracefully pins US3's acceptance
// scenario 1 and FR-006: a full rebuild whose every embed call fails —
// the endpoint refusing connections — still succeeds (exit 0), stores the
// message tables intact, stores no vectors, warns once naming the model
// and the content-free cause, and stamps the sidecar's embeddings group
// incomplete so the next build's backfill re-attempts the unembedded set.
func TestFullEmbeddings_OllamaDownDegradesGracefully(t *testing.T) {
	f := newSeededFixture(t)
	dead := &unreachableEmbedder{
		cause: errors.New(`ollama: Post "http://127.0.0.1:11434/api/embed": dial tcp 127.0.0.1:11434: connect: connection refused`),
	}

	var warn bytes.Buffer
	result := fullBuildWithEmbeddingsWarn(t, f, &EmbeddingsOptions{
		Embedder:   dead,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
	}, &warn)

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result with the pass enabled")
	}
	if result.Embeddings.Embedded != 0 {
		t.Errorf("embedded = %d, want 0 (no batch succeeded)", result.Embeddings.Embedded)
	}
	if !result.Embeddings.Incomplete {
		t.Error("incomplete = false, want true (the pass failed its batches)")
	}
	if !strings.Contains(result.Embeddings.Error, "connection refused") {
		t.Errorf("error = %q, want the embedder's content-free cause", result.Embeddings.Error)
	}
	if dead.calls != 1 {
		t.Errorf("embed calls = %d, want 1 (the pass stops at the first failed batch, bounding a dead endpoint to one retry window)", dead.calls)
	}

	// The degradation warning names the model and the cause, never message
	// text (FR-006's no-content rule).
	warning := warn.String()
	if !strings.Contains(warning, "embeddings: batch failed") {
		t.Errorf("warning %q does not name the failed embedding batch", warning)
	}
	if !strings.Contains(warning, fakeEmbedModel) {
		t.Errorf("warning %q does not name the model %q", warning, fakeEmbedModel)
	}
	if !strings.Contains(warning, "connection refused") {
		t.Errorf("warning %q does not carry the content-free cause", warning)
	}

	assertSeededMessagesIntact(t, f)

	_, emb := openBuiltEmbeddings(t, f)
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 0 {
		t.Errorf("stored vectors = %d, want 0 (the failed batch stored nothing)", count)
	}

	state := readSidecar(t, f)
	if !state.EmbeddingsIncomplete {
		t.Error("sidecar embeddings incomplete = false, want true")
	}
	if !strings.Contains(state.EmbeddingsError, "connection refused") {
		t.Errorf("sidecar embeddings error = %q, want the recorded cause", state.EmbeddingsError)
	}
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("sidecar embeddings group = (%q, %d), want (%q, %d)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
	if state.EmbeddingsNormalization != sanitize.Version {
		t.Errorf("sidecar embeddings normalization = %q, want %q", state.EmbeddingsNormalization, sanitize.Version)
	}
	if state.EmbeddingsUpdatedAt == nil {
		t.Error("sidecar embeddings updated_at is nil, want the degraded pass's stamp")
	}
}

// TestFullEmbeddings_DimensionMismatchSkipsBatchWithWarning pins the spec's
// dimension-mismatch edge case (research §9, task T028): a model whose
// vectors carry the wrong dimensionality fails its batch whole — no
// truncation, no padding, no partial vectors — while batches that
// committed before it persist. The build still succeeds, the sidecar
// records incomplete, and the warning names the model, the dimensionality
// mismatch, and the batch size.
func TestFullEmbeddings_DimensionMismatchSkipsBatchWithWarning(t *testing.T) {
	// Stage one: every call returns wrong-dimensionality vectors, so no
	// batch ever stores.
	f := newSeededFixture(t)
	allWrong := &dimsFlipEmbedder{wrongDims: 3, failFrom: 1}
	var warn bytes.Buffer
	result := fullBuildWithEmbeddingsWarn(t, f, &EmbeddingsOptions{
		Embedder:   allWrong,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
	}, &warn)

	if result.Embeddings.Embedded != 0 {
		t.Errorf("all-mismatch embedded = %d, want 0", result.Embeddings.Embedded)
	}
	if !result.Embeddings.Incomplete || !strings.Contains(result.Embeddings.Error, "dimensions, want 8") {
		t.Errorf("all-mismatch outcome = (incomplete %t, error %q), want the dimensionality mismatch recorded", result.Embeddings.Incomplete, result.Embeddings.Error)
	}
	if !strings.Contains(warn.String(), fakeEmbedModel) || !strings.Contains(warn.String(), "dimensions") {
		t.Errorf("all-mismatch warning %q does not name the model and the dimensionality mismatch", warn.String())
	}
	assertSeededMessagesIntact(t, f)
	_, emb := openBuiltEmbeddings(t, f)
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 0 {
		t.Errorf("all-mismatch stored vectors = %d, want 0", count)
	}

	// Stage two: the mismatch arrives on the second batch (the seeded six
	// live messages fill one batch of four plus a partial batch of two),
	// so the first batch's four vectors must persist — each exactly
	// fakeEmbedDims long, each the fake's normalized output for its own
	// text, no truncated or padded survivor — while the two messages of
	// the failed batch store nothing.
	fTwo := newSeededFixture(t)
	laterWrong := &dimsFlipEmbedder{wrongDims: 3, failFrom: 2}
	result = fullBuildWithEmbeddingsWarn(t, fTwo, &EmbeddingsOptions{
		Embedder:   laterWrong,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  4,
	}, io.Discard)

	if result.Embeddings.Embedded != 4 {
		t.Errorf("later-mismatch embedded = %d, want 4 (the first batch committed)", result.Embeddings.Embedded)
	}
	if !result.Embeddings.Incomplete {
		t.Error("later-mismatch incomplete = false, want true (the second batch failed)")
	}
	if laterWrong.calls != 2 {
		t.Errorf("later-mismatch embed calls = %d, want 2 (one healthy batch, one rejected)", laterWrong.calls)
	}
	assertSeededMessagesIntact(t, fTwo)

	st, embTwo := openBuiltEmbeddings(t, fTwo)
	stored := collectEmbeddings(t, embTwo, fTwo.ConvA, fTwo.ConvB, fTwo.ConvC)
	if len(stored) != 4 {
		t.Errorf("later-mismatch stored vectors = %d, want 4", len(stored))
	}
	withVector := make(map[string]bool)
	for _, bucket := range fixtureDayBuckets(t, fTwo) {
		dayRows, err := st.MessagesInDay(bucket[0], bucket[1])
		if err != nil {
			t.Fatalf("messages in day %s/%s: %v", bucket[0], bucket[1], err)
		}
		for _, row := range dayRows {
			if row.Deleted {
				continue
			}
			id := idOfRow(row)
			rowStored, ok := stored[id]
			if ok {
				withVector[id] = true
				if len(rowStored.vec) != fakeEmbedDims {
					t.Errorf("message %s stored a %d-dimension vector, want exactly %d — no truncation, no padding", id, len(rowStored.vec), fakeEmbedDims)
				}
				if want := normalizedDeterministicVector(row.Text, fakeEmbedDims); !vectorsEqual(rowStored.vec, want) {
					t.Errorf("message %s vector = %v, want the fake's normalized output for its own text %v", id, rowStored.vec, want)
				}
				if rowStored.model != fakeEmbedModel {
					t.Errorf("message %s provenance model = %q, want %q", id, rowStored.model, fakeEmbedModel)
				}
			}
		}
	}
	if len(withVector) != 4 {
		t.Errorf("live messages with vectors = %d, want 4", len(withVector))
	}

	state := readSidecar(t, fTwo)
	if !state.EmbeddingsIncomplete || !strings.Contains(state.EmbeddingsError, "dimensions, want 8") {
		t.Errorf("later-mismatch sidecar = (incomplete %t, error %q), want the dimensionality mismatch recorded", state.EmbeddingsIncomplete, state.EmbeddingsError)
	}
}

// TestIncrementalEmbeddings_NoChangeMakesZeroEmbedCalls pins the second
// half of US1's independent test and FR-005's no-re-embed rule: over an
// unchanged tree an incremental build runs no embedding pass at all —
// zero Ollama calls, an untouched vector set — and the sidecar's
// embeddings group carries forward from the prior sidecar verbatim.
func TestIncrementalEmbeddings_NoChangeMakesZeroEmbedCalls(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	callsBefore, textsBefore := fake.stats()
	result := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	callsAfter, textsAfter := fake.stats()
	if callsAfter != callsBefore || textsAfter != textsBefore {
		t.Errorf("unchanged tree made embed calls: calls %d→%d, texts %d→%d, want no change",
			callsBefore, callsAfter, textsBefore, textsAfter)
	}
	if result.Embeddings != nil {
		t.Errorf("embedding pass ran over an unchanged tree: %+v, want no pass", result.Embeddings)
	}
	if result.Fallback {
		t.Fatalf("incremental build fell back to full over an unchanged tree")
	}

	_, emb := openBuiltEmbeddings(t, f)
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 6 {
		t.Errorf("stored vectors = %d, want 6 (unchanged)", count)
	}

	state := readSidecar(t, f)
	if state.EmbeddingsModel != fakeEmbedModel || state.EmbeddingsDimensions != fakeEmbedDims {
		t.Errorf("carried embeddings group = (%q, %d), want (%q, %d)",
			state.EmbeddingsModel, state.EmbeddingsDimensions, fakeEmbedModel, fakeEmbedDims)
	}
	if state.EmbeddingsIncomplete {
		t.Errorf("carried embeddings incomplete = true, want false")
	}
}

// TestIncrementalEmbeddings_NewDayFileEmbedsExactlyOneMessage pins T016
// and US4's acceptance scenario 1: after a full build of the seeded tree,
// appending one message on a new day and running an incremental build
// embeds exactly that message — one batch, one text — for a total of N+1
// vectors, with the new vector matching the fake's output for its text.
func TestIncrementalEmbeddings_NewDayFileEmbedsExactlyOneMessage(t *testing.T) {
	f := newSeededFixture(t)
	fake := newFakeEmbedder(fakeEmbedDims)
	fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	// One new message on a fresh UTC day in ConvA — a new day file, so
	// the change set carries it as New and the pass embeds exactly its
	// own day bucket (2026-12-03T09:00:00Z, the day after DayThree).
	const (
		newTS         = "1796288400.000100"
		newCollected  = "2026-12-03T10:00:30Z"
		newMessageTXT = "a brand new message on a new day"
	)
	record := mustRecord(t, f, RecordSpec{
		TeamID:         f.TeamA,
		ConversationID: f.ConvA,
		TS:             newTS,
		User:           f.UserAlice,
		Text:           newMessageTXT,
		CollectedAt:    newCollected,
	})
	if err := f.Append(record); err != nil {
		t.Fatalf("append new message: %v", err)
	}

	callsBefore, textsBefore := fake.stats()
	result := incrementalBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))
	callsAfter, textsAfter := fake.stats()

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result for a changed tree")
	}
	if result.Embeddings.Embedded != 1 {
		t.Errorf("embedded = %d, want 1 (exactly the new message)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("incomplete = true with a healthy fake (error %q)", result.Embeddings.Error)
	}
	if callsAfter != callsBefore+1 || textsAfter != textsBefore+1 {
		t.Errorf("embed budget: calls %d→%d, texts %d→%d, want +1 call and +1 text",
			callsBefore, callsAfter, textsBefore, textsAfter)
	}

	_, emb := openBuiltEmbeddings(t, f)
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 7 {
		t.Errorf("stored vectors = %d, want 7 (6 + the new message)", count)
	}

	// The new message's vector matches the fake's normalized output for
	// its text, resolved through the day bucket it filed under. The store
	// handle from the same open serves both the bucket read and the Get.
	st, sameEmb := openBuiltEmbeddings(t, f)
	rows, err := st.MessagesInDay(f.ConvA, "2026-12-03")
	if err != nil {
		t.Fatalf("messages in day ConvA/2026-12-03: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("new day bucket holds %d rows, want 1", len(rows))
	}
	vec, model, dims, err := sameEmb.Get(context.Background(), idOfRow(rows[0]))
	if err != nil {
		t.Fatalf("get embedding for the new message: %v", err)
	}
	want := normalizedDeterministicVector(newMessageTXT, fakeEmbedDims)
	if !vectorsEqual(vec, want) {
		t.Errorf("new message vector = %v, want the fake's normalized output %v", vec, want)
	}
	if model != fakeEmbedModel || dims != fakeEmbedDims {
		t.Errorf("new message provenance = (%q, %d), want (%q, %d)", model, dims, fakeEmbedModel, fakeEmbedDims)
	}
}

// idOfRow renders a read-back row's id in the embeddings store's key
// form: messages.id in decimal text.
func idOfRow(row store.StoredMessage) string {
	return strconv.FormatInt(row.ID, 10)
}

// vectorsEqual compares two vectors element-wise, exactly — the store's
// float64-accumulator normalization is replicated by the test's expected
// vectors, so equality is the assertion, not a tolerance.
func vectorsEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// rankEmbeddings scans with a fixed probe vector and returns the ranked
// hits — the ordering the rebuild-equivalence test compares.
func rankEmbeddings(t *testing.T, emb *store.BLOBEmbeddingsStore, probe []float32, allowlist ...string) []store.ScoredMessage {
	t.Helper()
	hits, err := emb.Scan(context.Background(), allowlist, probe, 50, 0)
	if err != nil {
		t.Fatalf("scan embeddings for ranking: %v", err)
	}
	return hits
}
