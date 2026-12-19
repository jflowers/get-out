package collector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// TestStateError_Error_NamesOperationPathAndCause locks StateError's
// rendering: the operation, the checkpoint path, and the cause, matching
// the strings FileStateStore produced before the error was typed.
func TestStateError_Error_NamesOperationPathAndCause(t *testing.T) {
	tests := []struct {
		name string
		err  *StateError
		want string
	}{
		{
			name: "reading names path and cause",
			err: &StateError{
				Op:   "reading",
				Path: "/get-out/collector-state.json",
				Err:  errors.New("permission denied"),
			},
			want: "reading collector state /get-out/collector-state.json: permission denied",
		},
		{
			name: "loading names path and cause",
			err: &StateError{
				Op:   "loading",
				Path: "/get-out/collector-state.json",
				Err:  errors.New("invalid collector state: conversation \"bad key\" must hold an object, got null"),
			},
			want: `loading collector state /get-out/collector-state.json: invalid collector state: conversation "bad key" must hold an object, got null`,
		},
		{
			name: "saving names path and cause",
			err: &StateError{
				Op:   "saving",
				Path: "/get-out/collector-state.json",
				Err:  errors.New("renaming /get-out/collector-state.json.tmp to /get-out/collector-state.json: cross-device link"),
			},
			want: "saving collector state /get-out/collector-state.json: renaming /get-out/collector-state.json.tmp to /get-out/collector-state.json: cross-device link",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestStateError_Unwrap_PreservesCauseChain verifies errors.Is reaches a
// sentinel through a StateError and whatever the cause itself wraps.
func TestStateError_Unwrap_PreservesCauseChain(t *testing.T) {
	sentinel := errors.New("sentinel cause")
	stateErr := &StateError{
		Op:   "loading",
		Path: "/get-out/collector-state.json",
		Err:  fmt.Errorf("parsing collector state: %w", sentinel),
	}
	if !errors.Is(stateErr, sentinel) {
		t.Errorf("errors.Is(stateErr, sentinel) = false, want true")
	}
}

// TestIsStateError_ClassifiesThroughWrapping verifies the classifier sees
// a StateError both bare and behind caller-added %w context, and nothing
// else.
func TestIsStateError_ClassifiesThroughWrapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{
			name: "bare StateError",
			err:  &StateError{Op: "loading", Path: "/p", Err: errors.New("bad")},
			want: true,
		},
		{
			name: "StateError wrapped by caller context",
			err:  fmt.Errorf("collect run: %w", &StateError{Op: "saving", Path: "/p", Err: errors.New("bad")}),
			want: true,
		},
		{
			name: "StateError doubly wrapped",
			err:  fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", &StateError{Op: "reading", Path: "/p", Err: errors.New("bad")})),
			want: true,
		},
		{
			name: "slackapi error is not a state error",
			err:  &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
			want: false,
		},
		{name: "plain error", err: errors.New("disk full"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsStateError(tt.err); got != tt.want {
				t.Errorf("IsStateError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestFileStateStore_Load_CorruptFileReturnsStateError verifies the
// wiring: a file that fails validation surfaces as a typed StateError
// carrying the loading operation and the path, so the collect command
// can fail fast on a corrupt checkpoint without parsing message
// strings.
func TestFileStateStore_Load_CorruptFileReturnsStateError(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFileName)
	if err := os.WriteFile(path, []byte(`{"C012ABC34D"`), 0o600); err != nil {
		t.Fatalf("writing corrupt state file: %v", err)
	}

	_, err := (&FileStateStore{Path: path}).Load()
	if err == nil {
		t.Fatalf("Load() on corrupt file = nil error, want failure")
	}
	if !IsStateError(err) {
		t.Fatalf("IsStateError(Load error) = false, want true (err: %v)", err)
	}
	var stateErr *StateError
	if !errors.As(err, &stateErr) {
		t.Fatalf("errors.As(err, &stateErr) = false, want true")
	}
	if stateErr.Op != "loading" {
		t.Errorf("stateErr.Op = %q, want %q", stateErr.Op, "loading")
	}
	if stateErr.Path != path {
		t.Errorf("stateErr.Path = %q, want %q", stateErr.Path, path)
	}
}

// TestFileStateStore_Load_UnreadablePathReturnsStateError verifies the
// reading-operation wiring: a path that cannot be read as a file (here, a
// directory) surfaces as a typed StateError with Op "reading".
func TestFileStateStore_Load_UnreadablePathReturnsStateError(t *testing.T) {
	// os.ReadFile on a directory fails on every supported platform
	// without being os.ErrNotExist, which routes Load to the reading
	// failure instead of the first-run empty-state case.
	store := &FileStateStore{Path: t.TempDir()}

	_, err := store.Load()
	if err == nil {
		t.Fatalf("Load() on a directory path = nil error, want failure")
	}
	if !IsStateError(err) {
		t.Fatalf("IsStateError(Load error) = false, want true (err: %v)", err)
	}
	var stateErr *StateError
	if !errors.As(err, &stateErr) {
		t.Fatalf("errors.As(err, &stateErr) = false, want true")
	}
	if stateErr.Op != "reading" {
		t.Errorf("stateErr.Op = %q, want %q", stateErr.Op, "reading")
	}
}

// TestConversationError_ErrorAndUnwrap verifies the wrapper's rendering
// and that errors.Is and errors.As reach the cause through it — the
// property Run's fail-fast routing and Retry-After recovery depend on.
func TestConversationError_ErrorAndUnwrap_PreservesCause(t *testing.T) {
	cause := &slackapi.RateLimitError{RetryAfter: 2 * time.Second}
	err := &ConversationError{
		ConversationID: "C012ABC34D",
		Op:             OpConversationHistory,
		Err:            cause,
	}

	want := "conversations.history C012ABC34D: rate limited, retry after 2s"
	if got := err.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if err.Unwrap() != cause {
		t.Errorf("Unwrap() = %v, want the original cause", err.Unwrap())
	}

	var rateLimitErr *slackapi.RateLimitError
	if !errors.As(err, &rateLimitErr) {
		t.Fatalf("errors.As(err, &rateLimitErr) = false, want true")
	}
	if rateLimitErr.RetryAfter != 2*time.Second {
		t.Errorf("rateLimitErr.RetryAfter = %v, want %v", rateLimitErr.RetryAfter, 2*time.Second)
	}

	sentinel := errors.New("emitter rejected record")
	wrapped := &ConversationError{
		ConversationID: "D012ABC34D",
		Op:             OpUserInfo,
		Err:            fmt.Errorf("users.info fetch: %w", sentinel),
	}
	if !errors.Is(wrapped, sentinel) {
		t.Errorf("errors.Is(wrapped, sentinel) = false, want true")
	}
}

// TestIsAuthError_DelegatesThroughWrapping verifies the collector
// classifier sees auth failures through ConversationError and any other
// %w chain — the visibility the global auth fail-fast depends on.
func TestIsAuthError_DelegatesThroughWrapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{
			name: "bare AuthError",
			err:  &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
			want: true,
		},
		{
			name: "ConversationError wrapping AuthError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.AuthError{Code: slackapi.ErrCodeTokenRevoked},
			},
			want: true,
		},
		{
			name: "ConversationError wrapping auth-code APIError",
			err: &ConversationError{
				ConversationID: "G012ABC34D",
				Op:             OpConversationReplies,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeAccountInactive},
			},
			want: true,
		},
		{
			name: "ConversationError further wrapped by caller context",
			err: fmt.Errorf("collect run: %w", &ConversationError{
				ConversationID: "D012ABC34D",
				Op:             OpUserInfo,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeNotAuthed},
			}),
			want: true,
		},
		{
			name: "ConversationError wrapping non-auth APIError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeChannelNotFound},
			},
			want: false,
		},
		{
			name: "StateError is not an auth failure",
			err:  &StateError{Op: "loading", Path: "/p", Err: errors.New("bad")},
			want: false,
		},
		{name: "plain error", err: errors.New("disk full"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsAuthError(tt.err); got != tt.want {
				t.Errorf("IsAuthError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}

	// The delegation is load-bearing, so pin why: the slackapi
	// classifiers deliberately check only the immediate error type and
	// return false for wrapped errors (openspec
	// increase-contract-coverage-phase2, boundary-coverage). The moment
	// the collector adds conversation context, the bare classifier is
	// blind to the auth failure — exactly the case the chain-walking
	// helper exists for.
	wrapped := &ConversationError{
		ConversationID: "C012ABC34D",
		Op:             OpConversationHistory,
		Err:            &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
	}
	if slackapi.IsAuthError(wrapped) {
		t.Errorf("slackapi.IsAuthError(wrapped) = true, want false: if the slackapi classifiers now unwrap chains, update this contract and the collector helper's rationale")
	}
}

// TestIsNotFoundError_DelegatesThroughWrapping verifies not-found
// classification survives collector wrapping for per-conversation
// isolation routing.
func TestIsNotFoundError_DelegatesThroughWrapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{
			name: "bare NotFoundError",
			err:  &slackapi.NotFoundError{ResourceType: "channel", ResourceID: "C012ABC34D"},
			want: true,
		},
		{
			name: "ConversationError wrapping NotFoundError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.NotFoundError{ResourceType: "channel", ResourceID: "C012ABC34D"},
			},
			want: true,
		},
		{
			name: "ConversationError wrapping thread_not_found APIError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationReplies,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeThreadNotFound},
			},
			want: true,
		},
		{
			name: "ConversationError wrapping user_not_found APIError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpUserInfo,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeUserNotFound},
			},
			want: true,
		},
		{
			name: "ConversationError further wrapped by caller context",
			err: fmt.Errorf("collect run: %w", &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeMessageNotFound},
			}),
			want: true,
		},
		{
			name: "ConversationError wrapping AuthError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
			},
			want: false,
		},
		{name: "plain error", err: errors.New("disk full"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsNotFoundError(tt.err); got != tt.want {
				t.Errorf("IsNotFoundError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestIsRateLimitError_DelegatesThroughWrapping verifies rate-limit
// classification survives collector wrapping. The slackapi client
// converts a ratelimited APIError to *RateLimitError before surfacing
// it, so the classifier is a type check by contract; the collector
// delegates faithfully rather than re-deriving classification from API
// codes.
func TestIsRateLimitError_DelegatesThroughWrapping(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{
			name: "bare RateLimitError",
			err:  &slackapi.RateLimitError{RetryAfter: 2 * time.Second},
			want: true,
		},
		{
			name: "ConversationError wrapping RateLimitError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.RateLimitError{RetryAfter: 2 * time.Second},
			},
			want: true,
		},
		{
			name: "ConversationError further wrapped by caller context",
			err: fmt.Errorf("collect run: %w", &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationReplies,
				Err:            &slackapi.RateLimitError{RetryAfter: 500 * time.Millisecond},
			}),
			want: true,
		},
		{
			name: "ConversationError wrapping raw ratelimited APIError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.APIError{Code: slackapi.ErrCodeRateLimited},
			},
			want: false,
		},
		{
			name: "ConversationError wrapping AuthError",
			err: &ConversationError{
				ConversationID: "C012ABC34D",
				Op:             OpConversationHistory,
				Err:            &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
			},
			want: false,
		},
		{name: "plain error", err: errors.New("disk full"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsRateLimitError(tt.err); got != tt.want {
				t.Errorf("IsRateLimitError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestIsAuthError_TraversesJoinedErrors verifies the chain walk handles
// errors.Join's multi-error unwrap in addition to single %w links.
func TestIsAuthError_TraversesJoinedErrors(t *testing.T) {
	joined := errors.Join(
		errors.New("first failure"),
		&ConversationError{
			ConversationID: "C012ABC34D",
			Op:             OpConversationHistory,
			Err:            &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth},
		},
	)
	if !IsAuthError(joined) {
		t.Errorf("IsAuthError(joined) = false, want true")
	}

	negative := errors.Join(errors.New("first failure"), errors.New("second failure"))
	if IsAuthError(negative) {
		t.Errorf("IsAuthError(joined plain errors) = true, want false")
	}
}

func TestIsAuthError_RecognizesChromeAuthErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "ErrNoSlackTab", err: chrome.ErrNoSlackTab, want: true},
		{name: "ErrNotSignedIn wrapped", err: fmt.Errorf("collector: %w", chrome.ErrNotSignedIn), want: true},
		{name: "ErrAuthRedirect in ConversationError", err: &ConversationError{ConversationID: "C123", Op: OpConversationHistory, Err: chrome.ErrAuthRedirect}, want: true},
		{name: "dbsc_cookie_invalid", err: &slackapi.AuthError{Code: slackapi.ErrCodeDBSCCookieInvalid}, want: true},
		{name: "Chrome unreachable connection error stays non-auth", err: fmt.Errorf("connecting to Chrome: connection refused"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsAuthError(tt.err); got != tt.want {
				t.Errorf("IsAuthError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
