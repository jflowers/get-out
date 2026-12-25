package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// seedMessage inserts one message row through raw SQL so lifecycle tests
// have content to query back without depending on the typed write path.
func seedMessage(t *testing.T, db *sql.DB) {
	t.Helper()
	const insert = `INSERT INTO messages (
		team_id, conversation_id, ts, thread_ts, user_id, subtype, text,
		deleted, redacted, redaction_categories, edited, reactions, files,
		attachments, collected_at, collector_host, content_sha256
	) VALUES (
		'T06SEED', 'C06SEED', '1775347200.000100', NULL, 'U06SEED', NULL,
		'seeded text survives', 0, 0, '[]', NULL, '[]', '[]', '[]',
		'2026-12-05T00:00:00Z', 'seed-host', 'sha256:seed'
	)`
	if _, err := db.Exec(insert); err != nil {
		t.Fatalf("seed message row: %v", err)
	}
}

// crashLeftovers copies the open database at src and its non-empty
// write-ahead log to dst, deliberately without the shared-memory index —
// byte for byte the state an unclean shutdown leaves behind: latest commits
// living only in the WAL, needing recovery before the database is usable.
func crashLeftovers(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read live database: %v", err)
	}
	wal, err := os.ReadFile(sidecarPath(src, "-wal"))
	if err != nil {
		t.Fatalf("read live write-ahead log: %v", err)
	}
	if len(wal) == 0 {
		t.Fatalf("seeded write-ahead log at %s is empty: nothing to recover from", sidecarPath(src, "-wal"))
	}
	if err := os.WriteFile(dst, data, dbPerm); err != nil {
		t.Fatalf("write crashed database copy: %v", err)
	}
	if err := os.WriteFile(sidecarPath(dst, "-wal"), wal, dbPerm); err != nil {
		t.Fatalf("write crashed write-ahead log copy: %v", err)
	}
}

// fileChecksum digests the database file so a test can prove an open that
// must not modify the database left every byte untouched.
func fileChecksum(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s for checksum: %v", path, err)
	}
	return sha256.Sum256(data)
}

// TestOpen_CreatesOwnerOnlyDatabaseAndDirectories pins the creation half of
// store-schema FR-008: a fresh writable open creates parent directories at
// 0700 and the database file at 0600 through the O_EXCL pre-create, runs
// with WAL journaling active, and leaves sidecars never more permissive than
// 0600 while the store is open. It also proves the clean close checkpoints:
// the sidecar pair Close leaves behind is empty and 0600, and Close is
// idempotent.
func TestOpen_CreatesOwnerOnlyDatabaseAndDirectories(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "store.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open fresh store: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat created database: %v", err)
	}
	if got := info.Mode().Perm(); got != dbPerm {
		t.Errorf("created database mode = %o, want %o", got, dbPerm)
	}

	dirInfo, err := os.Stat(filepath.Join(dir, "nested"))
	if err != nil {
		t.Fatalf("stat created parent directory: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != dbDirPerm {
		t.Errorf("created parent directory mode = %o, want %o", got, dbDirPerm)
	}

	var journalMode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want %q", journalMode, "wal")
	}

	// The migration wrote through the WAL, so both sidecars exist while the
	// store is open; neither may be more permissive than 0600.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := sidecarPath(path, suffix)
		sidecarInfo, err := os.Stat(sidecar)
		if err != nil {
			t.Fatalf("stat sidecar %s while the store is open: %v", sidecar, err)
		}
		if got := sidecarInfo.Mode().Perm(); got&^dbPerm != 0 {
			t.Errorf("sidecar %s mode = %o, more permissive than %o", sidecar, got, dbPerm)
		}
	}

	if err := s.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close must be idempotent, got: %v", err)
	}

	// The close checkpointed the WAL away and re-marked the cleanly-closed
	// state on disk: SQLite deletes both sidecars when the last connection
	// closes, and Close recreates the pair empty and owner-only, because a
	// read-only open with no write permission needs them to already exist.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := sidecarPath(path, suffix)
		sidecarInfo, err := os.Stat(sidecar)
		if err != nil {
			t.Fatalf("stat sidecar %s after a clean close: %v", sidecar, err)
		}
		if sidecarInfo.Size() != 0 {
			t.Errorf("sidecar %s holds %d bytes after a clean close; want 0", sidecar, sidecarInfo.Size())
		}
		if got := sidecarInfo.Mode().Perm(); got != dbPerm {
			t.Errorf("sidecar %s mode after a clean close = %o, want %o", sidecar, got, dbPerm)
		}
	}
}

