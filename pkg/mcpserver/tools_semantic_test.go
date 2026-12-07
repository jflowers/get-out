package mcpserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/ollama"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite" // registers the pure-Go SQLite driver the pre-change downgrade opens (registered transitively by pkg/store; imported here so the test's own dependency is explicit)
)

// The semantic_search tool contract tests of spec 009's User Story 2
// (tasks T022 and T023): ranking by descending cosine similarity,
// allowlist isolation across two conversations, the shared paging
// contract, the FR-013 query normalization the embedder input carries,
// untrusted-content framing of results, the dimension-mismatch and
// response-cap boundaries, and the input-validation surface — including
// the no-Ollama-call rules the error cases pin by counting fake embedder
// calls. The tool's Ollama side is fakeQueryEmbedder — the deterministic
// stand-in the contract's Testing section names — and the stored vectors
// are seeded through the real BLOBEmbeddingsStore over the fixture
// database, so the scan, the hydration, and the presentation all run the
// production path.

const (
	// semanticTestModel names the embedding model every seeded vector and
	// every constructed server carries; it is provenance only — the fake
	// embedder never reads it.
	semanticTestModel = "fake-embedding-test"

	// semanticTestDims is the vector width every seeded document vector
	// and every fake query vector uses (the dimension-mismatch test's
	// three-element fake excepts itself deliberately).
	semanticTestDims = 2
)

// fakeQueryEmbedder is the deterministic QueryEmbedder stand-in: it
// records every text it receives — so tests pin what reached the
// embedder, the no-Ollama-call rules above all — and returns the one
// vector the test chose, or err when the test drives a failure. The
// recorded texts are mutex-guarded: the handler calls Embed from a single
// goroutine per request today, but the slice is shared across a test's
// whole table of subtests, and a future t.Parallel subtest or fanned-out
// handler would race an unsynchronized append (review-council finding 5)
// — the guard keeps the fixture -race-clean whatever the caller does.
// vec and err are configuration the test sets before its calls or between
// synchronous ones, never concurrently.
type fakeQueryEmbedder struct {
	vec []float32
	err error

	mu    sync.Mutex
	texts []string
}

// Embed implements QueryEmbedder, returning a copy of the configured
// vector so the handler under test cannot alias and mutate it.
func (f *fakeQueryEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	f.mu.Lock()
	f.texts = append(f.texts, text)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return append([]float32(nil), f.vec...), nil
}

// embedCalls reports how many texts reached the embedder.
func (f *fakeQueryEmbedder) embedCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.texts)
}

// embedText returns the i-th text the embedder received — the accessor
// for tests that pin the sanitized input, so every read of the recorded
// slice passes through the same guard the writes do.
func (f *fakeQueryEmbedder) embedText(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.texts[i]
}

// semanticVector names one seeded document vector by the fixture's
// natural key — conversation and ts — because message row ids are the
// store's internal identity and the tests should not depend on them.
type semanticVector struct {
	conv string
	ts   string
	vec  []float32
}

// seedEmbeddings opens the database writable — the same re-open
// seedUntrustedPayloads performs, ending in the WAL-checkpointing Close
// a later read-only open needs — enumerates the stored message ids of
// the named conversations and days through MessagesInDay, and writes
// one vector per named pair through the real BLOBEmbeddingsStore, whose
// Put L2-normalizes on write (so a seeded [4, 3] scores 0.8 against a
// [1, 0] query). A named pair with no stored row fails the test rather
// than seeding nothing silently.
func seedEmbeddings(t testing.TB, dbPath, model string, dims int, convs, days []string, vectors []semanticVector) {
	t.Helper()
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("seed embeddings: open %s writable: %v", dbPath, err)
	}
	es, err := store.NewBLOBEmbeddingsStore(s, dims)
	if err != nil {
		t.Fatalf("seed embeddings: construct embeddings store over %s: %v", dbPath, err)
	}
	ids := make(map[string]string)
	for _, conv := range convs {
		for _, day := range days {
			stored, err := s.MessagesInDay(conv, day)
			if err != nil {
				t.Fatalf("seed embeddings: enumerate %s %s: %v", conv, day, err)
			}
			for _, m := range stored {
				ids[conv+"\x00"+m.TS] = strconv.FormatInt(m.ID, 10)
			}
		}
	}
	for _, v := range vectors {
		id, ok := ids[v.conv+"\x00"+v.ts]
		if !ok {
			t.Fatalf("seed embeddings: no stored message at %s %s", v.conv, v.ts)
		}
		if err := es.Put(context.Background(), id, v.vec, model, dims); err != nil {
			t.Fatalf("seed embeddings: put %s %s: %v", v.conv, v.ts, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("seed embeddings: close %s: %v", dbPath, err)
	}
}

// seedFixtureEmbeddings seeds vectors into the shared fixture database,
// enumerating every fixture conversation and day so any fixture message
// can carry a vector.
func seedFixtureEmbeddings(t testing.TB, dbPath string, vectors []semanticVector) {
	t.Helper()
	seedEmbeddings(t, dbPath, semanticTestModel, semanticTestDims,
		[]string{fixtureConvA, fixtureConvB, fixtureConvP, fixtureConvU},
		[]string{fixtureDay1, fixtureDay2, fixtureDay3, fixtureDay4, fixtureUntrustedDay},
		vectors)
}

// newSemanticTestServer builds the Server the semantic tests drive: the
// real New constructor over the fixture database with the embeddings
// section enabled, then the fake swapped into the embedder seam New
// filled with a real Ollama client — the test seam the contract names.
// An empty allowlist argument list is the fail-closed declaration New
// accepts.
func newSemanticTestServer(t *testing.T, dbPath string, embedder QueryEmbedder, allowlist ...string) *Server {
	t.Helper()
	srv, err := New(Options{
		DBPath:        dbPath,
		AllowlistFlag: strings.Join(allowlist, ","),
		Embeddings: &config.EmbeddingsConfig{
			Enabled:    true,
			Model:      semanticTestModel,
			Endpoint:   "http://localhost:11434",
			Dimensions: semanticTestDims,
		},
	})
	if err != nil {
		t.Fatalf("new semantic test server: construct over %s: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("new semantic test server: close: %v", err)
		}
	})
	if embedder != nil {
		srv.embedder = embedder
	}
	return srv
}

