package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/redact"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// writeFailingSSHStub points collectSSHPath at an executable stub that dies
// instantly, so a test whose tunnel takes the spawn path can never exec a
// real ssh: the stub exits immediately and Ensure's readiness poll fails
// deterministically once collectTunnelReadyTimeout (which the caller sets
// short) expires.
func writeFailingSSHStub(t *testing.T) {
	t.Helper()
	stub := filepath.Join(t.TempDir(), "ssh-stub")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("writing the ssh stub: %v", err)
	}
	collectSSHPath = stub
}

// waitForDial polls addr until a TCP dial succeeds and fails the test on
// timeout, replacing silent bounded retry loops whose failure mode was a
// confusing error somewhere downstream.
func waitForDial(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s to accept connections", timeout, addr)
}

// waitForRefused polls addr until a TCP dial fails — proof the listener is
// genuinely closed — and fails the test on timeout. A fixed sleep cannot
// prove the server stopped, and a too-short one would race the next run
// against the listener's shutdown drain.
func waitForRefused(t *testing.T, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 50*time.Millisecond)
		if err != nil {
			return // refused or unreachable: nothing is listening anymore
		}
		_ = conn.Close()
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s to stop accepting (the listener is still up)", timeout, addr)
}

func TestCollect_E2E_FakeSlackToLocalIngest_NoDuplicates(t *testing.T) {
	// This test covers SC-001 and SC-002: fake Slack -> local ingest -> no duplicates.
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
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	// First run.
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor()); err != nil {
		t.Fatalf("first collectRun failed: %v\nout:%s\nerrW:%s", err, out.String(), errW.String())
	}
	// Verify ingest files exist and hold expected records.
	// Day file path for 2024-04-03 (TS 1712150400)
	for _, conv := range []string{"C111AAAAA", "C222BBBBB"} {
		dayFile := filepath.Join(archiveRoot, "raw", "T0123ABCD", conv, "2024", "04", "03.jsonl")
		data, err := os.ReadFile(dayFile)
		if err != nil {
			t.Fatalf("reading day file %s: %v", dayFile, err)
		}
		if len(data) == 0 {
			t.Fatalf("day file %s empty", dayFile)
		}
	}

	// Second run with no new messages (add empty terminal page).
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{OK: true})
	fake.History["C222BBBBB"] = append(fake.History["C222BBBBB"], &slackapi.HistoryResponse{OK: true})
	statePath := filepath.Join(dir, collector.StateFileName)
	// readFileBytes (not an ignored-error read) so a regression where the
	// first run never wrote state fails here instead of passing vacuously
	// on a nil-vs-nil comparison below.
	before := readFileBytes(t, statePath)
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor()); err != nil {
		t.Fatalf("second collectRun failed: %v\nout:%s\nerrW:%s", err, out.String(), errW.String())
	}
	after := readFileBytes(t, statePath)
	if string(before) != string(after) {
		t.Errorf("second run changed state file:\nbefore: %s\nafter: %s", before, after)
	}
	// SC-002: the checkpoint-bounded second run has nothing new, so it
	// POSTs no records at all — the line counts below pin the archive at
	// exactly one line per conversation. Re-POST duplicate suppression
	// (server-side dedup under a --full re-stream) is covered separately
	// by TestCollectFlags_FullRestreamRefetchesFromOldestAndHoldsCheckpoint.
	for _, conv := range []string{"C111AAAAA", "C222BBBBB"} {
		dayFile := filepath.Join(archiveRoot, "raw", "T0123ABCD", conv, "2024", "04", "03.jsonl")
		// Checked read, matching the readFileBytes discipline the state
		// assertions above use: a read failure names its cause instead
		// of surfacing as a confusing "0 lines" mismatch.
		data := readFileBytes(t, dayFile)
		lines := bytes.Count(data, []byte{'\n'})
		if lines != 1 {
			t.Errorf("day file %s has %d lines, want 1 (no duplicates)", dayFile, lines)
		}
	}
}

