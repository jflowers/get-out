package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	// embeddingsTestDims is the dimensionality the embeddings tests guard.
	// Two dimensions keep hand-built vectors readable — [1, 0], [0, 1], and
	// [-1, 0] are exact unit directions, so the cosine values 1, 0, and -1
	// assert exactly and only [3, 4]'s 0.6 needs the score tolerance.
	embeddingsTestDims = 2

	// embeddingsTestModel names the producing model in every stored vector
	// — the configured default (data-model.md §3) — so Model provenance
	// round-trips through Get and Scan as a realistic value.
	embeddingsTestModel = "granite-embedding:30m"

	// embeddingsScoreTolerance is the slack score and component assertions
	// allow: float32 rounding of hand-built directions like [3, 4]/5 is the
	// only inexactness in the tests' arithmetic chain, orders of magnitude
	// below this.
	embeddingsScoreTolerance = 1e-6
)

// almostEqualScore reports whether got is within the embeddings tests'
// tolerance of want — the slack float32 rounding of hand-built directions
// requires, and nothing more.
func almostEqualScore(got, want float64) bool {
	return math.Abs(got-want) <= embeddingsScoreTolerance
}

// openEmbeddingsStore seeds the shared query-surface fixture and returns it
// with a BLOBEmbeddingsStore guarding embeddingsTestDims dimensions over it.
// Every embeddings test gets its own store and fixture (TC-004, TC-010): no
// shared rows, no ordering dependence. The store closes with the test.
func openEmbeddingsStore(t *testing.T) (*Fixture, *BLOBEmbeddingsStore) {
	t.Helper()
	f := SeedFixture(t)
	embeddings, err := NewBLOBEmbeddingsStore(f.Store, embeddingsTestDims)
	if err != nil {
		t.Fatalf("construct embeddings store over the seeded fixture: %v", err)
	}
	return f, embeddings
}

// messageRowID resolves the messages.id — the rowid alias in decimal text
// form — for the fixture message at (conversationID, ts). That text form is
// the key the embeddings contract stores vectors under (0002's header), so
// tests derive their embedding ids from the schema itself rather than
// assuming rowid values.
func messageRowID(t *testing.T, s *Store, conversationID, ts string) string {
	t.Helper()
	var id int64
	if err := s.db.QueryRow(
		`SELECT id FROM messages WHERE conversation_id = ? AND ts = ?`,
		conversationID, ts,
	).Scan(&id); err != nil {
		t.Fatalf("resolve message row id (%s, %s): %v", conversationID, ts, err)
	}
	return strconv.FormatInt(id, 10)
}

// putVector stores one vector for id through Put with the test model and the
// guarded test dimensionality, failing the test on error.
func putVector(t *testing.T, e *BLOBEmbeddingsStore, id string, vec []float32) {
	t.Helper()
	if err := e.Put(context.Background(), id, vec, embeddingsTestModel, embeddingsTestDims); err != nil {
		t.Fatalf("put embedding for message %s: %v", id, err)
	}
}

// putVectors stores vectors for ids through PutBatch with the test model and
// the guarded test dimensionality, failing the test on error.
func putVectors(t *testing.T, e *BLOBEmbeddingsStore, ids []string, vecs [][]float32) {
	t.Helper()
	if err := e.PutBatch(context.Background(), ids, vecs, embeddingsTestModel, embeddingsTestDims); err != nil {
		t.Fatalf("put embeddings batch: %v", err)
	}
}

// embeddingsCount reads Count, failing the test on error.
func embeddingsCount(t *testing.T, e *BLOBEmbeddingsStore) int {
	t.Helper()
	count, err := e.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	return count
}

// assertNoVector asserts that Get reports no stored vector for id — the
// contract's sql.ErrNoRows sentinel, testable with errors.Is.
func assertNoVector(t *testing.T, e *BLOBEmbeddingsStore, id string) {
	t.Helper()
	if _, _, _, err := e.Get(context.Background(), id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("get embedding for message %s = %v, want an error wrapping sql.ErrNoRows", id, err)
	}
}

// getVector reads Get for id, failing the test on error, and returns the
// vector with its model and dimensionality.
func getVector(t *testing.T, e *BLOBEmbeddingsStore, id string) ([]float32, string, int) {
	t.Helper()
	vec, model, dims, err := e.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get embedding for message %s: %v", id, err)
	}
	return vec, model, dims
}

// insertCorruptEmbedding writes one message_embeddings row the guarded write
// path can never produce — a BLOB that is not a whole number of float32
// elements, or one whose decoded length disagrees with the declared
// dimensions — so the read path's corrupt-row handling has the only rows
// that exercise it. The production writer validates and encodes the whole
// batch before any SQL runs, so hand insertion through raw SQL is the sole
// route to these states.
func insertCorruptEmbedding(t *testing.T, s *Store, id string, blob []byte, dims int) {
	t.Helper()
	if _, err := s.db.Exec(
		`INSERT INTO message_embeddings (message_id, embedding, model, dimensions, updated_at)
		 VALUES (?, ?, ?, ?, ?)`,
		id, blob, embeddingsTestModel, dims, "2026-12-06T00:00:00Z",
	); err != nil {
		t.Fatalf("insert corrupt embedding row for message %s: %v", id, err)
	}
}

