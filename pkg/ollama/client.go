package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultTimeout is the HTTP timeout for requests to Ollama. For embedding
// requests it doubles as the REQUIRED per-attempt budget from the 009
// embeddings contract (contracts/ollama-embed.md retry policy): a
// worst-case embedding batch is one initial attempt plus at most three
// retries, each bounded by this timeout, with backoff in between.
const defaultTimeout = 60 * time.Second

// Embedding retry policy (009 contracts/ollama-embed.md, FR-012): transient
// failures — network errors, 429, and 5xx — are retried with bounded
// exponential backoff and full jitter. A server-provided Retry-After
// replaces the computed delay, capped separately.
const (
	// embedMaxRetries is the maximum number of retries after a transient
	// embedding failure; the initial attempt is not a retry.
	embedMaxRetries = 3

	// embedBaseDelay is the exponential backoff base delay.
	embedBaseDelay = 500 * time.Millisecond

	// embedMaxDelay caps every computed backoff delay.
	embedMaxDelay = 8 * time.Second

	// embedRetryAfterCap bounds a server-provided Retry-After delay.
	embedRetryAfterCap = 60 * time.Second
)

// errEmbedEndpointNotFound reports a 404 from an embeddings endpoint — the
// Ollama version predates that route. A 404 from /api/embed selects the
// /api/embeddings protocol fallback; a 404 from the fallback itself is a
// terminal error. It never escapes the package: both callers translate it.
var errEmbedEndpointNotFound = errors.New("embed endpoint not found")

// Client communicates with a local Ollama instance via its REST API.
type Client struct {
	endpoint   string
	model      string
	httpClient *http.Client

	// embedHTTPClient serves the embedding and generate endpoints. It is a
	// shallow copy of httpClient carrying a no-follow redirect policy: those
	// POST bodies hold Slack text, and a redirect must never forward it
	// off the configured loopback endpoint (009 spec-review iteration-3
	// finding 1). Derived once in NewClient, after options run, so the
	// WithHTTPClient seam is honored.
	embedHTTPClient *http.Client

	// embedDims is the embedding vector dimensionality every response MUST
	// carry, set by WithEmbedDimensions (EmbeddingsConfig.Dimensions) or
	// learned from the first successful response. Zero means unknown.
	embedDims int

	// embedMu guards embedDims; Embed may be called from a sequential loop
	// or a future errgroup fan-out.
	embedMu sync.Mutex

	// embedRetries is the number of retries the client attempts after a
	// transient embedding failure. The default is embedMaxRetries (the
	// build path's bounded backoff); WithEmbedRetries overrides it — the
	// serve path constructs its client with zero, because its query embed
	// runs one attempt under a bounded 30-second deadline and never
	// retries automatically (009 contracts/semantic-search.md,
	// spec-review iteration-2 finding 1).
	embedRetries int

	// sleep suspends the caller between embedding retries, honoring ctx
	// cancellation. A field rather than a helper call so tests can observe
	// retry timing without real delays.
	sleep func(ctx context.Context, d time.Duration) error
}

// Option configures the Client.
type Option func(*Client)

// WithHTTPClient sets a custom HTTP client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.httpClient = hc
	}
}

// WithEmbedDimensions sets the embedding vector dimensionality the client
// enforces on every Embed and EmbedBatch response — EmbeddingsConfig's
// dimensions at wiring time. Non-positive values are ignored; the
// dimensionality then stays unknown until the first successful response
// teaches it, and EmbedDimensions reports what was learned.
func WithEmbedDimensions(dims int) Option {
	return func(c *Client) {
		if dims > 0 {
			c.embedDims = dims
		}
	}
}

// WithEmbedRetries sets the number of retries the client attempts after a
// transient embedding failure (network error, 429, 5xx). The default is 3
// with bounded exponential backoff — the build path's policy; zero
// disables retries entirely, one attempt and fail fast, which the serve
// path's query embed requires: it runs under its own bounded deadline and
// must not retry automatically (009 contracts/semantic-search.md).
// Negative values clamp to zero.
func WithEmbedRetries(retries int) Option {
	return func(c *Client) {
		if retries < 0 {
			retries = 0
		}
		c.embedRetries = retries
	}
}

// NewClient creates an Ollama API client for the given endpoint and model.
// Functional options may override the default HTTP client (60s timeout).
func NewClient(endpoint, model string, opts ...Option) *Client {
	c := &Client{
		endpoint:     endpoint,
		model:        model,
		httpClient:   &http.Client{Timeout: defaultTimeout},
		embedRetries: embedMaxRetries,
		sleep:        sleepContext,
	}
	for _, opt := range opts {
		opt(c)
	}
	c.embedHTTPClient = c.noFollowClient()
	return c
}

