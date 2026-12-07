package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// callGetUser drives the get_user handler directly against view — the
// per-tool contract-test pattern the transport suite documents (tool
// handlers tested against fixture Views; the protocol surface beneath them
// pinned in transport_test.go). The input carries the tool's entire argument
// surface, and the empty CallToolRequest stands in for the SDK's request
// wrapper, which the handler never reads. The no-permalinks presenter
// stands in for the dispatch closure's argument; this handler ignores it
// (a user record triggers no presentation duty).
func callGetUser(t *testing.T, ctx context.Context, view *store.View, in getUserInput) (getUserOutput, error) {
	t.Helper()
	_, out, err := handleGetUser(ctx, view, testPresenter(t, ""), &mcp.CallToolRequest{}, in)
	return out, err
}

// TestGetUser_ResolvesThroughAnyViewIncludingEmptyAllowlist covers mcp-tools
// FR-005's user-resolves-through-empty-view scenario: user metadata is
// workspace-level (design decision 10), so every seeded user resolves
// through the empty fail-closed allowlist — the view that lists no
// conversations and finds no messages — carrying the full metadata row
// FR-005 names, and resolves identically through a conversation-scoped
// view. The deleted and bot users are members of no allowlisted
// conversation, so their resolution through the ConvA view also pins that
// workspace-level scope is wider than any conversation membership.
func TestGetUser_ResolvesThroughAnyViewIncludingEmptyAllowlist(t *testing.T) {
	f := SeedFixtureDB(t)
	_, vNone := f.OpenView(t)
	_, vA := f.OpenView(t, f.ConvA)

	cases := []struct {
		name        string
		id          string
		displayName string
		realName    string
		deleted     bool
		isBot       bool
	}{
		{"human user", f.UserAda, "ada", "Ada Lovelace", false, false},
		{"second human user", f.UserGrace, "grace", "Grace Hopper", false, false},
		{"deleted user", f.UserGone, "former", "Former Member", true, false},
		{"bot user", f.UserBot, "helpbot", "HelpBot", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, view := range []struct {
				name string
				v    *store.View
			}{
				{"empty allowlist", vNone},
				{"ConvA-scoped allowlist", vA},
			} {
				out, err := callGetUser(t, context.Background(), view.v, getUserInput{ID: tc.id})
				if err != nil {
					t.Fatalf("get_user %s through the %s: %v, want nil", tc.id, view.name, err)
				}
				if out.User == nil {
					t.Fatalf("get_user %s through the %s = nil user, want the workspace-level resolution", tc.id, view.name)
				}
				got := out.User
				if got.ID != tc.id || got.DisplayName != tc.displayName || got.RealName != tc.realName || got.Deleted != tc.deleted || got.IsBot != tc.isBot {
					t.Errorf("get_user %s through the %s = (%s, %q, %q, deleted=%t, is_bot=%t), want (%s, %q, %q, deleted=%t, is_bot=%t)",
						tc.id, view.name, got.ID, got.DisplayName, got.RealName, got.Deleted, got.IsBot,
						tc.id, tc.displayName, tc.realName, tc.deleted, tc.isBot)
				}
			}
		})
	}
}

// TestGetUser_UnknownUserIsNotFound covers mcp-tools FR-005's unknown-user
// scenario together with FR-006's zero-rows-is-not-an-error rule: the
// fixture's unmapped author id — U99NOPE1, the id the scenario itself names
// — renders the not-found envelope through any view: a nil user, no error,
// and JSON that marshals to exactly the stable not-found shape {"user":null}.
func TestGetUser_UnknownUserIsNotFound(t *testing.T) {
	f := SeedFixtureDB(t)

	for _, view := range []struct {
		name string
		open func() *store.View
	}{
		{"ConvA-scoped allowlist", func() *store.View { _, v := f.OpenView(t, f.ConvA); return v }},
		{"empty allowlist", func() *store.View { _, v := f.OpenView(t); return v }},
	} {
		t.Run(view.name, func(t *testing.T) {
			out, err := callGetUser(t, context.Background(), view.open(), getUserInput{ID: f.UserGhost})
			if err != nil {
				t.Fatalf("get_user %s: %v, want nil (not found is not an error)", f.UserGhost, err)
			}
			if out.User != nil {
				t.Fatalf("get_user %s = %+v, want nil (the ghost author has no users row)", f.UserGhost, out.User)
			}
			blob, err := json.Marshal(out)
			if err != nil {
				t.Fatalf("marshal not-found output: %v", err)
			}
			if want := `{"user":null}`; string(blob) != want {
				t.Errorf("not-found JSON = %s, want the stable not-found shape %s", blob, want)
			}
		})
	}
}