// buildVersionOneDatabase creates a genuine version-1 database — the state a
// pre-embeddings binary leaves behind — by applying only the embedded 0001
// script through the real loader (never a paraphrase of it) and seeding the
// version-1 row set whose message takes messages.id 1 (seedVersionOneRows
// pins that). The absent-table degradation tests build on it to pin FR-011:
// the read-only open accepts the older version, and the embeddings feature
// degrades per-query through ErrNoSuchTable rather than failing the open.
func buildVersionOneDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw connection: %v", err)
	}
	initScript, err := fs.ReadFile(migrationsFS, "migrations/0001_init.sql")
	if err != nil {
		t.Fatalf("read embedded 0001_init.sql: %v", err)
	}
	v1 := fstest.MapFS{"migrations/0001_init.sql": &fstest.MapFile{Data: initScript}}
	if err := migrateFS(db, v1); err != nil {
		t.Fatalf("build a version-1 database from the embedded 0001 script: %v", err)
	}
	seedVersionOneRows(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("close the version-1 database: %v", err)
	}
	return path
}

// TestNewBLOBEmbeddingsStore_GuardsDimsAndStoreLifecycle pins the
// constructor's two guards (CS-012: the schema's dimensions CHECK mirrored at
// the Go seam): a dimensionality outside [1, 4096] fails construction before
// any SQL runs, and so does a nil or closed store — the same closed-store
// rule View enforces.
func TestNewBLOBEmbeddingsStore_GuardsDimsAndStoreLifecycle(t *testing.T) {
	s := openTestStore(t)

	// A cleanly closed store for the closed-store rejection below.
	closed, err := Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatalf("open the store to close: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close the store: %v", err)
	}

	cases := []struct {
		name    string
		store   *Store
		dims    int
		wantErr bool
	}{
		{"zero dims", s, 0, true},
		{"negative dims", s, -1, true},
		{"dims above the schema cap", s, maxEmbeddingDims + 1, true},
		{"one dim", s, 1, false},
		{"the schema cap", s, maxEmbeddingDims, false},
		{"closed store", closed, embeddingsTestDims, true},
		{"nil store", nil, embeddingsTestDims, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewBLOBEmbeddingsStore(tc.store, tc.dims)
			if tc.wantErr && err == nil {
				t.Errorf("construct with %s: want an error, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("construct with %s: want success, got %v", tc.name, err)
			}
		})
	}
}

// TestEncodeDecodeEmbedding_LittleEndianRoundTrip pins the encoding rule
// directly: four bytes per element, little-endian, through math.Float32bits
// — reversed bit-exactly by the decode — and a BLOB whose byte length is not
// a multiple of four is corrupt.
func TestEncodeDecodeEmbedding_LittleEndianRoundTrip(t *testing.T) {
	for _, vec := range [][]float32{
		{1.5, -2.25, 0},
		{0},
		{-0.5, 100.125, -7, 3.25},
	} {
		blob := encodeEmbedding(vec)
		if len(blob) != len(vec)*4 {
			t.Errorf("encoded %d elements into %d bytes, want %d: four bytes per element", len(vec), len(blob), len(vec)*4)
		}
		// The first element's bits sit in the first four bytes little-endian
		// — the byte order the contract names.
		if got, want := binary.LittleEndian.Uint32(blob[:4]), math.Float32bits(vec[0]); got != want {
			t.Errorf("first element encoded as %#08x, want %#08x (little-endian float32 bits of %g)", got, want, vec[0])
		}
		decoded, err := decodeEmbedding(blob)
		if err != nil {
			t.Fatalf("decode the encoded vector: %v", err)
		}
		for i := range vec {
			if decoded[i] != vec[i] {
				t.Errorf("decoded element %d = %g, want %g: the round trip is bit-exact", i, decoded[i], vec[i])
			}
		}
	}

	if _, err := decodeEmbedding([]byte{1, 2, 3, 4, 5}); err == nil {
		t.Errorf("decode a 5-byte BLOB: want an error, got nil")
	}
}

// TestChunkAllowlist_SplitsAtThePlaceholderBoundaries pins the allowlist
// chunking mechanic (FR-008): chunks of at most scanAllowlistChunk entries,
// order-preserving, so merging chunk results changes no semantics — only the
// number of placeholders any one statement carries.
func TestChunkAllowlist_SplitsAtThePlaceholderBoundaries(t *testing.T) {
	// ids builds n distinct ids so chunk contents are distinguishable.
	ids := func(n int) []string {
		built := make([]string, n)
		for i := range built {
			built[i] = strconv.Itoa(i)
		}
		return built
	}
	cases := []struct {
		name      string
		n         int
		wantSizes []int
	}{
		{"no ids", 0, nil},
		{"one id", 1, []int{1}},
		{"exactly one chunk", scanAllowlistChunk, []int{scanAllowlistChunk}},
		{"one past the boundary", scanAllowlistChunk + 1, []int{scanAllowlistChunk, 1}},
		{"a full remainder", 2 * scanAllowlistChunk, []int{scanAllowlistChunk, scanAllowlistChunk}},
		{"a partial remainder", 2*scanAllowlistChunk + 7, []int{scanAllowlistChunk, scanAllowlistChunk, 7}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chunks := chunkAllowlist(ids(tc.n), scanAllowlistChunk)
			var gotSizes []int
			var rebuilt []string
			for _, chunk := range chunks {
				gotSizes = append(gotSizes, len(chunk))
				rebuilt = append(rebuilt, chunk...)
			}
			if !slices.Equal(gotSizes, tc.wantSizes) {
				t.Errorf("chunk sizes = %v, want %v", gotSizes, tc.wantSizes)
			}
			if !slices.Equal(rebuilt, ids(tc.n)) {
				t.Errorf("flattened chunks = %d ids, want the original %d in order", len(rebuilt), tc.n)
			}
		})
	}
}

