package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// usersStateKey is the reserved top-level key in collector-state.json under
// which the UserState map is stored (FR-012, data-model.md). The state file
// is one flat JSON object whose other keys are conversation IDs;
// IsConversationKey performs the partition, and any future top-level
// namespace must reserve its key the same way so it can never collide with
// the conversation-ID space.
const usersStateKey = "users"

// The patterns below pin the Slack wire formats the state file depends on.
// They deliberately mirror the unexported patterns in pkg/config
// (conversations.json) and the ts pattern in pkg/rawrecord (the record
// schema): each package validates the same externally defined Slack
// contract at its own boundary, and these are the patterns data-model.md's
// validation rules require of state keys and values.
var (
	// slackTSPattern matches a Slack message timestamp,
	// seconds.microseconds since the Unix epoch (for example
	// 1712150400.000100). Slack pads the fraction to a fixed width, so
	// lexicographic order matches time order (research.md Decision 4).
	slackTSPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

	// conversationIDPattern matches a Slack conversation ID: a C (public
	// channel), D (direct message), G (private channel or group), or W
	// prefix followed by uppercase alphanumerics.
	conversationIDPattern = regexp.MustCompile(`^[CDGW][A-Z0-9]+$`)

	// userIDPattern matches a Slack user ID: a U prefix followed by
	// uppercase alphanumerics.
	userIDPattern = regexp.MustCompile(`^U[A-Z0-9]+$`)
)

// ConversationState is the persisted checkpoint for one conversation: one
// entry in collector-state.json keyed by conversation ID (FR-012). It
// records how far collection has progressed — the greatest message ts
// successfully emitted plus, per open thread, the greatest latest_reply
// observed — so an incremental run resumes exactly where the previous run
// stopped. The state file as a whole holds hundreds of entries, never
// message history.
//
// The zero value is the first-run representation: an empty LastSeenTS means
// no checkpoint exists yet, and the next run collects from the oldest
// history without an oldest bound (FR-005).
type ConversationState struct {
	// LastSeenTS is the greatest Slack ts collected from this
	// conversation's history, matching ^[0-9]+\.[0-9]+$. It is empty before the
	// first successful emission. It advances only after the
	// conversation's history pages and inline thread fetches have been
	// fully emitted (FR-013), is derived from the greatest ts seen across
	// all history pages regardless of page order, and never moves
	// backward. Thread replies count only in Threads: one can be newer
	// than a channel message not collected yet (collect-resumable-walks
	// FR-007).
	LastSeenTS string `json:"last_seen_ts"`

	// LastSeenAt is the RFC 3339 UTC timestamp recorded when LastSeenTS
	// last advanced (the collected_at of the record that moved the
	// checkpoint). It is diagnostics-only — for humans reading the file
	// and for empty-run validation — and MUST NOT drive pagination or
	// re-check decisions (FR-012).
	LastSeenAt string `json:"last_seen_at,omitempty"`

	// Threads maps each open thread's parent thread_ts to the greatest
	// latest_reply observed for that thread; each entry is a ThreadState
	// flattened to thread_ts -> latest_reply on the wire. Only threads
	// that have replies are present (typically 0-20 entries per
	// conversation); a thread that never received a reply is absent, and
	// an entry is dropped only for a parent that returns
	// thread_not_found. Keys and values match ^[0-9]+\.[0-9]+$:
	// malformed latest_reply values observed on the wire trigger a
	// re-check but are never persisted verbatim (data-model.md,
	// Validation Rules).
	Threads map[string]string `json:"threads,omitempty"`

	// Backfill is the resumable position of a first walk that has not
	// completed (collect-resumable-walks FR-001). It exists only while
	// LastSeenTS is empty and is removed when the walk completes.
	Backfill *BackfillState `json:"backfill,omitempty"`
}

// BackfillState is the ts range a first walk has already emitted and had
// acknowledged: every message from OldestTS through NewestTS, both
// inclusive. History is served newest-first, so the walk still owes the
// messages older than OldestTS, plus any that arrived after NewestTS. The
// range is stored instead of a Slack cursor because cursors are not
// documented to stay valid across runs.
type BackfillState struct {
	// NewestTS is the greatest history ts emitted. Thread replies do not
	// count: a reply can be newer than a channel message that has not been
	// collected yet, and resuming past that message would lose it.
	NewestTS string `json:"newest_ts"`

	// OldestTS is the smallest history ts emitted. The next page to fetch
	// is the one before it.
	OldestTS string `json:"oldest_ts"`
}

