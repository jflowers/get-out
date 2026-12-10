package chrome

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// SlackCredentials contains the extracted Slack authentication tokens.
type SlackCredentials struct {
	Token        string // xoxc-... token from localStorage
	Cookie       string // xoxd-... d-cookie value (for display/logging)
	CookieHeader string // All slack.com cookies as "name=value; name=value" (for API requests)
	TeamID       string // Team/workspace ID
	TeamDomain   string // Team domain (e.g., "mycompany")
}

// localConfigV2 represents the structure of Slack's localStorage data.
type localConfigV2 struct {
	Teams map[string]teamConfig `json:"teams"`
}

type teamConfig struct {
	Token  string `json:"token"`
	ID     string `json:"id"`
	Domain string `json:"domain"`
	Name   string `json:"name"`
}

// ExtractCredentials extracts Slack credentials from the browser session.
// It navigates to a Slack tab and extracts the xoxc token and xoxd cookie.
func (s *Session) ExtractCredentials(ctx context.Context) (*SlackCredentials, error) {
	// Find the Slack tab
	slackTarget, err := s.FindSlackTarget(ctx)
	if err != nil {
		return nil, err
	}

	// Switch to the Slack tab
	// Note: We intentionally discard the cancel func. Calling cancel() would
	// send Target.closeTarget to Chrome, closing the user's Slack tab.
	tabCtx, _ := chromedp.NewContext(s.allocCtx, chromedp.WithTargetID(target.ID(slackTarget.TargetID)))

	// Extract token from localStorage
	var localConfigRaw string
	err = chromedp.Run(tabCtx,
		chromedp.Evaluate(`localStorage.getItem('localConfig_v2')`, &localConfigRaw),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read localStorage: %w", err)
	}

	if localConfigRaw == "" {
		return nil, fmt.Errorf("no Slack config found in localStorage (localConfig_v2 is empty)")
	}

	// Parse the config
	var config localConfigV2
	if err := json.Unmarshal([]byte(localConfigRaw), &config); err != nil {
		return nil, fmt.Errorf("failed to parse localStorage config: %w", err)
	}

	if len(config.Teams) == 0 {
		return nil, fmt.Errorf("no teams found in localStorage config")
	}

	// Get the first team's token (or we could let user specify which workspace)
	var creds SlackCredentials
	for _, team := range config.Teams {
		if team.Token != "" && strings.HasPrefix(team.Token, "xoxc-") {
			creds.Token = team.Token
			creds.TeamID = team.ID
			creds.TeamDomain = team.Domain
			break
		}
	}

	if creds.Token == "" {
		return nil, fmt.Errorf("no valid xoxc token found in localStorage")
	}

	// Extract all slack.com cookies; the d cookie is required.
	dCookie, cookieHeader, err := s.extractSlackCookies(tabCtx)
	if err != nil {
		return nil, fmt.Errorf("failed to extract cookies: %w", err)
	}
	creds.Cookie = dCookie
	creds.CookieHeader = cookieHeader

	// Store in session for convenience
	s.Token = creds.Token
	s.Cookie = creds.Cookie

	return &creds, nil
}

// extractSlackCookies extracts all slack.com cookies from the browser tab.
// It returns the d-cookie value (for display), the full cookie header string
// (for API requests), and an error. Enterprise Grid workspaces require
// cookies beyond the d cookie for API authentication (#196).
func (s *Session) extractSlackCookies(ctx context.Context) (dCookie string, cookieHeader string, err error) {
	var cookies []*network.Cookie

	err = chromedp.Run(ctx,
		chromedp.ActionFunc(func(ctx context.Context) error {
			var err error
			cookies, err = network.GetCookies().Do(cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Target))
			return err
		}),
	)
	if err != nil {
		return "", "", fmt.Errorf("failed to get cookies: %w", err)
	}

	return formatSlackCookies(cookies)
}

