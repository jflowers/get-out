package collector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jflowers/get-out/pkg/config"
)

// CollectionScope is the ordered, deduplicated set of conversation IDs the
// collector is authorized to fetch, together with each ID's
// conversations.json entry for callers that need name or type metadata. It
// is the on-collector access-control boundary (FR-003, US-5): only IDs
// present in a scope are ever requested from Slack, the collector never
// calls conversations.list to discover others, and a missing or empty
// scope fails the run fast.
//
// IDs is sorted lexicographically rather than kept in file order so every
// run visits conversations in one canonical order and
// RunSummary.Conversations is deterministic regardless of how
// conversations.json was edited (research.md Decision 8 iterates the scope
// "deduplicated, sorted for determinism"). Duplicate IDs collapse to one
// entry per ID, keeping the first occurrence, per the spec's duplicate-ID
// edge case.
//
// The zero value is not a valid scope — it authorizes nothing — so scopes
// are constructed through NewCollectionScope, which enforces every property
// above and self-validates its output. The properties are load-bearing
// collector invariants rather than constructor conveniences, so they are
// collected in the scope's validate method, which New also applies to a
// hand-built Options.Scope: a scope assembled outside the constructor —
// duplicate or unsorted IDs, a malformed ID, IDs and ByID disagreeing —
// fails construction there with the same error the constructor would have
// produced.
type CollectionScope struct {
	// IDs is the lexicographically sorted, deduplicated list of
	// conversation IDs in scope. Run iterates it directly.
	IDs []string

	// ByID maps each in-scope conversation ID to its conversations.json
	// entry — the first occurrence when the file listed the ID more than
	// once — for callers that need the configured name or type metadata,
	// such as the collect command's summary output. Its keys are exactly
	// the elements of IDs.
	ByID map[string]config.ConversationConfig
}

// errEmptyScope is the sentinel NewCollectionScope returns when no
// exportable entry remains (FR-003, US-5). LoadCollectionScope matches it
// with errors.Is and replaces it with an error naming the file by its
// path — the same shape as its missing-file error — so both US-5
// scenario-3 failures name the missing scope by its path.
var errEmptyScope = errors.New("collection scope is empty: conversations.json contains no conversations with export enabled")

// NewCollectionScope builds a CollectionScope from conversations.json
// entries as loaded by config.LoadConversations. It keeps only entries
// with Export set — the filter runs before deduplication, so an unexported
// listing never claims a duplicate ID's first occurrence — collapses
// duplicate IDs to their first occurrence, and orders the surviving IDs
// lexicographically so runs and RunSummary output are deterministic.
//
// It fails fast with an error naming the missing scope when no exportable
// entry remains (FR-003, US-5) — the errEmptyScope sentinel, which
// LoadCollectionScope replaces with an error naming the file by its path,
// mirroring its missing-file case. A kept ID failing the Slack
// conversation-ID charset ^[CDGW][A-Z0-9]+$ fails through validate with an
// error naming the offending value — the same pattern pkg/config validates
// at its own boundary and this package's state validation enforces on
// state-file keys. The constructor re-checks because it accepts any
// entries, not only ones LoadConversations already validated, and an
// in-scope ID flows into Slack requests and RecordPath's conversation path
// segment, so a malformed ID must be rejected here rather than deep in
// record emission. The constructor self-validates its assembled output, so
// every scope it returns has passed the same invariant check New applies
// to a hand-built one.
func NewCollectionScope(convs []config.ConversationConfig) (*CollectionScope, error) {
	byID := make(map[string]config.ConversationConfig, len(convs))
	for _, conv := range convs {
		if !conv.Export {
			continue
		}
		if _, dup := byID[conv.ID]; dup {
			continue
		}
		byID[conv.ID] = conv
	}
	if len(byID) == 0 {
		return nil, errEmptyScope
	}
	scope := &CollectionScope{IDs: sortedKeys(byID), ByID: byID}
	if err := scope.validate(); err != nil {
		return nil, err
	}
	return scope, nil
}

