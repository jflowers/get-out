package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/push"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// fixtureRecord returns a MessageRecord whose identity fields satisfy
// rawrecord.RecordPath, for exercising the local raw-tree emitter without the
// collector. The non-identity fields are realistic but arbitrary: the emitter
// appends whatever record it receives, and record validity is the collector's
// gate before Emit (RecordEmitter seam contract).
func fixtureRecord(teamID, conversationID, ts string) *rawrecord.MessageRecord {
	user := "U111AAA11"
	text := "fixture message"
	return &rawrecord.MessageRecord{
		SchemaVersion:  1,
		TeamID:         teamID,
		ConversationID: conversationID,
		TS:             ts,
		User:           &user,
		Text:           &text,
		Redaction: rawrecord.RedactionInfo{
			Classifier:   "unconfigured",
			ClassifiedAt: "2026-12-04T00:00:00Z",
		},
		CollectedAt:   "2026-12-04T00:00:00Z",
		CollectorHost: "fixture-host",
		ContentSHA256: strings.Repeat("a", 64),
		Raw:           json.RawMessage(`{"ok":true}`),
	}
}

// staticWire returns a collectWireFunc yielding a fixed client and team ID,
// standing in for the browser wiring the production command performs.
func staticWire(client collector.SlackClient, teamID string) collectWireFunc {
	return func(ctx context.Context) (collectClient, error) {
		return collectClient{client: client, teamID: teamID}, nil
	}
}

// writeConversationsFile writes entries as the config directory's
// conversations.json, the scope's on-disk source.
func writeConversationsFile(t *testing.T, dir string, entries ...config.ConversationConfig) {
	t.Helper()
	data, err := json.Marshal(config.ConversationsConfig{Conversations: entries})
	if err != nil {
		t.Fatalf("marshaling conversations fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, collector.ConversationsFileName), data, 0o600); err != nil {
		t.Fatalf("writing conversations fixture: %v", err)
	}
}

// fixtureScope builds the two-conversation scope the quickstart summary
// examples describe, so the formatter tests assert the documented lines
// verbatim.
func fixtureScope(t *testing.T) *collector.CollectionScope {
	t.Helper()
	scope, err := collector.NewCollectionScope([]config.ConversationConfig{
		{ID: "C012ABC34", Name: "DM Jane Doe", Type: models.ConversationTypeDM, Export: true},
		{ID: "G098WXYZ1", Name: "private channel ops", Type: models.ConversationTypePrivateChannel, Export: true},
	})
	if err != nil {
		t.Fatalf("building fixture scope: %v", err)
	}
	return scope
}

func TestCollectCmdShape(t *testing.T) {
	if collectCmd.Use != "collect" {
		t.Errorf("collectCmd.Use = %q, want %q", collectCmd.Use, "collect")
	}
	if collectCmd.RunE == nil {
		t.Error("collectCmd.RunE is nil: the command must run collectRun through runCollect")
	}
}

// TestCollectCmd_RegisteredOnRoot pins the T042 wiring: collectCmd must be
// registered on rootCmd, or `get-out collect` fails as an unknown command.
// Identity (not just the name) is asserted so a same-named different command
// cannot satisfy the wiring.
func TestCollectCmd_RegisteredOnRoot(t *testing.T) {
	for _, cmd := range rootCmd.Commands() {
		if cmd == collectCmd {
			return
		}
	}
	t.Error("collectCmd is not registered on rootCmd: `get-out collect` would fail as an unknown command")
}

// TestCollectCommand_FlagRegistrationPins pins collect's flag registration:
// --full and --conversation must exist as flags and be bound to the
// collectFull/collectConversation package variables the command reads, so
// cobra parsing drives the same state collectRun consumes (FR-012/FR-013
// depend on that binding; setting the flag value is the observable proof).
func TestCollectCommand_FlagRegistrationPins(t *testing.T) {
	resetCollectFlags(t)

	full := collectCmd.Flags().Lookup("full")
	if full == nil {
		t.Fatal("collectCmd has no --full flag: FR-012's re-stream switch is unreachable")
	}
	if err := full.Value.Set("true"); err != nil {
		t.Fatalf("setting --full through its registered flag: %v", err)
	}
	if !collectFull {
		t.Error("--full is not bound to collectFull: setting the flag left the variable false")
	}

	conv := collectCmd.Flags().Lookup("conversation")
	if conv == nil {
		t.Fatal("collectCmd has no --conversation flag: FR-013's scope filter is unreachable")
	}
	if err := conv.Value.Set("C123ABC45"); err != nil {
		t.Fatalf("setting --conversation through its registered flag: %v", err)
	}
	if collectConversation != "C123ABC45" {
		t.Errorf("--conversation is not bound to collectConversation: setting the flag left %q", collectConversation)
	}
}

// TestCollectCommand_UnknownFlagExitsBadArgs pins the flag-error delivery
// layer (FR-015 exit 2): a bogus flag must surface from Execute as an
// ExitError carrying ExitBadArgs — through rootCmd's FlagErrorFunc, which
// subcommands inherit — instead of falling through to main's generic
// unexpected-exit 1. Flag parsing fails before PersistentPreRunE, so no
// store is built and no command body runs.
func TestCollectCommand_UnknownFlagExitsBadArgs(t *testing.T) {
	resetCollectFlags(t)

	var out, errW bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errW)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	})

	rootCmd.SetArgs([]string{"collect", "--bogus"})
	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("rootCmd.Execute with a bogus flag returned nil, want the flag-parse failure")
	}
	if code := ExitCode(err); code != ExitBadArgs {
		t.Fatalf("exit code = %d, want ExitBadArgs (%d) for a flag-parse failure (err: %v)", code, ExitBadArgs, err)
	}
	if !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("error = %v, want the underlying flag-parse error named", err)
	}
}