// Validate checks that both bounds are well-formed Slack ts values and that
// OldestTS is not after NewestTS. It returns an error naming the offending
// field and value otherwise.
func (b BackfillState) Validate() error {
	if !isValidSlackTS(b.NewestTS) {
		return fmt.Errorf(`backfill newest_ts %q must match ^[0-9]+\.[0-9]+$`, b.NewestTS)
	}
	if !isValidSlackTS(b.OldestTS) {
		return fmt.Errorf(`backfill oldest_ts %q must match ^[0-9]+\.[0-9]+$`, b.OldestTS)
	}
	if b.OldestTS > b.NewestTS {
		return fmt.Errorf("backfill oldest_ts %q is after newest_ts %q", b.OldestTS, b.NewestTS)
	}
	return nil
}

// Validate checks the ConversationState invariants from data-model.md:
// LastSeenTS is empty or a well-formed Slack ts, and every Threads entry
// carries a well-formed thread_ts key and latest_reply value. A Backfill must
// validate and must not coexist with LastSeenTS. It returns nil
// for a valid state — including the zero value, which represents a first-run
// conversation — and an error naming the offending field and value
// otherwise. LastSeenAt is diagnostics-only and deliberately not
// format-checked. The state load path wraps the returned error with the
// state-file path and conversation ID; validation walks thread entries in
// sorted order so the error for a given state is deterministic across loads.
func (s *ConversationState) Validate() error {
	if s == nil {
		return errors.New("conversation state is nil")
	}
	if s.LastSeenTS != "" && !isValidSlackTS(s.LastSeenTS) {
		return fmt.Errorf(`last_seen_ts %q must match ^[0-9]+\.[0-9]+$`, s.LastSeenTS)
	}
	for _, threadTS := range sortedKeys(s.Threads) {
		entry := ThreadState{ThreadTS: threadTS, LatestReplySeen: s.Threads[threadTS]}
		if err := entry.Validate(); err != nil {
			return err
		}
	}
	if s.Backfill != nil {
		if s.LastSeenTS != "" {
			return fmt.Errorf("backfill is set but last_seen_ts is already %q: a completed walk has no backfill", s.LastSeenTS)
		}
		return s.Backfill.Validate()
	}
	return nil
}

// ThreadState is the per-thread entry inside ConversationState.Threads. On
// the wire it is flattened into that map — ThreadTS is the key and
// LatestReplySeen the value — so a ThreadState never appears as a JSON
// object in collector-state.json. The struct names the two fields for
// documentation, for the in-memory representation of an entry, and for
// entry-level validation.
//
// Re-check rule (FR-007): a thread is re-fetched when the latest_reply
// observed on its history parent is lexicographically greater than
// LatestReplySeen, and only replies with ts greater than LatestReplySeen are
// emitted from the re-fetch. An observed latest_reply that does not match
// ^[0-9]+\.[0-9]+$ is treated as newer than stored — the thread is
// re-checked rather than crashing — but is not persisted unless it matches
// the pattern. A thread whose latest_reply has not advanced is not
// re-fetched.
type ThreadState struct {
	// ThreadTS is the parent message's ts — the Threads map key on the
	// wire — matching ^[0-9]+\.[0-9]+$.
	ThreadTS string `json:"thread_ts"`

	// LatestReplySeen is the greatest latest_reply observed for this
	// thread, matching ^[0-9]+\.[0-9]+$. It advances when Slack reports a
	// newer latest_reply, and comparison against observed values is
	// lexicographic string comparison per FR-007.
	LatestReplySeen string `json:"latest_reply_seen"`
}

// Validate checks the ThreadState invariants: ThreadTS and LatestReplySeen
// both match ^[0-9]+\.[0-9]+$. It returns nil for a valid entry and an error
// naming the offending field and value otherwise.
func (t ThreadState) Validate() error {
	if !isValidSlackTS(t.ThreadTS) {
		return fmt.Errorf(`thread_ts %q must match ^[0-9]+\.[0-9]+$`, t.ThreadTS)
	}
	if !isValidSlackTS(t.LatestReplySeen) {
		return fmt.Errorf(`latest_reply_seen %q for thread %q must match ^[0-9]+\.[0-9]+$`, t.LatestReplySeen, t.ThreadTS)
	}
	return nil
}

