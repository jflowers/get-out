package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// validOptions returns Options New accepts: a one-conversation scope built
// through NewCollectionScope, the in-package fakes, and a Slack-shaped team
// ID. Tests mutate the field they exercise before calling New.
func validOptions(t *testing.T) Options {
	t.Helper()
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	return Options{
		Client:  NewFakeSlackClient(),
		Scope:   *scope,
		Emitter: &FakeRecordEmitter{},
		TeamID:  "T012ABCD9",
	}
}

// stubRedactor satisfies Redactor so wiring assertions can pass a non-nil
// Options.Redactor. New never calls Redact, so its body is unreachable in
// these tests.
type stubRedactor struct{}

// Redact returns zero values; it exists only to give Options.Redactor a
// non-nil value.
func (stubRedactor) Redact(msg slackapi.Message) (rawrecord.RedactionInfo, json.RawMessage, *string) {
	return rawrecord.RedactionInfo{}, nil, nil
}

func TestNew_RejectsEmptyScope(t *testing.T) {
	// FR-003: scope is the access-control boundary, so Options carrying no
	// authorized conversation fail construction with an error naming the
	// missing scope. Scope is checked first (data-model.md's New
	// contract), so a caller passing several invalid options learns about
	// the scope before anything else.
	const wantErr = "Options.Scope is empty: no conversations are authorized for collection"
	tests := []struct {
		name   string
		modify func(o *Options)
	}{
		{
			name:   "ZeroValueScope",
			modify: func(o *Options) { o.Scope = CollectionScope{} },
		},
		{
			name: "EmptyIDs",
			modify: func(o *Options) {
				o.Scope = CollectionScope{IDs: []string{}, ByID: map[string]config.ConversationConfig{}}
			},
		},
		{
			name: "EmptyScopeReportedBeforeOtherInvalidOptions",
			modify: func(o *Options) {
				o.Scope = CollectionScope{}
				o.TeamID = "../raw"
				o.Client = nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			tt.modify(&opts)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestNew_RejectsTeamIDOutsideSafeCharset(t *testing.T) {
	// Options.TeamID becomes RecordPath's team segment, so New rejects any
	// value the rawrecord ^[A-Z0-9]+$ identity rule bars — the empty
	// string, traversal segments, separators, lowercase, whitespace —
	// before a path is ever derived (research.md, "Path and temp-file
	// safety"; the T051 security-control test builds on this rejection).
	tests := []struct {
		name   string
		teamID string
	}{
		{name: "EmptyTeamID", teamID: ""},
		{name: "TraversalSegments", teamID: "../raw"},
		{name: "Lowercase", teamID: "t012abcd9"},
		{name: "Separator", teamID: "T012-ABCD"},
		{name: "LeadingWhitespace", teamID: " T012ABCD9"},
		{name: "Unicode", teamID: "T012éABCD"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			opts.TeamID = tt.teamID
			wantErr := fmt.Sprintf("Options.TeamID %q must match the rawrecord safe-ID charset ^[A-Z0-9]+$", tt.teamID)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestNew_RejectsNilRequiredCollaborators(t *testing.T) {
	// Client and Emitter are documented required on Options; New enforces
	// that at construction so a wiring bug fails fast with an error naming
	// the missing collaborator instead of panicking inside a
	// launchd-scheduled Run.
	tests := []struct {
		name    string
		modify  func(o *Options)
		wantErr string
	}{
		{
			name:    "NilClient",
			modify:  func(o *Options) { o.Client = nil },
			wantErr: "Options.Client is nil: the collector requires a Slack client",
		},
		{
			name:    "NilEmitter",
			modify:  func(o *Options) { o.Emitter = nil },
			wantErr: "Options.Emitter is nil: the collector requires a record emitter",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			tt.modify(&opts)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, tt.wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestNew_WiresValidatedOptions(t *testing.T) {
	// New is a pure constructor: it copies the validated collaborators onto
	// the Collector and performs no I/O — state stays nil and the store
	// unwired until Run and the state-persistence layer engage them.
	opts := validOptions(t)
	opts.Redactor = stubRedactor{}
	client, emitter := opts.Client, opts.Emitter

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if c == nil {
		t.Fatal("New() = nil collector, want non-nil")
	}
	if c.client != client {
		t.Errorf("c.client = %v, want the Options.Client instance", c.client)
	}
	if c.emitter != emitter {
		t.Errorf("c.emitter = %v, want the Options.Emitter instance", c.emitter)
	}
	if _, ok := c.redactor.(stubRedactor); !ok {
		t.Errorf("c.redactor = %T, want the Options.Redactor instance (stubRedactor)", c.redactor)
	}
	if got, want := c.teamID, "T012ABCD9"; got != want {
		t.Errorf("c.teamID = %q, want %q", got, want)
	}
	if len(c.scope.IDs) != 1 || c.scope.IDs[0] != "C012ABC34D" {
		t.Errorf("c.scope.IDs = %v, want [C012ABC34D]", c.scope.IDs)
	}
	if entry, ok := c.scope.ByID["C012ABC34D"]; !ok || entry.Name != "engineering" {
		t.Errorf("c.scope.ByID[C012ABC34D] = %+v (ok=%t), want the engineering entry", entry, ok)
	}
	if c.state != nil {
		t.Errorf("c.state = %+v, want nil (New performs no I/O; Run loads state)", c.state)
	}
	if c.store != nil {
		t.Errorf("c.store = %v, want nil (state persistence wires the store)", c.store)
	}
}

func TestNew_AcceptsNilRedactor(t *testing.T) {
	// FR-011: redaction unconfigured is a valid state — a nil Redactor
	// constructs a collector that will emit unredacted records.
	opts := validOptions(t)

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil (nil Redactor is valid)", err)
	}
	if c.redactor != nil {
		t.Errorf("c.redactor = %v, want nil (unconfigured redaction)", c.redactor)
	}
}

// pageMessage returns a minimal Slack message for ts that
// buildMessageRecord accepts: a user author — the record contract
// requires a non-empty author identity — and one line of text. Test ts
// values carry six-digit fractions so lexicographic order is
// chronological order, the property the walk's comparisons rely on
// (research.md Decision 4).
func pageMessage(ts, text string) slackapi.Message {
	return slackapi.Message{
		Type: "message",
		User: "U012ABC34D",
		Text: text,
		TS:   ts,
	}
}

// historyPage returns one canned conversations.history page carrying
// msgs in the order the fake serves them — the order the walk observes —
// plus the has_more flag and next_cursor that drive cursor advancement.
func historyPage(msgs []slackapi.Message, hasMore bool, nextCursor string) *slackapi.HistoryResponse {
	return &slackapi.HistoryResponse{
		OK:               true,
		Messages:         msgs,
		HasMore:          hasMore,
		ResponseMetadata: slackapi.ResponseMetadata{NextCursor: nextCursor},
	}
}

// runCollectorWithStore runs one collection pass over opts' scope with
// store injected through the unexported field — the sanctioned test path
// Run's documentation names — and returns the summary. It fails the test
// on construction or run errors so test bodies assert walk behavior
// only.
func runCollectorWithStore(t *testing.T, opts Options, store StateStore) *RunSummary {
	t.Helper()
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c.store = store
	summary, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	return summary
}

// emittedTSs returns the ts of every recorded emission, in order, so
// tests assert the observed emission order directly.
func emittedTSs(emitter *FakeRecordEmitter) []string {
	tss := make([]string, 0, len(emitter.Records))
	for _, r := range emitter.Records {
		tss = append(tss, r.TS)
	}
	return tss
}

func TestCollect_Stream_FiftyPageCursorChain_EmitsAllMessagesInOrder(t *testing.T) {
	// US-1 acceptance scenario 1 (FR-004): a conversation of 10,000
	// messages across 50 cursor-linked pages streams to completion — one
	// conversations.history call per page, each page's next_cursor carried
	// to the following request, and every message emitted exactly once in
	// the order the pages served it. The fake serves pages strictly in
	// seeded order and fails loudly once the queue runs dry, so 50 calls
	// means the chain ended at has_more false; 10,000 emissions means no
	// page was skipped on the way. Bounded memory is SC-001's concern and
	// is proven separately by the T021 benchmark — this test pins the
	// functional cursor contract.
	const (
		wantPages = 50
		perPage   = historyPageLimit // the spec states the page budget in 200-message pages
	)
	wantMessages := wantPages * perPage

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	wantEmitted := make([]string, 0, wantMessages)
	pages := make([]*slackapi.HistoryResponse, 0, wantPages)
	for p := 0; p < wantPages; p++ {
		msgs := make([]slackapi.Message, 0, perPage)
		for m := 0; m < perPage; m++ {
			k := p*perPage + m
			// Six-digit fractions keep every ts fixed-width, so the
			// strictly increasing message index doubles as the expected
			// emission order (research.md Decision 4).
			ts := fmt.Sprintf("1712150400.%06d", k)
			msgs = append(msgs, pageMessage(ts, fmt.Sprintf("page %d message %d", p+1, m+1)))
			wantEmitted = append(wantEmitted, ts)
		}
		hasMore := p < wantPages-1
		next := ""
		if hasMore {
			next = fmt.Sprintf("cursor-page-%02d", p+1)
		}
		pages = append(pages, historyPage(msgs, hasMore, next))
	}
	client.History["C012ABC34D"] = pages

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(client.HistoryCalls), wantPages; got != want {
		t.Fatalf("history calls = %d, want %d (one request per page; the chain must end at has_more false, not early)", got, want)
	}
	for i, call := range client.HistoryCalls {
		if got, want := call.ChannelID, "C012ABC34D"; got != want {
			t.Errorf("history call %d channel = %q, want %q", i, got, want)
		}
		if got, want := call.Limit, historyPageLimit; got != want {
			t.Errorf("history call %d limit = %d, want %d (the spec's 200-message page size)", i, got, want)
		}
		// FR-005: a first run omits oldest on every request of the walk,
		// not only the first.
		if got, want := call.Oldest, ""; got != want {
			t.Errorf("history call %d oldest = %q, want %q (first run; FR-005)", i, got, want)
		}
		wantCursor := ""
		if i > 0 {
			wantCursor = fmt.Sprintf("cursor-page-%02d", i)
		}
		if got, want := call.Cursor, wantCursor; got != want {
			t.Errorf("history call %d cursor = %q, want %q (the previous page's next_cursor)", i, got, want)
		}
	}
	// US-1 acceptance scenario 3: the run reports the pages and messages
	// it streamed.
	if got, want := result.PagesStreamed, wantPages; got != want {
		t.Errorf("PagesStreamed = %d, want %d", got, want)
	}
	if got, want := result.MessagesEmitted, wantMessages; got != want {
		t.Errorf("MessagesEmitted = %d, want %d", got, want)
	}
	gotTSs := emittedTSs(emitter)
	if got, want := len(gotTSs), len(wantEmitted); got != want {
		t.Fatalf("emitted %d records, want %d (every message exactly once)", got, want)
	}
	if !slices.Equal(gotTSs, wantEmitted) {
		// Report the first divergence, not 10,000 values.
		for i := range wantEmitted {
			if gotTSs[i] != wantEmitted[i] {
				t.Fatalf("emitted ts diverges from page order at index %d: got %q, want %q", i, gotTSs[i], wantEmitted[i])
			}
		}
	}
	if got, want := result.NewLastSeenTS, wantEmitted[len(wantEmitted)-1]; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the greatest ts emitted)", got, want)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the walk advanced the checkpoint)")
	}
}

func TestCollect_Stream_EmptyPageWithHasMore_AdvancesViaCursor(t *testing.T) {
	// Spec edge case: conversations.history may return an empty page
	// with has_more true and a next_cursor — the walk MUST advance via
	// that cursor and keep streaming, not treat the empty page as
	// completion.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage(nil, true, "cursor-after-empty"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "first after the empty page"),
			pageMessage("1712150400.000200", "second after the empty page"),
		}, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(client.HistoryCalls), 2; got != want {
		t.Fatalf("history calls = %d, want %d (the empty page must advance the walk, not complete it)", got, want)
	}
	if got, want := client.HistoryCalls[0].Cursor, ""; got != want {
		t.Errorf("first history call cursor = %q, want %q", got, want)
	}
	if got, want := client.HistoryCalls[1].Cursor, "cursor-after-empty"; got != want {
		t.Errorf("second history call cursor = %q, want %q (advance via the empty page's next_cursor)", got, want)
	}
	if got, want := emittedTSs(emitter), []string{"1712150400.000100", "1712150400.000200"}; !slices.Equal(got, want) {
		t.Errorf("emitted ts = %v, want %v", got, want)
	}
	if got, want := result.PagesStreamed, 2; got != want {
		t.Errorf("PagesStreamed = %d, want %d (an empty page that advanced was still streamed)", got, want)
	}
	if got, want := result.MessagesEmitted, 2; got != want {
		t.Errorf("MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q", got, want)
	}
}

func TestCollect_Stream_OldestWindow_FirstRunVsIncrementalRun(t *testing.T) {
	// FR-005's two request shapes: on a first run — no stored checkpoint
	// for the conversation — the walk MUST NOT set oldest, so every
	// message in scope is candidate-new; on an incremental run the walk
	// MUST request history from the stored last_seen_ts so only genuinely
	// new messages arrive. The fake mirrors the request options and an
	// omitted option records as its zero value, so call.Oldest == "" is
	// the omitted shape at this interface. The window is a request
	// parameter only: the walk still skips boundary messages itself
	// rather than trusting the window — the rule the next test pins.
	tests := []struct {
		name            string
		seedLastSeen    string
		pages           []*slackapi.HistoryResponse
		wantEmitted     []string
		wantNewLastSeen string
	}{
		{
			name:         "FirstRunOmitsOldest",
			seedLastSeen: "",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "first-run message one"),
					pageMessage("1712150400.000200", "first-run message two"),
				}, false, ""),
			},
			wantEmitted:     []string{"1712150400.000100", "1712150400.000200"},
			wantNewLastSeen: "1712150400.000200",
		},
		{
			name:         "IncrementalRunCarriesStoredCheckpoint",
			seedLastSeen: "1712150400.000200",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "new since the checkpoint"),
					pageMessage("1712150400.000400", "newer still"),
				}, false, ""),
			},
			wantEmitted:     []string{"1712150400.000300", "1712150400.000400"},
			wantNewLastSeen: "1712150400.000400",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)
			client.History["C012ABC34D"] = tt.pages

			store := &MemoryStateStore{}
			if tt.seedLastSeen != "" {
				seed := &CollectorState{
					Conversations: map[string]*ConversationState{
						"C012ABC34D": {LastSeenTS: tt.seedLastSeen},
					},
				}
				if err := store.Save(seed); err != nil {
					t.Fatalf("seeding MemoryStateStore: %v", err)
				}
			}

			summary := runCollectorWithStore(t, opts, store)
			result := summary.Conversations[0]

			if result.Err != nil {
				t.Fatalf("conversation err = %v, want nil", result.Err)
			}
			if got, want := len(client.HistoryCalls), len(tt.pages); got != want {
				t.Fatalf("history calls = %d, want %d", got, want)
			}
			for i, call := range client.HistoryCalls {
				// The unified pin: the omitted shape on a first run ("")
				// and the stored checkpoint on an incremental run — the
				// seeded value in both table cases.
				if got, want := call.Oldest, tt.seedLastSeen; got != want {
					t.Errorf("history call %d oldest = %q, want %q (FR-005's request shape for this run)", i, got, want)
				}
			}
			if got, want := emittedTSs(emitter), tt.wantEmitted; !slices.Equal(got, want) {
				t.Errorf("emitted ts = %v, want %v", got, want)
			}
			if got, want := result.MessagesEmitted, len(tt.wantEmitted); got != want {
				t.Errorf("MessagesEmitted = %d, want %d", got, want)
			}
			if got, want := result.NewLastSeenTS, tt.wantNewLastSeen; got != want {
				t.Errorf("NewLastSeenTS = %q, want %q", got, want)
			}
		})
	}
}

