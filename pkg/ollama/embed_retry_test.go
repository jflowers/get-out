package ollama

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for the embed retry policy and redirect guard — the part of the
// embed surface embed_test.go's always-succeed fakes never drives: bounded
// exponential backoff with full jitter, a server Retry-After in place of
// the computed backoff (capped at embedRetryAfterCap), WithEmbedRetries
// (zero = one attempt and fail fast, negative clamps to zero), retry
// exhaustion, and the never-follow redirect guard with its typed
// RedirectError. The sleep seam (Client.sleep) keeps every test real-time
// free: delays are captured and asserted, never slept.

// scriptedResponse is one scripted embed POST answer: a status plus
// optional headers (Retry-After, Location).
type scriptedResponse struct {
	status  int
	headers map[string]string
}

// newScriptedEmbedServer answers embed POSTs with the scripted responses
// in order, then with a valid embed response for "hello world" forever
// after — the success a retried request eventually reaches. It returns the
// server and the POST counter. Scripts here never use 404, so every
// request stays on /api/embed (the protocol fallback is embed_test.go's).
func newScriptedEmbedServer(t *testing.T, script []scriptedResponse) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			return
		}
		i := int(calls.Add(1)) - 1
		if i < len(script) {
			s := script[i]
			for k, v := range s.headers {
				w.Header().Set(k, v)
			}
			w.WriteHeader(s.status)
			return
		}
		embedResponse(w, [][]float64{fakeEmbedVector(t, "hello world")})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// countingSleep captures the delays embedPost would sleep between retries
// and returns nil (or err when set) immediately, so retry tests never wait
// real time while still asserting the delay values the policy computed.
type countingSleep struct {
	mu     sync.Mutex
	delays []time.Duration
	err    error
}

func (s *countingSleep) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	s.delays = append(s.delays, d)
	err := s.err
	s.mu.Unlock()
	return err
}

// recorded returns a copy of the captured delays.
func (s *countingSleep) recorded() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.delays...)
}

// injectSleep replaces the client's sleep seam, returning the recorder.
func injectSleep(c *Client) *countingSleep {
	s := &countingSleep{}
	c.sleep = s.sleep
	return s
}

// TestEmbed_RetriesTransientFailureThenSucceeds pins the default policy:
// a 503 is re-attempted (default embedMaxRetries), the wait between
// attempts is one full-jitter draw from [0, embedBaseDelay] — the
// attempt-0 ceiling — and the retried request succeeds.
func TestEmbed_RetriesTransientFailureThenSucceeds(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{{status: http.StatusServiceUnavailable}})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	vec, err := c.Embed(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("Embed after one transient failure: %v", err)
	}
	assertVecAlmostEqual(t, vec, []float32{0.6, 0.8, 0, 0})
	if got := calls.Load(); got != 2 {
		t.Errorf("embed POSTs = %d, want 2 (one failed, one retried)", got)
	}
	delays := sleep.recorded()
	if len(delays) != 1 {
		t.Fatalf("sleep calls = %d, want 1", len(delays))
	}
	if d := delays[0]; d < 0 || d >= embedBaseDelay {
		t.Errorf("backoff delay = %v, want one full-jitter draw from [0, %v)", d, embedBaseDelay)
	}
}

// TestEmbed_RetryAfterHeaderOverridesComputedBackoff pins the server
// Retry-After's precedence: a parseable header replaces the jittered
// backoff entirely, so the captured delay is exactly the header's seconds.
func TestEmbed_RetryAfterHeaderOverridesComputedBackoff(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{{
		status:  http.StatusTooManyRequests,
		headers: map[string]string{"Retry-After": "7"},
	}})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	if _, err := c.Embed(context.Background(), "hello world"); err != nil {
		t.Fatalf("Embed after a 429 with Retry-After: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("embed POSTs = %d, want 2", got)
	}
	delays := sleep.recorded()
	if len(delays) != 1 || delays[0] != 7*time.Second {
		t.Errorf("sleep delays = %v, want exactly [7s] (Retry-After replaces the computed backoff)", delays)
	}
}

// TestEmbed_RetryAfterCapsAtSixtySeconds pins the cap: a server asking for
// more than embedRetryAfterCap is honored only up to the cap, so a
// misbehaving endpoint cannot stall a build unboundedly.
func TestEmbed_RetryAfterCapsAtSixtySeconds(t *testing.T) {
	srv, _ := newScriptedEmbedServer(t, []scriptedResponse{{
		status:  http.StatusServiceUnavailable,
		headers: map[string]string{"Retry-After": "120"},
	}})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	if _, err := c.Embed(context.Background(), "hello world"); err != nil {
		t.Fatalf("Embed after a 503 with a large Retry-After: %v", err)
	}
	delays := sleep.recorded()
	if len(delays) != 1 || delays[0] != embedRetryAfterCap {
		t.Errorf("sleep delays = %v, want exactly [%v] (Retry-After capped)", delays, embedRetryAfterCap)
	}
}

