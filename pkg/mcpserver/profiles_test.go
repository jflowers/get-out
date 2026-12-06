package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// The cross-vector indistinguishability contract for per-agent profile
// views (task 4.1): mcp-tools-FR-007 requires every content tool and every
// vector that can identify or reveal a conversation — the search
// conversation filter, unfiltered search hits, get_thread's conversation
// and thread_ts, get_context's conversation, list_conversations'
// enumeration, and get_user's workspace-level lookup — to treat a
// conversation outside the profile's allowlist exactly as if it did not
// exist, and mcp-tools-FR-008 keeps get_user un-gated. Every test here
// drives the real tool handlers (the per-tool contract-test pattern the
// transport suite documents) through a View constructed the way serve
// constructs it — New over the profile map with a --profile selection — and
// proves each disallowed response equals the missing-conversation response:
// the same empty or not-found shape, the same pagination metadata, and no
// error distinguishing authorization from absence. A full-allowlist or
// sibling-profile control accompanies every vector, so each zero-row or
// not-found assertion is pinned to the view's allowlist, not to an absent
// term, thread, or day.

// profileMapContent renders the profile map every cross-vector test selects
// from: herdr reads only ConvA, researcher only ConvB, and empty reads
// nothing — so through the herdr view both ConvB and ConvP are real, seeded
// conversations the View must treat as nonexistent (the population
// mcp-tools-FR-007's property needs), researcher inverts the split to serve
// as the data-exists control, and empty fail-closes for the un-gated
// get_user vectors mcp-tools-FR-008 keeps workspace-level.
func profileMapContent(f *Fixture) []byte {
	return []byte(`{"profiles": {` +
		`"herdr": {"conversations": ["` + f.ConvA + `"]},` +
		`"researcher": {"conversations": ["` + f.ConvB + `"]},` +
		`"empty": {"conversations": []}}}`)
}

// openProfileView constructs the profile-selected View the way serve does —
// New over the fixture database with the profile map and the --profile
// selection — so every cross-vector assertion runs through the real
// per-agent resolution path, and registers the server's close on test
// cleanup. The profile name must be declared in the map; a typo fails the
// test at construction rather than silently widening the view.
func openProfileView(t *testing.T, f *Fixture, profile string) *store.View {
	t.Helper()
	path := writeAccessConfigFile(t, profileMapContent(f))
	server, err := New(Options{
		Config: config.ServerConfig{
			DataDir:         filepath.Dir(f.DBPath),
			MCPAccessConfig: path,
		},
		Profile: profile,
	})
	if err != nil {
		t.Fatalf("open profile view: New() selecting profile %q: %v", profile, err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("open profile view: close the %q-profile server: %v", profile, err)
		}
	})
	return server.View()
}