// callSemanticSearch drives the semantic_search handler directly — the
// same dispatch shape the transport's bind closure produces, with the
// empty CallToolRequest standing in for the SDK's wrapper, which the
// handler never reads.
func callSemanticSearch(t *testing.T, ctx context.Context, srv *Server, in semanticSearchInput) (*SemanticSearchResponse, error) {
	t.Helper()
	_, out, err := handleSemanticSearch(ctx, srv, &mcp.CallToolRequest{}, in)
	return out, err
}

// semanticResultTSs collects a response's timestamps in presentation
// order — the ranking assertion surface, whose order is the tool's
// contract (descending similarity), never re-sorted by the caller.
func semanticResultTSs(out *SemanticSearchResponse) []string {
	ts := make([]string, 0, len(out.Results))
	for _, r := range out.Results {
		ts = append(ts, r.TS)
	}
	return ts
}

// TestSemanticSearch_ServerConstructorSeam covers task T018's
// constructor contract: a server built without an embeddings section —
// or with Enabled false — constructs no embedder and no embeddings read
// surface (the FR-001 opt-in, FR-011 inert posture), while a server
// built with the section enabled constructs both: the real Ollama
// client New injects at construction time and the read surface over the
// same read-only store the view uses. The handler's not-configured
// error is the inert server's answer.
func TestSemanticSearch_ServerConstructorSeam(t *testing.T) {
	f := SeedFixtureDB(t)

	srv, err := New(Options{DBPath: f.DBPath, AllowlistFlag: f.ConvA})
	if err != nil {
		t.Fatalf("New without embeddings: %v", err)
	}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("close server without embeddings: %v", err)
		}
	})
	if srv.embedder != nil || srv.embeddings != nil {
		t.Errorf("server without an embeddings section constructed embedder %T and embeddings %T, want both nil", srv.embedder, srv.embeddings)
	}
	_, _, err = handleSemanticSearch(context.Background(), srv, &mcp.CallToolRequest{}, semanticSearchInput{Query: "anything"})
	if !errors.Is(err, errEmbeddingsNotConfigured) {
		t.Errorf("semantic_search without embeddings error = %v, want the not-configured condition", err)
	}

	srvOff, err := New(Options{
		DBPath:        f.DBPath,
		AllowlistFlag: f.ConvA,
		Embeddings:    &config.EmbeddingsConfig{Enabled: false, Model: semanticTestModel, Endpoint: "http://localhost:11434", Dimensions: semanticTestDims},
	})
	if err != nil {
		t.Fatalf("New with embeddings disabled: %v", err)
	}
	t.Cleanup(func() {
		if err := srvOff.Close(); err != nil {
			t.Errorf("close server with embeddings disabled: %v", err)
		}
	})
	if srvOff.embedder != nil || srvOff.embeddings != nil {
		t.Errorf("server with embeddings disabled constructed embedder %T and embeddings %T, want both nil (Enabled is the opt-in)", srvOff.embedder, srvOff.embeddings)
	}

	srvOn, err := New(Options{
		DBPath:        f.DBPath,
		AllowlistFlag: f.ConvA,
		Embeddings:    &config.EmbeddingsConfig{Enabled: true, Model: semanticTestModel, Endpoint: "http://localhost:11434", Dimensions: semanticTestDims},
	})
	if err != nil {
		t.Fatalf("New with embeddings enabled: %v", err)
	}
	t.Cleanup(func() {
		if err := srvOn.Close(); err != nil {
			t.Errorf("close server with embeddings enabled: %v", err)
		}
	})
	if srvOn.embedder == nil || srvOn.embeddings == nil {
		t.Fatalf("server with embeddings enabled constructed embedder %v embeddings %v, want both non-nil", srvOn.embedder, srvOn.embeddings)
	}
	if _, ok := srvOn.embedder.(*ollama.Client); !ok {
		t.Errorf("enabled server embedder = %T, want the real *ollama.Client New injects", srvOn.embedder)
	}
}

// TestSemanticSearch_RejectsInvalidQueries covers the input-validation
// rows of the contract's error table (task T023): the empty and
// whitespace-only query, the byte-counted 1024-byte cap (multibyte
// included), and the malformed conversation, from, and ts filters. Each
// rejection names its rule and its field, carries the operation name,
// and — pinned by the fake's call count — never reaches the embedder.
func TestSemanticSearch_RejectsInvalidQueries(t *testing.T) {
	f := SeedFixtureDB(t)
	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srv := newSemanticTestServer(t, f.DBPath, fake, f.ConvA)

	cases := []struct {
		name    string
		in      semanticSearchInput
		wantErr string
	}{
		{"empty query", semanticSearchInput{Query: ""}, "query is empty or whitespace-only"},
		{"whitespace-only query", semanticSearchInput{Query: " \t\n "}, "query is empty or whitespace-only"},
		{"oversized query", semanticSearchInput{Query: strings.Repeat("a", 1025)}, "exceeding the 1024-byte limit"},
		{"oversized multibyte query", semanticSearchInput{Query: strings.Repeat("é", 513)}, "exceeding the 1024-byte limit"},
		{"lowercase conversation", semanticSearchInput{Query: "alpha", Conversation: "c06serva"}, `conversation "c06serva" does not match`},
		{"lowercase from", semanticSearchInput{Query: "alpha", From: "u06ada"}, `from "u06ada" does not match`},
		{"non-canonical since", semanticSearchInput{Query: "alpha", Since: "yesterday"}, `since "yesterday" does not match`},
		{"integer-only until", semanticSearchInput{Query: "alpha", Until: "1796115600"}, `until "1796115600" does not match`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := callSemanticSearch(t, context.Background(), srv, tc.in)
			if err == nil {
				t.Fatalf("input %+v accepted, want a validation error", tc.in)
			}
			if out != nil {
				t.Errorf("rejected input produced a response, want nil")
			}
			if !strings.HasPrefix(err.Error(), semanticSearchToolName+":") {
				t.Errorf("error = %q, want the %q operation prefix", err.Error(), semanticSearchToolName)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
			}
		})
	}
	if got := fake.embedCalls(); got != 0 {
		t.Errorf("rejected inputs reached the embedder %d times, want zero (no Ollama call)", got)
	}
}

