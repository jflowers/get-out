package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// wantNoStateLine is the deterministic first-run status line required by the
// 006 CLI contract: a missing collector-state.json is the healthy pre-collect
// state, not an error (status is non-blocking; collect is the hard gate).
const wantNoStateLine = "checkpoint: no state yet (first get-out collect creates collector-state.json)"

// withConfigDir points the package-level configDir at dir for the duration of
// the test and restores the original value afterwards. Tests using it MUST NOT
// call t.Parallel (sequential tests never run concurrently with other tests).
func withConfigDir(t *testing.T, dir string) {
	t.Helper()
	orig := configDir
	configDir = dir
	t.Cleanup(func() { configDir = orig })
}

// dirEntryNames returns the sorted names of dir's direct children. Used to
// prove statusCore performs zero filesystem writes.
func dirEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) error: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// writeStateFile writes content to <dir>/collector-state.json and returns the
// path, failing the test on I/O error.
func writeStateFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "collector-state.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("os.WriteFile(collector-state.json) error: %v", err)
	}
	return path
}

// TestStatusCore_NoStateYet verifies the first-run contract: with an existing
// config directory and no state file, statusCore writes exactly the no-state
// line and nothing else, with zero filesystem writes.
func TestStatusCore_NoStateYet(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf)

	want := wantNoStateLine + "\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}

	// Zero filesystem writes: the config directory contents MUST be unchanged.
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
}

// TestStatusCore_CheckpointSummary verifies the T044 summary contract: a
// loadable state file renders a count line plus one last_seen line per
// conversation, sorted by conversation ID (deterministic output), with zero
// filesystem writes and the state file untouched.
func TestStatusCore_CheckpointSummary(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	// D* is written first to prove the per-conversation lines are sorted by
	// conversation ID, not file or map order.
	path := writeStateFile(t, dir, `{"D234ABCDE02":{"last_seen_ts":"1712150400.000400"},"C123ABCDE01":{"last_seen_ts":"1712150400.000100","threads":{"1712150400.000200":"1712150500.000300"}},"users":{"U123ABCDE01":1712150400}}`)

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf)

	want := "checkpoint: 2 conversation(s) tracked in collector-state.json\n" +
		"  C123ABCDE01 last_seen 1712150400.000100\n" +
		"  D234ABCDE02 last_seen 1712150400.000400\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}

	// Zero filesystem writes and the state file byte-identical.
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
	if got, err := os.ReadFile(path); err != nil || !strings.Contains(string(got), `"D234ABCDE02"`) {
		t.Errorf("statusCore() modified the state file: read err=%v", err)
	}
}

// TestStatusCore_EmptyStateObject verifies the distinction the summary draws
// between a missing state file (first run) and a present-but-empty one: an
// existing {} state file reports zero tracked conversations.
func TestStatusCore_EmptyStateObject(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeStateFile(t, dir, "{}")

	var buf bytes.Buffer
	statusCore(&buf)

	want := "checkpoint: 0 conversation(s) tracked in collector-state.json\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}
}

// TestStatusCore_CorruptState verifies the non-blocking corrupt-state
// contract: the warning line plus the underlying *StateError (which names the
// path) as an indented diagnostic — two lines total, exit path unchanged, and
// the corrupt file never deleted or repaired on the way out.
func TestStatusCore_CorruptState(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	path := writeStateFile(t, dir, "bad{json")

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf) // MUST NOT panic and MUST NOT return an error

	got := buf.String()
	if !strings.Contains(got, "checkpoint: collector-state.json is corrupt or unreadable — get-out collect will fail fast until it is repaired\n") {
		t.Errorf("statusCore() output missing corrupt-state warning line\ngot: %s", got)
	}
	if !strings.Contains(got, path) {
		t.Errorf("statusCore() output does not name the state file path %q\ngot: %s", path, got)
	}
	if lineCount(got) != 2 {
		t.Errorf("statusCore() wrote %d lines, want 2 (warning + underlying error)\ngot: %s", lineCount(got), got)
	}
	if got2, err := os.ReadFile(path); err != nil || string(got2) != "bad{json" {
		t.Errorf("statusCore() modified the corrupt state file (must be read-only): read err=%v", err)
	}
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
}

