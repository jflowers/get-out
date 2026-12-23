// Package collector implements the incremental, bounded-memory Slack
// collection engine for get-out v2 (feature
// 006-collector-incremental-streaming, issue #23). It replaces the v1
// one-shot export with a pass that is safe to run unattended on a
// 15-minute launchd interval: Run starts from the persisted
// checkpoint, does bounded work, and exits with a per-conversation
// summary.
//
// The collector sits between the browser session and the raw store.
// Slack credentials come from pkg/chrome CDP extraction (FR-001,
// FR-002) — WireSlackClient is that wiring, returning the client the
// collector runs on and the workspace identity it extracted for; Slack
// calls go through the narrow pkg/slackapi surface behind its shared
// rate limiter (FR-016); every emitted message is a
// pkg/rawrecord.MessageRecord that validates against the embedded
// raw-record schema at version 1 (FR-009, FR-010). The output
// boundary is transport-agnostic: records leave through an injected
// RecordEmitter that may append to the local raw/ tree or POST to a
// future ingest receiver (#24).
//
// # Collection semantics
//
// Scope is the access-control boundary. The collector reads
// conversations.json and collects only the conversation IDs listed
// there; it never calls conversations.list to discover more
// (FR-003). The boundary is enforced in depth, not only at Run's
// iteration of the scope: each walk checks scope membership before
// fetching, so a message from an unlisted conversation — however a
// future API surface surfaces it — is de-dropped rather than emitted
// (US-5).
//
// History streams page by page with cursor pagination: one page is
// emitted and released before the next is fetched, so peak memory is
// O(page), not O(conversation) (FR-004, FR-020). On incremental runs
// oldest is set from the stored last-seen ts and boundary messages at
// or before it are skipped; a first run with no state omits oldest
// entirely (FR-005). An empty page reporting has_more advances by its
// next_cursor rather than completing the walk, and out-of-order ts
// values emit in the order observed while the checkpoint candidate
// advances from the greatest ts seen across all history pages, never
// from page order (spec edge cases) and never from a thread reply, which
// can be newer than a channel message history has not served yet
// (collect-resumable-walks FR-007).
//
// Threads are fetched inline. A message with reply_count > 0,
// reply_users present, or thread_ts equal to its own ts triggers
// conversations.replies for the parent ts, and each thread's
// pagination is independently cursor-driven to exhaustion (FR-006,
// FR-008). Old threads are re-checked whenever latest_reply advances
// past the stored value, compared as Slack ts strings, so late
// replies to old parents are not missed (FR-007). A thread whose
// parent was deleted between history pagination and the inline fetch
// — thread_not_found or message_not_found from conversations.replies
// — is a no-op: skipped without error and without state change (spec
// edge case).
//
// Edits append new revisions — same ts, different content_sha256,
// newer collected_at — and deletes append deleted tombstones; the raw
// store is append-only and the collector never rewrites emitted
// history (FR-017, FR-018).
//
// User profiles refresh each run for the encountered IDs union the
// state-tracked set — fetched sequentially through the client's shared
// limiter at Tier 4 once the scope has drained — and a snapshot is
// emitted only when a user's updated timestamp advances (FR-015). A
// per-user fetch or emission failure is recorded and skipped: profile
// refresh never fails the run's message collection. Each emitted
// snapshot stages its user's advanced timestamp and is promoted through
// the same promote-after-success discipline the conversation checkpoints
// follow — emit-before-advance, so a failed snapshot leaves the user's
// checkpoint unchanged for the next run to re-attempt, and a run whose
// only change was a profile still saves while an empty one does not.
//
// A re-run with no new messages, edits, replies, or profile changes
// emits zero records and leaves the state file byte-equal (FR-019).
//
// # Rate limiting
//
// All Slack traffic flows through one shared limiter (FR-016,
// research.md Decision 5). WireSlackClient is the production
// construction path: it attaches to the browser session through
// pkg/chrome, extracts the xoxc token and d cookie (FR-001, FR-002),
// and builds the browser-mode *slackapi.Client whose request loop
// paces calls through a RateLimiter built from DefaultTierIntervals —
// Tier 3, 1200ms, for conversations.history and conversations.replies,
// and Tier 4, 600ms, for users.info. Every fetch the walks issue is
// one of the three SlackClient methods, and each routes through that
// loop: Wait reserves the endpoint's slot before the call,
// RecordSuccess decays a previously elevated interval after it,
// RecordRateLimit raises it to max(double, Retry-After) on a 429, and
// a 429 is retried up to 3 times before the error surfaces. The
// collector owns no limiter, retry loop, or sleep of its own —
// duplicating any of that here would drift from the canonical
// intervals.
//
// The pacing holds because the collector is strictly sequential. Run
// walks the scope one conversation at a time, a conversation walks its
// history pages one at a time, a page's threads are fetched inline one
// at a time before the next page is requested, and the user refresh
// walks its set one profile at a time once the scope has drained. No
// goroutine, errgroup, or other concurrency issues a Slack call, so no
// call can bypass the limiter — the concurrency half of FR-016 holds
// structurally, and the walks must stay single-goroutine to keep it
// that way.
//
// # Failure model
//
// Conversations fail independently: a fetch or emit error is recorded
// in that conversation's result and does not abort the rest of the
// scope. A conversation's checkpoint advances only after its history
// pages and inline thread fetches have been fully emitted (FR-013), and
// is saved before the next conversation starts, so a killed run keeps
// what it finished.
//
// A first walk can take hours, so it also saves a BackfillState after
// each fully emitted page. The next run collects anything newer than
// that range and then continues below it, instead of starting over.
// Incremental and --full walks are all-or-nothing: a failure discards
// their staged work and the next run repeats them.
//
// Authentication failures abort the whole run immediately. What the run
// had already saved stays saved — and credentials
// are extracted before the collector is constructed (FR-001) — by
// WireSlackClient, whose failure returns before New is ever called —
// so an extraction failure never starts a run at all. Exhausted
// rate-limit retries surface the endpoint and retry count (FR-016): the
// typed error's Op names the Slack method and wrapExhaustedRateLimit
// adds the retry budget the client burned — "conversations.history
// C123: exhausted 3 rate-limit retries: rate limited, retry after 2s" —
// with the *slackapi.RateLimitError cause still recoverable through
// errors.As.
//
// # Dependencies as interfaces
//
// Collaborators are narrow interfaces defined by this package so
// tests inject fakes without a live Slack session (FR-021):
// SlackClient (a strict method subset of *slackapi.Client, satisfied
// by structural typing; WireSlackClient constructs the production
// client from the browser session), RecordEmitter with the optional
// companion
// UserEmitter, StateStore (FileStateStore persists 0600 via an
// exclusive-create temp file plus rename, honoring the --config
// directory override), and Redactor from the redaction pipeline
// (#22). A nil Redactor emits unredacted records with
// redaction.redacted set to false (FR-011).
//
// # Checkpoint state
//
// State is a single JSON object at <configDir>/collector-state.json
// (default ~/.get-out/). Top-level keys are conversation IDs matching
// ^[CDGW][A-Z0-9]+$ plus the one reserved "users" key; each
// conversation records the greatest history ts collected and, per
// open thread, the greatest latest_reply observed (FR-012). Corrupt
// or unreadable state fails fast naming the path and is never
// deleted or silently repaired. Saves are atomic — 0600 temp file
// plus rename — and skipped entirely when nothing advanced, which is
// what keeps empty runs byte-equal (FR-014, FR-019). A conversation whose
// first walk is unfinished has an empty last_seen_ts and a "backfill"
// object holding the range already emitted.
//
// # File layout
//
// collector.go holds the orchestration surface: Options, New, Run,
// the dependency interfaces above, and WireSlackClient — the
// production chrome-to-client wiring. state.go holds the checkpoint
// types and their persistence: ConversationState, ThreadState,
// UserState, CollectorState, FileStateStore, and the MemoryStateStore
// test double. scope.go holds the conversations.json scope loader and
// the run-result aggregates: CollectionScope, ConversationResult, and
// RunSummary. errors.go holds collector error wrapping that delegates
// classification to the pkg/slackapi helpers. In-package test doubles
// (a fake SlackClient and fake emitters) keep the contract tests free
// of live Slack.
//
// The authoritative requirements live in
// specs/006-collector-incremental-streaming/ — spec.md (FR-001
// through FR-021), data-model.md, and contracts/collector.md.
package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// teamIDPattern is the safe-ID charset pkg/rawrecord enforces on team_id:
// one or more ASCII uppercase letters or digits and nothing else — no
// separators, no "..", no empty string — which is what makes RecordPath
// unable to derive a path that escapes the raw/ tree. It mirrors
// rawrecord's unexported idPattern deliberately, the same way state.go
// mirrors pkg/config's patterns: each package validates the same externally
// defined contract at its own boundary rather than reaching into another
// package's internals. New checks Options.TeamID against it so a malformed
// team ID fails at construction, before any RecordPath derivation
// (research.md, "Path and temp-file safety").
var teamIDPattern = regexp.MustCompile(`^[A-Z0-9]+$`)

// SlackClient is the Slack API surface pkg/collector requires. Its methods
// are a strict subset of *slackapi.Client's, so the real client satisfies
// the interface by structural typing without adaptation and tests
// substitute FakeSlackClient (FR-021).
//
// Error classification stays in pkg/slackapi: callers of these methods
// route returned errors through IsAuthError (fail fast — the run cannot
// continue), IsNotFoundError (channel, user, thread, and message
// not-found; thread_not_found is a no-op per the edge case), and
// IsRateLimitError (the shared limiter retries 429s; exhausted retries
// surface the endpoint and retry count, FR-016). Every other error —
// including *slackapi.APIError — is a per-conversation failure: it is
// recorded on that conversation's result and collection continues with
// the remaining scope (FR-013 edge case). This package never parses Slack
// error strings itself.
//
// The method set is itself the FR-003 enforcement. It is exactly the three
// fetch surfaces the walks need — conversations.history,
// conversations.replies, and users.info — and deliberately carries no
// discovery surface: *slackapi.Client does implement conversations.list
// (ListConversations), but the narrow interface makes it and every other
// unlisted method unreachable, so the collector can only ask for
// conversations conversations.json already named and no
// workspace-enumeration path exists to call. Growing this interface with a
// discovery method is a scope-boundary change that must clear FR-003, not
// an additive refactor; the method-set test in collector_test.go asserts
// the seam stays exactly this narrow.
type SlackClient interface {
	// GetConversationHistory returns one page of conversations.history for
	// channelID. opts.Oldest is empty on a first run — it MUST NOT be set
	// when no state exists for the conversation (FR-005) — and carries the
	// stored last-seen ts on incremental runs. The collector advances
	// pages via resp.ResponseMetadata.NextCursor while resp.HasMore is
	// true; a page may be empty yet carry a next cursor, which advances
	// the walk rather than completing it.
	GetConversationHistory(ctx context.Context, channelID string, opts *slackapi.HistoryOptions) (*slackapi.HistoryResponse, error)

	// GetConversationReplies returns one page of conversations.replies for
	// the thread rooted at threadTS in channelID. The collector follows
	// NextCursor until HasMore is false (FR-008). A return error carrying
	// the deleted-parent signal — thread_not_found or message_not_found,
	// the parent deleted between history pagination and this call — is a
	// no-op: the collector skips the thread and resumes history pagination
	// without failing the conversation (spec edge case). Every other error
	// follows the per-conversation failure contract above.
	GetConversationReplies(ctx context.Context, channelID, threadTS string, opts *slackapi.RepliesOptions) (*slackapi.RepliesResponse, error)

	// GetUserInfo returns the user profile for userID, including the
	// Updated field that drives change-gated profile emission (FR-015).
	GetUserInfo(ctx context.Context, userID string) (*slackapi.User, error)
}

