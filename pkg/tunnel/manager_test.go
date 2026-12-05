package tunnel

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// execCall records one ExecFn invocation so tests can assert exactly what
// the manager asked the exec seam to run.
type execCall struct {
	name string
	args []string
}

// execRecorder is an ExecFn test double. It records every invocation and
// returns a stand-in tunnel process (sleep) in place of ssh. The stand-in is
// a plain exec.Command, deliberately not exec.CommandContext: the manager's
// contract is that it kills the process itself via Process.Kill on cleanup
// and on context cancellation, and a plain Command keeps that kill observable
// through the test's own Wait (the manager never Waits).
type execRecorder struct {
	mu    sync.Mutex
	calls []execCall
	cmds  []*exec.Cmd
}

// fn matches the Options.ExecFn signature and is wired in as the spawn seam.
// The mutex guards the recorded state because tests poll spawned() from
// other goroutines while Ensure (and thus fn) is still running.
func (r *execRecorder) fn(ctx context.Context, name string, args ...string) *exec.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, execCall{name: name, args: args})
	cmd := exec.Command("sleep", "5")
	r.cmds = append(r.cmds, cmd)
	return cmd
}

// spawned reports whether the exec seam has fired at least once. It is safe
// to call concurrently with fn.
func (r *execRecorder) spawned() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls) > 0
}

// waitForSpawned polls the exec seam until it has fired or the timeout
// expires. It reports via t.Errorf — not t.Fatalf — because callers run it
// from non-test goroutines where Fatalf's runtime.Goexit would terminate the
// wrong goroutine; callers on the test goroutine may treat false as fatal.
func waitForSpawned(t *testing.T, rec *execRecorder, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if rec.spawned() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	t.Errorf("timed out after %v waiting for the ssh spawn — Ensure never reached the exec seam", timeout)
	return false
}

// reserveLoopbackPort reserves an ephemeral loopback port and releases it,
// returning the address. Nothing listens on the address afterwards, so a
// Manager built on it takes the spawn path in Ensure.
func reserveLoopbackPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen(tcp, 127.0.0.1:0) failed: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("closing the port-reservation listener failed: %v", err)
	}
	return addr
}

