package collector

import (
	"slices"
	"testing"

	"github.com/jflowers/get-out/pkg/slackapi"
)

// TestCollect_FullRestream_CheckpointNeverMovesBackward pins FR-012's
// non-regression property at the collector level (the specs/007 tasks.md
// traceability row for `greatestSeen := storedLastSeen`): a full re-stream
// (Options.Full, the --full flag) re-fetches history without the stored
// checkpoint as the oldest bound and re-emits messages at or before that
// checkpoint, while the stored checkpoint itself never moves backward —
// the walk's candidate seeds from the stored LastSeenTS, so re-collected
// history cannot rewind it. The boundary-skip behavior the flag suspends
// is pinned separately by TestCollect_Stream_BoundaryMessage_SkippedViaLastSeenComparison;
// this test covers what --full changes about it and what it must not.
func TestCollect_FullRestream_CheckpointNeverMovesBackward(t *testing.T) {
	const (
		storedLastSeen   = "1712150400.000200"
		olderThanStored  = "1712150300.000100"
		seededLastSeenAt = "2026-12-04T12:00:00Z"
	)

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	// One page repeating already-collected history: one message strictly
	// older than the stored checkpoint and one landing exactly on it —
	// the messages the incremental boundary rule would skip.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage(olderThanStored, "older than the stored checkpoint"),
			pageMessage(storedLastSeen, "exactly at the stored checkpoint"),
		}, false, ""),
	}

	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: storedLastSeen, LastSeenAt: seededLastSeenAt},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	// The --full flag (FR-012): the walk ignores the stored checkpoint.
	opts.Full = true
	summary := runCollectorWithStore(t, opts, store)
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}

	// The re-stream re-fetched from oldest: the fetch omitted the oldest
	// bound an incremental run would carry (FR-005's request shape), and
	// both boundary-side messages re-emitted.
	if got, want := len(client.HistoryCalls), 1; got != want {
		t.Fatalf("history calls = %d, want %d", got, want)
	}
	if got, want := client.HistoryCalls[0].Oldest, ""; got != want {
		t.Errorf("history call oldest = %q, want %q (a full re-stream does not bound the fetch by the stored checkpoint)", got, want)
	}
	if got, want := emittedTSs(emitter), []string{olderThanStored, storedLastSeen}; !slices.Equal(got, want) {
		t.Errorf("emitted ts = %v, want %v (a full re-stream re-emits messages at or before the stored checkpoint)", got, want)
	}
	if got, want := result.MessagesEmitted, 2; got != want {
		t.Errorf("MessagesEmitted = %d, want %d", got, want)
	}

	// The walk reported the stored checkpoint as its candidate — not
	// older, not empty — which is what keeps promotion below a no-op.
	if got, want := result.NewLastSeenTS, storedLastSeen; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the candidate seeds from the stored checkpoint and cannot move backward)", got, want)
	}

	// FR-012 non-regression: the stored checkpoint is unchanged — the ts
	// itself and the diagnostic timestamp, which is only re-stamped on a
	// genuine advancement (an equal candidate is not one).
	state, err := store.Load()
	if err != nil {
		t.Fatalf("loading state after the full re-stream: %v", err)
	}
	checkpoint := state.Conversations["C012ABC34D"]
	if checkpoint == nil || checkpoint.LastSeenTS != storedLastSeen {
		t.Errorf("checkpoint after the full re-stream = %+v, want last_seen_ts %s (a full re-stream never moves the checkpoint backward)", checkpoint, storedLastSeen)
	}
	if checkpoint != nil && checkpoint.LastSeenAt != seededLastSeenAt {
		t.Errorf("LastSeenAt after the full re-stream = %q, want the seeded %q (an equal candidate is not an advancement)", checkpoint.LastSeenAt, seededLastSeenAt)
	}
}
