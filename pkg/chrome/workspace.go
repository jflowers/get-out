package chrome

import (
	"context"
	"errors"
	"fmt"
	neturl "net/url"
	"strings"
)

// Typed authentication errors returned by pkg/chrome when Chrome is reachable
// over CDP but no signed-in Slack session is available (or the session expires
// mid-run). Chrome CDP connection failures intentionally do NOT wrap these
// errors so callers can distinguish Chrome-unreachable (exit 1) from
// unauthenticated Slack sessions (exit 4).
var (
	// ErrNoSlackTab reports that Chrome is reachable on the CDP port but no
	// authenticated Slack page tab is open.
	ErrNoSlackTab = errors.New("no authenticated Slack tab found in browser")

	// ErrNotSignedIn reports that a Slack tab exists (or was previously open)
	// but has no valid xoxc- session in localStorage or is no longer signed in.
	ErrNotSignedIn = errors.New("Slack tab is not signed in")

	// ErrAuthRedirect reports that an in-browser Slack API fetch received a
	// 3xx or opaque redirect (e.g., bouncing to SSO) and was aborted without
	// following it.
	ErrAuthRedirect = errors.New("Slack request redirected to authentication")
)

// IsAuthError reports whether err (or any wrapped error in its chain) indicates
// a missing or unauthenticated Slack browser session.
func IsAuthError(err error) bool {
	return errors.Is(err, ErrNoSlackTab) ||
		errors.Is(err, ErrNotSignedIn) ||
		errors.Is(err, ErrAuthRedirect)
}

// WorkspaceInfo holds non-secret metadata discovered passively from a signed-in
// Slack tab's localConfig_v2. It never carries tokens or cookies.
type WorkspaceInfo struct {
	TeamID     string // Workspace or Enterprise Grid org ID (e.g., "E030G10V24F")
	TeamDomain string // Team domain slug (e.g., "redhat")
	TeamName   string // Display name if present
	TeamURL    string // Workspace base URL from localConfig_v2 (e.g., "https://redhat.enterprise.slack.com/")
	TargetID   string // Chrome page target ID
	TabURL     string // URL of the attached Slack tab
}

const defaultSlackAPIBaseURL = "https://slack.com/api"