// noFollowClient derives the HTTP client for embedding requests: a shallow
// copy of the configured client whose redirect policy returns
// http.ErrUseLastResponse, so any 3xx surfaces as the raw response and is
// classified as a RedirectError instead of being followed. Only
// CheckRedirect differs from the source client — Transport and timeout are
// shared — so the Generate/Ping/ModelAvailable surface keeps its own
// redirect behavior untouched.
func (c *Client) noFollowClient() *http.Client {
	source := c.httpClient
	if source == nil {
		source = &http.Client{Timeout: defaultTimeout}
	}
	embed := *source
	embed.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &embed
}

// Generate sends a fully rendered prompt to the Ollama generate endpoint in
// raw mode — no chat template, the caller's prompt is the model input
// verbatim — and returns the model's response text. Decoding is greedy
// (temperature 0) with a guardianContext-token window and at most
// guardianMaxTokens of output: the Granite Guardian classifier asks Yes/No
// questions (guardian-classification FR-002). The request goes through the
// no-follow client, so a redirect never forwards the Slack text in the
// prompt off the configured endpoint.
func (c *Client) Generate(ctx context.Context, prompt string) (string, error) {
	reqBody := ollamaGenerateRequest{
		Model:  c.model,
		Prompt: prompt,
		Raw:    true,
		Stream: false,
		Options: ollamaGenerateOptions{
			Temperature: 0,
			NumCtx:      guardianContext,
			NumPredict:  guardianMaxTokens,
		},
	}

	data, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("ollama: generate: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/api/generate", bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("ollama: generate: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.embedHTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("ollama: generate: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("ollama: generate: unexpected status %d: %s", resp.StatusCode, string(body))
	}

	var genResp ollamaGenerateResponse
	if err := json.NewDecoder(resp.Body).Decode(&genResp); err != nil {
		return "", fmt.Errorf("ollama: generate: %w", err)
	}

	return genResp.Response, nil
}

// Ping checks whether the Ollama server is reachable.
// Returns nil on HTTP 200, or a wrapped error otherwise.
func (c *Client) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/", nil)
	if err != nil {
		return fmt.Errorf("ollama: ping: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("ollama: ping: %w", err)
	}
	defer resp.Body.Close()
	// Drain the body so the connection can be reused.
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ollama: ping: unexpected status %d", resp.StatusCode)
	}

	return nil
}

// ModelAvailable checks whether the configured model is available on
// the Ollama server by querying GET /api/tags. It strips the ":latest"
// tag suffix when comparing model names.
func (c *Client) ModelAvailable(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/api/tags", nil)
	if err != nil {
		return false, fmt.Errorf("ollama: model available: %w", err)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("ollama: model available: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("ollama: model available: unexpected status %d", resp.StatusCode)
	}

	var tagsResp ollamaTagsResponse
	if err := json.NewDecoder(resp.Body).Decode(&tagsResp); err != nil {
		return false, fmt.Errorf("ollama: model available: %w", err)
	}

	want := stripLatest(c.model)
	for _, m := range tagsResp.Models {
		if stripLatest(m.Name) == want {
			return true, nil
		}
	}

	return false, nil
}

// --- embeddings surface (009 contracts/ollama-embed.md) ---

// DimensionMismatchError reports an embedding response whose vector
// dimensionality differs from the model's expected dimensions — the value
// configured through WithEmbedDimensions, or the dimensionality learned
// from the first successful response. The affected batch fails whole: no
// vector is truncated or padded.
type DimensionMismatchError struct {
	// Got is the dimensionality the response carried.
	Got int
	// Want is the dimensionality the client expects.
	Want int
}

// Error returns the contract's dimension-mismatch wording.
func (e *DimensionMismatchError) Error() string {
	return fmt.Sprintf("dimension mismatch: got %d want %d", e.Got, e.Want)
}

// RedirectError reports a 3xx response to an embedding request. Embedding
// requests never follow redirects — the POST body carries sanitized Slack
// text and must stay on the configured loopback endpoint — so any redirect
// is a typed transport error that is never retried (009 spec-review
// iteration-3 finding 1).
type RedirectError struct {
	// Status is the HTTP status code of the redirect response.
	Status int
	// LocationHost is the host the Location header targeted; empty when
	// the header was absent, relative, or unparseable.
	LocationHost string
}

// Error returns the contract's redirect wording, naming the status and the
// Location target host.
func (e *RedirectError) Error() string {
	host := e.LocationHost
	if host == "" {
		host = "unknown host"
	}
	return fmt.Sprintf("unexpected redirect: %d -> %s", e.Status, host)
}

// Embed returns the L2-normalized embedding for text, sent to /api/embed as
// a single-element input array (the contract always sends the
// batch-friendly array form). text MUST carry content after trimming;
// whitespace-only input is a validation error that makes no HTTP call. A
// 404 from /api/embed falls back to a single /api/embeddings request.
// Transient failures are retried per the client's embedding retry policy;
// redirects are never followed and never retried.
func (c *Client) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := c.EmbedBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vecs[0], nil
}