// TestProfiles_SearchDisallowedFilterEqualsMissing covers mcp-tools-FR-007's
// search-filter vector: through the herdr profile view, a search_messages
// call whose conversation filter names the disallowed ConvB succeeds with
// zero rows — no error distinguishes "not allowed" from "not there" — and
// its response is byte-identical to the same call naming a conversation
// that does not exist, both rendering the stable empty page. The
// full-allowlist control proves ConvB's match exists, so the zero rows are
// the view, not the term.
func TestProfiles_SearchDisallowedFilterEqualsMissing(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")

	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	control, err := callSearchMessages(t, context.Background(), vAll, searchMessagesInput{Query: f.TermPlain, Conversation: f.ConvB})
	if err != nil {
		t.Fatalf("control search %q scoped to %s through the full allowlist: %v", f.TermPlain, f.ConvB, err)
	}
	if got := searchResultTSs(control); !slices.Equal(got, []string{f.ConvBPlainTS}) {
		t.Fatalf("control search ts = %v, want %s's one match (the data the herdr view must hide)", got, f.ConvB)
	}

	disallowed, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain, Conversation: f.ConvB})
	if err != nil {
		t.Fatalf("search %q scoped to the disallowed %s: %v, want nil (zero rows is not an error)", f.TermPlain, f.ConvB, err)
	}
	missing, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain, Conversation: "C06NOSUCH"})
	if err != nil {
		t.Fatalf("search %q scoped to the missing C06NOSUCH: %v, want nil (a missing conversation is zero rows, not an error)", f.TermPlain, err)
	}
	if len(disallowed.Messages) != 0 || len(missing.Messages) != 0 {
		t.Fatalf("scoped searches = (%d, %d) messages, want (0, 0)", len(disallowed.Messages), len(missing.Messages))
	}

	blobDisallowed, err := json.Marshal(disallowed)
	if err != nil {
		t.Fatalf("marshal the disallowed-conversation search: %v", err)
	}
	blobMissing, err := json.Marshal(missing)
	if err != nil {
		t.Fatalf("marshal the missing-conversation search: %v", err)
	}
	if string(blobDisallowed) != string(blobMissing) {
		t.Errorf("search scoped to the disallowed %s = %s, want the same response as the missing conversation (%s)", f.ConvB, blobDisallowed, blobMissing)
	}
	if want := `{"messages":[],"pagination":{"has_more":false,"next_offset":0}}`; string(blobDisallowed) != want {
		t.Errorf("disallowed-conversation search JSON = %s, want the stable empty page %s", blobDisallowed, want)
	}
}

// TestProfiles_SearchUnfilteredOmitsDisallowedHits covers mcp-tools-FR-007's
// unfiltered-search vector: without a conversation filter, search_messages
// through the herdr view returns only ConvA's matches — TermPlain's fourth
// match, the one living in the disallowed ConvB, never appears — and a term
// whose every match lives in the disallowed ConvP returns the same stable
// zero-row page as a term that matches nothing, even though the full
// allowlist serves that term's whole bulk.
func TestProfiles_SearchUnfilteredOmitsDisallowedHits(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")

	out, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain})
	if err != nil {
		t.Fatalf("search %q through the herdr view: %v", f.TermPlain, err)
	}
	if got := searchResultTSs(out); !slices.Equal(got, []string{f.PlainTS, f.FollowUpTS, f.Day2TS}) {
		t.Errorf("unfiltered search ts = %v, want exactly %s's three matches (the %s match omitted)", got, f.ConvA, f.ConvB)
	}
	for _, m := range out.Messages {
		if m.ConversationID == f.ConvB {
			t.Errorf("unfiltered search carried a %s hit (ts %s), want every disallowed hit omitted", f.ConvB, m.TS)
		}
	}

	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	control, err := callSearchMessages(t, context.Background(), vAll, searchMessagesInput{Query: f.TermPaging, Limit: 200})
	if err != nil {
		t.Fatalf("control search %q through the full allowlist: %v", f.TermPaging, err)
	}
	if len(control.Messages) != f.BulkTopLevel {
		t.Fatalf("control search %q = %d messages, want %d (the ConvP bulk the herdr view must hide)", f.TermPaging, len(control.Messages), f.BulkTopLevel)
	}

	disallowedOnly, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPaging})
	if err != nil {
		t.Fatalf("search %q through the herdr view: %v, want nil (zero rows is not an error)", f.TermPaging, err)
	}
	blob, err := json.Marshal(disallowedOnly)
	if err != nil {
		t.Fatalf("marshal the disallowed-only search: %v", err)
	}
	if want := `{"messages":[],"pagination":{"has_more":false,"next_offset":0}}`; string(blob) != want {
		t.Errorf("disallowed-only search JSON = %s, want the stable empty page %s", blob, want)
	}
}

