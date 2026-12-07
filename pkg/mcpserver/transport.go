package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/store"
)

// drainWindow is the FR-005 bounded drain window: after a shutdown trigger
// (SIGINT, SIGTERM, or stdin close) new requests are refused immediately and
// in-flight tool handlers get this long to finish before they are cancelled.
const drainWindow = 10 * time.Second

// responseSettleWindow bounds the pause, on the graceful drain path only,
// between the last in-flight handler returning and the wire-level close
// beginning. The SDK writes a tool call's response after its handler
// returns, and the connection refuses writes from the moment Close starts,
// so closing the instant the tracker goes idle could refuse the final
// handlers' responses. The settle covers the handler-return-to-write
// distance — a few stack frames, microseconds in practice — with orders of
// magnitude of margin; a second signal skips it.
const responseSettleWindow = 100 * time.Millisecond

// auditClassDispatchShutdown is the sanitized classification the dispatch
// layer attaches to the one handler failure it owns: an invocation refused
// because shutdown had begun (mcp-server FR-005's immediate refusal), so
// the handler never ran. Like every audit class it is a package-produced
// constant — operation then category, per mcp-profiles-FR-004's examples —
// so the audit line's error field can never echo user-supplied values the
// way the refusal's verbatim error text may not.
const auditClassDispatchShutdown = "dispatch: shutdown"

// auditFlushFloor is the minimum window shutdown gives the audit logger's
// Close (mcp-profiles-FR-004): the flush joins the FR-005 drain budget —
// whatever remains of the drain window — but never less than this, so a
// healthy sink still flushes the bounded backlog (at most 256 marshaled
// lines, microseconds of work) even when the drain consumed the whole
// window. A blocked sink loses the floor's worth of time and no more;
// audit output must not delay the drain, and with this bound it cannot
// delay it meaningfully either.
const auditFlushFloor = 100 * time.Millisecond

// serverName and serverVersion identify this server in the MCP handshake's
// initialize exchange. The version is informational; build stamping is a CLI
// concern (internal/cli's ldflags variables), not a library one, so the
// library reports a static value.
const (
	serverName    = "get-out"
	serverVersion = "dev"
)

// registrationValidatorName names the throwaway SDK server RegisterTool binds
// onto once to validate a registration eagerly; see RegisterTool.
const registrationValidatorName = "get-out-registration-validator"

// ErrShuttingDown is the sentinel every tool dispatch is refused with once
// shutdown has begun: new requests do not reach handlers after a shutdown
// trigger (mcp-server FR-005's "new requests are refused immediately").
var ErrShuttingDown = errors.New("server is shutting down")

// errDrainWindowExpired is the cancellation cause in-flight handlers receive
// when the drain window expires with them still running (FR-005).
var errDrainWindowExpired = errors.New("shutdown drain window expired, tool call cancelled")

// errImmediateShutdown is the cancellation cause in-flight handlers receive
// when a second signal skips the drain window (FR-005).
var errImmediateShutdown = errors.New("second shutdown signal, tool call cancelled immediately")

// ToolHandler is the contract every tool handler in this package implements
// (design decision 4: handlers are thin adapters over one View method). It is
// the typed surface the MCP SDK's generic AddTool calls after it has already
// unmarshaled and schema-validated the tool's input arguments, so the input a
// handler receives satisfies the tool's JSON Schema by construction.
//
// The dispatch wrapper every handler runs inside (RegisterTool's bind
// closure) emits exactly one audit line per invocation
// (mcp-profiles-FR-004) — success, validation error, and not-found alike —
// so handlers never log themselves and never see the audit logger.
//
// The handler receives the allowlist-gated view and the server's Presenter,
// never the server or a writable store handle — mcp-server FR-003's rule
// that no query path bypasses the View is structural here (and design
// decision 7: handlers stay testable against a fixture-constructed View
// with no server or transport in the loop). The presenter is the one New
// built from the configured workspace URL (the task 5.1 permalink wiring),
// so content tools present permalinks exactly when the operator configured
// a workspace URL and never construct their own presentation state. The
// view stays usable after Close on purpose: a query against a closed store
// surfaces the store's closed-handle error, never a panic.
//
// Error semantics (mcp-tools FR-006, matching the SDK's ToolHandlerFor
// behavior): a handler error is packed into a tool-level CallToolResult with
// IsError set — it is a tool error, not a JSON-RPC protocol error and never a
// crash — and every error SHOULD name the operation (for example
// "get_thread: ..."), including errors returned because ctx was cancelled.
// Handlers MUST respect ctx cancellation: the drain window (FR-005) cancels
// this context when the window expires or a second signal arrives.
type ToolHandler[In, Out any] func(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error)

