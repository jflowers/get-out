package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// writeAccessConfigFile writes content to a fresh temp file and returns its
// path, so every case reads its own fixture (TC-004, TC-010) and no test
// shares state. The 0o600 mode is required, not stylistic: the loader's
// owner-only gate (mcp-profiles-FR-001) rejects any fixture carrying group
// or other permission bits, and umask can only clear bits, never set them,
// so the mode survives file creation under any umask.
func writeAccessConfigFile(t testing.TB, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp-access.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write access config fixture: %v", err)
	}
	return path
}

// TestLoadAccessConfig_ValidEntries loads a well-formed file and asserts the
// exact allowlist — order and values, not just a length (TC-009) — reported
// under the legacy sentinel key.
func TestLoadAccessConfig_ValidEntries(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA", "D06BRAVO", "C0625CHARLIE"]}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil", path, err)
	}
	if len(got) != 1 {
		t.Fatalf("LoadAccessConfig(%q) = %v, want exactly the %q entry", path, got, LegacyProfileKey)
	}
	want := []string{"C06ALPHA", "D06BRAVO", "C0625CHARLIE"}
	if !slices.Equal(got[LegacyProfileKey], want) {
		t.Errorf("LoadAccessConfig(%q)[%q] = %v, want %v", path, LegacyProfileKey, got[LegacyProfileKey], want)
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
	legacy, ok := got[LegacyProfileKey]
	if !ok {
		t.Fatalf("LoadAccessConfig(%q) = %v, want the legacy entry under %q", path, got, LegacyProfileKey)
	}
	if len(legacy) != 0 {
		t.Errorf("LoadAccessConfig(%q)[%q] = %v, want an empty allowlist", path, LegacyProfileKey, legacy)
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
	if !slices.Equal(got[LegacyProfileKey], want) {
		t.Errorf("LoadAccessConfig(%q)[%q] = %v, want %v", path, LegacyProfileKey, got[LegacyProfileKey], want)
	}
}

// TestLoadAccessConfig_DuplicateEntriesPreserved pins the duplicate-entry
// decision for the legacy flat shape: duplicates are preserved verbatim, in
// file order, not silently deduplicated. The loader stays a pure
// file-to-profile-map function — the store's View binds the allowlist as an
// IN predicate in which duplicates are inert, and rewriting the operator's
// file here would hide its actual content. FR-001's duplicate rejection
// scopes to profiles, not the legacy flat shape, so an existing lap1 file
// with a duplicated entry keeps loading after the upgrade.
func TestLoadAccessConfig_DuplicateEntriesPreserved(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06ALPHA", "D06BRAVO", "C06ALPHA"]}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (legacy duplicate entries are valid)", path, err)
	}
	want := []string{"C06ALPHA", "D06BRAVO", "C06ALPHA"}
	if !slices.Equal(got[LegacyProfileKey], want) {
		t.Errorf("LoadAccessConfig(%q)[%q] = %v, want %v (duplicates preserved in file order)", path, LegacyProfileKey, got[LegacyProfileKey], want)
	}
}

// TestLoadAccessConfig_ValidProfilesShape loads a well-formed profiles-shape
// file and asserts the exact per-profile allowlists — order and values, not
// just map length (TC-009) — with no legacy sentinel entry.
func TestLoadAccessConfig_ValidProfilesShape(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{
		"profiles": {
			"herdr":      {"conversations": ["C06SERVA", "C06SERVB"]},
			"researcher": {"conversations": ["C06SERVA"]}
		}
	}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil", path, err)
	}
	if len(got) != 2 {
		t.Fatalf("LoadAccessConfig(%q) = %v, want exactly the herdr and researcher profiles", path, got)
	}
	if _, ok := got[LegacyProfileKey]; ok {
		t.Errorf("LoadAccessConfig(%q) carries the %q sentinel, want none for a profiles-shape file", path, LegacyProfileKey)
	}
	wantHerdr := []string{"C06SERVA", "C06SERVB"}
	if !slices.Equal(got["herdr"], wantHerdr) {
		t.Errorf("LoadAccessConfig(%q)[\"herdr\"] = %v, want %v", path, got["herdr"], wantHerdr)
	}
	wantResearcher := []string{"C06SERVA"}
	if !slices.Equal(got["researcher"], wantResearcher) {
		t.Errorf("LoadAccessConfig(%q)[\"researcher\"] = %v, want %v", path, got["researcher"], wantResearcher)
	}
}