// The compile-time assertion pins the seam's doc claim: the real browser
// client satisfies SlackClient by structural typing, so the collector is
// wired against the concrete *slackapi.Client in production while its
// conversations.list and every other method the interface does not name
// stay unreachable through it (FR-003). fake_client.go pins the test
// double the same way.
var _ SlackClient = (*slackapi.Client)(nil)

// SlackClientWire is the production Slack wiring WireSlackClient returns: the
// Chrome-backed *slackapi.Client, the non-secret workspace identity discovered
// from the signed-in tab, and a Close cleanup hook that releases the CDP
// WebSocket connection without closing the user's browser tabs.
//
// No Slack credentials ever cross into Go memory: the in-browser transport
// reads xoxc- inside Chrome and relies on Chrome's native DBSC cookie jar.
type SlackClientWire struct {
	// Client is the Chrome-backed *slackapi.Client. It satisfies SlackClient
	// by structural typing, and every fetch the collector issues flows through
	// its request loop behind the shared rate limiter (FR-016).
	Client *slackapi.Client

	// TeamID is the workspace or Enterprise Grid org identity discovered
	// passively from the signed-in tab's localConfig_v2.
	TeamID string

	// Close closes the underlying Chrome CDP WebSocket connection without
	// sending Target.closeTarget. Always non-nil on a successful wire; safe
	// to call multiple times.
	Close func()
}

// newChromeSlackClient builds the Chrome-backed Slack API client from the
// in-browser transport and discovered WorkspaceInfo, targeting the workspace's
// API base URL (e.g., https://redhat.enterprise.slack.com/api). Package-level
// variable so unit tests can exercise the client construction without a live
// Chrome process.
var newChromeSlackClient = func(transport http.RoundTripper, ws *chrome.WorkspaceInfo, opts ...slackapi.ClientOption) *slackapi.Client {
	baseOpts := []slackapi.ClientOption{slackapi.WithBaseURL(ws.APIBaseURL())}
	baseOpts = append(baseOpts, opts...)
	return slackapi.NewChromeClient(transport, baseOpts...)
}

// WireSlackClient connects to Chrome's CDP port, passively discovers an
// authenticated Slack tab, constructs a Chrome-backed *slackapi.Client routed
// through that tab's window.fetch, and validates the session with auth.test
// before returning.
//
// Chrome connection failures return a non-auth error (exit 1 in collect);
// missing/unsigned-in Slack tabs or failed auth.test return an error matching
// IsAuthError (exit 4 in collect).
func WireSlackClient(ctx context.Context, cfg *chrome.Config) (*SlackClientWire, error) {
	session, err := chrome.Connect(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("collector: connecting to the browser session: %w", err)
	}

	transport, ws, err := session.SlackTransport(ctx)
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("collector: attaching to the Slack browser tab: %w", err)
	}

	client := newChromeSlackClient(transport, ws)
	if _, err := client.ValidateAuth(ctx); err != nil {
		session.Close()
		return nil, fmt.Errorf("collector: validating Slack browser session: %w", err)
	}

	return &SlackClientWire{
		Client: client,
		TeamID: ws.TeamID,
		Close:  session.Close,
	}, nil
}

// RecordEmitter receives one validated MessageRecord. The record's
// content_sha256 is already computed over the pre-redaction raw object and
// redaction has been applied when configured (FR-009 through FR-011). The
// collector is transport-agnostic: an emitter may append to the local raw/
// tree per rawrecord.RecordPath or POST to a future ingest receiver (#24).
//
// Emit errors are per-conversation failures: the conversation's checkpoint
// does not advance and the error is recorded in ConversationResult.Err
// (FR-013 edge case).
type RecordEmitter interface {
	// Emit receives r, a non-nil *rawrecord.MessageRecord that validates
	// against the raw-record schema at version 1. ThreadTS is non-nil only
	// for thread replies, set to the parent ts (FR-006); edits arrive as
	// new revisions with the same ts and a new content_sha256 (FR-017);
	// deletes arrive as Deleted tombstones preserving ts and
	// conversation_id (FR-018). It returns an error when the record cannot
	// be accepted.
	Emit(ctx context.Context, r *rawrecord.MessageRecord) error
}

// UserEmitter receives user profile snapshots — the optional companion to
// RecordEmitter. A snapshot has a different shape than a MessageRecord —
// the data-model contract is the slackapi.User object itself — so it flows
// through its own seam rather than the record schema. The interface exists
// so the ingest receiver (#24) can choose a distinct user path, multiplex
// users through RecordEmitter with a sentinel conversation ID, or defer
// user ingest entirely, without forcing a collector rewrite. The
// collector's own wiring is the companion seam: the raw-record schema at
// version 1 is messages-only (FR-009's validation cannot honestly carry a
// profile — no ts, no text, no message content to hash), so the collector
// never fabricates message-shaped user records; a caller wanting one
// record-shaped transport adapts EmitUser onto its own receiver, which is
// exactly the wiring decision the seam keeps out of the collector.
//
// Emission is change-gated (FR-015): EmitUser is called only for a user
// whose fetched Updated timestamp is newer than the stored value, so a run
// with no profile changes emits nothing and the empty-run invariant holds
// (FR-019). EmitUser follows emit-before-advance ordering, mirroring
// RecordEmitter's checkpoint model: the user's stored Updated value
// advances only after successful emission, so a failed snapshot leaves
// the checkpoint unchanged and the next run re-attempts it.
type UserEmitter interface {
	// EmitUser receives u, a non-nil *slackapi.User whose Updated is newer
	// than any snapshot previously emitted for that user. It returns an
	// error when the snapshot cannot be accepted.
	EmitUser(ctx context.Context, u *slackapi.User) error
}

// StateStore is the read/write surface for the per-conversation checkpoint
// file, collector-state.json. The default implementation is FileStateStore
// (0600 atomic writes under the resolved config directory); tests
// substitute MemoryStateStore (FR-021).
type StateStore interface {
	// Load reads and validates the state file. A missing file returns an
	// empty CollectorState with no error (first-run case); a corrupt or
	// unreadable file returns an error naming the path and MUST NOT be
	// recovered by deleting the file.
	Load() (*CollectorState, error)

	// Save persists state atomically with 0600 permissions —
	// exclusive-create temp file plus rename. It is called only after
	// something advanced, so empty runs never touch the file and it stays
	// byte-equal (FR-014, FR-019, SC-002).
	Save(state *CollectorState) error
}

// Redactor applies the redaction policy to a Slack message and returns the
// redaction metadata, the possibly-stripped raw object, and the
// post-redaction text. It is the collector's single call site for the
// redaction pipeline (#22). A nil Redactor means redaction is unconfigured:
// records emit with redaction metadata marking them unredacted and the raw
// object passes through unchanged (FR-011).
type Redactor interface {
	// Redact transforms msg, returning the RedactionInfo describing what
	// was removed, the stripped raw JSON, and the replacement text (nil
	// when the text is untouched).
	Redact(msg slackapi.Message) (info rawrecord.RedactionInfo, strippedRaw json.RawMessage, text *string)
}

// unconfiguredClassifier is the redaction.classifier value the collector
// stamps on records collected with a nil Redactor (FR-011): redaction was
// not configured, so no model classified the message. The raw-record
// schema requires every record to carry a non-empty classifier and a
// date-time classified_at — an unredacted record expresses itself with
// redacted false, not by omitting the block — so the sentinel keeps the
// unredacted record schema-valid (FR-009) while identifying exactly why
// no classification ran. It deliberately avoids "none", which rawrecord
// reserves for the fail-safe redaction category (CategoryNone).
const unconfiguredClassifier = "unconfigured"

// subtypeMessageDeleted is the Slack subtype a deletion broadcast carries
// (FR-018). Observing it is the walk's tombstone signal: record
// construction switches to the rawrecord contract's tombstone shape —
// Deleted true, the record's subtype null while raw preserves the event
// exactly as observed — whose readers resolve tombstones from the flag
// alone and never interpret Slack subtypes (research.md Decision 7). The
// string is named once here so the walk's counting and the builder's
// construction key on one constant rather than two literals.
const subtypeMessageDeleted = "message_deleted"

// Collector orchestrates incremental streaming collection over the
// conversations Options.Scope authorizes. New constructs and validates it;
// Run is the single entry point that drives it — suitable for unattended
// launchd scheduling because it starts from the persisted checkpoint, does
// bounded work, and exits with a per-conversation summary.
//
// The zero value is not usable.
type Collector struct {
	// client is the Slack API surface every fetch goes through.
	client SlackClient

	// scope is the access-control boundary: only its IDs are ever
	// requested from Slack, and never via conversations.list discovery
	// (FR-003).
	scope CollectionScope

	// state is the checkpoint the run works from. Run loads it from store
	// when the run begins; a constructed Collector holds nil.
	state *CollectorState

	// emitter is where validated MessageRecord values are sent.
	emitter RecordEmitter

	// userEmitter is where user profile snapshots are sent — the
	// optional companion to emitter (FR-015). It is nil when no user
	// snapshot surface is wired: the refresh still fetches profiles and
	// counts them but emits nothing and stages no advancement, the same
	// way a nil Redactor means redaction is unconfigured (FR-011).
	userEmitter UserEmitter

	// configDir is the configuration root Options carried — the resolved
	// --config flag value, empty when no override was given. Run derives
	// the default FileStateStore's state-file path from it; an empty
	// value resolves to the config package default inside the store
	// constructor, so both the scope loader and the state store honor
	// the same override.
	configDir string

	// full, when true, ignores the stored last-seen ts (FR-012 --full).
	full bool

	// store persists collector-state.json (FR-012, FR-014): Run loads the
	// checkpoint from it and saves state after a run that advanced. The
	// FileStateStore default derives its path from Options.ConfigDir;
	// tests inject MemoryStateStore. A constructed Collector holds nil —
	// New performs no I/O.
	store StateStore

	// now is the clock Run draws its observation instant from — the
	// instant every record this run stamps CollectedAt and every
	// promoted checkpoint records LastSeenAt. The clock is injected
	// rather than read from the wall inside Run because SC-005's
	// revision contract — the edited message's next-run record carries
	// "a newer collected_at than the prior record for that ts" — is
	// only deterministically testable with a controlled clock:
	// collected_at is RFC 3339 at second granularity, so back-to-back
	// wall-clock runs inside one test land in the same second and are
	// indistinguishable. New wires time.Now without reading it (the
	// constructor stays pure); tests assign a fixed instant through the
	// field, the same unexported injection pattern store follows.
	now func() time.Time

	// redactor is nil when redaction is unconfigured (FR-011).
	redactor Redactor

	// teamID is the workspace identity from auth.test, validated against
	// the rawrecord safe-ID charset at construction because it becomes
	// RecordPath's team segment.
	teamID string
}

