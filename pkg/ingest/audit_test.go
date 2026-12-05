package ingest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// TestSecurityAudit_NoShellTemplateOrSQLConstruction is T032's structural
// audit (FR-014): record content is untrusted data, and the ingest
// package must never route it into a shell, a template engine, or SQL —
// the package must not even import the capability. The scan reads the
// package's own sources, so a future import of os/exec or a template
// package fails this test before any reviewer has to.
func TestSecurityAudit_NoShellTemplateOrSQLConstruction(t *testing.T) {
	forbidden := []string{
		"os/exec",       // shell construction
		"text/template", // template construction
		"html/template", // template construction
		"database/sql",  // SQL construction
		`"github.com/jmoiron/sqlx"`,
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		// Production sources only: this audit file is the scanner
		// itself and necessarily names the forbidden imports.
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, bad := range forbidden {
			if strings.Contains(string(data), bad) {
				t.Errorf("%s references %q — record content must never reach a shell, template, or SQL engine (FR-014)", name, bad)
			}
		}
	}
}

// TestSecurityAudit_FR014DefensiveComments pins the FR-014 defensive
// comments the contract requires at the two content-handling sites:
// the batch handler and the append path.
func TestSecurityAudit_FR014DefensiveComments(t *testing.T) {
	for _, file := range []string{"handler.go", "append.go"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if !strings.Contains(string(data), "FR-014") {
			t.Errorf("%s lacks a defensive comment citing FR-014 (untrusted record content)", file)
		}
		// The symlink defense's Lstat walk is the §6 mechanism the audit
		// re-verifies.
		if file == "append.go" && !strings.Contains(string(data), "os.Lstat") {
			t.Error("append.go lacks the os.Lstat component walk (data-model.md §6)")
		}
	}
}

// TestPermissions_MultiBatchModesPersist is T033: the 0600/0700
// permission invariants hold across a multi-batch sequence — existing
// modes are never lowered by subsequent appends.
func TestPermissions_MultiBatchModesPersist(t *testing.T) {
	root := t.TempDir()
	a := newAppender(root, &locks{})
	rel, _, _ := batchFor(t, a, "1712345678.000100")

	// Three sequential batches to the same file.
	for i := 0; i < 3; i++ {
		_, line, key := batchFor(t, a, "1712345678.000"+string(rune('1'+i)))
		runBatch(t, a, map[string][]recordCandidate{
			rel: {{index: 0, line: line, key: key}},
		})

		absFile := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Stat(absFile)
		if err != nil {
			t.Fatalf("batch %d stat day file: %v", i+1, err)
		}
		if perm := info.Mode().Perm(); perm != rawrecord.FilePerm {
			t.Errorf("batch %d day file perm = %o, want %o", i+1, perm, rawrecord.FilePerm)
		}
		dir := filepath.Dir(absFile)
		for {
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatalf("batch %d stat dir: %v", i+1, err)
			}
			if perm := info.Mode().Perm(); perm != rawrecord.DirPerm {
				t.Errorf("batch %d dir %s perm = %o, want %o", i+1, dir, perm, rawrecord.DirPerm)
			}
			parent := filepath.Dir(dir)
			if parent == dir || parent == root {
				break
			}
			dir = parent
		}
	}
}

// TestHandleBatch_DurableWriteFailureAnswers500 is T033's failure half:
// a write that cannot complete — here a read-only day directory —
// answers 500 with the per-file durable progress and no accepted counts
// (data-model.md §2), and the collector's blind re-POST after the
// permissions are fixed lands the record.
func TestHandleBatch_DurableWriteFailureAnswers500(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission-based write failure does not trigger (root bypasses mode bits)")
	}

	root := t.TempDir()
	// Create the day directory read-only so the O_CREATE open fails
	// after the (read-only) symlink walk passes.
	dayDir := filepath.Join(root, "raw", "T06DDJ2UH2M", "C06DDJ2UH2M", "2024", "04")
	if err := os.MkdirAll(dayDir, rawrecord.DirPerm); err != nil {
		t.Fatalf("mkdir day dir: %v", err)
	}
	if err := os.Chmod(dayDir, 0o500); err != nil {
		t.Fatalf("chmod day dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dayDir, 0o700) })

	_, wire := validRecord(t, "1712345678.000100")
	status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
	if status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", status)
	}

	var env struct {
		Error string         `json:"error"`
		Files []FileProgress `json:"files"`
	}
	if err := json.Unmarshal([]byte(got), &env); err != nil {
		t.Fatalf("decode 500 body %s: %v", got, err)
	}
	if !strings.Contains(env.Error, "durable write failure") {
		t.Errorf("error = %q, want the durable-write-failure prefix", env.Error)
	}
	// No accepted counts anywhere in the body (data-model.md §2), and
	// the file's durable progress is reported as zero.
	if strings.Contains(got, "accepted") {
		t.Errorf("500 body carries accepted counts: %s", got)
	}
	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	if len(env.Files) != 1 || env.Files[0].File != rel || env.Files[0].Durable != 0 {
		t.Errorf("files = %+v, want one entry for %s with durable 0", env.Files, rel)
	}

	// Recovery: fix the permissions and blind re-POST — the record
	// lands (nothing was acknowledged as durable before).
	if err := os.Chmod(dayDir, 0o700); err != nil {
		t.Fatalf("restore day dir perms: %v", err)
	}
	status, got = postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
	if status != http.StatusOK {
		t.Fatalf("re-POST status = %d, want 200", status)
	}
	if !strings.Contains(got, `"accepted":1`) {
		t.Errorf("re-POST body = %s, want the record accepted", got)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if want := string(wire) + "\n"; string(data) != want {
		t.Errorf("day file = %q, want one line", data)
	}
}
