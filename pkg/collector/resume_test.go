package collector

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

const resumeID = "C012ABC34D"

// windowedClient serves one conversation the way Slack does: newest first,
// bounded by the exclusive oldest and latest options, pageSize messages at a
// time. FakeSlackClient replays canned pages whatever the caller asks for,
// so it cannot show that a resumed run requests the right remainder. Threads
// and users come from the embedded fake.
type windowedClient struct {
	*FakeSlackClient

	// tss holds the conversation's message ts values in ascending order.
	tss      []string
	pageSize int

	// parents names the ts values that parent a thread.
	parents map[string]bool

	// failAfter, when positive, fails every history call after that many,
	// with failErr or else a dropped connection.
	failAfter int
	failErr   error
	calls     []slackapi.HistoryOptions
}

func newWindowedClient(pageSize int, tss ...string) *windowedClient {
	fake := NewFakeSlackClient()
	fake.Users[cannedUser().ID] = cannedUser()
	return &windowedClient{FakeSlackClient: fake, tss: tss, pageSize: pageSize, parents: map[string]bool{}}
}

func (w *windowedClient) GetConversationHistory(_ context.Context, _ string, opts *slackapi.HistoryOptions) (*slackapi.HistoryResponse, error) {
	w.calls = append(w.calls, *opts)
	if w.failAfter > 0 && len(w.calls) > w.failAfter {
		if w.failErr != nil {
			return nil, w.failErr
		}
		return nil, errors.New("write tcp 127.0.0.1:9222: broken pipe")
	}
	upper := opts.Latest
	if opts.Cursor != "" {
		upper = opts.Cursor
	}
	var window []slackapi.Message
	for _, ts := range slices.Backward(w.tss) {
		if ts > opts.Oldest && (upper == "" || ts < upper) {
			msg := pageMessage(ts, "message "+ts)
			if w.parents[ts] {
				msg.ReplyCount = 1
			}
			window = append(window, msg)
		}
	}
	if len(window) <= w.pageSize {
		return historyPage(window, false, ""), nil
	}
	page := window[:w.pageSize]
	return historyPage(page, true, page[len(page)-1].TS), nil
}

// resumeTS returns the nth message ts of the resume fixtures.
func resumeTS(n int) string { return fmt.Sprintf("1712150400.%06d", n) }

func resumeTSs(ns ...int) []string {
	tss := make([]string, len(ns))
	for i, n := range ns {
		tss[i] = resumeTS(n)
	}
	return tss
}

// failingEmitter accepts records through the embedded fake and rejects the
// one whose ts is failTS.
type failingEmitter struct {
	FakeRecordEmitter
	failTS string
}

func (f *failingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r.TS == f.failTS {
		return errors.New("transport: connection refused")
	}
	return f.FakeRecordEmitter.Emit(ctx, r)
}

// resumeRun runs one pass over client and store and returns the summary and
// the ts values emitted.
func resumeRun(t *testing.T, client SlackClient, store StateStore, full bool) (*RunSummary, []string) {
	t.Helper()
	opts := validOptions(t)
	emitter := &FakeRecordEmitter{}
	opts.Client, opts.Emitter, opts.Full = client, emitter, full
	summary := runCollectorWithStore(t, opts, store)
	return summary, emittedTSs(emitter)
}

// checkpointOf returns the stored checkpoint of the resume conversation.
func checkpointOf(t *testing.T, store StateStore) ConversationState {
	t.Helper()
	state, err := store.Load()
	if err != nil {
		t.Fatalf("loading state: %v", err)
	}
	checkpoint := state.Conversations[resumeID]
	if checkpoint == nil {
		t.Fatalf("no checkpoint stored for %s", resumeID)
	}
	return *checkpoint
}

func assertBackfill(t *testing.T, store StateStore, newest, oldest string) {
	t.Helper()
	checkpoint := checkpointOf(t, store)
	want := BackfillState{NewestTS: newest, OldestTS: oldest}
	if checkpoint.LastSeenTS != "" || checkpoint.Backfill == nil || *checkpoint.Backfill != want {
		t.Fatalf("checkpoint = %+v (backfill %+v), want no last_seen_ts and backfill %+v", checkpoint, checkpoint.Backfill, want)
	}
}

