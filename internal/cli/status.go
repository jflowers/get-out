package cli

import (
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/spf13/cobra"

	// SQLite driver registration for the status server block's read-only
	// aggregate query (contracts/cli.md §3.5 pins sql.Open with mode=ro).
	// The blank import is the database/sql registration mechanism; the
	// driver is a direct dependency via pkg/store's schema (#28/#29).
	_ "modernc.org/sqlite"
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
// by pointer, and statusCore keeps its (w io.Writer) signature, so — like
// configDir — the flag value reaches it as package state rather than a
// parameter. runStatus validates the value before statusCore runs, so the
// dispatch below only ever sees "", "collector", or "server".
var statusSource string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show per-conversation freshness (read-only, always exits 0)",
	Long: `Show per-conversation collection freshness from the configured
role's sources, sorted by conversation ID.

The collector source reads collector-state.json — the same checkpoint
get-out collect writes — and prints one line per tracked conversation with
its last_seen ts and thread-checkpoint count. The server source reads the
slack.db SQLite database under the server data dir and prints one line per
conversation with its last message ts and exact message count. Display
names come from conversations.json (or the database's conversations table
on the server path); conversations outside the current scope are marked
"(not in current scope)".

On a dual-role host (a settings.json carrying both collector and server
sections) both blocks print, labeled by origin; --source collector|server
limits the report to one block. An invalid --source value fails fast with
an error naming the allowed values (exit 1). When only one role is present
the flag is ignored — that host has a single source to print either way
(contracts/cli.md §3.2).

The command is read-only with zero filesystem writes. A missing checkpoint
or database is the healthy first-run state (reported with the scope
listing, not an error); a corrupt file reports its path, the underlying
error, and a recovery hint. status always exits 0, including degraded
mode; the only non-zero exit is flag misuse, per contracts/cli.md §3.6 and
§3.8. When neither role is configured, status says so and points at
get-out init.`,
	RunE: runStatus,
}

func init() {
	statusCmd.Flags().StringVar(&statusSource, "source", "",
		"Limit the report to one source (collector or server); ignored when only one role is present")
	rootCmd.AddCommand(statusCmd)
}

// runStatus implements `get-out status`. It returns nil (exit 0) in every
// backing-store outcome — missing config directory, missing state file or
// database, and corrupt files alike: status is read-only diagnosis, and the
// 006 collector contract pins its checkpoint reporting as non-blocking. The
// hard gate for a corrupt state file lives in collect, which exits non-zero;
// status only reports. The one exception is flag misuse: an invalid
// --source value fails fast here, before any output, so cobra reports it and
// main exits 1 (FR-015; contracts/cli.md §3.6/§3.8 — the only non-zero exit
// status defines). This carries forward DR-FR-009's exit-status contract
// (Phase 0 status must never fail hard) under the role-aware report that
// superseded the Phase 0 "checkpoint unavailable" output.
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
// role-independent — it runs before statusCore's dispatch and so before
// the host's roles are known — because FR-015 states the fail-fast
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

