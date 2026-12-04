package collector

import (
	"context"
	"fmt"
	"sync"

	"github.com/jflowers/get-out/pkg/slackapi"
)

// FakeSlackClient is an in-memory SlackClient test double (FR-021, SC-006).
// It serves canned, cursor-ordered pages, records every call together with
// the options the collector passed, and injects typed errors, so contract
// tests drive pagination chains, thread re-checks, rate-limit backoff, and
// auth fail-fast without live Slack. It is safe for concurrent use, although
// the collector is specified to call it sequentially.
//
// Serving model: pages are served strictly in seeded order, one per
// successful call; the cursor the collector passes is recorded but does not
// select the page, and a call that returns an injected error does not
// consume a page, so a retried call receives the page the failed attempt
// was fetching. When a conversation's page queue runs out the fake fails
// loudly rather than inventing an empty page — seed an explicit empty
// terminal page (for example for the idempotent re-run, SC-002) instead of
// relying on exhaustion.
type FakeSlackClient struct {
	mu sync.Mutex

	// History holds the canned conversations.history pages per
	// conversation ID, served in order on successive successful calls.
	History map[string][]*slackapi.HistoryResponse

	// HistoryErrors holds the per-call error sequence per conversation ID.
	// Entry i is returned by the (i+1)-th call for that conversation
	// instead of a page, without consuming one; a nil entry is no error.
	// A non-empty sequence repeats its final entry once exhausted, so a
	// single entry injects a persistent failure (for example exhausted
	// 429 retries, FR-016) and a trailing nil entry recovers.
	HistoryErrors map[string][]error

	// Replies holds the canned conversations.replies pages per thread,
	// keyed by conversation ID then parent thread ts, served in order on
	// successive successful calls.
	Replies map[string]map[string][]*slackapi.RepliesResponse

	// RepliesErrors holds the per-call error sequence per thread, keyed
	// like Replies. Inject *slackapi.NotFoundError to exercise the
	// thread_not_found no-op edge case.
	RepliesErrors map[string]map[string][]error

	// Users holds the canned users.info profile per user ID, returned on
	// every successful call for that ID.
	Users map[string]*slackapi.User

	// UserErrors holds the per-call error sequence per user ID, returned
	// instead of the profile; a user with an injected error needs no
	// seeded profile.
	UserErrors map[string][]error

	// HistoryCalls records every GetConversationHistory invocation in
	// call order, including calls that returned injected or
	// queue-exhaustion errors.
	HistoryCalls []FakeHistoryCall

	// RepliesCalls records every GetConversationReplies invocation in
	// call order, including calls that returned injected or
	// queue-exhaustion errors.
	RepliesCalls []FakeRepliesCall

	// UserCalls records every GetUserInfo invocation in call order,
	// including calls that returned injected or unseeded errors.
	UserCalls []FakeUserCall
}

// FakeHistoryCall records one GetConversationHistory invocation: the
// conversation, the pagination options the collector passed, and the
// outcome the fake returned. Recorded outcomes keep the page queues
// aligned across retries — only calls with a nil Err consume a page.
type FakeHistoryCall struct {
	// ChannelID is the conversation the collector requested history for.
	ChannelID string

	// Limit, Cursor, Oldest, Latest, and Inclusive mirror the
	// slackapi.HistoryOptions the collector passed, zero when opts was
	// nil. Oldest is empty on a first run (FR-005) and carries the stored
	// last_seen_ts on incremental runs.
	Limit     int
	Cursor    string
	Oldest    string
	Latest    string
	Inclusive bool

	// Err is the error the fake returned for this call — an injected
	// error, a queue-exhaustion error, or nil when a canned page was
	// served.
	Err error
}

// FakeRepliesCall records one GetConversationReplies invocation, mirroring
// FakeHistoryCall for a thread fetch.
type FakeRepliesCall struct {
	// ChannelID is the conversation holding the thread.
	ChannelID string

	// ThreadTS is the parent ts of the thread the collector requested.
	ThreadTS string

	// Limit, Cursor, Oldest, Latest, and Inclusive mirror the
	// slackapi.RepliesOptions the collector passed, zero when opts was
	// nil.
	Limit     int
	Cursor    string
	Oldest    string
	Latest    string
	Inclusive bool

	// Err is the error the fake returned for this call, or nil when a
	// canned page was served.
	Err error
}

// FakeUserCall records one GetUserInfo invocation.
type FakeUserCall struct {
	// UserID is the user the collector requested a profile for.
	UserID string

	// Err is the error the fake returned for this call, or nil when a
	// canned profile was served.
	Err error
}

// NewFakeSlackClient returns a FakeSlackClient with its seed maps ready to
// populate. Direct composite-literal construction also works when every
// seed map is initialized in the literal.
func NewFakeSlackClient() *FakeSlackClient {
	return &FakeSlackClient{
		History:       make(map[string][]*slackapi.HistoryResponse),
		HistoryErrors: make(map[string][]error),
		Replies:       make(map[string]map[string][]*slackapi.RepliesResponse),
		RepliesErrors: make(map[string]map[string][]error),
		Users:         make(map[string]*slackapi.User),
		UserErrors:    make(map[string][]error),
	}
}

