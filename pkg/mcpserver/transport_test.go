package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// This file is task 2.2's transport suite. It owns the lifecycle mechanics
// FR-005 names — the bounded drain window, the second-signal skip, the
// stuck-handler bound, stdin-close termination — plus one end-to-end pass
// over an in-memory transport proving the public registration surface works:
// the SDK handshake completes, registered tools are listed, inputs are
// schema-validated before any handler runs, and handlers receive the
// server's View. The five production tools (tasks 3.3-3.7) will drive their
// handlers directly against fixture Views; the full-protocol surface they
// sit on is pinned here.
//
// Fake tools register through the public RegisterTool, into the package's
// global registry; serveTestServer (and the registration-rejection test)
// reset test-prefixed registrations first so each test re-registers its
// fakes fresh — keeping every test and every repeated in-process run
// (-count>1) independent (TC-010).

// resetTestTools clears test-registered tools ("test_"-prefixed) from the
// package registry. The registry outlives each test and RegisterTool
// rejects duplicate names, so without this a repeated in-process run
// (go test -count>1) panics on the second registration of the same fake.
// Production tools registered from init() never carry the test_ prefix and
// are preserved. Tests in this package are sequential (no t.Parallel), so
// the reset is race-free.
func resetTestTools(t *testing.T) {
	t.Helper()
	registryMu.Lock()
	defer registryMu.Unlock()
	kept := registryTools[:0]
	for _, reg := range registryTools {
		if strings.HasPrefix(reg.tool.Name, "test_") {
			delete(registryNames, reg.tool.Name)
			continue
		}
		kept = append(kept, reg)
	}
	registryTools = kept
}

// serveTestServer builds a Server over the fixture database with a
// two-conversation allowlist, the shared shape these tests serve. It also
// resets the test tool registry: every serving test registers its fakes
// after this call, so a fresh registry keeps repeated runs independent.
func serveTestServer(t *testing.T) *Server {
	t.Helper()
	resetTestTools(t)
	fixture := SeedFixtureDB(t)
	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixture.ConvA + "," + fixture.ConvB,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (fixture database is openable read-only)", err)
	}
	return server
}

// serveOverInMemory starts server.serve over one end of an in-memory
// transport pair and returns the other end plus the serve-result channel.
// Tests connect a real MCP client to the returned transport.
func serveOverInMemory(t *testing.T, server *Server, serveCtx context.Context, skip chan struct{}, window time.Duration) (mcp.Transport, <-chan error) {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.serve(serveCtx, skip, serverTransport, window)
	}()
	return clientTransport, serveErr
}

// connectTestClient performs the MCP handshake against the served server —
// if registration or the SDK wiring were broken, this is where it fails.
func connectTestClient(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "transport-test-client"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("client Connect (MCP handshake) error = %v, want nil", err)
	}
	return session
}

// waitForServeErr asserts that serve returns within bound and returns the
// error it reported.
func waitForServeErr(t *testing.T, serveErr <-chan error, bound time.Duration) error {
	t.Helper()
	select {
	case err := <-serveErr:
		return err
	case <-time.After(bound):
		t.Fatalf("serve did not return within %v", bound)
		return nil
	}
}

// testConvCountIn is the no-parameters input shape (the pattern
// list_conversations will use): an empty struct infers an object schema with
// no required properties.
type testConvCountIn struct{}

// testConvCountOut is the structured output of the conversation-count probe
// tool: proving handlers receive a working View by counting what it lists.
type testConvCountOut struct {
	Count int `json:"count"`
}

// testProbeOut is the trivial output of the ordering-probe tools.
type testProbeOut struct {
	Poked bool `json:"poked"`
}

