package slackapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultBaseURL = "https://slack.com/api"
	defaultTimeout = 30 * time.Second
)

// Client is a Slack API client supporting both in-browser Chrome transport and
// bot API token authentication.
type Client struct {
	httpClient *http.Client
	baseURL    string
	token      string // xoxb- token (API mode only; Chrome mode reads xoxc- inside Chrome)
	mode       AuthMode
	limiter    *RateLimiter
}

// AuthMode represents the authentication mode.
type AuthMode int

const (
	// AuthModeChrome routes requests through a Chrome-backed http.RoundTripper
	// where the signed-in tab reads xoxc- from localStorage and attaches DBSC
	// cookies natively. No credentials enter Go memory.
	AuthModeChrome AuthMode = iota
	// AuthModeAPI uses xoxb token (currently unused; retained for API compatibility)
	AuthModeAPI
)

// ClientOption configures the client.
type ClientOption func(*Client)

// WithHTTPClient sets a custom HTTP client.
func WithHTTPClient(c *http.Client) ClientOption {
	return func(client *Client) {
		client.httpClient = c
	}
}

// WithBaseURL sets a custom base URL.
func WithBaseURL(u string) ClientOption {
	return func(client *Client) {
		client.baseURL = u
	}
}

// WithRateLimiter sets a custom rate limiter (useful for testing).
func WithRateLimiter(rl *RateLimiter) ClientOption {
	return func(client *Client) {
		client.limiter = rl
	}
}

// NewChromeClient creates a Slack API client backed by an in-browser Chrome
// http.RoundTripper (e.g., *chrome.TabTransport). Authentication happens
// exclusively inside the signed-in Chrome tab: this client sends no
// Authorization or Cookie headers.
func NewChromeClient(transport http.RoundTripper, opts ...ClientOption) *Client {
	c := &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   defaultTimeout,
		},
		baseURL: defaultBaseURL,
		mode:    AuthModeChrome,
		limiter: NewRateLimiter(DefaultTierIntervals()),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// NewAPIClient creates a client using an API token.
// Currently unused by get-out (all exports use browser mode).
func NewAPIClient(token string, opts ...ClientOption) *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: defaultTimeout},
		baseURL:    defaultBaseURL,
		token:      token,
		mode:       AuthModeAPI,
		limiter:    NewRateLimiter(DefaultTierIntervals()),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Mode returns the authentication mode of the client.
func (c *Client) Mode() AuthMode {
	return c.mode
}

// SetDebug enables or disables debug logging for the rate limiter.
func (c *Client) SetDebug(debug bool) {
	c.limiter.SetDebug(debug)
}

// request makes an API request to Slack with automatic rate-limit retry.
// The rate limiter paces requests per endpoint to avoid 429 responses.
func (c *Client) request(ctx context.Context, method, endpoint string, params url.Values, result interface{}) error {
	const maxRetries = 3

	for attempt := 0; attempt <= maxRetries; attempt++ {
		// Wait for rate limit clearance
		if err := c.limiter.Wait(ctx, endpoint); err != nil {
			return err
		}

		err := c.doRequest(ctx, method, endpoint, params, result)
		if err == nil {
			c.limiter.RecordSuccess(endpoint)
			return nil
		}

		// If rate-limited, record the backoff and let the next Wait() handle the delay
		rle, ok := err.(*RateLimitError)
		if !ok || attempt == maxRetries {
			return err
		}

		c.limiter.RecordRateLimit(endpoint, rle.RetryAfter)
		fmt.Fprintf(os.Stderr, "  Rate limited on %s, backing off (attempt %d/%d)\n", endpoint, attempt+1, maxRetries)
	}

	return fmt.Errorf("exhausted retries for %s", endpoint)
}

// AuthTestResponse contains the result of an auth.test API call.
type AuthTestResponse struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
	URL    string `json:"url,omitempty"`
	Team   string `json:"team,omitempty"`
	User   string `json:"user,omitempty"`
	TeamID string `json:"team_id,omitempty"`
	UserID string `json:"user_id,omitempty"`
}