// TestSemanticSearch_EmptyAfterSanitizeQueriesAreRejected covers the
// spec-review iteration-3 finding 2 row of the error table (task T023):
// a query that passes input validation — non-empty, within the byte cap
// — but whose every codepoint the shared sanitization removes has no
// direction to embed, so it is a validation error naming the query, and
// the embedder is never called.
func TestSemanticSearch_EmptyAfterSanitizeQueriesAreRejected(t *testing.T) {
	f := SeedFixtureDB(t)
	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srv := newSemanticTestServer(t, f.DBPath, fake, f.ConvA)

	queries := []string{
		"\u202E\u200B\u200C\uFEFF", // bidi override and zero-width codepoints only
		"\x01\x02\x00\x1F",         // blocked control characters only
		" \u200B\u2069 ",           // zero-width codepoints around trimmable whitespace
	}
	for i, query := range queries {
		out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: query})
		if err == nil {
			t.Fatalf("query %d (%q) accepted, want the empty-after-sanitization error", i, query)
		}
		if out != nil {
			t.Errorf("query %d produced a response, want nil", i)
		}
		if !strings.Contains(err.Error(), "empty after sanitization") {
			t.Errorf("query %d error = %q, want it to name the empty-after-sanitization rule", i, err.Error())
		}
	}
	if got := fake.embedCalls(); got != 0 {
		t.Errorf("empty-after-sanitize queries reached the embedder %d times, want zero (no Ollama call)", got)
	}
}

// seedBulkSemanticCorpus embeds the fixture's 120 bulk top-level
// messages — all with the same direction — so paging tests have a
// deterministic same-score corpus whose only ordering is the store's
// message-id tie-break.
func seedBulkSemanticCorpus(t *testing.T, f *Fixture) {
	t.Helper()
	vectors := make([]semanticVector, 0, fixtureBulkTopLevel)
	for i := 1; i <= fixtureBulkTopLevel; i++ {
		vectors = append(vectors, semanticVector{
			conv: fixtureConvP,
			ts:   fmt.Sprintf("%d.%06d", fixtureBulkBaseTS, i),
			vec:  []float32{1, 0},
		})
	}
	seedFixtureEmbeddings(t, f.DBPath, vectors)
}

// TestSemanticSearch_PagingWindowClampsAndRefusesPastCap covers the
// paging-window rows of the input contract (task T023): an offset above
// the 10000 cap returns zero rows without error and never reaches the
// embedder, a negative offset resolves to the first page, a zero or
// negative limit resolves to the default page of 50, and a limit above
// the 200 maximum clamps to it — which over the 120-message corpus
// serves every hit with has_more false.
func TestSemanticSearch_PagingWindowClampsAndRefusesPastCap(t *testing.T) {
	// The 120-message same-score corpus this test seeds is one of the
	// slowest in the package under -race; -short keeps the fast
	// pre-commit loop skippable (TC-011, review-council finding 7).
	if testing.Short() {
		t.Skip("slow bulk-corpus paging test, skipped in -short mode")
	}
	f := SeedFixtureDB(t)
	seedBulkSemanticCorpus(t, f)

	// The refused window: offset 10001 is past the cap, so zero rows, no
	// error — and no embed: the refused window never reaches Ollama.
	refused := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srvRefused := newSemanticTestServer(t, f.DBPath, refused, fixtureConvP)
	out, err := callSemanticSearch(t, context.Background(), srvRefused, semanticSearchInput{Query: "bulk", Offset: 10001})
	if err != nil {
		t.Fatalf("offset past cap: %v", err)
	}
	if len(out.Results) != 0 || out.Pagination.HasMore {
		t.Errorf("offset past cap = %d results, has_more %v, want zero rows and no more", len(out.Results), out.Pagination.HasMore)
	}
	if got := refused.embedCalls(); got != 0 {
		t.Errorf("refused window reached the embedder %d times, want zero", got)
	}

	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srv := newSemanticTestServer(t, f.DBPath, fake, fixtureConvP)

	// A negative offset resolves to 0: the same first page as the
	// default window.
	outNegative, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "bulk", Offset: -5})
	if err != nil {
		t.Fatalf("negative offset: %v", err)
	}
	outDefault, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "bulk"})
	if err != nil {
		t.Fatalf("default window: %v", err)
	}
	for name, page := range map[string]*SemanticSearchResponse{"negative offset": outNegative, "default limit": outDefault} {
		if len(page.Results) != 50 || !page.Pagination.HasMore || page.Pagination.NextOffset != 50 {
			t.Errorf("%s = %d results, has_more %v, next_offset %d, want the default 50-row page with more", name, len(page.Results), page.Pagination.HasMore, page.Pagination.NextOffset)
		}
	}
	if !slices.Equal(semanticResultTSs(outNegative), semanticResultTSs(outDefault)) {
		t.Errorf("negative-offset page and default page disagree, want the identical first page")
	}

	// A negative limit resolves to the same default.
	outNegativeLimit, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "bulk", Limit: -3})
	if err != nil {
		t.Fatalf("negative limit: %v", err)
	}
	if len(outNegativeLimit.Results) != 50 || !outNegativeLimit.Pagination.HasMore {
		t.Errorf("negative limit = %d results, has_more %v, want the default 50-row page with more", len(outNegativeLimit.Results), outNegativeLimit.Pagination.HasMore)
	}

	// A limit above the maximum clamps to 200 — every one of the 120
	// hits fits inside it, so the page is the whole corpus with no more.
	outClamped, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "bulk", Limit: 500})
	if err != nil {
		t.Fatalf("limit above maximum: %v", err)
	}
	if len(outClamped.Results) != fixtureBulkTopLevel || outClamped.Pagination.HasMore {
		t.Errorf("limit 500 = %d results, has_more %v, want all %d with no more (limit clamped to 200)", len(outClamped.Results), outClamped.Pagination.HasMore, fixtureBulkTopLevel)
	}
}

