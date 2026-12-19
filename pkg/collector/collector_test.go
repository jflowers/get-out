package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/chrome"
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
	client := NewFakeSlackClient()
	// FR-015 (T032): every run that observes pageMessage's standard
	// author fetches the profile once the scope drains. The fake fails
	// loudly on unseeded users, and a phantom fetch error would pollute
	// RunSummary.Err with a failure the test never staged.
	client.Users[cannedUser().ID] = cannedUser()
	return Options{
		Client:  client,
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
	// the scope before anything else. The error also propagates the
	// Foundational loader's fail-fast story (US-5 acceptance scenario 3):
	// it names conversations.json as the scope source and
	// LoadCollectionScope as the loader whose missing/empty error carries
	// the file's path, so an empty scope surfaces the same actionable
	// failure whichever boundary catches it — the loader for a
	// config-dir-driven run, the constructor for a hand-built scope.
	const wantErr = "Options.Scope is empty: no conversations are authorized for collection (the scope is conversations.json's export:true entries; LoadCollectionScope fails fast naming that file's path when it is missing or has no exportable entries)"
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

func TestNew_RejectsScopeViolatingConstructionInvariants(t *testing.T) {
	// US-5: the scope properties NewCollectionScope enforces — one entry
	// per ID, sorted IDs, ByID keyed exactly by IDs, safe-ID charset — are
	// load-bearing collector invariants, not constructor conveniences. Run
	// iterates IDs in order, so RunSummary.Conversations is deterministic
	// only when the order is canonical; a duplicate ID would fetch and
	// emit the same conversation twice (spec duplicate-ID edge case); and
	// a malformed ID flows into Slack requests and RecordPath's
	// conversation path segment. New re-applies the scope's validate to a
	// hand-built Options.Scope so the hand-built path cannot bypass them.
	// The empty case is TestNew_RejectsEmptyScope's; every case here keeps
	// the scope non-empty and violates exactly one invariant.
	tests := []struct {
		name    string
		modify  func(o *Options)
		wantErr string
	}{
		{
			name: "UnsortedIDs",
			modify: func(o *Options) {
				o.Scope = CollectionScope{
					IDs: []string{"C045DEF67E", "C012ABC34D"},
					ByID: map[string]config.ConversationConfig{
						"C012ABC34D": convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
						"C045DEF67E": convEntry("C045DEF67E", "platform", models.ConversationTypeChannel, true),
					},
				}
			},
			wantErr: `Options.Scope is invalid: conversation id "C012ABC34D" at IDs[1] sorts before "C045DEF67E" at IDs[0]; IDs must be sorted for deterministic runs`,
		},
		{
			name: "DuplicateIDs",
			modify: func(o *Options) {
				o.Scope = CollectionScope{
					IDs: []string{"C012ABC34D", "C012ABC34D"},
					ByID: map[string]config.ConversationConfig{
						"C012ABC34D": convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
					},
				}
			},
			wantErr: `Options.Scope is invalid: conversation id "C012ABC34D" appears at IDs[0] and IDs[1]; a scope holds one entry per conversation ID`,
		},
		{
			name: "MalformedID",
			modify: func(o *Options) {
				o.Scope = CollectionScope{
					IDs: []string{"../raw"},
					ByID: map[string]config.ConversationConfig{
						"../raw": convEntry("../raw", "escape", models.ConversationTypeChannel, true),
					},
				}
			},
			wantErr: `Options.Scope is invalid: conversation id "../raw" must match ^[CDGW][A-Z0-9]+$`,
		},
		{
			name: "MissingByIDEntry",
			modify: func(o *Options) {
				o.Scope = CollectionScope{
					IDs:  []string{"C012ABC34D"},
					ByID: map[string]config.ConversationConfig{},
				}
			},
			wantErr: `Options.Scope is invalid: conversation id "C012ABC34D" has no ByID entry; ByID's keys must be exactly the elements of IDs`,
		},
		{
			name: "ExtraByIDEntry",
			modify: func(o *Options) {
				o.Scope = CollectionScope{
					IDs: []string{"C012ABC34D"},
					ByID: map[string]config.ConversationConfig{
						"C012ABC34D": convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
						"C045DEF67E": convEntry("C045DEF67E", "platform", models.ConversationTypeChannel, true),
					},
				}
			},
			wantErr: `Options.Scope is invalid: ByID holds 2 entries but IDs lists 1; ByID's keys must be exactly the elements of IDs`,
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

func TestSlackClient_MethodSetExcludesDiscoveryPaths(t *testing.T) {
	// FR-003, US-5 acceptance scenario 1 — the structural half of the
	// no-discovery assertion (TestRun_ScopeBoundary_OnlyInScopeConversa-
	// tionsAreFetched is the runtime half): the collector must never call
	// conversations.list to discover conversations. Go cannot observe a
	// method that is never called, so the assertion pins the seam the
	// collector is typed against: SlackClient carries exactly the three
	// fetch surfaces the walks need and nothing else. *slackapi.Client
	// does implement conversations.list (ListConversations), but the
	// narrow interface makes it unreachable — the collector can call only
	// what the seam exposes, and the compile-time assertion in
	// collector.go pins that the real client is wired through exactly
	// this seam. If this test fails, someone grew the seam with a
	// discovery method; that is a scope-boundary change that must clear
	// FR-003, not an additive refactor.
	iface := reflect.TypeOf((*SlackClient)(nil)).Elem()
	got := make([]string, 0, iface.NumMethod())
	for i := 0; i < iface.NumMethod(); i++ {
		got = append(got, iface.Method(i).Name)
	}
	slices.Sort(got)
	want := []string{"GetConversationHistory", "GetConversationReplies", "GetUserInfo"}
	if !slices.Equal(got, want) {
		t.Errorf("SlackClient method set = %v, want exactly %v — the seam must stay narrow so no conversations.list discovery path is reachable through the collector (FR-003)", got, want)
	}
	for _, name := range got {
		if strings.Contains(name, "List") {
			t.Errorf("SlackClient method %q looks like a discovery surface; conversations.list must not be reachable through the collector's seam (FR-003)", name)
		}
	}
}

func TestWireSlackClient_UnreachableBrowser_FailsFastBeforeARun(t *testing.T) {
	// T038, FR-001: credentials are extracted before the collector is
	// constructed, so a browser that cannot be reached fails the wiring
	// — an error naming the connect step, no client built — and a run
	// never starts. DebugPort 0 cannot have a listener, so the attempt
	// fails deterministically on every machine, including one with a
	// real debug browser on the default 9222; the short Timeout bounds
	// the attempt in case the dial does not fail immediately.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	wire, err := WireSlackClient(ctx, &chrome.Config{DebugPort: 0, Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("WireSlackClient() = nil error, want a connection error for an unreachable browser")
	}
	if wire != nil {
		t.Errorf("WireSlackClient() returned a non-nil wire (%T) alongside error, want nil", wire)
	}
	if !strings.Contains(err.Error(), "connecting to the browser session") {
		t.Errorf("WireSlackClient() error = %q, want it to name the connect step", err.Error())
	}
	// Credential hygiene (research.md NFR): the failure path carries no
	// credential material — only the static step description and
	// pkg/chrome's connection diagnostics, never token or cookie values
	// (none exist at this step; the assertion pins that the wrap stays
	// that way).
	for _, marker := range []string{"xoxc", "xoxd"} {
		if strings.Contains(err.Error(), marker) {
			t.Errorf("WireSlackClient() error = %q, want no credential material (%q) on the failure path", err.Error(), marker)
		}
	}
}

func TestRun_ScopeBoundary_OnlyInScopeConversationsAreFetched(t *testing.T) {
	// FR-003, US-5 acceptance scenario 1, runtime half: a run over a
	// two-ID scope with a third conversation seeded in the fake issues
	// no fetch for the unlisted ID. The fake serves any seeded
	// conversation, so a discovery path or an unguarded walk would leave
	// a recorded call naming it — the seeded-but-never-requested page is
	// what makes zero calls a meaningful assertion rather than a vacuous
	// one.
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C098ZYX76E", "random", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345678.000100", "engineering message")}, false, ""),
	}
	client.History["C098ZYX76E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345679.000200", "random message")}, false, ""),
	}
	// The unlisted conversation's page is seeded so a boundary violation
	// would surface as a recorded call or an emission, not as the fake's
	// loud unseeded-page error masking where the call came from.
	client.History["C034PQRT56X"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345680.000300", "never collected")}, false, ""),
	}
	client.Users[cannedUser().ID] = cannedUser()
	emitter := &FakeRecordEmitter{}
	opts := Options{
		Client:  client,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})

	// No fetch of any kind named the unlisted conversation.
	for _, call := range client.HistoryCalls {
		if call.ChannelID == "C034PQRT56X" {
			t.Errorf("GetConversationHistory was called for unlisted conversation %q; the scope is the only source of conversation IDs (FR-003)", call.ChannelID)
		}
	}
	for _, call := range client.RepliesCalls {
		if call.ChannelID == "C034PQRT56X" {
			t.Errorf("GetConversationReplies was called for unlisted conversation %q; the scope is the only source of conversation IDs (FR-003)", call.ChannelID)
		}
	}
	// No record was emitted for it either.
	for _, r := range emitter.Records {
		if r.ConversationID == "C034PQRT56X" {
			t.Errorf("a record was emitted for unlisted conversation %q (ts %s); messages from unlisted conversations are de-dropped (FR-003, US-5)", r.ConversationID, r.TS)
		}
	}
	// Positive control: the two in-scope conversations were fetched and
	// collected — zero calls anywhere would otherwise pass the
	// assertions above vacuously.
	if summary.Err != nil {
		t.Fatalf("Run() summary.Err = %v, want nil (a clean two-conversation run)", summary.Err)
	}
	wantIDs := []string{"C012ABC34D", "C098ZYX76E"}
	if len(summary.Conversations) != len(wantIDs) {
		t.Fatalf("len(summary.Conversations) = %d, want %d — the run covers exactly the scope", len(summary.Conversations), len(wantIDs))
	}
	for i, want := range wantIDs {
		if summary.Conversations[i].ConversationID != want {
			t.Errorf("summary.Conversations[%d].ConversationID = %q, want %q", i, summary.Conversations[i].ConversationID, want)
		}
		if summary.Conversations[i].MessagesEmitted == 0 {
			t.Errorf("conversation %q emitted no records; the in-scope conversations are the positive control", want)
		}
	}
	if got, want := len(emitter.Records), 2; got != want {
		t.Errorf("len(emitter.Records) = %d, want %d (one per in-scope conversation)", got, want)
	}
}

func TestCollect_ScopeBoundary_UnlistedConversationWalkIsDeDropped(t *testing.T) {
	// FR-003, US-5 acceptance scenario 2: a message from an unlisted
	// conversation — observed via some future API surface — must not be
	// emitted. Run only iterates the scope, so the scenario is exercised
	// the way a future surface would create it: the history walk itself
	// is handed a conversation the scope never lists. The fake has a
	// page seeded for that conversation, so a missing guard would fetch
	// and emit visibly rather than pass vacuously.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	const unlisted = "C034PQRT56X"
	client.History[unlisted] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712345678.000100", "observed via a future surface")}, false, ""),
	}
	emitter := &FakeRecordEmitter{}
	opts.Emitter = emitter

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	encountered := make(map[string]struct{})
	result := c.collectConversation(context.Background(), unlisted, &CollectorState{}, time.Now().UTC(), "scope-boundary-test", encountered)

	if result.Err != nil {
		t.Errorf("collectConversation(unlisted) Err = %v, want nil — an unlisted conversation is de-dropped, not failed", result.Err)
	}
	if result.MessagesEmitted != 0 || result.PagesStreamed != 0 || result.ThreadsFetched != 0 {
		t.Errorf("collectConversation(unlisted) counters = emitted %d, pages %d, threads %d; want all zero — nothing was fetched or emitted", result.MessagesEmitted, result.PagesStreamed, result.ThreadsFetched)
	}
	if result.NewLastSeenTS != "" {
		t.Errorf("collectConversation(unlisted) NewLastSeenTS = %q, want empty — a de-dropped walk reports no advancement", result.NewLastSeenTS)
	}
	if len(client.HistoryCalls) != 0 {
		t.Errorf("len(client.HistoryCalls) = %d (%+v), want 0 — the walk never fetches an unlisted conversation", len(client.HistoryCalls), client.HistoryCalls)
	}
	if len(emitter.Records) != 0 {
		t.Errorf("len(emitter.Records) = %d, want 0 — no record is emitted for an unlisted conversation", len(emitter.Records))
	}
	if len(encountered) != 0 {
		t.Errorf("len(encountered) = %d (%v), want 0 — a de-dropped walk observes no authors", len(encountered), encountered)
	}
}

func TestCollect_ScopeBoundary_UnlistedThreadConversationIsDeDropped(t *testing.T) {
	// The thread walk's half of the US-5 scenario-2 defense: the history
	// walk is the only current caller and is itself guarded, but the
	// thread walk holds the boundary independently so a future surface
	// calling it directly with an unlisted conversation gets a silent
	// no-op. A reply page is seeded behind the boundary so a missing
	// guard would fetch and emit visibly.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	const unlisted = "C034PQRT56X"
	const parentTS = "1712345670.000000"
	client.Replies[unlisted] = map[string][]*slackapi.RepliesResponse{
		parentTS: {repliesPage([]slackapi.Message{pageMessage("1712345671.000100", "reply behind the boundary")}, false, "")},
	}
	emitter := &FakeRecordEmitter{}
	opts.Emitter = emitter

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	result := ConversationResult{ConversationID: unlisted}
	encountered := make(map[string]struct{})
	greatest, err := c.fetchAndEmitThread(context.Background(), unlisted, parentTS, time.Now().UTC(), "scope-boundary-test", &result, "", encountered)

	if err != nil {
		t.Errorf("fetchAndEmitThread(unlisted) error = %v, want nil — an unlisted conversation is de-dropped, not failed", err)
	}
	if greatest != "" {
		t.Errorf("fetchAndEmitThread(unlisted) greatest = %q, want \"\" — no reply ts is reported for a de-dropped thread", greatest)
	}
	if result.ThreadsFetched != 0 {
		t.Errorf("result.ThreadsFetched = %d, want 0 — the de-drop happens before the fetch is counted", result.ThreadsFetched)
	}
	if result.MessagesEmitted != 0 {
		t.Errorf("result.MessagesEmitted = %d, want 0 — no reply record is emitted for an unlisted conversation", result.MessagesEmitted)
	}
	if len(client.RepliesCalls) != 0 {
		t.Errorf("len(client.RepliesCalls) = %d (%+v), want 0 — the thread walk never fetches an unlisted conversation", len(client.RepliesCalls), client.RepliesCalls)
	}
	if len(emitter.Records) != 0 {
		t.Errorf("len(emitter.Records) = %d, want 0 — no reply record is emitted for an unlisted conversation", len(emitter.Records))
	}
	if len(encountered) != 0 {
		t.Errorf("len(encountered) = %d (%v), want 0 — a de-dropped thread observes no authors", len(encountered), encountered)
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

// cannedUser returns the standard fixture author's profile — the user
// pageMessage's messages identify — for the user refresh (FR-015, T032).
// Updated sits at a fixed epoch, so the emit gate's comparison against
// the empty stored state is stable: a first observation of any positive
// Updated passes, and the walk counts the fetch without an emission
// (the fixtures wire no UserEmitter).
func cannedUser() *slackapi.User {
	return &slackapi.User{
		ID:       "U012ABC34D",
		TeamID:   "T012ABCD9",
		Name:     "standard fixture author",
		RealName: "Standard Fixture Author",
		Profile:  slackapi.UserProfile{DisplayName: "standard-fixture-author"},
		Updated:  1712150400,
	}
}

// seededUser returns a users.info profile fixture for id at the given
// updated epoch carrying displayName — cannedUser's shape, generalized
// for the multi-user refresh sets the T034 tests stage (FR-015, SC-006).
// Distinct display names keep each snapshot's identity assertable.
func seededUser(id, displayName string, updated int64) *slackapi.User {
	return &slackapi.User{
		ID:       id,
		TeamID:   "T012ABCD9",
		Name:     displayName,
		RealName: displayName,
		Profile:  slackapi.UserProfile{DisplayName: displayName},
		Updated:  updated,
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

// repliesPage returns one canned conversations.replies page carrying msgs in
// the order the fake serves them — the order the thread walk observes — plus
// the has_more flag and next_cursor that drive the thread's own cursor
// advancement (FR-008). It is the RepliesResponse face of historyPage: thread
// tests seed pages the same way history tests do.
func repliesPage(msgs []slackapi.Message, hasMore bool, nextCursor string) *slackapi.RepliesResponse {
	return &slackapi.RepliesResponse{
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

// emittedUserIDs returns the ID of every recorded user snapshot, in
// emission order — the UserEmitter face of emittedTSs.
func emittedUserIDs(emitter *FakeUserEmitter) []string {
	ids := make([]string, 0, len(emitter.Users))
	for _, u := range emitter.Users {
		ids = append(ids, u.ID)
	}
	return ids
}

// fetchedUserIDs returns the ID of every GetUserInfo call, in call order —
// including calls that returned injected errors, which UserCalls records —
// so refresh-set tests assert exactly which users the run fetched.
func fetchedUserIDs(client *FakeSlackClient) []string {
	ids := make([]string, 0, len(client.UserCalls))
	for _, call := range client.UserCalls {
		ids = append(ids, call.UserID)
	}
	return ids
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

// TestCollect_OldestWindow_EmptyReRunEmitsNothingAndWritesNoState pins the
// US-2 window contract on the empty re-run — the data-model's "Empty re-run
// (no new Slack activity)" transition. Every in-scope conversation carries a
// stored checkpoint, Slack honors the oldest window and returns a 0-message
// page, and the run must come back empty: one history request per
// conversation carrying that conversation's stored last_seen_ts as oldest
// (FR-005 — the request that makes Slack return 0 messages and threads), no
// emissions, no conversations.replies call, no checkpoint advancement, and
// no state write (FR-019; the save-if-advanced rule's skip is SC-002's
// byte-equal precondition, which T025's two-run test proves end to end).
//
// The window's mechanics landed with T014's walk — oldest derives from the
// stored LastSeenTS, boundary messages are skipped locally — and T022's
// staging; this test certifies them together against the response shape
// they exist for. TestCollect_NoNewMessages_CheckpointDoesNotAdvance covers
// the complementary loose-Slack cases (a window that ignores oldest and
// returns old messages, and an empty first run); this one models a Slack
// that honors the window. Thread re-checks gated on latest_reply are US3's
// and user refreshes gated on updated are US4's — an empty window owes
// neither — so the seeded thread's latest_reply is deliberately older than
// its conversation's checkpoint: an unchanged thread stays unfetched even
// once the US3 gate lands.
func TestCollect_OldestWindow_EmptyReRunEmitsNothingAndWritesNoState(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()
	emitter := &FakeRecordEmitter{}

	// One empty terminal page per conversation: the window-honoring
	// Slack. Nothing is newer than either checkpoint, so
	// conversations.history returns 0 messages with has_more false.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{historyPage(nil, false, "")}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{historyPage(nil, false, "")}

	// Both conversations carry full checkpoints — the greatest ts, the
	// diagnostic timestamp, and (for the first) one open thread — so
	// "updates no state" (US-2 scenario 1) is asserted against real
	// entry contents, not against absence.
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000200",
				LastSeenAt: "2026-12-03T17:30:35Z",
				Threads: map[string]string{
					"1712140000.000900": "1712150100.000500",
				},
			},
			"C056QRS78E": {
				LastSeenTS: "1712150700.000150",
				LastSeenAt: "2026-12-03T17:45:10Z",
			},
		},
	}
	store := &MemoryStateStore{}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	opts := Options{
		Client:  client,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}
	summary := runCollectorWithStore(t, opts, store)

	// The run drains the scope — one result per conversation in
	// scope-sorted order — and a fully empty run is not an error.
	if got, want := len(summary.Conversations), 2; got != want {
		t.Fatalf("summary.Conversations = %d entries, want %d (the empty re-run still drains the scope)", got, want)
	}
	if got, want := summary.Conversations[0].ConversationID, "C012ABC34D"; got != want {
		t.Errorf("summary.Conversations[0] = %q, want %q (scope-sorted order)", got, want)
	}
	if got, want := summary.Conversations[1].ConversationID, "C056QRS78E"; got != want {
		t.Errorf("summary.Conversations[1] = %q, want %q (scope-sorted order)", got, want)
	}
	if summary.Err != nil {
		t.Errorf("summary.Err = %v, want nil (a fully empty run is not an error)", summary.Err)
	}

	// Per conversation: one page streamed — the single window probe an
	// empty re-run costs — and nothing emitted, fetched, or advanced.
	for _, result := range summary.Conversations {
		if result.Err != nil {
			t.Errorf("conversation %s err = %v, want nil", result.ConversationID, result.Err)
		}
		if got, want := result.PagesStreamed, 1; got != want {
			t.Errorf("conversation %s PagesStreamed = %d, want %d (one window probe; the empty terminal page ends the walk)", result.ConversationID, got, want)
		}
		if got, want := result.ThreadsFetched, 0; got != want {
			t.Errorf("conversation %s ThreadsFetched = %d, want %d (0 messages means no parent surfaced)", result.ConversationID, got, want)
		}
		if got, want := result.MessagesEmitted, 0; got != want {
			t.Errorf("conversation %s MessagesEmitted = %d, want %d", result.ConversationID, got, want)
		}
		if got := result.NewLastSeenTS; got != "" {
			t.Errorf("conversation %s NewLastSeenTS = %q, want empty (nothing advanced)", result.ConversationID, got)
		}
	}

	// The request shape the window exists for: exactly one history call
	// per conversation, each carrying that conversation's stored
	// last_seen_ts as oldest, the spec's 200-message page budget, and a
	// fresh cursor — the bounded work an empty re-run performs.
	if got, want := len(client.HistoryCalls), 2; got != want {
		t.Fatalf("history calls = %d, want %d (one per conversation)", got, want)
	}
	wantOldest := map[string]string{
		"C012ABC34D": "1712150400.000200",
		"C056QRS78E": "1712150700.000150",
	}
	for i, call := range client.HistoryCalls {
		if got, want := call.Oldest, wantOldest[call.ChannelID]; got != want {
			t.Errorf("history call %d (%s) oldest = %q, want %q (the stored last_seen_ts; FR-005)", i, call.ChannelID, got, want)
		}
		if got, want := call.Limit, historyPageLimit; got != want {
			t.Errorf("history call %d (%s) limit = %d, want %d (the spec's page budget)", i, call.ChannelID, got, want)
		}
		if got, want := call.Cursor, ""; got != want {
			t.Errorf("history call %d (%s) cursor = %q, want %q (a fresh walk)", i, call.ChannelID, got, want)
		}
	}

	// Zero emissions and zero thread fetches: the push/append path is
	// not invoked for any conversation (US-2 scenario 2), and no
	// conversations.replies call exists to make — "Slack returns 0
	// messages and threads".
	if got := len(emitter.Records); got != 0 {
		t.Errorf("emitted %d records, want 0 (the emitter is not invoked for any conversation)", got)
	}
	if got := len(client.RepliesCalls); got != 0 {
		t.Errorf("replies calls = %d, want 0 (no thread work on an empty window)", got)
	}

	// No advancement means no save: StateAdvanced is the
	// save-if-advanced rule's key and Writes is its observable — the
	// seed save is still the only one.
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false (no checkpoint moved)")
	}
	if got, want := store.Writes, 1; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed only; the empty re-run must not touch state)", got, want)
	}

	// What the file would have held: both entries come back exactly as
	// seeded — greatest ts, diagnostic timestamp, and the open-thread
	// map untouched.
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	for _, id := range []string{"C012ABC34D", "C056QRS78E"} {
		got, want := after.Conversations[id], seed.Conversations[id]
		if got == nil {
			t.Fatalf("state after the run has no entry for %s", id)
		}
		if got.LastSeenTS != want.LastSeenTS {
			t.Errorf("conversation %s LastSeenTS = %q, want %q (unchanged)", id, got.LastSeenTS, want.LastSeenTS)
		}
		if got.LastSeenAt != want.LastSeenAt {
			t.Errorf("conversation %s LastSeenAt = %q, want %q (unchanged)", id, got.LastSeenAt, want.LastSeenAt)
		}
		if !maps.Equal(got.Threads, want.Threads) {
			t.Errorf("conversation %s Threads = %v, want %v (unchanged)", id, got.Threads, want.Threads)
		}
	}
}

// TestCollect_IdempotentReRun_SecondRunEmitsNothingAndStateStaysByteEqual pins
// T025 — US-2's two-run acceptance gate for the 15-minute schedule (FR-019,
// SC-002). Run one is a genuine first run: the store starts empty, the walk
// omits oldest (FR-005), and every seeded message is candidate-new, so the
// checkpoints run two loads are the ones the production promote-and-save path
// actually wrote — not a test-seeded stand-in. Run two then faces the
// unchanged workspace: each conversation's second seeded page is the empty
// terminal response a window-honoring Slack returns for oldest =
// last_seen_ts (data-model.md's "Empty re-run" transition; fake_client.go's
// serving rule names this exact case), and the run MUST come back empty —
// zero records (US-2 scenarios 1 and 2: the push/append path is not invoked
// for any conversation), zero thread fetches, no advancement, no Save, and
// state byte-equal across the run (scenario 3).
//
// Byte-equality is pinned through both observables the state layer exposes:
// the unchanged Writes counter proves Save was never invoked (FR-019 skips
// the save entirely rather than rewriting identical bytes), and the marshaled
// store.Load() bytes from before and after run two compare equal —
// CollectorState.MarshalJSON emits exactly the bytes FileStateStore.Save
// writes and encoding/json sorts map keys, so equal bytes are the in-memory
// form of SC-002's file comparison.
// TestCollect_OldestWindow_EmptyReRunEmitsNothingAndWritesNoState pins the
// same window-honoring response against a test-seeded store in a single run;
// this test's addition is the cadence — run one's own promotion supplies run
// two's window — while the loose-Slack complements (a window that ignores
// oldest and re-serves old messages, skipped locally by the ts <= last_seen_ts
// rule) live in TestCollect_NoNewMessages_CheckpointDoesNotAdvance and
// TestCollect_Stream_BoundaryMessage_SkippedViaLastSeenComparison.
func TestCollect_IdempotentReRun_SecondRunEmitsNothingAndStateStaysByteEqual(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()

	// FR-015 (T032/T033): run one observes the standard author, so the
	// post-scope refresh fetches the profile — and, with no UserEmitter
	// wired, emits and stages nothing, so no user is tracked in state
	// and run two's refresh set is empty. The fake fails loudly on
	// unseeded users.
	client.Users[cannedUser().ID] = cannedUser()

	// Each conversation serves two pages: run one's single terminal page of
	// messages, then run two's empty terminal page — the response a
	// window-honoring Slack returns when nothing is newer than the
	// checkpoint run one wrote. Slack's own state is unchanged; the empty
	// page is what the oldest window makes of it.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "engineering, collected by the first run"),
			pageMessage("1712150400.000200", "engineering, collected by the first run too"),
			pageMessage("1712150400.000300", "engineering, the first run's greatest ts"),
		}, false, ""),
		historyPage(nil, false, ""),
	}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150600.000100", "design, collected by the first run"),
			pageMessage("1712150600.000200", "design, the first run's greatest ts"),
		}, false, ""),
		historyPage(nil, false, ""),
	}

	// Run one: the first run over the fresh store — the emitted count the
	// re-run is measured against, and the one save that establishes the
	// checkpoints run two must leave untouched.
	firstEmitter := &FakeRecordEmitter{}
	opts := Options{
		Client:  client,
		Scope:   *scope,
		Emitter: firstEmitter,
		TeamID:  "T012ABCD9",
	}
	store := &MemoryStateStore{}
	first := runCollectorWithStore(t, opts, store)

	if got, want := len(first.Conversations), 2; got != want {
		t.Fatalf("first run Conversations = %d entries, want %d (one per in-scope conversation)", got, want)
	}
	firstEng, firstDesign := first.Conversations[0], first.Conversations[1]
	if firstEng.ConversationID != "C012ABC34D" || firstDesign.ConversationID != "C056QRS78E" {
		t.Fatalf("first run order = [%s, %s], want [C012ABC34D, C056QRS78E] (scope-sorted)", firstEng.ConversationID, firstDesign.ConversationID)
	}
	for _, result := range []struct {
		got          ConversationResult
		wantEmitted  int
		wantLastSeen string
	}{
		{firstEng, 3, "1712150400.000300"},
		{firstDesign, 2, "1712150600.000200"},
	} {
		if result.got.Err != nil {
			t.Fatalf("first run conversation %s err = %v, want nil", result.got.ConversationID, result.got.Err)
		}
		if got, want := result.got.PagesStreamed, 1; got != want {
			t.Errorf("first run conversation %s PagesStreamed = %d, want %d", result.got.ConversationID, got, want)
		}
		if got, want := result.got.MessagesEmitted, result.wantEmitted; got != want {
			t.Errorf("first run conversation %s MessagesEmitted = %d, want %d", result.got.ConversationID, got, want)
		}
		if got, want := result.got.NewLastSeenTS, result.wantLastSeen; got != want {
			t.Errorf("first run conversation %s NewLastSeenTS = %q, want %q", result.got.ConversationID, got, want)
		}
	}
	if got, want := len(firstEmitter.Records), 5; got != want {
		t.Fatalf("first run emitted %d records, want %d (the captured count the second run is measured against)", got, want)
	}
	if !first.StateAdvanced {
		t.Fatal("first run StateAdvanced = false, want true (both conversations advanced)")
	}
	if got, want := store.Writes, 1; got != want {
		t.Fatalf("MemoryStateStore.Writes after the first run = %d, want %d (the fresh store's only write is the first run's save)", got, want)
	}

	// What the state file would hold entering run two: the loaded state's
	// marshaled bytes, and the checkpoints run two's window derives from —
	// asserted against real entry contents, not against absence.
	stateBefore, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() before the second run: %v", err)
	}
	beforeBytes, err := json.Marshal(stateBefore)
	if err != nil {
		t.Fatalf("marshaling state before the second run: %v", err)
	}
	for id, wantTS := range map[string]string{
		"C012ABC34D": "1712150400.000300",
		"C056QRS78E": "1712150600.000200",
	} {
		checkpoint := stateBefore.Conversations[id]
		if checkpoint == nil || checkpoint.LastSeenTS != wantTS {
			t.Fatalf("checkpoint %s before the second run = %+v, want LastSeenTS %q (promoted by the first run's save)", id, checkpoint, wantTS)
		}
		if checkpoint.LastSeenAt == "" {
			t.Errorf("checkpoint %s LastSeenAt = empty, want the first run's diagnostic timestamp", id)
		}
	}
	writesBeforeSecondRun := store.Writes
	callsBeforeSecondRun := len(client.HistoryCalls)

	// Run two: the launchd cadence's next 15-minute invocation — a fresh
	// collector and emitter over the same client and store, with the
	// workspace unchanged since run one.
	secondEmitter := &FakeRecordEmitter{}
	opts.Emitter = secondEmitter
	second := runCollectorWithStore(t, opts, store)

	// The re-run still drains the scope — one result per conversation in
	// scope-sorted order — and a fully empty run is not an error.
	if got, want := len(second.Conversations), 2; got != want {
		t.Fatalf("second run Conversations = %d entries, want %d (the empty re-run still drains the scope)", got, want)
	}
	if got, want := second.Conversations[0].ConversationID, "C012ABC34D"; got != want {
		t.Errorf("second run Conversations[0] = %q, want %q (scope-sorted order)", got, want)
	}
	if got, want := second.Conversations[1].ConversationID, "C056QRS78E"; got != want {
		t.Errorf("second run Conversations[1] = %q, want %q (scope-sorted order)", got, want)
	}
	if second.Err != nil {
		t.Errorf("second run summary.Err = %v, want nil (a fully empty run is not an error)", second.Err)
	}
	for _, result := range second.Conversations {
		if result.Err != nil {
			t.Errorf("second run conversation %s err = %v, want nil", result.ConversationID, result.Err)
		}
		if got, want := result.PagesStreamed, 1; got != want {
			t.Errorf("second run conversation %s PagesStreamed = %d, want %d (one window probe; the empty terminal page ends the walk)", result.ConversationID, got, want)
		}
		if got, want := result.ThreadsFetched, 0; got != want {
			t.Errorf("second run conversation %s ThreadsFetched = %d, want %d (0 messages means no parent surfaced)", result.ConversationID, got, want)
		}
		if got, want := result.MessagesEmitted, 0; got != want {
			t.Errorf("second run conversation %s MessagesEmitted = %d, want %d", result.ConversationID, got, want)
		}
		if got := result.NewLastSeenTS; got != "" {
			t.Errorf("second run conversation %s NewLastSeenTS = %q, want empty (nothing advanced)", result.ConversationID, got)
		}
	}

	// US-2 scenarios 1 and 2: the second run emits zero records — the
	// push/append path is not invoked for any conversation — and no thread
	// work exists to make ("Slack returns 0 messages and threads").
	if got := len(secondEmitter.Records); got != 0 {
		t.Errorf("second run emitted %d records, want 0 (the emitter is not invoked for any conversation)", got)
	}
	if got := len(client.RepliesCalls); got != 0 {
		t.Errorf("replies calls = %d, want 0 (no thread work on an empty window)", got)
	}

	// The window run two asked for is the checkpoint run one promoted: one
	// history request per conversation carrying that conversation's
	// first-run greatest ts as oldest, the spec's page budget, and a fresh
	// cursor — the bounded work an empty re-run performs.
	secondRunCalls := client.HistoryCalls[callsBeforeSecondRun:]
	if got, want := len(secondRunCalls), 2; got != want {
		t.Fatalf("second run history calls = %d, want %d (one per conversation)", got, want)
	}
	wantOldest := map[string]string{
		"C012ABC34D": "1712150400.000300",
		"C056QRS78E": "1712150600.000200",
	}
	for i, call := range secondRunCalls {
		if got, want := call.Oldest, wantOldest[call.ChannelID]; got != want {
			t.Errorf("second run history call %d (%s) oldest = %q, want %q (the checkpoint the first run promoted; FR-005)", i, call.ChannelID, got, want)
		}
		if got, want := call.Limit, historyPageLimit; got != want {
			t.Errorf("second run history call %d (%s) limit = %d, want %d (the spec's page budget)", i, call.ChannelID, got, want)
		}
		if got, want := call.Cursor, ""; got != want {
			t.Errorf("second run history call %d (%s) cursor = %q, want %q (a fresh walk)", i, call.ChannelID, got, want)
		}
	}

	// No advancement means no save (FR-019): StateAdvanced is the
	// save-if-advanced rule's key and the unchanged Writes counter is its
	// observable — the first run's save is still the only one.
	if second.StateAdvanced {
		t.Error("second run StateAdvanced = true, want false (no checkpoint moved)")
	}
	if got, want := store.Writes, writesBeforeSecondRun; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the second run must not call Save)", got, want)
	}

	// US-2 scenario 3, SC-002: the state the file would hold is byte-equal
	// across the second run — the marshaled bytes compare equal before and
	// after, the in-memory form of the file comparison.
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the second run: %v", err)
	}
	afterBytes, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("marshaling state after the second run: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("state bytes changed across the second run: before %s, after %s", beforeBytes, afterBytes)
	}
}

