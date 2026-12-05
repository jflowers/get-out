package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// FR-021 credential hygiene: sentinel strings embedded in test records
// whose serialized text must never surface in a returned error.
const (
	markerToken = "xoxc-fake-token-SECRET"
	markerBody  = "sensitive-message-body-marker"
)

// wantTruncationMarker mirrors boundReason's truncation marker so the
// tests pin its exact text.
const wantTruncationMarker = "...[truncated]"

// capturedRequest is one request recorded by scriptedServer.
type capturedRequest struct {
	method      string
	contentType string
	body        string
}

// scriptedResponse is one scripted HTTP response.
type scriptedResponse struct {
	status int
	body   string
}

// scriptedServer is an httptest.Server that records every request it
// receives (method, Content-Type, body) and answers from a scripted
// sequence of responses; once the script is exhausted the final response
// repeats, which covers always-failing servers. Recording is
// mutex-guarded because handlers run on server goroutines and the suite
// runs -race. The script must contain at least one response.
type scriptedServer struct {
	*httptest.Server

	mu       sync.Mutex
	requests []capturedRequest
	script   []scriptedResponse
}

// startScriptedServer starts a scriptedServer serving script and closes
// it automatically when the test ends.
func startScriptedServer(t *testing.T, script ...scriptedResponse) *scriptedServer {
	t.Helper()
	s := &scriptedServer{script: script}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("scripted server: reading request body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.mu.Lock()
		s.requests = append(s.requests, capturedRequest{
			method:      r.Method,
			contentType: r.Header.Get("Content-Type"),
			body:        string(body),
		})
		resp := s.script[min(len(s.requests), len(s.script))-1]
		s.mu.Unlock()
		w.WriteHeader(resp.status)
		if _, err := io.WriteString(w, resp.body); err != nil {
			t.Errorf("scripted server: writing response body: %v", err)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// ingestURL returns the /ingest endpoint URL on the scripted server.
func (s *scriptedServer) ingestURL() string {
	return s.URL + "/ingest"
}

// requestCount reports how many requests the server has received.
func (s *scriptedServer) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// request returns the request captured at index i.
func (s *scriptedServer) request(i int) capturedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[i]
}

// ingestResponse builds a 200 body in the real ingest response shape
// (contracts/push.md): {"accepted":N,"duplicate":N,"rejected":N,
// "errors":[{"index":I,"reason":"..."}]}. Building it through the
// production Result type also pins the JSON tags against the wire
// contract.
func ingestResponse(t *testing.T, accepted, duplicate, rejected int, recordErrors ...RecordError) string {
	t.Helper()
	b, err := json.Marshal(Result{
		Accepted:  accepted,
		Duplicate: duplicate,
		Rejected:  rejected,
		Errors:    recordErrors,
	})
	if err != nil {
		t.Fatalf("marshaling ingest response: %v", err)
	}
	return string(b)
}

// batchOf returns n distinct minimal records; push treats records as
// opaque JSON payloads.
func batchOf(n int) []json.RawMessage {
	recs := make([]json.RawMessage, 0, n)
	for i := 0; i < n; i++ {
		recs = append(recs, json.RawMessage(fmt.Sprintf(`{"ts":"1712150400.%06d"}`, i)))
	}
	return recs
}

// markerRecords returns one record whose serialized text embeds the
// FR-021 sentinel markers.
func markerRecords() []json.RawMessage {
	return []json.RawMessage{
		json.RawMessage(`{"token":"` + markerToken + `","text":"` + markerBody + `"}`),
	}
}

// newPusher builds a Pusher from opts, failing the test on error.
func newPusher(t *testing.T, opts Options) *Pusher {
	t.Helper()
	p, err := New(opts)
	if err != nil {
		t.Fatalf("New(%+v): unexpected error: %v", opts, err)
	}
	return p
}

// assertZeroResult fails the test when res is not the zero Result.
func assertZeroResult(t *testing.T, res Result) {
	t.Helper()
	if res.Accepted != 0 || res.Duplicate != 0 || res.Rejected != 0 || len(res.Errors) != 0 {
		t.Errorf("result = %+v, want the zero Result", res)
	}
}

func TestNew_RejectsEmptyIngestURL(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Errorf("New(Options{}) succeeded, want an error for the missing IngestURL")
	}
}

func TestNew_Defaults(t *testing.T) {
	const url = "http://127.0.0.1:8765/ingest"

	custom := &http.Client{Timeout: 5 * time.Second}
	p := newPusher(t, Options{IngestURL: url, Client: custom})
	if p.opts.MaxRetries != 3 {
		t.Errorf("resolved MaxRetries = %d, want the default 3 (zero means default)", p.opts.MaxRetries)
	}
	if p.client != custom {
		t.Errorf("client = %v, want the injected *http.Client", p.client)
	}

	def := newPusher(t, Options{IngestURL: url})
	if def.client == nil {
		t.Fatalf("client = nil, want a default *http.Client")
	}
	if def.client.Timeout != 30*time.Second {
		t.Errorf("default client Timeout = %v, want 30s", def.client.Timeout)
	}
}

func TestPostBatch_AcceptedBatchIsAnAck(t *testing.T) {
	recs := batchOf(3)
	srv := startScriptedServer(t, scriptedResponse{
		status: http.StatusOK,
		// The contract example pairs rejected=0 with an informational
		// errors entry (a duplicate note); such entries must not fail
		// the batch.
		body: ingestResponse(t, 3, 0, 0, RecordError{Index: 1, Reason: "duplicate"}),
	})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	got, err := p.PostBatch(context.Background(), recs)
	if err != nil {
		t.Fatalf("PostBatch(accepted batch) = unexpected error: %v", err)
	}
	if got.Accepted != 3 || got.Duplicate != 0 || got.Rejected != 0 {
		t.Errorf("counts = accepted %d, duplicate %d, rejected %d; want 3, 0, 0",
			got.Accepted, got.Duplicate, got.Rejected)
	}
	if len(got.Errors) != 1 || got.Errors[0].Index != 1 || got.Errors[0].Reason != "duplicate" {
		t.Errorf("errors = %+v, want one entry {Index:1 Reason:%q}", got.Errors, "duplicate")
	}

	// Wire contract (FR-006): one bare JSON array POST.
	req := srv.request(0)
	if req.method != http.MethodPost {
		t.Errorf("request method = %q, want POST", req.method)
	}
	if req.contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", req.contentType)
	}
	var wire []json.RawMessage
	if err := json.Unmarshal([]byte(req.body), &wire); err != nil {
		t.Fatalf("request body is not a single JSON array: %v\nbody: %s", err, req.body)
	}
	if len(wire) != len(recs) {
		t.Fatalf("request array holds %d elements, want %d", len(wire), len(recs))
	}
	for i := range wire {
		if string(wire[i]) != string(recs[i]) {
			t.Errorf("wire element %d = %s, want %s", i, wire[i], recs[i])
		}
	}
}

