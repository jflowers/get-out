package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ollama"
	"github.com/jflowers/get-out/pkg/secrets"
	"github.com/jflowers/get-out/pkg/slackapi"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ---------------------------------------------------------------------------
// T017/T018: migrateFiles tests
// ---------------------------------------------------------------------------

func TestMigrateFiles_CopiesMissingFiles(t *testing.T) {
	t.Parallel()
	oldDir := t.TempDir()
	newDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(oldDir, "settings.json"), []byte(`{"logLevel":"INFO"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "conversations.json"), []byte(`{"conversations":[]}`), 0644); err != nil {
		t.Fatal(err)
	}

	if err := migrateFiles(oldDir, newDir); err != nil {
		t.Fatalf("migrateFiles() error: %v", err)
	}

	for _, name := range []string{"settings.json", "conversations.json"} {
		if _, err := os.Stat(filepath.Join(newDir, name)); err != nil {
			t.Errorf("expected %s to be migrated, but got error: %v", name, err)
		}
	}
}

func TestMigrateFiles_DoesNotOverwriteExisting(t *testing.T) {
	t.Parallel()
	oldDir := t.TempDir()
	newDir := t.TempDir()

	oldContent := []byte("old content")
	newContent := []byte("existing content")

	if err := os.WriteFile(filepath.Join(oldDir, "settings.json"), oldContent, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "settings.json"), newContent, 0644); err != nil {
		t.Fatal(err)
	}

	if err := migrateFiles(oldDir, newDir); err != nil {
		t.Fatalf("migrateFiles() error: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(newDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(newContent) {
		t.Errorf("migrateFiles overwrote existing file: got %q, want %q", got, newContent)
	}
}

func TestMigrateFiles_SensitiveFileMode(t *testing.T) {
	t.Parallel()
	oldDir := t.TempDir()
	newDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(oldDir, "credentials.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "token.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := migrateFiles(oldDir, newDir); err != nil {
		t.Fatalf("migrateFiles() error: %v", err)
	}

	for _, name := range []string{"credentials.json", "token.json"} {
		info, err := os.Stat(filepath.Join(newDir, name))
		if err != nil {
			t.Fatalf("expected %s to be migrated: %v", name, err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s permissions = %04o, want 0600", name, info.Mode().Perm())
		}
	}
}

// T018: old dir absent — no error.
func TestMigrateFiles_OldDirAbsent(t *testing.T) {
	t.Parallel()
	newDir := t.TempDir()
	oldDir := filepath.Join(t.TempDir(), "nonexistent")

	if err := migrateFiles(oldDir, newDir); err != nil {
		t.Fatalf("migrateFiles() with absent oldDir returned error: %v", err)
	}
}

// T018: file exists in both dirs — only new-dir file is kept (no overwrite).
func TestMigrateFiles_PartialNewDir(t *testing.T) {
	t.Parallel()
	oldDir := t.TempDir()
	newDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(oldDir, "settings.json"), []byte("old-settings"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "token.json"), []byte("old-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "settings.json"), []byte("new-settings"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := migrateFiles(oldDir, newDir); err != nil {
		t.Fatalf("migrateFiles() error: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(newDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-settings" {
		t.Errorf("settings.json was overwritten: got %q", got)
	}

	if _, err := os.Stat(filepath.Join(newDir, "token.json")); err != nil {
		t.Errorf("token.json was not migrated: %v", err)
	}
}

// ---------------------------------------------------------------------------
// T036: checkConfigDir tests
// ---------------------------------------------------------------------------

func TestCheckConfigDir(t *testing.T) {
	t.Parallel()

	t.Run("absent dir increments failCount", func(t *testing.T) {
		t.Parallel()
		d := newDoctor(io.Discard)
		d.checkConfigDir(filepath.Join(t.TempDir(), "nonexistent"), secrets.BackendFile)
		if d.failCount != 1 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=0 fail=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("path is a file increments failCount", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		filePath := filepath.Join(dir, "notadir")
		if err := os.WriteFile(filePath, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConfigDir(filePath, secrets.BackendFile)
		if d.failCount != 1 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=0 fail=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("valid dir with mode 0700 increments passCount only", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConfigDir(dir, secrets.BackendFile)
		if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=0 fail=0", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("valid dir with broad permissions increments pass and warn", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConfigDir(dir, secrets.BackendFile)
		if d.passCount != 1 || d.warnCount != 1 || d.failCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=1 fail=0", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("BackendKeychain: pass message contains backend name", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		d := newDoctor(&buf)
		d.checkConfigDir(dir, secrets.BackendKeychain)
		if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=0 fail=0", d.passCount, d.warnCount, d.failCount)
		}
		// The backend string should be "OS keychain" for BackendKeychain.
		if secrets.BackendKeychain.String() != "OS keychain" {
			t.Errorf("BackendKeychain.String() = %q, want %q", secrets.BackendKeychain.String(), "OS keychain")
		}
		if !strings.Contains(buf.String(), "OS keychain") {
			t.Errorf("output missing backend name %q (output: %s)", "OS keychain", buf.String())
		}
	})
}

// ---------------------------------------------------------------------------
// T036: checkConversations tests
// ---------------------------------------------------------------------------

func TestCheckConversations(t *testing.T) {
	t.Parallel()

	t.Run("absent file: failCount++", func(t *testing.T) {
		t.Parallel()
		d := newDoctor(io.Discard)
		d.checkConversations(t.TempDir())
		if d.failCount != 1 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want fail=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("corrupt JSON: failCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte("bad{json"), 0644); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConversations(dir)
		if d.failCount != 1 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want fail=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("empty conversations array: warnCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte(`{"conversations":[]}`), 0644); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConversations(dir)
		if d.warnCount != 1 || d.failCount != 0 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("valid conversations: passCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		content := `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkConversations(dir)
		if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1", d.passCount, d.warnCount, d.failCount)
		}
	})
}

// ---------------------------------------------------------------------------
// T036: checkPeople tests
// ---------------------------------------------------------------------------

func TestCheckPeople(t *testing.T) {
	t.Parallel()

	t.Run("absent file: warnCount++", func(t *testing.T) {
		t.Parallel()
		d := newDoctor(io.Discard)
		d.checkPeople(t.TempDir())
		if d.warnCount != 1 || d.failCount != 0 || d.passCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", d.passCount, d.warnCount, d.failCount)
		}
	})

	t.Run("present file: passCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "people.json"), []byte(`{}`), 0644); err != nil {
			t.Fatal(err)
		}
		d := newDoctor(io.Discard)
		d.checkPeople(dir)
		if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1", d.passCount, d.warnCount, d.failCount)
		}
	})
}

// ---------------------------------------------------------------------------
// T037: chromeLaunchCmd tests
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// T036: checkSlackTab tests
// ---------------------------------------------------------------------------

func TestCheckSlackTab_ConnectionError(t *testing.T) {
	t.Parallel()
	// Port 0 or an invalid port — chrome.Connect will fail, checkSlackTab
	// should increment warnCount and return without panicking.
	// Use a high port that is almost certainly not listening
	d := newDoctor(io.Discard)
	d.checkSlackTab(19999, "https://app.slack.com")
	if d.warnCount != 1 {
		t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", d.passCount, d.warnCount, d.failCount)
	}
	if d.passCount != 0 || d.failCount != 0 {
		t.Errorf("expected no pass/fail on connection error, got pass=%d fail=%d", d.passCount, d.failCount)
	}
}

func TestCheckSlackTab_DifferentInvalidPorts(t *testing.T) {
	t.Parallel()
	// Multiple invalid ports to ensure checkSlackTab handles them consistently.
	for _, port := range []int{19998, 19997, 19996} {
		d := newDoctor(io.Discard)
		d.checkSlackTab(port, "https://app.slack.com")
		if d.warnCount != 1 {
			t.Errorf("port %d: got warn=%d, want 1", port, d.warnCount)
		}
		if d.passCount != 0 || d.failCount != 0 {
			t.Errorf("port %d: got pass=%d fail=%d, want 0", port, d.passCount, d.failCount)
		}
	}
}

// ---------------------------------------------------------------------------
// T036: evalSlackTargets tests (extracted from checkSlackTab for testability)
// ---------------------------------------------------------------------------

func TestEvalSlackTargets_NoTargets(t *testing.T) {
	t.Parallel()
	d := newDoctor(io.Discard)
	d.evalSlackTargets(nil, "https://app.slack.com")
	if d.warnCount != 1 || d.passCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1", d.passCount, d.warnCount)
	}
}

func TestEvalSlackTargets_NoSlackTabs(t *testing.T) {
	t.Parallel()
	targets := []chrome.TargetInfo{
		{URL: "https://www.google.com", Type: "page", Title: "Google"},
		{URL: "https://github.com", Type: "page", Title: "GitHub"},
	}
	d := newDoctor(io.Discard)
	d.evalSlackTargets(targets, "https://app.slack.com")
	if d.warnCount != 1 || d.passCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1", d.passCount, d.warnCount)
	}
}

func TestEvalSlackTargets_OneSlackTab(t *testing.T) {
	t.Parallel()
	targets := []chrome.TargetInfo{
		{URL: "https://www.google.com", Type: "page", Title: "Google"},
		{URL: "https://app.slack.com/client/T123/C456", Type: "page", Title: "Slack"},
	}
	d := newDoctor(io.Discard)
	d.evalSlackTargets(targets, "https://app.slack.com")
	if d.passCount != 1 || d.warnCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=1 warn=0", d.passCount, d.warnCount)
	}
}

func TestEvalSlackTargets_MultipleSlackTabs(t *testing.T) {
	t.Parallel()
	targets := []chrome.TargetInfo{
		{URL: "https://app.slack.com/client/T123/C456", Type: "page", Title: "Slack 1"},
		{URL: "https://myworkspace.slack.com/messages", Type: "page", Title: "Slack 2"},
	}
	d := newDoctor(io.Discard)
	d.evalSlackTargets(targets, "https://app.slack.com")
	if d.passCount != 1 || d.warnCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=1 warn=0", d.passCount, d.warnCount)
	}
}

func TestCheckChrome_NotListening(t *testing.T) {
	t.Parallel()
	// checkChrome with a port that's not listening — should fail
	d := newDoctor(io.Discard)
	ok := d.checkChrome(19999)
	if ok {
		t.Error("checkChrome on invalid port should return false")
	}
	if d.failCount != 1 {
		t.Errorf("got fail=%d, want 1", d.failCount)
	}
	if d.passCount != 0 {
		t.Errorf("got pass=%d, want 0", d.passCount)
	}
}

// ---------------------------------------------------------------------------
// T037: chromeLaunchCmd tests
// ---------------------------------------------------------------------------

func TestChromeLaunchCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string // descriptive name (not used as goos)
		goos     string
		port     int
		wantSubs []string
	}{
		{
			name:     "darwin",
			goos:     "darwin",
			port:     9222,
			wantSubs: []string{`open -a "Google Chrome"`, "--remote-debugging-port=9222"},
		},
		{
			name:     "linux",
			goos:     "linux",
			port:     9222,
			wantSubs: []string{"google-chrome", "--remote-debugging-port=9222"},
		},
		{
			name:     "non-darwin else-branch (windows)",
			goos:     "windows",
			port:     9333,
			wantSubs: []string{"google-chrome", "--remote-debugging-port=9333"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := chromeLaunchCmd(tt.goos, tt.port)
			for _, sub := range tt.wantSubs {
				if !strings.Contains(got, sub) {
					t.Errorf("chromeLaunchCmd(%q, %d) = %q, missing substring %q", tt.goos, tt.port, got, sub)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Auto-launch Chrome helper tests
// ---------------------------------------------------------------------------

func TestChromeProfilePath(t *testing.T) {
	t.Parallel()

	path, err := chromeProfilePath()
	if err != nil {
		t.Fatalf("chromeProfilePath() returned error: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join(".get-out", "chrome-data")) {
		t.Errorf("chromeProfilePath() = %q, want suffix %q", path, filepath.Join(".get-out", "chrome-data"))
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error: %v", err)
	}
	if !strings.HasPrefix(path, home) {
		t.Errorf("chromeProfilePath() = %q, want prefix %q (home dir)", path, home)
	}
}

func TestFindChromeBinary(t *testing.T) {
	t.Parallel()

	result := findChromeBinary()
	switch runtime.GOOS {
	case "darwin":
		// On macOS with Chrome installed, should return the Chrome path.
		// Skip assertion if Chrome is not installed (e.g., CI without Chrome).
		if result == "" {
			t.Skip("Chrome not installed on this macOS system")
		}
		if result != "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" {
			t.Errorf("findChromeBinary() = %q, want macOS Chrome path", result)
		}
	case "linux":
		// On Linux, result depends on what's installed; just verify it doesn't panic.
		if result != "" {
			t.Logf("findChromeBinary() found: %s", result)
		} else {
			t.Skip("No Chrome binary found on this Linux system")
		}
	default:
		// On unsupported platforms, should return empty.
		if result != "" {
			t.Errorf("findChromeBinary() = %q on %s, want empty", result, runtime.GOOS)
		}
	}
}

func TestIsPortOpen(t *testing.T) {
	t.Parallel()

	t.Run("listening port returns true", func(t *testing.T) {
		t.Parallel()
		// Start a listener on a random port.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen error: %v", err)
		}
		defer ln.Close()

		port := ln.Addr().(*net.TCPAddr).Port
		if !isPortOpen(port) {
			t.Errorf("isPortOpen(%d) = false, want true (listener active)", port)
		}
	})

	t.Run("unused port returns false", func(t *testing.T) {
		t.Parallel()
		// Get a port by briefly listening, then close it.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen error: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()

		if isPortOpen(port) {
			t.Errorf("isPortOpen(%d) = true, want false (no listener)", port)
		}
	})
}

// ---------------------------------------------------------------------------
// T018: checkOllama tests
// ---------------------------------------------------------------------------

// ollamaMockServer creates an httptest.Server that simulates Ollama's
// ping (GET /) and model listing (GET /api/tags) endpoints.
// If models is nil, the /api/tags endpoint is not registered (simulating
// a server that only responds to ping).
func ollamaMockServer(t *testing.T, models []string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Only respond to exact root path to avoid catching /api/tags
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Ollama is running"))
	})
	if models != nil {
		mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
			type m struct {
				Name string `json:"name"`
			}
			var ms []m
			for _, name := range models {
				ms = append(ms, m{Name: name})
			}
			resp := struct {
				Models []m `json:"models"`
			}{Models: ms}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(resp)
		})
	}
	return httptest.NewServer(mux)
}

func TestCheckOllama_AllOK(t *testing.T) {
	t.Parallel()
	srv := ollamaMockServer(t, []string{"granite3-guardian:8b", "llama3:latest"})
	defer srv.Close()

	// checkOllama builds its client through the newOllamaClient seam, whose
	// production default is ollama.NewClient with the default HTTP client —
	// so the mock server's URL as the endpoint is probed exactly as
	// production would probe a configured endpoint (T025 rewiring).
	d := newDoctor(io.Discard)
	d.checkOllama(srv.URL, "granite3-guardian:8b")
	if d.passCount != 2 {
		t.Errorf("got pass=%d, want 2 (Ollama OK + model OK)", d.passCount)
	}
	if d.failCount != 0 {
		t.Errorf("got fail=%d, want 0", d.failCount)
	}
	if d.warnCount != 0 {
		t.Errorf("got warn=%d, want 0", d.warnCount)
	}
}

func TestCheckOllama_Unreachable(t *testing.T) {
	t.Parallel()
	// Use an endpoint that will refuse connections.
	d := newDoctor(io.Discard)
	d.checkOllama("http://127.0.0.1:1", "granite3-guardian:8b")
	if d.failCount != 1 {
		t.Errorf("got fail=%d, want 1 (Ollama unreachable)", d.failCount)
	}
	if d.passCount != 0 {
		t.Errorf("got pass=%d, want 0 (should not pass when unreachable)", d.passCount)
	}
}

func TestCheckOllama_ModelMissing(t *testing.T) {
	t.Parallel()
	// Server is reachable but the requested model is not in the tags list.
	srv := ollamaMockServer(t, []string{"llama3:latest", "codellama:7b"})
	defer srv.Close()

	d := newDoctor(io.Discard)
	d.checkOllama(srv.URL, "granite3-guardian:8b")
	if d.passCount != 1 {
		t.Errorf("got pass=%d, want 1 (Ollama OK)", d.passCount)
	}
	if d.failCount != 1 {
		t.Errorf("got fail=%d, want 1 (model missing)", d.failCount)
	}
}

// ---------------------------------------------------------------------------
// T026: checkTokenValid tests — hermetic through the chromeConnect and
// slackValidateAuth seams (no live Chrome, no Slack session)
// ---------------------------------------------------------------------------

// fakeChromeSession is the hermetic chromeSession stand-in for doctor's
// browser checks: canned targets, credentials, and errors instead of a live
// Chrome. It satisfies the chromeSession seam exactly, so checkSlackTab and
// checkTokenValid run against it unmodified.
type fakeChromeSession struct {
	targets      []chrome.TargetInfo
	listErr      error
	transport    *chrome.TabTransport
	workspace    *chrome.WorkspaceInfo
	transportErr error
}

// ListTargets returns the canned target list (or error).
func (s *fakeChromeSession) ListTargets(ctx context.Context) ([]chrome.TargetInfo, error) {
	return s.targets, s.listErr
}

// SlackTransport returns the canned in-browser transport and workspace metadata (or error).
func (s *fakeChromeSession) SlackTransport(ctx context.Context) (*chrome.TabTransport, *chrome.WorkspaceInfo, error) {
	return s.transport, s.workspace, s.transportErr
}

// Close is a no-op: the fake owns no browser to close.
func (s *fakeChromeSession) Close() {}

// fakeChromeConnector hands the browser checks a canned session (or a
// connection error) through the chromeConnect seam.
type fakeChromeConnector struct {
	session chromeSession
	err     error
}

// Connect returns the canned session or error.
func (c fakeChromeConnector) Connect(ctx context.Context, cfg *chrome.Config) (chromeSession, error) {
	return c.session, c.err
}

// withChromeConnect installs c as the chromeConnect seam for the test's
// duration and restores the production connector via t.Cleanup. Tests that
// override seams MUST NOT call t.Parallel: the seams are package-level vars
// shared by the whole package (the T005 seam-doc isolation discipline).
func withChromeConnect(t *testing.T, c chromeConnector) {
	t.Helper()
	orig := chromeConnect
	chromeConnect = c
	t.Cleanup(func() { chromeConnect = orig })
}

// withSlackValidateAuth installs f as the slackValidateAuth seam for the
// test's duration and restores the production closure via t.Cleanup. Same
// no-t.Parallel discipline as withChromeConnect.
func withSlackValidateAuth(t *testing.T, f func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error)) {
	t.Helper()
	orig := slackValidateAuth
	slackValidateAuth = f
	t.Cleanup(func() { slackValidateAuth = orig })
}

// slackTabTarget is the canned target list entry every token-check test
// uses: a page-type tab on a slack.com URL, which IsSlackURL counts.
func slackTabTarget() chrome.TargetInfo {
	return chrome.TargetInfo{TargetID: "T1", Type: "page", URL: "https://app.slack.com/client/T000/C000"}
}

func TestCheckTokenValid_AuthOK(t *testing.T) {
	wantTransport := chrome.NewTabTransport(nil)
	wantWS := &chrome.WorkspaceInfo{TeamID: "T000", TeamDomain: "get-out", TeamURL: "https://get-out.slack.com/"}
	var gotTransport http.RoundTripper
	var gotWS *chrome.WorkspaceInfo
	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets:   []chrome.TargetInfo{slackTabTarget()},
		transport: wantTransport,
		workspace: wantWS,
	}})
	withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
		gotTransport, gotWS = transport, ws
		return &slackapi.AuthTestResponse{OK: true, Team: "get-out", User: "op"}, nil
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkTokenValid(9222)

	if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/0/0\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if gotTransport != wantTransport || gotWS != wantWS {
		t.Errorf("seam received transport=%v ws=%v; want the session's transport and workspace handed through", gotTransport, gotWS)
	}
	out := buf.String()
	for _, sub := range []string{"Slack token: valid", "team get-out", "user op"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckTokenValid_NoSlackTabSkippedNotFailed(t *testing.T) {
	// Spec Edge Case 4: Chrome is up but no Slack tab is open — the token
	// check MUST be skipped (warn), never reported as pass or fail, and the
	// auth seam is never reached.
	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets: []chrome.TargetInfo{{TargetID: "T1", Type: "page", URL: "https://example.com/"}},
	}})
	authCalled := false
	withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
		authCalled = true
		return &slackapi.AuthTestResponse{OK: true}, nil
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkTokenValid(9222)

	if d.warnCount != 1 || d.passCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/1/0 (skipped, not passed, not failed)\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if authCalled {
		t.Error("auth seam reached without a Slack tab — the skip must happen before transport attachment")
	}
	if !strings.Contains(buf.String(), "Slack token check skipped (no Slack tab in Chrome)") {
		t.Errorf("output missing skip diagnostic\noutput: %s", buf.String())
	}
}

func TestCheckTokenValid_AuthErrorFailsWithHint(t *testing.T) {
	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets:   []chrome.TargetInfo{slackTabTarget()},
		transport: chrome.NewTabTransport(nil),
		workspace: &chrome.WorkspaceInfo{TeamID: "T000", TeamDomain: "get-out"},
	}})
	withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
		return nil, errors.New("authentication error: invalid_auth")
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkTokenValid(9222)

	if d.failCount != 1 || d.passCount != 0 || d.warnCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/0/1\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	out := buf.String()
	for _, sub := range []string{"Slack token: not valid", "Run: get-out setup-browser", "invalid_auth"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckTokenValid_ExtractErrorFailsWithHint(t *testing.T) {
	// A Slack tab exists but localStorage has no usable xoxc session — the
	// session is not signed in, which is a fail (the operator must re-run
	// setup-browser), never a silent skip.
	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets:      []chrome.TargetInfo{slackTabTarget()},
		transportErr: chrome.ErrNotSignedIn,
	}})
	withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
		t.Error("auth seam reached despite unsigned-in tab failure")
		return nil, errors.New("unreachable")
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkTokenValid(9222)

	if d.failCount != 1 || d.passCount != 0 || d.warnCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/0/1\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	out := buf.String()
	for _, sub := range []string{"Slack token: browser session unavailable", "Run: get-out setup-browser"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckTokenValid_ConnectErrorSkips(t *testing.T) {
	withChromeConnect(t, fakeChromeConnector{err: errors.New("could not dial")})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkTokenValid(9222)

	if d.warnCount != 1 || d.passCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/1/0 (connection failure skips)\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), "Slack token check skipped (could not connect to Chrome)") {
		t.Errorf("output missing skip diagnostic\noutput: %s", buf.String())
	}
}

// TestCheckSlackTab_FakeSession covers the T025 rewiring end-to-end: the
// check connects through the chromeConnect seam and evaluates the session's
// target list, so a fake session with a Slack tab passes.
func TestCheckSlackTab_FakeSession(t *testing.T) {
	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets: []chrome.TargetInfo{slackTabTarget()},
	}})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkSlackTab(9222, "https://app.slack.com")

	if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/0/0\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), "Slack tab found (1 tab(s))") {
		t.Errorf("output missing Slack tab pass line\noutput: %s", buf.String())
	}
}

// ---------------------------------------------------------------------------
// T027/T028/T030: checkSSHReach, sshAddr, checkIngestHealth, and the
// collector.stateDir traversal guard
// ---------------------------------------------------------------------------

// withDialFunc installs f as the dialFunc seam for the test's duration and
// restores the production dialer via t.Cleanup. Same no-t.Parallel
// discipline as the other seam helpers: the seams are package-level vars.
func withDialFunc(t *testing.T, f func(network, addr string, timeout time.Duration) (net.Conn, error)) {
	t.Helper()
	orig := dialFunc
	dialFunc = f
	t.Cleanup(func() { dialFunc = orig })
}

// fakeHTTPGetter is the canned httpGetter stand-in for the ingest health
// probe: it records the requested URL and call count, then returns a fixed
// status or error. checkIngestHealth only reads StatusCode and closes the
// body, so an empty NopCloser body is sufficient.
type fakeHTTPGetter struct {
	status int
	err    error
	gotURL string
	calls  int
}

// Get records the request and returns the canned response.
func (g *fakeHTTPGetter) Get(u string) (*http.Response, error) {
	g.calls++
	g.gotURL = u
	if g.err != nil {
		return nil, g.err
	}
	return &http.Response{StatusCode: g.status, Body: io.NopCloser(strings.NewReader(""))}, nil
}

// withHTTPClient installs g as the httpClient seam for the test's duration
// and restores the production client via t.Cleanup.
func withHTTPClient(t *testing.T, g httpGetter) {
	t.Helper()
	orig := httpClient
	httpClient = g
	t.Cleanup(func() { httpClient = orig })
}

