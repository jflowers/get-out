package collector

import (
	"errors"
	"fmt"

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// StateError reports a failure reading, validating, or persisting the
// collector-state checkpoint file. FileStateStore returns it from Load
// when the file cannot be read (Op "reading") or fails CollectorState
// validation (Op "loading"), and from Save when marshaling, the
// temp-file write, or the final rename fails (Op "saving"). Path is the
// checkpoint file the failure concerns and Err is the underlying cause.
//
// Callers route the error through IsStateError to fail fast: per the
// spec's corrupt-state edge case the file MUST NOT be deleted,
// overwritten, or silently repaired on the way out, and the collect
// command's exit-code contract distinguishes this failure from
// per-conversation collection failures, which exit 0 under partial
// success.
//
// Construction-misuse errors (an empty FileStateStore.Path, a nil state
// handed to Save) are deliberately not StateError values: they are
// programming errors, not checkpoint-file failures.
type StateError struct {
	// Op names the failed operation: "reading", "loading", or "saving".
	Op string

	// Path is the checkpoint file path the failure concerns.
	Path string

	// Err is the underlying cause. It never carries credential
	// material: the state file contains none (spec Credential
	// Hygiene), so neither can its failure chain.
	Err error
}

// Error renders the failure as "<op> collector state <path>: <cause>",
// naming the path per the spec's fail-fast requirement.
func (e *StateError) Error() string {
	return fmt.Sprintf("%s collector state %s: %v", e.Op, e.Path, e.Err)
}

// Unwrap exposes the underlying cause so errors.Is and errors.As reach
// it through the StateError.
func (e *StateError) Unwrap() error { return e.Err }

// IsStateError reports whether err is, or wraps, a *StateError. It
// walks the full error chain, so a StateError further wrapped by a
// caller with additional context still classifies.
func IsStateError(err error) bool {
	var stateErr *StateError
	return errors.As(err, &stateErr)
}

// Operation names for ConversationError.Op and UserError.Op. The
// conversation and user-fetch names match the Slack API method the
// failing call went through, so a surfaced failure identifies its
// endpoint (FR-016: exhausted retries name the endpoint and retry
// count); OpEmitUser names the one operation that is not an API call.
const (
	// OpConversationHistory is the conversations.history pagination
	// walk.
	OpConversationHistory = "conversations.history"

	// OpConversationReplies is the inline conversations.replies thread
	// fetch and its late-reply re-check.
	OpConversationReplies = "conversations.replies"

	// OpUserInfo is the users.info profile refresh.
	OpUserInfo = "users.info"

	// OpEmitUser is the user-snapshot emission through the UserEmitter
	// seam — the one user-refresh operation that is not a Slack API
	// call.
	OpEmitUser = "emit user snapshot"
)

// ConversationError wraps an error from the SlackClient seam — or any
// other per-conversation failure — with the conversation and operation
// it belongs to. Collector.Run records it on ConversationResult.Err
// under per-conversation failure isolation (FR-013): one conversation's
// failure is recorded without aborting the remaining scope.
//
// The wrapper exists to add context without losing classification.
// Unwrap exposes the cause, and this package's IsAuthError,
// IsNotFoundError, and IsRateLimitError see through the wrap; a bare
// slackapi.Is* call would not, because those classifiers check only the
// immediate error type (a deliberate, contracted behavior — openspec
// increase-contract-coverage-phase2, boundary-coverage) and return
// false for wrapped errors. Run's global auth fail-fast (spec auth edge
// case) depends on that visibility surviving the wrap.
//
// ConversationError adds only the conversation ID and operation name —
// never credential material — so wrapping preserves the underlying
// error's credential hygiene (spec Credential Hygiene: no xoxc token, d
// cookie, or Authorization material in surfaced errors).
type ConversationError struct {
	// ConversationID is the Slack conversation ID (matching
	// ^[CDGW][A-Z0-9]+$) the failing operation concerned.
	ConversationID string

	// Op names the failed operation; see the Op constants.
	Op string

	// Err is the underlying cause.
	Err error
}

// Error renders the failure as "<op> <conversation id>: <cause>".
func (e *ConversationError) Error() string {
	return fmt.Sprintf("%s %s: %v", e.Op, e.ConversationID, e.Err)
}

// Unwrap exposes the underlying cause so errors.Is, errors.As, and this
// package's Is* classifiers reach it through the wrap.
func (e *ConversationError) Unwrap() error { return e.Err }

// UserError wraps a per-user failure from the user profile refresh
// (FR-015) — a users.info fetch or a user-snapshot emission — with the
// user and operation it belongs to. Collector.Run records it on
// RunSummary.Err under per-user failure isolation: one user's refresh
// failure is recorded without aborting the remaining refresh or the
// run's message collection (spec users edge case — profile refresh
// MUST NOT abort message collection).
//
// The wrapper mirrors ConversationError: it adds only the user ID and
// operation name — never credential material — and Unwrap keeps the
// chain visible so IsAuthError, IsNotFoundError, and IsRateLimitError
// classify a wrapped cause. Run's global auth fail-fast applies to the
// users.info fetch through that visibility: a per-user *UserError is
// skipped, but an auth failure inside one aborts the run before any
// state is written (spec auth edge case).
type UserError struct {
	// UserID is the Slack user ID (matching ^U[A-Z0-9]+$) the failing
	// operation concerned.
	UserID string

	// Op names the failed operation; see the Op constants.
	Op string

	// Err is the underlying cause.
	Err error
}

// Error renders the failure as "<op> <user id>: <cause>".
func (e *UserError) Error() string {
	return fmt.Sprintf("%s %s: %v", e.Op, e.UserID, e.Err)
}

// Unwrap exposes the underlying cause so errors.Is, errors.As, and this
// package's Is* classifiers reach it through the wrap.
func (e *UserError) Unwrap() error { return e.Err }

// IsAuthError reports whether err — bare, wrapped in *ConversationError,
// or wrapped in any other %w chain — is a Slack authentication failure from
// either pkg/slackapi (invalid_auth, dbsc_cookie_invalid, HTTP 401/403/3xx)
// or pkg/chrome (missing Slack tab, unsigned-in tab, SSO redirect).
//
// Auth failures are global: the collector aborts the run immediately,
// discards in-flight staging, and writes no state — per-conversation
// isolation does not apply (spec auth edge case). Chrome CDP connection
// failures intentionally do NOT classify as auth errors (exit 1).
func IsAuthError(err error) bool {
	return chrome.IsAuthError(err) || anyChainLink(err, slackapi.IsAuthError)
}

// IsNotFoundError reports whether err — bare or wrapped — is a Slack
// not-found failure (channel, user, thread, or message). It walks every
// link of the error chain and delegates each to
// slackapi.IsNotFoundError.
//
// Not-found failures are per-conversation: the collector records the
// error on that conversation's result and continues with the remaining
// scope (FR-013), with thread_not_found specifically a no-op (spec edge
// case).
func IsNotFoundError(err error) bool {
	return anyChainLink(err, slackapi.IsNotFoundError)
}

// IsRateLimitError reports whether err — bare or wrapped — is a Slack
// rate-limit failure. It walks every link of the error chain and
// delegates each to slackapi.IsRateLimitError.
//
// The shared limiter in pkg/slackapi already retries 429s honoring
// Retry-After, so this classification surfaces only when retries are
// exhausted (FR-016). Callers that need the backoff duration recover
// *slackapi.RateLimitError with errors.As through the wrap.
func IsRateLimitError(err error) bool {
	return anyChainLink(err, slackapi.IsRateLimitError)
}

// anyChainLink reports whether classify returns true for err or any
// error in its unwrap chain, following both single-error Unwrap links
// and errors.Join's multi-error Unwrap. The slackapi classifiers it
// delegates to check only the immediate error type and never unwrap on
// their own, so this walk is what makes wrapped errors classifiable.
func anyChainLink(err error, classify func(error) bool) bool {
	if err == nil {
		return false
	}
	if classify(err) {
		return true
	}
	switch unwrapped := err.(type) {
	case interface{ Unwrap() error }:
		return anyChainLink(unwrapped.Unwrap(), classify)
	case interface{ Unwrap() []error }:
		for _, linked := range unwrapped.Unwrap() {
			if anyChainLink(linked, classify) {
				return true
			}
		}
	}
	return false
}
