package chrome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	defaultFetchTimeout  = 30 * time.Second
	maxRequestBodyBytes  = 1 * 1024 * 1024  // 1 MiB cap on outgoing Slack API form bodies
	maxResponseBodyBytes = 10 * 1024 * 1024 // 10 MiB cap matching pkg/slackapi
	minFetchTimeoutMs    = 100
)

// TabExecutor evaluates a JavaScript expression inside an attached Chrome page
// tab and unmarshals the JSON-serializable return value into result.
//
// Isolating CDP evaluation behind this interface lets TabTransport be tested
// completely hermetically without a live Chrome process.
type TabExecutor interface {
	Eval(ctx context.Context, expr string, result any) error
	Close() error
}

// cdpConnExecutor executes Runtime.evaluate directly over a page target's CDP
// WebSocket connection dialed via chromedp.DialContext. Closing it closes only
// the client socket and never sends Target.closeTarget.
type cdpConnExecutor struct {
	mu     sync.Mutex
	conn   *chromedp.Conn
	nextID int64
	closed bool
}

func dialPageTarget(ctx context.Context, wsURL string) (TabExecutor, error) {
	conn, err := chromedp.DialContext(ctx, wsURL)
	if err != nil {
		return nil, fmt.Errorf("dialing Chrome tab websocket: %w", err)
	}
	return &cdpConnExecutor{conn: conn}, nil
}

func (e *cdpConnExecutor) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.conn == nil {
		return nil
	}
	e.closed = true
	return e.conn.Close()
}

func (e *cdpConnExecutor) Eval(ctx context.Context, expr string, result any) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed || e.conn == nil {
		return errors.New("Chrome tab CDP connection is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	e.nextID++
	msgID := e.nextID

	params, err := json.Marshal(
		runtime.Evaluate(expr).
			WithAwaitPromise(true).
			WithReturnByValue(true),
	)
	if err != nil {
		return fmt.Errorf("marshaling Runtime.evaluate params: %w", err)
	}

	// chromedp.Conn.Read ignores ctx, so watch ctx.Done() and close the socket
	// if the caller cancels while blocked on I/O. Closing the socket unblocks
	// Read immediately without sending Target.closeTarget.
	done := make(chan struct{})
	canceledByCtx := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			close(canceledByCtx)
			_ = e.conn.Close()
		}
	}()

	writeErr := e.conn.Write(ctx, &cdproto.Message{
		ID:     msgID,
		Method: runtime.CommandEvaluate,
		Params: params,
	})
	if writeErr != nil {
		close(done)
		select {
		case <-canceledByCtx:
			e.closed = true
			return ctx.Err()
		default:
			return fmt.Errorf("sending Runtime.evaluate: %w", writeErr)
		}
	}

	var reply cdproto.Message
	for {
		reply = cdproto.Message{}
		readErr := e.conn.Read(ctx, &reply)
		if readErr != nil {
			close(done)
			select {
			case <-canceledByCtx:
				e.closed = true
				return ctx.Err()
			default:
				return fmt.Errorf("reading Runtime.evaluate reply: %w", readErr)
			}
		}
		if reply.ID == msgID {
			break
		}
	}
	close(done)

	if reply.Error != nil {
		return fmt.Errorf("CDP Runtime.evaluate error (%d): %s", reply.Error.Code, reply.Error.Message)
	}

	var evalRes runtime.EvaluateReturns
	if err := json.Unmarshal(reply.Result, &evalRes); err != nil {
		return fmt.Errorf("decoding Runtime.evaluate result: %w", err)
	}
	if evalRes.ExceptionDetails != nil {
		return fmt.Errorf("JavaScript exception in Slack tab: %s", evalRes.ExceptionDetails.Error())
	}
	if result == nil || evalRes.Result == nil || len(evalRes.Result.Value) == 0 {
		return nil
	}
	if err := json.Unmarshal(evalRes.Result.Value, result); err != nil {
		return fmt.Errorf("decoding JavaScript return value: %w", err)
	}
	return nil
}

// TransportOption configures a TabTransport.
type TransportOption func(*TabTransport)

// WithTeamID pins the workspace/enterprise team ID selected from localConfig_v2
// inside the Slack tab on every request.
func WithTeamID(teamID string) TransportOption {
	return func(t *TabTransport) {
		t.teamID = teamID
	}
}

// WithDefaultTimeout sets the fallback per-request timeout when req.Context()
// has no deadline.
func WithDefaultTimeout(d time.Duration) TransportOption {
	return func(t *TabTransport) {
		if d > 0 {
			t.defaultTimeout = d
		}
	}
}

