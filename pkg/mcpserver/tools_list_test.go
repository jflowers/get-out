package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// callListConversations drives the list_conversations handler directly
// against view — the per-tool contract-test pattern the transport suite
// documents (tool handlers tested against fixture Views; the protocol
// surface beneath them pinned in transport_test.go). The zero input is the
// tool's entire argument surface (mcp-tools FR-001: no required
// parameters), and the empty CallToolRequest stands in for the SDK's
// request wrapper, which the handler never reads. The no-permalinks
// presenter stands in for the dispatch closure's argument; this handler
// ignores it (a conversation row triggers no presentation duty).
func callListConversations(t *testing.T, ctx context.Context, view *store.View) (listConversationsOutput, error) {
	t.Helper()
	_, out, err := handleListConversations(ctx, view, testPresenter(t, ""), &mcp.CallToolRequest{}, listConversationsInput{})
	return out, err
}

// TestListConversations_ListsAllowlistedConversations covers mcp-tools
// FR-001's first scenario and its ordering rule: through the full
// allowlist the tool returns all three fixture conversations in the store
// contract's deterministic name-then-id order — "eng" before "eng-paging"
// before "ops" — each carrying exactly id, name, type, and members; through
// the scoped [A, B] allowlist it returns A and B, and the third
// conversation never appears.
func TestListConversations_ListsAllowlistedConversations(t *testing.T) {
	f := SeedFixtureDB(t)

	_, vAll := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	outAll, err := callListConversations(t, context.Background(), vAll)
	if err != nil {
		t.Fatalf("list_conversations through the full allowlist: %v", err)
	}
	wantAll := []presentedConversation{
		{ID: f.ConvA, Name: "eng", Type: models.ConversationTypeChannel, Members: []string{f.UserAda, f.UserGrace}},
		{ID: f.ConvP, Name: "eng-paging", Type: models.ConversationTypeChannel, Members: []string{f.UserAda}},
		{ID: f.ConvB, Name: "ops", Type: models.ConversationTypePrivateChannel, Members: []string{f.UserGrace, f.UserGone}},
	}
	if len(outAll.Conversations) != len(wantAll) {
		t.Fatalf("full-allowlist listing = %d conversations, want %d", len(outAll.Conversations), len(wantAll))
	}
	for i, want := range wantAll {
		got := outAll.Conversations[i]
		if got.ID != want.ID || got.Name != want.Name || got.Type != want.Type || !slices.Equal(got.Members, want.Members) {
			t.Errorf("full-allowlist conversation %d = %+v, want %+v (name-then-id order: eng, eng-paging, ops)", i, got, want)
		}
	}

	// The scenario's literal shape: allowlist [A, B] over conversations
	// A, B, C — the tool returns A and B, and MUST NOT return C.
	_, vScoped := f.OpenView(t, f.ConvA, f.ConvB)
	outScoped, err := callListConversations(t, context.Background(), vScoped)
	if err != nil {
		t.Fatalf("list_conversations through the [%s, %s] allowlist: %v", f.ConvA, f.ConvB, err)
	}
	if len(outScoped.Conversations) != 2 {
		t.Fatalf("scoped listing = %d conversations, want 2 (exactly the allowlisted pair)", len(outScoped.Conversations))
	}
	for i, wantID := range []string{f.ConvA, f.ConvB} {
		if outScoped.Conversations[i].ID != wantID {
			t.Errorf("scoped conversation %d = %s, want %s (name order)", i, outScoped.Conversations[i].ID, wantID)
		}
	}
	for _, conversation := range outScoped.Conversations {
		if conversation.ID == f.ConvP {
			t.Errorf("scoped listing carries the non-allowlisted %s, want it absent", f.ConvP)
		}
	}
}

// TestListConversations_EmptyAllowlistListsNothing covers mcp-tools
// FR-001's second scenario: through the empty allowlist the tool succeeds
// with zero conversations — fail-closed, never an error — and the response
// still carries an empty array, not null.
func TestListConversations_EmptyAllowlistListsNothing(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t)

	out, err := callListConversations(t, context.Background(), v)
	if err != nil {
		t.Fatalf("list_conversations through the empty allowlist: %v, want nil (zero conversations is not an error)", err)
	}
	if len(out.Conversations) != 0 {
		t.Errorf("empty-allowlist listing = %d conversations, want 0", len(out.Conversations))
	}
	if out.Conversations == nil {
		t.Errorf("empty-allowlist conversations = nil, want an empty array (stable shape, not null)")
	}
	blob, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal empty-allowlist output: %v", err)
	}
	if string(blob) != `{"conversations":[]}` {
		t.Errorf("empty-allowlist output JSON = %s, want %s", blob, `{"conversations":[]}`)
	}
}

