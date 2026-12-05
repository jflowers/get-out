package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/models"
)

// mustEntitiesView constructs a view over the seeded fixture store, failing
// the test on a construction error — a malformed allowlist here is a bug in
// the test, never fixture state.
func mustEntitiesView(t *testing.T, f *Fixture, allowlist ...string) *View {
	t.Helper()
	v, err := f.Store.View(allowlist)
	if err != nil {
		t.Fatalf("construct view over %v: %v", allowlist, err)
	}
	return v
}

// conversationIDs collects a listing's conversation IDs in listing order.
func conversationIDs(conversations []Conversation) []string {
	ids := make([]string, len(conversations))
	for i, conversation := range conversations {
		ids[i] = conversation.ID
	}
	return ids
}

// sameConversation reports whether two conversations carry the same id,
// name, type, and member list — the field-by-field equality Conversation
// needs because its Members slice is not comparable with ==.
func sameConversation(a, b Conversation) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Type == b.Type && slices.Equal(a.Members, b.Members)
}

// mustListConversations runs one listing, failing the test on any error, so
// every successful-listing scenario doubles as a no-error assertion (TC-009).
func mustListConversations(t *testing.T, v *View) []Conversation {
	t.Helper()
	conversations, err := v.ListConversations()
	if err != nil {
		t.Fatalf("list conversations: %v", err)
	}
	return conversations
}

// TestGetUser_RoundTripsAllFields covers store-queries FR-006's round-trip
// scenario: each seeded user — a human, a second human, a deleted user, and
// a bot — returns its display name, real name, deleted, and is_bot exactly.
func TestGetUser_RoundTripsAllFields(t *testing.T) {
	f := SeedFixture(t)
	v := mustEntitiesView(t, f, f.ConvA)

	cases := []struct {
		name        string
		id          string
		displayName string
		realName    string
		deleted     bool
		isBot       bool
	}{
		{"a human user", f.UserAlice, "alice", "Alice Ames", false, false},
		{"a second human user", f.UserBob, "bob", "Bob Bly", false, false},
		{"a deleted user", f.UserGone, "former", "Former Member", true, false},
		{"a bot user", f.UserBot, "helpbot", "HelpBot", false, true},
	}
	for _, tc := range cases {
		user, err := v.GetUser(tc.id)
		if err != nil {
			t.Fatalf("%s: get user %s errored %v, want nil", tc.name, tc.id, err)
		}
		if user == nil {
			t.Fatalf("%s: get user %s returned not found, want the seeded user", tc.name, tc.id)
		}
		if user.ID != tc.id {
			t.Errorf("%s: user ID %s, want %s", tc.name, user.ID, tc.id)
		}
		if user.DisplayName != tc.displayName {
			t.Errorf("%s: display name %q, want %q", tc.name, user.DisplayName, tc.displayName)
		}
		if user.RealName != tc.realName {
			t.Errorf("%s: real name %q, want %q", tc.name, user.RealName, tc.realName)
		}
		if user.Deleted != tc.deleted {
			t.Errorf("%s: deleted = %v, want %v", tc.name, user.Deleted, tc.deleted)
		}
		if user.IsBot != tc.isBot {
			t.Errorf("%s: is_bot = %v, want %v", tc.name, user.IsBot, tc.isBot)
		}
	}
}

// TestGetUser_IsWorkspaceLevelNotAllowlistGated covers design decision 10:
// user records are workspace-level metadata already scoped by collection, so
// a user resolves through a view that may read no conversation at all — an
// empty allowlist and an allowlist excluding the user's conversations both
// still find her.
func TestGetUser_IsWorkspaceLevelNotAllowlistGated(t *testing.T) {
	f := SeedFixture(t)

	// Alice belongs to eng and eng-bulk; the ops-only view authorizes
	// neither of her conversations.
	views := map[string]*View{
		"an empty allowlist":                      mustEntitiesView(t, f),
		"a view without the user's conversations": mustEntitiesView(t, f, f.ConvB),
	}
	for name, v := range views {
		user, err := v.GetUser(f.UserAlice)
		if err != nil {
			t.Fatalf("%s: get user %s errored %v, want nil", name, f.UserAlice, err)
		}
		if user == nil {
			t.Fatalf("%s: get user %s returned not found, want the workspace-level user", name, f.UserAlice)
		}
		if user.DisplayName != "alice" || user.RealName != "Alice Ames" {
			t.Errorf("%s: user = %+v, want Alice Ames under display name alice", name, user)
		}
	}
}

// TestGetUser_UnknownUserIsNotFound covers FR-006's not-found scenario: an
// ID with no stored user returns the not-found pair, a nil User with a nil
// error.
func TestGetUser_UnknownUserIsNotFound(t *testing.T) {
	f := SeedFixture(t)
	v := mustEntitiesView(t, f, f.ConvA)

	user, err := v.GetUser("U06NOBODY")
	if err != nil {
		t.Errorf("get unknown user errored %v, want the nil error of not found", err)
	}
	if user != nil {
		t.Errorf("get unknown user returned %+v, want the nil user of not found", user)
	}
}

