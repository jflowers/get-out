package cli

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	// SQLite driver registration, mirroring status.go's blank import so
	// createStatusDB's sql.Open("sqlite", …) resolves independently of
	// status.go's own registration surviving future refactors.
	_ "modernc.org/sqlite"
)

// The 007 status contract's deterministic diagnostic and block lines
// (contracts/cli.md §3.4–§3.7). Tests assert these exact strings so a
// wording drift in status.go fails loudly here instead of silently
// diverging from the spec.
const (
	wantNoStateLine  = "collector state: no state yet — first get-out collect creates collector-state.json"
	wantCorruptLine  = "collector state: collector-state.json is corrupt or unreadable — inspect/fix or remove to restart; collect will re-collect"
	wantNoDBLine     = "server database: no database yet — run ingest + SQLite build"
	wantUnusableDB   = "is not a usable database — inspect database or rebuild from ingest raw/"
	wantNoRoleLine   = "no role configured — run: get-out init --role collector|server"
	wantCollectorLbl = "── collector state ──"
	wantServerLbl    = "── server database ──"
)

// withConfigDir points the package-level configDir at dir for the duration of
// the test and restores the original value afterwards. Tests using it MUST NOT
// call t.Parallel (sequential tests never run concurrently with other tests).
func withConfigDir(t *testing.T, dir string) {
	t.Helper()
	orig := configDir
	configDir = dir
	t.Cleanup(func() { configDir = orig })
}

// withStatusSource points the package-level --source flag value at src for
// the duration of the test and restores "" afterwards. Same sequentiality
// rule as withConfigDir: statusSource is package state shared with cobra's
// flag binding.
func withStatusSource(t *testing.T, src string) {
	t.Helper()
	orig := statusSource
	statusSource = src
	t.Cleanup(func() { statusSource = orig })
}

// dirEntryNames returns the sorted names of dir's direct children. Used to
// prove statusCore performs zero filesystem writes (a stray -wal/-shm file
// beside slack.db would surface here too).
func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) error: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// writeStateFile writes content to <dir>/collector-state.json and returns the
// path, failing the test on I/O error.
func writeStateFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "collector-state.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("os.WriteFile(collector-state.json) error: %v", err)
	}
	return path
}

// writeSettingsJSON writes raw settings.json content into dir.
func writeSettingsJSON(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(content), 0600); err != nil {
		t.Fatalf("os.WriteFile(settings.json) error: %v", err)
	}
}

// writeScopeFile writes raw conversations.json content into dir.
func writeScopeFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte(content), 0600); err != nil {
		t.Fatalf("os.WriteFile(conversations.json) error: %v", err)
	}
}

// twoConvScope is the standard two-conversation scope fixture: C012ABC34
// ("eng") and G098WXYZ1 ("design"), both export-enabled. IDs are valid per
// ^[CDGW][A-Z0-9]+$; names satisfy conversations.json's name-required rule.
const twoConvScope = `{"conversations":[` +
	`{"id":"C012ABC34","name":"eng","type":"channel","export":true},` +
	`{"id":"G098WXYZ1","name":"design","type":"channel","export":true}]}`

// collectorSettings is the minimal valid collector-role settings.json: the
// section's presence activates the role, and every field left empty is valid
// (CC-FR-001 — LoadSettings applies defaults before validating).
const collectorSettings = `{"collector": {}}`

// serverSettings returns the minimal valid server-role settings.json pointing
// dataDir at dir.
func serverSettings(dir string) string {
	return `{"server": {"dataDir": ` + quoteJSON(dir) + `}}`
}

// dualRoleSettingsJSON returns the minimal valid dual-role settings.json: an
// empty collector section plus a server section pointing dataDir at dir.
func dualRoleSettingsJSON(dir string) string {
	return `{"collector": {}, "server": {"dataDir": ` + quoteJSON(dir) + `}}`
}

