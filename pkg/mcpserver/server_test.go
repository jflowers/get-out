package mcpserver

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/store"
)

// This file is the server's unit-test surface across the mcp-server change:
// task 2.1 landed the four smoke tests below — the derived-path read-only
// open, the fail-closed empty allowlist, Close's idempotence and
// closed-handle surfacing, and the flag-over-file allowlist precedence — and
// task 2.3 extends them with the full failure matrix FR-001 through FR-005
// name: absent database, schema version mismatch in both directions,
// traversal paths, symlink escapes and the --db flag's boundary exemption,
// non-regular files, malformed allowlist entries from flag and file,
// credential-field rejection, and the database-replaced snapshot continuity.
// Every failure case asserts the path, key, or entry its requirement demands
// the error name.

// conversationIDs projects a conversation listing down to its ID order, the
// assertion surface these smoke tests pin (TC-009: exact values, not counts).
func conversationIDs(conversations []store.Conversation) []string {
	ids := make([]string, len(conversations))
	for i, conversation := range conversations {
		ids[i] = conversation.ID
	}
	return ids
}

// TestNew_OpensDerivedDatabaseReadOnly pins the core composition: with no
// --db flag, New derives <DataDir>/slack.db, resolves it through symlinks,
// opens it read-only, and hands back a View the allowlist gates. The
// fixture database is closed cleanly by SeedFixtureDB, so a successful New
// here is the read-only open path itself — a writable fallback would have
// nothing to fall back to. The listing order is the store's deterministic
// name-then-id order over the whole fixture dataset.
func TestNew_OpensDerivedDatabaseReadOnly(t *testing.T) {
	fixture := SeedFixtureDB(t)

	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixture.ConvA + "," + fixture.ConvB + "," + fixture.ConvP,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (the fixture database is openable read-only)", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	resolved, err := filepath.EvalSymlinks(fixture.DBPath)
	if err != nil {
		t.Fatalf("resolve fixture database path %s: %v", fixture.DBPath, err)
	}
	if server.dbPath != resolved {
		t.Errorf("server opened %q, want the symlink-resolved fixture path %q", server.dbPath, resolved)
	}

	conversations, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("View().ListConversations() error = %v, want nil", err)
	}
	want := []string{fixture.ConvA, fixture.ConvP, fixture.ConvB} // eng, eng-paging, ops
	got := conversationIDs(conversations)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("View().ListConversations() = %v, want %v (name-then-id order over the whole allowlist)", got, want)
	}
}

// TestNew_EmptyAllowlistIsFailClosed pins FR-003's empty rule through New's
// precedence: no --allowlist flag and no configured access-config file mean
// an empty allowlist, which is valid — the server starts, and every content
// query succeeds with zero rows rather than erroring (fail-closed, never
// fail-loud, never fail-open).
func TestNew_EmptyAllowlistIsFailClosed(t *testing.T) {
	fixture := SeedFixtureDB(t)

	server, err := New(Options{
		Config: config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (an empty allowlist is the valid fail-closed declaration)", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	conversations, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("View().ListConversations() error = %v, want nil (the empty allowlist fails closed, not loud)", err)
	}
	if len(conversations) != 0 {
		t.Errorf("View().ListConversations() = %d conversations, want 0 (nothing is authorized)", len(conversations))
	}
}

// TestServer_Close_IdempotentAndPostCloseSurfacesClosedStore pins Close's
// lifecycle contract: the second Close is a nil-error no-op (the store's
// idempotent Close), and a query through the still-reachable View after
// Close surfaces the store's closed-handle error naming the operation —
// never a panic — which is what the FR-005 drain window relies on.
func TestServer_Close_IdempotentAndPostCloseSurfacesClosedStore(t *testing.T) {
	fixture := SeedFixtureDB(t)

	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag: fixture.ConvA,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}

	if err := server.Close(); err != nil {
		t.Fatalf("first server.Close() error = %v, want nil", err)
	}
	if err := server.Close(); err != nil {
		t.Errorf("second server.Close() error = %v, want nil (Close is idempotent)", err)
	}

	conversations, err := server.View().ListConversations()
	if err == nil {
		t.Fatalf("post-Close View().ListConversations() = %v with nil error, want the store's closed-handle error", conversations)
	}
	if !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("post-Close View().ListConversations() error = %q, want it to surface the store's closed-handle error", err.Error())
	}
}

