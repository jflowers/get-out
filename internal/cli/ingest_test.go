package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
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
