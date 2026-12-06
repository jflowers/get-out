package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The audit logger suite (task 2.2): mcp-profiles-FR-004 over
// pkg/mcpserver/audit.go. One test per requirement the FR names:
//
//   - line shape and field set — TestAuditLogger_SuccessLineCarriesSpecFields
//   - sanitized error classification, no user values, 256-byte bound —
//     TestAuditLogger_ErrorClassificationSanitized
//   - startup profile on every line, --allowlist provenance —
//     TestAuditLogger_EveryLineCarriesStartupProfile
//   - shutdown flush, order, and completion —
//     TestAuditLogger_CloseFlushesPendingLinesInOrder
//   - blocked sink never blocks the handler, shutdown within the drain
//     bound — TestAuditLogger_BlockedSinkNeverBlocksHandler
//   - contained sink failures (Write error, sink panic) —
//     TestAuditLogger_SinkFailuresContained
//   - Log after Close is dropped, not written —
//     TestAuditLogger_LogAfterCloseIsDropped
//   - concurrent Log callers all logged —
//     TestAuditLogger_ConcurrentInvocationsAllLogged
//
// Every test drives the logger through its public surface
// (NewAuditLogger/Log/Close) with a buffer or scripted sink, never stderr,
// per the FR's testability rule.

// auditFieldSet is the exact key set one audit line may carry
// (mcp-profiles-FR-004): six fields, no message bodies, no query text, no
// filter values. Tests assert set equality against it so a future field
// addition or leak fails here first.
var auditFieldSet = []string{"ts", "profile", "tool", "request_id", "duration_ms", "error"}

// decodeAuditLine parses one raw audit line into a generic map. It fails
// the test on malformed JSON, so every assertion downstream starts from a
// line that actually parsed.
func decodeAuditLine(t *testing.T, raw string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode audit line %q: %v", raw, err)
	}
	return decoded
}

// splitAuditLines splits a flushed sink's contents into individual lines.
// The contents must already be settled — read only after Close returned
// nil — which is the happens-before edge that makes the unsynchronized
// buffer reads race-free.
func splitAuditLines(t *testing.T, contents string) []string {
	t.Helper()
	if contents == "" {
		return nil
	}
	if !strings.HasSuffix(contents, "\n") {
		t.Fatalf("audit output %q is not newline-terminated", contents)
	}
	return strings.Split(strings.TrimSuffix(contents, "\n"), "\n")
}

// assertAuditFieldSet checks the decoded line carries exactly the six
// spec'd keys — the structural no-bodies guarantee (no query, no message
// text, no filter value can appear as a field).
func assertAuditFieldSet(t *testing.T, decoded map[string]any, raw string) {
	t.Helper()
	if len(decoded) != len(auditFieldSet) {
		t.Fatalf("audit line %q carries %d fields, want exactly %d (%v)", raw, len(decoded), len(auditFieldSet), auditFieldSet)
	}
	for _, field := range auditFieldSet {
		if _, ok := decoded[field]; !ok {
			t.Fatalf("audit line %q is missing field %q", raw, field)
		}
	}
}

// blockingSink is an audit sink whose Write blocks until block closes, then
// fails: the FR-004 blocked-sink scenario (a full pipe). entered is closed
// on the first Write call so a test can deterministically observe the
// writer goroutine is stuck inside the sink before it floods the buffer.
type blockingSink struct {
	block   chan struct{}
	entered chan struct{}
	once    sync.Once
}

// newBlockingSink constructs a blockingSink ready to stick the first (and
// every subsequent) Write.
func newBlockingSink() *blockingSink {
	return &blockingSink{
		block:   make(chan struct{}),
		entered: make(chan struct{}),
	}
}

// Write blocks until the sink is released, so the writer goroutine calling
// it cannot make progress.
func (s *blockingSink) Write(p []byte) (int, error) {
	s.once.Do(func() { close(s.entered) })
	<-s.block
	return 0, errors.New("blocking sink: write abandoned")
}

// slowSink is an audit sink that delays each Write before recording it,
// keeping the writer goroutine busy so later lines queue behind the flush
// Close waits for. Only the writer goroutine touches buf; tests read it
// after Close returned nil.
type slowSink struct {
	delay time.Duration
	buf   bytes.Buffer
}

// Write delays, then records the line.
func (s *slowSink) Write(p []byte) (int, error) {
	time.Sleep(s.delay)
	return s.buf.Write(p)
}

// String returns the recorded lines.
func (s *slowSink) String() string { return s.buf.String() }

// flakySink is a scripted audit sink: the first panics Writes panic, the
// next fails Writes fail, and every later Write records the line. The
// script is consumed in order, so a test gets deterministic containment
// coverage: panic, then error, then success on one logger.
type flakySink struct {
	panics    int
	fails     int
	writeText []string
}