// TestCollect_StagingIsolation_MidConversationFailureDiscardsStagingAndPromotesOthers
// pins the T026 contract — FR-013's staging half, from the failure side. A
// typed failure landing mid-conversation — page one served and emitted, page
// two's fetch in flight — discards only that conversation's staging: the
// stored checkpoint does not advance, and the persisted entry keeps its
// pre-run last_seen_ts, diagnostic last_seen_at, and threads untouched. The
// conversations before and after it in scope order still collect and
// promote — failure isolation continues the run where an interrupt stops it
// — and the run's single save carries both promotions. RunSummary records
// the failure per-conversation: the failed entry wraps the injected typed
// error with its classification intact, summary.Err joins it, and Run
// itself returns no error on partial success (runCollectorWithStore fails
// this test if it does).
//
// The injected failure is an exhausted rate limit on page two's fetch: the
// shared limiter already retried the 429 honoring Retry-After, so the walk
// sees the terminal *slackapi.RateLimitError mid-walk (FR-016) — a failure
// that can land on any page, not only the first, unlike the not_in_channel
// lane TestCollect_HistoryFailure_IsolatedPerConversation pins, and a typed
// failure rather than the context cancellation
// TestCollect_Interrupt_InFlightConversationDiscardsStaging pins.
func TestCollect_StagingIsolation_MidConversationFailureDiscardsStagingAndPromotesOthers(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
		convEntry("D056QRS12F", "jane", models.ConversationTypeDM, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()
	emitter := &FakeRecordEmitter{}

	// FR-015 (T032): the user refresh runs after the scope drains —
	// including on a run carrying an isolated mid-conversation failure —
	// and the fake fails loudly on unseeded users, so the standard
	// author's profile is seeded for the fetch the observed messages
	// trigger.
	client.Users[cannedUser().ID] = cannedUser()

	// The conversation before the failure completes on one page. The
	// failing conversation is mid-walk when the failure lands: page one
	// serves and emits, and page two's fetch is the one that fails — the
	// candidate page one reached is the staging the failure must discard.
	// The conversation after the failure is the run-continuation proof:
	// failure isolation collects it where an interrupt would not reach.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "collected to completion before the failure"),
			pageMessage("1712150400.000200", "the conversation before the failure promotes"),
		}, false, ""),
	}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000150", "emitted from the page before the failing fetch"),
			pageMessage("1712150400.000250", "emitted too; the candidate it reached is the staging the failure discards"),
		}, true, "cursor-page-two"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000350", "never fetched; the walk stopped at the failed fetch"),
			pageMessage("1712150400.000450", "never fetched either"),
		}, false, ""),
	}
	client.History["D056QRS12F"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000300", "collected after the failure; the run continued"),
			pageMessage("1712150400.000400", "the conversation after the failure promotes too"),
		}, false, ""),
	}

	// The failure lands on C056QRS78E's second fetch: the sequence's nil
	// entry lets page one serve, then the terminal rate limit — the shared
	// limiter's exhausted 429 retries (FR-016) — fails page two's fetch
	// without consuming it.
	client.HistoryErrors["C056QRS78E"] = []error{
		nil,
		&slackapi.RateLimitError{RetryAfter: time.Second},
	}

	// Every conversation carries a stored checkpoint — and the failing one
	// a diagnostic timestamp and thread entry — so "did not advance" is
	// asserted against the pre-run entry contents, not against absence.
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000050", LastSeenAt: "2026-12-03T17:00:00Z"},
			"C056QRS78E": {
				LastSeenTS: "1712150400.000060",
				LastSeenAt: "2026-12-03T17:30:00Z",
				Threads:    map[string]string{"1712140000.000100": "1712140000.000200"},
			},
			"D056QRS12F": {LastSeenTS: "1712150400.000070", LastSeenAt: "2026-12-03T18:00:00Z"},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	opts := Options{
		Client:  client,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}
	summary := runCollectorWithStore(t, opts, store)

	// The scope drains — one result per conversation in the scope's sorted
	// order — and partial success is not a run error (the helper fails the
	// test if Run returns one).
	wantOrder := []string{"C012ABC34D", "C056QRS78E", "D056QRS12F"}
	if got, want := len(summary.Conversations), len(wantOrder); got != want {
		t.Fatalf("summary.Conversations = %d entries, want %d (one per in-scope conversation)", got, want)
	}
	for i, id := range wantOrder {
		if summary.Conversations[i].ConversationID != id {
			t.Fatalf("summary.Conversations[%d] = %q, want %q (scope-sorted order)", i, summary.Conversations[i].ConversationID, id)
		}
	}
	before, failed, after := summary.Conversations[0], summary.Conversations[1], summary.Conversations[2]

	// The conversation before the failure collected and promoted.
	if before.Err != nil {
		t.Errorf("conversation before the failure err = %v, want nil", before.Err)
	}
	if got, want := before.PagesStreamed, 1; got != want {
		t.Errorf("conversation before the failure PagesStreamed = %d, want %d", got, want)
	}
	if got, want := before.MessagesEmitted, 2; got != want {
		t.Errorf("conversation before the failure MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := before.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("conversation before the failure NewLastSeenTS = %q, want %q", got, want)
	}

	// The failed conversation: partial work emitted, staging discarded, no
	// advancement — and the recorded error is the typed mid-walk failure
	// with its classification intact through the wrap.
	if failed.Err == nil {
		t.Fatal("failed conversation err = nil, want the page-two fetch failure")
	}
	var convErr *ConversationError
	if !errors.As(failed.Err, &convErr) || convErr.ConversationID != "C056QRS78E" || convErr.Op != OpConversationHistory {
		t.Errorf("failed conversation err = %v, want *ConversationError for C056QRS78E with op %q", failed.Err, OpConversationHistory)
	}
	var rateLimitErr *slackapi.RateLimitError
	if !errors.As(failed.Err, &rateLimitErr) || rateLimitErr.RetryAfter != time.Second {
		t.Errorf("failed conversation err = %v, want a wrapped *slackapi.RateLimitError with RetryAfter %v", failed.Err, time.Second)
	}
	if got, want := failed.PagesStreamed, 1; got != want {
		t.Errorf("failed conversation PagesStreamed = %d, want %d (page one was served and emitted before the failure)", got, want)
	}
	if got, want := failed.MessagesEmitted, 2; got != want {
		t.Errorf("failed conversation MessagesEmitted = %d, want %d (partial work is emitted, at-least-once)", got, want)
	}
	if got := failed.NewLastSeenTS; got != "" {
		t.Errorf("failed conversation NewLastSeenTS = %q, want empty (the mid-walk failure discards its staging; FR-013)", got)
	}

	// The conversation after the failure collected and promoted too — the
	// continuation an interrupt would not have reached.
	if after.Err != nil {
		t.Errorf("conversation after the failure err = %v, want nil (failure isolation continues the run)", after.Err)
	}
	if got, want := after.PagesStreamed, 1; got != want {
		t.Errorf("conversation after the failure PagesStreamed = %d, want %d", got, want)
	}
	if got, want := after.MessagesEmitted, 2; got != want {
		t.Errorf("conversation after the failure MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := after.NewLastSeenTS, "1712150400.000400"; got != want {
		t.Errorf("conversation after the failure NewLastSeenTS = %q, want %q", got, want)
	}

	// RunSummary records the failure per-conversation: summary.Err joins
	// it while the successful conversations' advancement is still reported.
	if summary.Err == nil {
		t.Fatal("summary.Err = nil, want the joined per-conversation failure")
	}
	var joined *ConversationError
	if !errors.As(summary.Err, &joined) || joined.ConversationID != "C056QRS78E" {
		t.Errorf("summary.Err = %v, want the *ConversationError for C056QRS78E inside the join", summary.Err)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the successful conversations advanced)")
	}

	// The save-if-advanced rule wrote exactly once — the seed plus the
	// run's single save — and that save promoted both successful
	// conversations' checkpoints while the failed one's entry stayed
	// frozen: same last_seen_ts, same diagnostic last_seen_at, same
	// threads.
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed plus the run's one save)", got, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("loading state after the run: %v", err)
	}
	for id, wantTS := range map[string]string{
		"C012ABC34D": "1712150400.000200",
		"C056QRS78E": "1712150400.000060",
		"D056QRS12F": "1712150400.000400",
	} {
		checkpoint := loaded.Conversations[id]
		if checkpoint == nil || checkpoint.LastSeenTS != wantTS {
			t.Errorf("checkpoint %s = %+v, want LastSeenTS %q (only the failed conversation stays frozen)", id, checkpoint, wantTS)
		}
	}
	for id, seededAt := range map[string]string{
		"C012ABC34D": "2026-12-03T17:00:00Z",
		"D056QRS12F": "2026-12-03T18:00:00Z",
	} {
		checkpoint := loaded.Conversations[id]
		if checkpoint == nil {
			t.Errorf("state after the run has no entry for %s, want the promoted checkpoint", id)
			continue
		}
		if checkpoint.LastSeenAt == "" || checkpoint.LastSeenAt == seededAt {
			t.Errorf("checkpoint %s LastSeenAt = %q, want the run's diagnostic timestamp (promotion rewrote the entry)", id, checkpoint.LastSeenAt)
		}
	}
	failedCheckpoint := loaded.Conversations["C056QRS78E"]
	if failedCheckpoint == nil {
		t.Fatal("state after the run has no entry for C056QRS78E, want the frozen pre-run checkpoint")
	}
	if got, want := failedCheckpoint.LastSeenAt, "2026-12-03T17:30:00Z"; got != want {
		t.Errorf("failed conversation LastSeenAt = %q, want %q (the frozen entry keeps its diagnostic timestamp)", got, want)
	}
	wantThreads := map[string]string{"1712140000.000100": "1712140000.000200"}
	if got := failedCheckpoint.Threads; !maps.Equal(got, wantThreads) {
		t.Errorf("failed conversation Threads = %v, want %v (the frozen entry keeps its thread map)", got, wantThreads)
	}

	// The Slack surface: the failing conversation made exactly two calls —
	// page one's successful fetch and page two's failed fetch, which the
	// walk does not retry (the limiter's retries happened below the seam)
	// — and the conversations before and after it one call each. The
	// failed fetch carried page one's cursor: the failure is genuinely
	// mid-conversation, not a first-fetch failure.
	callsFor := func(id string) int {
		n := 0
		for _, call := range client.HistoryCalls {
			if call.ChannelID == id {
				n++
			}
		}
		return n
	}
	if got, want := callsFor("C012ABC34D"), 1; got != want {
		t.Errorf("history calls for C012ABC34D = %d, want %d", got, want)
	}
	if got, want := callsFor("C056QRS78E"), 2; got != want {
		t.Errorf("history calls for C056QRS78E = %d, want %d (page one's fetch plus the failed page-two fetch)", got, want)
	}
	if got, want := callsFor("D056QRS12F"), 1; got != want {
		t.Errorf("history calls for D056QRS12F = %d, want %d (failure isolation still collects it)", got, want)
	}
	erroredFetches := 0
	for _, call := range client.HistoryCalls {
		if call.ChannelID != "C056QRS78E" || call.Err == nil {
			continue
		}
		erroredFetches++
		if got, want := call.Cursor, "cursor-page-two"; got != want {
			t.Errorf("failed fetch cursor = %q, want %q (the failure is page two's fetch, mid-conversation)", got, want)
		}
		var injected *slackapi.RateLimitError
		if !errors.As(call.Err, &injected) {
			t.Errorf("failed fetch err = %v, want the injected *slackapi.RateLimitError", call.Err)
		}
	}
	if got, want := erroredFetches, 1; got != want {
		t.Errorf("errored fetches for C056QRS78E = %d, want %d", got, want)
	}
	if got := len(client.RepliesCalls); got != 0 {
		t.Errorf("replies calls = %d, want 0 (no thread work in this scenario)", got)
	}

	// Emissions carry the successful conversations' records plus the
	// failed conversation's page one — partial work stays emitted,
	// at-least-once — while page two's never-fetched messages appear
	// nowhere.
	wantTSs := []string{
		"1712150400.000100", "1712150400.000200", // C012ABC34D
		"1712150400.000150", "1712150400.000250", // C056QRS78E, page one
		"1712150400.000300", "1712150400.000400", // D056QRS12F
	}
	if got := emittedTSs(emitter); !slices.Equal(got, wantTSs) {
		t.Errorf("emitted ts = %v, want %v (scope order, and the failed conversation's page two never fetched)", got, wantTSs)
	}
}