// TestNew_FlagAllowlistOverridesAccessConfigFile pins FR-003's precedence
// through New: when both the --allowlist flag and a configured access-config
// file are present, the flag's allowlist wins and the file is not consulted
// — the file authorizes ConvA while the flag names only ConvB, and the
// listing shows exactly ConvB.
func TestNew_FlagAllowlistOverridesAccessConfigFile(t *testing.T) {
	fixture := SeedFixtureDB(t)
	path := writeAccessConfigFile(t, []byte(`{"conversations": ["`+fixture.ConvA+`"]}`))

	server, err := New(Options{
		Config: config.ServerConfig{
			DataDir:         filepath.Dir(fixture.DBPath),
			MCPAccessConfig: path,
		},
		AllowlistFlag: fixture.ConvB,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (the flag overrides the file)", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	conversations, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("View().ListConversations() error = %v, want nil", err)
	}
	got := conversationIDs(conversations)
	want := []string{fixture.ConvB}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("View().ListConversations() = %v, want %v (the flag's allowlist, not the file's)", got, want)
	}
}

// TestNew_AbsentDatabaseNamesPath pins FR-001's absent-database scenario
// through both provenances of the database path: a DataDir holding no
// slack.db and a --db flag naming a file that does not exist. Both fail
// startup with the path-naming not-found error — never a writable create,
// never empty results — and an empty DataDir with no flag is itself the
// configuration error the Options contract promises, not a silent default.
func TestNew_AbsentDatabaseNamesPath(t *testing.T) {
	t.Run("derived from DataDir", func(t *testing.T) {
		dataDir := t.TempDir()
		wantPath := filepath.Join(dataDir, databaseFileName)

		_, err := New(Options{Config: config.ServerConfig{DataDir: dataDir}})
		if err == nil {
			t.Fatalf("New() succeeded, want the absent derived database to fail startup")
		}
		for _, want := range []string{wantPath, "not found"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("--db flag path", func(t *testing.T) {
		wantPath := filepath.Join(t.TempDir(), "absent.db")

		_, err := New(Options{DBPath: wantPath})
		if err == nil {
			t.Fatalf("New() succeeded, want the absent --db database to fail startup")
		}
		for _, want := range []string{wantPath, "not found"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("empty DataDir without --db is a configuration error", func(t *testing.T) {
		_, err := New(Options{})
		if err == nil {
			t.Fatalf("New() succeeded, want the empty DataDir with no --db flag to fail startup")
		}
		for _, want := range []string{"no --db flag", "server.dataDir"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name the missing configuration (%q)", err.Error(), want)
			}
		}
	})
}

// readUserVersion reports the schema version stamped into the database at
// path through a raw read-only query. pkg/store keeps its version accessors
// unexported, so this reads the value off a freshly migrated database — the
// same source of truth the server's read-only open gate checks against. The
// database is cleanly closed, so the raw connection disturbs nothing.
func readUserVersion(t testing.TB, path string) int {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw connection to %s: %v", path, err)
	}
	defer raw.Close()
	var version int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("read PRAGMA user_version of %s: %v", path, err)
	}
	return version
}

// tamperUserVersion overwrites the schema version stamped into the database
// at path through a raw writable connection — the same technique pkg/store's
// own TestOpenReadOnly_RefusesVersionMismatchInBothDirections uses, reused
// here so the server-level test constructs the identical mismatched shape.
// The stamped value is an int from this test, never caller text; the
// database is otherwise schema-correct and cleanly closed, so the version
// gate is the only check that can refuse it.
func tamperUserVersion(t testing.TB, path string, version int) {
	t.Helper()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw connection to %s: %v", path, err)
	}
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version)); err != nil {
		t.Fatalf("stamp user_version = %d on %s: %v", version, path, err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw connection to %s: %v", path, err)
	}
}

// TestNew_VersionMismatchRefusedInBothDirections pins FR-001's
// version-mismatch scenario at the New boundary, in both directions the
// store's gate names: a database stamped older than the binary's migrations
// and one stamped newer. The tampering runs through a raw writable
// connection over a schema-correct, cleanly closed database, so the version
// gate is the only check that can refuse it — and New must refuse it with
// the store's reason (naming both versions) wrapped in the database path,
// never migrating it and never serving it.
func TestNew_VersionMismatchRefusedInBothDirections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slack.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatalf("open writable store to create the database: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}
	expected := readUserVersion(t, path)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve %s: %v", path, err)
	}

	cases := []struct {
		name      string
		version   int
		direction string
	}{
		{"older than the binary", 0, "older"},
		{"newer than the binary", expected + 98, "newer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tamperUserVersion(t, path, tc.version)

			_, err := New(Options{DBPath: path})
			if err == nil {
				t.Fatalf("New() succeeded with user_version %d, want the mismatch refused", tc.version)
			}
			for _, want := range []string{
				resolved,
				fmt.Sprintf("database schema version is %d", tc.version),
				fmt.Sprintf("%s than the version %d this binary expects", tc.direction, expected),
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
				}
			}
		})
	}
}