// TestEmbeddings_PutGetRoundTripsNormalizedVector pins the storage contract's
// happy path: Put L2-normalizes before encoding, Get returns the stored
// direction with its model and dimensionality, the stored BLOB's byte length
// is dims*4, and re-putting an exact unit vector round-trips it exactly
// because re-normalizing a unit vector is a no-op.
func TestEmbeddings_PutGetRoundTripsNormalizedVector(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)

	// A deliberately non-unit input: the stored direction — and what Get
	// returns — is [3, 4]/5.
	if err := embeddings.Put(context.Background(), id, []float32{3, 4}, embeddingsTestModel, embeddingsTestDims); err != nil {
		t.Fatalf("put embedding for message %s: %v", id, err)
	}
	vec, model, dims := getVector(t, embeddings, id)
	if dims != embeddingsTestDims {
		t.Errorf("stored dimensions = %d, want %d", dims, embeddingsTestDims)
	}
	if model != embeddingsTestModel {
		t.Errorf("stored model = %q, want %q", model, embeddingsTestModel)
	}
	for i, want := range []float64{0.6, 0.8} {
		if !almostEqualScore(float64(vec[i]), want) {
			t.Errorf("normalized component %d = %g, want %g", i, vec[i], want)
		}
	}

	// The encoding rule pinned at the storage layer rather than through Get:
	// the BLOB's byte length is dims*4.
	var blobLen int
	if err := f.Store.db.QueryRow(
		`SELECT length(embedding) FROM message_embeddings WHERE message_id = ?`, id,
	).Scan(&blobLen); err != nil {
		t.Fatalf("read the stored BLOB's length: %v", err)
	}
	if blobLen != embeddingsTestDims*4 {
		t.Errorf("stored BLOB byte length = %d, want %d (dims*4)", blobLen, embeddingsTestDims*4)
	}

	if err := embeddings.Put(context.Background(), id, []float32{1, 0}, embeddingsTestModel, embeddingsTestDims); err != nil {
		t.Fatalf("re-put embedding for message %s: %v", id, err)
	}
	vec, _, _ = getVector(t, embeddings, id)
	if vec[0] != 1 || vec[1] != 0 {
		t.Errorf("unit vector round-trip = [%g, %g], want [1, 0] exactly", vec[0], vec[1])
	}
	if count := embeddingsCount(t, embeddings); count != 1 {
		t.Errorf("count after re-put = %d, want 1: the re-put replaces, it does not duplicate", count)
	}
}

// TestEmbeddings_PutSkipsDirectionlessVectors pins the encoding rule's skip:
// a zero-norm or non-finite vector carries no direction — cosine against it
// is undefined — so Put stores no row and returns no error.
func TestEmbeddings_PutSkipsDirectionlessVectors(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)

	cases := []struct {
		name string
		ts   string
		vec  []float32
	}{
		{"zero norm", f.PlainTS, []float32{0, 0}},
		{"NaN component", f.EditedTS, []float32{float32(math.NaN()), 1}},
		{"infinite component", f.DayFirstTS, []float32{float32(math.Inf(1)), 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := messageRowID(t, f.Store, f.ConvA, tc.ts)
			if err := embeddings.Put(context.Background(), id, tc.vec, embeddingsTestModel, embeddingsTestDims); err != nil {
				t.Fatalf("put a directionless vector: want no error, got %v", err)
			}
			assertNoVector(t, embeddings, id)
		})
	}
	if count := embeddingsCount(t, embeddings); count != 0 {
		t.Errorf("count after directionless puts = %d, want 0", count)
	}
}