// TestListConversations_ResponseShapeIsStableJSON pins the tool's wire
// shape (mcp-presentation FR-005: structured JSON with a stable shape, the
// same shape the contract tests assert): one conversations array whose
// entries carry exactly id, name, type, and members, with both array
// levels rendered as arrays.
func TestListConversations_ResponseShapeIsStableJSON(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA, f.ConvB)

	out, err := callListConversations(t, context.Background(), v)
	if err != nil {
		t.Fatalf("list_conversations through the [%s, %s] allowlist: %v", f.ConvA, f.ConvB, err)
	}
	blob, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	want := fmt.Sprintf(
		`{"conversations":[{"id":%q,"name":"eng","type":"channel","members":[%q,%q]},{"id":%q,"name":"ops","type":"private_channel","members":[%q,%q]}]}`,
		f.ConvA, f.UserAda, f.UserGrace, f.ConvB, f.UserGrace, f.UserGone,
	)
	if string(blob) != want {
		t.Errorf("scoped listing JSON =\n%s\nwant\n%s", blob, want)
	}
}

// TestPresentConversations_NormalizesNilArrays covers the conversion's
// trust-boundary normalization as a pure-function unit: a row whose
// members decoded to nil — a hand-written or foreign-built database could
// carry a null members column, even though this store's write path always
// writes an array — still renders as an empty JSON array, and populated
// members pass through unchanged.
func TestPresentConversations_NormalizesNilArrays(t *testing.T) {
	listed := presentConversations([]store.Conversation{
		{ID: "C06NIL1", Name: "nil-members", Type: models.ConversationTypeDM},
		{ID: "C06SOME", Name: "some-members", Type: models.ConversationTypeChannel, Members: []string{fixtureUserAda}},
	})
	if len(listed) != 2 {
		t.Fatalf("presentConversations = %d entries, want 2", len(listed))
	}
	if listed[0].Members == nil {
		t.Errorf("nil members normalized to nil, want an empty array (stable shape)")
	}
	blob, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("marshal presented conversations: %v", err)
	}
	want := fmt.Sprintf(
		`[{"id":"C06NIL1","name":"nil-members","type":"dm","members":[]},{"id":"C06SOME","name":"some-members","type":"channel","members":[%q]}]`,
		fixtureUserAda,
	)
	if string(blob) != want {
		t.Errorf("presented conversations JSON =\n%s\nwant\n%s", blob, want)
	}
}

// TestListConversations_SanitizesHostileConversationNames covers the
// trust-boundary rule mcp-untrusted-content FR-001 extends to every
// Slack-authored presentation field, which the review council found
// missing on this surface: the conversation name is untrusted content, so
// presentConversations renders it through sanitizeUntrustedString —
// sanitized identically to message text, never delimited. A hostile name
// seeded through the real write path — blocked control bytes, a bidi
// override, a zero-width space, an invalid UTF-8 byte, DEL — comes back
// with every blocked codepoint removed, the invalid byte replaced with
// one U+FFFD, and valid UTF-8, exactly matching sanitizeUntrustedString's
// output for the raw name; a clean name passes through unchanged; and a
// name whose every codepoint the blocklist removes renders as the empty
// string, because this surface carries no degrade-to-ID convention — the
// id field beside it is the stable identifier.
func TestListConversations_SanitizesHostileConversationNames(t *testing.T) {
	f := SeedFixtureDB(t)

	// Seed the hostile rows through the real write path so the hostile
	// bytes round-trip exactly what production writes produce — the same
	// discipline seedUntrustedPayloads follows for message payloads.
	s, err := store.Open(f.DBPath)
	if err != nil {
		t.Fatalf("open %s writable to seed hostile names: %v", f.DBPath, err)
	}
	const (
		hostileID = "C06HOSTL"
		emptiedID = "C06EMPT"
	)
	hostileName := "evil\x00\x01\u202E\u200B\xffchannel\x7F"
	if err := s.PutConversations([]store.Conversation{
		{ID: hostileID, Name: hostileName, Type: models.ConversationTypeChannel, Members: []string{f.UserAda}},
		{ID: emptiedID, Name: "\u200B\u202E\x00", Type: models.ConversationTypeChannel, Members: []string{f.UserAda}},
	}); err != nil {
		t.Fatalf("store hostile-named conversations: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close after seeding hostile names: %v", err)
	}

	_, v := f.OpenView(t, f.ConvA, hostileID, emptiedID)
	out, err := callListConversations(t, context.Background(), v)
	if err != nil {
		t.Fatalf("list_conversations over hostile-named conversations: %v", err)
	}
	if len(out.Conversations) != 3 {
		t.Fatalf("listing = %d conversations, want 3 (exactly the allowlisted set)", len(out.Conversations))
	}

	names := make(map[string]string, len(out.Conversations))
	for _, conversation := range out.Conversations {
		names[conversation.ID] = conversation.Name
	}
	if got, want := names[hostileID], "evil\uFFFDchannel"; got != want {
		t.Errorf("hostile name = %q, want %q (blocked codepoints removed, invalid byte replaced with one U+FFFD)", got, want)
	}
	if got, want := names[hostileID], sanitizeUntrustedString(hostileName); got != want {
		t.Errorf("hostile name = %q, want the name rendered through sanitizeUntrustedString (%q)", got, want)
	}
	if got := names[emptiedID]; got != "" {
		t.Errorf("all-blocked name = %q, want the empty string (no degrade-to-ID convention on this surface)", got)
	}
	if got := names[f.ConvA]; got != "eng" {
		t.Errorf("clean name = %q, want %q passing through unchanged", got, "eng")
	}
	for _, conversation := range out.Conversations {
		if !utf8.ValidString(conversation.Name) {
			t.Errorf("conversation %s name %q is not valid UTF-8", conversation.ID, conversation.Name)
		}
		// A presented name is a fixed point of the shared normalization:
		// any blocked codepoint still present would change under a second
		// pass, so idempotence is the no-blocked-codepoint assertion.
		if sanitize.Sanitize(conversation.Name) != conversation.Name {
			t.Errorf("conversation %s name %q still carries content the normalization would change", conversation.ID, conversation.Name)
		}
	}
}