func TestCollect_Stream_BoundaryMessage_SkippedViaLastSeenComparison(t *testing.T) {
	// FR-005's boundary rule: the walk requests oldest = last_seen_ts but
	// never trusts the window to exclude the boundary message itself. The
	// message whose ts equals the checkpoint — the one an inclusive window
	// would return — and anything older are skipped by the walk's own
	// ts <= last_seen_ts comparison, while genuinely new messages flow.
	// That is the at-least-once posture: re-observing a collected message
	// is cheap, trusting the window and missing an edit or late reply is
	// not. The unedited boundary skip is also what keeps an empty re-run
	// at zero emissions (FR-019); the edited-boundary exception is pinned
	// separately by TestCollect_EditedBoundaryMessage_EmitsRevisionNotSkipped.
	const lastSeen = "1712150400.000200"
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "older than the checkpoint; a loose window may still return it"),
			pageMessage("1712150400.000200", "the boundary message at exactly last_seen_ts"),
			pageMessage("1712150400.000300", "genuinely new since the last run"),
		}, false, ""),
	}

	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: lastSeen},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	summary := runCollectorWithStore(t, opts, store)
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(client.HistoryCalls), 1; got != want {
		t.Fatalf("history calls = %d, want %d", got, want)
	}
	if got, want := client.HistoryCalls[0].Oldest, lastSeen; got != want {
		t.Errorf("history call oldest = %q, want %q (the incremental window is the stored checkpoint)", got, want)
	}
	if got, want := emittedTSs(emitter), []string{"1712150400.000300"}; !slices.Equal(got, want) {
		t.Errorf("emitted ts = %v, want %v (messages at or before last_seen_ts are skipped via ts <= last_seen_ts)", got, want)
	}
	if got, want := result.MessagesEmitted, 1; got != want {
		t.Errorf("MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := result.EditsEmitted, 0; got != want {
		t.Errorf("EditsEmitted = %d, want %d (an unedited boundary message is a skip, not a revision)", got, want)
	}
	if got, want := result.DeletesEmitted, 0; got != want {
		t.Errorf("DeletesEmitted = %d, want %d", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000300"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (only the new message advances the checkpoint)", got, want)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the checkpoint advanced to the new message)")
	}
}

func TestCollect_OutOfOrderTS_EmitsObservedOrderAndAdvancesGreatest(t *testing.T) {
	// Spec edge case: conversations.history may return messages out of
	// ts order within a page and across pages. The walk MUST emit records
	// in the order observed — never re-sorted — and derive last-seen
	// advancement from the greatest ts seen across all pages, not from
	// page order or the last ts observed.
	tests := []struct {
		name            string
		pages           []*slackapi.HistoryResponse
		wantEmitted     []string
		wantNewLastSeen string
	}{
		{
			name: "WithinOnePage",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "newest first"),
					pageMessage("1712150400.000100", "oldest in the middle"),
					pageMessage("1712150400.000200", "in-between last"),
				}, false, ""),
			},
			wantEmitted:     []string{"1712150400.000300", "1712150400.000100", "1712150400.000200"},
			wantNewLastSeen: "1712150400.000300",
		},
		{
			name: "LastObservedInFinalPageIsOlderThanGreatest",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000200", "page one low"),
					pageMessage("1712150400.000250", "page one high"),
				}, true, "page-two"),
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "the greatest overall"),
					pageMessage("1712150400.000150", "older than page one"),
				}, false, ""),
			},
			wantEmitted:     []string{"1712150400.000200", "1712150400.000250", "1712150400.000300", "1712150400.000150"},
			wantNewLastSeen: "1712150400.000300",
		},
		{
			name: "GreatestInEarlierPage",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "greatest up front"),
				}, true, "page-two"),
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000200", "later page is older"),
				}, false, ""),
			},
			wantEmitted:     []string{"1712150400.000300", "1712150400.000200"},
			wantNewLastSeen: "1712150400.000300",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)
			client.History["C012ABC34D"] = tt.pages

			summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
			result := summary.Conversations[0]

			if result.Err != nil {
				t.Fatalf("conversation err = %v, want nil", result.Err)
			}
			if got, want := emittedTSs(emitter), tt.wantEmitted; !slices.Equal(got, want) {
				t.Errorf("emitted ts = %v, want %v (observed order, never re-sorted)", got, want)
			}
			if got, want := result.MessagesEmitted, len(tt.wantEmitted); got != want {
				t.Errorf("MessagesEmitted = %d, want %d", got, want)
			}
			if got, want := result.NewLastSeenTS, tt.wantNewLastSeen; got != want {
				t.Errorf("NewLastSeenTS = %q, want %q (greatest ts seen, not the last observed)", got, want)
			}
			if !summary.StateAdvanced {
				t.Errorf("StateAdvanced = false, want true (the checkpoint advanced to %q)", tt.wantNewLastSeen)
			}
		})
	}
}