func TestSSHAddr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{"bare host defaults to 22", "lap1", "lap1:22"},
		{"user segment stripped", "deploy@lap1", "lap1:22"},
		{"explicit port kept", "lap1:2222", "lap1:2222"},
		{"user and port", "deploy@lap1:2222", "lap1:2222"},
		{"userinfo strip is defensive (§2.6)", "user:pass@lap1", "lap1:22"},
		{"empty port counts as absent", "lap1:", "lap1:22"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sshAddr(tt.target); got != tt.want {
				t.Errorf("sshAddr(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestSSHEchoTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{"bare host unchanged", "lap1", "lap1"},
		{"user segment stripped", "deploy@lap1", "lap1"},
		{"user and port", "deploy@lap1:2222", "lap1:2222"},
		{"userinfo, query, and fragment stripped", "user:pass@lap1?x=1#f", "lap1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sshEchoTarget(tt.target); got != tt.want {
				t.Errorf("sshEchoTarget(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestCheckSSHReach_Reachable(t *testing.T) {
	var dialed string
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dialed = network + " " + addr
		// net.Pipe's error is documented as always nil; the peer end is
		// dropped because checkSSHReach only Close()s the conn.
		conn, _ := net.Pipe()
		return conn, nil
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkSSHReach("deploy@lap1:2222")

	if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/0/0\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if dialed != "tcp lap1:2222" {
		t.Errorf("dialed %q; want \"tcp lap1:2222\" (user stripped, port kept)", dialed)
	}
	out := buf.String()
	if !strings.Contains(out, "SSH: lap1:2222 reachable") {
		t.Errorf("output missing pass line\noutput: %s", out)
	}
	// §2.6: the echoed target renders host[:port] only.
	if strings.Contains(out, "deploy") {
		t.Errorf("output leaked the user segment\noutput: %s", out)
	}
}

func TestCheckSSHReach_UnreachableFailsWithHint(t *testing.T) {
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		return nil, errors.New("dial tcp: connection refused")
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkSSHReach("lap1")

	if d.failCount != 1 || d.passCount != 0 || d.warnCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/0/1\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	out := buf.String()
	for _, sub := range []string{"SSH: cannot reach lap1", "connection refused", "Check SSH config and keys", "ssh -T lap1"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckSSHReach_EmptyTargetDefaultsToLap1(t *testing.T) {
	// Spec Edge Case 6: an unset sshTarget falls back to the default
	// allow-listed lap1 and the check RUNS — it never skips.
	var dialed string
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dialed = addr
		conn, _ := net.Pipe()
		return conn, nil
	})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkSSHReach("")

	if d.passCount != 1 || d.failCount != 0 {
		t.Errorf("counts = pass %d, fail %d; want 1/0 (default target is probed, not skipped)\noutput: %s", d.passCount, d.failCount, buf.String())
	}
	if dialed != "lap1:22" {
		t.Errorf("dialed %q; want \"lap1:22\" (config.DefaultCollectorSSHTarget with the :22 default)", dialed)
	}
	if !strings.Contains(buf.String(), "SSH: lap1 reachable") {
		t.Errorf("output missing pass line naming the default target\noutput: %s", buf.String())
	}
}

// TestCheckIngestHealth_NotConfiguredFails pins collect-push-required
// FR-010: collect refuses to run without an ingest endpoint, so doctor
// reports the empty endpoint as a failure with the init remedy, never a
// warning — and never probes.
func TestCheckIngestHealth_NotConfiguredFails(t *testing.T) {
	fake := &fakeHTTPGetter{status: http.StatusOK}
	withHTTPClient(t, fake)

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkIngestHealth("")

	if d.warnCount != 0 || d.passCount != 0 || d.failCount != 1 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 0/0/1 (collect refuses without an endpoint)\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), "get-out init --role collector") {
		t.Errorf("output missing the init remedy\noutput: %s", buf.String())
	}
	if fake.calls != 0 {
		t.Errorf("probe reached the seam %d time(s); an empty endpoint must not probe", fake.calls)
	}
	if !strings.Contains(buf.String(), "Ingest: no ingestEndpoint configured") {
		t.Errorf("output missing skip diagnostic\noutput: %s", buf.String())
	}
}

func TestCheckIngestHealth_HealthyDerivesSanitizedURL(t *testing.T) {
	fake := &fakeHTTPGetter{status: http.StatusOK}
	withHTTPClient(t, fake)

	var buf bytes.Buffer
	d := newDoctor(&buf)
	// The configured value carries a path, query, fragment, and userinfo;
	// the probe URL must carry none of them (§2.6 sanitization by
	// construction: only scheme, host, and port survive the rebuild).
	d.checkIngestHealth("https://user:secret@lap1.example:8765/ingest?token=x#frag")

	if d.passCount != 1 || d.warnCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/0/0\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if want := "https://lap1.example:8765/healthz"; fake.gotURL != want {
		t.Errorf("probed %q; want %q (path replaced, query/fragment/userinfo dropped, scheme kept)", fake.gotURL, want)
	}
	out := buf.String()
	if !strings.Contains(out, "Ingest: healthy at https://lap1.example:8765/healthz") {
		t.Errorf("output missing pass line\noutput: %s", out)
	}
	for _, leaked := range []string{"user:secret", "token=x", "#frag"} {
		if strings.Contains(out, leaked) {
			t.Errorf("output leaked %q\noutput: %s", leaked, out)
		}
	}
}

func TestCheckIngestHealth_Non200Fails(t *testing.T) {
	withHTTPClient(t, &fakeHTTPGetter{status: http.StatusServiceUnavailable})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkIngestHealth("https://lap1.example:8765")

	if d.failCount != 1 || d.passCount != 0 {
		t.Errorf("counts = pass %d, fail %d; want 0/1\noutput: %s", d.passCount, d.failCount, buf.String())
	}
	out := buf.String()
	for _, sub := range []string{"Ingest: health check failed at https://lap1.example:8765/healthz (HTTP 503)", "check the SSH tunnel"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckIngestHealth_DialErrorFails(t *testing.T) {
	withHTTPClient(t, &fakeHTTPGetter{err: errors.New("dial tcp: connection refused")})

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkIngestHealth("https://lap1.example:8765")

	if d.failCount != 1 || d.passCount != 0 {
		t.Errorf("counts = pass %d, fail %d; want 0/1\noutput: %s", d.passCount, d.failCount, buf.String())
	}
	out := buf.String()
	for _, sub := range []string{"Ingest: health check failed at https://lap1.example:8765/healthz", "connection refused", "check the SSH tunnel"} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

func TestCheckIngestHealth_UnparseableFailsWithoutEcho(t *testing.T) {
	// §2.6: the diagnostic path never assumes a prior validation pass, so
	// an unparseable endpoint fails WITHOUT echoing the raw value — an
	// unvalidated string could carry userinfo (FR-011: no leak path).
	fake := &fakeHTTPGetter{status: http.StatusOK}
	withHTTPClient(t, fake)

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkIngestHealth("https://user:secret@/[::bad")

	if d.failCount != 1 || d.passCount != 0 {
		t.Errorf("counts = pass %d, fail %d; want 0/1\noutput: %s", d.passCount, d.failCount, buf.String())
	}
	if fake.calls != 0 {
		t.Errorf("probe reached the seam %d time(s); an unparseable endpoint must not probe", fake.calls)
	}
	out := buf.String()
	if !strings.Contains(out, "no health probe performed") {
		t.Errorf("output missing no-probe diagnostic\noutput: %s", out)
	}
	for _, leaked := range []string{"user:secret", "[::bad"} {
		if strings.Contains(out, leaked) {
			t.Errorf("output leaked the raw endpoint %q\noutput: %s", leaked, out)
		}
	}
}

func TestCheckIngestHealth_RedirectCountsAsFailure(t *testing.T) {
	// The production httpClient default must not follow redirects
	// (contracts/cli.md §2.4 C6: a 3xx counts as non-200 and fails).
	// Exercised against a real httptest redirect with the seam at its
	// production wiring — no override — so the default client's
	// CheckRedirect policy itself is under test.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkIngestHealth(srv.URL)

	if d.failCount != 1 || d.passCount != 0 {
		t.Errorf("counts = pass %d, fail %d; want 0/1 (a 302 is a failure, not followed)\noutput: %s", d.passCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), "(HTTP 302)") {
		t.Errorf("output missing the 3xx status\noutput: %s", buf.String())
	}
}

func TestRunCollectorSuite_StateDirTraversalGuard(t *testing.T) {
	// T030 (spec Edge Case 7): a traversing collector.stateDir is reported
	// as a validation error using the pkg/config rule's own text, and no
	// state probe runs. The guard is unreachable through LoadSettings (the
	// load itself rejects the value and degrades doctor to defaults), so
	// it is exercised by calling the suite directly — the point-of-use
	// defense the baseline orphan checks follow for the same reason.
	withChromePort(t, 1) // Chrome down: C2/C3 skip as warns, no browser
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		conn, _ := net.Pipe()
		return conn, nil
	})

	settings := &config.Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		Collector:         &config.CollectorConfig{SSHTarget: "lap1", StateDir: "../escape"},
	}

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.runCollectorSuite(settings)

	// Guard fail + Chrome fail; C2/C3 skip warns; Ollama nil and the
	// unset ingest endpoint each fail (collect-push-required FR-009/
	// FR-010); SSH passes through the fake dial. The remaining checks
	// run — only state-derived probing is suppressed, and none of them
	// read stateDir.
	if d.failCount != 4 || d.warnCount != 2 || d.passCount != 1 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/2/4\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), `collector.stateDir "../escape" contains a ".." path segment`) {
		t.Errorf("output missing the pkg/config validation-error text\noutput: %s", buf.String())
	}
}

func TestRunCollectorSuite_ValidStateDirNoGuardRow(t *testing.T) {
	// The T030 guard is silent for a valid stateDir: no diagnostic row, no
	// counted result — the all-pass matrix in TestRunDoctorCollectorMatrix
	// covers the same silence at the orchestration level.
	withChromePort(t, 1)
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		conn, _ := net.Pipe()
		return conn, nil
	})

	settings := &config.Settings{
		SlackWorkspaceURL: "https://app.slack.com",
		Collector:         &config.CollectorConfig{SSHTarget: "lap1", StateDir: "~/.get-out/collector-state"},
	}

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.runCollectorSuite(settings)

	if strings.Contains(buf.String(), "collector.stateDir") {
		t.Errorf("valid stateDir produced a guard diagnostic\noutput: %s", buf.String())
	}
}

func TestLaunchChrome_NoBinary(t *testing.T) {
	t.Parallel()

	// launchChrome calls findChromeBinary() internally.
	// On a system without Chrome, it should return an error.
	// To test this reliably without modifying findChromeBinary, we test
	// with a path that won't have Chrome on any system.
	// Note: This test verifies the error path when the binary is empty,
	// but since findChromeBinary() checks the real system, we test the
	// launchChrome function's contract: it should fail gracefully.

	// We can't easily mock findChromeBinary since it's a package-level function.
	// Instead, test that providing an invalid profile path still invokes the
	// binary check first. On systems with Chrome, this will actually try to
	// start Chrome, so we skip if Chrome is found.
	if findChromeBinary() != "" {
		t.Skip("Chrome is installed; cannot test missing-binary path")
	}

	cmd, err := launchChrome("/tmp/test-profile", 19999, "https://app.slack.com")
	if err == nil {
		t.Error("launchChrome() should return error when Chrome binary is not found")
		if cmd != nil && cmd.Process != nil {
			cmd.Process.Kill()
		}
	}
	if cmd != nil {
		t.Error("launchChrome() should return nil cmd on error")
	}
	if err != nil && !strings.Contains(err.Error(), "Chrome not found") {
		t.Errorf("error message = %q, want it to contain %q", err.Error(), "Chrome not found")
	}
}

// ---------------------------------------------------------------------------
// #19 Drive removal Phase 0: orphaned-credential doctor warnings
// ---------------------------------------------------------------------------

// fakeSecretStore is an in-memory secrets.SecretStore used to test
// store-backed doctor checks without touching the OS keychain. It lets the
// secret-store orphan checks be exercised independently of the on-disk
// credentials.json/token.json checks (which share the same file names).
type fakeSecretStore struct {
	values map[string]string
}

// newFakeSecretStore returns an empty in-memory secret store.
func newFakeSecretStore() *fakeSecretStore {
	return &fakeSecretStore{values: make(map[string]string)}
}

// Get returns the stored value for key, or secrets.ErrNotFound when absent.
func (f *fakeSecretStore) Get(key string) (string, error) {
	if v, ok := f.values[key]; ok {
		return v, nil
	}
	return "", secrets.ErrNotFound
}

// Set stores value under key.
func (f *fakeSecretStore) Set(key, value string) error {
	f.values[key] = value
	return nil
}

// Delete removes key from the store. No error when already absent.
func (f *fakeSecretStore) Delete(key string) error {
	delete(f.values, key)
	return nil
}

// withChromePort points the package-level chromePort at port for the
// duration of the test and restores the original value afterwards. Like
// withConfigDir, tests using it MUST NOT call t.Parallel (sequential
// tests never run concurrently with other tests).
func withChromePort(t *testing.T, port int) {
	t.Helper()
	orig := chromePort
	chromePort = port
	t.Cleanup(func() { chromePort = orig })
}

// TestCheckOrphanedDriveCredentials covers the #19 Phase 0 orphan-warning
// contract extracted from runDoctor: warn output plus warnCount
// increments, warnings only (never failures), nothing auto-deleted.
func TestCheckOrphanedDriveCredentials(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		files         []string // orphan files to create in the config dir
		storeKeys     []string // keys pre-populated in the fake secret store
		wantWarnCount int
		wantContains  []string
	}{
		{
			name:          "no orphans",
			wantWarnCount: 0,
		},
		{
			name:          "credentials.json orphan file",
			files:         []string{"credentials.json"},
			wantWarnCount: 1,
			wantContains:  []string{"Orphaned Drive file present: credentials.json", "Run: rm"},
		},
		{
			name:          "token.json orphan file",
			files:         []string{"token.json"},
			wantWarnCount: 1,
			wantContains:  []string{"Orphaned Drive file present: token.json", "Run: rm"},
		},
		{
			name:          "both orphan files",
			files:         []string{"credentials.json", "token.json"},
			wantWarnCount: 2,
			wantContains:  []string{"credentials.json", "token.json"},
		},
		{
			name:          "oauth token in secret store",
			storeKeys:     []string{secrets.KeyOAuthToken},
			wantWarnCount: 1,
			wantContains:  []string{"Orphaned OAuth token in secret store", "security delete-generic-password -s " + secrets.ServiceName},
		},
		{
			name:          "oauth credentials in secret store",
			storeKeys:     []string{secrets.KeyClientCredentials},
			wantWarnCount: 1,
			wantContains:  []string{"Orphaned OAuth credentials in secret store", "security delete-generic-password -s " + secrets.ServiceName},
		},
		{
			name:          "all orphans",
			files:         []string{"credentials.json", "token.json"},
			storeKeys:     []string{secrets.KeyOAuthToken, secrets.KeyClientCredentials},
			wantWarnCount: 4,
			wantContains:  []string{"Orphaned Drive file present", "Orphaned OAuth token", "Orphaned OAuth credentials"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := newFakeSecretStore()
			for _, key := range tt.storeKeys {
				store.values[key] = "stub"
			}

			var buf bytes.Buffer
			d := newDoctor(&buf)
			d.checkOrphanedDriveCredentials(dir, store)
			out := buf.String()

			if d.warnCount != tt.wantWarnCount {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			if d.warnCount == 0 && strings.Contains(out, "Orphaned") {
				t.Errorf("unexpected orphan warning with no orphans\noutput: %s", out)
			}
		})
	}
}

// TestCheckPlaintextSlackToken covers the CC-FR-004 hygiene-warning contract:
// the check detects the legacy plaintext token exclusively through the
// LoadSettings stale-key warnings (the single detection mechanism — it never
// re-reads or re-parses settings.json), warns exactly once with the jq
// removal hint when the key is present, stays silent when it is absent or the
// file fails to load, never fails the check, and never prints the token
// value.
func TestCheckPlaintextSlackToken(t *testing.T) {
	t.Parallel()
	// Sentinel value proving the no-leak rule (CC-FR-004 Scenario: Token
	// value not leaked): warnings carry the key name only, never the value.
	const tokenValue = "xoxb-secret-value"

	tests := []struct {
		name          string
		settings      string // settings.json content; "" means no file at all
		wantWarnCount int
		wantContains  []string
	}{
		{
			name:          "token present warns once with jq hint",
			settings:      `{"slackBotToken": "` + tokenValue + `", "slackWorkspaceUrl": "https://app.slack.com"}`,
			wantWarnCount: 1,
			wantContains: []string{
				"plaintext slackBotToken in settings.json — SHOULD be removed (code never reads it)",
				"jq 'del(.slackBotToken)'",
			},
		},
		{
			name:          "token absent emits no warning",
			settings:      `{"slackWorkspaceUrl": "https://app.slack.com"}`,
			wantWarnCount: 0,
		},
		{
			name:          "settings file absent emits no warning",
			settings:      "",
			wantWarnCount: 0,
		},
		{
			name:          "malformed settings emits no token warning",
			settings:      "bad{json",
			wantWarnCount: 0,
		},
		{
			name:          "other stale key does not trigger the hygiene warning",
			settings:      `{"orphanField": "x", "slackWorkspaceUrl": "https://app.slack.com"}`,
			wantWarnCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.settings != "" {
				if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(tt.settings), 0600); err != nil {
					t.Fatal(err)
				}
			}

			// Reuse the single LoadSettings result like runDoctor does — the
			// check must not re-read the file (D4). On load error the
			// doctor degrades to defaults; pass the LoadResult (or nil on
			// hard error) so checkPlaintextSlackToken's nil guard is
			// exercised. For malformed JSON we pass the nil result to
			// verify the silent-on-error contract.
			result, err := config.LoadSettings(filepath.Join(dir, "settings.json"))
			if err != nil {
				// runDoctor would have fallen back to DefaultSettings, but
				// the token warning must stay silent on load failure per
				// CC-FR-004 — both nil and default produce no warning.
				result = nil
			}
			var buf bytes.Buffer
			d := newDoctor(&buf)
			d.checkPlaintextSlackToken(result, dir)
			out := buf.String()

			if d.warnCount != tt.wantWarnCount {
				t.Errorf("warnCount = %d, want %d (output: %s)", d.warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q (output: %s)", sub, out)
				}
			}

			// CC-FR-004: the token value MUST NOT appear in doctor output.
			if strings.Contains(out, tokenValue) {
				t.Errorf("output leaked token value %q (output: %s)", tokenValue, out)
			}

			if tt.wantWarnCount > 0 {
				// Exactly one hygiene warning: the loader's generic stale-key
				// wording for this key is replaced, never emitted alongside
				// (CC-FR-004 Scenario: Doctor warns on slackBotToken).
				if n := strings.Count(out, "plaintext slackBotToken in settings.json"); n != 1 {
					t.Errorf("hygiene warning emitted %d times, want exactly 1 (output: %s)", n, out)
				}
				if strings.Contains(out, "unknown settings.json key") {
					t.Errorf("output emitted the loader's generic stale-key wording alongside the hygiene warning, CC-FR-004 requires replacement (output: %s)", out)
				}
				// The jq hint names the actual settings.json path.
				if want := filepath.Join(dir, "settings.json"); !strings.Contains(out, want) {
					t.Errorf("jq hint does not name the settings.json path %q (output: %s)", want, out)
				}
			} else if strings.Contains(out, "slackBotToken") {
				t.Errorf("unexpected slackBotToken warning with key absent (output: %s)", out)
			}
		})
	}
}

// TestCheckLegacyService covers the #19 stranded-v1-service warning contract:
// read-only detection of the v1 hourly scheduler artifacts with manual
// removal hints, warnings only (never failures), nothing auto-deleted.
func TestCheckLegacyService(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		goos          string
		files         []string // relative paths under a temp home to create
		wantWarnCount int
		wantContains  []string
	}{
		{
			name:          "nothing installed",
			goos:          "darwin",
			wantWarnCount: 0,
		},
		{
			name:          "unsupported platform skipped",
			goos:          "windows",
			files:         []string{".local/bin/get-out-wrapper.sh"},
			wantWarnCount: 0,
		},
		{
			name:          "macOS plist and wrapper installed",
			goos:          "darwin",
			files:         []string{"Library/LaunchAgents/com.jflowers.get-out.plist", ".local/bin/get-out-wrapper.sh"},
			wantWarnCount: 1,
			wantContains:  []string{"launchctl bootout", "rm "},
		},
		{
			name:          "linux timer units installed",
			goos:          "linux",
			files:         []string{".config/systemd/user/get-out.service", ".config/systemd/user/get-out.timer", ".local/bin/get-out-wrapper.sh"},
			wantWarnCount: 1,
			wantContains:  []string{"systemctl --user disable --now get-out.timer", "systemctl --user daemon-reload", "rm "},
		},
		{
			name:          "wrapper only still flagged",
			goos:          "darwin",
			files:         []string{".local/bin/get-out-wrapper.sh"},
			wantWarnCount: 1,
			wantContains:  []string{"rm "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			for _, rel := range tt.files {
				full := filepath.Join(home, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
					t.Fatalf("os.MkdirAll(%q) error: %v", filepath.Dir(full), err)
				}
				if err := os.WriteFile(full, []byte("v1 artifact\n"), 0600); err != nil {
					t.Fatalf("os.WriteFile(%q) error: %v", full, err)
				}
			}

			var buf bytes.Buffer
			d := newDoctor(&buf)
			d.checkLegacyService(home, tt.goos)
			out := buf.String()

			if d.warnCount != tt.wantWarnCount {
				t.Errorf("checkLegacyService() warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("checkLegacyService() output missing %q\noutput: %s", sub, out)
				}
			}
			if d.warnCount == 0 && strings.Contains(out, "Legacy v1") {
				t.Errorf("unexpected legacy-service warning with nothing installed\noutput: %s", out)
			}
			// Read-only contract: detection never deletes the artifacts.
			for _, rel := range tt.files {
				full := filepath.Join(home, filepath.FromSlash(rel))
				if _, err := os.Stat(full); err != nil {
					t.Errorf("checkLegacyService() deleted %q (must be read-only): %v", rel, err)
				}
			}
		})
	}
}