// TestProfiles_GetThreadDisallowedConversationIsNotFound covers
// mcp-tools-FR-007's thread vector: through the herdr view, a get_thread
// call whose conversation is the disallowed ConvB renders not-found even
// though its thread_ts identifies a real thread — ConvA's rich thread,
// which the same view serves under ConvA — and the response is
// byte-identical to the same call naming a conversation that does not
// exist: null parent, empty replies, zeroed pagination, no error.
func TestProfiles_GetThreadDisallowedConversationIsNotFound(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")

	// Control: the thread_ts is real — the same view serves the thread it
	// names under the allowlisted conversation.
	control, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA, ThreadTS: f.ThreadParentTS})
	if err != nil {
		t.Fatalf("control get_thread %s at %s: %v", f.ConvA, f.ThreadParentTS, err)
	}
	if control.Parent == nil {
		t.Fatalf("control get_thread %s at %s = nil parent, want the seeded thread (the ts is real)", f.ConvA, f.ThreadParentTS)
	}

	disallowed, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvB, ThreadTS: f.ThreadParentTS})
	if err != nil {
		t.Fatalf("get_thread %s at %s: %v, want nil (not found is not an error)", f.ConvB, f.ThreadParentTS, err)
	}
	missing, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: "C06NOSUCH", ThreadTS: f.ThreadParentTS})
	if err != nil {
		t.Fatalf("get_thread C06NOSUCH at %s: %v, want nil (a missing conversation is not found, not an error)", f.ThreadParentTS, err)
	}
	for _, tc := range []struct {
		name string
		out  getThreadOutput
	}{
		{"disallowed conversation", disallowed},
		{"missing conversation", missing},
	} {
		if tc.out.Parent != nil || len(tc.out.Replies) != 0 || tc.out.Pagination.HasMore || tc.out.Pagination.NextOffset != 0 {
			t.Errorf("get_thread for the %s = %+v, want the not-found envelope (nil parent, no replies, zeroed pagination)", tc.name, tc.out)
		}
	}

	blobDisallowed, err := json.Marshal(disallowed)
	if err != nil {
		t.Fatalf("marshal the disallowed-conversation thread lookup: %v", err)
	}
	blobMissing, err := json.Marshal(missing)
	if err != nil {
		t.Fatalf("marshal the missing-conversation thread lookup: %v", err)
	}
	if string(blobDisallowed) != string(blobMissing) {
		t.Errorf("get_thread for the disallowed %s = %s, want the same response as the missing conversation (%s)", f.ConvB, blobDisallowed, blobMissing)
	}
	if want := `{"parent":null,"replies":[],"pagination":{"has_more":false,"next_offset":0}}`; string(blobDisallowed) != want {
		t.Errorf("disallowed-conversation thread JSON = %s, want the stable not-found envelope %s", blobDisallowed, want)
	}
}

