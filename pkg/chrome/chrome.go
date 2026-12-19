// Package chrome connects to an existing headed Chrome/Chromium browser over
// the Chrome DevTools Protocol (CDP), discovers an authenticated Slack tab, and
// executes Slack Web API calls inside that tab via window.fetch so session
// tokens and Device Bound Session Credentials (DBSC) cookies never leave Chrome.
package chrome

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"time"
)

// Session represents a connection to a Chrome browser's CDP debugging port.
// Connections to individual Slack page targets are dialed on demand via
// chromedp.DialContext and closed safely on Session.Close without ever creating
// blank tabs or sending Target.closeTarget.
type Session struct {
	debugPort  int
	timeout    time.Duration
	httpClient *http.Client

	mu      sync.Mutex
	closers []io.Closer

	// dialTarget dials a page target's webSocketDebuggerUrl. Nil selects the
	// production chromedp.DialContext executor; tests may override it.
	dialTarget func(ctx context.Context, wsURL string) (TabExecutor, error)
}

// Config holds configuration for connecting to Chrome.
type Config struct {
	// DebugPort is the Chrome DevTools Protocol port (default: 9222).
	DebugPort int

	// Timeout for CDP discovery operations (default: 30s).
	Timeout time.Duration
}

// DefaultConfig returns a config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		DebugPort: 9222,
		Timeout:   30 * time.Second,
	}
}

