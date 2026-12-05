package cli

import (
	"encoding/json"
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

	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/secrets"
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
		var p, w, f int
		checkConfigDir(filepath.Join(t.TempDir(), "nonexistent"), secrets.BackendFile, &p, &w, &f)
		if f != 1 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=0 fail=1", p, w, f)
		}
	})

	t.Run("path is a file increments failCount", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		filePath := filepath.Join(dir, "notadir")
		if err := os.WriteFile(filePath, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConfigDir(filePath, secrets.BackendFile, &p, &w, &f)
		if f != 1 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=0 fail=1", p, w, f)
		}
	})

	t.Run("valid dir with mode 0700 increments passCount only", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConfigDir(dir, secrets.BackendFile, &p, &w, &f)
		if p != 1 || w != 0 || f != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=0 fail=0", p, w, f)
		}
	})

	t.Run("valid dir with broad permissions increments pass and warn", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0755); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConfigDir(dir, secrets.BackendFile, &p, &w, &f)
		if p != 1 || w != 1 || f != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=1 fail=0", p, w, f)
		}
	})

	t.Run("BackendKeychain: pass message contains backend name", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConfigDir(dir, secrets.BackendKeychain, &p, &w, &f)
		if p != 1 || w != 0 || f != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1 warn=0 fail=0", p, w, f)
		}
		// The backend string should be "OS keychain" for BackendKeychain.
		if secrets.BackendKeychain.String() != "OS keychain" {
			t.Errorf("BackendKeychain.String() = %q, want %q", secrets.BackendKeychain.String(), "OS keychain")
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
		var p, w, f int
		checkConversations(t.TempDir(), &p, &w, &f)
		if f != 1 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want fail=1", p, w, f)
		}
	})

	t.Run("corrupt JSON: failCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte("bad{json"), 0644); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConversations(dir, &p, &w, &f)
		if f != 1 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want fail=1", p, w, f)
		}
	})

	t.Run("empty conversations array: warnCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte(`{"conversations":[]}`), 0644); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConversations(dir, &p, &w, &f)
		if w != 1 || f != 0 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", p, w, f)
		}
	})

	t.Run("valid conversations: passCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		content := `{"conversations":[{"id":"C123ABCDEFG","name":"general","type":"channel","mode":"browser","export":true}]}`
		if err := os.WriteFile(filepath.Join(dir, "conversations.json"), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkConversations(dir, &p, &w, &f)
		if p != 1 || w != 0 || f != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1", p, w, f)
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
		var p, w, f int
		checkPeople(t.TempDir(), &p, &w, &f)
		if w != 1 || f != 0 || p != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", p, w, f)
		}
	})

	t.Run("present file: passCount++", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "people.json"), []byte(`{}`), 0644); err != nil {
			t.Fatal(err)
		}
		var p, w, f int
		checkPeople(dir, &p, &w, &f)
		if p != 1 || w != 0 || f != 0 {
			t.Errorf("got pass=%d warn=%d fail=%d, want pass=1", p, w, f)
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
	// Port 0 or an invalid port — chrome.Connect will fail, checkSlackTab
	// should increment warnCount and return without panicking.
	var p, w, f int
	// Use a high port that is almost certainly not listening
	checkSlackTab(19999, &p, &w, &f, "https://app.slack.com")
	if w != 1 {
		t.Errorf("got pass=%d warn=%d fail=%d, want warn=1", p, w, f)
	}
	if p != 0 || f != 0 {
		t.Errorf("expected no pass/fail on connection error, got pass=%d fail=%d", p, f)
	}
}

func TestCheckSlackTab_DifferentInvalidPorts(t *testing.T) {
	// Multiple invalid ports to ensure checkSlackTab handles them consistently.
	for _, port := range []int{19998, 19997, 19996} {
		var p, w, f int
		checkSlackTab(port, &p, &w, &f, "https://app.slack.com")
		if w != 1 {
			t.Errorf("port %d: got warn=%d, want 1", port, w)
		}
		if p != 0 || f != 0 {
			t.Errorf("port %d: got pass=%d fail=%d, want 0", port, p, f)
		}
	}
}

// ---------------------------------------------------------------------------
// T036: evalSlackTargets tests (extracted from checkSlackTab for testability)
// ---------------------------------------------------------------------------

func TestEvalSlackTargets_NoTargets(t *testing.T) {
	var p, w int
	evalSlackTargets(nil, &p, &w, "https://app.slack.com")
	if w != 1 || p != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1", p, w)
	}
}

