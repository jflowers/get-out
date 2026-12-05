package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// TestPushingEmitter_EmitErrorPaths pins the pushing emitter's two
// pre-POST defensive branches (review iteration 3): a nil record is
// rejected before any classification or POST, and a record whose Raw
// payload cannot marshal fails the encode before any POST — surfacing as
// the encode error, never as a transport error or a silent success.
func TestPushingEmitter_EmitErrorPaths(t *testing.T) {
	pusher, err := push.New(push.Options{IngestURL: "http://127.0.0.1:1/ingest"})
	if err != nil {
		t.Fatalf("building the pusher: %v", err)
	}
	em := newPushingEmitter(pusher, nil)

	t.Run("nil record is rejected before any POST", func(t *testing.T) {
		err := em.Emit(context.Background(), nil)
		if err == nil {
			t.Fatal("Emit(nil record) = nil error, want the nil-record rejection")
		}
		if !strings.Contains(err.Error(), "record is nil") {
			t.Errorf("Emit(nil record) error = %v, want the nil-record rejection named", err)
		}
	})
	t.Run("unmarshalable record fails the encode before any POST", func(t *testing.T) {
		record := fixtureRecord("T0123ABCD", "C123ABC45", "1712150400.000100")
		record.Raw = json.RawMessage(`{invalid`) // json.Marshal validates RawMessage
		err := em.Emit(context.Background(), record)
		if err == nil {
			t.Fatal("Emit with an unmarshalable raw object = nil error, want the encoding failure")
		}
		if !strings.Contains(err.Error(), "encoding record for push") {
			t.Errorf("error = %v, want the encoding step named (never a POST or a silent success)", err)
		}
	})
}