type cdpVersion struct {
	Browser              string `json:"Browser"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// Connect verifies that Chrome is listening on the configured CDP debugging
// port without creating any new browser tabs.
func Connect(ctx context.Context, cfg *Config) (*Session, error) {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	httpClient := &http.Client{Timeout: timeout}
	versionURL := fmt.Sprintf("http://127.0.0.1:%d/json/version", cfg.DebugPort)

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, versionURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create browser version request: %w", err)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to browser at http://127.0.0.1:%d: %w", cfg.DebugPort, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("browser at http://127.0.0.1:%d returned HTTP %d on /json/version", cfg.DebugPort, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("failed to read browser version response: %w", err)
	}

	var ver cdpVersion
	if err := json.Unmarshal(body, &ver); err != nil {
		return nil, fmt.Errorf("failed to parse browser version response: %w", err)
	}
	if ver.WebSocketDebuggerURL == "" {
		return nil, fmt.Errorf("browser at http://127.0.0.1:%d did not advertise webSocketDebuggerUrl", cfg.DebugPort)
	}

	return &Session{
		debugPort:  cfg.DebugPort,
		timeout:    timeout,
		httpClient: httpClient,
	}, nil
}

// Close releases any CDP WebSocket connections opened through this session.
// It closes only the client-side sockets and never sends Target.closeTarget,
// leaving all user browser tabs open.
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	closers := s.closers
	s.closers = nil
	s.mu.Unlock()

	for _, c := range closers {
		if c != nil {
			_ = c.Close()
		}
	}
}

func (s *Session) registerCloser(c io.Closer) {
	if c == nil {
		return
	}
	s.mu.Lock()
	s.closers = append(s.closers, c)
	s.mu.Unlock()
}

func (s *Session) getHTTPClient() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return http.DefaultClient
}

// cdpTarget is the JSON structure returned by Chrome's /json/list endpoint.
type cdpTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// TargetInfo contains information about a browser tab.
type TargetInfo struct {
	TargetID             string
	Type                 string
	Title                string
	URL                  string
	WebSocketDebuggerURL string
}

// ListTargets returns information about all browser tabs/targets from Chrome's
// /json/list CDP HTTP endpoint.
func (s *Session) ListTargets(ctx context.Context) ([]TargetInfo, error) {
	listURL := fmt.Sprintf("http://127.0.0.1:%d/json/list", s.debugPort)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := s.getHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list targets: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1*1024*1024)) // 1 MB limit
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var targets []cdpTarget
	if err := json.Unmarshal(body, &targets); err != nil {
		return nil, fmt.Errorf("failed to parse targets: %w", err)
	}

	var result []TargetInfo
	for _, t := range targets {
		result = append(result, TargetInfo{
			TargetID:             t.ID,
			Type:                 t.Type,
			Title:                t.Title,
			URL:                  t.URL,
			WebSocketDebuggerURL: t.WebSocketDebuggerURL,
		})
	}
	return result, nil
}

// FindSlackTarget finds the highest-priority authenticated Slack page tab in
// Chrome (preferring app.slack.com/client/... tabs over workspace-picker tabs).
// Returns ErrNoSlackTab when Chrome is reachable but has no qualifying Slack tab.
func (s *Session) FindSlackTarget(ctx context.Context) (*TargetInfo, error) {
	targets, err := s.ListTargets(ctx)
	if err != nil {
		return nil, err
	}

	candidates := orderSlackTargets(targets)
	if len(candidates) == 0 {
		return nil, ErrNoSlackTab
	}
	t := candidates[0]
	return &t, nil
}

// IsSlackURL checks if a URL belongs to Slack (slack.com or any *.slack.com subdomain).
// It parses the URL and inspects the Host field to avoid false positives from URLs
// that merely contain "slack.com" as a path segment (e.g. https://evil.com/slack.com).
func IsSlackURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname()) // strips port if present
	return host == "slack.com" || strings.HasSuffix(host, ".slack.com")
}

// isSlackURL is the unexported alias used internally within this package.
func isSlackURL(url string) bool { return IsSlackURL(url) }

// unauthenticatedSlackPathPrefixes are path prefixes on *.slack.com that
// represent sign-in, SSO, or onboarding flows rather than an active session.
var unauthenticatedSlackPathPrefixes = []string{
	"/signin",
	"/sso/",
	"/sso",
	"/ssb/",
	"/workspace-signin",
	"/get-started",
}

// IsAuthenticatedSlackURL reports whether rawURL looks like an authenticated
// Slack workspace page (rather than a sign-in page, SSO bounce, bare slack.com
// marketing URL, or bare https://app.slack.com/ redirect root).
func IsAuthenticatedSlackURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Bare slack.com serves marketing/signin/API endpoints, never an active client tab.
	if host == "slack.com" || !strings.HasSuffix(host, ".slack.com") {
		return false
	}

	path := strings.ToLower(u.Path)
	for _, prefix := range unauthenticatedSlackPathPrefixes {
		if path == prefix || strings.HasPrefix(path, prefix) {
			if prefix == "/sso" && path != "/sso" && !strings.HasPrefix(path, "/sso/") {
				continue
			}
			return false
		}
	}

	// app.slack.com only represents an open workspace when on /client/<teamID>...
	if host == "app.slack.com" {
		return extractClientTeamID(rawURL) != ""
	}
	return true
}

// isAppSlackClientURL reports whether rawURL is an https://app.slack.com/client/<team>...
// URL, which holds Slack's localConfig_v2 in localStorage.
func isAppSlackClientURL(rawURL string) bool {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") &&
		strings.EqualFold(u.Hostname(), "app.slack.com") &&
		extractClientTeamID(rawURL) != ""
}

// orderSlackTargets filters targets to authenticated Slack page targets and
// orders app.slack.com/client/... tabs first (preserving relative order within
// each tier). On Enterprise Grid, Chrome often also holds a workspace-picker
// tab at https://<org>.enterprise.slack.com/ whose origin does not contain
// localConfig_v2.
func orderSlackTargets(targets []TargetInfo) []TargetInfo {
	var primary, secondary []TargetInfo
	for _, t := range targets {
		if t.Type != "page" || !IsAuthenticatedSlackURL(t.URL) {
			continue
		}
		if isAppSlackClientURL(t.URL) {
			primary = append(primary, t)
		} else {
			secondary = append(secondary, t)
		}
	}
	return append(primary, secondary...)
}
