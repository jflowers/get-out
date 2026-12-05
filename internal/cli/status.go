package cli

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/spf13/cobra"
)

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
(missing or unreadable config directory).`,
	RunE: runStatus,
}

func init() {
	rootCmd.AddCommand(statusCmd)
}

// runStatus implements `get-out status`. It intentionally returns nil (exit 0)
// in every outcome — missing config directory, missing state file, and corrupt
// state file alike: status is read-only diagnosis, and the 006 collector
// contract pins its checkpoint reporting as non-blocking. The hard gate for a
// corrupt state file lives in collect, which exits non-zero; status only
// reports. This carries forward DR-FR-009's exit-status contract (Phase 0
// status must never fail hard) under the 006 checkpoint summary that
// superseded the Phase 0 "checkpoint unavailable" output.
func runStatus(cmd *cobra.Command, args []string) error {
	statusCore(os.Stdout)
	return nil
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