// ValidateAuth checks if the current token is still valid by calling auth.test.
// Returns the auth response with team/user info, or an error if the session has expired.
// Call this before long-running exports to fail fast.
func (c *Client) ValidateAuth(ctx context.Context) (*AuthTestResponse, error) {
	var resp AuthTestResponse
	if err := c.doRequest(ctx, "POST", "auth.test", nil, &resp); err != nil {
		return nil, fmt.Errorf("session validation failed: %w", err)
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// doRequest performs a single API request to Slack.
func (c *Client) doRequest(ctx context.Context, method, endpoint string, params url.Values, result interface{}) error {
	u := fmt.Sprintf("%s/%s", c.baseURL, endpoint)

	var body io.Reader
	if params != nil {
		body = strings.NewReader(params.Encode())
	}

	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers. In Chrome mode authentication happens inside the tab
	// (form-body xoxc- + browser cookies), so no Authorization or Cookie
	// header is set here.
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.mode == AuthModeAPI && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	// Check for rate limiting
	if resp.StatusCode == http.StatusTooManyRequests {
		retryAfter := 1 * time.Second
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil {
				retryAfter = time.Duration(secs) * time.Second
			}
		}
		return &RateLimitError{RetryAfter: retryAfter}
	}

	// Classify HTTP authentication failures and redirects (e.g., empty-body
	// 403 or 302 SSO bounce) as AuthError before JSON decoding.
	if resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusForbidden ||
		(resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return &AuthError{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}

	// Read response body (capped at 10 MB to prevent unbounded memory use)
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	// Parse response
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("failed to parse response: %w", err)
	}

	return nil
}

// GetConversationHistory retrieves message history for a conversation.
func (c *Client) GetConversationHistory(ctx context.Context, channelID string, opts *HistoryOptions) (*HistoryResponse, error) {
	params := url.Values{}
	params.Set("channel", channelID)

	if opts != nil {
		if opts.Limit > 0 {
			params.Set("limit", strconv.Itoa(opts.Limit))
		}
		if opts.Cursor != "" {
			params.Set("cursor", opts.Cursor)
		}
		if opts.Oldest != "" {
			params.Set("oldest", opts.Oldest)
		}
		if opts.Latest != "" {
			params.Set("latest", opts.Latest)
		}
		if opts.Inclusive {
			params.Set("inclusive", "true")
		}
	} else {
		params.Set("limit", "100")
	}

	var resp HistoryResponse
	if err := c.request(ctx, "POST", "conversations.history", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// HistoryOptions configures GetConversationHistory.
type HistoryOptions struct {
	Limit     int    // Max messages to return (default 100, max 1000)
	Cursor    string // Pagination cursor
	Oldest    string // Only messages after this timestamp
	Latest    string // Only messages before this timestamp
	Inclusive bool   // Include messages with oldest/latest timestamp
}

// GetConversationReplies retrieves replies to a thread.
func (c *Client) GetConversationReplies(ctx context.Context, channelID, threadTS string, opts *RepliesOptions) (*RepliesResponse, error) {
	params := url.Values{}
	params.Set("channel", channelID)
	params.Set("ts", threadTS)

	if opts != nil {
		if opts.Limit > 0 {
			params.Set("limit", strconv.Itoa(opts.Limit))
		}
		if opts.Cursor != "" {
			params.Set("cursor", opts.Cursor)
		}
		if opts.Oldest != "" {
			params.Set("oldest", opts.Oldest)
		}
		if opts.Latest != "" {
			params.Set("latest", opts.Latest)
		}
		if opts.Inclusive {
			params.Set("inclusive", "true")
		}
	} else {
		params.Set("limit", "100")
	}

	var resp RepliesResponse
	if err := c.request(ctx, "POST", "conversations.replies", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// RepliesOptions configures GetConversationReplies.
type RepliesOptions struct {
	Limit     int
	Cursor    string
	Oldest    string
	Latest    string
	Inclusive bool
}

// GetUserInfo retrieves information about a user.
func (c *Client) GetUserInfo(ctx context.Context, userID string) (*User, error) {
	params := url.Values{}
	params.Set("user", userID)

	var resp UserInfoResponse
	if err := c.request(ctx, "POST", "users.info", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp.User, nil
}

// GetUsers retrieves all users in the workspace.
func (c *Client) GetUsers(ctx context.Context, cursor string) (*UsersListResponse, error) {
	params := url.Values{}
	params.Set("limit", "200")
	if cursor != "" {
		params.Set("cursor", cursor)
	}

	var resp UsersListResponse
	if err := c.request(ctx, "POST", "users.list", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// GetConversationMembers retrieves the member IDs of a conversation.
func (c *Client) GetConversationMembers(ctx context.Context, channelID, cursor string) (*MembersResponse, error) {
	params := url.Values{}
	params.Set("channel", channelID)
	params.Set("limit", "200")
	if cursor != "" {
		params.Set("cursor", cursor)
	}

	var resp MembersResponse
	if err := c.request(ctx, "POST", "conversations.members", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// GetConversationInfo retrieves information about a conversation.
func (c *Client) GetConversationInfo(ctx context.Context, channelID string) (*Conversation, error) {
	params := url.Values{}
	params.Set("channel", channelID)

	var resp ConversationInfoResponse
	if err := c.request(ctx, "POST", "conversations.info", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp.Channel, nil
}

// ListConversations retrieves a paginated list of Slack conversations. The opts
// parameter controls pagination cursor, conversation types, and archive
// filtering; opts may be nil for default behavior (up to 200 results, all types).
//
// Returns a non-nil *ConversationsListResponse on success, containing the
// Channels slice and pagination metadata. Returns (nil, error) if the HTTP
// request fails or the Slack API returns a non-OK response. API errors are
// classified into typed errors (e.g., *AuthError, *RateLimitError) via
// classifyError.
func (c *Client) ListConversations(ctx context.Context, opts *ListConversationsOptions) (*ConversationsListResponse, error) {
	params := url.Values{}
	params.Set("limit", "200")

	if opts != nil {
		if opts.Cursor != "" {
			params.Set("cursor", opts.Cursor)
		}
		if len(opts.Types) > 0 {
			params.Set("types", strings.Join(opts.Types, ","))
		}
		if opts.ExcludeArchived {
			params.Set("exclude_archived", "true")
		}
	}

	var resp ConversationsListResponse
	if err := c.request(ctx, "POST", "conversations.list", params, &resp); err != nil {
		return nil, err
	}

	if !resp.OK {
		return nil, classifyError(resp.Error, 0)
	}

	return &resp, nil
}

// ListConversationsOptions configures ListConversations.
type ListConversationsOptions struct {
	Cursor          string
	Types           []string // "public_channel", "private_channel", "mpim", "im"
	ExcludeArchived bool
}

// GetAllMessages retrieves all messages from a conversation, handling pagination.
// oldest and latest are Slack timestamps that bound the query window; pass empty
// strings to omit bounds.
//
// The callback is invoked once per paginated batch, only when the batch contains
// at least one message. If the callback returns a non-nil error, pagination stops
// immediately and that error is returned to the caller.
//
// Rate limiting and retries are handled centrally by the client's rate limiter.
//
// Returns nil on success (all pages consumed and all callbacks returned nil).
// Returns a non-nil error if any API call fails or the callback returns an error.
func (c *Client) GetAllMessages(ctx context.Context, channelID string, oldest, latest string, callback func([]Message) error) error {
	opts := &HistoryOptions{
		Limit:  200,
		Oldest: oldest,
		Latest: latest,
	}

	for {
		resp, err := c.GetConversationHistory(ctx, channelID, opts)
		if err != nil {
			return err
		}

		if len(resp.Messages) > 0 {
			if err := callback(resp.Messages); err != nil {
				return err
			}
		}

		if !resp.HasMore || resp.ResponseMetadata.NextCursor == "" {
			break
		}

		opts.Cursor = resp.ResponseMetadata.NextCursor
	}

	return nil
}

// GetAllReplies retrieves all replies in a thread identified by channelID and
// threadTS, handling pagination automatically.
//
// The callback is invoked once per paginated batch, only when the batch contains
// at least one message. The first message in the first batch is the thread parent.
// If the callback returns a non-nil error, pagination stops immediately and that
// error is returned to the caller.
//
// Rate limiting and retries are handled centrally by the client's rate limiter.
//
// Returns nil on success (all pages consumed and all callbacks returned nil).
// Returns a non-nil error if any API call fails or the callback returns an error.
func (c *Client) GetAllReplies(ctx context.Context, channelID, threadTS string, callback func([]Message) error) error {
	opts := &RepliesOptions{
		Limit: 200,
	}

	for {
		resp, err := c.GetConversationReplies(ctx, channelID, threadTS, opts)
		if err != nil {
			return err
		}

		if len(resp.Messages) > 0 {
			if err := callback(resp.Messages); err != nil {
				return err
			}
		}

		if !resp.HasMore || resp.ResponseMetadata.NextCursor == "" {
			break
		}

		opts.Cursor = resp.ResponseMetadata.NextCursor
	}

	return nil
}

// DownloadFile downloads a file from the given URL using the client's
// authentication token (and browser cookie in browser auth mode).
//
// Returns the file contents as a byte slice on success, capped at 50 MB.
// Returns (nil, error) if the HTTP request cannot be created, the download
// fails, or the server returns a non-200 status code. Errors are wrapped with
// context describing the failure stage.
func (c *Client) DownloadFile(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Set auth headers (API mode only; Chrome mode authenticates inside Chrome).
	if c.mode == AuthModeAPI && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download file: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download file: status %s", resp.Status)
	}

	// Cap at 50 MB to prevent unbounded memory use for large file downloads.
	const maxFileSize = 50 * 1024 * 1024
	return io.ReadAll(io.LimitReader(resp.Body, maxFileSize))
}
