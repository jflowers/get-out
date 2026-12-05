package cli

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/spf13/cobra"
)

// The --source allow-list FR-015 pins (contracts/cli.md §3.2): "collector"
// restricts the report to the collector checkpoint (collector-state.json),
// "server" to the server database (slack.db). The empty string — the flag's
// unset default — means no restriction: on a dual-role host both sources
// print, each labeled by origin.
const (
	statusSourceCollector = "collector"
	statusSourceServer    = "server"
)

// statusSource holds the --source flag value ("" when unset). It is
// package-level for the same reason configDir is: cobra binds flag targets
// by pointer, and statusCore keeps its (w io.Writer) signature when T043
// makes it role-aware, so — like configDir — the flag value reaches it as
// package state rather than a parameter. This wiring only binds, validates,
// and exposes the value; the dispatch that consumes it (dual-role
// filtering, single-role ignore, per contracts/cli.md §3.2/§3.3) is T043's.
var statusSource string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show collector checkpoint status (read-only, always exits 0)",
	Long: `Show the collector checkpoint summary from collector-state.json: the
number of tracked conversations and each conversation's last_seen_ts,
sorted by conversation ID.

The command is read-only with zero filesystem writes. It is non-blocking
per the 006 collector contract (contracts/collector.md): a missing state
file is the healthy pre-collect state, and a corrupt state file is
reported as a warning — get-out collect is the hard gate that fails fast
on a corrupt state file. status always exits 0, including degraded mode
(missing or unreadable config directory); the only non-zero exit is flag
misuse, per contracts/cli.md §3.6 and §3.8.

--source collector|server limits the report to one source on a dual-role
host (a settings.json carrying both collector and server sections):
collector selects the collector checkpoint (collector-state.json), server
the server database (slack.db). Unset, both sources print, each labeled by
origin. An invalid --source value fails fast with an error naming the
allowed values (exit 1). When only one role is present the flag is
ignored — that host has a single source to print either way, so there is
nothing to filter (contracts/cli.md §3.2).`,
	RunE: runStatus,
}

func init() {
	statusCmd.Flags().StringVar(&statusSource, "source", "",
		"Limit the report to one source (collector or server); ignored when only one role is present")
	rootCmd.AddCommand(statusCmd)
}

// runStatus implements `get-out status`. It returns nil (exit 0) in every
// backing-store outcome — missing config directory, missing state file, and
// corrupt state file alike: status is read-only diagnosis, and the 006
// collector contract pins its checkpoint reporting as non-blocking. The hard
// gate for a corrupt state file lives in collect, which exits non-zero;
// status only reports. The one exception is flag misuse: an invalid
// --source value fails fast here, before any output, so cobra reports it and
// main exits 1 (FR-015; contracts/cli.md §3.6/§3.8 — the only non-zero exit
// status defines). This carries forward DR-FR-009's exit-status contract
// (Phase 0 status must never fail hard) under the 006 checkpoint summary
// that superseded the Phase 0 "checkpoint unavailable" output.
func runStatus(cmd *cobra.Command, args []string) error {
	if err := validateStatusSource(statusSource); err != nil {
		return err
	}
	statusCore(os.Stdout)
	return nil
}

// validateStatusSource enforces the --source allow-list FR-015 pins: the
// empty string (flag unset — no restriction) or exactly "collector" or
// "server". Any other value fails fast with an error naming the allowed
// values, which runStatus returns for exit 1. Validation is deliberately
// role-independent — it runs before statusCore's dispatch (T043) and so
// before the host's roles are known — because FR-015 states the fail-fast
// unconditionally: an invalid value is rejected even on a single-role host
// where a valid value would be ignored.
func validateStatusSource(value string) error {
	switch value {
	case "", statusSourceCollector, statusSourceServer:
		return nil
	default:
		return fmt.Errorf("invalid --source value %q (allowed: %s, %s)",
			value, statusSourceCollector, statusSourceServer)
	}
}

// statusCore writes the collector checkpoint summary to w with zero
// filesystem writes. It supersedes the Phase 0 "checkpoint unavailable" line
// (DR-FR-009 Scenario 2) now that the 006 collector persists
// collector-state.json — the 006 CLI contract explicitly authorizes status
// reporting the checkpoint, non-blocking. The degraded-mode configDir warning
// is kept from Phase 0: read-only os.Stat, its error printed wrapped with
// "status context:".
func statusCore(w io.Writer) {
	writeCheckpointSummary(w, configDir)
	if _, err := os.Stat(configDir); err != nil {
		fmt.Fprintf(w, "configDir check: %v\n", fmt.Errorf("status context: %w", err))
	}
}