func TestCollect_NoNewMessages_CheckpointDoesNotAdvance(t *testing.T) {
	// ConversationResult.NewLastSeenTS is empty when the checkpoint did
	// not advance — no new data was found — and RunSummary.StateAdvanced
	// stays false, the signal the save-if-advanced rule keys on (FR-019,
	// SC-002's zero-side-effect empty run).
	tests := []struct {
		name           string
		seedLastSeen   string
		pages          []*slackapi.HistoryResponse
		wantSeedWrites int
	}{
		{
			name:         "AllMessagesAtOrBeforeStoredCheckpoint",
			seedLastSeen: "1712150400.000200",
			pages: []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "older than the checkpoint"),
					pageMessage("1712150400.000200", "the boundary message itself"),
				}, false, ""),
			},
			wantSeedWrites: 1,
		},
		{
			name:         "EmptyConversationOnFirstRun",
			seedLastSeen: "",
			pages: []*slackapi.HistoryResponse{
				historyPage(nil, false, ""),
			},
			wantSeedWrites: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)
			client.History["C012ABC34D"] = tt.pages

			store := &MemoryStateStore{}
			if tt.seedLastSeen != "" {
				seed := &CollectorState{
					Conversations: map[string]*ConversationState{
						"C012ABC34D": {LastSeenTS: tt.seedLastSeen},
					},
				}
				if err := store.Save(seed); err != nil {
					t.Fatalf("seeding MemoryStateStore: %v", err)
				}
			}

			summary := runCollectorWithStore(t, opts, store)
			result := summary.Conversations[0]

			if result.Err != nil {
				t.Fatalf("conversation err = %v, want nil", result.Err)
			}
			if got := result.NewLastSeenTS; got != "" {
				t.Errorf("NewLastSeenTS = %q, want empty (no advancement)", got)
			}
			if got := len(emitter.Records); got != 0 {
				t.Errorf("emitted %d records, want 0", got)
			}
			if summary.StateAdvanced {
				t.Error("StateAdvanced = true, want false")
			}
			if got, want := store.Writes, tt.wantSeedWrites; got != want {
				t.Errorf("MemoryStateStore.Writes = %d, want %d (Run must not save when nothing advanced)", got, want)
			}
		})
	}
}

func TestCollect_Deletion_EmitsTombstonePreservingIdentity(t *testing.T) {
	// FR-018 edge case: a message_deleted observation MUST emit a
	// tombstone MessageRecord — Deleted true — preserving the observed ts
	// and conversation_id. The record's subtype stays null per the
	// rawrecord contract — readers resolve tombstones from the flag
	// alone, never Slack subtypes — while raw preserves the deletion
	// event exactly as observed, and the author resolves through the
	// same rule as every record (here the identity the observation
	// carries).
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "a live message before the deletion"),
			{
				Type:    "message",
				Subtype: "message_deleted",
				User:    "U012ABC34D",
				TS:      "1712150400.000200",
			},
		}, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := emittedTSs(emitter), []string{"1712150400.000100", "1712150400.000200"}; !slices.Equal(got, want) {
		t.Fatalf("emitted ts = %v, want %v", got, want)
	}
	tombstone := emitter.Records[1]
	if !tombstone.Deleted {
		t.Error("tombstone.Deleted = false, want true (FR-018)")
	}
	if got, want := tombstone.TS, "1712150400.000200"; got != want {
		t.Errorf("tombstone.TS = %q, want %q (the observed ts is preserved)", got, want)
	}
	if got, want := tombstone.ConversationID, "C012ABC34D"; got != want {
		t.Errorf("tombstone.ConversationID = %q, want %q (the conversation identity is preserved)", got, want)
	}
	if tombstone.Subtype != nil {
		t.Errorf("tombstone.Subtype = %q, want nil (the deleted flag alone marks the tombstone)", *tombstone.Subtype)
	}
	var raw map[string]any
	if err := json.Unmarshal(tombstone.Raw, &raw); err != nil {
		t.Fatalf("unmarshaling tombstone raw: %v", err)
	}
	if got, want := raw["subtype"], "message_deleted"; got != want {
		t.Errorf("tombstone raw subtype = %v, want %v (raw keeps the deletion event as observed)", got, want)
	}
	if got, want := result.DeletesEmitted, 1; got != want {
		t.Errorf("DeletesEmitted = %d, want %d", got, want)
	}
	if got, want := result.MessagesEmitted, 2; got != want {
		t.Errorf("MessagesEmitted = %d, want %d (a tombstone is a MessageRecord emission too)", got, want)
	}
	if got, want := result.EditsEmitted, 0; got != want {
		t.Errorf("EditsEmitted = %d, want %d", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q", got, want)
	}
}

func TestCollect_EditedBoundaryMessage_EmitsRevisionNotSkipped(t *testing.T) {
	// FR-017 edge case: a message edited between runs keeps its original
	// ts, so the re-observation arrives at the checkpoint boundary where
	// the walk would otherwise skip it as already-collected history.
	// Carrying edit metadata is the observable difference, and the walk
	// MUST emit the re-observation as a new revision — same ts, updated
	// text and edited fields, and a content_sha256 over the re-observed
	// message that differs from the pre-edit hash, so the
	// (conversation_id, ts, content_sha256) dedup key appends rather
	// than drops it. The unedited re-observation below the boundary
	// stays skipped (FR-005), and a genuinely new message still flows
	// through normally.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	original := pageMessage("1712150400.000200", "the text as first collected")
	edited := pageMessage("1712150400.000200", "the text after the edit")
	edited.Edited = &slackapi.Edited{User: "U012ABC34D", TS: "1712150400.000250"}

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "older and unedited, skipped"),
			edited,
			pageMessage("1712150400.000300", "genuinely new since the last run"),
		}, false, ""),
	}

	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000200"},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	summary := runCollectorWithStore(t, opts, store)
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := emittedTSs(emitter), []string{"1712150400.000200", "1712150400.000300"}; !slices.Equal(got, want) {
		t.Fatalf("emitted ts = %v, want %v (the edited boundary revision and the new message; the unedited re-observation is skipped)", got, want)
	}

	revision := emitter.Records[0]
	if got, want := revision.TS, "1712150400.000200"; got != want {
		t.Errorf("revision.TS = %q, want %q (an edit keeps the original ts)", got, want)
	}
	if revision.Edited == nil {
		t.Fatal("revision.Edited = nil, want the observed edit metadata")
	}
	if got, want := revision.Edited.TS, "1712150400.000250"; got != want {
		t.Errorf("revision.Edited.TS = %q, want %q", got, want)
	}
	if revision.Text == nil {
		t.Fatal("revision.Text = nil, want the edited text")
	}
	if got, want := *revision.Text, "the text after the edit"; got != want {
		t.Errorf("revision.Text = %q, want %q", got, want)
	}

	// FR-017's dedup property: the revision's hash covers the re-observed
	// message — differing from the pre-edit message's hash — so the two
	// records for this ts are intentionally distinct downstream.
	originalRaw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshaling the pre-edit message: %v", err)
	}
	preEditHash, err := rawrecord.ContentHash(originalRaw)
	if err != nil {
		t.Fatalf("hashing the pre-edit message: %v", err)
	}
	if revision.ContentSHA256 == preEditHash {
		t.Errorf("revision.ContentSHA256 = pre-edit hash %s, want a different hash over the edited message", preEditHash)
	}
	editedRaw, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshaling the edited message: %v", err)
	}
	wantHash, err := rawrecord.ContentHash(editedRaw)
	if err != nil {
		t.Fatalf("hashing the edited message: %v", err)
	}
	if got := revision.ContentSHA256; got != wantHash {
		t.Errorf("revision.ContentSHA256 = %s, want the hash of the re-observed message %s", got, wantHash)
	}

	if got, want := result.EditsEmitted, 1; got != want {
		t.Errorf("EditsEmitted = %d, want %d", got, want)
	}
	if got, want := result.MessagesEmitted, 2; got != want {
		t.Errorf("MessagesEmitted = %d, want %d (a revision is a MessageRecord emission too)", got, want)
	}
	if got, want := result.DeletesEmitted, 0; got != want {
		t.Errorf("DeletesEmitted = %d, want %d", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000300"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the revision does not move the checkpoint; the new message does)", got, want)
	}
}

