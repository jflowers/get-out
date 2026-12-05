package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// collectCmd implements `get-out collect [--config <dir>]` (T041,
// specs/006-collector-incremental-streaming). T042 wires the command into the
// binary: root.go's init registers it on rootCmd, and the root command's Long
// help names it. This file defines the command and its run logic, which
// collect_test.go exercises directly.
var collectCmd = &cobra.Command{
	Use:   "collect",
	Short: "Run one incremental collection pass over the export-enabled scope",
	Long: `Run one incremental collection pass over every conversation conversations.json
marks export enabled, in sorted ID order.

The command loads the scope from <configDir>/conversations.json, extracts Slack
credentials from the existing browser session via the Chrome DevTools Protocol
(--chrome-port), streams history pages, thread replies, and user profiles
through the collector, and appends raw records to the local raw/ tree under the
config directory (raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl, 0600 files,
0700 directories). The checkpoint at <configDir>/collector-state.json advances
atomically only when something was collected; an empty re-run leaves it
byte-equal.

Output is one summary line per conversation plus users and totals lines, each
prefixed "collect:"; a failed conversation's line goes to stderr. The exit code
is 0 on success or partial success (at least one conversation succeeded), and
non-zero when the scope is missing, the state file is corrupt, the run aborted
on an authentication failure, the checkpoint could not be saved, or every
conversation failed.`,
	RunE: runCollect,
}

// runCollect implements `get-out collect`: it binds the command's streams,
// the resolved --config value, and the production browser wiring to
// collectRun. The cobra layer stays thin so every behavior below it is
// testable with the injected wiring seam.
func runCollect(cmd *cobra.Command, args []string) error {
	return collectRun(cmd.Context(), os.Stdout, os.Stderr, configDir, wireBrowserClient)
}

// collectClient is what the wiring seam yields for one run: the Slack API
// surface the collector fetches through, and the workspace identity its
// credentials belong to. It exists so collectRun's dependency on the browser
// session is a single injected function — the production wiring in
// wireBrowserClient and the fake wiring in collect_test.go are
// interchangeable (convention pack dependency injection: the one external
// resource the command cannot construct in a test is behind an interface-
// shaped seam without introducing a registry or global state).
type collectClient struct {
	// client is the collector.SlackClient the run fetches through — in
	// production the *slackapi.Client WireSlackClient builds; in tests the
	// collector package's FakeSlackClient.
	client collector.SlackClient

	// teamID is the workspace identity the credentials were extracted for.
	// It becomes the raw tree's team path segment; collector.New validates
	// it against the rawrecord safe-ID charset before any path derivation.
	teamID string
}

// collectWireFunc extracts the Slack client and workspace identity a run
// fetches with. Credentials are extracted before the collector is constructed
// (FR-001): a connection or extraction failure returns an error here and a
// run never starts, so the seam is a pre-run step collectRun fails fast on.
type collectWireFunc func(ctx context.Context) (collectClient, error)

// wireBrowserClient is the production wiring: it attaches to the Chrome debug
// port --chrome-port selected (chrome.DefaultConfig's 30-second timeout is
// kept) and hands the session to collector.WireSlackClient, which extracts
// the xoxc token and d cookie from the Slack tab and builds the browser-mode
// *slackapi.Client behind the shared rate limiter (FR-001, FR-002, FR-016).
// The credentials stay sealed inside the client; this function only passes
// the client and the observed TeamID on.
func wireBrowserClient(ctx context.Context) (collectClient, error) {
	cfg := chrome.DefaultConfig()
	cfg.DebugPort = chromePort
	wire, err := collector.WireSlackClient(ctx, cfg)
	if err != nil {
		return collectClient{}, err
	}
	return collectClient{client: wire.Client, teamID: wire.TeamID}, nil
}

