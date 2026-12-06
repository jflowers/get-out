package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// auditQueueCapacity is the bounded buffer's capacity: the maximum number of
// pending audit lines (mcp-profiles-FR-004). The bound is the non-blocking
// mechanism's backstop — a handler that logs faster than the writer drains
// overflows here, and the overflow is dropped, never awaited.
const auditQueueCapacity = 256

// auditClassByteLimit bounds the sanitized error classification carried in
// the audit line's error field (mcp-profiles-FR-004): 256 bytes, so even a
// mis-wired classification cannot balloon the line.
const auditClassByteLimit = 256

// auditUnclassified is the classification logged for a non-nil error that
// carries no audit class marker (see withAuditClass). It is a fixed constant,
// never derived from the error's text, so an unmarked error — whose message
// may name user-supplied values per mcp-tools-FR-006 — cannot leak them into
// the audit line.
const auditUnclassified = "unclassified"

// AuditLogger is the per-invocation audit sink tool dispatch logs every tool
// call through (mcp-profiles-FR-004, design decision 5). Handlers see this
// interface, not the concrete type, so tool-handler tests run against a
// buffer or a no-op without touching the process's stderr; production wires
// the concrete constructor with os.Stderr (stdout is the MCP wire and never
// carries diagnostics).
//
// The contract is deliberately narrow: Log is best-effort, non-blocking by
// mechanism, and never fails; Close is the shutdown flush, bounded by the
// caller's drain deadline. Neither method may block a tool caller on sink
// I/O.
type AuditLogger interface {
	// Log records one tool invocation: the MCP tool name, the request ID
	// stable per invocation, the handler's wall time, and the error the
	// handler returned (nil on success). It enqueues the line on the bounded
	// buffer and returns immediately — a full buffer drops the line and
	// counts it rather than blocking — and it never propagates a sink
	// failure to the caller.
	Log(tool string, requestID string, duration time.Duration, err error)

	// Close stops accepting new lines and flushes the buffer under the
	// timeout bound, mirroring the mcp-server-FR-005 drain discipline: the
	// writer goroutine gets the full window to drain, and lines that do not
	// make it are abandoned — audit output must not delay the drain. It
	// returns nil when the writer settled within the window, and an error
	// naming the abandoned pending count when it did not. Close is
	// idempotent; a timeout <= 0 means the production drainWindow.
	Close(timeout time.Duration) error
}

// auditEvent is one queued invocation record, captured at Log time. The
// timestamp is taken when the handler's invocation is recorded, not when the
// writer goroutine reaches it, so a slow or blocked sink cannot shift the
// recorded time. The classification is already sanitized here — the writer
// goroutine owns only the marshal and the Write.
type auditEvent struct {
	ts        string
	tool      string
	requestID string
	duration  time.Duration
	class     string
}

// auditLine is the JSON shape of one audit line (mcp-profiles-FR-004): a
// single object terminated by a newline, carrying exactly the six spec'd
// fields and nothing else. There is deliberately no field for query text,
// filter values, message bodies, or any pre-redaction payload — the struct
// is the no-bodies guarantee, structurally, not by convention. Error is a
// pointer so success marshals as JSON null, and json.Marshal escapes any
// control characters in the string fields, keeping the one-line invariant
// even for adversarial values.
type auditLine struct {
	TS         string  `json:"ts"`
	Profile    string  `json:"profile"`
	Tool       string  `json:"tool"`
	RequestID  string  `json:"request_id"`
	DurationMS int64   `json:"duration_ms"`
	Error      *string `json:"error"`
}

