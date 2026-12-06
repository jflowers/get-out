package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/ingest"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// ingestRecordFixture builds the smallest record rawrecord.ValidateBytes
// accepts and returns its canonical wire bytes.
func ingestRecordFixture(t *testing.T) json.RawMessage {
	t.Helper()
	raw := json.RawMessage(`{"type":"message","user":"U06DDJ2UH2M","ts":"1712345678.000100"}`)
	digest, err := rawrecord.ContentHash(raw)
	if err != nil {
		t.Fatalf("ContentHash fixture: %v", err)
	}
	rec := rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T06DDJ2UH2M",
		ConversationID: "C06DDJ2UH2M",
		TS:             "1712345678.000100",
		User:           &[]string{"U06DDJ2UH2M"}[0],
		Reactions:      []rawrecord.Reaction{},
		Files:          []rawrecord.File{},
		Attachments:    []rawrecord.Attachment{},
		Redaction: rawrecord.RedactionInfo{
			Categories:   []string{},
			Classifier:   "granite-guardian:8b",
			ClassifiedAt: "2026-12-03T10:00:00Z",
		},
		CollectedAt:   "2026-12-03T10:00:01Z",
		CollectorHost: "collector-1",
		ContentSHA256: digest,
		Raw:           raw,
	}
	wire, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("Marshal fixture: %v", err)
	}
	return wire
}

// freeLoopbackPort reserves an ephemeral loopback port and releases it
// for the server under test to bind.
func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return addr
}

func TestIngestCmd_ServesAndDrainsOnSIGTERM(t *testing.T) {
	addr := freeLoopbackPort(t)
	root := t.TempDir()

	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--addr", addr, "--archive-root", root})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	client := &http.Client{Timeout: 2 * time.Second}
	base := "http://" + addr

	// The receiver is up once healthz answers — which also guarantees
	// signal.NotifyContext has installed the SIGTERM handler, so killing
	// the test process below cannot trigger the default disposition.
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ingest never became healthy on %s: %v", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// One valid record through the whole path: cobra flags → Options →
	// server → batch handler → append → fsync.
	wire := ingestRecordFixture(t)
	resp, err := client.Post(base+"/ingest", "application/json",
		strings.NewReader("["+string(wire)+"]"))
	if err != nil {
		t.Fatalf("POST /ingest: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /ingest status = %d body = %s", resp.StatusCode, body)
	}
	if got, want := strings.TrimSpace(string(body)),
		`{"accepted":1,"duplicate":0,"rejected":0,"errors":[]}`; got != want {
		t.Errorf("POST /ingest body = %s, want %s", got, want)
	}

	// SIGTERM cancels the command's context; the server drains and
	// Execute returns nil — the exit-0 path (FR-016).
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ingest returned an error after SIGTERM: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not exit within 5s of SIGTERM")
	}

	// The posted record is durable on disk (T016's drain guarantee:
	// in-flight writes completed before shutdown returned).
	dayFile := filepath.Join(root, "raw", "T06DDJ2UH2M", "C06DDJ2UH2M",
		"2024", "04", "05.jsonl")
	data, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if string(data) != string(wire)+"\n" {
		t.Errorf("day file = %q, want the posted record as one line", data)
	}
}

func TestIngestCmd_StartupValidationFailureIsAnError(t *testing.T) {
	// A non-loopback address fails validation before any socket is
	// opened; the error return is the exit-1 path (contracts/cli.md).
	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--addr", "0.0.0.0:8765", "--archive-root", t.TempDir()})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ingest accepted a non-loopback address")
		}
		if !strings.Contains(err.Error(), "127.0.0.1") {
			t.Errorf("error = %v, want it to name the loopback requirement", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not fail fast on a non-loopback address")
	}
}

