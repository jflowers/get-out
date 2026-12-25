package chrome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// DefaultConfig
// ---------------------------------------------------------------------------

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg == nil {
		t.Fatal("DefaultConfig() returned nil")
	}
	if cfg.DebugPort != 9222 {
		t.Errorf("DebugPort = %d, want 9222", cfg.DebugPort)
	}
	if cfg.Timeout != 30*time.Second {
		t.Errorf("Timeout = %v, want 30s", cfg.Timeout)
	}
}

func TestDefaultConfig_ReturnsNewInstance(t *testing.T) {
	a := DefaultConfig()
	b := DefaultConfig()
	if a == b {
		t.Error("DefaultConfig() should return distinct pointers")
	}
}

// ---------------------------------------------------------------------------
// IsSlackURL (exported)
// ---------------------------------------------------------------------------

func TestIsSlackURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		// --- positive cases ---
		{name: "app.slack.com with path", url: "https://app.slack.com/client/T123/C456", want: true},
		{name: "bare slack.com", url: "https://slack.com", want: true},
		{name: "slack.com with trailing slash", url: "https://slack.com/", want: true},
		{name: "workspace subdomain", url: "https://myworkspace.slack.com/archives/C123", want: true},
		{name: "deeply nested subdomain", url: "https://a.b.c.slack.com/page", want: true},
		{name: "http scheme", url: "http://app.slack.com/foo", want: true},
		{name: "slack.com with port", url: "https://slack.com:443/path", want: true},
		{name: "subdomain with port", url: "https://app.slack.com:8080/client", want: true},
		{name: "slack.com with query", url: "https://slack.com?foo=bar", want: true},
		{name: "slack.com with fragment", url: "https://slack.com#section", want: true},
		{name: "slack.com with userinfo", url: "https://user:pass@slack.com/path", want: true},

		// --- negative cases ---
		{name: "empty string", url: "", want: false},
		{name: "google.com", url: "https://www.google.com", want: false},
		{name: "slack in path only", url: "https://example.com/slack.com", want: false},
		{name: "slack in path segment", url: "https://example.com/slack-export", want: false},
		{name: "not-slack.com domain", url: "https://not-slack.com", want: false},
		{name: "slackfake.com", url: "https://slackfake.com", want: false},
		{name: "fakeslack.com", url: "https://fakeslack.com/path", want: false},
		{name: "myslack.com (no dot prefix)", url: "https://myslack.com", want: false},
		{name: "slack.com as subdomain of another domain", url: "https://slack.com.evil.com", want: false},
		{name: "no scheme bare host", url: "slack.com", want: false},
		{name: "no scheme with path", url: "app.slack.com/foo", want: false},
		{name: "garbage", url: "://not-a-url", want: false},
		{name: "just a colon", url: ":", want: false},
		{name: "slack.com in query only", url: "https://evil.com?redirect=slack.com", want: false},
		{name: "slack.org", url: "https://slack.org", want: false},
		{name: "slack.com.evil.com", url: "https://slack.com.evil.com/phish", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsSlackURL(tt.url)
			if got != tt.want {
				t.Errorf("IsSlackURL(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

func TestIsSlackURLUnexported(t *testing.T) {
	samples := []string{
		"https://app.slack.com/client/T1/C2",
		"https://slack.com",
		"https://google.com",
		"",
		"not-a-url",
	}
	for _, s := range samples {
		if isSlackURL(s) != IsSlackURL(s) {
			t.Errorf("isSlackURL(%q) != IsSlackURL(%q)", s, s)
		}
	}
}

// ---------------------------------------------------------------------------
// IsAuthenticatedSlackURL & orderSlackTargets
// ---------------------------------------------------------------------------

func TestIsAuthenticatedSlackURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "app.slack.com client channel", url: "https://app.slack.com/client/E030G10V24F/C06PUAB74JW", want: true},
		{name: "app.slack.com client org only", url: "https://app.slack.com/client/E030G10V24F", want: true},
		{name: "enterprise archive URL", url: "https://redhat.enterprise.slack.com/archives/C06PUAB74JW", want: true},
		{name: "enterprise root picker", url: "https://redhat.enterprise.slack.com/", want: true},
		{name: "workspace archive URL", url: "https://myteam.slack.com/archives/C123", want: true},
		{name: "bare app.slack.com bounce", url: "https://app.slack.com/", want: false},
		{name: "app.slack.com empty client path", url: "https://app.slack.com/client/", want: false},
		{name: "bare slack.com", url: "https://slack.com/", want: false},
		{name: "slack.com signin", url: "https://slack.com/signin", want: false},
		{name: "workspace signin", url: "https://redhat.enterprise.slack.com/signin", want: false},
		{name: "SSO SAML start", url: "https://redhat.enterprise.slack.com/sso/saml/start", want: false},
		{name: "SSO bare path", url: "https://redhat.enterprise.slack.com/sso", want: false},
		{name: "SSB desktop bounce", url: "https://redhat.enterprise.slack.com/ssb/redirect", want: false},
		{name: "workspace-signin", url: "https://app.slack.com/workspace-signin", want: false},
		{name: "get-started", url: "https://myteam.slack.com/get-started", want: false},
		{name: "http scheme rejected", url: "http://app.slack.com/client/T1/C2", want: false},
		{name: "external SSO IdP", url: "https://auth.redhat.com/auth/realms/EmployeeIDP", want: false},
		{name: "empty", url: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsAuthenticatedSlackURL(tt.url); got != tt.want {
				t.Errorf("IsAuthenticatedSlackURL(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

func TestOrderSlackTargets_PrefersAppSlackClient(t *testing.T) {
	targets := []TargetInfo{
		{TargetID: "picker", Type: "page", URL: "https://redhat.enterprise.slack.com/"},
		{TargetID: "sso", Type: "page", URL: "https://redhat.enterprise.slack.com/sso/saml/start"},
		{TargetID: "sw", Type: "service_worker", URL: "https://app.slack.com/client/E030G10V24F/C1"},
		{TargetID: "client", Type: "page", URL: "https://app.slack.com/client/E030G10V24F/C027F3GAQ"},
		{TargetID: "google", Type: "page", URL: "https://www.google.com"},
	}

	ordered := orderSlackTargets(targets)
	if len(ordered) != 2 {
		t.Fatalf("len(ordered) = %d, want 2: %+v", len(ordered), ordered)
	}
	if ordered[0].TargetID != "client" {
		t.Errorf("ordered[0].TargetID = %q, want client", ordered[0].TargetID)
	}
	if ordered[1].TargetID != "picker" {
		t.Errorf("ordered[1].TargetID = %q, want picker", ordered[1].TargetID)
	}
}

// ---------------------------------------------------------------------------
// WorkspaceInfo & selectWorkspaceFromTab
// ---------------------------------------------------------------------------

func TestWorkspaceInfo_APIBaseURL(t *testing.T) {
	tests := []struct {
		name string
		ws   *WorkspaceInfo
		want string
	}{
		{
			name: "enterprise team URL with trailing slash",
			ws:   &WorkspaceInfo{TeamURL: "https://redhat.enterprise.slack.com/"},
			want: "https://redhat.enterprise.slack.com/api",
		},
		{
			name: "workspace URL without trailing slash",
			ws:   &WorkspaceInfo{TeamURL: "https://myteam.slack.com"},
			want: "https://myteam.slack.com/api",
		},
		{
			name: "empty team URL falls back to slack.com",
			ws:   &WorkspaceInfo{},
			want: "https://slack.com/api",
		},
		{
			name: "nil WorkspaceInfo falls back to slack.com",
			ws:   nil,
			want: "https://slack.com/api",
		},
		{
			name: "non-Slack URL rejected and falls back",
			ws:   &WorkspaceInfo{TeamURL: "https://evil.example.com/"},
			want: "https://slack.com/api",
		},
		{
			name: "http scheme rejected and falls back",
			ws:   &WorkspaceInfo{TeamURL: "http://myteam.slack.com/"},
			want: "https://slack.com/api",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.ws.APIBaseURL(); got != tt.want {
				t.Errorf("APIBaseURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSelectWorkspaceFromTab_MatchesTabURLTeamID(t *testing.T) {
	tab := TargetInfo{
		TargetID: "TAB1",
		Type:     "page",
		URL:      "https://app.slack.com/client/E030G10V24F/C027F3GAQ",
	}
	teams := []TeamInfo{
		{ID: "T027F3GAJ", Domain: "redhat-internal", URL: "https://redhat-internal.slack.com/", HasToken: true},
		{ID: "E030G10V24F", Domain: "redhat", URL: "https://redhat.enterprise.slack.com/", HasToken: true},
	}

	ws, err := selectWorkspaceFromTab(tab, teams)
	if err != nil {
		t.Fatalf("selectWorkspaceFromTab() error = %v", err)
	}
	if ws.TeamID != "E030G10V24F" {
		t.Errorf("TeamID = %q, want E030G10V24F", ws.TeamID)
	}
	if ws.APIBaseURL() != "https://redhat.enterprise.slack.com/api" {
		t.Errorf("APIBaseURL() = %q", ws.APIBaseURL())
	}
}

func TestSelectWorkspaceFromTab_NoValidTokenReturnsErrNotSignedIn(t *testing.T) {
	tab := TargetInfo{
		TargetID: "TAB1",
		Type:     "page",
		URL:      "https://app.slack.com/client/E030G10V24F/C027F3GAQ",
	}
	_, err := selectWorkspaceFromTab(tab, []TeamInfo{{ID: "E030G10V24F", HasToken: false}})
	if !errors.Is(err, ErrNotSignedIn) || !IsAuthError(err) {
		t.Errorf("err = %v, want ErrNotSignedIn (IsAuthError=true)", err)
	}
}

// ---------------------------------------------------------------------------
// Session.Close
// ---------------------------------------------------------------------------

type stubCloser struct{ closed int }

func (c *stubCloser) Close() error {
	c.closed++
	return nil
}

func TestSessionClose_ClosesRegisteredClosersIdempotently(t *testing.T) {
	s := &Session{}
	c1, c2 := &stubCloser{}, &stubCloser{}
	s.registerCloser(c1)
	s.registerCloser(c2)

	s.Close()
	s.Close() // idempotent

	if c1.closed != 1 || c2.closed != 1 {
		t.Errorf("closed counts = (%d, %d), want (1, 1)", c1.closed, c2.closed)
	}
}

func TestSessionClose_NilAndZeroValue(t *testing.T) {
	var nilSess *Session
	nilSess.Close()

	var zero Session
	zero.Close()
}

// ---------------------------------------------------------------------------
// Connect — /json/version HTTP probe (zero blank tabs)
// ---------------------------------------------------------------------------

func TestConnect_VerifiesVersionEndpoint(t *testing.T) {
	var requestedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Browser":"Chrome/135","webSocketDebuggerUrl":"ws://127.0.0.1:9222/devtools/browser/abc"}`))
	}))
	defer srv.Close()

	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	if port == 0 {
		t.Skipf("httptest bound to unexpected address %s", srv.URL)
	}

	sess, err := Connect(t.Context(), &Config{DebugPort: port, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	defer sess.Close()

	if requestedPath != "/json/version" {
		t.Errorf("Connect requested %q, want /json/version", requestedPath)
	}
}

func TestConnect_UnreachablePortIsNotAuthError(t *testing.T) {
	_, err := Connect(t.Context(), &Config{DebugPort: 19, Timeout: 500 * time.Millisecond})
	if err == nil {
		t.Fatal("Connect() = nil, want connection error")
	}
	if IsAuthError(err) {
		t.Errorf("IsAuthError(connectErr) = true, want false (Chrome unreachable stays exit 1)")
	}
}

// ---------------------------------------------------------------------------
// ListTargets & FindSlackTarget
// ---------------------------------------------------------------------------

func TestListTargets_ParsesCDPResponse(t *testing.T) {
	targets := []cdpTarget{
		{ID: "AAA", Type: "page", Title: "Slack", URL: "https://app.slack.com/client/T1/C2", WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/page/AAA"},
		{ID: "BBB", Type: "page", Title: "Google", URL: "https://www.google.com"},
		{ID: "CCC", Type: "background_page", Title: "Extension", URL: "chrome-extension://xyz/bg.html"},
	}
	body, _ := json.Marshal(targets)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	if port == 0 {
		t.Skipf("httptest bound to unexpected address %s", srv.URL)
	}

	s := &Session{debugPort: port}
	result, err := s.ListTargets(t.Context())
	if err != nil {
		t.Fatalf("ListTargets() error: %v", err)
	}
	if len(result) != 3 {
		t.Fatalf("len(result) = %d, want 3", len(result))
	}
	if result[0].WebSocketDebuggerURL != "ws://127.0.0.1:9222/devtools/page/AAA" {
		t.Errorf("WebSocketDebuggerURL = %q", result[0].WebSocketDebuggerURL)
	}
}

func TestListTargets_EmptyAndErrorCases(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("[]"))
		}))
		defer srv.Close()
		var port int
		fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
		s := &Session{debugPort: port}
		got, err := s.ListTargets(t.Context())
		if err != nil || len(got) != 0 {
			t.Fatalf("got=%v err=%v, want empty nil", got, err)
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("NOT JSON"))
		}))
		defer srv.Close()
		var port int
		fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
		s := &Session{debugPort: port}
		if _, err := s.ListTargets(t.Context()); err == nil {
			t.Fatal("expected error for invalid JSON")
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		s := &Session{debugPort: 19}
		if _, err := s.ListTargets(t.Context()); err == nil {
			t.Fatal("expected error on refused port")
		}
	})
}

func TestFindSlackTarget_FoundAndNotFound(t *testing.T) {
	t.Run("found prefers client tab", func(t *testing.T) {
		targets := []cdpTarget{
			{ID: "1", Type: "page", Title: "Workspaces", URL: "https://redhat.enterprise.slack.com/"},
			{ID: "2", Type: "page", Title: "Slack", URL: "https://app.slack.com/client/E030G10V24F/C2"},
		}
		body, _ := json.Marshal(targets)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(body)
		}))
		defer srv.Close()

		var port int
		fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
		s := &Session{debugPort: port}
		target, err := s.FindSlackTarget(t.Context())
		if err != nil {
			t.Fatalf("FindSlackTarget() error: %v", err)
		}
		if target.TargetID != "2" {
			t.Errorf("TargetID = %q, want 2", target.TargetID)
		}
	})

	t.Run("SSO bounce tab returns ErrNoSlackTab", func(t *testing.T) {
		targets := []cdpTarget{
			{ID: "1", Type: "page", Title: "Sign in", URL: "https://redhat.enterprise.slack.com/sso/saml/start"},
			{ID: "2", Type: "service_worker", Title: "SW", URL: "https://app.slack.com/client/T1/C2"},
		}
		body, _ := json.Marshal(targets)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(body)
		}))
		defer srv.Close()

		var port int
		fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
		s := &Session{debugPort: port}
		_, err := s.FindSlackTarget(t.Context())
		if !errors.Is(err, ErrNoSlackTab) || !IsAuthError(err) {
			t.Fatalf("FindSlackTarget() err = %v, want ErrNoSlackTab (IsAuthError=true)", err)
		}
	})
}