// statusCore writes the role-aware per-conversation freshness report to w
// (T043, FR-012). Role detection is pointer presence of the optional
// settings.json sections — the same rule doctor applies — and never fatal:
// a settings load failure degrades to defaults (both pointers nil), so the
// run reports the load error and the no-role diagnostic rather than
// failing. The conversations.json scope feeds display names and in-scope
// markers for both sources; its absence is a warning, never fatal
// (contracts/cli.md §3.3). Every source outcome is a diagnostic line, never
// an error return: status always exits 0 except flag misuse, which
// validateStatusSource already rejected before this function ran.
//
// READ-ONLY INVARIANT (plan Constitution V, SC-005, FR-012): statusCore
// and everything it calls performs zero filesystem writes. No os.WriteFile,
// os.Create, os.Mkdir, or Save appears on any status path; the state file,
// the database, and the config directory are opened read-only or probed
// with Stat. The mtime-stability tests in status_test.go assert this
// contract on every source.
func statusCore(w io.Writer) {
	settingsPath := filepath.Join(configDir, "settings.json")
	result, err := config.LoadSettings(settingsPath)
	if err != nil {
		// Corrupt/unreadable settings degrade to defaults (CS-005, the
		// same rule doctor follows): the error is reported as a context
		// line and the run continues role-less, ending at the no-role
		// diagnostic below.
		fmt.Fprintf(w, "settings.json failed to load: %v\n", err)
		result = &config.LoadResult{Settings: config.DefaultSettings()}
	}
	hasCollector := result.Collector != nil
	hasServer := result.Server != nil

	// The scope (conversations.json) is loaded once for both sources:
	// display names and in-scope markers resolve against it. A load
	// failure — missing file, empty scope, corrupt JSON — is a warning
	// line, never fatal; a nil scope renders ID-only rows with every
	// conversation orphaned.
	scope := loadStatusScope(w)

	// Dispatch (contracts/cli.md §3.2/§3.3): dual-role hosts print both
	// blocks, filtered by --source; single-role hosts print their one
	// block (the flag is ignored — documented behavior); role-less hosts
	// get the init hint. Dual-role blocks carry their ── labels per §3.7,
	// whether filtered or not: "--source collector" on a dual-role host
	// selects the first labeled block, not an unlabeled report.
	switch {
	case hasCollector && hasServer:
		if statusSource == "" || statusSource == statusSourceCollector {
			statusFromCollector(w, configDir, scope, true)
		}
		if statusSource == "" || statusSource == statusSourceServer {
			statusFromServer(w, result.Server, scope, true)
		}
	case hasCollector:
		statusFromCollector(w, configDir, scope, false)
	case hasServer:
		statusFromServer(w, result.Server, scope, false)
	default:
		fmt.Fprintln(w, "no role configured — run: get-out init --role collector|server")
	}

	// Phase 0 context line retained (DR-FR-009): a missing config dir is
	// reported wrapped, never created.
	if _, err := os.Stat(configDir); err != nil {
		fmt.Fprintf(w, "configDir check: %v\n", fmt.Errorf("status context: %w", err))
	}
}

// loadStatusScope loads the conversations.json scope for display names and
// in-scope markers, reporting any failure as a warning line and returning
// nil (contracts/cli.md §3.3: absence is a warning, never fatal). The
// loader's own traversal guard covers a --config value carrying ".."
// segments, so status never probes outside the intended root here either.
func loadStatusScope(w io.Writer) *collector.CollectionScope {
	scope, err := collector.LoadCollectionScope(configDir)
	if err != nil {
		fmt.Fprintf(w, "scope: %v (display names and in-scope markers unavailable)\n", err)
		return nil
	}
	return scope
}

// statusFromCollector renders the collector-source block (T044, FR-013):
// the checkpoint collector-state.json read through the same
// collector.NewFileStateStore(configDir) resolution collect writes through,
// so the report can never disagree with what collect will actually do —
// collector.stateDir is validated and persisted by init but does not
// relocate the checkpoint in this slice, and an operator who set
// --state-dir still sees the state collect wrote at the config root.
//
// Every non-happy path is a diagnostic line, never an error return:
//
//   - a config dir NewFileStateStore rejects (for example ".." traversal
//     segments) is surfaced as the block's diagnostic, matching collect's
//     refusal to derive a state path outside the intended root, with no
//     probe;
//   - a missing state file is the healthy pre-collect state: the FR-016
//     first-run diagnostic plus the scope listing so the operator sees
//     what the first collect will track;
//   - a corrupt or unreadable state file reports the underlying
//     *StateError (which names the path) with the recovery hint, and the
//     scope listing is still attempted per contracts/cli.md §3.4.
//
// labeled is the dual-role §3.7 decision made by statusCore's dispatch:
// true prints the `── collector state ──` origin label above the block.
func statusFromCollector(w io.Writer, cfgDir string, scope *collector.CollectionScope, labeled bool) {
	if labeled {
		fmt.Fprintln(w, "── collector state ──")
	}

	store, err := collector.NewFileStateStore(cfgDir)
	if err != nil {
		fmt.Fprintf(w, "collector state: collector-state.json: %v\n", err)
		return
	}
	if _, err := os.Stat(store.Path); os.IsNotExist(err) {
		fmt.Fprintln(w, "collector state: no state yet — first get-out collect creates collector-state.json")
		writeScopeListing(w, scope, false)
		return
	}
	state, err := store.Load()
	if err != nil {
		fmt.Fprintln(w, "collector state: collector-state.json is corrupt or unreadable — inspect/fix or remove to restart; collect will re-collect")
		fmt.Fprintf(w, "  %v\n", err)
		writeScopeListing(w, scope, false)
		return
	}

	rows := make([]StatusRow, 0, len(state.Conversations))
	for id, cs := range state.Conversations {
		rows = append(rows, StatusRow{
			ConversationID: id,
			DisplayName:    resolveDisplayName(scope, id, ""),
			Source:         statusSourceCollector,
			LastSeenTS:     cs.LastSeenTS,
			Backfill:       cs.Backfill,
			ThreadCount:    len(cs.Threads),
			InScope:        scopeContains(scope, id),
		})
	}
	sortStatusRowsByID(rows)

	inScope := 0
	for _, r := range rows {
		if r.InScope {
			inScope++
		}
	}
	fmt.Fprintf(w, "collector state (%s): %d conversation(s), %d in scope\n", store.Path, len(rows), inScope)
	for _, r := range rows {
		renderStatusRow(w, r)
	}
}