// TestRunDoctor covers runDoctor's orchestration through its extracted body
// runDoctorChecks (the code-review HIGH gap: the settings-load degradation,
// the CC-FR-004 plaintext-token hygiene warning, and the check ordering had
// no direct test — helper unit tests alone left the branching uncovered).
// Every scenario runs against a temp config dir, a closed Chrome port (1 —
// nothing listens there without root, so the connection is refused
// deterministically), an empty fake secret store, and a temp home (no legacy
// v1 service, no old config dir), making the expected pass/warn/fail counts
// exact rather than incidental. runDoctor itself stays a thin os.Exit
// wrapper around runDoctorChecks.
//
// T024 (FR-007) moved the Chrome, Slack tab, token, and Ollama checks into
// the collector suite, gated on pointer presence of the collector section:
// the no-collector scenarios below therefore count baseline rows only and
// assert the no-role hint, while the collector-role scenario (ollama
// unreachable) counts the suite's Chrome-down skips and Ollama failure
// (research.md Decision 3: on no-role or server-only hosts the three former
// unconditional checks no longer run, so baseline counts differ by role
// configuration).
func TestRunDoctor(t *testing.T) {
	// Sentinel value proving the no-leak rule at the orchestration level:
	// the full doctor flow never prints the token value (CC-FR-004).
	const tokenValue = "xoxb-run-doctor-secret"

	tests := []struct {
		name       string
		files      map[string]string // config-dir files to create
		dirMode    os.FileMode       // config dir permissions (runInit creates 0700)
		legacyHome bool              // create a v1 ~/.config/get-out under home
		wantPass   int
		wantWarn   int
		wantFail   int
		wantOutput []string
		notOutput  []string
	}{
		{
			// settings.json is optional: LoadSettings returns defaults with
			// no error, so doctor starts from DefaultSettings (Ollama nil →
			// sensitivity check skipped) without a degradation warning. No
			// collector section → baseline only, plus the FR-007 no-role
			// hint (uncounted) pointing at init.
			name:     "missing settings degrades to defaults without warning",
			dirMode:  0700,
			files:    nil,
			wantPass: 2, // config directory, collector-state first run
			wantWarn: 1, // people.json missing
			wantFail: 1, // conversations.json missing
			wantOutput: []string{
				"Config directory exists",
				"conversations.json: failed to read conversations config",
				"people.json not found",
				"No role configured — run: get-out init --role collector|server",
			},
			notOutput: []string{"Chrome not reachable", "── Collector ──"},
		},
		{
			// CS-005: a hard settings load error is reported as a warning and
			// doctor keeps running on defaults instead of crashing.
			name: "malformed settings warns and continues on defaults",
			files: map[string]string{
				"settings.json": "bad{json",
			},
			dirMode:  0700,
			wantPass: 2,
			wantWarn: 2, // settings load failure, people.json missing
			wantFail: 1, // conversations.json missing
			wantOutput: []string{
				"settings.json failed to load: failed to parse settings",
			},
		},
		{
			// CC-FR-004: the hygiene warning fires exactly once with the jq
			// removal hint, the token value never prints, and the loader's
			// generic stale-key wording is replaced rather than duplicated.
			name: "plaintext slackBotToken warns with removal hint, never the value",
			files: map[string]string{
				"settings.json": `{"slackBotToken": "` + tokenValue + `"}`,
			},
			dirMode:  0700,
			wantPass: 2,
			wantWarn: 2, // hygiene warning, people.json missing
			wantFail: 1, // conversations.json missing
			wantOutput: []string{
				"plaintext slackBotToken in settings.json — SHOULD be removed (code never reads it)",
				"jq 'del(.slackBotToken)'",
			},
			notOutput: []string{tokenValue, "unknown settings.json key"},
		},
		{
			// DR-FR-004: orphaned v1 Drive credentials warn but never fail.
			name: "orphaned drive credentials warn without failing",
			files: map[string]string{
				"settings.json":    `{"slackWorkspaceUrl": "https://app.slack.com"}`,
				"credentials.json": "{}",
				"token.json":       "{}",
			},
			dirMode:  0700,
			wantPass: 2,
			wantWarn: 3, // two orphan files, people.json missing
			wantFail: 1, // conversations.json missing
			wantOutput: []string{
				"Orphaned Drive file present: credentials.json (SHOULD be deleted manually)",
				"Orphaned Drive file present: token.json (SHOULD be deleted manually)",
			},
		},
		{
			// CF-003 hygiene: a broadly readable config dir (0755) warns with
			// the chmod remediation hint but still passes the existence check.
			name:     "config dir permissions broader than 0700 warn without failing",
			dirMode:  0755,
			wantPass: 2,
			wantWarn: 2, // permissions, people.json missing
			wantFail: 1, // conversations.json missing
			wantOutput: []string{
				"Config directory exists",
				"Config directory permissions are broader than 0700",
			},
		},
		{
			// The Ollama sensitivity check is conditional (T022/T029): it
			// only runs when settings configure it — and since T024 it runs
			// inside the collector suite, so the section must be present.
			// An enabled but unreachable endpoint fails the check without
			// failing the doctor run's other results; Chrome down (port 1)
			// skips C2/C3 as warns, never fails. Single role → no section
			// label (contracts/cli.md §2.4 dual-role labeling).
			name: "ollama enabled but unreachable fails the sensitivity check",
			files: map[string]string{
				"settings.json": `{"collector": {}, "ollama": {"enabled": true, "endpoint": "http://127.0.0.1:1", "model": "granite3-guardian:8b"}}`,
			},
			dirMode:  0700,
			wantPass: 3, // config directory, collector-state first run, SSH reach (fake dial)
			wantWarn: 3, // people.json missing, Slack tab skipped, Slack token skipped
			wantFail: 4, // conversations.json missing, Chrome unreachable, Ollama unreachable, no ingestEndpoint
			wantOutput: []string{
				"Ollama: not reachable at http://127.0.0.1:1",
				"Start Ollama: ollama serve",
				"Slack tab check skipped (Chrome not reachable)",
				"Slack token check skipped (Chrome not reachable)",
				"Ingest: no ingestEndpoint configured",
			},
			notOutput: []string{"── Collector ──", "No role configured"},
		},
		{
			// T019: a stranded v1 ~/.config/get-out alongside the new
			// ~/.get-out warns with the manual removal hint (read-only).
			name:       "old v1 config dir alongside new warns",
			dirMode:    0700,
			legacyHome: true,
			wantPass:   2,
			wantWarn:   2, // old dir, people.json missing
			wantFail:   1, // conversations.json missing
			wantOutput: []string{
				"Old config dir ~/.config/get-out/ still exists alongside ~/.get-out/",
				"Run: rm -rf ~/.config/get-out/",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			// t.TempDir() is 0755 in this environment; runInit creates the
			// real config dir 0700, so normalize to the steady state the
			// counts below assume (the 0755 scenario exercises the warning).
			if err := os.Chmod(dir, tt.dirMode); err != nil {
				t.Fatal(err)
			}
			for name, content := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			withConfigDir(t, dir)
			withChromePort(t, 1)

			origStore, origBackend := secretStore, secretBackend
			secretStore = newFakeSecretStore()
			secretBackend = secrets.BackendFile
			t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

			// Collector-suite C5 seam: the SSH reachability dial must never
			// leave the machine (the collector-role scenario's default
			// lap1 target would otherwise hit real DNS). The fake answers
			// with an in-memory pipe; an accidental C5 run outside a
			// collector-role scenario shifts the counts and fails the case.
			// net.Pipe's error is documented as always nil; the peer end is
			// dropped because checkSSHReach only Close()s the conn.
			origDial := dialFunc
			dialFunc = func(network, addr string, timeout time.Duration) (net.Conn, error) {
				conn, _ := net.Pipe()
				return conn, nil
			}
			t.Cleanup(func() { dialFunc = origDial })

			var buf bytes.Buffer
			home := t.TempDir()
			if tt.legacyHome {
				// T019: a leftover v1 config directory under the fake home.
				if err := os.MkdirAll(filepath.Join(home, ".config", "get-out"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			d := runDoctorChecks(&buf, home, "linux")

			if d.passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", d.passCount, tt.wantPass, buf.String())
			}
			if d.warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarn, buf.String())
			}
			if d.failCount != tt.wantFail {
				t.Errorf("failCount = %d, want %d\noutput: %s", d.failCount, tt.wantFail, buf.String())
			}

			out := buf.String()
			for _, sub := range tt.wantOutput {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			for _, sub := range tt.notOutput {
				if strings.Contains(out, sub) {
					t.Errorf("output must not contain %q\noutput: %s", sub, out)
				}
			}

			// The summary line reflects the counted results (formatDoctorSummary
			// contract at the orchestration level).
			wantSummary := fmt.Sprintf("  %d passed · %d warnings · %d failures", d.passCount, d.warnCount, d.failCount)
			if !strings.Contains(out, wantSummary) {
				t.Errorf("output missing summary %q\noutput: %s", wantSummary, out)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T023: doctor harness — collector-only matrix through runDoctorChecks
// ---------------------------------------------------------------------------

// fakeOllamaClient is the canned ollamaClient stand-in: recorded Ping and
// ModelAvailable calls with fixed outcomes.
type fakeOllamaClient struct {
	pingErr  error
	modelOK  bool
	modelErr error
	pings    int
	models   int
}

// Ping records the call and returns the canned outcome.
func (c *fakeOllamaClient) Ping(ctx context.Context) error {
	c.pings++
	return c.pingErr
}

// ModelAvailable records the call and returns the canned outcome.
func (c *fakeOllamaClient) ModelAvailable(ctx context.Context) (bool, error) {
	c.models++
	return c.modelOK, c.modelErr
}

// withNewOllamaClient installs f as the newOllamaClient seam for the test's
// duration and restores the production factory via t.Cleanup.
func withNewOllamaClient(t *testing.T, f func(endpoint, model string, opts ...ollama.Option) ollamaClient) {
	t.Helper()
	orig := newOllamaClient
	newOllamaClient = f
	t.Cleanup(func() { newOllamaClient = orig })
}

// TestRunDoctorCollectorMatrix drives the full doctor battery (FR-007
// orchestration + FR-008's collector suite) on collector-role configs with
// every injectable seam faked: chromeConnect/slackValidateAuth for the
// browser checks, newOllamaClient for the sensitivity filter, dialFunc for
// SSH, and httpClient for ingest health. Chrome reachability itself rides
// an httptest server (checkChrome keeps its own inline client by design),
// so no probe leaves the machine. The baseline fixtures (conversations.json
// with one conversation, people.json, no checkpoint) pin the baseline at
// exactly 4 passes and 0 warns/fails, making every case's counts exact.
//
// runDoctor's exit contract (exit 1 when failCount > 0) is asserted at the
// decision variable — the command wrapper is a thin os.Exit shell around
// runDoctorChecks, the same note TestRunDoctor carries.
// staticSettings lifts a constant settings document into the matrix's
// cfgDir-parameterized shape; cases that need a temp path inlined build
// their own closure instead.
func staticSettings(doc string) func(cfgDir string) string {
	return func(string) string { return doc }
}

func TestRunDoctorCollectorMatrix(t *testing.T) {
	// Sentinel credentials proving FR-011 at the battery level: the full
	// collector run never prints the token or the cookie.
	const (
		tokenValue  = "xoxc-matrix-secret"
		cookieValue = "d-matrix-secret"
	)

	tests := []struct {
		name           string
		settingsJSON   func(cfgDir string) string
		extraFiles     map[string]string // extra cfgDir fixtures (e.g. a fresh slack.db)
		chromeUp       bool              // serve HTTP on the Chrome debug port vs closed port 1
		wantPass       int               // exact pass/warn/fail counts per §2.5
		wantWarn       int               //
		wantFail       int               //
		wantOllamaPing int               // expected calls into the fake Ollama client
		wantIngestGet  int               // expected calls into the fake ingest getter
		wantDialed     []string          // expected dialFunc address sequence
		wantOutput     []string
		notOutput      []string
	}{
		{
			// All six collector checks pass (Ollama enabled → C4 emits its
			// reachability and model rows; the other checks one row each).
			name:           "all collector checks pass with ollama enabled",
			settingsJSON:   staticSettings(`{"collector": {"ingestEndpoint": "https://lap1.example:8765"}, "ollama": {"enabled": true}}`),
			chromeUp:       true,
			wantPass:       11, // 4 baseline + Chrome, Slack tab, token, Ollama, model, SSH, ingest
			wantWarn:       0,
			wantFail:       0,
			wantDialed:     []string{"lap1:22"},
			wantOllamaPing: 1,
			wantIngestGet:  1,
			wantOutput: []string{
				"Chrome reachable on port",
				"Slack tab found (1 tab(s))",
				"Slack token: valid (team get-out, user op)",
				"Ollama: OK (http://localhost:11434)",
				"Sensitivity model: OK (granite3-guardian:8b)",
				"SSH: lap1 reachable",
				"Ingest: healthy at https://lap1.example:8765/healthz",
			},
			notOutput: []string{"── Collector ──", "No role configured"},
		},
		{
			// Chrome down: C2/C3 are skipped as warns — never fails, never
			// passes — and the token check is skipped with them; the
			// Chrome failure is the suite's only fail, so runDoctor's exit
			// condition (failCount > 0) holds.
			name:           "chrome down skips slack tab and token as warns",
			settingsJSON:   staticSettings(`{"collector": {"ingestEndpoint": "https://lap1.example:8765"}, "ollama": {"enabled": true}}`),
			chromeUp:       false,
			wantPass:       8, // 4 baseline + Ollama, model, SSH, ingest
			wantWarn:       2, // Slack tab skipped, Slack token skipped
			wantFail:       1, // Chrome unreachable
			wantDialed:     []string{"lap1:22"},
			wantOllamaPing: 1,
			wantIngestGet:  1,
			wantOutput: []string{
				"Chrome not reachable on port 1",
				"Slack tab check skipped (Chrome not reachable)",
				"Slack token check skipped (Chrome not reachable)",
			},
			notOutput: []string{"Slack tab found", "Slack token: valid", "── Collector ──"},
		},
		{
			// collect-push-required FR-009 (superseding 007-v2-cli-roles
			// FR-010 for the collector suite): ollama.enabled == false is a
			// failure — collect refuses without a classifier — and the
			// Ollama seam is never reached.
			name:           "ollama disabled fails without probing",
			settingsJSON:   staticSettings(`{"collector": {"ingestEndpoint": "https://lap1.example:8765"}, "ollama": {"enabled": false}}`),
			chromeUp:       true,
			wantPass:       9, // 4 baseline + Chrome, Slack tab, token, SSH, ingest
			wantWarn:       0,
			wantFail:       1, // classifier disabled
			wantDialed:     []string{"lap1:22"},
			wantOllamaPing: 0,
			wantIngestGet:  1,
			wantOutput:     []string{"Ollama: classifier disabled", "get-out init --role collector"},
			notOutput:      []string{"Sensitivity model:", "── Collector ──"},
		},
		{
			// Edge Case 6 + the unset-ingest contract: `collector: {}`
			// loads with sshTarget defaulted to lap1. With no ollama
			// section and an empty ingestEndpoint, collect would refuse,
			// so both are failures (collect-push-required FR-009/FR-010).
			name:           "empty collector section defaults ssh target and fails on unset ingest and classifier",
			settingsJSON:   staticSettings(`{"collector": {}}`),
			chromeUp:       true,
			wantPass:       8, // 4 baseline + Chrome, Slack tab, token, SSH
			wantWarn:       0,
			wantFail:       2, // no ingestEndpoint, classifier disabled
			wantDialed:     []string{"lap1:22"},
			wantOllamaPing: 0,
			wantIngestGet:  0,
			wantOutput: []string{
				"SSH: lap1 reachable",
				"Ingest: no ingestEndpoint configured",
				"Ollama: classifier disabled",
			},
			notOutput: []string{"── Collector ──", "No role configured"},
		},
		{
			// Dual-role config (collector + server sections): both suites
			// render their T006 section labels, and the server suite's S1-S3
			// run against a real data dir (the cfgDir itself, holding a fresh
			// slack.db) with S2 satisfied through the faked dial — the
			// default bind 127.0.0.1:8765 is the second dial after lap1:22.
			name: "dual role config labels both suites",
			settingsJSON: func(cfgDir string) string {
				return fmt.Sprintf(`{"collector": {}, "server": {"dataDir": %q}}`, cfgDir)
			},
			extraFiles:     map[string]string{"slack.db": "{}"},
			chromeUp:       true,
			wantPass:       11, // 4 baseline + Chrome, tab, token, SSH + data dir, ingest listening, slack.db
			wantWarn:       0,
			wantFail:       2, // collector: no ingestEndpoint, classifier disabled
			wantDialed:     []string{"lap1:22", "127.0.0.1:8765"},
			wantOllamaPing: 0,
			wantIngestGet:  0,
			wantOutput: []string{
				"── Collector ──",
				"── Server ──",
				"Data dir:",
				"Ingest receiver: listening on 127.0.0.1:8765",
				"slack.db: present and fresh",
			},
			notOutput: []string{"No role configured"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			// t.TempDir() is 0755 here; runInit creates the real config dir
			// 0700, so normalize to the steady state the counts assume.
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"settings.json": tt.settingsJSON(dir),
				// One valid conversation and a people.json pin the baseline
				// at 4 passes (config dir, conversations, people,
				// collector-state first run) with no warnings.
				"conversations.json": `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`,
				"people.json":        `{"people":[]}`,
			}
			for name, content := range tt.extraFiles {
				files[name] = content
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			withConfigDir(t, dir)

			// Chrome reachability: an httptest server answers the debug
			// port when the case wants Chrome up; closed port 1 gives the
			// deterministic refusal when down.
			if tt.chromeUp {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				defer srv.Close()
				withChromePort(t, srv.Listener.Addr().(*net.TCPAddr).Port)
			} else {
				withChromePort(t, 1)
			}

			origStore, origBackend := secretStore, secretBackend
			secretStore = newFakeSecretStore()
			secretBackend = secrets.BackendFile
			t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

			// Every collector seam faked: no live Chrome, Slack, Ollama,
			// SSH host, or ingest receiver.
			withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
				targets:   []chrome.TargetInfo{slackTabTarget()},
				transport: chrome.NewTabTransport(nil),
				workspace: &chrome.WorkspaceInfo{TeamID: "T000", TeamDomain: "get-out"},
			}})
			withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
				return &slackapi.AuthTestResponse{OK: true, Team: "get-out", User: "op"}, nil
			})
			fakeOllama := &fakeOllamaClient{modelOK: true}
			withNewOllamaClient(t, func(endpoint, model string, opts ...ollama.Option) ollamaClient {
				return fakeOllama
			})
			var dialed []string
			withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
				dialed = append(dialed, addr)
				// net.Pipe's error is documented as always nil; the peer
				// end is dropped because checkSSHReach only Close()s.
				conn, _ := net.Pipe()
				return conn, nil
			})
			fakeIngest := &fakeHTTPGetter{status: http.StatusOK}
			withHTTPClient(t, fakeIngest)

			var buf bytes.Buffer
			home := t.TempDir()
			d := runDoctorChecks(&buf, home, "linux")

			if d.passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", d.passCount, tt.wantPass, buf.String())
			}
			if d.warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarn, buf.String())
			}
			if d.failCount != tt.wantFail {
				t.Errorf("failCount = %d, want %d\noutput: %s", d.failCount, tt.wantFail, buf.String())
			}
			// The exit contract rides the decision variable: runDoctor
			// exits 1 exactly when failCount > 0 (asserted on the one
			// failing case; the passing cases assert failCount == 0 above).
			if tt.wantFail > 0 && d.failCount <= 0 {
				t.Errorf("failCount = %d; runDoctor would not exit 1 on a failing battery", d.failCount)
			}

			out := buf.String()
			for _, sub := range tt.wantOutput {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			for _, sub := range tt.notOutput {
				if strings.Contains(out, sub) {
					t.Errorf("output must not contain %q\noutput: %s", sub, out)
				}
			}

			if got := strings.Join(dialed, " -> "); got != strings.Join(tt.wantDialed, " -> ") {
				t.Errorf("dialed %q; want %q", got, strings.Join(tt.wantDialed, " -> "))
			}
			if fakeOllama.pings != tt.wantOllamaPing {
				t.Errorf("Ollama seam reached %d time(s), want %d (FR-010 gating)", fakeOllama.pings, tt.wantOllamaPing)
			}
			if fakeIngest.calls != tt.wantIngestGet {
				t.Errorf("ingest seam reached %d time(s), want %d", fakeIngest.calls, tt.wantIngestGet)
			}

			// FR-011: the token and cookie values never print.
			for _, secret := range []string{tokenValue, cookieValue} {
				if strings.Contains(out, secret) {
					t.Errorf("output leaked %q\noutput: %s", secret, out)
				}
			}

			// The summary line reflects the counted results.
			wantSummary := fmt.Sprintf("  %d passed · %d warnings · %d failures", d.passCount, d.warnCount, d.failCount)
			if !strings.Contains(out, wantSummary) {
				t.Errorf("output missing summary %q\noutput: %s", wantSummary, out)
			}
		})
	}
}

// TestRunDoctorEmbeddingsCheck covers 009 FR-015's doctor wiring: the
// embeddings check runs whenever the embeddings section is present and
// enabled — its own gate, never a role gate, because its consumers (get-out
// build's embedding pass, serve's semantic_search) are not role-gated
// commands — probing the same newOllamaClient seam the sensitivity filter
// uses, with the model remediation and the rebuild-backfill hint the
// unreachable and missing-model rows carry. When the section is absent or
// disabled, no embeddings row is counted and the seam is never reached.
// The baseline is pinned like the collector matrix's: 4 passes (config
// dir, conversations, people, collector-state first run) and no warnings,
// so every case's counts are exact. The enabled fixtures carry an
// explicit build.lockTimeout of 90s because the loader's cross-field
// floor (spec-review iteration-3 finding 3) rejects enabled embeddings
// without one — the doctor test inherits the same rule a real
// settings.json must satisfy. Subtests run serially like the matrix's —
// the seams they swap are package globals.
func TestRunDoctorEmbeddingsCheck(t *testing.T) {
	tests := []struct {
		name       string
		settings   string
		fake       *fakeOllamaClient
		wantPass   int
		wantWarn   int
		wantFail   int
		wantPings  int
		wantOutput []string
		notOutput  []string
	}{
		{
			// Enabled and healthy: the check emits its reachability and
			// model rows on the section defaults the loader applied.
			name:       "enabled and healthy emits ollama and model rows",
			settings:   `{"embeddings": {"enabled": true}, "build": {"lockTimeout": "90s"}}`,
			fake:       &fakeOllamaClient{modelOK: true},
			wantPass:   6, // 4 baseline + Embeddings Ollama + model
			wantPings:  1,
			wantOutput: []string{"Embeddings: Ollama OK (http://localhost:11434)", "Embeddings model: OK (granite-embedding:30m)"},
		},
		{
			// Ollama down: one fail naming the endpoint, with the
			// start-Ollama and rebuild-backfill remediations.
			name:      "enabled with ollama down fails with remediation hints",
			settings:  `{"embeddings": {"enabled": true}, "build": {"lockTimeout": "90s"}}`,
			fake:      &fakeOllamaClient{pingErr: errors.New("connection refused")},
			wantPass:  4,
			wantFail:  1,
			wantPings: 1,
			wantOutput: []string{
				"Embeddings: Ollama not reachable at http://localhost:11434",
				"Start Ollama: ollama serve",
				"Then rebuild to backfill incomplete embeddings: get-out build",
			},
		},
		{
			// Reachable but the embedding model is not installed: the
			// reachability row passes, the model row fails with the pull
			// and rebuild remediations.
			name:      "enabled with model missing fails with pull hint",
			settings:  `{"embeddings": {"enabled": true}, "build": {"lockTimeout": "90s"}}`,
			fake:      &fakeOllamaClient{modelOK: false},
			wantPass:  5, // 4 baseline + Embeddings Ollama
			wantFail:  1,
			wantPings: 1,
			wantOutput: []string{
				`Embeddings model: "granite-embedding:30m" not found`,
				"Pull the model: ollama pull granite-embedding:30m",
			},
		},
		{
			// FR-015's no-check rule: a present-but-disabled section runs
			// nothing — no row, no seam call.
			name:      "disabled section emits no embeddings rows",
			settings:  `{"embeddings": {"enabled": false}}`,
			fake:      &fakeOllamaClient{modelOK: true},
			wantPass:  4,
			wantPings: 0,
			notOutput: []string{"Embeddings:"},
		},
		{
			// The absent section is equally silent.
			name:      "absent section emits no embeddings rows",
			settings:  `{}`,
			fake:      &fakeOllamaClient{modelOK: true},
			wantPass:  4,
			wantPings: 0,
			notOutput: []string{"Embeddings:"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			// t.TempDir() is 0755 here; runInit creates the real config
			// dir 0700, so normalize to the steady state the counts
			// assume — the same note the collector matrix carries.
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"settings.json": tt.settings,
				// One valid conversation and an empty people.json pin the
				// baseline at 4 passes with no warnings.
				"conversations.json": `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`,
				"people.json":        `{"people":[]}`,
			}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			withConfigDir(t, dir)

			origStore, origBackend := secretStore, secretBackend
			secretStore = newFakeSecretStore()
			secretBackend = secrets.BackendFile
			t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

			fake := tt.fake
			withNewOllamaClient(t, func(endpoint, model string, opts ...ollama.Option) ollamaClient {
				return fake
			})

			var buf bytes.Buffer
			d := runDoctorChecks(&buf, t.TempDir(), "linux")

			if d.passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", d.passCount, tt.wantPass, buf.String())
			}
			if d.warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarn, buf.String())
			}
			if d.failCount != tt.wantFail {
				t.Errorf("failCount = %d, want %d\noutput: %s", d.failCount, tt.wantFail, buf.String())
			}
			if fake.pings != tt.wantPings {
				t.Errorf("Ollama seam reached %d time(s), want %d (FR-015 gating)", fake.pings, tt.wantPings)
			}

			out := buf.String()
			for _, sub := range tt.wantOutput {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			for _, sub := range tt.notOutput {
				if strings.Contains(out, sub) {
					t.Errorf("output must not contain %q\noutput: %s", sub, out)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T031/T039: doctor harness — server-only matrix, direct suite guards,
// dual-role exit independence, and the no-role baseline
// ---------------------------------------------------------------------------
//
// The server matrix drives the full doctor battery on server-role configs.
// S2 (ingest listening) rides real loopback listeners the test owns — a
// live 127.0.0.1:0 listener for the listening cases, a bound-then-released
// port for the deterministic refusal — so the production dialFunc stays in
// place and the check's real dial behavior is what runs. The default-bind
// resolution ("" → 127.0.0.1:8765) is covered by the direct suite test
// below, where the dialFunc seam is faked: dialing the machine's actual
// 8765 from the matrix would not be hermetic. The baseline fixtures pin
// the baseline at exactly 4 passes and 0 warns/fails, so every case's
// counts are exact.
func TestRunDoctorServerMatrix(t *testing.T) {
	tests := []struct {
		name       string
		settingsFn func(dataDir, mcpPath, bind string) string
		prep       func(t *testing.T, dataDir, mcpPath string)
		listen     bool // real listener up vs bound-then-released (refused)
		skipIfRoot bool // mode-bit probes are bypassed by a root runner
		wantPass   int
		wantWarn   int
		wantFail   int
		wantOutput []string
		notOutput  []string
	}{
		{
			// All reachable server rows pass: S1 (writable data dir),
			// S2 (listening receiver), S3 (fresh readable slack.db);
			// S4 emits no row — MCP access is unconfigured.
			name: "all server checks pass with mcp unconfigured",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			listen:   true,
			wantPass: 7, // 4 baseline + data dir, ingest listening, slack.db
			wantWarn: 0,
			wantFail: 0,
			wantOutput: []string{
				"Data dir:",
				"writable",
				"Ingest receiver: listening on 127.0.0.1:",
				"slack.db: present and fresh",
			},
			notOutput: []string{"── Server ──", "No role configured", "MCP config"},
		},
		{
			// S1 fails on a missing data dir with the mkdir hint; S3's
			// probe root is the same missing dir, so it warns (no database
			// yet) rather than failing twice on the same absence.
			name: "missing data dir fails with mkdir hint",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, filepath.Join(dataDir, "missing"), bind)
			},
			listen:   true,
			wantPass: 5, // 4 baseline + ingest listening
			wantWarn: 1, // slack.db missing under the absent data dir
			wantFail: 1, // data dir missing
			wantOutput: []string{
				"Data dir:",
				"missing",
				"mkdir -p",
				"slack.db: no database yet",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S1's write probe fails on a read-only data dir (chmod 0500:
			// stat and open still work, create does not), so S3 still
			// passes on the present, fresh, readable database — each check
			// states its own outcome.
			name: "read-only data dir fails the write probe only",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dataDir, 0500); err != nil {
					t.Fatal(err)
				}
				// Restore writability so t.TempDir's RemoveAll cleanup can
				// unlink the tree (a 0500 dir blocks entry removal).
				t.Cleanup(func() { os.Chmod(dataDir, 0700) })
			},
			listen:     true,
			skipIfRoot: true,
			wantPass:   6, // 4 baseline + ingest listening, slack.db
			wantWarn:   0,
			wantFail:   1, // data dir not writable
			wantOutput: []string{
				"Data dir:",
				"not writable",
				"chmod 700",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S2 fails on a refused bind, naming the bind address and the
			// get-out ingest start hint.
			name: "ingest receiver down fails naming the bind",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			listen:   false,
			wantPass: 6, // 4 baseline + data dir, slack.db
			wantWarn: 0,
			wantFail: 1, // ingest not listening
			wantOutput: []string{
				"Ingest receiver: not listening on 127.0.0.1:",
				"Start the receiver: get-out ingest",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S3 warns when the database has not been built yet.
			name: "missing slack db warns",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			listen:   true,
			wantPass: 6, // 4 baseline + data dir, ingest listening
			wantWarn: 1, // no database yet
			wantFail: 0,
			wantOutput: []string{
				"slack.db: no database yet",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S3 warns on a stale database (mtime -30h against the 24h
			// cadence window), naming the age and the window.
			name: "stale slack db warns naming the 24h window",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				db := filepath.Join(dataDir, "slack.db")
				if err := os.WriteFile(db, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				stale := time.Now().Add(-30 * time.Hour)
				if err := os.Chtimes(db, stale, stale); err != nil {
					t.Fatal(err)
				}
			},
			listen:   true,
			wantPass: 6, // 4 baseline + data dir, ingest listening
			wantWarn: 1, // stale database
			wantFail: 0,
			wantOutput: []string{
				"slack.db: stale",
				"30.0h",
				"24h",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S3 fails on an unreadable database (chmod 0000 blocks the
			// Open probe) while S1 still passes on the writable dir.
			name: "unreadable slack db fails",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q}}`, dataDir, bind)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0000); err != nil {
					t.Fatal(err)
				}
			},
			listen:     true,
			skipIfRoot: true,
			wantPass:   6, // 4 baseline + data dir, ingest listening
			wantWarn:   0,
			wantFail:   1, // slack.db unreadable
			wantOutput: []string{
				"slack.db: unreadable",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S4 warns on a configured-but-missing MCP config.
			name: "missing mcp config warns",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q, "mcpAccessConfig": %q}}`, dataDir, bind, mcpPath)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			listen:   true,
			wantPass: 7, // 4 baseline + data dir, ingest listening, slack.db
			wantWarn: 1, // MCP config missing
			wantFail: 0,
			wantOutput: []string{
				"MCP config:",
				"missing",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S4 warns on an unparseable MCP config, carrying the parse
			// error.
			name: "invalid mcp config warns with the parse error",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q, "mcpAccessConfig": %q}}`, dataDir, bind, mcpPath)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(mcpPath, []byte("{ not valid json"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			listen:   true,
			wantPass: 7, // 4 baseline + data dir, ingest listening, slack.db
			wantWarn: 1, // MCP config invalid
			wantFail: 0,
			wantOutput: []string{
				"MCP config:",
				"invalid",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// S4 passes on a parseable MCP config object.
			name: "valid mcp config passes",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": %q, "ingestBind": %q, "mcpAccessConfig": %q}}`, dataDir, bind, mcpPath)
			},
			prep: func(t *testing.T, dataDir, mcpPath string) {
				if err := os.WriteFile(filepath.Join(dataDir, "slack.db"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(mcpPath, []byte(`{"allowed": ["C123ABCDEFG"]}`), 0600); err != nil {
					t.Fatal(err)
				}
			},
			listen:   true,
			wantPass: 8, // 4 baseline + data dir, ingest listening, slack.db, mcp config
			wantWarn: 0,
			wantFail: 0,
			wantOutput: []string{
				"MCP config:",
				"valid",
			},
			notOutput: []string{"── Server ──"},
		},
		{
			// A traversing server.dataDir never reaches the suite through
			// the settings file: LoadSettings rejects it, doctor degrades
			// to defaults, and the run is baseline-only with the load
			// warning and the no-role hint — no Data dir or Ingest
			// receiver rows, no probe on the traversing path.
			name: "traversing data dir is rejected at load not probed",
			settingsFn: func(dataDir, mcpPath, bind string) string {
				return fmt.Sprintf(`{"server": {"dataDir": "../escape", "ingestBind": %q}}`, bind)
			},
			listen:   true, // listener runs; the suite never dials it
			wantPass: 4,    // baseline only
			wantWarn: 1,    // settings.json failed to load
			wantFail: 0,
			wantOutput: []string{
				"settings.json failed to load",
				"No role configured — run: get-out init --role collector|server",
			},
			notOutput: []string{"── Server ──", "Data dir:", "Ingest receiver:"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skipIfRoot && os.Geteuid() == 0 {
				t.Skip("running as root: mode-bit probes are bypassed")
			}
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{
				"settings.json":      "", // filled below once bind is known
				"conversations.json": `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`,
				"people.json":        `{"people":[]}`,
			}
			for name, content := range files {
				if content == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			withConfigDir(t, dir)

			// S2's bind: a live loopback listener the test owns, or a
			// bound-then-released port for the deterministic refusal —
			// both keep the production dialFunc in place.
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			bind := l.Addr().String()
			if tt.listen {
				t.Cleanup(func() { l.Close() })
			} else {
				l.Close()
			}

			dataDir := t.TempDir()
			mcpPath := filepath.Join(dataDir, "mcp.json")
			if tt.prep != nil {
				tt.prep(t, dataDir, mcpPath)
			}
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(tt.settingsFn(dataDir, mcpPath, bind)), 0600); err != nil {
				t.Fatal(err)
			}

			origStore, origBackend := secretStore, secretBackend
			secretStore = newFakeSecretStore()
			secretBackend = secrets.BackendFile
			t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

			var buf bytes.Buffer
			home := t.TempDir()
			d := runDoctorChecks(&buf, home, "linux")

			if d.passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", d.passCount, tt.wantPass, buf.String())
			}
			if d.warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarn, buf.String())
			}
			if d.failCount != tt.wantFail {
				t.Errorf("failCount = %d, want %d\noutput: %s", d.failCount, tt.wantFail, buf.String())
			}
			if tt.wantFail > 0 && d.failCount <= 0 {
				t.Errorf("failCount = %d; runDoctor would not exit 1 on a failing battery", d.failCount)
			}

			out := buf.String()
			for _, sub := range tt.wantOutput {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			for _, sub := range tt.notOutput {
				if strings.Contains(out, sub) {
					t.Errorf("output must not contain %q\noutput: %s", sub, out)
				}
			}
		})
	}
}