// TestOpen_TightensPreExistingPermissiveFiles pins the enforcement half of
// store-schema FR-008: a database file and sidecars restored outside the
// store at 0644 (as cp or scp leave them) are tightened to 0600 by a
// writable open. Enforcement is not creation-only.
func TestOpen_TightensPreExistingPermissiveFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	paths := []string{path, sidecarPath(path, "-wal"), sidecarPath(path, "-shm")}
	for _, p := range paths {
		if err := os.WriteFile(p, nil, dbPerm); err != nil {
			t.Fatalf("pre-create %s: %v", p, err)
		}
		// Chmod after create so the 0644 setup holds whatever the umask is.
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatalf("loosen %s to 0644: %v", p, err)
		}
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open pre-existing permissive database: %v", err)
	}
	defer s.Close()

	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s after open: %v", p, err)
		}
		if got := info.Mode().Perm(); got != dbPerm {
			t.Errorf("%s mode after writable open = %o, want %o", p, got, dbPerm)
		}
	}
}

// TestOpen_RejectsEmptyAndTraversalPaths pins store-schema FR-009: an empty
// path and a traversal path (../../../etc/get-out.db) are rejected before
// anything is created on disk, while a path whose .. elements Clean resolves
// away still opens — the guarantee is traversal safety, not location.
func TestOpen_RejectsEmptyAndTraversalPaths(t *testing.T) {
	t.Run("empty path", func(t *testing.T) {
		s, err := Open("")
		if err == nil {
			s.Close()
			t.Fatalf("Open with an empty path: want an error, got nil")
		}
		if !strings.Contains(err.Error(), "empty") {
			t.Errorf("error must name the empty path as the cause, got: %v", err)
		}
		if s != nil {
			t.Errorf("Open with an empty path must return a nil store")
		}
	})

	t.Run("traversal path", func(t *testing.T) {
		// Run from a directory nested three levels inside the temp
		// area so ../../../ resolves back inside it on every
		// platform. On Linux CI runners t.TempDir() is only
		// /tmp/<test>/001 deep, where ../../../etc would escape to
		// the real /etc and the not-created assertions below could
		// never hold; the store rejects the path before any
		// filesystem touch, so only the assertions need a
		// controlled resolution target.
		tmp := t.TempDir()
		cwd := filepath.Join(tmp, "nest", "three", "levels")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatalf("setup: %v", err)
		}
		t.Chdir(cwd)
		const rel = "../../../etc/get-out.db"

		s, err := Open(rel)
		if err == nil {
			s.Close()
			t.Fatalf("Open with traversal path %s: want an error, got nil", rel)
		}
		if !strings.Contains(err.Error(), rel) {
			t.Errorf("error must name the offending path %s, got: %v", rel, err)
		}
		if s != nil {
			t.Errorf("Open with a traversal path must return a nil store")
		}
		if _, err := os.Stat(rel); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("rejected open must create no file at %s", rel)
		}
		if _, err := os.Stat(filepath.Join(tmp, "etc")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("rejected open must create no directory at %s", filepath.Join(tmp, "etc"))
		}
	})

	t.Run("cleanable path", func(t *testing.T) {
		dir := t.TempDir()
		// Deliberately uncleaned: filepath.Join would clean it away.
		path := filepath.Join(dir, "sub") + "/../store.db"

		s, err := Open(path)
		if err != nil {
			t.Fatalf("Open with cleanable path %s: %v", path, err)
		}
		defer s.Close()

		if _, err := os.Stat(filepath.Join(dir, "store.db")); err != nil {
			t.Errorf("cleaned path must resolve inside the root: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "sub")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the resolved-away sub directory must not be created")
		}
	})
}