// TestServe_HandshakeListsToolsValidatesInputBeforeDispatch pins the public
// registration surface end-to-end (FR-004): the SDK handshake completes over
// the served transport, every tool registered through RegisterTool is listed
// in deterministic name order, a well-formed call reaches the handler with
// the server's View, and a malformed call is rejected by the SDK's
// schema validation as a tool error WITHOUT executing the handler —
// validation happens before dispatch, in the SDK, by configuration of the
// typed AddTool path rather than by a wrapper of ours.
func TestServe_HandshakeListsToolsValidatesInputBeforeDispatch(t *testing.T) {
	server := serveTestServer(t)

	var executed atomic.Int32
	RegisterTool(&mcp.Tool{Name: "test_conv_count", Description: "returns the view's conversation count"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in testConvCountIn) (*mcp.CallToolResult, testConvCountOut, error) {
			executed.Add(1)
			conversations, err := view.ListConversations()
			if err != nil {
				return nil, testConvCountOut{}, fmt.Errorf("test_conv_count: %w", err)
			}
			return nil, testConvCountOut{Count: len(conversations)}, nil
		})
	RegisterTool(&mcp.Tool{Name: "test_aaa_probe", Description: "ordering probe"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, testProbeOut, error) {
			return nil, testProbeOut{Poked: true}, nil
		})
	RegisterTool(&mcp.Tool{Name: "test_zzz_probe", Description: "ordering probe"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, testProbeOut, error) {
			return nil, testProbeOut{Poked: true}, nil
		})

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Handshake done (connectTestClient); tools/list must carry the
	// registered tools in deterministic name order.
	list, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v, want nil", err)
	}
	position := map[string]int{}
	for i, tool := range list.Tools {
		position[tool.Name] = i
	}
	for _, name := range []string{"test_aaa_probe", "test_conv_count", "test_zzz_probe"} {
		if _, ok := position[name]; !ok {
			t.Errorf("ListTools() missing registered tool %q; got %v", name, toolNames(list.Tools))
		}
	}
	if position["test_aaa_probe"] > position["test_conv_count"] || position["test_conv_count"] > position["test_zzz_probe"] {
		t.Errorf("ListTools() order = %v, want test_aaa_probe before test_conv_count before test_zzz_probe (registry binds name-sorted)", toolNames(list.Tools))
	}

	// Malformed input first: an unknown property violates the inferred
	// schema (additionalProperties: false), so the call must come back as a
	// tool error and the handler must NOT have run.
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "test_conv_count", Arguments: map[string]any{"bogus": true}})
	if err != nil {
		t.Fatalf("CallTool(bogus argument) error = %v, want nil (schema violations are tool errors, not protocol errors)", err)
	}
	if !res.IsError {
		t.Fatalf("CallTool(bogus argument) IsError = false, want true (input rejected by schema validation)")
	}
	if text := firstText(t, res); !strings.Contains(text, "validating") {
		t.Errorf("CallTool(bogus argument) error text = %q, want it to report schema validation", text)
	}
	if got := executed.Load(); got != 0 {
		t.Fatalf("handler executed %d times for a malformed call, want 0 (validation must precede dispatch)", got)
	}

	// Well-formed call: the handler runs, receives the allowlist-gated View,
	// and its structured output reaches the client.
	res, err = client.CallTool(ctx, &mcp.CallToolParams{Name: "test_conv_count", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool() error = %v, want nil", err)
	}
	if res.IsError {
		t.Fatalf("CallTool() IsError = true, want false; error text %q", firstText(t, res))
	}
	var out testConvCountOut
	if err := json.Unmarshal([]byte(firstText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal tool output %q: %v", firstText(t, res), err)
	}
	if out.Count != 2 {
		t.Errorf("tool counted %d conversations, want 2 (the A+B allowlist over the three-conversation fixture)", out.Count)
	}
	if got := executed.Load(); got != 1 {
		t.Errorf("handler executed %d times, want 1", got)
	}

	// Client disconnect (the in-memory analogue of stdin close) terminates
	// serving orderly: nil, the FR-005 exit-0 contract.
	client.Close()
	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after client disconnect error = %v, want nil (orderly shutdown)", err)
	}
}