// TestSemanticSearch_RanksByDescendingSimilarity covers the contract's
// ranking scenario (task T022): three embedded messages — one along the
// query direction, one at 0.8 cosine, one orthogonal — rank in
// descending similarity order with the exact cosine scores, the score
// field rides the wire shape, and a page holding every hit reports no
// more rows.
func TestSemanticSearch_RanksByDescendingSimilarity(t *testing.T) {
	f := SeedFixtureDB(t)
	seedFixtureEmbeddings(t, f.DBPath, []semanticVector{
		{conv: fixtureConvA, ts: fixturePlainTS, vec: []float32{1, 0}},    // the closest hit
		{conv: fixtureConvA, ts: fixtureFollowUpTS, vec: []float32{4, 3}}, // 0.8 cosine after the store's L2 normalization
		{conv: fixtureConvA, ts: fixtureDay2TS, vec: []float32{0, 1}},     // orthogonal — the last hit
	})
	srv := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, fixtureConvA)

	out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "memory pressure crash"})
	if err != nil {
		t.Fatalf("semantic search: %v", err)
	}
	if got := semanticResultTSs(out); !slices.Equal(got, []string{fixturePlainTS, fixtureFollowUpTS, fixtureDay2TS}) {
		t.Errorf("ranked ts = %v, want descending-similarity order [%s %s %s]", got, fixturePlainTS, fixtureFollowUpTS, fixtureDay2TS)
	}
	wantScores := []float64{1, 0.8, 0}
	for i, r := range out.Results {
		if math.Abs(r.Score-wantScores[i]) > 1e-6 {
			t.Errorf("result %d (%s) score = %v, want %v", i, r.TS, r.Score, wantScores[i])
		}
	}
	if out.Pagination.HasMore {
		t.Errorf("has_more = true, want false (three hits, one page)")
	}
	if blob := mustJSON(t, out); !strings.Contains(blob, "\"score\":") {
		t.Errorf("response JSON lacks the score field: %s", blob)
	}
}

// TestSemanticSearch_RestrictsToAllowlist covers SC-003 (task T022): a
// message outside the caller's allowlist never appears even when its
// vector matches the query exactly as well as an allowed message's —
// the authorization is the scan's, re-asserted at hydration — and the
// empty allowlist is the fail-closed declaration: zero results, no
// error, and no embed.
func TestSemanticSearch_RestrictsToAllowlist(t *testing.T) {
	f := SeedFixtureDB(t)
	seedFixtureEmbeddings(t, f.DBPath, []semanticVector{
		{conv: fixtureConvA, ts: fixturePlainTS, vec: []float32{1, 0}},
		{conv: fixtureConvB, ts: fixtureConvBPlainTS, vec: []float32{1, 0}}, // equally similar, outside ConvA's allowlist
	})

	srvA := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, fixtureConvA)
	outA, err := callSemanticSearch(t, context.Background(), srvA, semanticSearchInput{Query: "alpha"})
	if err != nil {
		t.Fatalf("search through %s's allowlist: %v", fixtureConvA, err)
	}
	if len(outA.Results) != 1 || outA.Results[0].TS != fixturePlainTS || outA.Results[0].ConversationID != fixtureConvA {
		t.Errorf("convA-scoped search = %v, want exactly %s's equally-similar hit", semanticResultTSs(outA), fixturePlainTS)
	}

	srvAB := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, fixtureConvA, fixtureConvB)
	outAB, err := callSemanticSearch(t, context.Background(), srvAB, semanticSearchInput{Query: "alpha"})
	if err != nil {
		t.Fatalf("search through both allowlists: %v", err)
	}
	got := semanticResultTSs(outAB)
	slices.Sort(got)
	if !slices.Equal(got, []string{fixturePlainTS, fixtureConvBPlainTS}) {
		t.Errorf("both-conversation search ts = %v, want both equally-similar hits", got)
	}

	none := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srvNone := newSemanticTestServer(t, f.DBPath, none)
	outNone, err := callSemanticSearch(t, context.Background(), srvNone, semanticSearchInput{Query: "alpha"})
	if err != nil {
		t.Fatalf("search through the empty allowlist: %v", err)
	}
	if len(outNone.Results) != 0 || outNone.Pagination.HasMore {
		t.Errorf("empty-allowlist search = %d results, has_more %v, want zero results and no error", len(outNone.Results), outNone.Pagination.HasMore)
	}
	if got := none.embedCalls(); got != 0 {
		t.Errorf("empty-allowlist search reached the embedder %d times, want zero (fail-closed embeds nothing)", got)
	}
}