func TestIngestCmd_FlagDefaults(t *testing.T) {
	// Flag surface per contracts/cli.md: names, defaults, and the
	// archive-root default tracking the config directory (~/.get-out).
	cmd := newIngestCmd()
	flags := cmd.Flags()

	if got, _ := flags.GetString("addr"); got != "127.0.0.1:8765" {
		t.Errorf("--addr default = %q, want 127.0.0.1:8765", got)
	}
	if got, _ := flags.GetString("archive-root"); got != defaultConfigDir() {
		t.Errorf("--archive-root default = %q, want %q", got, defaultConfigDir())
	}
	if got, _ := flags.GetInt64("max-request-bytes"); got != 10485760 {
		t.Errorf("--max-request-bytes default = %d, want 10485760", got)
	}
	if got, _ := flags.GetBool("metrics"); got {
		t.Error("--metrics default = true, want false")
	}
	// The usage line names every flag; a missing flag means a typo in
	// the binding, which the default assertions above would not catch.
	usage := cmd.UsageString()
	for _, name := range []string{"--addr", "--archive-root", "--max-request-bytes", "--metrics"} {
		if !strings.Contains(usage, name) {
			t.Errorf("usage output is missing %s", name)
		}
	}
}

// TestIngestCmd_BuildDebounceRequiresBuild verifies the fail-fast contract
// (build-trigger FR-002 wiring): --build-debounce without --build errors
// before any settings load, lock acquisition, port bind, or server
// construction — the check is the RunE's first statement.
func TestIngestCmd_BuildDebounceRequiresBuild(t *testing.T) {
	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--build-debounce", "45s", "--archive-root", t.TempDir()})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ingest accepted --build-debounce without --build")
		}
		if !strings.Contains(err.Error(), "--build-debounce requires --build") {
			t.Errorf("error = %v, want it to name the --build-debounce requires --build contract", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not fail fast on --build-debounce without --build")
	}
}

// TestWireIngestBuildTrigger_WiresOnBatch verifies the --build wiring seam:
// against a temp archive root with no metadata sidecars (their absence is
// valid) and default settings, the helper returns a working debouncer and
// sets opts.OnBatch to its Notify. No port is bound and no server is
// constructed.
func TestWireIngestBuildTrigger_WiresOnBatch(t *testing.T) {
	withConfigDir(t, t.TempDir()) // no settings.json: defaults apply

	opts := ingest.Options{}
	debouncer, err := wireIngestBuildTrigger(&ingestFlags{archiveRoot: t.TempDir()}, &opts)
	if err != nil {
		t.Fatalf("wireIngestBuildTrigger() error = %v", err)
	}
	if opts.OnBatch == nil {
		t.Fatal("opts.OnBatch = nil, want the debouncer's Notify wired as the batch hook")
	}
	opts.OnBatch()    // callable and non-blocking from any goroutine
	debouncer.Close() // stops the loop and waits for it to settle; a hang fails by timeout
}