// TestNew_TraversalDatabasePathRejectedBeforeFilesystemTouch pins FR-001's
// traversal scenario: a database path carrying a ".." segment that survives
// canonicalization — in the --db flag (the spec's literal scenario) and in
// DataDir — fails startup naming the rejected path before any filesystem
// touch. The existing-target case makes "before" observable: the path
// resolves to a real, openable database, and the rejection still fires, so
// no stat or open ever ran against the path.
func TestNew_TraversalDatabasePathRejectedBeforeFilesystemTouch(t *testing.T) {
	t.Run("--db with leading .. segments", func(t *testing.T) {
		_, err := New(Options{DBPath: "../../etc/passwd"})
		if err == nil {
			t.Fatalf("New() succeeded on the traversal path, want rejection")
		}
		for _, want := range []string{"../../etc/passwd", `contains a ".." segment`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("--db naming an existing database through leading .. segments", func(t *testing.T) {
		fixture := SeedFixtureDB(t)
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatalf("determine working directory: %v", err)
		}
		rel, err := filepath.Rel(cwd, fixture.DBPath)
		if err != nil {
			t.Fatalf("compute the fixture database path relative to %s: %v", cwd, err)
		}
		if !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Skipf("fixture database at %s is reachable from %s without a leading .., so no traversal path to an existing file can be constructed", fixture.DBPath, cwd)
		}

		_, err = New(Options{DBPath: rel, AllowlistFlag: fixture.ConvA})
		if err == nil {
			t.Fatalf("New() opened the traversal path %q, want rejection before any filesystem touch", rel)
		}
		for _, want := range []string{rel, `contains a ".." segment`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("DataDir with leading .. segments", func(t *testing.T) {
		_, err := New(Options{Config: config.ServerConfig{DataDir: "../.."}})
		if err == nil {
			t.Fatalf("New() succeeded on the traversal data directory, want rejection")
		}
		for _, want := range []string{"../../slack.db", `contains a ".." segment`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})
}

// TestNew_DerivedSymlinkEscapeRejected pins FR-001's symlink-escape
// scenario: when the database path is derived from DataDir, a slack.db
// symlink that resolves outside the resolved DataDir fails startup naming
// the requested path, the resolved path, and the data directory it escaped.
// The target is a real, openable fixture database, so the boundary rule is
// the only thing that can refuse the open.
func TestNew_DerivedSymlinkEscapeRejected(t *testing.T) {
	fixture := SeedFixtureDB(t)
	dataDir := t.TempDir()
	linked := filepath.Join(dataDir, databaseFileName)
	if err := os.Symlink(fixture.DBPath, linked); err != nil {
		t.Fatalf("symlink %s -> %s: %v", linked, fixture.DBPath, err)
	}
	resolved, err := filepath.EvalSymlinks(fixture.DBPath)
	if err != nil {
		t.Fatalf("resolve the fixture database path %s: %v", fixture.DBPath, err)
	}
	resolvedDataDir, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		t.Fatalf("resolve the data directory %s: %v", dataDir, err)
	}

	_, err = New(Options{Config: config.ServerConfig{DataDir: dataDir}, AllowlistFlag: fixture.ConvA})
	if err == nil {
		t.Fatalf("New() succeeded on the symlink escaping the data directory, want rejection")
	}
	for _, want := range []string{linked, resolved, resolvedDataDir, "outside the resolved data directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
		}
	}
}

// TestNew_DatabaseFlagSymlinkResolvesAndChecksRegularFile pins the --db
// flag's half of FR-001's symlink discipline: an explicit path is exempt
// from the data-directory boundary — a symlink whose target sits outside
// any data directory still opens, on its resolved path — but it is not
// exempt from resolution or the regular-file check, which applies to the
// resolved target (a symlink to a directory fails naming the requested and
// resolved paths).
func TestNew_DatabaseFlagSymlinkResolvesAndChecksRegularFile(t *testing.T) {
	t.Run("symlink to a database opens on its resolved path", func(t *testing.T) {
		fixture := SeedFixtureDB(t)
		linked := filepath.Join(t.TempDir(), "linked.db")
		if err := os.Symlink(fixture.DBPath, linked); err != nil {
			t.Fatalf("symlink %s -> %s: %v", linked, fixture.DBPath, err)
		}

		server, err := New(Options{DBPath: linked, AllowlistFlag: fixture.ConvA})
		if err != nil {
			t.Fatalf("New() error = %v, want nil (an explicit --db path is boundary-exempt)", err)
		}
		defer func() {
			if err := server.Close(); err != nil {
				t.Errorf("server.Close() error = %v, want nil", err)
			}
		}()

		resolved, err := filepath.EvalSymlinks(linked)
		if err != nil {
			t.Fatalf("resolve the linked database path %s: %v", linked, err)
		}
		if server.dbPath != resolved {
			t.Errorf("server opened %q, want the symlink-resolved path %q", server.dbPath, resolved)
		}

		conversations, err := server.View().ListConversations()
		if err != nil {
			t.Fatalf("View().ListConversations() error = %v, want nil", err)
		}
		if got := conversationIDs(conversations); strings.Join(got, ",") != fixture.ConvA {
			t.Errorf("View().ListConversations() = %v, want exactly [%s]", got, fixture.ConvA)
		}
	})

	t.Run("symlink to a directory fails the regular-file check", func(t *testing.T) {
		target := t.TempDir()
		linked := filepath.Join(t.TempDir(), "linked-directory.db")
		if err := os.Symlink(target, linked); err != nil {
			t.Fatalf("symlink %s -> %s: %v", linked, target, err)
		}
		resolved, err := filepath.EvalSymlinks(linked)
		if err != nil {
			t.Fatalf("resolve the linked directory path %s: %v", linked, err)
		}

		_, err = New(Options{DBPath: linked})
		if err == nil {
			t.Fatalf("New() succeeded on a symlink to a directory, want the regular-file check to refuse it")
		}
		for _, want := range []string{linked, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})
}

// TestNew_NonRegularDatabasePathRejected pins FR-001's regular-file rule on
// paths that are neither database nor symlink: a directory and a fifo named
// by --db both fail startup naming the requested and resolved paths. The
// fifo is never opened — resolution stops at the stat — so the case cannot
// block.
func TestNew_NonRegularDatabasePathRejected(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("resolve the directory path %s: %v", dir, err)
		}

		_, err = New(Options{DBPath: dir})
		if err == nil {
			t.Fatalf("New() succeeded on a directory, want the regular-file check to refuse it")
		}
		for _, want := range []string{dir, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})

	t.Run("fifo", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "slack.db")
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatalf("create fifo at %s: %v", path, err)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("resolve the fifo path %s: %v", path, err)
		}

		_, err = New(Options{DBPath: path})
		if err == nil {
			t.Fatalf("New() succeeded on a fifo, want the regular-file check to refuse it")
		}
		for _, want := range []string{path, resolved, "not a regular file"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
			}
		}
	})
}

