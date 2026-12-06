package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// Metadata sidecar naming and the sidecar size cap (build-full-rebuild
// FR-009; SC-005 and CS-012: named domain values, never raw literals).
const (
	// conversationsSidecarName is the filename of the archive-root sidecar
	// carrying conversation display-name overrides. The .meta.json suffix
	// is deliberate: these archive-host build inputs are distinct from —
	// and MUST NOT be confused with — the collector-scope config
	// ~/.get-out/conversations.json on the laptop, which has a different
	// schema and purpose and is never read as a metadata source (FR-009).
	conversationsSidecarName = "conversations.meta.json"

	// usersSidecarName is the filename of the archive-root sidecar carrying
	// user display-name overrides, distinct from every collector-scope
	// config exactly the way conversationsSidecarName is.
	usersSidecarName = "users.meta.json"

	// maxMetadataSidecarBytes is the size cap a present metadata sidecar
	// MUST NOT exceed (FR-009): 1 MiB. The sidecar is operator-curated or
	// collector-maintained input, so the cap bounds how much of it one
	// build reads before rejecting it — a runaway sidecar fails the build
	// loudly instead of being consumed unbounded.
	maxMetadataSidecarBytes = 1 << 20
)

// defaultConversationType is the type every record-derived conversation row
// carries (FR-009). The raw record contract carries no conversation-type
// signal — only the identity fields — so a default is required, and channel
// is the dominant Slack type for collected conversations. Deriving the type
// from the ID prefix was rejected: C, G, and D prefixes do not distinguish
// private channels from multi-party DMs (both arrive G-prefixed), so prefix
// derivation would sometimes be wrong where a documented uniform default is
// merely unspecified. Sidecar overrides refine display names only, never
// types.
const defaultConversationType = models.ConversationTypeChannel

// ArchiveMetadata is the production MetadataResolver behind a full rebuild's
// metadata seam (build-full-rebuild FR-009): it derives one conversation row
// per observed conversation_id and one user row per observed message author
// from the record identities the walk feeds it, and merges the display-name
// overrides of the archive-root sidecars conversations.meta.json and
// users.meta.json when present. It never reads collector-scope config files
// — the sidecars are the only metadata inputs beyond the records themselves.
//
// Record-derived rows are synthetic, because the raw record contract carries
// only identity fields: a conversation row's name is empty until a sidecar
// overrides it, its members are the user ids observed authoring its records,
// and its type is defaultConversationType; a user row's display name is empty
// until a sidecar overrides it, and RealName, Deleted, and IsBot have no
// record- or sidecar-derived source and stay zero. A sidecar entry overrides
// the display name — a conversation's Name, a user's DisplayName — of the
// record-derived row for the id it names; an entry naming an id no record
// observed adds no row, because the sidecar overrides metadata for the
// archive's record-derived identities (FR-009's override framing) rather than
// introducing identities the raw tree never held.
//
// Resolve returns rows sorted by id, with each row's members sorted, so
// rebuilds of the same raw tree store identical metadata in identical order —
// the resolver contract's determinism rule (the store's upserts are
// last-write-wins, so row order shapes stored state). A single resolver is
// driven by one rebuild from one goroutine and is not safe for concurrent
// use.
type ArchiveMetadata struct {
	// conversationNames and userNames hold the sidecar overrides, mapping
	// ids to display names. Both are nil when the sidecar is absent —
	// absence never fails the build (FR-009) — and lookups on a nil map
	// yield the empty string, the record-derived default.
	conversationNames map[string]string
	userNames         map[string]string

	// conversations maps each observed conversation id to the set of user
	// ids that authored its records — the record-derived member list. The
	// store keys conversations by id alone, so the id is the accumulation
	// key even though the raw tree also namespaces by team.
	conversations map[string]map[string]bool

	// users holds the id of every observed message author.
	users map[string]bool
}

// The interface assertion pins the seam contract at compile time: a full
// rebuild plugs ArchiveMetadata in through FullOptions.Metadata.
var _ MetadataResolver = (*ArchiveMetadata)(nil)

// NewArchiveMetadata returns the metadata resolver for a rebuild of the
// archive rooted at archiveRoot, loading that root's optional sidecars
// eagerly: conversations.meta.json and users.meta.json are validated and read
// before the resolver — and therefore before any populate work — runs, so a
// present-but-invalid sidecar fails the rebuild up front (FR-009, mirroring
// FR-004's fail-closed-before-populate ordering) instead of after minutes of
// message streaming. archiveRoot is a caller-validated path — the canonical
// archive root of a PathResult — and a root whose sidecars are absent yields
// a resolver with no overrides, never an error; only a present sidecar that
// is symlinked, non-regular, oversized, unparseable, or of the wrong shape
// fails, with an error naming the offending file.
func NewArchiveMetadata(archiveRoot string) (*ArchiveMetadata, error) {
	if archiveRoot == "" {
		return nil, errors.New("archive metadata: archive root is empty")
	}
	conversationNames, err := loadMetadataSidecar(archiveRoot, conversationsSidecarName)
	if err != nil {
		return nil, err
	}
	userNames, err := loadMetadataSidecar(archiveRoot, usersSidecarName)
	if err != nil {
		return nil, err
	}
	return &ArchiveMetadata{
		conversationNames: conversationNames,
		userNames:         userNames,
		conversations:     make(map[string]map[string]bool),
		users:             make(map[string]bool),
	}, nil
}