// TestGetUser_RejectsInvalidArguments covers mcp-tools FR-005's
// malformed-user-id scenario and FR-006's validate-before-query rule for
// this tool, proven against a closed store — whose failure text a validation
// error cannot carry — so no SQL ran for any rejected input: an empty,
// lowercase, path-shaped, or SQL-injection-shaped id all fail with a
// validation error naming the invalid id and the operation. The id is a
// required argument, so the empty string fails the charset check rather
// than meaning "no filter".
func TestGetUser_RejectsInvalidArguments(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	cases := []struct {
		name string
		id   string
	}{
		{"empty id", ""},
		{"lowercase id", "u06ada"},
		{"path-shaped id", "../etc/passwd"},
		{"injection-shaped id", "x' OR '1'='1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callGetUser(t, context.Background(), v, getUserInput{ID: tc.id})
			if err == nil {
				t.Fatalf("argument rejected by validation = nil error, want the validation failure")
			}
			if !strings.Contains(err.Error(), tc.id) {
				t.Errorf("error %q does not name the invalid id %q", err.Error(), tc.id)
			}
			if !strings.Contains(err.Error(), "does not match") {
				t.Errorf("error %q does not name the charset rule", err.Error())
			}
			if !strings.Contains(err.Error(), getUserToolName) {
				t.Errorf("error %q does not name the %s operation", err.Error(), getUserToolName)
			}
			if strings.Contains(err.Error(), "store is closed") {
				t.Errorf("error %q is the store's closed-handle failure, want validation to precede any SQL", err.Error())
			}
		})
	}
}

// TestGetUser_StoreErrorSurfacesAsToolError covers mcp-tools FR-006's
// store-error scenario for this tool: a database closed since the view was
// constructed surfaces as a tool error naming the operation and wrapping
// the store's closed-handle reason — never a panic.
func TestGetUser_StoreErrorSurfacesAsToolError(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	_, err := callGetUser(t, context.Background(), v, getUserInput{ID: f.UserAda})
	if err == nil {
		t.Fatal("get_user against a closed store = nil error, want the store's closed-handle failure")
	}
	if !strings.Contains(err.Error(), getUserToolName) {
		t.Errorf("error %q does not name the %s operation", err.Error(), getUserToolName)
	}
	if !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("error %q does not carry the store's closed-handle reason", err.Error())
	}
}

// TestGetUser_RespectsContextCancellation pins the cancellation half of the
// dispatch contract transport.go's ToolHandler documents: a handler entered
// under an already-cancelled context returns the context error naming the
// operation instead of running the query.
func TestGetUser_RespectsContextCancellation(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := callGetUser(t, ctx, v, getUserInput{ID: f.UserAda})
	if err == nil {
		t.Fatal("get_user under a cancelled context = nil error, want the context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled in the chain", err)
	}
	if !strings.Contains(err.Error(), getUserToolName) {
		t.Errorf("error %q does not name the %s operation", err.Error(), getUserToolName)
	}
}

// TestGetUser_ResponseShapeIsStableJSON pins the tool's wire shape
// (mcp-presentation FR-005's stable-shape rule through mcp-tools FR-005):
// the resolved user carries exactly the id and the four metadata fields
// FR-005 names, in the tool-file-local presentedUser projection — no raw
// store row, no message-presentation fields, no permalink. The deleted
// user's row exercises the deleted flag as JSON truth. The not-found shape
// is pinned in TestGetUser_UnknownUserIsNotFound.
func TestGetUser_ResponseShapeIsStableJSON(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	out, err := callGetUser(t, context.Background(), v, getUserInput{ID: f.UserGone})
	if err != nil {
		t.Fatalf("get_user %s: %v", f.UserGone, err)
	}
	blob, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	want := fmt.Sprintf(`{"user":{"id":%q,"display_name":"former","real_name":"Former Member","deleted":true,"is_bot":false}}`, f.UserGone)
	if string(blob) != want {
		t.Errorf("user output JSON =\n%s\nwant\n%s", blob, want)
	}
}