func TestNew_ValidatesOptions(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		// wantErrContains is empty when New must succeed; otherwise each
		// entry must appear in the error — the rejection reason family
		// plus the offending value (TC-009).
		wantErrContains []string
		// wantSSHPath, wantDialTimeout, and wantReadyTimeout are asserted
		// on success only; they pin the applied defaults and pass-through
		// behavior.
		wantSSHPath      string
		wantDialTimeout  time.Duration
		wantReadyTimeout time.Duration
	}{
		{
			name:            "MissingSSHTarget",
			opts:            Options{LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"SSHTarget"},
		},
		{
			name:            "MissingLocalAddr",
			opts:            Options{SSHTarget: "lap1", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"LocalAddr"},
		},
		{
			name:            "MissingRemoteAddr",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"RemoteAddr"},
		},
		{
			name:            "NonLoopbackLocalAddr",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "10.0.0.1:8765", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"loopback"},
		},
		{
			name:            "LocalAddrWithoutPort",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"invalid LocalAddr"},
		},
		{
			name:            "NonLoopbackRemoteAddrWildcard",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "0.0.0.0:8765"},
			wantErrContains: []string{"RemoteAddr must be loopback", "0.0.0.0:8765"},
		},
		{
			name:            "NonLoopbackRemoteAddrPrivate",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "10.0.0.5:8765"},
			wantErrContains: []string{"RemoteAddr must be loopback", "10.0.0.5:8765"},
		},
		{
			name:            "RemoteAddrWithoutPort",
			opts:            Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1"},
			wantErrContains: []string{"invalid RemoteAddr"},
		},
		{
			// The config allow-list permits a leading '-' in SSHTarget, so
			// this is the layer where ssh option injection (e.g. a
			// -J ProxyJump hop) is rejected.
			name:            "LeadingDashSSHTarget",
			opts:            Options{SSHTarget: "-Jevil", LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"must not begin with '-'", "-Jevil"},
		},
		{
			name:            "LeadingDashSSHTargetProxyCommand",
			opts:            Options{SSHTarget: "-oProxyCommand=evil", LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1:8765"},
			wantErrContains: []string{"must not begin with '-'", "-oProxyCommand=evil"},
		},
		{
			name:             "ValidOptionsApplyDefaults",
			opts:             Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1:8765"},
			wantSSHPath:      "ssh",
			wantDialTimeout:  200 * time.Millisecond,
			wantReadyTimeout: 5 * time.Second,
		},
		{
			// "localhost" is the other half of the loopback allow-list
			// alongside "127.0.0.1".
			name:             "LocalhostLocalAddrAccepted",
			opts:             Options{SSHTarget: "lap1", LocalAddr: "localhost:8765", RemoteAddr: "127.0.0.1:8765"},
			wantSSHPath:      "ssh",
			wantDialTimeout:  200 * time.Millisecond,
			wantReadyTimeout: 5 * time.Second,
		},
		{
			// "localhost" is the other half of the RemoteAddr loopback
			// allow-list alongside "127.0.0.1".
			name:             "LocalhostRemoteAddrAccepted",
			opts:             Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "localhost:8765"},
			wantSSHPath:      "ssh",
			wantDialTimeout:  200 * time.Millisecond,
			wantReadyTimeout: 5 * time.Second,
		},
		{
			name:             "CustomSSHPathPassesThrough",
			opts:             Options{SSHTarget: "lap1", LocalAddr: "127.0.0.1:8765", RemoteAddr: "127.0.0.1:8765", SSHPath: "/usr/bin/ssh"},
			wantSSHPath:      "/usr/bin/ssh",
			wantDialTimeout:  200 * time.Millisecond,
			wantReadyTimeout: 5 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := New(tt.opts)
			if len(tt.wantErrContains) > 0 {
				if err == nil {
					t.Fatalf("New(%+v) = nil error, want rejection containing %q", tt.opts, tt.wantErrContains)
				}
				for _, want := range tt.wantErrContains {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("New(%+v) error = %q, want it to contain %q", tt.opts, err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("New(%+v) failed: %v", tt.opts, err)
			}
			if m.opts.SSHPath != tt.wantSSHPath {
				t.Errorf("New() SSHPath = %q, want %q", m.opts.SSHPath, tt.wantSSHPath)
			}
			if m.opts.DialTimeout != tt.wantDialTimeout {
				t.Errorf("New() DialTimeout = %v, want %v", m.opts.DialTimeout, tt.wantDialTimeout)
			}
			if m.opts.ReadyTimeout != tt.wantReadyTimeout {
				t.Errorf("New() ReadyTimeout = %v, want %v", m.opts.ReadyTimeout, tt.wantReadyTimeout)
			}
		})
	}
}

func TestProbe_ReportsListenerAvailability(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen(tcp, 127.0.0.1:0) failed: %v", err)
	}
	defer func() { _ = ln.Close() }()
	addr := ln.Addr().String()

	m, err := New(Options{SSHTarget: "lap1", LocalAddr: addr, RemoteAddr: "127.0.0.1:8765"})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	if !m.Probe() {
		t.Errorf("Probe() = false with a live listener on %s, want true", addr)
	}

	if err := ln.Close(); err != nil {
		t.Fatalf("closing the listener on %s failed: %v", addr, err)
	}

	if m.Probe() {
		t.Errorf("Probe() = true after the listener on %s closed, want false", addr)
	}
}

func TestEnsure_ReusesExistingForward(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen(tcp, 127.0.0.1:0) failed: %v", err)
	}
	defer func() { _ = ln.Close() }()
	addr := ln.Addr().String()

	rec := &execRecorder{}
	m, err := New(Options{
		SSHTarget:  "lap1",
		LocalAddr:  addr,
		RemoteAddr: "127.0.0.1:8765",
		ExecFn:     rec.fn,
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	cleanup, err := m.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure() failed with a forward already listening on %s: %v", addr, err)
	}
	if cleanup == nil {
		t.Fatal("Ensure() returned a nil cleanup on the reuse path")
	}
	if got := len(rec.calls); got != 0 {
		t.Errorf("ExecFn invoked %d times, want 0 — an existing forward MUST be reused, never re-spawned (FR-008)", got)
	}

	// The returned cleanup must be safe to call and must leave the foreign
	// listener alone (FR-008: MUST NOT kill the existing listener).
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("cleanup() panicked: %v", r)
			}
		}()
		cleanup()
	}()

	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Errorf("dialing %s after cleanup failed: %v — cleanup MUST NOT close a listener it does not own (FR-008)", addr, err)
	} else {
		_ = conn.Close()
	}
}

