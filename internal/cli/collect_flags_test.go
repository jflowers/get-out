package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/batch"
	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// resetCollectFlags resets the collect command's package-level state — the
// --full, --conversation, --redact-batch-size, and --ingest-batch-size
// bindings cobra's flag registration writes into, plus the collectSSHPath
// stub seam and the collectTunnelReadyTimeout window — to production
// defaults for one test (007 T007, extended to the batch flags by 008 T008;
// plan.md's E2E isolation constraints).
//
// collectFull, collectConversation, collectRedactBatchSize,
// collectIngestBatchSize, collectSSHPath, and collectTunnelReadyTimeout are
// package variables rather than cobra-local state, so a test that sets one
// and fails early would leak it into every later test in the package (a
// leaked collectSSHPath stub would silently redirect later tests' tunnel
// spawns; a leaked short collectTunnelReadyTimeout would silently shorten
// them; a leaked batch size would silently re-pace later tests' batching —
// a leaked --ingest-batch-size 1, say, would collapse every later batched
// POST into a per-record one). The helper defends both directions:
//
//   - It resets immediately at call time, so a test cannot inherit a value
//     leaked by an earlier test that forgot to call the helper (tests in a
//     package run sequentially; these globals are why every collect test
//     must stay non-parallel).
//   - It registers a t.Cleanup that resets again at test end, so a test
//     that sets a flag mid-body — the --full test sets collectFull before
//     its third run — cannot leak that value forward even when it fails
//     before resetting by hand.
//
// The batch sizes reset to the pkg/batch constants rather than literals —
// the same single source the data-model §3 defaults table names and the
// flag registration itself defaults from — so the reset target cannot
// drift from the registered flag default while the values are interim
// pending M1 calibration (FR-005).
//
// Every test that invokes collectRun must call this first; tests that never
// touch the collect flag state (shape, help, and formatting tests) need not.
func resetCollectFlags(t *testing.T) {
	t.Helper()
	collectFull = false
	collectConversation = ""
	collectRedactBatchSize = batch.DefaultRedactBatchSize
	collectIngestBatchSize = batch.DefaultIngestBatchSize
	collectSSHPath = "ssh"
	collectTunnelReadyTimeout = 5 * time.Second
	t.Cleanup(func() {
		collectFull = false
		collectConversation = ""
		collectRedactBatchSize = batch.DefaultRedactBatchSize
		collectIngestBatchSize = batch.DefaultIngestBatchSize
		collectSSHPath = "ssh"
		collectTunnelReadyTimeout = 5 * time.Second
	})
}