// TestLoadAccessConfig_EmptyProfilesObjectMeansNoProfiles pins FR-001's
// empty-map rule: {"profiles": {}} is the explicit declaration that no
// profile is configured — a valid load returning an empty map, never an
// error and never a guessed default.
func TestLoadAccessConfig_EmptyProfilesObjectMeansNoProfiles(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {}}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (an empty profiles object is the valid no-profiles declaration)", path, err)
	}
	if len(got) != 0 {
		t.Errorf("LoadAccessConfig(%q) = %v, want an empty profile map", path, got)
	}
}

// TestLoadAccessConfig_ProfileEmptyArrayIsFailClosed pins FR-001's
// empty-array rule inside a profile: an explicitly empty conversations array
// is valid and means fail-closed for that profile — the same empty-allowlist
// rule the legacy flat shape carries one level up.
func TestLoadAccessConfig_ProfileEmptyArrayIsFailClosed(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {"empty": {"conversations": []}}}`))
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (an empty array is the valid fail-closed declaration for a profile)", path, err)
	}
	ids, ok := got["empty"]
	if !ok {
		t.Fatalf("LoadAccessConfig(%q) = %v, want the empty profile to be present", path, got)
	}
	if len(ids) != 0 {
		t.Errorf("LoadAccessConfig(%q)[\"empty\"] = %v, want an empty allowlist", path, ids)
	}
}

// TestLoadAccessConfig_ProfileNameRejected sweeps FR-001's malformed profile
// names: every case must fail naming the bad key and the rule it broke. The
// whitespace-only key is its own case because it is the likeliest operator
// typo (a space-padded JSON key) and is invisible in most diffs.
func TestLoadAccessConfig_ProfileNameRejected(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		wants []string
	}{
		{
			name:  "dot-dot",
			key:   "..",
			wants: []string{`profile name ".."`, "does not match", `^[A-Za-z0-9_-]+$`},
		},
		{
			name:  "slash",
			key:   "a/b",
			wants: []string{`profile name "a/b"`, "does not match"},
		},
		{
			name:  "empty key",
			key:   "",
			wants: []string{`profile name ""`, "does not match", `^[A-Za-z0-9_-]+$`},
		},
		{
			name:  "whitespace only",
			key:   "   ",
			wants: []string{`profile name "   "`, "does not match"},
		},
		{
			name:  "65 characters",
			key:   strings.Repeat("a", profileNameMaxLength+1),
			wants: []string{"exceeding the 64-character profile-name limit"},
		},
		{
			name:  "reserved legacy sentinel",
			key:   LegacyProfileKey,
			wants: []string{"reserved for the legacy flat shape"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := fmt.Sprintf(`{"profiles": {%q: {"conversations": ["C06A"]}}}`, tc.key)
			path := writeAccessConfigFile(t, []byte(content))
			got, err := LoadAccessConfig(path)
			if err == nil {
				t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want the malformed profile name to fail startup", path, got)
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

// TestLoadAccessConfig_ProfileMalformedConversationID pins the exact
// malformed-entry message inside a profile (FR-001): the error names the
// file, the profile, the offending entry, and its index, before any
// allowlist reaches a View or a query.
func TestLoadAccessConfig_ProfileMalformedConversationID(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {"herdr": {"conversations": ["C06A", "c06-bad", "D06B"]}}}`))
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want the malformed conversation ID to fail startup", path)
	}
	want := fmt.Sprintf("parse MCP access config %q: profile %q: conversations entry 1 %q does not match %s", path, "herdr", "c06-bad", `^[A-Z0-9]+$`)
	if err.Error() != want {
		t.Errorf("LoadAccessConfig(%q) error = %q, want exactly %q", path, err.Error(), want)
	}
}