// APIBaseURL returns the Slack Web API base URL derived from TeamURL (e.g.
// "https://redhat.enterprise.slack.com/api"), falling back to
// "https://slack.com/api" when TeamURL is empty or not an HTTPS Slack URL.
func (w *WorkspaceInfo) APIBaseURL() string {
	if w == nil || w.TeamURL == "" {
		return defaultSlackAPIBaseURL
	}
	u, err := neturl.Parse(strings.TrimSpace(w.TeamURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !IsSlackURL(w.TeamURL) {
		return defaultSlackAPIBaseURL
	}
	return "https://" + u.Host + "/api"
}

// TeamInfo contains non-secret metadata about a Slack workspace present in a
// tab's localConfig_v2. Token values never leave Chrome; HasToken is a boolean
// indicating whether a valid xoxc- token exists inside the tab.
type TeamInfo struct {
	ID       string `json:"id"`
	Domain   string `json:"domain"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	HasToken bool   `json:"has_token"`
}

// tabInspectResult is the JSON envelope returned by inspectWorkspaceJS.
type tabInspectResult struct {
	Origin         string     `json:"origin"`
	Href           string     `json:"href"`
	HasLocalConfig bool       `json:"has_local_config"`
	Teams          []TeamInfo `json:"teams"`
}

// inspectWorkspaceJS reads non-secret team metadata from localConfig_v2 inside
// the tab. It inspects whether each team has an xoxc- token (as a boolean) and
// never returns any token string or cookie value across CDP.
const inspectWorkspaceJS = `(() => {
  const raw = localStorage.getItem('localConfig_v2');
  if (!raw) {
    return { origin: window.location.origin, href: window.location.href, has_local_config: false, teams: [] };
  }
  let cfg;
  try {
    cfg = JSON.parse(raw);
  } catch {
    return { origin: window.location.origin, href: window.location.href, has_local_config: false, teams: [] };
  }
  const rawTeams = (cfg && cfg.teams && typeof cfg.teams === 'object') ? Object.values(cfg.teams) : [];
  const teams = rawTeams.filter(t => t && typeof t === 'object').map(t => ({
    id: typeof t.id === 'string' ? t.id : '',
    domain: typeof t.domain === 'string' ? t.domain : '',
    name: typeof t.name === 'string' ? t.name : '',
    url: typeof t.url === 'string' ? t.url : '',
    has_token: typeof t.token === 'string' && t.token.startsWith('xoxc-'),
  }));
  return { origin: window.location.origin, href: window.location.href, has_local_config: true, teams };
})()`

// extractClientTeamID returns the team/enterprise ID segment from an
// https://app.slack.com/client/<TEAM_ID>/... URL, or "" if not present.
func extractClientTeamID(rawURL string) string {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "client") {
		return ""
	}
	id := strings.TrimSpace(parts[1])
	if id == "" {
		return ""
	}
	return id
}

// selectWorkspaceFromTab picks the active signed-in workspace from a tab's
// passive localConfig_v2 inspection result. When multiple teams are present
// (e.g., Enterprise Grid org E... plus member workspaces T...), it prefers the
// team whose ID matches the tab URL's /client/<ID>/ segment.
func selectWorkspaceFromTab(tab TargetInfo, teams []TeamInfo) (*WorkspaceInfo, error) {
	var valid []TeamInfo
	for _, t := range teams {
		if t.HasToken && t.ID != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		return nil, ErrNotSignedIn
	}

	chosen := valid[0]
	if urlTeamID := extractClientTeamID(tab.URL); urlTeamID != "" {
		for _, t := range valid {
			if t.ID == urlTeamID {
				chosen = t
				break
			}
		}
	}

	return &WorkspaceInfo{
		TeamID:     chosen.ID,
		TeamDomain: chosen.Domain,
		TeamName:   chosen.Name,
		TeamURL:    chosen.URL,
		TargetID:   tab.TargetID,
		TabURL:     tab.URL,
	}, nil
}

// DiscoverWorkspace passively locates a signed-in Slack tab and returns its
// non-secret WorkspaceInfo without sending any Slack network requests.
func (s *Session) DiscoverWorkspace(ctx context.Context) (*WorkspaceInfo, error) {
	exec, ws, err := s.attachSignedInSlackTab(ctx)
	if err != nil {
		return nil, err
	}
	_ = exec.Close()
	return ws, nil
}

// SlackTransport passively discovers a signed-in Slack tab, keeps a direct CDP
// WebSocket attached to that tab (registered with Session.Close), and returns a
// TabTransport implementing http.RoundTripper alongside non-secret WorkspaceInfo.
func (s *Session) SlackTransport(ctx context.Context) (*TabTransport, *WorkspaceInfo, error) {
	exec, ws, err := s.attachSignedInSlackTab(ctx)
	if err != nil {
		return nil, nil, err
	}
	s.registerCloser(exec)

	transport := NewTabTransport(
		exec,
		WithTeamID(ws.TeamID),
		WithTabChecker(func(checkCtx context.Context) error {
			targets, err := s.ListTargets(checkCtx)
			if err != nil {
				return err
			}
			if len(orderSlackTargets(targets)) == 0 {
				return ErrNotSignedIn
			}
			return nil
		}),
	)
	return transport, ws, nil
}

func (s *Session) attachSignedInSlackTab(ctx context.Context) (TabExecutor, *WorkspaceInfo, error) {
	targets, err := s.ListTargets(ctx)
	if err != nil {
		return nil, nil, err
	}

	candidates := orderSlackTargets(targets)
	if len(candidates) == 0 {
		return nil, nil, ErrNoSlackTab
	}

	dial := s.dialTarget
	if dial == nil {
		dial = dialPageTarget
	}

	var lastErr error
	for _, tab := range candidates {
		if tab.WebSocketDebuggerURL == "" {
			lastErr = fmt.Errorf("Slack target %s has no webSocketDebuggerUrl", tab.TargetID)
			continue
		}
		exec, err := dial(ctx, tab.WebSocketDebuggerURL)
		if err != nil {
			lastErr = err
			continue
		}

		var inspected tabInspectResult
		if err := exec.Eval(ctx, inspectWorkspaceJS, &inspected); err != nil {
			_ = exec.Close()
			lastErr = err
			continue
		}

		ws, err := selectWorkspaceFromTab(tab, inspected.Teams)
		if err != nil {
			_ = exec.Close()
			lastErr = err
			continue
		}
		return exec, ws, nil
	}

	if lastErr != nil && !IsAuthError(lastErr) {
		return nil, nil, fmt.Errorf("%w: %v", ErrNotSignedIn, lastErr)
	}
	return nil, nil, ErrNotSignedIn
}