// toolNames projects a tools/list result down to names, the assertion
// surface for ordering checks.
func toolNames(tools []*mcp.Tool) []string {
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

// firstText returns a CallToolResult's first text content block.
func firstText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		return ""
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("first content block is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

// testSlowEchoIn is the input shape of the drain-probe tool.
type testSlowEchoIn struct {
	Name string `json:"name"`
}

// testSlowEchoOut is the output shape of the drain-probe tool.
type testSlowEchoOut struct {
	Echo string `json:"echo"`
}

// TestServe_DrainWindowLetsInFlightHandlerFinish pins FR-005's graceful
// half: after the shutdown trigger, an in-flight handler that finishes
// within the window is allowed to finish — serve must not return before it
// — its caller still receives its result (the connection close waits for
// in-flight requests), and shutdown then completes with nil.
func TestServe_DrainWindowLetsInFlightHandlerFinish(t *testing.T) {
	server := serveTestServer(t)

	entered := make(chan struct{})
	finished := make(chan struct{})
	RegisterTool(&mcp.Tool{Name: "test_slow_echo", Description: "drain probe"},
		func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in testSlowEchoIn) (*mcp.CallToolResult, testSlowEchoOut, error) {
			close(entered)
			time.Sleep(150 * time.Millisecond) // in-flight work well inside the 10s window
			close(finished)
			return nil, testSlowEchoOut{Echo: "drained:" + in.Name}, nil
		})

	serveCtx, cancelServe := context.WithCancel(context.Background())
	clientTransport, serveErr := serveOverInMemory(t, server, serveCtx, nil, drainWindow)
	client := connectTestClient(t, clientTransport)
	defer client.Close()

	callCtx, cancelCall := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCall()
	type callOutcome struct {
		res *mcp.CallToolResult
		err error
	}
	callDone := make(chan callOutcome, 1)
	go func() {
		res, err := client.CallTool(callCtx, &mcp.CallToolParams{Name: "test_slow_echo", Arguments: map[string]any{"name": "ada"}})
		callDone <- callOutcome{res: res, err: err}
	}()

	<-entered
	cancelServe() // the shutdown trigger (what Serve's first signal does)

	// The handler must be allowed to finish: serve returning first means the
	// window did not protect in-flight work.
	select {
	case <-finished:
	case err := <-serveErr:
		t.Fatalf("serve returned (%v) before the in-flight handler finished — the drain window did not protect it", err)
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight handler never finished")
	}

	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("serve after drain error = %v, want nil (orderly shutdown within the window)", err)
	}

	// The finished handler's caller still received its result: the wire
	// stays open through the drain, so the response was written before any
	// close began.
	select {
	case outcome := <-callDone:
		if outcome.err != nil {
			t.Fatalf("drained CallTool error = %v, want nil (the in-flight call's result must still be delivered)", outcome.err)
		}
		if outcome.res.IsError {
			t.Fatalf("drained CallTool IsError = true, want false; error text %q", firstText(t, outcome.res))
		}
		var out testSlowEchoOut
		if err := json.Unmarshal([]byte(firstText(t, outcome.res)), &out); err != nil {
			t.Fatalf("unmarshal drained tool output %q: %v", firstText(t, outcome.res), err)
		}
		if out.Echo != "drained:ada" {
			t.Errorf("drained tool output = %q, want %q", out.Echo, "drained:ada")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drained CallTool result was not delivered after serve returned")
	}
}

// stuckHandler is the FR-005 stuck-handler shape: it signals entry, records
// the cancellation cause it observes on its context, and then never returns.
// A goroutine leaking until the test binary exits is the point — the server
// must shut down anyway.
func stuckHandler(entered chan struct{}, cause chan error) ToolHandler[struct{}, struct{}] {
	return func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
		close(entered)
		go func() {
			<-ctx.Done()
			cause <- context.Cause(ctx)
		}()
		<-make(chan struct{}) // never returns: ignores its context on purpose
		return nil, struct{}{}, nil
	}
}

// startStuckCall fires a tools/call at the stuck tool; its result is never
// delivered, so the call runs in a goroutine whose outcome the tests ignore.
func startStuckCall(client *mcp.ClientSession, tool string) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _ = client.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
	}()
	return cancel
}

// TestServe_StuckHandlerDoesNotBlockShutdown pins FR-005's bounded half: a
// handler that ignores its context cannot hold shutdown past the drain
// window. With a 100ms test window the serve must return nil within a
// generous bound, the handler's context must be cancelled with a cause
// naming the tool and the expired window, and the database must be closed
// underneath the abandoned handler (post-shutdown View queries surface the
// store's closed-handle error, never a panic).
func TestServe_StuckHandlerDoesNotBlockShutdown(t *testing.T) {
	server := serveTestServer(t)

	entered := make(chan struct{})
	cause := make(chan error, 1)
	RegisterTool(&mcp.Tool{Name: "test_stuck_window", Description: "stuck probe"}, stuckHandler(entered, cause))

	serveCtx, cancelServe := context.WithCancel(context.Background())
	clientTransport, serveErr := serveOverInMemory(t, server, serveCtx, nil, 100*time.Millisecond)
	client := connectTestClient(t, clientTransport)
	defer client.Close()
	cancelCall := startStuckCall(client, "test_stuck_window")
	defer cancelCall()

	<-entered
	cancelServe()

	if err := waitForServeErr(t, serveErr, 3*time.Second); err != nil {
		t.Fatalf("serve with stuck handler error = %v, want nil (shutdown bounded by the drain window)", err)
	}

	select {
	case got := <-cause:
		if !strings.Contains(got.Error(), "test_stuck_window") || !strings.Contains(got.Error(), "drain window expired") {
			t.Errorf("stuck handler cancellation cause = %q, want it to name the tool and the expired drain window", got.Error())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stuck handler was never cancelled when the drain window expired")
	}

	// The database handle closed even though the handler never returned;
	// queries through the still-reachable View surface the store's
	// closed-handle error naming the operation, not a panic.
	conversations, err := server.View().ListConversations()
	if err == nil {
		t.Fatalf("post-shutdown View().ListConversations() = %v with nil error, want the store's closed-handle error", conversations)
	}
	if !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("post-shutdown View().ListConversations() error = %q, want the store's closed-handle error", err.Error())
	}
}