// TestProfiles_GetThreadDisallowedThreadTSCannotBeExfiltrated covers
// mcp-tools-FR-007's cross-conversation lookup vector: through the herdr
// view, the big thread's parent ts — a real thread_ts whose parent lives in
// the disallowed ConvP — cannot be dereferenced against the allowlisted
// ConvA. The response is not-found, byte-identical to a real ts in ConvA
// that names no thread at all, so neither the disallowed parent nor any of
// its replies can be reassembled through an allowlisted conversation.
func TestProfiles_GetThreadDisallowedThreadTSCannotBeExfiltrated(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")

	// Control: the thread_ts is real — through the full allowlist it
	// dereferences to the big thread and its 120 replies (limit 200 serves
	// the whole page; the default page is 50).
	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	control, err := callGetThread(t, context.Background(), vAll, getThreadInput{Conversation: f.ConvP, ThreadTS: f.BigThreadParentTS, Limit: 200})
	if err != nil {
		t.Fatalf("control get_thread %s at %s: %v", f.ConvP, f.BigThreadParentTS, err)
	}
	if control.Parent == nil || len(control.Replies) != f.BigThreadReplies {
		t.Fatalf("control get_thread %s at %s = (%v parent, %d replies), want the seeded big thread", f.ConvP, f.BigThreadParentTS, control.Parent, len(control.Replies))
	}

	exfiltrated, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA, ThreadTS: f.BigThreadParentTS})
	if err != nil {
		t.Fatalf("get_thread %s at %s: %v, want nil (not found is not an error)", f.ConvA, f.BigThreadParentTS, err)
	}
	// The missing-thread baseline: a real ts in ConvA that names no parent,
	// the same shape a fabricated ts would render.
	missing, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA, ThreadTS: f.ThreadGhostReplyTS})
	if err != nil {
		t.Fatalf("get_thread %s at %s: %v, want nil (a ts naming no thread is not found, not an error)", f.ConvA, f.ThreadGhostReplyTS, err)
	}
	for _, tc := range []struct {
		name string
		out  getThreadOutput
	}{
		{"disallowed thread_ts via an allowlisted conversation", exfiltrated},
		{"ts naming no thread", missing},
	} {
		if tc.out.Parent != nil || len(tc.out.Replies) != 0 || tc.out.Pagination.HasMore || tc.out.Pagination.NextOffset != 0 {
			t.Errorf("get_thread for the %s = %+v, want the not-found envelope (nil parent, no replies, zeroed pagination)", tc.name, tc.out)
		}
	}

	blobExfiltrated, err := json.Marshal(exfiltrated)
	if err != nil {
		t.Fatalf("marshal the exfiltration attempt: %v", err)
	}
	blobMissing, err := json.Marshal(missing)
	if err != nil {
		t.Fatalf("marshal the missing-thread lookup: %v", err)
	}
	if string(blobExfiltrated) != string(blobMissing) {
		t.Errorf("get_thread %s at the disallowed thread's ts = %s, want the same response as a ts naming no thread (%s)", f.ConvA, blobExfiltrated, blobMissing)
	}
	if want := `{"parent":null,"replies":[],"pagination":{"has_more":false,"next_offset":0}}`; string(blobExfiltrated) != want {
		t.Errorf("exfiltration-attempt JSON = %s, want the stable not-found envelope %s", blobExfiltrated, want)
	}
}

// TestProfiles_GetContextDisallowedConversationZeroItems covers
// mcp-tools-FR-007's context vector in both anchor modes: through the herdr
// view, a get_context call for the disallowed ConvB returns zero items
// whether anchored by date or by around_ts — no error either way — and both
// responses are byte-identical to the same calls naming a conversation that
// does not exist. The researcher profile serves each call's data, proving
// the zero items are the herdr allowlist, not an empty day or window.
func TestProfiles_GetContextDisallowedConversationZeroItems(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")
	vResearcher := openProfileView(t, f, "researcher")

	modes := []struct {
		name     string
		in       getContextInput
		wantCtrl []string
	}{
		// Day one of ConvB holds the shared-term message and the
		// 23:59:59Z boundary message; the around-ts window centered on
		// ConvB's first message fills forward over all three top-level
		// messages.
		{"day mode", getContextInput{Conversation: f.ConvB, Date: f.Day1}, []string{f.ConvBPlainTS, f.ConvBBoundaryLateTS}},
		{"around_ts mode", getContextInput{Conversation: f.ConvB, AroundTS: f.ConvBPlainTS}, []string{f.ConvBPlainTS, f.ConvBBoundaryLateTS, f.ConvBBoundaryEarlyTS}},
	}
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			control, err := callGetContext(t, context.Background(), vResearcher, mode.in)
			if err != nil {
				t.Fatalf("control get_context for %s through the researcher view: %v", f.ConvB, err)
			}
			if got := contextItemTSs(control); !slices.Equal(got, mode.wantCtrl) {
				t.Fatalf("control context ts = %v, want %s's messages (the data the herdr view must hide)", got, f.ConvB)
			}

			disallowed, err := callGetContext(t, context.Background(), v, mode.in)
			if err != nil {
				t.Fatalf("get_context for the disallowed %s: %v, want nil (zero items is not an error)", f.ConvB, err)
			}
			missingIn := mode.in
			missingIn.Conversation = "C06NOSUCH"
			missing, err := callGetContext(t, context.Background(), v, missingIn)
			if err != nil {
				t.Fatalf("get_context for the missing C06NOSUCH: %v, want nil (a missing conversation is zero items, not an error)", err)
			}
			if len(disallowed.Messages) != 0 || len(missing.Messages) != 0 {
				t.Fatalf("context items = (%d disallowed, %d missing), want (0, 0)", len(disallowed.Messages), len(missing.Messages))
			}

			blobDisallowed, err := json.Marshal(disallowed)
			if err != nil {
				t.Fatalf("marshal the disallowed-conversation context: %v", err)
			}
			blobMissing, err := json.Marshal(missing)
			if err != nil {
				t.Fatalf("marshal the missing-conversation context: %v", err)
			}
			if string(blobDisallowed) != string(blobMissing) {
				t.Errorf("get_context for the disallowed %s = %s, want the same response as the missing conversation (%s)", f.ConvB, blobDisallowed, blobMissing)
			}
			if want := `{"messages":[],"pagination":{"has_more":false,"next_offset":0}}`; string(blobDisallowed) != want {
				t.Errorf("disallowed-conversation context JSON = %s, want the stable empty page %s", blobDisallowed, want)
			}
		})
	}
}

