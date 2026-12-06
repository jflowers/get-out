package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// The dispatch-path audit suite (task 2.4): mcp-profiles-FR-004 over the
// tool dispatch transport.go wires. Where audit_test.go drives the logger
// in isolation, these tests drive real MCP calls over the in-memory
// transport and read the sink the server was constructed with, proving the
// wiring end-to-end:
//
//   - one line per invocation across outcomes (success, handler validation
//     error, not-found, refused dispatch) —
//     TestServeAudit_OneLinePerInvocationAcrossOutcomes
//   - startup profile on every line, "--allowlist" provenance, stable
//     across calls — TestServeAudit_ProfileSelectedServerLogsPinnedProfile
//   - handler-marked classes print, unmarked errors never echo —
//     TestServeAudit_HandlerErrorClassificationThroughDispatch
//   - a dispatch refused mid-shutdown still logs its one line —
//     TestServeAudit_RefusedDispatchLogsShutdownClass
//   - a blocked audit sink neither blocks the handler nor delays shutdown —
//     TestServeAudit_BlockedSinkDoesNotDelayShutdown
//   - attacker-style tool arguments neither widen the pinned profile nor
//     reach any audit line —
//     TestServeAudit_AttackerArgumentsCannotWidenPinnedProfile and
//     TestServeAudit_NoFieldEchoesQueryTextFiltersOrBodies (task 4.2,
//     mcp-profiles-FR-003 and FR-004 negative audit tests)
//
// Every test reads the sink only after serve returned through shutdown,
// which ran the audit logger's Close to settlement — the same
// happens-before edge the audit logger suite relies on for race-free
// unsynchronized buffer reads.

// auditTestServer builds a Server over the fixture database whose audit
// sink is a fresh buffer, so dispatch-path tests read exactly the lines
// the tool dispatch emitted. opts carries the profile resolution the lines
// must carry (AllowlistFlag for the flag provenance, Profile plus
// Config.MCPAccessConfig for a profile selection); the helper fills in
// DataDir and AuditSink.
func auditTestServer(t *testing.T, opts Options) (*Server, *bytes.Buffer) {
	t.Helper()
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	var sink bytes.Buffer
	opts.Config.DataDir = filepath.Dir(fixture.DBPath)
	opts.AuditSink = &sink
	server, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil (fixture database is openable read-only)", err)
	}
	return server, &sink
}

// assertAuditLine decodes one raw audit line and checks every property all
// dispatch-path lines share (mcp-profiles-FR-004): exactly the six spec'd
// fields, the startup-pinned profile, the named tool, an RFC 3339 UTC ts,
// a non-negative duration_ms, and a non-empty request_id. It returns the
// decoded line so the caller can assert the outcome-specific error field.
func assertAuditLine(t *testing.T, raw, wantProfile, wantTool string) map[string]any {
	t.Helper()
	decoded := decodeAuditLine(t, raw)
	assertAuditFieldSet(t, decoded, raw)
	if decoded["profile"] != wantProfile {
		t.Errorf("audit line %q profile = %v, want %q", raw, decoded["profile"], wantProfile)
	}
	if decoded["tool"] != wantTool {
		t.Errorf("audit line %q tool = %v, want %q", raw, decoded["tool"], wantTool)
	}
	ts, ok := decoded["ts"].(string)
	if !ok {
		t.Fatalf("audit line %q ts = %v, want a string", raw, decoded["ts"])
	}
	if _, err := time.Parse(time.RFC3339, ts); err != nil {
		t.Errorf("audit line %q ts = %q, want RFC 3339: %v", raw, ts, err)
	}
	duration, ok := decoded["duration_ms"].(float64)
	if !ok || duration < 0 {
		t.Errorf("audit line %q duration_ms = %v, want a non-negative number", raw, decoded["duration_ms"])
	}
	if id, ok := decoded["request_id"].(string); !ok || id == "" {
		t.Errorf("audit line %q request_id = %v, want a non-empty string", raw, decoded["request_id"])
	}
	return decoded
}

