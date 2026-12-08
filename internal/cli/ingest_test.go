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
			Classifier:   "granite3-guardian:8b",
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

// waitForIngestHealth polls GET http://<addr>/healthz with the caller's
// client until the receiver answers, returning nil as soon as it does: the
// receiver is up — and signal.NotifyContext has installed the SIGTERM
// handler, so killing the test process afterward cannot trigger the default
// disposition. When done is non-nil, each poll first checks whether the
// command already exited and fails the test with its error instead of
// waiting out the deadline; a nil done skips that check. At the 3s deadline
// the last poll error is returned, leaving the failure message to the
// caller so each test can name what the address under test is.
func waitForIngestHealth(t *testing.T, client *http.Client, addr string, done <-chan error) error {
	t.Helper()
	base := "http://" + addr
	deadline := time.Now().Add(3 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("ingest exited before becoming healthy on %s: %v", addr, err)
		default:
		}
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIngestCmd_ServesAndDrainsOnSIGTERM(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real-listener SIGTERM drain test in -short mode (TC-011; the full CI run covers it)")
	}
	addr := freeLoopbackPort(t)
	root := t.TempDir()
	// The startup settings load (ingest-server-paths FR-002) reads the
	// config directory; an empty temp dir falls through to defaults and
	// keeps the test off the operator's real ~/.get-out (design Risk 4).
	withConfigDir(t, t.TempDir())

	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--addr", addr, "--archive-root", root})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	client := &http.Client{Timeout: 2 * time.Second}
	base := "http://" + addr

	// The receiver is up once healthz answers — which also guarantees the
	// SIGTERM handler is installed before the kill below (waitForIngestHealth).
	// nil done: this wait is a plain poll with no early-exit check.
	if err := waitForIngestHealth(t, client, addr, nil); err != nil {
		t.Fatalf("ingest never became healthy on %s: %v", addr, err)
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

// TestIngestCmd_ListensOnServerIngestBind pins ingest-server-paths FR-003's
// first scenario end to end: with server.ingestBind in settings.json and no
// --addr flag, the receiver listens on the settings address. dataDir is
// pinned alongside so the archive root stays hermetic, and HOME is
// redirected so even a regression that fell through to the default layers
// could not touch the operator's real ~/.get-out (design Risk 4).
func TestIngestCmd_ListensOnServerIngestBind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real-listener settings-bind test in -short mode (TC-011; the full CI run covers it)")
	}
	addr := freeLoopbackPort(t)
	root := t.TempDir()
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{
			"ingestBind": addr,
			"dataDir":    root,
		},
	})
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GET_OUT_ARCHIVE_ROOT", root)

	cmd := newIngestCmd()
	cmd.SetArgs([]string{}) // no flags: the settings drive both chains
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	// healthz answering on the settings address is the FR-003 assertion —
	// and, per waitForIngestHealth, an early command exit fails the wait
	// with its error.
	client := &http.Client{Timeout: 2 * time.Second}
	if err := waitForIngestHealth(t, client, addr, done); err != nil {
		t.Fatalf("ingest never became healthy on the settings address %s: %v", addr, err)
	}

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
}