// quoteJSON renders s as a JSON string literal (%q is JSON-compatible for
// the path characters temp dirs carry on every supported platform).
func quoteJSON(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// createStatusDB seeds dataDir with a slack.db carrying the two tables the
// status server query reads (messages, conversations) and a deterministic
// row set: C012ABC34 has two live messages plus one deleted tombstone
// (proving WHERE deleted = 0), G098WXYZ1 one live message, and C555ZZZZ99 —
// absent from every scope fixture — one live message plus a conversations
// name ("zulu-archive") that exercises the DB display-name fallback tier.
// It returns the database path.
func createStatusDB(t *testing.T, dataDir string) string {
	t.Helper()
	dbPath := filepath.Join(dataDir, "slack.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open(%q) error: %v", dbPath, err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE messages (conversation_id TEXT NOT NULL, ts TEXT NOT NULL, deleted INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE conversations (id TEXT PRIMARY KEY, name TEXT NOT NULL)`,
		`INSERT INTO messages (conversation_id, ts, deleted) VALUES ('C012ABC34', '1712150400.000100', 0)`,
		`INSERT INTO messages (conversation_id, ts, deleted) VALUES ('C012ABC34', '1712150400.000200', 0)`,
		`INSERT INTO messages (conversation_id, ts, deleted) VALUES ('C012ABC34', '1712150400.000150', 1)`,
		`INSERT INTO messages (conversation_id, ts, deleted) VALUES ('G098WXYZ1', '1712150400.000300', 0)`,
		`INSERT INTO messages (conversation_id, ts, deleted) VALUES ('C555ZZZZ99', '1712150400.000400', 0)`,
		`INSERT INTO conversations (id, name) VALUES ('C555ZZZZ99', 'zulu-archive')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed slack.db (%s) error: %v", stmt, err)
		}
	}
	return dbPath
}

// mtimeOf returns path's modification time, failing the test when the path
// cannot be stat'd. The read-only tests compare mtimes across a statusCore
// call (FR-012/SC-005: status never writes the state file, the database, or
// either directory).
func mtimeOf(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("os.Stat(%q) error: %v", path, err)
	}
	return info.ModTime()
}

// TestStatusCollector_NoStateYet verifies the FR-016 first-run contract
// (T040): a collector-role host with no collector-state.json prints the
// no-state diagnostic plus the conversations.json scope listing (so the
// operator sees what the first collect will track), exits 0, and performs
// zero filesystem writes.
func TestStatusCollector_NoStateYet(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)
	writeScopeFile(t, dir, twoConvScope)

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf)

	want := wantNoStateLine + "\n" +
		"  C012ABC34 [eng]\n" +
		"  G098WXYZ1 [design]\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
}

// TestStatusCollector_SortedRows verifies the FR-013 happy path (T040): rows
// sorted by conversation ID regardless of state-file order, display names
// from conversations.json, the last_seen ts line, the thread-checkpoint
// annotation, the orphan "(not in current scope)" marker for a conversation
// the scope no longer lists, and the checkpoint's path-and-count header.
// Read-only is asserted both ways: file bytes and directory listing.
func TestStatusCollector_SortedRows(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)
	writeScopeFile(t, dir, twoConvScope)
	// G first in the file to prove output order is the sort, not the file.
	path := writeStateFile(t, dir, `{"G098WXYZ1":{"last_seen_ts":"1712150400.000200","threads":{"1712150400.000100":"1712150400.000150","1712150300.000100":"1712150300.000150"}},"C012ABC34":{"last_seen_ts":"1712150400.000100"},"C555ZZZZ99":{"last_seen_ts":"1712150400.000300"},"users":{}}`)

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	stateMtime := mtimeOf(t, path)
	statusCore(&buf)

	want := "collector state (" + path + "): 3 conversation(s), 2 in scope\n" +
		"  C012ABC34 [eng] last_seen 1712150400.000100\n" +
		"  C555ZZZZ99 (not in current scope) last_seen 1712150400.000300\n" +
		"  G098WXYZ1 [design] last_seen 1712150400.000200 (2 thread checkpoints)\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
	if mtimeOf(t, path) != stateMtime {
		t.Error("statusCore() modified the state file's mtime (must be read-only)")
	}
}

// TestStatusCollector_FirstWalkInProgress checks that an unfinished first walk
// reports the range collected so far instead of an empty last_seen.
func TestStatusCollector_FirstWalkInProgress(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)
	writeScopeFile(t, dir, twoConvScope)
	path := writeStateFile(t, dir, `{"C012ABC34":{"last_seen_ts":"","backfill":{"newest_ts":"1712150400.000300","oldest_ts":"1712150400.000200"},"threads":{"1712150400.000200":"1712150400.000400"}}}`)

	var buf bytes.Buffer
	statusCore(&buf)

	want := "collector state (" + path + "): 1 conversation(s), 1 in scope\n" +
		"  C012ABC34 [eng] first walk in progress: collected 1712150400.000300 back to 1712150400.000200 (1 thread checkpoints)\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}
}