// TestLoadAccessConfig_DuplicateProfileIDRejected pins FR-001's duplicate
// rule for profiles — the exact message, so the provenance chain (path,
// profile, duplicated ID) is stable for the operator. The legacy flat
// shape's exemption is pinned separately above.
func TestLoadAccessConfig_DuplicateProfileIDRejected(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"profiles": {"herdr": {"conversations": ["C06A", "C06B", "C06A"]}}}`))
	_, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded, want the duplicate conversation ID to fail startup", path)
	}
	want := fmt.Sprintf("parse MCP access config %q: profile %q: duplicate conversation ID %q", path, "herdr", "C06A")
	if err.Error() != want {
		t.Errorf("LoadAccessConfig(%q) error = %q, want exactly %q", path, err.Error(), want)
	}
}

// TestLoadAccessConfig_BothShapesRejected pins FR-001's mutual exclusivity:
// a file carrying the legacy flat array and the profiles object together
// fails naming the path and both keys, because the FR-002 precedence between
// the two shapes would be ambiguous.
func TestLoadAccessConfig_BothShapesRejected(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06A"], "profiles": {"herdr": {"conversations": ["C06A"]}}}`))
	got, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want both shapes together to fail startup", path, got)
	}
	for _, want := range []string{path, "both", `"conversations"`, `"profiles"`, "mutually exclusive"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
	}
}

// TestLoadAccessConfig_UnknownFieldRejected sweeps the unknown-field rule
// across the profiles shape's two nesting levels (FR-001): a typo'd
// top-level key or a key inside a profile object fails naming the path and
// the offending key — a silent typo in an access-control file is worse than
// a failed startup.
func TestLoadAccessConfig_UnknownFieldRejected(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
		wants   []string
	}{
		{
			name:    "top level",
			content: []byte(`{"profiles": {"herdr": {"conversations": []}}, "comment": "ops notes"}`),
			wants:   []string{"unknown field", `"comment"`},
		},
		{
			name:    "inside a profile",
			content: []byte(`{"profiles": {"herdr": {"conversations": [], "converstations": []}}}`),
			wants:   []string{`profile "herdr"`, "unknown field", `"converstations"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccessConfigFile(t, tc.content)
			got, err := LoadAccessConfig(path)
			if err == nil {
				t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want the unknown field to fail startup", path, got)
			}
			for _, want := range append([]string{path}, tc.wants...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
				}
			}
		})
	}
}

// TestLoadAccessConfig_NullFileRejected sweeps the null failure modes
// (FR-001): a null document, a null profiles value, and a null conversations
// value inside a profile all fail naming the path, because JSON null is not
// the declared empty object or array and must not masquerade as the
// fail-closed declaration.
func TestLoadAccessConfig_NullFileRejected(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
		wants   []string
	}{
		{
			name:    "document is null",
			content: []byte(`null`),
			wants:   []string{"document is null"},
		},
		{
			name:    "profiles is null",
			content: []byte(`{"profiles": null}`),
			wants:   []string{`"profiles" is null`},
		},
		{
			name:    "profile conversations is null",
			content: []byte(`{"profiles": {"herdr": {"conversations": null}}}`),
			wants:   []string{`profile "herdr"`, `"conversations" is null`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccessConfigFile(t, tc.content)
			got, err := LoadAccessConfig(path)
			if err == nil {
				t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want the null value to fail startup", path, got)
			}
			for _, want := range append([]string{path}, tc.wants...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
				}
			}
		})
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
// failure mode on the open. Root bypasses mode bits, so the case skips when
// the test runs as root — the path-discipline cases below (traversal,
// symlink, non-regular) refuse their paths before the open on every
// platform, root included.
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

// TestLoadAccessConfig_TraversalPathRejectedBeforeFilesystemTouch pins the
// traversal half of the FR-001 path discipline mcp-server-FR-008 extends to
// the profile map path: a path carrying a ".." segment that survives
// canonicalization fails naming the rejected path before any filesystem
// touch. The existing-target case makes "before" observable: the path
// resolves to a real, readable file, and the rejection still fires, so no
// stat or open ever ran against the path.
func TestLoadAccessConfig_TraversalPathRejectedBeforeFilesystemTouch(t *testing.T) {
	t.Run("path with leading .. segments", func(t *testing.T) {
		_, err := LoadAccessConfig("../../etc/passwd")
		if err == nil {
			t.Fatalf("LoadAccessConfig(../../etc/passwd) succeeded, want the traversal path rejected")
		}
		for _, want := range []string{"../../etc/passwd", `contains a ".." segment`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(../../etc/passwd) error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("path naming an existing file through leading .. segments", func(t *testing.T) {
		path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06A"]}`))
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatalf("determine working directory: %v", err)
		}
		rel, err := filepath.Rel(cwd, path)
		if err != nil {
			t.Fatalf("compute the fixture path relative to %s: %v", cwd, err)
		}
		if !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Skipf("fixture at %s is reachable from %s without a leading .., so no traversal path to an existing file can be constructed", path, cwd)
		}

		got, err := LoadAccessConfig(rel)
		if err == nil {
			t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want rejection before any filesystem touch", rel, got)
		}
		for _, want := range []string{rel, `contains a ".." segment`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name %q", rel, err.Error(), want)
			}
		}
	})
}