func assertComplete(t *testing.T, store StateStore, lastSeen string) {
	t.Helper()
	checkpoint := checkpointOf(t, store)
	if checkpoint.LastSeenTS != lastSeen || checkpoint.Backfill != nil {
		t.Fatalf("checkpoint = %+v, want last_seen_ts %s and no backfill", checkpoint, lastSeen)
	}
}

// TestCollect_Resume_RepeatedFailuresConverge is issue #251's regression
// test: every run fails after two page fetches, which used to restart the
// walk each time and never finish.
func TestCollect_Resume_RepeatedFailuresConverge(t *testing.T) {
	tss := resumeTSs(1, 2, 3, 4, 5, 6, 7, 8, 9)
	store := &MemoryStateStore{}
	var emitted []string
	for run := 1; ; run++ {
		if run > 10 {
			t.Fatalf("the walk did not converge in 10 runs; emitted %v", emitted)
		}
		client := newWindowedClient(2, tss...)
		client.failAfter = 2
		summary, got := resumeRun(t, client, store, false)
		emitted = append(emitted, got...)
		if summary.Conversations[0].Err == nil {
			break
		}
	}
	assertComplete(t, store, resumeTS(9))

	want := slices.Clone(tss)
	slices.Reverse(want)
	if !slices.Equal(emitted, want) {
		t.Errorf("emitted across runs = %v, want every message exactly once: %v", emitted, want)
	}
}

// TestCollect_Resume_SavesThreadsWithThePage checks that a completed page's
// threads are saved with it. Without them, a walk that fails later would
// fetch and classify every reply again.
func TestCollect_Resume_SavesThreadsWithThePage(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(1, resumeTSs(1, 2)...)
	client.failAfter = 1
	client.parents[resumeTS(2)] = true
	client.Replies[resumeID] = map[string][]*slackapi.RepliesResponse{
		resumeTS(2): {repliesPage([]slackapi.Message{pageMessage(resumeTS(3), "reply")}, false, "")},
	}
	resumeRun(t, client, store, false)
	assertBackfill(t, store, resumeTS(2), resumeTS(2))
	if got, want := checkpointOf(t, store).Threads[resumeTS(2)], resumeTS(3); got != want {
		t.Errorf("thread checkpoint = %q, want %q", got, want)
	}
}

// TestCollect_Resume_NewMessagesFirstThenRemainder pins FR-001 and FR-002:
// the saved range, the two windows a resumed run asks for, and the result.
func TestCollect_Resume_NewMessagesFirstThenRemainder(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(2, resumeTSs(1, 2, 3, 4, 5)...)
	client.failAfter = 1
	summary, emitted := resumeRun(t, client, store, false)
	if summary.Conversations[0].Err == nil || summary.Conversations[0].NewLastSeenTS != "" {
		t.Fatalf("result = %+v, want a failure without a checkpoint candidate", summary.Conversations[0])
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (page one was saved)")
	}
	if want := resumeTSs(5, 4); !slices.Equal(emitted, want) {
		t.Errorf("first run emitted %v, want %v", emitted, want)
	}
	assertBackfill(t, store, resumeTS(5), resumeTS(4))

	client = newWindowedClient(2, resumeTSs(1, 2, 3, 4, 5, 6, 7)...)
	summary, emitted = resumeRun(t, client, store, false)
	if err := summary.Conversations[0].Err; err != nil {
		t.Fatalf("resumed conversation err = %v, want nil", err)
	}
	if want := resumeTSs(7, 6, 3, 2, 1); !slices.Equal(emitted, want) {
		t.Errorf("resumed run emitted %v, want %v (new messages, then the remainder)", emitted, want)
	}
	if got, want := client.calls[0].Oldest, resumeTS(5); got != want {
		t.Errorf("first resumed call oldest = %q, want %q", got, want)
	}
	if got, want := client.calls[1].Latest, resumeTS(4); got != want {
		t.Errorf("second resumed call latest = %q, want %q", got, want)
	}
	if got, want := summary.Conversations[0].NewLastSeenTS, resumeTS(7); got != want {
		t.Errorf("NewLastSeenTS = %q, want %q", got, want)
	}
	assertComplete(t, store, resumeTS(7))
}