// TestProfiles_ListConversationsOmitsDisallowedIDs covers mcp-tools-FR-007's
// enumeration vector: through the herdr view, list_conversations returns
// exactly the allowlisted ConvA — the disallowed ConvB and ConvP are absent,
// so the enumeration equals what the fixture would render had they never
// been seeded. The full-allowlist control shows all three conversations
// exist to be omitted.
func TestProfiles_ListConversationsOmitsDisallowedIDs(t *testing.T) {
	f := SeedFixtureDB(t)
	v := openProfileView(t, f, "herdr")

	out, err := callListConversations(t, context.Background(), v)
	if err != nil {
		t.Fatalf("list_conversations through the herdr view: %v", err)
	}
	ids := make([]string, 0, len(out.Conversations))
	for _, c := range out.Conversations {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{f.ConvA}) {
		t.Errorf("herdr listing = %v, want exactly [%s] (both disallowed conversations omitted)", ids, f.ConvA)
	}
	if len(out.Conversations) == 1 && out.Conversations[0].Name != "eng" {
		t.Errorf("herdr-listed conversation = %+v, want %s's seeded row", out.Conversations[0], f.ConvA)
	}

	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	control, err := callListConversations(t, context.Background(), vAll)
	if err != nil {
		t.Fatalf("control list_conversations through the full allowlist: %v", err)
	}
	ctrlIDs := make([]string, 0, len(control.Conversations))
	for _, c := range control.Conversations {
		ctrlIDs = append(ctrlIDs, c.ID)
	}
	if want := []string{f.ConvA, f.ConvP, f.ConvB}; !slices.Equal(ctrlIDs, want) { // name-then-id order: eng, eng-paging, ops
		t.Errorf("full-allowlist listing = %v, want all three seeded conversations %v", ctrlIDs, want)
	}
}