// TestRunServerSuite_DataDirTraversalGuard exercises the S1/S3 point-of-use
// traversal guards directly: a traversing server.dataDir is a validation
// error in pkg/config's own words for both checks, and no probe runs. The
// guard is unreachable through LoadSettings (the load itself rejects the
// value and degrades doctor to defaults — the matrix covers that path), so
// it is exercised by calling the suite directly, the same reason the
// collector suite's stateDir guard test does.
func TestRunServerSuite_DataDirTraversalGuard(t *testing.T) {
	var dialed []string
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dialed = append(dialed, addr)
		conn, _ := net.Pipe()
		return conn, nil
	})

	settings := &config.Settings{
		Server: &config.ServerConfig{DataDir: "../escape", IngestBind: "127.0.0.1:18080"},
	}

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.runServerSuite(settings)

	// Both state-derived checks (S1, S3) fail on the guard; S2 passes
	// through the fake dial; S4 is unconfigured and emits nothing.
	if d.failCount != 2 || d.passCount != 1 || d.warnCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 1/0/2\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), `server.dataDir "../escape" contains a ".." path segment`) {
		t.Errorf("output missing the pkg/config validation-error text\noutput: %s", buf.String())
	}
	if got := strings.Join(dialed, ","); got != "127.0.0.1:18080" {
		t.Errorf("dialed %q; want only the ingest bind (no probe of the traversing path)", got)
	}
}

// TestRunServerSuite_MCPTraversalGuardAndDefaultBind covers the S4
// point-of-use traversal guard plus the S2 default-bind resolution: an
// empty ingestBind dials DefaultServerIngestBind (127.0.0.1:8765), never
// skips, and a traversing mcpAccessConfig fails without a ReadFile probe.
func TestRunServerSuite_MCPTraversalGuardAndDefaultBind(t *testing.T) {
	dataDir := t.TempDir()
	var dialed []string
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		dialed = append(dialed, addr)
		conn, _ := net.Pipe()
		return conn, nil
	})

	settings := &config.Settings{
		Server: &config.ServerConfig{DataDir: dataDir, MCPAccessConfig: "../escape.json"},
	}

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.runServerSuite(settings)

	// S1 passes on the temp dir; S2 passes on the default bind through
	// the fake dial; S3 warns (no database yet); S4 fails on the guard.
	if d.passCount != 2 || d.warnCount != 1 || d.failCount != 1 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 2/1/1\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if !strings.Contains(buf.String(), `server.mcpAccessConfig "../escape.json" contains a ".." path segment`) {
		t.Errorf("output missing the pkg/config validation-error text\noutput: %s", buf.String())
	}
	if got := strings.Join(dialed, ","); got != config.DefaultServerIngestBind {
		t.Errorf("dialed %q; want the default bind %q", got, config.DefaultServerIngestBind)
	}
}