// auditLogger is the AuditLogger implementation (design decision 5): one
// bounded channel of pending lines, one background writer goroutine that
// owns the marshal and the Write, drop-on-full, and contained sink failures.
// All shared state is channel- or atomic-mediated, so Log is safe for
// concurrent handler goroutines.
type auditLogger struct {
	// profile is the startup-pinned profile name carried on every line
	// (mcp-profiles-FR-003/FR-004): the --profile selection, the
	// allowlistFlagProfile marker when --allowlist won, or empty when
	// neither selected one. It is never mutated after construction.
	profile string

	// sink is where the writer goroutine writes marshaled lines: os.Stderr
	// in production, a buffer in tests. NewAuditLogger substitutes
	// io.Discard for nil so a nil sink stays contained by construction.
	sink io.Writer

	// lines is the bounded pending-line buffer (capacity
	// auditQueueCapacity). Log sends non-blocking; the writer goroutine
	// receives.
	lines chan auditEvent

	// quit is closed by Close to stop the writer goroutine's outer loop;
	// done is closed by the writer goroutine when it has settled.
	quit      chan struct{}
	done      chan struct{}
	closeOnce sync.Once

	// dropped counts lines dropped because the buffer was full — the count
	// FR-004 permits surfacing at shutdown, exposed via Dropped.
	dropped atomic.Uint64

	// pending counts enqueued lines the writer has not yet handled
	// (written, contained, or otherwise settled). Close's timeout error
	// reports it as the abandoned-line count.
	pending atomic.Int64
}

var _ AuditLogger = (*auditLogger)(nil)

// NewAuditLogger constructs the audit logger for one server process: the
// profile name New's resolution pinned at startup — carried verbatim on
// every line, including the "--allowlist" provenance marker when the flag
// won the FR-002 precedence — and the sink the single background writer
// goroutine owns. Production passes os.Stderr; tests pass a buffer. A nil
// sink is substituted with io.Discard, keeping the contained-failure
// guarantee trivially true.
func NewAuditLogger(profile string, sink io.Writer) AuditLogger {
	if sink == nil {
		sink = io.Discard
	}
	logger := &auditLogger{
		profile: profile,
		sink:    sink,
		lines:   make(chan auditEvent, auditQueueCapacity),
		quit:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go logger.writeLoop()
	return logger
}

// Log records one tool invocation per mcp-profiles-FR-004. It captures the
// timestamp and the sanitized error classification at call time, enqueues
// the event on the bounded buffer, and returns without ever touching the
// sink: a full buffer drops the line immediately (counted in Dropped) and a
// shutdown in progress drops it too — the handler calling Log is never
// blocked and never learns about sink health.
func (l *auditLogger) Log(tool string, requestID string, duration time.Duration, err error) {
	// Shutdown guard: once Close has begun, new lines are dropped rather
	// than racing the drain. The check is deliberately soft — a line that
	// sneaks past into the channel during the drain is simply flushed or
	// abandoned with the rest, both permitted best-effort outcomes.
	select {
	case <-l.quit:
		return
	default:
	}
	event := auditEvent{
		ts:        time.Now().UTC().Format(time.RFC3339),
		tool:      tool,
		requestID: requestID,
		duration:  duration,
		class:     classifyAuditError(err),
	}
	select {
	case l.lines <- event:
		l.pending.Add(1)
	default:
		l.dropped.Add(1)
	}
}

// Close flushes the audit buffer under the mcp-server-FR-005 drain
// discipline: it stops accepting new lines, gives the writer goroutine the
// timeout window to drain what is pending, and abandons any line that does
// not make it — audit output must not delay the drain. A timeout <= 0 means
// the production drainWindow, mirroring the transport's own window guard so
// a zero-valued timeout fails safe (the full window, not an instant
// abandon). It returns nil once the writer has settled and an error naming
// the abandoned pending count when the window expired first. Close is
// idempotent and safe to call again after a timeout — a later call re-waits
// for the same writer, which may have since unstuck.
func (l *auditLogger) Close(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = drainWindow
	}
	l.closeOnce.Do(func() { close(l.quit) })
	select {
	case <-l.done:
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("audit logger shutdown: %d line(s) abandoned after %s drain deadline", l.pending.Load(), timeout)
	}
}