// ServerToolHandler is ToolHandler's server-scoped variant: the handler
// receives the Server itself rather than just its View and Presenter. It
// exists for the one tool whose dependencies live on the server rather
// than in a message query path — semantic_search, which embeds the query
// through the server's configured embeddings client and scans the
// server's embeddings store before hydrating its hits through the same
// allowlist-gated View every other tool reads (FR-007). The
// server-scoped surface stays the exception: the View rule (mcp-server
// FR-003) still governs every message read, and handlers that need only
// a View keep ToolHandler's narrower, more testable shape. Error
// semantics and ctx rules are ToolHandler's.
type ServerToolHandler[In, Out any] func(ctx context.Context, srv *Server, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error)

// toolRegistration is one registry entry: the tool definition plus the
// generic-adapter closure that binds it (with in-flight tracking, the
// shutdown dispatch gate, and the per-invocation audit line) to an SDK
// server. The closure exists because Go cannot store a generic function
// instantiation in a slice; RegisterTool creates it once, at registration,
// where the type parameters are known.
type toolRegistration struct {
	tool *mcp.Tool
	bind func(sdk *mcp.Server, srv *Server, tracker *handlerTracker, audit AuditLogger)
}

// The package-level tool registry is the one deliberate exception to the
// convention pack's no-mutable-package-state rule (CS-007), and it exists for
// a merge-topology reason: the tool handlers land one file per tool (the
// five query tools as tasks 3.3-3.7, semantic_search with 009), each
// developed in its own worktree, and none of them may edit
// a shared file to be seen by the server. Each per-tool file therefore
// registers itself from its init function — the same pattern database/sql
// drivers and image formats use — and serve binds whatever the registry holds
// at serve time. The registry is append-only, mutex-guarded, and sorted by
// tool name when bound, so serving stays deterministic.
var (
	registryMu    sync.Mutex
	registryTools []toolRegistration
	registryNames = map[string]struct{}{}
)

