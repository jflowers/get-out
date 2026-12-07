package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Unit tests for the embeddings surface (009 contracts/ollama-embed.md):
// deterministic vectors, the dimension guard, the empty-input guard, and
// the 404 protocol fallback to /api/embeddings. Every test drives a real
// Client against an httptest fake through the WithHTTPClient seam.

const (
	// embedTestModel names the embeddings model in every request the tests
	// assert — the configured default from data-model.md §3.
	embedTestModel = "granite-embedding:30m"

	// embedFakeDims is the dimensionality of the deterministic fake's
	// vectors — the dimensionality the client must be configured with, or
	// learn from its first successful response.
	embedFakeDims = 4

	// embedVecTolerance is the slack vector-component assertions allow:
	// float32 rounding of the L2-normalized [3, 4, 0, 0] direction is the
	// only inexactness in the tests' arithmetic chain, orders of magnitude
	// below this.
	embedVecTolerance = 1e-6
)

// fakeEmbedVectors maps every input the deterministic fake knows to the raw
// float64 vector it answers with (the contract's Testability fake). The
// directions are chosen so the L2-normalized results are hand-checkable —
// [3, 4, 0, 0] normalizes to [0.6, 0.8, 0, 0] and the axis-aligned entries
// to their unit axes — and distinct per input, so input order stays
// observable in the output.
var fakeEmbedVectors = map[string][]float64{
	"hello world":   {3, 4, 0, 0},
	"second text":   {0, 2, 0, 0},
	"third message": {0, 0, 6, 0},
}

// fakeEmbedVector returns the deterministic raw vector for input, failing
// the test when the fake carries none: every request the client sends must
// be one the test scripted.
func fakeEmbedVector(t *testing.T, input string) []float64 {
	t.Helper()
	vec, ok := fakeEmbedVectors[input]
	if !ok {
		t.Errorf("deterministic fake has no vector for input %q", input)
		return nil
	}
	return vec
}

// newEmbedClient returns a Client pointed at srv under the embeddings test
// model, applying opts after the standard WithHTTPClient injection.
func newEmbedClient(srv *httptest.Server, opts ...Option) *Client {
	return NewClient(srv.URL, embedTestModel, append([]Option{WithHTTPClient(srv.Client())}, opts...)...)
}

// embedResponse writes a valid /api/embed response carrying vecs, one per
// input, in request order.
func embedResponse(w http.ResponseWriter, vecs [][]float64) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ollamaEmbedResponse{Embeddings: vecs}) //nolint:errcheck
}

// embeddingsResponse writes a valid /api/embeddings response carrying the
// single vec the legacy endpoint returns.
func embeddingsResponse(w http.ResponseWriter, vec []float64) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ollamaEmbeddingsResponse{Embedding: vec}) //nolint:errcheck
}

// assertVecAlmostEqual reports a test error unless got matches want element
// for element within embedVecTolerance.
func assertVecAlmostEqual(t *testing.T, got, want []float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("vector = %v (len %d), want %v (len %d)", got, len(got), want, len(want))
		return
	}
	for i := range want {
		if math.Abs(float64(got[i]-want[i])) > embedVecTolerance {
			t.Errorf("vector = %v, want %v (component %d: %g vs %g)", got, want, i, got[i], want[i])
			return
		}
	}
}

// ---------- Embed / EmbedBatch happy path (deterministic vectors) ----------