// TestEmbeddings_PutRejectsDimensionMismatches pins the dimension guard: a
// declared dimensionality off the store's guarded value is the structured
// DimensionMismatchError — a model change can never silently mix
// dimensionalities in one table — and a vector whose length disagrees with
// its declared dims fails outright; neither failure persists anything.
func TestEmbeddings_PutRejectsDimensionMismatches(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	ctx := context.Background()

	err := embeddings.Put(ctx, id, []float32{1, 0, 0}, embeddingsTestModel, embeddingsTestDims+1)
	var mismatch *DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("put with declared dims %d over a %d-dimension store = %v, want a *DimensionMismatchError", embeddingsTestDims+1, embeddingsTestDims, err)
	}
	if mismatch.GotDims != embeddingsTestDims+1 || mismatch.WantDims != embeddingsTestDims {
		t.Errorf("dimension mismatch got/want = %d/%d, want %d/%d", mismatch.GotDims, mismatch.WantDims, embeddingsTestDims+1, embeddingsTestDims)
	}
	// The error's message names both dimensionalities and the rebuild
	// remediation the contract's Error Cases row promises (contracts/
	// semantic-search.md): re-embed with the configured model.
	if msg := err.Error(); !strings.Contains(msg, strconv.Itoa(embeddingsTestDims+1)) ||
		!strings.Contains(msg, strconv.Itoa(embeddingsTestDims)) ||
		!strings.Contains(msg, "rebuild") {
		t.Errorf("dimension mismatch message = %q, want both dimensionalities and the rebuild remediation named", msg)
	}

	if err := embeddings.Put(ctx, id, []float32{1, 0, 0}, embeddingsTestModel, embeddingsTestDims); err == nil {
		t.Errorf("put a 3-element vector declared as %d dims: want an error, got nil", embeddingsTestDims)
	}

	if count := embeddingsCount(t, embeddings); count != 0 {
		t.Errorf("count after rejected puts = %d, want 0: a rejected write persists nothing", count)
	}
	assertNoVector(t, embeddings, id)
}

// TestPutBatch_StoresEligibleVectorsAndSkipsDirectionless pins the batch's
// happy path: an empty batch is a no-op, and a mixed batch stores its
// storable vectors while skipping directionless ones — no row, no error — so
// a batch may store fewer rows than it carries.
func TestPutBatch_StoresEligibleVectorsAndSkipsDirectionless(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	if err := embeddings.PutBatch(ctx, nil, nil, embeddingsTestModel, embeddingsTestDims); err != nil {
		t.Fatalf("put an empty batch: want no error, got %v", err)
	}
	if count := embeddingsCount(t, embeddings); count != 0 {
		t.Errorf("count after an empty batch = %d, want 0", count)
	}

	idStored := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idZero := messageRowID(t, f.Store, f.ConvA, f.EditedTS)
	idNaN := messageRowID(t, f.Store, f.ConvA, f.DayFirstTS)
	err := embeddings.PutBatch(ctx,
		[]string{idStored, idZero, idNaN},
		[][]float32{{1, 0}, {0, 0}, {float32(math.NaN()), 0}},
		embeddingsTestModel, embeddingsTestDims,
	)
	if err != nil {
		t.Fatalf("put a batch carrying directionless vectors: want no error, got %v", err)
	}
	if count := embeddingsCount(t, embeddings); count != 1 {
		t.Errorf("count after the mixed batch = %d, want 1: only the storable vector persists", count)
	}
	if vec, _, _ := getVector(t, embeddings, idStored); vec[0] != 1 || vec[1] != 0 {
		t.Errorf("stored vector = [%g, %g], want [1, 0]", vec[0], vec[1])
	}
	assertNoVector(t, embeddings, idZero)
	assertNoVector(t, embeddings, idNaN)
}

// TestPutBatch_FailsWholeBatchBeforeAnySQLRuns pins the batch's
// all-or-nothing envelope: mismatched ids and vecs lengths, a vector whose
// length disagrees with the declared dims, and a declared dimensionality off
// the guard each fail the batch before any SQL runs — the valid vectors in
// the batch persist nothing.
func TestPutBatch_FailsWholeBatchBeforeAnySQLRuns(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()
	idA := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idB := messageRowID(t, f.Store, f.ConvA, f.EditedTS)

	if err := embeddings.PutBatch(ctx, []string{idA, idB}, [][]float32{{1, 0}}, embeddingsTestModel, embeddingsTestDims); err == nil {
		t.Errorf("put a batch with 2 ids and 1 vector: want an error, got nil")
	}

	if err := embeddings.PutBatch(ctx, []string{idA, idB}, [][]float32{{1, 0}, {1, 0, 0}}, embeddingsTestModel, embeddingsTestDims); err == nil {
		t.Errorf("put a batch carrying a 3-element vector: want an error, got nil")
	}

	err := embeddings.PutBatch(ctx, []string{idA}, [][]float32{{1, 0}}, embeddingsTestModel, embeddingsTestDims+1)
	var mismatch *DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("put a batch declared as %d dims over a %d-dimension store = %v, want a *DimensionMismatchError", embeddingsTestDims+1, embeddingsTestDims, err)
	}

	if count := embeddingsCount(t, embeddings); count != 0 {
		t.Errorf("count after failed batches = %d, want 0: a failed batch persists nothing", count)
	}
}