func TestCollect_AuthorlessDeletion_FailsConstruction(t *testing.T) {
	// The raw-record schema requires a non-empty user on every complete
	// record, and a deletion broadcast carries no author of its own —
	// Slack reports the event, not the deleted message's author. A
	// tombstone from an authorless observation cannot satisfy the
	// contract, so construction fails the conversation through the same
	// messageAuthor boundary every authorless message hits: fail loudly
	// rather than invent an author or emit a record Validate rejects.
	// Recovering the deleted message's author would need wire fields
	// pkg/slackapi does not model — a gap for a follow-up spec, not a
	// collector-side guess.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			{
				Type:    "message",
				Subtype: "message_deleted",
				TS:      "1712150400.000100",
			},
		}, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err == nil {
		t.Fatal("conversation err = nil, want the construction failure")
	}
	var convErr *ConversationError
	if !errors.As(result.Err, &convErr) || convErr.Op != OpConversationHistory {
		t.Errorf("conversation err = %v, want *ConversationError with op %q", result.Err, OpConversationHistory)
	}
	if want := "carries no user or bot_id to identify its author"; !strings.Contains(result.Err.Error(), want) {
		t.Errorf("conversation err = %v, want it to name the missing author (%q)", result.Err, want)
	}
	if got := len(opts.Emitter.(*FakeRecordEmitter).Records); got != 0 {
		t.Errorf("emitted %d records, want 0", got)
	}
}

func TestCollect_EmitFailure_CheckpointDoesNotAdvance(t *testing.T) {
	// FR-013, from the NewLastSeenTS side: a conversation that fails
	// mid-walk reports no checkpoint advancement, even though earlier
	// messages were emitted — the candidate is reported only after the
	// walk completes, so partial work never advances the checkpoint.
	// Staging discard and promote-after-success are the idempotence
	// layer's concern (T022).
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "emitted before the failure"),
			pageMessage("1712150400.000200", "the failing emission"),
			pageMessage("1712150400.000300", "never reached"),
		}, false, ""),
	}
	emitter.Errs = []error{nil, errors.New("ingest receiver rejected the record")}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err == nil {
		t.Fatal("conversation err = nil, want the emit failure")
	}
	var convErr *ConversationError
	if !errors.As(result.Err, &convErr) || convErr.Op != OpConversationHistory {
		t.Errorf("conversation err = %v, want *ConversationError with op %q", result.Err, OpConversationHistory)
	}
	if got, want := result.MessagesEmitted, 1; got != want {
		t.Errorf("MessagesEmitted = %d, want %d", got, want)
	}
	if got := result.NewLastSeenTS; got != "" {
		t.Errorf("NewLastSeenTS = %q, want empty (failed mid-walk; FR-013)", got)
	}
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false")
	}
}

func TestCollect_HistoryFailure_IsolatedPerConversation(t *testing.T) {
	// Spec edge case and NFR "Failure Isolation" (FR-013): a
	// conversations.history failure for one conversation is recorded on
	// that conversation's ConversationResult.Err, the remaining in-scope
	// conversations are still collected, and RunSummary reports every
	// conversation's outcome — the failed one's error alongside the
	// successful ones' emissions and advancements. Run itself returns no
	// error on partial success (runCollectorWithStore fails this test if
	// it does); its error return stays reserved for pre-run failures.
	//
	// The injected failure is not_in_channel, a per-conversation
	// condition — the collector has no seat in that one channel while
	// the rest of the scope stays fetchable — that classifies as none of
	// auth, not-found, or rate-limit, so it exercises the plain
	// per-conversation lane. The table moves the failure through the
	// scope so isolation holds regardless of position: before, between,
	// and after successful conversations.
	tests := []struct {
		name      string
		failingID string
	}{
		{name: "FirstConversationFails", failingID: "C012ABC34D"},
		{name: "MiddleConversationFails", failingID: "C056QRS78E"},
		{name: "LastConversationFails", failingID: "D056QRS12F"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope([]config.ConversationConfig{
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
				convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
				convEntry("D056QRS12F", "jane", models.ConversationTypeDM, true),
			})
			if err != nil {
				t.Fatalf("NewCollectionScope() error = %v, want nil", err)
			}
			opts := Options{
				Client:  NewFakeSlackClient(),
				Scope:   *scope,
				Emitter: &FakeRecordEmitter{},
				TeamID:  "T012ABCD9",
			}
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)

			// Every conversation serves one terminal page; the injected
			// error takes precedence over page serving for the failing
			// ID, so its seeded page is never consumed.
			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "engineering first"),
					pageMessage("1712150400.000200", "engineering second"),
				}, false, ""),
			}
			client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000150", "design middle"),
				}, false, ""),
			}
			client.History["D056QRS12F"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "dm last"),
				}, false, ""),
			}
			// A single entry is a persistent failure in the fake — it
			// stands for a history error the shared limiter already
			// failed to recover from.
			client.HistoryErrors[tt.failingID] = []error{
				&slackapi.APIError{Code: slackapi.ErrCodeNotInChannel},
			}

			summary := runCollectorWithStore(t, opts, &MemoryStateStore{})

			// wantEmitted and wantLastSeen carry the all-successful
			// expectations; the failing conversation's entries are
			// zeroed below because it emitted nothing and advanced no
			// checkpoint (FR-013).
			wantEmitted := map[string]int{
				"C012ABC34D": 2,
				"C056QRS78E": 1,
				"D056QRS12F": 1,
			}
			wantLastSeen := map[string]string{
				"C012ABC34D": "1712150400.000200",
				"C056QRS78E": "1712150400.000150",
				"D056QRS12F": "1712150400.000300",
			}
			wantEmitted[tt.failingID] = 0
			wantLastSeen[tt.failingID] = ""

			// Every in-scope conversation is reported, in the scope's
			// sorted ID order, successful or not.
			wantOrder := []string{"C012ABC34D", "C056QRS78E", "D056QRS12F"}
			if got, want := len(summary.Conversations), len(wantOrder); got != want {
				t.Fatalf("summary.Conversations = %d entries, want %d (one per in-scope conversation)", got, want)
			}
			for i, result := range summary.Conversations {
				id := wantOrder[i]
				if result.ConversationID != id {
					t.Fatalf("summary.Conversations[%d].ConversationID = %q, want %q (scope-sorted order)", i, result.ConversationID, id)
				}
				if id == tt.failingID {
					if result.Err == nil {
						t.Fatalf("conversation %s err = nil, want the conversations.history failure", id)
					}
					var convErr *ConversationError
					if !errors.As(result.Err, &convErr) || convErr.ConversationID != id || convErr.Op != OpConversationHistory {
						t.Errorf("conversation %s err = %v, want *ConversationError with op %q", id, result.Err, OpConversationHistory)
					}
					// Classification survives the wrap (errors.go
					// contract): the underlying Slack error stays
					// reachable for callers routing the failure.
					var apiErr *slackapi.APIError
					if !errors.As(result.Err, &apiErr) || apiErr.Code != slackapi.ErrCodeNotInChannel {
						t.Errorf("conversation %s err = %v, want a wrapped *slackapi.APIError with code %q", id, result.Err, slackapi.ErrCodeNotInChannel)
					}
					if got, want := result.PagesStreamed, 0; got != want {
						t.Errorf("conversation %s PagesStreamed = %d, want %d (the walk stops at the first failed fetch)", id, got, want)
					}
					if got, want := result.MessagesEmitted, 0; got != want {
						t.Errorf("conversation %s MessagesEmitted = %d, want %d", id, got, want)
					}
					if got, want := result.NewLastSeenTS, ""; got != want {
						t.Errorf("conversation %s NewLastSeenTS = %q, want %q (failed mid-run; FR-013)", id, got, want)
					}
					continue
				}
				if result.Err != nil {
					t.Errorf("conversation %s err = %v, want nil (only %s failed)", id, result.Err, tt.failingID)
				}
				if got, want := result.MessagesEmitted, wantEmitted[id]; got != want {
					t.Errorf("conversation %s MessagesEmitted = %d, want %d", id, got, want)
				}
				if got, want := result.NewLastSeenTS, wantLastSeen[id]; got != want {
					t.Errorf("conversation %s NewLastSeenTS = %q, want %q", id, got, want)
				}
			}

			// The walk stopped at the failed conversation's first fetch:
			// exactly one history call for the failing ID, no retry
			// storm against a channel the collector cannot read.
			failingCalls := 0
			for _, call := range client.HistoryCalls {
				if call.ChannelID == tt.failingID {
					failingCalls++
				}
			}
			if got, want := failingCalls, 1; got != want {
				t.Errorf("history calls for %s = %d, want %d", tt.failingID, got, want)
			}

			// Emissions carry only the successful conversations' records.
			wantTotal := 0
			for _, n := range wantEmitted {
				wantTotal += n
			}
			if got, want := len(emitter.Records), wantTotal; got != want {
				t.Fatalf("emitted %d records, want %d", got, want)
			}
			for _, r := range emitter.Records {
				if r.ConversationID == tt.failingID {
					t.Errorf("emitted a record for the failed conversation %s", tt.failingID)
				}
			}

			// The aggregate carries the failure while the run itself
			// stays a run: summary.Err joins the per-conversation
			// errors, and the successful conversations advanced.
			if summary.Err == nil {
				t.Fatal("summary.Err = nil, want the joined per-conversation failure")
			}
			var joined *ConversationError
			if !errors.As(summary.Err, &joined) || joined.ConversationID != tt.failingID {
				t.Errorf("summary.Err = %v, want the *ConversationError for %s inside the join", summary.Err, tt.failingID)
			}
			if !summary.StateAdvanced {
				t.Error("StateAdvanced = false, want true (the successful conversations advanced)")
			}
		})
	}
}

