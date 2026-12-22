package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Granite Guardian over an OpenAI-compatible chat completions API (#268),
// such as Models.corp serving granite-guardian-3-3-8b. Unlike the Ollama
// path, the server renders Guardian's prompt frame from its chat template:
// the client sends the message as the user turn and the risk definition as
// chat_template_kwargs.guardian_config.custom_criteria, and the model
// answers "<think> </think> <score> yes|no </score>".

const (
	// chatMaxTokens bounds the answer: an empty think block and a score
	// tag fit in well under 64 tokens.
	chatMaxTokens = 64

	// chatMaxRetries is how many times a rate-limited (429) or
	// unavailable (502, 503, 504) request is retried before the error is
	// returned. Other failures are returned at once.
	chatMaxRetries = 3

	// chatRetryBase is the first backoff delay; it doubles per retry.
	chatRetryBase = 2 * time.Second

	// chatRetryAfterCap bounds a server-provided Retry-After delay.
	chatRetryAfterCap = 60 * time.Second
)

// ChatClient asks Granite Guardian questions over an OpenAI-compatible
// chat completions API.
type ChatClient struct {
	endpoint   string
	model      string
	apiKey     string
	httpClient *http.Client
	sleep      func(ctx context.Context, d time.Duration) error
}

// ChatOption configures a ChatClient.
type ChatOption func(*ChatClient)

// WithChatHTTPClient sets the HTTP client. Its redirect policy is replaced
// so a redirect is never followed (see NewChatClient).
func WithChatHTTPClient(hc *http.Client) ChatOption {
	return func(c *ChatClient) { c.httpClient = hc }
}

// withChatSleep replaces the retry sleep, so tests run without delays.
func withChatSleep(sleep func(ctx context.Context, d time.Duration) error) ChatOption {
	return func(c *ChatClient) { c.sleep = sleep }
}

// NewChatClient creates a client for the chat completions API at endpoint
// (the API base URL, ending in /v1), authenticating with apiKey as a
// bearer token. Redirects are never followed, so neither the Slack text
// nor the key is forwarded off the configured endpoint.
func NewChatClient(endpoint, model, apiKey string, opts ...ChatOption) *ChatClient {
	c := &ChatClient{
		endpoint:   strings.TrimRight(endpoint, "/"),
		model:      model,
		apiKey:     apiKey,
		httpClient: &http.Client{Timeout: defaultTimeout},
		sleep:      sleepContext,
	}
	for _, opt := range opts {
		opt(c)
	}
	hc := *c.httpClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.httpClient = &hc
	return c
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatGuardianConfig struct {
	CustomCriteria string `json:"custom_criteria"`
}

type chatTemplateKwargs struct {
	GuardianConfig chatGuardianConfig `json:"guardian_config"`
}

type chatRequest struct {
	Model              string             `json:"model"`
	Messages           []chatMessage      `json:"messages"`
	Temperature        float64            `json:"temperature"`
	MaxTokens          int                `json:"max_tokens"`
	ChatTemplateKwargs chatTemplateKwargs `json:"chat_template_kwargs"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// ChatStatusError is a non-200 answer from the chat completions API. The
// body is not kept: it may echo the request, which carries Slack text.
type ChatStatusError struct {
	StatusCode int
}

func (e *ChatStatusError) Error() string {
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("classifier: chat completions: status %d (check the API key)", e.StatusCode)
	default:
		return fmt.Sprintf("classifier: chat completions: unexpected status %d", e.StatusCode)
	}
}

// retryable reports whether a status is worth retrying.
func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// Ask puts one risk question about one message to the model and returns
// its answer text. Rate limiting and gateway errors are retried with
// backoff (honouring Retry-After); any other failure is returned, so the
// caller fails closed (guardian-classification FR-006).
func (c *ChatClient) Ask(ctx context.Context, message, definition string) (string, error) {
	data, err := json.Marshal(chatRequest{
		Model:       c.model,
		Messages:    []chatMessage{{Role: "user", Content: message}},
		Temperature: 0,
		MaxTokens:   chatMaxTokens,
		ChatTemplateKwargs: chatTemplateKwargs{
			GuardianConfig: chatGuardianConfig{CustomCriteria: definition},
		},
	})
	if err != nil {
		return "", fmt.Errorf("classifier: chat completions: %w", err)
	}

	delay := chatRetryBase
	for attempt := 0; ; attempt++ {
		answer, retryAfter, err := c.post(ctx, data)
		var statusErr *ChatStatusError
		if err == nil || !errors.As(err, &statusErr) || !retryable(statusErr.StatusCode) || attempt >= chatMaxRetries {
			return answer, err
		}
		wait := delay
		if retryAfter >= 0 {
			wait = min(retryAfter, chatRetryAfterCap)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return "", fmt.Errorf("classifier: chat completions: %w", err)
		}
		delay *= 2
	}
}

// post sends one request. It returns the answer text, or an error and the
// Retry-After delay the server gave (-1 when it gave none).
func (c *ChatClient) post(ctx context.Context, data []byte) (string, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return "", 0, fmt.Errorf("classifier: chat completions: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("classifier: chat completions: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		retryAfter, ok := parseRetryAfter(resp.Header.Get("Retry-After"))
		if !ok {
			retryAfter = -1
		}
		return "", retryAfter, &ChatStatusError{StatusCode: resp.StatusCode}
	}

	var out chatResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", 0, fmt.Errorf("classifier: chat completions: decoding the response: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", 0, errors.New("classifier: chat completions: response has no choices")
	}
	return out.Choices[0].Message.Content, 0, nil
}

// ModelAvailable checks that the API answers and serves the model, with a GET of
// {endpoint}/models. It sends no Slack text.
func (c *ChatClient) ModelAvailable(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/models", nil)
	if err != nil {
		return false, fmt.Errorf("classifier: models: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("classifier: models: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, &ChatStatusError{StatusCode: resp.StatusCode}
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return false, fmt.Errorf("classifier: models: decoding the response: %w", err)
	}
	for _, m := range out.Data {
		if m.ID == c.model {
			return true, nil
		}
	}
	return false, nil
}

// parseScore reads Granite Guardian 3.3's verdict: the first
// <score>…</score> block after the reasoning (after the last </think>,
// when there is one), trimmed and case-insensitive, yes or no. ok is
// false for anything else, including a missing score block, so the
// caller asks once more and then errs on caution (FR-005).
func parseScore(answer string) (yes, ok bool) {
	const open, close = "<score>", "</score>"
	lower := strings.ToLower(answer)
	if k := strings.LastIndex(lower, "</think>"); k >= 0 {
		lower = lower[k+len("</think>"):]
	}
	i := strings.Index(lower, open)
	if i < 0 {
		return false, false
	}
	rest := lower[i+len(open):]
	j := strings.Index(rest, close)
	if j < 0 {
		return false, false
	}
	switch strings.TrimSpace(rest[:j]) {
	case "yes":
		return true, true
	case "no":
		return false, true
	default:
		return false, false
	}
}