func TestCollectRun_InvalidTeamIDFailsFast(t *testing.T) {
	resetCollectFlags(t)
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

// TestCollectRun_BatchFlagOutOfRangeExitsTwoBeforeSlackOrTunnel pins the
// batch-flag validation contract through the run path (specs/008 T014,
// FR-003, FR-015): an out-of-range --redact-batch-size or
// --ingest-batch-size — zero, negative, or above the inclusive 500
// ceiling — fails the run with ExitBadArgs and exactly the error line
// contracts/collect.md §Validation pins, before any Slack or tunnel work:
// no client wiring, no history fetch, no tunnel-backed POST (the ingest
// archive stays empty), and no checkpoint or raw write. The setup mirrors
// the unknown-conversation fail-fast test, with the push path genuinely
// reachable — settings route at a live local ingest, whose listener the
// tunnel probe would reuse — so the before-tunnel claim is exercised, not
// vacuous: the probe and the POST only sit behind the wire seam this test
// instruments. TDD note (tasks.md: tests MUST be written and FAIL before
// implementation): collectRun does not yet call validateBatchSize — T022
// owns that call-site wiring — so this test is committed red; today the
// invalid value flows through and the run exits clean, which is exactly
// the contract failure its first assertion reports.
func TestCollectRun_BatchFlagOutOfRangeExitsTwoBeforeSlackOrTunnel(t *testing.T) {
	cases := []struct {
		desc    string
		flag    string
		value   int
		wantErr string
	}{
		{
			desc:    "zero redact batch size",
			flag:    "--redact-batch-size",
			value:   0,
			wantErr: "collect: --redact-batch-size must be 1..500: got 0",
		},
		{
			desc:    "negative redact batch size",
			flag:    "--redact-batch-size",
			value:   -3,
			wantErr: "collect: --redact-batch-size must be 1..500: got -3",
		},
		{
			desc:    "redact batch size above the ceiling",
			flag:    "--redact-batch-size",
			value:   501,
			wantErr: "collect: --redact-batch-size must be 1..500: got 501",
		},
		{
			desc:    "zero ingest batch size",
			flag:    "--ingest-batch-size",
			value:   0,
			wantErr: "collect: --ingest-batch-size must be 1..500: got 0",
		},
		{
			desc:    "negative ingest batch size",
			flag:    "--ingest-batch-size",
			value:   -1,
			wantErr: "collect: --ingest-batch-size must be 1..500: got -1",
		},
		{
			desc:    "ingest batch size above the ceiling",
			flag:    "--ingest-batch-size",
			value:   750,
			wantErr: "collect: --ingest-batch-size must be 1..500: got 750",
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			resetCollectFlags(t)

			dir := t.TempDir()
			archiveRoot := t.TempDir()
			addr := startLocalIngest(t, archiveRoot)
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
			})
			writePushSettings(t, dir, addr)

			// One collectable message keeps the would-be run healthy, so
			// the missing validation is the only reason it could proceed:
			// today the invalid value sails through, the run completes,
			// and the first assertion below reports the exit-clean
			// contract failure rather than an unrelated error.
			fake := collector.NewFakeSlackClient()
			fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
				{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
			}
			fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

			// The wire seam is instrumented inline (the
			// unknown-conversation pattern) because the assertion is about
			// the seam itself: the validation must fail before collectRun
			// ever wires a client.
			wireCalls := 0
			wire := func(ctx context.Context) (collectClient, error) {
				wireCalls++
				return collectClient{client: fake, teamID: "T0123ABCD"}, nil
			}

			switch tc.flag {
			case "--redact-batch-size":
				collectRedactBatchSize = tc.value
			case "--ingest-batch-size":
				collectIngestBatchSize = tc.value
			default:
				t.Fatalf("table flag %q matches no collect batch flag", tc.flag)
			}

			var out, errW bytes.Buffer
			err := collectRun(context.Background(), &out, &errW, dir, wire, nil)
			if err == nil {
				t.Fatalf("collectRun with %s %d exited clean, want the invalid-args failure (FR-003)", tc.flag, tc.value)
			}
			if code := ExitCode(err); code != ExitBadArgs {
				t.Fatalf("exit code = %d, want ExitBadArgs (%d) for %s %d (err: %v)", code, ExitBadArgs, tc.flag, tc.value, err)
			}
			// The full contract line, verbatim: validateBatchSize formats
			// it and collectRun wraps it directly without further
			// prefixing, so anything else here is wording or wrapping
			// drift.
			if err.Error() != tc.wantErr {
				t.Errorf("error = %q, want exactly %q (contracts/collect.md §Validation pins the format)", err.Error(), tc.wantErr)
			}

			// The validation fired before any work: no client wiring, no
			// Slack call, no POST through the tunnel, and no emitter.
			if wireCalls != 0 {
				t.Errorf("the client wiring ran %d time(s), want 0 (the validation must fail before any Slack work)", wireCalls)
			}
			if len(fake.HistoryCalls) != 0 {
				t.Errorf("history calls = %d, want 0 (the run never reached Slack)", len(fake.HistoryCalls))
			}
			if _, statErr := os.Stat(filepath.Join(archiveRoot, "raw")); !os.IsNotExist(statErr) {
				t.Error("the ingest archive holds records, want none (the run never reached the tunnel or a POST)")
			}
			// And nothing was written: no checkpoint, no raw tree.
			if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); !os.IsNotExist(statErr) {
				t.Error("the state file exists, want no state written for a run that failed validation")
			}
			if _, statErr := os.Stat(filepath.Join(dir, "raw")); !os.IsNotExist(statErr) {
				t.Error("the raw tree exists, want no records written for a run that failed validation")
			}

			// The scope line printed before the validation failure; no run
			// summary followed it, and the failure surfaced as the exit
			// error, not summary lines.
			if !strings.Contains(out.String(), "collect: 1 conversation(s) in scope") {
				t.Errorf("stdout = %q, want the scope line before the validation failure", out.String())
			}
			if strings.Contains(out.String(), "run complete") {
				t.Errorf("stdout = %q, want no run summary for a run that never started", out.String())
			}
			if errW.Len() != 0 {
				t.Errorf("stderr = %q, want empty (the failure surfaced as the exit error, not summary lines)", errW.String())
			}
		})
	}
}