func TestCollect_E2E_InterruptedPushResumesWithoutLoss(t *testing.T) {
	// T011: with ingest down the run fails as transport, nothing is
	// persisted, and the re-run against a restored server replays every
	// record exactly once — no loss, no duplicates.
	resetCollectFlags(t)
	// The spawn path must never exec a real ssh: with the listener down
	// the tunnel manager spawns, so the stub stands in for ssh and dies
	// instantly, making Ensure's readiness poll fail deterministically.
	// Shorten the readiness window from its 5s production default so the
	// spawn-fail wait stays fast (250ms still spans several of Ensure's
	// 100ms poll cycles); resetCollectFlags' cleanup restores the default
	// before any later test observes the override.
	writeFailingSSHStub(t)
	collectTunnelReadyTimeout = 250 * time.Millisecond
	dir := t.TempDir()
	archiveRoot := t.TempDir()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	srv, err := ingest.NewServer(ingest.Options{
		ArchiveRoot: archiveRoot,
		Listener:    ln,
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Run(ctx) }()
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)
	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	// Interrupt: stop the server, then wait until the listener is
	// genuinely closed — a refused dial, not a fixed sleep — so the
	// failed run cannot race a still-draining listener.
	cancel()
	waitForRefused(t, addr, 2*time.Second)

	// Collect with ingest down: the tunnel probe fails, the stub spawn
	// dies, and the readiness timeout fails the run as transport.
	var out, errW bytes.Buffer
	err = collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatalf("expected transport failure when ingest down, got nil")
	}
	if ExitCode(err) != ExitTransport {
		t.Fatalf("want ExitTransport 5, got %d err=%v", ExitCode(err), err)
	}

	// The failed run persisted nothing: no checkpoint (state only
	// advances after an ingest ack, FR-009) and no local raw/ tree (M1's
	// only durable artifact is the state file, FR-019).
	statePath := filepath.Join(dir, collector.StateFileName)
	if _, statErr := os.Stat(statePath); !os.IsNotExist(statErr) {
		t.Fatalf("state file %s exists after the failed run, want none (unacked state is never advanced)", statePath)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "raw")); !os.IsNotExist(statErr) {
		t.Fatalf("local raw/ tree exists under the config dir, want none (FR-019 retires it when ingest is configured)")
	}

	// Restore ingest on a new ephemeral port and update settings.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("re-listen: %v", err)
	}
	addr = ln2.Addr().String()
	writePushSettings(t, dir, addr)
	srv2, err := ingest.NewServer(ingest.Options{
		ArchiveRoot: archiveRoot,
		Listener:    ln2,
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("NewServer2: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { _ = srv2.Run(ctx2) }()
	waitForDial(t, addr, 2*time.Second)
	// Reset with a fresh fake so page counters start over (simulates fresh run after failure).
	fake2 := collector.NewFakeSlackClient()
	fake2.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake2.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
	}
	fake2.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake2.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}
	out.Reset()
	errW.Reset()
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake2, "T0123ABCD"), cleanRedactor()); err != nil {
		t.Fatalf("retry collectRun failed: %v\nout:%s\nerrW:%s", err, out.String(), errW.String())
	}
	// Make future empty re-run use fake2
	fake = fake2
	// Verify archive holds every expected record exactly once
	for _, conv := range []string{"C111AAAAA", "C222BBBBB"} {
		dayFile := filepath.Join(archiveRoot, "raw", "T0123ABCD", conv, "2024", "04", "03.jsonl")
		data, err := os.ReadFile(dayFile)
		if err != nil {
			t.Fatalf("reading day file %s: %v", dayFile, err)
		}
		lines := bytes.Count(data, []byte{'\n'})
		if lines != 1 {
			t.Errorf("day file %s has %d lines, want 1 after resume", dayFile, lines)
		}
	}
	// The resumed run still wrote no local raw/ tree: with ingest
	// configured, records live only on the archive side (FR-019).
	if _, statErr := os.Stat(filepath.Join(dir, "raw")); !os.IsNotExist(statErr) {
		t.Errorf("local raw/ tree exists under the config dir after the resumed run, want none (FR-019)")
	}
	// Empty re-run still byte-equal. readFileBytes (not an ignored-error
	// read) so a missing state file fails the test instead of passing
	// vacuously on a nil-vs-nil comparison.
	before := readFileBytes(t, statePath)
	out.Reset()
	errW.Reset()
	fake.History["C111AAAAA"] = append(fake.History["C111AAAAA"], &slackapi.HistoryResponse{OK: true})
	fake.History["C222BBBBB"] = append(fake.History["C222BBBBB"], &slackapi.HistoryResponse{OK: true})
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor()); err != nil {
		t.Fatalf("empty re-run failed: %v", err)
	}
	after := readFileBytes(t, statePath)
	if string(before) != string(after) {
		t.Errorf("empty re-run changed state:\nbefore: %s\nafter: %s", before, after)
	}
}