// EmbedBatch returns one L2-normalized embedding per input, in input order,
// from a single /api/embed request carrying the whole input array. Every
// input MUST carry content after trimming; any whitespace-only input is a
// validation error that makes no HTTP call, as is an empty input slice.
// When the server predates /api/embed (404), the batch falls back to one
// /api/embeddings request per input.
//
// Transient failures — network errors, 429, 5xx — are retried per the
// embedding retry policy: at most 3 retries, bounded exponential backoff
// with a 500 ms base and 8 s ceiling, full jitter, and a server-provided
// Retry-After (capped at 60 s) in place of the computed delay. Each HTTP
// attempt is bounded by the client's 60 s timeout; ctx cancellation aborts
// the batch immediately with the wrapped ctx.Err(). Redirects are never
// followed and never retried. A response of unexpected dimensionality
// fails the whole batch with a *DimensionMismatchError — no truncation, no
// padding — and every returned vector has unit Euclidean length.
func (c *Client) EmbedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	if len(inputs) == 0 {
		return nil, errors.New("ollama: embed: no inputs")
	}
	trimmed := make([]string, len(inputs))
	for i, input := range inputs {
		trimmed[i] = strings.TrimSpace(input)
		if trimmed[i] == "" {
			return nil, fmt.Errorf("ollama: embed: input %d is empty", i)
		}
	}

	raw, err := c.fetchEmbeddings(ctx, trimmed)
	if err != nil {
		return nil, err
	}
	if len(raw) != len(trimmed) {
		return nil, fmt.Errorf("ollama: embed: %d embeddings for %d inputs", len(raw), len(trimmed))
	}

	vecs, err := c.finalizeEmbeddings(raw)
	if err != nil {
		return nil, fmt.Errorf("ollama: embed: %w", err)
	}
	return vecs, nil
}

// EmbedDimensions reports the embedding vector dimensionality the client
// enforces: the value configured through WithEmbedDimensions
// (EmbeddingsConfig.Dimensions at wiring time) or learned from the first
// successful embed response. Zero means nothing was configured and no
// embedding response has been seen.
func (c *Client) EmbedDimensions() int {
	c.embedMu.Lock()
	defer c.embedMu.Unlock()
	return c.embedDims
}

// fetchEmbeddings retrieves raw float64 embeddings for inputs, preferring
// the batch /api/embed endpoint and, when the server predates it (404),
// falling back to one /api/embeddings request per input — a protocol
// fallback, not a transient retry.
func (c *Client) fetchEmbeddings(ctx context.Context, inputs []string) ([][]float64, error) {
	vecs, err := c.embedViaBatch(ctx, inputs)
	if errors.Is(err, errEmbedEndpointNotFound) {
		return c.embedViaLegacy(ctx, inputs)
	}
	return vecs, err
}

// embedViaBatch requests embeddings for all inputs in one /api/embed call.
func (c *Client) embedViaBatch(ctx context.Context, inputs []string) ([][]float64, error) {
	body, err := c.embedPost(ctx, "/api/embed", ollamaEmbedRequest{Model: c.model, Input: inputs})
	if err != nil {
		return nil, err
	}
	var resp ollamaEmbedResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("ollama: embed: decode embeddings: %w", err)
	}
	return resp.Embeddings, nil
}

// embedViaLegacy requests one embedding per input through the older
// /api/embeddings endpoint, which accepts a single prompt per call.
func (c *Client) embedViaLegacy(ctx context.Context, inputs []string) ([][]float64, error) {
	vecs := make([][]float64, 0, len(inputs))
	for _, input := range inputs {
		body, err := c.embedPost(ctx, "/api/embeddings", ollamaEmbeddingsRequest{Model: c.model, Prompt: input})
		if err != nil {
			if errors.Is(err, errEmbedEndpointNotFound) {
				return nil, errors.New("ollama: embed: /api/embeddings returned 404")
			}
			return nil, err
		}
		var resp ollamaEmbeddingsResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("ollama: embed: decode embeddings: %w", err)
		}
		vecs = append(vecs, resp.Embedding)
	}
	return vecs, nil
}