// collectRun orchestrates one `get-out collect` invocation (T041): load the
// scope, print the in-scope count, extract credentials, construct the local
// raw-tree emitter and the Collector, run it, print the per-conversation
// summary, and decide the exit. out receives the summary lines; errW receives
// a failed conversation's line. cfgDir is the resolved --config value — empty
// means the config package default, which the loaders themselves resolve.
//
// The step order is the task text's order: the scope loads first, so a
// missing or empty conversations.json fails fast naming the file before any
// browser or Slack interaction (US-5 acceptance scenario 3), and credential
// extraction precedes collector construction, so an auth failure never starts
// a run (FR-001).
func collectRun(ctx context.Context, out, errW io.Writer, cfgDir string, wire collectWireFunc) error {
	scope, err := collector.LoadCollectionScope(cfgDir)
	if err != nil {
		return fmt.Errorf("collect: %w", err)
	}
	fmt.Fprintf(out, "collect: %d conversation(s) in scope\n", len(scope.IDs))

	client, err := wire(ctx)
	if err != nil {
		return fmt.Errorf("collect: %w", err)
	}

	emitter, err := newRawTreeEmitter(cfgDir)
	if err != nil {
		return fmt.Errorf("collect: %w", err)
	}

	c, err := collector.New(collector.Options{
		ConfigDir: cfgDir,
		Client:    client.client,
		Scope:     *scope,
		Emitter:   emitter,
		TeamID:    client.teamID,
		// Redactor is nil: the #22 redaction pipeline is unconfigured, so
		// records emit unredacted (FR-011's documented nil behavior).
		//
		// UserEmitter is nil: the local user-snapshot destination is TBD
		// pending #24's ingest target (data-model.md, User handling), so
		// the refresh still fetches and counts profiles but has nowhere
		// to send snapshots — wiring one now would invent the on-disk
		// user format that change owns.
	})
	if err != nil {
		return fmt.Errorf("collect: %w", err)
	}

	summary, runErr := c.Run(ctx)
	if summary != nil {
		formatCollectSummary(out, errW, scope, summary)
	}
	return collectExitError(summary, runErr)
}

// rawTreeEmitter is the local RecordEmitter the collect command wires (T041):
// until #24's ingest receiver lands, a raw/ tree writer satisfies the emitter
// contract (data-model.md, RecordEmitter) by appending each record as one JSON
// line to <configDir>/raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl per the
// rawrecord layout. The zero value is not usable; construct it with
// newRawTreeEmitter.
type rawTreeEmitter struct {
	// root is the archive root RecordPath's relative paths resolve against:
	// the config directory, the same root collector-state.json lives under
	// (the spec's Clarifications fix the raw tree under the config root).
	root string
}

// The assertion pins the emitter to the collector's transport seam at compile
// time, the same pattern pkg/collector uses for its production and fake
// implementations.
var _ collector.RecordEmitter = (*rawTreeEmitter)(nil)

// newRawTreeEmitter returns a rawTreeEmitter rooted at configDir. The root
// resolution mirrors pkg/collector's NewFileStateStore and
// LoadCollectionScope: an empty configDir resolves to
// config.DefaultConfigDir(), and a value containing ".." traversal segments is
// rejected outright rather than cleaned away, so a --config value cannot move
// the raw tree outside the intended root (research.md, Path and temp-file
// safety).
func newRawTreeEmitter(configDir string) (*rawTreeEmitter, error) {
	dir := configDir
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	if hasTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	return &rawTreeEmitter{root: filepath.Clean(dir)}, nil
}