// TestCollect_ExhaustedRateLimitRetries_SurfaceEndpointAndRetryCount pins
// T039 — FR-016's identification half. When the client's 429 retries run
// out, the failure that surfaces must name both the endpoint and the retry
// count: the typed error's Op is the Slack method (the Op constants'
// contract), and wrapExhaustedRateLimit wraps the terminal
// *slackapi.RateLimitError with the mirrored retry budget. Each of the
// three fetch surfaces routes through a walk with its own isolation lane —
// conversations.history and conversations.replies fail the conversation
// (FR-013) while users.info fails only the user (FR-015, spec users edge
// case: profile refresh MUST NOT abort message collection) — so each
// subtest pins the rendered identification together with its lane's
// isolation posture. The %w wrap keeps the RateLimitError recoverable
// through errors.As, so classification (IsRateLimitError, the credential
// scrubbing the state tests pin) keeps working past the wrap.
func TestCollect_ExhaustedRateLimitRetries_SurfaceEndpointAndRetryCount(t *testing.T) {
	t.Run("HistoryFetch", func(t *testing.T) {
		// The exhausted 429 lands on the second conversation's first
		// fetch: no page is ever served, the conversation fails under
		// FR-013 isolation, and the conversation before it still
		// collects and promotes.
		scope, err := NewCollectionScope([]config.ConversationConfig{
			convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
			convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
		})
		if err != nil {
			t.Fatalf("NewCollectionScope() error = %v, want nil", err)
		}
		client := NewFakeSlackClient()
		emitter := &FakeRecordEmitter{}
		client.Users[cannedUser().ID] = cannedUser()
		client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{
				pageMessage("1712150400.000100", "collected to completion"),
			}, false, ""),
		}
		// A single persistent entry: the terminal *slackapi.RateLimitError
		// the client surfaces once its retries run out (the limiter's
		// retries happen below the seam, so the walk sees the error once).
		client.HistoryErrors["C056QRS78E"] = []error{
			&slackapi.RateLimitError{RetryAfter: 2 * time.Second},
		}

		summary := runCollectorWithStore(t, Options{
			Client:  client,
			Scope:   *scope,
			Emitter: emitter,
			TeamID:  "T012ABCD9",
		}, &MemoryStateStore{})

		failed := summary.Conversations[1]
		if failed.Err == nil {
			t.Fatal("failed conversation err = nil, want the exhausted rate-limit failure")
		}
		// The identification contract: the rendered failure names the
		// endpoint (the Op) and the retry count (the mirrored budget) —
		// the full FR-016 sentence.
		wantErr := "conversations.history C056QRS78E: exhausted 3 rate-limit retries: rate limited, retry after 2s"
		if got := failed.Err.Error(); got != wantErr {
			t.Errorf("failed conversation err = %q, want %q", got, wantErr)
		}
		var rateLimitErr *slackapi.RateLimitError
		if !errors.As(failed.Err, &rateLimitErr) || rateLimitErr.RetryAfter != 2*time.Second {
			t.Errorf("failed conversation err = %v, want the *slackapi.RateLimitError recoverable through the wrap with RetryAfter %v", failed.Err, 2*time.Second)
		}
		if got, want := failed.NewLastSeenTS, ""; got != want {
			t.Errorf("failed conversation NewLastSeenTS = %q, want %q (a failed walk promotes nothing)", got, want)
		}
		healthy := summary.Conversations[0]
		if healthy.Err != nil {
			t.Errorf("healthy conversation err = %v, want nil (failure isolation continues the run)", healthy.Err)
		}
		if got, want := healthy.MessagesEmitted, 1; got != want {
			t.Errorf("healthy conversation MessagesEmitted = %d, want %d", got, want)
		}
		if got, want := emittedTSs(emitter), []string{"1712150400.000100"}; !slices.Equal(got, want) {
			t.Errorf("emitted ts = %v, want %v (the healthy conversation's message only)", got, want)
		}
	})

	t.Run("ThreadFetch", func(t *testing.T) {
		// The exhausted 429 lands on a first-observed parent's inline
		// conversations.replies fetch: the parent's own record emitted
		// first (at-least-once partial work, FR-013), then the thread
		// fetch fails the conversation.
		const parentTS = "1712150400.000200"
		opts := validOptions(t)
		client := opts.Client.(*FakeSlackClient)
		emitter := opts.Emitter.(*FakeRecordEmitter)

		parent := pageMessage(parentTS, "the parent whose thread fetch exhausts its 429 retries")
		parent.ReplyCount = 2
		client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{
				pageMessage("1712150400.000100", "a plain message before the parent"),
				parent,
			}, false, ""),
		}
		// The thread's first fetch is the terminal rate limit; the error
		// path never consults the page queue, so no replies page is
		// seeded.
		client.RepliesErrors["C012ABC34D"] = map[string][]error{
			parentTS: {&slackapi.RateLimitError{RetryAfter: 2 * time.Second}},
		}

		summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
		result := summary.Conversations[0]

		if result.Err == nil {
			t.Fatal("conversation err = nil, want the thread fetch's exhausted rate-limit failure")
		}
		wantErr := "conversations.replies C012ABC34D: fetching thread " + parentTS + ": exhausted 3 rate-limit retries: rate limited, retry after 2s"
		if got := result.Err.Error(); got != wantErr {
			t.Errorf("conversation err = %q, want %q", got, wantErr)
		}
		var rateLimitErr *slackapi.RateLimitError
		if !errors.As(result.Err, &rateLimitErr) || rateLimitErr.RetryAfter != 2*time.Second {
			t.Errorf("conversation err = %v, want the *slackapi.RateLimitError recoverable through the wrap with RetryAfter %v", result.Err, 2*time.Second)
		}
		if got, want := len(client.RepliesCalls), 1; got != want {
			t.Errorf("replies calls = %d, want %d (the failed fetch was issued)", got, want)
		}
		if got, want := result.ThreadsFetched, 1; got != want {
			t.Errorf("ThreadsFetched = %d, want %d (an issued fetch that failed is still counted)", got, want)
		}
		// Partial work stays emitted at-least-once; the walk's staging is
		// discarded.
		if got, want := emittedTSs(emitter), []string{"1712150400.000100", parentTS}; !slices.Equal(got, want) {
			t.Errorf("emitted ts = %v, want %v (the plain message and the parent, emitted before the thread fetch failed)", got, want)
		}
		if got, want := result.NewLastSeenTS, ""; got != want {
			t.Errorf("NewLastSeenTS = %q, want %q (the mid-walk failure discards its staging)", got, want)
		}
	})

	t.Run("UserFetch", func(t *testing.T) {
		// The exhausted 429 lands on the standard fixture author's
		// users.info fetch: the conversation's message collection
		// completed and promoted first, because a profile-refresh
		// failure is per-user, never a conversation or run failure.
		opts := validOptions(t)
		client := opts.Client.(*FakeSlackClient)
		records := opts.Emitter.(*FakeRecordEmitter)
		client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
			historyPage([]slackapi.Message{
				pageMessage("1712150400.000100", "a message whose author's profile fetch exhausts its 429 retries"),
			}, false, ""),
		}
		// The author's users.info fetch is the terminal rate limit; the
		// injected error takes precedence over the seeded profile.
		client.UserErrors[cannedUser().ID] = []error{
			&slackapi.RateLimitError{RetryAfter: time.Second},
		}

		summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
		result := summary.Conversations[0]

		if result.Err != nil {
			t.Fatalf("conversation err = %v, want nil (a user-refresh failure is not a conversation failure)", result.Err)
		}
		if got, want := result.MessagesEmitted, 1; got != want {
			t.Errorf("MessagesEmitted = %d, want %d (message collection completed)", got, want)
		}
		if got, want := emittedTSs(records), []string{"1712150400.000100"}; !slices.Equal(got, want) {
			t.Errorf("emitted ts = %v, want %v (message collection completed)", got, want)
		}
		// The failure is recorded as a per-user *UserError whose render
		// carries both halves of the identification.
		var userErr *UserError
		if !errors.As(summary.Err, &userErr) {
			t.Fatalf("summary.Err = %v, want a *UserError wrapping the failed users.info fetch", summary.Err)
		}
		wantErr := "users.info " + cannedUser().ID + ": exhausted 3 rate-limit retries: rate limited, retry after 1s"
		if got := userErr.Error(); got != wantErr {
			t.Errorf("user err = %q, want %q", got, wantErr)
		}
		var rateLimitErr *slackapi.RateLimitError
		if !errors.As(userErr.Err, &rateLimitErr) || rateLimitErr.RetryAfter != time.Second {
			t.Errorf("user err = %v, want the *slackapi.RateLimitError recoverable through the wrap with RetryAfter %v", userErr.Err, time.Second)
		}
		if got, want := summary.UsersChecked, 1; got != want {
			t.Errorf("UsersChecked = %d, want %d (the failed fetch was issued and counted)", got, want)
		}
	})
}

// The scripted-server fixtures below drive the real *slackapi.Client —
// the production request loop with its shared limiter, 429 backoff, and
// retries — against an httptest server, because US6's pacing and backoff
// behaviors live below the FakeSlackClient seam: the fake returns errors
// but never backs off, and the collector adds no second limiter, retry
// loop, or sleep of its own (FR-016). Observing backoff and pacing
// requires watching real requests arrive at a real server.

// recordedSlackRequest is one scripted-server observation: the endpoint
// hit, the form the client posted, and the server-side arrival time. The
// form carries the same-page-retry proof (US6 scenario 1) and the arrival
// time the backoff and pacing proofs (scenarios 1 and 2).
type recordedSlackRequest struct {
	endpoint string
	form     url.Values
	at       time.Time
}

// slackRequestLog is the mutex-guarded record the scripted server appends
// to from its handler goroutines and the test body reads between and
// after runs. Handlers never touch *testing.T — the log is the only
// surface shared across that goroutine boundary, and its mutex is what
// keeps the handlers race-detector clean.
type slackRequestLog struct {
	mu       sync.Mutex
	requests []recordedSlackRequest
}

// record appends one observation. endpoint is the Slack method name — the
// limiter's key — so an unexpected path stays visible in the log rather
// than silently matching a known endpoint's counts.
func (l *slackRequestLog) record(endpoint string, form url.Values) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, recordedSlackRequest{endpoint: endpoint, form: form, at: time.Now()})
}

// reset drops every observation, so a server shared by successive runs
// reads per-run counts and timings.
func (l *slackRequestLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = nil
}

// countFor returns how many recorded requests hit endpoint.
func (l *slackRequestLog) countFor(endpoint string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, req := range l.requests {
		if req.endpoint == endpoint {
			n++
		}
	}
	return n
}

// formsFor returns the posted forms for endpoint in request order, so a
// test can assert a retried request was the identical page — same channel,
// cursor, and limit — rather than a fresh walk restarting from page one.
func (l *slackRequestLog) formsFor(endpoint string) []url.Values {
	l.mu.Lock()
	defer l.mu.Unlock()
	forms := make([]url.Values, 0, len(l.requests))
	for _, req := range l.requests {
		if req.endpoint == endpoint {
			forms = append(forms, req.form)
		}
	}
	return forms
}

// timesFor returns the server-side arrival times for endpoint in request
// order.
func (l *slackRequestLog) timesFor(endpoint string) []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	times := make([]time.Time, 0, len(l.requests))
	for _, req := range l.requests {
		if req.endpoint == endpoint {
			times = append(times, req.at)
		}
	}
	return times
}

// gapsFor returns the durations between consecutive arrivals for endpoint
// — the observable signature of limiter pacing and 429 backoff, both of
// which delay the client's next request.
func (l *slackRequestLog) gapsFor(endpoint string) []time.Duration {
	times := l.timesFor(endpoint)
	gaps := make([]time.Duration, 0, max(len(times)-1, 0))
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i].Sub(times[i-1]))
	}
	return gaps
}

// writeSlackJSON writes v as a Slack API JSON response. An encoding
// failure surfaces as a 500 rather than silently truncating the response
// body the client would then fail to parse.
func writeSlackJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, "encode response: "+err.Error(), http.StatusInternalServerError)
	}
}

// writeSlack429 writes the HTTP 429 the client's request loop keys on,
// with Retry-After carried as whole seconds the way Slack sends it.
func writeSlack429(w http.ResponseWriter, retryAfterSecs int) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSecs))
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
}

// newTinyIntervalLimiter paces every collector-visible endpoint at 5ms so
// the backoff tests observe the served Retry-After floor and the retry
// count rather than the production Tier-3 spacing — whose magnitude the
// pacing test below measures separately.
func newTinyIntervalLimiter() *slackapi.RateLimiter {
	return slackapi.NewRateLimiter(map[string]time.Duration{
		"conversations.history": 5 * time.Millisecond,
		"conversations.replies": 5 * time.Millisecond,
		"users.info":            5 * time.Millisecond,
	})
}

// newScriptedSlackServer serves the three endpoints the SlackClient seam
// names, recording every request into log before delegating to the
// per-endpoint scripted handlers. users.info always serves the standard
// fixture author (FR-015's refresh fetches the profile for any author the
// walk encounters), and any other endpoint fails loudly as ok:false so a
// seam change cannot pass silently.
func newScriptedSlackServer(t *testing.T, log *slackRequestLog, history, replies func(w http.ResponseWriter, form url.Values)) *httptest.Server {
	t.Helper()
	handle := func(endpoint string, next func(w http.ResponseWriter, form url.Values)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
				return
			}
			log.record(endpoint, r.PostForm)
			next(w, r.PostForm)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/conversations.history", handle("conversations.history", history))
	mux.HandleFunc("/conversations.replies", handle("conversations.replies", replies))
	mux.HandleFunc("/users.info", handle("users.info", func(w http.ResponseWriter, _ url.Values) {
		writeSlackJSON(w, slackapi.UserInfoResponse{OK: true, User: *cannedUser()})
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "parse form: "+err.Error(), http.StatusBadRequest)
			return
		}
		log.record(r.URL.Path, r.PostForm)
		writeSlackJSON(w, struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}{Error: "unexpected_endpoint"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// newScriptedBrowserClient returns the real browser-mode client aimed at
// the scripted server — the production request loop (shared limiter, 429
// backoff, retries) exercised against test-scripted responses. The
// credentials are dummies: the server never validates them, and they never
// surface on any error path the collector observes.
func newScriptedBrowserClient(server *httptest.Server, opts ...slackapi.ClientOption) *slackapi.Client {
	opts = append([]slackapi.ClientOption{
		slackapi.WithBaseURL(server.URL),
		slackapi.WithHTTPClient(server.Client()),
	}, opts...)
	return slackapi.NewChromeClient(server.Client().Transport, opts...)
}

// TestCollect_RateLimit_Transient429OnHistoryPage_BacksOffRetriesSamePageAndCompletes
// pins US6 acceptance scenario 1 — SC-008's completion half — through the
// real client's request loop: a transient 429 with Retry-After: 2 on a
// history page makes the collector back off for the indicated duration,
// retry the identical page, and still complete the run. The
// FakeSlackClient cannot stage this (it returns errors but never backs
// off), so the scripted server drives the real browser-mode client wired
// with a tiny-interval limiter: the Retry-After floor, not Tier-3 pacing,
// is the timing under test.
func TestCollect_RateLimit_Transient429OnHistoryPage_BacksOffRetriesSamePageAndCompletes(t *testing.T) {
	log := &slackRequestLog{}
	server := newScriptedSlackServer(t, log,
		func(w http.ResponseWriter, form url.Values) {
			switch {
			case form.Get("cursor") == "":
				writeSlackJSON(w, historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "page one, served clean"),
				}, true, "cursor-page-two"))
			case log.countFor("conversations.history") == 2:
				// The page-two fetch's first attempt is the transient
				// 429; its retry (recorded count 3) takes the default
				// branch below.
				writeSlack429(w, 2)
			default:
				writeSlackJSON(w, historyPage([]slackapi.Message{
					pageMessage("1712150400.000200", "page two, served after the backoff"),
				}, false, ""))
			}
		},
		func(w http.ResponseWriter, _ url.Values) {
			// The fixture's history carries no thread parents; an ok:false
			// replies page fails the conversation loudly if that ever
			// changes.
			writeSlackJSON(w, slackapi.RepliesResponse{})
		},
	)
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	emitter := &FakeRecordEmitter{}

	summary := runCollectorWithStore(t, Options{
		Client:  newScriptedBrowserClient(server, slackapi.WithRateLimiter(newTinyIntervalLimiter())),
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}, &MemoryStateStore{})

	result := summary.Conversations[0]
	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil (the transient 429 recovered and the run completed)", result.Err)
	}
	if got, want := emittedTSs(emitter), []string{"1712150400.000100", "1712150400.000200"}; !slices.Equal(got, want) {
		t.Errorf("emitted ts = %v, want %v (both pages' messages, in walk order)", got, want)
	}
	if got, want := result.PagesStreamed, 2; got != want {
		t.Errorf("PagesStreamed = %d, want %d (the 429'd page was retried, not double-streamed)", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the completed walk promotes the newest message)", got, want)
	}

	// The retry mechanics: three history requests — page one, the 429'd
	// page-two attempt, and the retried page two — with the retry
	// re-requesting the identical page after at least the served
	// Retry-After. Only the floor is asserted; how far past it the
	// limiter's doubling lands is pkg/slackapi's unit territory.
	times := log.timesFor("conversations.history")
	if got, want := len(times), 3; got != want {
		t.Fatalf("conversations.history requests = %d, want %d (page one, the 429'd page-two attempt, and its retry)", got, want)
	}
	if gap := times[2].Sub(times[1]); gap < 2*time.Second-100*time.Millisecond {
		t.Errorf("backoff before the page-two retry = %v, want at least %v (the served Retry-After, minus scheduling tolerance)", gap, 2*time.Second-100*time.Millisecond)
	}
	forms := log.formsFor("conversations.history")
	if got, want := forms[1].Encode(), forms[2].Encode(); got != want {
		t.Errorf("retried page-two form = %q, want %q (the identical request, cursor and all)", got, want)
	}
	if got := log.countFor("conversations.replies"); got != 0 {
		t.Errorf("conversations.replies requests = %d, want 0 (the fixture carries no thread parents)", got)
	}
}

// TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing
// pins US6 acceptance scenario 2: a burst of conversations.replies fetches
// is paced through the client's shared limiter. The differential is the
// proof — the same fixture and the same stateless scripted server, one run
// on the production wiring's DefaultTierIntervals limiter and one on a
// NoOpRateLimiter: the paced run's consecutive replies gaps observe the
// Tier-3 baseline, the NoOp run's do not, and the slowest unpaced gap is
// still faster than the quickest paced one. Pacing, not fixture noise,
// separates the runs.
func TestCollect_RateLimit_RepliesBurst_PacesThroughSharedLimiter_NoOpVsRealPacing(t *testing.T) {
	const (
		parentOneTS   = "1712150400.000100"
		parentTwoTS   = "1712150400.000200"
		parentThreeTS = "1712150400.000300"
	)
	parents := []slackapi.Message{
		pageMessage(parentOneTS, "thread parent one"),
		pageMessage(parentTwoTS, "thread parent two"),
		pageMessage(parentThreeTS, "thread parent three"),
	}
	// reply_count is the parent-side thread signal the walk keys on
	// (FR-006); each parent drives one inline replies fetch.
	for i := range parents {
		parents[i].ReplyCount = 1
	}
	repliesByThread := map[string]slackapi.Message{
		parentOneTS:   pageMessage("1712150400.000110", "reply to parent one"),
		parentTwoTS:   pageMessage("1712150400.000210", "reply to parent two"),
		parentThreeTS: pageMessage("1712150400.000310", "reply to parent three"),
	}
	log := &slackRequestLog{}
	server := newScriptedSlackServer(t, log,
		func(w http.ResponseWriter, _ url.Values) {
			writeSlackJSON(w, historyPage(parents, false, ""))
		},
		func(w http.ResponseWriter, form url.Values) {
			// conversations.replies leads with the parent echo, which the
			// walk skips by ts, followed by the thread's one reply.
			threadTS := form.Get("ts")
			writeSlackJSON(w, repliesPage([]slackapi.Message{
				pageMessage(threadTS, "the parent echo conversations.replies leads with"),
				repliesByThread[threadTS],
			}, false, ""))
		},
	)

	runOnce := func(t *testing.T, opts ...slackapi.ClientOption) (*RunSummary, *FakeRecordEmitter) {
		t.Helper()
		log.reset()
		scope, err := NewCollectionScope([]config.ConversationConfig{
			convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		})
		if err != nil {
			t.Fatalf("NewCollectionScope() error = %v, want nil", err)
		}
		emitter := &FakeRecordEmitter{}
		summary := runCollectorWithStore(t, Options{
			Client:  newScriptedBrowserClient(server, opts...),
			Scope:   *scope,
			Emitter: emitter,
			TeamID:  "T012ABCD9",
		}, &MemoryStateStore{})
		return summary, emitter
	}

	// The paced run uses the limiter NewChromeClient builds by default —
	// the production wiring's DefaultTierIntervals.
	pacedSummary, pacedEmitter := runOnce(t)
	pacedGaps := log.gapsFor("conversations.replies")

	// The unpaced run swaps in the NoOp limiter through the same wiring
	// option, leaving everything else identical.
	noOpSummary, noOpEmitter := runOnce(t, slackapi.WithRateLimiter(slackapi.NoOpRateLimiter()))
	noOpGaps := log.gapsFor("conversations.replies")

	// Both runs behave identically apart from pacing: the same six
	// records (three parents, three replies, interleaved in walk order)
	// and the same three thread fetches.
	wantTSs := []string{
		"1712150400.000100", "1712150400.000110",
		"1712150400.000200", "1712150400.000210",
		"1712150400.000300", "1712150400.000310",
	}
	for _, run := range []struct {
		name    string
		summary *RunSummary
		emitter *FakeRecordEmitter
	}{
		{"paced", pacedSummary, pacedEmitter},
		{"no-op", noOpSummary, noOpEmitter},
	} {
		if run.summary.Conversations[0].Err != nil {
			t.Fatalf("%s run conversation err = %v, want nil", run.name, run.summary.Conversations[0].Err)
		}
		if got, want := emittedTSs(run.emitter), wantTSs; !slices.Equal(got, want) {
			t.Errorf("%s run emitted ts = %v, want %v (parents and replies interleaved in walk order)", run.name, got, want)
		}
		if got, want := run.summary.Conversations[0].ThreadsFetched, 3; got != want {
			t.Errorf("%s run ThreadsFetched = %d, want %d (one fetch per thread parent)", run.name, got, want)
		}
	}

	// The pacing proof, read against the shared limiter's own
	// configuration: every paced gap observes the Tier-3 baseline for
	// conversations.replies (less scheduling tolerance), and the
	// differential below — the slowest unpaced gap still faster than the
	// quickest paced one — is what separates the runs. The NoOp gaps get
	// no absolute wall-clock bound of their own: unpaced round-trips on a
	// shared CI runner are unbounded above (scheduler stalls, GC pauses
	// under -race), while load only widens paced gaps, so the lower-bound
	// and differential assertions stay load-safe where a fixed "<500ms"
	// budget would flake spuriously.
	tier3 := slackapi.DefaultTierIntervals()["conversations.replies"]
	if got, want := len(pacedGaps), 2; got != want {
		t.Fatalf("paced run conversations.replies gaps = %d, want %d (three fetches, two consecutive gaps)", got, want)
	}
	for i, gap := range pacedGaps {
		if gap < tier3-100*time.Millisecond {
			t.Errorf("paced run replies gap %d = %v, want at least %v (the Tier-3 baseline, minus scheduling tolerance)", i, gap, tier3-100*time.Millisecond)
		}
	}
	if got, want := len(noOpGaps), 2; got != want {
		t.Fatalf("no-op run conversations.replies gaps = %d, want %d (three fetches, two consecutive gaps)", got, want)
	}
	if slices.Max(noOpGaps) >= slices.Min(pacedGaps) {
		t.Errorf("no-op run max gap %v >= paced run min gap %v; the shared limiter's pacing must separate the runs", slices.Max(noOpGaps), slices.Min(pacedGaps))
	}

	// One history page and one users.info refresh per run (the log reset
	// keeps counts per-run on the shared server).
	if got, want := log.countFor("conversations.history"), 1; got != want {
		t.Errorf("conversations.history requests = %d, want %d (one page serves the whole fixture)", got, want)
	}
	if got, want := log.countFor("users.info"), 1; got != want {
		t.Errorf("users.info requests = %d, want %d (the standard fixture author's refresh)", got, want)
	}
}