// embedPost posts one JSON payload to an embeddings endpoint and returns
// the body of its 200 response, applying the retry policy: transient
// failures — network errors, 429, 5xx — are re-attempted at most the
// client's configured retry count times (embedMaxRetries by default;
// WithEmbedRetries — zero means one attempt and fail fast), sleeping
// full-jitter exponential backoff between attempts, or the server's
// Retry-After (capped at embedRetryAfterCap) in place of the computed
// delay. A 404 returns errEmbedEndpointNotFound untranslated so the
// caller can apply the protocol fallback; redirects (never followed — see
// noFollowClient) and every other non-transient condition return
// immediately. ctx cancellation between attempts aborts with the wrapped
// ctx.Err().
func (c *Client) embedPost(ctx context.Context, path string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("ollama: embed: %w", err)
	}

	for attempt := 0; ; attempt++ {
		out := c.embedAttempt(ctx, path, data)
		if out.ok {
			return out.body, nil
		}
		if out.notFound {
			return nil, errEmbedEndpointNotFound
		}
		if !out.retry || attempt >= c.embedRetries {
			if out.retry {
				return nil, fmt.Errorf("ollama: embed: %w (after %d retries)", out.err, c.embedRetries)
			}
			return nil, fmt.Errorf("ollama: embed: %w", out.err)
		}

		delay := fullJitterDelay(attempt)
		if out.hasRetryAfter {
			delay = out.retryAfter
			if delay > embedRetryAfterCap {
				delay = embedRetryAfterCap
			}
		}
		if err := c.sleep(ctx, delay); err != nil {
			return nil, fmt.Errorf("ollama: embed: %w", err)
		}
	}
}

// embedOutcome is one embedding attempt's classified result.
type embedOutcome struct {
	// body carries the response body when ok.
	body []byte
	// ok reports a 200 response whose body was fully read.
	ok bool
	// retry marks a transient failure (network error, 429, 5xx) that the
	// retry policy may re-attempt.
	retry bool
	// notFound marks a 404 — the protocol-fallback signal.
	notFound bool
	// retryAfter and hasRetryAfter carry a server-provided Retry-After on
	// retryable statuses; hasRetryAfter distinguishes "Retry-After: 0"
	// (retry immediately) from an absent header (computed backoff).
	retryAfter    time.Duration
	hasRetryAfter bool
	// err is the failure's cause; set unless ok.
	err error
}

// embedAttempt performs one embedding POST and classifies its outcome
// without retrying. The attempt runs under a fresh 60 s budget — the
// contract's per-attempt timeout — so a hung server costs one bounded
// attempt, never an unbounded hang; a caller context that is already done
// fails immediately and is never retried.
func (c *Client) embedAttempt(ctx context.Context, path string, data []byte) embedOutcome {
	attemptCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, c.endpoint+path, bytes.NewReader(data))
	if err != nil {
		return embedOutcome{err: err}
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.embedHTTPClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			// The caller's context is done — not the attempt budget — so
			// this is final, never a retry.
			return embedOutcome{err: ctx.Err()}
		}
		return embedOutcome{retry: true, err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			if ctx.Err() != nil {
				return embedOutcome{err: ctx.Err()}
			}
			return embedOutcome{retry: true, err: err}
		}
		return embedOutcome{ok: true, body: body}
	}
	return embedResponseOutcome(resp)
}

// embedResponseOutcome classifies a non-200 embedding response. The error
// text is deliberately content-free — status and Retry-After only, never
// the response body — because embedding errors flow into build warnings
// and the state sidecar, which 009 FR-006 keeps free of Slack content.
func embedResponseOutcome(resp *http.Response) embedOutcome {
	// Drain the error body so the connection can be reused.
	_, _ = io.Copy(io.Discard, resp.Body)

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return embedOutcome{notFound: true, err: fmt.Errorf("unexpected status %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		out := embedOutcome{
			retry: true,
			err:   fmt.Errorf("unexpected status %d", resp.StatusCode),
		}
		if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
			out.retryAfter, out.hasRetryAfter = d, true
		}
		return out
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return embedOutcome{err: &RedirectError{
			Status:       resp.StatusCode,
			LocationHost: locationHost(resp.Header.Get("Location")),
		}}
	default:
		return embedOutcome{err: fmt.Errorf("unexpected status %d", resp.StatusCode)}
	}
}