// TestOpenReadOnly_ServesCleanlyClosedDatabaseWithoutWriteAccess pins the
// close-to-serve contract of store-schema FR-008 and design decision 13: a
// database populated and closed by a writable store opens read-only and
// serves queries with no write permission on the file, its directory, or the
// sidecar pair Close left behind — SQLite only opens a WAL-mode database
// read-only when the -wal and -shm files already exist, so denying write
// access everywhere proves the read path truly writes nothing.
func TestOpenReadOnly_ServesCleanlyClosedDatabaseWithoutWriteAccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	seedMessage(t, s.db)
	if err := s.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}

	before := fileChecksum(t, path)

	// Deny write access on the database file, its directory, and both
	// sidecars; restore the modes before t.TempDir's own cleanup tries to
	// remove them (directory write permission is what unlink needs).
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatalf("deny write on database: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("deny write on database directory: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(sidecarPath(path, suffix), 0o400); err != nil {
			t.Fatalf("deny write on %s sidecar: %v", suffix, err)
		}
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, dbDirPerm); err != nil {
			t.Errorf("restore directory mode: %v", err)
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Chmod(path+suffix, dbPerm); err != nil {
				t.Errorf("restore mode of %s%s: %v", path, suffix, err)
			}
		}
	})

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("read-only open after a clean close: %v", err)
	}

	var count int
	if err := ro.db.QueryRow(`SELECT count(*) FROM messages`).Scan(&count); err != nil {
		ro.Close()
		t.Fatalf("read-only query: %v", err)
	}
	var text string
	if err := ro.db.QueryRow(`SELECT text FROM messages`).Scan(&text); err != nil {
		ro.Close()
		t.Fatalf("read-only query: %v", err)
	}
	if count != 1 || text != "seeded text survives" {
		t.Errorf("read-only query = %d rows, text %q; want 1 row, %q", count, text, "seeded text survives")
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("close read-only store: %v", err)
	}

	// The read-only open wrote nothing: the database file is byte-for-byte
	// untouched and the write-ahead log it leaves behind is still empty.
	if after := fileChecksum(t, path); !bytes.Equal(before[:], after[:]) {
		t.Errorf("read-only open modified the database file")
	}
	if walInfo, err := os.Stat(sidecarPath(path, "-wal")); err != nil {
		t.Fatalf("stat write-ahead log after read-only open: %v", err)
	} else if walInfo.Size() != 0 {
		t.Errorf("write-ahead log holds %d bytes after a read-only open; want 0", walInfo.Size())
	}
}

// TestOpenReadOnly_RefusesDatabaseNeedingWALRecovery pins the recovery half
// of store-schema FR-008: a database with a non-empty WAL and no
// shared-memory index (an unclean shutdown's leftovers) fails the read-only
// open with a clear error naming WAL recovery, while a writable open of the
// same database recovers it through SQLite's normal WAL replay.
func TestOpenReadOnly_RefusesDatabaseNeedingWALRecovery(t *testing.T) {
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.db")

	s, err := Open(livePath)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	seedMessage(t, s.db)

	// Copy the unclean state while the store still holds the seeded commits
	// in its WAL, then close the live store (its own checkpoint cleans only
	// its sidecars, not the copy).
	crashedPath := filepath.Join(dir, "crashed.db")
	crashLeftovers(t, livePath, crashedPath)
	if err := s.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}

	ro, err := OpenReadOnly(crashedPath)
	if err == nil {
		ro.Close()
		t.Fatalf("read-only open of a database needing WAL recovery: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "WAL recovery") {
		t.Errorf("error must name the WAL recovery requirement, got: %v", err)
	}
	if ro != nil {
		t.Errorf("failed read-only open must return a nil store")
	}

	// The writable open of the same database recovers the WAL and serves
	// the seeded commit.
	recovered, err := Open(crashedPath)
	if err != nil {
		t.Fatalf("writable open must recover the database: %v", err)
	}
	defer recovered.Close()

	var text string
	if err := recovered.db.QueryRow(
		`SELECT text FROM messages WHERE ts = '1775347200.000100'`,
	).Scan(&text); err != nil {
		t.Fatalf("query the recovered database: %v", err)
	}
	if text != "seeded text survives" {
		t.Errorf("recovered row text = %q, want %q: the WAL frames must replay", text, "seeded text survives")
	}
}