func TestEvalSlackTargets_NoSlackTabs(t *testing.T) {
	targets := []chrome.TargetInfo{
		{URL: "https://www.google.com", Type: "page", Title: "Google"},
		{URL: "https://github.com", Type: "page", Title: "GitHub"},
	}
	var p, w int
	evalSlackTargets(targets, &p, &w, "https://app.slack.com")
	if w != 1 || p != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1", p, w)
	}
}

func TestEvalSlackTargets_OneSlackTab(t *testing.T) {
	targets := []chrome.TargetInfo{
		{URL: "https://www.google.com", Type: "page", Title: "Google"},
		{URL: "https://app.slack.com/client/T123/C456", Type: "page", Title: "Slack"},
	}
	var p, w int
	evalSlackTargets(targets, &p, &w, "https://app.slack.com")
	if p != 1 || w != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=1 warn=0", p, w)
	}
}

func TestEvalSlackTargets_MultipleSlackTabs(t *testing.T) {
	targets := []chrome.TargetInfo{
		{URL: "https://app.slack.com/client/T123/C456", Type: "page", Title: "Slack 1"},
		{URL: "https://myworkspace.slack.com/messages", Type: "page", Title: "Slack 2"},
	}
	var p, w int
	evalSlackTargets(targets, &p, &w, "https://app.slack.com")
	if p != 1 || w != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=1 warn=0", p, w)
	}
}

func TestCheckChrome_NotListening(t *testing.T) {
	// checkChrome with a port that's not listening — should fail
	var p, w, f int
	ok := checkChrome(19999, &p, &w, &f)
	if ok {
		t.Error("checkChrome on invalid port should return false")
	}
	if f != 1 {
		t.Errorf("got fail=%d, want 1", f)
	}
	if p != 0 {
		t.Errorf("got pass=%d, want 0", p)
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
	srv := ollamaMockServer(t, []string{"granite-guardian:8b", "llama3:latest"})
	defer srv.Close()

	// checkOllama creates its own client internally, but we need to test
	// with our mock server. Since checkOllama uses ollama.NewClient which
	// uses the default HTTP client, we test by calling checkOllama with
	// the mock server's URL as the endpoint.
	var p, w, f int
	checkOllama(srv.URL, "granite-guardian:8b", &p, &w, &f)
	if p != 2 {
		t.Errorf("got pass=%d, want 2 (Ollama OK + model OK)", p)
	}
	if f != 0 {
		t.Errorf("got fail=%d, want 0", f)
	}
	if w != 0 {
		t.Errorf("got warn=%d, want 0", w)
	}
}

func TestCheckOllama_Unreachable(t *testing.T) {
	t.Parallel()
	// Use an endpoint that will refuse connections.
	var p, w, f int
	checkOllama("http://127.0.0.1:1", "granite-guardian:8b", &p, &w, &f)
	if f != 1 {
		t.Errorf("got fail=%d, want 1 (Ollama unreachable)", f)
	}
	if p != 0 {
		t.Errorf("got pass=%d, want 0 (should not pass when unreachable)", p)
	}
}

func TestCheckOllama_ModelMissing(t *testing.T) {
	t.Parallel()
	// Server is reachable but the requested model is not in the tags list.
	srv := ollamaMockServer(t, []string{"llama3:latest", "codellama:7b"})
	defer srv.Close()

	var p, w, f int
	checkOllama(srv.URL, "granite-guardian:8b", &p, &w, &f)
	if p != 1 {
		t.Errorf("got pass=%d, want 1 (Ollama OK)", p)
	}
	if f != 1 {
		t.Errorf("got fail=%d, want 1 (model missing)", f)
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

// captureStdout runs fn with os.Stdout redirected to a pipe and returns
// everything fn wrote. Tests using it MUST NOT call t.Parallel: the os.Stdout
// swap is race-free only because sequential tests never run concurrently
// with parallel tests (or with each other).
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	fn()
	os.Stdout = orig
	w.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("io.ReadAll(captured output) error: %v", err)
	}
	r.Close()
	return string(data)
}

// TestCheckOrphanedDriveCredentials covers the #19 Phase 0 orphan-warning
// contract extracted from runDoctor: warn output on stdout plus warnCount
// increments, warnings only (never failures), nothing auto-deleted.
func TestCheckOrphanedDriveCredentials(t *testing.T) {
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

			var warnCount int
			out := captureStdout(t, func() {
				checkOrphanedDriveCredentials(dir, store, &warnCount)
			})

			if warnCount != tt.wantWarnCount {
				t.Errorf("warnCount = %d, want %d\noutput: %s", warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\noutput: %s", sub, out)
				}
			}
			if warnCount == 0 && strings.Contains(out, "Orphaned") {
				t.Errorf("unexpected orphan warning with no orphans\noutput: %s", out)
			}
		})
	}
}