// TestResetCollectFlags_IsolatesInheritedAndLeakedFlagState pins the
// isolation contract resetCollectFlags carries for every collect test
// (TC-010, order independence): the helper zeroes inherited state at call
// time and re-zeroes leaked state through its t.Cleanup when the test —
// or a subtest that called the helper — ends. The contract covers every
// package var the helper resets: the 007 flag state and seams, extended
// with the batch-size vars behind --redact-batch-size/--ingest-batch-size
// (008 T008), so a future package var the helper forgets fails here
// deterministically instead of leaking into whichever test runs next.
func TestResetCollectFlags_IsolatesInheritedAndLeakedFlagState(t *testing.T) {
	resetCollectFlags(t)

	// Simulate a previous test that set the flags and never cleaned up:
	// the subtest's call must zero this inherited state immediately.
	collectFull = true
	collectConversation = "C123ABC45"
	collectRedactBatchSize = 25
	collectIngestBatchSize = 5
	collectSSHPath = "/tmp/leaked-ssh-stub"
	collectTunnelReadyTimeout = 150 * time.Millisecond

	t.Run("zeroes inherited flag state at call time", func(t *testing.T) {
		resetCollectFlags(t)
		if collectFull {
			t.Error("collectFull = true after resetCollectFlags, want false (inherited state is zeroed at call time)")
		}
		if collectConversation != "" {
			t.Errorf("collectConversation = %q after resetCollectFlags, want empty (inherited state is zeroed at call time)", collectConversation)
		}
		if collectSSHPath != "ssh" {
			t.Errorf("collectSSHPath = %q after resetCollectFlags, want the production default %q (inherited state is reset at call time)", collectSSHPath, "ssh")
		}
		if collectTunnelReadyTimeout != 5*time.Second {
			t.Errorf("collectTunnelReadyTimeout = %v after resetCollectFlags, want the production default 5s (inherited state is reset at call time)", collectTunnelReadyTimeout)
		}
		if collectRedactBatchSize != 100 {
			t.Errorf("collectRedactBatchSize = %d after resetCollectFlags, want the production default 100 (batch.DefaultRedactBatchSize, inherited state is reset at call time)", collectRedactBatchSize)
		}
		if collectIngestBatchSize != 50 {
			t.Errorf("collectIngestBatchSize = %d after resetCollectFlags, want the production default 50 (batch.DefaultIngestBatchSize, inherited state is reset at call time)", collectIngestBatchSize)
		}
		// Re-pollute: the cleanup the helper registered on the subtest
		// must zero this before any later test observes it.
		collectFull = true
		collectConversation = "C456DEF67"
		collectRedactBatchSize = 13
		collectIngestBatchSize = 4
		collectSSHPath = "/tmp/another-ssh-stub"
		collectTunnelReadyTimeout = 250 * time.Millisecond
	})

	if collectFull {
		t.Error("collectFull = true after the subtest ended, want the t.Cleanup to have zeroed the subtest's leaked state")
	}
	if collectConversation != "" {
		t.Errorf("collectConversation = %q after the subtest ended, want the t.Cleanup to have zeroed the subtest's leaked state", collectConversation)
	}
	if collectSSHPath != "ssh" {
		t.Errorf("collectSSHPath = %q after the subtest ended, want the t.Cleanup to have reset the subtest's leaked state to the production default %q", collectSSHPath, "ssh")
	}
	if collectTunnelReadyTimeout != 5*time.Second {
		t.Errorf("collectTunnelReadyTimeout = %v after the subtest ended, want the t.Cleanup to have reset the subtest's leaked state to the production default 5s", collectTunnelReadyTimeout)
	}
	if collectRedactBatchSize != 100 {
		t.Errorf("collectRedactBatchSize = %d after the subtest ended, want the t.Cleanup to have reset the subtest's leaked state to the production default 100 (batch.DefaultRedactBatchSize)", collectRedactBatchSize)
	}
	if collectIngestBatchSize != 50 {
		t.Errorf("collectIngestBatchSize = %d after the subtest ended, want the t.Cleanup to have reset the subtest's leaked state to the production default 50 (batch.DefaultIngestBatchSize)", collectIngestBatchSize)
	}
}