// RegisterServerTool registers tool and its server-scoped typed handler
// for every server this package serves. It is the registration primitive
// carrying the validation, in-flight tracking, and shutdown gating;
// RegisterTool is its View-and-Presenter form. The exact shape a
// server-scoped per-tool file follows is:
//
//	func init() {
//	    RegisterServerTool(&mcp.Tool{
//	        Name:        "semantic_search",
//	        Description: "semantic search over archived messages",
//	    }, handleSemanticSearch)
//	}
//
//	func handleSemanticSearch(ctx context.Context, srv *Server, req *mcp.CallToolRequest, in semanticSearchInput) (*mcp.CallToolResult, semanticSearchOutput, error) {
//	    // validate in, embed and scan through the server's embeddings
//	    // surface, hydrate and present through the View and Presenter
//	}
//
// with the input and output structs and the handler living entirely in
// that file. Registration is expected during package init; nothing in
// this package re-reads the registry until a Server serves, so
// registrations racing with an active serve are not ordered.
//
// RegisterServerTool panics — like database/sql.Register and the SDK's
// own mcp.AddTool — on a registration bug: a nil tool or handler, a
// duplicate tool name, or a definition the SDK rejects (an invalid name,
// or an In type whose JSON Schema cannot be inferred). These are
// programming errors best caught at init time with the offending tool
// named, not at first serve. The panics are raised while no registry lock
// is held, so a recovered panic cannot leave the registry deadlocked.
func RegisterServerTool[In, Out any](tool *mcp.Tool, handler ServerToolHandler[In, Out]) {
	if tool == nil {
		panic("mcpserver: RegisterServerTool called with a nil tool")
	}
	if handler == nil {
		panic(fmt.Sprintf("mcpserver: RegisterServerTool called for tool %q with a nil handler", tool.Name))
	}

	reg := toolRegistration{
		tool: tool,
		bind: func(sdk *mcp.Server, srv *Server, tracker *handlerTracker, audit AuditLogger) {
			mcp.AddTool(sdk, tool, func(ctx context.Context, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
				started := time.Now()
				dispatchCtx, finish, err := tracker.begin(tool.Name, ctx)
				if err != nil {
					// The dispatch was refused mid-shutdown (mcp-server
					// FR-005's immediate refusal): the handler never ran,
					// but the invocation still owes its one audit line,
					// classified by the only failure the dispatch layer
					// owns. The caller receives the refusal error
					// unchanged — the marker rides a copy, and the
					// original error keeps its text.
					auditDispatch(audit, tool.Name, req.ID, started, withAuditClass(err, auditClassDispatchShutdown))
					var zero Out
					return nil, zero, err
				}
				defer finish()
				result, out, handlerErr := handler(dispatchCtx, srv, req, input)
				// Exactly one line per invocation regardless of outcome
				// (mcp-profiles-FR-004): success, handler validation
				// error, not-found, and store failure all land here, once.
				// The error reaches the classifier exactly as the handler
				// returned it — a withAuditClass-marked class prints, an
				// unmarked one falls to the fixed auditUnclassified
				// constant, and the verbatim text (which mcp-tools-FR-006
				// lets name user-supplied values) never reaches the line.
				auditDispatch(audit, tool.Name, req.ID, started, handlerErr)
				return result, out, handlerErr
			})
		},
	}

	// Dry-run the binding on a throwaway SDK server so an invalid definition
	// panics here, at registration, instead of at the first serve. The
	// throwaway server is never connected, so its handler is never invoked
	// and the nil server, tracker, and audit logger are never dereferenced.
	reg.bind(mcp.NewServer(&mcp.Implementation{Name: registrationValidatorName}, nil), nil, nil, nil)

	if !addRegistration(tool.Name, reg) {
		panic(fmt.Sprintf("mcpserver: RegisterServerTool: tool %q is already registered", tool.Name))
	}
}

// RegisterTool registers tool and its typed handler — the View-and-
// Presenter form — for every server this package serves. It is the
// registration surface the per-tool files use; the exact shape they
// follow is:
//
//	func init() {
//	    RegisterTool(&mcp.Tool{
//	        Name:        "search_messages",
//	        Description: "full-text search over archived messages",
//	    }, handleSearchMessages)
//	}
//
//	func handleSearchMessages(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, searchOutput, error) {
//	    // validate in, translate to a View call, shape the response
//	}
//
// with the input and output structs and the handler living entirely in
// that file. RegisterTool delegates to RegisterServerTool with an adapter
// that opens the server-scoped handler's narrower View-and-Presenter
// surface, so both forms share one registration, in-flight tracking, and
// shutdown path. It panics under the same conditions RegisterServerTool
// does, including on a nil ToolHandler — the adapter would otherwise
// defer that panic to the first dispatch.
func RegisterTool[In, Out any](tool *mcp.Tool, handler ToolHandler[In, Out]) {
	if handler == nil {
		panic(fmt.Sprintf("mcpserver: RegisterTool called for tool %q with a nil handler", tool.Name))
	}
	RegisterServerTool(tool, func(ctx context.Context, srv *Server, req *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		return handler(ctx, srv.View(), srv.Presenter(), req, input)
	})
}

// addRegistration appends reg to the package registry under the registry
// mutex and reports whether name was new; false means a duplicate, which the
// caller turns into a registration panic. The mutex is released before the
// caller can panic so a recovered panic cannot leave it held.
func addRegistration(name string, reg toolRegistration) bool {
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registryNames[name]; dup {
		return false
	}
	registryNames[name] = struct{}{}
	registryTools = append(registryTools, reg)
	return true
}