// scopeContains reports whether id is in the scope's export-enabled
// conversation set (ByID membership). A nil scope has nothing in scope.
func scopeContains(scope *collector.CollectionScope, id string) bool {
	if scope == nil {
		return false
	}
	_, ok := scope.ByID[id]
	return ok
}

// writeScopeListing renders the conversations.json scope as the zero-count
// listing the first-run diagnostics carry (FR-016): one line per in-scope
// conversation so the operator sees what the next collect will track. The
// server shape appends the literal "— 0 messages" (the server row's count
// position); the collector shape lists the ID and name only — the
// checkpoint stores no cumulative count, so no count is invented (spec
// FR-013's MAY-omit rule). A nil scope lists nothing: the scope warning
// line above already explains why.
func writeScopeListing(w io.Writer, scope *collector.CollectionScope, serverShape bool) {
	if scope == nil {
		return
	}
	for _, id := range scope.IDs {
		name := scope.ByID[id].Name
		switch {
		case name != "" && serverShape:
			fmt.Fprintf(w, "  %s [%s] — 0 messages\n", id, name)
		case name != "":
			fmt.Fprintf(w, "  %s [%s]\n", id, name)
		case serverShape:
			fmt.Fprintf(w, "  %s — 0 messages\n", id)
		default:
			fmt.Fprintf(w, "  %s\n", id)
		}
	}
}

// statusFromServer renders the server-source block (T045, FR-014): the
// slack.db SQLite database under the server role's data dir. dataDir is
// the loaded ServerConfig's value — LoadSettings has already applied the
// default — with the default and tilde expansion re-applied defensively
// for direct callers, the same unset-value pattern the doctor suite
// follows. The dataDir traversal guard runs before any probe
// (validateServerDataDir, the same point-of-use rule doctor's S1/S3
// apply), so a traversing value is a diagnostic with no Stat on the path.
//
// labeled is the dual-role §3.7 decision made by statusCore's dispatch:
// true prints the `── server database ──` origin label above the block.
func statusFromServer(w io.Writer, srv *config.ServerConfig, scope *collector.CollectionScope, labeled bool) {
	if labeled {
		fmt.Fprintln(w, "── server database ──")
	}

	dataDir := srv.DataDir
	if dataDir == "" {
		dataDir = config.DefaultServerDataDir
	}
	if err := validateServerDataDir(dataDir); err != nil {
		fmt.Fprintf(w, "server database: %v\n", err)
		fmt.Fprintln(w, "  Use a server.dataDir without \"..\" segments")
		return
	}
	writeDBSummary(w, filepath.Join(expandServerDataDir(dataDir), "slack.db"), scope)
}