// Options configures a Collector. Client, Scope, Emitter, and TeamID are
// required: New rejects an empty Scope — it authorizes nothing to collect
// (FR-003) — a TeamID outside the rawrecord safe-ID charset — it could
// carry traversal bytes into RecordPath's team segment — and nil Client or
// Emitter values. Redactor and UserEmitter are the optional collaborators:
// a nil Redactor means redaction is unconfigured and records emit
// unredacted (FR-011), and a nil UserEmitter means no user snapshot
// surface is wired (FR-015).
type Options struct {
	// ConfigDir is the configuration root — the resolved --config flag
	// value or the config package default — that the state file path
	// (collector-state.json) derives from.
	ConfigDir string

	// Client is the Slack API surface the collector fetches through —
	// in production the *slackapi.Client WireSlackClient constructs,
	// and FakeSlackClient in tests. It MUST be non-nil.
	Client SlackClient

	// Scope is the authorized set of conversations to collect, built by
	// NewCollectionScope; the zero value is not a valid scope, and New
	// validates a hand-built scope against the same invariants the
	// constructor enforces.
	Scope CollectionScope

	// Emitter receives every emitted MessageRecord. It MUST be non-nil.
	Emitter RecordEmitter

	// UserEmitter receives user profile snapshots whose updated timestamp
	// advanced past the stored value (FR-015). It is optional: nil means
	// no user snapshot surface is wired — the collector still refreshes
	// profiles for the encountered ∪ state-tracked set but has nowhere
	// to send snapshots — mirroring how a nil Redactor means redaction
	// is unconfigured. Deferring is total: nothing emits, so nothing
	// stages and no user checkpoint advances, which means wiring an
	// emitter later emits the then-current snapshot of every observed
	// user rather than finding interim changes already marked seen. The
	// seam exists so a caller can defer user ingest, keep a distinct
	// user path, or multiplex onto a record-shaped transport behind an
	// EmitUser adapter (contracts/collector.md, UserEmitter) without a
	// collector rewrite.
	UserEmitter UserEmitter

	// Redactor applies the redaction pipeline when configured; nil emits
	// unredacted records (FR-011).
	Redactor Redactor

	// TeamID is the workspace identity from auth.test — or the same
	// identity WireSlackClient extracts from the browser session. It
	// MUST match the rawrecord safe-ID charset ^[A-Z0-9]+$.
	TeamID string

	// Full, when true, ignores the stored last-seen ts and re-streams
	// from oldest (FR-012/--full). The ingest dedup ensures no duplicates
	// on lap1; the collector still advances state after ack.
	Full bool
}

// New creates a Collector from opts. It validates the options a run cannot
// recover from and returns an error naming the offending option otherwise:
// an empty Scope (FR-003 — nothing is authorized for collection; the error
// carries the Foundational loader's fail-fast story, naming
// conversations.json as the scope source and LoadCollectionScope — whose
// missing/empty scope error is the one that holds the file's path — so an
// empty scope surfaces the same actionable failure whichever boundary
// catches it, the loader for a config-dir-driven run or the constructor
// for a hand-built scope), a Scope violating the invariants
// NewCollectionScope enforces (unsorted IDs would make
// RunSummary.Conversations nondeterministic, a duplicate ID would collect
// the same conversation twice, and a malformed ID flows into Slack
// requests and RecordPath's conversation path segment, so New re-applies
// the scope's validate to a hand-built Options.Scope and holds the
// hand-built path to the constructor's invariant set), a TeamID outside
// the rawrecord safe-ID charset (RecordPath's team segment must never
// carry traversal bytes), or a nil required collaborator (Client,
// Emitter). Scope is checked first — empty, then invariant violations —
// then TeamID, then the collaborators, so a given set of invalid options
// always fails identically.
//
// New is a pure constructor: it validates and wires but performs no I/O.
// State is loaded and persisted only by Run, so a constructed Collector
// holds no checkpoint.
func New(opts Options) (*Collector, error) {
	if len(opts.Scope.IDs) == 0 {
		return nil, errors.New("Options.Scope is empty: no conversations are authorized for collection (the scope is conversations.json's export:true entries; LoadCollectionScope fails fast naming that file's path when it is missing or has no exportable entries)")
	}
	if err := opts.Scope.validate(); err != nil {
		return nil, fmt.Errorf("Options.Scope is invalid: %w", err)
	}
	if !teamIDPattern.MatchString(opts.TeamID) {
		return nil, fmt.Errorf("Options.TeamID %q must match the rawrecord safe-ID charset ^[A-Z0-9]+$", opts.TeamID)
	}
	if opts.Client == nil {
		return nil, errors.New("Options.Client is nil: the collector requires a Slack client")
	}
	if opts.Emitter == nil {
		return nil, errors.New("Options.Emitter is nil: the collector requires a record emitter")
	}
	return &Collector{
		client:      opts.Client,
		scope:       opts.Scope,
		emitter:     opts.Emitter,
		userEmitter: opts.UserEmitter,
		redactor:    opts.Redactor,
		teamID:      opts.TeamID,
		configDir:   opts.ConfigDir,
		full:        opts.Full,
		now:         time.Now,
	}, nil
}

// historyPageLimit is the conversations.history page size the collector
// requests. The spec's bounded-memory budget — one history page and one
// thread page resident, nothing proportional to conversation size
// (FR-020, SC-001) — is stated in terms of 200-message pages, so the
// page size is part of the contract the memory benchmark asserts
// against, not a tunable: smaller pages cost extra round trips through
// the shared rate limiter, and larger ones raise the per-page memory
// floor without changing the O(page) bound.
const historyPageLimit = 200

// threadPageLimit is the conversations.replies page size the collector
// requests for every thread fetch. It mirrors historyPageLimit's
// contract role: the spec's bounded-memory budget is stated as one
// history page and one thread page resident, each at most 200 messages
// (FR-020, SC-001), so the page size is part of the contract the
// memory benchmark asserts against rather than a tunable.
const threadPageLimit = 200

// Run executes one incremental collection pass over every conversation
// Options.Scope authorizes, in the scope's sorted ID order, and returns
// the per-conversation summary (FR-004, FR-005). It is the single entry
// point suitable for unattended launchd scheduling: it starts from the
// persisted checkpoint, streams each conversation's history one page at
// a time, and exits with a RunSummary carrying one ConversationResult
// per in-scope conversation.
//
// Run resolves its checkpoint store on first use: an injected store
// (tests wire MemoryStateStore through the unexported store field) wins,
// and otherwise the default FileStateStore derives its path from
// Options.ConfigDir — New performs no I/O and deliberately leaves the
// store unwired. A checkpoint that cannot be loaded fails the whole run
// before any conversation is fetched and is never deleted or repaired on
// the way out (FR-012 fail-fast; classify with IsStateError).
//
// Conversations fail independently (FR-013): a fetch or emit error is
// recorded on that conversation's ConversationResult.Err as a
// *ConversationError and the remaining scope is still collected. The
// summary's Err aggregates those failures through errors.Join — nil for
// a fully successful or fully empty run.
//
// Authentication failures are the one global exception (spec auth edge
// case). Credentials are extracted before the collector is constructed —
// the caller wires the Slack client from pkg/chrome first, through
// WireSlackClient (FR-001, FR-002) — so an extraction failure never
// starts a run. Once the run
// has begun, an auth failure on any conversation — a 401 or any other
// condition classifying as IsAuthError through the *ConversationError
// wrap, first or subsequent, before or after successful conversations —
// aborts it immediately: no further conversation is fetched. Advancements
// the run had already saved stay, because their records were fetched
// while authenticated and acknowledged (collect-resumable-walks FR-005).
// The abort surfaces through Run's error return — the
// auth failure wrapped with run-level context, still classifiable with
// IsAuthError and carrying no credential material — alongside the
// partial summary; pre-run failures (state store resolution, checkpoint
// load, host resolution) keep their shape of a nil summary and a bare
// error.
//
// After the scope drains, Run refreshes user profiles (FR-015): one
// sequential users.info fetch per user in the encountered-this-run set —
// the authors the walks observed — union the state-tracked set,
// deduplicated, with a snapshot emitted through the optional UserEmitter
// only for a user whose updated timestamp advanced past the stored
// value. The refresh cannot fail the run's message collection: a
// per-user fetch or emission error is recorded as a *UserError, that
// user is skipped, and the refresh continues (spec users edge case —
// profile refresh MUST NOT abort message collection, which has already
// completed). An authentication failure during the refresh is the one
// exception and follows the global auth fail-fast above — the run aborts
// and the staged user advancements are dropped — and a cancelled
// context ends the refresh at the next user boundary without per-user
// errors. A successfully emitted snapshot stages its user's advanced
// updated timestamp, and Run promotes that staging into the run's
// in-memory state beside the conversation promotions — emit-before-
// advance (FR-015): a user's stored value moves only after the snapshot
// was accepted, so a failed fetch or emission leaves the checkpoint
// unchanged and the next run re-attempts it, and an aborted run promotes
// nothing. User advancement counts toward StateAdvanced, so a run whose
// only change was a profile still saves — and an empty one still does
// not (FR-019).
//
// The walk reads the checkpoint — oldest derives from each conversation's
// LastSeenTS — and reports the advancement candidate it reached on each
// ConversationResult (NewLastSeenTS, the greatest history ts), plus the
// thread advancements it staged (NewThreadLatest, each thread's greatest
// reply ts emitted). Run is the idempotence layer (FR-013, FR-019,
// research.md Decision 8): it promotes a completed conversation's
// candidate and thread staging into the run's in-memory state
// (promote-after-success — a conversation that failed mid-walk reports no
// candidate and has its thread staging discarded) and saves it before the
// next conversation starts. A first walk also saves its BackfillState
// after each page (collect-resumable-walks FR-001). The user staging is
// promoted and saved once the refresh completes. Nothing is saved unless
// something advanced, so an empty run never touches the file, which is
// what keeps it byte-equal (SC-002).
//
// A failed save does not stop the run: the next save writes the same
// in-memory state, and Run makes a last attempt before it returns. Only if
// that fails too does Run return the error, alongside the summary; the
// next run then re-emits at-least-once from the last saved boundaries.
//
// A cancelled context winds the run down the same failure-isolation way:
// each conversation the walk has not finished stops at its next page
// boundary with a *ConversationError wrapping the context error — no
// candidate, no promotion — while conversations that completed before the
// interruption still save (research.md Decision 8). Cancellation is not
// run-level: the scope drains with one result per conversation and Run
// returns a nil error with the interruptions aggregated in
// RunSummary.Err.
func (c *Collector) Run(ctx context.Context) (*RunSummary, error) {
	startedAt := time.Now()
	summary := &RunSummary{
		StartedAt:     startedAt,
		Conversations: make([]ConversationResult, 0, len(c.scope.IDs)),
	}

	store := c.store
	if store == nil {
		var err error
		store, err = NewFileStateStore(c.configDir)
		if err != nil {
			return nil, fmt.Errorf("collector: resolving the state store: %w", err)
		}
	}
	state, err := store.Load()
	if err != nil {
		return nil, fmt.Errorf("collector: loading checkpoint state: %w", err)
	}
	c.state = state

	// Every record identifies the machine that collected it
	// (collector_host), so the host is resolved once per run. Without it
	// no record can carry provenance, so the run has nothing to emit and
	// fails before touching any conversation.
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("collector: resolving the collector host: %w", err)
	}
	// observedAt is the run's single observation instant, drawn from the
	// injected clock (the now field) so the SC-005 revision contract's
	// newer-collected_at clause stays deterministically testable.
	observedAt := c.now().UTC()
	// collectedAt is the RFC 3339 instant every record this run carries —
	// buildMessageRecord stamps the same value — and the LastSeenAt the
	// promoted checkpoints record: one formatting decision, one string.
	collectedAt := observedAt.UTC().Format(time.RFC3339)

	// encountered is the run's set of observed user IDs (FR-015): the
	// walks record every message author they observe, and the user
	// refresh below fetches this set union the state-tracked set. It is
	// run-scoped — allocated here, never held on the Collector — so a
	// second Run starts from a clean set exactly like it reloads state.
	encountered := make(map[string]struct{})

	saver := &stateSaver{store: store, state: state}
	// saveBackfill makes one acknowledged page of a first walk durable
	// (collect-resumable-walks FR-001).
	saveBackfill := func(id string, backfill *BackfillState, threads map[string]string) {
		state.promoteBackfill(id, backfill, threads)
		summary.StateAdvanced = true
		saver.save()
	}

	var failed []error
	for _, id := range c.scope.IDs {
		result := c.collectConversation(ctx, id, state, observedAt, host, encountered, saveBackfill)
		// A failed walk's staged thread advancements die with it
		// (FR-013): the summary reports only what promotion can persist,
		// the same contract NewLastSeenTS follows — the walk never
		// reports a checkpoint candidate once it has failed, and its
		// thread staging is cleared here because a thread fetch can
		// complete before a later history page fails.
		if result.Err != nil {
			result.NewThreadLatest = nil
		}
		summary.Conversations = append(summary.Conversations, result)
		if result.Err != nil {
			failed = append(failed, result.Err)
		}
		// Promote-after-success (FR-013): a reported candidate or staged
		// thread advancement means that conversation's walk completed —
		// the walk reports its candidate only when it moved past the
		// stored checkpoint, and stages a thread only when a fetch
		// emitted past that thread's floor — so the staged mutations are
		// promoted into the run's in-memory state and saved before the next
		// conversation starts: a killed process never reaches the end of
		// Run (collect-resumable-walks FR-004). A conversation that
		// failed mid-walk promotes nothing: no candidate, and its thread
		// staging was cleared above (FR-013 edge case). A walk whose only
		// advancement was thread state — a late reply that arrived before
		// the stored checkpoint — promotes its threads while the
		// checkpoint itself stays untouched. The aggregate is the signal
		// the save-if-advanced rule and the CLI's empty-run reporting key
		// on (FR-019, SC-002).
		if result.Err == nil && (result.NewLastSeenTS != "" || len(result.NewThreadLatest) > 0) {
			state.promoteConversation(id, result.NewLastSeenTS, collectedAt, result.NewThreadLatest)
			summary.StateAdvanced = true
			saver.save()
		}
		// Global auth fail-fast (spec auth edge case): an auth failure is
		// not a per-conversation condition — the credentials every
		// remaining fetch depends on are dead, so isolating the failure
		// would only harvest more of it. Run aborts before fetching
		// anything further and surfaces the failure through its error
		// return. The wrap's text is static, so credential hygiene stays
		// the underlying error's alone, and IsAuthError sees through the
		// whole chain.
		if IsAuthError(result.Err) {
			return abortRun(summary, failed, result.Err, saver)
		}
	}

	// User profile refresh (FR-015), after the scope drains. Per-user
	// failures join failed without failing the run; an auth failure
	// aborts through the same global fail-fast the conversation loop
	// applies, and the staged user advancements are never promoted.
	userStaged, userSkipped, userAbort := c.refreshUsers(ctx, state, encountered, summary)
	if userAbort != nil {
		failed = append(failed, userAbort)
		return abortRun(summary, failed, userAbort, saver)
	}
	failed = append(failed, userSkipped...)

	// Promote-after-success, the user side (FR-015, T033): every staged
	// entry is one snapshot the refresh successfully emitted, so
	// promoting and saving them here is what makes a profile change
	// durable, and staging only after a successful emission is what keeps
	// it honest: a user whose fetch or emission failed is absent from the
	// staging and re-attempts next run from the unchanged checkpoint. A run
	// whose only advancement was a profile change — no new messages, no
	// thread replies — still saves and reports StateAdvanced, and the
	// advanced user checkpoint is what keeps the next run from
	// re-emitting the same snapshot (SC-007's next-run observation made
	// durable).
	if len(userStaged) > 0 {
		state.promoteUsers(userStaged)
		summary.StateAdvanced = true
		saver.save()
	}

	summary.FinishedAt = time.Now()
	summary.Err = errors.Join(failed...)
	return summary, saver.flush()
}