// TestEmbed_ReturnsDeterministicNormalizedVector pins the single-text happy
// path: one POST /api/embed carrying the model and the trimmed text in the
// contract's array form, one L2-normalized float32 vector back, and a repeat
// call over the same text returning the same vector now guarded by the
// learned dimensionality.
func TestEmbed_ReturnsDeterministicNormalizedVector(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method: %s", r.Method)
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("request Content-Type = %q, want application/json", ct)
		}
		var req ollamaEmbedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode /api/embed request: %v", err)
			return
		}
		if req.Model != embedTestModel {
			t.Errorf("request model = %q, want %q", req.Model, embedTestModel)
		}
		// The contract always sends the array form, and the client trims
		// before sending, so surrounding whitespace never reaches Ollama.
		if !slices.Equal(req.Input, []string{"hello world"}) {
			t.Errorf("request input = %q, want [\"hello world\"] (trimmed, array form)", req.Input)
		}
		requests.Add(1)
		embedResponse(w, [][]float64{fakeEmbedVector(t, "hello world")})
	}))
	defer srv.Close()

	client := newEmbedClient(srv)

	// Leading and trailing whitespace exercises the contract's trim step;
	// the L2-normalized [3, 4, 0, 0] direction is [3, 4]/5.
	vec, err := client.Embed(context.Background(), "  hello world \n")
	if err != nil {
		t.Fatalf("Embed() error: %v", err)
	}
	assertVecAlmostEqual(t, vec, []float32{0.6, 0.8, 0, 0})

	// The first successful response taught the dimensionality, so a repeat
	// call over the same text must return the same vector.
	again, err := client.Embed(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("repeat Embed() error: %v", err)
	}
	assertVecAlmostEqual(t, again, []float32{0.6, 0.8, 0, 0})
	if dims := client.EmbedDimensions(); dims != embedFakeDims {
		t.Errorf("EmbedDimensions() = %d, want %d learned from the response", dims, embedFakeDims)
	}
	if requests.Load() != 2 {
		t.Errorf("served %d /api/embed requests, want 2", requests.Load())
	}
}

// TestEmbedBatch_ReturnsOneVectorPerInputInOrder pins the batch happy path:
// the whole input array travels in one POST /api/embed and the response's
// vectors come back L2-normalized in input order — one HTTP call for the
// whole batch, not one per input.
func TestEmbedBatch_ReturnsOneVectorPerInputInOrder(t *testing.T) {
	inputs := []string{"hello world", "second text", "third message"}
	var batchCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			return
		}
		var req ollamaEmbedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode /api/embed request: %v", err)
			return
		}
		if !slices.Equal(req.Input, inputs) {
			t.Errorf("request input = %q, want the whole batch %q", req.Input, inputs)
		}
		batchCalls.Add(1)
		vecs := make([][]float64, len(req.Input))
		for i, input := range req.Input {
			vecs[i] = fakeEmbedVector(t, input)
		}
		embedResponse(w, vecs)
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	vecs, err := client.EmbedBatch(context.Background(), inputs)
	if err != nil {
		t.Fatalf("EmbedBatch() error: %v", err)
	}
	if len(vecs) != len(inputs) {
		t.Fatalf("EmbedBatch() returned %d vectors, want %d", len(vecs), len(inputs))
	}
	// Each input's direction is distinct, so order is observable: the
	// normalized [0, 2, 0, 0] and [0, 0, 6, 0] are the y and z unit axes.
	assertVecAlmostEqual(t, vecs[0], []float32{0.6, 0.8, 0, 0})
	assertVecAlmostEqual(t, vecs[1], []float32{0, 1, 0, 0})
	assertVecAlmostEqual(t, vecs[2], []float32{0, 0, 1, 0})
	if batchCalls.Load() != 1 {
		t.Errorf("served %d /api/embed requests, want 1 for the whole batch", batchCalls.Load())
	}
}

// ---------- dimension guard ----------

// TestEmbedBatch_DimensionMismatchFailsWholeBatch pins the configured-dims
// guard: WithEmbedDimensions fixes the expectation, a response of another
// dimensionality fails the whole batch with *DimensionMismatchError — no
// vector is truncated or padded — naming both dimensionalities.
func TestEmbedBatch_DimensionMismatchFailsWholeBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Three dimensions where the client expects four.
		embedResponse(w, [][]float64{{1, 2, 3}, {4, 5, 6}})
	}))
	defer srv.Close()

	client := newEmbedClient(srv, WithEmbedDimensions(embedFakeDims))
	vecs, err := client.EmbedBatch(context.Background(), []string{"hello world", "second text"})
	if err == nil {
		t.Fatal("EmbedBatch() expected a dimension-mismatch error, got nil")
	}
	if vecs != nil {
		t.Errorf("EmbedBatch() = %v on mismatch, want nil: the batch fails whole", vecs)
	}
	var mismatch *DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("EmbedBatch() error = %v, want *DimensionMismatchError", err)
	}
	if mismatch.Got != 3 || mismatch.Want != embedFakeDims {
		t.Errorf("mismatch = got %d want %d, want got 3 want %d", mismatch.Got, mismatch.Want, embedFakeDims)
	}
	if want := fmt.Sprintf("dimension mismatch: got 3 want %d", embedFakeDims); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