func TestSlackTransport_SkipsPickerTabWithoutLocalConfig(t *testing.T) {
	targets := []cdpTarget{
		{ID: "picker", Type: "page", URL: "https://redhat.enterprise.slack.com/", WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/page/picker"},
		{ID: "client", Type: "page", URL: "https://app.slack.com/client/E030G10V24F/C027F3GAQ", WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/page/client"},
	}
	body, _ := json.Marshal(targets)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)

	pickerExec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			return json.Unmarshal([]byte(`{"origin":"https://redhat.enterprise.slack.com","has_local_config":false,"teams":[]}`), result)
		},
	}
	clientExec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			return json.Unmarshal([]byte(`{
				"origin":"https://app.slack.com",
				"has_local_config":true,
				"teams":[
					{"id":"T027F3GAJ","domain":"redhat-internal","url":"https://redhat-internal.slack.com/","has_token":true},
					{"id":"E030G10V24F","domain":"redhat","url":"https://redhat.enterprise.slack.com/","has_token":true}
				]
			}`), result)
		},
	}

	s := &Session{
		debugPort: port,
		dialTarget: func(ctx context.Context, wsURL string) (TabExecutor, error) {
			if wsURL == "ws://127.0.0.1:9222/devtools/page/client" {
				return clientExec, nil
			}
			return pickerExec, nil
		},
	}

	tr, ws, err := s.SlackTransport(t.Context())
	if err != nil {
		t.Fatalf("SlackTransport() error = %v", err)
	}
	if tr == nil {
		t.Fatal("SlackTransport() returned nil transport")
	}
	if ws.TeamID != "E030G10V24F" || ws.APIBaseURL() != "https://redhat.enterprise.slack.com/api" {
		t.Errorf("ws = %+v, want E030G10V24F / https://redhat.enterprise.slack.com/api", ws)
	}
	if pickerExec.evalCalls != 0 {
		t.Errorf("picker tab should not have been dialed first; evalCalls=%d", pickerExec.evalCalls)
	}

	s.Close()
	if clientExec.closed != 1 {
		t.Errorf("clientExec.closed = %d, want 1 after Session.Close()", clientExec.closed)
	}
}