// Write panics, fails, or records per the remaining script.
func (s *flakySink) Write(p []byte) (int, error) {
	if s.panics > 0 {
		s.panics--
		panic("flaky sink: simulated panic")
	}
	if s.fails > 0 {
		s.fails--
		return 0, errors.New("flaky sink: simulated write failure")
	}
	s.writeText = append(s.writeText, string(p))
	return len(p), nil
}

// TestAuditLogger_SuccessLineCarriesSpecFields pins the success line's
// shape (mcp-profiles-FR-004): one newline-terminated JSON object carrying
// exactly ts (RFC 3339 UTC), profile, tool, request_id, duration_ms, and a
// null error — and nothing else.
func TestAuditLogger_SuccessLineCarriesSpecFields(t *testing.T) {
	var sink bytes.Buffer
	logger := NewAuditLogger("herdr", &sink)

	logger.Log("list_conversations", "req-1", 12*time.Millisecond, nil)
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}

	raw := sink.String()
	lines := splitAuditLines(t, raw)
	if len(lines) != 1 {
		t.Fatalf("one invocation produced %d audit lines, want exactly 1: %q", len(lines), raw)
	}
	decoded := decodeAuditLine(t, lines[0])
	assertAuditFieldSet(t, decoded, lines[0])

	if decoded["profile"] != "herdr" {
		t.Errorf("profile = %v, want %q", decoded["profile"], "herdr")
	}
	if decoded["tool"] != "list_conversations" {
		t.Errorf("tool = %v, want %q", decoded["tool"], "list_conversations")
	}
	if decoded["request_id"] != "req-1" {
		t.Errorf("request_id = %v, want %q", decoded["request_id"], "req-1")
	}
	if decoded["duration_ms"] != float64(12) {
		t.Errorf("duration_ms = %v, want 12", decoded["duration_ms"])
	}
	if decoded["error"] != nil {
		t.Errorf("error = %v, want null on success", decoded["error"])
	}
	ts, ok := decoded["ts"].(string)
	if !ok {
		t.Fatalf("ts = %v, want a string", decoded["ts"])
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatalf("ts %q is not RFC 3339: %v", ts, err)
	}
	if parsed.Location() != time.UTC {
		t.Errorf("ts %q parsed to location %v, want UTC", ts, parsed.Location())
	}
}

// TestAuditLogger_ErrorClassificationSanitized pins the error field's
// contract (mcp-profiles-FR-004): a marked error logs its classification,
// an unmarked error logs the fixed unclassified constant, and neither ever
// echoes the error's own text — which may name user-supplied values the MCP
// caller is allowed to see but the audit line is not — and the
// classification is bounded to 256 bytes.
func TestAuditLogger_ErrorClassificationSanitized(t *testing.T) {
	oversizedClass := strings.Repeat("validation: ", 30)
	cases := []struct {
		name       string
		err        error
		wantError  string
		wantAbsent []string
	}{
		{
			name:       "marked class logged verbatim",
			err:        withAuditClass(fmt.Errorf("validate conversation %q: does not match pattern", "C06 SECRET INPUT"), "validation: conversation"),
			wantError:  "validation: conversation",
			wantAbsent: []string{"C06 SECRET INPUT", "does not match pattern"},
		},
		{
			name:       "unmarked error logs the fixed fallback, never its text",
			err:        fmt.Errorf("search failed: query was %q", "secret query text"),
			wantError:  auditUnclassified,
			wantAbsent: []string{"secret query text", "search failed"},
		},
		{
			name:       "wrapped marked class found through the chain",
			err:        fmt.Errorf("handle tool: %w", withAuditClass(errors.New("store is busy"), "store: busy")),
			wantError:  "store: busy",
			wantAbsent: []string{"store is busy"},
		},
		{
			name:       "classification bounded to 256 bytes",
			err:        withAuditClass(errors.New("boom"), oversizedClass),
			wantError:  oversizedClass[:auditClassByteLimit],
			wantAbsent: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sink bytes.Buffer
			logger := NewAuditLogger("researcher", &sink)

			logger.Log("search_messages", "req-err", 5*time.Millisecond, tc.err)
			if err := logger.Close(drainWindow); err != nil {
				t.Fatalf("Close: %v", err)
			}

			raw := sink.String()
			lines := splitAuditLines(t, raw)
			if len(lines) != 1 {
				t.Fatalf("one invocation produced %d audit lines, want exactly 1: %q", len(lines), raw)
			}
			decoded := decodeAuditLine(t, lines[0])
			got, ok := decoded["error"].(string)
			if !ok {
				t.Fatalf("error = %v, want the classification string %q", decoded["error"], tc.wantError)
			}
			if got != tc.wantError {
				t.Errorf("error = %q, want %q", got, tc.wantError)
			}
			if len(got) > auditClassByteLimit {
				t.Errorf("error classification is %d bytes, want at most %d", len(got), auditClassByteLimit)
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(raw, absent) {
					t.Errorf("audit output echoes %q, which must never appear: %q", absent, raw)
				}
			}
		})
	}
}