// finalizeEmbeddings converts raw float64 vectors to float32, validates
// their dimensionality, and L2-normalizes each — the contract's order:
// convert, dimension-check, normalize.
func (c *Client) finalizeEmbeddings(raw [][]float64) ([][]float32, error) {
	vecs := make([][]float32, len(raw))
	for i, v := range raw {
		vecs[i] = make([]float32, len(v))
		for j, x := range v {
			vecs[i][j] = float32(x)
		}
	}
	if err := c.checkEmbeddingDimensions(vecs); err != nil {
		return nil, err
	}
	for i, v := range vecs {
		if err := l2Normalize(v); err != nil {
			return nil, fmt.Errorf("vector %d: %w", i, err)
		}
	}
	return vecs, nil
}

// checkEmbeddingDimensions validates every vector's length against the
// expected dimensionality, learning it from the first non-empty vector
// when no expectation was configured. An empty vector is always an error:
// the fallback endpoint's contract requires a non-empty embedding, and a
// zero-length learned expectation would silently disable the guard.
func (c *Client) checkEmbeddingDimensions(vecs [][]float32) error {
	c.embedMu.Lock()
	defer c.embedMu.Unlock()
	for _, v := range vecs {
		switch {
		case len(v) == 0 && c.embedDims > 0:
			return &DimensionMismatchError{Got: 0, Want: c.embedDims}
		case len(v) == 0:
			return errors.New("empty embedding")
		case c.embedDims == 0:
			c.embedDims = len(v)
		case len(v) != c.embedDims:
			return &DimensionMismatchError{Got: len(v), Want: c.embedDims}
		}
	}
	return nil
}

// l2Normalize scales vec in place to unit Euclidean length. A zero, NaN,
// or infinite norm is an error: dividing by it would produce a vector
// cosine scoring cannot rank.
func l2Normalize(vec []float32) error {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return errors.New("zero-norm embedding")
	}
	for i, v := range vec {
		vec[i] = float32(float64(v) / norm)
	}
	return nil
}

// fullJitterDelay draws one backoff delay for a failed attempt, uniformly
// from [0, min(embedMaxDelay, embedBaseDelay·2^attempt)] — the full-jitter
// strategy from the contract's retry policy.
func fullJitterDelay(attempt int) time.Duration {
	ceiling := embedBaseDelay << attempt
	if ceiling <= 0 || ceiling > embedMaxDelay {
		ceiling = embedMaxDelay
	}
	return time.Duration(rand.Float64() * float64(ceiling))
}

// parseRetryAfter parses a Retry-After header — delta seconds or an
// HTTP-date — into a delay. The second return reports whether the header
// was present and parseable; a parsed value of zero or less means the
// server asked for an immediate retry, and past dates clamp to zero.
func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs < 0 {
			secs = 0
		}
		return time.Duration(secs) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		delay := time.Until(at)
		if delay < 0 {
			delay = 0
		}
		return delay, true
	}
	return 0, false
}

// locationHost extracts the host a redirect's Location header targeted.
// Absent, relative, or unparseable locations report "".
func locationHost(location string) string {
	u, err := url.Parse(strings.TrimSpace(location))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

// sleepContext suspends the caller for d unless ctx finishes first; the
// d <= 0 path still honors an already-canceled context.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// stripLatest removes a trailing ":latest" suffix from a model name
// so that "granite3-guardian:8b" matches "granite3-guardian:8b:latest".
func stripLatest(name string) string {
	return strings.TrimSuffix(name, ":latest")
}

// --- unexported request/response types ---

type ollamaGenerateRequest struct {
	Model   string                `json:"model"`
	Prompt  string                `json:"prompt"`
	Raw     bool                  `json:"raw"`
	Stream  bool                  `json:"stream"`
	Options ollamaGenerateOptions `json:"options"`
}

type ollamaGenerateOptions struct {
	Temperature float64 `json:"temperature"`
	NumCtx      int     `json:"num_ctx"`
	NumPredict  int     `json:"num_predict"`
}

// guardianContext is Granite Guardian 3's context length in tokens, and
// guardianMaxTokens bounds its answer: "Yes" or "No" is one or two tokens.
const (
	guardianContext   = 8192
	guardianMaxTokens = 4
)

type ollamaGenerateResponse struct {
	Response string `json:"response"`
}

type ollamaTagsResponse struct {
	Models []ollamaModel `json:"models"`
}

type ollamaModel struct {
	Name string `json:"name"`
}

type ollamaEmbedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type ollamaEmbedResponse struct {
	Embeddings [][]float64 `json:"embeddings"`
}

type ollamaEmbeddingsRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
}

type ollamaEmbeddingsResponse struct {
	Embedding []float64 `json:"embedding"`
}