// TestPut_ReplacesVectorWholesaleOnRePut pins the upsert's last-write-wins
// rule: a re-embedded message replaces its vector, model, and dimensions
// wholesale, so backfills and model-change re-embeds never leave a stale
// vector behind — and never duplicate a row.
func TestPut_ReplacesVectorWholesaleOnRePut(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	ctx := context.Background()

	if err := embeddings.Put(ctx, id, []float32{1, 0}, "first-model", embeddingsTestDims); err != nil {
		t.Fatalf("put the first vector: %v", err)
	}
	if err := embeddings.Put(ctx, id, []float32{0, 1}, "second-model", embeddingsTestDims); err != nil {
		t.Fatalf("re-put the vector: %v", err)
	}
	vec, model, dims := getVector(t, embeddings, id)
	if vec[0] != 0 || vec[1] != 1 {
		t.Errorf("re-put vector = [%g, %g], want [0, 1]: the re-put replaces", vec[0], vec[1])
	}
	if model != "second-model" {
		t.Errorf("re-put model = %q, want %q", model, "second-model")
	}
	if dims != embeddingsTestDims {
		t.Errorf("re-put dims = %d, want %d", dims, embeddingsTestDims)
	}
	if count := embeddingsCount(t, embeddings); count != 1 {
		t.Errorf("count after re-put = %d, want 1: one message, one row", count)
	}
}

// TestDelete_RemovesVectorAndMissingIDIsNoOp pins the delete contract: Delete
// removes the stored vector, and a missing id is not an error — the writer's
// delete-then-put discipline re-deletes whole sets of removed ids, so
// re-deleting an absent row is the no-op that discipline needs.
func TestDelete_RemovesVectorAndMissingIDIsNoOp(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	ctx := context.Background()
	putVector(t, embeddings, id, []float32{1, 0})

	if err := embeddings.Delete(ctx, id); err != nil {
		t.Fatalf("delete the vector: %v", err)
	}
	assertNoVector(t, embeddings, id)
	if count := embeddingsCount(t, embeddings); count != 0 {
		t.Errorf("count after delete = %d, want 0", count)
	}

	if err := embeddings.Delete(ctx, id); err != nil {
		t.Errorf("re-delete the absent vector: want no error, got %v", err)
	}
	if err := embeddings.Delete(ctx, "424242"); err != nil {
		t.Errorf("delete a never-stored id: want no error, got %v", err)
	}
}

// TestGet_AbsentVectorWrapsErrNoRows pins the reader's ordinary miss: a
// message that exists but carries no vector reports absence through the
// contract's sql.ErrNoRows sentinel.
func TestGet_AbsentVectorWrapsErrNoRows(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	assertNoVector(t, embeddings, id)
}

// TestGet_FailsLoudlyOnCorruptRows pins Get's corrupt-row rule: a BLOB that
// cannot hold whole float32 elements fails the read with a decoding error —
// never ErrNoRows, the row exists — and a BLOB whose decoded length
// disagrees with the row's declared dimensions fails with the mismatch named.
func TestGet_FailsLoudlyOnCorruptRows(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)

	idOddBlob := messageRowID(t, f.Store, f.ConvA, f.DayFirstTS)
	idWrongDims := messageRowID(t, f.Store, f.ConvA, f.DaySecondTS)
	insertCorruptEmbedding(t, f.Store, idOddBlob, []byte{1, 2, 3, 4, 5}, embeddingsTestDims)
	insertCorruptEmbedding(t, f.Store, idWrongDims, encodeEmbedding([]float32{1, 0}), embeddingsTestDims+1)

	_, _, _, err := embeddings.Get(context.Background(), idOddBlob)
	if err == nil {
		t.Fatalf("get a 5-byte BLOB row: want an error, got nil")
	}
	if errors.Is(err, sql.ErrNoRows) {
		t.Errorf("get a 5-byte BLOB row = sql.ErrNoRows, want a decoding error: the row exists and is corrupt")
	}

	_, _, _, err = embeddings.Get(context.Background(), idWrongDims)
	if err == nil || !strings.Contains(err.Error(), "BLOB holds 2 dimensions, row declares 3") {
		t.Errorf("get a 2-float BLOB declared as 3 dimensions = %v, want the BLOB-vs-declared mismatch named", err)
	}
}

// TestScan_RanksByDescendingCosine pins the scoring contract: four ConvA
// messages with hand-built directions against the [1, 0] query — cosines 1,
// ~0.6 ([3, 4] normalizes to [0.6, 0.8]), 0, and -1, the full similarity
// range — come back ranked descending with every score value, model, and
// dimensionality intact.
func TestScan_RanksByDescendingCosine(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idEdited := messageRowID(t, f.Store, f.ConvA, f.EditedTS)
	idDayFirst := messageRowID(t, f.Store, f.ConvA, f.DayFirstTS)
	idFollowUp := messageRowID(t, f.Store, f.ConvA, f.PlainFollowUpTS)
	putVectors(t, embeddings,
		[]string{idPlain, idEdited, idDayFirst, idFollowUp},
		[][]float32{{1, 0}, {3, 4}, {0, 1}, {-1, 0}},
	)

	got, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0}, 0, 0)
	if err != nil {
		t.Fatalf("scan for cosine ranking: %v", err)
	}
	wantOrder := []struct {
		id    string
		score float64
	}{
		{idPlain, 1},
		{idEdited, 0.6},
		{idDayFirst, 0},
		{idFollowUp, -1},
	}
	if len(got) != len(wantOrder) {
		t.Fatalf("scan hits = %d, want %d", len(got), len(wantOrder))
	}
	for i, want := range wantOrder {
		hit := got[i]
		if hit.MessageID != want.id {
			t.Errorf("rank %d message id = %s, want %s", i, hit.MessageID, want.id)
		}
		if !almostEqualScore(hit.Score, want.score) {
			t.Errorf("rank %d (%s) score = %g, want %g", i, hit.MessageID, hit.Score, want.score)
		}
		if hit.Model != embeddingsTestModel {
			t.Errorf("rank %d (%s) model = %q, want %q", i, hit.MessageID, hit.Model, embeddingsTestModel)
		}
		if hit.Dims != embeddingsTestDims {
			t.Errorf("rank %d (%s) dims = %d, want %d", i, hit.MessageID, hit.Dims, embeddingsTestDims)
		}
	}
}