// TestRootHelp_DescribesCollect pins the T042 help-text contract: the root
// command's long help carries the collect workflow step, the behavior naming
// what collect reads and writes, the --config override with its default, and
// collect's exit-code contract.
func TestRootHelp_DescribesCollect(t *testing.T) {
	for _, want := range []string{
		"get-out collect",                 // Quick Start step
		"conversations.json",              // behavior: the scope source
		"collector-state.json",            // behavior: the checkpoint
		"--config <dir>",                  // the override
		"~/.get-out/",                     // the default being overridden
		"0 on success or partial success", // exit codes
		"non-zero",                        // exit codes
	} {
		if !strings.Contains(rootCmd.Long, want) {
			t.Errorf("root command long help does not mention %q", want)
		}
	}
}

func TestNewRawTreeEmitter(t *testing.T) {
	t.Run("cleans the configured root", func(t *testing.T) {
		dir := t.TempDir()
		e, err := newRawTreeEmitter(dir)
		if err != nil {
			t.Fatalf("newRawTreeEmitter(%q) failed: %v", dir, err)
		}
		if e.root != filepath.Clean(dir) {
			t.Errorf("root = %q, want %q", e.root, filepath.Clean(dir))
		}
	})
	t.Run("empty config dir resolves to the default", func(t *testing.T) {
		e, err := newRawTreeEmitter("")
		if err != nil {
			t.Fatalf("newRawTreeEmitter(\"\") failed: %v", err)
		}
		if e.root != config.DefaultConfigDir() {
			t.Errorf("root = %q, want the default config dir %q", e.root, config.DefaultConfigDir())
		}
	})
	t.Run("traversal segments are rejected", func(t *testing.T) {
		for _, dir := range []string{"../escape", "a/../../b", ".."} {
			if _, err := newRawTreeEmitter(dir); err == nil {
				t.Errorf("newRawTreeEmitter(%q) succeeded, want a traversal rejection", dir)
			}
		}
	})
}

func TestRawTreeEmitter_AppendsOneJSONLinePerRecord(t *testing.T) {
	dir := t.TempDir()
	e, err := newRawTreeEmitter(dir)
	if err != nil {
		t.Fatalf("newRawTreeEmitter failed: %v", err)
	}
	record := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")

	if err := e.Emit(context.Background(), record); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}

	// The record's own ts anchors its UTC day bucket; 1712150400 is
	// 2024-04-03T13:20:00Z, and the day-bucket math itself is
	// rawrecord's separately tested contract.
	bucket, err := rawrecord.DayBucket(record.TS)
	if err != nil {
		t.Fatalf("DayBucket failed: %v", err)
	}
	if bucket != "2024/04/03" {
		t.Errorf("day bucket = %q, want %q", bucket, "2024/04/03")
	}
	dayFile := filepath.Join(dir, "raw", "T0123ABCD", "C123ABC45", "2024", "04", "03.jsonl")

	content, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("reading the emitted day file: %v", err)
	}
	if !strings.HasSuffix(string(content), "\n") {
		t.Error("the day file's final byte is not a newline; every line, the final one included, must end in \\n")
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("day file holds %d lines, want 1", len(lines))
	}
	var decoded rawrecord.MessageRecord
	if err := json.Unmarshal([]byte(lines[0]), &decoded); err != nil {
		t.Fatalf("the emitted line is not JSON: %v", err)
	}
	if decoded.TeamID != "T0123ABCD" || decoded.ConversationID != "C123ABC45" || decoded.TS != record.TS {
		t.Errorf("emitted line carries %+v, want the fixture's identity fields", decoded)
	}

	info, err := os.Stat(dayFile)
	if err != nil {
		t.Fatalf("statting the day file: %v", err)
	}
	if info.Mode().Perm() != rawrecord.FilePerm {
		t.Errorf("day file perm = %o, want %o", info.Mode().Perm(), rawrecord.FilePerm)
	}
	// Every directory the emitter created between the config root and the
	// day file must be owner-only.
	for rel := "raw/T0123ABCD/C123ABC45/2024/04"; rel != "."; rel = filepath.Dir(rel) {
		dirInfo, err := os.Stat(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("statting %s: %v", rel, err)
		}
		if dirInfo.Mode().Perm() != rawrecord.DirPerm {
			t.Errorf("directory %s perm = %o, want %o", rel, dirInfo.Mode().Perm(), rawrecord.DirPerm)
		}
	}
}

func TestRawTreeEmitter_SecondAppendStartsOnANewLine(t *testing.T) {
	dir := t.TempDir()
	e, err := newRawTreeEmitter(dir)
	if err != nil {
		t.Fatalf("newRawTreeEmitter failed: %v", err)
	}
	first := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")
	second := fixtureRecord("T0123ABCD", "C123ABC45", "1712150500.000200")
	second.ContentSHA256 = strings.Repeat("b", 64)

	for _, record := range []*rawrecord.MessageRecord{first, second} {
		if err := e.Emit(context.Background(), record); err != nil {
			t.Fatalf("Emit failed: %v", err)
		}
	}

	dayFile := filepath.Join(dir, "raw", "T0123ABCD", "C123ABC45", "2024", "04", "03.jsonl")
	content, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("reading the day file: %v", err)
	}
	if len(content) == 0 || content[len(content)-1] != '\n' {
		t.Fatal("the day file's final byte is not a newline, so a later append would splice two records onto one line")
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("day file holds %d lines, want 2", len(lines))
	}
	for i, line := range lines {
		var decoded rawrecord.MessageRecord
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
	}
}