// validate reports the first scope invariant s violates, or nil when s
// carries every property the collector depends on (FR-003, US-5):
//
//   - every ID matches the Slack conversation-ID charset ^[CDGW][A-Z0-9]+$
//     — the same pattern pkg/config validates at its own boundary and
//     state validation enforces on state-file keys — because an in-scope
//     ID flows into Slack requests and RecordPath's conversation path
//     segment;
//   - IDs is sorted lexicographically with one entry per ID, so Run
//     visits conversations in one canonical order and
//     RunSummary.Conversations is deterministic regardless of how
//     conversations.json was edited (research.md Decision 8), and a
//     duplicate ID cannot fetch or emit the same conversation twice
//     (spec duplicate-ID edge case);
//   - ByID's keys are exactly the elements of IDs, so membership checks
//     and metadata lookups over the scope can never disagree.
//
// NewCollectionScope produces scopes that satisfy every rule by
// construction and self-validates its output; New applies validate to a
// hand-built Options.Scope so both construction paths are held to one
// invariant set. It walks IDs in order and reports the first violation,
// so a given scope always fails identically.
func (s CollectionScope) validate() error {
	for i, id := range s.IDs {
		if !conversationIDPattern.MatchString(id) {
			return fmt.Errorf("conversation id %q must match ^[CDGW][A-Z0-9]+$", id)
		}
		if i > 0 {
			prev := s.IDs[i-1]
			if id == prev {
				return fmt.Errorf("conversation id %q appears at IDs[%d] and IDs[%d]; a scope holds one entry per conversation ID", id, i-1, i)
			}
			if id < prev {
				return fmt.Errorf("conversation id %q at IDs[%d] sorts before %q at IDs[%d]; IDs must be sorted for deterministic runs", id, i, prev, i-1)
			}
		}
		if _, ok := s.ByID[id]; !ok {
			return fmt.Errorf("conversation id %q has no ByID entry; ByID's keys must be exactly the elements of IDs", id)
		}
	}
	if len(s.ByID) != len(s.IDs) {
		return fmt.Errorf("ByID holds %d entries but IDs lists %d; ByID's keys must be exactly the elements of IDs", len(s.ByID), len(s.IDs))
	}
	return nil
}

// ConversationsFileName is the base name of the collection-scope file under
// the config directory (FR-003): conversations.json. Like StateFileName, it
// is a fixed constant — never caller-supplied and free of path separators —
// so the scope path derived from a config directory can only name this one
// file inside that root.
const ConversationsFileName = "conversations.json"

// LoadCollectionScope reads the collection scope from
// <configDir>/conversations.json and returns it (FR-003, US-5). It is the
// file-reading half of the scope surface: config.LoadConversations parses
// and validates the file, then NewCollectionScope applies the scope rules —
// keep only entries with Export set, collapse duplicate IDs to their first
// occurrence, order the surviving IDs lexicographically, reject malformed
// IDs, and fail fast when nothing exportable remains. Splitting the loader
// from the constructor keeps the scope rules pure and testable without the
// filesystem while this function owns path resolution and file errors.
//
// configDir is the resolved --config flag value; an empty value defaults to
// config.DefaultConfigDir(), mirroring NewFileStateStore so the scope and
// the state file honor the same override. The directory is canonicalized
// with filepath.Clean, rejected when it contains ".." traversal segments,
// and the joined scope path is verified to remain inside the canonical
// root, so a --config value cannot point the scope at a file outside the
// intended root (data-model.md, CollectionScope load rules — the same path
// safety the state store applies).
//
// Fail-fast behavior (US-5 acceptance scenario 3): a missing
// conversations.json and an empty or all-unexported one both fail with an
// error naming the missing scope by its path — distinct from a generic
// read error so the operator knows which file to create or fix. A file
// that cannot be read, parsed, or validated fails with the path in the
// error context.
//
// The loader performs no Slack I/O of any kind: scope comes only from the
// config file. conversations.list is never called to discover
// conversations — the scope is the access-control boundary, and the
// collector requests only the IDs it returns.
func LoadCollectionScope(configDir string) (*CollectionScope, error) {
	dir := configDir
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	if containsTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	root := filepath.Clean(dir)
	path := filepath.Join(root, ConversationsFileName)
	// Fail closed rather than derive a path outside the root. Joining a
	// separator-free constant keeps this true today; the guard exists to
	// fire if the derivation ever changes, which is exactly when it must.
	if filepath.Dir(path) != root {
		return nil, fmt.Errorf("scope path %q escapes config root %q", path, root)
	}
	cfg, err := config.LoadConversations(path)
	if err != nil {
		// A missing scope file is the US-5 scenario-3 fail-fast case, not
		// a generic read failure: name the missing scope by its path so
		// the operator knows which file to create. errors.Is sees through
		// LoadConversations's %w wrapping to the underlying os error.
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no conversations in scope: %s is missing", path)
		}
		return nil, fmt.Errorf("loading collection scope %s: %w", path, err)
	}
	scope, err := NewCollectionScope(cfg.Conversations)
	if err != nil {
		// An empty or all-unexported file is the other US-5 scenario-3
		// fail-fast case: name the missing scope by its path, mirroring
		// the missing-file error above, so the operator knows which file
		// to fix. The sentinel distinguishes it from the invariant
		// failures below, which are defense in depth — LoadConversations
		// validates entry IDs, so a charset failure cannot reach here —
		// and surface with the path in the error context instead.
		if errors.Is(err, errEmptyScope) {
			return nil, fmt.Errorf("no conversations in scope: %s contains no conversations with export enabled", path)
		}
		return nil, fmt.Errorf("building collection scope from %s: %w", path, err)
	}
	return scope, nil
}