func TestCollect_AuthFailure_AbortsRunWithStateUntouched(t *testing.T) {
	// Spec auth edge case, the T050 contract test: an authentication
	// failure — 401 or any other IsAuthError condition — on any
	// conversation, even after earlier conversations succeeded, is a
	// global failure. The run MUST abort immediately (no further
	// conversations processed, every advancement candidate discarded, no
	// state file written so every checkpoint remains at its pre-run
	// value), and the surfaced typed error MUST carry no credential
	// material (spec NFR "Credential Hygiene").
	//
	// The table varies the auth-error shape because IsAuthError accepts
	// two: *slackapi.AuthError is the 401-class failure the task names;
	// *slackapi.APIError carrying an auth error code is the code-class
	// failure Slack's API surface also produces. Both must abort. The
	// AuthError case seeds its Message with credential material to pin
	// the surfaced rendering through Run's real surface — AuthError.Error
	// prints only Code, so even an error object holding material cannot
	// surface it (the same pin
	// TestTypedAuthErrors_CarryNoCredentialMaterial makes on the error
	// types). The APIError case constructs the production shape
	// (classifyError never populates Message): its rendering includes
	// Message when present, so seeding material there would test
	// pkg/slackapi's rendering rather than the collector's.
	token := "xoxc-123456789-123456789-123456789-123456789"
	dCookie := "xoxd-987654321-987654321-987654321-987654321"
	material := fmt.Sprintf("token %s, d=%s, Authorization: Bearer %s", token, dCookie, token)
	markers := []string{"xoxc", "xoxd", token, dCookie, "Authorization", "Bearer"}

	tests := []struct {
		name       string
		inject     error
		wantRunErr string
	}{
		{
			name:   "AuthErrorInvalidAuth",
			inject: &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth, Message: material},
			wantRunErr: "collector: aborting the run on authentication failure: " +
				"conversations.history C056QRS78E: authentication error: invalid_auth",
		},
		{
			name:   "APIErrorNotAuthed",
			inject: &slackapi.APIError{Code: slackapi.ErrCodeNotAuthed},
			wantRunErr: "collector: aborting the run on authentication failure: " +
				"conversations.history C056QRS78E: slack api error: not_authed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope([]config.ConversationConfig{
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
				convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
			})
			if err != nil {
				t.Fatalf("NewCollectionScope() error = %v, want nil", err)
			}
			client := NewFakeSlackClient()
			emitter := &FakeRecordEmitter{}

			// The first conversation succeeds and would advance past its
			// stored checkpoint — the candidate the abort must discard.
			// The second is seeded with a page its persistent auth error
			// takes precedence over, proving nothing is emitted or staged
			// for the failing conversation either.
			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "new since the checkpoint"),
					pageMessage("1712150400.000200", "newer still"),
				}, false, ""),
			}
			client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000300", "never emitted, the auth failure takes precedence"),
				}, false, ""),
			}
			client.HistoryErrors["C056QRS78E"] = []error{tt.inject}

			// Seed real checkpoint state through the production store so
			// "the state file is untouched" is asserted against bytes on
			// disk, and run through Options.ConfigDir so Run resolves the
			// same store it would in production.
			dir := t.TempDir()
			seedStore, err := NewFileStateStore(dir)
			if err != nil {
				t.Fatalf("NewFileStateStore() error = %v, want nil", err)
			}
			seed := &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {LastSeenTS: "1712150400.000050"},
					"C056QRS78E": {LastSeenTS: "1712150400.000060"},
				},
			}
			if err := seedStore.Save(seed); err != nil {
				t.Fatalf("seeding collector state: %v", err)
			}
			statePath := filepath.Join(dir, StateFileName)
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatalf("reading the seeded state file: %v", err)
			}

			opts := Options{
				ConfigDir: dir,
				Client:    client,
				Scope:     *scope,
				Emitter:   emitter,
				TeamID:    "T012ABCD9",
			}
			c, err := New(opts)
			if err != nil {
				t.Fatalf("New() error = %v, want nil", err)
			}
			summary, runErr := c.Run(context.Background())

			// The run aborts: Run's error return is the abort signal,
			// rendered exactly as the pinned contract and carrying no
			// credential material — the wrap is static text and the
			// underlying auth error renders only its code.
			if runErr == nil {
				t.Fatalf("Run() = (%v, nil), want the auth-abort error", summary)
			}
			if summary == nil {
				t.Fatalf("Run() = (nil, %v), want the partial summary alongside the abort", runErr)
			}
			if got := runErr.Error(); got != tt.wantRunErr {
				t.Errorf("Run() error = %q, want %q", got, tt.wantRunErr)
			}
			for _, marker := range markers {
				if strings.Contains(runErr.Error(), marker) {
					t.Errorf("Run() error = %q, contains credential material %q", runErr.Error(), marker)
				}
			}
			// Classification survives the run-level wrap: callers route
			// the abort through IsAuthError, and errors.As still reaches
			// the conversation and the typed Slack failure for detail.
			if !IsAuthError(runErr) {
				t.Error("IsAuthError(runErr) = false, want true (the abort must stay classifiable)")
			}
			var convErr *ConversationError
			if !errors.As(runErr, &convErr) || convErr.ConversationID != "C056QRS78E" || convErr.Op != OpConversationHistory {
				t.Errorf("Run() error = %v, want the *ConversationError for C056QRS78E with op %q inside the wrap", runErr, OpConversationHistory)
			}
			var authErr *slackapi.AuthError
			var apiErr *slackapi.APIError
			switch typed := tt.inject.(type) {
			case *slackapi.AuthError:
				if !errors.As(runErr, &authErr) || authErr.Code != typed.Code {
					t.Errorf("Run() error = %v, want the wrapped *slackapi.AuthError with code %q", runErr, typed.Code)
				}
			case *slackapi.APIError:
				if !errors.As(runErr, &apiErr) || apiErr.Code != typed.Code {
					t.Errorf("Run() error = %v, want the wrapped *slackapi.APIError with code %q", runErr, typed.Code)
				}
			}

			// The summary reports the conversations attempted — the
			// first succeeded and emitted, the second failed with the
			// auth error — and claims no advancement anywhere: the
			// candidates were discarded with the run.
			if got, want := len(summary.Conversations), 2; got != want {
				t.Fatalf("summary.Conversations = %d entries, want %d", got, want)
			}
			first, second := summary.Conversations[0], summary.Conversations[1]
			if first.ConversationID != "C012ABC34D" || second.ConversationID != "C056QRS78E" {
				t.Fatalf("summary order = [%s, %s], want [C012ABC34D, C056QRS78E]", first.ConversationID, second.ConversationID)
			}
			if first.Err != nil {
				t.Errorf("first conversation err = %v, want nil (it succeeded before the abort)", first.Err)
			}
			if got, want := first.MessagesEmitted, 2; got != want {
				t.Errorf("first conversation MessagesEmitted = %d, want %d (its records stay valid)", got, want)
			}
			if got := first.NewLastSeenTS; got != "" {
				t.Errorf("first conversation NewLastSeenTS = %q, want empty (the abort discards every candidate)", got)
			}
			if second.Err == nil {
				t.Fatal("second conversation err = nil, want the auth failure")
			}
			if !IsAuthError(second.Err) {
				t.Error("IsAuthError(second conversation err) = false, want true")
			}
			if got, want := second.PagesStreamed, 0; got != want {
				t.Errorf("second conversation PagesStreamed = %d, want %d (the walk stops at the failed fetch)", got, want)
			}
			if got, want := second.MessagesEmitted, 0; got != want {
				t.Errorf("second conversation MessagesEmitted = %d, want %d", got, want)
			}
			if got := second.NewLastSeenTS; got != "" {
				t.Errorf("second conversation NewLastSeenTS = %q, want empty", got)
			}
			if summary.StateAdvanced {
				t.Error("summary.StateAdvanced = true, want false (no checkpoint advanced; the save rule must not fire)")
			}
			if summary.Err == nil {
				t.Error("summary.Err = nil, want the joined failures including the auth error")
			}

			// Emissions carry only the first conversation's records —
			// they remain valid because they were fetched while
			// authenticated; the auth-failing conversation emitted
			// nothing.
			if got, want := len(emitter.Records), 2; got != want {
				t.Fatalf("emitted %d records, want %d", got, want)
			}
			for _, r := range emitter.Records {
				if r.ConversationID == "C056QRS78E" {
					t.Errorf("emitted a record for the auth-failing conversation %s", r.ConversationID)
				}
			}

			// The state file is untouched: byte-equal before and after
			// the aborted run, and the loaded checkpoints are exactly
			// the pre-run values.
			after, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatalf("re-reading the state file: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("state file changed across the aborted run: before %q, after %q", before, after)
			}
			loaded, err := seedStore.Load()
			if err != nil {
				t.Fatalf("loading state after the aborted run: %v", err)
			}
			for id, wantTS := range map[string]string{
				"C012ABC34D": "1712150400.000050",
				"C056QRS78E": "1712150400.000060",
			} {
				checkpoint := loaded.Conversations[id]
				if checkpoint == nil || checkpoint.LastSeenTS != wantTS {
					t.Errorf("checkpoint %s = %+v, want LastSeenTS %q (every checkpoint remains at its pre-run value)", id, checkpoint, wantTS)
				}
			}
		})
	}
}