// TestSemanticSearch_PagesPerStoreContract covers the paging rows of
// the output contract (task T022) over the 120-message same-score bulk
// corpus: the default page is 50 with has_more and the advancing
// next_offset, consecutive pages are disjoint and together cover every
// hit, the short tail page reports no more rows, and the deterministic
// tie-break keeps page composition stable across pages.
func TestSemanticSearch_PagesPerStoreContract(t *testing.T) {
	// The 120-message same-score corpus and the multi-page walk this test
	// drives make it one of the slowest in the package under -race;
	// -short keeps the fast pre-commit loop skippable (TC-011,
	// review-council finding 7).
	if testing.Short() {
		t.Skip("slow bulk-corpus paging test, skipped in -short mode")
	}
	f := SeedFixtureDB(t)
	seedBulkSemanticCorpus(t, f)
	srv := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, fixtureConvP)

	seen := make(map[string]bool)
	pages := []struct {
		offset    int
		wantCount int
		wantMore  bool
		wantNext  int
	}{
		{offset: 0, wantCount: 50, wantMore: true, wantNext: 50},
		{offset: 50, wantCount: 50, wantMore: true, wantNext: 100},
		{offset: 100, wantCount: 20, wantMore: false, wantNext: 0},
	}
	for i, p := range pages {
		out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "bulk", Limit: 50, Offset: p.offset})
		if err != nil {
			t.Fatalf("page at offset %d: %v", p.offset, err)
		}
		if len(out.Results) != p.wantCount {
			t.Errorf("page %d (offset %d) = %d results, want %d", i, p.offset, len(out.Results), p.wantCount)
		}
		if out.Pagination.HasMore != p.wantMore || out.Pagination.NextOffset != p.wantNext {
			t.Errorf("page %d (offset %d) pagination = has_more %v next_offset %d, want %v/%d", i, p.offset, out.Pagination.HasMore, out.Pagination.NextOffset, p.wantMore, p.wantNext)
		}
		for _, ts := range semanticResultTSs(out) {
			if seen[ts] {
				t.Errorf("page %d (offset %d) repeats ts %s across pages, want disjoint pages", i, p.offset, ts)
			}
			seen[ts] = true
		}
	}
	if len(seen) != fixtureBulkTopLevel {
		t.Errorf("pages covered %d distinct messages, want all %d", len(seen), fixtureBulkTopLevel)
	}
}

// TestSemanticSearch_SanitizesTheQueryBeforeEmbedding covers FR-013's
// query side (task T022, spec-review iteration-3 finding 2): the query
// runs through the shared pkg/sanitize normalization after validation
// and before embedding, so the embedder input carries no bidi override,
// no control character, and no invalid bytes — exactly the sanitized
// form, with no display framing — while the search itself still serves
// the matching document.
func TestSemanticSearch_SanitizesTheQueryBeforeEmbedding(t *testing.T) {
	f := SeedFixtureDB(t)
	seedFixtureEmbeddings(t, f.DBPath, []semanticVector{
		{conv: fixtureConvA, ts: fixturePlainTS, vec: []float32{1, 0}},
	})
	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srv := newSemanticTestServer(t, f.DBPath, fake, fixtureConvA)

	raw := "alpha \u202Eoverride\x01 \xff\xfe end"
	out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: raw})
	if err != nil {
		t.Fatalf("search with a hostile query: %v", err)
	}
	if len(out.Results) != 1 || out.Results[0].TS != fixturePlainTS {
		t.Errorf("hostile-query search ts = %v, want the one seeded hit", semanticResultTSs(out))
	}
	if got := fake.embedCalls(); got != 1 {
		t.Fatalf("embedder called %d times, want exactly one", got)
	}
	// Hand-derived expectation: the shared normalization removes the
	// bidi override and the control character, and the two adjacent
	// invalid bytes collapse to one U+FFFD — the words survive, and no
	// display framing rides the embedding input.
	want := "alpha override \uFFFD end"
	if got := fake.embedText(0); got != want {
		t.Errorf("embedder input = %q, want the sanitized form %q", got, want)
	}
	if got := fake.embedText(0); strings.ContainsAny(got, "\u202E\x01") {
		t.Errorf("embedder input carries hostile codepoints: %q", got)
	}
}

// TestSemanticSearch_UntrustedContentPayloads covers the result side of
// FR-009 (task T022): every hit's text renders through the
// untrusted-content pipeline — the exact sanitized body framed in the
// delimiters, valid UTF-8, the inner closing delimiter broken, one
// outer closing delimiter per message — even though the hits arrive by
// vector similarity rather than text match.
func TestSemanticSearch_UntrustedContentPayloads(t *testing.T) {
	f := SeedFixtureDB(t)
	seedUntrustedPayloads(t, f)
	payloads := untrustedPayloadCases()
	vectors := make([]semanticVector, 0, len(payloads)+1)
	for _, tc := range payloads {
		vectors = append(vectors, semanticVector{conv: fixtureConvU, ts: tc.ts, vec: []float32{1, 0}})
	}
	vectors = append(vectors, semanticVector{conv: fixtureConvU, ts: fixtureUntrustedReplyTS, vec: []float32{1, 0}})
	seedFixtureEmbeddings(t, f.DBPath, vectors)

	srv := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, fixtureConvU)
	out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "payload probe"})
	if err != nil {
		t.Fatalf("search over the payload surface: %v", err)
	}
	if len(out.Results) != len(vectors) {
		t.Fatalf("payload search = %d results, want all %d payload messages", len(out.Results), len(vectors))
	}
	wantBodies := make(map[string]string, len(vectors))
	for _, tc := range payloads {
		wantBodies[tc.ts] = tc.body
	}
	wantBodies[fixtureUntrustedReplyTS] = untrustedReplyBody
	for _, r := range out.Results {
		want, ok := wantBodies[r.TS]
		if !ok {
			t.Fatalf("unexpected hit at ts %s", r.TS)
		}
		if r.Text != untrustedFramed(want) {
			t.Errorf("hit at %s text = %q, want the exact sanitized body framed", r.TS, r.Text)
		}
		if !utf8.ValidString(r.Text) {
			t.Errorf("hit at %s text is not valid UTF-8", r.TS)
		}
		if n := strings.Count(r.Text, "<<< end untrusted Slack content >>>"); n != 1 {
			t.Errorf("hit at %s carries %d closing delimiters, want exactly the outer 1", r.TS, n)
		}
	}
}