// TestEmbed_RetryAfterZeroMeansImmediateRetry pins the zero-header
// distinction: "Retry-After: 0" is a present, parseable header asking for
// an immediate retry, so the captured delay is exactly zero rather than a
// computed backoff draw.
func TestEmbed_RetryAfterZeroMeansImmediateRetry(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{{
		status:  http.StatusTooManyRequests,
		headers: map[string]string{"Retry-After": "0"},
	}})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	if _, err := c.Embed(context.Background(), "hello world"); err != nil {
		t.Fatalf("Embed after a 429 with Retry-After: 0: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("embed POSTs = %d, want 2", got)
	}
	delays := sleep.recorded()
	if len(delays) != 1 || delays[0] != 0 {
		t.Errorf("sleep delays = %v, want exactly [0s] (present zero header, not a computed backoff)", delays)
	}
}

// TestEmbed_RetriesExhaustedAfterBoundedAttempts pins the exhaustion
// contract: with the default three retries a persistently transient
// failure totals exactly four attempts and three sleeps, and the error
// names the retry count and the content-free cause.
func TestEmbed_RetriesExhaustedAfterBoundedAttempts(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{
		{status: http.StatusServiceUnavailable},
		{status: http.StatusServiceUnavailable},
		{status: http.StatusServiceUnavailable},
		{status: http.StatusServiceUnavailable},
	})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed with a persistently failing endpoint: no error")
	}
	if got := calls.Load(); got != 4 {
		t.Errorf("embed POSTs = %d, want 4 (one attempt plus three retries)", got)
	}
	if got := len(sleep.recorded()); got != 3 {
		t.Errorf("sleep calls = %d, want 3", got)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("(after %d retries)", embedMaxRetries)) {
		t.Errorf("error = %q, want it to name the retry count (after %d retries)", err, embedMaxRetries)
	}
	if !strings.Contains(err.Error(), "unexpected status 503") {
		t.Errorf("error = %q, want the content-free cause (unexpected status 503)", err)
	}
}

// TestWithEmbedRetries_ZeroFailsFastAfterOneAttempt pins the serve path's
// policy: WithEmbedRetries(0) makes the first transient failure final —
// one POST, no sleeps — and the error names zero retries.
func TestWithEmbedRetries_ZeroFailsFastAfterOneAttempt(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{
		{status: http.StatusServiceUnavailable},
		{status: http.StatusServiceUnavailable},
	})
	c := newEmbedClient(srv, WithEmbedRetries(0))
	sleep := injectSleep(c)

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed with retries disabled: no error")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("embed POSTs = %d, want 1 (fail fast, no retry)", got)
	}
	if got := len(sleep.recorded()); got != 0 {
		t.Errorf("sleep calls = %d, want 0", got)
	}
	if !strings.Contains(err.Error(), "(after 0 retries)") {
		t.Errorf("error = %q, want it to name (after 0 retries)", err)
	}
}

// TestWithEmbedRetries_NegativeClampsToZero pins the clamp: a negative
// value behaves exactly like zero — one attempt, no sleep, zero retries
// in the error.
func TestWithEmbedRetries_NegativeClampsToZero(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{
		{status: http.StatusServiceUnavailable},
	})
	c := newEmbedClient(srv, WithEmbedRetries(-2))
	sleep := injectSleep(c)

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed with a negative retry count: no error")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("embed POSTs = %d, want 1 (negative clamps to zero)", got)
	}
	if got := len(sleep.recorded()); got != 0 {
		t.Errorf("sleep calls = %d, want 0", got)
	}
	if !strings.Contains(err.Error(), "(after 0 retries)") {
		t.Errorf("error = %q, want it to name (after 0 retries)", err)
	}
}

// TestEmbed_ContextCancelledDuringBackoffStopsRetrying pins the
// cancellation path: a sleep that reports the caller's context done ends
// the retry loop with that error, and no further attempt is issued.
func TestEmbed_ContextCancelledDuringBackoffStopsRetrying(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{
		{status: http.StatusServiceUnavailable},
	})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)
	sleep.err = context.Canceled

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed with the context cancelled during backoff: no error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want it to wrap context.Canceled", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("embed POSTs = %d, want 1 (cancellation stops the retry loop)", got)
	}
}