// TestCollect_RateLimit_ExhaustedRetries_RealClientRetryBudget pins US6
// acceptance scenario 3 against the real client's retry loop: when every
// attempt on a page 429s, the client issues exactly its budget — one
// attempt plus the rateLimitRetries the collector's wrap mirrors — all on
// the identical page request, and the collector surfaces the endpoint and
// retry count while advancing nothing. Retry-After: 0 keeps the compounded
// backoffs in milliseconds; the count, not the wait, is under test here.
// The error sentence itself is pinned by the fake-client tests above
// (T039); this test pins the budget that sentence reports.
func TestCollect_RateLimit_ExhaustedRetries_RealClientRetryBudget(t *testing.T) {
	log := &slackRequestLog{}
	server := newScriptedSlackServer(t, log,
		func(w http.ResponseWriter, _ url.Values) {
			writeSlack429(w, 0)
		},
		func(w http.ResponseWriter, _ url.Values) {
			// Unreachable — the first history fetch never succeeds — but
			// kept loud for the same reason as every other endpoint.
			writeSlackJSON(w, slackapi.RepliesResponse{})
		},
	)
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	emitter := &FakeRecordEmitter{}
	store := &MemoryStateStore{}

	summary := runCollectorWithStore(t, Options{
		Client:  newScriptedBrowserClient(server, slackapi.WithRateLimiter(newTinyIntervalLimiter())),
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}, store)

	result := summary.Conversations[0]
	if result.Err == nil {
		t.Fatal("conversation err = nil, want the exhausted rate-limit failure")
	}
	wantErr := "conversations.history C012ABC34D: exhausted 3 rate-limit retries: rate limited, retry after 0s"
	if got := result.Err.Error(); got != wantErr {
		t.Errorf("conversation err = %q, want %q", got, wantErr)
	}
	var rateLimitErr *slackapi.RateLimitError
	if !errors.As(result.Err, &rateLimitErr) || rateLimitErr.RetryAfter != 0 {
		t.Errorf("conversation err = %v, want the *slackapi.RateLimitError recoverable through the wrap with RetryAfter %v", result.Err, time.Duration(0))
	}

	// The budget: one attempt plus rateLimitRetries retries, every one on
	// the identical first-page request — the count the wrap's sentence
	// reports and the page the walk never loses its place on.
	forms := log.formsFor("conversations.history")
	if got, want := len(forms), 1+rateLimitRetries; got != want {
		t.Fatalf("conversations.history requests = %d, want %d (one attempt plus the mirrored retry budget)", got, want)
	}
	for i, form := range forms {
		if got, want := form.Encode(), forms[0].Encode(); got != want {
			t.Errorf("attempt %d form = %q, want %q (every retry re-requests the identical page)", i+1, got, want)
		}
	}

	// The failure identification is complete only because nothing else
	// moved: no emissions, no promotion, no state write, and no user
	// refresh (no author was ever encountered).
	if got := len(emitter.Records); got != 0 {
		t.Errorf("emitted records = %d, want 0 (the first page never arrived)", got)
	}
	if got, want := result.PagesStreamed, 0; got != want {
		t.Errorf("PagesStreamed = %d, want %d (no page was ever served)", got, want)
	}
	if got, want := result.NewLastSeenTS, ""; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (a failed walk promotes nothing)", got, want)
	}
	if got, want := store.Writes, 0; got != want {
		t.Errorf("state writes = %d, want %d (no checkpoint advanced, so Save was skipped)", got, want)
	}
	if got := log.countFor("users.info"); got != 0 {
		t.Errorf("users.info requests = %d, want 0 (no author was ever encountered)", got)
	}
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false (the run advanced nothing)")
	}
}

// TestCollect_UserCheckpoint_EmittedSnapshotAdvancesAndGatesNextRun pins
// T033 — the user side of the checkpoint. The refresh's emission gate only
// stays honest across runs if an emitted snapshot advances state.Users, so
// this three-run cadence is SC-007 made durable: run one observes the
// author and emits the profile snapshot (an untracked user passes the gate
// against zero), run two faces an unchanged message window but a renamed
// profile — a user-only advancement — and emits the new snapshot with no
// MessageRecord at all, and run three faces the fully unchanged workspace
// and emits nothing.
//
// The advancement assertions are the staging contract (FR-013, FR-015):
// runs one and two each save exactly once — the user promotion joins the
// same save-if-advanced write the conversation checkpoints use, and a run
// whose only advancement was a profile (run two) still saves and still
// reports StateAdvanced — while run three's byte-equal re-run proves the
// advanced user checkpoint is what keeps the gate closed: without it, run
// three would re-emit the same snapshot every run forever.
func TestCollect_UserCheckpoint_EmittedSnapshotAdvancesAndGatesNextRun(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()

	// The author's profile at run one: Updated 1712150400. Run two
	// renames the display name and advances Updated; run three changes
	// nothing. The fake serves the map's current value, so replacing the
	// seeded user between runs is the workspace's profile change.
	client.Users[cannedUser().ID] = cannedUser()

	// Three pages, one per run: run one's single terminal message page,
	// then the empty terminal pages a window-honoring Slack serves runs
	// two and three for oldest = the checkpoint run one wrote.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "the author's only message"),
		}, false, ""),
		historyPage(nil, false, ""),
		historyPage(nil, false, ""),
	}

	// Run one: the message emits, the untracked author passes the gate,
	// the snapshot emits through the UserEmitter seam, and the promotion
	// creates the user's checkpoint entry.
	store := &MemoryStateStore{}
	firstUsers := &FakeUserEmitter{}
	firstRecords := &FakeRecordEmitter{}
	opts := Options{
		Client:      client,
		Scope:       *scope,
		Emitter:     firstRecords,
		UserEmitter: firstUsers,
		TeamID:      "T012ABCD9",
	}
	first := runCollectorWithStore(t, opts, store)

	if got, want := first.UsersChecked, 1; got != want {
		t.Fatalf("first run UsersChecked = %d, want %d (the encountered author)", got, want)
	}
	if got, want := first.UsersEmitted, 1; got != want {
		t.Fatalf("first run UsersEmitted = %d, want %d (an untracked user's first observation passes the gate)", got, want)
	}
	if got, want := len(firstUsers.Users), 1; got != want {
		t.Fatalf("first run emitted %d user snapshots, want %d", got, want)
	}
	if got, want := firstUsers.Users[0].Updated, int64(1712150400); got != want {
		t.Errorf("first run snapshot Updated = %d, want %d (the data-model contract is the slackapi.User itself)", got, want)
	}
	if got, want := len(firstRecords.Records), 1; got != want {
		t.Fatalf("first run emitted %d records, want %d (the one observed message)", got, want)
	}
	if !first.StateAdvanced {
		t.Fatal("first run StateAdvanced = false, want true (message and user checkpoints advanced)")
	}
	if got, want := store.Writes, 1; got != want {
		t.Fatalf("MemoryStateStore.Writes after the first run = %d, want %d (the promotion's single save)", got, want)
	}
	tracked, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the first run: %v", err)
	}
	if got, want := tracked.Users, (UserState{"U012ABC34D": 1712150400}); !maps.Equal(got, want) {
		t.Fatalf("state.Users after the first run = %v, want %v (the emitted snapshot's Updated, promoted after successful emission)", got, want)
	}

	// The profile change between runs: a rename with an advanced
	// Updated. Run two's message window is empty — the user advancement
	// is the run's only change.
	renamed := cannedUser()
	renamed.Profile.DisplayName = "renamed-author"
	renamed.Updated = 1712160000
	client.Users[renamed.ID] = renamed

	secondUsers := &FakeUserEmitter{}
	secondRecords := &FakeRecordEmitter{}
	opts.Emitter = secondRecords
	opts.UserEmitter = secondUsers
	second := runCollectorWithStore(t, opts, store)

	if got, want := second.UsersChecked, 1; got != want {
		t.Fatalf("second run UsersChecked = %d, want %d (the state-tracked set carries the author with no new authorship)", got, want)
	}
	if got, want := second.UsersEmitted, 1; got != want {
		t.Fatalf("second run UsersEmitted = %d, want %d (the renamed profile's Updated advanced past the stored value)", got, want)
	}
	if got, want := len(secondUsers.Users), 1; got != want {
		t.Fatalf("second run emitted %d user snapshots, want %d", got, want)
	}
	if got, want := secondUsers.Users[0].Profile.DisplayName, "renamed-author"; got != want {
		t.Errorf("second run snapshot DisplayName = %q, want %q (SC-007: the rename is the observed change)", got, want)
	}
	if got := len(secondRecords.Records); got != 0 {
		t.Errorf("second run emitted %d records, want %d (a user snapshot is not a MessageRecord; the record seam is not invoked)", got, 0)
	}
	if !second.StateAdvanced {
		t.Fatal("second run StateAdvanced = false, want true (a user-only advancement still advances state)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Fatalf("MemoryStateStore.Writes after the second run = %d, want %d (the user-only advancement saved)", got, want)
	}
	tracked, err = store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the second run: %v", err)
	}
	if got, want := tracked.Users, (UserState{"U012ABC34D": 1712160000}); !maps.Equal(got, want) {
		t.Fatalf("state.Users after the second run = %v, want %v (the checkpoint followed the emitted snapshot)", got, want)
	}

	// Run three: the fully unchanged workspace. The user checkpoint run
	// two advanced is what keeps the gate closed — no snapshot, no save,
	// and the state bytes are byte-equal across the run (FR-019).
	before, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() before the third run: %v", err)
	}
	beforeBytes, err := json.Marshal(before)
	if err != nil {
		t.Fatalf("marshaling state before the third run: %v", err)
	}
	thirdUsers := &FakeUserEmitter{}
	thirdRecords := &FakeRecordEmitter{}
	opts.Emitter = thirdRecords
	opts.UserEmitter = thirdUsers
	third := runCollectorWithStore(t, opts, store)

	if got, want := third.UsersChecked, 1; got != want {
		t.Fatalf("third run UsersChecked = %d, want %d (the state-tracked user still refreshes)", got, want)
	}
	if got, want := third.UsersEmitted, 0; got != want {
		t.Errorf("third run UsersEmitted = %d, want %d (unchanged Updated does not pass the gate)", got, want)
	}
	if got := len(thirdUsers.Users); got != 0 {
		t.Errorf("third run emitted %d user snapshots, want 0", got)
	}
	if got := len(thirdRecords.Records); got != 0 {
		t.Errorf("third run emitted %d records, want 0", got)
	}
	if third.StateAdvanced {
		t.Error("third run StateAdvanced = true, want false (no checkpoint moved)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the empty run must not call Save)", got, want)
	}
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the third run: %v", err)
	}
	afterBytes, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("marshaling state after the third run: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("state bytes changed across the third run: before %s, after %s", beforeBytes, afterBytes)
	}
}

// TestCollect_UserCheckpoint_FailedEmissionLeavesCheckpointForRetry pins
// the failure half of T033's emit-before-advance ordering (FR-015): a
// snapshot the UserEmitter rejects leaves the stored updated value
// untouched — recorded as a per-user *UserError that does not fail the run
// — so the next run re-attempts the same advancement. The fixture seeds
// the user's checkpoint at an older Updated and serves empty message
// windows both runs, isolating the user side of the checkpoint from the
// conversation side entirely: run one's only work is the rejected
// snapshot, run two's only work is its re-attempt.
func TestCollect_UserCheckpoint_FailedEmissionLeavesCheckpointForRetry(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()

	// The author's current profile sits past the seeded checkpoint, so
	// the gate passes both runs; only the emission outcome differs.
	client.Users[cannedUser().ID] = cannedUser()

	// Empty terminal pages both runs: the seeded conversation checkpoint
	// admits nothing new, so encountered stays empty and the refresh set
	// is exactly the state-tracked author.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage(nil, false, ""),
		historyPage(nil, false, ""),
	}

	// The seed: a conversation checkpoint at rest and a user tracked at
	// an older Updated than the profile the fake serves.
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-03T17:30:35Z",
			},
		},
		Users: UserState{"U012ABC34D": 1712000000},
	}
	store := &MemoryStateStore{}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}
	writesAfterSeed := store.Writes

	// Run one: the emitter rejects the snapshot. The fetch passes, the
	// gate passes (1712150400 > 1712000000), and EmitUser fails — so
	// nothing stages, nothing promotes, and no save fires.
	rejected := errors.New("user emitter rejected the snapshot")
	opts := Options{
		Client:      client,
		Scope:       *scope,
		Emitter:     &FakeRecordEmitter{},
		UserEmitter: &FakeUserEmitter{Errs: []error{rejected}},
		TeamID:      "T012ABCD9",
	}
	first := runCollectorWithStore(t, opts, store)

	if got, want := first.UsersChecked, 1; got != want {
		t.Fatalf("first run UsersChecked = %d, want %d (the state-tracked author)", got, want)
	}
	if got, want := first.UsersEmitted, 0; got != want {
		t.Fatalf("first run UsersEmitted = %d, want %d (the emission was rejected)", got, want)
	}
	// The rejection is a per-user failure, not a run failure: summary.Err
	// carries the *UserError naming the operation and user, while Run
	// itself returns no error (runCollectorWithStore fails the test if it
	// does) and the conversation side is untouched.
	var userErr *UserError
	if !errors.As(first.Err, &userErr) {
		t.Fatalf("first run summary.Err = %v, want a *UserError wrapping the rejected emission", first.Err)
	}
	if got, want := userErr.UserID, "U012ABC34D"; got != want {
		t.Errorf("UserError.UserID = %q, want %q", got, want)
	}
	if got, want := userErr.Op, OpEmitUser; got != want {
		t.Errorf("UserError.Op = %q, want %q (the emission, not the fetch, failed)", got, want)
	}
	if got, want := userErr.Err.Error(), rejected.Error(); got != want {
		t.Errorf("UserError.Err = %q, want %q (the injected rejection, wrapped)", got, want)
	}
	if first.StateAdvanced {
		t.Error("first run StateAdvanced = true, want false (nothing advanced: no messages, no accepted snapshot)")
	}
	if got, want := store.Writes, writesAfterSeed; got != want {
		t.Errorf("MemoryStateStore.Writes after the first run = %d, want %d (a rejected emission saves nothing)", got, want)
	}
	tracked, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the first run: %v", err)
	}
	if got, want := tracked.Users, (UserState{"U012ABC34D": 1712000000}); !maps.Equal(got, want) {
		t.Fatalf("state.Users after the first run = %v, want %v (emit-before-advance: the stored value is untouched by the rejected snapshot)", got, want)
	}

	// Run two: a working emitter re-attempts the same advancement — the
	// gate still passes because the checkpoint never moved — and this
	// time the snapshot is accepted, staged, promoted, and saved.
	secondUsers := &FakeUserEmitter{}
	opts.Emitter = &FakeRecordEmitter{}
	opts.UserEmitter = secondUsers
	second := runCollectorWithStore(t, opts, store)

	if got, want := second.UsersChecked, 1; got != want {
		t.Fatalf("second run UsersChecked = %d, want %d (the re-attempt fetches the same profile)", got, want)
	}
	if got, want := second.UsersEmitted, 1; got != want {
		t.Fatalf("second run UsersEmitted = %d, want %d (the re-attempt passes the unchanged gate)", got, want)
	}
	if got, want := len(secondUsers.Users), 1; got != want {
		t.Fatalf("second run emitted %d user snapshots, want %d", got, want)
	}
	if !second.StateAdvanced {
		t.Error("second run StateAdvanced = false, want true (the accepted snapshot advanced the user checkpoint)")
	}
	if got, want := store.Writes, writesAfterSeed+1; got != want {
		t.Errorf("MemoryStateStore.Writes after the second run = %d, want %d (the re-attempted advancement saved)", got, want)
	}
	tracked, err = store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the second run: %v", err)
	}
	if got, want := tracked.Users, (UserState{"U012ABC34D": 1712150400}); !maps.Equal(got, want) {
		t.Fatalf("state.Users after the second run = %v, want %v (the accepted snapshot's Updated, promoted after successful emission)", got, want)
	}
}

// TestCollect_UserRefresh_FetchesEncounteredAndStateTrackedUsers pins the
// first T034 property of the refresh set (FR-015): the users the run fetches
// are exactly the union of this run's encountered authors and the
// checkpoint's tracked users — never the whole workspace, never a subset.
// The fixture makes the two halves disjoint and stages the author shapes
// that must NOT join the set: a bot_id-authored message (the encountered
// set admits only U-pattern user IDs) and the loud fake's unseeded profile
// (any over-collection fetches an unseeded ID and fails the run), so the
// exact UserCalls sequence is the whole proof. The gate then splits the
// fetched four: the unchanged tracked user is checked but emits nothing,
// while the two encountered authors (untracked, first observation) and the
// advanced tracked user each emit one snapshot.
func TestCollect_UserRefresh_FetchesEncounteredAndStateTrackedUsers(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()

	// Four profiles: the standard fixture author and a second author the
	// window introduces (both untracked — a first observation passes the
	// gate against zero), plus two users only the checkpoint tracks — one
	// unchanged, one advanced past the stored value.
	client.Users[cannedUser().ID] = cannedUser()
	client.Users["U098ZYX76W"] = seededUser("U098ZYX76W", "window-author", 1712160600)
	client.Users["U034JKL56F"] = seededUser("U034JKL56F", "unchanged-author", 1712150400)
	client.Users["U078MNO90G"] = seededUser("U078MNO90G", "renamed-author", 1712170000)

	// The window: a message from each encountered author plus a
	// bot_id-authored message — a record with a bot author identity, but
	// never a member of the encountered set (the B prefix fails the
	// U-pattern admission rule).
	bot := pageMessage("1712150400.000300", "a bot-authored message whose author is a bot_id, not a user")
	bot.User = ""
	bot.BotID = "B012BOT00X"
	windowAuthor := pageMessage("1712150400.000200", "a message from an author the window introduces")
	windowAuthor.User = "U098ZYX76W"

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "the standard fixture author's message"),
			windowAuthor,
			bot,
		}, false, ""),
	}

	// The seed: a conversation checkpoint older than the window (so all
	// three messages emit) and the two tracked-only users. The tracked
	// users authored nothing this run — the state-tracked half of the
	// union exists only in state.Users.
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000050",
				LastSeenAt: "2026-12-03T17:30:35Z",
			},
		},
		Users: UserState{
			"U034JKL56F": 1712150400, // the value the fake still serves: unchanged
			"U078MNO90G": 1712000000, // the fake now serves 1712170000: advanced
		},
	}
	store := &MemoryStateStore{}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	users := &FakeUserEmitter{}
	records := &FakeRecordEmitter{}
	opts := Options{
		Client:      client,
		Scope:       *scope,
		Emitter:     records,
		UserEmitter: users,
		TeamID:      "T012ABCD9",
	}
	summary := runCollectorWithStore(t, opts, store)

	// The union, fetched in the refresh's sorted order: the two
	// encountered authors and the two tracked users, one fetch each, and
	// no fifth ID — the bot author never joined the set, and the fake
	// fails loudly on any unseeded ID, so the exact slice proves the set
	// is neither larger nor smaller than the union.
	wantFetched := []string{"U012ABC34D", "U034JKL56F", "U078MNO90G", "U098ZYX76W"}
	if got := fetchedUserIDs(client); !slices.Equal(got, wantFetched) {
		t.Fatalf("fetched user IDs = %v, want %v (the encountered ∪ state-tracked union, sorted)", got, wantFetched)
	}
	if got, want := summary.UsersChecked, 4; got != want {
		t.Fatalf("UsersChecked = %d, want %d (one fetch per union member)", got, want)
	}

	// The gate splits the four: the unchanged tracked user emits nothing;
	// the other three pass — two first observations, one advancement.
	if got, want := summary.UsersEmitted, 3; got != want {
		t.Fatalf("UsersEmitted = %d, want %d (the unchanged tracked user fails the gate)", got, want)
	}
	wantEmitted := []string{"U012ABC34D", "U078MNO90G", "U098ZYX76W"}
	if got := emittedUserIDs(users); !slices.Equal(got, wantEmitted) {
		t.Errorf("emitted user IDs = %v, want %v (refresh order minus the unchanged user)", got, wantEmitted)
	}
	if summary.Err != nil {
		t.Fatalf("summary.Err = %v, want nil (every union member fetched cleanly)", summary.Err)
	}

	// The bot-authored message still collected: the record seam saw all
	// three messages regardless of who authored them.
	wantTSs := []string{"1712150400.000100", "1712150400.000200", "1712150400.000300"}
	if got := emittedTSs(records); !slices.Equal(got, wantTSs) {
		t.Errorf("emitted record ts = %v, want %v (all three window messages in page order, the bot-authored message included)", got, wantTSs)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (messages and three user snapshots advanced)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed plus the run's single save)", got, want)
	}

	// The state after: the three emitted users' fetched Updated values,
	// the unchanged user's stored value kept — and no bot entry.
	tracked, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	wantUsers := UserState{
		"U012ABC34D": 1712150400,
		"U034JKL56F": 1712150400,
		"U078MNO90G": 1712170000,
		"U098ZYX76W": 1712160600,
	}
	if got := tracked.Users; !maps.Equal(got, wantUsers) {
		t.Errorf("state.Users after the run = %v, want %v (emitted users promoted; the unchanged user and the bot author not)", got, wantUsers)
	}
}

// TestCollect_UserRefresh_EmissionGate_RequiresUpdatedToAdvance pins the
// second T034 property (FR-015): the snapshot gate compares the fetched
// Updated against the stored value and passes only a strict advance. The
// table walks the comparison's whole decision surface — first observation
// (absent from state, compared against zero), strictly newer, exactly
// equal, and older — because a gate off by one boundary (< versus <=) or
// off by direction would either re-emit every unchanged profile every run
// or drop real changes. Slack's updated timestamps are monotonically
// increasing per the spec assumption, so the OlderThanStored case is
// defensive, but its assertion pins the gate's direction: a regressing
// wire value can never pass.
//
// Every case serves the author's one message and tracks the author in
// state only where the case names a stored value, so UsersChecked == 1
// also pins that the encountered author and the tracked user dedup into
// a single fetch.
func TestCollect_UserRefresh_EmissionGate_RequiresUpdatedToAdvance(t *testing.T) {
	// cannedUser().Updated (1712150400) is the fetched value every case
	// faces; the stored value is what varies.
	tests := []struct {
		name           string
		tracked        bool
		stored         int64
		wantEmitted    int
		wantUsersAfter UserState
	}{
		{
			name:           "UntrackedFirstObservationEmits",
			tracked:        false,
			wantEmitted:    1,
			wantUsersAfter: UserState{"U012ABC34D": 1712150400},
		},
		{
			name:           "NewerThanStoredEmits",
			tracked:        true,
			stored:         1712000000,
			wantEmitted:    1,
			wantUsersAfter: UserState{"U012ABC34D": 1712150400},
		},
		{
			name:           "EqualToStoredEmitsNothing",
			tracked:        true,
			stored:         1712150400,
			wantEmitted:    0,
			wantUsersAfter: UserState{"U012ABC34D": 1712150400},
		},
		{
			name:           "OlderThanStoredEmitsNothing",
			tracked:        true,
			stored:         1712200000,
			wantEmitted:    0,
			wantUsersAfter: UserState{"U012ABC34D": 1712200000},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scope, err := NewCollectionScope([]config.ConversationConfig{
				convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
			})
			if err != nil {
				t.Fatalf("NewCollectionScope() error = %v", err)
			}
			client := NewFakeSlackClient()
			client.Users[cannedUser().ID] = cannedUser()
			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					pageMessage("1712150400.000100", "the author's message of the run"),
				}, false, ""),
			}

			store := &MemoryStateStore{}
			if tt.tracked {
				seed := &CollectorState{Users: UserState{"U012ABC34D": tt.stored}}
				if err := store.Save(seed); err != nil {
					t.Fatalf("seeding MemoryStateStore: %v", err)
				}
			}

			users := &FakeUserEmitter{}
			records := &FakeRecordEmitter{}
			opts := Options{
				Client:      client,
				Scope:       *scope,
				Emitter:     records,
				UserEmitter: users,
				TeamID:      "T012ABCD9",
			}
			summary := runCollectorWithStore(t, opts, store)

			if got, want := summary.UsersChecked, 1; got != want {
				t.Fatalf("UsersChecked = %d, want %d (the encountered author and the tracked user dedup into one fetch)", got, want)
			}
			if got, want := summary.UsersEmitted, tt.wantEmitted; got != want {
				t.Fatalf("UsersEmitted = %d, want %d", got, want)
			}
			if got, want := len(users.Users), tt.wantEmitted; got != want {
				t.Errorf("emitted user snapshots = %d, want %d (the gate is the only emission authority)", got, want)
			}
			if got, want := len(records.Records), 1; got != want {
				t.Errorf("emitted records = %d, want %d (the user gate never gates messages)", got, want)
			}
			tracked, err := store.Load()
			if err != nil {
				t.Fatalf("store.Load() after the run: %v", err)
			}
			if got := tracked.Users; !maps.Equal(got, tt.wantUsersAfter) {
				t.Errorf("state.Users after the run = %v, want %v (the stored value moves only through an emitted snapshot)", got, tt.wantUsersAfter)
			}
		})
	}
}