// TestRawTreeEmitter_RejectsSymlinkedPathComponents pins the raw tree's
// symlink defense (SC-004, review iteration 1): Emit checks every component
// of the day file's path below the config root with os.Lstat and refuses a
// symbolic link anywhere on that chain — the day file itself or an
// intermediate directory — instead of following it outside the root. MkdirAll
// and OpenFile both follow links, so without the walk a planted symlink
// would redirect the emitter's appends to an arbitrary file.
func TestRawTreeEmitter_RejectsSymlinkedPathComponents(t *testing.T) {
	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "victim.jsonl")
	const sentinel = "pre-existing victim contents\n"
	if err := os.WriteFile(victim, []byte(sentinel), 0o600); err != nil {
		t.Fatalf("writing victim %s: %v", victim, err)
	}

	tests := []struct {
		name  string
		plant func(t *testing.T, dir string)
	}{
		{
			name: "day file itself is a symlink",
			plant: func(t *testing.T, dir string) {
				t.Helper()
				dayDir := filepath.Join(dir, "raw", "T0123ABCD", "C123ABC45", "2024", "04")
				if err := os.MkdirAll(dayDir, rawrecord.DirPerm); err != nil {
					t.Fatalf("creating the day directory: %v", err)
				}
				if err := os.Symlink(victim, filepath.Join(dayDir, "03.jsonl")); err != nil {
					t.Fatalf("planting the day-file symlink: %v", err)
				}
			},
		},
		{
			name: "intermediate team directory is a symlink",
			plant: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(dir, "raw"), rawrecord.DirPerm); err != nil {
					t.Fatalf("creating the raw root: %v", err)
				}
				if err := os.Symlink(victimDir, filepath.Join(dir, "raw", "T0123ABCD")); err != nil {
					t.Fatalf("planting the team-directory symlink: %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.plant(t, dir)
			e, err := newRawTreeEmitter(dir)
			if err != nil {
				t.Fatalf("newRawTreeEmitter(%q) failed: %v", dir, err)
			}

			record := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")
			if err := e.Emit(context.Background(), record); err == nil {
				t.Fatal("Emit() = nil error despite a symlink on the day file's path, want a rejection")
			} else if msg := err.Error(); !strings.Contains(msg, "symbolic link") {
				t.Errorf("Emit() error = %q, want it to name the symlink", msg)
			}

			// Nothing was written through the link: the victim keeps
			// its contents byte for byte.
			got, readErr := os.ReadFile(victim)
			if readErr != nil {
				t.Fatalf("reading victim %s: %v", victim, readErr)
			}
			if string(got) != sentinel {
				t.Errorf("victim contents = %q, want unchanged %q: Emit wrote through the symlink", got, sentinel)
			}
		})
	}
}

func TestRawTreeEmitter_RejectsInvalidRecords(t *testing.T) {
	dir := t.TempDir()
	e, err := newRawTreeEmitter(dir)
	if err != nil {
		t.Fatalf("newRawTreeEmitter failed: %v", err)
	}
	if err := e.Emit(context.Background(), nil); err == nil {
		t.Error("Emit(nil) succeeded, want an error")
	}
	lowercaseTeam := fixtureRecord("t0123abcd", "C123ABC45", "1712150400.000100")
	err = e.Emit(context.Background(), lowercaseTeam)
	if err == nil {
		t.Fatal("Emit with a lowercase team ID succeeded, want the safe-ID rejection")
	}
	if !errors.Is(err, rawrecord.ErrInvalidID) {
		t.Errorf("error = %v, want one wrapping rawrecord.ErrInvalidID", err)
	}
	// The rejected record must not have created anything under the root.
	entries, readErr := os.ReadDir(filepath.Join(dir, "raw"))
	if readErr == nil && len(entries) != 0 {
		t.Errorf("a rejected record left %d entries under the raw root, want none", len(entries))
	}
}

func TestFormatCollectSummary_FirstRunShape(t *testing.T) {
	scope := fixtureScope(t)
	summary := &collector.RunSummary{
		Conversations: []collector.ConversationResult{
			{ConversationID: "C012ABC34", PagesStreamed: 18, MessagesEmitted: 3421, ThreadsFetched: 14},
			{ConversationID: "G098WXYZ1", PagesStreamed: 4, MessagesEmitted: 612, ThreadsFetched: 2},
		},
		UsersChecked:  12,
		UsersEmitted:  1,
		StateAdvanced: true,
	}
	var out, errW bytes.Buffer
	formatCollectSummary(&out, &errW, scope, summary)

	want := "collect: C012ABC34 [DM Jane Doe] — 18 pages, 3421 messages, 14 threads\n" +
		"collect: G098WXYZ1 [private channel ops] — 4 pages, 612 messages, 2 threads\n" +
		"collect: users refreshed: 12 checked, 1 updated\n" +
		"collect: run complete — 4033 records, state advanced\n"
	if out.String() != want {
		t.Errorf("stdout =\n%q\nwant\n%q", out.String(), want)
	}
	if errW.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a fully successful run", errW.String())
	}
}