// TestCollect_Resume_FailureAfterNewMessagesKeepsThem fails a resumed run
// between its two windows: the newer messages stay collected.
func TestCollect_Resume_FailureAfterNewMessagesKeepsThem(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(2, resumeTSs(1, 2, 3, 4)...)
	client.failAfter = 1
	resumeRun(t, client, store, false)

	client = newWindowedClient(2, resumeTSs(1, 2, 3, 4, 5)...)
	client.failAfter = 1
	resumeRun(t, client, store, false)
	assertBackfill(t, store, resumeTS(5), resumeTS(3))
}

// TestCollect_Resume_FailureAmongNewMessagesKeepsSavedRange fails a resumed
// run partway through the newer messages. Saving there would claim a range
// with a gap in it, so the saved range stays as it was.
func TestCollect_Resume_FailureAmongNewMessagesKeepsSavedRange(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(1, resumeTSs(1, 2, 3)...)
	client.failAfter = 1
	resumeRun(t, client, store, false)

	client = newWindowedClient(1, resumeTSs(1, 2, 3, 4, 5)...)
	client.failAfter = 1
	_, emitted := resumeRun(t, client, store, false)
	if want := resumeTSs(5); !slices.Equal(emitted, want) {
		t.Fatalf("failed run emitted %v, want %v", emitted, want)
	}
	assertBackfill(t, store, resumeTS(3), resumeTS(3))

	_, emitted = resumeRun(t, newWindowedClient(1, resumeTSs(1, 2, 3, 4, 5)...), store, false)
	if want := resumeTSs(5, 4, 2, 1); !slices.Equal(emitted, want) {
		t.Errorf("next run emitted %v, want %v", emitted, want)
	}
	assertComplete(t, store, resumeTS(5))
}

// TestCollect_Resume_PartialPageIsNotSaved pins FR-001's MUST NOT: a page
// that fails partway is emitted again in full.
func TestCollect_Resume_PartialPageIsNotSaved(t *testing.T) {
	store := &MemoryStateStore{}
	opts := validOptions(t)
	opts.Client = newWindowedClient(2, resumeTSs(1, 2, 3, 4, 5, 6)...)
	opts.Emitter = &failingEmitter{failTS: resumeTS(3)}
	runCollectorWithStore(t, opts, store)
	assertBackfill(t, store, resumeTS(6), resumeTS(5))

	_, emitted := resumeRun(t, newWindowedClient(2, resumeTSs(1, 2, 3, 4, 5, 6)...), store, false)
	if want := resumeTSs(4, 3, 2, 1); !slices.Equal(emitted, want) {
		t.Errorf("resumed run emitted %v, want %v", emitted, want)
	}
}

// TestCollect_Resume_LateReplyDoesNotAdvancePastHistory pins FR-003: a reply
// newer than every history message must not become the checkpoint, or the
// next run would skip messages posted before it.
func TestCollect_Resume_LateReplyDoesNotAdvancePastHistory(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(1, resumeTSs(1, 2)...)
	client.failAfter = 1
	resumeRun(t, client, store, false)

	client = newWindowedClient(1, resumeTSs(1, 2)...)
	client.parents[resumeTS(1)] = true
	client.Replies[resumeID] = map[string][]*slackapi.RepliesResponse{
		resumeTS(1): {repliesPage([]slackapi.Message{pageMessage(resumeTS(9), "late reply")}, false, "")},
	}
	_, emitted := resumeRun(t, client, store, false)
	if want := resumeTSs(1, 9); !slices.Equal(emitted, want) {
		t.Fatalf("resumed run emitted %v, want %v", emitted, want)
	}
	assertComplete(t, store, resumeTS(2))
	if got, want := checkpointOf(t, store).Threads[resumeTS(1)], resumeTS(9); got != want {
		t.Errorf("thread checkpoint = %q, want %q", got, want)
	}
}

// lateReplyClient posts channel message 5, and then reply 9 to message 1's
// thread, between a run's history fetch and its replies fetch.
type lateReplyClient struct{ *windowedClient }

func newLateReplyClient() *lateReplyClient {
	client := newWindowedClient(10, resumeTSs(1, 2)...)
	client.parents[resumeTS(1)] = true
	client.Replies[resumeID] = map[string][]*slackapi.RepliesResponse{
		resumeTS(1): {repliesPage([]slackapi.Message{pageMessage(resumeTS(9), "late reply")}, false, "")},
	}
	return &lateReplyClient{client}
}