// TestAuditLogger_EveryLineCarriesStartupProfile pins that the
// construction-time profile name rides every line — success and error alike
// — including the "--allowlist" provenance marker a flag-started server
// pins instead of a profile name (mcp-profiles-FR-004, design decision 2).
func TestAuditLogger_EveryLineCarriesStartupProfile(t *testing.T) {
	var sink bytes.Buffer
	logger := NewAuditLogger("researcher", &sink)

	logger.Log("list_conversations", "req-1", time.Millisecond, nil)
	logger.Log("search_messages", "req-2", 2*time.Millisecond, withAuditClass(errors.New("boom"), "store: busy"))
	logger.Log("get_user", "req-3", time.Millisecond, nil)
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := splitAuditLines(t, sink.String())
	if len(lines) != 3 {
		t.Fatalf("three invocations produced %d audit lines, want 3", len(lines))
	}
	for i, line := range lines {
		decoded := decodeAuditLine(t, line)
		if decoded["profile"] != "researcher" {
			t.Errorf("line %d profile = %v, want %q on every line", i, decoded["profile"], "researcher")
		}
	}

	var flagSink bytes.Buffer
	flagLogger := NewAuditLogger(allowlistFlagProfile, &flagSink)
	flagLogger.Log("get_thread", "req-flag", time.Millisecond, nil)
	if err := flagLogger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}
	flagLines := splitAuditLines(t, flagSink.String())
	if len(flagLines) != 1 {
		t.Fatalf("one invocation produced %d audit lines, want 1", len(flagLines))
	}
	decoded := decodeAuditLine(t, flagLines[0])
	if decoded["profile"] != allowlistFlagProfile {
		t.Errorf("profile = %v, want the %q provenance marker", decoded["profile"], allowlistFlagProfile)
	}
}

// TestAuditLogger_CloseFlushesPendingLinesInOrder pins the shutdown flush:
// lines still queued when Close begins are written within the drain window,
// in invocation order (the buffer is FIFO and one goroutine owns the
// Write), and Close reports success once the writer settles.
func TestAuditLogger_CloseFlushesPendingLinesInOrder(t *testing.T) {
	sink := &slowSink{delay: 2 * time.Millisecond}
	logger := NewAuditLogger("herdr", sink)

	const invocations = 50
	for i := 0; i < invocations; i++ {
		logger.Log("search_messages", fmt.Sprintf("req-%02d", i), time.Duration(i)*time.Millisecond, nil)
	}
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := splitAuditLines(t, sink.String())
	if len(lines) != invocations {
		t.Fatalf("flush wrote %d audit lines, want %d", len(lines), invocations)
	}
	for i, line := range lines {
		decoded := decodeAuditLine(t, line)
		wantID := fmt.Sprintf("req-%02d", i)
		if decoded["request_id"] != wantID {
			t.Errorf("line %d request_id = %v, want %q (invocation order not preserved)", i, decoded["request_id"], wantID)
		}
		if decoded["profile"] != "herdr" {
			t.Errorf("line %d profile = %v, want %q", i, decoded["profile"], "herdr")
		}
	}
}

// TestAuditLogger_BlockedSinkNeverBlocksHandler is the FR-004 blocked-sink
// scenario: a sink whose Write blocks forever, a buffer filled past its
// bound, and a handler that must still return normally — lines are dropped,
// not awaited — while shutdown completes within its drain bound and
// reports the abandoned lines.
func TestAuditLogger_BlockedSinkNeverBlocksHandler(t *testing.T) {
	sink := newBlockingSink()
	logger := NewAuditLogger("herdr", sink)

	// The first line occupies the writer goroutine inside the blocked
	// sink; waiting for it to enter makes the counts below deterministic.
	logger.Log("get_thread", "req-stuck", time.Millisecond, nil)
	<-sink.entered

	// Fill the bounded buffer past its capacity: exactly
	// auditQueueCapacity sends fit, every one after that must drop
	// immediately. A Log that blocked here would fail the deadline below
	// (and deadlock the test).
	const flood = auditQueueCapacity + 64
	for i := 0; i < flood; i++ {
		start := time.Now()
		logger.Log("search_messages", fmt.Sprintf("req-flood-%d", i), time.Millisecond, nil)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("Log blocked for %s against a blocked sink — drop-on-full is violated", elapsed)
		}
	}
	concrete := logger.(*auditLogger)
	if dropped := concrete.Dropped(); dropped != 64 {
		t.Errorf("Dropped() = %d, want exactly %d dropped lines after filling the %d-line buffer", dropped, 64, auditQueueCapacity)
	}

	// Shutdown must return within its drain bound despite the stuck
	// writer, abandoning the pending lines and saying so.
	start := time.Now()
	err := logger.Close(50 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > drainWindow {
		t.Fatalf("Close took %s against a blocked sink, want completion within the %s drain bound", elapsed, drainWindow)
	}
	if err == nil {
		t.Fatalf("Close against a blocked sink returned nil, want the abandoned-lines error")
	}
	if !strings.Contains(err.Error(), "abandoned") {
		t.Errorf("Close error %q does not name the abandonment", err)
	}

	// Release the sink: the writer must settle, and a second Close —
	// the idempotent re-wait — must now report success.
	close(sink.block)
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("second Close after the sink was released: %v", err)
	}
}