// UserState maps Slack user IDs to the last-observed users.info updated
// timestamp for each user. It is stored under the reserved "users" key at
// the top level of collector-state.json (FR-012, FR-015).
//
// Keys match ^U[A-Z0-9]+$. Values are User.Updated — Unix seconds — which
// the spec assumes monotonically increasing, so one stored value per user
// suffices: after a successful users.info fetch the collector records the
// new value and emits a user snapshot only when fetched.Updated is greater
// than the stored one, and a run in which nothing advanced emits nothing
// (SC-002's byte-equal invariant).
type UserState map[string]int64

// Validate checks that every UserState key is a Slack user ID matching
// ^U[A-Z0-9]+$. A nil or empty UserState is valid. Values are not
// constrained: they are opaque, monotonically increasing timestamps sourced
// from Slack. Validation walks keys in sorted order so the error for a given
// state is deterministic across loads.
func (u UserState) Validate() error {
	for _, id := range sortedKeys(u) {
		if !userIDPattern.MatchString(id) {
			return fmt.Errorf(`user id %q must match ^U[A-Z0-9]+$`, id)
		}
	}
	return nil
}

// CollectorState is the full contents of collector-state.json: every
// conversation checkpoint plus the reserved user map, held apart in memory
// and fused into one flat JSON object on disk by the custom JSON methods
// below (FR-012, data-model.md). Top-level file keys are conversation IDs
// matching ^[CDGW][A-Z0-9]+$ plus the single reserved "users" key, so
// conversation checkpoints and the user map share one object without a
// wrapping namespace (research.md Decision 1) — a shape chosen deliberately
// over separate "conversations"/"users" top-level keys because it stays
// flat and never needs a breaking rename when a future namespace reserves
// its own key.
//
// The zero value is the first-run state — no conversation has a checkpoint
// and no user is tracked — and marshals to the empty JSON object. The
// json:"-" tags keep the wire shape entirely under MarshalJSON and
// UnmarshalJSON: default struct encoding would nest the maps under
// "Conversations" and "Users" keys and break the file format.
type CollectorState struct {
	// Conversations maps each conversation ID to its persisted checkpoint.
	// A conversation absent from this map has never had a successful
	// emission, so its next run omits oldest and collects the full history
	// (FR-005). Keys are validated on both JSON boundaries.
	Conversations map[string]*ConversationState `json:"-"`

	// Users is the value of the reserved "users" top-level key: the
	// last-observed users.info updated timestamp per user ID, gating user
	// snapshot emission (FR-015). It is nil until the first user is
	// tracked; the key is omitted from the file while empty.
	Users UserState `json:"-"`
}

// Validate checks the CollectorState invariants from data-model.md's
// Validation Rules: every Conversations key is a conversation ID — the
// reserved "users" key is rejected as a collision — every conversation
// checkpoint validates, and Users validates. It returns nil for a valid
// state, including the zero value, and an error naming the offending key
// and value otherwise. Validation walks conversations in sorted order so
// the error for a given state is deterministic across calls regardless of
// Go's random map iteration order.
//
// Both JSON boundary methods run these checks — MarshalJSON before
// encoding, UnmarshalJSON on what it decodes — which is what enforces the
// no-silent-repair rule in both directions: an invalid state can neither
// be persisted nor be quietly accepted on load.
func (s *CollectorState) Validate() error {
	if s == nil {
		return errors.New("collector state is nil")
	}
	for _, id := range sortedKeys(s.Conversations) {
		if id == usersStateKey {
			return fmt.Errorf("conversation key %q collides with the reserved %q key", id, usersStateKey)
		}
		if !conversationIDPattern.MatchString(id) {
			return fmt.Errorf("conversation key %q must match ^[CDGW][A-Z0-9]+$", id)
		}
		if err := s.Conversations[id].Validate(); err != nil {
			return fmt.Errorf("conversation %q: %w", id, err)
		}
	}
	if err := s.Users.Validate(); err != nil {
		return fmt.Errorf("users: %w", err)
	}
	return nil
}