// TestStatusCollector_FirstWalkWithoutRange checks the row of a first walk
// whose saved range was dropped: it has neither a last_seen nor a range.
func TestStatusCollector_FirstWalkWithoutRange(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)
	writeScopeFile(t, dir, twoConvScope)
	writeStateFile(t, dir, `{"C012ABC34":{"last_seen_ts":""}}`)

	var buf bytes.Buffer
	statusCore(&buf)

	want := "  C012ABC34 [eng] first walk in progress: no saved range, the next run starts over\n"
	if !strings.Contains(buf.String(), want) {
		t.Errorf("statusCore() output = %q, want it to contain %q", buf.String(), want)
	}
}

// TestStatusCollector_TraversalConfigDir verifies the non-blocking traversal
// path (T040, spec Edge Case 10): a --config value NewFileStateStore rejects
// is surfaced as the collector-state diagnostic matching collect's refusal
// text, never a panic or error return, and no probe happens beyond the
// store's lexical rejection.
func TestStatusCollector_TraversalConfigDir(t *testing.T) {
	// Built by concatenation, not filepath.Join: Join would Clean away the
	// ".." segment before NewFileStateStore's traversal guard could see it.
	// The sub and escape components exist so settings.json can be written
	// through the traversing path (the OS resolves sub/.. on read/write);
	// NewFileStateStore rejects the raw string lexically, before any probe.
	base := t.TempDir()
	for _, part := range []string{"sub", "escape"} {
		if err := os.Mkdir(filepath.Join(base, part), 0700); err != nil {
			t.Fatalf("os.Mkdir(%q) error: %v", part, err)
		}
	}
	dir := strings.Join([]string{base, "sub", "..", "escape"}, string(filepath.Separator))
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)

	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic and MUST NOT return an error

	got := buf.String()
	if !strings.Contains(got, "collector state: collector-state.json:") {
		t.Errorf("statusCore() output missing collector-state diagnostic line\ngot: %s", got)
	}
	if !strings.Contains(got, `contains ".." traversal segments`) {
		t.Errorf("statusCore() output does not mention the traversal rejection\ngot: %s", got)
	}
}

// TestStatusCollector_CorruptState verifies the FR-012/SC-005 degraded path
// (T041): a corrupt collector-state.json reports the diagnostic line, the
// underlying error naming the path, and the recovery hint, then still
// attempts the scope listing; the corrupt file is never deleted, repaired,
// or rewritten on the way out, and the run stays exit 0.
func TestStatusCollector_CorruptState(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, collectorSettings)
	writeScopeFile(t, dir, twoConvScope)
	path := writeStateFile(t, dir, "bad{json")

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf) // MUST NOT panic and MUST NOT return an error

	got := buf.String()
	if !strings.Contains(got, wantCorruptLine+"\n") {
		t.Errorf("statusCore() output missing corrupt-state diagnostic\ngot: %s", got)
	}
	if !strings.Contains(got, path) {
		t.Errorf("statusCore() output does not name the state file path %q\ngot: %s", path, got)
	}
	// Scope listing still attempted per contracts/cli.md §3.4.
	if !strings.Contains(got, "  C012ABC34 [eng]\n") {
		t.Errorf("statusCore() output missing scope listing after corrupt state\ngot: %s", got)
	}
	if got2, err := os.ReadFile(path); err != nil || string(got2) != "bad{json" {
		t.Errorf("statusCore() modified the corrupt state file (must be read-only): read err=%v", err)
	}
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
}