// TestLoadAccessConfig_SymlinkResolved pins the symlink half of the FR-001
// path discipline: the loader resolves the configured path through
// filepath.EvalSymlinks and applies every later gate to the resolved
// target, so a profile map path reached via a symlink is validated at — and
// read from — where it actually points.
func TestLoadAccessConfig_SymlinkResolved(t *testing.T) {
	t.Run("symlink to a regular file loads through its resolved target", func(t *testing.T) {
		target := writeAccessConfigFile(t, []byte(`{"profiles": {"herdr": {"conversations": ["C06SERVA"]}}}`))
		linked := filepath.Join(t.TempDir(), "mcp-access-link.json")
		if err := os.Symlink(target, linked); err != nil {
			t.Fatalf("symlink %s -> %s: %v", linked, target, err)
		}

		got, err := LoadAccessConfig(linked)
		if err != nil {
			t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (a symlink to a regular owner-only file resolves and loads)", linked, err)
		}
		want := []string{"C06SERVA"}
		if !slices.Equal(got["herdr"], want) {
			t.Errorf("LoadAccessConfig(%q)[\"herdr\"] = %v, want %v (the content of the symlink's target)", linked, got["herdr"], want)
		}
	})

	t.Run("symlink to a directory fails the regular-file check", func(t *testing.T) {
		target := t.TempDir()
		linked := filepath.Join(t.TempDir(), "mcp-access-link.json")
		if err := os.Symlink(target, linked); err != nil {
			t.Fatalf("symlink %s -> %s: %v", linked, target, err)
		}
		resolved, err := filepath.EvalSymlinks(linked)
		if err != nil {
			t.Fatalf("resolve the linked directory path %s: %v", linked, err)
		}

		_, err = LoadAccessConfig(linked)
		if err == nil {
			t.Fatalf("LoadAccessConfig(%q) succeeded on a symlink to a directory, want the regular-file check to refuse it", linked)
		}
		for _, want := range []string{linked, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name %q", linked, err.Error(), want)
			}
		}
	})

	t.Run("dangling symlink fails naming the requested path", func(t *testing.T) {
		dir := t.TempDir()
		linked := filepath.Join(dir, "mcp-access-link.json")
		if err := os.Symlink(filepath.Join(dir, "absent.json"), linked); err != nil {
			t.Fatalf("symlink %s: %v", linked, err)
		}

		_, err := LoadAccessConfig(linked)
		if err == nil {
			t.Fatalf("LoadAccessConfig(%q) succeeded on a dangling symlink, want the unresolvable path refused", linked)
		}
		for _, want := range []string{linked, "not found"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name %q", linked, err.Error(), want)
			}
		}
	})
}