// ObserveRecords implements MetadataResolver: it accumulates the record
// stream's identities — one conversation entry per record's conversation_id,
// extended with that record's author, and one user entry per author — so
// Resolve can derive the rows. The walker validates every line against the
// record contract before it reaches the seam, so identity fields are
// well-formed here; the nil-user guard only keeps a record under construction
// (bot messages identify themselves by bot_id with no user) from seeding an
// empty-id row. It never fails.
func (m *ArchiveMetadata) ObserveRecords(records []rawrecord.MessageRecord) error {
	for _, record := range records {
		participants, ok := m.conversations[record.ConversationID]
		if !ok {
			participants = make(map[string]bool)
			m.conversations[record.ConversationID] = participants
		}
		if record.User != nil && *record.User != "" {
			participants[*record.User] = true
			m.users[*record.User] = true
		}
	}
	return nil
}

// Resolve implements MetadataResolver: it returns the conversation and user
// rows the rebuild stores, one per observed identity with sidecar display
// names applied, sorted by id with members sorted within each row so the
// same raw tree always resolves to the same rows in the same order. It never
// fails.
func (m *ArchiveMetadata) Resolve() ([]store.Conversation, []store.User, error) {
	conversationIDs := slices.Sorted(maps.Keys(m.conversations))
	conversations := make([]store.Conversation, 0, len(conversationIDs))
	for _, id := range conversationIDs {
		conversations = append(conversations, store.Conversation{
			ID:      id,
			Name:    m.conversationNames[id],
			Type:    defaultConversationType,
			Members: slices.Sorted(maps.Keys(m.conversations[id])),
		})
	}

	userIDs := slices.Sorted(maps.Keys(m.users))
	users := make([]store.User, 0, len(userIDs))
	for _, id := range userIDs {
		users = append(users, store.User{
			ID:          id,
			DisplayName: m.userNames[id],
		})
	}
	return conversations, users, nil
}

// loadMetadataSidecar loads one archive-root metadata sidecar (FR-009),
// returning its id-to-display-name overrides and nil when the sidecar is
// absent — absence never fails the build. A present sidecar is validated
// before use, in the order the failure categories are named in the
// requirement: it must be a regular file (a symbolic link is rejected
// unconditionally, regardless of its target, exactly like the walker's
// symlink skip), must not exceed maxMetadataSidecarBytes, must canonically
// resolve within the archive root through the same FR-006 guard as
// --raw-root and --db, and must parse as a JSON object of id-to-string
// entries. Every failure returns an error naming the sidecar's path.
func loadMetadataSidecar(archiveRoot, name string) (map[string]string, error) {
	path := filepath.Join(archiveRoot, name)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("metadata sidecar %s: inspect: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf(
			"metadata sidecar %s is a symbolic link, but a sidecar must be a regular file under the archive root regardless of its target",
			path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("metadata sidecar %s is not a regular file", path)
	}
	if info.Size() > maxMetadataSidecarBytes {
		return nil, fmt.Errorf("metadata sidecar %s is %d bytes, exceeding the %d-byte cap",
			path, info.Size(), maxMetadataSidecarBytes)
	}
	// The canonical traversal guard of FR-006 — the same validation
	// --raw-root and --db pass through — applied to the sidecar. The
	// sidecar path is one fixed filename joined directly onto the root, so
	// containment holds by construction; the check keeps the sidecar
	// inside that discipline and fails closed if the join ever changes.
	resolved, err := ResolveWithinRoot(archiveRoot, path)
	if err != nil {
		return nil, fmt.Errorf("metadata sidecar %s: %w", path, err)
	}
	// The read goes through the canonical path the guard approved and is
	// bounded at the cap, not just stat-checked: a file that grew between
	// the stat and the read is rejected rather than read unbounded.
	file, err := os.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("metadata sidecar %s: open: %w", path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxMetadataSidecarBytes+1))
	if err != nil {
		return nil, fmt.Errorf("metadata sidecar %s: read: %w", path, err)
	}
	if len(data) > maxMetadataSidecarBytes {
		return nil, fmt.Errorf("metadata sidecar %s exceeds the %d-byte cap",
			path, maxMetadataSidecarBytes)
	}
	return parseSidecarOverrides(path, data)
}

// parseSidecarOverrides validates a sidecar's bytes against FR-009's shape
// contract — a JSON object mapping ids to display-name string values — and
// returns the overrides. Decoding through any before asserting the shape,
// rather than decoding straight into map[string]string, is what
// distinguishes wrong shapes from right ones: JSON null and arrays fail the
// object assertion instead of decoding to a nil map, and a number, boolean,
// or nested object as a value fails the string assertion instead of slipping
// through as a zero value.
func parseSidecarOverrides(path string, data []byte) (map[string]string, error) {
	var decoded any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("metadata sidecar %s: parse JSON: %w", path, err)
	}
	object, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf(
			"metadata sidecar %s: not a JSON object mapping ids to display-name strings", path)
	}
	overrides := make(map[string]string, len(object))
	for id, value := range object {
		displayName, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("metadata sidecar %s: display name for id %q is not a JSON string", path, id)
		}
		overrides[id] = displayName
	}
	return overrides, nil
}