// TestNew_MalformedAllowlistFlagEntryRejected pins FR-003's malformed-ID
// scenario for the --allowlist flag: a bad entry — FR-003's traversal and
// SQL-injection shapes, a lowercase ID, or the empty segment a doubled or
// trailing comma produces — fails startup with an error naming the entry,
// its index, and the flag it came from. Every case runs against a DataDir
// with no database, so the pinned validation order (allowlist before path
// resolution) shows up as the flag error, not the absent-database error.
func TestNew_MalformedAllowlistFlagEntryRejected(t *testing.T) {
	cases := []struct {
		name  string
		flag  string
		index int
		entry string
	}{
		{"traversal-shaped entry", "C06ALPHA,../raw,C06BRAVO", 1, "../raw"},
		{"SQL-injection-shaped entry", `C06'; DROP TABLE messages; --`, 0, `C06'; DROP TABLE messages; --`},
		{"lowercase entry", "c06alpha", 0, "c06alpha"},
		{"empty segment from a doubled comma", "C06ALPHA,,C06BRAVO", 1, ""},
		{"empty segment from a trailing comma", "C06ALPHA,", 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(Options{
				Config:        config.ServerConfig{DataDir: t.TempDir()},
				AllowlistFlag: tc.flag,
			})
			if err == nil {
				t.Fatalf("New() accepted --allowlist %q, want the malformed entry to fail startup", tc.flag)
			}
			want := fmt.Sprintf("parse --allowlist flag: entry %d %q does not match %s", tc.index, tc.entry, conversationIDCharset)
			if err.Error() != want {
				t.Errorf("New() error = %q, want exactly %q", err.Error(), want)
			}
		})
	}
}