// TestLoadAccessConfig_NonRegularFileRejected pins the regular-file half of
// the FR-001 path discipline: a directory or a fifo at the configured path
// fails startup naming the requested and resolved paths. The fifo is never
// opened — resolution stops at the stat — so the case cannot block. The
// directory case carries the task-1.2 directory-path contract forward: the
// loader reports the operator's configured value, not a sanitized one.
func TestLoadAccessConfig_NonRegularFileRejected(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("resolve the directory path %s: %v", dir, err)
		}

		_, err = LoadAccessConfig(dir)
		if err == nil {
			t.Fatalf("LoadAccessConfig(%q) succeeded on a directory, want the regular-file check to refuse it", dir)
		}
		for _, want := range []string{dir, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name %q", dir, err.Error(), want)
			}
		}
	})

	t.Run("fifo", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "mcp-access.json")
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatalf("create fifo at %s: %v", path, err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("resolve the fifo path %s: %v", path, err)
		}

		_, err = LoadAccessConfig(path)
		if err == nil {
			t.Fatalf("LoadAccessConfig(%q) succeeded on a fifo, want the regular-file check to refuse it", path)
		}
		for _, want := range []string{path, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("LoadAccessConfig(%q) error = %q, want it to name %q", path, err.Error(), want)
			}
		}
	})
}

// TestLoadAccessConfig_GroupReadableFileRejected pins FR-001's owner-only
// permission bar: any group or other permission bit fails startup naming the
// path and the current mode. The gate is mode-bit-based, not access-based,
// so it fires identically under root, where mode bits do not deny reads —
// no skip is needed the way the unreadable-file case above needs one.
func TestLoadAccessConfig_GroupReadableFileRejected(t *testing.T) {
	cases := []struct {
		name string
		mode os.FileMode
	}{
		{name: "group and other readable (0644)", mode: 0o644},
		{name: "group readable (0640)", mode: 0o640},
		{name: "other readable (0604)", mode: 0o604},
		{name: "group and other writable (0666)", mode: 0o666},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccessConfigFile(t, []byte(`{"profiles": {"herdr": {"conversations": ["C06A"]}}}`))
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatalf("chmod access config fixture: %v", err)
			}
			got, err := LoadAccessConfig(path)
			if err == nil {
				t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want mode %04o to fail startup", path, got, tc.mode)
			}
			if got != nil {
				t.Errorf("LoadAccessConfig(%q) = %v on error, want nil", path, got)
			}
			for _, want := range []string{path, "owner-only", fmt.Sprintf("%04o", tc.mode)} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
				}
			}
		})
	}
}