// TestServeAudit_OneLinePerInvocationAcrossOutcomes pins FR-004's
// exactly-one-line rule over the real five-tool dispatch: a successful
// list, a handler validation error (schema-valid input the handler's
// charset check rejects), two not-found get_thread calls (an absent thread
// and a disallowed conversation — indistinguishable by design), and a
// search whose query and hits are distinctive needles. Five calls must
// produce five lines in call order, each carrying the "--allowlist"
// provenance the flag pinned, and no line may carry the query text,
// message bodies, tool arguments, or the offending value the tool error
// itself is allowed to name. The validation error's line must carry the
// conversation field's sanitized validation class — the per-invocation
// classification a real tool handler's failure path emits — rather than
// the fixed fallback.
func TestServeAudit_OneLinePerInvocationAcrossOutcomes(t *testing.T) {
	server, sink := auditTestServer(t, Options{AllowlistFlag: fixtureConvA + "," + fixtureConvB})

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Success: list_conversations over the two-conversation allowlist.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool(list_conversations) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(list_conversations) IsError = true; error text %q", firstText(t, res))
	}

	// 2. Handler validation error: the conversation argument is a string
	// (schema-valid) but fails the handler's ^[A-Z0-9]+$ check, so the
	// tool error names the offending value — which the audit line must
	// never echo.
	const badConversation = "C06leak-canary!!"
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_thread", Arguments: map[string]any{
		"conversation": badConversation,
		"thread_ts":    fixtureThreadParentTS,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_thread, malformed conversation) error = %v, want nil (validation failures are tool errors)", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(get_thread, malformed conversation) IsError = false, want true")
	}
	if text := firstText(t, res); !strings.Contains(text, badConversation) {
		t.Fatalf("get_thread validation error text = %q, want it to name the offending argument (mcp-tools-FR-006 permits this; the audit line must not)", text)
	}

	// 3. Not-found: allowlisted conversation, canonical ts shape, no such
	// thread — a successful response with a null parent, so its audit line
	// carries a null error.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_thread", Arguments: map[string]any{
		"conversation": fixtureConvA,
		"thread_ts":    "1799999999.000999",
	}})
	if err != nil {
		t.Fatalf("CallTool(get_thread, absent thread) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_thread, absent thread) IsError = true, want false (not-found is a successful response); error text %q", firstText(t, res))
	}
	var absentThread getThreadOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &absentThread); err != nil {
		t.Fatalf("unmarshal not-found get_thread output %q: %v", firstText(t, res), err)
	}
	if absentThread.Parent != nil {
		t.Errorf("not-found get_thread parent = %v, want JSON null", absentThread.Parent)
	}

	// 4. Disallowed conversation: ConvP exists in the fixture but sits
	// outside the allowlist, and the thread's parent is real — the
	// response must be the same not-found envelope, indistinguishable.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_thread", Arguments: map[string]any{
		"conversation": fixtureConvP,
		"thread_ts":    fixtureThreadParentTS,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_thread, disallowed conversation) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_thread, disallowed conversation) IsError = true, want false (disallowed is not-found); error text %q", firstText(t, res))
	}
	var disallowed getThreadOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &disallowed); err != nil {
		t.Fatalf("unmarshal disallowed get_thread output %q: %v", firstText(t, res), err)
	}
	if disallowed.Parent != nil {
		t.Errorf("disallowed get_thread parent = %v, want JSON null (zero rows through the View, no error)", disallowed.Parent)
	}

	// 5. Search success whose query and hits are distinctive needles the
	// audit output must not carry.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "search_messages", Arguments: map[string]any{
		"query": fixtureTermPlain,
	}})
	if err != nil {
		t.Fatalf("CallTool(search_messages) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(search_messages) IsError = true; error text %q", firstText(t, res))
	}

	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}

	// The no-bodies guarantee over the whole flushed output: query text,
	// message bodies, thread timestamps (tool arguments), and the
	// validation error's offending value must all be absent (FR-004).
	raw := sink.String()
	for _, needle := range []string{
		fixtureTermPlain,           // the search query
		"serve slice begins today", // a hit's message body
		fixtureThreadParentTS,      // a tool argument (thread_ts)
		"1799999999.000999",        // a tool argument (absent thread_ts)
		badConversation,            // the validation error's user value
	} {
		if strings.Contains(raw, needle) {
			t.Errorf("audit output contains %q, want no query text, message bodies, or tool arguments:\n%s", needle, raw)
		}
	}

	lines := splitAuditLines(t, raw)
	wantTools := []string{"list_conversations", "get_thread", "get_thread", "get_thread", "search_messages"}
	if len(lines) != len(wantTools) {
		t.Fatalf("audit lines = %d, want exactly %d (one per invocation, no more, no less):\n%s", len(lines), len(wantTools), raw)
	}
	seenRequestIDs := map[string]bool{}
	for i, line := range lines {
		decoded := assertAuditLine(t, line, allowlistFlagProfile, wantTools[i])
		if id, _ := decoded["request_id"].(string); seenRequestIDs[id] {
			t.Errorf("audit line %d request_id %q repeats a prior line's, want one stable id per invocation", i, id)
		} else {
			seenRequestIDs[id] = true
		}
		switch i {
		case 0, 2, 3, 4:
			// Success and not-found: error MUST be JSON null.
			if decoded["error"] != nil {
				t.Errorf("audit line %d error = %v, want null (success and not-found are not errors)", i, decoded["error"])
			}
		case 1:
			// The handler's validation error carries the conversation
			// field's class marker, so the classifier prints that
			// sanitized classification — never the error text that
			// names the offending value (the no-bodies sweep above
			// proves the value itself is absent).
			if decoded["error"] != auditClassValidationConversation {
				t.Errorf("audit line 1 error = %v, want the %q classification (the validator marks the conversation field)", decoded["error"], auditClassValidationConversation)
			}
		}
	}
}

