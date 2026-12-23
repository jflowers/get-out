package collector

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// The collect-since fixtures: midnight UTC on sinceDate, and the ts values
// around it.
const (
	sinceDate     = "2024-04-03"
	sinceMidnight = "1712102400.000000"
	sinceBefore   = "1712102399.999999"
)

// sinceTS returns the ts n seconds after midnight on sinceDate.
func sinceTS(n int) string { return fmt.Sprintf("%d.000000", 1712102400+n) }

func sinceTSs(ns ...int) []string {
	tss := make([]string, len(ns))
	for i, n := range ns {
		tss[i] = sinceTS(n)
	}
	return tss
}

// sinceRun runs one pass with collectSince set on the resume conversation
// and returns the ts values emitted.
func sinceRun(t *testing.T, client SlackClient, store StateStore, since string, full bool) []string {
	t.Helper()
	entry := convEntry(resumeID, "engineering", models.ConversationTypeChannel, true)
	entry.CollectSince = since
	scope, err := NewCollectionScope([]config.ConversationConfig{entry})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	opts := validOptions(t)
	emitter := &FakeRecordEmitter{}
	opts.Client, opts.Emitter, opts.Full, opts.Scope = client, emitter, full, *scope
	runCollectorWithStore(t, opts, store)
	return emittedTSs(emitter)
}

func seededStore(t *testing.T, checkpoint ConversationState) *MemoryStateStore {
	t.Helper()
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{Conversations: map[string]*ConversationState{resumeID: &checkpoint}}); err != nil {
		t.Fatalf("seeding state: %v", err)
	}
	return store
}

// TestCollect_Since_FirstWalkStopsAtTheDate pins FR-003's boundary and
// FR-004: midnight itself is collected, the microsecond before is not, and
// one page past the date ends the walk.
func TestCollect_Since_FirstWalkStopsAtTheDate(t *testing.T) {
	tss := append(sinceTSs(-9, -8, -7, -6, -5), sinceBefore, sinceMidnight, sinceTS(1), sinceTS(2))
	client := newWindowedClient(2, tss...)
	store := &MemoryStateStore{}

	emitted := sinceRun(t, client, store, sinceDate, false)
	if want := []string{sinceTS(2), sinceTS(1), sinceMidnight}; !slices.Equal(emitted, want) {
		t.Errorf("emitted %v, want %v", emitted, want)
	}
	// Pages: {2,1}, {midnight,before}, {-5,-6} and no more.
	if len(client.calls) != 3 {
		t.Errorf("history calls = %d, want 3", len(client.calls))
	}
	// The page order Slack uses for a request with oldest and no latest is
	// undocumented, so the date is never sent (design decision 2).
	for i, call := range client.calls {
		if call.Oldest != "" {
			t.Errorf("call %d sent oldest %q, want none", i, call.Oldest)
		}
	}
	assertComplete(t, store, sinceTS(2))

	// The next run is an ordinary incremental one.
	client.tss = append(client.tss, sinceTS(3))
	if emitted = sinceRun(t, client, store, sinceDate, false); !slices.Equal(emitted, sinceTSs(3)) {
		t.Errorf("next run emitted %v, want %v", emitted, sinceTSs(3))
	}
}

func TestCollect_Since_UnsetReadsEverything(t *testing.T) {
	client := newWindowedClient(2, sinceTSs(-3, -2, -1, 1)...)
	if emitted := sinceRun(t, client, &MemoryStateStore{}, "", false); !slices.Equal(emitted, sinceTSs(1, -1, -2, -3)) {
		t.Errorf("emitted %v, want the whole history", emitted)
	}
}

// TestCollect_Since_AppliesPerConversation covers FR-001's scenario: one
// conversation's date does not bound another in the same scope.
func TestCollect_Since_AppliesPerConversation(t *testing.T) {
	const undatedID = "C099ZZZ99"
	dated := convEntry(resumeID, "dated", models.ConversationTypeChannel, true)
	dated.CollectSince = sinceDate
	undated := convEntry(undatedID, "undated", models.ConversationTypeChannel, true)
	scope, err := NewCollectionScope([]config.ConversationConfig{dated, undated})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()
	client.Users[cannedUser().ID] = cannedUser()
	for _, id := range scope.IDs {
		client.History[id] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{pageMessage(sinceTS(1), "after"), pageMessage(sinceTS(-1), "before")}, false, ""),
		}
	}
	emitter := &FakeRecordEmitter{}
	opts := validOptions(t)
	opts.Client, opts.Emitter, opts.Scope = client, emitter, *scope
	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})

	got := map[string]int{}
	for _, result := range summary.Conversations {
		got[result.ConversationID] = result.MessagesEmitted
	}
	if got[resumeID] != 1 || got[undatedID] != 2 {
		t.Errorf("messages emitted = %v, want 1 for %s and 2 for %s", got, resumeID, undatedID)
	}
}

func TestCollect_Since_FullWalkStopsAtTheDate(t *testing.T) {
	client := newWindowedClient(2, sinceTSs(-6, -5, -4, -3, -2, -1, 1, 2)...)
	store := seededStore(t, ConversationState{LastSeenTS: sinceTS(2)})
	if emitted := sinceRun(t, client, store, sinceDate, true); !slices.Equal(emitted, sinceTSs(2, 1)) {
		t.Errorf("emitted %v, want %v", emitted, sinceTSs(2, 1))
	}
	if len(client.calls) != 2 {
		t.Errorf("history calls = %d, want 2", len(client.calls))
	}
	assertComplete(t, store, sinceTS(2))
}

