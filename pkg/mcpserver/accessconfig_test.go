package mcpserver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeAccessConfigFile writes content to a fresh temp file and returns its
// path, so every case reads its own fixture (TC-004, TC-010) and no test
// shares state. The 0o600 mode follows the repo's data-file posture
// (rawrecord.FilePerm); the loader only ever reads this file.
func writeAccessConfigFile(t testing.TB, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp-access.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write access config fixture: %v", err)
	}
	return path
}

// TestLoadAccessConfig_ValidEntries loads a well-formed file and asserts the
// exact allowlist — order and values, not just a length (TC-009).
func TestLoadAccessConfig_ValidEntries(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA", "D06BRAVO", "C0625CHARLIE"]}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil", path, err)
	}
	want := []string{"C06ALPHA", "D06BRAVO", "C0625CHARLIE"}
	if !slices.Equal(got, want) {
		t.Errorf("LoadAccessConfig(%q) = %v, want %v", path, got, want)
	}
}

// TestLoadAccessConfig_EmptyArrayIsFailClosed pins FR-003's empty rule: an
// explicitly empty array is the valid fail-closed declaration — a nil error
// and an empty allowlist, never a failure and never a fallback.
func TestLoadAccessConfig_EmptyArrayIsFailClosed(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": []}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (an empty array is the valid fail-closed declaration)", path, err)
	}
	if len(got) != 0 {
		t.Errorf("LoadAccessConfig(%q) = %v, want an empty allowlist", path, got)
	}
}

// TestLoadAccessConfig_WhitespacePaddingTolerated checks the loader accepts
// the whitespace and padding json decoding accepts: leading and trailing
// newlines, tabs, and pretty-printed structure all decode identically to
// the compact form.
func TestLoadAccessConfig_WhitespacePaddingTolerated(t *testing.T) {
	content := "\n\t{\n\t\t\"conversations\": [\n\t\t\t\"C06ALPHA\",\n\t\t\t\"D06BRAVO\"\n\t\t]\n\t}\n"
	path := writeAccessConfigFile(t, []byte(content))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (JSON decoding tolerates surrounding whitespace)", path, err)
	}
	want := []string{"C06ALPHA", "D06BRAVO"}
	if !slices.Equal(got, want) {
		t.Errorf("LoadAccessConfig(%q) = %v, want %v", path, got, want)
	}
}

// TestLoadAccessConfig_DuplicateEntriesPreserved pins the duplicate-entry
// decision: duplicates are preserved verbatim, in file order, not silently
// deduplicated. The loader stays a pure file-to-allowlist function — the
// store's View binds the allowlist as an IN predicate in which duplicates
// are inert, and rewriting the operator's file here would hide its actual
// content; normalization, if ever wanted, belongs to the composing layer.
func TestLoadAccessConfig_DuplicateEntriesPreserved(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA", "D06BRAVO", "C06ALPHA"]}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (duplicate entries are valid)", path, err)
	}
	want := []string{"C06ALPHA", "D06BRAVO", "C06ALPHA"}
	if !slices.Equal(got, want) {
		t.Errorf("LoadAccessConfig(%q) = %v, want %v (duplicates preserved in file order)", path, got, want)
	}
}

// TestLoadAccessConfig_EmptyPathRejected pins the empty-path contract: an
// unset ServerConfig.MCPAccessConfig is resolved by the caller before
// loading, and the loader answers an empty path with the sentinel rather
// than guessing.
func TestLoadAccessConfig_EmptyPathRejected(t *testing.T) {
	got, err := LoadAccessConfig("")
	if !errors.Is(err, ErrNoAccessConfigPath) {
		t.Fatalf("LoadAccessConfig(\"\") error = %v, want ErrNoAccessConfigPath", err)
	}
	if got != nil {
		t.Errorf("LoadAccessConfig(\"\") = %v on error, want nil", got)
	}
}

// TestLoadAccessConfig_MissingFileNamesPath covers the
// configured-but-missing failure mode: the error names the configured path
// and states the file was not found, mirroring the absent-database startup
// error instead of silently serving an undeclared allowlist.
func TestLoadAccessConfig_MissingFileNamesPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want the missing configured file to fail startup", path)
	}
	for _, want := range []string{path, "not found"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
	}
}