func (l *lateReplyClient) GetConversationReplies(ctx context.Context, id, ts string, opts *slackapi.RepliesOptions) (*slackapi.RepliesResponse, error) {
	l.tss = resumeTSs(1, 2, 5)
	return l.windowedClient.GetConversationReplies(ctx, id, ts, opts)
}

// TestCollect_Checkpoint_MessagePostedMidWalkIsCollectedNext is issue #253's
// regression test: the late reply used to become last_seen_ts, so the next
// run skipped the channel message posted before it (FR-007).
func TestCollect_Checkpoint_MessagePostedMidWalkIsCollectedNext(t *testing.T) {
	tests := []struct {
		name  string
		saved string
		full  bool
		first []string
	}{
		{name: "first walk", first: resumeTSs(2, 1, 9)},
		{name: "incremental walk", saved: "1712150300.000000", first: resumeTSs(2, 1, 9)},
		{name: "full walk", saved: resumeTS(1), full: true, first: resumeTSs(2, 1, 9)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &MemoryStateStore{}
			if tt.saved != "" {
				state := &CollectorState{Conversations: map[string]*ConversationState{resumeID: {LastSeenTS: tt.saved}}}
				if err := store.Save(state); err != nil {
					t.Fatalf("seeding state: %v", err)
				}
			}
			_, emitted := resumeRun(t, newLateReplyClient(), store, tt.full)
			if !slices.Equal(emitted, tt.first) {
				t.Fatalf("first run emitted %v, want %v", emitted, tt.first)
			}
			assertComplete(t, store, resumeTS(2))
			if got, want := checkpointOf(t, store).Threads[resumeTS(1)], resumeTS(9); got != want {
				t.Errorf("thread checkpoint = %q, want %q", got, want)
			}

			next := func() *windowedClient {
				client := newLateReplyClient().windowedClient
				client.tss = resumeTSs(1, 2, 5)
				return client
			}
			if _, emitted = resumeRun(t, next(), store, false); !slices.Equal(emitted, resumeTSs(5)) {
				t.Errorf("next run emitted %v, want only the message posted mid-walk %v", emitted, resumeTSs(5))
			}
			writes := store.Writes
			if _, emitted = resumeRun(t, next(), store, false); len(emitted) != 0 || store.Writes != writes {
				t.Errorf("idle run emitted %v with %d saves, want neither", emitted, store.Writes-writes)
			}
		})
	}
}

// TestCollect_Checkpoint_RecheckedReplyDoesNotAdvance pins FR-007 for a
// parent collected by an earlier run. Its late reply is fetched through the
// latest_reply gate, not inline, and is newer than the checkpoint and than
// channel message 5, posted mid-walk.
func TestCollect_Checkpoint_RecheckedReplyDoesNotAdvance(t *testing.T) {
	tests := []struct {
		name   string
		edited *slackapi.Edited
		first  []string
	}{
		{name: "unchanged parent", first: resumeTSs(9)},
		{name: "edited parent", edited: &slackapi.Edited{User: cannedUser().ID, TS: resumeTS(8)}, first: resumeTSs(1, 9)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &MemoryStateStore{}
			state := &CollectorState{Conversations: map[string]*ConversationState{resumeID: {
				LastSeenTS: resumeTS(2),
				Threads:    map[string]string{resumeTS(1): resumeTS(1)},
			}}}
			if err := store.Save(state); err != nil {
				t.Fatalf("seeding state: %v", err)
			}

			parent := pageMessage(resumeTS(1), "parent")
			parent.ReplyCount, parent.LatestReply, parent.Edited = 1, resumeTS(9), tt.edited
			client := NewFakeSlackClient()
			client.Users[cannedUser().ID] = cannedUser()
			client.History[resumeID] = []*slackapi.HistoryResponse{historyPage([]slackapi.Message{parent}, false, "")}
			client.Replies[resumeID] = map[string][]*slackapi.RepliesResponse{
				resumeTS(1): {repliesPage([]slackapi.Message{pageMessage(resumeTS(9), "late reply")}, false, "")},
			}
			if _, emitted := resumeRun(t, client, store, false); !slices.Equal(emitted, tt.first) {
				t.Fatalf("first run emitted %v, want %v", emitted, tt.first)
			}
			assertComplete(t, store, resumeTS(2))
			if got, want := checkpointOf(t, store).Threads[resumeTS(1)], resumeTS(9); got != want {
				t.Errorf("thread checkpoint = %q, want %q", got, want)
			}

			next := newWindowedClient(10, resumeTSs(1, 2, 5)...)
			if _, emitted := resumeRun(t, next, store, false); !slices.Equal(emitted, resumeTSs(5)) {
				t.Errorf("next run emitted %v, want only the message posted mid-walk %v", emitted, resumeTSs(5))
			}
		})
	}
}