// TestOpenReadOnly_AcceptsOlderVersionRefusesNewer pins the version-skew
// rule (009 contracts/embeddings.md, spec-review finding 11): a read-only
// open never migrates, refuses only a schema version newer than the binary
// expects — naming both versions and leaving the file byte-for-byte
// unmodified — and accepts an older database, whose missing
// optional-feature tables surface per-query as ErrNoSuchTable instead of
// failing the open (FR-011).
func TestOpenReadOnly_AcceptsOlderVersionRefusesNewer(t *testing.T) {
	expected, err := currentSchemaVersion()
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}

	t.Run("older than the binary opens and degrades per-query", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "store.db")

		// Build a genuine version-1 database — the state a pre-embeddings
		// binary leaves behind — by applying only the embedded 0001 script
		// through the real loader, not a paraphrase of it.
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatalf("open raw connection: %v", err)
		}
		initScript, err := fs.ReadFile(migrationsFS, "migrations/0001_init.sql")
		if err != nil {
			t.Fatalf("read embedded 0001_init.sql: %v", err)
		}
		v1 := fstest.MapFS{"migrations/0001_init.sql": &fstest.MapFile{Data: initScript}}
		if err := migrateFS(db, v1); err != nil {
			t.Fatalf("build a version-1 database from the embedded 0001 script: %v", err)
		}
		seedVersionOneRows(t, db)
		if err := db.Close(); err != nil {
			t.Fatalf("close the version-1 database: %v", err)
		}

		before := fileChecksum(t, path)

		ro, err := OpenReadOnly(path)
		if err != nil {
			t.Fatalf("read-only open of a version-1 database: want success, got: %v", err)
		}
		defer ro.Close()

		// The v1 tables still serve: the five existing tools' surface is
		// intact on a pre-embeddings database.
		var messages int
		if err := ro.db.QueryRow(`SELECT count(*) FROM messages`).Scan(&messages); err != nil {
			t.Fatalf("query messages on a version-1 database: %v", err)
		}
		if messages != 1 {
			t.Errorf("messages on a version-1 database = %d, want 1 (the seeded row)", messages)
		}

		// The optional embeddings feature degrades per-query, never at
		// open: the absent table surfaces as ErrNoSuchTable (FR-011).
		embeddings, err := NewBLOBEmbeddingsStore(ro, 2)
		if err != nil {
			t.Fatalf("construct embeddings store over a read-only version-1 store: %v", err)
		}
		if _, err := embeddings.Count(context.Background()); !errors.Is(err, ErrNoSuchTable) {
			t.Errorf("Count on a database without message_embeddings = %v, want an error wrapping ErrNoSuchTable", err)
		}

		if after := fileChecksum(t, path); !bytes.Equal(before[:], after[:]) {
			t.Errorf("read-only open of an older database modified the database file")
		}
	})

	t.Run("newer than the binary is refused", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "store.db")

		s, err := Open(path)
		if err != nil {
			t.Fatalf("open writable store: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("close writable store: %v", err)
		}

		// Tamper the stored version through a raw writable connection;
		// the value is an int from this test, never caller text.
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatalf("open raw connection: %v", err)
		}
		if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, expected+98)); err != nil {
			t.Fatalf("stamp tampered user_version: %v", err)
		}
		if err := raw.Close(); err != nil {
			t.Fatalf("close raw connection: %v", err)
		}

		before := fileChecksum(t, path)

		ro, err := OpenReadOnly(path)
		if err == nil {
			ro.Close()
			t.Fatalf("read-only open with stored version %d: want an error, got nil", expected+98)
		}
		if !strings.Contains(err.Error(), strconv.Itoa(expected+98)) ||
			!strings.Contains(err.Error(), strconv.Itoa(expected)) {
			t.Errorf("error must name the stored version %d and the expected version %d, got: %v", expected+98, expected, err)
		}
		if ro != nil {
			t.Errorf("failed read-only open must return a nil store")
		}

		if after := fileChecksum(t, path); !bytes.Equal(before[:], after[:]) {
			t.Errorf("refused read-only open modified the database file")
		}
		// SQLite's read machinery may create or initialize the
		// shared-memory index — a transient cache of the (empty) WAL,
		// not the database — but nothing may be written through the
		// write-ahead log itself.
		if walInfo, err := os.Stat(sidecarPath(path, "-wal")); err == nil && walInfo.Size() != 0 {
			t.Errorf("refused read-only open wrote %d bytes to the write-ahead log; want 0", walInfo.Size())
		}
	})
}