func TestCollect_AuthFailure_StopsBeforeFurtherConversations(t *testing.T) {
	// Spec auth edge case, "no further conversations are processed": an
	// auth failure on a middle conversation must stop the run before the
	// remaining scope is fetched — unlike per-conversation isolation
	// (FR-013), which collects the rest of the scope after a non-auth
	// failure (TestCollect_HistoryFailure_IsolatedPerConversation pins
	// that lane). A third conversation after the failing one proves the
	// break: it is never requested from Slack and never reported.
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
		convEntry("C078XYZ90A", "ops", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()
	emitter := &FakeRecordEmitter{}

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "collected before the abort"),
		}, false, ""),
	}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000200", "never emitted, the auth failure takes precedence"),
		}, false, ""),
	}
	// The third conversation's page is seeded so a run that failed to
	// break would fetch it; the assertions below are that it never
	// happens.
	client.History["C078XYZ90A"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000300", "must never be fetched"),
		}, false, ""),
	}
	client.HistoryErrors["C056QRS78E"] = []error{&slackapi.AuthError{Code: slackapi.ErrCodeTokenRevoked}}

	opts := Options{
		Client:  client,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	store := &MemoryStateStore{}
	c.store = store
	summary, runErr := c.Run(context.Background())

	if runErr == nil {
		t.Fatalf("Run() = (%v, nil), want the auth-abort error", summary)
	}
	if !IsAuthError(runErr) {
		t.Errorf("IsAuthError(runErr) = false, want true (classification must survive the run-level wrap)")
	}

	// Only the two attempted conversations are reported, in the scope's
	// sorted ID order; the third was never processed.
	if got, want := len(summary.Conversations), 2; got != want {
		t.Fatalf("summary.Conversations = %d entries, want %d (the third conversation was never processed)", got, want)
	}
	for i, id := range []string{"C012ABC34D", "C056QRS78E"} {
		if summary.Conversations[i].ConversationID != id {
			t.Fatalf("summary.Conversations[%d] = %q, want %q", i, summary.Conversations[i].ConversationID, id)
		}
	}
	if summary.Conversations[1].Err == nil {
		t.Error("second conversation err = nil, want the auth failure")
	}

	// The third conversation was never requested from Slack.
	thirdCalls := 0
	for _, call := range client.HistoryCalls {
		if call.ChannelID == "C078XYZ90A" {
			thirdCalls++
		}
	}
	if got, want := thirdCalls, 0; got != want {
		t.Errorf("history calls for C078XYZ90A = %d, want %d (the run stops at the auth failure)", got, want)
	}

	// The pre-abort conversation's records were emitted and stay valid,
	// but nothing advanced and no state was written for the aborted run.
	if got, want := len(emitter.Records), 1; got != want {
		t.Fatalf("emitted %d records, want %d (only the pre-abort conversation)", got, want)
	}
	if got := summary.Conversations[0].NewLastSeenTS; got != "" {
		t.Errorf("first conversation NewLastSeenTS = %q, want empty (candidates are discarded with the run)", got)
	}
	if summary.StateAdvanced {
		t.Error("summary.StateAdvanced = true, want false")
	}
	if got, want := store.Writes, 0; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (no state is written for an aborted run)", got, want)
	}
}

// scriptedRedactor is a Redactor test double that returns one fixed verdict:
// the redaction metadata, the possibly-stripped raw object, and the
// replacement text — the three returns the #22 pipeline's seam defines.
// Unlike stubRedactor, which exists only to give Options.Redactor a non-nil
// value for New-wiring assertions, its returns are configured per test, so
// record-contract tests can observe exactly what the collector does with
// each of them (FR-011).
type scriptedRedactor struct {
	info        rawrecord.RedactionInfo
	strippedRaw json.RawMessage
	text        *string
}

// Redact returns the scripted verdict verbatim; the message itself never
// reaches a fixed verdict.
func (r scriptedRedactor) Redact(msg slackapi.Message) (rawrecord.RedactionInfo, json.RawMessage, *string) {
	return r.info, r.strippedRaw, r.text
}

func TestCollect_RecordContract_EmittedRecordsValidateAgainstSchemaV1(t *testing.T) {
	// FR-009/T020, the collector side of the #21 record contract: every
	// record the collector emits MUST validate against the embedded
	// raw-record.schema.json at version 1. The fixture page exercises the
	// contract's whole nullable-and-array surface in one run — a plain user
	// message, a bot-authored message (user resolved from bot_id), a rich
	// message carrying reactions, files, attachments, and edit metadata, a
	// thread reply (thread_ts set to its parent), and a message_deleted
	// tombstone — because a gate that only ever saw minimal records would
	// not prove the collector maps Slack's full wire shape onto valid
	// records. rawrecord.Validate checks the marshaled wire form, so the
	// assertions cover exactly what the emitter, the ingest receiver (#24),
	// and every non-Go consumer will see; the JSONL-line assertion runs the
	// same bytes through ValidateBytes, the ingest receiver's read path.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	bot := pageMessage("1712150400.000200", "a bot-authored message carries a bot_id instead of a user")
	bot.User = ""
	bot.BotID = "B012ABC34D"

	rich := pageMessage("1712150400.000300", "a message with the full optional surface populated")
	rich.Reactions = []slackapi.Reaction{{Name: "thumbsup", Users: []string{"U012ABC34D"}, Count: 1}}
	rich.Files = []slackapi.File{{
		ID:       "F012ABC34D",
		Name:     "handbook.pdf",
		Mimetype: "application/pdf",
		Size:     2048,
	}}
	rich.Attachments = []slackapi.Attachment{{ID: 1, Title: "Q3 planning doc", Text: "the unfurled attachment text"}}
	rich.Edited = &slackapi.Edited{User: "U012ABC34D", TS: "1712150400.000350"}

	reply := pageMessage("1712150400.000400", "a reply inside a thread")
	reply.ThreadTS = "1712150400.000050" // the parent's ts, never the reply's own

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "a plain user message"),
			bot,
			rich,
			reply,
			{
				Type:    "message",
				Subtype: "message_deleted",
				User:    "U012ABC34D",
				TS:      "1712150400.000500",
			},
		}, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(emitter.Records), 5; got != want {
		t.Fatalf("emitted %d records, want %d (every fixture message emits on a first run)", got, want)
	}

	// The schema gate (FR-009): every emitted record carries schema version 1
	// — the only version the embedded schema accepts — and validates both as
	// the Go value and as the JSONL line the emitter would append. The
	// identity assertions pin the collector-side mapping: team and
	// conversation come from Options, not from the wire message.
	for i, r := range emitter.Records {
		if got, want := r.SchemaVersion, rawrecord.SchemaVersion; got != want {
			t.Errorf("record %d schema_version = %d, want %d (the only version the embedded schema accepts)", i, got, want)
		}
		if err := rawrecord.Validate(r); err != nil {
			t.Errorf("record %d (ts %s) fails the embedded schema v1: %v", i, r.TS, err)
		}
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshaling record %d as its JSONL line: %v", i, err)
		}
		if err := rawrecord.ValidateBytes(line); err != nil {
			t.Errorf("record %d JSONL line fails the embedded schema v1: %v", i, err)
		}
		if got, want := r.TeamID, "T012ABCD9"; got != want {
			t.Errorf("record %d team_id = %q, want %q (collector identity from Options.TeamID)", i, got, want)
		}
		if got, want := r.ConversationID, "C012ABC34D"; got != want {
			t.Errorf("record %d conversation_id = %q, want %q (collector identity from the scope)", i, got, want)
		}
	}

	// Each fixture's distinguishing field, by emission index, proves the run
	// really exercised the surface the gate is claimed to cover — a fixture
	// that silently collapsed to one shape would weaken the claim above
	// without failing it.
	plain, botRecord, richRecord, replyRecord, tombstone :=
		emitter.Records[0], emitter.Records[1], emitter.Records[2], emitter.Records[3], emitter.Records[4]

	if plain.ThreadTS != nil {
		t.Errorf("plain record thread_ts = %q, want nil (a top-level message has no parent)", *plain.ThreadTS)
	}
	if botRecord.User == nil || *botRecord.User != "B012ABC34D" {
		t.Errorf("bot record user = %v, want the bot_id B012ABC34D (the author identity a bot message carries)", botRecord.User)
	}
	if got, want := len(richRecord.Reactions), 1; got != want {
		t.Errorf("rich record reactions = %d entries, want %d", got, want)
	} else if richRecord.Reactions[0].Name != "thumbsup" {
		t.Errorf("rich record reaction name = %q, want thumbsup", richRecord.Reactions[0].Name)
	}
	if got, want := len(richRecord.Files), 1; got != want {
		t.Errorf("rich record files = %d entries, want %d", got, want)
	} else if richRecord.Files[0].ID != "F012ABC34D" {
		t.Errorf("rich record file id = %q, want F012ABC34D", richRecord.Files[0].ID)
	}
	if got, want := len(richRecord.Attachments), 1; got != want {
		t.Errorf("rich record attachments = %d entries, want %d", got, want)
	}
	if richRecord.Edited == nil || richRecord.Edited.TS != "1712150400.000350" {
		t.Errorf("rich record edited = %+v, want the observed edit metadata (ts 1712150400.000350)", richRecord.Edited)
	}
	if replyRecord.ThreadTS == nil || *replyRecord.ThreadTS != "1712150400.000050" {
		t.Errorf("reply record thread_ts = %v, want the parent ts 1712150400.000050", replyRecord.ThreadTS)
	}
	if !tombstone.Deleted {
		t.Error("tombstone record Deleted = false, want true (the deletion fixture)")
	}
}