// stateSaver writes a run's in-memory state each time it advances. A failed
// save is remembered rather than returned, because every save writes the
// whole state and so a later one repairs it; flush reports a failure that
// nothing repaired.
type stateSaver struct {
	store StateStore
	state *CollectorState
	err   error
}

// save persists the current state and records the outcome.
func (s *stateSaver) save() {
	s.err = s.store.Save(s.state)
}

// flush retries a save that is still failed and returns its error, or nil
// when everything that advanced is durable. It does not write otherwise,
// so an empty run never touches the file (FR-019, SC-002).
func (s *stateSaver) flush() error {
	if s.err == nil {
		return nil
	}
	if s.save(); s.err != nil {
		return fmt.Errorf("collector: persisting checkpoint state: %w", s.err)
	}
	return nil
}

// abortRun finalizes an aborted run: it stamps FinishedAt, aggregates the
// failures recorded so far — the aborting cause among them, because the
// caller appends it to failed first — and builds Run's error return wrapping
// that cause with static text, joined with any save failure that is still
// outstanding. Run's two auth fail-fast sites share the shape: a
// conversation fetch (mid-loop) and a user-refresh fetch (after the scope
// drains). Advancements already saved stay: the archive acknowledged their
// records (collect-resumable-walks FR-005). The wrap's text is static, so
// credential hygiene stays the underlying error's alone, and IsAuthError
// sees through the whole chain.
func abortRun(summary *RunSummary, failed []error, cause error, saver *stateSaver) (*RunSummary, error) {
	summary.FinishedAt = time.Now()
	summary.Err = errors.Join(failed...)
	return summary, errors.Join(fmt.Errorf("collector: aborting the run on authentication failure: %w", cause), saver.flush())
}

// refreshUsers walks the user profile refresh set once the scope has
// drained (FR-015, T032): the union of the run's encountered user IDs and
// the state-tracked set, iterated in sorted order for deterministic
// summaries and state writes. For each user it fetches the profile
// through users.info — sequentially, so the real client's shared rate
// limiter paces the walk at its Tier 4 without the collector owning a
// second limiter (research.md Decision 2) — and emits a snapshot through
// the optional userEmitter when the fetched Updated timestamp advances
// past the stored value; a user absent from the state compares against
// zero, so a first observation of any positive Updated passes the gate.
//
// Per-user failures are isolated, never run-fatal (spec users edge
// case): a fetch or emission failure is wrapped as a *UserError,
// appended to skipped, and the refresh continues — message collection
// has already completed and MUST NOT be aborted by profile refresh. The
// one exception is an authentication failure inside a users.info fetch:
// it returns as abort so Run applies the global auth fail-fast and drops
// the staged user advancements.
//
// A cancelled context ends the refresh at the next user boundary: the
// loop breaks without recording a per-user error, because the walks
// already reported their interruptions through the conversation results
// and a cancelled refresh is one of those, not a user failure. The
// interruption keeps Run's shape — the scope has drained, completed
// conversations still save, the snapshots emitted before the
// interruption are staged and promote with them, and the users the
// refresh did not reach simply rejoin the next run's set (research.md
// Decision 8).
//
// The walk stages its advancements instead of advancing state (T033):
// state is read-only through the refresh — the gate compares fetched
// Updated values against the values the run loaded, so within one run a
// user emits at most one snapshot — and each successful emission stages
// the user's advanced timestamp in the returned UserState, which Run
// promotes beside the conversation staging once the refresh completes
// without an abort. Emit-before-advance holds per user: a failed fetch
// or emission stages nothing, leaves the stored value untouched, and
// the next run re-attempts the snapshot — user_not_found included,
// which research.md Decision 2 keeps as record-skip-retry rather than a
// drop from the tracked set. A user fetched with no UserEmitter wired
// emits nothing and stages nothing: deferring user ingest defers its
// checkpoint too, so wiring an emitter later emits the then-current
// snapshot of every observed user rather than finding interim changes
// already marked seen.
func (c *Collector) refreshUsers(ctx context.Context, state *CollectorState, encountered map[string]struct{}, summary *RunSummary) (staged UserState, skipped []error, abort error) {
	// staged is the user-side staging (T033): one entry per snapshot the
	// refresh successfully emits, promoted by Run after the walk
	// completes — the same stage-then-promote discipline the
	// conversation results carry their NewLastSeenTS and NewThreadLatest
	// through.
	staged = make(UserState)

	// The refresh set: every user the walks observed this run plus every
	// user the checkpoint already tracks — FR-015's union. A tracked user
	// who authored nothing this run still refreshes, because profiles
	// change without new messages (display names, photos) and the
	// updated-timestamp gate — not authorship — decides emission.
	refreshSet := make(map[string]struct{}, len(encountered)+len(state.Users))
	for id := range encountered {
		refreshSet[id] = struct{}{}
	}
	for id := range state.Users {
		refreshSet[id] = struct{}{}
	}

	for _, id := range sortedKeys(refreshSet) {
		// Interrupt discipline, mirroring the walks' page-boundary
		// checks: a cancelled context ends the refresh at the next user
		// boundary without a per-user error (research.md Decision 8).
		if err := ctx.Err(); err != nil {
			break
		}
		// UsersChecked counts fetches issued (its RunSummary contract):
		// counted before the call because a fetch whose call fails was
		// still issued, the same way ThreadsFetched counts an issued
		// thread walk.
		summary.UsersChecked++
		user, err := c.client.GetUserInfo(ctx, id)
		if err != nil {
			// Global auth fail-fast (spec auth edge case): an auth
			// failure is not a per-user condition — the credentials
			// every remaining fetch depends on are dead — so it aborts
			// the run rather than isolating to this user. The walk
			// returns the raw error; Run wraps it as the abort cause.
			if IsAuthError(err) {
				return staged, skipped, err
			}
			// Any other failure — user_not_found (the user left the
			// workspace since the checkpoint tracked them), an
			// exhausted rate limit, a transport error — is per-user:
			// recorded, skipped, and the refresh continues (FR-015
			// failure isolation). The stored updated value stays
			// untouched; the next run retries the user.
			skipped = append(skipped, &UserError{UserID: id, Op: OpUserInfo, Err: wrapExhaustedRateLimit(err)})
			continue
		}
		// The emission gate (FR-015): a snapshot is emitted only when
		// the fetched Updated advanced past the stored value — a user
		// absent from the state compares against zero, so a first
		// observation of any positive Updated passes. A non-advancing
		// profile counts as checked but emits nothing.
		if user.Updated <= state.Users[id] {
			continue
		}
		// A nil userEmitter means no user snapshot surface is wired
		// (FR-015's optional seam): the refresh still fetches and counts
		// profiles — the set walk and the gate above are the collector's
		// contract — but has nowhere to send snapshots.
		if c.userEmitter == nil {
			continue
		}
		if err := c.userEmitter.EmitUser(ctx, user); err != nil {
			// An emission failure is per-user and isolated like a fetch
			// failure: recorded, skipped, and the refresh continues.
			skipped = append(skipped, &UserError{UserID: id, Op: OpEmitUser, Err: err})
			continue
		}
		summary.UsersEmitted++
		// Emit-before-advance (FR-015, T033): the checkpoint moves only
		// after the snapshot was accepted, and it moves into staging —
		// state stays read-only until Run promotes. A user whose emission
		// failed above never reaches this assignment; the next run
		// re-attempts the snapshot.
		staged[id] = user.Updated
	}
	return staged, skipped, nil
}