func TestSlackTransport_AllTabsUnsignedReturnsErrNotSignedIn(t *testing.T) {
	targets := []cdpTarget{
		{ID: "client", Type: "page", URL: "https://app.slack.com/client/E030G10V24F/C027F3GAQ", WebSocketDebuggerURL: "ws://127.0.0.1:9222/devtools/page/client"},
	}
	body, _ := json.Marshal(targets)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)

	exec := &fakeTabExecutor{
		evalFn: func(ctx context.Context, expr string, result any) error {
			return json.Unmarshal([]byte(`{"origin":"https://app.slack.com","has_local_config":false,"teams":[]}`), result)
		},
	}
	s := &Session{
		debugPort:  port,
		dialTarget: func(ctx context.Context, wsURL string) (TabExecutor, error) { return exec, nil },
	}

	_, _, err := s.SlackTransport(t.Context())
	if !errors.Is(err, ErrNotSignedIn) || !IsAuthError(err) {
		t.Fatalf("SlackTransport() err = %v, want ErrNotSignedIn", err)
	}
	if exec.closed != 1 {
		t.Errorf("exec.closed = %d, want 1 (closed on failed discovery)", exec.closed)
	}
}

// TestSlackTransport_SkipsUnusableTabs pins tab fallback: a tab without a
// debugger URL, one that refuses the dial and one whose inspection fails are
// each passed over for the next, and an inspected tab that is not used is
// closed. With no usable tab left the error is ErrNotSignedIn and names the
// last cause.
func TestSlackTransport_SkipsUnusableTabs(t *testing.T) {
	const signedIn = `{"origin":"https://app.slack.com","has_local_config":true,"teams":[
		{"id":"E030G10V24F","domain":"acme","url":"https://acme.enterprise.slack.com/","has_token":true}]}`
	tab := func(id, wsURL string) cdpTarget {
		return cdpTarget{ID: id, Type: "page", URL: "https://app.slack.com/client/E030G10V24F/" + id, WebSocketDebuggerURL: wsURL}
	}
	unusable := []cdpTarget{tab("C1", ""), tab("C2", "ws://refused"), tab("C3", "ws://broken")}

	setup := func(t *testing.T, targets []cdpTarget) (*Session, *fakeTabExecutor, *fakeTabExecutor) {
		t.Helper()
		body, err := json.Marshal(targets)
		if err != nil {
			t.Fatalf("marshal targets: %v", err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(body)
		}))
		t.Cleanup(srv.Close)
		var port int
		if _, err := fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port); err != nil {
			t.Fatalf("parse test server port from %s: %v", srv.URL, err)
		}
		broken := &fakeTabExecutor{evalFn: func(context.Context, string, any) error {
			return errors.New("inspect failed")
		}}
		good := &fakeTabExecutor{evalFn: func(_ context.Context, _ string, result any) error {
			return json.Unmarshal([]byte(signedIn), result)
		}}
		return &Session{debugPort: port, dialTarget: func(_ context.Context, wsURL string) (TabExecutor, error) {
			switch wsURL {
			case "ws://broken":
				return broken, nil
			case "ws://good":
				return good, nil
			}
			return nil, errors.New("dial refused")
		}}, broken, good
	}

	t.Run("falls through to the usable tab", func(t *testing.T) {
		s, broken, good := setup(t, append(unusable[:3:3], tab("C4", "ws://good")))
		exec, ws, err := s.attachSignedInSlackTab(t.Context())
		if err != nil {
			t.Fatalf("attachSignedInSlackTab() error = %v, want the fourth tab", err)
		}
		if exec != good || ws.TeamID != "E030G10V24F" {
			t.Errorf("attached (%v, %+v), want the usable tab's executor and team E030G10V24F", exec, ws)
		}
		if broken.closed != 1 || good.closed != 0 {
			t.Errorf("closed counts = (broken %d, good %d), want (1, 0)", broken.closed, good.closed)
		}
	})

	t.Run("no usable tab", func(t *testing.T) {
		s, _, _ := setup(t, unusable)
		exec, ws, err := s.attachSignedInSlackTab(t.Context())
		if !errors.Is(err, ErrNotSignedIn) || !strings.Contains(err.Error(), "inspect failed") {
			t.Errorf("error = %v, want ErrNotSignedIn naming the last cause", err)
		}
		if exec != nil || ws != nil {
			t.Errorf("attached (%v, %+v) with an error, want nil", exec, ws)
		}
	})

	t.Run("no Slack tab", func(t *testing.T) {
		s, _, _ := setup(t, []cdpTarget{{ID: "x", Type: "page", URL: "https://example.com/"}})
		if _, _, err := s.attachSignedInSlackTab(t.Context()); !errors.Is(err, ErrNoSlackTab) {
			t.Errorf("error = %v, want ErrNoSlackTab", err)
		}
	})
}