func TestPostBatch_DuplicatesAreAcks(t *testing.T) {
	cases := []struct {
		name      string
		accepted  int
		duplicate int
	}{
		{"all duplicates", 0, 2},
		{"accepted and duplicate mixed", 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recs := batchOf(2)
			srv := startScriptedServer(t, scriptedResponse{
				status: http.StatusOK,
				body:   ingestResponse(t, tc.accepted, tc.duplicate, 0),
			})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})

			got, err := p.PostBatch(context.Background(), recs)
			if err != nil {
				t.Fatalf("PostBatch(duplicate ack) = unexpected error: %v", err)
			}
			if got.Accepted != tc.accepted || got.Duplicate != tc.duplicate || got.Rejected != 0 {
				t.Errorf("counts = accepted %d, duplicate %d, rejected %d; want %d, %d, 0",
					got.Accepted, got.Duplicate, got.Rejected, tc.accepted, tc.duplicate)
			}
		})
	}
}

func TestPostBatch_RejectedBatchFailsWholeBatch(t *testing.T) {
	oversizedReason := strings.Repeat("y", 600)
	cases := []struct {
		name      string
		accepted  int
		rejected  int
		errors    []RecordError
		wantParts []string
		maxMsgLen int // when > 0, also assert the message length stays bounded
	}{
		{
			name:      "mixed accepted and rejected",
			accepted:  2,
			rejected:  1,
			errors:    []RecordError{{Index: 2, Reason: "schema validation failed"}},
			wantParts: []string{"rejected 1 of 3 records", "first rejection index 2", "schema validation failed"},
		},
		{
			name:      "oversized reason is bounded",
			accepted:  0,
			rejected:  1,
			errors:    []RecordError{{Index: 0, Reason: oversizedReason}},
			wantParts: []string{"rejected 1 of 1 records", "first rejection index 0"},
			maxMsgLen: maxReasonBytes + 128,
		},
		{
			name:      "no reason reported",
			accepted:  0,
			rejected:  2,
			errors:    nil,
			wantParts: []string{"rejected 2 of 2 records", "no reason reported"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recs := batchOf(tc.accepted + tc.rejected)
			srv := startScriptedServer(t, scriptedResponse{
				status: http.StatusOK,
				body:   ingestResponse(t, tc.accepted, 0, tc.rejected, tc.errors...),
			})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})

			got, err := p.PostBatch(context.Background(), recs)
			if err == nil {
				t.Fatalf("PostBatch(rejected batch) = nil error, want a whole-batch failure (FR-009)")
			}
			assertZeroResult(t, got)
			msg := err.Error()
			if !strings.HasPrefix(msg, "push:") {
				t.Errorf("error message %q does not start with %q", msg, "push:")
			}
			for _, part := range tc.wantParts {
				if !strings.Contains(msg, part) {
					t.Errorf("error message %q does not contain %q", msg, part)
				}
			}
			if tc.maxMsgLen > 0 && len(msg) > tc.maxMsgLen {
				t.Errorf("error message length = %d, want bounded near %d (FR-021)", len(msg), maxReasonBytes)
			}
			// FR-009: a 200 ack-policy failure is terminal, not retried.
			if n := srv.requestCount(); n != 1 {
				t.Errorf("server saw %d requests, want 1 (a rejected batch is not retried)", n)
			}
		})
	}
}