// recordEncounteredUser adds one observed message author to the run's
// encountered set (FR-015). Recording happens at observation time —
// before any skip, filter, or emit decision in the walks — because
// observation, not emission, is what refreshes a profile: an unchanged
// re-observed message still proves its author's profile worth checking.
// The set admits only user IDs matching the checkpoint's user ID
// pattern ^U[A-Z0-9]+$: bot and app authors carry B-prefixed bot_ids
// (which the raw record stores as the author, distinguishable by
// prefix) that users.info cannot resolve, and a value that cannot match
// the pattern could never be tracked in state.Users anyway. Empty
// values are absent authors on the wire and are ignored.
func recordEncounteredUser(encountered map[string]struct{}, userID string) {
	if userID == "" || !userIDPattern.MatchString(userID) {
		return
	}
	encountered[userID] = struct{}{}
}

// conversationInScope reports whether conversationID is authorized by the
// collector's scope (FR-003): an entry in the IDs list Run iterates. The
// walks check it before fetching or emitting so the boundary holds at the
// walk, not only at Run's loop — a future API surface or a refactor that
// hands a walk a conversation conversations.json never listed gets its
// messages de-dropped rather than collected (US-5 acceptance scenario 2).
// Membership is decided by the same list Run iterates, deliberately not by
// ByID, so the two sources cannot disagree about what is authorized even
// for a hand-built scope; NewCollectionScope keeps them identical anyway
// (its tested invariant: ByID's keys are exactly the elements of IDs).
func (c *Collector) conversationInScope(conversationID string) bool {
	return slices.Contains(c.scope.IDs, conversationID)
}

// collectConversation streams one conversation's history pages through
// the emitter and returns the conversation's result. It is the
// conversations.history pagination walk (FR-004): pages are fetched one
// at a time with cursor pagination, and each page's records are emitted
// and the page released before the next page is requested, so peak
// memory is O(page), never O(conversation) (FR-020).
//
// The walk is scope-guarded (FR-003, US-5): a conversation the scope
// does not list returns an empty result — no fetch, no emission, no
// checkpoint read, no encountered authors — so the access-control
// boundary holds at the walk and not only at Run's iteration of the
// scope. See conversationInScope for why the de-drop is silent.
//
// oldest derives from the conversation's stored checkpoint (FR-005): the
// stored LastSeenTS on incremental runs, empty — omitted by the Slack
// client — on a first run with no state for the conversation.
//
// A message first observed with thread replies — FR-006's reply_count,
// reply_users, or self-referential thread_ts signals — fetches its
// thread inline through fetchAndEmitThread once the parent's own record
// is emitted: each thread's pagination runs independently to has_more
// exhaustion before history pagination resumes (FR-008), every reply
// emits with thread_ts set to the parent ts, and the checkpoint
// candidate advances across thread replies as well. A re-observed
// parent — an edit revision, or an old message a loose window re-serves
// — never re-fetches through that inline path; its thread re-fetches
// only through FR-007's latest_reply gate in collectParentThread, which
// compares the parent's observed latest_reply against the stored
// Threads entry and re-fetches only when it advanced (research.md
// Decision 4 — edits stay on the edit path: the revision emits from
// history, the thread's late replies from the gated re-fetch). Each
// fetch stages how far the thread got on the result, and Run promotes
// that staging beside the checkpoint.
//
// The two pagination edge cases are walk contract (spec edge cases): an
// empty page reporting has_more advances via its next_cursor instead of
// completing the walk, and out-of-order ts values within a page emit in
// the order observed — never re-sorted — while the checkpoint candidate
// derives from the greatest ts seen across every page, not from the last
// ts observed. Thread replies do not count: one can be newer than a
// channel message posted after the newest page was fetched, and the next
// run would skip that message (collect-resumable-walks FR-007). Reply
// progress is NewThreadLatest's alone. The candidate seeds from the stored
// LastSeenTS so it only moves forward, and it is reported as the result's
// NewLastSeenTS only when the walk completes with the candidate past the
// stored checkpoint.
//
// A first walk — no stored checkpoint — calls saveBackfill after each fully
// emitted page, and a later run resumes from that position through
// resumeBackfill (collect-resumable-walks FR-001, FR-002). A --full walk
// neither uses nor changes a saved position until it completes.
//
// Any failure — a fetch error, a record-construction error, or an emit
// error — fails only this conversation: it is recorded on the result as
// a *ConversationError with the conversations.history operation and the
// walk stops, while Run continues with the remaining scope (FR-013) —
// unless the failure classifies as authentication (IsAuthError), which
// Run treats as global and aborts the whole run (spec auth edge case;
// see Run's auth fail-fast). A cancelled context is the same
// per-conversation shape: the walk checks the context at every page
// boundary and stops without promoting, while conversations that
// completed before the interruption still persist through Run's save
// (research.md Decision 8). The walk derives its boundary and its
// advancement baseline from state and advances it only through
// saveBackfill.
//
// encountered accumulates the user IDs of the messages this walk
// observes — every author on every served history page and thread
// reply, recorded at observation time regardless of the message's
// emission outcome — for Run's user profile refresh (FR-015). See
// recordEncounteredUser for what the set admits.
func (c *Collector) collectConversation(ctx context.Context, id string, state *CollectorState, observedAt time.Time, host string, encountered map[string]struct{}, saveBackfill saveBackfillFunc) ConversationResult {
	result := ConversationResult{ConversationID: id}

	// Scope-as-boundary defense in depth (FR-003, US-5 acceptance
	// scenario 2): Run iterates only the scope's IDs, so this cannot fire
	// on any current call path — it exists so the boundary holds even if
	// a future API surface or refactor hands the walk a conversation
	// conversations.json never listed. An unlisted conversation is not a
	// failure; its messages are de-dropped before anything else happens:
	// no fetch, no emission, no checkpoint read, no encountered users, no
	// error — the same result shape as a conversation that yielded
	// nothing.
	if !c.conversationInScope(id) {
		return result
	}

	// FR-005: oldest is the stored last-seen ts on incremental runs and
	// empty on a first run — a conversation absent from the checkpoint
	// map has never had a successful emission.
	var stored ConversationState
	if checkpoint := state.Conversations[id]; checkpoint != nil {
		stored = *checkpoint
	}
	// New validated the scope, so this fails only for one changed since.
	since, err := c.scope.ByID[id].CollectSinceTS()
	if err != nil {
		result.Err = &ConversationError{ConversationID: id, Op: OpConversationHistory, Err: err}
		return result
	}
	walk := &conversationWalk{
		id:          id,
		since:       since,
		state:       state,
		observedAt:  observedAt,
		host:        host,
		encountered: encountered,
		result:      &result,
	}

	window := historyWindow{oldest: stored.LastSeenTS}
	switch {
	case c.full:
		window.oldest = ""
	case stored.Backfill != nil:
		result.NewLastSeenTS, result.Err = c.resumeBackfill(ctx, walk, *stored.Backfill, saveBackfill)
		return result
	case stored.LastSeenTS == "":
		window.onPage = func(extent historyExtent) {
			saveBackfill(id, &BackfillState{NewestTS: extent.newest, OldestTS: extent.oldest}, result.NewThreadLatest)
		}
		window.onDisorder = func(historyExtent) { saveBackfill(id, nil, nil) }
	}
	extent, err := c.walkHistory(ctx, walk, window)
	if err != nil {
		result.Err = err
		return result
	}

	// Checkpoint advancement: the candidate is seeded from the stored
	// last-seen ts so it can only move forward (data-model validation
	// rules) and is reported only when the walk completed and moved past
	// its floor — an empty or fully-skipped walk leaves NewLastSeenTS
	// empty, which is the no-advancement contract ConversationResult
	// documents (FR-013).
	if candidate := laterSlackTS(stored.LastSeenTS, extent.newest); candidate > window.oldest {
		result.NewLastSeenTS = candidate
	}
	return result
}

// saveBackfillFunc makes a first walk's position durable for conversation
// id, together with the threads its completed pages emitted. A nil backfill
// removes the saved position.
type saveBackfillFunc func(id string, backfill *BackfillState, threads map[string]string)

// resumeBackfill continues a first walk that an earlier run left unfinished
// and returns the completed checkpoint. It collects messages newer than the
// saved range first, so a long backfill does not delay new messages, and
// then the remainder below the range (collect-resumable-walks FR-002).
//
// The checkpoint counts only messages history served, like that of a walk
// that completes in one run (FR-003, FR-007).
func (c *Collector) resumeBackfill(ctx context.Context, walk *conversationWalk, saved BackfillState, saveBackfill saveBackfillFunc) (string, error) {
	// The range may grow only to the newest message of the pages that came
	// in order. A message on a later, newer page was posted mid-walk, and
	// others posted before it may not have been served; the next run asks
	// for them all again (FR-006). inOrder stays empty only when no page
	// was out of order: this window has no latest, so the first page has
	// nothing to be compared with.
	inOrder := ""
	extent, err := c.walkHistory(ctx, walk, historyWindow{
		oldest:     saved.NewestTS,
		onDisorder: func(before historyExtent) { inOrder = before.newest },
	})
	if err != nil {
		return "", err
	}
	if inOrder == "" {
		inOrder = extent.newest
	}
	if inOrder > saved.NewestTS {
		saved.NewestTS = inOrder
		saveBackfill(walk.id, &BackfillState{NewestTS: saved.NewestTS, OldestTS: saved.OldestTS}, walk.result.NewThreadLatest)
	}
	_, err = c.walkHistory(ctx, walk, historyWindow{
		latest: saved.OldestTS,
		onPage: func(extent historyExtent) {
			saveBackfill(walk.id, &BackfillState{NewestTS: saved.NewestTS, OldestTS: extent.oldest}, walk.result.NewThreadLatest)
		},
		onDisorder: func(historyExtent) { saveBackfill(walk.id, nil, nil) },
	})
	if err != nil {
		return "", err
	}
	return saved.NewestTS, nil
}

// conversationWalk carries what every history walk of one conversation
// shares within a run.
type conversationWalk struct {
	id string

	// since is the first ts the conversation's collectSince admits, or ""
	// for the whole history. Unlike historyWindow.oldest it has no
	// exceptions for edits or late replies (collect-since FR-003).
	since string

	state       *CollectorState
	observedAt  time.Time
	host        string
	encountered map[string]struct{}
	result      *ConversationResult
}

// historyWindow bounds one history walk and receives its progress.
type historyWindow struct {
	// oldest is the exclusive lower bound: messages at or before it are
	// already collected. Empty means the walk reaches the first message.
	oldest string

	// latest is the exclusive upper bound. Empty means now.
	latest string

	// onPage, when set, is called after each page that has messages and is
	// not the last, once its records and threads are fully emitted.
	onPage func(historyExtent)

	// onDisorder, when set, is called once, for the first page that holds a
	// message newer than an earlier page's oldest, before that page is
	// emitted. It receives the extent of the pages before it. The walk's
	// extent no longer describes a gap-free range after that, so onPage is
	// not called again. A window whose onPage saves a position needs an
	// onDisorder that removes it, or a stale position outlives the walk.
	onDisorder func(before historyExtent)
}