// TestEmbed_LearnsDimensionsThenGuardsLaterResponses pins the learned-dims
// path: with nothing configured, the first successful response teaches the
// dimensionality (EmbedDimensions reports it), and a later response of
// another dimensionality fails with the mismatch error.
func TestEmbed_LearnsDimensionsThenGuardsLaterResponses(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			// Three dimensions with norm 3: [1, 2, 2]/3.
			embedResponse(w, [][]float64{{1, 2, 2}})
		default:
			// Four dimensions against the learned three.
			embedResponse(w, [][]float64{{1, 2, 2, 2}})
		}
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	vec, err := client.Embed(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("Embed() error: %v", err)
	}
	assertVecAlmostEqual(t, vec, []float32{1.0 / 3.0, 2.0 / 3.0, 2.0 / 3.0})
	if dims := client.EmbedDimensions(); dims != 3 {
		t.Errorf("EmbedDimensions() = %d, want 3 learned from the first response", dims)
	}

	_, err = client.Embed(context.Background(), "hello world")
	var mismatch *DimensionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("second Embed() error = %v, want *DimensionMismatchError", err)
	}
	if mismatch.Got != 4 || mismatch.Want != 3 {
		t.Errorf("mismatch = got %d want %d, want got 4 want 3 (learned)", mismatch.Got, mismatch.Want)
	}
}

// TestWithEmbedDimensions_SetsOrIgnoresDimensionality pins the option's
// contract: a positive value becomes the enforced expectation, and
// non-positive values are ignored, leaving the dimensionality to be learned.
func TestWithEmbedDimensions_SetsOrIgnoresDimensionality(t *testing.T) {
	client := NewClient("http://localhost:11434", embedTestModel, WithEmbedDimensions(embedFakeDims))
	if dims := client.EmbedDimensions(); dims != embedFakeDims {
		t.Errorf("EmbedDimensions() = %d, want %d from WithEmbedDimensions", dims, embedFakeDims)
	}
	for _, dims := range []int{0, -1} {
		client := NewClient("http://localhost:11434", embedTestModel, WithEmbedDimensions(dims))
		if got := client.EmbedDimensions(); got != 0 {
			t.Errorf("WithEmbedDimensions(%d): EmbedDimensions() = %d, want 0 (ignored)", dims, got)
		}
	}
}

// TestEmbed_EmptyVectorInResponseIsRejected pins the guard's empty-vector
// rows: an empty embedding is an error whether the expectation is configured
// (a got-0 mismatch) or absent (the fallback endpoint's contract requires a
// non-empty embedding, and a zero-length learned expectation would silently
// disable the guard).
func TestEmbed_EmptyVectorInResponseIsRejected(t *testing.T) {
	cases := []struct {
		name      string
		dims      int // configured dimensionality; 0 leaves it to be learned
		wantInErr string
	}{
		{"configured expectation", embedFakeDims, fmt.Sprintf("dimension mismatch: got 0 want %d", embedFakeDims)},
		{"no expectation learned yet", 0, "empty embedding"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				embedResponse(w, [][]float64{{}})
			}))
			defer srv.Close()

			var opts []Option
			if tc.dims > 0 {
				opts = append(opts, WithEmbedDimensions(tc.dims))
			}
			client := newEmbedClient(srv, opts...)
			_, err := client.Embed(context.Background(), "hello world")
			if err == nil {
				t.Fatal("Embed() expected an error for an empty vector, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantInErr)
			}
		})
	}
}