// TestCollect_UserRefresh_UnchangedUsersAreCheckedButEmitNothing pins the
// third T034 property (FR-015, and the user side of the SC-002 idempotent
// re-run): unchanged profiles are still fetched — the refresh set is not
// gated on authorship or change — but emit nothing, advance nothing, and
// save nothing. Three tracked users at rest with a conversation window at
// rest is the fully unchanged workspace; if an unchanged snapshot leaked
// through the gate, the run would emit, stage, and save, breaking the
// FR-019 byte-equal invariant the conversation side already pins.
func TestCollect_UserRefresh_UnchangedUsersAreCheckedButEmitNothing(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()

	// Three tracked users, each served the exact Updated the checkpoint
	// stores — the unchanged workspace.
	client.Users[cannedUser().ID] = cannedUser()
	client.Users["U034JKL56F"] = seededUser("U034JKL56F", "tracked-author", 1712150400)
	client.Users["U098ZYX76W"] = seededUser("U098ZYX76W", "another-tracked-author", 1712150400)

	// The window is at rest: an empty terminal page honors the seeded
	// checkpoint, so encountered stays empty and the refresh set is
	// exactly the three tracked users.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage(nil, false, ""),
	}

	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-03T17:30:35Z",
			},
		},
		Users: UserState{
			"U012ABC34D": 1712150400,
			"U034JKL56F": 1712150400,
			"U098ZYX76W": 1712150400,
		},
	}
	store := &MemoryStateStore{}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}
	writesAfterSeed := store.Writes

	before, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() before the run: %v", err)
	}
	beforeBytes, err := json.Marshal(before)
	if err != nil {
		t.Fatalf("marshaling state before the run: %v", err)
	}

	users := &FakeUserEmitter{}
	records := &FakeRecordEmitter{}
	opts := Options{
		Client:      client,
		Scope:       *scope,
		Emitter:     records,
		UserEmitter: users,
		TeamID:      "T012ABCD9",
	}
	summary := runCollectorWithStore(t, opts, store)

	// Checked: the refresh still fetched every tracked user — being
	// unchanged skips nothing.
	wantFetched := []string{"U012ABC34D", "U034JKL56F", "U098ZYX76W"}
	if got := fetchedUserIDs(client); !slices.Equal(got, wantFetched) {
		t.Fatalf("fetched user IDs = %v, want %v (the state-tracked set, sorted)", got, wantFetched)
	}
	if got, want := summary.UsersChecked, 3; got != want {
		t.Fatalf("UsersChecked = %d, want %d (every tracked user fetched)", got, want)
	}

	// But nothing emitted: no snapshot, no record, no error, no
	// advancement, no save — and the state bytes are byte-equal across
	// the run (FR-019).
	if got, want := summary.UsersEmitted, 0; got != want {
		t.Errorf("UsersEmitted = %d, want %d (unchanged Updated fails the gate)", got, want)
	}
	if got := len(users.Users); got != 0 {
		t.Errorf("emitted user snapshots = %d, want 0", got)
	}
	if got := len(records.Records); got != 0 {
		t.Errorf("emitted records = %d, want 0 (the window is at rest)", got)
	}
	if summary.Err != nil {
		t.Fatalf("summary.Err = %v, want nil (an unchanged profile is not a failure)", summary.Err)
	}
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false (no checkpoint moved)")
	}
	if got, want := store.Writes, writesAfterSeed; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the unchanged run must not call Save)", got, want)
	}
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	afterBytes, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("marshaling state after the run: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("state bytes changed across the unchanged run: before %s, after %s", beforeBytes, afterBytes)
	}
}

// TestCollect_UserRefresh_FetchFailure_SkipsUserWithoutAbortingCollection
// pins the fourth T034 property (FR-015 failure isolation): a users.info
// failure — user_not_found, the spec's named edge, is the injected error —
// is per-user. The failed user is recorded as a *UserError (Op users.info)
// in summary.Err and its checkpoint is left untouched for the next run's
// retry, while the refresh continues past the failure to the users sorted
// after it and message collection proceeds untouched: every message,
// including the failed user's own, still emits. An aborting refresh would
// fail runCollectorWithStore's Run-error gate; the assertions here cover
// everything short of that.
func TestCollect_UserRefresh_FetchFailure_SkipsUserWithoutAbortingCollection(t *testing.T) {
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v", err)
	}
	client := NewFakeSlackClient()

	// Three authors in sorted refresh order — U012ABC34D fetches clean,
	// U056QRS78E fails users.info mid-set, U098ZYX76W fetches clean — so
	// the emitted set proves the refresh walked past the failure.
	client.Users[cannedUser().ID] = cannedUser()
	client.Users["U098ZYX76W"] = seededUser("U098ZYX76W", "author-after-the-failure", 1712160600)
	notFound := &slackapi.NotFoundError{ResourceType: "user", ResourceID: "U056QRS78E"}
	client.UserErrors["U056QRS78E"] = []error{notFound}

	// Each author's message, the failing user's included: message
	// collection must not abort for a profile the walk cannot fetch.
	failingAuthor := pageMessage("1712150400.000200", "the failing user's own message still collects")
	failingAuthor.User = "U056QRS78E"
	afterAuthor := pageMessage("1712150400.000300", "a message from the author sorted after the failure")
	afterAuthor.User = "U098ZYX76W"

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "the standard fixture author's message"),
			failingAuthor,
			afterAuthor,
		}, false, ""),
	}

	// The seed: only the failing user is tracked, at an older Updated —
	// so the untouched-checkpoint assertion below proves the retry
	// posture (the next run re-attempts the same user).
	seed := &CollectorState{Users: UserState{"U056QRS78E": 1712000000}}
	store := &MemoryStateStore{}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	users := &FakeUserEmitter{}
	records := &FakeRecordEmitter{}
	opts := Options{
		Client:      client,
		Scope:       *scope,
		Emitter:     records,
		UserEmitter: users,
		TeamID:      "T012ABCD9",
	}
	summary := runCollectorWithStore(t, opts, store)

	// Message collection was not aborted: all three records emitted, in
	// page order, and the conversation completed cleanly.
	if result := summary.Conversations[0]; result.Err != nil {
		t.Fatalf("conversation err = %v, want nil (the fetch failure is not a conversation failure)", result.Err)
	}
	wantTSs := []string{"1712150400.000100", "1712150400.000200", "1712150400.000300"}
	if got := emittedTSs(records); !slices.Equal(got, wantTSs) {
		t.Fatalf("emitted record ts = %v, want %v (all three window messages in page order, the failed user's message included)", got, wantTSs)
	}

	// The refresh issued every fetch — the failed one counted, because
	// UsersChecked counts issued fetches — and continued past the
	// failure.
	if got, want := summary.UsersChecked, 3; got != want {
		t.Fatalf("UsersChecked = %d, want %d (the failed fetch was issued and counted)", got, want)
	}
	wantFetched := []string{"U012ABC34D", "U056QRS78E", "U098ZYX76W"}
	if got := fetchedUserIDs(client); !slices.Equal(got, wantFetched) {
		t.Errorf("fetched user IDs = %v, want %v (the refresh continued past the failing user)", got, wantFetched)
	}

	// The two clean fetches passed the gate and emitted; the failed user
	// did not.
	if got, want := summary.UsersEmitted, 2; got != want {
		t.Fatalf("UsersEmitted = %d, want %d (the clean authors only)", got, want)
	}
	wantEmitted := []string{"U012ABC34D", "U098ZYX76W"}
	if got := emittedUserIDs(users); !slices.Equal(got, wantEmitted) {
		t.Errorf("emitted user IDs = %v, want %v (the failing user's snapshot never reached the emitter)", got, wantEmitted)
	}

	// The failure is recorded as a per-user *UserError naming users.info,
	// wrapping the injected user_not_found.
	var userErr *UserError
	if !errors.As(summary.Err, &userErr) {
		t.Fatalf("summary.Err = %v, want a *UserError wrapping the failed users.info fetch", summary.Err)
	}
	if got, want := userErr.UserID, "U056QRS78E"; got != want {
		t.Errorf("UserError.UserID = %q, want %q", got, want)
	}
	if got, want := userErr.Op, OpUserInfo; got != want {
		t.Errorf("UserError.Op = %q, want %q (the fetch, not the emission, failed)", got, want)
	}
	var nfErr *slackapi.NotFoundError
	if !errors.As(userErr.Err, &nfErr) {
		t.Errorf("UserError.Err = %v, want the injected *slackapi.NotFoundError (user_not_found), wrapped", userErr.Err)
	} else if got, want := nfErr.ResourceID, "U056QRS78E"; got != want {
		t.Errorf("NotFoundError.ResourceID = %q, want %q", got, want)
	}

	// The clean advancements still saved, and the failed user's
	// checkpoint is frozen at the seeded value for the next run's retry
	// while the clean authors' promotions persisted beside it.
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (messages and two clean user promotions advanced)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed plus the run's save: the isolated failure did not block the clean promotions)", got, want)
	}
	tracked, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	wantUsers := UserState{
		"U012ABC34D": 1712150400,
		"U056QRS78E": 1712000000,
		"U098ZYX76W": 1712160600,
	}
	if got := tracked.Users; !maps.Equal(got, wantUsers) {
		t.Errorf("state.Users after the run = %v, want %v (the failed user's checkpoint frozen for retry)", got, wantUsers)
	}
}

func TestCollect_InlineThread_ReplyCountParent_TriggersRepliesAndStampsThreadTS(t *testing.T) {
	// US-3 acceptance scenario 1 (FR-006, T030): a parent message with
	// reply_count 3 encountered during history pagination triggers exactly one
	// conversations.replies fetch for that parent's ts, and every reply emits
	// as a MessageRecord with thread_ts set to the parent ts. reply_count is
	// the parent's only thread signal — no reply_users, no self-referential
	// thread_ts — so the fetch is attributable to that signal alone, and the
	// seeded page leads with the parent echo conversations.replies serves
	// (specs/001 contracts/slack-api): the walk skips the echo rather than
	// duplicating the parent's record or marking it its own reply. A plain
	// message after the parent pins that history processing within the page
	// resumes once the inline fetch completes.
	const parentTS = "1712150400.000200"
	replyTSs := []string{"1712150400.000250", "1712150400.000300", "1712150400.000350"}

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	parent := pageMessage(parentTS, "the parent message three replies attach to")
	parent.ReplyCount = 3

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "a plain message before the thread parent"),
			parent,
			pageMessage("1712150400.000400", "a plain message after the thread parent"),
		}, false, ""),
	}

	threadMsgs := []slackapi.Message{parent} // the parent echo leads the thread
	for i, ts := range replyTSs {
		reply := pageMessage(ts, fmt.Sprintf("thread reply %d", i+1))
		reply.ThreadTS = parentTS
		threadMsgs = append(threadMsgs, reply)
	}
	client.Replies["C012ABC34D"] = map[string][]*slackapi.RepliesResponse{
		parentTS: {repliesPage(threadMsgs, false, "")},
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}

	// FR-006's trigger: exactly one conversations.replies call, for the
	// parent's ts, at the spec's thread page budget, with a fresh cursor.
	if got, want := len(client.RepliesCalls), 1; got != want {
		t.Fatalf("replies calls = %d, want %d (a parent with reply_count 3 must fetch its thread inline)", got, want)
	}
	call := client.RepliesCalls[0]
	if got, want := call.ChannelID, "C012ABC34D"; got != want {
		t.Errorf("replies call channel = %q, want %q", got, want)
	}
	if got, want := call.ThreadTS, parentTS; got != want {
		t.Errorf("replies call thread ts = %q, want %q (the parent's ts)", got, want)
	}
	if got, want := call.Limit, threadPageLimit; got != want {
		t.Errorf("replies call limit = %d, want %d (the spec's thread page budget)", got, want)
	}
	if got, want := call.Cursor, ""; got != want {
		t.Errorf("replies call cursor = %q, want %q (a fresh thread walk)", got, want)
	}

	// Emission order: the parent's own record from history, then each reply
	// once — the echo never emits — then the page's later message.
	wantTSs := []string{"1712150400.000100", parentTS}
	wantTSs = append(wantTSs, replyTSs...)
	wantTSs = append(wantTSs, "1712150400.000400")
	if got := emittedTSs(emitter); !slices.Equal(got, wantTSs) {
		t.Fatalf("emitted ts = %v, want %v (the parent from history, its three replies, then the rest of the page)", got, wantTSs)
	}

	// FR-006's record contract: each reply carries thread_ts set to the parent
	// ts, while the parent's own record and the plain messages stay
	// top-level — thread_ts nil.
	for i, r := range emitter.Records {
		if !slices.Contains(replyTSs, r.TS) {
			if r.ThreadTS != nil {
				t.Errorf("record %d (ts %s) thread_ts = %q, want nil (only thread replies carry a parent)", i, r.TS, *r.ThreadTS)
			}
			continue
		}
		if r.ThreadTS == nil || *r.ThreadTS != parentTS {
			t.Errorf("reply record %d (ts %s) thread_ts = %v, want the parent ts %q (FR-006)", i, r.TS, r.ThreadTS, parentTS)
		}
	}

	// The summary counts the walk: one thread fetch (not per page), every
	// emission, the checkpoint candidate spanning the replies, and the staged
	// thread advancement the promotion seam persists.
	if got, want := result.ThreadsFetched, 1; got != want {
		t.Errorf("ThreadsFetched = %d, want %d (one fetch per thread walk)", got, want)
	}
	if got, want := result.PagesStreamed, 1; got != want {
		t.Errorf("PagesStreamed = %d, want %d (the thread's page is not a history page)", got, want)
	}
	if got, want := result.MessagesEmitted, len(wantTSs); got != want {
		t.Errorf("MessagesEmitted = %d, want %d (the parent, its three replies, and two plain messages)", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000400"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (the greatest ts emitted)", got, want)
	}
	if got, want := result.NewThreadLatest[parentTS], replyTSs[len(replyTSs)-1]; got != want {
		t.Errorf("NewThreadLatest[%s] = %q, want %q (the thread's greatest reply ts)", parentTS, got, want)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the walk advanced the checkpoint)")
	}
}

func TestCollect_InlineThread_PaginatedReplies_FollowsNextCursorToExhaustion(t *testing.T) {
	// US-3 acceptance scenario 4 (FR-008, T030): a thread whose replies
	// arrive across three cursor-linked conversations.replies pages is walked
	// to has_more exhaustion — each page's next_cursor carried to the
	// following request — and every reply emits exactly once. History spans
	// two pages with the parent on page one, so the emission order also pins
	// FR-008's sequencing: history page two's message emits only after the
	// thread's final page, proving the walk returned to history pagination
	// after exhaustion rather than interleaving the two. The parent echo leads
	// thread page one — the shape conversations.replies serves — and is
	// skipped, not emitted.
	const (
		parentTS  = "1712150400.000200"
		wantPages = 3
		perPage   = 2
	)
	replyTSs := []string{
		"1712150400.000250", "1712150400.000300",
		"1712150400.000350", "1712150400.000400",
		"1712150400.000450", "1712150400.000500",
	}

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	parent := pageMessage(parentTS, "the parent of a six-reply thread paginated across three pages")
	parent.ReplyCount = len(replyTSs)

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "history page one, before the thread parent"),
			parent,
		}, true, "cursor-history-page-two"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000900", "history page two, reached only after the thread exhausted"),
		}, false, ""),
	}

	threadPages := make([]*slackapi.RepliesResponse, 0, wantPages)
	for p := 0; p < wantPages; p++ {
		msgs := make([]slackapi.Message, 0, perPage+1)
		if p == 0 {
			msgs = append(msgs, parent) // the echo conversations.replies leads with
		}
		for m := 0; m < perPage; m++ {
			reply := pageMessage(replyTSs[p*perPage+m], fmt.Sprintf("thread page %d reply %d", p+1, m+1))
			reply.ThreadTS = parentTS
			msgs = append(msgs, reply)
		}
		hasMore := p < wantPages-1
		next := ""
		if hasMore {
			next = fmt.Sprintf("cursor-thread-page-%d", p+1)
		}
		threadPages = append(threadPages, repliesPage(msgs, hasMore, next))
	}
	client.Replies["C012ABC34D"] = map[string][]*slackapi.RepliesResponse{
		parentTS: threadPages,
	}

	summary := runCollectorWithStore(t, opts, &MemoryStateStore{})
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}

	// FR-008's cursor chain: exactly one conversations.replies request per
	// page — three for this thread — each carrying the previous page's
	// next_cursor, the parent's ts, and the spec's thread page budget.
	if got, want := len(client.RepliesCalls), wantPages; got != want {
		t.Fatalf("replies calls = %d, want %d (one request per thread page, to has_more exhaustion)", got, want)
	}
	wantCursors := []string{"", "cursor-thread-page-1", "cursor-thread-page-2"}
	for i, call := range client.RepliesCalls {
		if got, want := call.ChannelID, "C012ABC34D"; got != want {
			t.Errorf("replies call %d channel = %q, want %q", i, got, want)
		}
		if got, want := call.ThreadTS, parentTS; got != want {
			t.Errorf("replies call %d thread ts = %q, want %q (every page of one thread fetch)", i, got, want)
		}
		if got, want := call.Limit, threadPageLimit; got != want {
			t.Errorf("replies call %d limit = %d, want %d (the spec's thread page budget)", i, got, want)
		}
		if got, want := call.Cursor, wantCursors[i]; got != want {
			t.Errorf("replies call %d cursor = %q, want %q (the previous page's next_cursor)", i, got, want)
		}
	}

	// Every reply exactly once, in the order the pages served them, with the
	// parent's own record from history first and the echo never emitted;
	// history page two's message closes the run — the exhaustion-then-resume
	// sequencing FR-008 states.
	wantTSs := []string{"1712150400.000100", parentTS}
	wantTSs = append(wantTSs, replyTSs...)
	wantTSs = append(wantTSs, "1712150400.000900")
	if got := emittedTSs(emitter); !slices.Equal(got, wantTSs) {
		t.Fatalf("emitted ts = %v, want %v (every reply exactly once in page order, then history page two)", got, wantTSs)
	}
	for i, r := range emitter.Records {
		if !slices.Contains(replyTSs, r.TS) {
			if r.ThreadTS != nil {
				t.Errorf("record %d (ts %s) thread_ts = %q, want nil (only thread replies carry a parent)", i, r.TS, *r.ThreadTS)
			}
			continue
		}
		if r.ThreadTS == nil || *r.ThreadTS != parentTS {
			t.Errorf("reply record %d (ts %s) thread_ts = %v, want the parent ts %q (FR-006)", i, r.TS, r.ThreadTS, parentTS)
		}
	}

	// The walk's counts: one thread fetch — a thread paginated across three
	// pages is one fetch, not three — two history pages, and every emission.
	if got, want := result.ThreadsFetched, 1; got != want {
		t.Errorf("ThreadsFetched = %d, want %d (one fetch per thread walk, not per page)", got, want)
	}
	if got, want := result.PagesStreamed, 2; got != want {
		t.Errorf("PagesStreamed = %d, want %d (the thread's pages are not history pages)", got, want)
	}
	if got, want := len(client.HistoryCalls), 2; got != want {
		t.Errorf("history calls = %d, want %d (the thread walk must not consume history pages)", got, want)
	}
	if got, want := result.MessagesEmitted, len(wantTSs); got != want {
		t.Errorf("MessagesEmitted = %d, want %d (three history messages and the thread's six replies)", got, want)
	}
	if got, want := result.NewLastSeenTS, "1712150400.000900"; got != want {
		t.Errorf("NewLastSeenTS = %q, want %q (history page two's message is the greatest ts)", got, want)
	}
	if got, want := result.NewThreadLatest[parentTS], replyTSs[len(replyTSs)-1]; got != want {
		t.Errorf("NewThreadLatest[%s] = %q, want %q (the thread's greatest reply ts)", parentTS, got, want)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the walk advanced the checkpoint)")
	}
}