// TestEmbed_RedirectIsNotFollowed pins the redirect guard: a 3xx to an
// off-endpoint host is a typed, never-retried transport error naming the
// status and the Location host — the POST body carries sanitized Slack
// text and must stay on the configured endpoint.
func TestEmbed_RedirectIsNotFollowed(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{{
		status:  http.StatusMovedPermanently,
		headers: map[string]string{"Location": "https://evil.example.com/api/embed"},
	}})
	c := newEmbedClient(srv)
	sleep := injectSleep(c)

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed against a redirecting endpoint: no error")
	}
	var re *RedirectError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want a *RedirectError", err)
	}
	if re.Status != http.StatusMovedPermanently {
		t.Errorf("RedirectError.Status = %d, want %d", re.Status, http.StatusMovedPermanently)
	}
	if re.LocationHost != "evil.example.com" {
		t.Errorf("RedirectError.LocationHost = %q, want %q", re.LocationHost, "evil.example.com")
	}
	if msg := err.Error(); !strings.Contains(msg, "301") || !strings.Contains(msg, "evil.example.com") {
		t.Errorf("error = %q, want it to name the status and the Location host", msg)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("embed POSTs = %d, want 1 (a redirect is never followed)", got)
	}
	if got := len(sleep.recorded()); got != 0 {
		t.Errorf("sleep calls = %d, want 0 (a redirect is never retried)", got)
	}
}

// TestEmbed_RedirectWithoutLocationNamesUnknownHost pins the empty-host
// wording: a redirect with no Location header still fails typed, with the
// message naming an unknown host rather than an empty one.
func TestEmbed_RedirectWithoutLocationNamesUnknownHost(t *testing.T) {
	srv, calls := newScriptedEmbedServer(t, []scriptedResponse{{
		status: http.StatusFound,
	}})
	c := newEmbedClient(srv)

	_, err := c.Embed(context.Background(), "hello world")
	if err == nil {
		t.Fatal("Embed against a Location-less redirect: no error")
	}
	var re *RedirectError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want a *RedirectError", err)
	}
	if re.LocationHost != "" {
		t.Errorf("RedirectError.LocationHost = %q, want empty", re.LocationHost)
	}
	if msg := err.Error(); !strings.Contains(msg, "unknown host") {
		t.Errorf("error = %q, want it to name an unknown host", msg)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("embed POSTs = %d, want 1", got)
	}
}

// TestEmbed_RelativeLocationReportsNoHost pins the relative-Location
// branch of locationHost: a relative redirect target carries no host, so
// the typed error reports one.
func TestEmbed_RelativeLocationReportsNoHost(t *testing.T) {
	srv, _ := newScriptedEmbedServer(t, []scriptedResponse{{
		status:  http.StatusMovedPermanently,
		headers: map[string]string{"Location": "/elsewhere"},
	}})
	c := newEmbedClient(srv)

	_, err := c.Embed(context.Background(), "hello world")
	var re *RedirectError
	if !errors.As(err, &re) {
		t.Fatalf("error = %v, want a *RedirectError", err)
	}
	if re.LocationHost != "" {
		t.Errorf("RedirectError.LocationHost = %q, want empty for a relative Location", re.LocationHost)
	}
	if msg := err.Error(); !strings.Contains(msg, "unknown host") {
		t.Errorf("error = %q, want it to name an unknown host", msg)
	}
}

// TestSleepContext_ImmediateAndCanceledPaths pins the helper directly:
// a non-positive delay returns nil on a live context but the context's
// error on a done one, a positive delay honors cancellation over the
// timer, and a live context sleeps the duration out.
func TestSleepContext_ImmediateAndCanceledPaths(t *testing.T) {
	if err := sleepContext(context.Background(), 0); err != nil {
		t.Errorf("sleepContext(live, 0) = %v, want nil", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(canceled, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepContext(done, 0) = %v, want context.Canceled", err)
	}
	if err := sleepContext(canceled, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepContext(done, 5s) = %v, want context.Canceled without waiting", err)
	}
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleepContext(live, 1ms) = %v, want nil", err)
	}
}

// TestParseRetryAfter_Table pins the header parser: delta seconds,
// clamping (negative, past dates), the present-zero distinction, absent
// and unparseable headers, and future HTTP-dates.
func TestParseRetryAfter_Table(t *testing.T) {
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	future := time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)
	cases := []struct {
		name    string
		value   string
		want    time.Duration
		wantOK  bool
		rangeOK bool // want is approximate; assert (want-10s, want+10s)
	}{
		{name: "absent", value: "", wantOK: false},
		{name: "delta seconds", value: "3", want: 3 * time.Second, wantOK: true},
		{name: "zero is present", value: "0", want: 0, wantOK: true},
		{name: "negative clamps to zero", value: "-9", want: 0, wantOK: true},
		{name: "unparseable", value: "soon", wantOK: false},
		{name: "past date clamps to zero", value: past, want: 0, wantOK: true},
		{name: "future date", value: future, want: time.Minute, wantOK: true, rangeOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseRetryAfter(tc.value)
			if ok != tc.wantOK {
				t.Errorf("parseRetryAfter(%q) ok = %v, want %v", tc.value, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if tc.rangeOK {
				if got < tc.want-10*time.Second || got > tc.want+10*time.Second {
					t.Errorf("parseRetryAfter(%q) = %v, want about %v", tc.value, got, tc.want)
				}
				return
			}
			if got != tc.want {
				t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}