// TestCollect_Resume_OutOfOrderPageDropsPosition pins FR-006. The newer page
// fails while it is emitted, so the position must be gone before that.
func TestCollect_Resume_OutOfOrderPageDropsPosition(t *testing.T) {
	store := &MemoryStateStore{}
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	client.History[resumeID] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage(resumeTS(1), "one")}, true, "page-2"),
		historyPage([]slackapi.Message{pageMessage(resumeTS(2), "newer")}, true, "page-3"),
	}
	opts.Emitter = &failingEmitter{failTS: resumeTS(2)}
	runCollectorWithStore(t, opts, store)
	if checkpoint := checkpointOf(t, store); checkpoint.LastSeenTS != "" || checkpoint.Backfill != nil {
		t.Errorf("checkpoint = %+v, want neither last_seen_ts nor backfill", checkpoint)
	}
}

// TestCollect_Resume_OutOfOrderRemainderDropsPosition pins FR-006 for the
// remainder below a saved range, where the range's own oldest_ts already
// bounds the first page.
func TestCollect_Resume_OutOfOrderRemainderDropsPosition(t *testing.T) {
	tests := []struct {
		name  string
		pages []string
	}{
		{name: "first page is above the range", pages: resumeTSs(9)},
		{name: "later page is above an earlier one", pages: resumeTSs(5, 6)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &MemoryStateStore{}
			first := newWindowedClient(1, resumeTSs(7, 8)...)
			first.failAfter = 1
			resumeRun(t, first, store, false)
			assertBackfill(t, store, resumeTS(8), resumeTS(8))

			client := NewFakeSlackClient()
			client.Users[cannedUser().ID] = cannedUser()
			history := []*slackapi.HistoryResponse{historyPage(nil, false, "")}
			for _, ts := range tt.pages {
				history = append(history, historyPage([]slackapi.Message{pageMessage(ts, "message")}, true, "next"))
			}
			client.History[resumeID] = history
			opts := validOptions(t)
			opts.Client = client
			// The last page fails while it is emitted, so the
			// position must be gone before that.
			opts.Emitter = &failingEmitter{failTS: tt.pages[len(tt.pages)-1]}
			runCollectorWithStore(t, opts, store)
			if checkpoint := checkpointOf(t, store); checkpoint.LastSeenTS != "" || checkpoint.Backfill != nil {
				t.Errorf("checkpoint = %+v (backfill %+v), want neither last_seen_ts nor backfill", checkpoint, checkpoint.Backfill)
			}
		})
	}
}

// TestCollect_Resume_OutOfOrderNewMessagesDoNotWidenRange serves message 9,
// posted mid-walk, on a page after messages 7 and 6, and never serves 8. The
// range must stop at 7, so that the next run asks for 8 (FR-006).
func TestCollect_Resume_OutOfOrderNewMessagesDoNotWidenRange(t *testing.T) {
	store := &MemoryStateStore{}
	first := newWindowedClient(1, resumeTSs(4, 5)...)
	first.failAfter = 1
	resumeRun(t, first, store, false)
	assertBackfill(t, store, resumeTS(5), resumeTS(5))

	client := NewFakeSlackClient()
	client.Users[cannedUser().ID] = cannedUser()
	client.History[resumeID] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage(resumeTS(7), "seven"), pageMessage(resumeTS(6), "six")}, true, "next"),
		historyPage([]slackapi.Message{pageMessage(resumeTS(9), "nine")}, false, ""),
		historyPage([]slackapi.Message{pageMessage(resumeTS(4), "four")}, false, ""),
	}
	resumeRun(t, client, store, false)
	assertComplete(t, store, resumeTS(7))

	_, emitted := resumeRun(t, newWindowedClient(5, resumeTSs(4, 5, 6, 7, 8, 9)...), store, false)
	if want := resumeTSs(9, 8); !slices.Equal(emitted, want) {
		t.Errorf("next run emitted %v, want %v", emitted, want)
	}
}