func TestEnsure_SpawnsTunnelWaitsForReadyAndCleanupKills(t *testing.T) {
	localAddr := reserveLoopbackPort(t)
	remoteAddr := "127.0.0.1:8765"

	rec := &execRecorder{}
	m, err := New(Options{
		SSHTarget:  "lap1",
		LocalAddr:  localAddr,
		RemoteAddr: remoteAddr,
		SSHPath:    "/usr/bin/ssh",
		ExecFn:     rec.fn,
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Simulate the forwarded port becoming ready shortly after the spawn:
	// hold a listener open on the reserved address until the test ends.
	release := make(chan struct{})
	go func() {
		// Wait for the spawn — which only happens after Ensure's first
		// probe failed — instead of racing a fixed sleep against it: on a
		// slow machine a sleep-then-listen could start the listener
		// before the first probe and flip Ensure onto the reuse path.
		if !waitForSpawned(t, rec, 2*time.Second) {
			return
		}
		ln, err := net.Listen("tcp", localAddr)
		if err != nil {
			// Loud, not silent: a skipped listener would turn the rest of
			// this test into an opaque 5s timeout. t.Errorf is
			// goroutine-safe; t.Fatalf is not (wrong-goroutine Goexit).
			t.Errorf("net.Listen(tcp, %s) failed: %v", localAddr, err)
			return
		}
		defer ln.Close()
		<-release
	}()
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cleanup, err := m.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure() failed: %v", err)
	}
	if cleanup == nil {
		t.Fatal("Ensure() returned a nil cleanup on the spawn-success path")
	}

	if got := len(rec.calls); got != 1 {
		t.Fatalf("ExecFn invoked %d times, want exactly 1", got)
	}
	if rec.calls[0].name != "/usr/bin/ssh" {
		t.Errorf("ExecFn name = %q, want the configured SSHPath %q", rec.calls[0].name, "/usr/bin/ssh")
	}
	wantArgs := []string{"-N", "-L", localAddr + ":" + remoteAddr, "--", "lap1"}
	if !slices.Equal(rec.calls[0].args, wantArgs) {
		t.Errorf("ExecFn args = %v, want %v", rec.calls[0].args, wantArgs)
	}

	// The test owns Wait because the manager never Waits: a non-nil error
	// mentioning the kill proves cleanup killed the process the manager
	// spawned and owns.
	cleanup()
	waitErr := rec.cmds[0].Wait()
	if waitErr == nil {
		t.Error("cmd.Wait() = nil error, want the spawned process killed by cleanup")
	} else if !strings.Contains(waitErr.Error(), "killed") {
		t.Errorf("cmd.Wait() error = %q, want it to contain \"killed\"", waitErr)
	}
}

func TestEnsure_ContextCancelKillsSpawnAndFails(t *testing.T) {
	localAddr := reserveLoopbackPort(t)

	rec := &execRecorder{}
	m, err := New(Options{
		SSHTarget:  "lap1",
		LocalAddr:  localAddr,
		RemoteAddr: "127.0.0.1:8765",
		ExecFn:     rec.fn,
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	// Nothing ever listens on localAddr, so Ensure can only leave its wait
	// loop through context cancellation.
	ctx, cancel := context.WithCancel(context.Background())

	type ensureResult struct {
		cleanup func()
		err     error
	}
	results := make(chan ensureResult, 1)
	go func() {
		cleanup, err := m.Ensure(ctx)
		results <- ensureResult{cleanup: cleanup, err: err}
	}()

	// Wait until the spawn genuinely started before cancelling so the
	// kill-on-cancel branch runs against a live process — a bounded wait on
	// the exec seam, not a timing guess.
	if !waitForSpawned(t, rec, 2*time.Second) {
		t.Fatal("cannot verify kill-on-cancel without a live spawn")
	}
	cancel()

	var res ensureResult
	select {
	case res = <-results:
	case <-time.After(10 * time.Second):
		t.Fatal("Ensure() did not return after context cancellation")
	}

	if !errors.Is(res.err, context.Canceled) {
		t.Errorf("Ensure() error = %v, want context.Canceled", res.err)
	}
	if res.cleanup != nil {
		t.Error("Ensure() returned a non-nil cleanup alongside an error, want nil")
	}
	if got := len(rec.cmds); got != 1 {
		t.Fatalf("spawned %d processes, want exactly 1 before cancellation", got)
	}

	waitErr := rec.cmds[0].Wait()
	if waitErr == nil {
		t.Error("cmd.Wait() = nil error, want the spawned process killed on context cancellation")
	} else if !strings.Contains(waitErr.Error(), "killed") {
		t.Errorf("cmd.Wait() error = %q, want it to contain \"killed\"", waitErr)
	}
}

// TestEnsure_ShortReadyTimeoutFailsFast pins the configurable readiness
// window (review iteration 2): Ensure must honor Options.ReadyTimeout —
// here 150ms — failing fast with the actual window named in the error,
// killing the spawned ssh, and returning no cleanup. The default 5s stays
// pinned by TestNew_ValidatesOptions; this test proves the option flows
// into the wait loop rather than being silently ignored, which is what
// lets the collect E2E tests keep a spawn-fail path fast.
func TestEnsure_ShortReadyTimeoutFailsFast(t *testing.T) {
	localAddr := reserveLoopbackPort(t)

	rec := &execRecorder{}
	m, err := New(Options{
		SSHTarget:    "lap1",
		LocalAddr:    localAddr,
		RemoteAddr:   "127.0.0.1:8765",
		ReadyTimeout: 150 * time.Millisecond,
		ExecFn:       rec.fn,
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Nothing ever listens on localAddr, so Ensure's only exit is the
	// readiness deadline.
	start := time.Now()
	cleanup, err := m.Ensure(ctx)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Ensure() = nil error with nothing listening and a 150ms window, want the readiness failure")
	}
	if !strings.Contains(err.Error(), "150ms") {
		t.Errorf("Ensure() error = %v, want it to name the configured 150ms window", err)
	}
	if cleanup != nil {
		t.Error("Ensure() returned a non-nil cleanup alongside an error, want nil")
	}
	if got := len(rec.calls); got != 1 {
		t.Errorf("ExecFn invoked %d times, want exactly 1 (a readiness failure must not re-spawn)", got)
	}
	// The manager kills the failed spawn; the test owns Wait, mirroring
	// the other spawn tests above.
	waitErr := rec.cmds[0].Wait()
	if waitErr == nil {
		t.Error("cmd.Wait() = nil error, want the spawned process killed when the readiness window expired")
	} else if !strings.Contains(waitErr.Error(), "killed") {
		t.Errorf("cmd.Wait() error = %q, want it to contain \"killed\"", waitErr)
	}
	// The window was honored: ~two 100ms poll cycles, nowhere near the 5s
	// default a silently-ignored option would produce. The bound is loose
	// (10x the window) to stay robust on loaded CI runners while still
	// discriminating from a 5s wait.
	if elapsed >= 2*time.Second {
		t.Errorf("Ensure() took %v with a 150ms window, want a fast failure (a 5s default would mean ReadyTimeout was ignored)", elapsed)
	}
}

// TestEnsure_StartFailureFailsFast pins the spawn-failure branch (review
// iteration 3): when the ssh binary cannot even start — here a nonexistent
// path through the injected ExecFn — Ensure fails immediately with the
// "starting ssh" error and no readiness wait, the failure collectRun
// classifies as exit 5. A start failure must not be retried.
func TestEnsure_StartFailureFailsFast(t *testing.T) {
	localAddr := reserveLoopbackPort(t)

	var calls int
	m, err := New(Options{
		SSHTarget:  "lap1",
		LocalAddr:  localAddr,
		RemoteAddr: "127.0.0.1:8765",
		SSHPath:    "/nonexistent/get-out-test-ssh",
		ExecFn: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			calls++
			// A real command for a binary that cannot exist, so
			// cmd.Start fails exactly the way a missing or
			// non-executable ssh would in production.
			return exec.CommandContext(ctx, name, args...)
		},
	})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}

	start := time.Now()
	cleanup, err := m.Ensure(context.Background())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Ensure() = nil error with a nonexistent ssh binary, want the start failure")
	}
	if !strings.Contains(err.Error(), "starting ssh") {
		t.Errorf("Ensure() error = %v, want the start failure named", err)
	}
	if cleanup != nil {
		t.Error("Ensure() returned a non-nil cleanup alongside an error, want nil")
	}
	if calls != 1 {
		t.Errorf("ExecFn invoked %d times, want exactly 1 (a start failure must not retry)", calls)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("Ensure() took %v on a start failure, want an immediate return (no readiness wait)", elapsed)
	}
}