// TestStatusCore_ReadOnlyMtimes verifies the read-only invariant across both
// sources at once (T041, FR-012/SC-005): a dual-role host with a live state
// file and a live slack.db goes through statusCore with every touched
// artifact's mtime and both directories' listings unchanged.
func TestStatusCore_ReadOnlyMtimes(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, dualRoleSettingsJSON(dataDir))
	writeScopeFile(t, dir, twoConvScope)
	statePath := writeStateFile(t, dir, `{"C012ABC34":{"last_seen_ts":"1712150400.000100"}}`)
	dbPath := createStatusDB(t, dataDir)

	var buf bytes.Buffer
	beforeCfg := dirEntryNames(t, dir)
	beforeData := dirEntryNames(t, dataDir)
	stateMtime, dbMtime := mtimeOf(t, statePath), mtimeOf(t, dbPath)
	cfgMtime, dataMtime := mtimeOf(t, dir), mtimeOf(t, dataDir)

	statusCore(&buf)

	if buf.Len() == 0 {
		t.Fatal("statusCore() wrote nothing — fixture regressed")
	}
	if mtimeOf(t, statePath) != stateMtime || mtimeOf(t, dbPath) != dbMtime {
		t.Error("statusCore() modified the state file or database mtime (must be read-only)")
	}
	if mtimeOf(t, dir) != cfgMtime || mtimeOf(t, dataDir) != dataMtime {
		t.Error("statusCore() modified a directory mtime (must be read-only)")
	}
	if after := dirEntryNames(t, dir); strings.Join(after, ",") != strings.Join(beforeCfg, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", beforeCfg, after)
	}
	if after := dirEntryNames(t, dataDir); strings.Join(after, ",") != strings.Join(beforeData, ",") {
		t.Errorf("statusCore() wrote to data dir: before=%v after=%v", beforeData, after)
	}
}

// TestStatusServer_NoDatabaseYet verifies the server first-run contract
// (T041): a server-role host with no slack.db prints the no-database
// diagnostic plus the scope listing in the server row shape (zero counts —
// the count the server path will be authoritative for), exits 0, writes
// nothing.
func TestStatusServer_NoDatabaseYet(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, serverSettings(dataDir))
	writeScopeFile(t, dir, twoConvScope)

	var buf bytes.Buffer
	before := dirEntryNames(t, dataDir)
	statusCore(&buf)

	want := wantNoDBLine + "\n" +
		"  C012ABC34 [eng] — 0 messages\n" +
		"  G098WXYZ1 [design] — 0 messages\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}
	if after := dirEntryNames(t, dataDir); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to data dir: before=%v after=%v", before, after)
	}
}

// TestStatusServer_NotADatabase verifies the server degraded path (T041): a
// slack.db path holding non-database bytes reports the unusable-database
// diagnostic with the path, the underlying error, and the recovery hint —
// never a panic, never an error return.
func TestStatusServer_NotADatabase(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, serverSettings(dataDir))
	dbPath := filepath.Join(dataDir, "slack.db")
	if err := os.WriteFile(dbPath, []byte("definitely not a sqlite database"), 0600); err != nil {
		t.Fatalf("os.WriteFile(slack.db) error: %v", err)
	}

	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic and MUST NOT return an error

	got := buf.String()
	if !strings.Contains(got, dbPath) || !strings.Contains(got, wantUnusableDB) {
		t.Errorf("statusCore() output missing unusable-database diagnostic (path %q)\ngot: %s", dbPath, got)
	}
}

// TestStatusServer_DBRows verifies the FR-014 happy path (T042): the server
// block renders the header naming the database path, size, and freshness,
// then one row per conversation from the aggregate query — sorted by
// conversation ID, with the exact message count (deleted tombstones
// excluded), the max-ts freshness, display names from conversations.json
// first and the database's conversations.name as fallback, and the orphan
// marker for conversations outside the current scope.
func TestStatusServer_DBRows(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, serverSettings(dataDir))
	writeScopeFile(t, dir, twoConvScope)
	dbPath := createStatusDB(t, dataDir)

	var buf bytes.Buffer
	statusCore(&buf)

	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("statusCore() wrote %d lines, want 4 (header + 3 rows)\ngot: %s", len(lines), buf.String())
	}
	if !strings.HasPrefix(lines[0], "server database ("+dbPath+" — ") || !strings.HasSuffix(lines[0], "): 3 conversation(s)") {
		t.Errorf("server header wrong: got %q, want prefix %q and suffix %q",
			lines[0], "server database ("+dbPath+" — ", "): 3 conversation(s)")
	}
	wantRows := "  C012ABC34 [eng] last 1712150400.000200 — 2 messages\n" +
		"  C555ZZZZ99 [zulu-archive] (not in current scope) last 1712150400.000400 — 1 messages\n" +
		"  G098WXYZ1 [design] last 1712150400.000300 — 1 messages\n"
	if got := strings.Join(lines[1:], "\n") + "\n"; got != wantRows {
		t.Errorf("server rows = %q, want %q", got, wantRows)
	}
}