func TestPostBatch_ResponseMustAccountForBatch(t *testing.T) {
	cases := []struct {
		name     string
		response string
		wantIn   string
	}{
		{
			name:     "counts under-sum",
			response: ingestResponse(t, 0, 0, 0),
			wantIn:   "= 0, but batch has 1 records",
		},
		{
			name:     "counts over-sum",
			response: ingestResponse(t, 2, 0, 0),
			wantIn:   "= 2, but batch has 1 records",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startScriptedServer(t, scriptedResponse{status: http.StatusOK, body: tc.response})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})

			got, err := p.PostBatch(context.Background(), batchOf(1))
			if err == nil {
				t.Fatalf("PostBatch(unaccounted response) = nil error, want an accounting failure")
			}
			assertZeroResult(t, got)
			msg := err.Error()
			if !strings.HasPrefix(msg, "push:") {
				t.Errorf("error message %q does not start with %q", msg, "push:")
			}
			if !strings.Contains(msg, tc.wantIn) {
				t.Errorf("error message %q does not contain %q", msg, tc.wantIn)
			}
		})
	}
}

func TestPostBatch_EntityTooLargeFailsFast(t *testing.T) {
	srv := startScriptedServer(t, scriptedResponse{status: http.StatusRequestEntityTooLarge})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	got, err := p.PostBatch(context.Background(), batchOf(1))
	if err == nil {
		t.Fatalf("PostBatch(413) = nil error, want a transport failure")
	}
	assertZeroResult(t, got)
	if !strings.Contains(err.Error(), "batch too large") {
		t.Errorf("error message %q does not mention %q", err.Error(), "batch too large")
	}
	if n := srv.requestCount(); n != 1 {
		t.Errorf("server saw %d requests, want exactly 1 (413 is not retried)", n)
	}
}