// TestRunDoctorDualRoleExitIndependence covers T039's combined battery:
// a dual-role host whose collector suite fails (ingest health HTTP 500)
// and whose server suite passes. Both section labels print, the failure
// counts toward failCount (runDoctor's exit-1 decision variable), and the
// server rows still print after the collector failure — one suite's
// failure never hides the other's results (FR-007).
func TestRunDoctorDualRoleExitIndependence(t *testing.T) {
	const (
		tokenValue  = "xoxc-dual-secret"
		cookieValue = "d-dual-secret"
	)

	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"collector": {"ingestEndpoint": "https://lap1.example:8765"}, "ollama": {"enabled": true}, "server": {"dataDir": %q}}`, dir)
	files := map[string]string{
		"settings.json":      settings,
		"conversations.json": `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`,
		"people.json":        `{"people":[]}`,
		"slack.db":           "{}",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	withConfigDir(t, dir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	withChromePort(t, srv.Listener.Addr().(*net.TCPAddr).Port)

	origStore, origBackend := secretStore, secretBackend
	secretStore = newFakeSecretStore()
	secretBackend = secrets.BackendFile
	t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

	withChromeConnect(t, fakeChromeConnector{session: &fakeChromeSession{
		targets:   []chrome.TargetInfo{slackTabTarget()},
		transport: chrome.NewTabTransport(nil),
		workspace: &chrome.WorkspaceInfo{TeamID: "T000", TeamDomain: "get-out"},
	}})
	withSlackValidateAuth(t, func(ctx context.Context, transport http.RoundTripper, ws *chrome.WorkspaceInfo) (*slackapi.AuthTestResponse, error) {
		return &slackapi.AuthTestResponse{OK: true, Team: "get-out", User: "op"}, nil
	})
	withDialFunc(t, func(network, addr string, timeout time.Duration) (net.Conn, error) {
		conn, _ := net.Pipe()
		return conn, nil
	})
	withHTTPClient(t, &fakeHTTPGetter{status: http.StatusInternalServerError})
	withNewOllamaClient(t, func(endpoint, model string, opts ...ollama.Option) ollamaClient {
		return &fakeOllamaClient{modelOK: true}
	})

	var buf bytes.Buffer
	home := t.TempDir()
	d := runDoctorChecks(&buf, home, "linux")

	// 4 baseline + collector (Chrome, Slack tab, token, Ollama, model,
	// SSH) + server (data dir, ingest listening, slack.db); the
	// collector's ingest health check fails on the HTTP 500.
	if d.passCount != 13 || d.warnCount != 0 || d.failCount != 1 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 13/0/1\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	if d.failCount <= 0 {
		t.Fatalf("failCount = %d; runDoctor would not exit 1 with a failing collector suite", d.failCount)
	}

	out := buf.String()
	collectorIdx := strings.Index(out, "── Collector ──")
	serverIdx := strings.Index(out, "── Server ──")
	failIdx := strings.Index(out, "(HTTP 500)")
	if collectorIdx < 0 || serverIdx < 0 || failIdx < 0 {
		t.Fatalf("output missing a section label or the failure row\noutput: %s", out)
	}
	if !(collectorIdx < failIdx && failIdx < serverIdx) {
		t.Errorf("collector failure must print before the server rows (collector %d, fail %d, server %d)\noutput: %s", collectorIdx, failIdx, serverIdx, out)
	}
	for _, sub := range []string{
		"Ingest: health check failed",
		"Data dir:",
		"Ingest receiver: listening on 127.0.0.1:8765",
		"slack.db: present and fresh",
	} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
	// FR-011: no secret values from the browser credential path.
	for _, secret := range []string{tokenValue, cookieValue} {
		if strings.Contains(out, secret) {
			t.Errorf("output leaked %q\noutput: %s", secret, out)
		}
	}
}

// TestRunDoctorNoRoleBaselineOnly covers T039's baseline-only case: a
// settings.json with no role sections runs exactly the baseline checks,
// hints at init, and emits no suite rows or labels.
func TestRunDoctorNoRoleBaselineOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"settings.json":      `{}`,
		"conversations.json": `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`,
		"people.json":        `{"people":[]}`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	withConfigDir(t, dir)

	origStore, origBackend := secretStore, secretBackend
	secretStore = newFakeSecretStore()
	secretBackend = secrets.BackendFile
	t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

	var buf bytes.Buffer
	home := t.TempDir()
	d := runDoctorChecks(&buf, home, "linux")

	if d.passCount != 4 || d.warnCount != 0 || d.failCount != 0 {
		t.Errorf("counts = pass %d, warn %d, fail %d; want 4/0/0\noutput: %s", d.passCount, d.warnCount, d.failCount, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "No role configured — run: get-out init --role collector|server") {
		t.Errorf("output missing the no-role hint\noutput: %s", out)
	}
	for _, sub := range []string{"── Collector ──", "── Server ──", "Chrome", "SSH:", "Data dir:", "Ingest receiver:", "slack.db:", "MCP config"} {
		if strings.Contains(out, sub) {
			t.Errorf("baseline-only output must not contain %q\noutput: %s", sub, out)
		}
	}
}

// TestRunInit_Phase0ScaffoldsConfigDir covers runInit end-to-end in a
// hermetic environment: temp HOME (so the ~/.config/get-out migration path is
// skipped), temp config dir, non-TTY stdin (go test runs without a terminal,
// so isTerminal() reports false and init's secret migration runs
// non-interactively), a file-backed secret store, and --role collector (the
// T014 guard rejects a role-less non-TTY run per spec Edge Case 1, so the
// scaffolding contract rides a valid invocation). Verifies the Phase 0
// contract: starter files scaffolded, no orphaned Drive credentials created
// or auto-deleted.
func TestRunInit_Phase0ScaffoldsConfigDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	dir := filepath.Join(t.TempDir(), "get-out")
	withConfigDir(t, dir)

	origStore, origBackend := secretStore, secretBackend
	secretStore = &secrets.FileStore{ConfigDir: dir}
	secretBackend = secrets.BackendFile
	t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

	// T014: a role-less init on non-interactive stdin is now a guard error
	// (spec Edge Case 1), so the Phase 0 scaffolding contract rides a valid
	// invocation — --role collector, assigned exactly as cobra's StringVar
	// parsing would assign it. The cleanup restore keeps the case
	// order-independent (Go pack TC-010).
	initFlagValues.Role = initRoleCollector
	t.Cleanup(func() { initFlagValues.Role = "" })

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit() error = %v, want nil", err)
	}

	// Contract: starter files are scaffolded.
	for _, name := range []string{"conversations.json", "settings.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("expected %s to be created: %v", name, err)
		}
	}

	// Contract: starter conversations template content.
	got, err := os.ReadFile(filepath.Join(dir, "conversations.json"))
	if err != nil {
		t.Fatalf("os.ReadFile(conversations.json) error: %v", err)
	}
	if strings.TrimSpace(string(got)) != `{"conversations":[]}` {
		t.Errorf("conversations.json = %q, want starter template %q", got, `{"conversations":[]}`)
	}

	// Contract (DR-FR-004): init never creates or auto-deletes orphaned Drive
	// credential files — they are user-managed.
	for _, orphan := range []string{"credentials.json", "token.json"} {
		if _, err := os.Stat(filepath.Join(dir, orphan)); err == nil {
			t.Errorf("init created orphaned Drive file %s; user files MUST not be touched", orphan)
		}
	}
}

// ---------------------------------------------------------------------------
// T009 (specs/007-v2-cli-roles): US1 new-collector init — non-interactive
// flag path through the real cobra command path
// ---------------------------------------------------------------------------

// resetCommandFlags restores every flag registered on cmd — local flags,
// persistent flags, and anything a previous Execute merged into the full
// set — to its declared default value. pflag's Parse applies only the flags
// present in one invocation and never resets the ones a run omits, so a flag
// bound to a package-level var would otherwise keep whatever value an
// earlier command-path case set; resetting first hands every case the same
// slate a fresh `get-out` process starts with (Go pack TC-010: cases are
// independently runnable, no order dependence).
func resetCommandFlags(t *testing.T, cmd *cobra.Command) {
	t.Helper()
	setDefault := func(f *pflag.Flag) {
		if err := f.Value.Set(f.DefValue); err != nil {
			t.Fatalf("reset --%s to declared default %q: %v", f.Name, f.DefValue, err)
		}
	}
	cmd.Flags().VisitAll(setDefault)
	cmd.PersistentFlags().VisitAll(setDefault)
}

// executeInitCommand runs `get-out init --config <dir> <args...>` through
// the real command path — rootCmd's flag parsing and PersistentPreRunE, then
// initCmd's RunE — the way the binary would, so the tests exercise the
// contracted non-interactive flag-driven flow (contracts/cli.md §1.2/§1.4:
// stdin is not a TTY under go test, and --role drives the role selection)
// rather than calling runInit with hand-set package vars. The environment is
// hermetic: flags start from their defaults, the secret store is
// file-backed, HOME points at a temp dir, and every piece of package state
// the command path touches is restored via t.Cleanup. Tests using it MUST
// NOT call t.Parallel (the withConfigDir sequential discipline).
func executeInitCommand(t *testing.T, dir string, args ...string) error {
	t.Helper()

	// Fresh flag slate before anything else (see resetCommandFlags).
	resetCommandFlags(t, rootCmd)
	resetCommandFlags(t, initCmd)

	// Keep the run off the OS keychain: root's PersistentPreRunE builds the
	// active store via secrets.NewStore(noKeyring, configDir), and a
	// noKeyring of false probes the real keychain. --no-keyring stays out of
	// the invocation so the tested command line remains exactly the
	// contracted one; the var is set (and restored) instead.
	origNoKeyring := noKeyring
	noKeyring = true
	t.Cleanup(func() { noKeyring = origNoKeyring })

	// Hermetic HOME: runInit probes ~/.config/get-out for the legacy v1
	// migration and resolves user paths from the home dir — neither may see
	// the real one.
	t.Setenv("HOME", t.TempDir())

	// PersistentPreRunE (green phase) reassigns the active store; restore
	// whatever was active so later tests observe their own baseline.
	origStore, origBackend := secretStore, secretBackend
	t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

	// --config binds into the package-level configDir and SetArgs persists
	// on rootCmd; both are restored after the case.
	withConfigDir(t, dir)
	rootCmd.SetArgs(append([]string{"init", "--config", dir}, args...))
	t.Cleanup(func() { rootCmd.SetArgs(nil) })

	return rootCmd.Execute()
}

// TestRunInit_NewCollectorWritesCollectorSection covers the US1 happy path
// (spec.md US1 scenario 3, FR-001/FR-002, contracts/cli.md §1): a
// non-interactive `get-out init --role collector` against an empty config
// dir writes settings.json with a validated collector section carrying the
// HTTPS ingest endpoint and allow-list SSH target, file mode 0600, no server
// section, and a file that round-trips through LoadSettings with exactly the
// supplied values.
//
// TDD red phase (research.md Decision 8): these cases define the contract
// the T013-T022 implementation must satisfy. They are EXPECTED TO FAIL until
// the init flags and role-aware write path land — the failure is the red
// signal, and the cases must never be weakened, skipped, or deleted to force
// green.
func TestRunInit_NewCollectorWritesCollectorSection(t *testing.T) {
	tests := []struct {
		// name identifies the case in test output.
		name string
		// slackWorkspaceURL is passed via --slack-workspace-url (common
		// field, FR-002).
		slackWorkspaceURL string
		// ingestEndpoint is passed via --ingest-endpoint; every case uses a
		// valid HTTPS URL per the #20 validator (FR-002).
		ingestEndpoint string
		// sshTarget is passed via --ssh-target; empty omits the flag so the
		// contracts/cli.md §1.2 default (lap1) applies.
		sshTarget string
		// stateDir names a directory under the case's config dir passed via
		// --state-dir; empty omits the flag so the §1.2 default
		// (~/.get-out/collector-state, stored unexpanded) applies.
		stateDir string
	}{
		{
			name:              "explicit https endpoint and allow-list ssh target",
			slackWorkspaceURL: "https://app.slack.com",
			ingestEndpoint:    "https://ingest.example.invalid",
			sshTarget:         "lap1",
			stateDir:          "state",
		},
		{
			name:              "ssh target with user and port persists verbatim",
			slackWorkspaceURL: "https://myteam.slack.com",
			ingestEndpoint:    "https://lap1.example.invalid:8443/ingest",
			sshTarget:         "jay@lap1:2222",
			stateDir:          "collector-state-alt",
		},
		{
			name:              "omitted ssh target and state dir keep contract defaults",
			slackWorkspaceURL: "https://app.slack.com",
			ingestEndpoint:    "https://ingest.example.invalid",
			sshTarget:         "",
			stateDir:          "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No t.Parallel: the case drives package-level cobra/flag state
			// (configDir, noKeyring, rootCmd args) restored via t.Cleanup —
			// the same sequential discipline withConfigDir follows.
			dir := t.TempDir()

			args := []string{
				"--role", "collector",
				"--slack-workspace-url", tt.slackWorkspaceURL,
				"--ingest-endpoint", tt.ingestEndpoint,
			}
			// The expected round-tripped value is the flag value verbatim
			// (FR-002: init persists what it validated); an omitted flag
			// expects the §1.2 contract default.
			wantSSH := config.DefaultCollectorSSHTarget
			if tt.sshTarget != "" {
				args = append(args, "--ssh-target", tt.sshTarget)
				wantSSH = tt.sshTarget
			}
			wantState := config.DefaultCollectorStateDir
			if tt.stateDir != "" {
				wantState = filepath.Join(dir, tt.stateDir)
				args = append(args, "--state-dir", wantState)
			}

			if err := executeInitCommand(t, dir, args...); err != nil {
				t.Fatalf("get-out init --role collector on an empty dir failed: %v", err)
			}

			settingsPath := filepath.Join(dir, "settings.json")

			// Write contract (§1.7): the file exists with mode 0600.
			info, err := os.Stat(settingsPath)
			if err != nil {
				t.Fatalf("settings.json was not created: %v", err)
			}
			if got := info.Mode().Perm(); got != 0600 {
				t.Errorf("settings.json mode = %04o, want 0600 (contracts/cli.md §1.7)", got)
			}

			// Raw-shape contract: a collector key, no server key, and no
			// plaintext secret key (§1.7 — sections appear only when
			// non-nil, and init never writes slackBotToken).
			raw, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("os.ReadFile(settings.json) error: %v", err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatalf("settings.json is not valid JSON: %v\ncontent: %s", err, raw)
			}
			if _, ok := keys["collector"]; !ok {
				t.Errorf("settings.json has no collector section (FR-002):\n%s", raw)
			}
			if _, ok := keys["server"]; ok {
				t.Errorf("settings.json has a server section; a collector-only init must leave the server role absent (spec.md US1 scenario 3):\n%s", raw)
			}
			if _, ok := keys["slackBotToken"]; ok {
				t.Errorf("settings.json contains plaintext slackBotToken; init must never write it (contracts/cli.md §1.7):\n%s", raw)
			}

			// Round-trip contract: the written file reloads through the
			// same loader the rest of the CLI uses, validates, and carries
			// exactly the supplied values.
			result, err := config.LoadSettings(settingsPath)
			if err != nil {
				t.Fatalf("LoadSettings round-trip failed: %v", err)
			}
			// collect-push-required FR-008: a collector init enables the
			// Granite Guardian classifier collect requires.
			if oc := result.Settings.Ollama; oc == nil || !oc.Enabled {
				t.Errorf("ollama = %+v after init --role collector, want enabled (FR-008):\n%s", oc, raw)
			}
			if err := result.Settings.Validate(); err != nil {
				t.Errorf("round-tripped settings failed Settings.Validate: %v", err)
			}
			if result.Collector == nil {
				t.Fatal("round-tripped settings have no collector section")
			}
			if result.Server != nil {
				t.Error("round-tripped settings have a server section; want nil for a collector-only init")
			}
			if got := result.SlackWorkspaceURL; got != tt.slackWorkspaceURL {
				t.Errorf("slackWorkspaceUrl = %q, want %q", got, tt.slackWorkspaceURL)
			}
			if got := result.Collector.IngestEndpoint; got != tt.ingestEndpoint {
				t.Errorf("collector.ingestEndpoint = %q, want %q", got, tt.ingestEndpoint)
			}
			if got := result.Collector.SSHTarget; got != wantSSH {
				t.Errorf("collector.sshTarget = %q, want %q", got, wantSSH)
			}
			if got := result.Collector.StateDir; got != wantState {
				t.Errorf("collector.stateDir = %q, want %q", got, wantState)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T010 (specs/007-v2-cli-roles): US1 add-server-to-existing-collector merge
// through the real cobra command path — two invocations, merged sections
// ---------------------------------------------------------------------------

// sectionRaw extracts the raw JSON bytes of a top-level key from a
// settings.json document, failing the test when the document is not valid
// JSON. It returns nil when the key is absent, so merge tests distinguish a
// dropped section (nil) from a preserved one (non-nil) before comparing
// bytes.
func sectionRaw(t *testing.T, data []byte, key string) json.RawMessage {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v\ncontent: %s", err, data)
	}
	return keys[key]
}

// TestRunInit_AddServerToExistingCollectorMergesSections covers the US1
// merge path (spec.md US1 scenario 4, FR-004, contracts/cli.md §1.5 and
// §5.2): given a settings.json holding a valid collector section written by
// a prior `get-out init --role collector` (the two-invocation dual-role flow
// the spec Clarifications and quickstart §§1-2 prescribe), a non-interactive
// `get-out init --role server` on the same config dir must merge sections,
// not replace the file — the existing collector section preserved
// byte-equal, the new server section carrying exactly the supplied flags
// (contract defaults when omitted), both roles present, and the merged file
// passing Settings.Validate on a LoadSettings round-trip.
//
// TDD red phase (research.md Decision 8): these cases define the contract
// the T013-T022 implementation must satisfy. They are EXPECTED TO FAIL until
// the init flags and role-aware merge path land — the failure is the red
// signal, and the cases must never be weakened, skipped, or deleted to force
// green.
func TestRunInit_AddServerToExistingCollectorMergesSections(t *testing.T) {
	tests := []struct {
		// name identifies the case in test output.
		name string
		// slackWorkspaceURL seeds run 1 via --slack-workspace-url and is the
		// expected merged value: run 2 omits the flag in the preservation
		// cases and re-passes it unchanged in the repass case. Every case
		// uses a non-default workspace URL so a merge that dropped the key
		// cannot hide behind LoadSettings re-defaulting an empty value to
		// https://app.slack.com.
		slackWorkspaceURL string
		// ingestEndpoint seeds run 1's collector section via
		// --ingest-endpoint (FR-002); every case uses a valid HTTPS URL per
		// the #20 validator.
		ingestEndpoint string
		// sshTarget seeds run 1's collector section via --ssh-target. The
		// merge cases always pass it explicitly — mirroring quickstart §1's
		// non-interactive invocation — so byte-equality isolates the merge
		// contract from the omitted-flag default question T009's round-trip
		// cases own.
		sshTarget string
		// dataDir names a directory under the case's config dir passed to
		// run 2 via --data-dir; empty omits the flag so the contracts/cli.md
		// §1.2 default applies.
		dataDir string
		// ingestBind is passed to run 2 via --ingest-bind; empty omits the
		// flag so the §1.2 loopback default applies.
		ingestBind string
		// mcpConfig names a file under the case's config dir passed to run 2
		// via --mcp-config; empty omits the flag (MCP not configured). The
		// file is intentionally not created — init validates traversal only
		// (contracts/cli.md §1.6); existence is doctor's S4 concern.
		mcpConfig string
		// repassWorkspaceURL passes --slack-workspace-url again in run 2 —
		// the common field is accepted for either role (§1.2) without
		// disturbing the inactive collector section.
		repassWorkspaceURL bool
	}{
		{
			name:              "explicit data dir and loopback bind",
			slackWorkspaceURL: "https://myteam.slack.com",
			ingestEndpoint:    "https://ingest.example.invalid",
			sshTarget:         "lap1",
			dataDir:           "data",
			ingestBind:        "127.0.0.1:8080",
		},
		{
			name:              "omitted data dir and bind keep contract defaults",
			slackWorkspaceURL: "https://acme.slack.com",
			ingestEndpoint:    "https://lap1.example.invalid:8443/ingest",
			sshTarget:         "jay@lap1:2222",
		},
		{
			name:               "mcp config path and alternate loopback bind round-trip",
			slackWorkspaceURL:  "https://ops.slack.com",
			ingestEndpoint:     "https://ingest.acme.invalid",
			sshTarget:          "archive-1.example.com",
			dataDir:            "data",
			ingestBind:         "localhost:8765",
			mcpConfig:          "mcp.json",
			repassWorkspaceURL: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No t.Parallel: the case drives package-level cobra/flag state
			// (configDir, noKeyring, rootCmd args) restored via t.Cleanup —
			// the same sequential discipline withConfigDir follows.
			dir := t.TempDir()
			settingsPath := filepath.Join(dir, "settings.json")

			// Run 1 seeds the collector role with every flag explicit, the
			// exact shape of quickstart §1's non-interactive invocation, so
			// the "existing collector" under test is precisely the file init
			// itself writes.
			stateDir := filepath.Join(dir, "state")
			collectorArgs := []string{
				"--role", "collector",
				"--slack-workspace-url", tt.slackWorkspaceURL,
				"--ingest-endpoint", tt.ingestEndpoint,
				"--ssh-target", tt.sshTarget,
				"--state-dir", stateDir,
			}
			if err := executeInitCommand(t, dir, collectorArgs...); err != nil {
				t.Fatalf("run 1 (init --role collector) failed: %v", err)
			}

			// contracts/cli.md §5.2 Given: settings.json with a valid
			// collector section and no server section yet.
			before, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("run 1 did not create settings.json: %v", err)
			}
			if sectionRaw(t, before, "collector") == nil {
				t.Fatalf("run 1 wrote settings.json without a collector section:\n%s", before)
			}
			if sectionRaw(t, before, "server") != nil {
				t.Fatalf("run 1 wrote a server section; a collector-only init must leave the server role absent (spec.md US1 scenario 3):\n%s", before)
			}

			// Run 2 adds the server role to the same config dir — the
			// quickstart §2 dual-role flow (two invocations, merged
			// sections).
			serverArgs := []string{"--role", "server"}
			wantData := config.DefaultServerDataDir
			if tt.dataDir != "" {
				wantData = filepath.Join(dir, tt.dataDir)
				serverArgs = append(serverArgs, "--data-dir", wantData)
			}
			wantBind := config.DefaultServerIngestBind
			if tt.ingestBind != "" {
				wantBind = tt.ingestBind
				serverArgs = append(serverArgs, "--ingest-bind", tt.ingestBind)
			}
			wantMCP := ""
			if tt.mcpConfig != "" {
				wantMCP = filepath.Join(dir, tt.mcpConfig)
				serverArgs = append(serverArgs, "--mcp-config", wantMCP)
			}
			if tt.repassWorkspaceURL {
				serverArgs = append(serverArgs, "--slack-workspace-url", tt.slackWorkspaceURL)
			}
			if err := executeInitCommand(t, dir, serverArgs...); err != nil {
				t.Fatalf("run 2 (init --role server) failed to merge into the existing collector config: %v", err)
			}

			// Write contract (§1.7): the merged file exists with mode 0600.
			info, err := os.Stat(settingsPath)
			if err != nil {
				t.Fatalf("settings.json disappeared across the server add: %v", err)
			}
			if got := info.Mode().Perm(); got != 0600 {
				t.Errorf("merged settings.json mode = %04o, want 0600 (contracts/cli.md §1.7)", got)
			}

			// Both roles present (spec.md US1 scenario 4, FR-004): the raw
			// document carries collector and server keys.
			after, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("os.ReadFile(settings.json) error: %v", err)
			}
			collectorBefore := sectionRaw(t, before, "collector")
			collectorAfter := sectionRaw(t, after, "collector")
			if collectorAfter == nil {
				t.Fatalf("merged settings.json dropped the collector section — the server add must merge, not replace (FR-004):\n%s", after)
			}
			if sectionRaw(t, after, "server") == nil {
				t.Fatalf("merged settings.json has no server section (spec.md US1 scenario 4):\n%s", after)
			}

			// FR-004 byte-equal preservation: the collector section is
			// byte-equal to the one run 1 wrote — the contracts/cli.md §1.5
			// "inactive section pointer preserved byte-equal" rule, checked
			// on the raw JSON so any reformat, reorder, or value change in
			// the inactive section fails.
			if string(collectorBefore) != string(collectorAfter) {
				t.Errorf("collector section changed across the server add — the inactive section must be preserved byte-equal (FR-004):\nbefore: %s\nafter:  %s", collectorBefore, collectorAfter)
			}

			// Round-trip contract: the merged file reloads through the same
			// loader the rest of the CLI uses and passes Settings.Validate
			// (FR-004 — init must validate the merged Settings before
			// writing).
			result, err := config.LoadSettings(settingsPath)
			if err != nil {
				t.Fatalf("LoadSettings round-trip on the merged file failed: %v", err)
			}
			if err := result.Settings.Validate(); err != nil {
				t.Errorf("merged settings failed Settings.Validate: %v", err)
			}
			if result.Collector == nil {
				t.Fatal("round-tripped merged settings have no collector section")
			}
			if result.Server == nil {
				t.Fatal("round-tripped merged settings have no server section")
			}

			// Collector values unchanged — the value-level view of the
			// byte-equal check, with per-field diagnostics.
			if got := result.Collector.IngestEndpoint; got != tt.ingestEndpoint {
				t.Errorf("collector.ingestEndpoint = %q after the merge, want %q", got, tt.ingestEndpoint)
			}
			if got := result.Collector.SSHTarget; got != tt.sshTarget {
				t.Errorf("collector.sshTarget = %q after the merge, want %q", got, tt.sshTarget)
			}
			if got := result.Collector.StateDir; got != stateDir {
				t.Errorf("collector.stateDir = %q after the merge, want %q", got, stateDir)
			}

			// Server values carry exactly the supplied flags, with the
			// contracts/cli.md §1.2 defaults when omitted.
			if got := result.Server.DataDir; got != wantData {
				t.Errorf("server.dataDir = %q, want %q", got, wantData)
			}
			if got := result.Server.IngestBind; got != wantBind {
				t.Errorf("server.ingestBind = %q, want %q", got, wantBind)
			}
			if got := result.Server.MCPAccessConfig; got != wantMCP {
				t.Errorf("server.mcpAccessConfig = %q, want %q", got, wantMCP)
			}

			// The common field survives the merge: preserved from run 1 when
			// the flag is omitted, honored unchanged when re-passed.
			if got := result.SlackWorkspaceURL; got != tt.slackWorkspaceURL {
				t.Errorf("slackWorkspaceUrl = %q after the merge, want %q", got, tt.slackWorkspaceURL)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T011 (specs/007-v2-cli-roles): US1 idempotent re-run — keep-or-change via
// flags, inactive section preserved, invalid merge blocked
// ---------------------------------------------------------------------------

// TestRunInit_IdempotentReRunKeepsOrChangesAndBlocksInvalidMerge covers the
// US1 idempotent re-run contract (spec.md US1 scenario 5, FR-005,
// contracts/cli.md §1.4/§1.5 and §5.3): given a dual-role settings.json
// produced by the two-invocation flow (a collector run, then the server add),
// a non-interactive `get-out init --role collector` re-run MUST keep the
// existing collector values when the role's flags are omitted — or passed
// explicitly empty, which §1.4 defines as the same keep semantics — change
// only the fields whose flags carry a new value (endpoint B replacing
// endpoint A), preserve the inactive server section byte-equal in every
// case, and, when the re-run's new value would make the merged settings
// invalid, fail with the §1.6 field-prefixed validation error leaving the
// existing file byte-identical (FR-004/FR-006: the merged Settings is
// validated before any write, so a blocked re-run never damages the config
// it was merging into).
//
// TDD red phase (research.md Decision 8): these cases define the contract
// the T013-T022 implementation must satisfy. They are EXPECTED TO FAIL until
// the init flags and role-aware merge path land — the failure is the red
// signal, and the cases must never be weakened, skipped, or deleted to force
// green.
func TestRunInit_IdempotentReRunKeepsOrChangesAndBlocksInvalidMerge(t *testing.T) {
	// Seed values shared by every case. Each collector value is non-default
	// so a keep that silently fell back to the contracts/cli.md §1.2
	// fresh-run defaults (or clobbered the field to empty) fails the value
	// assertion instead of passing by coincidence.
	const (
		workspaceURL = "https://myteam.slack.com"
		endpointA    = "https://ingest.example.invalid"
		endpointB    = "https://ingest-b.example.invalid/push"
		sshTarget    = "jay@lap1:2222"
		serverBind   = "127.0.0.1:8080"
	)

	tests := []struct {
		// name identifies the case in test output.
		name string
		// rerunArgs is run 3's argv beyond `--role collector`, exactly as
		// the re-run is invoked: the keep cases carry no endpoint flag (or
		// an explicit empty one — §1.4 treats both as keep), the change
		// case carries endpoint B, and the blocked case carries the
		// invalid candidate.
		rerunArgs []string
		// wantEndpoint is the expected collector.ingestEndpoint after the
		// re-run (success cases only).
		wantEndpoint string
		// wantErrPart is the substring the re-run error must carry — the
		// contracts/cli.md §1.6 field prefix; empty expects success.
		wantErrPart string
	}{
		{
			name:         "omitted endpoint flag keeps endpoint A",
			wantEndpoint: endpointA,
		},
		{
			name:         "explicit empty endpoint flag keeps endpoint A",
			rerunArgs:    []string{"--ingest-endpoint", ""},
			wantEndpoint: endpointA,
		},
		{
			name:         "endpoint B change overwrites only the collector section",
			rerunArgs:    []string{"--ingest-endpoint", endpointB},
			wantEndpoint: endpointB,
		},
		{
			name:        "non-https endpoint blocks the merge and leaves the file untouched",
			rerunArgs:   []string{"--ingest-endpoint", "http://ingest.example.invalid"},
			wantErrPart: "collector.ingestEndpoint",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No t.Parallel: the case drives package-level cobra/flag state
			// (configDir, noKeyring, rootCmd args) restored via t.Cleanup —
			// the same sequential discipline withConfigDir follows.
			dir := t.TempDir()
			settingsPath := filepath.Join(dir, "settings.json")
			stateDir := filepath.Join(dir, "state")
			dataDir := filepath.Join(dir, "data")

			// Run 1 seeds the collector role — quickstart §1's
			// non-interactive invocation — so the collector section under
			// re-run is precisely the file init itself writes.
			collectorArgs := []string{
				"--role", "collector",
				"--slack-workspace-url", workspaceURL,
				"--ingest-endpoint", endpointA,
				"--ssh-target", sshTarget,
				"--state-dir", stateDir,
			}
			if err := executeInitCommand(t, dir, collectorArgs...); err != nil {
				t.Fatalf("run 1 (init --role collector) failed: %v", err)
			}

			// Run 2 adds the server role — quickstart §2's dual-role flow —
			// so the collector re-run has an inactive section whose
			// byte-equal preservation FR-004/FR-005 demand.
			serverArgs := []string{
				"--role", "server",
				"--data-dir", dataDir,
				"--ingest-bind", serverBind,
			}
			if err := executeInitCommand(t, dir, serverArgs...); err != nil {
				t.Fatalf("run 2 (init --role server) failed to add the server role: %v", err)
			}

			// The re-run baseline: a dual-role file with both sections.
			before, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("run 2 did not create settings.json: %v", err)
			}
			if sectionRaw(t, before, "collector") == nil {
				t.Fatalf("seeded settings.json has no collector section:\n%s", before)
			}
			serverBefore := sectionRaw(t, before, "server")
			if serverBefore == nil {
				t.Fatalf("seeded settings.json has no server section:\n%s", before)
			}

			// Run 3 — the idempotent re-run under test.
			rerunArgs := append([]string{"--role", "collector"}, tt.rerunArgs...)
			err = executeInitCommand(t, dir, rerunArgs...)
			if tt.wantErrPart != "" {
				// Invalid merge blocked (FR-004/FR-006): the merged
				// Settings fails validation before any write, so the error
				// names the field and the existing dual-role file survives
				// byte-identical.
				if err == nil {
					t.Fatalf("re-run with an invalid endpoint succeeded; the merged settings must fail Settings.Validate before any write (FR-006):\n%s", before)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Errorf("re-run error = %q, want it to name %q (contracts/cli.md §1.6 field prefix)", err.Error(), tt.wantErrPart)
				}
				after, readErr := os.ReadFile(settingsPath)
				if readErr != nil {
					t.Fatalf("os.ReadFile(settings.json) after the blocked re-run: %v", readErr)
				}
				if string(after) != string(before) {
					t.Errorf("settings.json changed across the blocked re-run — a failed merge must leave the existing file untouched (FR-006):\nbefore: %s\nafter:  %s", before, after)
				}
				return
			}
			if err != nil {
				t.Fatalf("idempotent re-run (init --role collector) failed: %v", err)
			}

			// Write contract (§1.7): the re-run file exists with mode 0600.
			info, err := os.Stat(settingsPath)
			if err != nil {
				t.Fatalf("settings.json disappeared across the re-run: %v", err)
			}
			if got := info.Mode().Perm(); got != 0600 {
				t.Errorf("settings.json mode = %04o, want 0600 (contracts/cli.md §1.7)", got)
			}

			after, err := os.ReadFile(settingsPath)
			if err != nil {
				t.Fatalf("os.ReadFile(settings.json) error: %v", err)
			}

			// FR-005 inactive-section preservation: the re-run overwrites
			// only the collector section; the server section stays
			// byte-equal to what run 2 wrote (§1.5).
			if sectionRaw(t, after, "collector") == nil {
				t.Fatalf("re-run dropped the collector section:\n%s", after)
			}
			serverAfter := sectionRaw(t, after, "server")
			if serverAfter == nil {
				t.Fatalf("re-run dropped the server section — an idempotent re-run must overwrite only the chosen role's section (FR-005):\n%s", after)
			}
			if string(serverBefore) != string(serverAfter) {
				t.Errorf("server section changed across the collector re-run — the inactive section must be preserved byte-equal (FR-004/FR-005, contracts/cli.md §1.5):\nbefore: %s\nafter:  %s", serverBefore, serverAfter)
			}

			// Round-trip contract: the re-run file reloads through the same
			// loader the rest of the CLI uses and the merged Settings still
			// validates (FR-004 — init validates the merged Settings before
			// writing).
			result, err := config.LoadSettings(settingsPath)
			if err != nil {
				t.Fatalf("LoadSettings round-trip after the re-run failed: %v", err)
			}
			if err := result.Settings.Validate(); err != nil {
				t.Errorf("re-run settings failed Settings.Validate: %v", err)
			}
			if result.Collector == nil {
				t.Fatal("round-tripped settings have no collector section after the re-run")
			}
			if result.Server == nil {
				t.Fatal("round-tripped settings have no server section after the re-run")
			}

			// Collector values: the endpoint kept or changed per the case;
			// every unflagged field keeps its seeded value — the §1.4 keep
			// semantics fall back to the existing value, never to the §1.2
			// fresh-run defaults.
			if got := result.Collector.IngestEndpoint; got != tt.wantEndpoint {
				t.Errorf("collector.ingestEndpoint = %q after the re-run, want %q", got, tt.wantEndpoint)
			}
			if got := result.Collector.SSHTarget; got != sshTarget {
				t.Errorf("collector.sshTarget = %q after the re-run, want the kept value %q (falling back to the fresh-run default %q would lose the operator's value, not keep it)", got, sshTarget, config.DefaultCollectorSSHTarget)
			}
			if got := result.Collector.StateDir; got != stateDir {
				t.Errorf("collector.stateDir = %q after the re-run, want the kept value %q", got, stateDir)
			}
			if got := result.SlackWorkspaceURL; got != workspaceURL {
				t.Errorf("slackWorkspaceUrl = %q after the re-run, want the kept value %q", got, workspaceURL)
			}

			// Server values intact — the value-level view of the byte-equal
			// check, with per-field diagnostics.
			if got := result.Server.DataDir; got != dataDir {
				t.Errorf("server.dataDir = %q after the collector re-run, want %q", got, dataDir)
			}
			if got := result.Server.IngestBind; got != serverBind {
				t.Errorf("server.ingestBind = %q after the collector re-run, want %q", got, serverBind)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T012 (specs/007-v2-cli-roles): US1 failure paths — non-interactive guard
// and validation gate leave no partial write behind
// ---------------------------------------------------------------------------

// TestRunInit_NonInteractiveGuardFailsWithoutPartialWrite covers the US1
// failure paths (spec.md US1 edge cases + FR-006, contracts/cli.md §1.4/§1.6
// and §5.4): under a non-interactive stdin — go test runs without a TTY, the
// same condition executeInitCommand documents — `get-out init` MUST fail with
// an actionable error when --role is missing or when a supplied field fails
// the #20 validation, and the failure MUST leave the config dir exactly as it
// was: settings.json stays absent on a fresh dir, byte-identical to its prior
// content when one existed, and no temporary or partial artifact (an
// atomicWriteSettings tmp left behind, a truncated target, a scaffolded
// starter) lingers. The error assertions pin the §1.4 required-flag wording
// and the §1.6 field prefixes; the reason keywords (https, allow-list, the
// ".." path segment, loopback) come from the pkg/config validators the gate
// MUST reuse rather than re-implement (research.md Decision 2), so a
// duplicated or drift-prone re-validation fails these cases too.
//
// TDD red phase (research.md Decision 8): these cases define the contract the
// T013-T022 implementation must satisfy. They are EXPECTED TO FAIL until the
// init flags and the role-aware guard/validation path land — the failure is
// the red signal, and the cases must never be weakened, skipped, or deleted
// to force green.
func TestRunInit_NonInteractiveGuardFailsWithoutPartialWrite(t *testing.T) {
	// Seed fixtures: valid single-role settings.json documents the test
	// writes directly (not via a prior init run), so the failure-path
	// contract stays independent of the happy path T009/T010 own. Each
	// document passes Settings.Validate, so a failed run cannot blame a
	// bad pre-existing file for its rejection.
	const (
		seedCollector = `{"slackWorkspaceUrl":"https://myteam.slack.com","collector":{"ingestEndpoint":"https://ingest.example.invalid","sshTarget":"lap1","stateDir":"~/.get-out/collector-state"}}`
		seedServer    = `{"slackWorkspaceUrl":"https://myteam.slack.com","server":{"dataDir":"~/.get-out/data","ingestBind":"127.0.0.1:8080"}}`
	)

	tests := []struct {
		// name identifies the case in test output.
		name string
		// args is the argv beyond `init --config <dir>`; nil invokes init
		// with no --role at all — the §1.4 missing-flag guard.
		args []string
		// seed, when non-empty, is the settings.json content present
		// before the run — the "original file unchanged" half of the
		// FR-006 atomicity contract. Empty starts from an absent file.
		seed string
		// wantErrParts are the substrings the returned error must carry:
		// the §1.4 required-flag name or the §1.6 field prefix, plus the
		// keyword naming the violated rule.
		wantErrParts []string
	}{
		{
			name:         "missing --role names the required flag",
			args:         nil,
			wantErrParts: []string{"--role collector|server"},
		},
		{
			name:         "http ingest endpoint names collector.ingestEndpoint",
			args:         []string{"--role", "collector", "--ingest-endpoint", "http://ingest.example.invalid"},
			wantErrParts: []string{"collector.ingestEndpoint", "https"},
		},
		{
			name:         "metacharacter ssh target names the allow-list",
			args:         []string{"--role", "collector", "--ssh-target", "lap1; rm -rf"},
			seed:         seedCollector,
			wantErrParts: []string{"collector.sshTarget", "allow-list"},
		},
		{
			name:         "traversing state dir names the .. path segment",
			args:         []string{"--role", "collector", "--state-dir", "../escape"},
			seed:         seedCollector,
			wantErrParts: []string{"collector.stateDir", `contains a ".." path segment`},
		},
		{
			name:         "non-loopback ingest bind names loopback",
			args:         []string{"--role", "server", "--ingest-bind", "0.0.0.0:8080"},
			seed:         seedServer,
			wantErrParts: []string{"server.ingestBind", "loopback"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No t.Parallel: the case drives package-level cobra/flag state
			// (configDir, noKeyring, rootCmd args) restored via t.Cleanup —
			// the same sequential discipline withConfigDir follows.
			dir := t.TempDir()
			settingsPath := filepath.Join(dir, "settings.json")

			if tt.seed != "" {
				if err := os.WriteFile(settingsPath, []byte(tt.seed), 0600); err != nil {
					t.Fatalf("seeding settings.json failed: %v", err)
				}
			}

			// The invocation under test. The literal "../escape" state dir
			// is passed verbatim, never filepath.Join'd: Join would Clean
			// away the ".." segment the traversal guard must see in the raw
			// flag value (contracts/cli.md §1.6).
			err := executeInitCommand(t, dir, tt.args...)
			if err == nil {
				t.Fatalf("init with args %v succeeded; the non-interactive guard must fail this invocation before any write (FR-006, contracts/cli.md §1.4/§1.6)", tt.args)
			}
			for _, part := range tt.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("init error = %q, want it to name %q (contracts/cli.md §1.4/§1.6 error contract)", err.Error(), part)
				}
			}

			// Atomicity, file half (FR-006, contracts/cli.md §1.7): the
			// failed run never creates, truncates, or overwrites
			// settings.json — absent stays absent, present stays
			// byte-identical.
			if tt.seed == "" {
				if _, statErr := os.Stat(settingsPath); statErr == nil {
					got, _ := os.ReadFile(settingsPath)
					t.Errorf("settings.json was created by the failed init; no file must be written (FR-006, contracts/cli.md §1.4):\ncontent: %s", got)
				} else if !os.IsNotExist(statErr) {
					t.Errorf("os.Stat(settings.json) error: %v", statErr)
				}
			} else {
				got, readErr := os.ReadFile(settingsPath)
				if readErr != nil {
					t.Fatalf("os.ReadFile(settings.json) after the failed init: %v", readErr)
				}
				if string(got) != tt.seed {
					t.Errorf("settings.json changed across the failed init — the original file must be untouched (FR-006, contracts/cli.md §1.7 atomicity):\nwant: %s\ngot:  %s", tt.seed, got)
				}
			}

			// Atomicity, directory half (FR-006, contracts/cli.md §1.7
			// tmp+rename contract): no artifact of the aborted write
			// lingers — no *.tmp or partial file, no scaffolded starter;
			// the config dir holds exactly what it held before the failed
			// run (nothing, or settings.json alone).
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("os.ReadDir(config dir) error: %v", err)
			}
			var lingering []string
			for _, e := range entries {
				if tt.seed != "" && e.Name() == "settings.json" {
					continue
				}
				lingering = append(lingering, e.Name())
			}
			if len(lingering) > 0 {
				t.Errorf("failed init left files in the config dir (%v); tmp and partial writes must be cleaned up and no file written (FR-006, contracts/cli.md §1.4/§1.7)", lingering)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T022 (specs/007-v2-cli-roles): US1 --config traversal guard
// ---------------------------------------------------------------------------

// TestRunInit_TraversingConfigDirRejectedBeforeAnyProbe covers T022's command
// path: a --config value containing ".." traversal segments is rejected
// before any probe — the legacy-lookahead Stat, scaffoldConfigDir's
// MkdirAll, migrateFiles, and the atomic write all sit behind the guard —
// with an error naming the raw value and the ".." rule (contracts/cli.md
// §1.8: error naming path, no partial file; SC-003: no Stat on a traversing
// path). The refusal matches the boundary collect and pkg/collector's
// loaders apply to the same flag value.
func TestRunInit_TraversingConfigDirRejectedBeforeAnyProbe(t *testing.T) {
	// No t.Parallel: the case drives package-level cobra/flag state
	// (configDir, rootCmd args) restored via t.Cleanup — the same
	// sequential discipline executeInitCommand documents.
	base := t.TempDir()

	// The raw value is built by concatenation, never filepath.Join: Join
	// would Clean the ".." segment away, and the guard exists to judge the
	// raw --config value (the same discipline the T012 state-dir case
	// follows for its literal "../escape" flag).
	rawConfig := base + "/nested/../escape"

	err := executeInitCommand(t, rawConfig, "--role", "collector")
	if err == nil {
		t.Fatal("init with a traversing --config succeeded; the T022 guard must reject the value before any probe (SC-003)")
	}
	for _, part := range []string{`traversal segments`, rawConfig} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("init error = %q, want it to name %q (T022 error contract: error naming path with \"..\")", err.Error(), part)
		}
	}

	// No probe, no write: neither the literal nested/ component nor the
	// cleaned escape/ target may exist — scaffoldConfigDir's MkdirAll is
	// the first step that would create either, and the guard runs before
	// it, so the run never touched the traversing path (SC-003).
	for _, created := range []string{filepath.Join(base, "nested"), filepath.Join(base, "escape")} {
		if _, statErr := os.Stat(created); statErr == nil {
			t.Errorf("%s exists after the rejected init; nothing may be created through a traversing --config (SC-003/SC-004)", created)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("os.ReadDir(base) error: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("base dir holds %d entries after the rejected init; the failed run must leave it exactly as it was (FR-006, contracts/cli.md §1.8)", len(entries))
	}
}

// TestScaffoldConfigDir_TraversingDirRejected covers T022's propagation to
// scaffoldConfigDir: the scaffold helper guards its own dir argument before
// the os.Stat probe, so a direct caller cannot stat or create through a
// traversing value even when runInit's own guard has not run first
// (SC-003/SC-004). The exact message matches the collector loaders'
// refusal boundary for the same value class.
func TestScaffoldConfigDir_TraversingDirRejected(t *testing.T) {
	t.Parallel()
	base := t.TempDir()

	// Raw concatenation again: Join would Clean the ".." away.
	rawDir := base + "/nested/../escape"

	created, err := scaffoldConfigDir(rawDir)
	if err == nil {
		t.Fatal("scaffoldConfigDir with a traversing dir succeeded; the T022 guard must reject it before the Stat probe (SC-003)")
	}
	if created != nil {
		t.Errorf("created = %v on error, want nil", created)
	}
	wantErr := fmt.Sprintf(`config dir %q contains ".." traversal segments`, rawDir)
	if err.Error() != wantErr {
		t.Errorf("scaffoldConfigDir error = %q, want the collector-boundary refusal %q", err.Error(), wantErr)
	}

	// No directory may be created through the traversal: neither the
	// literal nested/ component nor the cleaned escape/ target.
	for _, dir := range []string{filepath.Join(base, "nested"), filepath.Join(base, "escape")} {
		if _, statErr := os.Stat(dir); statErr == nil {
			t.Errorf("%s exists after the rejected scaffold; nothing may be created through a traversing dir (SC-004)", dir)
		}
	}
}

// TestAtomicWriteSettings_TraversingPathRejected covers T022's propagation
// to atomicWriteSettings: the write guards its own path before the Stat
// pre-check, so a direct caller passing a raw traversing path gets the
// refusal — naming the path — before the writability probe, the temp-file
// write, or the rename (SC-003; contracts/cli.md §1.7's no-partial-file
// contract).
func TestAtomicWriteSettings_TraversingPathRejected(t *testing.T) {
	t.Parallel()
	base := t.TempDir()

	// Raw concatenation: Join would Clean the ".." away, and the guard
	// exists to judge the raw path.
	rawPath := base + "/nested/../escape/settings.json"

	err := atomicWriteSettings(rawPath, dualRoleSettings("/state", "/data"))
	if err == nil {
		t.Fatal("atomicWriteSettings with a traversing path succeeded; the T022 guard must reject it before any probe (SC-003)")
	}
	wantErr := fmt.Sprintf(`cannot write %s: path contains ".." traversal segments`, rawPath)
	if err.Error() != wantErr {
		t.Errorf("atomicWriteSettings error = %q, want %q", err.Error(), wantErr)
	}

	// No partial artifact anywhere through the traversal: no settings.json
	// at the raw or cleaned location, and no lingering tmp file.
	for _, p := range []string{
		rawPath,
		rawPath + ".tmp",
		filepath.Join(base, "escape", "settings.json"),
	} {
		if _, statErr := os.Stat(p); statErr == nil {
			t.Errorf("%s exists after the rejected write; no partial file may appear through a traversing path (contracts/cli.md §1.7)", p)
		}
	}
}

// ---------------------------------------------------------------------------
// T014 (specs/007-v2-cli-roles): US1 role validation — guard decision table
// and command-path atomicity
// ---------------------------------------------------------------------------

// TestValidateInitInvocation covers the T014 guard's decision table in
// isolation (AP-003: TTY detection and flag values are injected, so the
// guard is testable without a terminal or the command path). wantErr pins
// the exact message — contracts/cli.md §1.4 requires exact wording for the
// missing-role error, and the remaining messages are this task's contract
// surface for the §1.2 error-not-ignore choice documented on
// validateInitInvocation.
func TestValidateInitInvocation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		flags       initFlags
		interactive bool
		wantErr     string // exact expected error text; "" expects success
	}{
		{
			name:        "missing role on non-interactive stdin uses the exact required wording",
			interactive: false,
			wantErr:     "--role collector|server is required in non-interactive mode",
		},
		{
			name:        "missing role on a TTY defers selection to the interactive flow",
			interactive: true,
		},
		{
			name: "collector with its own flags and the common flag passes",
			flags: initFlags{
				Role:              initRoleCollector,
				SlackWorkspaceURL: "https://app.slack.com",
				IngestEndpoint:    "https://ingest.example.invalid",
				SSHTarget:         "lap1",
				StateDir:          "/tmp/state",
			},
		},
		{
			name: "server with its own flags and the common flag passes",
			flags: initFlags{
				Role:              initRoleServer,
				SlackWorkspaceURL: "https://app.slack.com",
				DataDir:           "/tmp/data",
				IngestBind:        "127.0.0.1:8080",
				MCPAccessConfig:   "/tmp/mcp.json",
			},
		},
		{
			name:    "invalid role value names the allowed values",
			flags:   initFlags{Role: "workstation"},
			wantErr: `invalid --role value "workstation": must be collector or server`,
		},
		{
			name:    "role value is case-sensitive",
			flags:   initFlags{Role: "Collector"},
			wantErr: `invalid --role value "Collector": must be collector or server`,
		},
		{
			name:        "invalid role value on a TTY still fails",
			flags:       initFlags{Role: "workstation"},
			interactive: true,
			wantErr:     `invalid --role value "workstation": must be collector or server`,
		},
		{
			name:    "server-only --ingest-bind with collector names the mismatch",
			flags:   initFlags{Role: initRoleCollector, IngestBind: "127.0.0.1:8080"},
			wantErr: "--ingest-bind is a server-only flag and cannot be combined with --role collector (remove the flag or re-run with --role server)",
		},
		{
			name:    "server-only --data-dir with collector names the mismatch",
			flags:   initFlags{Role: initRoleCollector, DataDir: "/tmp/data"},
			wantErr: "--data-dir is a server-only flag and cannot be combined with --role collector (remove the flag or re-run with --role server)",
		},
		{
			name:    "server-only --mcp-config with collector names the mismatch",
			flags:   initFlags{Role: initRoleCollector, MCPAccessConfig: "/tmp/mcp.json"},
			wantErr: "--mcp-config is a server-only flag and cannot be combined with --role collector (remove the flag or re-run with --role server)",
		},
		{
			name:    "collector-only --ingest-endpoint with server names the mismatch",
			flags:   initFlags{Role: initRoleServer, IngestEndpoint: "https://ingest.example.invalid"},
			wantErr: "--ingest-endpoint is a collector-only flag and cannot be combined with --role server (remove the flag or re-run with --role collector)",
		},
		{
			name:    "collector-only --ssh-target with server names the mismatch",
			flags:   initFlags{Role: initRoleServer, SSHTarget: "lap1"},
			wantErr: "--ssh-target is a collector-only flag and cannot be combined with --role server (remove the flag or re-run with --role collector)",
		},
		{
			name:    "collector-only --state-dir with server names the mismatch",
			flags:   initFlags{Role: initRoleServer, StateDir: "/tmp/state"},
			wantErr: "--state-dir is a collector-only flag and cannot be combined with --role server (remove the flag or re-run with --role collector)",
		},
		{
			name: "explicitly empty role-inactive flag behaves like an omitted one",
			flags: initFlags{
				Role:       initRoleCollector,
				IngestBind: "", // §1.4: --ingest-bind "" with collector is not a mismatch
				SSHTarget:  "lap1",
			},
		},
		{
			name:        "role-flag mismatch on a TTY still fails",
			flags:       initFlags{Role: initRoleServer, IngestEndpoint: "https://ingest.example.invalid"},
			interactive: true,
			wantErr:     "--ingest-endpoint is a collector-only flag and cannot be combined with --role server (remove the flag or re-run with --role collector)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateInitInvocation(tt.flags, tt.interactive)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("validateInitInvocation(%+v, interactive=%t) error = %q, want nil", tt.flags, tt.interactive, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateInitInvocation(%+v, interactive=%t) = nil, want error %q", tt.flags, tt.interactive, tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("validateInitInvocation error = %q, want exactly %q", err.Error(), tt.wantErr)
			}
		})
	}
}

// TestIsTerminal_NotATerminalUnderGoTest pins the /dev/null regression that
// made isTerminal() report true under every `go test` run: exec gives test
// binaries /dev/null as stdin (verified empirically: plain runs, piped
// stdin, and PTY parents all yield /dev/null in the binary), and /dev/null
// is a character device — so the old ModeCharDevice-only check called it a
// terminal. A /dev/null stdin is the scripted non-interactive mode the T014
// guard exists for (contracts/cli.md §1.4); if this test fails, the guard
// is bypassed for `get-out init < /dev/null`. Nothing in this package ever
// reassigns os.Stdin, so the concurrent read is race-free.
func TestIsTerminal_NotATerminalUnderGoTest(t *testing.T) {
	t.Parallel()
	if isTerminal() {
		t.Error("isTerminal() = true under go test; stdin is /dev/null — a character device but not a TTY — so the T014 non-interactive guard would be bypassed (contracts/cli.md §1.4)")
	}
}

// TestRunInit_RoleValidationFailsWithoutPartialWrite covers the command-path
// half of T014: role validation failures through the real cobra path error
// before any write, so a role-inactive flag value is never persisted into
// the wrong section — nothing is persisted at all, exactly the T012
// directory contract, because the guard runs before scaffoldConfigDir and
// every other write.
func TestRunInit_RoleValidationFailsWithoutPartialWrite(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		wantErrParts []string
	}{
		{
			name:         "server-only bind with collector role names the mismatch",
			args:         []string{"--role", initRoleCollector, "--ingest-bind", "127.0.0.1:8080"},
			wantErrParts: []string{"--ingest-bind", "server-only", "--role collector"},
		},
		{
			name:         "collector-only endpoint with server role names the mismatch",
			args:         []string{"--role", initRoleServer, "--ingest-endpoint", "https://ingest.example.invalid"},
			wantErrParts: []string{"--ingest-endpoint", "collector-only", "--role server"},
		},
		{
			name:         "invalid role value names the allowed values",
			args:         []string{"--role", "workstation"},
			wantErrParts: []string{"invalid --role value", "must be collector or server"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No t.Parallel: the case drives package-level cobra/flag state
			// (configDir, noKeyring, rootCmd args) restored via t.Cleanup —
			// the same sequential discipline withConfigDir follows.
			dir := t.TempDir()

			err := executeInitCommand(t, dir, tt.args...)
			if err == nil {
				t.Fatalf("init with args %v succeeded; role validation must fail this invocation before any write (contracts/cli.md §1.2, FR-006)", tt.args)
			}
			for _, part := range tt.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("init error = %q, want it to name %q (contracts/cli.md §1.2 error contract)", err.Error(), part)
				}
			}

			// Atomicity (FR-006, contracts/cli.md §1.2/§1.7): the failed
			// run writes nothing — no settings.json, no scaffolded starter,
			// no *.tmp artifact — so the mismatched value cannot leak into
			// the wrong section.
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatalf("os.ReadDir(config dir) error: %v", readErr)
			}
			var lingering []string
			for _, e := range entries {
				lingering = append(lingering, e.Name())
			}
			if len(lingering) > 0 {
				t.Errorf("failed init left files in the config dir (%v); role validation must reject before any write (FR-006, contracts/cli.md §1.2)", lingering)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T015 (specs/007-v2-cli-roles): US1 collector flag-to-config builder —
// fallback chain and validator reuse in isolation
// ---------------------------------------------------------------------------

// TestBuildCollectorConfig_FallbackChainAndValidation covers the T015
// builder's decision table in isolation (AP-003: flag values and existing
// settings are injected, so the builder is testable without the command
// path that wires it in T021 — the T009-T012 command-path cases stay the
// end-to-end contract and turn green as T016-T022 land). The table pins the
// per-field fallback chain contracts/cli.md §1.4 pins — flag value, then
// existing settings.json value, then the §1.2 contract default — including
// the two properties that keep an idempotent re-run honest (FR-005): an
// omitted flag keeps the existing value rather than resetting it to the
// fresh-run default, and an empty ingestEndpoint is valid because
// CollectorConfig.Validate checks each rule only when non-empty (FR-002).
// Validation cases assert the §1.6 field prefixes plus the rule keywords on
// the pkg/config errors the builder MUST reuse rather than re-implement
// (research.md Decision 2) — a duplicated, drift-prone re-validation fails
// these cases too.
func TestBuildCollectorConfig_FallbackChainAndValidation(t *testing.T) {
	t.Parallel()

	// Seed values shared by the fallback cases. Every existing value is
	// non-default so a fallback that silently applied the contracts/cli.md
	// §1.2 fresh-run defaults (or clobbered the field to empty) fails the
	// value assertion instead of passing by coincidence.
	const (
		endpointA = "https://ingest.example.invalid"
		endpointB = "https://ingest-b.example.invalid/push"
		sshKeep   = "jay@lap1:2222"
		stateKeep = "/srv/get-out/collector-state"
	)

	tests := []struct {
		// name identifies the case in test output.
		name string
		// flags carries the init flag values exactly as cobra's StringVar
		// parsing would assign them; an explicitly empty flag is
		// indistinguishable from an omitted one (initFlags zero values,
		// contracts/cli.md §1.4).
		flags initFlags
		// existing is the pre-write settings the builder falls back to;
		// nil models a fresh host with no settings.json at all.
		existing *config.Settings
		// want is the expected built section (success cases only).
		want config.CollectorConfig
		// wantErrParts are the substrings the returned error must carry:
		// the §1.6 field prefix plus the violated rule keyword; empty
		// expects success.
		wantErrParts []string
	}{
		{
			name:     "flag values win over existing values and defaults",
			flags:    initFlags{IngestEndpoint: endpointB, SSHTarget: "archive-1.example.com", StateDir: "/srv/state-b"},
			existing: &config.Settings{Collector: &config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: sshKeep, StateDir: stateKeep}},
			want:     config.CollectorConfig{IngestEndpoint: endpointB, SSHTarget: "archive-1.example.com", StateDir: "/srv/state-b"},
		},
		{
			name:     "omitted flags keep the existing values, not the fresh-run defaults",
			flags:    initFlags{},
			existing: &config.Settings{Collector: &config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: sshKeep, StateDir: stateKeep}},
			want:     config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: sshKeep, StateDir: stateKeep},
		},
		{
			name:     "empty existing fields fall through to the contract defaults",
			flags:    initFlags{IngestEndpoint: endpointA},
			existing: &config.Settings{Collector: &config.CollectorConfig{}},
			want:     config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: config.DefaultCollectorSSHTarget, StateDir: config.DefaultCollectorStateDir},
		},
		{
			name:     "fresh host with no flags gets contract defaults and a valid empty endpoint",
			flags:    initFlags{},
			existing: nil,
			want:     config.CollectorConfig{IngestEndpoint: "", SSHTarget: config.DefaultCollectorSSHTarget, StateDir: config.DefaultCollectorStateDir},
		},
		{
			name:     "existing settings without a collector section default like a fresh host",
			flags:    initFlags{},
			existing: config.DefaultSettings(),
			want:     config.CollectorConfig{IngestEndpoint: "", SSHTarget: config.DefaultCollectorSSHTarget, StateDir: config.DefaultCollectorStateDir},
		},
		{
			name:         "http endpoint over a valid existing value is rejected with the field prefix",
			flags:        initFlags{IngestEndpoint: "http://ingest.example.invalid"},
			existing:     &config.Settings{Collector: &config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: sshKeep, StateDir: stateKeep}},
			wantErrParts: []string{"collector.ingestEndpoint", "https"},
		},
		{
			name:         "metacharacter ssh target names the allow-list",
			flags:        initFlags{SSHTarget: "lap1; rm -rf"},
			wantErrParts: []string{"collector.sshTarget", "allow-list"},
		},
		{
			name:         "traversing state dir names the path segment",
			flags:        initFlags{StateDir: "../escape"},
			wantErrParts: []string{"collector.stateDir", `contains a ".." path segment`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildCollectorConfig(tt.flags, tt.existing)
			if len(tt.wantErrParts) > 0 {
				if err == nil {
					t.Fatalf("buildCollectorConfig(%+v) succeeded; the built section must fail Settings.Validate before any merge (FR-006)", tt.flags)
				}
				for _, part := range tt.wantErrParts {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("buildCollectorConfig error = %q, want it to name %q (contracts/cli.md §1.6 error contract)", err.Error(), part)
					}
				}
				if got != nil {
					t.Errorf("buildCollectorConfig returned a section alongside the error; a rejected build must return nil (%+v)", *got)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildCollectorConfig(%+v) error = %v, want nil", tt.flags, err)
			}
			if got == nil {
				t.Fatal("buildCollectorConfig returned a nil section with a nil error")
			}
			if *got != tt.want {
				t.Errorf("built collector section = %+v, want %+v", *got, tt.want)
			}
		})
	}
}

// TestBuildCollectorConfig_DoesNotMutateExisting pins the FR-004 merge
// precondition the T017 merge builds on: the builder snapshots the existing
// collector section by value and returns a freshly allocated one, so the
// caller's Settings — whose role pointers the merge preserves or replaces
// wholesale — is never edited in place. A builder that wrote through
// existing.Collector would let a failed or superseded build leak partial
// values into the settings the merge is about to persist.
func TestBuildCollectorConfig_DoesNotMutateExisting(t *testing.T) {
	t.Parallel()

	existing := &config.Settings{
		SlackWorkspaceURL: "https://myteam.slack.com",
		Collector:         &config.CollectorConfig{IngestEndpoint: "https://a.example.invalid", SSHTarget: "lap1", StateDir: "/srv/state-a"},
		Server:            &config.ServerConfig{DataDir: "/srv/data", IngestBind: "127.0.0.1:8080"},
	}
	collectorBefore := *existing.Collector
	serverBefore := *existing.Server

	got, err := buildCollectorConfig(initFlags{IngestEndpoint: "https://b.example.invalid"}, existing)
	if err != nil {
		t.Fatalf("buildCollectorConfig error = %v, want nil", err)
	}
	if got.IngestEndpoint != "https://b.example.invalid" {
		t.Errorf("built collector.ingestEndpoint = %q, want the flag value %q", got.IngestEndpoint, "https://b.example.invalid")
	}
	if *existing.Collector != collectorBefore {
		t.Errorf("builder mutated the existing collector section: got %+v, want %+v (the merge must receive the caller's pointers intact, FR-004)", *existing.Collector, collectorBefore)
	}
	if *existing.Server != serverBefore {
		t.Errorf("builder disturbed the inactive server section: got %+v, want %+v", *existing.Server, serverBefore)
	}
}

// ---------------------------------------------------------------------------
// T016 (specs/007-v2-cli-roles): US1 server flag-to-config builder —
// fallback chain and validator reuse in isolation
// ---------------------------------------------------------------------------

// TestBuildServerConfig_FallbackChainAndValidation covers the T016
// builder's decision table in isolation (AP-003: flag values and existing
// settings are injected, so the builder is testable without the command
// path that wires it in T021 — the T009-T012 command-path cases stay the
// end-to-end contract and turn green as T017-T022 land). The table pins the
// per-field fallback chain contracts/cli.md §1.4 pins — flag value, then
// existing settings.json value, then the §1.2 contract default — including
// the two properties that keep an idempotent re-run honest (FR-005): an
// omitted flag keeps the existing value rather than resetting it to the
// fresh-run default, and an empty mcpAccessConfig is valid because
// ServerConfig.Validate checks the traversal rule only when non-empty
// (FR-003). Validation cases assert the §1.6 field prefixes plus the rule
// keywords on the pkg/config errors the builder MUST reuse rather than
// re-implement (research.md Decision 2) — a duplicated, drift-prone
// re-validation fails these cases too.
func TestBuildServerConfig_FallbackChainAndValidation(t *testing.T) {
	t.Parallel()

	// Seed values shared by the fallback cases. Every existing value is
	// non-default so a fallback that silently applied the contracts/cli.md
	// §1.2 fresh-run defaults (or clobbered the field to empty) fails the
	// value assertion instead of passing by coincidence.
	const (
		mcpA     = "/srv/get-out/mcp-access.json"
		mcpB     = "/srv/mcp-b.json"
		bindKeep = "localhost:9443"
		dataKeep = "/srv/get-out/data"
	)

	tests := []struct {
		// name identifies the case in test output.
		name string
		// flags carries the init flag values exactly as cobra's StringVar
		// parsing would assign them; an explicitly empty flag is
		// indistinguishable from an omitted one (initFlags zero values,
		// contracts/cli.md §1.4).
		flags initFlags
		// existing is the pre-write settings the builder falls back to;
		// nil models a fresh host with no settings.json at all.
		existing *config.Settings
		// want is the expected built section (success cases only).
		want config.ServerConfig
		// wantErrParts are the substrings the returned error must carry:
		// the §1.6 field prefix plus the violated rule keyword; empty
		// expects success.
		wantErrParts []string
	}{
		{
			name:     "flag values win over existing values and defaults",
			flags:    initFlags{DataDir: "/srv/data-b", IngestBind: "localhost:9444", MCPAccessConfig: mcpB},
			existing: &config.Settings{Server: &config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep, MCPAccessConfig: mcpA}},
			want:     config.ServerConfig{DataDir: "/srv/data-b", IngestBind: "localhost:9444", MCPAccessConfig: mcpB},
		},
		{
			name:     "omitted flags keep the existing values, not the fresh-run defaults",
			flags:    initFlags{},
			existing: &config.Settings{Server: &config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep, MCPAccessConfig: mcpA}},
			want:     config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep, MCPAccessConfig: mcpA},
		},
		{
			name:     "empty existing fields fall through to the contract defaults",
			flags:    initFlags{MCPAccessConfig: mcpA},
			existing: &config.Settings{Server: &config.ServerConfig{}},
			want:     config.ServerConfig{DataDir: config.DefaultServerDataDir, IngestBind: config.DefaultServerIngestBind, MCPAccessConfig: mcpA},
		},
		{
			name:     "fresh host with no flags gets contract defaults and a valid empty mcpAccessConfig",
			flags:    initFlags{},
			existing: nil,
			want:     config.ServerConfig{DataDir: config.DefaultServerDataDir, IngestBind: config.DefaultServerIngestBind, MCPAccessConfig: ""},
		},
		{
			name:     "existing settings without a server section default like a fresh host",
			flags:    initFlags{},
			existing: config.DefaultSettings(),
			want:     config.ServerConfig{DataDir: config.DefaultServerDataDir, IngestBind: config.DefaultServerIngestBind, MCPAccessConfig: ""},
		},
		{
			name:         "non-loopback bind over a valid existing value is rejected with the field prefix",
			flags:        initFlags{IngestBind: "0.0.0.0:8080"},
			existing:     &config.Settings{Server: &config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep, MCPAccessConfig: mcpA}},
			wantErrParts: []string{"server.ingestBind", "loopback"},
		},
		{
			name:         "traversing data dir names the path segment",
			flags:        initFlags{DataDir: "../escape"},
			wantErrParts: []string{"server.dataDir", `contains a ".." path segment`},
		},
		{
			name:         "traversing mcp config names the path segment",
			flags:        initFlags{MCPAccessConfig: "../mcp.json"},
			wantErrParts: []string{"server.mcpAccessConfig", `contains a ".." path segment`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildServerConfig(tt.flags, tt.existing)
			if len(tt.wantErrParts) > 0 {
				if err == nil {
					t.Fatalf("buildServerConfig(%+v) succeeded; the built section must fail Settings.Validate before any merge (FR-006)", tt.flags)
				}
				for _, part := range tt.wantErrParts {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("buildServerConfig error = %q, want it to name %q (contracts/cli.md §1.6 error contract)", err.Error(), part)
					}
				}
				if got != nil {
					t.Errorf("buildServerConfig returned a section alongside the error; a rejected build must return nil (%+v)", *got)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildServerConfig(%+v) error = %v, want nil", tt.flags, err)
			}
			if got == nil {
				t.Fatal("buildServerConfig returned a nil section with a nil error")
			}
			if *got != tt.want {
				t.Errorf("built server section = %+v, want %+v", *got, tt.want)
			}
		})
	}
}

// TestBuildServerConfig_DoesNotMutateExisting pins the FR-004 merge
// precondition the T017 merge builds on: the builder snapshots the existing
// server section by value and returns a freshly allocated one, so the
// caller's Settings — whose role pointers the merge preserves or replaces
// wholesale — is never edited in place. A builder that wrote through
// existing.Server would let a failed or superseded build leak partial
// values into the settings the merge is about to persist.
func TestBuildServerConfig_DoesNotMutateExisting(t *testing.T) {
	t.Parallel()

	existing := &config.Settings{
		SlackWorkspaceURL: "https://myteam.slack.com",
		Collector:         &config.CollectorConfig{IngestEndpoint: "https://a.example.invalid", SSHTarget: "lap1", StateDir: "/srv/state-a"},
		Server:            &config.ServerConfig{DataDir: "/srv/data", IngestBind: "127.0.0.1:8080", MCPAccessConfig: "/srv/mcp-a.json"},
	}
	serverBefore := *existing.Server
	collectorBefore := *existing.Collector

	got, err := buildServerConfig(initFlags{IngestBind: "localhost:9443"}, existing)
	if err != nil {
		t.Fatalf("buildServerConfig error = %v, want nil", err)
	}
	if got.IngestBind != "localhost:9443" {
		t.Errorf("built server.ingestBind = %q, want the flag value %q", got.IngestBind, "localhost:9443")
	}
	if *existing.Server != serverBefore {
		t.Errorf("builder mutated the existing server section: got %+v, want %+v (the merge must receive the caller's pointers intact, FR-004)", *existing.Server, serverBefore)
	}
	if *existing.Collector != collectorBefore {
		t.Errorf("builder disturbed the inactive collector section: got %+v, want %+v", *existing.Collector, collectorBefore)
	}
}

// ---------------------------------------------------------------------------
// T017 (specs/007-v2-cli-roles): US1 merge semantics — preserve-and-replace
// splice of one role section into the loaded settings
// ---------------------------------------------------------------------------

// TestMergeSettings_ReplacesChosenRoleAndPreservesInactive covers the T017
// merge decision table in isolation (AP-003: the loaded settings and the
// built section are injected, so the merge is testable without the command
// path that wires it in T021 — the T009-T012 command-path cases stay the
// end-to-end contract and turn green as T018-T022 land). Every case pins
// the FR-004 preserve-and-replace rule at the pointer level the merge
// actually operates on: the chosen role's pointer becomes the built
// section, the inactive role's pointer stays the loaded one (nil stays
// nil), and the top-level fields — slackWorkspaceUrl, logLevel, and the
// optional ollama section — survive the merge untouched.
func TestMergeSettings_ReplacesChosenRoleAndPreservesInactive(t *testing.T) {
	t.Parallel()

	// Seed values shared by the cases. Every field is non-default so a
	// merge that rebuilt sections from defaults (or clobbered the
	// inactive role) fails the assertion instead of passing by
	// coincidence.
	const (
		workspace = "https://myteam.slack.com"
		logLevel  = "DEBUG"
		endpointA = "https://ingest.example.invalid"
		endpointB = "https://ingest-b.example.invalid/push"
		sshKeep   = "jay@lap1:2222"
		stateKeep = "/srv/get-out/collector-state"
		dataKeep  = "/srv/get-out/data"
		bindKeep  = "localhost:9443"
	)

	dualRole := &config.Settings{
		SlackWorkspaceURL: workspace,
		LogLevel:          logLevel,
		Ollama:            &config.OllamaConfig{Enabled: true, Endpoint: "http://localhost:11434", Model: "granite3-guardian:8b"},
		Collector:         &config.CollectorConfig{IngestEndpoint: endpointA, SSHTarget: sshKeep, StateDir: stateKeep},
		Server:            &config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep},
	}
	newCollector := &config.CollectorConfig{IngestEndpoint: endpointB, SSHTarget: "archive-1.example.com", StateDir: "/srv/state-b"}
	newServer := &config.ServerConfig{DataDir: "/srv/data-b", IngestBind: "127.0.0.1:9001", MCPAccessConfig: "/srv/mcp-b.json"}

	tests := []struct {
		// name identifies the case in test output.
		name string
		// role is the role whose section this merge replaces.
		role string
		// existing is the loaded settings the merge splices into; a nil
		// role section models a host where that role is absent.
		existing *config.Settings
		// newSection is the freshly built section for role.
		newSection any
	}{
		{
			name:       "collector merge onto a dual-role file replaces only the collector pointer",
			role:       initRoleCollector,
			existing:   dualRole,
			newSection: newCollector,
		},
		{
			name:       "server merge onto a dual-role file replaces only the server pointer",
			role:       initRoleServer,
			existing:   dualRole,
			newSection: newServer,
		},
		{
			name:       "collector merge onto a server-only file adds the collector and preserves the server",
			role:       initRoleCollector,
			existing:   &config.Settings{SlackWorkspaceURL: workspace, Server: &config.ServerConfig{DataDir: dataKeep, IngestBind: bindKeep}},
			newSection: newCollector,
		},
		{
			name:       "server merge onto fresh defaults adds the only section",
			role:       initRoleServer,
			existing:   config.DefaultSettings(),
			newSection: newServer,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Top-level snapshot: the merge must never write through the
			// caller's settings (the T015/T016 builders guarantee the same
			// on the way in; FR-004's preserve semantics hold end to end).
			existingBefore := *tt.existing

			merged, err := mergeSettings(tt.existing, tt.role, tt.newSection)
			if err != nil {
				t.Fatalf("mergeSettings(%s) error = %v, want nil", tt.role, err)
			}
			if merged == nil {
				t.Fatal("mergeSettings returned nil settings with a nil error")
			}

			switch tt.role {
			case initRoleCollector:
				built := tt.newSection.(*config.CollectorConfig)
				if merged.Collector != built {
					t.Errorf("merged collector pointer is not the built section — the merge must replace the chosen role's pointer wholesale (FR-004)")
				}
				if merged.Server != tt.existing.Server {
					t.Errorf("merged server pointer changed across a collector merge — the inactive role's pointer must be preserved (FR-004)")
				}
			case initRoleServer:
				built := tt.newSection.(*config.ServerConfig)
				if merged.Server != built {
					t.Errorf("merged server pointer is not the built section — the merge must replace the chosen role's pointer wholesale (FR-004)")
				}
				if merged.Collector != tt.existing.Collector {
					t.Errorf("merged collector pointer changed across a server merge — the inactive role's pointer must be preserved (FR-004)")
				}
			}

			// Top-level fields survive the merge by value copy.
			if merged.SlackWorkspaceURL != tt.existing.SlackWorkspaceURL {
				t.Errorf("slackWorkspaceUrl = %q after the merge, want the loaded %q", merged.SlackWorkspaceURL, tt.existing.SlackWorkspaceURL)
			}
			if merged.LogLevel != tt.existing.LogLevel {
				t.Errorf("logLevel = %q after the merge, want the loaded %q", merged.LogLevel, tt.existing.LogLevel)
			}
			// The ollama section survives a server merge untouched and an
			// already-enabled one survives a collector merge untouched; a
			// collector merge onto a host without one enables it
			// (collect-push-required FR-008, pinned in
			// TestCollectorOllama_EnablesClassifier).
			if tt.role == initRoleServer || tt.existing.Ollama != nil {
				if merged.Ollama != tt.existing.Ollama {
					t.Errorf("ollama section pointer changed across the merge — want it untouched here")
				}
			} else if merged.Ollama == nil || !merged.Ollama.Enabled {
				t.Errorf("ollama = %+v after a collector merge onto a host without one, want it enabled (FR-008)", merged.Ollama)
			}

			// The caller's settings are never mutated.
			if *tt.existing != existingBefore {
				t.Errorf("merge mutated the existing settings: got %+v, want %+v (the merge must receive the caller's settings intact, FR-004)", *tt.existing, existingBefore)
			}
		})
	}
}

// TestMergeSettings_InactiveSectionMarshalsByteEqual pins FR-004's
// byte-equal preservation at the serialization level the T010 contract
// checks on the raw file: because the merge carries the inactive role's
// pointer over unchanged, marshaling the merged settings reproduces the
// inactive section's JSON byte-for-byte — the property that makes a server
// add a no-op for the collector section init wrote last run. The chosen
// role's section must differ, proving the splice actually landed.
func TestMergeSettings_InactiveSectionMarshalsByteEqual(t *testing.T) {
	t.Parallel()

	existing := &config.Settings{
		SlackWorkspaceURL: "https://myteam.slack.com",
		Collector:         &config.CollectorConfig{IngestEndpoint: "https://ingest.example.invalid", SSHTarget: "jay@lap1:2222", StateDir: "/srv/get-out/collector-state"},
		Server:            &config.ServerConfig{DataDir: "/srv/get-out/data", IngestBind: "localhost:9443", MCPAccessConfig: "/srv/get-out/mcp-access.json"},
	}
	before, err := json.Marshal(existing)
	if err != nil {
		t.Fatalf("json.Marshal(existing) error: %v", err)
	}

	merged, err := mergeSettings(existing, initRoleCollector, &config.CollectorConfig{
		IngestEndpoint: "https://ingest-b.example.invalid/push",
		SSHTarget:      "archive-1.example.com",
		StateDir:       "/srv/state-b",
	})
	if err != nil {
		t.Fatalf("mergeSettings(collector) error = %v, want nil", err)
	}
	after, err := json.Marshal(merged)
	if err != nil {
		t.Fatalf("json.Marshal(merged) error: %v", err)
	}

	if got, want := string(sectionRaw(t, after, "server")), string(sectionRaw(t, before, "server")); got != want {
		t.Errorf("inactive server section changed across the collector merge (FR-004 byte-equal preservation):\nbefore: %s\nafter:  %s", want, got)
	}
	if string(sectionRaw(t, after, "collector")) == string(sectionRaw(t, before, "collector")) {
		t.Errorf("collector section is unchanged across a collector merge — the built section must replace it:\n%s", sectionRaw(t, after, "collector"))
	}
}

// TestMergeSettings_ValidatesMergedBeforeWrite covers the FR-004/FR-006
// write gate: mergeSettings validates the merged Settings — chosen and
// preserved sections together — and returns no Settings on failure, so a
// blocked merge leaves the caller nothing to write and the existing file
// byte-identical. The first two cases are sections the T015/T016 builders
// would already have rejected (defense in depth: the merge does not trust
// its callers); the third proves the merged gate sees the preserved
// section too — an invalid inactive section blocks an otherwise valid
// merge, exactly the combined-shape check the builders' isolated
// Settings{one section} validation cannot make.
func TestMergeSettings_ValidatesMergedBeforeWrite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		// name identifies the case in test output.
		name string
		// role is the role whose section this merge replaces.
		role string
		// existing is the loaded settings the merge splices into.
		existing *config.Settings
		// newSection is the freshly built section for role.
		newSection any
		// wantErrParts are the substrings the returned error must carry:
		// the §1.6 field prefix plus the violated rule keyword.
		wantErrParts []string
	}{
		{
			name:         "traversing state dir in the built section is rejected with the field prefix",
			role:         initRoleCollector,
			existing:     config.DefaultSettings(),
			newSection:   &config.CollectorConfig{IngestEndpoint: "https://ingest.example.invalid", SSHTarget: "lap1", StateDir: "../escape"},
			wantErrParts: []string{"collector.stateDir", `contains a ".." path segment`},
		},
		{
			name:         "non-loopback bind in the built section is rejected with the field prefix",
			role:         initRoleServer,
			existing:     config.DefaultSettings(),
			newSection:   &config.ServerConfig{DataDir: "/srv/data", IngestBind: "0.0.0.0:8080"},
			wantErrParts: []string{"server.ingestBind", "loopback"},
		},
		{
			name:         "invalid inactive server section blocks an otherwise valid collector merge",
			role:         initRoleCollector,
			existing:     &config.Settings{Server: &config.ServerConfig{DataDir: "/srv/data", IngestBind: "0.0.0.0:8080"}},
			newSection:   &config.CollectorConfig{IngestEndpoint: "https://ingest.example.invalid", SSHTarget: "lap1", StateDir: "/srv/state"},
			wantErrParts: []string{"server.ingestBind", "loopback"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged, err := mergeSettings(tt.existing, tt.role, tt.newSection)
			if err == nil {
				t.Fatalf("mergeSettings(%s) succeeded; the merged settings must fail Settings.Validate before any write (FR-004/FR-006)", tt.role)
			}
			for _, part := range tt.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("mergeSettings error = %q, want it to name %q (contracts/cli.md §1.6 error contract)", err.Error(), part)
				}
			}
			if merged != nil {
				t.Errorf("mergeSettings returned settings alongside the error; a rejected merge must return nil so no write can happen (FR-006)")
			}
		})
	}
}

// TestMergeSettings_RejectsInvalidInvocations covers the merge's own
// invocation guards — misuse the T021 wiring must never produce, made loud
// instead of silent: an unknown role, a section of the wrong type for the
// role, a nil section (which would silently drop the role from
// settings.json), and a nil existing (which in the wired flow can only
// mean the caller skipped FR-004's load-error gate). Every case asserts
// the error names what was received and that no merged Settings escapes.
func TestMergeSettings_RejectsInvalidInvocations(t *testing.T) {
	t.Parallel()

	validCollector := &config.CollectorConfig{IngestEndpoint: "https://ingest.example.invalid", SSHTarget: "lap1", StateDir: "/srv/state"}
	validServer := &config.ServerConfig{DataDir: "/srv/data", IngestBind: "127.0.0.1:8080"}

	tests := []struct {
		// name identifies the case in test output.
		name string
		// role is passed to mergeSettings verbatim.
		role string
		// existing is passed to mergeSettings verbatim.
		existing *config.Settings
		// newSection is passed to mergeSettings verbatim.
		newSection any
		// wantErrParts are the substrings the returned error must carry.
		wantErrParts []string
	}{
		{
			name:         "unknown role names the allowed values",
			role:         "both",
			existing:     config.DefaultSettings(),
			newSection:   validCollector,
			wantErrParts: []string{"invalid role", "must be collector or server"},
		},
		{
			name:         "empty role names the allowed values",
			role:         "",
			existing:     config.DefaultSettings(),
			newSection:   validCollector,
			wantErrParts: []string{"invalid role", "must be collector or server"},
		},
		{
			name:         "server section under the collector role names the received type",
			role:         initRoleCollector,
			existing:     config.DefaultSettings(),
			newSection:   validServer,
			wantErrParts: []string{"non-nil *config.CollectorConfig", "*config.ServerConfig"},
		},
		{
			name:         "collector section under the server role names the received type",
			role:         initRoleServer,
			existing:     config.DefaultSettings(),
			newSection:   validCollector,
			wantErrParts: []string{"non-nil *config.ServerConfig", "*config.CollectorConfig"},
		},
		{
			name:         "nil section for the collector role is rejected",
			role:         initRoleCollector,
			existing:     config.DefaultSettings(),
			newSection:   nil,
			wantErrParts: []string{"non-nil", "<nil>"},
		},
		{
			name:         "typed-nil collector section is rejected so the role cannot be dropped",
			role:         initRoleCollector,
			existing:     config.DefaultSettings(),
			newSection:   (*config.CollectorConfig)(nil),
			wantErrParts: []string{"non-nil", "got *config.CollectorConfig"},
		},
		{
			name:         "nil existing is rejected as a skipped load gate",
			role:         initRoleCollector,
			existing:     nil,
			newSection:   validCollector,
			wantErrParts: []string{"existing settings must not be nil", "FR-004"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			merged, err := mergeSettings(tt.existing, tt.role, tt.newSection)
			if err == nil {
				t.Fatalf("mergeSettings(%q) succeeded; the invocation must be rejected", tt.role)
			}
			for _, part := range tt.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("mergeSettings error = %q, want it to name %q", err.Error(), part)
				}
			}
			if merged != nil {
				t.Errorf("mergeSettings returned settings alongside the error; a rejected merge must return nil so no write can happen (FR-006)")
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T018 (specs/007-v2-cli-roles): US1 atomic settings write — unit contract
// ---------------------------------------------------------------------------

// dualRoleSettings returns a merged-shaped Settings whose every field is
// non-default, so a write that dropped or re-defaulted any section fails a
// value assertion instead of passing by coincidence. It mirrors what
// mergeSettings produces after both init invocations (T010's dual-role
// flow): top-level fields plus both role sections.
func dualRoleSettings(stateDir, dataDir string) *config.Settings {
	return &config.Settings{
		SlackWorkspaceURL: "https://myteam.slack.com",
		LogLevel:          "DEBUG",
		Collector: &config.CollectorConfig{
			IngestEndpoint: "https://ingest.example.invalid",
			SSHTarget:      "jay@lap1:2222",
			StateDir:       stateDir,
		},
		Server: &config.ServerConfig{
			DataDir:         dataDir,
			IngestBind:      "127.0.0.1:8080",
			MCPAccessConfig: "mcp.json",
		},
	}
}

// TestAtomicWriteSettings_WritesMarshalIndentBytesWith0600 covers the
// contracts/cli.md §1.7 write contract's happy path at the unit level: an
// existing config dir receives settings.json with mode 0600, the bytes are
// exactly the two-space json.MarshalIndent rendering of the merged Settings
// (the formatting stability FR-005's byte-equality rests on — no extra
// keys, no trailing newline), the tmp file the rename consumed is gone,
// and the file round-trips through the same loader the rest of the CLI
// uses.
func TestAtomicWriteSettings_WritesMarshalIndentBytesWith0600(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	s := dualRoleSettings(filepath.Join(dir, "state"), filepath.Join(dir, "data"))

	if err := atomicWriteSettings(path, s); err != nil {
		t.Fatalf("atomicWriteSettings on an existing dir failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("settings.json was not created: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("settings.json mode = %04o, want 0600 (contracts/cli.md §1.7)", got)
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Errorf("tmp file lingers after a successful write; the rename must consume it (contracts/cli.md §1.7)")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(settings.json) error: %v", err)
	}
	want, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		t.Fatalf("marshal of the test settings failed: %v", err)
	}
	if !bytes.Equal(raw, want) {
		t.Errorf("settings.json bytes are not the two-space MarshalIndent rendering of the settings (FR-005 byte-equality contract):\nwant: %s\ngot:  %s", want, raw)
	}

	result, err := config.LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings round-trip failed: %v", err)
	}
	if result.Collector == nil || result.Server == nil {
		t.Fatalf("round-tripped settings lost a role section (collector=%v server=%v):\n%s", result.Collector != nil, result.Server != nil, raw)
	}
	if got := result.Collector.IngestEndpoint; got != s.Collector.IngestEndpoint {
		t.Errorf("round-tripped collector.ingestEndpoint = %q, want %q", got, s.Collector.IngestEndpoint)
	}
	if got := result.Server.IngestBind; got != s.Server.IngestBind {
		t.Errorf("round-tripped server.ingestBind = %q, want %q", got, s.Server.IngestBind)
	}
	if got := result.SlackWorkspaceURL; got != s.SlackWorkspaceURL {
		t.Errorf("round-tripped slackWorkspaceUrl = %q, want %q", got, s.SlackWorkspaceURL)
	}
}

// TestAtomicWriteSettings_CreatesMissingConfigDirWith0700 covers the
// directory half of the §1.7 write contract: a missing config dir
// (including missing parents) is created with 0700 rather than failing the
// write, and settings.json still lands inside it with 0600.
func TestAtomicWriteSettings_CreatesMissingConfigDirWith0700(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	configDir := filepath.Join(base, "nested", "config")
	path := filepath.Join(configDir, "settings.json")
	s := dualRoleSettings(filepath.Join(base, "state"), filepath.Join(base, "data"))

	if err := atomicWriteSettings(path, s); err != nil {
		t.Fatalf("atomicWriteSettings into a missing config dir failed: %v", err)
	}

	dirInfo, err := os.Stat(configDir)
	if err != nil {
		t.Fatalf("config dir was not created: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0700 {
		t.Errorf("created config dir mode = %04o, want 0700 (contracts/cli.md §1.7)", got)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("settings.json was not created: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0600 {
		t.Errorf("settings.json mode = %04o, want 0600 (contracts/cli.md §1.7)", got)
	}
}

// TestAtomicWriteSettings_ReplacesLegacyTargetWith0600 covers the rename
// half of the write: a pre-existing settings.json — legacy content, mode
// 0644 — is replaced wholesale by the struct-constructed settings, never
// merged with or appended to, and the resulting mode is the tmp file's
// 0600 rather than the seeded file's.
func TestAtomicWriteSettings_ReplacesLegacyTargetWith0600(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	legacy := []byte("{\n  \"slackWorkspaceUrl\": \"https://old.example.invalid\",\n  \"exportMode\": \"full\"\n}\n")
	if err := os.WriteFile(path, legacy, 0644); err != nil {
		t.Fatalf("seeding legacy settings.json failed: %v", err)
	}
	s := dualRoleSettings(filepath.Join(dir, "state"), filepath.Join(dir, "data"))

	if err := atomicWriteSettings(path, s); err != nil {
		t.Fatalf("atomicWriteSettings over a legacy file failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("settings.json disappeared across the write: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("settings.json mode = %04o after the rename, want 0600 — the tmp file's mode must win over the seeded 0644 (contracts/cli.md §1.7)", got)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(settings.json) error: %v", err)
	}
	if sectionRaw(t, raw, "exportMode") != nil {
		t.Errorf("written settings.json still carries the legacy exportMode key; the target must be replaced wholesale, not merged:\n%s", raw)
	}
	if got := sectionRaw(t, raw, "slackWorkspaceUrl"); string(got) != `"`+s.SlackWorkspaceURL+`"` {
		t.Errorf("slackWorkspaceUrl was not replaced by the new settings:\n%s", raw)
	}
}

// TestAtomicWriteSettings_FailuresNamePathAndLeaveNothingBehind covers the
// §1.7 failure edges at the unit level (the T012 atomicity contract's
// write half): every failure returns an error naming the target path,
// never creates or truncates settings.json — absent stays absent, present
// stays byte-identical — and never leaves the tmp file behind.
func TestAtomicWriteSettings_FailuresNamePathAndLeaveNothingBehind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		// name identifies the case in test output.
		name string
		// arrange seeds the case's fresh config dir and returns the path
		// atomicWriteSettings is called with plus the settings.json
		// content expected to survive the failed call ("" expects the
		// file to stay absent).
		arrange func(t *testing.T, dir string) (path string, seed string)
		// settings is what the case passes as s: nil exercises the nil
		// guard; the path-failure cases pass valid settings so the
		// rejection demonstrably comes from the path, not the value.
		settings *config.Settings
		// wantErrParts are the substrings the returned error must carry.
		wantErrParts []string
	}{
		{
			name: "nil settings is refused over an existing file",
			arrange: func(t *testing.T, dir string) (string, string) {
				seed := `{"slackWorkspaceUrl":"https://myteam.slack.com"}`
				path := filepath.Join(dir, "settings.json")
				if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
					t.Fatalf("seeding settings.json failed: %v", err)
				}
				return path, seed
			},
			settings:     nil,
			wantErrParts: []string{"settings is nil"},
		},
		{
			name: "config path occupied by a regular file is refused naming the path",
			arrange: func(t *testing.T, dir string) (string, string) {
				blocker := filepath.Join(dir, "blocker")
				if err := os.WriteFile(blocker, []byte("occupied"), 0644); err != nil {
					t.Fatalf("seeding blocker file failed: %v", err)
				}
				return filepath.Join(blocker, "settings.json"), ""
			},
			settings:     dualRoleSettings("/state", "/data"),
			wantErrParts: []string{"exists but is not a directory"},
		},
		{
			name: "config dir under a file parent fails the stat pre-check",
			arrange: func(t *testing.T, dir string) (string, string) {
				blocker := filepath.Join(dir, "blocker")
				if err := os.WriteFile(blocker, []byte("occupied"), 0644); err != nil {
					t.Fatalf("seeding blocker file failed: %v", err)
				}
				return filepath.Join(blocker, "child", "settings.json"), ""
			},
			settings:     dualRoleSettings("/state", "/data"),
			wantErrParts: []string{"failed to stat config dir"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path, seed := tt.arrange(t, dir)

			err := atomicWriteSettings(path, tt.settings)
			if err == nil {
				t.Fatalf("atomicWriteSettings succeeded; the case must fail before any write (contracts/cli.md §1.7)")
			}
			for _, part := range tt.wantErrParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("atomicWriteSettings error = %q, want it to name %q (contracts/cli.md §1.7 error contract)", err.Error(), part)
				}
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("atomicWriteSettings error = %q, want it to name the target path %q (contracts/cli.md §1.7 error contract)", err.Error(), path)
			}

			// Atomicity, file half: absent stays absent, present stays
			// byte-identical — the target is never even opened.
			if seed == "" {
				if _, statErr := os.Stat(path); statErr == nil {
					got, _ := os.ReadFile(path)
					t.Errorf("settings.json was created by the failed write; no file must appear (contracts/cli.md §1.7):\ncontent: %s", got)
				}
			} else {
				got, readErr := os.ReadFile(path)
				if readErr != nil {
					t.Fatalf("os.ReadFile(settings.json) after the failed write: %v", readErr)
				}
				if string(got) != seed {
					t.Errorf("settings.json changed across the failed write — the original file must be untouched (contracts/cli.md §1.7 atomicity):\nwant: %s\ngot:  %s", seed, got)
				}
			}

			// Atomicity, directory half: no tmp or partial artifact of
			// the aborted write lingers.
			if _, statErr := os.Stat(path + ".tmp"); statErr == nil {
				t.Errorf("tmp file lingers after the failed write; it must be cleaned up (contracts/cli.md §1.7)")
			}
		})
	}
}

// TestAtomicWriteSettings_ReadOnlyDirLeavesExistingFileUntouched covers
// research.md Decision 7's writability edge case: a present-but-read-only
// config dir makes the temp-file write fail with an error naming the path,
// and the existing settings.json survives byte-identical — the no-truncated-
// file guarantee the tmp+rename shape exists for. The case is skipped when
// running as root because root bypasses mode bits.
func TestAtomicWriteSettings_ReadOnlyDirLeavesExistingFileUntouched(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("running as root: permission-based write failure does not trigger (root bypasses mode bits)")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	seed := `{"slackWorkspaceUrl":"https://myteam.slack.com"}`
	if err := os.WriteFile(path, []byte(seed), 0600); err != nil {
		t.Fatalf("seeding settings.json failed: %v", err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatalf("chmod config dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })

	err := atomicWriteSettings(path, dualRoleSettings(filepath.Join(dir, "state"), filepath.Join(dir, "data")))
	if err == nil {
		t.Fatalf("atomicWriteSettings into a read-only dir succeeded; the temp write must fail (research.md Decision 7 edge case)")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("atomicWriteSettings error = %q, want it to name the target path %q (contracts/cli.md §1.7 error contract)", err.Error(), path)
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("os.ReadFile(settings.json) after the failed write: %v", readErr)
	}
	if string(got) != seed {
		t.Errorf("settings.json was truncated or rewritten by the failed write — the existing file must be untouched (contracts/cli.md §1.7 atomicity):\nwant: %s\ngot:  %s", seed, got)
	}
	if _, statErr := os.Stat(path + ".tmp"); statErr == nil {
		t.Errorf("tmp file lingers after the failed write; it must be cleaned up (contracts/cli.md §1.7)")
	}
}

// TestAtomicWriteSettings_NeverReEmitsLegacySlackBotToken covers the
// contracts/cli.md §4.4 edge case: a settings.json seeded with a legacy
// plaintext slackBotToken loads (the loader flags the key as stale), and
// re-writing the loaded struct — the only thing atomicWriteSettings ever
// marshals — cannot carry the key back out. config.Settings has no such
// field, and no byte of the existing file is copied into the new one, so
// the round trip through init's write path also clears the stale-key
// warning the legacy file produced.
func TestAtomicWriteSettings_NeverReEmitsLegacySlackBotToken(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	legacy := `{"slackWorkspaceUrl":"https://myteam.slack.com","slackBotToken":"xoxb-legacy-plaintext","collector":{"ingestEndpoint":"https://ingest.example.invalid","sshTarget":"lap1","stateDir":"~/.get-out/collector-state"}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatalf("seeding legacy settings.json failed: %v", err)
	}

	result, err := config.LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings on the legacy seed failed: %v", err)
	}
	staleKeySeen := false
	for _, k := range result.UnknownKeys {
		if k == "slackBotToken" {
			staleKeySeen = true
			break
		}
	}
	if !staleKeySeen {
		t.Fatalf("the seed file's slackBotToken was not reported by the loader's unknown-key scan; the fixture no longer exercises the edge case:\n%s", legacy)
	}

	// Merge-shaped mutation, exactly the shape runInit (T021) will hand
	// the writer: the loaded struct gains the second role section.
	result.Settings.Server = &config.ServerConfig{DataDir: "~/.get-out/data", IngestBind: "127.0.0.1:8080"}

	if err := atomicWriteSettings(path, result.Settings); err != nil {
		t.Fatalf("atomicWriteSettings over the legacy file failed: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("os.ReadFile(settings.json) error: %v", err)
	}
	if sectionRaw(t, raw, "slackBotToken") != nil {
		t.Errorf("written settings.json re-emitted the legacy slackBotToken; only the struct-constructed merge may be marshaled (contracts/cli.md §4.4):\n%s", raw)
	}
	if sectionRaw(t, raw, "collector") == nil {
		t.Errorf("written settings.json dropped the preserved collector section:\n%s", raw)
	}
	if sectionRaw(t, raw, "server") == nil {
		t.Errorf("written settings.json dropped the merged server section:\n%s", raw)
	}

	// The hygiene payoff, asserted through the loader's own scan: the
	// written file produces no stale-key warning.
	after, err := config.LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings round-trip after the write failed: %v", err)
	}
	if len(after.UnknownKeys) != 0 {
		t.Errorf("round-tripped settings still report unknown keys %v; the write must clear the legacy stale keys", after.UnknownKeys)
	}
	if after.Collector == nil || after.Server == nil {
		t.Errorf("round-tripped settings lost a role section (collector=%v server=%v)", after.Collector != nil, after.Server != nil)
	}
}