// TestScan_TieBreaksEqualScoresByMessageIDAscending pins the deterministic
// total order: equal scores rank by message-id ascending. The pair is chosen
// so the tie-break is observable — DaySecondTS seeds early (a low rowid) and
// ThreadReplyNextDayTS seeds later (a higher rowid), and their decimal-text
// ids order the other way ("10" < "7"), so ascending-id order differs from
// both rowid order and seed order.
func TestScan_TieBreaksEqualScoresByMessageIDAscending(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idEarly := messageRowID(t, f.Store, f.ConvA, f.DaySecondTS)
	idLate := messageRowID(t, f.Store, f.ConvA, f.ThreadReplyNextDayTS)
	if !(idLate < idEarly) {
		t.Fatalf("fixture drift: tie-break pair (%s, %s) no longer orders differently as text than as rowids; pick a divergent pair", idLate, idEarly)
	}
	putVectors(t, embeddings, []string{idEarly, idLate}, [][]float32{{0, 1}, {0, 1}})

	got, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0}, 0, 0)
	if err != nil {
		t.Fatalf("scan over equal-scoring vectors: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("scan hits = %d, want 2", len(got))
	}
	if got[0].MessageID != idLate || got[1].MessageID != idEarly {
		t.Errorf("equal-score order = [%s, %s], want [%s, %s]: the tie-break is message-id ascending", got[0].MessageID, got[1].MessageID, idLate, idEarly)
	}
	if !almostEqualScore(got[0].Score, 0) || !almostEqualScore(got[1].Score, 0) {
		t.Errorf("equal-score pair scored [%g, %g], want both 0", got[0].Score, got[1].Score)
	}
}

// TestScan_ReturnsPagePlusProbeRow pins the shared paging contract as Scan
// applies it: at most limit+1 rows — the page plus one probe row, so the
// caller derives has_more from len(results) > limit — an offset at or past
// the end is an empty page, an offset above the paging cap returns no rows
// without scanning, and a zero limit resolves to the default page.
func TestScan_ReturnsPagePlusProbeRow(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	// Four ranked hits over ConvA (the ranking test's vectors): scores 1,
	// ~0.6, 0, and -1 against the [1, 0] query fix the rank order.
	ids := []string{
		messageRowID(t, f.Store, f.ConvA, f.PlainTS),
		messageRowID(t, f.Store, f.ConvA, f.EditedTS),
		messageRowID(t, f.Store, f.ConvA, f.DayFirstTS),
		messageRowID(t, f.Store, f.ConvA, f.PlainFollowUpTS),
	}
	putVectors(t, embeddings, ids, [][]float32{{1, 0}, {3, 4}, {0, 1}, {-1, 0}})

	cases := []struct {
		name   string
		limit  int
		offset int
		want   []string // the expected hit ids in order, probe row included
	}{
		{"first page plus probe", 2, 0, ids[0:3]},
		{"second page plus probe", 2, 1, ids[1:4]},
		{"last row fills a short page", 2, 3, ids[3:4]},
		{"offset at the end is empty", 2, 4, nil},
		{"offset beyond the paging cap is empty", 2, maxPagingOffset + 1, nil},
		{"zero limit resolves to the default page", 0, 0, ids},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0}, tc.limit, tc.offset)
			if err != nil {
				t.Fatalf("scan with limit %d offset %d: %v", tc.limit, tc.offset, err)
			}
			var gotIDs []string
			for _, hit := range got {
				gotIDs = append(gotIDs, hit.MessageID)
			}
			if !slices.Equal(gotIDs, tc.want) {
				t.Errorf("scan with limit %d offset %d = %v, want %v", tc.limit, tc.offset, gotIDs, tc.want)
			}
		})
	}
}

// TestScan_EmptyQueryVectorIsAnError pins the query guard: an empty query
// vector has no direction to score against, and the scan refuses it before
// any SQL runs.
func TestScan_EmptyQueryVectorIsAnError(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	if _, err := embeddings.Scan(context.Background(), []string{f.ConvA}, nil, 0, 0); err == nil {
		t.Errorf("scan with an empty query vector: want an error, got nil")
	}
}