// TestIngestCmd_WritesToServerDataDir pins the archive-root half of bug
// #148 end to end — the half TestIngestCmd_ListensOnServerIngestBind
// cannot see. Run settings-driven with NO flags, the receiver's raw/ writes
// must land under server.dataDir, asserted through the durable effect (the
// posted record's day file) rather than through the resolution seam, so
// the RunE → ingest.Options.ArchiveRoot hop is the thing under test. Every
// seam test (TestResolveIngestPaths_*, TestServerRolePathsConvergence) and
// the trigger wiring bypass RunE's opts construction; a one-line regression
// there (ArchiveRoot: flags.archiveRoot, the inert cobra default under the
// open gate) still starts and listens fine on the settings address and
// would pass the entire suite minus this test — reintroducing exactly the
// ingest-vs-build/serve divergence (issue #148) this change exists to fix.
// The bind half of the same bug has its guard (the healthz-on-settings-
// address assertion); this is the root half's. The negative check proves
// the settings layer won: the inert flag-default root
// (config.DefaultConfigDir() under the redirected HOME) must hold no raw/
// tree.
func TestIngestCmd_WritesToServerDataDir(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real-listener settings-root test in -short mode (TC-011; the full CI run covers it)")
	}
	addr := freeLoopbackPort(t)
	dataDir := t.TempDir()
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{
			"ingestBind": addr,
			"dataDir":    dataDir,
		},
	})
	// HOME is redirected before newIngestCmd so the inert --archive-root
	// flag default (config.DefaultConfigDir()) binds inside the temp home:
	// hermetic, and assertable as the must-not-win root below.
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	// The environment layer is emptied (an empty value is unset for the
	// chain) so server.dataDir is the only layer that can produce the
	// archive root — a settings consultation that silently regressed falls
	// through to the redirected-home default, which the negative check
	// catches, rather than being rescued by GET_OUT_ARCHIVE_ROOT.
	t.Setenv("GET_OUT_ARCHIVE_ROOT", "")
	inertRoot := defaultConfigDir() // == the inert flag default newIngestCmd binds

	cmd := newIngestCmd()
	cmd.SetArgs([]string{}) // no flags: the settings drive both chains
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	// healthz answering on the settings address asserts the bind chain —
	// and, per waitForIngestHealth, an early command exit fails the wait
	// with its error.
	client := &http.Client{Timeout: 2 * time.Second}
	base := "http://" + addr
	if err := waitForIngestHealth(t, client, addr, done); err != nil {
		t.Fatalf("ingest never became healthy on the settings address %s: %v", addr, err)
	}

	// One valid record through the whole settings-driven path: no flags →
	// startup settings load → unified chain → Options → server → append →
	// fsync.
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

	// SIGTERM cancels the command's context; the server drains and Execute
	// returns nil (FR-016) — and the drain guarantee (in-flight writes
	// complete before shutdown returns) is what makes the day-file read
	// below deterministic.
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

	// (a) Positive half: the posted record is durable under
	// <server.dataDir>/raw/… — Options.ArchiveRoot came from the settings
	// layer, not the inert flag default.
	dayFile := filepath.Join(dataDir, "raw", "T06DDJ2UH2M", "C06DDJ2UH2M",
		"2024", "04", "05.jsonl")
	data, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("read day file under server.dataDir: %v", err)
	}
	if string(data) != string(wire)+"\n" {
		t.Errorf("day file = %q, want the posted record as one line under server.dataDir", data)
	}

	// (b) Negative half: the inert flag-default root received no raw/ tree.
	// A RunE regression that wires Options.ArchiveRoot from
	// flags.archiveRoot (the cobra default, inert under the open gate)
	// writes the record here instead — failing (a) above and this check.
	if _, err := os.Stat(filepath.Join(inertRoot, "raw")); err == nil {
		t.Errorf("raw/ tree exists under the inert flag-default root %s: the archive root did not come from server.dataDir", inertRoot)
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat inert flag-default raw root %s: %v", inertRoot, err)
	}
}

func TestIngestCmd_StartupValidationFailureIsAnError(t *testing.T) {
	// A non-loopback address fails validation before any socket is
	// opened; the error return is the exit-1 path (contracts/cli.md).
	// The empty config dir keeps the startup settings load (FR-002) on
	// defaults instead of the operator's real ~/.get-out.
	withConfigDir(t, t.TempDir())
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
	// Empty config dir: with the fail-fast check first, no settings load
	// runs; hermetic even if that ordering ever regresses (design Risk 4).
	withConfigDir(t, t.TempDir())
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

	// The trigger consumes the startup load's result (FR-002) in the
	// explicit-flag position: the closed gate pins the passed root as the
	// flag layer, so the wiring runs against the temp archive and never
	// the machine's settings/env/default layers.
	startup, err := loadIngestSettings(true, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings() error = %v", err)
	}

	opts := ingest.Options{}
	debouncer, err := wireIngestBuildTrigger(&ingestFlags{archiveRoot: t.TempDir()}, &opts, startup)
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

	// The startup load reads the seeded settings.json (server.dataDir
	// pinned to the fixture root, lockTimeout 100ms) exactly as the RunE
	// would. No --archive-root is passed, so the consultation gate stays
	// open and the trigger must resolve the root from the settings layer
	// of the unified chain (ingest-server-paths FR-001) — pinned here
	// end to end: the startup line below must name the fixture's
	// database, not the flag decoy's.
	startup, err := loadIngestSettings(false, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings() error = %v", err)
	}

	// Capture the wiring's user-facing output through the Options writer
	// seams (AP-003): the startup line must land on opts.Stdout —
	// reverting to a bare fmt.Printf would leave stdoutBuf empty and
	// fail here, keeping the seam from becoming dead code. lockedBuffer
	// because the debouncer writes warnings from its own goroutine while
	// the test polls the contents.
	stdoutBuf := &lockedBuffer{}
	stderrBuf := &lockedBuffer{}
	// The inert cobra flag value is a decoy: with the gate open it must
	// not reach the chain, or the trigger would build the wrong tree.
	flags := &ingestFlags{archiveRoot: t.TempDir(), buildDebounce: "1s"}
	opts := ingest.Options{Stdout: stdoutBuf, Stderr: stderrBuf}
	debouncer, err := wireIngestBuildTrigger(flags, &opts, startup)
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
	// Explicit-flag position: the closed gate pins the temp root, keeping
	// this debounce-focused test off the machine's default layers.
	startup, err := loadIngestSettings(true, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings() error = %v", err)
	}
	_, err = wireIngestBuildTrigger(
		&ingestFlags{archiveRoot: t.TempDir(), buildDebounce: "500ms"}, &ingest.Options{}, startup)
	if err == nil {
		t.Fatal("wireIngestBuildTrigger() accepted a 500ms debounce, want the 1s minimum enforced")
	}
	for _, want := range []string{"minimum", "1s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}