// TestCheckChrome_Reachable covers checkChrome's passing path: a live HTTP
// server on 127.0.0.1 counts as a reachable Chrome debug port.
func TestCheckChrome_Reachable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"Browser": "HeadlessChrome/1.0"}`)
	}))
	defer srv.Close()

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	d := newDoctor(io.Discard)
	ok := d.checkChrome(port)

	if !ok {
		t.Error("checkChrome() = false, want true (server is listening)")
	}
	if d.passCount != 1 {
		t.Errorf("pass = %d, want 1", d.passCount)
	}
	if d.failCount != 0 {
		t.Errorf("fail = %d, want 0", d.failCount)
	}
	if d.warnCount != 0 {
		t.Errorf("warn = %d, want 0", d.warnCount)
	}
}

// ---------------------------------------------------------------------------
// T043 (specs/006-collector-incremental-streaming): collector-state doctor
// health note — non-blocking per contracts/collector.md CLI contract
// ---------------------------------------------------------------------------

// TestCheckOrphanedExportIndex covers T043's orphaned v1 checkpoint warning
// contract: read-only detection of the Drive-era export-index.json, warning
// only when present with a manual removal hint, nothing auto-deleted, and
// zero output when the file is absent.
func TestCheckOrphanedExportIndex(t *testing.T) {
	tests := []struct {
		name          string
		file          bool // create export-index.json in the config dir
		wantWarnCount int
		wantContains  []string
	}{
		{
			name:          "absent file is silent",
			wantWarnCount: 0,
		},
		{
			name:          "present file warns with manual removal hint",
			file:          true,
			wantWarnCount: 1,
			wantContains:  []string{"Orphaned v1 export-index.json", "Run: rm"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "export-index.json")
			if tt.file {
				if err := os.WriteFile(path, []byte(`{"C123":"drive-folder-id"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}

			var buf bytes.Buffer
			d := newDoctor(&buf)
			d.checkOrphanedExportIndex(dir)
			out := buf.String()

			if d.warnCount != tt.wantWarnCount {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			if !tt.file && strings.Contains(out, "export-index") {
				t.Errorf("unexpected warning with no orphan present\noutput: %s", out)
			}
			// Read-only contract: detection never deletes the artifact.
			if tt.file {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("checkOrphanedExportIndex() deleted %q (must be read-only): %v", path, err)
				}
			}
		})
	}
}