func TestPostBatch_Retries5xxThenSucceeds(t *testing.T) {
	srv := startScriptedServer(t,
		scriptedResponse{status: http.StatusInternalServerError},
		scriptedResponse{status: http.StatusOK, body: ingestResponse(t, 1, 0, 0)},
	)
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	got, err := p.PostBatch(context.Background(), batchOf(1))
	if err != nil {
		t.Fatalf("PostBatch(500 then 200) = unexpected error: %v", err)
	}
	if got.Accepted != 1 {
		t.Errorf("accepted = %d, want 1", got.Accepted)
	}
	if n := srv.requestCount(); n != 2 {
		t.Errorf("server saw %d requests, want exactly 2 (initial + 1 retry)", n)
	}
}

func TestPostBatch_5xxExhaustsRetries(t *testing.T) {
	srv := startScriptedServer(t, scriptedResponse{status: http.StatusInternalServerError})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()}) // default MaxRetries 3

	got, err := p.PostBatch(context.Background(), batchOf(1))
	if err == nil {
		t.Fatalf("PostBatch(always 500) = nil error, want a transport failure")
	}
	assertZeroResult(t, got)
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error message %q does not mention the status 500", err.Error())
	}
	if n := srv.requestCount(); n != 4 {
		t.Errorf("server saw %d requests, want exactly 4 (initial + 3 retries)", n)
	}
}

func TestPostBatch_NetworkErrorRetriesThenFails(t *testing.T) {
	// Reserve a loopback port and release it so the endpoint refuses
	// connections.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a loopback port: %v", err)
	}
	url := "http://" + l.Addr().String() + "/ingest"
	if err := l.Close(); err != nil {
		t.Fatalf("releasing the loopback port: %v", err)
	}

	p := newPusher(t, Options{IngestURL: url, MaxRetries: 1})

	got, err := p.PostBatch(context.Background(), batchOf(1))
	if err == nil {
		t.Fatalf("PostBatch(network refused) = nil error, want a transport failure")
	}
	assertZeroResult(t, got)
	if !strings.Contains(err.Error(), url) {
		t.Errorf("error message %q does not contain the ingest URL %q", err.Error(), url)
	}
}

func TestPostBatch_EmptyBatchSkipsHTTP(t *testing.T) {
	srv := startScriptedServer(t, scriptedResponse{status: http.StatusOK, body: ingestResponse(t, 1, 0, 0)})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	for _, tc := range []struct {
		name  string
		batch []json.RawMessage
	}{
		{"nil slice", nil},
		{"empty slice", []json.RawMessage{}},
	} {
		got, err := p.PostBatch(context.Background(), tc.batch)
		if err != nil {
			t.Errorf("%s: PostBatch = unexpected error: %v", tc.name, err)
		}
		assertZeroResult(t, got)
	}
	if n := srv.requestCount(); n != 0 {
		t.Errorf("server saw %d requests, want 0 (an empty batch skips HTTP)", n)
	}
}