// TestGetUser_SanitizesHostileNames covers the trust-boundary rule
// mcp-untrusted-content FR-001 extends to author display_name/real_name
// wherever rendered — the same gap the review council's
// conversation-name finding closed on list_conversations: both of
// get_user's name fields are Slack-authored untrusted content, so the
// handler renders them through sanitizeUntrustedString — sanitized
// identically to message text, never delimited. Hostile names seeded
// through the real write path come back with every blocked codepoint
// removed, the invalid byte replaced with one U+FFFD, and valid UTF-8;
// the flags pass through untouched; and names whose every codepoint the
// blocklist removes render as the empty string, because this surface
// carries no degrade-to-ID convention — the id field beside them is the
// stable identifier (the message author block's degrade is its own
// surface's not-found convention, which get_user does not share).
func TestGetUser_SanitizesHostileNames(t *testing.T) {
	f := SeedFixtureDB(t)

	// Seed the hostile rows through the real write path so the hostile
	// bytes round-trip exactly what production writes produce — the same
	// discipline seedUntrustedPayloads follows for message payloads.
	s, err := store.Open(f.DBPath)
	if err != nil {
		t.Fatalf("open %s writable to seed hostile names: %v", f.DBPath, err)
	}
	const (
		hostileUserID = "U06HOST"
		emptiedUserID = "U06EMPT"
	)
	hostileDisplay := "ev\x00\x01\u202E\u200B\xffil\x7F"
	hostileReal := "Per\u202Eson\u200BName"
	if err := s.PutUsers([]store.User{
		{ID: hostileUserID, DisplayName: hostileDisplay, RealName: hostileReal},
		{ID: emptiedUserID, DisplayName: "\u200B\u202E", RealName: "\x00\x01"},
	}); err != nil {
		t.Fatalf("store hostile-named users: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close after seeding hostile names: %v", err)
	}

	_, v := f.OpenView(t, f.ConvA)
	out, err := callGetUser(t, context.Background(), v, getUserInput{ID: hostileUserID})
	if err != nil {
		t.Fatalf("get_user %s: %v", hostileUserID, err)
	}
	if out.User == nil {
		t.Fatalf("get_user %s = nil user, want the seeded hostile-named user", hostileUserID)
	}
	if got, want := out.User.DisplayName, "ev\uFFFDil"; got != want {
		t.Errorf("hostile display name = %q, want %q (blocked codepoints removed, invalid byte replaced with one U+FFFD)", got, want)
	}
	if got, want := out.User.DisplayName, sanitizeUntrustedString(hostileDisplay); got != want {
		t.Errorf("hostile display name = %q, want the name rendered through sanitizeUntrustedString (%q)", got, want)
	}
	if got, want := out.User.RealName, "PersonName"; got != want {
		t.Errorf("hostile real name = %q, want %q with the bidi override and zero-width space removed", got, want)
	}
	if out.User.Deleted || out.User.IsBot {
		t.Errorf("flags = (deleted=%t, is_bot=%t), want both false — sanitization touches only the name fields", out.User.Deleted, out.User.IsBot)
	}

	emptied, err := callGetUser(t, context.Background(), v, getUserInput{ID: emptiedUserID})
	if err != nil {
		t.Fatalf("get_user %s: %v", emptiedUserID, err)
	}
	if emptied.User == nil {
		t.Fatalf("get_user %s = nil user, want the seeded all-blocked-name user", emptiedUserID)
	}
	if emptied.User.DisplayName != "" || emptied.User.RealName != "" {
		t.Errorf("all-blocked names = (%q, %q), want both empty (no degrade-to-ID convention on this surface)", emptied.User.DisplayName, emptied.User.RealName)
	}

	for _, user := range []*presentedUser{out.User, emptied.User} {
		if !utf8.ValidString(user.DisplayName) || !utf8.ValidString(user.RealName) {
			t.Errorf("user %s names (%q, %q) are not valid UTF-8", user.ID, user.DisplayName, user.RealName)
		}
		// Presented names are fixed points of the shared normalization:
		// any blocked codepoint still present would change under a second
		// pass, so idempotence is the no-blocked-codepoint assertion.
		if sanitize.Sanitize(user.DisplayName+user.RealName) != user.DisplayName+user.RealName {
			t.Errorf("user %s names (%q, %q) still carry content the normalization would change", user.ID, user.DisplayName, user.RealName)
		}
	}
}