// ConversationResult is the outcome for one in-scope conversation in a
// run: what was emitted for it, the checkpoint it reached, and the error
// that failed it. It is the per-conversation entry of RunSummary's
// Conversations slice and the unit of failure isolation — a non-nil Err
// records this conversation's failure without aborting the remaining
// in-scope conversations (FR-013 edge case, spec NFR "Failure Isolation").
type ConversationResult struct {
	// ConversationID is the Slack conversation ID this result describes.
	ConversationID string

	// MessagesEmitted counts the MessageRecord values emitted for this
	// conversation in this run, including thread replies, edit revisions,
	// and deletion tombstones.
	MessagesEmitted int

	// ThreadsFetched counts the conversations.replies fetches — inline
	// thread fetches plus late-reply re-checks — issued for this
	// conversation in this run.
	ThreadsFetched int

	// PagesStreamed counts the conversations.history pages consumed for
	// this conversation in this run.
	PagesStreamed int

	// EditsEmitted counts new revisions emitted for re-observed messages
	// whose content changed (FR-017).
	EditsEmitted int

	// DeletesEmitted counts deletion tombstones emitted (FR-018).
	DeletesEmitted int

	// NewLastSeenTS is the conversation's checkpoint after this run: the
	// greatest ts successfully emitted, matching ^[0-9]+\.[0-9]+$. It is
	// empty when the checkpoint did not advance — either no new data was
	// found, the conversation failed before its staged state was
	// promoted (FR-013), or the run aborted on an authentication
	// failure, which discards every conversation's candidate so no
	// checkpoint moves (spec auth edge case).
	NewLastSeenTS string

	// NewThreadLatest stages the per-thread advancements this
	// conversation's walk reported: each entry maps a parent thread_ts
	// to the greatest reply ts the walk emitted for that thread (FR-007)
	// — the value the promoted state's Threads map will hold. It is nil
	// when no thread advanced: either no fetch emitted a reply beyond
	// the thread's stored latest_reply, the conversation failed before
	// its staged state was promoted (FR-013), or the run aborted on an
	// authentication failure, which discards every conversation's
	// staging. Staged values are well-formed Slack ts strings — the
	// record gates enforced the pattern on every emitted reply — so a
	// malformed latest_reply observed on the wire is never staged
	// verbatim and the promoted state always validates (data-model
	// validation rules).
	NewThreadLatest map[string]string

	// Err is the error that failed this conversation, if any. A non-nil
	// value does not abort the remaining in-scope conversations; callers
	// read per-conversation detail here while RunSummary.Err carries the
	// aggregate.
	Err error
}

// RunSummary is the aggregate result of one Collector.Run: the run's start
// and end times, one ConversationResult per in-scope conversation in the
// scope's sorted ID order, the user-refresh counts, whether any state
// advanced, and the overall error. Run returns a summary even on partial
// failure (failure isolation) so the CLI can format it for the launchd
// log; the exit code derives from it — zero on success or partial
// success, non-zero when the scope or state pre-checks failed, the run
// aborted on an authentication failure, or every conversation failed.
//
// Credential hygiene (spec NFR): no Slack credential material — the xoxc
// token, the d cookie, or Authorization header material — ever appears in
// a RunSummary; typed errors surfaced through Err are scrubbed of auth
// material before they reach this struct.
type RunSummary struct {
	// StartedAt is when the run began.
	StartedAt time.Time

	// FinishedAt is when the run ended.
	FinishedAt time.Time

	// Conversations holds one entry per in-scope conversation, in the
	// scope's sorted ID order.
	Conversations []ConversationResult

	// UsersChecked counts the users.info fetches the run's profile refresh
	// issued: the encountered user IDs union the state-tracked set,
	// deduplicated, fetched sequentially through the shared limiter
	// (FR-015).
	UsersChecked int

	// UsersEmitted counts the user snapshots the run emitted: only users
	// whose updated timestamp advanced past the stored value (FR-015).
	UsersEmitted int

	// StateAdvanced reports whether any conversation checkpoint, thread
	// latest_reply, or user timestamp advanced. When false no state was
	// or will be written and the state file's bytes are unchanged: either
	// the run was empty in the SC-002 sense — zero records emitted, no
	// pushes or appends — or it aborted on an authentication failure,
	// whose records may have been emitted while every checkpoint stays
	// at its pre-run value (spec auth edge case).
	StateAdvanced bool

	// Err is the run's overall error: nil on full success, non-nil when
	// any conversation failed, with Conversations[].Err carrying
	// per-conversation detail. A fully empty run is not an error.
	Err error
}