// registeredTools returns a name-sorted snapshot of the registry so every
// serve binds the same set in the same order regardless of registration
// (init) order.
func registeredTools() []toolRegistration {
	registryMu.Lock()
	defer registryMu.Unlock()
	tools := slices.Clone(registryTools)
	slices.SortFunc(tools, func(a, b toolRegistration) int {
		return cmp.Compare(a.tool.Name, b.tool.Name)
	})
	return tools
}

// handlerEntry is one in-flight tool dispatch: the tool name (so cancellation
// causes can name the operation) and the cancel function for the context the
// handler is running under.
type handlerEntry struct {
	tool   string
	cancel context.CancelCauseFunc
}

// handlerTracker is the FR-005 in-flight bookkeeping for one serve: it counts
// entered handlers, exposes an idle channel that closes whenever that count
// reaches zero, gates new dispatches once shutdown has begun, and can cancel
// every in-flight handler's context with a cause naming the tool and the
// shutdown reason. Handler contexts are derived per dispatch from the SDK's
// request context (so client-side cancellation still propagates) and are
// cancelled here only when the drain window expires or a second signal skips
// it — the SDK's own Close never cancels tool handlers, so the bounded window
// is this package's to enforce.
type handlerTracker struct {
	mu       sync.Mutex
	inflight int
	idle     chan struct{}
	entries  map[int]handlerEntry
	nextID   int
	refusing bool
}

// newHandlerTracker returns a tracker whose idle channel starts closed
// (zero handlers in flight).
func newHandlerTracker() *handlerTracker {
	idle := make(chan struct{})
	close(idle)
	return &handlerTracker{
		idle:    idle,
		entries: make(map[int]handlerEntry),
	}
}

// begin admits a new dispatch of tool under parent, returning the context the
// handler must run with and the finish function the caller must invoke (once,
// via defer) when the handler returns. It reports an error wrapping
// ErrShuttingDown once shutdown has begun, which the dispatch wrapper returns
// as a tool-level error — the request never reaches the handler.
func (t *handlerTracker) begin(tool string, parent context.Context) (context.Context, func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.refusing {
		return nil, nil, fmt.Errorf("%s: %w", tool, ErrShuttingDown)
	}
	t.inflight++
	if t.inflight == 1 {
		t.idle = make(chan struct{})
	}
	ctx, cancel := context.WithCancelCause(parent)
	id := t.nextID
	t.nextID++
	t.entries[id] = handlerEntry{tool: tool, cancel: cancel}
	finish := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.entries, id)
		t.inflight--
		if t.inflight == 0 {
			close(t.idle)
		}
	}
	return ctx, finish, nil
}

// idleCh returns the current idle channel, closed when no handlers are in
// flight (and re-armed, as a fresh channel, when a new dispatch begins).
func (t *handlerTracker) idleCh() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.idle
}

// refuseNew marks the tracker as shutting down so subsequent begin calls
// fail: after a shutdown trigger no new request reaches a handler
// (FR-005's immediate refusal).
func (t *handlerTracker) refuseNew() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refusing = true
}

// cancelAll cancels every in-flight handler's context with a cause naming
// the tool and the shutdown reason, so a handler that surfaces
// context.Cause (or wraps its ctx error) produces the tool error naming the
// operation FR-005 requires. Handlers that ignore their context are simply
// abandoned — shutdown does not wait for them.
func (t *handlerTracker) cancelAll(reason error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, entry := range t.entries {
		entry.cancel(fmt.Errorf("%s: %w", entry.tool, reason))
	}
}

// Serve serves MCP over stdio (mcp-server FR-004) until SIGINT, SIGTERM, or
// client disconnect (stdin close), then drains in-flight handlers per
// FR-005: new requests are refused immediately, in-flight handlers get the
// 10-second drain window, handlers still running when the window expires are
// cancelled, a second signal skips the window, and the database handle is
// closed before returning. An orderly shutdown — however triggered — returns
// nil so the calling command exits 0 (FR-005); only a failure closing the
// database makes Serve return an error after serving has begun.
//
// Serve owns signal wiring for the common launch (the MCP config runs
// `get-out serve` directly); callers that need to drive termination
// themselves — the CLI command, tests — pass their own context to
// ServeContext instead.
func (s *Server) Serve() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	skip := make(chan struct{})
	serveDone := make(chan struct{})
	defer close(serveDone)
	go relaySignals(sigCh, cancel, skip, serveDone)

	return s.serve(ctx, skip, &mcp.StdioTransport{}, drainWindow)
}