// WithMaxResponseBytes sets the maximum UTF-8 response body size accepted from
// the in-page fetch.
func WithMaxResponseBytes(n int) TransportOption {
	return func(t *TabTransport) {
		if n > 0 {
			t.maxResponseBytes = n
		}
	}
}

// WithTabChecker supplies a fallback probe invoked when CDP evaluation fails
// mid-run (e.g., tab closed or navigated to SSO) to determine whether the
// failure should classify as ErrNotSignedIn.
func WithTabChecker(fn func(ctx context.Context) error) TransportOption {
	return func(t *TabTransport) {
		t.checkTabAlive = fn
	}
}

// TabTransport executes HTTP requests to Slack Web API endpoints inside an
// authenticated Chrome Slack tab via window.fetch, implementing http.RoundTripper.
//
// Authentication (both xoxc- token from localStorage and all DBSC-managed
// cookies via credentials:"include") happens entirely inside Chrome; no
// credentials ever enter Go memory.
type TabTransport struct {
	mu               sync.Mutex
	exec             TabExecutor
	teamID           string
	defaultTimeout   time.Duration
	maxResponseBytes int
	checkTabAlive    func(ctx context.Context) error
}

// Ensure TabTransport satisfies http.RoundTripper at compile time.
var _ http.RoundTripper = (*TabTransport)(nil)

// NewTabTransport constructs a TabTransport backed by exec.
func NewTabTransport(exec TabExecutor, opts ...TransportOption) *TabTransport {
	t := &TabTransport{
		exec:             exec,
		defaultTimeout:   defaultFetchTimeout,
		maxResponseBytes: maxResponseBodyBytes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t
}

// fetchRequestPayload is JSON-marshaled into the in-page JS IIFE. It never
// carries credentials; the xoxc- token is read inside Chrome.
type fetchRequestPayload struct {
	URL       string `json:"url"`
	Method    string `json:"method"`
	Body      string `json:"body"`
	TeamID    string `json:"team_id"`
	TimeoutMs int64  `json:"timeout_ms"`
	MaxBytes  int    `json:"max_bytes"`
}

// fetchResponseEnvelope is returned from the in-page JS IIFE.
type fetchResponseEnvelope struct {
	Status       int               `json:"status"`
	StatusText   string            `json:"status_text"`
	Headers      map[string]string `json:"headers"`
	Body         string            `json:"body"`
	ErrorKind    string            `json:"error_kind"`
	ErrorMessage string            `json:"error_message"`
}

// RoundTrip executes req inside the attached Chrome Slack tab.
func (t *TabTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("chrome transport: nil request or URL")
	}
	if req.Body != nil {
		defer req.Body.Close()
	}
	if t.exec == nil {
		return nil, errors.New("chrome transport: nil tab executor")
	}

	// Refuse to proxy non-Slack or non-HTTPS URLs through the user's browser.
	if !strings.EqualFold(req.URL.Scheme, "https") || !IsSlackURL(req.URL.String()) {
		return nil, fmt.Errorf("chrome transport: refusing non-Slack HTTPS URL %q", req.URL.Redacted())
	}

	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Read request body (form parameters from pkg/slackapi); ignore any
	// Go-supplied Cookie or Authorization headers.
	var bodyStr string
	if req.Body != nil {
		b, err := io.ReadAll(io.LimitReader(req.Body, maxRequestBodyBytes+1))
		if err != nil {
			return nil, fmt.Errorf("chrome transport: reading request body: %w", err)
		}
		if len(b) > maxRequestBodyBytes {
			return nil, fmt.Errorf("chrome transport: request body exceeds %d bytes", maxRequestBodyBytes)
		}
		bodyStr = string(b)
	}

	// Ensure _x_gantry=true is present on the query string so Slack reflects
	// Access-Control-Allow-Origin: https://app.slack.com with credentials
	// instead of wildcard "*" (which Chrome rejects with credentials:"include").
	targetURL := *req.URL
	q := targetURL.Query()
	if q.Get("_x_gantry") == "" {
		q.Set("_x_gantry", "true")
		targetURL.RawQuery = q.Encode()
	}

	timeout := t.defaultTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, context.DeadlineExceeded
		}
		timeout = remaining
	}
	timeoutMs := timeout.Milliseconds()
	if timeoutMs < minFetchTimeoutMs {
		timeoutMs = minFetchTimeoutMs
	}

	method := req.Method
	if method == "" {
		method = http.MethodPost
	}

	expr, err := buildFetchExpression(fetchRequestPayload{
		URL:       targetURL.String(),
		Method:    method,
		Body:      bodyStr,
		TeamID:    t.teamID,
		TimeoutMs: timeoutMs,
		MaxBytes:  t.maxResponseBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("chrome transport: building fetch script: %w", err)
	}

	t.mu.Lock()
	var env fetchResponseEnvelope
	evalErr := t.exec.Eval(ctx, expr, &env)
	t.mu.Unlock()

	if evalErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// If the tab navigated away (e.g., to SSO) or closed mid-run while
		// Chrome is still reachable, classify as ErrNotSignedIn (exit 4).
		if t.checkTabAlive != nil {
			checkCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			checkErr := t.checkTabAlive(checkCtx)
			cancel()
			if IsAuthError(checkErr) {
				return nil, fmt.Errorf("%w (CDP tab lost: %v)", checkErr, evalErr)
			}
		}
		return nil, fmt.Errorf("chrome transport: evaluating fetch in Slack tab: %w", evalErr)
	}

	switch env.ErrorKind {
	case "":
		// Success path handled below.
	case "not_signed_in":
		return nil, ErrNotSignedIn
	case "auth_redirect":
		return nil, fmt.Errorf("%w (HTTP %d)", ErrAuthRedirect, env.Status)
	case "timeout":
		return nil, fmt.Errorf("chrome transport: in-browser fetch timed out: %w", context.DeadlineExceeded)
	case "response_too_large":
		return nil, fmt.Errorf("chrome transport: response exceeded %d bytes", t.maxResponseBytes)
	case "network":
		return nil, fmt.Errorf("chrome transport: in-browser fetch failed: %s", env.ErrorMessage)
	default:
		return nil, fmt.Errorf("chrome transport: in-browser error %q: %s", env.ErrorKind, env.ErrorMessage)
	}

	hdr := make(http.Header, len(env.Headers))
	for k, v := range env.Headers {
		hdr.Set(k, v)
	}
	statusText := env.StatusText
	if statusText == "" {
		statusText = http.StatusText(env.Status)
	}

	return &http.Response{
		Status:        fmt.Sprintf("%d %s", env.Status, statusText),
		StatusCode:    env.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		Body:          io.NopCloser(strings.NewReader(env.Body)),
		ContentLength: int64(len(env.Body)),
		Request:       req,
	}, nil
}