// TestWireIngestBuildTrigger_FiresRealBuild extends the wiring test to the
// durable effect: with the production composition (no Build seam), one
// batch through opts.OnBatch fires a real incremental build that leaves the
// canonical database built and queryable — the ingest --build contract end
// to end, minus the HTTP server.
func TestWireIngestBuildTrigger_FiresRealBuild(t *testing.T) {
	// The seeded lockTimeout (100ms) makes the wiring's first debounced
	// build fail fast on the deliberately held lock below, routing the
	// debouncer's warning through opts.Stderr.
	fixture := seedBuildArchive(t, `{"lockTimeout": "100ms"}`)

	// Capture the wiring's user-facing output through the Options writer
	// seams (AP-003): the startup line must land on opts.Stdout —
	// reverting to a bare fmt.Printf would leave stdoutBuf empty and
	// fail here, keeping the seam from becoming dead code. lockedBuffer
	// because the debouncer writes warnings from its own goroutine while
	// the test polls the contents.
	stdoutBuf := &lockedBuffer{}
	stderrBuf := &lockedBuffer{}
	opts := ingest.Options{Stdout: stdoutBuf, Stderr: stderrBuf}
	debouncer, err := wireIngestBuildTrigger(
		&ingestFlags{archiveRoot: fixture.ArchiveRoot, buildDebounce: "1s"}, &opts)
	if err != nil {
		t.Fatalf("wireIngestBuildTrigger() error = %v", err)
	}
	if opts.OnBatch == nil {
		t.Fatal("opts.OnBatch = nil, want the debouncer's Notify wired as the batch hook")
	}
	if !strings.Contains(stdoutBuf.String(), "build trigger enabled") {
		t.Errorf("startup line not captured through opts.Stdout: got %q", stdoutBuf.String())
	}
	if !strings.Contains(stdoutBuf.String(), fixture.DBPath) {
		t.Errorf("startup line does not name the target database %s: got %q", fixture.DBPath, stdoutBuf.String())
	}

	// Hold the build lock so the first debounced build times out on the
	// lock and its warning lands on opts.Stderr — the stderr half of the
	// wiring's writer seams (Warn: opts.Stderr). The warning names the
	// database whose lock could not be taken, and the debouncer re-arms,
	// so releasing the lock lets the retried build produce the database.
	held, err := build.AcquireLock(build.LockOptions{DB: fixture.DBPath})
	if err != nil {
		debouncer.Close()
		t.Fatalf("pre-acquire build lock: %v", err)
	}
	opts.OnBatch()
	warned := waitForStderr(t, stderrBuf, fixture.DBPath, 5*time.Second)
	if !warned {
		debouncer.Close()
		held.Release()
		t.Fatalf("lock-timeout warning not captured through opts.Stderr within 5s: got %q", stderrBuf.String())
	}
	held.Release()

	// The re-armed window fires the build after the lock was released.
	// The database appears only through the fallback full rebuild's
	// atomic swap, so existence means the triggered build completed.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(fixture.DBPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			debouncer.Close()
			t.Fatalf("database %s did not appear within 5s of the lock release", fixture.DBPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
	debouncer.Close() // stops the loop and waits for the in-flight build to settle

	// The triggered build made the seeded dataset queryable in the
	// canonical <archive-root>/slack.db the wiring resolved.
	st, view := openBuildView(t, fixture.DBPath, fixture.ConvA)
	defer st.Close()
	messages, err := view.Search("alpha", store.SearchOptions{})
	if err != nil {
		t.Fatalf("search \"alpha\" error = %v", err)
	}
	if len(messages) != 1 {
		t.Errorf("search \"alpha\" found %d messages, want 1", len(messages))
	}
}

// lockedBuffer is a concurrency-safe bytes.Buffer: the debouncer writes
// its warnings from a background goroutine while the test polls the
// captured contents.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitForStderr polls buf until it contains want, returning false when
// the deadline passes without it.
func waitForStderr(t *testing.T, buf *lockedBuffer, want string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if strings.Contains(buf.String(), want) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestIngest_BuildDebounceFlagOverriddenFloor verifies the debounce-floor
// split: resolveBuildDebounce accepts 500ms at the flag-parse layer (the
// 1s floor lives in pkg/build's NewDebouncer), while the ingest wiring
// rejects the same value naming the 1s minimum.
func TestIngest_BuildDebounceFlagOverriddenFloor(t *testing.T) {
	d, err := resolveBuildDebounce("500ms", nil)
	if err != nil {
		t.Fatalf("resolveBuildDebounce(\"500ms\") error = %v, want accepted at the flag layer", err)
	}
	if d != 500*time.Millisecond {
		t.Errorf("resolveBuildDebounce(\"500ms\") = %s, want 500ms", d)
	}

	withConfigDir(t, t.TempDir())
	_, err = wireIngestBuildTrigger(
		&ingestFlags{archiveRoot: t.TempDir(), buildDebounce: "500ms"}, &ingest.Options{})
	if err == nil {
		t.Fatal("wireIngestBuildTrigger() accepted a 500ms debounce, want the 1s minimum enforced")
	}
	for _, want := range []string{"minimum", "1s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}