// ServeContext serves MCP over stdio like Serve but terminates on ctx's
// cancellation instead of wiring signals: the first cancellation begins the
// same FR-005 graceful drain (refuse, window, cancel, close). Client
// disconnect (stdin close) terminates it the same way. Callers that want the
// second-signal skip semantics on top of their own context must keep a signal
// relay of their own and use Serve, which has one.
func (s *Server) ServeContext(ctx context.Context) error {
	return s.serve(ctx, nil, &mcp.StdioTransport{}, drainWindow)
}

// relaySignals maps the FR-005 signal sequence onto the shutdown machinery:
// the first signal cancels the serving context (graceful drain begins), and a
// second signal closes skip, which abandons the drain window immediately.
//
// signal.NotifyContext alone cannot express the second step: it stops
// relaying once the first signal cancels the context, so a second signal
// would be swallowed by the buffered channel instead of skipping the window.
// A live two-stage relay over signal.Notify is the smallest mechanism that
// implements both. serveDone stops the relay when Serve returns so neither
// the goroutine nor the signal behavior outlives the server; a signal
// arriving after Serve returned is harmlessly dropped.
func relaySignals(sigCh <-chan os.Signal, cancel context.CancelFunc, skip chan<- struct{}, serveDone <-chan struct{}) {
	select {
	case <-sigCh:
	case <-serveDone:
		return
	}
	cancel()
	select {
	case <-sigCh:
	case <-serveDone:
	}
	close(skip)
}

// serve is the transport-injectable core both Serve and ServeContext
// delegate to (design decision 7's transport abstraction, inverted: instead
// of hiding the SDK behind an interface, the lifecycle is parameterized over
// the SDK's own Transport so tests drive it over in-memory transports). The
// window parameter exists so tests can exercise the drain mechanics without
// waiting the production 10 seconds; the public entry points always pass
// drainWindow. Each call also constructs its own audit logger from the
// server's pinned profile and Options.AuditSink sink (mcp-profiles-FR-004),
// threads it through every tool dispatch, and closes it inside shutdown's
// drain — see newServeAuditLogger.
func (s *Server) serve(ctx context.Context, skip <-chan struct{}, transport mcp.Transport, window time.Duration) error {
	if window <= 0 {
		window = drainWindow
	}

	tracker := newHandlerTracker()
	// One audit logger per serve call (mcp-profiles-FR-004): it carries the
	// profile New pinned at startup — including the "--allowlist"
	// provenance marker when the flag won the FR-002 precedence — and its
	// writer goroutine lives exactly as long as this serve, closed inside
	// shutdown's FR-005 drain.
	audit := newServeAuditLogger(s)
	sdk := bindRegisteredTools(s, tracker, audit)

	watched := &peerWatchTransport{Transport: transport, peerGone: make(chan struct{})}
	session, err := sdk.Connect(ctx, watched, nil)
	if err != nil {
		// Nothing was dispatched, so the flush settles immediately — but
		// the writer goroutine must not outlive the failed serve.
		_ = audit.Close(window)
		return fmt.Errorf("serve: connect stdio transport: %w", err)
	}

	sessionDone := make(chan error, 1)
	go func() { sessionDone <- session.Wait() }()

	// Block until a termination trigger: caller cancellation (a signal, via
	// Serve's relay or the CLI's context), full session end (client closed
	// after its in-flight requests drained), or the read side ending (stdin
	// close — including the case where a stuck handler keeps the session
	// from ever completing on its own). All three lead to the same FR-005
	// drain sequence; the session's own end error is deliberately absorbed:
	// a peer that hangs up is an orderly trigger, not a failure, and
	// FR-005's exit contract reserves non-zero for startup validation.
	select {
	case <-ctx.Done():
	case <-sessionDone:
	case <-watched.peerGone:
	}
	return s.shutdown(session, tracker, audit, skip, window)
}