// TestLoadAccessConfig_UnreadableFileNamesPath covers the permission-denied
// failure mode. Root bypasses mode bits, so the case skips when the test
// runs as root — the directory-path case below still exercises the generic
// read-failure wrap on every platform.
func TestLoadAccessConfig_UnreadableFileNamesPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode bits do not deny reads, so permission-based unreadability cannot be exercised")
	}
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA"]}`))
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod access config fixture: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Errorf("restore access config fixture mode: %v", err)
		}
	})
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want the unreadable configured file to fail startup", path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("LoadAccessConfig(%q) error = %q, want it to name the path", path, err.Error())
	}
}

// TestLoadAccessConfig_DirectoryPathNamesPath covers a path that resolves
// to a directory: the read fails and the error still names the path — the
// loader reports the operator's configured value, not a sanitized one.
func TestLoadAccessConfig_DirectoryPathNamesPath(t *testing.T) {
	path := t.TempDir()
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want reading a directory to fail", path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("LoadAccessConfig(%q) error = %q, want it to name the path", path, err.Error())
	}
}

// TestLoadAccessConfig_InvalidEntryNamesEntryIndexAndPath pins the exact
// malformed-entry message (FR-003): the error names the offending entry,
// its index, the charset it failed, and the file it came from, before any
// allowlist reaches a View or a query.
func TestLoadAccessConfig_InvalidEntryNamesEntryIndexAndPath(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA", "c06-bad", "D06BRAVO"]}`))
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want the invalid entry to fail startup", path)
	}
	want := fmt.Sprintf("parse MCP access config %q: conversations entry 1 %q does not match %s", path, "c06-bad", `^[A-Z0-9]+$`)
	if err.Error() != want {
		t.Errorf("LoadAccessConfig(%q) error = %q, want exactly %q", path, err.Error(), want)
	}
}

// TestLoadAccessConfig_InvalidFileNamesPath sweeps the malformed-file
// failure modes: every case must fail with an error naming the configured
// path plus the problem-specific text. The invalid-entry shapes include
// FR-003's traversal and SQL-injection scenarios.
func TestLoadAccessConfig_InvalidFileNamesPath(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
		wants   []string
	}{
		{
			name:    "not JSON",
			content: []byte("{not json"),
			wants:   []string{"parse"},
		},
		{
			name:    "empty file",
			content: []byte(""),
			wants:   []string{"parse"},
		},
		{
			name:    "trailing data after the object",
			content: []byte(`{"conversations": ["C06ALPHA"]} trailing`),
			wants:   []string{"parse"},
		},
		{
			name:    "root is not an object",
			content: []byte(`["C06ALPHA"]`),
			wants:   []string{"parse"},
		},
		{
			name:    "not valid UTF-8",
			content: []byte("{\"conversations\": [\"C06\xFF\"]}"),
			wants:   []string{"not valid UTF-8"},
		},
		{
			name:    "conversations key missing",
			content: []byte(`{}`),
			wants:   []string{`missing "conversations" array`},
		},
		{
			name:    "conversations is null",
			content: []byte(`{"conversations": null}`),
			wants:   []string{"null"},
		},
		{
			name:    "unknown field alongside conversations",
			content: []byte(`{"conversations": ["C06ALPHA"], "comment": "ops notes"}`),
			wants:   []string{"unknown field", "comment"},
		},
		{
			name:    "typoed key is unknown, not silently empty",
			content: []byte(`{"converstations": ["C06ALPHA"]}`),
			wants:   []string{"unknown field", "converstations"},
		},
		{
			name:    "conversations is not an array",
			content: []byte(`{"conversations": "C06ALPHA"}`),
			wants:   []string{"parse"},
		},
		{
			name:    "lowercase entry",
			content: []byte(`{"conversations": ["c06alpha"]}`),
			wants:   []string{"c06alpha", "does not match"},
		},
		{
			name:    "empty entry",
			content: []byte(`{"conversations": [""]}`),
			wants:   []string{"does not match"},
		},
		{
			name:    "traversal-shaped entry",
			content: []byte(`{"conversations": ["../raw"]}`),
			wants:   []string{"../raw", "does not match"},
		},
		{
			name:    "SQL-injection-shaped entry",
			content: []byte(`{"conversations": ["C06'; DROP TABLE messages; --"]}`),
			wants:   []string{"C06'; DROP TABLE messages; --", "does not match"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccessConfigFile(t, tc.content)
			got, err := LoadAccessConfig(path)
			if err == nil {
				t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want an error", path, got)
			}
			if got != nil {
				t.Errorf("LoadAccessConfig(%q) = %v on error, want nil", path, got)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name the path", path, err.Error())
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
				}
			}
		})
	}
}