// TestServe_SecondSignalSkipsDrainWindow pins FR-005's second-signal rule:
// with a 5-second window and a stuck handler, closing the skip channel —
// what Serve's relay does on the second signal — must terminate serving far
// inside the window, cancelling the handler with the immediate-shutdown
// cause.
func TestServe_SecondSignalSkipsDrainWindow(t *testing.T) {
	server := serveTestServer(t)

	entered := make(chan struct{})
	cause := make(chan error, 1)
	RegisterTool(&mcp.Tool{Name: "test_stuck_skip", Description: "stuck probe"}, stuckHandler(entered, cause))

	serveCtx, cancelServe := context.WithCancel(context.Background())
	skip := make(chan struct{})
	clientTransport, serveErr := serveOverInMemory(t, server, serveCtx, skip, 5*time.Second)
	client := connectTestClient(t, clientTransport)
	defer client.Close()
	cancelCall := startStuckCall(client, "test_stuck_skip")
	defer cancelCall()

	<-entered
	cancelServe() // first signal
	close(skip)   // second signal

	if err := waitForServeErr(t, serveErr, 2*time.Second); err != nil {
		t.Fatalf("serve after second signal error = %v, want nil (second signal skips the drain window)", err)
	}

	select {
	case got := <-cause:
		if !strings.Contains(got.Error(), "test_stuck_skip") || !strings.Contains(got.Error(), "second shutdown signal") {
			t.Errorf("stuck handler cancellation cause = %q, want it to name the tool and the immediate second-signal shutdown", got.Error())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stuck handler was never cancelled by the second signal")
	}
}

// TestServe_PeerDisconnectWithStuckHandlerTerminates pins the stdin-close
// trigger against the worst case: the client hangs up while a handler that
// ignores its context is stuck. The SDK's session end cannot fire then (the
// jsonrpc2 layer waits for in-flight requests before completing), so the
// peer-watch transport is what turns the read-side EOF into a termination
// trigger; without it this test would hang until its bound. Shutdown is
// still bounded by the drain window and still returns nil.
func TestServe_PeerDisconnectWithStuckHandlerTerminates(t *testing.T) {
	server := serveTestServer(t)

	entered := make(chan struct{})
	cause := make(chan error, 1)
	RegisterTool(&mcp.Tool{Name: "test_stuck_peer", Description: "stuck probe"}, stuckHandler(entered, cause))

	clientTransport, serveErr := serveOverInMemory(t, server, context.Background(), nil, 100*time.Millisecond)
	client := connectTestClient(t, clientTransport)

	callCtx, cancelCall := context.WithCancel(context.Background())
	go func() {
		_, _ = client.CallTool(callCtx, &mcp.CallToolParams{Name: "test_stuck_peer", Arguments: map[string]any{}})
	}()

	<-entered
	// Retire the parked call first: the SDK's client session waits for its
	// own in-flight calls before closing its end of the transport, so a
	// close with the call still parked would deadlock instead of hanging up.
	cancelCall()
	client.Close() // the client hangs up: the in-memory analogue of stdin close

	if err := waitForServeErr(t, serveErr, 3*time.Second); err != nil {
		t.Fatalf("serve after peer disconnect error = %v, want nil (stdin close terminates serving within the window)", err)
	}

	// The read-side teardown cancels in-flight request contexts (cause on
	// record proves the handler's context was cancelled even though the
	// handler itself ignores it).
	select {
	case <-cause:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight handler context was never cancelled after the peer disconnected")
	}
}

// TestServeContext_TerminatesOnContextCancel exercises the public
// ServeContext over the real stdio transport: cancellation of the caller's
// context — the CLI's signal-derived context, or this test's — terminates
// serving with nil (FR-005's exit-0 contract for orderly shutdown).
func TestServeContext_TerminatesOnContextCancel(t *testing.T) {
	server := serveTestServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.ServeContext(ctx)
	}()

	time.Sleep(50 * time.Millisecond) // let the transport connect
	cancel()

	if err := waitForServeErr(t, serveErr, 5*time.Second); err != nil {
		t.Fatalf("ServeContext after context cancel error = %v, want nil (orderly shutdown)", err)
	}
}