// TestListConversations_StoreErrorSurfacesAsToolError covers mcp-tools
// FR-006's store-error scenario for this tool: a database closed since the
// view was constructed surfaces as a tool error naming the operation — the
// tool wrapping the store's own closed-handle reason — never a panic.
func TestListConversations_StoreErrorSurfacesAsToolError(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	_, err := callListConversations(t, context.Background(), v)
	if err == nil {
		t.Fatal("list_conversations against a closed store = nil error, want the store's closed-handle failure")
	}
	if !strings.Contains(err.Error(), listConversationsToolName) {
		t.Errorf("error %q does not name the %s operation", err.Error(), listConversationsToolName)
	}
	if !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("error %q does not carry the store's closed-handle reason", err.Error())
	}
}

// TestListConversations_RespectsContextCancellation pins the cancellation
// half of the dispatch contract transport.go's ToolHandler documents: a
// handler entered under an already-cancelled context returns the context
// error naming the operation instead of running the query.
func TestListConversations_RespectsContextCancellation(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvA)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := callListConversations(t, ctx, v)
	if err == nil {
		t.Fatal("list_conversations under a cancelled context = nil error, want the context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled in the chain", err)
	}
	if !strings.Contains(err.Error(), listConversationsToolName) {
		t.Errorf("error %q does not name the %s operation", err.Error(), listConversationsToolName)
	}
}

// TestListConversations_RegisteredWithNoRequiredParameters pins mcp-tools
// FR-001's "MUST accept no required parameters" at the protocol level,
// through the real init registration: the served tools/list entry for
// list_conversations carries an object input schema with no properties and
// no required list, and a call with empty arguments succeeds and returns
// the allowlisted conversations.
func TestListConversations_RegisteredWithNoRequiredParameters(t *testing.T) {
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixture.ConvA + "," + fixture.ConvB,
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
		if tool.Name == listConversationsToolName {
			listed = tool
			break
		}
	}
	if listed == nil {
		t.Fatalf("ListTools() missing %q; got %v", listConversationsToolName, toolNames(list.Tools))
	}
	schema, ok := listed.InputSchema.(map[string]any)
	if !ok {
		t.Fatalf("input schema of %q is %T, want map[string]any", listConversationsToolName, listed.InputSchema)
	}
	if required, ok := schema["required"].([]any); ok && len(required) != 0 {
		t.Errorf("input schema requires %v, want no required parameters", required)
	}
	if properties, ok := schema["properties"].(map[string]any); ok && len(properties) != 0 {
		t.Errorf("input schema declares properties %v, want none", properties)
	}

	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: listConversationsToolName, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool() error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool() IsError = true, want false; error text %q", firstText(t, res))
	}
	var out listConversationsOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal tool output %q: %v", firstText(t, res), err)
	}
	ids := make([]string, len(out.Conversations))
	for i, conversation := range out.Conversations {
		ids[i] = conversation.ID
	}
	if !slices.Equal(ids, []string{fixture.ConvA, fixture.ConvB}) {
		t.Errorf("served listing = %v, want exactly [%s %s] in name order", ids, fixture.ConvA, fixture.ConvB)
	}

	// Orderly termination: the client disconnect ends serving with nil,
	// the FR-005 exit-0 contract.
	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}
}