// TestCollect_E2E_FakeClassifierRedactsSensitiveRecordsBeforeArchive covers
// SC-001's redaction half end to end (T010): the full collect→redact→push
// chain over a FakeSlackClient serving paginated history and inline thread
// replies for two conversations, a fake classifier injected through the
// redactorFor seam, and a real pkg/ingest server on a temp archive root.
// Each conversation carries one sensitive message (C1's is a top-level
// page-2 message, C2's is a thread reply, so both record shapes prove
// redaction) and three clean messages. The archive's day files must hold
// exactly one line per record: the sensitive ones replaced by their
// category placeholder with classifier provenance, the clean ones
// text-unchanged with the same provenance, and neither sensitive message's
// plaintext anywhere in the stored bytes.
func TestCollect_E2E_FakeClassifierRedactsSensitiveRecordsBeforeArchive(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	// Fixture skeleton, shared by both conversations and landing in the
	// 2024-04-03 UTC day bucket: .000100 clean top-level message, .000200
	// thread parent, .000250 thread reply, .000300 later top-level message
	// on page 2. The sensitive texts' distinctive words appear in no clean
	// message, so scanning the archive for them later proves plaintext
	// never left the collector.
	const (
		parentTS    = "1712150400.000200"
		replyTS     = "1712150400.000250"
		lateTS      = "1712150400.000300"
		c1Sensitive = "Amir's quarterly bonus is $45k"
		c2Sensitive = "Chen's diagnosis came back positive"
	)
	plaintextMarkers := []string{"Amir", "quarterly bonus", "45k", "Chen", "diagnosis"}

	fake := collector.NewFakeSlackClient()
	// C111AAAAA: page 1 (has_more + cursor) carries the clean message and
	// the thread parent; the terminal page 2 carries the sensitive message.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{
			OK:               true,
			HasMore:          true,
			ResponseMetadata: slackapi.ResponseMetadata{NextCursor: "c1-page-2"},
			Messages: []slackapi.Message{
				{Type: "message", User: "U111AAA11", Text: "c1 plain message before the thread", TS: "1712150400.000100"},
				{Type: "message", User: "U111AAA11", Text: "c1 thread parent", TS: parentTS, ReplyCount: 1},
			},
		},
		{
			OK: true,
			Messages: []slackapi.Message{
				{Type: "message", User: "U111AAA11", Text: c1Sensitive, TS: lateTS},
			},
		},
	}
	fake.Replies["C111AAAAA"] = map[string][]*slackapi.RepliesResponse{
		parentTS: {{
			OK: true,
			Messages: []slackapi.Message{
				// The parent echo leads the thread; the walk skips it.
				{Type: "message", User: "U111AAA11", Text: "c1 thread parent", TS: parentTS},
				{Type: "message", User: "U111AAA11", Text: "c1 clean thread reply", TS: replyTS, ThreadTS: parentTS},
			},
		}},
	}
	// C222BBBBB: the same skeleton with the sensitive record on the thread
	// reply and a clean message closing page 2.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{
			OK:               true,
			HasMore:          true,
			ResponseMetadata: slackapi.ResponseMetadata{NextCursor: "c2-page-2"},
			Messages: []slackapi.Message{
				{Type: "message", User: "U222BBB22", Text: "c2 plain message before the thread", TS: "1712150400.000100"},
				{Type: "message", User: "U222BBB22", Text: "c2 thread parent", TS: parentTS, ReplyCount: 1},
			},
		},
		{
			OK: true,
			Messages: []slackapi.Message{
				{Type: "message", User: "U222BBB22", Text: "c2 later clean message", TS: lateTS},
			},
		},
	}
	fake.Replies["C222BBBBB"] = map[string][]*slackapi.RepliesResponse{
		parentTS: {{
			OK: true,
			Messages: []slackapi.Message{
				{Type: "message", User: "U222BBB22", Text: "c2 thread parent", TS: parentTS},
				{Type: "message", User: "U222BBB22", Text: c2Sensitive, TS: replyTS, ThreadTS: parentTS},
			},
		}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	// The fake classifier flags by content: the two sensitive texts carry
	// their categories, everything else passes clean.
	classifier := &fakeRedactClassifier{
		byText: map[string]redact.ClassifyResult{
			c1Sensitive: fakeClassifyResult(true, rawrecord.CategoryFinancial),
			c2Sensitive: fakeClassifyResult(true, rawrecord.CategoryHealth),
		},
		defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone),
	}

	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier)); err != nil {
		t.Fatalf("collectRun failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	// The chain walked the fixture's shape: two pages and one inline thread
	// fetch per conversation, four records each, both authors refreshed,
	// and eight records acked with state advanced.
	for _, want := range []string{
		"collect: C111AAAAA [c1] — 2 pages, 4 messages, 1 threads",
		"collect: C222BBBBB [c2] — 2 pages, 4 messages, 1 threads",
		"collect: users refreshed: 2 checked, 0 updated",
		"collect: run complete — 8 records, state advanced",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q, want the summary line %q", out.String(), want)
		}
	}
	historyCalls := map[string]int{}
	for _, call := range fake.HistoryCalls {
		historyCalls[call.ChannelID]++
	}
	repliesCalls := map[string]int{}
	for _, call := range fake.RepliesCalls {
		repliesCalls[call.ChannelID]++
	}
	for _, conv := range []string{"C111AAAAA", "C222BBBBB"} {
		if got := historyCalls[conv]; got != 2 {
			t.Errorf("history calls for %s = %d, want 2 (the paginated walk)", conv, got)
		}
		if got := repliesCalls[conv]; got != 1 {
			t.Errorf("replies calls for %s = %d, want 1 (the thread's inline fetch)", conv, got)
		}
	}

	// Every record was classified immediately before its batch-of-1 POST:
	// eight Classify calls whose texts are exactly the eight seeded
	// messages.
	classified := map[string]int{}
	for _, texts := range classifier.texts {
		if len(texts) != 1 {
			t.Errorf("a Classify call received %d texts, want 1 (one batch-of-1 POST per record)", len(texts))
			continue
		}
		classified[texts[0]]++
	}
	if classifier.calls != 8 {
		t.Errorf("classifier calls = %d, want 8 (one per collected record)", classifier.calls)
	}
	wantClassified := map[string]int{
		"c1 plain message before the thread": 1,
		"c1 thread parent":                   1,
		"c1 clean thread reply":              1,
		c1Sensitive:                          1,
		"c2 plain message before the thread": 1,
		"c2 thread parent":                   1,
		"c2 later clean message":             1,
		c2Sensitive:                          1,
	}
	if !maps.Equal(classified, wantClassified) {
		t.Errorf("classified texts = %v, want exactly the eight seeded messages %v", classified, wantClassified)
	}

	// Day files: exactly one line per record, in walk order.
	wantTSs := []string{"1712150400.000100", parentTS, replyTS, lateTS}
	c1Records := dayRecordsByTS(t, archiveRoot, "T0123ABCD", "C111AAAAA", wantTSs)
	c2Records := dayRecordsByTS(t, archiveRoot, "T0123ABCD", "C222BBBBB", wantTSs)

	// C111AAAAA's sensitive record is the page-2 top-level message; the
	// other three pass through clean.
	assertRedactedDayRecord(t, c1Records[lateTS], rawrecord.CategoryFinancial, "U111AAA11")
	assertCleanDayRecord(t, c1Records["1712150400.000100"], "c1 plain message before the thread")
	assertCleanDayRecord(t, c1Records[parentTS], "c1 thread parent")
	assertCleanDayRecord(t, c1Records[replyTS], "c1 clean thread reply")

	// C222BBBBB's sensitive record is the thread reply; redaction kept its
	// thread_ts so the thread stays walkable, and the other three pass
	// through clean.
	assertRedactedDayRecord(t, c2Records[replyTS], rawrecord.CategoryHealth, "U222BBB22")
	if rec := c2Records[replyTS]; rec.ThreadTS == nil || *rec.ThreadTS != parentTS {
		t.Errorf("redacted thread reply thread_ts = %v, want the parent ts %s (thread structure survives redaction)", rec.ThreadTS, parentTS)
	}
	assertCleanDayRecord(t, c2Records["1712150400.000100"], "c2 plain message before the thread")
	assertCleanDayRecord(t, c2Records[parentTS], "c2 thread parent")
	assertCleanDayRecord(t, c2Records[lateTS], "c2 later clean message")

	// No plaintext of either sensitive message anywhere in the stored
	// bytes. The append-only receiver persists records verbatim, so the
	// day files are exactly what was POSTed; the archive must hold exactly
	// the two expected day files and none of the sensitive markers.
	var archivedFiles []string
	walkErr := filepath.WalkDir(archiveRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(archiveRoot, path)
		if relErr != nil {
			return fmt.Errorf("relativizing %s against the archive root: %w", path, relErr)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("reading the archived file %s: %w", path, readErr)
		}
		archivedFiles = append(archivedFiles, rel)
		for _, marker := range plaintextMarkers {
			if bytes.Contains(data, []byte(marker)) {
				t.Errorf("archived file %s leaks the sensitive plaintext %q", rel, marker)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walking the ingest archive at %s: %v", archiveRoot, walkErr)
	}
	slices.Sort(archivedFiles)
	wantFiles := []string{
		filepath.Join("raw", "T0123ABCD", "C111AAAAA", "2024", "04", "03.jsonl"),
		filepath.Join("raw", "T0123ABCD", "C222BBBBB", "2024", "04", "03.jsonl"),
	}
	if !slices.Equal(archivedFiles, wantFiles) {
		t.Errorf("the archive holds files %v, want exactly %v (one day file per conversation, nothing else)", archivedFiles, wantFiles)
	}

	// Both conversations' checkpoints advanced past their final record —
	// the ingest ack gated the state write.
	state := loadCollectorState(t, dir)
	for _, conv := range []string{"C111AAAAA", "C222BBBBB"} {
		if cp := state.Conversations[conv]; cp == nil || cp.LastSeenTS != lateTS {
			t.Errorf("%s checkpoint = %+v, want last_seen_ts %s", conv, cp, lateTS)
		}
	}

	// A clean run: no conversation failed, so stderr holds no failure line.
	if errW.Len() != 0 {
		t.Errorf("stderr = %q, want empty (no conversation failed)", errW.String())
	}
}

// dayRecordsByTS reads one conversation's day file from the ingest archive,
// asserts it holds exactly one line per wantTSs entry in walk order (the
// no-duplicate contract SC-001 asserts), and returns the records keyed by
// ts for content assertions.
func dayRecordsByTS(t *testing.T, archiveRoot, team, conv string, wantTSs []string) map[string]rawrecord.MessageRecord {
	t.Helper()
	lines := readDayLines(t, archiveRoot, team, conv)
	if len(lines) != len(wantTSs) {
		t.Fatalf("%s day file holds %d lines, want %d (exactly one line per record, no duplicates)", conv, len(lines), len(wantTSs))
	}
	byTS := make(map[string]rawrecord.MessageRecord, len(wantTSs))
	for i, line := range lines {
		rec := parseDayRecord(t, line)
		if rec.TS != wantTSs[i] {
			t.Fatalf("%s day-file line %d is ts %s, want %s in walk order", conv, i, rec.TS, wantTSs[i])
		}
		byTS[rec.TS] = rec
	}
	return byTS
}

// assertCleanDayRecord asserts one archived record's clean-verdict
// contract: the text passed through unchanged and unredacted while
// carrying the classifier provenance — the injected pipeline's model
// identifier and an RFC 3339 classification stamp — that the ingest
// receiver's unfiltered-collector guard requires of unredacted records.
func assertCleanDayRecord(t *testing.T, rec rawrecord.MessageRecord, wantText string) {
	t.Helper()
	if rec.Text == nil || *rec.Text != wantText {
		t.Errorf("clean record text = %v, want the unchanged %q", rec.Text, wantText)
	}
	if rec.Redaction.Redacted {
		t.Error("clean record is redacted, want the clean verdict to pass through")
	}
	if got := rec.Redaction.Categories; len(got) != 0 {
		t.Errorf("clean record categories = %v, want empty", got)
	}
	if rec.Redaction.Classifier != fakeRedactModel {
		t.Errorf("clean record classifier provenance = %q, want %q", rec.Redaction.Classifier, fakeRedactModel)
	}
	if _, err := time.Parse(time.RFC3339, rec.Redaction.ClassifiedAt); err != nil {
		t.Errorf("clean record classified_at %q is not an RFC 3339 timestamp: %v", rec.Redaction.ClassifiedAt, err)
	}
}

// assertRedactedDayRecord asserts one archived record's redaction contract:
// the text is the category placeholder, the redaction block carries the
// category and classifier provenance, the author identity survives, and the
// stripped raw object carries no text.
func assertRedactedDayRecord(t *testing.T, rec rawrecord.MessageRecord, wantCategory, wantUser string) {
	t.Helper()
	wantText := "[REDACTED: " + wantCategory + "]"
	if rec.Text == nil || *rec.Text != wantText {
		t.Errorf("redacted record text = %v, want the placeholder %q", rec.Text, wantText)
	}
	if !rec.Redaction.Redacted {
		t.Error("redacted record reports redacted=false, want true")
	}
	if got := rec.Redaction.Categories; len(got) != 1 || got[0] != wantCategory {
		t.Errorf("redacted record categories = %v, want [%s]", got, wantCategory)
	}
	if rec.Redaction.Classifier != fakeRedactModel {
		t.Errorf("redacted record classifier provenance = %q, want %q", rec.Redaction.Classifier, fakeRedactModel)
	}
	if _, err := time.Parse(time.RFC3339, rec.Redaction.ClassifiedAt); err != nil {
		t.Errorf("redacted record classified_at %q is not an RFC 3339 timestamp: %v", rec.Redaction.ClassifiedAt, err)
	}
	if rec.User == nil || *rec.User != wantUser {
		t.Errorf("redacted record user = %v, want the surviving author identity %s", rec.User, wantUser)
	}
	var rawCheck map[string]any
	if err := json.Unmarshal(rec.Raw, &rawCheck); err != nil {
		t.Fatalf("unmarshaling the redacted record's raw object: %v", err)
	}
	if text, ok := rawCheck["text"]; ok && text != "" {
		t.Errorf("redacted record's raw object still carries text %q, want it stripped", text)
	}
}
