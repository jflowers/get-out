package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show export status (Phase 0: checkpoint unavailable)",
	Long: `Show export status. In Drive removal Phase 0, checkpoint is unavailable
(resume via JSONL in #20-#27). This command reports that state deterministically
with zero filesystem writes.`,
	RunE: runStatus,
}

func init() {
	rootCmd.AddCommand(statusCmd)
}

// runStatus implements `get-out status`. It intentionally returns nil (exit 0)
// even when the config directory is missing or unreadable: DR-FR-009 Scenario 2
// requires exit status 0 for the deterministic Phase 0 "checkpoint unavailable"
// output. The degraded-mode configDir problem is surfaced as a warning line
// (wrapped with "status context:") rather than a non-zero exit — Phase 0 status
// is read-only and must never fail hard on a missing config directory.
func runStatus(cmd *cobra.Command, args []string) error {
	statusCore(os.Stdout)
	return nil
}

// statusCore writes the deterministic Phase 0 status to w with zero writes.
// The configDir check is read-only (os.Stat); its error, if any, is printed
// with a "status context:" wrap per DR-FR-009's I/O-error scenario.
func statusCore(w io.Writer) {
	fmt.Fprintln(w, "checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)")
	if _, err := os.Stat(configDir); err != nil {
		fmt.Fprintf(w, "configDir check: %v\n", fmt.Errorf("status context: %w", err))
	}
}