// TestValidateBatchSize_RejectsOutOfRangeAndAcceptsBound pins
// validateBatchSize's inclusive 1..500 bound (specs/008 T009, FR-003):
// 0, -1, and 501 — FR-003's zero, negative, and over-500 rejection
// classes — each fail with exactly the error contracts/collect.md
// §Validation pins, `collect: <flag> must be 1..500: got <n>`, while 1,
// 100, and 500 pass clean: both ends are inclusive, so the floor and the
// ceiling are legal values and the interim --redact-batch-size default
// (batch.DefaultRedactBatchSize, 100) sits inside the bound. The cases
// span both flag spellings — name is the flag exactly as the user types
// it and must appear verbatim in the error — so a misnamed flag fails
// here rather than surfacing as a confusing exit 2 in an operator's
// backfill. The helper is pure (it reads no flag state), so unlike the
// collectRun tests below this one needs no resetCollectFlags isolation:
// it can neither inherit nor leak package state (TC-010).
func TestValidateBatchSize_RejectsOutOfRangeAndAcceptsBound(t *testing.T) {
	cases := []struct {
		desc    string
		flag    string
		value   int
		wantErr string
	}{
		{
			desc:    "zero below the floor",
			flag:    "--redact-batch-size",
			value:   0,
			wantErr: "collect: --redact-batch-size must be 1..500: got 0",
		},
		{
			desc:    "negative below the floor",
			flag:    "--ingest-batch-size",
			value:   -1,
			wantErr: "collect: --ingest-batch-size must be 1..500: got -1",
		},
		{
			desc:    "above the ceiling",
			flag:    "--ingest-batch-size",
			value:   501,
			wantErr: "collect: --ingest-batch-size must be 1..500: got 501",
		},
		{
			desc:    "the floor itself is legal",
			flag:    "--redact-batch-size",
			value:   1,
			wantErr: "",
		},
		{
			desc:    "the interim redact default is legal",
			flag:    "--redact-batch-size",
			value:   100,
			wantErr: "",
		},
		{
			desc:    "the ceiling itself is legal",
			flag:    "--ingest-batch-size",
			value:   500,
			wantErr: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			err := validateBatchSize(tc.flag, tc.value)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateBatchSize(%q, %d) = %v, want nil (inside the inclusive 1..500 bound)", tc.flag, tc.value, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateBatchSize(%q, %d) = nil, want the rejection %q", tc.flag, tc.value, tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Errorf("validateBatchSize(%q, %d) error = %q, want exactly %q (contracts/collect.md §Validation pins the format)", tc.flag, tc.value, err.Error(), tc.wantErr)
			}
		})
	}
}