func TestFormatCollectSummary_EmptyRunShape(t *testing.T) {
	scope := fixtureScope(t)
	summary := &collector.RunSummary{
		Conversations: []collector.ConversationResult{
			{ConversationID: "C012ABC34"},
			{ConversationID: "G098WXYZ1"},
		},
		UsersChecked: 12,
	}
	var out, errW bytes.Buffer
	formatCollectSummary(&out, &errW, scope, summary)

	want := "collect: C012ABC34 — 0 pages, 0 messages (no new data)\n" +
		"collect: G098WXYZ1 — 0 pages, 0 messages (no new data)\n" +
		"collect: users refreshed: 12 checked, 0 updated\n" +
		"collect: run complete — 0 records, no state change\n"
	if out.String() != want {
		t.Errorf("stdout =\n%q\nwant\n%q", out.String(), want)
	}
	if errW.Len() != 0 {
		t.Errorf("stderr = %q, want empty on an empty run", errW.String())
	}
}

func TestFormatCollectSummary_FailedConversationGoesToStderr(t *testing.T) {
	scope := fixtureScope(t)
	cause := errors.New("slack said no")
	summary := &collector.RunSummary{
		Conversations: []collector.ConversationResult{
			{
				ConversationID: "C012ABC34",
				Err:            &collector.ConversationError{ConversationID: "C012ABC34", Op: collector.OpConversationHistory, Err: cause},
			},
			{ConversationID: "G098WXYZ1", PagesStreamed: 4, MessagesEmitted: 612, ThreadsFetched: 2},
		},
		StateAdvanced: true,
	}
	var out, errW bytes.Buffer
	formatCollectSummary(&out, &errW, scope, summary)

	stderr := errW.String()
	if !strings.Contains(stderr, "collect: C012ABC34 [DM Jane Doe] — failed:") {
		t.Errorf("stderr = %q, want a failure line naming the conversation and its configured name", stderr)
	}
	if !strings.Contains(stderr, cause.Error()) {
		t.Errorf("stderr = %q, want it to carry the conversation's error %q", stderr, cause.Error())
	}
	if strings.Contains(out.String(), "failed") {
		t.Errorf("stdout = %q, want failures kept off the success stream", out.String())
	}
	if !strings.Contains(out.String(), "collect: run complete — 612 records, state advanced") {
		t.Errorf("stdout = %q, want the totals line to count only emitted records", out.String())
	}
}

func TestFormatCollectSummary_UnnamedConversationOmitsBracket(t *testing.T) {
	scope, err := collector.NewCollectionScope([]config.ConversationConfig{
		{ID: "D056DEF67", Export: true},
	})
	if err != nil {
		t.Fatalf("building scope: %v", err)
	}
	summary := &collector.RunSummary{
		Conversations: []collector.ConversationResult{
			{ConversationID: "D056DEF67", PagesStreamed: 2, MessagesEmitted: 5},
		},
	}
	var out, errW bytes.Buffer
	formatCollectSummary(&out, &errW, scope, summary)

	if !strings.Contains(out.String(), "collect: D056DEF67 — 2 pages, 5 messages, 0 threads") {
		t.Errorf("stdout = %q, want a bracket-free line for an unnamed conversation", out.String())
	}
}