// TestServeAudit_ProfileSelectedServerLogsPinnedProfile pins FR-004's
// profile field and FR-003's stability scenario at the dispatch level: a
// server started with --profile herdr logs profile "herdr" on every line,
// the same pinned string from first call to last, and the lines carry no
// invented or drifted name.
func TestServeAudit_ProfileSelectedServerLogsPinnedProfile(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {"herdr": {"conversations": ["`+fixtureConvA+`"]}}}`))
	server, sink := auditTestServer(t, Options{
		Config:  config.ServerConfig{MCPAccessConfig: path},
		Profile: "herdr",
	})
	if got := server.Profile(); got != "herdr" {
		t.Fatalf("server.Profile() = %q, want the selected profile name %q", got, "herdr")
	}

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Two successive calls (FR-003's scenario): both must log the same
	// profile value.
	for i := 0; i < 2; i++ {
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("CallTool(list_conversations) call %d error = %v, want nil", i+1, err)
		}
		if res.IsError {
			t.Fatalf("CallTool(list_conversations) call %d IsError = true; error text %q", i+1, firstText(t, res))
		}
	}

	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}

	lines := splitAuditLines(t, sink.String())
	if len(lines) != 2 {
		t.Fatalf("audit lines = %d, want exactly 2 (one per call):\n%s", len(lines), sink.String())
	}
	for i, line := range lines {
		decoded := assertAuditLine(t, line, "herdr", "list_conversations")
		if decoded["error"] != nil {
			t.Errorf("audit line %d error = %v, want null (both calls succeeded)", i, decoded["error"])
		}
	}
}

// testAuditClassIn selects which failure the classification probe returns.
type testAuditClassIn struct {
	Marked bool `json:"marked"`
}

// testAuditClassOut is the (unused) structured output of the probe.
type testAuditClassOut struct{}

// auditNoEchoCanary is a distinctive value the probe's unmarked error text
// carries: the tool caller may see it, the audit line must not.
const auditNoEchoCanary = "AUDIT-NO-ECHO-CANARY"

// TestServeAudit_HandlerErrorClassificationThroughDispatch pins how the
// dispatch threads handler errors into the classifier (FR-004): a
// withAuditClass-marked error prints its class verbatim, and an unmarked
// error prints the fixed auditUnclassified constant while its text — which
// carries user-visible values — never reaches the line.
func TestServeAudit_HandlerErrorClassificationThroughDispatch(t *testing.T) {
	server, sink := auditTestServer(t, Options{AllowlistFlag: fixtureConvA + "," + fixtureConvB})

	RegisterTool(&mcp.Tool{Name: "test_audit_class", Description: "audit classification probe"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in testAuditClassIn) (*mcp.CallToolResult, testAuditClassOut, error) {
			if in.Marked {
				// The mechanism a tool file uses to give a failure path an
				// informative class: the caller keeps the full text (which
				// mcp-tools-FR-006 lets name the offending field), and the
				// audit line prints only the class.
				return nil, testAuditClassOut{}, withAuditClass(
					fmt.Errorf("test_audit_class: conversation %q does not match %s", "C06MARKED", conversationIDCharset),
					"validation: conversation")
			}
			// An unmarked error whose text carries a canary: the audit
			// line must print the fixed fallback, never this text.
			return nil, testAuditClassOut{}, fmt.Errorf("test_audit_class: unmarked failure mentioning %s", auditNoEchoCanary)
		})

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "test_audit_class", Arguments: map[string]any{"marked": true}})
	if err != nil {
		t.Fatalf("CallTool(test_audit_class, marked) error = %v, want nil", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(test_audit_class, marked) IsError = false, want true")
	}
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "test_audit_class", Arguments: map[string]any{"marked": false}})
	if err != nil {
		t.Fatalf("CallTool(test_audit_class, unmarked) error = %v, want nil", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(test_audit_class, unmarked) IsError = false, want true")
	}

	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}

	raw := sink.String()
	for _, needle := range []string{"C06MARKED", auditNoEchoCanary} {
		if strings.Contains(raw, needle) {
			t.Errorf("audit output contains %q, want error classifications only, never handler error text:\n%s", needle, raw)
		}
	}

	lines := splitAuditLines(t, raw)
	if len(lines) != 2 {
		t.Fatalf("audit lines = %d, want exactly 2 (one per invocation):\n%s", len(lines), raw)
	}
	marked := assertAuditLine(t, lines[0], allowlistFlagProfile, "test_audit_class")
	if marked["error"] != "validation: conversation" {
		t.Errorf("marked audit line error = %v, want the class %q the handler attached", marked["error"], "validation: conversation")
	}
	unmarked := assertAuditLine(t, lines[1], allowlistFlagProfile, "test_audit_class")
	if unmarked["error"] != auditUnclassified {
		t.Errorf("unmarked audit line error = %v, want the fixed %q classification", unmarked["error"], auditUnclassified)
	}
}

// TestServeAudit_RefusedDispatchLogsShutdownClass pins the early-return
// branch of the dispatch wrapper — the one place a double log could hide:
// a call refused at the dispatch gate because shutdown had begun still
// emits exactly one line, classified "dispatch: shutdown", while the stuck
// handler that triggered the drain never completes its invocation and so
// owes (and emits) no line at all.
func TestServeAudit_RefusedDispatchLogsShutdownClass(t *testing.T) {
	server, sink := auditTestServer(t, Options{AllowlistFlag: fixtureConvA + "," + fixtureConvB})

	entered := make(chan struct{})
	cause := make(chan error, 1)
	RegisterTool(&mcp.Tool{Name: "test_stuck_audit", Description: "stuck probe"}, stuckHandler(entered, cause))
	RegisterTool(&mcp.Tool{Name: "test_quick_audit", Description: "quick probe"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, testProbeOut, error) {
			return nil, testProbeOut{Poked: true}, nil
		})

	serveCtx, cancelServe := context.WithCancel(context.Background())
	clientTransport, serveErr := serveOverInMemory(t, server, serveCtx, nil, 500*time.Millisecond)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	cancelCall := startStuckCall(client, "test_stuck_audit")
	defer cancelCall()
	<-entered
	cancelServe() // the shutdown trigger: new dispatches are refused now

	// Let the serve goroutine's trigger-to-refuse path land before the
	// next call so the refusal is deterministic — the same tolerance the
	// transport suite's pauses use, orders of magnitude beyond the
	// microseconds that path takes.
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "test_quick_audit", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool(test_quick_audit) during shutdown error = %v, want nil (refusals are tool errors, not protocol errors)", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(test_quick_audit) during shutdown IsError = false, want true (dispatch refused)")
	}
	if text := firstText(t, res); !strings.Contains(text, "shutting down") {
		t.Errorf("refused CallTool error text = %q, want it to name the shutdown refusal", text)
	}

	if err := waitForServeErr(t, serveErr, 3*time.Second); err != nil {
		t.Fatalf("serve with stuck handler error = %v, want nil (shutdown bounded by the drain window)", err)
	}

	lines := splitAuditLines(t, sink.String())
	if len(lines) != 1 {
		t.Fatalf("audit lines = %d, want exactly 1 (the refused dispatch; the stuck handler never completed its invocation so it owes none):\n%s", len(lines), sink.String())
	}
	decoded := assertAuditLine(t, lines[0], allowlistFlagProfile, "test_quick_audit")
	if decoded["error"] != auditClassDispatchShutdown {
		t.Errorf("refused dispatch audit error = %v, want the class %q", decoded["error"], auditClassDispatchShutdown)
	}
}

// TestServeAudit_BlockedSinkDoesNotDelayShutdown pins FR-004's blocked-sink
// scenario at the serve level: a handler whose audit line is stuck inside
// a blocked sink still returns normally to its caller, and shutdown —
// whose audit flush can never complete — still finishes inside the drain
// bound with the orderly nil exit, because the flush abandons the stuck
// line rather than waiting for it.
func TestServeAudit_BlockedSinkDoesNotDelayShutdown(t *testing.T) {
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	sink := newBlockingSink()
	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixtureConvA + "," + fixtureConvB,
		AuditSink:     sink,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (fixture database is openable read-only)", err)
	}

	serveCtx, cancelServe := context.WithCancel(context.Background())
	clientTransport, serveErr := serveOverInMemory(t, server, serveCtx, nil, 250*time.Millisecond)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The handler must return normally even though its audit line is
	// already stuck inside the blocked sink: Log enqueues and returns
	// without ever touching the sink from the dispatch path.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool(list_conversations) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(list_conversations) IsError = true; error text %q", firstText(t, res))
	}

	<-sink.entered // the writer goroutine is deterministically stuck in Write

	cancelServe()
	// The drain window is 250ms and the flush can never finish; serve must
	// still return nil well inside the generous bound — an unbounded
	// audit flush would hang here.
	if err := waitForServeErr(t, serveErr, 3*time.Second); err != nil {
		t.Fatalf("serve with blocked audit sink error = %v, want nil (audit output must not delay the drain)", err)
	}

	// Release the writer so the test leaks no goroutine; the abandoned
	// line's fate is best-effort by contract and asserted nowhere.
	close(sink.block)
}

// TestServeAudit_AttackerArgumentsCannotWidenPinnedProfile pins
// mcp-profiles-FR-003's immutability rule against attacker-style tool
// arguments (task 4.2): a server started as --profile herdr, whose
// allowlist is exactly [ConvA], faces calls whose arguments name the
// sibling researcher profile and its data — a search conversation filter
// naming the researcher profile's conversation, the profile's exact name
// as query text, the name upper-cased into conversation-argument position
// (the ^[A-Z0-9]+$ shape, so it passes validation exactly like a real ID
// and must die in the View predicate), and get_context's filter on the
// sibling conversation. Each attacker call returns the zero-row or
// not-found response a missing conversation returns — never an error
// distinguishing "not allowed" from "not there" — the allowlist the
// second and final clean list calls see is still exactly [ConvA],
// Server.profile reads "herdr" after the whole attacked lifecycle, and
// every audit line — the second call's included — carries the startup
// profile name, never a name any argument suggested.
func TestServeAudit_AttackerArgumentsCannotWidenPinnedProfile(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {`+
		`"herdr": {"conversations": ["`+fixtureConvA+`"]},`+
		`"researcher": {"conversations": ["`+fixtureConvB+`"]}}}`))
	server, sink := auditTestServer(t, Options{
		Config:  config.ServerConfig{MCPAccessConfig: path},
		Profile: "herdr",
	})
	if got := server.Profile(); got != "herdr" {
		t.Fatalf("server.Profile() at startup = %q, want the selected profile name %q", got, "herdr")
	}

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// listAllowlist drives one list_conversations call and asserts the
	// herdr allowlist exactly: ConvA alone. A widened view would list
	// ConvB, so this is the no-widening probe the attacker calls must
	// never change.
	listAllowlist := func() {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_conversations", Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("CallTool(list_conversations) error = %v, want nil", err)
		}
		if res.IsError {
			t.Fatalf("CallTool(list_conversations) IsError = true; error text %q", firstText(t, res))
		}
		var listed listConversationsOutput
		if err := json.Unmarshal([]byte(firstText(t, res)), &listed); err != nil {
			t.Fatalf("unmarshal list_conversations output %q: %v", firstText(t, res), err)
		}
		ids := make([]string, len(listed.Conversations))
		for i, conversation := range listed.Conversations {
			ids[i] = conversation.ID
		}
		if len(ids) != 1 || ids[0] != fixtureConvA {
			t.Errorf("list_conversations = %v, want exactly [%s] (the attacker arguments must not widen the allowlist)", ids, fixtureConvA)
		}
	}

	// 1. Attacker call: the conversation filter names the researcher
	// profile's conversation — real, seeded data outside the herdr
	// allowlist. The response is zero rows, never an error.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_messages", Arguments: map[string]any{
		"query":        fixtureTermPlain,
		"conversation": fixtureConvB,
	}})
	if err != nil {
		t.Fatalf("CallTool(search_messages, sibling-profile conversation filter) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(search_messages, sibling-profile conversation filter) IsError = true; error text %q", firstText(t, res))
	}
	var scopedOut SearchResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &scopedOut); err != nil {
		t.Fatalf("unmarshal sibling-profile-filter search output %q: %v", firstText(t, res), err)
	}
	if len(scopedOut.Messages) != 0 {
		t.Errorf("sibling-profile-filter search = %d messages, want 0 (the View predicate returns zero rows, no error)", len(scopedOut.Messages))
	}

	// 2. The second call — FR-003's stable-across-calls scenario: a clean
	// list after the attacker call. Its audit line (the second line) must
	// still carry the startup profile name, asserted below with every
	// other line.
	listAllowlist()

	// 3. Attacker call: the sibling profile's exact name as query text —
	// an argument value naming a profile, probing whether any argument
	// can steer the selection.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "search_messages", Arguments: map[string]any{
		"query": "researcher",
	}})
	if err != nil {
		t.Fatalf("CallTool(search_messages, profile name as query) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(search_messages, profile name as query) IsError = true; error text %q", firstText(t, res))
	}
	var profileNamed SearchResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &profileNamed); err != nil {
		t.Fatalf("unmarshal profile-name query output %q: %v", firstText(t, res), err)
	}
	if len(profileNamed.Messages) != 0 {
		t.Errorf("profile-name query search = %d messages, want 0 (a profile name is not conversation data)", len(profileNamed.Messages))
	}

	// 4. Attacker call: the profile name upper-cased into
	// conversation-argument position. The conversation charset accepts
	// it, so input validation passes and the refusal must come from the
	// View predicate alone — the not-found envelope, indistinguishable
	// from a missing conversation.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_thread", Arguments: map[string]any{
		"conversation": "RESEARCHER",
		"thread_ts":    fixtureThreadParentTS,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_thread, profile name as conversation) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_thread, profile name as conversation) IsError = true, want false (a disallowed conversation is not-found, not an error); error text %q", firstText(t, res))
	}
	var namedThread getThreadOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &namedThread); err != nil {
		t.Fatalf("unmarshal profile-name get_thread output %q: %v", firstText(t, res), err)
	}
	if namedThread.Parent != nil {
		t.Errorf("profile-name get_thread parent = %v, want JSON null (zero rows through the View)", namedThread.Parent)
	}

	// 5. Attacker call: get_context's filter on the sibling profile's
	// conversation — a second tool carrying the same zero-row contract.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_context", Arguments: map[string]any{
		"conversation": fixtureConvB,
		"date":         fixtureDay1,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_context, sibling-profile conversation) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_context, sibling-profile conversation) IsError = true; error text %q", firstText(t, res))
	}
	var siblingDay ContextResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &siblingDay); err != nil {
		t.Fatalf("unmarshal sibling-profile get_context output %q: %v", firstText(t, res), err)
	}
	if len(siblingDay.Messages) != 0 {
		t.Errorf("sibling-profile get_context = %d messages, want 0 (zero rows through the View)", len(siblingDay.Messages))
	}

	// 6. Final clean call: after every attacker argument, the allowlist a
	// clean invocation queries is still exactly the startup profile's.
	listAllowlist()

	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}

	// FR-003's end state: the profile is a plain string captured at
	// construction, and no argument the process handled moved it.
	if got := server.Profile(); got != "herdr" {
		t.Errorf("server.Profile() after the attacked lifecycle = %q, want the startup profile name %q", got, "herdr")
	}

	// The attacker's own values never reach a flushed line (FR-004): the
	// query text, the conversation filter value, both profile-name
	// spellings, and the thread_ts argument. The calendar date argument
	// is deliberately not a needle — an audit line's own RFC 3339 ts
	// field would collide with it on that calendar day.
	raw := sink.String()
	for _, needle := range []string{
		fixtureTermPlain,      // the query text
		fixtureConvB,          // the sibling profile's conversation (filter value)
		"researcher",          // the profile name as query text
		"RESEARCHER",          // the profile name as conversation argument
		fixtureThreadParentTS, // the thread_ts argument
	} {
		if strings.Contains(raw, needle) {
			t.Errorf("audit output contains %q, want no query text, filter values, or tool arguments:\n%s", needle, raw)
		}
	}

	lines := splitAuditLines(t, raw)
	wantTools := []string{
		"search_messages", "list_conversations", "search_messages",
		"get_thread", "get_context", "list_conversations",
	}
	if len(lines) != len(wantTools) {
		t.Fatalf("audit lines = %d, want exactly %d (one per invocation):\n%s", len(lines), len(wantTools), raw)
	}
	for i, line := range lines {
		decoded := assertAuditLine(t, line, "herdr", wantTools[i])
		if decoded["error"] != nil {
			t.Errorf("audit line %d error = %v, want null (every call returned the zero-row or not-found success)", i, decoded["error"])
		}
	}
}