// TestGetUser_RegisteredWithRequiredArgumentAndUngated pins mcp-tools
// FR-005's required-argument and not-allowlist-gated rules at the protocol
// level, through the real init registration: the served tools/list entry for
// get_user carries an object input schema whose required list is exactly
// [id] with the property declared, a call missing the id is rejected as a
// tool error by schema validation before the handler runs, and — the
// property that separates get_user from every content tool — a server
// constructed with no allowlist at all (the empty fail-closed declaration,
// under which list_conversations returns zero conversations) still resolves
// a known user. Orderly termination — the client disconnect ends serving
// with nil — pins mcp-server FR-005's exit-0 contract.
func TestGetUser_RegisteredWithRequiredArgumentAndUngated(t *testing.T) {
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	// No AllowlistFlag and no MCPAccessConfig: New's empty fail-closed
	// allowlist (mcp-server FR-003) — the view no content tool reads
	// through.
	server, err := New(Options{
		Config: config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (fixture database is openable read-only)", err)
	}

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	list, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v, want nil", err)
	}
	var listed *mcp.Tool
	for _, tool := range list.Tools {
		if tool.Name == getUserToolName {
			listed = tool
			break
		}
	}
	if listed == nil {
		t.Fatalf("ListTools() missing %q; got %v", getUserToolName, toolNames(list.Tools))
	}
	schema, ok := listed.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("input schema of %q is %T, want map[string]any", getUserToolName, listed.InputSchema)
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 1 {
		t.Fatalf("input schema required = %v, want exactly [id]", schema["required"])
	}
	if name, isString := required[0].(string); !isString || name != "id" {
		t.Errorf("input schema required = %v, want [id]", schema["required"])
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("input schema properties = %T, want map[string]any", schema["properties"])
	}
	if _, declared := properties["id"]; !declared {
		t.Errorf("input schema properties missing %q (declared %v)", "id", properties)
	}

	// A call missing the id never reaches the handler: the SDK's schema
	// validation rejects it as a tool error (IsError), not a protocol
	// error.
	resMissing, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getUserToolName, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool() missing id error = %v, want nil (the rejection is a tool error, not a protocol error)", err)
	}
	if !resMissing.IsError {
		t.Fatalf("CallTool() missing id IsError = false, want true (schema validation rejects the missing argument)")
	}

	// The empty-allowlist contrast an agent observes: list_conversations
	// reads nothing through this server's fail-closed view while get_user
	// resolves a known user through the same view — design decision 10's
	// workspace-level rule.
	resList, err := client.CallTool(ctx, &mcp.CallToolParams{Name: listConversationsToolName, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool() list_conversations error = %v, want nil", err)
	}
	if resList.IsError {
		t.Fatalf("CallTool() list_conversations IsError = true, want false; error text %q", firstText(t, resList))
	}
	var listedConversations listConversationsOutput
	if err := json.Unmarshal([]byte(firstText(t, resList)), &listedConversations); err != nil {
		t.Fatalf("unmarshal list_conversations output %q: %v", firstText(t, resList), err)
	}
	if len(listedConversations.Conversations) != 0 {
		t.Errorf("list_conversations through the empty allowlist = %d conversations, want 0", len(listedConversations.Conversations))
	}

	// The user resolves through that same fail-closed view.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: getUserToolName, Arguments: map[string]any{"id": fixture.UserAda}})
	if err != nil {
		t.Fatalf("CallTool() error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool() IsError = true, want false; error text %q", firstText(t, res))
	}
	var out getUserOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal tool output %q: %v", firstText(t, res), err)
	}
	if out.User == nil {
		t.Fatalf("served get_user %s = nil user, want the workspace-level resolution through the empty allowlist", fixture.UserAda)
	}
	if out.User.ID != fixture.UserAda || out.User.DisplayName != "ada" || out.User.RealName != "Ada Lovelace" || out.User.Deleted || out.User.IsBot {
		t.Errorf("served get_user %s = %+v, want ada / Ada Lovelace / not deleted / not bot", fixture.UserAda, out.User)
	}

	// Orderly termination: the client disconnect ends serving with nil.
	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}
}
