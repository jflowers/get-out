package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// wantCheckpointLine is the exact deterministic status line required by
// DR-FR-009 Scenario 2 ("Status reports checkpoint unavailable concretely").
const wantCheckpointLine = "checkpoint: unavailable (Drive removal Phase 0, resume via JSONL in #20-#27)"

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

// TestStatusCore_ExactPhase0Output verifies DR-FR-009 Scenario 2: with an
// existing config directory, statusCore writes exactly the checkpoint line
// and nothing else.
func TestStatusCore_ExactPhase0Output(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)

	var buf bytes.Buffer
	before := dirEntryNames(t, dir)
	statusCore(&buf)

	want := wantCheckpointLine + "\n"
	if buf.String() != want {
		t.Errorf("statusCore() output = %q, want %q", buf.String(), want)
	}

	// Zero filesystem writes: the config directory contents MUST be unchanged.
	after := dirEntryNames(t, dir)
	if strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("statusCore() wrote to config dir: before=%v after=%v", before, after)
	}
}

// TestStatusCore_MissingConfigDirWrappedError verifies DR-FR-009's I/O-error
// scenario: a missing config directory is reported as a warning line wrapped
// with "status context:", with no panic and no filesystem writes.
func TestStatusCore_MissingConfigDirWrappedError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	withConfigDir(t, missing)

	var buf bytes.Buffer
	statusCore(&buf) // MUST NOT panic

	got := buf.String()
	if !strings.Contains(got, wantCheckpointLine) {
		t.Errorf("statusCore() output missing checkpoint line %q\ngot: %s", wantCheckpointLine, got)
	}
	if !strings.Contains(got, "configDir check: status context:") {
		t.Errorf("statusCore() output missing wrapped configDir error %q\ngot: %s",
			"configDir check: status context:", got)
	}
	// Degraded mode adds exactly one extra line beyond the checkpoint line.
	if lineCount(got) != 2 {
		t.Errorf("statusCore() wrote %d lines, want 2 (checkpoint + configDir warning)\ngot: %s", lineCount(got), got)
	}

	// Zero filesystem writes: nothing (not even the config dir) is created.
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("statusCore() created the missing config dir: stat err = %v, want IsNotExist", err)
	}
}

// TestRunStatus_ExitsZero verifies DR-FR-009 Scenario 2's exit-status contract:
// runStatus returns nil (exit 0) in Phase 0, including degraded mode.
func TestRunStatus_ExitsZero(t *testing.T) {
	withConfigDir(t, t.TempDir())

	if err := runStatus(statusCmd, nil); err != nil {
		t.Errorf("runStatus() error = %v, want nil (exit 0 per DR-FR-009)", err)
	}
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

// lineCount counts newline-terminated lines in s.
func lineCount(s string) int {
	return strings.Count(s, "\n")
}