// historyExtent is how far a history walk has got.
type historyExtent struct {
	// newest and oldest bound the messages history served. oldest starts
	// at the window's latest.
	newest, oldest string
}

// extend widens the extent to cover messages.
func (e *historyExtent) extend(messages []slackapi.Message) {
	for _, msg := range messages {
		e.newest = laterSlackTS(e.newest, msg.TS)
		if e.oldest == "" || msg.TS < e.oldest {
			e.oldest = msg.TS
		}
	}
}

// overlaps reports whether any message is newer than the extent's oldest,
// which a newest-first walk never serves after its first page.
func (e *historyExtent) overlaps(messages []slackapi.Message) bool {
	return e.oldest != "" && slices.ContainsFunc(messages, func(msg slackapi.Message) bool {
		return msg.TS > e.oldest
	})
}

// admitted returns the messages at or after the walk's since date.
func (w *conversationWalk) admitted(messages []slackapi.Message) []slackapi.Message {
	if w.since == "" {
		return messages
	}
	var kept []slackapi.Message
	for _, msg := range messages {
		if msg.TS >= w.since {
			kept = append(kept, msg)
		}
	}
	return kept
}

// walkHistory pages through one window of a conversation's history, emitting
// every message and inline thread, and returns how far it got. Messages
// before the walk's since date are dropped as if Slack had not served them.
// The date is not sent as oldest, because the page order Slack uses for
// oldest without latest is undocumented and a first walk's saved range
// depends on newest first (collect-since design decision 2). See
// collectConversation for the walk's contract. Failures are returned as
// *ConversationError.
func (c *Collector) walkHistory(ctx context.Context, walk *conversationWalk, window historyWindow) (historyExtent, error) {
	extent := historyExtent{oldest: window.latest}
	cursor := ""
	for {
		// Interrupt safety (spec interrupt edge case, T023): a cancelled
		// ctx stops the walk at every page boundary — before the first
		// fetch, so conversations the run never reached stop without any
		// Slack call, and before each next page, so an in-flight
		// conversation stops without reporting a checkpoint candidate and
		// the next run resumes from what is already saved (FR-013). The
		// check makes interruption a collector property with one
		// deterministic home rather than a client translation: the real
		// client also surfaces a cancelled context through the fetch error
		// below, but the boundary check is what the ctx-agnostic fakes —
		// and therefore the contract tests — can observe.
		if err := ctx.Err(); err != nil {
			return extent, &ConversationError{
				ConversationID: walk.id,
				Op:             OpConversationHistory,
				Err:            fmt.Errorf("run interrupted: %w", err),
			}
		}
		resp, err := c.client.GetConversationHistory(ctx, walk.id, &slackapi.HistoryOptions{
			Limit:  historyPageLimit,
			Cursor: cursor,
			Oldest: window.oldest,
			Latest: window.latest,
		})
		if err != nil {
			// FR-016: an exhausted 429 fails this conversation under
			// FR-013 isolation; the Op names the endpoint and
			// wrapExhaustedRateLimit adds the retry count, so the
			// surfaced failure identifies both.
			return extent, &ConversationError{
				ConversationID: walk.id,
				Op:             OpConversationHistory,
				Err:            wrapExhaustedRateLimit(err),
			}
		}
		walk.result.PagesStreamed++

		messages := walk.admitted(resp.Messages)
		// Without oldest, pages come newest first, so once a whole page is
		// before the date the rest is too (collect-since FR-004). A walk
		// with oldest reads its short window to the end.
		if window.oldest == "" && len(resp.Messages) > 0 && len(messages) == 0 {
			break
		}

		if extent.overlaps(messages) {
			if window.onDisorder != nil {
				window.onDisorder(extent)
			}
			window.onPage, window.onDisorder = nil, nil
		}

		for _, msg := range messages {
			// FR-015: the author joins the run's encountered set before
			// any skip or emit decision — observation, not emission, is
			// what refreshes a profile, so a skipped boundary message's
			// author still counts.
			recordEncounteredUser(walk.encountered, msg.User)
			// Boundary rule (FR-005): skip messages at or before the
			// stored last-seen ts. Slack ts strings are fixed-width
			// seconds.microseconds, so lexicographic order is
			// chronological order — the same comparison FR-007 specifies
			// for latest_reply. The guard does not apply on a first run
			// (oldest empty): nothing has been seen, so nothing is old.
			//
			// FR-017 edit exception: a re-observed message carrying Slack
			// edit metadata is a message edited since it was last
			// collected — an edit keeps the original ts, so the
			// re-observation can only arrive at or before the checkpoint
			// — and the walk emits it as a new revision rather than
			// skipping it. The collector does not deduplicate edits away
			// (research.md Decision 7): the revision's content_sha256
			// covers the re-observed message, so downstream dedup appends
			// changed content and no-ops an unchanged re-observation. A
			// re-observed message without edit metadata is unchanged
			// history and stays skipped, which is what keeps an empty
			// re-run at zero emissions (FR-019).
			reobserved := window.oldest != "" && msg.TS <= window.oldest
			if reobserved && msg.Edited == nil {
				// Late-reply re-check (FR-007): the skipped parent's own
				// record is already archived, but the thread it parents
				// may have advanced since the last run — a re-served
				// parent is the only place that advancement is visible,
				// which is why the re-check runs before the skip rather
				// than after it. collectParentThread compares the
				// parent's observed latest_reply against the stored
				// Threads entry and re-fetches only when it advanced, so
				// an unchanged thread stays unfetched (acceptance
				// scenario 3) and a late reply to a 30-day-old parent is
				// not missed (SC-003).
				if hasThreadReplies(msg) {
					if err := c.collectParentThread(ctx, walk.id, msg, walk.state, walk.observedAt, walk.host, walk.result, true, walk.encountered); err != nil {
						return extent, err
					}
				}
				continue
			}
			record, err := c.buildMessageRecord(walk.id, msg, walk.observedAt, walk.host)
			if err != nil {
				return extent, &ConversationError{
					ConversationID: walk.id,
					Op:             OpConversationHistory,
					Err:            fmt.Errorf("building the record for message %s: %w", msg.TS, err),
				}
			}
			if err := c.emitter.Emit(ctx, record); err != nil {
				return extent, &ConversationError{
					ConversationID: walk.id,
					Op:             OpConversationHistory,
					Err:            fmt.Errorf("emitting message %s: %w", msg.TS, err),
				}
			}
			walk.result.MessagesEmitted++
			// Edit revisions and deletion tombstones are MessageRecord
			// emissions too — MessagesEmitted counts every record — and
			// each also carries its own run-summary counter (FR-017,
			// FR-018). A new message carrying edit metadata counts only
			// as a message: it is a first observation, not a revision of
			// a collected record.
			switch {
			case isDeletion(msg):
				walk.result.DeletesEmitted++
			case reobserved:
				walk.result.EditsEmitted++
			}
			// Thread fetch (FR-006/FR-007) once the parent's own record
			// is emitted. A first-observed parent fetches its thread
			// inline — every reply of a first-observed thread is new,
			// because replies carry later ts values than their parent,
			// which is itself past the stored checkpoint — so the fetch
			// emits each reply unfiltered, per FR-006's letter. A
			// re-observed parent reaching this point is an edit revision:
			// the revision above is its own record, and its thread
			// re-fetches only through FR-007's latest_reply gate —
			// fetching here unconditionally would re-emit every reply of
			// any edited parent (research.md Decision 4: edits stay on
			// the edit path, not the thread path).
			if hasThreadReplies(msg) {
				if err := c.collectParentThread(ctx, walk.id, msg, walk.state, walk.observedAt, walk.host, walk.result, reobserved, walk.encountered); err != nil {
					return extent, err
				}
			}
		}

		// Out-of-order edge case: the checkpoint candidate advances from
		// the greatest ts seen, never the last one observed. It counts the
		// page only once all of it was emitted. A revision cannot move the
		// checkpoint: its ts is at or before the stored one.
		extent.extend(messages)

		// Cursor advancement (FR-004): continue while Slack reports more
		// and supplies a cursor. A page may be empty yet carry a next
		// cursor — that advances the walk rather than completing it — and
		// a page reporting has_more without a cursor ends the walk rather
		// than re-fetching the same page forever. resp goes out of scope
		// here, so the page is released before the next fetch and only
		// the cursor carries forward (FR-020).
		next := resp.ResponseMetadata.NextCursor
		if !resp.HasMore || next == "" {
			break
		}
		if window.onPage != nil && len(messages) > 0 {
			window.onPage(extent)
		}
		cursor = next
	}

	return extent, nil
}