// promoteConversation promotes one conversation's staged mutations into
// s — the promote-after-success half of the staging pattern (FR-013,
// research.md Decision 8). lastSeenTS is the candidate a completed walk
// reported: the greatest ts on the conversation's fully emitted history
// pages. The merge enforces the data-model validation rule
// "LastSeenTS must not move backward — staging compares and only
// promotes the greatest seen in the run" at this boundary: the candidate
// advances the entry only when strictly greater than the stored value,
// so a stale or out-of-order candidate cannot rewind the checkpoint.
// The walk already reports only past-checkpoint candidates, which makes
// the guard defense in depth — the same role the thread merge's >=
// comparison plays below — rather than a second gate the walk depends
// on. lastSeenAt is the run's collected_at — the instant of the records
// that moved the checkpoint — stamped into the entry's LastSeenAt
// diagnostics field, and only then: LastSeenAt documents itself as
// recorded "when LastSeenTS last advanced", so it moves only with a
// strictly greater ts.
//
// threads is the walk's staged thread map (FR-006/FR-007): each entry
// carries a parent thread_ts and the greatest reply ts the walk emitted
// for that thread, merged entry by entry so an existing Threads value
// only moves forward — the same never-backward rule LastSeenTS follows.
// A thread absent from the map is created: its first successful emission
// (data-model lifecycle). An empty lastSeenTS leaves the checkpoint
// untouched, for the walk whose only advancement was thread state — a
// late reply that arrived before the stored checkpoint.
//
// A conversation absent from the map is created the same way: its first
// successful emission. An advanced checkpoint removes the entry's Backfill:
// the first walk it described is complete. The method mutates only the
// in-memory state; Run saves it.
func (s *CollectorState) promoteConversation(id, lastSeenTS, lastSeenAt string, threads map[string]string) {
	if s.Conversations == nil {
		s.Conversations = make(map[string]*ConversationState)
	}
	entry := s.Conversations[id]
	if entry == nil {
		entry = &ConversationState{}
		s.Conversations[id] = entry
	}
	// The never-backward guard. Slack ts strings are fixed-width, so
	// lexicographic > is chronological comparison, and the empty stored
	// value of a first promotion sorts below every candidate. An empty
	// candidate — the thread-only walk — and an equal one are not
	// advancements either, so both leave the entry untouched.
	if lastSeenTS > entry.LastSeenTS {
		entry.LastSeenTS = lastSeenTS
		entry.LastSeenAt = lastSeenAt
		entry.Backfill = nil
	}
	for _, threadTS := range sortedKeys(threads) {
		latest := threads[threadTS]
		if existing, ok := entry.Threads[threadTS]; ok && existing >= latest {
			continue
		}
		if entry.Threads == nil {
			entry.Threads = make(map[string]string, len(threads))
		}
		entry.Threads[threadTS] = latest
	}
}

// promoteBackfill records how far conversation id's unfinished first walk has
// got, together with the threads its completed pages emitted. A nil backfill
// removes the position, so the next run walks from the start.
func (s *CollectorState) promoteBackfill(id string, backfill *BackfillState, threads map[string]string) {
	s.promoteConversation(id, "", "", threads)
	s.Conversations[id].Backfill = backfill
}

// promoteUsers merges staged user advancements into s — the user-side half
// of the promote-after-success staging pattern (FR-013, FR-015, T033). Each
// staged entry carries a user ID and the updated timestamp of a snapshot
// the run successfully emitted through the UserEmitter seam; the merge
// creates a user the checkpoint does not track yet — the first snapshot's
// entry, the same first-successful-emission rule a conversation's entry
// follows — and moves a tracked user's value only forward, the same
// never-backward rule promoteConversation applies to LastSeenTS, because
// Updated is monotonically increasing per the spec assumption. The
// emission gate already guarantees every staged value advanced past the
// value the run loaded, so the guard is defense in depth against a caller
// promoting twice or out of order, not a second gate the walk depends on.
//
// The method mutates only the in-memory state; Run saves it, exactly like
// promoteConversation.
func (s *CollectorState) promoteUsers(staged UserState) {
	if len(staged) == 0 {
		return
	}
	if s.Users == nil {
		s.Users = make(UserState, len(staged))
	}
	for _, id := range sortedKeys(staged) {
		if existing, ok := s.Users[id]; ok && existing >= staged[id] {
			continue
		}
		s.Users[id] = staged[id]
	}
}