// TestGetUser_MalformedIDIsRejected covers store-access FR-004 through the
// user path: GetUser's user ID is a required argument, so an empty or
// malformed value fails validation before any SQL runs, naming the charset.
func TestGetUser_MalformedIDIsRejected(t *testing.T) {
	f := SeedFixture(t)
	v := mustEntitiesView(t, f, f.ConvA)

	for _, id := range []string{"", "../raw", "u06lower"} {
		user, err := v.GetUser(id)
		if err == nil || !strings.Contains(err.Error(), idCharset) {
			t.Errorf("get user %q errored %v, want a validation error naming %s", id, err, idCharset)
		}
		if user != nil {
			t.Errorf("get user %q returned %+v, want nil", id, user)
		}
	}
}

// TestListConversations_ScopedToAllowlist covers FR-007's scoping scenario:
// with eng, ops, and eng-bulk stored and a view allowlisting eng and
// eng-bulk, exactly those two return, each with its full metadata.
func TestListConversations_ScopedToAllowlist(t *testing.T) {
	f := SeedFixture(t)
	v := mustEntitiesView(t, f, f.ConvA, f.ConvC)

	conversations := mustListConversations(t, v)
	want := []Conversation{
		{ID: f.ConvA, Name: "eng", Type: models.ConversationTypeChannel, Members: []string{f.UserAlice, f.UserBob}},
		{ID: f.ConvC, Name: "eng-bulk", Type: models.ConversationTypeChannel, Members: []string{f.UserAlice, f.UserBot}},
	}
	if len(conversations) != len(want) {
		t.Fatalf("listing = %v, want exactly %v", conversationIDs(conversations), conversationIDs(want))
	}
	for i := range want {
		if !sameConversation(conversations[i], want[i]) {
			t.Errorf("listing entry %d = %+v, want %+v with its metadata", i, conversations[i], want[i])
		}
	}
}

// TestListConversations_IdenticalDataListsIdentically covers FR-007's
// determinism scenario and FR-010: two stores seeded with identical data in
// identical order, listed through allowlists given in different orders,
// produce the same listing in the same order — name then id, never the
// allowlist's order.
func TestListConversations_IdenticalDataListsIdentically(t *testing.T) {
	first := SeedFixture(t)
	second := SeedFixture(t)

	firstListing := mustListConversations(t, mustEntitiesView(t, first, first.ConvA, first.ConvB, first.ConvC))
	secondListing := mustListConversations(t, mustEntitiesView(t, second, second.ConvC, second.ConvB, second.ConvA))

	if !slices.EqualFunc(firstListing, secondListing, sameConversation) {
		t.Errorf("listings diverge: %+v vs %+v, want identical content and order", firstListing, secondListing)
	}
	// eng sorts before eng-bulk, which sorts before ops — name order, not
	// allowlist or seed order.
	want := []string{first.ConvA, first.ConvC, first.ConvB}
	if got := conversationIDs(firstListing); !slices.Equal(got, want) {
		t.Errorf("listed conversation IDs = %v, want %v in name-then-id order", got, want)
	}
}

// TestListConversations_OrdersByNameThenID pins the id tie-break of FR-007's
// ordering: two conversations sharing a name list by id, so identical data
// yields an identical listing even under a name collision.
func TestListConversations_OrdersByNameThenID(t *testing.T) {
	f := SeedFixture(t)
	same := []Conversation{
		{ID: "C06SAME2", Name: "twin", Type: models.ConversationTypeChannel, Members: []string{f.UserAlice}},
		{ID: "C06SAME1", Name: "twin", Type: models.ConversationTypePrivateChannel, Members: []string{f.UserBob}},
	}
	if err := f.Store.PutConversations(same); err != nil {
		t.Fatalf("store same-name conversations: %v", err)
	}

	v := mustEntitiesView(t, f, "C06SAME2", "C06SAME1")
	conversations := mustListConversations(t, v)

	want := []string{"C06SAME1", "C06SAME2"}
	if got := conversationIDs(conversations); !slices.Equal(got, want) {
		t.Errorf("listed conversation IDs = %v, want %v: the id tie-break must order same-named conversations", got, want)
	}
	for i, conversation := range conversations {
		if conversation.Name != "twin" {
			t.Errorf("listing entry %d name %q, want the shared name twin", i, conversation.Name)
		}
	}
}

// TestListConversations_EmptyAllowlistListsNothing covers the fail-closed
// listing (store-access FR-002): a view authorized to read nothing lists
// zero conversations without error.
func TestListConversations_EmptyAllowlistListsNothing(t *testing.T) {
	f := SeedFixture(t)
	v := mustEntitiesView(t, f)

	conversations, err := v.ListConversations()
	if err != nil {
		t.Fatalf("list conversations through an empty allowlist errored %v, want nil", err)
	}
	if len(conversations) != 0 {
		t.Errorf("empty-allowlist listing = %v, want none", conversationIDs(conversations))
	}
}