// writeCheckpointSummary renders the collector-state.json summary for dir:
// a count line plus one line per tracked conversation carrying its
// last_seen_ts, sorted by conversation ID so the output is deterministic for
// a given state file (mirroring collect's deterministic per-conversation
// summary). Every non-happy path is a diagnostic line, never an error return:
//
//   - a --config value NewFileStateStore rejects (for example ".." traversal
//     segments) is surfaced as the checkpoint line, matching collect's refusal
//     to derive a state path outside the intended root;
//   - a missing state file is the healthy pre-collect state (distinguished
//     from an empty state file by os.Stat, because FileStateStore.Load treats
//     a missing file as an empty state by design);
//   - a corrupt or unreadable state file reports the underlying *StateError
//     (which names the path) alongside the warning that collect will fail
//     fast, per the StateStore contract that doctor also follows.
func writeCheckpointSummary(w io.Writer, dir string) {
	store, err := collector.NewFileStateStore(dir)
	if err != nil {
		fmt.Fprintf(w, "checkpoint: collector-state.json: %v\n", err)
		return
	}
	if _, err := os.Stat(store.Path); os.IsNotExist(err) {
		fmt.Fprintln(w, "checkpoint: no state yet (first get-out collect creates collector-state.json)")
		return
	}
	state, err := store.Load()
	if err != nil {
		fmt.Fprintln(w, "checkpoint: collector-state.json is corrupt or unreadable — get-out collect will fail fast until it is repaired")
		fmt.Fprintf(w, "  %v\n", err)
		return
	}
	ids := make([]string, 0, len(state.Conversations))
	for id := range state.Conversations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	fmt.Fprintf(w, "checkpoint: %d conversation(s) tracked in collector-state.json\n", len(ids))
	for _, id := range ids {
		fmt.Fprintf(w, "  %s last_seen %s\n", id, state.Conversations[id].LastSeenTS)
	}
}

// StatusRow is one conversation's freshness line — the shared row model both
// status sources derive and render (data-model.md, StatusRow). The collector
// source builds rows from collector-state.json, where ConversationState's
// LastSeenTS is the ground truth and no cumulative message count is stored
// (MessageCount stays nil, spec FR-013); the server source builds rows from
// the slack.db aggregate query, where max(ts) and count(*) are exact
// (MessageCount is non-nil, spec FR-014). Whatever the source, rows pass
// through sortStatusRowsByID before rendering so a given state file or
// database always produces identical output.
type StatusRow struct {
	// ConversationID is the Slack conversation ID (^[CDGW][A-Z0-9]+$)
	// whose freshness the row reports.
	ConversationID string

	// DisplayName is the conversation's human-readable name as resolved by
	// resolveDisplayName — the conversations.json scope entry or the server
	// database's conversations.name. Empty means unresolved: the renderer
	// falls back to the ID-only form.
	DisplayName string

	// Source names the row's provenance: "collector" for checkpoint rows,
	// "server" for slack.db rows.
	Source string

	// LastSeenTS is the greatest Slack ts observed for the conversation —
	// fixed-width seconds.microseconds, so its lexicographic max equals its
	// chronological max.
	LastSeenTS string

	// MessageCount is the exact per-conversation message total when the
	// source can derive one deterministically, nil when it cannot: the
	// collector checkpoint stores last_seen_ts and thread checkpoints but
	// no cumulative count, while the server database's count(*) is exact.
	// The pointer keeps "not derivable" (rendered "—" or omitted)
	// distinguishable from every real count value.
	MessageCount *int

	// InScope reports whether the conversation is in the current
	// conversations.json scope; false marks the row an orphan for the
	// "(not in current scope)" suffix.
	InScope bool

	// Diagnostics is empty on the happy path and carries the row's
	// degraded-state message otherwise.
	Diagnostics string
}

// resolveDisplayName returns the display name for conversation id, falling
// back through the two sources data-model.md defines for StatusRow and
// ending at the ID-only contract: the conversations.json scope entry's Name
// (scope.ByID[id].Name) first, then dbFallback — the server database's
// conversations.name — and "" when neither resolves, which tells the caller
// to render the ID alone. A nil scope is tolerated because the server
// source runs where conversations.json is absent and that absence is a
// warning, not a fatal error (contracts/cli.md §3.3). An empty name at
// either tier falls through rather than shadowing a resolvable one.
func resolveDisplayName(scope *collector.CollectionScope, id string, dbFallback string) string {
	if scope != nil {
		if entry, ok := scope.ByID[id]; ok && entry.Name != "" {
			return entry.Name
		}
	}
	return dbFallback
}

// sortStatusRowsByID sorts rows by ConversationID in place — the single
// ordering choke point behind status's deterministic output. The collector
// block's checkpoint rows and the server block's database rows both pass
// through it so every happy-path render is sorted by conversation ID
// (FR-013/FR-014; data-model.md's "per row, deterministic sorted by
// ConversationID" output shape); the server query's ORDER BY is
// defense-in-depth beneath this guarantee, not a substitute for it.
func sortStatusRowsByID(rows []StatusRow) {
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].ConversationID < rows[j].ConversationID
	})
}