func TestPostBatch_ErrorPathsLeakNoRecordContent(t *testing.T) {
	// Every sub-case drives a distinct failure path with records whose
	// serialized text embeds the FR-021 sentinel markers; no returned
	// error may echo either marker.
	cases := []struct {
		name string
		run  func(t *testing.T) error
	}{
		{"400 with sanitized body", func(t *testing.T) error {
			srv := startScriptedServer(t, scriptedResponse{
				status: http.StatusBadRequest,
				// Like the real ingest, the body names only an index and
				// a reason — never record content.
				body: `{"error":"record rejected","index":0,"reason":"schema validation failed"}`,
			})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})
			_, err := p.PostBatch(context.Background(), markerRecords())
			return err
		}},
		{"413 batch too large", func(t *testing.T) error {
			srv := startScriptedServer(t, scriptedResponse{status: http.StatusRequestEntityTooLarge})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})
			_, err := p.PostBatch(context.Background(), markerRecords())
			return err
		}},
		{"exhausted 5xx retries", func(t *testing.T) error {
			srv := startScriptedServer(t, scriptedResponse{status: http.StatusInternalServerError})
			p := newPusher(t, Options{IngestURL: srv.ingestURL(), MaxRetries: 1})
			_, err := p.PostBatch(context.Background(), markerRecords())
			return err
		}},
		{"network refused", func(t *testing.T) error {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("reserving a loopback port: %v", err)
			}
			url := "http://" + l.Addr().String() + "/ingest"
			if err := l.Close(); err != nil {
				t.Fatalf("releasing the loopback port: %v", err)
			}
			p := newPusher(t, Options{IngestURL: url, MaxRetries: 1})
			_, err = p.PostBatch(context.Background(), markerRecords())
			return err
		}},
		{"200 with rejected and sanitized reason", func(t *testing.T) error {
			srv := startScriptedServer(t, scriptedResponse{
				status: http.StatusOK,
				body:   ingestResponse(t, 0, 0, 1, RecordError{Index: 0, Reason: "schema validation failed"}),
			})
			p := newPusher(t, Options{IngestURL: srv.ingestURL()})
			_, err := p.PostBatch(context.Background(), markerRecords())
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t)
			if err == nil {
				t.Fatalf("PostBatch on the %s path returned nil error, want an error", tc.name)
			}
			msg := err.Error()
			for _, marker := range []string{markerToken, markerBody} {
				if strings.Contains(msg, marker) {
					t.Errorf("error message leaks %q: %s", marker, msg)
				}
			}
		})
	}
}

func TestPostBatch_CancelledContextStopsRetrying(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		// Cancel while serving the first request, i.e. strictly before
		// the first retry's backoff select observes it. Whether the
		// in-flight response reaches the client or the request fails
		// with the context error, the retry loop must stop at the next
		// backoff select and return context.Canceled.
		cancel()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := newPusher(t, Options{IngestURL: srv.URL + "/ingest"})

	got, err := p.PostBatch(ctx, batchOf(1))
	if err == nil {
		t.Fatalf("PostBatch(cancelled context) = nil error, want context.Canceled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want errors.Is(err, context.Canceled) to hold", err)
	}
	assertZeroResult(t, got)
	if n := requests.Load(); n != 1 {
		t.Errorf("server saw %d requests, want 1 (cancellation stops the retry loop)", n)
	}
}

// TestPostBatch_Malformed200BodyFailsClosed pins the 200-parsing
// fail-closed path: a 200 whose body is not the ack JSON shape must
// surface as a "parsing response" error with the zero Result — never a
// nil error or partial Result a caller would read as an ack (FR-009's
// callers MUST NOT advance checkpoint state on error).
func TestPostBatch_Malformed200BodyFailsClosed(t *testing.T) {
	srv := startScriptedServer(t, scriptedResponse{status: http.StatusOK, body: "not-json"})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	got, err := p.PostBatch(context.Background(), batchOf(1))
	if err == nil {
		t.Fatalf("PostBatch(malformed 200 body) = nil error, want the parsing failure (never an ack)")
	}
	assertZeroResult(t, got)
	msg := err.Error()
	if !strings.HasPrefix(msg, "push:") {
		t.Errorf("error message %q does not start with %q", msg, "push:")
	}
	if !strings.Contains(msg, "parsing response") {
		t.Errorf("error message %q does not name the parsing step", msg)
	}
	// The malformed 200 is terminal, not retried.
	if n := srv.requestCount(); n != 1 {
		t.Errorf("server saw %d requests, want exactly 1 (a malformed 200 is not retried)", n)
	}
}