// MarshalJSON implements json.Marshaler so the reserved "users" key and the
// conversation keys serialize into one flat JSON object (FR-012,
// data-model.md): each Conversations entry becomes a top-level key holding
// its ConversationState, and Users becomes the reserved "users" key, omitted
// while empty to match the omitempty idiom of the entry types. The method
// validates first and fails fast rather than encode an invalid state —
// everything this method writes must load back cleanly, per the
// data-model rule that malformed values are never persisted. encoding/json
// sorts map keys, so a given state always encodes to the same bytes, which
// keeps re-serialized state diffable and stable for the SC-002 byte-equal
// invariant.
func (s *CollectorState) MarshalJSON() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, fmt.Errorf("marshaling collector state: %w", err)
	}
	flat := make(map[string]any, len(s.Conversations)+1)
	for id, cs := range s.Conversations {
		flat[id] = cs
	}
	if len(s.Users) > 0 {
		flat[usersStateKey] = s.Users
	}
	return json.Marshal(flat)
}

// UnmarshalJSON implements json.Unmarshaler and partitions the flat object
// back into Conversations and Users: the reserved "users" key decodes into
// Users, and every other top-level key must be a conversation ID matching
// ^[CDGW][A-Z0-9]+$ holding a ConversationState object. Anything else — a
// non-object top level, an unknown top-level key, a null entry, a value of
// the wrong JSON type, or a conversation or user entry that fails
// validation — fails the input as corrupt with an error naming the
// offending key, and the receiver is left untouched (data-model.md,
// Validation Rules: no silent repair). Keys are visited in sorted order so
// the error for a given corrupt file is deterministic across loads; the
// StateStore load path adds the file path and never deletes the file.
func (s *CollectorState) UnmarshalJSON(data []byte) error {
	// Reject every non-object top level (null, arrays, scalars, empty
	// input) up front: decoding null into the partition map would
	// silently yield an empty state, and other non-object values would
	// surface an error naming this package's internal decode type.
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return errors.New("collector state must be a JSON object")
	}
	var flat map[string]json.RawMessage
	if err := json.Unmarshal(data, &flat); err != nil {
		return fmt.Errorf("parsing collector state: %w", err)
	}
	conversations := make(map[string]*ConversationState, len(flat))
	var users UserState
	for _, key := range sortedKeys(flat) {
		raw := flat[key]
		switch {
		case key == usersStateKey:
			if isJSONNull(raw) {
				return fmt.Errorf("reserved %q key must hold an object, got null", usersStateKey)
			}
			if err := json.Unmarshal(raw, &users); err != nil {
				return fmt.Errorf("decoding users: %w", err)
			}
		case conversationIDPattern.MatchString(key):
			if isJSONNull(raw) {
				return fmt.Errorf("conversation %q must hold an object, got null", key)
			}
			cs := new(ConversationState)
			if err := json.Unmarshal(raw, cs); err != nil {
				return fmt.Errorf("decoding conversation %q: %w", key, err)
			}
			conversations[key] = cs
		default:
			return fmt.Errorf("top-level key %q is neither a conversation ID matching ^[CDGW][A-Z0-9]+$ nor the reserved %q key", key, usersStateKey)
		}
	}
	parsed := &CollectorState{Conversations: conversations, Users: users}
	if err := parsed.Validate(); err != nil {
		return fmt.Errorf("invalid collector state: %w", err)
	}
	*s = *parsed
	return nil
}

// IsConversationKey reports whether key identifies a conversation entry in
// collector-state.json: a Slack conversation ID matching ^[CDGW][A-Z0-9]+$ —
// the same pattern pkg/config applies to conversations.json entries. The
// reserved top-level key "users" returns false even though the pattern alone
// already excludes lowercase keys, making the reservation explicit; future
// top-level namespaces must be excluded here the same way (data-model.md,
// UserState). Callers use it to partition the file's flat object into
// conversation states and reserved maps.
func IsConversationKey(key string) bool {
	if key == usersStateKey {
		return false
	}
	return conversationIDPattern.MatchString(key)
}

// isValidSlackTS reports whether ts is a well-formed Slack timestamp,
// seconds.microseconds (for example 1712150400.000100). Malformed values
// observed on the wire never crash the run: the FR-007 re-check rule treats
// them as newer than stored, and state validation rejects them before they
// can be persisted.
func isValidSlackTS(ts string) bool {
	return slackTSPattern.MatchString(ts)
}

// isJSONNull reports whether raw is the JSON null literal, ignoring
// surrounding whitespace. The state file requires every conversation key
// and the reserved users key to hold a JSON object; a null entry is corrupt
// input — decoding it would silently yield a zero value, which the
// no-silent-repair rule forbids — so UnmarshalJSON rejects it by name.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// sortedKeys returns m's keys in sorted order. Validation walks maps in
// sorted order so the first reported violation — and therefore the error a
// corrupt state file produces — is deterministic regardless of Go's random
// map iteration order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// StateFileName is the base name of the collector state file under the
// config directory (FR-012): collector-state.json. It is a fixed constant —
// never caller-supplied and free of path separators — so the state path
// derived from a config directory can only name this one file inside that
// root.
const StateFileName = "collector-state.json"