// writeDBSummary renders the server database block for the slack.db at
// dbPath (contracts/cli.md §3.5). The header carries the file's size and
// freshness from os.Stat; the rows come from the read-only aggregate query
// the data model pins as authoritative:
//
//	SELECT conversation_id, max(ts), count(*)
//	FROM messages WHERE deleted = 0
//	GROUP BY conversation_id ORDER BY conversation_id
//
// The query opens the database through database/sql with the modernc
// SQLite driver in mode=ro — the same read-only file: URI pkg/store builds
// (net/url keeps URI-significant path characters correctly encoded). The
// store package's View surface is the allowlist-gated MCP serving path and
// exposes no aggregate query, so status's single operator diagnostic query
// goes through database/sql directly, exactly as §3.5 prescribes; a
// database that cannot be opened or queried — wrong schema version, WAL
// needing recovery, not a database at all — is the corrupt/unusable
// diagnostic with the path, error, and recovery hint, never an error
// return.
func writeDBSummary(w io.Writer, dbPath string, scope *collector.CollectionScope) {
	info, err := os.Stat(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(w, "server database: no database yet — run ingest + SQLite build")
			writeScopeListing(w, scope, true)
			return
		}
		fmt.Fprintf(w, "server database: %s unreadable — inspect database or rebuild from ingest raw/\n", dbPath)
		fmt.Fprintf(w, "  %v\n", err)
		return
	}

	db, err := sql.Open("sqlite", readOnlyDBURI(dbPath))
	if err != nil {
		fmt.Fprintf(w, "server database: %s is not a usable database — inspect database or rebuild from ingest raw/\n", dbPath)
		fmt.Fprintf(w, "  %v\n", err)
		return
	}
	defer db.Close()

	// DB conversation names: the display-name tier below conversations.json
	// (data-model.md StatusRow). Loaded before the aggregate so a name-table
	// failure falls into the same unusable-database diagnostic.
	dbNames, agg, err := queryStatusRows(db)
	if err != nil {
		fmt.Fprintf(w, "server database: %s is not a usable database — inspect database or rebuild from ingest raw/\n", dbPath)
		fmt.Fprintf(w, "  %v\n", err)
		return
	}

	rows := make([]StatusRow, 0, len(agg))
	for _, a := range agg {
		rows = append(rows, StatusRow{
			ConversationID: a.conversationID,
			DisplayName:    resolveDisplayName(scope, a.conversationID, dbNames[a.conversationID]),
			Source:         statusSourceServer,
			LastSeenTS:     a.lastTS,
			MessageCount:   &a.messageCount,
			InScope:        scopeContains(scope, a.conversationID),
		})
	}
	sortStatusRowsByID(rows)

	fmt.Fprintf(w, "server database (%s — %d bytes, fresh %.1fh ago): %d conversation(s)\n",
		dbPath, info.Size(), time.Since(info.ModTime()).Hours(), len(rows))
	for _, r := range rows {
		renderStatusRow(w, r)
	}
}

// statusAggregate is one server-query row: the per-conversation greatest
// ts and exact message count the aggregate SELECT produces.
type statusAggregate struct {
	conversationID string
	lastTS         string
	messageCount   int
}

// queryStatusRows runs the data-model-authoritative aggregate (deleted
// tombstones excluded, the same predicate every store read composes) plus
// the conversations name table, against the read-only connection db.
func queryStatusRows(db *sql.DB) (map[string]string, []statusAggregate, error) {
	aggRows, err := db.Query(`SELECT conversation_id, max(ts) AS last_ts, count(*) AS msg_count
FROM messages
WHERE deleted = 0
GROUP BY conversation_id
ORDER BY conversation_id`)
	if err != nil {
		return nil, nil, err
	}
	defer aggRows.Close()

	var agg []statusAggregate
	for aggRows.Next() {
		var a statusAggregate
		if err := aggRows.Scan(&a.conversationID, &a.lastTS, &a.messageCount); err != nil {
			return nil, nil, err
		}
		agg = append(agg, a)
	}
	if err := aggRows.Err(); err != nil {
		return nil, nil, err
	}

	nameRows, err := db.Query(`SELECT id, name FROM conversations`)
	if err != nil {
		return nil, nil, err
	}
	defer nameRows.Close()

	names := make(map[string]string)
	for nameRows.Next() {
		var id, name string
		if err := nameRows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		names[id] = name
	}
	if err := nameRows.Err(); err != nil {
		return nil, nil, err
	}
	return names, agg, nil
}

