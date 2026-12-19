package chrome

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fakeTabExecutor struct {
	evalFn    func(ctx context.Context, expr string, result any) error
	lastExpr  string
	evalCalls int
	closed    int
}

func (f *fakeTabExecutor) Eval(ctx context.Context, expr string, result any) error {
	f.evalCalls++
	f.lastExpr = expr
	if f.evalFn != nil {
		return f.evalFn(ctx, expr, result)
	}
	return nil
}

func (f *fakeTabExecutor) Close() error {
	f.closed++
	return nil
}

func TestTabTransport_RoundTripSuccessAndGantryParam(t *testing.T) {
	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			env := fetchResponseEnvelope{
				Status:     http.StatusOK,
				StatusText: "OK",
				Headers: map[string]string{
					"Content-Type": "application/json; charset=utf-8",
				},
				Body: `{"ok":true,"messages":[]}`,
			}
			b, _ := json.Marshal(env)
			return json.Unmarshal(b, result)
		},
	}

	tr := NewTabTransport(exec, WithTeamID("E030G10V24F"))

	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"https://redhat.enterprise.slack.com/api/conversations.history",
		strings.NewReader("channel=C06PUAB74JW&limit=200"),
	)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	// Caller-supplied secrets MUST be ignored and never enter the JS payload.
	req.Header.Set("Cookie", "d=leaked-cookie-secret")
	req.Header.Set("Authorization", "Bearer xoxc-leaked-token-secret")

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"ok":true,"messages":[]}` {
		t.Errorf("body = %q", string(body))
	}

	// Verify the JS payload contract.
	if !strings.Contains(exec.lastExpr, `_x_gantry=true`) {
		t.Errorf("expected _x_gantry=true in fetch URL, got expr:\n%s", exec.lastExpr)
	}
	if !strings.Contains(exec.lastExpr, `credentials: 'include'`) {
		t.Errorf("expected credentials: 'include' in fetch script")
	}
	if !strings.Contains(exec.lastExpr, `redirect: 'manual'`) {
		t.Errorf("expected redirect: 'manual' in fetch script")
	}
	if !strings.Contains(exec.lastExpr, `"team_id":"E030G10V24F"`) {
		t.Errorf("expected team_id in JSON config arg")
	}
	if strings.Contains(exec.lastExpr, "leaked-cookie-secret") || strings.Contains(exec.lastExpr, "xoxc-leaked-token-secret") {
		t.Errorf("Go-supplied Cookie/Authorization leaked into JS expression!")
	}
}

func TestTabTransport_PreservesRetryAfterOn429(t *testing.T) {
	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			env := fetchResponseEnvelope{
				Status:     http.StatusTooManyRequests,
				StatusText: "Too Many Requests",
				Headers:    map[string]string{"Retry-After": "12"},
				Body:       `{"ok":false,"error":"ratelimited"}`,
			}
			b, _ := json.Marshal(env)
			return json.Unmarshal(b, result)
		},
	}

	tr := NewTabTransport(exec)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://redhat.enterprise.slack.com/api/users.info", strings.NewReader("user=U123"))

	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip() error = %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want 429", resp.StatusCode)
	}
	if ra := resp.Header.Get("Retry-After"); ra != "12" {
		t.Errorf("Retry-After = %q, want 12", ra)
	}
}

func TestTabTransport_RefusesNonSlackOrNonHTTPSURL(t *testing.T) {
	tests := []string{
		"https://example.com/api/auth.test",
		"http://redhat.enterprise.slack.com/api/auth.test",
		"https://slack.com.evil.com/api/auth.test",
	}

	for _, rawURL := range tests {
		t.Run(rawURL, func(t *testing.T) {
			exec := &fakeTabExecutor{}
			tr := NewTabTransport(exec)
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, rawURL, nil)
			if _, err := tr.RoundTrip(req); err == nil {
				t.Fatalf("RoundTrip(%q) = nil, want error", rawURL)
			}
			if exec.evalCalls != 0 {
				t.Errorf("Eval called %d times for refused URL, want 0", exec.evalCalls)
			}
		})
	}
}

func TestTabTransport_ErrorEnvelopes(t *testing.T) {
	tests := []struct {
		name         string
		env          fetchResponseEnvelope
		wantAuth     bool
		wantTarget   error
		wantContains string
	}{
		{
			name:       "not_signed_in maps to ErrNotSignedIn",
			env:        fetchResponseEnvelope{ErrorKind: "not_signed_in"},
			wantAuth:   true,
			wantTarget: ErrNotSignedIn,
		},
		{
			name:       "auth_redirect maps to ErrAuthRedirect",
			env:        fetchResponseEnvelope{ErrorKind: "auth_redirect", Status: 302},
			wantAuth:   true,
			wantTarget: ErrAuthRedirect,
		},
		{
			name:       "timeout maps to context.DeadlineExceeded",
			env:        fetchResponseEnvelope{ErrorKind: "timeout"},
			wantAuth:   false,
			wantTarget: context.DeadlineExceeded,
		},
		{
			name:         "response_too_large returns size error",
			env:          fetchResponseEnvelope{ErrorKind: "response_too_large", Status: 200},
			wantAuth:     false,
			wantContains: "exceeded",
		},
		{
			name:         "network error surfaces message",
			env:          fetchResponseEnvelope{ErrorKind: "network", ErrorMessage: "TypeError: Failed to fetch"},
			wantAuth:     false,
			wantContains: "Failed to fetch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec := &fakeTabExecutor{
				evalFn: func(ctx context.Context, expr string, result any) error {
					b, _ := json.Marshal(tt.env)
					return json.Unmarshal(b, result)
				},
			}
			tr := NewTabTransport(exec)
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://redhat.enterprise.slack.com/api/auth.test", nil)
			_, err := tr.RoundTrip(req)
			if err == nil {
				t.Fatal("RoundTrip() = nil, want error")
			}
			if got := IsAuthError(err); got != tt.wantAuth {
				t.Errorf("IsAuthError(%v) = %v, want %v", err, got, tt.wantAuth)
			}
			if tt.wantTarget != nil && !errors.Is(err, tt.wantTarget) {
				t.Errorf("errors.Is(%v, %v) = false", err, tt.wantTarget)
			}
			if tt.wantContains != "" && !strings.Contains(err.Error(), tt.wantContains) {
				t.Errorf("err = %q, want substring %q", err.Error(), tt.wantContains)
			}
		})
	}
}

func TestTabTransport_MidRunTabLossClassifiesAsAuthWhenChromeStillUp(t *testing.T) {
	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			return errors.New("EOF: target closed")
		},
	}
	tr := NewTabTransport(exec, WithTabChecker(func(ctx context.Context) error {
		return ErrNotSignedIn
	}))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://redhat.enterprise.slack.com/api/auth.test", nil)
	_, err := tr.RoundTrip(req)
	if !IsAuthError(err) || !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("RoundTrip() err = %v, want ErrNotSignedIn", err)
	}
}

func TestTabTransport_MidRunChromeCrashStaysNonAuth(t *testing.T) {
	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			return errors.New("EOF: websocket closed")
		},
	}
	tr := NewTabTransport(exec, WithTabChecker(func(ctx context.Context) error {
		return errors.New("connection refused")
	}))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://redhat.enterprise.slack.com/api/auth.test", nil)
	_, err := tr.RoundTrip(req)
	if err == nil {
		t.Fatal("expected error")
	}
	if IsAuthError(err) {
		t.Errorf("IsAuthError(%v) = true, want false when Chrome itself is unreachable", err)
	}
}

func TestTabTransport_RespectsRequestDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			env := fetchResponseEnvelope{ErrorKind: "timeout"}
			b, _ := json.Marshal(env)
			return json.Unmarshal(b, result)
		},
	}
	tr := NewTabTransport(exec)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://redhat.enterprise.slack.com/api/auth.test", nil)
	_, err := tr.RoundTrip(req)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
}