// TestCheckLegacyService covers the #19 stranded-v1-service warning contract:
// read-only detection of the v1 hourly scheduler artifacts with manual
// removal hints, warnings only (never failures), nothing auto-deleted.
func TestCheckLegacyService(t *testing.T) {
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

			var warnCount int
			out := captureStdout(t, func() {
				checkLegacyService(home, tt.goos, &warnCount)
			})

			if warnCount != tt.wantWarnCount {
				t.Errorf("checkLegacyService() warnCount = %d, want %d\noutput: %s", warnCount, tt.wantWarnCount, out)
			}
			for _, sub := range tt.wantContains {
				if !strings.Contains(out, sub) {
					t.Errorf("checkLegacyService() output missing %q\noutput: %s", sub, out)
				}
			}
			if warnCount == 0 && strings.Contains(out, "Legacy v1") {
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

// TestRunInit_Phase0ScaffoldsConfigDir covers runInit end-to-end in a
// hermetic environment: temp HOME (so the ~/.config/get-out migration path is
// skipped), temp config dir, non-interactive mode, and a file-backed secret
// store. Verifies the Phase 0 contract: starter files scaffolded, no orphaned
// Drive credentials created or auto-deleted.
func TestRunInit_Phase0ScaffoldsConfigDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	dir := filepath.Join(t.TempDir(), "get-out")
	withConfigDir(t, dir)

	origNonInteractive := initNonInteractive
	initNonInteractive = true
	t.Cleanup(func() { initNonInteractive = origNonInteractive })

	origStore, origBackend := secretStore, secretBackend
	secretStore = &secrets.FileStore{ConfigDir: dir}
	secretBackend = secrets.BackendFile
	t.Cleanup(func() { secretStore, secretBackend = origStore, origBackend })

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

// TestCheckChrome_Reachable covers checkChrome's passing path: a live HTTP
// server on 127.0.0.1 counts as a reachable Chrome debug port.
func TestCheckChrome_Reachable(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"Browser": "HeadlessChrome/1.0"}`)
	}))
	defer srv.Close()

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	var p, w, f int
	ok := checkChrome(port, &p, &w, &f)

	if !ok {
		t.Error("checkChrome() = false, want true (server is listening)")
	}
	if p != 1 {
		t.Errorf("pass = %d, want 1", p)
	}
	if f != 0 {
		t.Errorf("fail = %d, want 0", f)
	}
	if w != 0 {
		t.Errorf("warn = %d, want 0", w)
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

			var warnCount int
			out := captureStdout(t, func() {
				checkOrphanedExportIndex(dir, &warnCount)
			})

			if warnCount != tt.wantWarnCount {
				t.Errorf("warnCount = %d, want %d\noutput: %s", warnCount, tt.wantWarnCount, out)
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
		run  func(warn_ *int)
	}{
		{
			name: "drive credentials",
			run: func(warn_ *int) {
				checkOrphanedDriveCredentials("../outside", newFakeSecretStore(), warn_)
			},
		},
		{
			name: "export index",
			run: func(warn_ *int) {
				checkOrphanedExportIndex("../outside", warn_)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warnCount int
			out := captureStdout(t, func() {
				tt.run(&warnCount)
			})

			if warnCount != 1 {
				t.Errorf("warnCount = %d, want 1 (the traversal skip warning)\noutput: %s", warnCount, out)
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
// contract, which the function's (pass_, warn_)-only signature enforces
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

			var passCount, warnCount int
			out := captureStdout(t, func() {
				checkCollectorState(dir, &passCount, &warnCount)
			})

			if passCount != tt.wantPass {
				t.Errorf("passCount = %d, want %d\noutput: %s", passCount, tt.wantPass, out)
			}
			if warnCount != tt.wantWarn {
				t.Errorf("warnCount = %d, want %d\noutput: %s", warnCount, tt.wantWarn, out)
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

	var passCount, warnCount int
	out := captureStdout(t, func() {
		checkCollectorState(dir, &passCount, &warnCount)
	})

	if warnCount != 1 || passCount != 0 {
		t.Errorf("got pass=%d warn=%d, want pass=0 warn=1\noutput: %s", passCount, warnCount, out)
	}
	for _, sub := range []string{"collector-state.json", "traversal", `--config`} {
		if !strings.Contains(out, sub) {
			t.Errorf("output missing %q\noutput: %s", sub, out)
		}
	}
}