// TestMemoryStateStore_CopiesBackfill checks that a stored state shares no
// backfill with the state it was saved from.
func TestMemoryStateStore_CopiesBackfill(t *testing.T) {
	backfill := &BackfillState{NewestTS: resumeTS(2), OldestTS: resumeTS(1)}
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{Conversations: map[string]*ConversationState{resumeID: {Backfill: backfill}}}); err != nil {
		t.Fatalf("Save() error = %v, want nil", err)
	}
	backfill.OldestTS = resumeTS(2)
	assertBackfill(t, store, resumeTS(2), resumeTS(1))
}

// TestCollect_Resume_FullLeavesPositionUntilComplete checks that --full
// restarts from the top, does not disturb a saved position when it fails,
// and clears it when it completes.
func TestCollect_Resume_FullLeavesPositionUntilComplete(t *testing.T) {
	store := &MemoryStateStore{}
	client := newWindowedClient(1, resumeTSs(1, 2, 3, 4)...)
	client.failAfter = 2
	resumeRun(t, client, store, false)
	assertBackfill(t, store, resumeTS(4), resumeTS(3))

	client = newWindowedClient(1, resumeTSs(1, 2, 3, 4)...)
	client.failAfter = 1
	resumeRun(t, client, store, true)
	assertBackfill(t, store, resumeTS(4), resumeTS(3))

	_, emitted := resumeRun(t, newWindowedClient(1, resumeTSs(1, 2, 3, 4)...), store, true)
	if want := resumeTSs(4, 3, 2, 1); !slices.Equal(emitted, want) {
		t.Errorf("--full emitted %v, want %v", emitted, want)
	}
	assertComplete(t, store, resumeTS(4))
}

// observingEmitter calls observe before accepting each record.
type observingEmitter struct {
	FakeRecordEmitter
	observe func(*rawrecord.MessageRecord)
}

func (o *observingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	o.observe(r)
	return o.FakeRecordEmitter.Emit(ctx, r)
}

// TestCollect_Save_CompletedConversationIsOnDiskBeforeTheNext pins FR-004 at
// the moment a kill would matter: while the second conversation is still
// being emitted.
func TestCollect_Save_CompletedConversationIsOnDiskBeforeTheNext(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry(resumeID, "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	opts := validOptions(t)
	opts.Scope = *scope
	opts.ConfigDir = t.TempDir()
	client := opts.Client.(*FakeSlackClient)
	client.History[resumeID] = []*slackapi.HistoryResponse{historyPage([]slackapi.Message{pageMessage(resumeTS(1), "one")}, false, "")}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{historyPage([]slackapi.Message{pageMessage(resumeTS(2), "two")}, false, "")}

	var onDisk string
	opts.Emitter = &observingEmitter{observe: func(r *rawrecord.MessageRecord) {
		if r.ConversationID == "C056QRS78E" {
			data, err := os.ReadFile(filepath.Join(opts.ConfigDir, StateFileName))
			if err != nil {
				t.Errorf("reading state during the second conversation: %v", err)
			}
			onDisk = string(data)
		}
	}}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if _, err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if want := `"last_seen_ts":"` + resumeTS(1) + `"`; !strings.Contains(onDisk, want) {
		t.Errorf("state during the second conversation = %s, want it to hold %s", onDisk, want)
	}
}

// flakyStore fails its first failures Save calls.
type flakyStore struct {
	MemoryStateStore
	failures int
}

func (f *flakyStore) Save(state *CollectorState) error {
	if f.failures > 0 {
		f.failures--
		return errors.New("no space left on device")
	}
	return f.MemoryStateStore.Save(state)
}

// TestCollect_Save_FailureIsRetriedThenReported checks that a transient save
// failure is repaired and a lasting one reaches Run's error return.
func TestCollect_Save_FailureIsRetriedThenReported(t *testing.T) {
	tests := []struct {
		name     string
		failures int
		wantErr  string
	}{
		{name: "transient", failures: 1},
		{name: "lasting", failures: 100, wantErr: "collector: persisting checkpoint state: no space left on device"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			opts.Client = newWindowedClient(2, resumeTS(1))
			c, err := New(opts)
			if err != nil {
				t.Fatalf("New() error = %v, want nil", err)
			}
			store := &flakyStore{failures: tt.failures}
			c.store = store
			_, err = c.Run(context.Background())
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run() error = %v, want nil (a later save repaired it)", err)
			}
			assertComplete(t, store, resumeTS(1))
		})
	}
}