// TestCollectFlags_FullRestreamRefetchesFromOldestAndHoldsCheckpoint covers
// the --full flag end to end (FR-012, T007): one conversation is collected
// once (checkpoint established), re-run incrementally with nothing new (the
// contrast), then re-run with --full — the flag must make the run ignore
// the stored checkpoint as the history fetch bound, re-emit the
// already-checkpointed messages, leave the ingest archive duplicate-free
// through server-side dedup, and leave the checkpoint itself exactly where
// it was (last_seen_ts never moves backward).
func TestCollectFlags_FullRestreamRefetchesFromOldestAndHoldsCheckpoint(t *testing.T) {
	resetCollectFlags(t)

	const (
		olderTS    = "1712150300.000100" // strictly before the checkpoint
		boundTS    = "1712150400.000200" // lands exactly on the checkpoint
		fullNotice = "collect: --full: re-streaming from oldest (ignoring stored checkpoint)"
	)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
	})
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// Page one carries the two messages the first run collects — one
	// older than the future checkpoint, one landing exactly on it — so
	// the --full run's re-stream covers both sides of the boundary.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{
			{Type: "message", User: "U111AAA11", Text: "older than the checkpoint", TS: olderTS},
			{Type: "message", User: "U111AAA11", Text: "lands exactly on the checkpoint", TS: boundTS},
		}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	// Run one — first run: no stored checkpoint, so the walk fetches with
	// an empty oldest bound and emits both messages.
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("first run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}
	if strings.Contains(out.String(), fullNotice) {
		t.Errorf("first run stdout = %q, want no --full notice without the flag", out.String())
	}
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA"); len(lines) != 2 {
		t.Fatalf("day file holds %d lines after the first run, want 2 (one per message)", len(lines))
	}
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != boundTS {
		t.Fatalf("checkpoint after the first run = %+v, want last_seen_ts %s", cp, boundTS)
	}
	statePath := filepath.Join(dir, collector.StateFileName)
	stateAfterFirst := readFileBytes(t, statePath)

	// Run two — incremental re-run with nothing new: the stored checkpoint
	// becomes the fetch bound and the empty terminal page yields nothing
	// (FR-005/FR-019). This is the contrast the --full run must break.
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{OK: true})
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("incremental re-run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}
	if !strings.Contains(out.String(), "collect: C111AAAAA — 1 pages, 0 messages (no new data)") {
		t.Errorf("incremental re-run stdout = %q, want the no-new-data line (the boundary skips the already-collected messages)", out.String())
	}
	if after := readFileBytes(t, statePath); string(after) != string(stateAfterFirst) {
		t.Errorf("incremental re-run changed the state file:\nbefore: %s\nafter:  %s", stateAfterFirst, after)
	}

	// Run three — --full: the stored checkpoint stops bounding the fetch,
	// and history repeats the already-checkpointed messages.
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{
		OK: true,
		Messages: []slackapi.Message{
			{Type: "message", User: "U111AAA11", Text: "older than the checkpoint", TS: olderTS},
			{Type: "message", User: "U111AAA11", Text: "lands exactly on the checkpoint", TS: boundTS},
		},
	})
	collectFull = true
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("--full re-run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	// The flag's notice line announced the re-stream.
	if !strings.Contains(out.String(), fullNotice) {
		t.Errorf("--full run stdout = %q, want the re-stream notice %q", out.String(), fullNotice)
	}
	// Both sides of the boundary were re-emitted — the messages the
	// incremental run skipped.
	if !strings.Contains(out.String(), "collect: C111AAAAA [c1] — 1 pages, 2 messages, 0 threads") {
		t.Errorf("--full run stdout = %q, want the conversation line reporting the two re-streamed messages", out.String())
	}

	// FR-012: the archive holds no duplicates after the full re-stream —
	// the re-POSTed records deduped server-side, so exactly the two
	// distinct records remain.
	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA")
	if len(lines) != 2 {
		t.Fatalf("day file holds %d lines after the --full re-stream, want 2 (server-side dedup keeps the archive duplicate-free)", len(lines))
	}
	inArchive := map[string]bool{}
	for _, line := range lines {
		inArchive[parseDayRecord(t, line).TS] = true
	}
	if !inArchive[olderTS] || !inArchive[boundTS] || len(inArchive) != 2 {
		t.Errorf("day file holds records for ts %v, want exactly the two distinct messages %s and %s", inArchive, olderTS, boundTS)
	}

	// FR-012 non-regression: the checkpoint did not move backward. The
	// walk's candidate seeds from the stored last_seen_ts, so re-collected
	// history leaves it exactly where it was — and an equal candidate is
	// not an advancement, so the file's content is unchanged too.
	state = loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != boundTS {
		t.Errorf("checkpoint after the --full re-stream = %+v, want last_seen_ts still %s (never moves backward)", cp, boundTS)
	}
	if after := readFileBytes(t, statePath); string(after) != string(stateAfterFirst) {
		t.Errorf("--full re-stream changed the state file:\nbefore: %s\nafter:  %s", stateAfterFirst, after)
	}

	// The fetch-bound trail across the three runs: first run empty (no
	// stored state), incremental run the stored checkpoint (FR-005),
	// --full run empty again — the flag ignores the stored checkpoint.
	var calls []collector.FakeHistoryCall
	for _, call := range fake.HistoryCalls {
		if call.ChannelID == "C111AAAAA" {
			calls = append(calls, call)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("history calls for C111AAAAA = %d, want 3 (one per run)", len(calls))
	}
	wantOldest := []struct {
		run  string
		want string
	}{
		{"first run (no stored state)", ""},
		{"incremental re-run (stored checkpoint)", boundTS},
		{"--full re-run (the flag ignores the stored checkpoint)", ""},
	}
	for i, w := range wantOldest {
		if got := calls[i].Oldest; got != w.want {
			t.Errorf("history call %d (%s) oldest = %q, want %q", i, w.run, got, w.want)
		}
	}
}

// TestCollectFlags_ConversationRestrictsRunToThatConversation covers the
// --conversation flag's restriction contract (FR-013, T008): a
// two-conversation scope with the flag naming one ID runs exactly that
// conversation — the filter line announces it, only its history is fetched,
// only its record is POSTed, and only its checkpoint is written — while the
// other conversation is entirely untouched: no fetch, no archive entry, no
// state entry.
func TestCollectFlags_ConversationRestrictsRunToThatConversation(t *testing.T) {
	resetCollectFlags(t)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// C111AAAAA sorts first, so an unfiltered run walks it first — the
	// flag must remove it from the walk, not merely reorder it.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	collectConversation = "C222BBBBB"
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("--conversation run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	// The scope line still counts the whole scope; the filter line then
	// names the one conversation the run restricted itself to.
	if !strings.Contains(out.String(), "collect: 2 conversation(s) in scope") {
		t.Errorf("stdout = %q, want the scope line counting both conversations", out.String())
	}
	if !strings.Contains(out.String(), "collect: filtered to conversation C222BBBBB (--conversation)") {
		t.Errorf("stdout = %q, want the filtered-to line naming C222BBBBB", out.String())
	}
	// The selected conversation's summary line ran and kept its
	// configured name — the filter preserves the scope entry's metadata.
	if !strings.Contains(out.String(), "collect: C222BBBBB [c2] — 1 pages, 1 messages, 0 threads") {
		t.Errorf("stdout = %q, want C222BBBBB's summary line carrying its configured name", out.String())
	}
	if strings.Contains(out.String(), "C111AAAAA") {
		t.Errorf("stdout = %q, want no line for the filtered-out C111AAAAA", out.String())
	}
	// The user refresh saw only the selected conversation's author, so
	// the restriction held on the profile refresh too.
	if !strings.Contains(out.String(), "collect: users refreshed: 1 checked, 0 updated") {
		t.Errorf("stdout = %q, want the users line counting only C222BBBBB's author", out.String())
	}
	if !strings.Contains(out.String(), "collect: run complete — 1 records, state advanced") {
		t.Errorf("stdout = %q, want the totals line counting only the one conversation's record", out.String())
	}

	// History was fetched for the selected conversation alone.
	fetched := map[string]int{}
	for _, call := range fake.HistoryCalls {
		fetched[call.ChannelID]++
	}
	if got := fetched["C222BBBBB"]; got != 1 {
		t.Errorf("history calls for C222BBBBB = %d, want 1", got)
	}
	if got := fetched["C111AAAAA"]; got != 0 {
		t.Errorf("history calls for the filtered-out C111AAAAA = %d, want 0", got)
	}

	// The archive holds exactly the selected conversation's record, and
	// nothing at all for the conversation the flag removed.
	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB")
	if len(lines) != 1 {
		t.Fatalf("C222BBBBB day file holds %d lines, want 1 (its one message POSTed once)", len(lines))
	}
	rec := parseDayRecord(t, lines[0])
	if rec.Text == nil || *rec.Text != "hello c2" {
		t.Errorf("POSTed record text = %v, want the collected %q", rec.Text, "hello c2")
	}
	if _, err := os.Stat(filepath.Join(archiveRoot, "raw", "T0123ABCD", "C111AAAAA")); !os.IsNotExist(err) {
		t.Error("C111AAAAA has a raw directory in the archive, want the filtered-out conversation never POSTed")
	}

	// The checkpoint was written for the selected conversation alone.
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != "1712150400.000200" {
		t.Errorf("C222BBBBB checkpoint = %+v, want last_seen_ts 1712150400.000200", cp)
	}
	if cp := state.Conversations["C111AAAAA"]; cp != nil {
		t.Errorf("filtered-out C111AAAAA checkpoint = %+v, want no state entry", cp)
	}
}

// TestCollectFlags_UnknownConversationFailsFastWithExitTwo covers FR-013's
// failure contract (T008): an unknown --conversation ID fails the run with
// the invalid-args exit code before any Slack or tunnel work — no client
// wiring, no history fetch, no state or raw write — with an error naming the
// unknown ID. The config directory deliberately carries no settings.json:
// the validation must fire before the push configuration is even loaded, so
// its absence cannot matter.
func TestCollectFlags_UnknownConversationFailsFastWithExitTwo(t *testing.T) {
	resetCollectFlags(t)

	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
	})

	fake := collector.NewFakeSlackClient()
	// The wire seam is instrumented inline rather than through staticWire
	// because this test's assertion is about the seam itself: the
	// unknown-ID validation must fail before collectRun ever wires a
	// client.
	wireCalls := 0
	wire := func(ctx context.Context) (collectClient, error) {
		wireCalls++
		return collectClient{client: fake, teamID: "T0123ABCD"}, nil
	}

	collectConversation = "C999ZZZZ9" // not in scope
	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, wire, nil)
	if err == nil {
		t.Fatal("collectRun with an unknown --conversation ID exited clean, want the invalid-args failure")
	}
	if code := ExitCode(err); code != ExitBadArgs {
		t.Fatalf("exit code = %d, want ExitBadArgs (%d) for an unknown conversation ID (err: %v)", code, ExitBadArgs, err)
	}
	if !strings.Contains(err.Error(), "C999ZZZZ9") || !strings.Contains(err.Error(), "not in scope") {
		t.Errorf("error = %v, want it to name the unknown ID and the scope mismatch", err)
	}

	// The validation fired before any work: no client wiring, no Slack
	// call, no emitter.
	if wireCalls != 0 {
		t.Error("the client wiring ran, want the unknown-ID validation to fail before any Slack work")
	}
	if len(fake.HistoryCalls) != 0 {
		t.Errorf("history calls = %d, want 0 (the run never reached Slack)", len(fake.HistoryCalls))
	}
	// And nothing was written: no checkpoint, no raw tree.
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); !os.IsNotExist(statErr) {
		t.Error("the state file exists, want no state written for a run that failed validation")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "raw")); !os.IsNotExist(statErr) {
		t.Error("the raw tree exists, want no records written for a run that failed validation")
	}

	// The scope line printed before the validation; no filter line and no
	// run summary followed it.
	if !strings.Contains(out.String(), "collect: 1 conversation(s) in scope") {
		t.Errorf("stdout = %q, want the scope line before the validation failure", out.String())
	}
	if strings.Contains(out.String(), "filtered to conversation") {
		t.Errorf("stdout = %q, want no filter line for an unknown ID", out.String())
	}
	if strings.Contains(out.String(), "run complete") {
		t.Errorf("stdout = %q, want no run summary for a run that never started", out.String())
	}
	if errW.Len() != 0 {
		t.Errorf("stderr = %q, want empty (the failure surfaced as the exit error, not summary lines)", errW.String())
	}
}