// TestStatusDualRole_BothBlocks verifies the dual-role contract (T042,
// contracts/cli.md §3.7): a host with both role sections prints both
// labeled blocks — collector state first, then server database.
func TestStatusDualRole_BothBlocks(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, dualRoleSettingsJSON(dataDir))
	writeScopeFile(t, dir, twoConvScope)
	writeStateFile(t, dir, `{"C012ABC34":{"last_seen_ts":"1712150400.000100"}}`)
	createStatusDB(t, dataDir)

	var buf bytes.Buffer
	statusCore(&buf)

	got := buf.String()
	if !strings.Contains(got, wantCollectorLbl+"\n") {
		t.Errorf("statusCore() output missing collector block label\ngot: %s", got)
	}
	if !strings.Contains(got, wantServerLbl+"\n") {
		t.Errorf("statusCore() output missing server block label\ngot: %s", got)
	}
	if strings.Index(got, wantCollectorLbl) > strings.Index(got, wantServerLbl) {
		t.Errorf("collector block must precede server block\ngot: %s", got)
	}
	if !strings.Contains(got, "last_seen 1712150400.000100") || !strings.Contains(got, "— 2 messages") {
		t.Errorf("statusCore() output missing rows from both blocks\ngot: %s", got)
	}
}

// TestStatusDualRole_SourceFilter verifies the --source filter (T042,
// FR-015, contracts/cli.md §3.2): on a dual-role host "collector" and
// "server" each restrict the report to their one labeled block; on a
// single-role host the flag is ignored — the host has one source to print
// either way.
func TestStatusDualRole_SourceFilter(t *testing.T) {
	setup := func(t *testing.T) {
		dir := t.TempDir()
		dataDir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, dualRoleSettingsJSON(dataDir))
		writeScopeFile(t, dir, twoConvScope)
		writeStateFile(t, dir, `{"C012ABC34":{"last_seen_ts":"1712150400.000100"}}`)
		createStatusDB(t, dataDir)
	}

	t.Run("source collector keeps only the collector block", func(t *testing.T) {
		setup(t)
		withStatusSource(t, "collector")
		var buf bytes.Buffer
		statusCore(&buf)
		got := buf.String()
		if !strings.Contains(got, wantCollectorLbl) || !strings.Contains(got, "last_seen 1712150400.000100") {
			t.Errorf("--source collector lost the collector block\ngot: %s", got)
		}
		if strings.Contains(got, "server database") {
			t.Errorf("--source collector still printed the server block\ngot: %s", got)
		}
	})

	t.Run("source server keeps only the server block", func(t *testing.T) {
		setup(t)
		withStatusSource(t, "server")
		var buf bytes.Buffer
		statusCore(&buf)
		got := buf.String()
		if !strings.Contains(got, wantServerLbl) || !strings.Contains(got, "— 2 messages") {
			t.Errorf("--source server lost the server block\ngot: %s", got)
		}
		if strings.Contains(got, "collector state") {
			t.Errorf("--source server still printed the collector block\ngot: %s", got)
		}
	})

	t.Run("single-role host ignores the flag", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, collectorSettings)
		writeScopeFile(t, dir, twoConvScope)
		withStatusSource(t, "server")
		var buf bytes.Buffer
		statusCore(&buf)
		got := buf.String()
		if !strings.Contains(got, wantNoStateLine) {
			t.Errorf("collector-only host must still print its block\ngot: %s", got)
		}
		if strings.Contains(got, "server database") || strings.Contains(got, wantCollectorLbl) {
			t.Errorf("single-role host must print unlabeled output only\ngot: %s", got)
		}
	})
}