// GetConversationHistory records the call and returns the next canned page
// for channelID, the error injected for the conversation's current call
// index, or a loud error when no seeded page remains.
func (f *FakeSlackClient) GetConversationHistory(ctx context.Context, channelID string, opts *slackapi.HistoryOptions) (*slackapi.HistoryResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	call := FakeHistoryCall{ChannelID: channelID}
	if opts != nil {
		call.Limit = opts.Limit
		call.Cursor = opts.Cursor
		call.Oldest = opts.Oldest
		call.Latest = opts.Latest
		call.Inclusive = opts.Inclusive
	}

	// The error sequence is indexed by the conversation's call count
	// (errored calls included); the page queue advances only on calls
	// that served a page, so a retry after an injected error re-fetches
	// the same page position.
	calls, served := 0, 0
	for _, c := range f.HistoryCalls {
		if c.ChannelID == channelID {
			calls++
			if c.Err == nil {
				served++
			}
		}
	}

	var (
		page  *slackapi.HistoryResponse
		err   error
		pages = f.History[channelID]
	)
	if injected := errorAt(f.HistoryErrors[channelID], calls); injected != nil {
		err = injected
	} else if served >= len(pages) {
		err = fmt.Errorf("fake slack client: conversation %s has no canned history page at index %d (seeded %d page(s))", channelID, served, len(pages))
	} else {
		page = pages[served]
	}

	call.Err = err
	f.HistoryCalls = append(f.HistoryCalls, call)
	return page, err
}

// GetConversationReplies records the call and returns the next canned page
// for the thread rooted at threadTS in channelID, the error injected for
// that thread's current call index, or a loud error when no seeded page
// remains.
func (f *FakeSlackClient) GetConversationReplies(ctx context.Context, channelID, threadTS string, opts *slackapi.RepliesOptions) (*slackapi.RepliesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	call := FakeRepliesCall{ChannelID: channelID, ThreadTS: threadTS}
	if opts != nil {
		call.Limit = opts.Limit
		call.Cursor = opts.Cursor
		call.Oldest = opts.Oldest
		call.Latest = opts.Latest
		call.Inclusive = opts.Inclusive
	}

	// Same indexing model as GetConversationHistory, scoped per thread.
	calls, served := 0, 0
	for _, c := range f.RepliesCalls {
		if c.ChannelID == channelID && c.ThreadTS == threadTS {
			calls++
			if c.Err == nil {
				served++
			}
		}
	}

	var (
		page  *slackapi.RepliesResponse
		err   error
		pages = f.Replies[channelID][threadTS]
	)
	if injected := errorAt(f.RepliesErrors[channelID][threadTS], calls); injected != nil {
		err = injected
	} else if served >= len(pages) {
		err = fmt.Errorf("fake slack client: thread %s in conversation %s has no canned replies page at index %d (seeded %d page(s))", threadTS, channelID, served, len(pages))
	} else {
		page = pages[served]
	}

	call.Err = err
	f.RepliesCalls = append(f.RepliesCalls, call)
	return page, err
}

// GetUserInfo records the call and returns the canned profile for userID,
// the error injected for that user's current call index, or a loud error
// when no profile is seeded.
func (f *FakeSlackClient) GetUserInfo(ctx context.Context, userID string) (*slackapi.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	call := FakeUserCall{UserID: userID}

	calls := 0
	for _, c := range f.UserCalls {
		if c.UserID == userID {
			calls++
		}
	}

	var (
		user *slackapi.User
		err  error
	)
	if injected := errorAt(f.UserErrors[userID], calls); injected != nil {
		err = injected
	} else {
		user = f.Users[userID]
		if user == nil {
			err = fmt.Errorf("fake slack client: no canned user profile seeded for ID %s", userID)
		}
	}

	call.Err = err
	f.UserCalls = append(f.UserCalls, call)
	return user, err
}

// errorAt returns the error a per-call sequence injects at index i: errs[i]
// when present, the final entry when i is past the end of a non-empty
// sequence (so one entry is a persistent failure), and nil for an empty
// sequence or a nil entry. It is the shared injection rule for every fake
// in this package, including the emitters in fake_emitter.go.
func errorAt(errs []error, i int) error {
	if len(errs) == 0 {
		return nil
	}
	if i >= len(errs) {
		return errs[len(errs)-1]
	}
	return errs[i]
}

// The assertion below pins FakeSlackClient to the SlackClient interface in
// collector.go (contracts/collector.md): the fake the contract tests drive
// must satisfy the surface Options and Run are typed against, so any drift
// between the two fails to compile here.
var _ SlackClient = (*FakeSlackClient)(nil)