// TestClose_ReturnsBusyCheckpointError pins store-schema FR-008's
// "checkpoint failure is returned, not swallowed" scenario: with a read
// transaction open on a second connection — a snapshot spanning the frames
// the seeded commits left in the write-ahead log — Close's TRUNCATE
// checkpoint cannot reset the log, and the busy outcome surfaces as an
// error naming the busy checkpoint rather than being silently dropped.
func TestClose_ReturnsBusyCheckpointError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	seedMessage(t, s.db)

	// The second connection holds a read transaction whose snapshot spans
	// the seeded WAL frames, pinning them against a truncating checkpoint.
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open the reader connection: %v", err)
	}
	readTx, err := reader.Begin()
	if err != nil {
		t.Fatalf("begin the reader's transaction: %v", err)
	}
	var count int
	if err := readTx.QueryRow(`SELECT count(*) FROM messages`).Scan(&count); err != nil {
		t.Fatalf("take the reader's snapshot: %v", err)
	}
	t.Cleanup(func() {
		if err := readTx.Rollback(); err != nil {
			t.Errorf("roll back the reader's transaction: %v", err)
		}
		if err := reader.Close(); err != nil {
			t.Errorf("close the reader connection: %v", err)
		}
	})

	err = s.Close()
	if err == nil {
		t.Fatalf("Close with a concurrent reader: want the busy checkpoint error, got nil")
	}
	if !strings.Contains(err.Error(), "busy") || !strings.Contains(err.Error(), "checkpoint") {
		t.Errorf("Close error must name the busy checkpoint, got: %v", err)
	}
}

// TestOpen_DirectoryPathsAreRejected pins the directory guard on both open
// modes: a path that names a directory fails the writable open through
// prepareDatabaseFile's tightenFileMode check and the read-only open
// through its own stat check, each with an error naming the directory, and
// neither returns a store.
func TestOpen_DirectoryPathsAreRejected(t *testing.T) {
	dir := t.TempDir()
	dbDir := filepath.Join(dir, "store.db")
	if err := os.Mkdir(dbDir, dbDirPerm); err != nil {
		t.Fatalf("create the directory at the database path: %v", err)
	}

	t.Run("writable open", func(t *testing.T) {
		s, err := Open(dbDir)
		if err == nil {
			s.Close()
			t.Fatalf("writable Open of a directory: want an error, got nil")
		}
		if !strings.Contains(err.Error(), "is a directory") {
			t.Errorf("error must name the directory, got: %v", err)
		}
		if s != nil {
			t.Errorf("failed writable open must return a nil store")
		}
	})

	t.Run("read-only open", func(t *testing.T) {
		ro, err := OpenReadOnly(dbDir)
		if err == nil {
			ro.Close()
			t.Fatalf("read-only Open of a directory: want an error, got nil")
		}
		if !strings.Contains(err.Error(), "is a directory") {
			t.Errorf("error must name the directory, got: %v", err)
		}
		if ro != nil {
			t.Errorf("failed read-only open must return a nil store")
		}
	})
}