// TestNew_MalformedAccessConfigEntryRejected pins FR-003's malformed-ID
// scenario for the access-config file: an invalid entry fails startup with
// the loader's error naming the entry, its index, and the file it came from
// — the provenance the store's own View validation cannot supply. As with
// the flag cases, the DataDir holds no database, so the pinned precedence
// (allowlist before path resolution) shows up as the file error.
func TestNew_MalformedAccessConfigEntryRejected(t *testing.T) {
	cases := []struct {
		name  string
		entry string
	}{
		{"traversal-shaped entry", "../raw"},
		{"SQL-injection-shaped entry", `C06'; DROP TABLE messages; --`},
		{"lowercase entry", "c06alpha"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAccessConfigFile(t, []byte(`{"conversations": ["`+tc.entry+`"]}`))

			_, err := New(Options{Config: config.ServerConfig{
				DataDir:         t.TempDir(),
				MCPAccessConfig: path,
			}})
			if err == nil {
				t.Fatalf("New() accepted the access config carrying %q, want the malformed entry to fail startup", tc.entry)
			}
			want := fmt.Sprintf("parse MCP access config %q: conversations entry 0 %q does not match %s", path, tc.entry, conversationIDCharset)
			if err.Error() != want {
				t.Errorf("New() error = %q, want exactly %q", err.Error(), want)
			}
		})
	}
}

// TestNew_CredentialSettingsKeyRejected pins FR-002's validation rule at
// the New boundary: an unknown settings key naming a credential class — the
// legacy slackBotToken in its exact, case-folded, and disguised spellings —
// fails startup with an error naming the key. Every case runs against a
// DataDir with no database, so the pinned validation order (credentials
// first) shows up as the key error, not the absent-database error.
func TestNew_CredentialSettingsKeyRejected(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		class string
	}{
		{"legacy slackBotToken", "slackBotToken", "token"},
		{"case-folded SLACKBOTTOKEN", "SLACKBOTTOKEN", "token"},
		{"sessionCookie", "sessionCookie", "cookie"},
		{"apiKey", "apiKey", "apikey"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(Options{
				Config:              config.ServerConfig{DataDir: t.TempDir()},
				UnknownSettingsKeys: []string{tc.key},
			})
			if err == nil {
				t.Fatalf("New() accepted settings key %q, want the credential field rejected", tc.key)
			}
			for _, want := range []string{tc.key, tc.class, "credential material"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("New() error = %q, want it to name %q", err.Error(), want)
				}
			}
		})
	}
}