// TestRunStatus_InvalidSource verifies FR-015's fail-fast (T042): an invalid
// --source value is rejected before any output with an error naming the
// allowed values — the one non-zero exit status defines.
func TestRunStatus_InvalidSource(t *testing.T) {
	withConfigDir(t, t.TempDir())
	withStatusSource(t, "bogus")
	err := runStatus(statusCmd, nil)
	if err == nil {
		t.Fatal("runStatus() with --source bogus returned nil, want error (exit 1)")
	}
	if !strings.Contains(err.Error(), `invalid --source value "bogus"`) {
		t.Errorf("error must name the invalid value, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "collector, server") {
		t.Errorf("error must name the allowed values, got %q", err.Error())
	}
}

// TestStatusCore_NoRole verifies the FR-007 diagnostic (T043): a host with
// no role section — empty settings or no settings.json at all — gets the
// init hint and nothing else.
func TestStatusCore_NoRole(t *testing.T) {
	t.Run("empty settings", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, `{}`)
		writeScopeFile(t, dir, twoConvScope)
		var buf bytes.Buffer
		statusCore(&buf)
		if buf.String() != wantNoRoleLine+"\n" {
			t.Errorf("statusCore() output = %q, want %q", buf.String(), wantNoRoleLine+"\n")
		}
	})
	t.Run("missing settings degrades to defaults", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeScopeFile(t, dir, twoConvScope)
		var buf bytes.Buffer
		statusCore(&buf)
		if buf.String() != wantNoRoleLine+"\n" {
			t.Errorf("statusCore() output = %q, want %q", buf.String(), wantNoRoleLine+"\n")
		}
	})
}

// TestStatusCore_CorruptSettings verifies the settings degraded mode
// (T043, CS-005): a corrupt settings.json is reported as a context line and
// the run continues role-less to the init hint — never a crash.
func TestStatusCore_CorruptSettings(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeSettingsJSON(t, dir, "bad{json")
	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic
	got := buf.String()
	if !strings.Contains(got, "settings.json failed to load:") {
		t.Errorf("statusCore() output missing settings load failure line\ngot: %s", got)
	}
	if !strings.Contains(got, wantNoRoleLine) {
		t.Errorf("statusCore() output missing no-role hint after settings failure\ngot: %s", got)
	}
}

// TestRunStatus_ExitsZero verifies the exit-status contract (FR-012,
// contracts/cli.md §3.6): every backing-store outcome — missing state,
// corrupt state, missing database, unusable database — returns nil (exit 0);
// the hard gates live in collect and ingest.
func TestRunStatus_ExitsZero(t *testing.T) {
	t.Run("no state file", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, collectorSettings)
		writeScopeFile(t, dir, twoConvScope)
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0)", err)
		}
	})
	t.Run("corrupt state file is non-blocking", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, collectorSettings)
		writeStateFile(t, dir, "bad{json")
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0)", err)
		}
	})
	t.Run("missing database", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, serverSettings(dataDir))
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0)", err)
		}
	})
	t.Run("unusable database is non-blocking", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := t.TempDir()
		withConfigDir(t, dir)
		writeSettingsJSON(t, dir, serverSettings(dataDir))
		if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("junk"), 0600); err != nil {
			t.Fatalf("os.WriteFile(slack.db) error: %v", err)
		}
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0)", err)
		}
	})
}

// TestStatusCmd_Wiring verifies the T048 surface: the --source flag is
// registered, and the command's help states the read-only contract and
// documents the filter.
func TestStatusCmd_Wiring(t *testing.T) {
	if statusCmd.Flags().Lookup("source") == nil {
		t.Error("statusCmd must register the --source flag")
	}
	if !strings.Contains(statusCmd.Short, "read-only") {
		t.Errorf("statusCmd.Short must state the read-only contract, got %q", statusCmd.Short)
	}
	if !strings.Contains(statusCmd.Long, "--source") {
		t.Error("statusCmd.Long must document --source")
	}
}

// TestStatus_NoDriveImport guards the DR-FR-009 requirement that status MUST
// NOT import google.golang.org/api: it scans status.go's source text for the
// forbidden import prefix.
func TestStatus_NoDriveImport(t *testing.T) {
	src, err := os.ReadFile("status.go")
	if err != nil {
		t.Fatalf("os.ReadFile(status.go) error: %v", err)
	}
	if strings.Contains(string(src), "google.golang.org") {
		t.Error("status.go must not reference google.golang.org (DR-FR-009: no Drive import)")
	}
}

// TestStatus_UsesRealStateStore guards the summary's agreement with collect:
// status must read collector-state.json through the same
// collector.NewFileStateStore the collect command uses, so its verdict can
// never disagree with what collect will actually do (spec FR-013 — the
// config-root shared resolution settled in spec review).
func TestStatus_UsesRealStateStore(t *testing.T) {
	src, err := os.ReadFile("status.go")
	if err != nil {
		t.Fatalf("os.ReadFile(status.go) error: %v", err)
	}
	if !strings.Contains(string(src), "collector.NewFileStateStore") {
		t.Error("status.go must read state via collector.NewFileStateStore (same store as collect)")
	}
}