// TestEmbed_ZeroNormVectorIsRejected pins the normalize step's zero-norm
// row: a vector with no direction is an error — cosine scoring could not
// rank it — naming the offending vector.
func TestEmbed_ZeroNormVectorIsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embedResponse(w, [][]float64{{0, 0, 0, 0}})
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	_, err := client.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed() expected an error for a zero-norm vector, got nil")
	}
	if !strings.Contains(err.Error(), "zero-norm embedding") {
		t.Errorf("error = %q, want it to contain %q", err, "zero-norm embedding")
	}
}

// TestEmbedBatch_RejectsWrongEmbeddingCount pins the response-count
// validation: a response carrying fewer embeddings than inputs is an error
// naming both counts.
func TestEmbedBatch_RejectsWrongEmbeddingCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embedResponse(w, [][]float64{fakeEmbedVector(t, "hello world")})
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	_, err := client.EmbedBatch(context.Background(), []string{"hello world", "second text"})
	if err == nil {
		t.Fatal("EmbedBatch() expected an error for a short response, got nil")
	}
	if !strings.Contains(err.Error(), "1 embeddings for 2 inputs") {
		t.Errorf("error = %q, want it to contain %q", err, "1 embeddings for 2 inputs")
	}
}

// ---------- empty-input guard ----------

// TestEmbedBatch_RejectsEmptyInputsWithoutHTTPCall pins the validation
// guard: an empty batch, or any input that is empty after trimming, is a
// validation error that never reaches Ollama.
func TestEmbedBatch_RejectsEmptyInputsWithoutHTTPCall(t *testing.T) {
	cases := []struct {
		name      string
		inputs    []string
		wantInErr string
	}{
		{"nil input slice", nil, "no inputs"},
		{"empty input slice", []string{}, "no inputs"},
		{"single empty string", []string{""}, "input 0 is empty"},
		{"whitespace-only input after a valid one", []string{"hello world", " \t\n "}, "input 1 is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected HTTP call to %s: empty input must fail validation first", r.URL.Path)
			}))
			defer srv.Close()

			client := newEmbedClient(srv)
			vecs, err := client.EmbedBatch(context.Background(), tc.inputs)
			if err == nil {
				t.Fatal("EmbedBatch() expected a validation error, got nil")
			}
			if vecs != nil {
				t.Errorf("EmbedBatch() = %v, want nil", vecs)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantInErr)
			}
		})
	}
}

// TestEmbed_EmptyTextIsRejectedWithoutHTTPCall pins the single-text wrapper:
// Embed's empty and whitespace-only texts take the same validation error,
// without an HTTP call.
func TestEmbed_EmptyTextIsRejectedWithoutHTTPCall(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"empty text", ""},
		{"whitespace-only text", " \t\n "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unexpected HTTP call to %s: empty text must fail validation first", r.URL.Path)
			}))
			defer srv.Close()

			client := newEmbedClient(srv)
			_, err := client.Embed(context.Background(), tc.text)
			if err == nil {
				t.Fatal("Embed() expected a validation error, got nil")
			}
			if !strings.Contains(err.Error(), "input 0 is empty") {
				t.Errorf("error = %q, want it to contain %q", err, "input 0 is empty")
			}
		})
	}
}

// ---------- fallback probe (404 -> /api/embeddings) ----------

// TestEmbed_FallsBackToLegacyEndpointOn404 pins the protocol fallback: a 404
// from /api/embed — the server predates the batch route — sends exactly one
// /api/embeddings request in the prompt form, and its vector comes back
// L2-normalized. The 404 is probed once: a protocol fallback, not a retry.
func TestEmbed_FallsBackToLegacyEndpointOn404(t *testing.T) {
	var embedProbes, legacyCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/embed":
			embedProbes.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/embeddings":
			legacyCalls.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("unexpected method on /api/embeddings: %s", r.Method)
				return
			}
			var req ollamaEmbeddingsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode /api/embeddings request: %v", err)
				return
			}
			if req.Model != embedTestModel {
				t.Errorf("legacy request model = %q, want %q", req.Model, embedTestModel)
			}
			if req.Prompt != "hello world" {
				t.Errorf("legacy prompt = %q, want %q", req.Prompt, "hello world")
			}
			embeddingsResponse(w, fakeEmbedVector(t, "hello world"))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	vec, err := client.Embed(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("Embed() error: %v", err)
	}
	assertVecAlmostEqual(t, vec, []float32{0.6, 0.8, 0, 0})
	if embedProbes.Load() != 1 {
		t.Errorf("probed /api/embed %d times, want 1 (a protocol fallback, not a retry)", embedProbes.Load())
	}
	if legacyCalls.Load() != 1 {
		t.Errorf("called /api/embeddings %d times, want 1", legacyCalls.Load())
	}
}