// formatSlackCookies formats a CDP cookie jar for Slack API requests.
// It keeps only slack.com cookies, URL-decodes CDP's percent-encoded values
// (%3D for =) for the HTTP Cookie header, joins them as "name=value; ...",
// and returns the decoded d-cookie value separately for display/logging.
// The d cookie is required: an error is returned when the jar holds no
// slack.com d cookie (#196, FR-002, FR-005).
//
// The pure-function split keeps the chromedp I/O stub thin and puts the
// formatting contract where a table-driven test can pin it (PR #197
// review).
func formatSlackCookies(cookies []*network.Cookie) (dCookie string, cookieHeader string, err error) {
	// Collect all slack.com cookies into a cookie header. CDP returns
	// URL-encoded values (%3D for =); decode them for the HTTP Cookie
	// header, which expects decoded values.
	var parts []string
	for _, c := range cookies {
		if !strings.Contains(c.Domain, "slack.com") {
			continue
		}
		decoded, decErr := url.QueryUnescape(c.Value)
		if decErr != nil {
			decoded = c.Value
		}
		parts = append(parts, c.Name+"="+decoded)
		if c.Name == "d" {
			dCookie = decoded
		}
	}

	if dCookie == "" {
		return "", "", fmt.Errorf("no 'd' cookie found for slack.com")
	}

	return dCookie, strings.Join(parts, "; "), nil
}

// ExtractCredentialsForTeam extracts credentials for a specific team/workspace.
func (s *Session) ExtractCredentialsForTeam(ctx context.Context, teamDomain string) (*SlackCredentials, error) {
	// Find the Slack tab
	slackTarget, err := s.FindSlackTarget(ctx)
	if err != nil {
		return nil, err
	}

	// Switch to the Slack tab (don't cancel — that closes the tab)
	tabCtx, _ := chromedp.NewContext(s.allocCtx, chromedp.WithTargetID(target.ID(slackTarget.TargetID)))

	// Extract token from localStorage
	var localConfigRaw string
	err = chromedp.Run(tabCtx,
		chromedp.Evaluate(`localStorage.getItem('localConfig_v2')`, &localConfigRaw),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read localStorage: %w", err)
	}

	if localConfigRaw == "" {
		return nil, fmt.Errorf("no Slack config found in localStorage")
	}

	// Parse the config
	var config localConfigV2
	if err := json.Unmarshal([]byte(localConfigRaw), &config); err != nil {
		return nil, fmt.Errorf("failed to parse localStorage config: %w", err)
	}

	// Find the specific team
	var creds SlackCredentials
	for _, team := range config.Teams {
		if team.Domain == teamDomain && strings.HasPrefix(team.Token, "xoxc-") {
			creds.Token = team.Token
			creds.TeamID = team.ID
			creds.TeamDomain = team.Domain
			break
		}
	}

	if creds.Token == "" {
		return nil, fmt.Errorf("no token found for team domain %q", teamDomain)
	}

	// Extract all slack.com cookies; the d cookie is required.
	dCookie, cookieHeader, err := s.extractSlackCookies(tabCtx)
	if err != nil {
		return nil, fmt.Errorf("failed to extract cookies: %w", err)
	}
	creds.Cookie = dCookie
	creds.CookieHeader = cookieHeader

	s.Token = creds.Token
	s.Cookie = creds.Cookie

	return &creds, nil
}

// ListAvailableTeams returns all teams/workspaces available in the browser session.
func (s *Session) ListAvailableTeams(ctx context.Context) ([]TeamInfo, error) {
	slackTarget, err := s.FindSlackTarget(ctx)
	if err != nil {
		return nil, err
	}

	tabCtx, _ := chromedp.NewContext(s.allocCtx, chromedp.WithTargetID(target.ID(slackTarget.TargetID)))

	var localConfigRaw string
	err = chromedp.Run(tabCtx,
		chromedp.Evaluate(`localStorage.getItem('localConfig_v2')`, &localConfigRaw),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read localStorage: %w", err)
	}

	if localConfigRaw == "" {
		return nil, nil
	}

	var config localConfigV2
	if err := json.Unmarshal([]byte(localConfigRaw), &config); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	var teams []TeamInfo
	for _, t := range config.Teams {
		teams = append(teams, TeamInfo{
			ID:       t.ID,
			Domain:   t.Domain,
			Name:     t.Name,
			HasToken: t.Token != "" && strings.HasPrefix(t.Token, "xoxc-"),
		})
	}

	return teams, nil
}

// TeamInfo contains basic information about a Slack workspace.
type TeamInfo struct {
	ID       string
	Domain   string
	Name     string
	HasToken bool
}