func TestCollectExitError(t *testing.T) {
	failure := &collector.ConversationError{ConversationID: "C012ABC34", Op: collector.OpConversationHistory, Err: errors.New("boom")}
	runErr := errors.New("run error")

	tests := []struct {
		name    string
		summary *collector.RunSummary
		runErr  error
		wantErr bool
	}{
		{
			name:    "pre-run failure: nil summary with error",
			summary: nil,
			runErr:  runErr,
			wantErr: true,
		},
		{
			name: "authentication abort: summary with error",
			summary: &collector.RunSummary{
				Conversations: []collector.ConversationResult{{ConversationID: "C012ABC34", MessagesEmitted: 3}},
			},
			runErr:  runErr,
			wantErr: true,
		},
		{
			name:    "nil summary without error is refused",
			summary: nil,
			runErr:  nil,
			wantErr: true,
		},
		{
			name: "every conversation failed",
			summary: &collector.RunSummary{
				Conversations: []collector.ConversationResult{
					{ConversationID: "C012ABC34", Err: failure},
					{ConversationID: "G098WXYZ1", Err: failure},
				},
				Err: errors.Join(failure, failure),
			},
			wantErr: true,
		},
		{
			name: "partial success is exit 7",
			summary: &collector.RunSummary{
				Conversations: []collector.ConversationResult{
					{ConversationID: "C012ABC34", Err: failure},
					{ConversationID: "G098WXYZ1", MessagesEmitted: 612},
				},
				Err: failure,
			},
			wantErr: true,
		},
		{
			name: "full success exits clean",
			summary: &collector.RunSummary{
				Conversations: []collector.ConversationResult{
					{ConversationID: "C012ABC34", MessagesEmitted: 3421},
				},
			},
			wantErr: false,
		},
		{
			name: "empty run exits clean",
			summary: &collector.RunSummary{
				Conversations: []collector.ConversationResult{{ConversationID: "C012ABC34"}},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := collectExitError(tt.summary, tt.runErr)
			if (err != nil) != tt.wantErr {
				t.Fatalf("collectExitError() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && tt.runErr != nil && !errors.Is(err, tt.runErr) {
				t.Errorf("collectExitError() = %v, want it to wrap the run error %v", err, tt.runErr)
			}
			if tt.name == "every conversation failed" && !strings.Contains(err.Error(), "every conversation failed") {
				t.Errorf("collectExitError() = %v, want the total-failure reason named", err)
			}
		})
	}
}

// TestCollectExitError_ClassifierSentinelOutranksTransportNeedle pins the
// runErr branch's classification ordering (FR-005/FR-015, review iteration
// 3): a real Ollama-down error surfaces as a dial failure whose text
// carries "connection refused" — an isTransportError needle — wrapped in
// the classifier sentinel, exactly the shape pushingEmitter.Emit produces
// (fmt.Errorf("%w: %v", errClassifierDown, err)). The sentinel must win:
// exit 6, not 5. The pure-transport control asserts the same branch still
// classifies a genuine transport failure as exit 5, so the ordering is
// pinned from both sides.
func TestCollectExitError_ClassifierSentinelOutranksTransportNeedle(t *testing.T) {
	classifierShaped := fmt.Errorf("%w: fake classifier: POST http://localhost:11434: connection refused", errClassifierDown)
	err := collectExitError(nil, classifierShaped)
	if code := ExitCode(err); code != ExitClassifier {
		t.Fatalf("exit code = %d, want ExitClassifier (%d): the sentinel must outrank the transport needle in the error text (err: %v)", code, ExitClassifier, err)
	}

	transportShaped := errors.New("transport: push failed: POST http://127.0.0.1:8765/ingest: connection refused")
	err = collectExitError(nil, transportShaped)
	if code := ExitCode(err); code != ExitTransport {
		t.Fatalf("exit code = %d, want ExitTransport (%d) for a genuine transport failure (err: %v)", code, ExitTransport, err)
	}
}

func TestCollectRun_FirstRunThenIdempotentReRun(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})

	fake := collector.NewFakeSlackClient()
	fake.History["C123ABC45"] = []*slackapi.HistoryResponse{
		{
			OK: true,
			Messages: []slackapi.Message{
				{Type: "message", User: "U111AAA11", Text: "first message", TS: "1712150400.000100"},
			},
		},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil)
	if err != nil {
		t.Fatalf("first run failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errW.String())
	}

	wantFirst := "collect: 1 conversation(s) in scope\n" +
		"collect: C123ABC45 [ops] — 1 pages, 1 messages, 0 threads\n" +
		"collect: users refreshed: 1 checked, 0 updated\n" +
		"collect: run complete — 1 records, state advanced\n"
	if out.String() != wantFirst {
		t.Errorf("first run stdout =\n%q\nwant\n%q", out.String(), wantFirst)
	}
	if errW.Len() != 0 {
		t.Errorf("first run stderr = %q, want empty", errW.String())
	}

	// The record landed in the raw tree at the layout contract's path, as
	// one JSON line.
	dayFile := filepath.Join(dir, "raw", "T0123ABCD", "C123ABC45", "2024", "04", "03.jsonl")
	raw, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("reading the raw day file: %v", err)
	}
	rawLines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(rawLines) != 1 {
		t.Fatalf("day file holds %d lines after the first run, want 1", len(rawLines))
	}
	var decoded rawrecord.MessageRecord
	if err := json.Unmarshal([]byte(rawLines[0]), &decoded); err != nil {
		t.Fatalf("the raw line is not JSON: %v", err)
	}
	if decoded.TS != "1712150400.000100" || decoded.TeamID != "T0123ABCD" || decoded.ConversationID != "C123ABC45" {
		t.Errorf("raw line carries %+v, want the collected message's identity", decoded)
	}

	// The checkpoint was created owner-only and recorded the boundary.
	statePath := filepath.Join(dir, collector.StateFileName)
	stateInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("the first run did not create the state file: %v", err)
	}
	if stateInfo.Mode().Perm() != 0o600 {
		t.Errorf("state file perm = %o, want 600", stateInfo.Mode().Perm())
	}
	var flat map[string]json.RawMessage
	if err := json.Unmarshal(readFileBytes(t, statePath), &flat); err != nil {
		t.Fatalf("the state file is not a flat JSON object: %v", err)
	}
	entry, ok := flat["C123ABC45"]
	if !ok {
		t.Fatalf("state = %s, want a checkpoint entry for C123ABC45", readFileBytes(t, statePath))
	}
	var checkpoint struct {
		LastSeenTS string `json:"last_seen_ts"`
	}
	if err := json.Unmarshal(entry, &checkpoint); err != nil {
		t.Fatalf("decoding the conversation checkpoint: %v", err)
	}
	if checkpoint.LastSeenTS != "1712150400.000100" {
		t.Errorf("last_seen_ts = %q, want the emitted message's ts", checkpoint.LastSeenTS)
	}

	// Idempotent re-run (SC-002): the fake serves an empty terminal page,
	// the run emits nothing, and the state file stays byte-equal.
	fake.History["C123ABC45"] = append(fake.History["C123ABC45"], &slackapi.HistoryResponse{OK: true})
	before := readFileBytes(t, statePath)

	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("re-run failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errW.String())
	}

	wantSecond := "collect: 1 conversation(s) in scope\n" +
		"collect: C123ABC45 — 1 pages, 0 messages (no new data)\n" +
		"collect: users refreshed: 0 checked, 0 updated\n" +
		"collect: run complete — 0 records, no state change\n"
	if out.String() != wantSecond {
		t.Errorf("re-run stdout =\n%q\nwant\n%q", out.String(), wantSecond)
	}
	if after := readFileBytes(t, statePath); string(after) != string(before) {
		t.Errorf("the empty re-run rewrote the state file:\nbefore: %s\nafter:  %s", before, after)
	}
	if rawAfter := readFileBytes(t, dayFile); string(rawAfter) != string(raw) {
		t.Error("the empty re-run appended to the raw tree, want zero emissions")
	}
}