// TestEmbedBatch_FallbackRequestsOncePerInputInOrder pins the batch
// fallback: after the single 404 probe, the legacy endpoint serves one
// request per input — prompts in input order — and the vectors assemble in
// the same order.
func TestEmbedBatch_FallbackRequestsOncePerInputInOrder(t *testing.T) {
	inputs := []string{"hello world", "second text"}
	var embedProbes atomic.Int32
	var mu sync.Mutex
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/embed":
			embedProbes.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/api/embeddings":
			var req ollamaEmbeddingsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode /api/embeddings request: %v", err)
				return
			}
			mu.Lock()
			prompts = append(prompts, req.Prompt)
			mu.Unlock()
			embeddingsResponse(w, fakeEmbedVector(t, req.Prompt))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	vecs, err := client.EmbedBatch(context.Background(), inputs)
	if err != nil {
		t.Fatalf("EmbedBatch() error: %v", err)
	}
	if len(vecs) != len(inputs) {
		t.Fatalf("EmbedBatch() returned %d vectors, want %d", len(vecs), len(inputs))
	}
	assertVecAlmostEqual(t, vecs[0], []float32{0.6, 0.8, 0, 0})
	assertVecAlmostEqual(t, vecs[1], []float32{0, 1, 0, 0})

	mu.Lock()
	gotPrompts := slices.Clone(prompts)
	mu.Unlock()
	if !slices.Equal(gotPrompts, inputs) {
		t.Errorf("legacy prompts = %q, want the inputs in order %q", gotPrompts, inputs)
	}
	if embedProbes.Load() != 1 {
		t.Errorf("probed /api/embed %d times, want 1 for the whole batch", embedProbes.Load())
	}
}

// TestEmbed_FallbackFailsWhenLegacyEndpointAlsoMissing pins the terminal
// row: when the legacy endpoint 404s too, the error names it — the fallback
// is exhausted, not silently retried.
func TestEmbed_FallbackFailsWhenLegacyEndpointAlsoMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	_, err := client.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed() expected an error when both endpoints are missing, got nil")
	}
	if !strings.Contains(err.Error(), "/api/embeddings returned 404") {
		t.Errorf("error = %q, want it to contain %q", err, "/api/embeddings returned 404")
	}
}

// TestEmbed_Non404FailureNeverSelectsFallback pins the probe's
// classification boundary: only a 404 selects the protocol fallback. A 5xx
// is a transient failure — retried up to the policy's three retries, then
// reported — and the legacy endpoint is never consulted. The client's sleep
// seam collapses the backoff so the retries cost no real time.
func TestEmbed_Non404FailureNeverSelectsFallback(t *testing.T) {
	var embedCalls, legacyCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/embed":
			embedCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/api/embeddings":
			legacyCalls.Add(1)
			t.Errorf("unexpected /api/embeddings call: a 5xx must not select the fallback")
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newEmbedClient(srv)
	client.sleep = func(context.Context, time.Duration) error { return nil }

	_, err := client.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed() expected an error for a persistent 500, got nil")
	}
	if !strings.Contains(err.Error(), "unexpected status 500") {
		t.Errorf("error = %q, want it to contain %q", err, "unexpected status 500")
	}
	if !strings.Contains(err.Error(), "after 3 retries") {
		t.Errorf("error = %q, want it to contain %q", err, "after 3 retries")
	}
	if embedCalls.Load() != 4 {
		t.Errorf("attempted /api/embed %d times, want 4 (initial attempt plus 3 retries)", embedCalls.Load())
	}
	if legacyCalls.Load() != 0 {
		t.Errorf("called /api/embeddings %d times, want 0", legacyCalls.Load())
	}
}