// TestLoadAccessConfig_StricterThanOwnerOnlyAccepted pins the permissive
// edge of the same bar: 0400 (owner-read-only) is stricter than 0600 and
// passes, because the gate bounds exposure to other principals, not the
// owner's own access.
func TestLoadAccessConfig_StricterThanOwnerOnlyAccepted(t *testing.T) {
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["C06A"]}`))
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatalf("chmod access config fixture: %v", err)
	}
	got, err := LoadAccessConfig(path)
	if err != nil {
		t.Fatalf("LoadAccessConfig(%q) error = %v, want nil (0400 is stricter than the 0600 owner-only bar)", path, err)
	}
	want := []string{"C06A"}
	if !slices.Equal(got[LegacyProfileKey], want) {
		t.Errorf("LoadAccessConfig(%q)[%q] = %v, want %v", path, LegacyProfileKey, got[LegacyProfileKey], want)
	}
}

// TestLoadAccessConfig_OversizedFileRejected pins FR-001's size cap: a file
// past the 1 MiB bound fails startup naming the path and the exceeded
// limit. The fixture is deliberately well-formed JSON with a charset-valid
// (if absurdly long) conversation ID, so the size — not the content — is
// what startup rejects.
func TestLoadAccessConfig_OversizedFileRejected(t *testing.T) {
	content := []byte(`{"conversations": ["` + strings.Repeat("A", maxAccessConfigBytes) + `"]}`)
	if len(content) <= maxAccessConfigBytes {
		t.Fatalf("fixture is %d bytes, want more than the %d-byte cap", len(content), maxAccessConfigBytes)
	}
	path := writeAccessConfigFile(t, content)
	got, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want the oversized file to fail startup", path, got)
	}
	for _, want := range []string{path, fmt.Sprintf("exceeding the %d-byte (1 MiB) limit", maxAccessConfigBytes)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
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
			wants:   []string{"carries neither"},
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

// TestLoadAccessConfig_TildeExpanded verifies FR-001's ~ expansion: a
// leading "~/..." in the access-config path resolves via HOME before any
// other path check, so an MCP config carrying a literal "~/.get-out/..."
// reaches the intended file.
func TestLoadAccessConfig_TildeExpanded(t *testing.T) {
	home := t.TempDir()
	profileDir := filepath.Join(home, ".get-out")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", profileDir, err)
	}
	content := []byte(`{"profiles": {"herdr": {"conversations": ["C06TILDE"]}}}`)
	filePath := filepath.Join(profileDir, "mcp-profiles.json")
	if err := os.WriteFile(filePath, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", filePath, err)
	}
	t.Setenv("HOME", home)

	got, err := LoadAccessConfig("~/.get-out/mcp-profiles.json")
	if err != nil {
		t.Fatalf("LoadAccessConfig(\"~/.get-out/mcp-profiles.json\") error = %v, want nil", err)
	}
	if !slices.Equal(got["herdr"], []string{"C06TILDE"}) {
		t.Errorf("LoadAccessConfig with ~ expansion = %v, want [C06TILDE] for herdr", got["herdr"])
	}
}

// TestLoadAccessConfig_TooManyProfilesRejected pins the 256-profile cap
// (mcp-profiles FR-001): 257 profiles must fail naming the path and the
// exceeded limit.
func TestLoadAccessConfig_TooManyProfilesRejected(t *testing.T) {
	profiles := make(map[string]any, 257)
	for i := 0; i < 257; i++ {
		profiles[fmt.Sprintf("p%04d", i)] = map[string]any{"conversations": []string{"C06A"}}
	}
	content, _ := json.Marshal(map[string]any{"profiles": profiles})
	path := writeAccessConfigFile(t, content)
	got, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want 257-profile cap to fail", path, got)
	}
	for _, want := range []string{path, "257 profiles exceeds the 256-profile limit"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
	}
}

// TestLoadAccessConfig_TooManyIDsPerProfileRejected pins the 4,096-per-profile
// cap (mcp-profiles FR-001): a single profile with 4,097 IDs must fail
// naming the path, profile, and limit.
func TestLoadAccessConfig_TooManyIDsPerProfileRejected(t *testing.T) {
	ids := make([]string, 4097)
	for i := range ids {
		ids[i] = fmt.Sprintf("C%05d", i)
	}
	content, _ := json.Marshal(map[string]any{"profiles": map[string]any{"herdr": map[string]any{"conversations": ids}}})
	path := writeAccessConfigFile(t, content)
	got, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want 4097-ID per-profile cap to fail", path, got)
	}
	for _, want := range []string{path, "herdr", "4097 conversation IDs exceeds the 4096-ID per-profile limit"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
	}
}

// TestLoadAccessConfig_TooManyIDsTotalRejected pins the 65,536-total cap
// (mcp-profiles FR-001): IDs across all profiles summing past the global
// limit must fail naming the path and the exceeded limit.
func TestLoadAccessConfig_TooManyIDsTotalRejected(t *testing.T) {
	// 17 profiles × 4,000 IDs = 68,000 > 65,536, but each profile stays
	// under the 4,096 per-profile cap so the global cap is what fires.
	profiles := make(map[string]any, 17)
	for p := 0; p < 17; p++ {
		ids := make([]string, 4000)
		for i := range ids {
			ids[i] = fmt.Sprintf("C%05d%03d", p, i)
		}
		profiles[fmt.Sprintf("p%02d", p)] = map[string]any{"conversations": ids}
	}
	content, _ := json.Marshal(map[string]any{"profiles": profiles})
	path := writeAccessConfigFile(t, content)
	got, err := LoadAccessConfig(path)
	if err == nil {
		t.Fatalf("LoadAccessConfig(%q) succeeded with %v, want 68k total-ID cap to fail", path, got)
	}
	for _, want := range []string{path, "conversation IDs across all profiles exceeds the 65536-ID limit"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("LoadAccessConfig(%q) error = %q, want it to contain %q", path, err.Error(), want)
		}
	}
}