// TestRelaySignals_FirstCancelsSecondSkips pins Serve's signal relay: the
// first signal cancels the serving context (graceful drain begins) without
// touching the skip channel, and the second signal closes skip (the window
// is abandoned).
func TestRelaySignals_FirstCancelsSecondSkips(t *testing.T) {
	sigCh := make(chan os.Signal, 2)
	cancelled := make(chan struct{}, 1)
	skip := make(chan struct{})
	serveDone := make(chan struct{})
	defer close(serveDone)

	go relaySignals(sigCh, func() { cancelled <- struct{}{} }, skip, serveDone)

	sigCh <- syscall.SIGTERM
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("first signal did not cancel the serving context")
	}
	select {
	case <-skip:
		t.Fatal("skip channel closed after the first signal, want it left open (the drain window must still apply)")
	default:
	}

	sigCh <- syscall.SIGINT
	select {
	case <-skip:
	case <-time.After(time.Second):
		t.Fatal("second signal did not close the skip channel")
	}
}

// TestRelaySignals_ServeDoneStopsRelay pins the relay's teardown: once
// Serve has returned, a late signal neither cancels anything nor closes the
// skip channel — the relay is stopped, so signals arriving after serving
// ended are dropped harmlessly.
func TestRelaySignals_ServeDoneStopsRelay(t *testing.T) {
	sigCh := make(chan os.Signal, 2)
	cancelled := make(chan struct{}, 1)
	skip := make(chan struct{})
	serveDone := make(chan struct{})
	close(serveDone)

	go relaySignals(sigCh, func() { cancelled <- struct{}{} }, skip, serveDone)

	time.Sleep(50 * time.Millisecond) // let the relay observe serveDone and exit
	sigCh <- syscall.SIGTERM
	time.Sleep(50 * time.Millisecond)

	select {
	case <-cancelled:
		// The signal raced the relay's exit and was acted on before the relay
		// stopped; that is harmless — serve already returned. Only the skip
		// channel must stay untouched.
	case <-time.After(50 * time.Millisecond):
		// The relay exited before the signal: nothing acted on it.
	}
	select {
	case <-skip:
		t.Fatal("skip channel closed after serve returned, want the stopped relay to drop late signals")
	default:
	}
}

// TestRegisterTool_RejectsBadRegistrations pins the registration-time
// failure modes Phase 3 can hit by copy-paste: a nil tool, a nil handler,
// and a duplicate tool name all panic naming the offense, at registration
// (init) time rather than at first serve.
func TestRegisterTool_RejectsBadRegistrations(t *testing.T) {
	resetTestTools(t) // the duplicate-name subtest leaves test_dup_tool registered
	t.Run("nil tool", func(t *testing.T) {
		defer func() {
			recover()
		}()
		RegisterTool[struct{}, struct{}](nil, func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
			return nil, struct{}{}, nil
		})
		t.Fatal("RegisterTool(nil tool) did not panic")
	})

	t.Run("nil handler", func(t *testing.T) {
		defer func() {
			recover()
		}()
		RegisterTool[struct{}, struct{}](&mcp.Tool{Name: "test_nil_handler"}, nil)
		t.Fatal("RegisterTool(nil handler) did not panic")
	})

	t.Run("duplicate name", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("duplicate RegisterTool did not panic")
			}
			if msg := fmt.Sprint(r); !strings.Contains(msg, "test_dup_tool") || !strings.Contains(msg, "already registered") {
				t.Errorf("duplicate RegisterTool panic = %q, want it to name the tool and the duplicate", msg)
			}
		}()
		RegisterTool(&mcp.Tool{Name: "test_dup_tool"}, func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
			return nil, struct{}{}, nil
		})
		RegisterTool(&mcp.Tool{Name: "test_dup_tool"}, func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
			return nil, struct{}{}, nil
		})
		t.Fatal("duplicate RegisterTool did not panic")
	})
}