// readOnlyDBURI renders path as a SQLite file: URI restricted to mode=ro —
// the same construction pkg/store's read-only open uses (net/url keeps
// URI-significant path characters correctly percent-encoded; SQLite's own
// URI parser honors the mode=ro keyword and opens read-only regardless of
// the driver's flags).
func readOnlyDBURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
}

// renderStatusRow writes one StatusRow in its source's line shape
// (contracts/cli.md §3.7): two leading spaces, the conversation ID, the
// display name in brackets when resolved, the "(not in current scope)"
// marker when orphaned, then the source-specific freshness fields —
// `last_seen {ts}` plus `({n} thread checkpoints)` when the checkpoint has
// threads on the collector path (or, while the first walk is unfinished,
// the range collected so far or a note that none is saved),
// `last {ts} — {count} messages` on the server path (count omitted when not derivable rather than invented).
func renderStatusRow(w io.Writer, row StatusRow) {
	line := "  " + row.ConversationID
	if row.DisplayName != "" {
		line += fmt.Sprintf(" [%s]", row.DisplayName)
	}
	if !row.InScope {
		line += " (not in current scope)"
	}
	if row.Source == statusSourceServer {
		if row.MessageCount != nil {
			line += fmt.Sprintf(" last %s — %d messages", row.LastSeenTS, *row.MessageCount)
		} else {
			line += fmt.Sprintf(" last %s", row.LastSeenTS)
		}
	} else {
		if row.Backfill != nil {
			line += fmt.Sprintf(" first walk in progress: collected %s back to %s", row.Backfill.NewestTS, row.Backfill.OldestTS)
		} else if row.LastSeenTS == "" {
			line += " first walk in progress: no saved range, the next run starts over"
		} else {
			line += fmt.Sprintf(" last_seen %s", row.LastSeenTS)
		}
		if row.ThreadCount > 0 {
			line += fmt.Sprintf(" (%d thread checkpoints)", row.ThreadCount)
		}
	}
	fmt.Fprintln(w, line)
}

// StatusRow is one conversation's freshness line — the shared row model both
// status sources derive and render (data-model.md, StatusRow). The collector
// source builds rows from collector-state.json, where ConversationState's
// LastSeenTS is the ground truth and no cumulative message count is stored
// (MessageCount stays nil, spec FR-013; ThreadCount renders the
// thread-checkpoint annotation spec FR-013's MAY clause allows); the server
// source builds rows from the slack.db aggregate query, where max(ts) and
// count(*) are exact (MessageCount is non-nil, spec FR-014; ThreadCount is
// zero — the server path has no thread-checkpoint annotation). Whatever the
// source, rows pass through sortStatusRowsByID before rendering so a given
// state file or database always produces identical output.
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

	// Backfill is the range a first walk has collected so far, nil once the
	// walk completed and always nil on the server path.
	Backfill *collector.BackfillState

	// MessageCount is the exact per-conversation message total when the
	// source can derive one deterministically, nil when it cannot: the
	// collector checkpoint stores last_seen_ts and thread checkpoints but
	// no cumulative count, while the server database's count(*) is exact.
	// The pointer keeps "not derivable" (rendered "—" or omitted)
	// distinguishable from every real count value.
	MessageCount *int

	// ThreadCount is the collector checkpoint's open-thread count
	// (len(ConversationState.Threads)), rendered as the "(N thread
	// checkpoints)" annotation. Zero renders nothing — the server path
	// leaves it zero and its renderer never consults it.
	ThreadCount int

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
// defense-in-depth beneath this guarantee, not a substitute for it. The
// sort is O(N log N) with no raw/ scan beneath it, keeping the
// SC-004/SC-005 200-conversation budget well under its bound.
func sortStatusRowsByID(rows []StatusRow) {
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].ConversationID < rows[j].ConversationID
	})
}