// TestCheckOrphanedSkipsTraversalConfigDir pins the boundary consistency the
// code review asked for (SC-004): both orphan checks warn and skip when the
// --config value contains ".." traversal segments instead of stat-ing files
// outside the intended root — the same rule the collector's loaders
// (NewFileStateStore, LoadCollectionScope) and the collect command's raw tree
// emitter enforce, so doctor never reports on paths collect would refuse.
// Warnings only, per the doctor non-blocking contract; the secret-store half
// of the Drive check is unaffected because it does not live under --config.
func TestCheckOrphanedSkipsTraversalConfigDir(t *testing.T) {
	tests := []struct {
		name string
		run  func(d *doctor)
	}{
		{
			name: "drive credentials",
			run: func(d *doctor) {
				d.checkOrphanedDriveCredentials("../outside", newFakeSecretStore())
			},
		},
		{
			name: "export index",
			run: func(d *doctor) {
				d.checkOrphanedExportIndex("../outside")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			d := newDoctor(&buf)
			tt.run(d)
			out := buf.String()

			if d.warnCount != 1 {
				t.Errorf("warnCount = %d, want 1 (the traversal skip warning)\noutput: %s", d.warnCount, out)
			}
			for _, sub := range []string{"traversal segments", "skipped", `Use a --config directory without ".." segments`} {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			// The skip must not have stat'd anything outside the root: no
			// orphan verdict of either kind appears.
			for _, banned := range []string{"Orphaned Drive file", "export-index.json present"} {
				if strings.Contains(out, banned) {
					t.Errorf("output reports %q despite the traversal skip: doctor stat'd outside the intended root\noutput: %s", banned, out)
				}
			}
		})
	}
}

// TestCheckCollectorState covers T043's collector checkpoint health note: a
// missing file is the healthy first-run state, a loadable file passes with
// its conversation count, and corrupt files are detected through the same
// FileStateStore.Load the collect command uses. Every corrupt outcome is a
// warning — the note is non-blocking by the contracts/collector.md CLI
// contract, which the check's warn-only reporting enforces
// structurally — and the corrupt file is never deleted or repaired.
func TestCheckCollectorState(t *testing.T) {
	// validState is a real collector-state.json wire document (data-model.md):
	// two conversation checkpoints, one with an open thread, plus the
	// reserved users map.
	const validState = `{"C123ABCDE01":{"last_seen_ts":"1712150400.000100","threads":{"1712150400.000200":"1712150500.000300"}},"D234ABCDE02":{"last_seen_ts":"1712150400.000400"},"users":{"U123ABCDE01":1712150400}}`

	tests := []struct {
		name         string
		stateJSON    string // content written to collector-state.json; empty means absent
		wantPass     int
		wantWarn     int
		wantContains []string
	}{
		{
			name:         "missing file is the healthy first-run state",
			wantPass:     1,
			wantContains: []string{"no checkpoint yet"},
		},
		{
			name:         "valid state passes with conversation count",
			stateJSON:    validState,
			wantPass:     1,
			wantContains: []string{"2 conversation checkpoint(s)"},
		},
		{
			name:         "valid empty state object passes",
			stateJSON:    "{}",
			wantPass:     1,
			wantContains: []string{"0 conversation checkpoint(s)"},
		},
		{
			name:         "malformed JSON is a non-blocking warning",
			stateJSON:    "bad{json",
			wantWarn:     1,
			wantContains: []string{"corrupt or unreadable", "collect will fail fast"},
		},
		{
			name:         "non-object top level is a non-blocking warning",
			stateJSON:    "[]",
			wantWarn:     1,
			wantContains: []string{"corrupt or unreadable"},
		},
		{
			name:         "invalid conversation key is a non-blocking warning",
			stateJSON:    `{"not-a-conversation-id":{}}`,
			wantWarn:     1,
			wantContains: []string{"corrupt or unreadable"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "collector-state.json")
			if tt.stateJSON != "" {
				if err := os.WriteFile(path, []byte(tt.stateJSON), 0600); err != nil {
					t.Fatal(err)
				}
			}

			var buf bytes.Buffer
			d := newDoctor(&buf)
			d.checkCollectorState(dir)
			out := buf.String()

			if d.passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", d.passCount, tt.wantPass, out)
			}
			if d.warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", d.warnCount, tt.wantWarn, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			if tt.stateJSON != "" {
				// Corrupt-state detection names the file path (the
				// StateStore fail-fast contract) and never deletes or
				// rewrites it.
				if !strings.Contains(out, "collector-state.json") {
					t.Errorf("output does not name the state file\noutput: %s", out)
				}
				got, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("os.ReadFile(collector-state.json) error: %v", err)
				}
				if string(got) != tt.stateJSON {
					t.Errorf("checkCollectorState() modified the state file (must be read-only): got %q, want %q", got, tt.stateJSON)
				}
			}
		})
	}
}