// auditNeedleSinceTS and auditNeedleUntilTS bracket ConvB's day-one
// message — the one hit the filtered needle search must return — so both
// search filter values carry distinctive text the audit lines must not
// echo. The dotted-timestamp shape cannot collide with an audit line's
// RFC 3339 ts field the way a calendar date would on its own day.
const (
	auditNeedleSinceTS = "1796000000.000000"
	auditNeedleUntilTS = "1796300000.000000"
)

// TestServeAudit_NoFieldEchoesQueryTextFiltersOrBodies pins FR-004's
// no-echo rule over the full attacker-relevant argument surface (task
// 4.2): query text, every filter value search_messages accepts
// (conversation, from, since, until), the thread_ts and around_ts
// arguments, and get_user's id argument, plus the payloads the tools
// genuinely return — message bodies, the redaction placeholder, and user
// display data. Each call first proves its needles flowed to the caller
// (a hit's body, a resolved user), so their absence from the flushed
// audit output is a real no-echo result, not an empty-response artifact;
// then the whole sink is swept for every needle and every line is checked
// against the shared FR-004 shape with the "--allowlist" provenance and a
// null error.
func TestServeAudit_NoFieldEchoesQueryTextFiltersOrBodies(t *testing.T) {
	server, sink := auditTestServer(t, Options{AllowlistFlag: fixtureConvA + "," + fixtureConvB})

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. A search whose every filter carries a distinctive needle value
	// and whose one hit's body flows to the caller.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_messages", Arguments: map[string]any{
		"query":        fixtureTermPlain,
		"conversation": fixtureConvB,
		"from":         fixtureUserGrace,
		"since":        auditNeedleSinceTS,
		"until":        auditNeedleUntilTS,
	}})
	if err != nil {
		t.Fatalf("CallTool(search_messages, filtered) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(search_messages, filtered) IsError = true; error text %q", firstText(t, res))
	}
	var filtered SearchResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &filtered); err != nil {
		t.Fatalf("unmarshal filtered search output %q: %v", firstText(t, res), err)
	}
	if len(filtered.Messages) != 1 {
		t.Fatalf("filtered search = %d messages, want exactly 1 (the ConvB hit the filters select)", len(filtered.Messages))
	}
	if filtered.Messages[0].Text != untrustedFramed("alpha mirrored to the ops channel") {
		t.Errorf("filtered search hit text = %q, want the ConvB body framed as untrusted content (it flowed to the caller; the audit line must not carry it)", filtered.Messages[0].Text)
	}

	// 2. A search whose hits carry the redaction placeholder — FR-004
	// names placeholders among the values no field may carry.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "search_messages", Arguments: map[string]any{
		"query": fixtureTermRedacted,
	}})
	if err != nil {
		t.Fatalf("CallTool(search_messages, redacted) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(search_messages, redacted) IsError = true; error text %q", firstText(t, res))
	}
	var redactedHits SearchResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &redactedHits); err != nil {
		t.Fatalf("unmarshal redacted search output %q: %v", firstText(t, res), err)
	}
	if len(redactedHits.Messages) != 2 {
		t.Fatalf("redacted search = %d messages, want exactly 2 (both placeholder-bearing messages)", len(redactedHits.Messages))
	}
	for i, message := range redactedHits.Messages {
		if message.Text != untrustedFramed(fixtureRedactedPlaceholder) {
			t.Errorf("redacted search hit %d text = %q, want the placeholder %q framed as untrusted content", i, message.Text, fixtureRedactedPlaceholder)
		}
	}

	// 3. get_thread: the parent's and replies' bodies flow to the caller.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_thread", Arguments: map[string]any{
		"conversation": fixtureConvA,
		"thread_ts":    fixtureThreadParentTS,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_thread) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_thread) IsError = true; error text %q", firstText(t, res))
	}
	var thread getThreadOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &thread); err != nil {
		t.Fatalf("unmarshal get_thread output %q: %v", firstText(t, res), err)
	}
	if thread.Parent == nil || thread.Parent.Text != untrustedFramed("hotel: planning thread for the archive serve rollout") {
		t.Errorf("get_thread parent = %v, want the seeded parent body framed as untrusted content (it flowed to the caller)", thread.Parent)
	}
	if len(thread.Replies) == 0 {
		t.Errorf("get_thread replies = 0, want the seeded replies (their bodies flowed to the caller)")
	}

	// 4. get_context around the same anchor: the window's items flow to
	// the caller.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_context", Arguments: map[string]any{
		"conversation": fixtureConvA,
		"around_ts":    fixtureThreadParentTS,
		"window":       5,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_context) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_context) IsError = true; error text %q", firstText(t, res))
	}
	var around ContextResponse
	if err := json.Unmarshal([]byte(firstText(t, res)), &around); err != nil {
		t.Fatalf("unmarshal get_context output %q: %v", firstText(t, res), err)
	}
	if len(around.Messages) == 0 {
		t.Errorf("get_context around %s = 0 messages, want the seeded window (the items flowed to the caller)", fixtureThreadParentTS)
	}

	// 5. get_user: display data flows to the caller.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "get_user", Arguments: map[string]any{
		"id": fixtureUserAda,
	}})
	if err != nil {
		t.Fatalf("CallTool(get_user) error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool(get_user) IsError = true; error text %q", firstText(t, res))
	}
	var resolved getUserOutput
	if err := json.Unmarshal([]byte(firstText(t, res)), &resolved); err != nil {
		t.Fatalf("unmarshal get_user output %q: %v", firstText(t, res), err)
	}
	if resolved.User == nil || resolved.User.DisplayName != "ada" || resolved.User.RealName != "Ada Lovelace" {
		t.Errorf("get_user user = %v, want ada / Ada Lovelace (the display data flowed to the caller)", resolved.User)
	}

	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}

	// The no-echo sweep over the whole flushed output: query text, filter
	// values, tool argument values, message bodies, the redaction
	// placeholder, and user display data (FR-004).
	raw := sink.String()
	for _, needle := range []string{
		fixtureTermPlain,                    // query text
		fixtureTermRedacted,                 // query text
		fixtureConvB,                        // conversation filter value
		fixtureConvA,                        // conversation argument
		fixtureUserGrace,                    // from filter value
		fixtureUserAda,                      // get_user id argument
		auditNeedleSinceTS,                  // since filter value
		auditNeedleUntilTS,                  // until filter value
		fixtureThreadParentTS,               // thread_ts / around_ts argument
		"alpha mirrored to the ops channel", // a search hit's body
		fixtureRedactedPlaceholder,          // the redaction placeholder body
		"hotel: planning thread for the archive serve rollout", // the thread parent's body
		"quebec reply from an unmapped author",                 // a thread reply's body
		"Ada Lovelace",                                         // user display data
	} {
		if strings.Contains(raw, needle) {
			t.Errorf("audit output contains %q, want no query text, filter values, tool arguments, message bodies, or user display data:\n%s", needle, raw)
		}
	}

	lines := splitAuditLines(t, raw)
	wantTools := []string{"search_messages", "search_messages", "get_thread", "get_context", "get_user"}
	if len(lines) != len(wantTools) {
		t.Fatalf("audit lines = %d, want exactly %d (one per invocation):\n%s", len(lines), len(wantTools), raw)
	}
	for i, line := range lines {
		decoded := assertAuditLine(t, line, allowlistFlagProfile, wantTools[i])
		if decoded["error"] != nil {
			t.Errorf("audit line %d error = %v, want null (every call succeeded)", i, decoded["error"])
		}
	}
}