// TestCollect_LateReplyReCheck_NewerLatestReplyRefetchesAndEmitsOnlyNewReplies
// pins US-3 acceptance scenario 2 (FR-007, T031; T028's gate implements it)
// and runs the story's independent test verbatim: "seed a conversation with
// two threads, advance only one thread's latest_reply, run the collector,
// and verify it fetches exactly the updated thread." The conversation's
// checkpoint sits well past both thread parents, and the history page
// re-serves both old parents unedited — the loose-Slack shape where
// re-observation happens at all, and the only place a thread's advancement
// is visible, because conversations.history never carries thread replies.
// The advanced thread's parent serves a latest_reply newer than the ts an
// earlier run staged; the unchanged thread's serves exactly its stored value.
//
// The contract, end to end: exactly one conversations.replies call, for the
// advanced thread's parent alone; only replies beyond the stored
// latest_reply emit (the parent echo and the old replies stay skipped, so
// the re-check cannot re-emit what an earlier run archived); the late
// reply's record carries the parent's thread_ts (SC-003); and the thread's
// stored entry advances to the late reply's ts while the conversation
// checkpoint — already past the late reply — stays put. That thread-only
// advancement is still save-worthy: FR-019's rule keys on any advancement,
// and promoteConversation guards the checkpoint fields behind a non-empty
// last_seen_ts, so the save merges the Threads entry alone. (A late reply
// newer than the checkpoint folds into greatestSeen through the same rule
// the inline-thread tests pin; this fixture deliberately places the reply
// below it, the shape where state advances while the checkpoint cannot.)
func TestCollect_LateReplyReCheck_NewerLatestReplyRefetchesAndEmitsOnlyNewReplies(t *testing.T) {
	// Fixture ts values — six-digit fractions keep lexicographic order
	// chronological (research.md Decision 4). The advanced thread's
	// earlier run emitted its replies through advancedStored and staged
	// that ts as the thread's latest_reply; advancedNewReply is both the
	// latest_reply history now serves on that parent and the late reply's
	// own ts, which is how Slack maintains the field.
	const (
		lastSeen          = "1712150400.000500"
		seededAt          = "2026-12-03T17:30:35Z"
		advancedParentTS  = "1712140000.000200"
		advancedOldReply  = "1712140000.000250"
		advancedStored    = "1712140000.000300"
		advancedNewReply  = "1712140000.000450"
		unchangedParentTS = "1712140100.000100"
		unchangedLatest   = "1712140100.000400"
	)

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	advancedParent := pageMessage(advancedParentTS, "the parent whose thread gained a late reply")
	advancedParent.ReplyCount = 3
	advancedParent.LatestReply = advancedNewReply

	unchangedParent := pageMessage(unchangedParentTS, "the parent of a quiet thread")
	unchangedParent.ReplyCount = 2
	unchangedParent.LatestReply = unchangedLatest

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{advancedParent, unchangedParent}, false, ""),
	}

	// The advanced thread as conversations.replies serves it now: the
	// parent echo leads, the two replies the earlier run emitted sit at
	// or before the stored floor, and the late reply follows. Nothing is
	// seeded for the unchanged thread — the fake fails loudly on an
	// unseeded fetch, so a gate that leaks would fail the conversation
	// rather than pass vacuously.
	threadMsgs := []slackapi.Message{advancedParent} // the parent echo leads the thread
	for _, ts := range []string{advancedOldReply, advancedStored, advancedNewReply} {
		reply := pageMessage(ts, "thread reply")
		reply.ThreadTS = advancedParentTS
		threadMsgs = append(threadMsgs, reply)
	}
	client.Replies["C012ABC34D"] = map[string][]*slackapi.RepliesResponse{
		advancedParentTS: {repliesPage(threadMsgs, false, "")},
	}

	store := &MemoryStateStore{}
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: lastSeen,
				LastSeenAt: seededAt,
				Threads: map[string]string{
					advancedParentTS:  advancedStored,
					unchangedParentTS: unchangedLatest,
				},
			},
		},
	}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	summary := runCollectorWithStore(t, opts, store)
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}

	// FR-007's gate: exactly one conversations.replies call, for the
	// advanced thread's parent — the independent test's "fetches exactly
	// the updated thread", with the unchanged parent sharing the page so
	// the discrimination is observable.
	if got, want := len(client.RepliesCalls), 1; got != want {
		t.Fatalf("replies calls = %d, want %d (only the thread whose latest_reply advanced)", got, want)
	}
	call := client.RepliesCalls[0]
	if got, want := call.ThreadTS, advancedParentTS; got != want {
		t.Errorf("replies call thread ts = %q, want %q (the advanced thread's parent)", got, want)
	}
	if got, want := call.Limit, threadPageLimit; got != want {
		t.Errorf("replies call limit = %d, want %d (the spec's thread page budget)", got, want)
	}
	if got, want := call.Cursor, ""; got != want {
		t.Errorf("replies call cursor = %q, want %q (a fresh thread walk)", got, want)
	}

	// Only the new replies emit: the re-served parents are skipped as
	// unchanged history, the parent echo never emits, and the floor at the
	// stored latest_reply holds back the replies an earlier run archived —
	// the late reply is the sole emission, stamped with its parent's ts.
	if got, want := emittedTSs(emitter), []string{advancedNewReply}; !slices.Equal(got, want) {
		t.Fatalf("emitted ts = %v, want %v (only the reply beyond the stored latest_reply)", got, want)
	}
	if r := emitter.Records[0]; r.ThreadTS == nil || *r.ThreadTS != advancedParentTS {
		t.Errorf("late reply record thread_ts = %v, want the parent ts %q (SC-003: the correct thread_ts)", r.ThreadTS, advancedParentTS)
	}

	// The walk's counters: one re-check fetch (not per page), one
	// emission, and the single re-served history page both parents rode in
	// on.
	if got, want := result.ThreadsFetched, 1; got != want {
		t.Errorf("ThreadsFetched = %d, want %d (one re-check fetch)", got, want)
	}
	if got, want := result.PagesStreamed, 1; got != want {
		t.Errorf("PagesStreamed = %d, want %d (the single re-served history page)", got, want)
	}
	if got, want := result.MessagesEmitted, 1; got != want {
		t.Errorf("MessagesEmitted = %d, want %d (the late reply only)", got, want)
	}

	// The late reply interleaved with later channel messages, so it sits
	// below the checkpoint: greatestSeen never passes lastSeen, the
	// checkpoint reports no advancement, and the thread's staging is the
	// run's only candidate — still a save-worthy advancement.
	if got := result.NewLastSeenTS; got != "" {
		t.Errorf("NewLastSeenTS = %q, want empty (the late reply is below the checkpoint; only thread state advanced)", got)
	}
	if got, want := len(result.NewThreadLatest), 1; got != want {
		t.Errorf("NewThreadLatest has %d entries, want %d (the unchanged thread stages nothing)", got, want)
	}
	if got, want := result.NewThreadLatest[advancedParentTS], advancedNewReply; got != want {
		t.Errorf("NewThreadLatest[%s] = %q, want %q (the greatest reply ts emitted past the floor)", advancedParentTS, got, want)
	}
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (thread advancement alone is save-worthy)")
	}

	// What the file would have held: the checkpoint and its diagnostic
	// timestamp untouched, the advanced thread's entry at the late reply's
	// ts, the unchanged thread's exactly as seeded.
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed and the run's save)", got, want)
	}
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	entry := after.Conversations["C012ABC34D"]
	if entry == nil {
		t.Fatal("state after the run has no entry for C012ABC34D")
	}
	if got, want := entry.LastSeenTS, lastSeen; got != want {
		t.Errorf("LastSeenTS = %q, want %q (unchanged; the advancement was thread-only)", got, want)
	}
	if got, want := entry.LastSeenAt, seededAt; got != want {
		t.Errorf("LastSeenAt = %q, want %q (unchanged; the advancement was thread-only)", got, want)
	}
	wantThreads := map[string]string{
		advancedParentTS:  advancedNewReply,
		unchangedParentTS: unchangedLatest,
	}
	if !maps.Equal(entry.Threads, wantThreads) {
		t.Errorf("Threads = %v, want %v (the advanced thread moved; the unchanged thread did not)", entry.Threads, wantThreads)
	}
}

// TestCollect_LateReplyReCheck_UnchangedLatestReplyIsNotRefetched pins US-3
// acceptance scenario 3 (FR-007's MUST NOT, T031): a thread whose
// latest_reply has not changed since the last run draws no
// conversations.replies call. The observed value equals the stored one — the
// exact boundary of "newer", since the stored value is whatever the previous
// run itself staged — and the history page re-serves the parent so the gate
// genuinely runs and holds. No replies pages are seeded: the fake fails
// loudly on an unseeded fetch, so a regression that re-fetches unchanged
// threads fails the conversation (and this test) rather than passing
// vacuously. The run owes nothing else either — the re-served parent is
// unchanged history, skipped without emission — so no advancement, no save
// (FR-019), and the stored entry comes back exactly as seeded.
func TestCollect_LateReplyReCheck_UnchangedLatestReplyIsNotRefetched(t *testing.T) {
	const (
		lastSeen     = "1712150400.000500"
		seededAt     = "2026-12-03T17:30:35Z"
		parentTS     = "1712140000.000200"
		storedLatest = "1712140000.000300"
	)

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)
	emitter := opts.Emitter.(*FakeRecordEmitter)

	parent := pageMessage(parentTS, "the parent of a thread whose latest_reply has not changed")
	parent.ReplyCount = 2
	parent.LatestReply = storedLatest

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{parent}, false, ""),
	}

	store := &MemoryStateStore{}
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: lastSeen,
				LastSeenAt: seededAt,
				Threads:    map[string]string{parentTS: storedLatest},
			},
		},
	}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	summary := runCollectorWithStore(t, opts, store)
	result := summary.Conversations[0]

	if result.Err != nil {
		t.Fatalf("conversation err = %v, want nil", result.Err)
	}

	// FR-007's MUST NOT: zero conversations.replies calls. ThreadsFetched
	// stays 0 because the gate holds before any fetch is issued — the
	// observable difference between "gate held" and "fetched and found
	// nothing".
	if got := len(client.RepliesCalls); got != 0 {
		t.Errorf("replies calls = %d, want 0 (a thread whose latest_reply has not advanced is not re-fetched)", got)
	}
	if got, want := result.ThreadsFetched, 0; got != want {
		t.Errorf("ThreadsFetched = %d, want %d (the gate holds before a fetch is issued)", got, want)
	}
	if got := len(emitter.Records); got != 0 {
		t.Errorf("emitted %d records, want 0 (the re-served parent is skipped as unchanged history)", got)
	}
	if got, want := result.PagesStreamed, 1; got != want {
		t.Errorf("PagesStreamed = %d, want %d (the re-served page still streams)", got, want)
	}
	if got := result.NewLastSeenTS; got != "" {
		t.Errorf("NewLastSeenTS = %q, want empty (nothing advanced)", got)
	}
	if got := len(result.NewThreadLatest); got != 0 {
		t.Errorf("NewThreadLatest has %d entries, want 0 (nothing staged)", got)
	}
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false (no advancement means no save)")
	}
	if got, want := store.Writes, 1; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed only; the run must not save)", got, want)
	}

	// What the file would have held: the entry exactly as seeded.
	after, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after the run: %v", err)
	}
	entry := after.Conversations["C012ABC34D"]
	if entry == nil {
		t.Fatal("state after the run has no entry for C012ABC34D")
	}
	if got, want := entry.LastSeenTS, lastSeen; got != want {
		t.Errorf("LastSeenTS = %q, want %q (unchanged)", got, want)
	}
	if got, want := entry.LastSeenAt, seededAt; got != want {
		t.Errorf("LastSeenAt = %q, want %q (unchanged)", got, want)
	}
	if got, want := len(entry.Threads), 1; got != want {
		t.Errorf("Threads has %d entries, want %d", got, want)
	}
	if got, want := entry.Threads[parentTS], storedLatest; got != want {
		t.Errorf("Threads[%s] = %q, want %q (unchanged)", parentTS, got, want)
	}
}

// TestCollect_LateReplyReCheck_ThreadNotFoundIsNoOp pins the spec's
// deleted-parent edge case through the FR-007 re-check path (T031; T029
// implemented the behavior): a thread parent deleted between history
// pagination and the conversations.replies call — Slack answering
// thread_not_found or message_not_found — MUST be a no-op that continues
// without error. The parent's latest_reply advances past the stored value so
// the re-check fetch is genuinely issued, the fake answers with the
// not-found error in the shape pkg/slackapi's classifier builds
// (*slackapi.NotFoundError, the production form), and a genuinely new
// message after the parent on the same page proves history pagination
// resumes once the no-op returns. The no-op's observable shape: the
// conversation succeeds, nothing from the thread emits or stages, and the
// thread's stored latest_reply stays at its pre-run value while the
// checkpoint moves with the page's new message — the save that follows is
// the history advancement's, not the thread's.
func TestCollect_LateReplyReCheck_ThreadNotFoundIsNoOp(t *testing.T) {
	// The two parent-gone signals the edge case names, in the
	// NotFoundError form the real client's classifier builds.
	tests := []struct {
		name         string
		resourceType string
	}{
		{name: "ThreadNotFound", resourceType: "thread"},
		{name: "MessageNotFound", resourceType: "message"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const (
				lastSeen       = "1712150400.000500"
				parentTS       = "1712140000.000200"
				storedLatest   = "1712140000.000300"
				observedLatest = "1712140000.000450"
				newMessageTS   = "1712150400.000600"
			)

			opts := validOptions(t)
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)

			parent := pageMessage(parentTS, "the parent Slack deleted before the re-check fetched it")
			parent.ReplyCount = 2
			parent.LatestReply = observedLatest

			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{
					parent,
					pageMessage(newMessageTS, "a message after the parent, still collected"),
				}, false, ""),
			}
			client.RepliesErrors["C012ABC34D"] = map[string][]error{
				parentTS: {&slackapi.NotFoundError{ResourceType: tt.resourceType, ResourceID: parentTS}},
			}

			store := &MemoryStateStore{}
			seed := &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {
						LastSeenTS: lastSeen,
						LastSeenAt: "2026-12-03T17:30:35Z",
						Threads:    map[string]string{parentTS: storedLatest},
					},
				},
			}
			if err := store.Save(seed); err != nil {
				t.Fatalf("seeding MemoryStateStore: %v", err)
			}

			summary := runCollectorWithStore(t, opts, store)
			result := summary.Conversations[0]

			if result.Err != nil {
				t.Fatalf("conversation err = %v, want nil (a deleted parent is a no-op, not a failure)", result.Err)
			}

			// The re-check fired — the advanced latest_reply passed the
			// gate — and the fetch came back with the injected not-found
			// error, which the walk consumed as a no-op.
			if got, want := len(client.RepliesCalls), 1; got != want {
				t.Fatalf("replies calls = %d, want %d (the re-check fired before the parent vanished)", got, want)
			}
			if client.RepliesCalls[0].Err == nil {
				t.Errorf("replies call err = nil, want the injected not-found error (the no-op consumed a failed fetch)")
			}
			if got, want := result.ThreadsFetched, 1; got != want {
				t.Errorf("ThreadsFetched = %d, want %d (the fetch was issued)", got, want)
			}

			// History pagination resumed: the page's new message emits —
			// the sole emission, because the vanished thread yields
			// nothing.
			if got, want := emittedTSs(emitter), []string{newMessageTS}; !slices.Equal(got, want) {
				t.Fatalf("emitted ts = %v, want %v (the page's new message only; the vanished thread yields nothing)", got, want)
			}
			if got, want := result.MessagesEmitted, 1; got != want {
				t.Errorf("MessagesEmitted = %d, want %d (the new message only)", got, want)
			}
			if got, want := result.PagesStreamed, 1; got != want {
				t.Errorf("PagesStreamed = %d, want %d (the walk finished the page)", got, want)
			}

			// The conversation advances only through history: the
			// checkpoint moves to the new message while the thread stages
			// nothing.
			if got, want := result.NewLastSeenTS, newMessageTS; got != want {
				t.Errorf("NewLastSeenTS = %q, want %q (history advanced; the thread did not)", got, want)
			}
			if got := len(result.NewThreadLatest); got != 0 {
				t.Errorf("NewThreadLatest has %d entries, want 0 (the vanished thread stages nothing)", got)
			}
			if !summary.StateAdvanced {
				t.Error("StateAdvanced = false, want true (the history advancement is save-worthy)")
			}
			if got, want := store.Writes, 2; got != want {
				t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed and the run's save)", got, want)
			}

			// What the file would have held: the checkpoint moved with the
			// new message, and the thread's stored latest_reply is exactly
			// as seeded — the no-op left no trace on the thread's state.
			after, err := store.Load()
			if err != nil {
				t.Fatalf("store.Load() after the run: %v", err)
			}
			entry := after.Conversations["C012ABC34D"]
			if entry == nil {
				t.Fatal("state after the run has no entry for C012ABC34D")
			}
			if got, want := entry.LastSeenTS, newMessageTS; got != want {
				t.Errorf("LastSeenTS = %q, want %q (the new message advanced the checkpoint)", got, want)
			}
			if got, want := len(entry.Threads), 1; got != want {
				t.Errorf("Threads has %d entries, want %d (no phantom thread entry)", got, want)
			}
			if got, want := entry.Threads[parentTS], storedLatest; got != want {
				t.Errorf("Threads[%s] = %q, want %q (a deleted parent is a no-op without state change)", parentTS, got, want)
			}
		})
	}
}

// TestCollect_LateReplyReCheck_MalformedLatestReplyTreatedAsNewer pins the
// spec's malformed-wire edge case (T031; T028's gate implements it): a
// latest_reply that does not match ^[0-9]+\.[0-9]+$ cannot be proven
// unchanged, so the collector MUST treat it as newer than stored, re-check
// the thread, and MUST NOT crash the run — the run completing below, with a
// summary and no conversation error, is that no-crash assertion. Two wire
// shapes fail the pattern: a garbage string, and an absent value (the
// omitempty field Slack leaves off). The re-check that follows behaves like
// any other: the stored latest_reply — never the malformed observation — is
// the emission floor, the staged advancement is the greatest reply ts
// actually emitted (a validated ts), and the malformed value never reaches
// the state file in any field (data-model validation rules: garbage is
// never persisted).
func TestCollect_LateReplyReCheck_MalformedLatestReplyTreatedAsNewer(t *testing.T) {
	tests := []struct {
		name        string
		latestReply string
	}{
		{name: "GarbageString", latestReply: "not-a-slack-ts"},
		{name: "AbsentEmptyString", latestReply: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const (
				lastSeen     = "1712150400.000500"
				parentTS     = "1712140000.000200"
				storedLatest = "1712140000.000300"
				newReplyTS   = "1712140000.000450"
			)

			opts := validOptions(t)
			client := opts.Client.(*FakeSlackClient)
			emitter := opts.Emitter.(*FakeRecordEmitter)

			parent := pageMessage(parentTS, "the parent carrying a malformed latest_reply")
			parent.ReplyCount = 2
			parent.LatestReply = tt.latestReply

			client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
				historyPage([]slackapi.Message{parent}, false, ""),
			}

			// The thread's actual contents: the parent echo, the replies
			// an earlier run emitted through the stored floor, and one
			// reply beyond it. The malformed observation selects none of
			// this — the stored floor governs what emits.
			threadMsgs := []slackapi.Message{parent} // the parent echo leads the thread
			for _, ts := range []string{"1712140000.000250", storedLatest, newReplyTS} {
				reply := pageMessage(ts, "thread reply")
				reply.ThreadTS = parentTS
				threadMsgs = append(threadMsgs, reply)
			}
			client.Replies["C012ABC34D"] = map[string][]*slackapi.RepliesResponse{
				parentTS: {repliesPage(threadMsgs, false, "")},
			}

			store := &MemoryStateStore{}
			seed := &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {
						LastSeenTS: lastSeen,
						LastSeenAt: "2026-12-03T17:30:35Z",
						Threads:    map[string]string{parentTS: storedLatest},
					},
				},
			}
			if err := store.Save(seed); err != nil {
				t.Fatalf("seeding MemoryStateStore: %v", err)
			}

			summary := runCollectorWithStore(t, opts, store)
			result := summary.Conversations[0]

			if result.Err != nil {
				t.Fatalf("conversation err = %v, want nil (a malformed latest_reply must not crash the run)", result.Err)
			}

			// Treated as newer: the re-check fired — one
			// conversations.replies call for the parent, despite the
			// observation being unparseable.
			if got, want := len(client.RepliesCalls), 1; got != want {
				t.Fatalf("replies calls = %d, want %d (a malformed latest_reply triggers the re-check)", got, want)
			}
			if got, want := result.ThreadsFetched, 1; got != want {
				t.Errorf("ThreadsFetched = %d, want %d (the re-check was issued)", got, want)
			}

			// Only the reply beyond the stored floor emits; the floor is
			// the stored latest_reply, never the malformed observation.
			if got, want := emittedTSs(emitter), []string{newReplyTS}; !slices.Equal(got, want) {
				t.Fatalf("emitted ts = %v, want %v (only the reply beyond the stored latest_reply)", got, want)
			}
			if got, want := result.MessagesEmitted, 1; got != want {
				t.Errorf("MessagesEmitted = %d, want %d (the new reply only)", got, want)
			}

			// The staged advancement is the emitted reply's validated ts —
			// the value the state file will hold — and the checkpoint
			// stays put, the late reply sitting below it.
			if got, want := len(result.NewThreadLatest), 1; got != want {
				t.Errorf("NewThreadLatest has %d entries, want %d (only the re-checked thread)", got, want)
			}
			if got, want := result.NewThreadLatest[parentTS], newReplyTS; got != want {
				t.Errorf("NewThreadLatest[%s] = %q, want %q (the greatest emitted reply ts, a validated one)", parentTS, got, want)
			}
			if got := result.NewLastSeenTS; got != "" {
				t.Errorf("NewLastSeenTS = %q, want empty (the late reply is below the checkpoint)", got)
			}
			if !summary.StateAdvanced {
				t.Error("StateAdvanced = false, want true (the thread advanced past its stored floor)")
			}
			if got, want := store.Writes, 2; got != want {
				t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed and the run's save)", got, want)
			}

			// What the file would have held: the thread's entry at the
			// emitted reply's ts, and the malformed observation absent —
			// from the entry, and from the marshaled state anywhere.
			after, err := store.Load()
			if err != nil {
				t.Fatalf("store.Load() after the run: %v", err)
			}
			entry := after.Conversations["C012ABC34D"]
			if entry == nil {
				t.Fatal("state after the run has no entry for C012ABC34D")
			}
			if got, want := entry.Threads[parentTS], newReplyTS; got != want {
				t.Errorf("Threads[%s] = %q, want %q (the emitted reply's ts, never the malformed observation)", parentTS, got, want)
			}
			if got, want := entry.LastSeenTS, lastSeen; got != want {
				t.Errorf("LastSeenTS = %q, want %q (unchanged; the late reply is below the checkpoint)", got, want)
			}
			marshaled, err := json.Marshal(after)
			if err != nil {
				t.Fatalf("marshaling the loaded state: %v", err)
			}
			if tt.latestReply != "" && bytes.Contains(marshaled, []byte(tt.latestReply)) {
				t.Errorf("marshaled state contains the malformed latest_reply %q, want it absent (malformed values are never persisted)", tt.latestReply)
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

func TestCollect_EditedMessage_SecondRunEmitsRevisionWithNewerCollectedAt(t *testing.T) {
	// SC-005 (T045): the edited-boundary test above pins one run's
	// revision emission — distinct content_sha256, EditsEmitted, the
	// dedup-key distinction — but the clause the spec adds on top, "a
	// newer collected_at than the prior record for that ts" (spec.md
	// SC-005; contracts/collector.md SC-005; the raw-record schema's
	// revision semantics), needs two runs compared across a run
	// boundary. It is only deterministically assertable with a
	// controlled clock: buildMessageRecord formats RFC 3339 at second
	// granularity, so two wall-clock runs inside one test land in the
	// same second. The now seam (the Collector.now field this test
	// injects) fixes run one at 10:00Z and run two an hour later,
	// making both records' collected_at exactly assertable and their
	// strict ordering provable rather than flaky.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)

	original := pageMessage("1712150400.000200", "the text as first collected")
	edited := pageMessage("1712150400.000200", "the text after the edit")
	edited.Edited = &slackapi.Edited{User: "U012ABC34D", TS: "1712150400.000250"}

	// The fake serves one page per run — the idempotent re-run test's
	// queue pattern, whose served-index counter spans both runs — with
	// the second page carrying the workspace's post-edit state: the
	// same message, same ts, changed text, edit metadata. The fake
	// ignores oldest, so serving the boundary message to run two is
	// exactly the re-observation the walk's edit exception (FR-017)
	// exists to catch.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{original}, false, ""),
		historyPage([]slackapi.Message{edited}, false, ""),
	}

	firstInstant := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	secondInstant := firstInstant.Add(time.Hour)

	firstEmitter := &FakeRecordEmitter{}
	opts.Emitter = firstEmitter
	store := &MemoryStateStore{}

	// Run one is wired manually — New plus direct field injection —
	// because both seams (store, now) are unexported, the sanctioned
	// test path Run's documentation names.
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c.store = store
	c.now = func() time.Time { return firstInstant }
	first, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("run one Run() error = %v, want nil", err)
	}

	// Run one collected the original message and advanced the
	// checkpoint past it.
	firstResult := first.Conversations[0]
	if firstResult.Err != nil {
		t.Fatalf("run one conversation err = %v, want nil", firstResult.Err)
	}
	if got, want := firstResult.MessagesEmitted, 1; got != want {
		t.Errorf("run one MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := firstResult.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("run one NewLastSeenTS = %q, want %q", got, want)
	}
	if got, want := len(firstEmitter.Records), 1; got != want {
		t.Fatalf("run one emitted %d records, want %d", got, want)
	}
	firstRecord := firstEmitter.Records[0]
	if got, want := firstRecord.TS, "1712150400.000200"; got != want {
		t.Errorf("run one record TS = %q, want %q", got, want)
	}
	if got, want := firstRecord.CollectedAt, "2026-12-04T10:00:00Z"; got != want {
		t.Errorf("run one record CollectedAt = %q, want %q (the injected first instant, RFC 3339)", got, want)
	}
	originalRaw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshaling the pre-edit message: %v", err)
	}
	originalHash, err := rawrecord.ContentHash(originalRaw)
	if err != nil {
		t.Fatalf("hashing the pre-edit message: %v", err)
	}
	if got, want := firstRecord.ContentSHA256, originalHash; got != want {
		t.Errorf("run one record ContentSHA256 = %s, want the hash of the pre-edit message %s", got, want)
	}

	// The promoted checkpoint's LastSeenAt is the same injected instant
	// the run-one record carries — one formatting decision, one string
	// (Run's collectedAt).
	stateAfterFirst, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after run one: %v", err)
	}
	checkpoint := stateAfterFirst.Conversations["C012ABC34D"]
	if checkpoint == nil || checkpoint.LastSeenTS != "1712150400.000200" {
		t.Fatalf("checkpoint after run one = %+v, want LastSeenTS %q (promoted by run one's save)", checkpoint, "1712150400.000200")
	}
	if got, want := checkpoint.LastSeenAt, firstRecord.CollectedAt; got != want {
		t.Errorf("checkpoint LastSeenAt after run one = %q, want the run-one record's CollectedAt %q (both stamp the run's single observation instant)", got, want)
	}

	// Run two: the launchd cadence's next invocation over the edited
	// workspace — the same collector and store, with the emitter and
	// clock swapped through the fields, and the clock advanced an hour
	// so the revision's collected_at is a different, later second.
	secondEmitter := &FakeRecordEmitter{}
	c.emitter = secondEmitter
	c.now = func() time.Time { return secondInstant }
	second, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("run two Run() error = %v, want nil", err)
	}

	secondResult := second.Conversations[0]
	if secondResult.Err != nil {
		t.Fatalf("run two conversation err = %v, want nil", secondResult.Err)
	}
	if got, want := secondResult.EditsEmitted, 1; got != want {
		t.Errorf("run two EditsEmitted = %d, want %d (the re-observed edit is a revision, not a skip)", got, want)
	}
	if got, want := secondResult.MessagesEmitted, 1; got != want {
		t.Errorf("run two MessagesEmitted = %d, want %d (the revision is the run's only record)", got, want)
	}
	if got := secondResult.NewLastSeenTS; got != "" {
		t.Errorf("run two NewLastSeenTS = %q, want empty (the revision keeps the original ts, which cannot move the checkpoint)", got)
	}
	if got, want := len(secondEmitter.Records), 1; got != want {
		t.Fatalf("run two emitted %d records, want %d (only the revision)", got, want)
	}
	revision := secondEmitter.Records[0]

	// SC-005, clause by clause. Same ts: the edit kept the original
	// message's identity.
	if got, want := revision.TS, firstRecord.TS; got != want {
		t.Errorf("revision TS = %q, want the run-one record's %q (an edit keeps the original ts)", got, want)
	}
	// Different content_sha256: the revision's hash covers exactly the
	// re-observed message, and differs from the pre-edit record's.
	editedRaw, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshaling the edited message: %v", err)
	}
	wantHash, err := rawrecord.ContentHash(editedRaw)
	if err != nil {
		t.Fatalf("hashing the edited message: %v", err)
	}
	if got, want := revision.ContentSHA256, wantHash; got != want {
		t.Errorf("revision ContentSHA256 = %s, want the hash of the edited message %s", got, want)
	}
	if got, want := revision.ContentSHA256, firstRecord.ContentSHA256; got == want {
		t.Errorf("revision ContentSHA256 = run-one record's %s, want a different hash (changed text means changed content)", want)
	}
	// Newer collected_at: the exact injected instants, and strict
	// ordering between them.
	if got, want := revision.CollectedAt, "2026-12-04T11:00:00Z"; got != want {
		t.Errorf("revision CollectedAt = %q, want %q (the injected second instant, RFC 3339)", got, want)
	}
	if revision.CollectedAt <= firstRecord.CollectedAt {
		t.Errorf("revision CollectedAt = %q, want strictly newer than the run-one record's %q (SC-005)", revision.CollectedAt, firstRecord.CollectedAt)
	}
	// The dedup key distinguishes the two records: same conversation
	// and ts, different content digest, so the composite differs and
	// downstream dedup appends the revision rather than dropping it.
	if rawrecord.DedupKey(revision) == rawrecord.DedupKey(firstRecord) {
		t.Errorf("dedup keys both = %q, want distinct keys for the two records (SC-005)", rawrecord.DedupKey(revision))
	}
	if got, want := rawrecord.DedupKey(revision), "C012ABC34D/1712150400.000200/"+wantHash; got != want {
		t.Errorf("revision dedup key = %q, want %q (conversation_id/ts/content_sha256)", got, want)
	}
}