// Dropped returns the count of lines dropped because the bounded buffer was
// full — the shutdown-time surface mcp-profiles-FR-004 permits. It is a
// monotonically increasing count over the logger's life.
func (l *auditLogger) Dropped() uint64 {
	return l.dropped.Load()
}

// writeLoop is the single background writer goroutine that owns the marshal
// and the Write (design decision 5): it drains the bounded buffer until
// quit closes, then drains whatever is still pending — that inner drain is
// the flush Close waits for — and settles by closing done. Every line is
// handed to writeLine, which contains marshal failures, write failures, and
// sink panics; the loop itself has no other failure mode.
func (l *auditLogger) writeLoop() {
	defer close(l.done)
	for {
		select {
		case event := <-l.lines:
			l.writeLine(event)
			l.pending.Add(-1)
		case <-l.quit:
			for {
				select {
				case event := <-l.lines:
					l.writeLine(event)
					l.pending.Add(-1)
				default:
					return
				}
			}
		}
	}
}

// writeLine marshals one event and writes it to the sink as a single
// newline-terminated JSON line. All failure modes are contained here
// (mcp-profiles-FR-004): a failed json.Marshal, a failed Write (closed
// stderr, full pipe), or a panic in the sink is swallowed and the line is
// dropped — nothing propagates past the writer goroutine to the tool
// caller. json.Marshal over the auditLine struct cannot fail for its field
// types; the error check is the defensive branch that keeps a future field
// type change contained too.
func (l *auditLogger) writeLine(event auditEvent) {
	defer func() {
		// A panicking sink must not take the writer goroutine (or the
		// process) down; the panic is deliberately not re-panicked and
		// the dropped line is the accepted cost (FR-004 containment).
		if r := recover(); r != nil {
			_ = r
		}
	}()
	classification := event.class
	line := auditLine{
		TS:         event.ts,
		Profile:    l.profile,
		Tool:       event.tool,
		RequestID:  event.requestID,
		DurationMS: event.duration.Milliseconds(),
		Error:      nil,
	}
	if classification != "" {
		line.Error = &classification
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		return
	}
	if _, err := l.sink.Write(append(encoded, '\n')); err != nil {
		return
	}
}

// The audit classifications the tool handlers and their validators attach
// to failure paths with withAuditClass (mcp-profiles-FR-004). Every class is
// a package-produced constant — the failing operation, then the category,
// per the requirement's own examples — never derived from user input, so
// the audit line's error field cannot echo the user-supplied values the
// tool error text itself may name (mcp-tools-FR-006 permits naming the
// offending field; FR-004 forbids echoing it). The vocabulary is declared
// in one block on purpose: the audit log is an operational surface, and a
// class a reviewer cannot find here does not exist.
const (
	// auditClassContextCancelled marks a handler that returned because its
	// context ended — client disconnect, a caller deadline, or the FR-005
	// drain window expiring beneath a running call.
	auditClassContextCancelled = "context: cancelled"

	// auditClassStoreQuery marks a View query failure beneath a tool: a
	// closed database handle, an I/O error, or a busy store, surfaced
	// through the store's opaque error returns.
	auditClassStoreQuery = "store: query"

	// auditClassPresentResponse marks the presentation layer's failure to
	// shape a tool response: author-name resolution or the 256 KiB
	// response cap.
	auditClassPresentResponse = "present: response"

	// auditClassValidationQuery marks a search_messages query rejected by
	// input validation.
	auditClassValidationQuery = "validation: query"

	// auditClassValidationConversation marks a conversation argument
	// rejected by input validation — the required argument of get_thread
	// and get_context, and the optional filter of search_messages.
	auditClassValidationConversation = "validation: conversation"

	// auditClassValidationFrom marks a search_messages from filter
	// rejected by input validation.
	auditClassValidationFrom = "validation: from"

	// auditClassValidationSince marks a search_messages since bound
	// rejected by input validation.
	auditClassValidationSince = "validation: since"

	// auditClassValidationUntil marks a search_messages until bound
	// rejected by input validation.
	auditClassValidationUntil = "validation: until"

	// auditClassValidationThreadTS marks a get_thread thread_ts argument
	// rejected by input validation.
	auditClassValidationThreadTS = "validation: thread_ts"

	// auditClassValidationDate marks a get_context date anchor rejected
	// by input validation: shape or calendar validity.
	auditClassValidationDate = "validation: date"

	// auditClassValidationAroundTS marks a get_context around_ts anchor
	// rejected by input validation.
	auditClassValidationAroundTS = "validation: around_ts"

	// auditClassValidationAnchor marks get_context's exactly-one-of rule:
	// both anchors set at once, or neither.
	auditClassValidationAnchor = "validation: anchor"

	// auditClassValidationID marks a get_user id argument rejected by
	// input validation.
	auditClassValidationID = "validation: id"
)