// TestCollectRun_BatchDefaultsAnnouncedInStartupBanner pins FR-005's
// run-start announcement through the wired path (specs/008 T014/T006): a
// push-configured run without explicit batch flags logs the interim
// defaults — redact 100/call, ingest 50/POST, the values of
// batch.DefaultRedactBatchSize/DefaultIngestBatchSize per the data-model
// §3 defaults table — with the `interim (uncalibrated)` label that stays
// on until the first M1 calibration replaces the constants. "Logged at
// run start" is asserted as ordering, not just presence: the banner
// precedes the first per-conversation summary line, so an operator
// estimating duration from the top of the log sees the pacing the run
// actually uses (quickstart.md). The values and label are pinned as one
// literal line — the quickstart documents this exact operator-visible
// output — and both change together when calibration lands. The
// no-banner side of the hasPush gate (raw-tree fallback) is already
// pinned by TestCollectRun_FirstRunThenIdempotentReRun's exact-stdout
// assertion, which tolerates no banner line on an unconfigured run.
func TestCollectRun_BatchDefaultsAnnouncedInStartupBanner(t *testing.T) {
	resetCollectFlags(t)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
	})
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("collectRun failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	const banner = "collect: batch sizes — redact 100/call, ingest 50/POST (interim (uncalibrated))"
	stdout := out.String()
	if !strings.Contains(stdout, banner) {
		t.Errorf("stdout = %q, want the FR-005 defaults announcement %q", stdout, banner)
	}
	// The banner leads the run: it precedes the first per-conversation
	// summary line, not the tail. (A missing banner already failed the
	// Contains assertion above, so Index's -1 cannot mask it here.)
	if bannerIdx, convIdx := strings.Index(stdout, banner), strings.Index(stdout, "collect: C111AAAAA"); bannerIdx > convIdx {
		t.Errorf("the batch-sizes banner (offset %d) follows the conversation line (offset %d), want it leading the run", bannerIdx, convIdx)
	}
	// The banner is asserted on a completed run, so a healthy totals line
	// must accompany it — otherwise the test would pin a banner printed
	// by a broken run.
	if !strings.Contains(stdout, "collect: run complete — 1 records, state advanced") {
		t.Errorf("stdout = %q, want the healthy-run totals line", stdout)
	}
}

// TestCollectRun_FullWithExplicitBatchFlagsAccepted pins the accepted side
// of the batch-flag contract (specs/008 T014, FR-003, FR-005): valid
// --redact-batch-size/--ingest-batch-size values compose with --full —
// the backfill's entry shape — and the startup banner reflects the
// explicit values rather than the defaults, proving the flag vars (not
// the pkg/batch constants) drive the announcement. Two rows pin the
// inclusive bound's both ends at the run level — 1 and 500 pass through
// exactly as the mid-range 200/100 combo does — complementing the
// out-of-range rejection test above and TestValidateBatchSize's
// helper-level bound. The run itself must complete: the record POSTs,
// the checkpoint advances, exit 0. Batching's POST shape (chunked
// Classify calls, bare-array posts) is pkg/batch's own matrix (T010–T013)
// and the E2E SC-001 test (T024); this test pins only that the flags are
// accepted and visible.
func TestCollectRun_FullWithExplicitBatchFlagsAccepted(t *testing.T) {
	cases := []struct {
		desc   string
		redact int
		ingest int
		banner string
	}{
		{
			desc:   "mid-range values",
			redact: 200,
			ingest: 100,
			banner: "collect: batch sizes — redact 200/call, ingest 100/POST (interim (uncalibrated))",
		},
		{
			desc:   "inclusive bound values",
			redact: 1,
			ingest: 500,
			banner: "collect: batch sizes — redact 1/call, ingest 500/POST (interim (uncalibrated))",
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			resetCollectFlags(t)
			collectFull = true
			collectRedactBatchSize = tc.redact
			collectIngestBatchSize = tc.ingest

			dir := t.TempDir()
			archiveRoot := t.TempDir()
			addr := startLocalIngest(t, archiveRoot)
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
			})
			writePushSettings(t, dir, addr)

			fake := collector.NewFakeSlackClient()
			fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
				{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
			}
			fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

			var out, errW bytes.Buffer
			if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
				t.Fatalf("collect --full --redact-batch-size %d --ingest-batch-size %d failed: %v\nout: %s\nerrW: %s",
					tc.redact, tc.ingest, err, out.String(), errW.String())
			}

			stdout := out.String()
			if !strings.Contains(stdout, "collect: --full: re-streaming from oldest (ignoring stored checkpoint)") {
				t.Errorf("stdout = %q, want the --full re-stream notice", stdout)
			}
			if !strings.Contains(stdout, tc.banner) {
				t.Errorf("stdout = %q, want the explicit batch sizes announced as %q", stdout, tc.banner)
			}
			// The run did real work at the accepted sizes: the record
			// POSTed and the checkpoint advanced.
			if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA"); len(lines) != 1 {
				t.Errorf("day file holds %d lines, want 1 (the collected message POSTed once)", len(lines))
			}
			state := loadCollectorState(t, dir)
			if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != "1712150400.000100" {
				t.Errorf("C111AAAAA checkpoint = %+v, want last_seen_ts 1712150400.000100", cp)
			}
		})
	}
}