// TestCollect_Lifecycle_PaginationThreadsLateReplyEditAndIdempotentReRun is
// the SC-006 end-to-end contract (T046): one conversation, one
// FakeSlackClient, one MemoryStateStore, and three runs of the launchd
// cadence, with no live Slack anywhere (FR-021). The suite pins each
// capability in isolation — pagination
// (TestCollect_Stream_FiftyPageCursorChain_EmitsAllMessagesInOrder), inline
// threads (TestCollect_InlineThread_*), the late-reply re-check
// (TestCollect_LateReplyReCheck_*), edits (TestCollect_EditedMessage_*), and
// the idempotent re-run (TestCollect_IdempotentReRun_*) — while this test
// pins that they compose, because the interactions are the surface the
// isolated tests cannot show: the checkpoint run one writes is the boundary
// run two's edit exception and FR-007 gate both derive from, and the thread
// entry run two advances is the floor run three's quiet window leaves
// alone.
//
// Run one is a first run over a fresh store: three cursor-linked history
// pages — plain messages plus one threaded parent — whose reply chain
// paginates across two cursor-linked conversations.replies pages fetched
// inline mid-history. Run two serves the workspace's next state on one page:
// the run-one boundary message re-served edited (same ts, changed text, edit
// metadata — FR-017's revision shape) beside the run-one parent re-served
// with latest_reply advanced past the floor run one staged (FR-007's gate),
// so the edit revision and the gated re-check land in the same walk —
// research.md Decision 4's separation under load: the revision emits from
// history, the late reply from the gated re-fetch, and neither path
// contaminates the other. Run three serves the empty terminal page an oldest
// window over an unchanged workspace returns and must be a perfect no-op:
// zero emissions, no state write, byte-equal state (FR-019, SC-002).
func TestCollect_Lifecycle_PaginationThreadsLateReplyEditAndIdempotentReRun(t *testing.T) {
	// Fixture ts values — six-digit fractions keep lexicographic order
	// chronological (research.md Decision 4). boundaryTS is run one's
	// history-page-two message, which run two re-serves edited at the same
	// ts (an edit keeps the original ts, FR-017). lateReplyTS sits above
	// the thread floor run one stages (thirdReplyTS) but below the run-one
	// checkpoint (checkpointTS) — the placement where only thread state
	// can advance, the same deliberate shape the LateReplyReCheck fixture
	// places its reply in.
	const (
		parentTS      = "1712150400.000200"
		firstReplyTS  = "1712150400.000250"
		secondReplyTS = "1712150400.000300"
		thirdReplyTS  = "1712150400.000350"
		boundaryTS    = "1712150400.000400"
		lateReplyTS   = "1712150400.000450"
		checkpointTS  = "1712150400.000500"
	)
	runOneReplyTSs := []string{firstReplyTS, secondReplyTS, thirdReplyTS}

	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)

	parent := pageMessage(parentTS, "the parent three replies attach to")
	parent.ReplyCount = 3
	parent.LatestReply = thirdReplyTS

	edited := pageMessage(boundaryTS, "the boundary message, re-served with its edit")
	edited.Edited = &slackapi.Edited{User: "U012ABC34D", TS: "1712150400.000475"}

	// The parent as run two's history re-serves it: the same message —
	// unchanged text, no edit metadata, so it stays skipped history — with
	// reply_count grown and latest_reply advanced past the floor run one
	// staged. A re-served parent is the only place a thread's advancement
	// is visible, because conversations.history never carries thread
	// replies (FR-007).
	recheckParent := parent
	recheckParent.ReplyCount = 4
	recheckParent.LatestReply = lateReplyTS

	// The fake's per-conversation page queues span runs — the served-index
	// counter is cumulative — so one History slice holds all three runs'
	// workspace states in serving order, and the parent's Replies queue
	// holds run one's inline pages followed by run two's re-check
	// response. Run one's first thread page leads with the parent echo
	// conversations.replies serves (specs/001 contracts/slack-api).
	runOneThreadPageOne := []slackapi.Message{parent}
	for _, ts := range []string{firstReplyTS, secondReplyTS} {
		reply := pageMessage(ts, "run one thread reply")
		reply.ThreadTS = parentTS
		runOneThreadPageOne = append(runOneThreadPageOne, reply)
	}
	thirdReply := pageMessage(thirdReplyTS, "run one thread reply, page two")
	thirdReply.ThreadTS = parentTS

	// Run two's re-check response: the parent echo, the replies at or
	// below the stored floor (thirdReplyTS sits at the floor exactly, the
	// <= boundary of FR-007's filter), and the late reply beyond it.
	recheckThread := []slackapi.Message{recheckParent}
	for _, ts := range []string{firstReplyTS, secondReplyTS, thirdReplyTS, lateReplyTS} {
		reply := pageMessage(ts, "thread reply the re-check re-serves")
		reply.ThreadTS = parentTS
		recheckThread = append(recheckThread, reply)
	}

	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		// Run one: three cursor-linked pages, the threaded parent on page
		// one and the boundary message on page two.
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "run one, history page one, before the parent"),
			parent,
		}, true, "cursor-lifecycle-history-1"),
		historyPage([]slackapi.Message{
			pageMessage(boundaryTS, "run one, history page two, later edited in place"),
		}, true, "cursor-lifecycle-history-2"),
		historyPage([]slackapi.Message{
			pageMessage(checkpointTS, "run one, history page three, the greatest ts"),
		}, false, ""),
		// Run two: one page carrying the edit and the re-check parent.
		historyPage([]slackapi.Message{edited, recheckParent}, false, ""),
		// Run three: the empty terminal page an oldest window over an
		// unchanged workspace returns — the IdempotentReRun shape. The
		// fake fails loudly on an unseeded page, so the empty page is
		// seeded explicitly rather than left to queue exhaustion.
		historyPage(nil, false, ""),
	}
	client.Replies["C012ABC34D"] = map[string][]*slackapi.RepliesResponse{
		parentTS: {
			repliesPage(runOneThreadPageOne, true, "cursor-lifecycle-thread-1"),
			repliesPage([]slackapi.Message{thirdReply}, false, ""),
			repliesPage(recheckThread, false, ""),
		},
	}

	// The injected clock (the now seam, T045) fixes the three run instants
	// an hour apart, so the edit revision's collected_at is exactly
	// assertable and its strict ordering against run one's record for
	// that ts provable rather than flaky — RFC 3339 at second granularity
	// would collapse back-to-back wall-clock runs into the same second.
	firstInstant := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	secondInstant := firstInstant.Add(time.Hour)
	thirdInstant := firstInstant.Add(2 * time.Hour)

	firstEmitter := &FakeRecordEmitter{}
	opts.Emitter = firstEmitter
	store := &MemoryStateStore{}

	// Manual wiring — New plus direct field injection — because the store
	// and now seams are unexported (the sanctioned test path Run's
	// documentation names). The same collector, client, and store serve
	// all three runs with only the emitter and clock swapped, the way the
	// launchd cadence re-invokes get-out collect every 15 minutes.
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c.store = store
	c.now = func() time.Time { return firstInstant }

	// Run one: the first run over the fresh store.
	first, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("run one Run() error = %v, want nil", err)
	}
	firstResult := first.Conversations[0]
	if firstResult.Err != nil {
		t.Fatalf("run one conversation err = %v, want nil", firstResult.Err)
	}

	// Pagination (FR-004): exactly three history requests, each carrying
	// the previous page's next_cursor and no oldest (FR-005's first-run
	// shape). The fake fails loudly on a fourth call, so three is the
	// whole chain — it ended at has_more false, not early.
	if got, want := len(client.HistoryCalls), 3; got != want {
		t.Fatalf("run one history calls = %d, want %d (one per cursor-linked page)", got, want)
	}
	for i, call := range client.HistoryCalls {
		if got, want := call.Oldest, ""; got != want {
			t.Errorf("run one history call %d oldest = %q, want %q (first run; FR-005)", i, got, want)
		}
	}
	wantCursors := []string{"", "cursor-lifecycle-history-1", "cursor-lifecycle-history-2"}
	for i, want := range wantCursors {
		if got := client.HistoryCalls[i].Cursor; got != want {
			t.Errorf("run one history call %d cursor = %q, want %q (the previous page's next_cursor)", i, got, want)
		}
	}

	// The inline thread fetch (FR-006, FR-008): the parent's reply chain
	// paginates across two cursor-linked conversations.replies pages
	// mid-history, each page's next_cursor carried to the following
	// request.
	if got, want := len(client.RepliesCalls), 2; got != want {
		t.Fatalf("run one replies calls = %d, want %d (the thread's own cursor chain, to exhaustion)", got, want)
	}
	if got, want := client.RepliesCalls[1].Cursor, "cursor-lifecycle-thread-1"; got != want {
		t.Errorf("run one replies call 1 cursor = %q, want %q (the previous thread page's next_cursor)", got, want)
	}

	// Emission order: every message and reply exactly once — the parent's
	// own record from history, its three replies in thread-page order (the
	// echo never emits), then the rest of the history pages. The boundary
	// message before the page-three message also pins FR-008's
	// sequencing: history page two emits only after the thread exhausted.
	wantRunOneTSs := []string{"1712150400.000100", parentTS}
	wantRunOneTSs = append(wantRunOneTSs, runOneReplyTSs...)
	wantRunOneTSs = append(wantRunOneTSs, boundaryTS, checkpointTS)
	if got := emittedTSs(firstEmitter); !slices.Equal(got, wantRunOneTSs) {
		t.Fatalf("run one emitted ts = %v, want %v (all messages and replies exactly once, in order)", got, wantRunOneTSs)
	}
	for i, r := range firstEmitter.Records {
		if !slices.Contains(runOneReplyTSs, r.TS) {
			if r.ThreadTS != nil {
				t.Errorf("run one record %d (ts %s) thread_ts = %q, want nil (only thread replies carry a parent)", i, r.TS, *r.ThreadTS)
			}
			continue
		}
		if r.ThreadTS == nil || *r.ThreadTS != parentTS {
			t.Errorf("run one reply record %d (ts %s) thread_ts = %v, want the parent ts %q (FR-006)", i, r.TS, r.ThreadTS, parentTS)
		}
	}

	// The walk's counts and candidates: three history pages, one thread
	// fetch (a thread paginated across pages is one fetch), every
	// emission, the checkpoint at the greatest ts, and the thread's staged
	// floor at its greatest reply ts.
	if got, want := firstResult.PagesStreamed, 3; got != want {
		t.Errorf("run one PagesStreamed = %d, want %d", got, want)
	}
	if got, want := firstResult.ThreadsFetched, 1; got != want {
		t.Errorf("run one ThreadsFetched = %d, want %d (one fetch per thread walk, not per page)", got, want)
	}
	if got, want := firstResult.MessagesEmitted, len(wantRunOneTSs); got != want {
		t.Errorf("run one MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := firstResult.NewLastSeenTS, checkpointTS; got != want {
		t.Errorf("run one NewLastSeenTS = %q, want %q (the greatest ts emitted)", got, want)
	}
	if got, want := firstResult.NewThreadLatest[parentTS], thirdReplyTS; got != want {
		t.Errorf("run one NewThreadLatest[%s] = %q, want %q (the thread's greatest reply ts)", parentTS, got, want)
	}
	if !first.StateAdvanced {
		t.Error("run one StateAdvanced = false, want true (the walk advanced the checkpoint)")
	}
	if got, want := store.Writes, 1; got != want {
		t.Fatalf("run one store.Writes = %d, want %d (the fresh store's only write is run one's save)", got, want)
	}

	// The promoted state run two derives from: the greatest ts as the
	// conversation's last_seen_ts and the thread's greatest reply ts as
	// its Threads entry — the values the next run's oldest window and
	// FR-007 floor read.
	stateAfterFirst, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after run one: %v", err)
	}
	entry := stateAfterFirst.Conversations["C012ABC34D"]
	if entry == nil {
		t.Fatal("state after run one has no entry for C012ABC34D")
	}
	if got, want := entry.LastSeenTS, checkpointTS; got != want {
		t.Errorf("LastSeenTS after run one = %q, want %q (promoted by run one's save)", got, want)
	}
	if got, want := entry.Threads[parentTS], thirdReplyTS; got != want {
		t.Errorf("Threads[%s] after run one = %q, want %q (staged at the greatest reply ts)", parentTS, got, want)
	}

	// Run two: the same collector, client, and store with the emitter and
	// clock swapped through the fields. The edit and the late reply land
	// in the same walk — the interaction the isolated tests cannot show:
	// the edited boundary message is re-observed at the checkpoint run one
	// promoted, the re-check parent's floor is the thread entry run one
	// staged, and the walk must route the first through FR-017's revision
	// path and the second through FR-007's gate without crossing them.
	secondEmitter := &FakeRecordEmitter{}
	c.emitter = secondEmitter
	c.now = func() time.Time { return secondInstant }
	second, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("run two Run() error = %v, want nil", err)
	}
	secondResult := second.Conversations[0]
	if secondResult.Err != nil {
		t.Fatalf("run two conversation err = %v, want nil", secondResult.Err)
	}

	// The window run two asked for is the checkpoint run one promoted.
	runTwoHistoryCalls := client.HistoryCalls[3:]
	if got, want := len(runTwoHistoryCalls), 1; got != want {
		t.Fatalf("run two history calls = %d, want %d (the single re-serving page)", got, want)
	}
	if got, want := runTwoHistoryCalls[0].Oldest, checkpointTS; got != want {
		t.Errorf("run two history call oldest = %q, want %q (the checkpoint run one promoted; FR-005)", got, want)
	}

	// FR-007's gate fired exactly once more: two replies calls fed run
	// one's inline fetch, so the third is run two's re-check — for the
	// same parent, with a fresh cursor.
	if got, want := len(client.RepliesCalls), 3; got != want {
		t.Fatalf("replies calls after run two = %d, want %d (run one's two inline pages plus run two's re-check)", got, want)
	}
	if got, want := client.RepliesCalls[2].ThreadTS, parentTS; got != want {
		t.Errorf("run two replies call thread ts = %q, want %q (the re-check fetches the same parent)", got, want)
	}
	if got, want := client.RepliesCalls[2].Cursor, ""; got != want {
		t.Errorf("run two replies call cursor = %q, want %q (a fresh thread walk)", got, want)
	}

	// Exactly two emissions: the edit revision and only the late reply.
	// The floor holds the re-served old replies back — thirdReplyTS sits
	// at the floor exactly — the parent echo never emits, and the
	// re-served parent itself is unchanged history, skipped without
	// emission.
	wantRunTwoTSs := []string{boundaryTS, lateReplyTS}
	if got := emittedTSs(secondEmitter); !slices.Equal(got, wantRunTwoTSs) {
		t.Fatalf("run two emitted ts = %v, want %v (the edit revision and only the late reply)", got, wantRunTwoTSs)
	}

	// The revision, clause by clause (FR-017, SC-005): same ts, the
	// content hash of the re-observed edited message — distinct from the
	// pre-edit record run one emitted for that ts, so the dedup key
	// appends — and a strictly newer collected_at at the injected
	// instants.
	revision := secondEmitter.Records[0]
	var runOneBoundary *rawrecord.MessageRecord
	for _, r := range firstEmitter.Records {
		if r.TS == boundaryTS {
			runOneBoundary = r
		}
	}
	if runOneBoundary == nil {
		t.Fatalf("run one emitted no record for %q; want the pre-edit boundary record to compare against", boundaryTS)
	}
	if got, want := revision.TS, boundaryTS; got != want {
		t.Errorf("run two revision TS = %q, want %q (an edit keeps the original ts)", got, want)
	}
	if revision.Edited == nil {
		t.Error("run two revision Edited = nil, want the observed edit metadata")
	}
	editedRaw, err := json.Marshal(edited)
	if err != nil {
		t.Fatalf("marshaling the edited message: %v", err)
	}
	wantHash, err := rawrecord.ContentHash(editedRaw)
	if err != nil {
		t.Fatalf("hashing the edited message: %v", err)
	}
	if got, want := revision.ContentSHA256, wantHash; got != want {
		t.Errorf("run two revision ContentSHA256 = %s, want the hash of the edited message %s", got, want)
	}
	if got, want := revision.ContentSHA256, runOneBoundary.ContentSHA256; got == want {
		t.Errorf("run two revision ContentSHA256 = run one record's %s, want a different hash (changed text means changed content)", want)
	}
	if got, want := revision.CollectedAt, "2026-12-04T11:00:00Z"; got != want {
		t.Errorf("run two revision CollectedAt = %q, want %q (the injected second instant, RFC 3339)", got, want)
	}
	if revision.CollectedAt <= runOneBoundary.CollectedAt {
		t.Errorf("run two revision CollectedAt = %q, want strictly newer than run one's %q (SC-005)", revision.CollectedAt, runOneBoundary.CollectedAt)
	}

	// The late reply: stamped with its parent's ts (SC-003), emitted
	// beyond the floor that held its elders back.
	lateReply := secondEmitter.Records[1]
	if lateReply.ThreadTS == nil || *lateReply.ThreadTS != parentTS {
		t.Errorf("run two late reply thread_ts = %v, want the parent ts %q (SC-003)", lateReply.ThreadTS, parentTS)
	}

	// The walk's counts: one re-check fetch, one page, and two emissions
	// of which one is a revision.
	if got, want := secondResult.EditsEmitted, 1; got != want {
		t.Errorf("run two EditsEmitted = %d, want %d", got, want)
	}
	if got, want := secondResult.MessagesEmitted, 2; got != want {
		t.Errorf("run two MessagesEmitted = %d, want %d (a revision is a MessageRecord emission too)", got, want)
	}
	if got, want := secondResult.ThreadsFetched, 1; got != want {
		t.Errorf("run two ThreadsFetched = %d, want %d (the gated re-check fetch)", got, want)
	}
	if got, want := secondResult.PagesStreamed, 1; got != want {
		t.Errorf("run two PagesStreamed = %d, want %d", got, want)
	}

	// The late reply sits below the checkpoint, so the checkpoint cannot
	// move — NewLastSeenTS stays empty — while the thread's staging is
	// still a save-worthy advancement (FR-019 keys on any advancement,
	// not only checkpoint movement).
	if got := secondResult.NewLastSeenTS; got != "" {
		t.Errorf("run two NewLastSeenTS = %q, want empty (the late reply is below the checkpoint; only thread state advanced)", got)
	}
	if got, want := secondResult.NewThreadLatest[parentTS], lateReplyTS; got != want {
		t.Errorf("run two NewThreadLatest[%s] = %q, want %q (advanced to the late reply's ts)", parentTS, got, want)
	}
	if !second.StateAdvanced {
		t.Error("run two StateAdvanced = false, want true (thread-only advancement is still save-worthy)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("store.Writes after run two = %d, want %d (run one's save and run two's)", got, want)
	}

	// What the file would hold entering run three: the checkpoint and its
	// diagnostic timestamp untouched — promoteConversation's empty
	// last_seen_ts leaves the entry alone — and the thread's entry at the
	// late reply's ts.
	stateAfterSecond, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after run two: %v", err)
	}
	entry = stateAfterSecond.Conversations["C012ABC34D"]
	if entry == nil {
		t.Fatal("state after run two has no entry for C012ABC34D")
	}
	if got, want := entry.LastSeenTS, checkpointTS; got != want {
		t.Errorf("LastSeenTS after run two = %q, want %q (thread-only advancement leaves the checkpoint)", got, want)
	}
	if got, want := entry.Threads[parentTS], lateReplyTS; got != want {
		t.Errorf("Threads[%s] after run two = %q, want %q (advanced to the late reply's ts)", parentTS, got, want)
	}

	// Run three: the idempotent re-run (FR-019, SC-002) — the empty
	// terminal page over an unchanged workspace. The state the file would
	// hold is captured before the run so the after-run comparison is
	// byte-level, the same in-memory form of the file comparison the
	// IdempotentReRun test performs.
	beforeThird, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() before run three: %v", err)
	}
	beforeBytes, err := json.Marshal(beforeThird)
	if err != nil {
		t.Fatalf("marshaling state before run three: %v", err)
	}
	repliesCallsBeforeThird := len(client.RepliesCalls)

	thirdEmitter := &FakeRecordEmitter{}
	c.emitter = thirdEmitter
	c.now = func() time.Time { return thirdInstant }
	third, err := c.Run(context.Background())
	if err != nil {
		t.Fatalf("run three Run() error = %v, want nil", err)
	}
	thirdResult := third.Conversations[0]
	if thirdResult.Err != nil {
		t.Fatalf("run three conversation err = %v, want nil", thirdResult.Err)
	}

	if got := len(thirdEmitter.Records); got != 0 {
		t.Errorf("run three emitted %d records, want 0 (the emitter is not invoked for any conversation)", got)
	}
	if got, want := thirdResult.PagesStreamed, 1; got != want {
		t.Errorf("run three PagesStreamed = %d, want %d (one window probe; the empty terminal page ends the walk)", got, want)
	}
	if got, want := thirdResult.ThreadsFetched, 0; got != want {
		t.Errorf("run three ThreadsFetched = %d, want %d (no parent surfaced on an empty page)", got, want)
	}
	if got, want := thirdResult.MessagesEmitted, 0; got != want {
		t.Errorf("run three MessagesEmitted = %d, want %d", got, want)
	}
	if got := thirdResult.NewLastSeenTS; got != "" {
		t.Errorf("run three NewLastSeenTS = %q, want empty (nothing advanced)", got)
	}
	if len(thirdResult.NewThreadLatest) != 0 {
		t.Errorf("run three NewThreadLatest = %v, want none staged", thirdResult.NewThreadLatest)
	}
	if third.StateAdvanced {
		t.Error("run three StateAdvanced = true, want false (no advancement means no save; FR-019)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("store.Writes after run three = %d, want %d (run three must not call Save)", got, want)
	}
	if got, want := len(client.RepliesCalls), repliesCallsBeforeThird; got != want {
		t.Errorf("replies calls after run three = %d, want %d (no thread work on an empty window)", got, want)
	}

	// The window run three asked for is the unchanged checkpoint — run
	// two's thread-only advancement moved the floor, not the boundary.
	runThreeHistoryCalls := client.HistoryCalls[4:]
	if got, want := len(runThreeHistoryCalls), 1; got != want {
		t.Fatalf("run three history calls = %d, want %d", got, want)
	}
	if got, want := runThreeHistoryCalls[0].Oldest, checkpointTS; got != want {
		t.Errorf("run three history call oldest = %q, want %q (the checkpoint run one promoted and run two left alone)", got, want)
	}

	// SC-002's byte-equality clause: the state the file would hold is
	// unchanged across run three.
	afterThird, err := store.Load()
	if err != nil {
		t.Fatalf("store.Load() after run three: %v", err)
	}
	afterBytes, err := json.Marshal(afterThird)
	if err != nil {
		t.Fatalf("marshaling state after run three: %v", err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Errorf("state bytes changed across run three: before %s, after %s", beforeBytes, afterBytes)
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
			// FR-015 (T032): the walks observe the standard author, so
			// the post-scope user refresh fetches the seeded profile —
			// a per-conversation history failure does not stop the
			// refresh, and an unseeded user would add a phantom
			// *UserError the table never injected.
			client.Users[cannedUser().ID] = cannedUser()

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

// cancellingClient is the interrupt tests' SlackClient. It wraps the
// package FakeSlackClient and cancels the run's context on the first
// history request for a chosen conversation, modeling the SIGINT/SIGTERM
// moment: the signal lands while a page is being fetched, the fake still
// serves the page it was asked for, and the walk — which honors
// cancellation at page boundaries — finishes emitting the page it holds
// and stops before requesting the next. That shape is deterministic in a
// way the ctx-agnostic fake cannot produce on its own. Cancellation is
// one-shot, and all recordings accumulate on the wrapped fake, so a
// second Run driven through the fake directly (the resumed run below)
// observes both runs' calls in one HistoryCalls slice.
type cancellingClient struct {
	*FakeSlackClient

	// cancelOnID is the conversation whose first history request cancels
	// the run's context.
	cancelOnID string

	// cancel cancels the run's context.
	cancel context.CancelFunc

	// cancelled makes the cancellation one-shot.
	cancelled bool
}

// GetConversationHistory cancels the run's context on the first request
// for cancelOnID — before delegating, so the cancellation is already
// visible when the wrapped fake serves the page — then serves and records
// through the fake normally.
func (c *cancellingClient) GetConversationHistory(ctx context.Context, channelID string, opts *slackapi.HistoryOptions) (*slackapi.HistoryResponse, error) {
	if channelID == c.cancelOnID && !c.cancelled {
		c.cancelled = true
		c.cancel()
	}
	return c.FakeSlackClient.GetConversationHistory(ctx, channelID, opts)
}

func TestCollect_Interrupt_InFlightConversationDiscardsStaging(t *testing.T) {
	// Spec interrupt edge case, the T023 contract: SIGINT/SIGTERM cancels
	// Run's context mid-walk; the in-flight conversation stops at its next
	// page boundary, its staging — the checkpoint candidate its already
	// emitted messages had reached — is discarded, and its checkpoint does
	// not advance. Conversations that completed before the interruption
	// still promote and save (research.md Decision 8: "no state is written
	// for it" scopes to the interrupted conversation). Cancellation is not
	// run-level: the scope drains with one result per conversation — each
	// never-reached conversation stops at its first boundary without any
	// Slack call — and Run returns a nil error with the interruptions
	// aggregated in RunSummary.Err.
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

	// The first conversation completes on one page. The second is
	// mid-walk when the signal lands: its first page is the one being
	// fetched at cancellation (two messages emit before the walk stops),
	// and its second page is never requested. The third is never reached.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "collected to completion before the interruption"),
			pageMessage("1712150400.000200", "the completed conversation's greatest ts"),
		}, false, ""),
	}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000150", "emitted from the page in flight when the signal landed"),
			pageMessage("1712150400.000250", "emitted too; the candidate it reached is the staging the interrupt discards"),
		}, true, "cursor-never-requested"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000350", "never fetched; the walk stopped at the boundary"),
			pageMessage("1712150400.000450", "never fetched either"),
		}, false, ""),
	}
	client.History["C078XYZ90A"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000300", "must never be fetched; the run was already cancelled"),
		}, false, ""),
	}

	// Every conversation carries a stored checkpoint so "did not advance"
	// is asserted against the pre-run values, not against absence.
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000050"},
			"C056QRS78E": {LastSeenTS: "1712150400.000060"},
			"C078XYZ90A": {LastSeenTS: "1712150400.000070"},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	interrupting := &cancellingClient{FakeSlackClient: client, cancelOnID: "C056QRS78E", cancel: cancel}
	opts := Options{
		Client:  interrupting,
		Scope:   *scope,
		Emitter: emitter,
		TeamID:  "T012ABCD9",
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c.store = store
	summary, runErr := c.Run(ctx)

	// Cancellation is not run-level: the interrupted run still returns a
	// nil error, with the interruptions aggregated in the summary.
	if runErr != nil {
		t.Fatalf("Run() error = %v, want nil (cancellation winds the run down per-conversation; it is not a run-level abort)", runErr)
	}
	if summary == nil {
		t.Fatal("Run() = (nil, nil), want the drained summary")
	}

	// The scope drains: one result per in-scope conversation, in the
	// scope's sorted ID order.
	wantOrder := []string{"C012ABC34D", "C056QRS78E", "C078XYZ90A"}
	if got, want := len(summary.Conversations), len(wantOrder); got != want {
		t.Fatalf("summary.Conversations = %d entries, want %d (the cancelled run still drains the scope)", got, want)
	}
	for i, id := range wantOrder {
		if summary.Conversations[i].ConversationID != id {
			t.Fatalf("summary.Conversations[%d] = %q, want %q (scope-sorted order)", i, summary.Conversations[i].ConversationID, id)
		}
	}
	first, inFlight, neverReached := summary.Conversations[0], summary.Conversations[1], summary.Conversations[2]

	// The conversation that completed before the interruption promoted.
	if first.Err != nil {
		t.Errorf("completed conversation err = %v, want nil (it finished before the signal)", first.Err)
	}
	if got, want := first.MessagesEmitted, 2; got != want {
		t.Errorf("completed conversation MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := first.NewLastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("completed conversation NewLastSeenTS = %q, want %q (its checkpoint advanced and saved)", got, want)
	}

	// The in-flight conversation: partial work emitted, staging
	// discarded, no advancement — the T023 core.
	if inFlight.Err == nil {
		t.Fatal("in-flight conversation err = nil, want the interrupt error")
	}
	var convErr *ConversationError
	if !errors.As(inFlight.Err, &convErr) || convErr.ConversationID != "C056QRS78E" || convErr.Op != OpConversationHistory {
		t.Errorf("in-flight conversation err = %v, want *ConversationError for C056QRS78E with op %q", inFlight.Err, OpConversationHistory)
	}
	if !errors.Is(inFlight.Err, context.Canceled) {
		t.Errorf("in-flight conversation err = %v, want it to wrap context.Canceled", inFlight.Err)
	}
	if got, want := inFlight.Err.Error(), "conversations.history C056QRS78E: run interrupted: context canceled"; got != want {
		t.Errorf("in-flight conversation err = %q, want %q", got, want)
	}
	if got, want := inFlight.PagesStreamed, 1; got != want {
		t.Errorf("in-flight conversation PagesStreamed = %d, want %d (the page in flight was served and emitted)", got, want)
	}
	if got, want := inFlight.MessagesEmitted, 2; got != want {
		t.Errorf("in-flight conversation MessagesEmitted = %d, want %d (partial work is emitted, at-least-once)", got, want)
	}
	if got := inFlight.NewLastSeenTS; got != "" {
		t.Errorf("in-flight conversation NewLastSeenTS = %q, want empty (the interrupt discards its staging; FR-013)", got)
	}

	// The never-reached conversation stopped at its first boundary with
	// the same interrupt error and no Slack call.
	if neverReached.Err == nil || !errors.Is(neverReached.Err, context.Canceled) {
		t.Errorf("never-reached conversation err = %v, want the interrupt error wrapping context.Canceled", neverReached.Err)
	}
	if got, want := neverReached.PagesStreamed, 0; got != want {
		t.Errorf("never-reached conversation PagesStreamed = %d, want %d", got, want)
	}
	if got := neverReached.NewLastSeenTS; got != "" {
		t.Errorf("never-reached conversation NewLastSeenTS = %q, want empty", got)
	}

	// The interruptions are aggregated in the summary.
	if !errors.Is(summary.Err, context.Canceled) {
		t.Errorf("summary.Err = %v, want the joined interruptions wrapping context.Canceled", summary.Err)
	}

	// The completed conversation's advancement fired the one save; the
	// interrupted and never-reached conversations' checkpoints did not
	// move.
	if !summary.StateAdvanced {
		t.Error("StateAdvanced = false, want true (the pre-interruption conversation advanced)")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed plus the interrupted run's one save)", got, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("loading state after the interrupted run: %v", err)
	}
	for id, wantTS := range map[string]string{
		"C012ABC34D": "1712150400.000200",
		"C056QRS78E": "1712150400.000060",
		"C078XYZ90A": "1712150400.000070",
	} {
		checkpoint := loaded.Conversations[id]
		if checkpoint == nil || checkpoint.LastSeenTS != wantTS {
			t.Errorf("checkpoint %s = %+v, want LastSeenTS %q (only the completed conversation advanced)", id, checkpoint, wantTS)
		}
	}

	// The Slack surface: one call each for the completed and in-flight
	// conversations, none for the never-reached one; emissions carry the
	// completed conversation's records plus the interrupted page's.
	callsFor := func(id string) int {
		n := 0
		for _, call := range client.HistoryCalls {
			if call.ChannelID == id {
				n++
			}
		}
		return n
	}
	if got, want := callsFor("C012ABC34D"), 1; got != want {
		t.Errorf("history calls for C012ABC34D = %d, want %d", got, want)
	}
	if got, want := callsFor("C056QRS78E"), 1; got != want {
		t.Errorf("history calls for C056QRS78E = %d, want %d (the walk stopped at the page boundary; page two was never requested)", got, want)
	}
	if got, want := callsFor("C078XYZ90A"), 0; got != want {
		t.Errorf("history calls for C078XYZ90A = %d, want %d (a cancelled run makes no Slack call for conversations it never reached)", got, want)
	}
	if got, want := len(emitter.Records), 4; got != want {
		t.Fatalf("emitted %d records, want %d (the completed conversation's two plus the interrupted page's two)", got, want)
	}
	for _, r := range emitter.Records {
		if r.ConversationID == "C078XYZ90A" {
			t.Errorf("emitted a record for the never-reached conversation %s", r.ConversationID)
		}
	}
}

func TestCollect_Interrupt_NextRunResumesFromPriorCheckpoint(t *testing.T) {
	// The second half of the T023 contract: because the interrupted
	// conversation's staging was discarded, the next run MUST resume from
	// the prior last_seen_ts — its first history request carries the
	// pre-interrupt checkpoint as oldest, never the greater ts the
	// interrupted walk had already emitted. The re-run re-emits the
	// interrupted page's messages (at-least-once; duplicate suppression
	// is the ingest receiver's concern, #24), completes the walk, and
	// advances the checkpoint through the same promotion seam — this time
	// to completion.
	opts := validOptions(t)
	client := opts.Client.(*FakeSlackClient)

	// Page one is seeded twice: the interrupted run consumes the first
	// copy, and the resumed run — whose oldest is still the pre-interrupt
	// checkpoint — receives the same messages again, modeling what Slack
	// returns for an un-advanced window (the at-least-once re-fetch the
	// edge case's resume depends on).
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "emitted before the interruption and re-emitted after"),
			pageMessage("1712150400.000200", "the candidate the interrupt discarded"),
		}, true, "cursor-page-two"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000100", "the re-fetched window returns the same messages"),
			pageMessage("1712150400.000200", "re-emitted at-least-once"),
		}, true, "cursor-page-two"),
		historyPage([]slackapi.Message{
			pageMessage("1712150400.000300", "first message only the resumed run reaches"),
			pageMessage("1712150400.000400", "the resumed run's greatest ts"),
		}, false, ""),
	}

	const seedTS = "1712150400.000050"
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: seedTS},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	// Run one: interrupted after the first page is served and emitted —
	// the staging this run reaches must die with it.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interruptedEmitter := &FakeRecordEmitter{}
	interrupting := &cancellingClient{FakeSlackClient: client, cancelOnID: "C012ABC34D", cancel: cancel}
	opts.Client = interrupting
	opts.Emitter = interruptedEmitter
	c1, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c1.store = store
	interruptedSummary, runErr := c1.Run(ctx)
	if runErr != nil {
		t.Fatalf("interrupted Run() error = %v, want nil", runErr)
	}
	interrupted := interruptedSummary.Conversations[0]
	if interrupted.Err == nil || !errors.Is(interrupted.Err, context.Canceled) {
		t.Fatalf("interrupted run conversation err = %v, want the interrupt error wrapping context.Canceled", interrupted.Err)
	}
	if got, want := interrupted.PagesStreamed, 1; got != want {
		t.Errorf("interrupted run PagesStreamed = %d, want %d", got, want)
	}
	if got, want := interrupted.MessagesEmitted, 2; got != want {
		t.Errorf("interrupted run MessagesEmitted = %d, want %d (the page in flight was emitted)", got, want)
	}
	if got := interrupted.NewLastSeenTS; got != "" {
		t.Fatalf("interrupted run NewLastSeenTS = %q, want empty (staging discarded)", got)
	}
	if got, want := store.Writes, 1; got != want {
		t.Fatalf("MemoryStateStore.Writes = %d, want %d (the seed only; no state is written for the interrupted conversation)", got, want)
	}

	// Run two: a fresh collector over the same fake (its call recordings
	// accumulate) and the same store, with a live context — the launchd
	// cadence's next 15-minute invocation.
	resumedEmitter := &FakeRecordEmitter{}
	opts.Client = client
	opts.Emitter = resumedEmitter
	c2, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	c2.store = store
	resumedSummary, runErr := c2.Run(context.Background())
	if runErr != nil {
		t.Fatalf("resumed Run() error = %v, want nil", runErr)
	}
	resumed := resumedSummary.Conversations[0]

	if resumed.Err != nil {
		t.Fatalf("resumed conversation err = %v, want nil (the walk completes on a live context)", resumed.Err)
	}
	// Three calls total across both runs: the interrupted one plus the
	// resumed run's two pages.
	if got, want := len(client.HistoryCalls), 3; got != want {
		t.Fatalf("history calls = %d, want %d (one from the interrupted run, two from the resumed run)", got, want)
	}
	// The resumed run's requests are the resume boundary itself: oldest
	// carries the prior checkpoint on every request — never .000200, the
	// discarded candidate a leaked staging would have produced.
	resumedFirst, resumedSecond := client.HistoryCalls[1], client.HistoryCalls[2]
	if got, want := resumedFirst.Oldest, seedTS; got != want {
		t.Errorf("resumed run first history call oldest = %q, want %q (the prior last_seen_ts, not the discarded staging)", got, want)
	}
	if got, want := resumedFirst.Cursor, ""; got != want {
		t.Errorf("resumed run first history call cursor = %q, want %q (a fresh walk)", got, want)
	}
	if got, want := resumedSecond.Oldest, seedTS; got != want {
		t.Errorf("resumed run second history call oldest = %q, want %q (the window is a request parameter, constant across the walk)", got, want)
	}
	if got, want := resumedSecond.Cursor, "cursor-page-two"; got != want {
		t.Errorf("resumed run second history call cursor = %q, want %q", got, want)
	}

	// The resumed run re-emits the interrupted page (at-least-once) and
	// completes the walk.
	if got, want := emittedTSs(resumedEmitter), []string{"1712150400.000100", "1712150400.000200", "1712150400.000300", "1712150400.000400"}; !slices.Equal(got, want) {
		t.Errorf("resumed run emitted ts = %v, want %v (the interrupted page re-emitted at-least-once, then the rest)", got, want)
	}
	if got, want := resumed.MessagesEmitted, 4; got != want {
		t.Errorf("resumed conversation MessagesEmitted = %d, want %d", got, want)
	}
	if got, want := resumed.PagesStreamed, 2; got != want {
		t.Errorf("resumed conversation PagesStreamed = %d, want %d", got, want)
	}
	if got, want := resumed.NewLastSeenTS, "1712150400.000400"; got != want {
		t.Errorf("resumed conversation NewLastSeenTS = %q, want %q", got, want)
	}
	if !resumedSummary.StateAdvanced {
		t.Error("resumed run StateAdvanced = false, want true")
	}
	if got, want := store.Writes, 2; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed plus the resumed run's save)", got, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("loading state after the resumed run: %v", err)
	}
	if checkpoint := loaded.Conversations["C012ABC34D"]; checkpoint == nil || checkpoint.LastSeenTS != "1712150400.000400" {
		t.Errorf("checkpoint C012ABC34D = %+v, want LastSeenTS 1712150400.000400 (advanced by the completed resumed run)", checkpoint)
	}
}