// TestConversationState_Validate_Backfill covers the state file's new field.
func TestConversationState_Validate_Backfill(t *testing.T) {
	valid := BackfillState{NewestTS: resumeTS(2), OldestTS: resumeTS(1)}
	tests := []struct {
		name     string
		lastSeen string
		backfill BackfillState
		wantErr  string
	}{
		{name: "valid", backfill: valid},
		{name: "malformed newest", backfill: BackfillState{NewestTS: "x", OldestTS: resumeTS(1)}, wantErr: "newest_ts"},
		{name: "malformed oldest", backfill: BackfillState{NewestTS: resumeTS(1)}, wantErr: "oldest_ts"},
		{name: "inverted", backfill: BackfillState{NewestTS: resumeTS(1), OldestTS: resumeTS(2)}, wantErr: "is after"},
		{name: "completed walk", lastSeen: resumeTS(3), backfill: valid, wantErr: "last_seen_ts is already"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (&ConversationState{LastSeenTS: tt.lastSeen, Backfill: &tt.backfill}).Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want an error containing %q", err, tt.wantErr)
			}
		})
	}
}

// TestCollect_Save_AuthAbortReportsBothFailures checks that a run whose
// authentication and checkpoint save both fail reports both (FR-005).
func TestCollect_Save_AuthAbortReportsBothFailures(t *testing.T) {
	opts := validOptions(t)
	client := newWindowedClient(1, resumeTSs(1, 2)...)
	client.failAfter = 1
	client.failErr = &slackapi.AuthError{Code: "invalid_auth"}
	opts.Client = client
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c.store = &flakyStore{failures: 100}
	_, err = c.Run(context.Background())
	if !IsAuthError(err) {
		t.Errorf("Run() error = %v, want an authentication failure", err)
	}
	if err == nil || !strings.Contains(err.Error(), "no space left on device") {
		t.Errorf("Run() error = %v, want it to name the failed save", err)
	}
}

// TestCollect_Save_AuthAbortDuringUserRefresh checks FR-005 for an abort
// after the conversations finished: they stay saved, no user advancement is,
// and the next run emits the tracked user's profile again. The author who
// was first seen in the aborted run is the design's known limit.
func TestCollect_Save_AuthAbortDuringUserRefresh(t *testing.T) {
	store := &MemoryStateStore{}
	run := func(client *windowedClient) ([]string, error) {
		t.Helper()
		opts := validOptions(t)
		users := &FakeUserEmitter{}
		opts.Client, opts.UserEmitter = client, users
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New() error = %v, want nil", err)
		}
		c.store = store
		_, err = c.Run(context.Background())
		return emittedUserIDs(users), err
	}

	// userA sorts before the standard author, so it is emitted and staged
	// before the abort.
	userA := *cannedUser()
	userA.ID = "U000AAA00"
	newClient := func() *windowedClient {
		client := newWindowedClient(2, resumeTS(1))
		client.Users[userA.ID] = &userA
		return client
	}
	if err := store.Save(&CollectorState{Users: UserState{userA.ID: 1}}); err != nil {
		t.Fatalf("seeding state: %v", err)
	}

	client := newClient()
	client.UserErrors[cannedUser().ID] = []error{&slackapi.AuthError{Code: "invalid_auth"}}
	emitted, err := run(client)
	if !IsAuthError(err) {
		t.Fatalf("Run() error = %v, want an authentication failure", err)
	}
	if want := []string{userA.ID}; !slices.Equal(emitted, want) {
		t.Fatalf("aborted run emitted users %v, want %v", emitted, want)
	}
	assertComplete(t, store, resumeTS(1))
	state, err := store.Load()
	if err != nil {
		t.Fatalf("loading state: %v", err)
	}
	if got := state.Users[userA.ID]; got != 1 {
		t.Errorf("stored user update = %d, want the seeded 1", got)
	}

	emitted, err = run(newClient())
	if err != nil {
		t.Fatalf("next Run() error = %v, want nil", err)
	}
	if want := []string{userA.ID}; !slices.Equal(emitted, want) {
		t.Errorf("next run emitted users %v, want %v", emitted, want)
	}
}

// noSaveBackfill is the saveBackfillFunc of tests that call
// collectConversation directly and have no state to save.
func noSaveBackfill(string, *BackfillState, map[string]string) {}