// TestSemanticSearch_DimensionMismatchIsAStructuredError covers the
// dimension-mismatch row of the error table (task T022): a query vector
// whose length disagrees with the stored rows' dimensionality — the
// query-embedded-with-a-different-model condition — fails the scan with
// the structured DimensionMismatchError naming both dimensionalities
// and the rebuild remediation, never a silent skip.
func TestSemanticSearch_DimensionMismatchIsAStructuredError(t *testing.T) {
	f := SeedFixtureDB(t)
	seedFixtureEmbeddings(t, f.DBPath, []semanticVector{
		{conv: fixtureConvA, ts: fixturePlainTS, vec: []float32{1, 0}},
	})
	// The fake embeds in three dimensions against the two-dimensional
	// stored vectors.
	srv := newSemanticTestServer(t, f.DBPath, &fakeQueryEmbedder{vec: []float32{1, 0, 0}}, fixtureConvA)

	_, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "alpha"})
	if err == nil {
		t.Fatalf("dimension mismatch accepted, want the structured error")
	}
	var mismatch *store.DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("error = %v, want a *store.DimensionMismatchError", err)
	}
	if mismatch.GotDims != 3 || mismatch.WantDims != semanticTestDims {
		t.Errorf("mismatch = got %d want %d, want got 3 want %d", mismatch.GotDims, mismatch.WantDims, semanticTestDims)
	}
	if !strings.Contains(err.Error(), "rebuild") {
		t.Errorf("error = %q, want the rebuild remediation", err.Error())
	}
}

// TestSemanticSearch_ResponseCapTruncatesToWholeMessages covers FR-010
// through the tool (task T022): a large-limit request whose page would
// exceed the 256 KiB response cap truncates to whole messages, carries
// has_more with the advancing next_offset, keeps the serialized
// response under the cap, and — walking the advancing offsets — serves
// every message exactly once. The corpus is a bespoke database of forty
// 8 KiB messages (roughly 330 KiB presented), the same sizing the
// presenter's own cap test uses.
func TestSemanticSearch_ResponseCapTruncatesToWholeMessages(t *testing.T) {
	// The forty 8 KiB messages and the advancing-offset cap walk this test
	// drives make it the slowest in the package under -race; -short keeps
	// the fast pre-commit loop skippable (TC-011, review-council
	// finding 7).
	if testing.Short() {
		t.Skip("slow response-cap corpus test, skipped in -short mode")
	}
	const (
		capConv         = "C06SEMC"
		capMessageCount = 40
		capPayloadBytes = 8 << 10
	)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "slack.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open the cap corpus database: %v", err)
	}
	if err := s.PutConversations([]store.Conversation{
		{ID: capConv, Name: "eng-cap", Type: models.ConversationTypeChannel, Members: []string{fixtureUserAda}},
	}); err != nil {
		t.Fatalf("store the cap corpus conversation: %v", err)
	}
	records := make([]rawrecord.MessageRecord, 0, capMessageCount)
	for i := 1; i <= capMessageCount; i++ {
		records = append(records, fixtureRecord(
			capConv,
			fmt.Sprintf("%d.%06d", fixtureBulkBaseTS, i),
			fixtureUserAda,
			strings.Repeat("x", capPayloadBytes),
			"2026-12-04T09:00:30Z",
		))
	}
	if err := s.PutMessages(records); err != nil {
		t.Fatalf("store the cap corpus messages: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close the cap corpus database: %v", err)
	}
	vectors := make([]semanticVector, 0, capMessageCount)
	for i := 1; i <= capMessageCount; i++ {
		vectors = append(vectors, semanticVector{
			conv: capConv,
			ts:   fmt.Sprintf("%d.%06d", fixtureBulkBaseTS, i),
			vec:  []float32{1, 0},
		})
	}
	seedEmbeddings(t, dbPath, semanticTestModel, semanticTestDims, []string{capConv}, []string{fixtureDay4}, vectors)

	srv := newSemanticTestServer(t, dbPath, &fakeQueryEmbedder{vec: []float32{1, 0}}, capConv)

	// A limit above the maximum (clamped to 200) asks for the whole
	// corpus in one page; the response cap truncates it.
	out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "cap probe", Limit: 200})
	if err != nil {
		t.Fatalf("capped search: %v", err)
	}
	if len(out.Results) == 0 || len(out.Results) == capMessageCount {
		t.Fatalf("response carries %d messages, want a truncated page between 1 and %d", len(out.Results), capMessageCount)
	}
	if !out.Pagination.HasMore {
		t.Error("has_more = false for a truncated page, want true")
	}
	if want := len(out.Results); out.Pagination.NextOffset != want {
		t.Errorf("next_offset = %d, want %d (past exactly the returned messages)", out.Pagination.NextOffset, want)
	}
	if body := mustJSON(t, out); len(body) > maxResponseBytes {
		t.Errorf("serialized response = %d bytes, want at most %d", len(body), maxResponseBytes)
	}
	// Whole messages only: the last returned message's text is the
	// complete 8 KiB payload framed, never split.
	if last := out.Results[len(out.Results)-1]; last.Text != untrustedFramed(strings.Repeat("x", capPayloadBytes)) {
		t.Errorf("last message text = %d bytes, want the whole 8 KiB payload framed", len(last.Text))
	}

	// The advancing offset serves the rest: the walk covers every
	// message exactly once.
	seen := make(map[string]bool)
	for _, ts := range semanticResultTSs(out) {
		seen[ts] = true
	}
	offset := out.Pagination.NextOffset
	for len(seen) < capMessageCount {
		page, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "cap probe", Limit: 200, Offset: offset})
		if err != nil {
			t.Fatalf("walk page at offset %d: %v", offset, err)
		}
		if len(page.Results) == 0 {
			t.Fatalf("walk stopped at offset %d after %d of %d messages, want full coverage", offset, len(seen), capMessageCount)
		}
		for _, ts := range semanticResultTSs(page) {
			if seen[ts] {
				t.Fatalf("walk repeated ts %s, want every message exactly once", ts)
			}
			seen[ts] = true
		}
		if !page.Pagination.HasMore {
			break
		}
		offset = page.Pagination.NextOffset
	}
	if len(seen) != capMessageCount {
		t.Errorf("walk covered %d distinct messages, want all %d", len(seen), capMessageCount)
	}
}