// auditClassError marks a tool error with its sanitized audit
// classification — the failing operation and category string
// mcp-profiles-FR-004 wants in the audit line (for example
// "validation: conversation" or "store: busy"). The wrapped error keeps its
// full text for the MCP caller, where mcp-tools-FR-006 permits naming the
// offending field; the marker carries only the classification the audit
// line may print.
type auditClassError struct {
	class string
	err   error
}

// Error returns the wrapped error's text unchanged, so the MCP caller sees
// the tool error exactly as before the marker was attached.
func (e *auditClassError) Error() string { return e.err.Error() }

// Unwrap keeps the error chain intact for errors.Is / errors.As inspection
// above the marker.
func (e *auditClassError) Unwrap() error { return e.err }

// withAuditClass attaches a sanitized audit classification to err. The
// marker rides the error chain without changing its text or its
// errors.Is/As behavior, so the MCP caller sees the tool error exactly as
// before while the audit line prints the class, never the error text.
//
// Classes attach where the failure's category is known (mcp-profiles
// FR-004): the validate*Input functions mark their rejections with the
// per-field auditClassValidation* constants — the handler's
// fmt.Errorf("%s: %w", tool, err) wrapping preserves the marker through
// Unwrap — and the handlers mark their context, store, and presentation
// failures with the auditClassContextCancelled, auditClassStoreQuery, and
// auditClassPresentResponse constants. An error no path marked still logs,
// as the fixed auditUnclassified fallback, so no failure path needs a
// marker to be audited. A nil err passes through unchanged.
func withAuditClass(err error, class string) error {
	if err == nil {
		return nil
	}
	return &auditClassError{class: class, err: err}
}

// classifyAuditError maps a handler error to the classification the audit
// line carries: the marked class when the error chain carries one, the
// fixed auditUnclassified constant when it does not, and "" (success, JSON
// null) for nil. The mapping never reads the error's text — an unmarked
// error may name user-supplied values per mcp-tools-FR-006 — so the audit
// line cannot echo them (mcp-profiles-FR-004).
func classifyAuditError(err error) string {
	if err == nil {
		return ""
	}
	var marked *auditClassError
	if errors.As(err, &marked) && marked.class != "" {
		return sanitizeAuditClass(marked.class)
	}
	return auditUnclassified
}

// sanitizeAuditClass bounds a classification to auditClassByteLimit bytes,
// backing off to a rune boundary so the bounded string stays valid UTF-8.
// Classifications are package-produced constants, so the bound is a
// defensive MUST from FR-004 rather than an expected path.
func sanitizeAuditClass(class string) string {
	if len(class) <= auditClassByteLimit {
		return class
	}
	bounded := class[:auditClassByteLimit]
	for len(bounded) > 0 && !utf8.RuneStart(bounded[len(bounded)-1]) {
		bounded = bounded[:len(bounded)-1]
	}
	return bounded
}