// TestAuditLogger_SinkFailuresContained pins that a Write error and a sink
// panic are contained by the writer goroutine: neither propagates to the
// caller, and the goroutine keeps draining subsequent lines.
func TestAuditLogger_SinkFailuresContained(t *testing.T) {
	sink := &flakySink{panics: 1, fails: 1}
	logger := NewAuditLogger("herdr", sink)

	logger.Log("get_thread", "req-panic", time.Millisecond, nil)
	logger.Log("get_thread", "req-fail", time.Millisecond, nil)
	logger.Log("get_thread", "req-ok", time.Millisecond, nil)
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close after contained failures: %v", err)
	}

	if len(sink.writeText) != 1 {
		t.Fatalf("sink recorded %d lines, want 1 (first write panicked, second failed, third recorded)", len(sink.writeText))
	}
	decoded := decodeAuditLine(t, sink.writeText[0])
	if decoded["request_id"] != "req-ok" {
		t.Errorf("recorded line request_id = %v, want %q — the goroutine must keep draining after a contained panic and failure", decoded["request_id"], "req-ok")
	}
}

// TestAuditLogger_LogAfterCloseIsDropped pins the post-shutdown behavior:
// Close settles the writer, and a late Log call is dropped — it neither
// panics, nor blocks, nor reaches the sink.
func TestAuditLogger_LogAfterCloseIsDropped(t *testing.T) {
	var sink bytes.Buffer
	logger := NewAuditLogger("herdr", &sink)

	logger.Log("list_conversations", "req-1", time.Millisecond, nil)
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}

	logger.Log("list_conversations", "req-late", time.Millisecond, nil)
	lines := splitAuditLines(t, sink.String())
	if len(lines) != 1 {
		t.Fatalf("late Log reached the sink: %d lines written, want 1", len(lines))
	}
	if decoded := decodeAuditLine(t, lines[0]); decoded["request_id"] != "req-1" {
		t.Errorf("recorded line request_id = %v, want %q", decoded["request_id"], "req-1")
	}
}

// TestAuditLogger_ConcurrentInvocationsAllLogged pins that concurrent
// handler goroutines logging through one logger all get their line — the
// buffer is never full at this volume (well under capacity), so the run
// also exercises the channel-mediated sharing under the race detector.
func TestAuditLogger_ConcurrentInvocationsAllLogged(t *testing.T) {
	var sink bytes.Buffer
	logger := NewAuditLogger("herdr", &sink)

	const goroutines = 8
	const perGoroutine = 30 // 240 total, under the 256-line capacity: no drops
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				logger.Log("search_messages", fmt.Sprintf("g%d-i%d", g, i), time.Millisecond, nil)
			}
		}(g)
	}
	wg.Wait()
	if err := logger.Close(drainWindow); err != nil {
		t.Fatalf("Close: %v", err)
	}

	lines := splitAuditLines(t, sink.String())
	if len(lines) != goroutines*perGoroutine {
		t.Fatalf("logged %d audit lines, want %d", len(lines), goroutines*perGoroutine)
	}
	if dropped := logger.(*auditLogger).Dropped(); dropped != 0 {
		t.Errorf("Dropped() = %d, want 0 at a volume under the buffer capacity", dropped)
	}
	seen := make(map[string]bool, len(lines))
	for _, line := range lines {
		decoded := decodeAuditLine(t, line)
		if decoded["profile"] != "herdr" {
			t.Errorf("profile = %v, want %q on every line", decoded["profile"], "herdr")
		}
		id, ok := decoded["request_id"].(string)
		if !ok {
			t.Fatalf("request_id = %v, want a string", decoded["request_id"])
		}
		if seen[id] {
			t.Errorf("request_id %q logged more than once", id)
		}
		seen[id] = true
	}
}