// FileStateStore is the default StateStore: it persists CollectorState as
// one flat JSON object at Path with owner-only permissions, written
// atomically (FR-014). Load treats a missing file as the first-run empty
// state and fails fast on a corrupt or unreadable file without deleting or
// overwriting it; Save writes Path+".tmp" exclusively and renames it over
// Path, so a torn write cannot corrupt the previous checkpoint.
//
// Construct it with NewFileStateStore, which derives Path from the config
// directory — the resolved --config flag value, or config.DefaultConfigDir
// when no override was given — and rejects any path that would escape that
// root. The zero value is not usable: Load and Save fail on an empty Path
// rather than touch the working directory.
type FileStateStore struct {
	// Path is the location of collector-state.json, for example
	// ~/.get-out/collector-state.json.
	Path string
}

// The store satisfies the StateStore interface at compile time; the
// assertion keeps the two from drifting apart.
var _ StateStore = (*FileStateStore)(nil)

// NewFileStateStore returns a FileStateStore persisting StateFileName under
// configDir. An empty configDir — the no-override case — resolves to
// config.DefaultConfigDir(), which is how the store honors --config: the
// caller passes the flag's resolved value through and the default fills the
// gap (FR-012). The directory is canonicalized with filepath.Clean, checked
// for ".." traversal segments, and the joined state path is verified to
// remain inside the canonical root, so a --config value cannot place the
// state file outside the intended root (research.md, Path and temp-file
// safety).
func NewFileStateStore(configDir string) (*FileStateStore, error) {
	dir := configDir
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	if containsTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	root := filepath.Clean(dir)
	path := filepath.Join(root, StateFileName)
	// Fail closed rather than derive a path outside the root. Joining a
	// separator-free constant keeps this true today; the guard exists to
	// fire if the derivation ever changes, which is exactly when it must.
	if filepath.Dir(path) != root {
		return nil, fmt.Errorf("state path %q escapes config root %q", path, root)
	}
	return &FileStateStore{Path: path}, nil
}

// Load reads and validates the state file at Path (StateStore). A missing
// file is the first-run case and returns no error; a file that cannot be
// read, or whose content fails CollectorState's validation, fails fast with
// an error naming Path — the file itself is never deleted, overwritten, or
// silently repaired on the way out (spec edge case, data-model.md
// Validation Rules). A Path that is itself a symbolic link is refused the
// same way: following it would read a checkpoint outside the config root
// the store was constructed with (SC-004), so the link is reported, not
// chased. The failure is a *StateError (Op "reading" or "loading"), so
// callers classify it with IsStateError.
func (s *FileStateStore) Load() (*CollectorState, error) {
	if s.Path == "" {
		return nil, errors.New("FileStateStore.Path is empty: construct the store with NewFileStateStore")
	}
	if info, err := os.Lstat(s.Path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, &StateError{Op: "reading", Path: s.Path, Err: errors.New("state file is a symbolic link: refusing to follow it outside the config root")}
	}
	data, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// First run: no state file yet. Return the same shape an empty
			// JSON object decodes to — a ready-to-use Conversations map and
			// no Users — so callers cannot tell a missing file from an
			// empty one, and every in-scope conversation is unseen.
			return &CollectorState{Conversations: make(map[string]*ConversationState)}, nil
		}
		return nil, &StateError{Op: "reading", Path: s.Path, Err: err}
	}
	var state CollectorState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, &StateError{Op: "loading", Path: s.Path, Err: err}
	}
	return &state, nil
}