// TestStatusCore_TraversalConfigDir verifies the non-blocking path for a
// --config value NewFileStateStore rejects: the rejection is surfaced as the
// checkpoint diagnostic line (matching collect's refusal to derive a state
// path outside the intended root), never as a panic or error return.
func TestStatusCore_TraversalConfigDir(t *testing.T) {
	// Built by concatenation, not filepath.Join: Join would Clean away the
	// ".." segment before NewFileStateStore's traversal guard could see it.
	dir := strings.Join([]string{t.TempDir(), "sub", "..", "escape"}, string(filepath.Separator))
	withConfigDir(t, dir)

	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic and MUST NOT return an error

	got := buf.String()
	if !strings.Contains(got, "checkpoint: collector-state.json:") {
		t.Errorf("statusCore() output missing checkpoint diagnostic line\ngot: %s", got)
	}
	if !strings.Contains(got, "traversal") {
		t.Errorf("statusCore() output does not mention the traversal rejection\ngot: %s", got)
	}
}

// TestStatusCore_MissingConfigDirWrappedError verifies the degraded-mode
// contract carried over from DR-FR-009: a missing config directory reports
// the no-state line plus a warning line wrapped with "status context:", with
// no panic, no error return, and no filesystem writes (the directory is not
// created).
func TestStatusCore_MissingConfigDirWrappedError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	withConfigDir(t, missing)

	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic

	got := buf.String()
	if !strings.Contains(got, wantNoStateLine) {
		t.Errorf("statusCore() output missing no-state line %q\ngot: %s", wantNoStateLine, got)
	}
	if !strings.Contains(got, "configDir check: status context:") {
		t.Errorf("statusCore() output missing wrapped configDir error %q\ngot: %s",
			"configDir check: status context:", got)
	}
	// Degraded mode adds exactly one extra line beyond the no-state line.
	if lineCount(got) != 2 {
		t.Errorf("statusCore() wrote %d lines, want 2 (no-state + configDir warning)\ngot: %s", lineCount(got), got)
	}

	// Zero filesystem writes: nothing (not even the config dir) is created.
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("statusCore() created the missing config dir: stat err = %v, want IsNotExist", err)
	}
}

// TestRunStatus_ExitsZero verifies the exit-status contract for every status
// outcome: runStatus returns nil (exit 0) for the healthy no-state case and —
// the T044 non-blocking contract — for a corrupt state file, whose hard gate
// lives in collect.
func TestRunStatus_ExitsZero(t *testing.T) {
	t.Run("no state file", func(t *testing.T) {
		withConfigDir(t, t.TempDir())
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0)", err)
		}
	})
	t.Run("corrupt state file is non-blocking", func(t *testing.T) {
		dir := t.TempDir()
		withConfigDir(t, dir)
		writeStateFile(t, dir, "bad{json")
		if err := runStatus(statusCmd, nil); err != nil {
			t.Errorf("runStatus() error = %v, want nil (exit 0 per the 006 non-blocking contract)", err)
		}
	})
}

// TestStatus_NoDriveImport guards the DR-FR-009 requirement that status MUST
// NOT import google.golang.org/api: it scans status.go's source text for the
// forbidden import prefix.
func TestStatus_NoDriveImport(t *testing.T) {
	src, err := os.ReadFile("status.go")
	if err != nil {
		t.Fatalf("os.ReadFile(status.go) error: %v", err)
	}
	if strings.Contains(string(src), "google.golang.org") {
		t.Error("status.go must not reference google.golang.org (DR-FR-009: no Drive import)")
	}
}

// TestStatus_UsesRealStateStore guards the summary's agreement with collect:
// status must read collector-state.json through the same
// collector.NewFileStateStore the collect command uses, so its verdict can
// never disagree with what collect will actually do (the same reuse
// checkCollectorState applies in doctor).
func TestStatus_UsesRealStateStore(t *testing.T) {
	src, err := os.ReadFile("status.go")
	if err != nil {
		t.Fatalf("os.ReadFile(status.go) error: %v", err)
	}
	if !strings.Contains(string(src), "collector.NewFileStateStore") {
		t.Error("status.go must read state via collector.NewFileStateStore (same store as collect)")
	}
}

// lineCount counts newline-terminated lines in s.
func lineCount(s string) int {
	return strings.Count(s, "\n")
}