// shutdown runs FR-005's termination sequence after a trigger: refuse new
// requests immediately, give in-flight handlers the bounded drain window,
// cancel what is still running when the window expires or a second signal
// arrives, then close the database handle and report orderly completion
// (nil). In-flight handlers are tracked by this package's handlerTracker —
// the SDK's own Close waits for handlers but refuses their response writes
// from the moment it starts, so it alone could neither bound shutdown nor
// deliver the results of handlers that finish inside the window.
//
// The ordering that makes both work: new requests are refused at the
// dispatch gate the instant the trigger arrives (delivered as tool errors —
// "server is shutting down" — while the wire is still writable), the wire
// stays open through the drain so in-flight handlers' responses reach their
// callers, and the wire-level close (which refuses everything) begins only
// once the drain has completed.
//
// A handler that outlives its cancellation is abandoned, not waited for:
// the database closes underneath it and its later View queries surface the
// store's closed-handle errors as tool errors (never a panic), which is the
// property server.View documents. That also means the background close on
// the window-expiry paths may outlive this call by as long as a stuck
// handler runs — bounded in practice by the process exiting when the
// command returns.
//
// The audit logger's Close joins this sequence inside the same FR-005
// budget (mcp-profiles-FR-004): after the drain settles, the writer
// goroutine gets whatever remains of the window (floored at
// auditFlushFloor) to flush the lines completed handlers enqueued, and any
// line that does not make it is abandoned — audit output never delays the
// drain, and an abandoned line never fails the orderly nil exit.
func (s *Server) shutdown(session *mcp.ServerSession, tracker *handlerTracker, audit AuditLogger, skip <-chan struct{}, window time.Duration) error {
	started := time.Now()
	tracker.refuseNew()

	timer := time.NewTimer(window)
	defer timer.Stop()

	select {
	case <-tracker.idleCh():
		// All in-flight handlers returned within the window and their
		// responses are on (or momentarily from) the wire. Give the SDK's
		// post-handler response writes the settle bound, then close: the
		// connection is quiet, so the SDK's Close — which refuses new wire
		// requests — completes promptly.
		settle := time.NewTimer(responseSettleWindow)
		defer settle.Stop()
		select {
		case <-settle.C:
		case <-skip:
		}
		session.Close()
	case <-timer.C:
		// Window expired with handlers still running: cancel them so their
		// callers receive tool errors naming the operation (FR-005). The
		// wire close runs in the background because the SDK's Close waits
		// for in-flight handlers and a handler that ignores its context
		// must not hold shutdown past the window.
		tracker.cancelAll(errDrainWindowExpired)
		go session.Close()
	case <-skip:
		// Second signal: skip the drain window entirely (immediate cancellation).
		tracker.cancelAll(errImmediateShutdown)
		go session.Close()
	}
	// The audit flush joins the FR-005 drain budget: the writer goroutine
	// gets what remains of the window, floored at auditFlushFloor so a
	// healthy sink still flushes when the drain consumed the budget. Close's
	// error only names abandoned lines — audit output is best-effort
	// (FR-004), so it must not turn an orderly shutdown into a non-zero
	// exit — and a line enqueued by a handler abandoned mid-cancellation is
	// dropped by the logger's quit guard rather than awaited here.
	flushBudget := window - time.Since(started)
	if flushBudget < auditFlushFloor {
		flushBudget = auditFlushFloor
	}
	_ = audit.Close(flushBudget)
	return s.Close()
}

// bindRegisteredTools constructs the SDK server every serve runs: a fresh
// mcp.Server identified as get-out, with every registered tool bound
// through its registration adapter — in-flight tracking, the shutdown
// dispatch gate, and the one audit line per invocation (mcp-profiles-FR-004)
// all riding the same adapter. The MCP handshake is the SDK's (the client's
// initialize exchange is answered by the session), input validation is the
// SDK's typed AddTool path, and no HTTP or SSE transport is constructed
// anywhere in this package — the only transports ever connected are the
// stdio transport the public entry points pass and the in-memory and pipe
// transports tests inject (FR-004's "SSE/HTTP MUST NOT be present").
func bindRegisteredTools(srv *Server, tracker *handlerTracker, audit AuditLogger) *mcp.Server {
	sdk := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Title:   "get-out archive server",
		Version: serverVersion,
	}, nil)
	for _, reg := range registeredTools() {
		reg.bind(sdk, srv, tracker, audit)
	}
	return sdk
}

