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
// FR-002); Slack calls go through the narrow pkg/slackapi surface
// behind its shared rate limiter (FR-016); every emitted message is a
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
// (FR-003).
//
// History streams page by page with cursor pagination: one page is
// emitted and released before the next is fetched, so peak memory is
// O(page), not O(conversation) (FR-004, FR-020). On incremental runs
// oldest is set from the stored last-seen ts and boundary messages at
// or before it are skipped; a first run with no state omits oldest
// entirely (FR-005).
//
// Threads are fetched inline. A message with reply_count > 0,
// reply_users present, or thread_ts equal to its own ts triggers
// conversations.replies for the parent ts, and each thread's
// pagination is independently cursor-driven to exhaustion (FR-006,
// FR-008). Old threads are re-checked whenever latest_reply advances
// past the stored value, compared as Slack ts strings, so late
// replies to old parents are not missed (FR-007).
//
// Edits append new revisions — same ts, different content_sha256,
// newer collected_at — and deletes append deleted tombstones; the raw
// store is append-only and the collector never rewrites emitted
// history (FR-017, FR-018).
//
// User profiles refresh each run for the encountered IDs union the
// state-tracked set; a snapshot is emitted only when a user's
// updated timestamp advances (FR-015).
//
// A re-run with no new messages, edits, replies, or profile changes
// emits zero records and leaves the state file byte-equal (FR-019).
//
// # Failure model
//
// Conversations fail independently: a fetch or emit error is recorded
// in that conversation's result and does not abort the rest of the
// scope. A conversation's checkpoint advances only after its history
// pages and inline thread fetches have been fully emitted — partial
// work is staged and discarded on failure (FR-013). Authentication
// failures are the exception: they abort the whole run immediately
// and leave every checkpoint at its pre-run value. Exhausted
// rate-limit retries surface the endpoint and retry count (FR-016).
//
// # Dependencies as interfaces
//
// Collaborators are narrow interfaces defined by this package so
// tests inject fakes without a live Slack session (FR-021):
// SlackClient (a strict method subset of *slackapi.Client, satisfied
// by structural typing), RecordEmitter with the optional companion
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
// conversation records the greatest ts successfully emitted and, per
// open thread, the greatest latest_reply observed (FR-012). Corrupt
// or unreadable state fails fast naming the path and is never
// deleted or silently repaired. Saves are atomic — 0600 temp file
// plus rename — and skipped entirely when nothing advanced, which is
// what keeps empty runs byte-equal (FR-014, FR-019).
//
// # File layout
//
// collector.go holds the orchestration surface: Options, New, Run,
// and the dependency interfaces above. state.go holds the checkpoint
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
	"regexp"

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
	// NextCursor until HasMore is false (FR-008).
	GetConversationReplies(ctx context.Context, channelID, threadTS string, opts *slackapi.RepliesOptions) (*slackapi.RepliesResponse, error)

	// GetUserInfo returns the user profile for userID, including the
	// Updated field that drives change-gated profile emission (FR-015).
	GetUserInfo(ctx context.Context, userID string) (*slackapi.User, error)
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
// user ingest entirely, without forcing a collector rewrite.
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
	// exclusive-create temp file plus rename. It is called only when at
	// least one conversation advanced, so empty runs never touch the file
	// and it stays byte-equal (FR-014, FR-019, SC-002).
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

	// store persists collector-state.json (FR-012, FR-014): Run loads the
	// checkpoint from it and saves state after a run that advanced. The
	// FileStateStore default derives its path from Options.ConfigDir;
	// tests inject MemoryStateStore. A constructed Collector holds nil —
	// New performs no I/O.
	store StateStore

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
// Emitter values. Redactor is the one optional collaborator: nil means
// redaction is unconfigured and records emit unredacted (FR-011).
type Options struct {
	// ConfigDir is the configuration root — the resolved --config flag
	// value or the config package default — that the state file path
	// (collector-state.json) derives from.
	ConfigDir string

	// Client is the Slack API surface the collector fetches through,
	// usually *slackapi.Client. It MUST be non-nil.
	Client SlackClient

	// Scope is the authorized set of conversations to collect, built by
	// NewCollectionScope; the zero value is not a valid scope.
	Scope CollectionScope

	// Emitter receives every emitted MessageRecord. It MUST be non-nil.
	Emitter RecordEmitter

	// Redactor applies the redaction pipeline when configured; nil emits
	// unredacted records (FR-011).
	Redactor Redactor

	// TeamID is the workspace identity from auth.test. It MUST match the
	// rawrecord safe-ID charset ^[A-Z0-9]+$.
	TeamID string
}

// New creates a Collector from opts. It validates the options a run cannot
// recover from and returns an error naming the offending option otherwise:
// an empty Scope (FR-003 — nothing is authorized for collection), a TeamID
// outside the rawrecord safe-ID charset (RecordPath's team segment must
// never carry traversal bytes), or a nil required collaborator (Client,
// Emitter). Scope is checked first, then TeamID, then the collaborators,
// so a given set of invalid options always fails identically.
//
// New is a pure constructor: it validates and wires but performs no I/O.
// State is loaded and persisted only by Run, so a constructed Collector
// holds no checkpoint.
func New(opts Options) (*Collector, error) {
	if len(opts.Scope.IDs) == 0 {
		return nil, errors.New("Options.Scope is empty: no conversations are authorized for collection")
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
		client:   opts.Client,
		scope:    opts.Scope,
		emitter:  opts.Emitter,
		redactor: opts.Redactor,
		teamID:   opts.TeamID,
	}, nil
}