// Save persists state atomically at Path (StateStore): state marshals first
// — MarshalJSON validates, so nothing the loader would reject is ever
// written — then the bytes go to Path+".tmp", created exclusively with
// rawrecord.FilePerm (0600, owner-only, FR-014), and the temp file is
// renamed over Path. The exclusive create rejects a pre-planted temp-file
// symlink instead of writing through it, a stale temp file left by a torn
// previous run is recovered (see writeStateTemp), and a Path that is itself
// a symbolic link is refused outright rather than replaced — the boundary
// Load enforces on the way in (SC-004). A torn write leaves the previous
// checkpoint intact. Empty runs never reach Save — the caller invokes it
// only after at least one conversation advanced, which is what keeps the
// file byte-equal (FR-019, SC-002). Any failure is a *StateError (Op
// "saving"), so callers classify it with IsStateError.
func (s *FileStateStore) Save(state *CollectorState) error {
	if s.Path == "" {
		return errors.New("FileStateStore.Path is empty: construct the store with NewFileStateStore")
	}
	if state == nil {
		// json.Marshal renders a nil *CollectorState as "null" — a file
		// Load would reject as corrupt — so refuse the save instead.
		return errors.New("saving collector state: state is nil")
	}
	if info, err := os.Lstat(s.Path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return &StateError{Op: "saving", Path: s.Path, Err: errors.New("state file is a symbolic link: refusing to replace or follow it outside the config root")}
	}
	data, err := json.Marshal(state)
	if err != nil {
		return &StateError{Op: "saving", Path: s.Path, Err: err}
	}
	tmp := s.Path + ".tmp"
	if err := writeStateTemp(tmp, data); err != nil {
		return &StateError{Op: "saving", Path: s.Path, Err: err}
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		// The temp file was created exclusively by this save, so removing
		// it cannot touch anything this call does not own; leaving it
		// would fail every later save's exclusive create. The rename
		// error outranks the removal's.
		os.Remove(tmp)
		return &StateError{Op: "saving", Path: s.Path, Err: fmt.Errorf("renaming %s to %s: %w", tmp, s.Path, err)}
	}
	return nil
}

// writeStateTemp writes data to the temp file at path for Save's rename.
// The file is created with os.OpenFile O_CREATE|O_EXCL|O_WRONLY and
// rawrecord.FilePerm: the exclusive create is the symlink defense —
// anything already at path, including a pre-planted symlink, fails the
// open instead of being written through (research.md, Path and temp-file
// safety).
//
// One ErrExist case is recovered instead of surfaced: a regular file left
// at path by a torn previous run (a SIGKILL between create and rename)
// would otherwise fail every later save's exclusive create and permanently
// block the checkpoint (FR-014). The recovery is a single remove-then-
// retry: removing a stale regular temp the previous run owned cannot touch
// anything this call does not own, and the retry keeps the symlink defense
// intact because its O_EXCL still fails on anything that reappears at
// path. Anything else already at path — a symlink, a directory — stays a
// hard failure rather than being removed by the collector.
//
// Once the create succeeds the file belongs to this call alone, so any
// later failure removes it: a torn write must not leave a stale temp file
// that blocks the next save's exclusive create. Removal errors are
// deliberately ignored — the failure being reported outranks them, and a
// leftover temp file only fails the next save loudly; it never corrupts
// the checkpoint.
func writeStateTemp(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("creating temp state file %s: %w", path, err)
		}
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return fmt.Errorf("creating temp state file %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("creating temp state file %s: the temp path holds a %v instead of a regular file; refusing to remove or write through it", path, info.Mode().Type())
		}
		if rmErr := os.Remove(path); rmErr != nil {
			return fmt.Errorf("removing stale temp state file %s: %w", path, rmErr)
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, rawrecord.FilePerm)
		if err != nil {
			return fmt.Errorf("creating temp state file %s: %w", path, err)
		}
	}
	defer func() {
		if err != nil {
			os.Remove(path)
		}
	}()
	if _, err = f.Write(data); err != nil {
		f.Close() // best effort — the defer removes the file regardless
		return fmt.Errorf("writing temp state file %s: %w", path, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("closing temp state file %s: %w", path, err)
	}
	return nil
}