// TestScan_SkipsCorruptRows pins the corrupt-row rule inside Scan: an
// isolated corrupt row — a BLOB that is not a whole number of float32
// elements, or one whose decoded length disagrees with the row's declared
// dimensions — is skipped with a warning and excluded from the results,
// never fatal and never returned. The declared-dimensions variant also pins
// that the corrupt-row check precedes the query-dimension guard: a row that
// is itself corrupt is skipped, not reported as a systematic mismatch.
func TestScan_SkipsCorruptRows(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idGood := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idOddBlob := messageRowID(t, f.Store, f.ConvA, f.EditedTS)
	idWrongDims := messageRowID(t, f.Store, f.ConvA, f.DayFirstTS)
	putVector(t, embeddings, idGood, []float32{1, 0})

	insertCorruptEmbedding(t, f.Store, idOddBlob, []byte{1, 2, 3, 4, 5, 6}, embeddingsTestDims)
	insertCorruptEmbedding(t, f.Store, idWrongDims, encodeEmbedding([]float32{1, 0}), embeddingsTestDims+1)

	got, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0}, 0, 0)
	if err != nil {
		t.Fatalf("scan over corrupt rows: %v", err)
	}
	if len(got) != 1 || got[0].MessageID != idGood {
		t.Errorf("scan hits = %+v, want exactly the one well-formed row %s: corrupt rows are skipped, not returned and not fatal", got, idGood)
	}
}

// TestScan_ReportsDimensionMismatchOnQueryVector pins the systematic-mismatch
// rule (spec-review finding 4): a query embedded with a different model than
// the stored vectors — a query length off every stored row's dimensions —
// fails the scan with the structured DimensionMismatchError naming both
// dimensionalities, never a silent skip.
func TestScan_ReportsDimensionMismatchOnQueryVector(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	putVector(t, embeddings, id, []float32{1, 0})

	_, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0, 0}, 0, 0)
	if err == nil {
		t.Fatalf("scan with a 3-dimension query over %d-dimension vectors: want an error, got nil", embeddingsTestDims)
	}
	var mismatch *DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("scan dimension mismatch = %v, want a *DimensionMismatchError", err)
	}
	if mismatch.GotDims != 3 || mismatch.WantDims != embeddingsTestDims {
		t.Errorf("dimension mismatch got/want = %d/%d, want %d/%d", mismatch.GotDims, mismatch.WantDims, 3, embeddingsTestDims)
	}
}

// TestScan_FiltersByConversationAllowlist pins the fail-closed conversation
// scoping (FR-008): only messages in allowlisted conversations are hits, an
// empty allowlist authorizes nothing — zero rows, no error — and so does an
// allowlist naming conversations without vectors. Results rank by score, not
// allowlist order, and Count spans every stored vector regardless of what a
// scan authorizes.
func TestScan_FiltersByConversationAllowlist(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idA := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idB := messageRowID(t, f.Store, f.ConvB, f.PlainConvBTS)
	putVectors(t, embeddings, []string{idA, idB}, [][]float32{{1, 0}, {0, 1}})

	cases := []struct {
		name      string
		allowlist []string
		want      []string
	}{
		{"only ConvA is authorized", []string{f.ConvA}, []string{idA}},
		{"only ConvB is authorized", []string{f.ConvB}, []string{idB}},
		{"both authorized rank by score, not allowlist order", []string{f.ConvB, f.ConvA}, []string{idA, idB}},
		{"empty allowlist authorizes nothing", nil, nil},
		{"authorized conversation without vectors", []string{f.ConvC}, nil},
		{"unknown but well-formed conversation id", []string{"C06NOWHERE"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := embeddings.Scan(ctx, tc.allowlist, []float32{1, 0}, 0, 0)
			if err != nil {
				t.Fatalf("scan with allowlist %v: %v", tc.allowlist, err)
			}
			var gotIDs []string
			for _, hit := range got {
				gotIDs = append(gotIDs, hit.MessageID)
			}
			if !slices.Equal(gotIDs, tc.want) {
				t.Errorf("scan with allowlist %v = %v, want %v", tc.allowlist, gotIDs, tc.want)
			}
		})
	}

	if count := embeddingsCount(t, embeddings); count != 2 {
		t.Errorf("count = %d, want 2: Count spans every conversation, not the scan's allowlist", count)
	}
}

// TestScan_FailsClosedOnUnsafeAllowlistEntries pins the defense-in-depth
// posture behind the placeholder-only IN clause (FR-008, spec-review finding
// 7): an entry that bypassed the View constructor's charset validation fails
// closed — zero rows, no error — rather than erroring or reaching SQL as
// text.
func TestScan_FailsClosedOnUnsafeAllowlistEntries(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	id := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	putVector(t, embeddings, id, []float32{1, 0})

	for _, allowlist := range [][]string{
		{f.ConvA, "c06lowercase"},
		{"C06A' OR '1'='1"},
		{f.ConvB, "C06/SLASH"},
	} {
		got, err := embeddings.Scan(context.Background(), allowlist, []float32{1, 0}, 0, 0)
		if err != nil {
			t.Fatalf("scan with unsafe allowlist %v: want no error, got %v", allowlist, err)
		}
		if len(got) != 0 {
			t.Errorf("scan with unsafe allowlist %v = %d hits, want 0: the scan must fail closed", allowlist, len(got))
		}
	}
}