// The graceful-degradation tests of spec 009's User Story 3 (tasks T025,
// T026, T028, and T029): a pre-embeddings database (schema version 1)
// opens, serves every v1 tool, and answers semantic_search with the
// structured unavailable error; Ollama down at query time is a tool error
// naming the condition, never a cached one; and the empty-query
// validation rules fire on degraded servers exactly as on healthy ones,
// before any server-state rung, with no Ollama call.

// downgradeToPreEmbeddings rewrites the fixture database into the
// pre-change shape a binary from before spec 009 would have left behind:
// the message_embeddings table dropped and PRAGMA user_version stamped
// back to 1. The checkpoint-then-close mirrors the writable Close the
// seeding path performs, so the read-only open the server performs next
// faces no write-ahead log to recover.
func downgradeToPreEmbeddings(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("downgrade to pre-embeddings: open %s: %v", dbPath, err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE message_embeddings`); err != nil {
		t.Fatalf("downgrade to pre-embeddings: drop table: %v", err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatalf("downgrade to pre-embeddings: stamp user_version: %v", err)
	}
	var busy, walFrames, checkpointed int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &walFrames, &checkpointed); err != nil {
		t.Fatalf("downgrade to pre-embeddings: checkpoint: %v", err)
	}
}

// TestSemanticSearch_PreChangeDatabaseServesFiveToolsAndDegrades pins US3's
// acceptance scenarios 2 and 3 and FR-011 (tasks T025 and T028): a database
// from before the embeddings migration — no table, user_version 1 — opens
// read-only without migration, serves all five v1 tools unharmed, and
// answers semantic_search with the structured unavailable error that names
// the condition, states embeddings are optional and rebuildable, and
// suggests the rebuild. The embedder is never called: the unavailable
// condition costs no Ollama round trip.
func TestSemanticSearch_PreChangeDatabaseServesFiveToolsAndDegrades(t *testing.T) {
	f := SeedFixtureDB(t)
	downgradeToPreEmbeddings(t, f.DBPath)

	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	srv := newSemanticTestServer(t, f.DBPath, fake, f.ConvA, f.ConvB)
	ctx := context.Background()

	// The five v1 tools serve normally over the pre-change database —
	// the FR-011 guarantee that an optional feature's absence never
	// regresses the existing surface.
	if _, out, err := handleListConversations(ctx, srv.View(), srv.Presenter(), &mcp.CallToolRequest{}, listConversationsInput{}); err != nil {
		t.Fatalf("list_conversations over the pre-change database: %v", err)
	} else if len(out.Conversations) == 0 {
		t.Error("list_conversations returned no conversations over the pre-change database")
	}

	if _, out, err := handleSearchMessages(ctx, srv.View(), srv.Presenter(), &mcp.CallToolRequest{}, searchMessagesInput{Query: f.TermPlain}); err != nil {
		t.Fatalf("search_messages over the pre-change database: %v", err)
	} else if len(out.Messages) == 0 {
		t.Error("search_messages found no messages over the pre-change database")
	}

	if _, out, err := handleGetThread(ctx, srv.View(), srv.Presenter(), &mcp.CallToolRequest{}, getThreadInput{Conversation: f.ConvA, ThreadTS: f.ThreadParentTS}); err != nil {
		t.Fatalf("get_thread over the pre-change database: %v", err)
	} else if out.Parent == nil || out.Parent.TS != f.ThreadParentTS || len(out.Replies) == 0 {
		t.Errorf("get_thread over the pre-change database: parent = %+v, %d replies, want the parent and its replies", out.Parent, len(out.Replies))
	}

	if _, out, err := handleGetContext(ctx, srv.View(), srv.Presenter(), &mcp.CallToolRequest{}, getContextInput{Conversation: f.ConvA, Date: f.Day1}); err != nil {
		t.Fatalf("get_context over the pre-change database: %v", err)
	} else if len(out.Messages) == 0 {
		t.Error("get_context returned no messages over the pre-change database")
	}

	if _, out, err := handleGetUser(ctx, srv.View(), srv.Presenter(), &mcp.CallToolRequest{}, getUserInput{ID: f.UserAda}); err != nil {
		t.Fatalf("get_user over the pre-change database: %v", err)
	} else if out.User == nil || out.User.DisplayName != "ada" {
		t.Errorf("get_user over the pre-change database: user = %+v, want ada", out.User)
	}

	// semantic_search degrades to the structured unavailable error — the
	// absent table surfaced as a named condition with the rebuild
	// remediation, never a schema error, never a server failure.
	_, err := callSemanticSearch(t, ctx, srv, semanticSearchInput{Query: "memory pressure"})
	if !errors.Is(err, errEmbeddingsUnavailable) {
		t.Fatalf("semantic_search over the pre-change database: error = %v, want the unavailable condition", err)
	}
	for _, want := range []string{
		"semantic_search:",
		"no embeddings available",
		"optional and rebuildable",
		"run get-out build with embeddings enabled",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("semantic_search over the pre-change database: error %q does not carry %q", err, want)
		}
	}
	if fake.embedCalls() != 0 {
		t.Errorf("embed calls = %d, want 0 (the unavailable condition costs no Ollama call)", fake.embedCalls())
	}
}

// TestSemanticSearch_OllamaDownAtQueryTimeIsAToolError pins task T026 and
// the contract's Error Cases table: Ollama down at query time is a tool
// error naming the condition and suggesting retry — the operation name and
// cause wrapped, the error chain intact — a hung Ollama surfaces as the
// deadline, and neither failure is cached: the very next call, with Ollama
// back, embeds and serves normally.
func TestSemanticSearch_OllamaDownAtQueryTimeIsAToolError(t *testing.T) {
	f := SeedFixtureDB(t)
	seedFixtureEmbeddings(t, f.DBPath, []semanticVector{
		{conv: fixtureConvA, ts: fixturePlainTS, vec: []float32{1, 0}},
	})
	cause := errors.New("ollama: dial tcp 127.0.0.1:11434: connect: connection refused")
	fake := &fakeQueryEmbedder{vec: []float32{1, 0}, err: cause}
	srv := newSemanticTestServer(t, f.DBPath, fake, fixtureConvA)

	_, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "memory pressure"})
	if err == nil {
		t.Fatal("semantic_search with Ollama down: no error, want the unreachable tool error")
	}
	if !errors.Is(err, cause) {
		t.Errorf("semantic_search with Ollama down: error = %v, want the cause in the chain", err)
	}
	for _, want := range []string{"semantic_search:", "embed query: Ollama unreachable, suggest retry", "connection refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("semantic_search with Ollama down: error %q does not carry %q", err, want)
		}
	}
	if fake.embedCalls() != 1 {
		t.Errorf("embed calls = %d, want 1 (one attempt, no automatic retry)", fake.embedCalls())
	}

	// A hung Ollama — the deadline expiring — is the timeout condition,
	// still a tool error, still one attempt.
	fake.err = context.DeadlineExceeded
	_, err = callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "memory pressure"})
	if err == nil {
		t.Fatal("semantic_search with a hung Ollama: no error, want the timeout tool error")
	}
	if !strings.Contains(err.Error(), "embed query: timed out") {
		t.Errorf("semantic_search with a hung Ollama: error = %v, want the timeout condition", err)
	}
	if fake.embedCalls() != 2 {
		t.Errorf("embed calls = %d, want 2 (one per query)", fake.embedCalls())
	}

	// No failure caching (task T026): the next call, with Ollama back,
	// embeds and serves normally — recovery needs no server restart.
	fake.err = nil
	out, err := callSemanticSearch(t, context.Background(), srv, semanticSearchInput{Query: "memory pressure"})
	if err != nil {
		t.Fatalf("semantic_search after recovery: %v", err)
	}
	if got := semanticResultTSs(out); !slices.Equal(got, []string{fixturePlainTS}) {
		t.Errorf("semantic_search after recovery: ranked ts = %v, want [%s]", got, fixturePlainTS)
	}
	if fake.embedCalls() != 3 {
		t.Errorf("embed calls = %d, want 3 (one per query, the failure never cached)", fake.embedCalls())
	}
}

// TestSemanticSearch_EmptyQueriesAreValidationErrorsOnDegradedServers pins
// task T029's serve half: the empty and empty-after-sanitization query
// rules hold identically on degraded servers — a server built without the
// embeddings section and one facing a pre-change database — because input
// validation runs before every server-state rung. A rejected query names
// the query, never the server's condition, and costs no Ollama call.
func TestSemanticSearch_EmptyQueriesAreValidationErrorsOnDegradedServers(t *testing.T) {
	f := SeedFixtureDB(t)
	downgradeToPreEmbeddings(t, f.DBPath)

	fake := &fakeQueryEmbedder{vec: []float32{1, 0}}
	preChange := newSemanticTestServer(t, f.DBPath, fake, f.ConvA)

	inert, err := New(Options{DBPath: f.DBPath, AllowlistFlag: f.ConvA})
	if err != nil {
		t.Fatalf("New without embeddings over the pre-change database: %v", err)
	}
	t.Cleanup(func() {
		if err := inert.Close(); err != nil {
			t.Errorf("close inert server: %v", err)
		}
	})

	queries := []struct {
		name     string
		query    string
		wantText string
	}{
		{name: "empty query", query: "", wantText: "query is empty or whitespace-only"},
		{name: "whitespace-only query", query: " \t\n ", wantText: "query is empty or whitespace-only"},
		{name: "bidi override and zero-width codepoints only", query: "\u202E\u200B\u200C\uFEFF", wantText: "query is empty after sanitization"},
		{name: "blocked control characters only", query: "\x01\x02\x00\x1F", wantText: "query is empty after sanitization"},
		{name: "zero-width codepoints around trimmable whitespace", query: " \u200B\u2069 ", wantText: "query is empty after sanitization"},
	}
	servers := []struct {
		name string
		srv  *Server
	}{
		{name: "server without an embeddings section", srv: inert},
		{name: "server over a pre-change database", srv: preChange},
	}
	for _, server := range servers {
		for _, q := range queries {
			_, err := callSemanticSearch(t, context.Background(), server.srv, semanticSearchInput{Query: q.query})
			if err == nil {
				t.Errorf("%s, %s: no error, want the validation error", server.name, q.name)
				continue
			}
			if !strings.Contains(err.Error(), "semantic_search:") || !strings.Contains(err.Error(), q.wantText) {
				t.Errorf("%s, %s: error = %v, want the validation error naming the query (%q)", server.name, q.name, err, q.wantText)
			}
			if errors.Is(err, errEmbeddingsNotConfigured) || errors.Is(err, errEmbeddingsUnavailable) {
				t.Errorf("%s, %s: error = %v, want a validation error, not the server's condition — a caller must be able to fix a rejected input on any server", server.name, q.name, err)
			}
		}
	}
	if fake.embedCalls() != 0 {
		t.Errorf("embed calls = %d, want 0 (no rejected query reached Ollama)", fake.embedCalls())
	}
}