func TestRawTreeEmitter_EmitErrorPaths(t *testing.T) {
	t.Run("unmarshalable record fails encoding", func(t *testing.T) {
		dir := t.TempDir()
		e, err := newRawTreeEmitter(dir)
		if err != nil {
			t.Fatalf("newRawTreeEmitter failed: %v", err)
		}
		record := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")
		record.Raw = json.RawMessage(`{invalid`) // json.Marshal validates RawMessage
		err = e.Emit(context.Background(), record)
		if err == nil {
			t.Fatal("Emit with an unmarshalable raw object succeeded, want an encoding error")
		}
		if !strings.Contains(err.Error(), "encoding the record") {
			t.Errorf("error = %v, want the encoding step named", err)
		}
	})
	t.Run("raw root occupied by a file fails directory creation", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "raw"), []byte("not a directory"), 0o600); err != nil {
			t.Fatalf("planting the raw-root file: %v", err)
		}
		e, err := newRawTreeEmitter(dir)
		if err != nil {
			t.Fatalf("newRawTreeEmitter failed: %v", err)
		}
		err = e.Emit(context.Background(), fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100"))
		if err == nil {
			t.Fatal("Emit with the raw root occupied by a regular file succeeded, want a directory-creation error")
		}
		if !strings.Contains(err.Error(), "creating the day-file directory") {
			t.Errorf("error = %v, want the directory step named", err)
		}
	})
	t.Run("day-file path occupied by a directory fails the open", func(t *testing.T) {
		dir := t.TempDir()
		dayFile := filepath.Join(dir, "raw", "T0123ABCD", "C123ABC45", "2024", "04", "03.jsonl")
		if err := os.MkdirAll(dayFile, rawrecord.DirPerm); err != nil {
			t.Fatalf("planting the day-file directory: %v", err)
		}
		e, err := newRawTreeEmitter(dir)
		if err != nil {
			t.Fatalf("newRawTreeEmitter failed: %v", err)
		}
		err = e.Emit(context.Background(), fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100"))
		if err == nil {
			t.Fatal("Emit with the day-file path occupied by a directory succeeded, want an open error")
		}
		if !strings.Contains(err.Error(), "opening day file") {
			t.Errorf("error = %v, want the open step named", err)
		}
	})
}

// TestPushingEmitter_EmitErrorPaths pins the pushing emitter's pre-POST
// defensive branches (review iteration 3): a nil record is rejected before
// any classification or POST; an emitter holding no redactor fails closed
// with a classifier-failure error (exit 6) instead of pushing an
// unclassified record (collect-push-required FR-007); and a record whose
// Raw payload cannot marshal is refused before any POST — never as a
// transport error or a silent success.
func TestPushingEmitter_EmitErrorPaths(t *testing.T) {
	pusher, err := push.New(push.Options{IngestURL: "http://127.0.0.1:1/ingest"})
	if err != nil {
		t.Fatalf("building the pusher: %v", err)
	}
	em := newPushingEmitter(pusher, newCleanRedactor(t))

	t.Run("nil record is rejected before any POST", func(t *testing.T) {
		err := em.Emit(context.Background(), nil)
		if err == nil {
			t.Fatal("Emit(nil record) = nil error, want the nil-record rejection")
		}
		if !strings.Contains(err.Error(), "record is nil") {
			t.Errorf("Emit(nil record) error = %v, want the nil-record rejection named", err)
		}
	})
	t.Run("nil redactor fails closed before any POST", func(t *testing.T) {
		bare := newPushingEmitter(pusher, nil)
		err := bare.Emit(context.Background(), fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100"))
		if err == nil {
			t.Fatal("Emit with no redactor = nil error, want the fail-closed refusal")
		}
		if !IsClassifierError(err) {
			t.Errorf("Emit with no redactor error = %v, want a classifier failure (exit 6)", err)
		}
		if strings.Contains(err.Error(), "transport") {
			t.Errorf("Emit with no redactor error = %v, want no POST attempted", err)
		}
	})
	t.Run("unmarshalable record is refused before any POST", func(t *testing.T) {
		// The redactor validates each output record, so an invalid Raw
		// payload is refused at redaction — before the encode step and
		// before any POST — never as a transport error or a silent success.
		record := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")
		record.Raw = json.RawMessage(`{invalid`) // json.Marshal validates RawMessage
		err := em.Emit(context.Background(), record)
		if err == nil {
			t.Fatal("Emit with an unmarshalable raw object = nil error, want a refusal")
		}
		if strings.Contains(err.Error(), "transport") {
			t.Errorf("error = %v, want the record refused before any POST", err)
		}
	})
}

func TestCollectRun_InvalidTeamIDFailsFast(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(collector.NewFakeSlackClient(), "t0123abcd"), nil)
	if err == nil {
		t.Fatal("collectRun with a team ID outside the safe-ID charset succeeded, want a construction error")
	}
	if !strings.Contains(err.Error(), "TeamID") {
		t.Errorf("error = %v, want the offending option named", err)
	}
	// Nothing ran, so nothing was written.
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no state write for a run that never started")
	}
}

func TestCollectRun_MissingScopeFailsFast(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir() // no conversations.json
	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(collector.NewFakeSlackClient(), "T0123ABCD"), nil)
	if err == nil {
		t.Fatal("collectRun on a config dir without conversations.json succeeded, want a fail-fast error")
	}
	if !strings.Contains(err.Error(), "no conversations in scope") {
		t.Errorf("error = %v, want it to name the missing scope", err)
	}
	if !strings.Contains(err.Error(), collector.ConversationsFileName) {
		t.Errorf("error = %v, want it to name conversations.json by path", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing printed before the scope loads", out.String())
	}
}