// TestProfiles_GetUserDisallowedOnlyUserCarriesNoMembershipSignal covers
// mcp-tools-FR-007's user-lookup vector: U06GONE — the deleted user whose
// only conversation membership is the disallowed ConvB — resolves through
// the herdr view with exactly his workspace-level fields, and the response
// is byte-identical to his resolution through the researcher view (where
// ConvB is allowlisted) and through the full allowlist: the pinned
// workspace shape carries no conversation reference, membership, or
// existence signal for ConvB.
func TestProfiles_GetUserDisallowedOnlyUserCarriesNoMembershipSignal(t *testing.T) {
	f := SeedFixtureDB(t)
	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)

	views := []struct {
		name string
		v    *store.View
	}{
		{"herdr view (ConvB disallowed)", openProfileView(t, f, "herdr")},
		{"researcher view (ConvB allowlisted)", openProfileView(t, f, "researcher")},
		{"full allowlist", vAll},
	}
	want := fmt.Sprintf(`{"user":{"id":%q,"display_name":"former","real_name":"Former Member","deleted":true,"is_bot":false}}`, f.UserGone)
	for _, view := range views {
		t.Run(view.name, func(t *testing.T) {
			out, err := callGetUser(t, context.Background(), view.v, getUserInput{ID: f.UserGone})
			if err != nil {
				t.Fatalf("get_user %s through the %s: %v, want nil (a known user resolves regardless of the allowlist)", f.UserGone, view.name, err)
			}
			if out.User == nil {
				t.Fatalf("get_user %s through the %s = nil user, want the workspace-level resolution", f.UserGone, view.name)
			}
			blob, err := json.Marshal(out)
			if err != nil {
				t.Fatalf("marshal the %s resolution of %s: %v", view.name, f.UserGone, err)
			}
			if string(blob) != want {
				t.Errorf("get_user %s through the %s = %s, want the workspace-level shape %s", f.UserGone, view.name, blob, want)
			}
			if strings.Contains(string(blob), f.ConvB) {
				t.Errorf("get_user %s through the %s names %s, want no conversation reference or membership signal", f.UserGone, view.name, f.ConvB)
			}
		})
	}
}

// TestProfiles_GetUserResolvesUngatedThroughEveryProfileView covers
// mcp-tools-FR-008's un-gated rule through the profile surface: every
// seeded user resolves through the herdr, researcher, and empty profile
// views — including users whose only memberships live outside the profile's
// allowlist — with responses byte-identical to the full-allowlist
// resolution, and the unmapped author renders the same not-found envelope
// through every profile view. get_user is workspace-level; no profile
// narrows it.
func TestProfiles_GetUserResolvesUngatedThroughEveryProfileView(t *testing.T) {
	f := SeedFixtureDB(t)
	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)

	users := []struct {
		id          string
		displayName string
	}{
		{f.UserAda, "ada"},
		{f.UserGrace, "grace"},
		{f.UserGone, "former"},
		{f.UserBot, "helpbot"},
	}
	for _, profile := range []string{"herdr", "researcher", "empty"} {
		t.Run(profile+" profile", func(t *testing.T) {
			v := openProfileView(t, f, profile)
			for _, want := range users {
				out, err := callGetUser(t, context.Background(), v, getUserInput{ID: want.id})
				if err != nil {
					t.Fatalf("get_user %s through the %s profile: %v, want nil", want.id, profile, err)
				}
				if out.User == nil || out.User.DisplayName != want.displayName {
					t.Fatalf("get_user %s through the %s profile = %+v, want the workspace-level resolution (%s)", want.id, profile, out.User, want.displayName)
				}
				full, err := callGetUser(t, context.Background(), vAll, getUserInput{ID: want.id})
				if err != nil {
					t.Fatalf("get_user %s through the full allowlist: %v", want.id, err)
				}
				blobProfile, err := json.Marshal(out)
				if err != nil {
					t.Fatalf("marshal the %s-profile resolution of %s: %v", profile, want.id, err)
				}
				blobFull, err := json.Marshal(full)
				if err != nil {
					t.Fatalf("marshal the full-allowlist resolution of %s: %v", want.id, err)
				}
				if string(blobProfile) != string(blobFull) {
					t.Errorf("get_user %s through the %s profile = %s, want the full-allowlist resolution byte-for-byte (%s)", want.id, profile, blobProfile, blobFull)
				}
			}

			ghost, err := callGetUser(t, context.Background(), v, getUserInput{ID: f.UserGhost})
			if err != nil {
				t.Fatalf("get_user %s through the %s profile: %v, want nil (not found is not an error)", f.UserGhost, profile, err)
			}
			blobGhost, err := json.Marshal(ghost)
			if err != nil {
				t.Fatalf("marshal the %s-profile lookup of %s: %v", profile, f.UserGhost, err)
			}
			if want := `{"user":null}`; string(blobGhost) != want {
				t.Errorf("get_user %s through the %s profile = %s, want the stable not-found shape %s", f.UserGhost, profile, blobGhost, want)
			}
		})
	}
}
