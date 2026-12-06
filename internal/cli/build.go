package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/config"
)

// Build-trigger defaults (build-trigger FR-002/FR-005): the debounce
// window coalesces post-ingest batches before an incremental build
// fires; the lock timeout bounds how long a build waits on the lock
// another build holds.
const (
	defaultBuildDebounce    = 30 * time.Second
	defaultBuildLockTimeout = 5 * time.Second
)

// buildFlags holds `get-out build`'s flag values (task 4.3a). The zero
// value is never used: newBuildCmd binds every flag default.
type buildFlags struct {
	rawRoot       string
	db            string
	incremental   bool
	watch         bool
	watchInterval string

	// Out receives the operator summary lines; Err receives warnings.
	// newBuildCmd binds the real streams; tests inject buffers. nil is
	// nil-guarded in runBuild to the real streams so direct struct use
	// keeps printing.
	Out io.Writer
	Err io.Writer
}

// newBuildCmd builds `get-out build` (build-trigger FR-002/FR-004/
// FR-005): a thin cobra command that collects flags and delegates to
// runBuild, which wires the pkg/build library onto resolved paths. The
// CLI layer owns argument parsing, settings loading, and signal
// policy; the package owns the walk/apply/swap mechanics.
func newBuildCmd() *cobra.Command {
	flags := &buildFlags{Out: os.Stdout, Err: os.Stderr}

	cmd := &cobra.Command{
		Use:   "build",
		Short: "Rebuild slack.db from the raw JSONL archive",
		Long: `Rebuild slack.db from the raw JSONL archive.

By default the command runs a full rebuild: every day file under the raw
tree is applied into a temporary database that atomically replaces the
target slack.db on success. With --incremental, only day files changed
since the last build — per the fingerprint sidecar — are applied; a
missing or stale sidecar falls back to a full rebuild.

With --watch the command keeps running, applying periodic incremental
passes every --watch-interval (default 5m, minimum 10s).

Paths: --raw-root and --db default under the archive root, which
resolves as settings server.dataDir > GET_OUT_ARCHIVE_ROOT > ~/.get-out.

Locking: builds serialize on a lock file next to the target database.
When another build holds the lock past the wait timeout, this command
exits non-zero naming the lock file and the holding PID.

Signals: a one-shot build keeps the default SIGINT disposition — the
process terminates mid-pass, and a half-built temp database is never
swapped in. Under --watch, SIGINT triggers a graceful exit 0 after a
bounded 10s drain; a stuck transaction is force-rolled-back with a
warning naming the file.

Exit status: 0 on success, non-zero on structural failure.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBuild(flags)
		},
	}

	cmd.Flags().StringVar(&flags.rawRoot, "raw-root", "",
		"Raw JSONL tree root (default: <archiveRoot>/raw)")
	cmd.Flags().StringVar(&flags.db, "db", "",
		"Target SQLite database path (default: <archiveRoot>/slack.db)")
	cmd.Flags().BoolVar(&flags.incremental, "incremental", false,
		"Apply only changed day files from the fingerprint sidecar instead of a full rebuild")
	cmd.Flags().BoolVar(&flags.watch, "watch", false,
		"Keep running: periodic incremental passes (see --watch-interval)")
	cmd.Flags().StringVar(&flags.watchInterval, "watch-interval", "5m",
		"Watch interval as a Go duration string (minimum 10s)")

	return cmd
}

// runBuild resolves settings, paths, metadata, and the lock timeout,
// then dispatches to watch mode or one locked one-shot pass.
func runBuild(flags *buildFlags) error {
	// AP-003 testable-CLI seam: a nil writer (a directly constructed
	// buildFlags) falls back to the real streams, so every print below
	// routes through out/errOut and tests capture output with buffers.
	out, errOut := flags.Out, flags.Err
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	settingsPath := filepath.Join(resolveConfigDir(configDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		return fmt.Errorf("build: loading settings: %w", err)
	}

	// ResolvePaths wraps its own errors (they name the rejected path).
	paths, err := build.ResolvePaths(build.PathOptions{
		RawRoot:  flags.rawRoot,
		DB:       flags.db,
		Settings: res.Settings,
	})
	if err != nil {
		return err
	}

	metadata, err := build.NewArchiveMetadata(paths.ArchiveRoot)
	if err != nil {
		return fmt.Errorf("build: %w", err)
	}

	lockTimeout, err := resolveBuildLockTimeout(res.Settings)
	if err != nil {
		return err
	}

	if flags.watch {
		interval, err := time.ParseDuration(flags.watchInterval)
		if err != nil {
			return fmt.Errorf("build: --watch-interval %q: %w", flags.watchInterval, err)
		}
		// NotifyContext is watch-only by design: a one-shot build lets
		// the default SIGINT disposition terminate the process
		// mid-pass (the half-built temp DB is never swapped), whereas
		// a cancellable context would swallow Ctrl+C until the pass
		// finished. Watch mode needs cancellation so RunWatch can
		// drain and exit 0 on SIGINT.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return build.RunWatch(ctx, build.WatchOptions{
			Interval: interval,
			RawRoot:  paths.RawRoot,
			DB:       paths.DB,
			LockWait: lockTimeout,
			Metadata: metadata,
		})
	}

	return runBuildOnce(flags, paths, metadata, lockTimeout, out, errOut)
}

// runBuildOnce runs a single one-shot pass — full or incremental —
// under the build lock and prints the summary to out and warnings to
// errOut.
func runBuildOnce(flags *buildFlags, paths *build.PathResult, metadata build.MetadataResolver, lockTimeout time.Duration, out, errOut io.Writer) error {
	// AcquireLock's contended-timeout error already names the lock
	// file and the holding PID.
	lock, err := build.AcquireLock(build.LockOptions{
		DB:      paths.DB,
		Timeout: lockTimeout,
	})
	if err != nil {
		return err
	}
	// By the time Release executes, the atomic swap has already
	// happened, so a Release failure only degrades to a stale lock —
	// warn, don't fail.
	defer func() {
		if err := lock.Release(); err != nil {
			fmt.Fprintf(errOut, "build: releasing lock: %v\n", err)
		}
	}()

	if flags.incremental {
		result, err := build.Incremental(build.IncrementalOptions{
			RawRoot:  paths.RawRoot,
			DB:       paths.DB,
			Metadata: metadata,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "build: incremental apply complete: %d day files, %d records, %d conversations, %d users → %s\n",
			result.Walk.DayFiles, result.Walk.Records, result.Conversations, result.Users, paths.DB)
		if result.Fallback {
			fmt.Fprintln(out, "build: fingerprint sidecar missing or stale — fell back to full rebuild")
		}
		printBuildWalkNotes(result.Walk, out)
		return nil
	}

	result, err := build.Full(build.FullOptions{
		RawRoot:  paths.RawRoot,
		DB:       paths.DB,
		Metadata: metadata,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "build: full rebuild complete: %d day files, %d records, %d conversations, %d users → %s\n",
		result.Walk.DayFiles, result.Walk.Records, result.Conversations, result.Users, paths.DB)
	printBuildWalkNotes(result.Walk, out)
	return nil
}

// printBuildWalkNotes reports a walk's non-zero skip counters to out so
// the operator sees what the rebuild did not apply.
func printBuildWalkNotes(walk build.WalkResult, out io.Writer) {
	if walk.RejectedLines > 0 {
		fmt.Fprintf(out, "build: %d rejected lines skipped validation\n", walk.RejectedLines)
	}
	if walk.SkippedSymlinks > 0 {
		fmt.Fprintf(out, "build: %d symlinks skipped\n", walk.SkippedSymlinks)
	}
}

// resolveBuildDebounce resolves the post-ingest debounce window: an
// explicit --build-debounce flag wins, then settings build.debounceInterval,
// then the 30s default (build-trigger FR-002).
func resolveBuildDebounce(flagVal string, settings *config.Settings) (time.Duration, error) {
	val := flagVal
	if val == "" && settings != nil && settings.Build != nil {
		val = settings.Build.DebounceInterval
	}
	if val == "" {
		return defaultBuildDebounce, nil
	}
	return parseBuildDuration(val)
}

// resolveBuildLockTimeout resolves the build lock wait: settings
// build.lockTimeout, else the 5s default (FR-005's manual-path floor).
func resolveBuildLockTimeout(settings *config.Settings) (time.Duration, error) {
	val := ""
	if settings != nil && settings.Build != nil {
		val = settings.Build.LockTimeout
	}
	if val == "" {
		return defaultBuildLockTimeout, nil
	}
	return parseBuildDuration(val)
}

// parseBuildDuration parses a build-trigger duration string, rejecting
// non-positive values; the error names the offending value.
func parseBuildDuration(val string) (time.Duration, error) {
	d, err := time.ParseDuration(val)
	if err != nil {
		return 0, fmt.Errorf("build: %q: %w", val, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("build: %q: must be positive", val)
	}
	return d, nil
}