func TestCollectRun_CorruptStateFailsFastWithoutRepair(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})
	// A conversation entry holding JSON null is corrupt input the loader
	// must reject (its no-silent-repair rule), never decode to a zero
	// value.
	statePath := filepath.Join(dir, collector.StateFileName)
	corrupt := []byte(`{"C123ABC45":null}`)
	if err := os.WriteFile(statePath, corrupt, 0o600); err != nil {
		t.Fatalf("writing the corrupt state fixture: %v", err)
	}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(collector.NewFakeSlackClient(), "T0123ABCD"), nil)
	if err == nil {
		t.Fatal("collectRun with a corrupt state file succeeded, want a fail-fast error")
	}
	if !collector.IsStateError(err) {
		t.Errorf("error = %v, want it to classify as a state error through the wrap chain", err)
	}
	if after := readFileBytes(t, statePath); string(after) != string(corrupt) {
		t.Errorf("the corrupt state file was modified:\nbefore: %s\nafter:  %s", corrupt, after)
	}
	if !strings.Contains(out.String(), "collect: 1 conversation(s) in scope") {
		t.Errorf("stdout = %q, want the scope line; only the summary is withheld on a pre-run failure", out.String())
	}
	if strings.Contains(out.String(), "run complete") {
		t.Errorf("stdout = %q, want no run summary for a run that never started", out.String())
	}
}

func TestCollectRun_EveryConversationFailedExitsNonZero(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "D098WXYZ1", Name: "jane", Type: models.ConversationTypeDM, Export: true},
	)

	fake := collector.NewFakeSlackClient()
	cause := errors.New("slack said no")
	fake.HistoryErrors["C123ABC45"] = []error{cause}
	fake.HistoryErrors["D098WXYZ1"] = []error{cause}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil)
	if err == nil {
		t.Fatal("collectRun with every conversation failed exited clean, want a non-zero exit")
	}
	if !strings.Contains(err.Error(), "every conversation failed") {
		t.Errorf("error = %v, want the total failure named", err)
	}
	for _, id := range []string{"C123ABC45", "D098WXYZ1"} {
		if !strings.Contains(errW.String(), id) {
			t.Errorf("stderr = %q, want a failure line naming %s", errW.String(), id)
		}
	}
	if !strings.Contains(out.String(), "collect: run complete — 0 records, no state change") {
		t.Errorf("stdout = %q, want the totals line for a run that emitted nothing", out.String())
	}
	// No checkpoint was written for a run where nothing advanced.
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("a run where every conversation failed wrote the state file, want no write")
	}
}

func TestCollectRun_PartialFailureExitsSeven(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "D098WXYZ1", Name: "jane", Type: models.ConversationTypeDM, Export: true},
	)

	fake := collector.NewFakeSlackClient()
	fake.HistoryErrors["C123ABC45"] = []error{errors.New("slack said no")}
	fake.History["D098WXYZ1"] = []*slackapi.HistoryResponse{
		{
			OK: true,
			Messages: []slackapi.Message{
				{Type: "message", User: "U222BBB22", Text: "hello", TS: "1712150400.000100"},
			},
		},
	}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 200}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil)
	if err == nil {
		t.Fatalf("partial-success run exited zero, want exit 7\nstderr:\n%s", errW.String())
	}
	if ExitCode(err) != ExitPartial {
		t.Fatalf("partial-success exit = %d, want %d", ExitCode(err), ExitPartial)
	}

	if !strings.Contains(errW.String(), "collect: C123ABC45 [ops] — failed:") {
		t.Errorf("stderr = %q, want the failed conversation's line", errW.String())
	}
	if !strings.Contains(out.String(), "collect: D098WXYZ1 [jane] — 1 pages, 1 messages, 0 threads") {
		t.Errorf("stdout = %q, want the successful conversation's line", out.String())
	}
	if !strings.Contains(out.String(), "collect: run complete — 1 records, state advanced") {
		t.Errorf("stdout = %q, want the totals line to reflect the successful conversation", out.String())
	}
	// The successful conversation's record still landed in the raw tree.
	dayFile := filepath.Join(dir, "raw", "T0123ABCD", "D098WXYZ1", "2024", "04", "03.jsonl")
	if _, statErr := os.Stat(dayFile); statErr != nil {
		t.Errorf("the successful conversation's day file is missing: %v", statErr)
	}
}

func TestCollectRun_WireFailureFailsFastBeforeAnyRun(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})

	wireErr := errors.New("browser unreachable")
	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, func(ctx context.Context) (collectClient, error) {
		return collectClient{}, wireErr
	}, nil)
	if !errors.Is(err, wireErr) {
		t.Fatalf("collectRun() error = %v, want the wiring failure to fail the run", err)
	}
	if code := ExitCode(err); code != ExitUnexpected {
		t.Fatalf("exit code = %d, want ExitUnexpected (%d) for a non-auth wiring failure (err: %v)", code, ExitUnexpected, err)
	}
	// The scope line printed, the run never started, and no state or raw
	// artifacts exist.
	if !strings.Contains(out.String(), "collect: 1 conversation(s) in scope") {
		t.Errorf("stdout = %q, want the scope line before the wiring step", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no state write for a run that never started")
	}
}