// fetchAndEmitThread walks one thread's replies (FR-006, FR-007): it
// fetches the thread rooted at parentTS in conversationID through
// conversations.replies, emits every reply past sinceTS as a validated
// MessageRecord with thread_ts set to the parent ts, and stages the
// greatest reply ts emitted on result. That value never moves the
// conversation's own checkpoint (collect-resumable-walks FR-007).
//
// Like the history walk, this one is scope-guarded (FR-003, US-5): a
// conversation the scope does not list returns nil with no fetch
// and no ThreadsFetched count, so a future caller cannot widen what
// conversations.json authorizes.
//
// sinceTS is the fetch floor. FR-006's first-observation inline fetch
// passes "": every reply of a first-observed thread is new, so the fetch
// emits each reply unfiltered. FR-007's late-reply re-check passes the
// thread's stored latest_reply: replies at or before the stored value
// were emitted by a previous run and stay skipped, so the re-check emits
// only the new replies (research.md Decision 4) — the filter that keeps
// a re-checked thread from re-emitting its old replies and keeps edit
// revisions on the edit path rather than re-serving them through the
// thread.
//
// The thread's pagination is independently cursor-driven to exhaustion
// (FR-008): the loop follows next_cursor while has_more is true, with
// the same empty-page and missing-cursor rules as the history walk, and
// only then returns control to history pagination. Pages are fetched,
// emitted, and released one at a time, so the bounded-memory budget —
// one history page and one thread page resident (FR-020, SC-001) —
// holds for threads too.
//
// conversations.replies returns the parent as the thread's first
// message (specs/001 contracts/slack-api); the parent's record was
// already emitted from history, so the walk skips the echo rather than
// duplicating it.
//
// encountered receives the user ID of every reply this fetch observes —
// the reply-side half of the run's encountered set (FR-015), recorded
// at observation time the same way the history walk records its
// authors.
//
// Reply records set thread_ts to parentTS after buildMessageRecord
// returns, so raw and content_sha256 keep the wire form while the
// record's field carries the FR-006 contract. The assignment is
// schema-safe without re-validation because the precondition guard
// below enforces on parentTS the same ^[0-9]+\.[0-9]+$ pattern the
// raw-record schema imposes on thread_ts.
//
// On success the walk stages the thread's advancement on result
// (NewThreadLatest) whenever it emitted a reply beyond sinceTS, so
// Run's promote-after-success advances the stored Threads entry beside
// the checkpoint. The staged value is the greatest reply ts actually
// emitted — never the latest_reply observed on the wire — so a
// malformed observed value cannot reach the state file (data-model
// validation rules: garbage is never persisted), and a fetch that
// emitted nothing new stages nothing, which keeps the unchanged-thread
// re-run free of state writes.
//
// A deleted parent is a no-op (spec thread edge case): the parent existed
// when history served it — reply_count or reply_users was right there on
// the page — but is gone by the time the thread is fetched, and Slack
// answers with thread_not_found or message_not_found. The walk treats
// that response as though the thread had nothing to yield: no error, no
// emission, no staging, and history pagination resumes. The return also
// discards any partial advancement from earlier pages of the same fetch,
// matching the promote-after-success discipline — a thread whose fetch
// did not run to exhaustion promotes nothing, and the next run
// re-fetches it at-least-once from the prior floor.
//
// Any failure other than the deleted-parent no-op — a fetch,
// record-construction, or emit error — fails only this conversation,
// exactly like a history failure: the error
// returns as a *ConversationError carrying the conversations.replies
// operation, the walk stops without promoting, and the next run
// re-fetches the thread at-least-once (FR-013). result accumulates
// the walk's counters: ThreadsFetched once per thread and
// MessagesEmitted per reply emitted.
func (c *Collector) fetchAndEmitThread(ctx context.Context, conversationID, parentTS string, observedAt time.Time, host string, result *ConversationResult, sinceTS string, encountered map[string]struct{}) error {
	// Scope-as-boundary defense in depth (FR-003, US-5 acceptance
	// scenario 2), mirroring collectConversation's guard: the history
	// walk is the only current caller and is itself guarded, but the
	// thread walk holds the boundary independently — a future API
	// surface that calls it with an unlisted conversation gets a silent
	// no-op (no fetch, no counter, no error), the same de-drop the
	// history walk applies. The scope check precedes the parentTS guard
	// deliberately: an unlisted conversation's contents — malformed ts
	// included — are none of the collector's business.
	if !c.conversationInScope(conversationID) {
		return nil
	}

	// The walk calls this only after the parent's own record passed
	// RecordPath and Validate — which enforce the same pattern on ts —
	// but the helper holds the invariant at its own boundary so any
	// future caller (FR-007's late-reply re-check passes parents it
	// did not emit) gets the same guarantee.
	if !isValidSlackTS(parentTS) {
		return &ConversationError{
			ConversationID: conversationID,
			Op:             OpConversationReplies,
			Err:            fmt.Errorf("thread parent ts %q must match ^[0-9]+\\.[0-9]+$", parentTS),
		}
	}
	// ThreadsFetched counts fetches issued (its ConversationResult
	// contract): one per thread walk, not per page — a thread
	// paginated across three pages is one fetch, the way
	// PagesStreamed counts history pages rather than conversations.
	// Counted before the first call because a fetch whose first call
	// fails was still issued.
	result.ThreadsFetched++

	greatest := ""
	cursor := ""
	for {
		// Interrupt safety, mirroring the history walk's page-boundary
		// check (spec interrupt edge case): a cancelled context stops
		// the thread at its next page boundary — including before its
		// first fetch — with the same per-conversation shape. The
		// ctx-agnostic fakes observe the stop here rather than
		// through the client.
		if err := ctx.Err(); err != nil {
			return &ConversationError{
				ConversationID: conversationID,
				Op:             OpConversationReplies,
				Err:            fmt.Errorf("run interrupted: %w", err),
			}
		}
		resp, err := c.client.GetConversationReplies(ctx, conversationID, parentTS, &slackapi.RepliesOptions{
			Limit:  threadPageLimit,
			Cursor: cursor,
		})
		if err != nil {
			// Deleted-parent no-op (spec thread edge case):
			// thread_not_found or message_not_found means the parent was
			// deleted between history pagination and this fetch. No error,
			// no emission, no staging — history pagination resumes as
			// though the thread had nothing to yield. The empty return
			// also discards partial advancement from earlier pages of this
			// fetch (FR-013 promote-after-success: the next run re-fetches
			// at-least-once).
			if isDeletedParentResponse(err) {
				return nil
			}
			return &ConversationError{
				ConversationID: conversationID,
				Op:             OpConversationReplies,
				Err:            fmt.Errorf("fetching thread %s: %w", parentTS, wrapExhaustedRateLimit(err)),
			}
		}
		for _, msg := range resp.Messages {
			// FR-015: reply authors join the encountered set — recorded
			// before the echo and floor skips below, so the parent's
			// author (already recorded by the history walk) and the
			// authors of replies a previous run already emitted still
			// count as observed.
			recordEncounteredUser(encountered, msg.User)
			// The parent echo: conversations.replies leads with the
			// parent itself, whose record the history walk already
			// emitted. Skipping it avoids a duplicate emission — and
			// a record that would mark the parent as its own reply.
			if msg.TS == parentTS {
				continue
			}
			// FR-007's floor: a re-check passes the stored latest_reply
			// as sinceTS, and replies at or before it were emitted by a
			// previous run — they stay skipped so the re-check emits only
			// the new replies. The floor is "" for a first-observation
			// fetch (FR-006), where nothing is old.
			if msg.TS <= sinceTS {
				continue
			}
			record, err := c.buildMessageRecord(conversationID, msg, observedAt, host)
			if err != nil {
				return &ConversationError{
					ConversationID: conversationID,
					Op:             OpConversationReplies,
					Err:            fmt.Errorf("building the record for reply %s of thread %s: %w", msg.TS, parentTS, err),
				}
			}
			// FR-006: each reply's record carries thread_ts set to
			// the parent ts. The assignment runs after
			// buildMessageRecord so raw and content_sha256 keep the
			// wire form; schema safety follows from the parentTS
			// guard above (the schema's thread_ts pattern is the one
			// the guard enforced).
			record.ThreadTS = &parentTS
			if err := c.emitter.Emit(ctx, record); err != nil {
				return &ConversationError{
					ConversationID: conversationID,
					Op:             OpConversationReplies,
					Err:            fmt.Errorf("emitting reply %s of thread %s: %w", msg.TS, parentTS, err),
				}
			}
			result.MessagesEmitted++
			greatest = laterSlackTS(greatest, msg.TS)
		}
		// Cursor exhaustion (FR-008): continue while Slack reports
		// more and supplies a cursor — an empty page carrying a next
		// cursor advances the walk, and has_more without a cursor ends
		// it rather than re-fetching the same page forever. resp goes
		// out of scope here, so the page is released before the next
		// fetch (FR-020).
		next := resp.ResponseMetadata.NextCursor
		if !resp.HasMore || next == "" {
			break
		}
		cursor = next
	}
	// Staging (FR-007): greatest > sinceTS means the fetch emitted at
	// least one reply beyond the floor — for a first observation, any
	// reply at all; for a re-check, replies the stored value had not yet
	// covered. The max-merge keeps a parent served twice in one walk
	// from staging a lower value over a higher one.
	if greatest > sinceTS {
		if result.NewThreadLatest == nil {
			result.NewThreadLatest = make(map[string]string)
		}
		if existing, ok := result.NewThreadLatest[parentTS]; !ok || greatest > existing {
			result.NewThreadLatest[parentTS] = greatest
		}
	}
	return nil
}

// collectParentThread fetches the thread one parent message carries, along
// the path its observation allows. A first-observed parent (reobserved
// false) fetches inline per FR-006: every reply of a first-observed thread
// is new — replies carry later ts values than their parent, which is itself
// past the stored checkpoint — so the fetch emits each reply unfiltered.
// A re-observed parent goes through FR-007's late-reply gate instead: the
// parent's own record is already archived (as itself on an earlier run, or
// as the edit revision the walk just emitted), so the only thing that can
// be new is replies, and latest_reply is the signal Slack maintains for
// exactly that. The gate compares the parent's observed latest_reply
// against the thread's stored Threads entry through latestReplyAdvanced —
// re-fetching only when the observed value advanced or is malformed, never
// when it has not (FR-007's MUST NOT) — and passes the stored value as the
// fetch floor so the re-fetch emits only replies with ts beyond it.
//
// Any fetch failure returns as a *ConversationError through
// fetchAndEmitThread and fails the conversation exactly like a history
// failure.
func (c *Collector) collectParentThread(ctx context.Context, conversationID string, msg slackapi.Message, state *CollectorState, observedAt time.Time, host string, result *ConversationResult, reobserved bool, encountered map[string]struct{}) error {
	if !reobserved {
		return c.fetchAndEmitThread(ctx, conversationID, msg.TS, observedAt, host, result, "", encountered)
	}
	// The stored latest_reply for this thread — "" when the state has no
	// entry yet, in which case any well-formed observed latest_reply
	// compares as newer and the gate fires.
	stored := ""
	if checkpoint := state.Conversations[conversationID]; checkpoint != nil {
		stored = checkpoint.Threads[msg.TS]
	}
	if !latestReplyAdvanced(msg.LatestReply, stored) {
		return nil
	}
	return c.fetchAndEmitThread(ctx, conversationID, msg.TS, observedAt, host, result, stored, encountered)
}

// latestReplyAdvanced reports whether the latest_reply observed on a
// history parent is newer than the stored latest-seen reply for its
// thread (FR-007). Slack ts strings are fixed-width seconds.microseconds,
// so lexicographic order is chronological order (research.md Decision 4) —
// the same property laterSlackTS and the boundary rule rely on. An
// observed value that does not match ^[0-9]+\.[0-9]+$ — including an
// absent one — cannot be proven unchanged, so the spec's malformed-wire
// edge case treats it as newer than stored and re-checks the thread
// rather than crashing; the malformed value itself is never persisted,
// because staging records only reply ts values the record gates
// validated (data-model validation rules).
func latestReplyAdvanced(observed, stored string) bool {
	if !isValidSlackTS(observed) {
		return true
	}
	return observed > stored
}

// laterSlackTS returns the later of two Slack ts strings. Slack pads ts
// values to a fixed width — seconds.microseconds — so lexicographic order
// is chronological order (research.md Decision 4); the walk's boundary
// rule and FR-007's latest_reply comparison rely on the same property.
// The history walk advances its checkpoint candidate through this
// helper after every fully emitted page, so the candidate is the
// greatest ts seen rather than the last ts observed (spec out-of-order
// edge case) and never moves backward (data-model validation rules);
// fetchAndEmitThread advances a thread's own staged value the same way
// after every reply it emits (FR-006).
func laterSlackTS(a, b string) string {
	if b > a {
		return b
	}
	return a
}

// The ResourceType values pkg/slackapi's classifyError assigns to the
// thread_not_found and message_not_found Slack codes — the two codes that
// mean a thread's parent is gone. pkg/slackapi does not export them, so
// this package mirrors the literals the same way teamIDPattern mirrors
// rawrecord's idPattern and state.go mirrors pkg/config's patterns: each
// package restates the externally defined contract it depends on at its
// own boundary rather than reaching into another package's internals.
const (
	notFoundResourceThread  = "thread"
	notFoundResourceMessage = "message"
)

// isDeletedParentResponse reports whether err carries the deleted-parent
// signal the spec's thread edge case names: conversations.replies
// surfacing — as thread_not_found or message_not_found — that the thread's
// parent no longer exists, because it was deleted between history
// pagination and the inline fetch. fetchAndEmitThread treats such a
// response as a no-op and resumes history pagination without error.
//
// The classification is deliberately narrower than IsNotFoundError: that
// classifier also covers channel_not_found and user_not_found, which from
// a replies call are conversation-level conditions — a channel that
// vanished mid-walk must surface as this conversation's failure under
// FR-013, not be silently skipped the way a deleted thread parent is.
// Only the two parent-gone codes are the no-op. Like this package's
// exported classifiers, the check walks the full error chain; the
// per-link predicate below inspects only the immediate error, the same
// immediate-type contract the slackapi classifiers it complements follow.
func isDeletedParentResponse(err error) bool {
	return anyChainLink(err, isDeletedParentSignal)
}