// Emit appends r to its day file as one newline-terminated JSON line
// (RecordEmitter). The on-disk path is rawrecord.RecordPath's: its validation
// of the team and conversation segments against the safe-ID charset before
// any component is joined is the data-model's emitter MUST ("validate the
// team segment ... before path derivation"), satisfied by delegating
// derivation to the layout package that owns the rule. Day files are created
// with rawrecord.FilePerm (0600) and directories with rawrecord.DirPerm
// (0700), the layout contract's exported constants.
//
// Before any directory is created or file opened, every component of the
// day file's path below the config root is checked with os.Lstat and a
// symbolic link anywhere on that chain is refused: MkdirAll and OpenFile
// both follow links, so a planted symlink inside the raw tree would
// otherwise redirect appends outside the config root (SC-004, the same
// boundary the state store's Load/Save enforce on collector-state.json).
//
// The write is one f.Write of line+"\n" on a file opened
// O_APPEND|O_CREATE|O_WRONLY: the raw-record layout requires appends to be a
// single write() with O_APPEND — atomic on local filesystems, and
// temp-file-plus-rename is explicitly not valid for append-only day files —
// with every line, the final one included, terminated by a single \n. Emit
// errors are per-conversation failures (FR-013): the collector records them
// on that conversation's result and its checkpoint does not advance.
//
// ctx is the transport seam's parameter — #24's receiver will bound its HTTP
// request with it. A local one-line append is bounded by construction, and
// the collector owns interruption discipline at its page boundaries, so this
// implementation deliberately adds no second cancellation point.
func (e *rawTreeEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r == nil {
		return errors.New("collect: emitting record: record is nil")
	}
	rel, err := rawrecord.RecordPath(r)
	if err != nil {
		return fmt.Errorf("collect: deriving the record's day-file path: %w", err)
	}
	path := filepath.Join(e.root, rel)
	if err := rejectSymlinkComponents(e.root, path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), rawrecord.DirPerm); err != nil {
		return fmt.Errorf("collect: creating the day-file directory for %s: %w", rel, err)
	}
	line, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("collect: encoding the record for %s: %w", rel, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		return fmt.Errorf("collect: opening day file %s: %w", path, err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close() // best effort — the append failure being reported outranks it
		return fmt.Errorf("collect: appending the record to %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("collect: closing day file %s: %w", path, err)
	}
	return nil
}

// hasTraversalSegments reports whether any segment of p is exactly "..": the
// same path-safety rule pkg/collector's scope and state loaders apply at their
// boundaries (their unexported containsTraversalSegments). It is restated here
// because that helper is unexported and this package owns the raw tree's root
// resolution; the rule, not a shared implementation, is the contract.
func hasTraversalSegments(p string) bool {
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// rejectSymlinkComponents reports an error when any component of path below
// root is a symbolic link. MkdirAll and OpenFile both follow symlinks, so
// without this walk a link planted anywhere inside the raw tree — an
// intermediate team or day directory, or the day file itself — would redirect
// the emitter's appends outside the config root (SC-004). Components that do
// not exist yet are fine: they are created by the caller after this check.
// The config root itself is deliberately not checked: a user who points
// --config at a symlinked directory chose that root, exactly as the state
// store's constructor allows.
func rejectSymlinkComponents(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("collect: resolving %s against the raw tree root: %w", path, err)
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		info, statErr := os.Lstat(cur)
		if statErr != nil {
			// The walk acts only on positive symlink evidence; every
			// other condition on the path — a component that does not
			// exist yet, a file where a directory belongs, permission
			// trouble — is surfaced by the caller's own MkdirAll or
			// OpenFile with its natural error, which this check must
			// not shadow or duplicate.
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("collect: %s is a symbolic link: the raw tree must stay inside the config root", cur)
		}
	}
	return nil
}

// formatCollectSummary writes one run's summary in the quickstart.md line
// format (T041's print contract): one line per in-scope conversation, a users
// line, and a totals line, each prefixed "collect:". Successful conversations
// go to out; a failed conversation's line goes to errW, so the launchd log
// and a terminal both keep normal progress on stdout and failures on stderr
// (contracts/collector.md CLI contract: "Prints a per-conversation summary to
// stdout/stderr").
//
// The two quickstart shapes are the format contract and are matched verbatim.
// A conversation that emitted records renders its configured name and all
// three counts:
//
//	collect: C012ABC34 [DM Jane Doe] — 18 pages, 3421 messages, 14 threads
//
// An empty one renders its counts and the no-new-data marker, without the
// name bracket:
//
//	collect: C012ABC34 — 0 pages, 0 messages (no new data)
//
// Counts are the summary's actual values: PagesStreamed counts every history
// page consumed, empty terminal pages included, so a re-run that paged past an
// unchanged conversation reports the pages it streamed. A failed conversation
// has no quickstart shape; this command renders its configured name and the
// conversation's error:
//
//	collect: C012ABC34 [DM Jane Doe] — failed: <error>
//
// User-refresh failures are deliberately not re-printed here: the spec leaves
// their surfacing open (#24 owns the user path), and re-printing summary.Err
// would duplicate every conversation line already emitted above.
func formatCollectSummary(out, errW io.Writer, scope *collector.CollectionScope, summary *collector.RunSummary) {
	for _, result := range summary.Conversations {
		switch {
		case result.Err != nil:
			fmt.Fprintf(errW, "collect: %s%s — failed: %v\n",
				result.ConversationID, conversationNameSuffix(scope, result.ConversationID), result.Err)
		case result.MessagesEmitted == 0:
			fmt.Fprintf(out, "collect: %s — %d pages, %d messages (no new data)\n",
				result.ConversationID, result.PagesStreamed, result.MessagesEmitted)
		default:
			fmt.Fprintf(out, "collect: %s%s — %d pages, %d messages, %d threads\n",
				result.ConversationID, conversationNameSuffix(scope, result.ConversationID),
				result.PagesStreamed, result.MessagesEmitted, result.ThreadsFetched)
		}
	}
	fmt.Fprintf(out, "collect: users refreshed: %d checked, %d updated\n", summary.UsersChecked, summary.UsersEmitted)
	fmt.Fprintf(out, "collect: run complete — %d records, %s\n", totalRecords(summary), stateChangePhrase(summary.StateAdvanced))
}

// conversationNameSuffix renders the " [<name>]" segment of a summary line
// from id's conversations.json entry — the configured Name, the metadata
// CollectionScope.ByID carries for exactly this output. An unconfigured name
// renders nothing rather than an empty bracket.
func conversationNameSuffix(scope *collector.CollectionScope, id string) string {
	name := scope.ByID[id].Name
	if name == "" {
		return ""
	}
	return " [" + name + "]"
}

// totalRecords sums the run's emitted records — the count the totals line
// reports: one per MessageRecord, including thread replies, edit revisions,
// and deletion tombstones (ConversationResult.MessagesEmitted).
func totalRecords(summary *collector.RunSummary) int {
	total := 0
	for _, result := range summary.Conversations {
		total += result.MessagesEmitted
	}
	return total
}

// stateChangePhrase renders the totals line's state clause: "state advanced"
// when any checkpoint moved — which is also the only case in which the run
// saved — and "no state change" when the run was empty in the SC-002 sense or
// aborted with every advancement discarded.
func stateChangePhrase(advanced bool) string {
	if advanced {
		return "state advanced"
	}
	return "no state change"
}

// collectExitError decides the error — and so the process exit code — for a
// completed collect run (T041's exit contract). The command exits 0 on full
// success, partial success (at least one conversation succeeded), and fully
// empty runs; it exits non-zero exactly when:
//
//   - the scope failed to load — "scope is missing": the caller's
//     LoadCollectionScope error, returned before collectRun reaches this
//     function;
//   - Run returned a nil summary — "state is corrupt": a state pre-check
//     failure (corrupt or unreadable checkpoint, store resolution, host
//     resolution) that failed the run before any conversation was fetched;
//   - Run returned an error alongside its summary: an authentication abort
//     (the RunSummary contract's documented non-zero case) or a failed
//     checkpoint save. Both mean the run did not complete its contract, and
//     exiting 0 on a failed save would tell launchd the run succeeded while
//     the checkpoints silently did not persist;
//   - every conversation failed — "every conversation failed".
//
// The task text names the scope, corrupt-state, and total-failure cases; the
// RunSummary contract adds the authentication abort, and the save failure is
// the same run-did-not-complete class. All are conditions a scheduled run's
// operator must see in the exit status.
func collectExitError(summary *collector.RunSummary, runErr error) error {
	if runErr != nil {
		return fmt.Errorf("collect: %w", runErr)
	}
	if summary == nil {
		return errors.New("collect: run produced no summary")
	}
	if allConversationsFailed(summary) {
		if summary.Err != nil {
			return fmt.Errorf("collect: every conversation failed: %w", summary.Err)
		}
		return errors.New("collect: every conversation failed")
	}
	return nil
}

// allConversationsFailed reports whether summary carries at least one
// conversation result and every one of them failed. An empty result slice —
// impossible for a valid scope, which guarantees one result per in-scope ID —
// reports false: the pre-run failures that could cause that shape surface
// through the run error instead.
func allConversationsFailed(summary *collector.RunSummary) bool {
	if len(summary.Conversations) == 0 {
		return false
	}
	for _, result := range summary.Conversations {
		if result.Err == nil {
			return false
		}
	}
	return true
}