// TestPostBatch_InvalidURLFailsFast pins the request-creation fail-fast
// path: a malformed IngestURL must fail PostBatch immediately with the
// "creating request" error — a return, not a retry — because no HTTP
// attempt can be built from the URL at all.
func TestPostBatch_InvalidURLFailsFast(t *testing.T) {
	p := newPusher(t, Options{IngestURL: "http://["})

	start := time.Now()
	got, err := p.PostBatch(context.Background(), batchOf(1))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("PostBatch(malformed IngestURL) = nil error, want the request-creation failure")
	}
	assertZeroResult(t, got)
	msg := err.Error()
	if !strings.HasPrefix(msg, "push:") {
		t.Errorf("error message %q does not start with %q", msg, "push:")
	}
	if !strings.Contains(msg, "creating request") {
		t.Errorf("error message %q does not name the request-creation step", msg)
	}
	// No retry loop ran: the retry backoffs alone would sleep 100+200+300ms,
	// so anything near-instantaneous proves the creation error returned on
	// the first attempt. (The error text above is the primary pin; this
	// bound only discriminates the immediate return from a retried path.)
	if elapsed >= 2*time.Second {
		t.Errorf("PostBatch took %v on a malformed URL, want an immediate return (a retried path would burn the backoffs)", elapsed)
	}
}

// TestPostBatch_MalformedBatchFailsMarshal pins the batch-encoding
// fail-fast path: a batch element that cannot marshal (an invalid
// json.RawMessage) fails PostBatch immediately with the "marshaling batch"
// error — before any HTTP attempt, so no retry backoff is burned and the
// server never hears the request.
func TestPostBatch_MalformedBatchFailsMarshal(t *testing.T) {
	srv := startScriptedServer(t, scriptedResponse{status: http.StatusOK, body: `{}`})
	p := newPusher(t, Options{IngestURL: srv.ingestURL()})

	start := time.Now()
	got, err := p.PostBatch(context.Background(), []json.RawMessage{json.RawMessage(`{invalid`)})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("PostBatch(unmarshalable batch element) = nil error, want the marshal failure")
	}
	assertZeroResult(t, got)
	msg := err.Error()
	if !strings.HasPrefix(msg, "push:") {
		t.Errorf("error message %q does not start with %q", msg, "push:")
	}
	if !strings.Contains(msg, "marshaling batch") {
		t.Errorf("error message %q does not name the marshaling step", msg)
	}
	if n := srv.requestCount(); n != 0 {
		t.Errorf("server saw %d requests, want 0 (the failure precedes any HTTP attempt)", n)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("PostBatch took %v on a malformed batch, want an immediate return (the failure precedes the retry loop)", elapsed)
	}
}

func TestBoundReason_TruncatesSafely(t *testing.T) {
	if got := boundReason("schema validation failed"); got != "schema validation failed" {
		t.Errorf("boundReason(short) = %q, want it unchanged", got)
	}

	ascii := strings.Repeat("x", maxReasonBytes+100)
	got := boundReason(ascii)
	if !strings.HasPrefix(got, ascii[:maxReasonBytes]) {
		t.Errorf("boundReason(ascii) = %q, want the first %d bytes preserved", got, maxReasonBytes)
	}
	if !strings.HasSuffix(got, wantTruncationMarker) {
		t.Errorf("boundReason(ascii) = %q, want the %q marker", got, wantTruncationMarker)
	}

	// 3-byte runes: byte 256 falls mid-rune, so the cut must back up to
	// a rune boundary instead of splitting a rune.
	multi := strings.Repeat("世", 300)
	got = boundReason(multi)
	if !utf8.ValidString(got) {
		t.Errorf("boundReason(multi-byte) produced invalid UTF-8: %q", got)
	}
	if !strings.HasPrefix(got, multi[:255]) {
		t.Errorf("boundReason(multi-byte) = %q, want the first %d bytes preserved", got, 255)
	}
	if !strings.HasSuffix(got, wantTruncationMarker) {
		t.Errorf("boundReason(multi-byte) = %q, want the %q marker", got, wantTruncationMarker)
	}
}