func TestCollect_RecordContract_ContentSHA256HashesPreRedactionCanonicalJSON(t *testing.T) {
	// FR-010/T020: content_sha256 MUST be the SHA-256 of the pre-redaction
	// Slack message object serialized as canonical JSON — computed over what
	// Slack returned, before StripRaw or any redaction policy rewrites the
	// content. The property matters most when redaction IS configured: the
	// record's raw and text then carry the redacted form, while the digest
	// must still identify the message as observed, so records of the same
	// message under different redaction policies share an identity and the
	// (conversation_id, ts, content_sha256) dedup key stays stable. The two
	// sub-tests run the same seeded message through both configurations.
	//
	// The expected hash is computed in the test from the seeded message —
	// json.Marshal produces the same observed-object bytes the collector
	// hashes — so the assertion checks against an independent oracle rather
	// than the collector's own intermediate value.
	msg := pageMessage("1712150400.000100", "the message text exactly as Slack returned it")
	observed, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshaling the observed message: %v", err)
	}
	wantHash, err := rawrecord.ContentHash(observed)
	if err != nil {
		t.Fatalf("hashing the observed message: %v", err)
	}

	t.Run("UnredactedRunWithNilRedactor", func(t *testing.T) {
		opts := validOptions(t)
		client := opts.Client.(*FakeSlackClient)
		emitter := opts.Emitter.(*FakeRecordEmitter)
		client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{msg}, false, ""),
		}

		summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
		if result := summary.Conversations[0]; result.Err != nil {
			t.Fatalf("conversation err = %v, want nil", result.Err)
		}
		if got, want := len(emitter.Records), 1; got != want {
			t.Fatalf("emitted %d records, want %d", got, want)
		}

		r := emitter.Records[0]
		if got := r.ContentSHA256; got != wantHash {
			t.Errorf("ContentSHA256 = %s, want the hash of the observed canonical JSON %s", got, wantHash)
		}
		// With redaction unconfigured the raw object passes through
		// unchanged (contracts/collector.md, Redactor), so the digest and
		// the raw agree by construction in this configuration.
		if !bytes.Equal(r.Raw, observed) {
			t.Errorf("raw = %s, want the observed message bytes %s unchanged", r.Raw, observed)
		}
	})

	t.Run("RedactedRunHashesThePreRedactionObject", func(t *testing.T) {
		opts := validOptions(t)
		client := opts.Client.(*FakeSlackClient)
		emitter := opts.Emitter.(*FakeRecordEmitter)
		client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{msg}, false, ""),
		}

		// The #22-shaped verdict: StripRaw's stripped object and a
		// replacement text, with legal as the triggering category.
		stripped, err := rawrecord.StripRaw(observed)
		if err != nil {
			t.Fatalf("stripping the observed message: %v", err)
		}
		replacement := "[redacted: legal]"
		opts.Redactor = scriptedRedactor{
			info: rawrecord.RedactionInfo{
				Redacted:     true,
				Categories:   []string{rawrecord.CategoryLegal},
				Classifier:   "granite-guardian:8b",
				ClassifiedAt: "2026-12-04T12:00:00Z",
			},
			strippedRaw: stripped,
			text:        &replacement,
		}

		summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
		if result := summary.Conversations[0]; result.Err != nil {
			t.Fatalf("conversation err = %v, want nil", result.Err)
		}
		if got, want := len(emitter.Records), 1; got != want {
			t.Fatalf("emitted %d records, want %d", got, want)
		}
		r := emitter.Records[0]

		// The seam's returns are applied verbatim (FR-011): the block
		// carries the verdict, the text is replaced, and the raw object is
		// the stripped one — its top-level text key is gone.
		if !r.Redaction.Redacted {
			t.Error("Redaction.Redacted = false, want true (the scripted verdict)")
		}
		if got, want := r.Redaction.Categories, []string{rawrecord.CategoryLegal}; !slices.Equal(got, want) {
			t.Errorf("Redaction.Categories = %v, want %v (the scripted verdict)", got, want)
		}
		if r.Text == nil || *r.Text != replacement {
			t.Errorf("Text = %v, want the replacement %q", r.Text, replacement)
		}
		var raw map[string]any
		if err := json.Unmarshal(r.Raw, &raw); err != nil {
			t.Fatalf("unmarshaling the stripped raw: %v", err)
		}
		if _, present := raw["text"]; present {
			t.Error("raw carries the top-level text key, want it stripped by the redaction pipeline")
		}

		// The contract's core: the digest identifies the message as
		// observed, not as redacted —
		if got := r.ContentSHA256; got != wantHash {
			t.Errorf("ContentSHA256 = %s, want the pre-redaction hash %s (redaction must not change the digest)", got, wantHash)
		}
		// — which the stripped object's own hash makes observable: hashing
		// the post-redaction raw would have produced a different digest.
		strippedHash, err := rawrecord.ContentHash(r.Raw)
		if err != nil {
			t.Fatalf("hashing the stripped raw: %v", err)
		}
		if r.ContentSHA256 == strippedHash {
			t.Errorf("ContentSHA256 = the stripped raw's hash %s, want the pre-redaction hash %s", strippedHash, wantHash)
		}

		// A redacted record carrying its category is still a complete,
		// valid version 1 record (FR-009).
		if err := rawrecord.Validate(r); err != nil {
			t.Errorf("redacted record fails the embedded schema v1: %v", err)
		}
	})
}

func TestCollect_RecordContract_RecordPathIsUTCDayBucketOfOwnTS(t *testing.T) {
	// FR-010/T020: a record's on-disk identity is
	// raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl where the date is the
	// UTC day bucket of the record's OWN ts — never collected_at, and never
	// a thread parent's ts. The fixtures pin the failure modes that rule
	// bars: the last microsecond before a UTC midnight and the first after
	// it must land in different day files, and a reply whose parent is a day
	// earlier files under the reply's own day. The fixture days are pinned
	// to April 2024 — permanently in the past — so the run's collected_at
	// (the current date) can never coincidentally match, and the hardcoded
	// expected paths, written as literals rather than derived through
	// rawrecord, can only be produced by bucketing each record's own ts in
	// UTC. These are the paths the emitter and the ingest receiver (#24)
	// file under.
	tests := []struct {
		name     string
		ts       string
		threadTS string
		wantPath string
	}{
		{
			name:     "MidDayUTC",
			ts:       "1712150400.000100", // 2024-04-03T13:20:00.000100Z
			wantPath: "raw/T012ABCD9/C012ABC34D/2024/04/03.jsonl",
		},
		{
			name:     "LastMicrosecondBeforeUTCMidnight",
			ts:       "1712188799.999999", // 2024-04-03T23:59:59.999999Z
			wantPath: "raw/T012ABCD9/C012ABC34D/2024/04/03.jsonl",
		},
		{
			name:     "FirstMicrosecondAfterUTCMidnight",
			ts:       "1712188800.000001", // 2024-04-04T00:00:00.000001Z
			wantPath: "raw/T012ABCD9/C012ABC34D/2024/04/04.jsonl",
		},
		{
			name:     "ThreadReplyBucketsByItsOwnTSNotTheParents",
			ts:       "1712188800.000100", // 2024-04-04T00:00:00.000100Z
			threadTS: "1712150400.000050", // the parent, one day earlier
			wantPath: "raw/T012ABCD9/C012ABC34D/2024/04/04.jsonl",
		},
	}

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	msgs := make([]slackapi.Message, 0, len(tests))
	for _, tt := range tests {
		msg := pageMessage(tt.ts, tt.name)
		msg.ThreadTS = tt.threadTS
		msgs = append(msgs, msg)
	}
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage(msgs, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(emitter.Records), len(tests); got != want {
		t.Fatalf("emitted %d records, want %d (one per fixture)", got, want)
	}
	for i, tt := range tests {
		r := emitter.Records[i]
		got, err := rawrecord.RecordPath(r)
		if err != nil {
			t.Fatalf("%s: RecordPath() error = %v, want nil (buildMessageRecord already gates every emitted record through this derivation)", tt.name, err)
		}
		if got != tt.wantPath {
			t.Errorf("%s (ts %s): RecordPath() = %q, want %q (the UTC day bucket of the record's own ts)", tt.name, r.TS, got, tt.wantPath)
		}
	}
}

func TestCollect_RecordContract_NilRedactorEmitsUnredacted(t *testing.T) {
	// FR-011/T020: redaction unconfigured — a nil Redactor — is a valid
	// state with a fixed record shape: redaction.redacted false with empty
	// categories, and the observed text and raw object passing through
	// unchanged. The redaction block is still fully populated — classifier
	// and classified_at — because the schema requires all four keys on
	// every record: an unredacted record expresses itself with Redacted
	// false and empty Categories, not by omitting the block. The fixture
	// includes a tombstone alongside a plain message so the shape is pinned
	// for every record kind the walk emits, and the wire-form assertion
	// checks categories serializes as [], never null, the contract's
	// self-describing-line invariant.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	plainMsg := pageMessage("1712150400.000100", "the text as observed")
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			plainMsg,
			{
				Type:    "message",
				Subtype: "message_deleted",
				User:    "U012ABC34D",
				TS:      "1712150400.000200",
			},
		}, false, ""),
	}
	observed, err := json.Marshal(plainMsg)
	if err != nil {
		t.Fatalf("marshaling the observed plain message: %v", err)
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	if result := summary.Conversations[0]; result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(emitter.Records), 2; got != want {
		t.Fatalf("emitted %d records, want %d", got, want)
	}

	for i, r := range emitter.Records {
		if r.Redaction.Redacted {
			t.Errorf("record %d Redaction.Redacted = true, want false (nil Redactor means unconfigured, not fail-safe redaction)", i)
		}
		if got := len(r.Redaction.Categories); got != 0 {
			t.Errorf("record %d Redaction.Categories = %v, want empty (an unredacted record carries no categories)", i, r.Redaction.Categories)
		}
		if got, want := r.Redaction.Classifier, unconfiguredClassifier; got != want {
			t.Errorf("record %d Redaction.Classifier = %q, want %q (the sentinel identifying that no classifier ran)", i, got, want)
		}
		if got, want := r.Redaction.ClassifiedAt, r.CollectedAt; got != want {
			t.Errorf("record %d Redaction.ClassifiedAt = %q, want the record's CollectedAt %q (the moment the unredacted determination was made)", i, got, want)
		}
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshaling record %d as its JSONL line: %v", i, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(line, &doc); err != nil {
			t.Fatalf("unmarshaling record %d's JSONL line: %v", i, err)
		}
		redaction, ok := doc["redaction"].(map[string]any)
		if !ok {
			t.Fatalf("record %d wire redaction = %v, want an object", i, doc["redaction"])
		}
		categories, ok := redaction["categories"].([]any)
		if !ok {
			t.Errorf("record %d wire categories = %v, want an array (null is not the unredacted shape)", i, redaction["categories"])
			continue
		}
		if len(categories) != 0 {
			t.Errorf("record %d wire categories = %v, want []", i, categories)
		}
	}

	// The unredacted substance: the plain message's text and raw object
	// pass through unchanged.
	plain := emitter.Records[0]
	if plain.Text == nil || *plain.Text != "the text as observed" {
		t.Errorf("plain record Text = %v, want the observed text %q", plain.Text, "the text as observed")
	}
	if !bytes.Equal(plain.Raw, observed) {
		t.Errorf("plain record raw = %s, want the observed message bytes %s unchanged", plain.Raw, observed)
	}
}