// TestCollect_Since_IncrementalWalkSkipsBeforeTheDate covers a date later
// than the checkpoint. The walk reads its whole window: the page order of a
// request with oldest is not relied on.
func TestCollect_Since_IncrementalWalkSkipsBeforeTheDate(t *testing.T) {
	client := NewFakeSlackClient()
	client.Users[cannedUser().ID] = cannedUser()
	client.History[resumeID] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage(sinceTS(-2), "a"), pageMessage(sinceTS(-3), "b")}, true, "next"),
		historyPage([]slackapi.Message{pageMessage(sinceTS(2), "c"), pageMessage(sinceTS(1), "d")}, false, ""),
	}
	store := seededStore(t, ConversationState{LastSeenTS: sinceTS(-9)})
	if emitted := sinceRun(t, client, store, sinceDate, false); !slices.Equal(emitted, sinceTSs(2, 1)) {
		t.Errorf("emitted %v, want %v", emitted, sinceTSs(2, 1))
	}
	assertComplete(t, store, sinceTS(2))
}

// TestCollect_Since_NoExceptionForEditsOrThreads pins that the date is
// harder than the checkpoint, which lets edits and late replies through.
func TestCollect_Since_NoExceptionForEditsOrThreads(t *testing.T) {
	edited := pageMessage(sinceTS(-2), "edited")
	edited.Edited = &slackapi.Edited{User: "U012ABC34D", TS: sinceTS(5)}
	parent := pageMessage(sinceTS(-3), "parent")
	parent.ReplyCount, parent.LatestReply = 1, sinceTS(4)
	parent.User = "U0OLDUSER"

	for _, tt := range []struct {
		name  string
		saved string
		full  bool
	}{
		{name: "first walk"},
		{name: "incremental walk", saved: sinceTS(-1)},
		{name: "full walk", saved: sinceTS(-1), full: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := NewFakeSlackClient()
			client.Users[cannedUser().ID] = cannedUser()
			client.History[resumeID] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{pageMessage(sinceTS(1), "kept"), edited, parent}, false, ""),
			}
			store := &MemoryStateStore{}
			if tt.saved != "" {
				store = seededStore(t, ConversationState{LastSeenTS: tt.saved})
			}
			if emitted := sinceRun(t, client, store, sinceDate, tt.full); !slices.Equal(emitted, sinceTSs(1)) {
				t.Errorf("emitted %v, want %v", emitted, sinceTSs(1))
			}
			if len(client.RepliesCalls) != 0 {
				t.Errorf("replies calls = %v, want none", client.RepliesCalls)
			}
			// U0OLDUSER is not seeded, so refreshing it would have failed
			// the run.
			assertComplete(t, store, sinceTS(1))
		})
	}
}

// TestCollect_Since_MovedBackMidWalk pins FR-005: messages the date dropped
// are not part of the saved range, so an earlier date gets them.
func TestCollect_Since_MovedBackMidWalk(t *testing.T) {
	tss := sinceTSs(-3, -2, -1, 1, 2)
	client := newWindowedClient(3, tss...)
	client.failAfter = 1
	store := &MemoryStateStore{}

	if emitted := sinceRun(t, client, store, sinceDate, false); !slices.Equal(emitted, sinceTSs(2, 1)) {
		t.Fatalf("first run emitted %v, want %v", emitted, sinceTSs(2, 1))
	}
	assertBackfill(t, store, sinceTS(2), sinceTS(1))

	if emitted := sinceRun(t, newWindowedClient(3, tss...), store, "2024-04-02", false); !slices.Equal(emitted, sinceTSs(-1, -2, -3)) {
		t.Errorf("second run emitted %v, want %v", emitted, sinceTSs(-1, -2, -3))
	}
	assertComplete(t, store, sinceTS(2))
}

// TestCollect_Since_SetMidWalk ends a first walk whose saved range already
// reaches past the date.
func TestCollect_Since_SetMidWalk(t *testing.T) {
	client := newWindowedClient(2, sinceTSs(-9, -8, -7, -6, -5, 1, 2)...)
	store := seededStore(t, ConversationState{Backfill: &BackfillState{NewestTS: sinceTS(2), OldestTS: sinceTS(-5)}})
	if emitted := sinceRun(t, client, store, sinceDate, false); len(emitted) != 0 {
		t.Errorf("emitted %v, want nothing", emitted)
	}
	// One call for newer messages, one page past the date.
	if len(client.calls) != 2 {
		t.Errorf("history calls = %d, want 2", len(client.calls))
	}
	assertComplete(t, store, sinceTS(2))
}

// TestCollect_Since_NothingAfterTheDate leaves no checkpoint behind, so a
// message posted later is still collected.
func TestCollect_Since_NothingAfterTheDate(t *testing.T) {
	client := newWindowedClient(2, sinceTSs(-3, -2, -1)...)
	store := &MemoryStateStore{}
	if emitted := sinceRun(t, client, store, sinceDate, false); len(emitted) != 0 || store.Writes != 0 {
		t.Errorf("emitted %v with %d saves, want neither", emitted, store.Writes)
	}
	client.tss = append(client.tss, sinceTS(1))
	if emitted := sinceRun(t, client, store, sinceDate, false); !slices.Equal(emitted, sinceTSs(1)) {
		t.Errorf("next run emitted %v, want %v", emitted, sinceTSs(1))
	}
}

// TestNew_RejectsInvalidCollectSince holds a hand-built scope to the same
// rule as a loaded one (FR-002).
func TestNew_RejectsInvalidCollectSince(t *testing.T) {
	opts := validOptions(t)
	entry := opts.Scope.ByID[resumeID]
	entry.CollectSince = "09/01/2026"
	opts.Scope.ByID[resumeID] = entry
	if _, err := New(opts); err == nil || !strings.Contains(err.Error(), resumeID) || !strings.Contains(err.Error(), "09/01/2026") {
		t.Errorf("New() error = %v, want one naming the conversation and the value", err)
	}
}