// buildFetchExpression serializes payload as JSON and wraps it in an async IIFE
// that reads xoxc- from localConfig_v2 inside Chrome, injects token into the
// form POST body, executes window.fetch with credentials:"include" and
// redirect:"manual", and returns only non-secret response fields.
func buildFetchExpression(payload fetchRequestPayload) (string, error) {
	argJSON, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(inPageFetchTemplate, string(argJSON)), nil
}

const inPageFetchTemplate = `(async (cfg) => {
  const raw = localStorage.getItem('localConfig_v2');
  if (!raw) return { error_kind: 'not_signed_in' };
  let parsed;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { error_kind: 'not_signed_in' };
  }
  const teams = (parsed && parsed.teams && typeof parsed.teams === 'object') ? Object.values(parsed.teams) : [];
  let team = null;
  if (cfg.team_id) {
    team = teams.find(t => t && t.id === cfg.team_id && typeof t.token === 'string' && t.token.startsWith('xoxc-'));
  }
  if (!team) {
    team = teams.find(t => t && typeof t.token === 'string' && t.token.startsWith('xoxc-'));
  }
  if (!team) return { error_kind: 'not_signed_in' };

  const method = (cfg.method || 'POST').toUpperCase();
  const init = {
    method,
    credentials: 'include',
    redirect: 'manual',
  };
  if (method !== 'GET' && method !== 'HEAD') {
    const params = new URLSearchParams(cfg.body || '');
    params.set('token', team.token);
    init.headers = { 'Content-Type': 'application/x-www-form-urlencoded' };
    init.body = params.toString();
  }

  const ctrl = new AbortController();
  init.signal = ctrl.signal;
  const timer = setTimeout(() => ctrl.abort(), cfg.timeout_ms);
  try {
    const resp = await fetch(cfg.url, init);
    if (resp.type === 'opaqueredirect' || (resp.status >= 300 && resp.status < 400)) {
      return { error_kind: 'auth_redirect', status: resp.status };
    }
    const text = await resp.text();
    const byteLen = new TextEncoder().encode(text).length;
    if (byteLen > cfg.max_bytes) {
      return { error_kind: 'response_too_large', status: resp.status };
    }
    const headers = {};
    const ct = resp.headers.get('content-type');
    if (ct) headers['Content-Type'] = ct;
    const ra = resp.headers.get('retry-after');
    if (ra) headers['Retry-After'] = ra;
    return {
      status: resp.status,
      status_text: resp.statusText || '',
      headers,
      body: text,
    };
  } catch (e) {
    if (e && e.name === 'AbortError') {
      return { error_kind: 'timeout' };
    }
    return { error_kind: 'network', error_message: String(e && e.message ? e.message : e) };
  } finally {
    clearTimeout(timer);
  }
})(%s)`