func TestCollect_RecordContract_TombstonePreservesIdentityAndValidates(t *testing.T) {
	// FR-018/T020, the record-contract face of the tombstone: a
	// message_deleted observation emits a MessageRecord with Deleted true
	// that still validates against schema v1 while preserving the observed
	// ts and conversation_id — the identity downstream tombstone resolution
	// keys on, since readers resolve tombstones from the flag alone and
	// match them to the stored record by (conversation_id, ts).
	// TestCollect_Deletion_EmitsTombstonePreservingIdentity (T018) pins the
	// walk's counting and raw-preservation behavior; this test pins the
	// contract surface the emitter and the ingest receiver (#24) depend on.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			{
				Type:    "message",
				Subtype: "message_deleted",
				User:    "U012ABC34D",
				TS:      "1712150400.000100",
			},
		}, false, ""),
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	if result := summary.Conversations[0]; result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := len(emitter.Records), 1; got != want {
		t.Fatalf("emitted %d records, want %d", got, want)
	}

	tombstone := emitter.Records[0]
	if !tombstone.Deleted {
		t.Error("tombstone.Deleted = false, want true (the tombstone flag)")
	}
	if got, want := tombstone.TS, "1712150400.000100"; got != want {
		t.Errorf("tombstone.TS = %q, want %q (the tombstone preserves the observed ts)", got, want)
	}
	if got, want := tombstone.ConversationID, "C012ABC34D"; got != want {
		t.Errorf("tombstone.ConversationID = %q, want %q (the tombstone preserves the conversation identity)", got, want)
	}
	if err := rawrecord.Validate(tombstone); err != nil {
		t.Errorf("tombstone fails the embedded schema v1: %v", err)
	}
}

// lazyHistoryClient is the T021 benchmark's SlackClient. FakeSlackClient
// serves canned pages it holds live for the entire run — exactly right for
// functional contract tests and exactly wrong for a memory benchmark, where
// the fixture's own residency would be indistinguishable from the
// collector's. This double carries only grid arithmetic and materializes
// one page per call, so the input side of the benchmark stays O(page)
// resident and any heap growth the SC-001 assertion observes is the
// collector's alone.
type lazyHistoryClient struct {
	// pages is the total number of cursor-linked pages the grid serves.
	pages int

	// perPage is the message count per generated page — historyPageLimit,
	// the page size the SC-001 budget is stated in.
	perPage int

	// padding is the shared prefix of every message payload; the
	// per-message suffix (" message NNNNNN") makes each payload distinct so
	// an O(N) accumulation cannot hide behind string sharing.
	padding string

	// calls counts GetConversationHistory invocations — the client-side
	// observation cross-checking ConversationResult.PagesStreamed.
	calls int
}

// GetConversationHistory materializes the next page of the grid on demand:
// perPage messages with strictly increasing fixed-width ts values and ~1 KiB
// distinct payloads, cursor-linked until the final page reports has_more
// false. A call past the grid fails loudly rather than inventing an empty
// page, mirroring FakeSlackClient's serving rule.
func (l *lazyHistoryClient) GetConversationHistory(ctx context.Context, channelID string, opts *slackapi.HistoryOptions) (*slackapi.HistoryResponse, error) {
	p := l.calls
	l.calls++
	if p >= l.pages {
		return nil, fmt.Errorf("lazy history client: conversation %s requested page %d but the grid serves %d pages", channelID, p, l.pages)
	}
	msgs := make([]slackapi.Message, 0, l.perPage)
	for m := 0; m < l.perPage; m++ {
		k := p*l.perPage + m
		// Six-digit fractions keep every ts fixed-width, so the strictly
		// increasing message index doubles as chronological order — the
		// property the walk's comparisons rely on (research.md Decision 4).
		ts := fmt.Sprintf("1712150400.%06d", k)
		msgs = append(msgs, pageMessage(ts, fmt.Sprintf("%s message %06d", l.padding, k)))
	}
	hasMore := p < l.pages-1
	next := ""
	if hasMore {
		next = fmt.Sprintf("cursor-page-%03d", p+1)
	}
	return historyPage(msgs, hasMore, next), nil
}

// GetConversationReplies is never called by this benchmark's walk — the
// generated messages carry no thread markers — so it fails loudly if a
// future change starts fetching threads the fixture does not model.
func (l *lazyHistoryClient) GetConversationReplies(ctx context.Context, channelID, threadTS string, opts *slackapi.RepliesOptions) (*slackapi.RepliesResponse, error) {
	return nil, fmt.Errorf("lazy history client: unexpected conversations.replies call for thread %s in %s — the benchmark's messages carry no thread markers", threadTS, channelID)
}

// GetUserInfo is never called by this benchmark's walk — user refresh is
// the User Story 4 phase's concern — so it fails loudly rather than
// inventing a profile; the fixture grows a canned user when that phase
// lands.
func (l *lazyHistoryClient) GetUserInfo(ctx context.Context, userID string) (*slackapi.User, error) {
	return nil, fmt.Errorf("lazy history client: unexpected users.info call for %s — user refresh is the User Story 4 phase's concern", userID)
}

// countingEmitter is the T021 benchmark's RecordEmitter. FakeRecordEmitter
// retains every record it observes — exactly right for functional
// assertions and exactly wrong for a memory benchmark, where the double's
// retention would measure the test, not the collector. This double counts
// emissions, drops each record, and samples the Go heap at a fixed emission
// interval so the assertion sees the high-water mark while pages stream.
type countingEmitter struct {
	// emitted counts Emit invocations — the independent observation
	// cross-checking ConversationResult.MessagesEmitted.
	emitted int

	// peak is the greatest HeapAlloc observed at a sample point during the
	// run, in bytes.
	peak uint64

	// sampleEvery is the emission interval between heap samples; sampling
	// every record would stop the world 50,000 times for no additional
	// signal, since an O(N) accumulation grows monotonically and a coarser
	// sampling still catches it.
	sampleEvery int
}

// Emit counts the record, drops it, and samples the heap on every
// sampleEvery-th emission.
func (c *countingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	c.emitted++
	if c.emitted%c.sampleEvery == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		if ms.HeapAlloc > c.peak {
			c.peak = ms.HeapAlloc
		}
	}
	return nil
}

func TestCollect_BoundedMemory_FiftyThousandMessagesPeakHeapUnderBudget(t *testing.T) {
	// SC-001 (FR-020, T021): a run over a conversation of 50,000 messages
	// (~1 KiB payloads across 250 cursor-linked pages) completes with peak
	// heap growth above the pre-run baseline of at most 32 MiB. The
	// collector releases each history page before fetching the next, so its
	// residency is O(page) — roughly a 200 KiB page plus per-record working
	// memory — while an O(N) accumulation at 50,000 × ~1 KiB would be
	// ≈ 50 MiB and MUST NOT occur.
	// TestCollect_Stream_FiftyPageCursorChain_EmitsAllMessagesInOrder pins
	// the functional cursor contract; this benchmark pins the residency
	// that test deliberately does not measure.
	//
	// The heap is observed under default runtime behavior — no forced
	// collection during the run — because the budget must hold under the
	// production runtime's own garbage collection, not a hand-paced ideal.
	// The race detector's shadow memory lives outside the Go heap, so
	// running under -race does not distort HeapAlloc.
	const (
		wantMessages = 50_000
		sc001Budget  = 32 << 20 // 32 MiB, the SC-001 peak-growth budget
		sampleEvery  = 500      // 100 heap samples across the run
	)
	perPage := historyPageLimit
	wantPages := wantMessages / perPage // 250 pages, satisfying the "50+ pages" shape

	opts := validOptions(t)
	client := &lazyHistoryClient{
		pages:   wantPages,
		perPage: perPage,
		// 1009 padding bytes + " message NNNNNN" (15 bytes) = 1024: the
		// ~1 KiB realistic payload size the SC-001 arithmetic budgets
		// against.
		padding: strings.Repeat("x", 1009),
	}
	emitter := &countingEmitter{sampleEvery: sampleEvery}
	opts.Client = client
	opts.Emitter = emitter

	// Pre-run baseline: force a collection so baseline.HeapAlloc carries
	// only the live fixtures, not garbage left by earlier tests.
	runtime.GC()
	var baseline runtime.MemStats
	runtime.ReadMemStats(&baseline)

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})

	// Post-run sample taken without forcing a collection, so anything the
	// run left allocated is still visible.
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	// The budget only certifies a walk that streamed everything: assert
	// completeness before residency.
	result := summary.Conversations[0]
	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}
	if got, want := client.calls, wantPages; got != want {
		t.Fatalf("history calls = %d, want %d (one request per page; the chain must end at has_more false, not early)", got, want)
	}
	if got, want := result.PagesStreamed, wantPages; got != want {
		t.Errorf("PagesStreamed = %d, want %d", got, want)
	}
	if got, want := emitter.emitted, wantMessages; got != want {
		t.Errorf("emitter counted %d emissions, want %d (every message emitted exactly once)", got, want)
	}
	if got, want := result.MessagesEmitted, wantMessages; got != want {
		t.Errorf("MessagesEmitted = %d, want %d (the summary counter agrees with the emitter observation)", got, want)
	}
	lastTS := fmt.Sprintf("1712150400.%06d", wantMessages-1)
	if got, want := result.NewLastSeenTS, lastTS; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the greatest ts the grid served)", got, want)
	}

	// SC-001: the greatest heap observed during the run (emitter samples)
	// or just after it, minus the pre-run baseline, stays within budget.
	peak := after.HeapAlloc
	if emitter.peak > peak {
		peak = emitter.peak
	}
	var growth uint64
	if peak > baseline.HeapAlloc {
		growth = peak - baseline.HeapAlloc
	}
	if growth > sc001Budget {
		t.Fatalf(
			"peak heap growth = %.1f MiB over the %.1f MiB pre-run baseline, want ≤ %d MiB (SC-001): the walk is holding state proportional to the conversation — 50,000 × ~1 KiB ≈ 50 MiB — instead of releasing each page before the next fetch (FR-020)",
			float64(growth)/(1<<20), float64(baseline.HeapAlloc)/(1<<20), sc001Budget>>20,
		)
	}
}