// TestScan_ExcludesTombstonedMessages pins the join's deleted exclusion: the
// scan composes the same deletedExclusionSQL every message read composes, so
// a tombstoned message's vector is never a hit even though a row exists for
// it — a state the disciplined writer never produces, but one the read path
// must enforce on its own.
func TestScan_ExcludesTombstonedMessages(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idLive := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idTombstoned := messageRowID(t, f.Store, f.ConvA, f.TombstoneTS)
	putVectors(t, embeddings, []string{idLive, idTombstoned}, [][]float32{{1, 0}, {1, 0}})

	got, err := embeddings.Scan(ctx, []string{f.ConvA}, []float32{1, 0}, 0, 0)
	if err != nil {
		t.Fatalf("scan over a conversation holding a tombstoned message's vector: %v", err)
	}
	if len(got) != 1 || got[0].MessageID != idLive {
		t.Errorf("scan hits = %+v, want exactly the live message %s", got, idLive)
	}
}

// TestScan_MergesChunkedAllowlistResults pins the chunk merge (FR-008,
// spec-review iteration-2 finding 3): an allowlist larger than
// scanAllowlistChunk executes as multiple statements whose results merge
// before scoring — one ranked list, not per-chunk pages — so a hit in the
// second chunk is neither lost nor segregated.
func TestScan_MergesChunkedAllowlistResults(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idA := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idB := messageRowID(t, f.Store, f.ConvB, f.PlainConvBTS)
	putVectors(t, embeddings, []string{idA, idB}, [][]float32{{1, 0}, {0, 1}})

	// ConvA leads the first chunk, 499 decoy ids pad it to the
	// 500-placeholder boundary, and ConvB lands alone in the second chunk.
	allowlist := make([]string, 0, scanAllowlistChunk+1)
	allowlist = append(allowlist, f.ConvA)
	for i := 0; i < scanAllowlistChunk-1; i++ {
		allowlist = append(allowlist, fmt.Sprintf("C06DECOY%03d", i))
	}
	allowlist = append(allowlist, f.ConvB)
	if len(allowlist) != scanAllowlistChunk+1 {
		t.Fatalf("chunk-merge setup: allowlist holds %d entries, want %d", len(allowlist), scanAllowlistChunk+1)
	}

	got, err := embeddings.Scan(ctx, allowlist, []float32{1, 0}, 0, 0)
	if err != nil {
		t.Fatalf("scan across the chunked allowlist: %v", err)
	}
	if len(got) != 2 || got[0].MessageID != idA || got[1].MessageID != idB {
		t.Errorf("chunked scan hits = %+v, want [%s (score 1) then %s (score 0)] merged and ranked", got, idA, idB)
	}
	if !almostEqualScore(got[0].Score, 1) || !almostEqualScore(got[1].Score, 0) {
		t.Errorf("chunked scan scores = [%g, %g], want [1, 0]: chunk results merge before scoring", got[0].Score, got[1].Score)
	}
}

// TestEmbeddings_AbsentTableDegradesEveryQuery pins FR-011's absent-table
// degradation: over a genuine version-1 database — the state a pre-embeddings
// binary leaves behind, opened read-only under the version-skew rule — the
// embeddings store constructs fine while Count, Get, and Scan each return an
// error wrapping ErrNoSuchTable, the unavailable condition the serving path
// translates per-query; the v1 tables keep serving alongside.
func TestEmbeddings_AbsentTableDegradesEveryQuery(t *testing.T) {
	path := buildVersionOneDatabase(t)

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("read-only open of a version-1 database: want success, got: %v", err)
	}
	defer ro.Close()

	// The v1 surface still serves: degradation is per-feature, never
	// per-database.
	var messages int
	if err := ro.db.QueryRow(`SELECT count(*) FROM messages`).Scan(&messages); err != nil {
		t.Fatalf("query messages on the version-1 database: %v", err)
	}
	if messages != 1 {
		t.Errorf("messages on the version-1 database = %d, want 1 (the seeded row)", messages)
	}

	// Construction succeeds: absence is a query-time condition, never an
	// open or construction failure.
	embeddings, err := NewBLOBEmbeddingsStore(ro, embeddingsTestDims)
	if err != nil {
		t.Fatalf("construct embeddings store over the version-1 store: %v", err)
	}

	ctx := context.Background()
	if _, err := embeddings.Count(ctx); !errors.Is(err, ErrNoSuchTable) {
		t.Errorf("Count without message_embeddings = %v, want an error wrapping ErrNoSuchTable", err)
	}
	// "1" is the seeded message's messages.id — seedVersionOneRows pins it —
	// so this Get addresses a row that would exist were the table present:
	// table absence must outrank row absence.
	if _, _, _, err := embeddings.Get(ctx, "1"); !errors.Is(err, ErrNoSuchTable) {
		t.Errorf("Get without message_embeddings = %v, want an error wrapping ErrNoSuchTable", err)
	}
	if _, err := embeddings.Scan(ctx, []string{"C06SEED"}, []float32{1, 0}, 0, 0); !errors.Is(err, ErrNoSuchTable) {
		t.Errorf("Scan without message_embeddings = %v, want an error wrapping ErrNoSuchTable", err)
	}
}