// containsTraversalSegments reports whether any segment of p is exactly
// "..", meaning canonicalization would climb out of the directory p names.
// The state path derivation rejects such values outright instead of
// cleaning them away: the intended root is where --config pointed, not
// wherever the segments happen to resolve (data-model.md, CollectionScope
// load rules — the scope loader applies the same rule).
func containsTraversalSegments(p string) bool {
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// MemoryStateStore is an in-memory StateStore test double (FR-021): it
// stands in for FileStateStore in contract tests, mirroring the file
// store's observable behavior without touching the filesystem. Save
// validates and snapshots state into unexported maps — a
// map[string]*ConversationState and a UserState, the same partition
// CollectorState fuses into one flat JSON object — and increments the
// exported Writes counter; Load returns a deep copy of the last snapshot,
// or the first-run empty state before any save.
//
// The snapshot semantics are what make the double a faithful file model.
// Both directions copy the full state graph — the Conversations map, each
// ConversationState it holds with its Threads map and Backfill, and the
// Users map — so a state returned by Load can be mutated freely without leaking
// into the store, and a state passed to Save cannot be rewritten by later
// caller mutations. A test that Loads before and after a run therefore
// observes exactly what the file would have held, and an unchanged Writes
// proves the collector never invoked Save — the in-memory form of SC-002's
// byte-equal assertion (FR-019: saves are skipped entirely when nothing
// advanced).
//
// The zero value is ready to use and safe for concurrent use, matching the
// other in-package fakes; the collector is specified to call the store
// sequentially, so the mutex guards test-goroutine access, not collector
// parallelism.
type MemoryStateStore struct {
	mu sync.Mutex

	// Writes is the number of Save calls that persisted a snapshot. A Save
	// rejected for a nil or invalid state leaves it unchanged — a write
	// that never happened, the in-memory form of FileStateStore failing
	// before its rename. SC-002's idempotent re-run asserts an unchanged
	// Writes: the collector skips Save entirely when nothing advanced.
	Writes int

	// conversations is the snapshotted Conversations map of the most
	// recent successful Save.
	conversations map[string]*ConversationState

	// users is the snapshotted Users map of the most recent successful
	// Save.
	users UserState
}

// The double satisfies the StateStore interface at compile time; like the
// FileStateStore assertion above, this keeps the double and the interface
// from drifting apart.
var _ StateStore = (*MemoryStateStore)(nil)

// Load returns a deep copy of the most recently saved state (StateStore).
// Before the first successful Save it returns the first-run state — a
// ready-to-use empty Conversations map and no Users — the same shape
// FileStateStore returns for a missing file, so callers cannot tell an
// unsaved store from an unpopulated one. Load never fails: Save admits
// only validated states, so the store never holds what a file loader would
// reject, and there is no corrupt-input case to report.
func (m *MemoryStateStore) Load() (*CollectorState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &CollectorState{
		Conversations: cloneConversations(m.conversations),
		Users:         cloneUserState(m.users),
	}, nil
}

// Save validates state and snapshots it into the backing maps
// (StateStore), incrementing Writes. The snapshot is a deep copy, so later
// mutations of the caller's state never rewrite what the store holds — the
// in-memory analogue of FileStateStore's completed atomic write. A nil
// state, or one whose validation fails, returns an error without
// incrementing Writes and without disturbing the stored snapshot,
// mirroring FileStateStore's refusal to persist anything the loader would
// reject.
func (m *MemoryStateStore) Save(state *CollectorState) error {
	if state == nil {
		return errors.New("saving collector state: state is nil")
	}
	if err := state.Validate(); err != nil {
		return fmt.Errorf("saving collector state: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.conversations = cloneConversations(state.Conversations)
	m.users = cloneUserState(state.Users)
	m.Writes++
	return nil
}

// cloneConversations returns a deep copy of src: a new map holding a copy
// of every ConversationState and, inside each, a copy of its Threads map and
// its Backfill.
// A nil src yields a non-nil empty map — the canonical loaded shape, which
// both FileStateStore's missing-file branch and UnmarshalJSON's empty
// object produce — so clones of stored states keep that shape. Callers
// pass validated states only, so entries are never nil.
func cloneConversations(src map[string]*ConversationState) map[string]*ConversationState {
	dst := make(map[string]*ConversationState, len(src))
	for id, cs := range src {
		copied := *cs
		if cs.Threads != nil {
			copied.Threads = make(map[string]string, len(cs.Threads))
			for ts, latest := range cs.Threads {
				copied.Threads[ts] = latest
			}
		}
		if cs.Backfill != nil {
			backfill := *cs.Backfill
			copied.Backfill = &backfill
		}
		dst[id] = &copied
	}
	return dst
}

// cloneUserState returns a copy of src, or nil when src is nil. Users is
// nil-while-empty by design — MarshalJSON omits the reserved key while
// empty and UnmarshalJSON leaves it nil when the key is absent — so the
// clone preserves exactly that distinction.
func cloneUserState(src UserState) UserState {
	if src == nil {
		return nil
	}
	dst := make(UserState, len(src))
	for id, updated := range src {
		dst[id] = updated
	}
	return dst
}