func TestCollect_Interrupt_PreCancelledContextMakesNoSlackCalls(t *testing.T) {
	// The degenerate drain: a context already cancelled when Run begins —
	// the signal arrived while launchd was starting the process — still
	// returns one result per in-scope conversation, each stopping at its
	// first page boundary with the interrupt error and zero Slack calls,
	// advances nothing, and writes no state. Run returns a nil error:
	// draining a cancelled run is free, and the next scheduled run picks
	// up from the untouched checkpoints.
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
		convEntry("C056QRS78E", "design", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	client := NewFakeSlackClient()
	emitter := &FakeRecordEmitter{}

	// Pages are seeded for both conversations so a run that failed to
	// check the context would fetch them; the assertions are that it
	// never happens.
	client.History["C012ABC34D"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712150400.000100", "must never be fetched")}, false, ""),
	}
	client.History["C056QRS78E"] = []*slackapi.HistoryResponse{
		historyPage([]slackapi.Message{pageMessage("1712150400.000200", "must never be fetched either")}, false, ""),
	}

	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000050"},
			"C056QRS78E": {LastSeenTS: "1712150400.000060"},
		},
	}); err != nil {
		t.Fatalf("seeding MemoryStateStore: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the signal arrived before the run began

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
	c.store = store
	summary, runErr := c.Run(ctx)

	if runErr != nil {
		t.Fatalf("Run() error = %v, want nil (a pre-cancelled run drains without fetching)", runErr)
	}
	if summary == nil {
		t.Fatal("Run() = (nil, nil), want the drained summary")
	}
	if got, want := len(summary.Conversations), 2; got != want {
		t.Fatalf("summary.Conversations = %d entries, want %d (one result per in-scope conversation)", got, want)
	}
	for _, result := range summary.Conversations {
		if result.Err == nil || !errors.Is(result.Err, context.Canceled) {
			t.Errorf("conversation %s err = %v, want the interrupt error wrapping context.Canceled", result.ConversationID, result.Err)
		}
		if got, want := result.PagesStreamed, 0; got != want {
			t.Errorf("conversation %s PagesStreamed = %d, want %d", result.ConversationID, got, want)
		}
		if got := result.NewLastSeenTS; got != "" {
			t.Errorf("conversation %s NewLastSeenTS = %q, want empty", result.ConversationID, got)
		}
	}
	if got, want := len(client.HistoryCalls), 0; got != want {
		t.Errorf("history calls = %d, want %d (a cancelled run makes no Slack call at all)", got, want)
	}
	if got := len(emitter.Records); got != 0 {
		t.Errorf("emitted %d records, want 0", got)
	}
	if summary.StateAdvanced {
		t.Error("StateAdvanced = true, want false")
	}
	if got, want := store.Writes, 1; got != want {
		t.Errorf("MemoryStateStore.Writes = %d, want %d (the seed only; nothing advanced)", got, want)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("loading state after the pre-cancelled run: %v", err)
	}
	for id, wantTS := range map[string]string{
		"C012ABC34D": "1712150400.000050",
		"C056QRS78E": "1712150400.000060",
	} {
		checkpoint := loaded.Conversations[id]
		if checkpoint == nil || checkpoint.LastSeenTS != wantTS {
			t.Errorf("checkpoint %s = %+v, want LastSeenTS %q (untouched)", id, checkpoint, wantTS)
		}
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
				Classifier:   "granite3-guardian:8b",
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

// GetUserInfo serves the standard fixture author's canned profile
// (FR-015, T032): the walk observes that one author across every
// generated page, so the post-scope refresh issues exactly one fetch —
// through the benchmark's Options, which wire no UserEmitter, the
// profile counts as checked and emits nothing. Any other ID means a
// generated message escaped the fixture's single-author shape, which
// fails loudly rather than inventing a profile.
func (l *lazyHistoryClient) GetUserInfo(ctx context.Context, userID string) (*slackapi.User, error) {
	if user := cannedUser(); user.ID == userID {
		return user, nil
	}
	return nil, fmt.Errorf("lazy history client: unexpected users.info call for %s — the benchmark's messages carry only the standard fixture author", userID)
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
	//
	// This is the suite's heaviest single test, so -short skips it for fast
	// local iteration (go test -short ./...); the full run stays the CI
	// contract (go test -race -count=1 ./...), where the SC-001 budget is
	// verified on every push.
	if testing.Short() {
		t.Skip("bounded-memory measurement skipped in -short mode (SC-001 budget verified by the full CI run)")
	}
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

// ---------- WireSlackClient seam tests ----------

// TestNewChromeSlackClient_UsesWorkspaceBaseURLAndSendsNoCredentials pins the
// Chrome-backed wiring seam: the client targets the workspace API origin and
// never attaches Authorization or Cookie headers in Go (authentication happens
// exclusively inside the Chrome tab).
func TestNewChromeSlackClient_UsesWorkspaceBaseURLAndSendsNoCredentials(t *testing.T) {
	var gotURL, gotAuth, gotCookie string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotURL = req.URL.String()
		gotAuth = req.Header.Get("Authorization")
		gotCookie = req.Header.Get("Cookie")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{
				"ok": true,
				"url": "https://redhat.enterprise.slack.com/",
				"team": "Red Hat",
				"user": "jflowers",
				"team_id": "E030G10V24F",
				"user_id": "U000"
			}`)),
			Request: req,
		}, nil
	})

	ws := &chrome.WorkspaceInfo{
		TeamID:     "E030G10V24F",
		TeamDomain: "redhat",
		TeamURL:    "https://redhat.enterprise.slack.com/",
	}
	client := newChromeSlackClient(rt, ws, slackapi.WithRateLimiter(slackapi.NoOpRateLimiter()))
	if _, err := client.ValidateAuth(context.Background()); err != nil {
		t.Fatalf("ValidateAuth() = %v, want success", err)
	}
	if gotURL != "https://redhat.enterprise.slack.com/api/auth.test" {
		t.Errorf("request URL = %q, want https://redhat.enterprise.slack.com/api/auth.test", gotURL)
	}
	if gotAuth != "" {
		t.Errorf("Authorization = %q, want empty (in-page auth only)", gotAuth)
	}
	if gotCookie != "" {
		t.Errorf("Cookie = %q, want empty (Chrome manages DBSC cookies)", gotCookie)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
