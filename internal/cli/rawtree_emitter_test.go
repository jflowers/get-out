package cli

// The raw-tree emitter lives only in this _test.go file
// (collect-push-required FR-003): the production binary has no
// RecordEmitter that writes Slack records to the collector's local disk.
// Tests inject it through collectEmitterOverride (FR-004) to observe
// collectRun's records deterministically without a push stack.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// useRawTreeEmitter injects the raw-tree emitter for one test; the cleanup
// restores the production nil seam, so the push configuration is required
// again (FR-001). Call it after resetCollectFlags.
func useRawTreeEmitter(t *testing.T) {
	t.Helper()
	collectEmitterOverride = func(cfgDir string) (collector.RecordEmitter, error) {
		return newRawTreeEmitter(cfgDir)
	}
	t.Cleanup(func() { collectEmitterOverride = nil })
}

// rawTreeEmitter is a test-only local RecordEmitter (retired from production
// by collect-push-required FR-003). It appends each record to
// <configDir>/raw/ at rawrecord.RecordPath, mirroring the ingest layout.
type rawTreeEmitter struct {
	root string
}

var _ collector.RecordEmitter = (*rawTreeEmitter)(nil)

func newRawTreeEmitter(configDir string) (*rawTreeEmitter, error) {
	dir := configDir
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	if hasTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	return &rawTreeEmitter{root: filepath.Clean(dir)}, nil
}

func (e *rawTreeEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r == nil {
		return errors.New("collect: emitting record: record is nil")
	}
	rel, err := rawrecord.RecordPath(r)
	if err != nil {
		return fmt.Errorf("collect: deriving the record's day-file path: %w", err)
	}
	path := filepath.Join(e.root, rel)
	if err := rejectSymlinkComponents(e.root, path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), rawrecord.DirPerm); err != nil {
		return fmt.Errorf("collect: creating the day-file directory for %s: %w", rel, err)
	}
	line, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("collect: encoding the record for %s: %w", rel, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		return fmt.Errorf("collect: opening day file %s: %w", path, err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("collect: appending the record to %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("collect: closing day file %s: %w", path, err)
	}
	return nil
}

// rejectSymlinkComponents reports an error when any component of path below
// root is a symbolic link. MkdirAll and OpenFile both follow symlinks, so
// without this walk a link planted anywhere inside the raw tree — an
// intermediate team or day directory, or the day file itself — would redirect
// the emitter's appends outside the config root (SC-004). Components that do
// not exist yet are fine: they are created by the caller after this check.
// The config root itself is deliberately not checked: a user who points
// --config at a symlinked directory chose that root, exactly as the state
// store's constructor allows.
func rejectSymlinkComponents(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("collect: resolving %s against the raw tree root: %w", path, err)
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		info, statErr := os.Lstat(cur)
		if statErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("collect: %s is a symbolic link: the raw tree must stay inside the config root", cur)
		}
	}
	return nil
}

// TestRawTreeEmitter_NotInProductionSources pins collect-push-required
// FR-003: no non-test source in this package defines or references the
// raw-tree emitter, so the shipped binary has no local-write path for
// Slack records.
func TestRawTreeEmitter_NotInProductionSources(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("listing package sources: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		if strings.Contains(string(b), "rawTreeEmitter") || strings.Contains(string(b), "newRawTreeEmitter") {
			t.Errorf("%s references the raw-tree emitter, want it confined to _test.go files", f)
		}
	}
}