// TestCheckCollectorState_TraversalConfigDir covers the non-blocking path for
// a --config value NewFileStateStore rejects: doctor warns — never fails —
// and points at the --config flag, mirroring collect's refusal to derive a
// state path outside the intended root.
func TestCheckCollectorState_TraversalConfigDir(t *testing.T) {
	// Built by concatenation, not filepath.Join: Join would Clean away the
	// ".." segment before NewFileStateStore's traversal guard could see it.
	dir := strings.Join([]string{t.TempDir(), "sub", "..", "escape"}, string(filepath.Separator))

	var buf bytes.Buffer
	d := newDoctor(&buf)
	d.checkCollectorState(dir)
	out := buf.String()

	if d.warnCount != 1 || d.passCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1\noutput: %s", d.passCount, d.warnCount, out)
	}
	for _, sub := range []string{"collector-state.json", "traversal", `--config`} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}

// ---------------------------------------------------------------------------
// T020 (specs/007-v2-cli-roles): US1 Ctrl-C classification and idempotent
// re-run byte-equality — unit level; the command-path cases in T009-T012
// stay the end-to-end contract that turns green when the T021 runInit
// wiring lands
// ---------------------------------------------------------------------------

// TestInitPromptError_MatchesHuhAbortViaErrorsIs covers T020's Ctrl-C
// contract (spec Edge Case 9, contracts/cli.md §1.3 and §1.8) at the unit
// level: initPromptError MUST recognize a huh user abort through the
// errors.Is chain — huh's form.Run returns ErrUserAborted raw, and the
// wraps it travels through must not hide it — and render it as the clean
// "canceled, nothing written" error the command returns for exit code 1,
// while a non-abort huh failure keeps the T019 stage context without the
// abort clause.
func TestInitPromptError_MatchesHuhAbortViaErrorsIs(t *testing.T) {
	tests := []struct {
		// name identifies the case in test output.
		name string
		// stage is the initInteractive stage label under test.
		stage string
		// err is the huh form error initPromptError classifies.
		err error
		// wantAbort selects the expected branch: true for the Edge Case 9
		// abort clause, false for the plain stage wrap.
		wantAbort bool
	}{
		{
			name:      "raw huh abort at role selection",
			stage:     "role selection",
			err:       huh.ErrUserAborted,
			wantAbort: true,
		},
		{
			name:      "wrapped huh abort at collector fields",
			stage:     "collector fields",
			err:       fmt.Errorf("form run: %w", huh.ErrUserAborted),
			wantAbort: true,
		},
		{
			name:  "non-abort huh failure keeps stage context",
			stage: "server fields",
			err:   fmt.Errorf("terminal setup failed"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := initPromptError(tt.stage, tt.err)
			if got == nil {
				t.Fatal("initPromptError returned nil for a non-nil error")
			}
			// The abort sentinel MUST stay reachable through the wrap so
			// the command boundary (and any further wrapping there) can
			// still match huh.ErrUserAborted via errors.Is.
			if isAbort := errors.Is(got, huh.ErrUserAborted); isAbort != tt.wantAbort {
				t.Errorf("errors.Is(got, huh.ErrUserAborted) = %v, want %v (got: %v)", isAbort, tt.wantAbort, got)
			}
			// Both branches name the stage so the operator can tell which
			// form they escaped.
			if !strings.Contains(got.Error(), tt.stage) {
				t.Errorf("initPromptError error = %q, want it to name the stage %q", got.Error(), tt.stage)
			}
			if tt.wantAbort && !strings.Contains(got.Error(), "no settings were written") {
				t.Errorf("abort error = %q, want the Edge Case 9 no-write clause", got.Error())
			}
			if !tt.wantAbort && strings.Contains(got.Error(), "no settings were written") {
				t.Errorf("non-abort error = %q, must not claim the abort no-write clause", got.Error())
			}
			// The original error stays in the chain (CS-006: %w wraps).
			if !strings.Contains(got.Error(), tt.err.Error()) {
				t.Errorf("initPromptError error = %q, want it to carry the original %q", got.Error(), tt.err.Error())
			}
		})
	}
}

// TestInitChain_IdenticalReRunValuesRenderByteEqualFile covers T020's
// idempotency invariant (FR-005, contracts/cli.md §1.5: "Re-running for
// the same role with identical values is a logical no-op (byte-equal when
// formatting stable)"): the chain the T021 runInit wiring will drive —
// LoadSettings → buildCollectorConfig/buildServerConfig → mergeSettings →
// atomicWriteSettings — MUST be a fixed point. A re-run that supplies the
// same values (explicitly, or by omitting every flag so the builders fall
// back to the file the previous run wrote) rebuilds the same merged
// Settings and re-renders byte-equal settings.json bytes through the
// single stable two-space MarshalIndent rendering.
//
// The huh forms never run here — the cases exercise the deterministic
// merge/render chain directly, the same level TestBuild*/TestMerge*/
// TestAtomicWrite* pin — because a huh form cannot run headlessly under
// go test (T019's seam rationale).
func TestInitChain_IdenticalReRunValuesRenderByteEqualFile(t *testing.T) {
	// runInitChain simulates one non-interactive init invocation for role
	// at settingsPath with flags — exactly the builder → merge → atomic
	// write sequence T021's runInit wires, seeded by LoadSettings the way
	// the orchestration loads before branching.
	runInitChain := func(t *testing.T, settingsPath, role string, flags initFlags) {
		t.Helper()
		result, err := config.LoadSettings(settingsPath)
		if err != nil {
			t.Fatalf("LoadSettings(%s) failed: %v", settingsPath, err)
		}
		var merged *config.Settings
		switch role {
		case "collector":
			var built *config.CollectorConfig
			built, err = buildCollectorConfig(flags, result.Settings)
			if err != nil {
				t.Fatalf("buildCollectorConfig failed: %v", err)
			}
			merged, err = mergeSettings(result.Settings, role, built)
		case "server":
			var built *config.ServerConfig
			built, err = buildServerConfig(flags, result.Settings)
			if err != nil {
				t.Fatalf("buildServerConfig failed: %v", err)
			}
			merged, err = mergeSettings(result.Settings, role, built)
		default:
			t.Fatalf("unknown role %q", role)
		}
		if err != nil {
			t.Fatalf("mergeSettings(%s) failed: %v", role, err)
		}
		if err := atomicWriteSettings(settingsPath, merged); err != nil {
			t.Fatalf("atomicWriteSettings(%s) failed: %v", settingsPath, err)
		}
	}
	readSettings := func(t *testing.T, path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("os.ReadFile(%s) failed: %v", path, err)
		}
		return data
	}

	t.Run("identical explicit collector flags re-render byte-equal", func(t *testing.T) {
		dir := t.TempDir()
		settingsPath := filepath.Join(dir, "settings.json")
		flags := initFlags{
			Role:           "collector",
			IngestEndpoint: "https://ingest.example.invalid",
			SSHTarget:      "jay@lap1:2222",
			StateDir:       filepath.Join(dir, "state"),
		}
		runInitChain(t, settingsPath, "collector", flags)
		first := readSettings(t, settingsPath)
		runInitChain(t, settingsPath, "collector", flags)
		second := readSettings(t, settingsPath)
		if !bytes.Equal(first, second) {
			t.Errorf("identical collector re-run changed settings.json bytes (FR-005 byte-equality):\nfirst:  %s\nsecond: %s", first, second)
		}
	})

	t.Run("omitted collector flags keep existing values byte-equal", func(t *testing.T) {
		dir := t.TempDir()
		settingsPath := filepath.Join(dir, "settings.json")
		seed := initFlags{
			Role:           "collector",
			IngestEndpoint: "https://ingest.example.invalid",
			SSHTarget:      "archive-1.example.com",
			StateDir:       filepath.Join(dir, "state"),
		}
		runInitChain(t, settingsPath, "collector", seed)
		first := readSettings(t, settingsPath)
		// The re-run carries only the role: every field flag is omitted,
		// so the builders fall back to the values the seed run wrote —
		// the contracts/cli.md §1.4 keep semantics. The seed values are
		// non-default so a silent fallback to the §1.2 fresh-run defaults
		// fails the value checks below instead of passing by coincidence.
		runInitChain(t, settingsPath, "collector", initFlags{Role: "collector"})
		second := readSettings(t, settingsPath)
		if !bytes.Equal(first, second) {
			t.Errorf("keep-everything collector re-run changed settings.json bytes (FR-005 byte-equality):\nfirst:  %s\nsecond: %s", first, second)
		}
		result, err := config.LoadSettings(settingsPath)
		if err != nil {
			t.Fatalf("LoadSettings round-trip after the re-run failed: %v", err)
		}
		if result.Collector == nil {
			t.Fatal("round-tripped settings have no collector section after the re-run")
		}
		if got := result.Collector.IngestEndpoint; got != seed.IngestEndpoint {
			t.Errorf("collector.ingestEndpoint = %q after the omitted-flag re-run, want the kept value %q", got, seed.IngestEndpoint)
		}
		if got := result.Collector.SSHTarget; got != seed.SSHTarget {
			t.Errorf("collector.sshTarget = %q after the omitted-flag re-run, want the kept value %q", got, seed.SSHTarget)
		}
		if got := result.Collector.StateDir; got != seed.StateDir {
			t.Errorf("collector.stateDir = %q after the omitted-flag re-run, want the kept value %q", got, seed.StateDir)
		}
	})

	t.Run("server add then identical server re-run renders byte-equal", func(t *testing.T) {
		dir := t.TempDir()
		settingsPath := filepath.Join(dir, "settings.json")
		collectorFlags := initFlags{
			Role:           "collector",
			IngestEndpoint: "https://ingest.example.invalid",
			SSHTarget:      "lap1",
			StateDir:       filepath.Join(dir, "state"),
		}
		serverFlags := initFlags{
			Role:            "server",
			DataDir:         filepath.Join(dir, "data"),
			IngestBind:      "localhost:8765",
			MCPAccessConfig: filepath.Join(dir, "mcp.json"),
		}
		runInitChain(t, settingsPath, "collector", collectorFlags)
		runInitChain(t, settingsPath, "server", serverFlags)
		dual := readSettings(t, settingsPath)
		runInitChain(t, settingsPath, "server", serverFlags)
		after := readSettings(t, settingsPath)
		if !bytes.Equal(dual, after) {
			t.Errorf("identical server re-run changed the dual-role settings.json bytes (FR-005 byte-equality):\nbefore: %s\nafter:  %s", dual, after)
		}
		// The dual-role file still round-trips and validates with both
		// sections (FR-004: the re-run overwrote only the server section).
		result, err := config.LoadSettings(settingsPath)
		if err != nil {
			t.Fatalf("LoadSettings round-trip after the server re-run failed: %v", err)
		}
		if err := result.Settings.Validate(); err != nil {
			t.Errorf("dual-role settings failed Settings.Validate after the re-run: %v", err)
		}
		if result.Collector == nil || result.Server == nil {
			t.Errorf("dual-role settings lost a section across the server re-run (FR-004): collector=%v server=%v\n%s",
				result.Collector != nil, result.Server != nil, after)
		}
	})
}

// TestInitCmd_LongDocumentsRoleProvisioning covers T020's initCmd.Long
// contract: the help text MUST document the role flags, the per-role
// interactive prompts with their Ctrl-C behavior, the merge semantics with
// byte-equal idempotent re-runs, and validation through pkg/config's
// reused validators (HTTPS, allow-list, loopback, ".." traversal) — the
// operator-facing half of FR-001..FR-006 that quickstart §1-2 walks
// through.
func TestInitCmd_LongDocumentsRoleProvisioning(t *testing.T) {
	for _, want := range []string{
		// Role flags (FR-001, contracts/cli.md §1.2 flag table).
		"--role", "--slack-workspace-url", "--ingest-endpoint", "--ssh-target",
		"--state-dir", "--data-dir", "--ingest-bind", "--mcp-config",
		// Per-role prompts and Ctrl-C (spec Edge Case 9, §1.3).
		"collector", "server", "Ctrl-C",
		// Merge and idempotency (FR-004/FR-005, §1.5).
		"byte-equal",
		// Validation via the reused pkg/config validators (FR-006, §1.6).
		"Settings.Validate", "HTTPS", "allow-list", "loopback", `".."`,
		// The atomic 0600 write (§1.7).
		"0600",
	} {
		if !strings.Contains(initCmd.Long, want) {
			t.Errorf("initCmd.Long does not document %q — T020 requires the flag/prompt/merge/validation surface in the command help:\n%s", want, initCmd.Long)
		}
	}
}

// TestSetupBrowserCmd_RetainedAndDocumented is the FR-017 smoke assertion
// (T049): setup-browser stays in the command set unchanged — it is the M1
// Chrome-profile bootstrap doctor's token check hints at — registered on
// rootCmd, with a Short that still names the dedicated profile so operators
// can tell it apart from their everyday browser.
func TestSetupBrowserCmd_RetainedAndDocumented(t *testing.T) {
	if setupBrowserCmd == nil {
		t.Fatal("setupBrowserCmd must exist (FR-017: setup-browser stays)")
	}
	registered := false
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "setup-browser" {
			registered = true
			break
		}
	}
	if !registered {
		t.Error("setup-browser must be registered on rootCmd (rootCmd.AddCommand(setupBrowserCmd))")
	}
	if !strings.Contains(setupBrowserCmd.Short, "chrome-data") {
		t.Errorf("setupBrowserCmd.Short must reference the dedicated ~/.get-out/chrome-data profile, got %q", setupBrowserCmd.Short)
	}
	if !strings.Contains(setupBrowserCmd.Long, "5-step") {
		t.Error("setupBrowserCmd.Long must still describe the 5-step wizard")
	}
}

// TestCollectorOllama_EnablesClassifier pins collect-push-required FR-008:
// init --role collector leaves ollama enabled — an absent section becomes
// one with the default endpoint and model, a disabled one is enabled with
// its endpoint and model kept (without writing through the caller's
// struct), and an enabled one is returned as is so re-runs stay
// byte-equal.
func TestCollectorOllama_EnablesClassifier(t *testing.T) {
	t.Run("absent section gets defaults", func(t *testing.T) {
		got := collectorOllama(nil)
		want := config.OllamaConfig{Enabled: true, Endpoint: config.DefaultOllamaEndpoint, Model: config.DefaultOllamaModel}
		if got == nil || *got != want {
			t.Errorf("collectorOllama(nil) = %+v, want %+v", got, want)
		}
	})
	t.Run("disabled section is enabled and keeps its endpoint", func(t *testing.T) {
		existing := &config.OllamaConfig{Enabled: false, Endpoint: "http://gpu:11434"}
		got := collectorOllama(existing)
		if got == nil || !got.Enabled || got.Endpoint != "http://gpu:11434" || got.Model != "" {
			t.Errorf("collectorOllama(disabled) = %+v, want enabled with endpoint kept and model untouched", got)
		}
		if existing.Enabled {
			t.Error("collectorOllama wrote through the caller's section, want a copy")
		}
	})
	t.Run("enabled section is returned as is", func(t *testing.T) {
		existing := &config.OllamaConfig{Enabled: true, Model: "custom"}
		if got := collectorOllama(existing); got != existing {
			t.Errorf("collectorOllama(enabled) = %p, want the same pointer %p", got, existing)
		}
	})
}

// TestCheckChatClassifier covers doctor's openai backend rows (#268): a
// missing key fails without a request, a served model passes, and an
// unserved model fails. The key value never appears in the output.
func TestCheckChatClassifier(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sekrit-value" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[{"id":"granite-guardian-3-3-8b"}]}`)) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)

	env := map[string]string{}
	origEnv, origClient := classifierGetenv, newChatClient
	classifierGetenv = func(k string) string { return env[k] }
	newChatClient = func(endpoint, model, key string) *ollama.ChatClient {
		return ollama.NewChatClient(endpoint, model, key, ollama.WithChatHTTPClient(srv.Client()))
	}
	t.Cleanup(func() { classifierGetenv, newChatClient = origEnv, origClient })

	run := func(model string) (*doctor, string) {
		var buf bytes.Buffer
		d := &doctor{w: &buf}
		d.checkChatClassifier(&config.OllamaConfig{Enabled: true, Backend: "openai", Endpoint: srv.URL + "/v1", Model: model})
		return d, buf.String()
	}

	if d, out := run(""); d.failCount != 1 || !strings.Contains(out, config.DefaultClassifierAPIKeyEnv) {
		t.Errorf("missing key: fails=%d out=%q", d.failCount, out)
	}
	env[config.DefaultClassifierAPIKeyEnv] = "sekrit-value"
	if d, out := run(""); d.failCount != 0 || d.passCount != 3 || strings.Contains(out, "sekrit") {
		t.Errorf("served model: passes=%d fails=%d out=%q", d.passCount, d.failCount, out)
	}
	if d, out := run("granite-guardian-4.1-8b"); d.failCount != 1 || strings.Contains(out, "sekrit") {
		t.Errorf("unserved model: fails=%d out=%q", d.failCount, out)
	}
}

// ---------------------------------------------------------------------------
// init prompt helpers and the data-dir diagnostic label
// ---------------------------------------------------------------------------

func TestValidateCollectorPromptValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, field, value string
		wantErr            string // substring; "" means the value is accepted
	}{
		{"empty keeps the current value", "ingestEndpoint", "", ""},
		{"https endpoint", "ingestEndpoint", "https://archive.example.com/ingest", ""},
		{"plain http endpoint", "ingestEndpoint", "http://archive.example.com/ingest", "collector.ingestEndpoint"},
		{"ssh target", "sshTarget", "archive-host", ""},
		{"ssh target that reads as an option", "sshTarget", "-oProxyCommand=true", "collector.sshTarget"},
		{"state dir", "stateDir", "/var/lib/get-out", ""},
		{"unknown field", "nope", "x", `unknown collector prompt field "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateCollectorPromptValue(tt.field, tt.value)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateCollectorPromptValue(%q, %q) = %v, want nil", tt.field, tt.value, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateCollectorPromptValue(%q, %q) = %v, want an error containing %q", tt.field, tt.value, err, tt.wantErr)
			}
		})
	}
}

func TestValidateServerPromptValue(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, field, value string
		wantErr            string // substring; "" means the value is accepted
	}{
		{"empty keeps the current value", "ingestBind", "", ""},
		// These two pass only because the probe carries a valid companion
		// bind: ServerConfig.Validate rejects an empty one.
		{"data dir alone", "dataDir", "/srv/get-out", ""},
		{"access config alone", "mcpAccessConfig", "/etc/get-out/mcp-access.json", ""},
		{"loopback bind", "ingestBind", "127.0.0.1:8765", ""},
		{"non-loopback bind", "ingestBind", "0.0.0.0:8765", "server.ingestBind"},
		{"unknown field", "nope", "x", `unknown server prompt field "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateServerPromptValue(tt.field, tt.value)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateServerPromptValue(%q, %q) = %v, want nil", tt.field, tt.value, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateServerPromptValue(%q, %q) = %v, want an error containing %q", tt.field, tt.value, err, tt.wantErr)
			}
		})
	}
}

func TestPromptRolePreselect(t *testing.T) {
	t.Parallel()
	collector, server := &config.CollectorConfig{}, &config.ServerConfig{}
	tests := []struct {
		name     string
		role     string
		existing *config.Settings
		want     string
	}{
		{"flag wins over the existing role", initRoleServer, &config.Settings{Collector: collector}, initRoleServer},
		{"unknown flag falls back to the existing role", "nope", &config.Settings{Server: server}, initRoleServer},
		{"existing collector", "", &config.Settings{Collector: collector}, initRoleCollector},
		{"dual-role host prefers collector", "", &config.Settings{Collector: collector, Server: server}, initRoleCollector},
		{"settings without a role", "", &config.Settings{}, ""},
		{"fresh host", "", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := promptRolePreselect(tt.role, tt.existing); got != tt.want {
				t.Errorf("promptRolePreselect(%q, %+v) = %q, want %q", tt.role, tt.existing, got, tt.want)
			}
		})
	}
}

func TestFileTypeLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode os.FileMode
		want string
	}{
		{os.ModeSocket | 0o600, "socket"},
		{os.ModeNamedPipe | 0o600, "named pipe"},
		{os.ModeSymlink | 0o777, "symlink"},
		{0o600, "regular file"},
	}
	for _, tt := range tests {
		if got := fileTypeLabel(tt.mode); got != tt.want {
			t.Errorf("fileTypeLabel(%v) = %q, want %q", tt.mode, got, tt.want)
		}
	}
}