// TestCollectRun_WireAuthFailureExitsAuth pins the wiring failure's auth
// classification (FR-015): a wire error carrying slackapi.AuthError exits 4
// — the classification collectRun applies before any tunnel or emitter
// work — instead of the unexpected exit a generic wiring failure takes.
func TestCollectRun_WireAuthFailureExitsAuth(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, func(ctx context.Context) (collectClient, error) {
		return collectClient{}, &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth}
	}, nil)
	if err == nil {
		t.Fatal("collectRun with an auth wiring failure exited clean, want the auth exit")
	}
	if code := ExitCode(err); code != ExitAuth {
		t.Fatalf("exit code = %d, want ExitAuth (%d) for a wiring auth failure (err: %v)", code, ExitAuth, err)
	}
	// The scope line printed, the run never started, and no state was
	// written — the same fail-fast shape as the generic wiring failure.
	if !strings.Contains(out.String(), "collect: 1 conversation(s) in scope") {
		t.Errorf("stdout = %q, want the scope line before the wiring step", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no state write for a run that never started")
	}
}

func TestCollectRun_WireChromeAuthErrorsExit4AndCloseRuns(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "no Slack tab", err: chrome.ErrNoSlackTab},
		{name: "not signed in", err: fmt.Errorf("attaching: %w", chrome.ErrNotSignedIn)},
		{name: "SSO redirect", err: fmt.Errorf("validating: %w", chrome.ErrAuthRedirect)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetCollectFlags(t)
			useRawTreeEmitter(t)
			dir := t.TempDir()
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
			})
			var out, errW bytes.Buffer
			err := collectRun(context.Background(), &out, &errW, dir, func(ctx context.Context) (collectClient, error) {
				return collectClient{}, tc.err
			}, nil)
			if code := ExitCode(err); code != ExitAuth {
				t.Fatalf("exit code = %d, want ExitAuth (%d) for %v", code, ExitAuth, err)
			}
		})
	}

	t.Run("defers wire close on run completion", func(t *testing.T) {
		resetCollectFlags(t)
		useRawTreeEmitter(t)
		dir := t.TempDir()
		writeConversationsFile(t, dir, config.ConversationConfig{
			ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
		})
		closed := 0
		fake := collector.NewFakeSlackClient()
		fake.History["C123ABC45"] = []*slackapi.HistoryResponse{{OK: true}}
		var out, errW bytes.Buffer
		err := collectRun(context.Background(), &out, &errW, dir, func(ctx context.Context) (collectClient, error) {
			return collectClient{
				client: fake,
				teamID: "T0123ABCD",
				close:  func() { closed++ },
			}, nil
		}, nil)
		if err != nil {
			t.Fatalf("collectRun() error = %v", err)
		}
		if closed != 1 {
			t.Errorf("wire.close called %d times, want 1", closed)
		}
	})
}

// TestCollectRun_WireConnectFailureFromRealDialExitsOne pins the provenance
// of the non-auth wiring failure (FR-015): the wire error must come from a
// genuine collector.WireSlackClient connection failure — Chrome unreachable —
// not a synthetic lookalike. A real connection-refused keeps
// IsAuthError=false and exits 1; if WireSlackClient's connect step ever grew
// an auth sentinel, this test flips with it while the synthetic-error tests
// would stay green.
func TestCollectRun_WireConnectFailureFromRealDialExitsOne(t *testing.T) {
	// Reserve a loopback port, then release it so nothing listens there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving loopback port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("releasing loopback port: %v", err)
	}

	resetCollectFlags(t)
	useRawTreeEmitter(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})

	var wireErr error
	wire := func(ctx context.Context) (collectClient, error) {
		_, wireErr = collector.WireSlackClient(ctx, &chrome.Config{DebugPort: port, Timeout: 2 * time.Second})
		return collectClient{}, wireErr
	}

	var out, errW bytes.Buffer
	err = collectRun(context.Background(), &out, &errW, dir, wire, nil)
	if err == nil {
		t.Fatal("collectRun should fail when Chrome is unreachable")
	}
	if wireErr == nil {
		t.Fatal("WireSlackClient returned nil error for a connection-refused dial")
	}
	if collector.IsAuthError(wireErr) {
		t.Errorf("IsAuthError(wireErr) = true, want false: a refused dial is a transport failure, not auth (%v)", wireErr)
	}
	if code := ExitCode(err); code != ExitUnexpected {
		t.Errorf("exit code = %d, want ExitUnexpected (%d) for the real dial failure (err: %v)", code, ExitUnexpected, err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no state write for a run that never started")
	}
}

// TestPortFromHostPort pins the port derivation loadPushConfig leans on:
// net.SplitHostPort rejects portless and multi-colon (IPv6-shaped) values,
// and portFromHostPort defaults to 8765 only on that rejection — a
// trailing colon splits cleanly to an empty port, which loadPushConfig's
// empty-port guard then rejects as a config error.
func TestPortFromHostPort(t *testing.T) {
	tests := []struct {
		name        string
		in          string
		wantDerived string
	}{
		{name: "host and port", in: "127.0.0.1:8765", wantDerived: "8765"},
		{name: "named host", in: "localhost:9999", wantDerived: "9999"},
		{name: "bracketed IPv6 host splits to its port", in: "[::1]:9443", wantDerived: "9443"},
		{name: "multi-colon value errors and defaults", in: "a:b:c", wantDerived: "8765"},
		{name: "portless value errors and defaults", in: "127.0.0.1", wantDerived: "8765"},
		{name: "trailing colon yields an empty port without error", in: "127.0.0.1:", wantDerived: ""},
		{name: "empty value errors and defaults", in: "", wantDerived: "8765"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := portFromHostPort(tt.in); got != tt.wantDerived {
				t.Errorf("portFromHostPort(%q) = %q, want %q", tt.in, got, tt.wantDerived)
			}
		})
	}
}

// readFileBytes reads path in full, failing the test on any error.
func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return data
}