// TestCollectFlags_FullAndConversationComposeRestreamOneFromOldest covers
// FR-014's composition (T008): --full --conversation <id> re-streams exactly
// that one conversation from oldest — its history fetch ignores the stored
// checkpoint and its already-archived messages re-POST and dedup
// server-side — while every other conversation is neither fetched nor
// re-streamed and the state file stays byte-equal (no checkpoint moves).
func TestCollectFlags_FullAndConversationComposeRestreamOneFromOldest(t *testing.T) {
	resetCollectFlags(t)

	const (
		olderTS = "1712150300.000100" // strictly before run one's C111AAAAA checkpoint
		boundTS = "1712150400.000200" // run one's C111AAAAA checkpoint
		c2TS    = "1712150400.000300" // run one's C222BBBBB checkpoint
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
	// C111AAAAA carries one message strictly older than the checkpoint
	// run one will establish and one landing exactly on it, so the
	// composed re-stream covers both sides of the boundary — the same
	// shape the --full test uses.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{
			{Type: "message", User: "U111AAA11", Text: "c1 older message", TS: olderTS},
			{Type: "message", User: "U111AAA11", Text: "c1 boundary message", TS: boundTS},
		}},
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
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != boundTS {
		t.Fatalf("C111AAAAA checkpoint after the first run = %+v, want last_seen_ts %s", cp, boundTS)
	}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != c2TS {
		t.Fatalf("C222BBBBB checkpoint after the first run = %+v, want last_seen_ts %s", cp, c2TS)
	}
	statePath := filepath.Join(dir, collector.StateFileName)
	stateAfterFirst := readFileBytes(t, statePath)

	// Run two — --full --conversation C111AAAAA: history repeats C1's
	// already-checkpointed messages. C222BBBBB gets no new page on
	// purpose: the composed run must never fetch it, and the fake fails
	// loudly if it does.
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{
		OK: true,
		Messages: []slackapi.Message{
			{Type: "message", User: "U111AAA11", Text: "c1 older message", TS: olderTS},
			{Type: "message", User: "U111AAA11", Text: "c1 boundary message", TS: boundTS},
		},
	})
	collectFull = true
	collectConversation = "C111AAAAA"
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), nil); err != nil {
		t.Fatalf("--full --conversation run failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	// Both notices announced the composed behavior.
	if !strings.Contains(out.String(), "collect: filtered to conversation C111AAAAA (--conversation)") {
		t.Errorf("stdout = %q, want the filtered-to line naming C111AAAAA", out.String())
	}
	if !strings.Contains(out.String(), "collect: --full: re-streaming from oldest (ignoring stored checkpoint)") {
		t.Errorf("stdout = %q, want the --full re-stream notice", out.String())
	}
	// C111AAAAA re-emitted its two already-checkpointed messages...
	if !strings.Contains(out.String(), "collect: C111AAAAA [c1] — 1 pages, 2 messages, 0 threads") {
		t.Errorf("stdout = %q, want C111AAAAA's line reporting the two re-streamed messages", out.String())
	}
	// ...while C222BBBBB stayed out of the run entirely.
	if strings.Contains(out.String(), "C222BBBBB") {
		t.Errorf("stdout = %q, want no line for the filtered-out C222BBBBB", out.String())
	}
	// The totals line counts the two re-streamed records and reports the
	// run as advancement — the walk restages its candidate when it
	// re-emits — even though the persisted state stays byte-equal to run
	// one's (asserted below): an equal candidate promotes nothing, so no
	// checkpoint value moved.
	if !strings.Contains(out.String(), "collect: run complete — 2 records, state advanced") {
		t.Errorf("stdout = %q, want the totals line counting the two re-streamed records", out.String())
	}

	// The archive holds each distinct record exactly once: C111AAAAA's
	// re-POSTed messages deduped server-side, and C222BBBBB's record from
	// run one remains its only one.
	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA")
	if len(lines) != 2 {
		t.Fatalf("C111AAAAA day file holds %d lines after the re-stream, want 2 (server-side dedup keeps it duplicate-free)", len(lines))
	}
	inArchive := map[string]bool{}
	for _, line := range lines {
		inArchive[parseDayRecord(t, line).TS] = true
	}
	if !inArchive[olderTS] || !inArchive[boundTS] || len(inArchive) != 2 {
		t.Errorf("C111AAAAA day file holds records for ts %v, want exactly the two distinct messages %s and %s", inArchive, olderTS, boundTS)
	}
	if c2Lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(c2Lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1 (untouched by the composed re-stream)", len(c2Lines))
	}

	// FR-014's other-conversation guarantee: neither checkpoint moved —
	// the re-stream's equal candidate is not an advancement — so the
	// state file is byte-equal to run one's.
	state = loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != boundTS {
		t.Errorf("C111AAAAA checkpoint after the re-stream = %+v, want last_seen_ts still %s (never moves backward)", cp, boundTS)
	}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != c2TS {
		t.Errorf("C222BBBBB checkpoint after the re-stream = %+v, want last_seen_ts still %s (the filtered-out conversation is untouched)", cp, c2TS)
	}
	if after := readFileBytes(t, statePath); string(after) != string(stateAfterFirst) {
		t.Errorf("--full --conversation re-stream changed the state file:\nbefore: %s\nafter:  %s", stateAfterFirst, after)
	}

	// The history-call trail across the two runs: run one fetched each
	// conversation once; run two fetched only C111AAAAA — from an empty
	// oldest bound, the flag ignoring its stored checkpoint — and never
	// fetched C222BBBBB at all.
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
}
