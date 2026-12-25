package ingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// testServer is a Server running against an ephemeral loopback listener —
// the test seam Options documents (research.md §1 verification: start on
// 127.0.0.1:0, cancel the context to simulate SIGTERM).
type testServer struct {
	srv    *Server
	addr   string // the listener's bound address, host:port
	client *http.Client
	stdout *bytes.Buffer // captured startup log (FR-016)
	cancel context.CancelFunc

	runDone chan struct{} // closed when Run returns
	runErr  error         // valid only after runDone is closed
}

// startTestServer starts a Server built from opts on a fresh ephemeral
// loopback listener, polls /healthz until the server answers, and installs a
// cleanup that cancels the context and requires Run to return nil. opts may
// be zero-valued: the archive root defaults to a temp dir and log output is
// captured. configure, when non-nil, mutates the Server after NewServer and
// before Run starts — the only safe window to swap ingestHandler.
func startTestServer(t *testing.T, opts Options, configure func(*Server)) *testServer {
	t.Helper()

	if opts.ArchiveRoot == "" {
		opts.ArchiveRoot = t.TempDir()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("open ephemeral loopback listener: %v", err)
	}
	opts.Listener = ln
	stdout := new(bytes.Buffer)
	if opts.Stdout == nil {
		opts.Stdout = stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}

	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if configure != nil {
		configure(srv)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ts := &testServer{
		srv:     srv,
		addr:    ln.Addr().String(),
		client:  &http.Client{Timeout: 5 * time.Second},
		stdout:  stdout,
		cancel:  cancel,
		runDone: make(chan struct{}),
	}
	go func() {
		ts.runErr = srv.Run(ctx)
		close(ts.runDone)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		resp, err := ts.client.Get("http://" + ts.addr + "/healthz")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("server on %s never answered /healthz: %v", ts.addr, err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	t.Cleanup(func() {
		cancel()
		ts.client.CloseIdleConnections()
		select {
		case <-ts.runDone:
		case <-time.After(5 * time.Second):
			t.Errorf("Run did not return after cancel")
			return
		}
		if ts.runErr != nil {
			t.Errorf("Run returned error: %v", ts.runErr)
		}
	})
	return ts
}

func TestNewServer_RejectsInvalidOptions(t *testing.T) {
	root := t.TempDir()
	tests := []struct {
		name string
		opts Options
		want string // required fragment of the error message
	}{
		{
			name: "wildcard host",
			opts: Options{Addr: "0.0.0.0:8765", ArchiveRoot: root},
			want: "127.0.0.1",
		},
		{
			name: "empty host",
			opts: Options{Addr: ":8765", ArchiveRoot: root},
			want: "127.0.0.1",
		},
		{
			name: "LAN host",
			opts: Options{Addr: "192.168.1.10:8765", ArchiveRoot: root},
			want: "127.0.0.1",
		},
		{
			name: "localhost host",
			opts: Options{Addr: "localhost:8765", ArchiveRoot: root},
			want: "127.0.0.1",
		},
		{
			name: "empty archive root",
			opts: Options{Addr: DefaultAddr},
			want: "empty",
		},
		{
			name: "relative archive root",
			opts: Options{Addr: DefaultAddr, ArchiveRoot: "raw"},
			want: "absolute path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := NewServer(tt.opts)
			if err == nil {
				t.Fatalf("NewServer(%+v) succeeded, want startup rejection", tt.opts)
			}
			if srv != nil {
				t.Error("NewServer returned a server alongside the error, want nil")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("NewServer error %q does not contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestRun_ListenErrorReturnsBeforeServing(t *testing.T) {
	// Hold an ephemeral loopback port open so net.Listen on the same
	// address fails with EADDRINUSE — deterministic, no timing window.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy loopback port: %v", err)
	}
	defer occupied.Close()

	srv, err := NewServer(Options{
		Addr:        occupied.Addr().String(),
		ArchiveRoot: t.TempDir(),
		Stdout:      io.Discard,
		Stderr:      io.Discard,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- srv.Run(ctx) }()

	select {
	case err := <-runErr:
		if err == nil {
			t.Fatal("Run succeeded on an occupied address, want a listen error")
		}
		if !strings.Contains(err.Error(), "listen") {
			t.Errorf("Run error %q does not mention the listen failure", err.Error())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the listen failure")
	}
}

func TestRun_HealthzReportsOK(t *testing.T) {
	ts := startTestServer(t, Options{}, nil)

	resp, err := ts.client.Get("http://" + ts.addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /healthz status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("GET /healthz Content-Type = %q, want application/json", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /healthz body: %v", err)
	}
	if got, want := strings.TrimSpace(string(body)), `{"status":"ok"}`; got != want {
		t.Errorf("GET /healthz body = %s, want %s", got, want)
	}
}

func TestRun_MetricsGatedByEnableMetrics(t *testing.T) {
	t.Run("disabled returns 404", func(t *testing.T) {
		ts := startTestServer(t, Options{EnableMetrics: false}, nil)

		resp, err := ts.client.Get("http://" + ts.addr + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET /metrics status = %d, want %d", resp.StatusCode, http.StatusNotFound)
		}
	})

	t.Run("enabled renders the counter exposition", func(t *testing.T) {
		ts := startTestServer(t, Options{EnableMetrics: true}, nil)

		resp, err := ts.client.Get("http://" + ts.addr + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /metrics status = %d, want %d", resp.StatusCode, http.StatusOK)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /metrics body: %v", err)
		}
		for _, want := range []string{
			"# TYPE getout_ingest_batches_total counter",
			"getout_ingest_batches_total 0",
			"getout_ingest_records_accepted_total 0",
			"getout_ingest_records_duplicate_total 0",
			"getout_ingest_records_rejected_total 0",
		} {
			if !strings.Contains(string(body), want) {
				t.Errorf("GET /metrics body = %s, want it to contain %q", body, want)
			}
		}
	})

	t.Run("counters reflect processed batches", func(t *testing.T) {
		ts := startTestServer(t, Options{EnableMetrics: true}, nil)
		base := "http://" + ts.addr

		// One batch: one accepted record and one rejected (a non-object
		// element) — enough to move every counter the exposition names.
		_, wire := validRecord(t, "1712345678.000100")
		resp, err := ts.client.Post(base+"/ingest", "application/json",
			strings.NewReader("["+string(wire)+",42]"))
		if err != nil {
			t.Fatalf("POST /ingest: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		got, err := ts.client.Get(base + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer got.Body.Close()
		body, err := io.ReadAll(got.Body)
		if err != nil {
			t.Fatalf("read /metrics body: %v", err)
		}
		for _, want := range []string{
			"getout_ingest_batches_total 1",
			"getout_ingest_records_accepted_total 1",
			"getout_ingest_records_rejected_total 1",
		} {
			if !strings.Contains(string(body), want) {
				t.Errorf("GET /metrics body = %s, want it to contain %q", body, want)
			}
		}
	})
}

func TestRun_IngestBatchProcessesWellFormedEnvelope(t *testing.T) {
	// The batch handler is live: a well-formed envelope with a valid
	// record is processed (200 with counts) rather than answered by a
	// placeholder. The full per-record matrix lives in handler_test.go.
	_, wire := validRecord(t, "1712345678.000100")
	ts := startTestServer(t, Options{}, nil)

	resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json",
		strings.NewReader("["+string(wire)+"]"))
	if err != nil {
		t.Fatalf("POST /ingest: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("POST /ingest status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /ingest body: %v", err)
	}
	if got, want := strings.TrimSpace(string(body)), `{"accepted":1,"duplicate":0,"rejected":0,"errors":[]}`; got != want {
		t.Errorf("POST /ingest body = %s, want %s", got, want)
	}
}

func TestRun_GracefulDrainCompletesInFlightRequest(t *testing.T) {
	// Replace the ingest stub with a handler that blocks mid-request, so
	// the drain has a real in-flight handler to wait for (research.md §1
	// verification). Installed in startTestServer's configure window,
	// before Run starts.
	entered := make(chan struct{})
	release := make(chan struct{})
	ts := startTestServer(t, Options{}, func(s *Server) {
		s.ingestHandler = func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-release // hold the handler open across cancellation
			w.WriteHeader(http.StatusOK)
		}
	})

	type postResult struct {
		resp *http.Response
		err  error
	}
	postDone := make(chan postResult, 1)
	go func() {
		resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json", nil)
		postDone <- postResult{resp: resp, err: err}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight request never reached the ingest handler")
	}

	ts.cancel() // SIGINT/SIGTERM equivalent through the context seam

	// The handler is still blocked, so Run must still be draining.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-ts.runDone:
		t.Fatal("Run returned while an in-flight request was still held")
	default:
	}

	close(release)

	select {
	case got := <-postDone:
		if got.err != nil {
			t.Fatalf("the in-flight request failed: %v", got.err)
		}
		io.Copy(io.Discard, got.resp.Body)
		got.resp.Body.Close()
		if got.resp.StatusCode != http.StatusOK {
			t.Errorf("the in-flight request status = %d, want %d", got.resp.StatusCode, http.StatusOK)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight request did not complete after release")
	}

	select {
	case <-ts.runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the drain")
	}
	if ts.runErr != nil {
		t.Errorf("Run returned %v, want nil after a graceful drain", ts.runErr)
	}

	// FR-016: the startup log names the bound address and the archive root.
	logOut := ts.stdout.String()
	if !strings.Contains(logOut, ts.addr) {
		t.Errorf("startup log %q does not name the listening address %s", logOut, ts.addr)
	}
	if !strings.Contains(logOut, "archive_root") {
		t.Errorf("startup log %q does not name the archive root", logOut)
	}
}

// TestRun_ReturnsServeFailureAndNilOnCancel pins Run's results without a
// goroutine between the call and the check: a listener that cannot accept
// fails Run naming the serve step, and a cancelled context is a clean stop.
func TestRun_ReturnsServeFailureAndNilOnCancel(t *testing.T) {
	newServer := func(t *testing.T) (*Server, net.Listener) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("open ephemeral loopback listener: %v", err)
		}
		srv, err := NewServer(Options{Listener: ln, ArchiveRoot: t.TempDir(), Stdout: io.Discard, Stderr: io.Discard})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		return srv, ln
	}

	t.Run("closed listener", func(t *testing.T) {
		srv, ln := newServer(t)
		if err := ln.Close(); err != nil {
			t.Fatalf("close the listener: %v", err)
		}
		err := srv.Run(t.Context())
		if !errors.Is(err, net.ErrClosed) || !strings.Contains(err.Error(), "ingest: serve on") {
			t.Errorf("Run on a closed listener = %v, want the serve failure", err)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		srv, _ := newServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := srv.Run(ctx); err != nil {
			t.Errorf("Run with a cancelled context = %v, want nil", err)
		}
	})
}