// TestOpenReadOnly_RefusesUnusablePaths pins the read-only open's refusals
// before any row is served: a path the store never accepts, a database that
// does not exist (a read-only open must not create one), and a file that is
// not a SQLite database. Each names its cause and returns no store.
func TestOpenReadOnly_RefusesUnusablePaths(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, bytes.Repeat([]byte("not a database\n"), 100), dbPerm); err != nil {
		t.Fatalf("write the non-database file: %v", err)
	}

	tests := []struct {
		name, path, wantErr string
		wantIs              error
	}{
		{name: "empty path", path: "", wantErr: "open store read-only"},
		{name: "traversal path", path: "../outside.db", wantErr: "open store read-only"},
		{name: "missing database", path: missing, wantErr: "stat database", wantIs: fs.ErrNotExist},
		{name: "not a database", path: garbage, wantErr: "read schema version"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ro, err := OpenReadOnly(tt.path)
			if err == nil {
				ro.Close()
				t.Fatalf("OpenReadOnly(%q): want an error, got nil", tt.path)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("OpenReadOnly(%q) error = %v, want it to contain %q", tt.path, err, tt.wantErr)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("OpenReadOnly(%q) error = %v, want it to wrap %v", tt.path, err, tt.wantIs)
			}
			if ro != nil {
				t.Errorf("OpenReadOnly(%q) returned a store with its error", tt.path)
			}
		})
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read-only open created %s (stat error %v), want it left absent", missing, err)
	}
}

// TestClose_NilAndRepeatedCloseReturnNil pins the idempotence half of
// Close's contract on every handle a caller can hold: nil, already closed,
// and read-only.
func TestClose_NilAndRepeatedCloseReturnNil(t *testing.T) {
	var none *Store
	if err := none.Close(); err != nil {
		t.Errorf("Close on a nil store = %v, want nil", err)
	}

	path := filepath.Join(t.TempDir(), "store.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close = %v, want nil", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if s.db != nil {
		t.Errorf("Close left the database handle set")
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	if err := ro.Close(); err != nil {
		t.Errorf("Close on a read-only store = %v, want nil", err)
	}
	if ro.db != nil {
		t.Errorf("Close left the read-only database handle set")
	}
}

// TestRunWriteTx_RefusesStoresItCannotWrite pins runWriteTx's guard: on a
// nil, closed or read-only store it fails naming the operation, and never
// calls fn.
func TestRunWriteTx_RefusesStoresItCannotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	closed, err := Open(path)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	defer readOnly.Close()

	tests := []struct {
		name    string
		store   *Store
		wantErr string
	}{
		{"nil store", nil, "put things: store is closed"},
		{"closed store", closed, "put things: store is closed"},
		{"read-only store", readOnly, "put things: store is read-only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			err := tt.store.runWriteTx("put things", func(*sql.Tx) error {
				called = true
				return nil
			})
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("runWriteTx = %v, want %q", err, tt.wantErr)
			}
			if called {
				t.Errorf("runWriteTx called fn on a store it cannot write")
			}
		})
	}
}

// TestRunWriteTx_FailureRollsBack pins store-schema FR-004's batch
// atomicity: when fn fails after a write, the row is gone and the cause is
// returned, and when the rollback fails too, both errors are reported.
func TestRunWriteTx_FailureRollsBack(t *testing.T) {
	const insertUser = `INSERT INTO users (id, display_name, real_name, deleted, is_bot) VALUES ('U06TX', 'tx', 'tx', 0, 0)`
	errCause := errors.New("second statement failed")

	s, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	defer s.Close()

	err = s.runWriteTx("put things", func(tx *sql.Tx) error {
		if _, err := tx.Exec(insertUser); err != nil {
			t.Fatalf("insert inside the transaction: %v", err)
		}
		return errCause
	})
	if !errors.Is(err, errCause) {
		t.Errorf("runWriteTx = %v, want it to wrap fn's error", err)
	}
	var users int
	if err := s.db.QueryRow(`SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if users != 0 {
		t.Errorf("users after a failed batch = %d, want 0 (rolled back)", users)
	}

	// fn ends the transaction itself, so runWriteTx's own rollback fails.
	err = s.runWriteTx("put things", func(tx *sql.Tx) error {
		if err := tx.Rollback(); err != nil {
			t.Fatalf("roll back early: %v", err)
		}
		return errCause
	})
	if !errors.Is(err, errCause) || !errors.Is(err, sql.ErrTxDone) {
		t.Errorf("runWriteTx = %v, want both fn's error and the rollback failure", err)
	}

	// The same early end with no error from fn surfaces as a commit failure.
	err = s.runWriteTx("put things", func(tx *sql.Tx) error { return tx.Rollback() })
	if !errors.Is(err, sql.ErrTxDone) || !strings.Contains(err.Error(), "commit") {
		t.Errorf("runWriteTx = %v, want the commit failure", err)
	}
}