// TestNew_NonCredentialUnknownSettingsKeyAccepted pins the scope of FR-002's
// rejection: an unknown settings key that names no credential class — the
// loader's stale-key warning case (CC-FR-003) — passes through and the
// server starts. The gate is the credential vocabulary, not unknownness
// itself.
func TestNew_NonCredentialUnknownSettingsKeyAccepted(t *testing.T) {
	fixture := SeedFixtureDB(t)

	server, err := New(Options{
		Config:              config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		AllowlistFlag:       fixture.ConvA,
		UnknownSettingsKeys: []string{"someStaleSetting", "mcpEndpointDraft"},
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (a non-credential unknown key is a warning, not a refusal)", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	conversations, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("View().ListConversations() error = %v, want nil", err)
	}
	if got := conversationIDs(conversations); strings.Join(got, ",") != fixture.ConvA {
		t.Errorf("View().ListConversations() = %v, want exactly [%s]", got, fixture.ConvA)
	}
}

// TestNew_DatabaseReplacedUnderRunningServerKeepsSnapshot pins FR-005's
// database-replaced scenario: when get-out build's temp-DB swap renames a
// different database over the running server's slack.db, the already-open
// View keeps serving the original snapshot — the same listing, the same
// search hits, no error, no partial state — and only a server opened after
// the replacement serves the new content. The replacement database is
// schema-correct and cleanly closed through the same write path, so a
// failure to serve either snapshot is a lifecycle bug, not fixture noise.
func TestNew_DatabaseReplacedUnderRunningServerKeepsSnapshot(t *testing.T) {
	const replacementConvID = "C06FRESH"

	fixture := SeedFixtureDB(t)
	dataDir := filepath.Dir(fixture.DBPath)

	server, err := New(Options{
		Config:        config.ServerConfig{DataDir: dataDir},
		AllowlistFlag: fixture.ConvA + "," + fixture.ConvB,
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	pre, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("pre-replacement View().ListConversations() error = %v, want nil", err)
	}
	wantIDs := strings.Join([]string{fixture.ConvA, fixture.ConvB}, ",")
	if got := strings.Join(conversationIDs(pre), ","); got != wantIDs {
		t.Fatalf("pre-replacement listing = %v, want [%s]", got, wantIDs)
	}

	// The replacement database: valid, cleanly closed, and carrying one
	// conversation the original does not.
	replacement := filepath.Join(t.TempDir(), "slack.db")
	s, err := store.Open(replacement)
	if err != nil {
		t.Fatalf("open writable store for the replacement database: %v", err)
	}
	if err := s.PutConversations([]store.Conversation{
		{ID: replacementConvID, Name: "fresh", Type: models.ConversationTypeChannel},
	}); err != nil {
		t.Fatalf("seed the replacement conversation: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close the replacement store: %v", err)
	}

	// The atomic swap itself — get-out build's temp-DB rename.
	if err := os.Rename(replacement, fixture.DBPath); err != nil {
		t.Fatalf("rename %s over %s: %v", replacement, fixture.DBPath, err)
	}

	// The already-open server keeps serving the original snapshot: the same
	// listing and the same data-level search distribution, with no error
	// and no partial state.
	post, err := server.View().ListConversations()
	if err != nil {
		t.Fatalf("post-replacement View().ListConversations() error = %v, want nil (the original snapshot stays queryable)", err)
	}
	if got := strings.Join(conversationIDs(post), ","); got != wantIDs {
		t.Errorf("post-replacement listing = %v, want the original snapshot [%s]", got, wantIDs)
	}
	hits, err := server.View().Search(fixture.TermPlain, store.SearchOptions{})
	if err != nil {
		t.Fatalf("post-replacement View().Search(%q) error = %v, want nil (the original snapshot stays queryable)", fixture.TermPlain, err)
	}
	conversationsPerHit := map[string]int{}
	for _, hit := range hits {
		conversationsPerHit[hit.ConversationID]++
	}
	if len(hits) != 4 || conversationsPerHit[fixture.ConvA] != 3 || conversationsPerHit[fixture.ConvB] != 1 {
		t.Errorf("post-replacement search hits = %d (%v), want the fixture's TermPlain distribution: 4 hits, %s x3 and %s x1", len(hits), conversationsPerHit, fixture.ConvA, fixture.ConvB)
	}

	// A server opened after the replacement serves the new content: the new
	// conversation is visible and the original's conversations are gone.
	fresh, err := New(Options{
		Config:        config.ServerConfig{DataDir: dataDir},
		AllowlistFlag: replacementConvID + "," + fixture.ConvA,
	})
	if err != nil {
		t.Fatalf("New() after the replacement error = %v, want nil (the replacement database is schema-correct and cleanly closed)", err)
	}
	defer func() {
		if err := fresh.Close(); err != nil {
			t.Errorf("fresh.Close() error = %v, want nil", err)
		}
	}()
	freshConversations, err := fresh.View().ListConversations()
	if err != nil {
		t.Fatalf("fresh View().ListConversations() error = %v, want nil", err)
	}
	if got := conversationIDs(freshConversations); strings.Join(got, ",") != replacementConvID {
		t.Errorf("fresh listing = %v, want exactly [%s] (the new content; the original conversations are gone)", got, replacementConvID)
	}
}

// TestNew_ThreadsWorkspaceURLIntoPresenter pins the task 5.1 permalink
// wiring at the Options boundary: New constructs the server's Presenter
// from Options.WorkspaceURL — the argument the dispatch closure's
// srv.Presenter() hands every tool handler — so a configured workspace URL
// turns on response permalinks (mcp-presentation FR-003) and an empty one
// selects no-permalinks mode. A malformed URL fails startup naming the
// setting, re-checking what config.LoadSettings already validated so
// library callers that bypass the loader get the same guarantee.
func TestNew_ThreadsWorkspaceURLIntoPresenter(t *testing.T) {
	fixture := SeedFixtureDB(t)

	server, err := New(Options{
		Config:       config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		WorkspaceURL: "https://acme.slack.com",
	})
	if err != nil {
		t.Fatalf("New() error = %v, want nil (a valid workspace URL is startup-valid)", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Errorf("server.Close() error = %v, want nil", err)
		}
	}()

	presenter := server.Presenter()
	if presenter == nil {
		t.Fatal("server.Presenter() = nil, want the presenter New built from Options.WorkspaceURL")
	}
	// The permalink form mcp-presentation FR-003 fixes: the URL's parsed
	// scheme and host, the archives path, and the dot-stripped ts — never
	// raw settings text, so a path or query in the setting cannot inject.
	presented := presenter.PresentMessage(store.Message{ConversationID: "C06SERVE", TS: "1796115600.000001"}, nil)
	if presented.Permalink != "https://acme.slack.com/archives/C06SERVE/p1796115600000001" {
		t.Errorf("presented permalink = %q, want the acme workspace archives form", presented.Permalink)
	}

	// An absent workspace URL is the valid no-permalinks mode: the
	// presenter exists and presents without permalinks.
	bare, err := New(Options{
		Config: config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
	})
	if err != nil {
		t.Fatalf("New() without a workspace URL error = %v, want nil (empty is the no-permalinks mode)", err)
	}
	defer func() {
		if err := bare.Close(); err != nil {
			t.Errorf("bare.Close() error = %v, want nil", err)
		}
	}()
	if presented := bare.Presenter().PresentMessage(store.Message{ConversationID: "C06SERVE", TS: "1796115600.000001"}, nil); presented.Permalink != "" {
		t.Errorf("no-workspace-URL permalink = %q, want empty (no-permalinks mode)", presented.Permalink)
	}

	// A malformed workspace URL fails startup naming the setting.
	if _, err := New(Options{
		Config:       config.ServerConfig{DataDir: filepath.Dir(fixture.DBPath)},
		WorkspaceURL: "https://example.com",
	}); err == nil || !strings.Contains(err.Error(), "slackWorkspaceUrl") {
		t.Errorf("New() with a malformed workspace URL error = %v, want the startup validation naming slackWorkspaceUrl", err)
	}
}