// TestCollectRun_FullAndConversationComposeWithBatchFlags pins that the
// new batch flags do not disturb FR-014's composition (specs/008 T014;
// contracts/collect.md: "New batch flags compose with all combinations"):
// --full --conversation <id> with explicit batch sizes still re-streams
// exactly the one selected conversation from oldest — run two's history
// fetch carries an empty oldest bound, ignoring the stored checkpoint —
// while the other conversation is neither fetched nor re-streamed, the
// archive stays duplicate-free through server-side dedup, neither
// checkpoint moves, and the banner names the explicit sizes.
// TestCollectFlags_FullAndConversationComposeRestreamOneFromOldest pins
// the 007 composition semantics without the batch flags; this test layers
// them on to prove the composition is unaffected.
func TestCollectRun_FullAndConversationComposeWithBatchFlags(t *testing.T) {
	resetCollectFlags(t)

	const (
		c1TS = "1712150400.000100"
		c2TS = "1712150400.000200"
	)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: c1TS}}},
	}
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: c2TS}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	// Run one — plain run over the whole scope: both conversations
	// collect, ack, and checkpoint.
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("first run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != c1TS {
		t.Fatalf("C111AAAAA checkpoint after the first run = %+v, want last_seen_ts %s", cp, c1TS)
	}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != c2TS {
		t.Fatalf("C222BBBBB checkpoint after the first run = %+v, want last_seen_ts %s", cp, c2TS)
	}

	// Run two — all four flags composed: --full --conversation C111AAAAA
	// with explicit batch sizes. History repeats C1's already-checkpointed
	// message; C222BBBBB gets no new page on purpose, and the fake fails
	// loudly if the composed run fetches it.
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{
		OK:       true,
		Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: c1TS}},
	})
	collectFull = true
	collectConversation = "C111AAAAA"
	collectRedactBatchSize = 25
	collectIngestBatchSize = 10
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("--full --conversation run with batch flags failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	stdout := out.String()
	for _, want := range []string{
		"collect: filtered to conversation C111AAAAA (--conversation)",
		"collect: --full: re-streaming from oldest (ignoring stored checkpoint)",
		"collect: batch sizes — redact 25/call, ingest 10/POST (interim (uncalibrated))",
		"collect: run complete — 1 records, state advanced",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout = %q, want the line %q", stdout, want)
		}
	}
	if strings.Contains(stdout, "C222BBBBB") {
		t.Errorf("stdout = %q, want no line for the filtered-out C222BBBBB", stdout)
	}

	// The composition held on the fetch trail: run two fetched only
	// C111AAAAA, from an empty oldest bound (--full ignoring its stored
	// checkpoint), and never fetched C222BBBBB at all.
	fetched := map[string][]collector.FakeHistoryCall{}
	for _, call := range fake.HistoryCalls {
		fetched[call.ChannelID] = append(fetched[call.ChannelID], call)
	}
	if calls := fetched["C111AAAAA"]; len(calls) != 2 {
		t.Errorf("history calls for C111AAAAA = %d, want 2 (one per run)", len(calls))
	} else if got := calls[1].Oldest; got != "" {
		t.Errorf("run two's C111AAAAA history call oldest = %q, want empty (--full ignores the stored checkpoint)", got)
	}
	if calls := fetched["C222BBBBB"]; len(calls) != 1 {
		t.Errorf("history calls for C222BBBBB = %d, want 1 (run two must not fetch the filtered-out conversation)", len(calls))
	}

	// The archive holds each distinct record exactly once: C111AAAAA's
	// re-POSTed message deduped server-side, C222BBBBB untouched.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA"); len(lines) != 1 {
		t.Errorf("C111AAAAA day file holds %d lines after the composed re-stream, want 1 (server-side dedup keeps it duplicate-free)", len(lines))
	}
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1 (untouched by the composed re-stream)", len(lines))
	}

	// Neither checkpoint moved: the re-stream's equal candidate is not an
	// advancement, and the filtered-out conversation is untouched.
	state = loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != c1TS {
		t.Errorf("C111AAAAA checkpoint after the composed re-stream = %+v, want last_seen_ts still %s (never moves backward)", cp, c1TS)
	}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != c2TS {
		t.Errorf("C222BBBBB checkpoint after the composed re-stream = %+v, want last_seen_ts still %s (the filtered-out conversation is untouched)", cp, c2TS)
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