// TestConnect_ReturnsSessionOrError pins Connect's two results: a session
// for the configured port and timeout, or an error naming what /json/version
// got wrong and no session.
func TestConnect_ReturnsSessionOrError(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string // substring; "" means a session is returned
	}{
		{"valid endpoint", http.StatusOK, `{"webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/abc"}`, ""},
		{"error status", http.StatusBadGateway, `{}`, "HTTP 502"},
		{"not JSON", http.StatusOK, `<html>`, "failed to parse browser version response"},
		{"no debugger URL", http.StatusOK, `{"Browser":"Chrome/135"}`, "did not advertise webSocketDebuggerUrl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			var port int
			if _, err := fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port); err != nil {
				t.Fatalf("parse test server port from %s: %v", srv.URL, err)
			}

			sess, err := Connect(t.Context(), &Config{DebugPort: port, Timeout: 2 * time.Second})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Connect() error = %v, want it to contain %q", err, tt.wantErr)
				}
				if sess != nil {
					t.Errorf("Connect() session = %+v, want nil with an error", sess)
				}
				return
			}
			if err != nil {
				t.Fatalf("Connect() error = %v", err)
			}
			if sess.debugPort != port || sess.timeout != 2*time.Second {
				t.Errorf("session = (port %d, timeout %v), want (%d, 2s)", sess.debugPort, sess.timeout, port)
			}
		})
	}
}