// isDeletedParentSignal classifies one error-chain link for
// isDeletedParentResponse. pkg/slackapi's classifyError builds a
// *slackapi.NotFoundError with ResourceType thread or message from the two
// parent-gone Slack codes — what the real client returns — while a fake
// or an unwrapped transport may surface the *slackapi.APIError carrying
// the code directly, so both shapes classify. It inspects only the
// immediate error and never unwraps: anyChainLink owns the walk.
func isDeletedParentSignal(err error) bool {
	notFound, ok := err.(*slackapi.NotFoundError)
	if ok {
		return notFound.ResourceType == notFoundResourceThread ||
			notFound.ResourceType == notFoundResourceMessage
	}
	apiErr, ok := err.(*slackapi.APIError)
	if !ok {
		return false
	}
	return apiErr.Code == slackapi.ErrCodeThreadNotFound ||
		apiErr.Code == slackapi.ErrCodeMessageNotFound
}

// rateLimitRetries is the number of times the real client's request loop
// retries a 429 before surfacing the error: pkg/slackapi's unexported
// maxRetries. The collector owns no retry loop of its own (the package
// doc's rate-limiting section), but FR-016 requires an exhausted 429 to
// identify the retry count, so this package mirrors the budget the same
// way notFoundResourceThread mirrors classifyError's literals —
// restating an externally defined contract at its own boundary rather
// than reaching into another package's internals. If pkg/slackapi's
// budget ever changes, this mirror must change with it.
const rateLimitRetries = 3

// wrapExhaustedRateLimit enriches an exhausted rate-limit error with the
// retry count the client burned (FR-016). The typed errors the walks
// build already name the endpoint — ConversationError's and UserError's
// Op is the Slack method — but the *slackapi.RateLimitError the client
// surfaces once its retries run out carries only RetryAfter, so the
// count is the half of the identification the collector must add. Any
// other error passes through untouched. The %w wrap keeps the
// RateLimitError recoverable through errors.As (IsRateLimitError's
// contract) and the chain walk toward Run's auth fail-fast intact, and
// the added text is static — count only, never credential material
// (research.md Credential Hygiene NFR).
func wrapExhaustedRateLimit(err error) error {
	if !IsRateLimitError(err) {
		return err
	}
	return fmt.Errorf("exhausted %d rate-limit retries: %w", rateLimitRetries, err)
}

// buildMessageRecord maps one observed Slack message onto its complete
// rawrecord.MessageRecord form per the #21 record contract: identity from
// the collector (team, conversation), the message's own observed fields,
// the run's collection provenance (observedAt, host), content_sha256 over
// the pre-redaction raw object (FR-010), the redaction block through the
// Redactor seam (FR-011), and the rawrecord validation gate (FR-009). The
// record's raw is the message marshaled to JSON — the pre-redaction
// object the content-hash step digests.
//
// The mapping is faithful to what Slack returned: absent optional values
// (no subtype, no text, no thread parent) map to the record contract's
// null encoding rather than zero values, nil slices normalize to [] at
// marshal time, and the user field resolves the message author's
// identity — see messageAuthor. A message_deleted observation builds a
// tombstone — Deleted true, the record's subtype null while raw keeps
// the event — per the rawrecord contract (FR-018). After assembly the
// record passes the two rawrecord gates before it is returned: RecordPath
// derives the on-disk identity (FR-010) and Validate enforces the
// embedded schema at version 1 (FR-009). Both fail the message — and
// through the walk, its conversation (FR-013) — rather than letting a
// malformed record reach the emitter.
func (c *Collector) buildMessageRecord(conversationID string, msg slackapi.Message, observedAt time.Time, host string) (*rawrecord.MessageRecord, error) {
	raw, err := json.Marshal(msg)
	if err != nil {
		// A plain value struct cannot fail to marshal; the branch keeps
		// the boundary honest if the slackapi shape ever grows a field
		// encoding/json refuses.
		return nil, fmt.Errorf("marshaling message %s: %w", msg.TS, err)
	}
	// FR-010: the content hash digests the pre-redaction canonical JSON —
	// what Slack returned, not what redaction leaves behind — so records
	// of the same message under different redaction policies share an
	// identity and the (conversation_id, ts, content_sha256) dedup key
	// stays stable.
	contentSHA, err := rawrecord.ContentHash(raw)
	if err != nil {
		return nil, fmt.Errorf("hashing message %s: %w", msg.TS, err)
	}
	user, err := messageAuthor(msg)
	if err != nil {
		return nil, err
	}
	// FR-018: a message_deleted observation builds a tombstone. The
	// record's Deleted flag marks it and its subtype stays null — the
	// rawrecord contract's tombstone shape, whose readers resolve
	// tombstones from the flag alone and never interpret Slack subtypes —
	// while raw above preserves the deletion event exactly as observed.
	// The tombstone keeps the observed ts and the conversation identity
	// like every record, and the author resolves through the same
	// messageAuthor rule as any message: the schema requires a non-empty
	// user on every complete record, so a deletion observation carrying
	// neither a user nor a bot_id fails construction rather than
	// inventing an author the schema would reject.
	deletion := isDeletion(msg)
	recordSubtype := optionalString(msg.Subtype)
	if deletion {
		recordSubtype = nil
	}
	record := &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         c.teamID,
		ConversationID: conversationID,
		TS:             msg.TS,
		ThreadTS:       threadTSField(msg),
		User:           user,
		Subtype:        recordSubtype,
		Text:           optionalString(msg.Text),
		Deleted:        deletion,
		// The redaction block is stamped by applyRedaction below
		// (FR-011).
		ContentSHA256: contentSHA,
		Edited:        msg.Edited,
		Reactions:     msg.Reactions,
		Files:         msg.Files,
		Attachments:   msg.Attachments,
		CollectedAt:   observedAt.UTC().Format(time.RFC3339),
		CollectorHost: host,
		Raw:           raw,
	}
	// FR-011: the redaction block, the possibly-stripped raw, and the
	// post-redaction text complete through the Redactor seam.
	c.applyRedaction(record, msg)
	// FR-010: derive the on-disk identity — raw/{team}/{conversation}/
	// {yyyy}/{mm}/{dd}.jsonl, the UTC day bucket of the record's own ts —
	// and discard it. The path is a pure function of the record's
	// identity, so the emitter re-derives it when filing; deriving it
	// here fails a record whose identity cannot produce a safe path
	// before it reaches the emitter, where the message context would be
	// lost.
	if _, err := rawrecord.RecordPath(record); err != nil {
		return nil, fmt.Errorf("deriving the raw-store path for message %s: %w", msg.TS, err)
	}
	// FR-009: every emitted record validates against the embedded schema
	// at version 1. The gate runs after redaction so it sees the record
	// exactly as the emitter will receive it.
	if err := rawrecord.Validate(record); err != nil {
		return nil, fmt.Errorf("validating the record for message %s: %w", msg.TS, err)
	}
	return record, nil
}

// applyRedaction completes the record's redaction block through the
// Redactor seam (FR-011). With a nil Redactor — redaction unconfigured —
// the record passes through unchanged and the block marks it unredacted;
// with a configured Redactor the block, raw object, and text carry the
// seam's returns verbatim: info, the possibly-stripped raw (nil leaves
// the pre-redaction object in place), and the replacement text (nil
// leaves the observed text). The collector does not call
// rawrecord.StripRaw itself: stripping is the #22 pipeline's instrument,
// applied behind the seam, so the strip semantics stay single-sourced
// there.
func (c *Collector) applyRedaction(record *rawrecord.MessageRecord, msg slackapi.Message) {
	if c.redactor == nil {
		record.Redaction = rawrecord.RedactionInfo{
			// The unredacted block still carries a classifier and
			// classified_at — the schema requires both on every record
			// (FR-009) — so it identifies that no classifier ran and
			// stamps the moment the record was collected, which is the
			// moment the unredacted determination was made.
			Classifier:   unconfiguredClassifier,
			ClassifiedAt: record.CollectedAt,
		}
		return
	}
	info, strippedRaw, text := c.redactor.Redact(msg)
	record.Redaction = info
	if strippedRaw != nil {
		record.Raw = strippedRaw
	}
	if text != nil {
		record.Text = text
	}
}

// messageAuthor resolves the record's user field: the message author's
// Slack identity. The raw-record schema requires a non-empty user on
// every complete record ("nullable only while a record is under
// construction", FR-009), and Slack gives bot and app messages a bot_id
// (B prefix) instead of a user. The author identity that exists is the
// bot, so it carries the field — distinguishable by its B prefix, with
// the raw object preserving the exact wire form. msg.Username is
// deliberately not consulted: it is a display name, not an identity. A
// message with neither identity cannot satisfy the record contract and
// fails construction rather than inventing an author.
func messageAuthor(msg slackapi.Message) (*string, error) {
	if msg.User != "" {
		return &msg.User, nil
	}
	if msg.BotID != "" {
		return &msg.BotID, nil
	}
	return nil, fmt.Errorf("message %s carries no user or bot_id to identify its author", msg.TS)
}

// isDeletion reports whether msg is a Slack deletion broadcast — subtype
// message_deleted — the tombstone signal the walk counts and
// buildMessageRecord constructs against (FR-018).
func isDeletion(msg slackapi.Message) bool {
	return msg.Subtype == subtypeMessageDeleted
}

// hasThreadReplies reports whether msg carries FR-006's thread signals:
// a positive reply_count, any reply_users entry, or a thread_ts equal
// to the message's own ts — the parent-side marker
// conversations.history attaches to a message that has been replied
// to. Any one of the three means the message parents a thread the
// collector must fetch inline. A reply-shaped thread_ts pointing at
// another message is deliberately not a signal: it says the message
// belongs to a thread, not that it parents one.
func hasThreadReplies(msg slackapi.Message) bool {
	if msg.ReplyCount > 0 || len(msg.ReplyUsers) > 0 {
		return true
	}
	return msg.ThreadTS != "" && msg.ThreadTS == msg.TS
}

// optionalString maps Slack's absent-as-empty-string wire convention
// onto the raw record contract's absent-as-null encoding: it returns a
// pointer to s when s carries a value and nil when it does not, so an
// absent subtype serializes as null rather than "".
func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// threadTSField maps the wire thread_ts onto the record contract's
// encoding: null for top-level messages, the parent ts for thread
// replies. Slack marks a replied-to parent by attaching a thread_ts
// equal to its own ts — the same self-referential signal
// hasThreadReplies keys on — so a thread_ts equal to the message's own
// ts means the message is the parent, a top-level message whose record
// carries a null thread_ts ("ThreadTS is non-nil only for thread
// replies", the RecordEmitter contract; the raw-record schema:
// "null for top-level messages"). raw keeps the wire form unchanged;
// only the record's field expresses the contract.
func threadTSField(msg slackapi.Message) *string {
	if msg.ThreadTS == "" || msg.ThreadTS == msg.TS {
		return nil
	}
	return &msg.ThreadTS
}