// newServeAuditLogger constructs the audit logger one serve call owns
// (mcp-profiles-FR-004, design decision 5): the profile name New pinned at
// startup — carried verbatim on every line, including the
// allowlistFlagProfile marker when --allowlist won the FR-002 precedence —
// and the sink Options.AuditSink injected, defaulting to the process's
// stderr (stdout is the MCP wire and never carries diagnostics). The
// logger's lifetime is the serve call's: shutdown closes it inside the
// FR-005 drain, so a server served twice runs two loggers, never a shared
// one.
func newServeAuditLogger(s *Server) AuditLogger {
	sink := s.auditSink
	if sink == nil {
		sink = os.Stderr
	}
	return NewAuditLogger(s.profile, sink)
}

// auditDispatch emits the single audit line one tool dispatch owes
// (mcp-profiles-FR-004): the tool name, the JSON-RPC request ID rendered
// for the line's request_id field, the wall time since the dispatch began,
// and the error the dispatch produced — nil on success, the refusal error
// on a shutdown refusal, the handler's error otherwise. A nil logger (the
// registration dry-run binds tools with one) is a no-op, keeping the
// dry-run's never-invoked guarantee from being load-bearing for audit
// safety; a live logger never blocks the dispatch regardless of sink
// health.
func auditDispatch(audit AuditLogger, tool string, id jsonrpc.ID, started time.Time, err error) {
	if audit == nil {
		return
	}
	audit.Log(tool, auditRequestID(id), time.Since(started), err)
}

// auditRequestID renders a JSON-RPC request ID as the audit line's
// request_id field (mcp-profiles-FR-004): string IDs verbatim (bounded to
// 256 bytes on a rune boundary so a malicious multi-megabyte string ID
// cannot balloon the audit line), integer IDs as decimals, and the empty
// string for an invalid ID (a notification or an SDK-originated request,
// which a tools/call never is in practice). The rendered value is the
// correlation handle the client itself chose, so it is stable per
// invocation and safe to correlate with the MCP request.
func auditRequestID(id jsonrpc.ID) string {
	switch v := id.Raw().(type) {
	case string:
		if len(v) <= 256 {
			return v
		}
		// Cut where a rune starts: walk back while the byte at the cut is
		// a continuation byte, so the kept prefix ends on a whole rune
		// (stripping trailing continuation bytes alone would keep a
		// dangling lead byte and emit invalid UTF-8).
		cut := 256
		for cut > 0 && !utf8.RuneStart(v[cut]) {
			cut--
		}
		return v[:cut]
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

// peerWatchTransport wraps any mcp.Transport so the serve loop can observe
// the read side ending — stdin close, the FR-005 trigger the SDK surfaces
// only indirectly: ServerSession.Wait reports the connection's end, but the
// connection does not end while a handler is stuck, because the jsonrpc2
// layer waits for in-flight requests before completing. Watching the first
// read error closes that gap: a peer that hangs up terminates serving within
// the drain window even when a handler ignores its (already-cancelled)
// context.
type peerWatchTransport struct {
	mcp.Transport
	peerGone chan struct{}
}

// Connect implements mcp.Transport by wrapping the underlying connection's
// reads.
func (t *peerWatchTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &peerWatchConnection{Connection: conn, peerGone: t.peerGone}, nil
}

// peerWatchConnection is the Connection half of peerWatchTransport.
type peerWatchConnection struct {
	mcp.Connection
	peerGone  chan struct{}
	closeOnce sync.Once
}

// Read implements mcp.Connection, signalling peerGone exactly once when the
// underlying read fails (EOF from a disconnecting peer, or the error from
// our own close — which the serve loop has already left, making the signal a
// harmless no-op).
func (c *peerWatchConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if err != nil {
		c.closeOnce.Do(func() { close(c.peerGone) })
	}
	return msg, err
}
