package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Permission constants (SC-005: constants rather than literals) implement
// the store's owner-only file discipline — the same class of data and the
// same constitution VI method (b) pattern as the raw JSONL tree (design
// decision 13). The database file and its WAL sidecars carry message
// content, so they are never group- or world-readable; the parent
// directories exist only to contain them.
const (
	// dbPerm is the mode of the database file and of its -wal and -shm
	// sidecars while a writable store is open (store-schema FR-008).
	dbPerm fs.FileMode = 0o600

	// dbDirPerm is the mode of directories created for the database file.
	// The umask can only remove bits, so a created directory is never more
	// permissive than this.
	dbDirPerm fs.FileMode = 0o700
)

// Store is an open handle to the Slack archive database (design decision 1).
// A Store comes from Open, which owns the writable lifecycle — create,
// migrate, checkpoint — or from OpenReadOnly, which serves queries without
// write access. The transactional write path and the allowlist-gated View
// are layered onto this type by later phases of this change; the Store
// itself exposes no method that returns message or conversation content.
// Close releases the handle and is idempotent.
type Store struct {
	// db is the database/sql handle. It is nil after Close.
	db *sql.DB

	// path is the validated, filepath.Clean'd database file path.
	path string

	// writable reports whether the handle may write. It gates the
	// Close-time WAL checkpoint, which a read-only handle must never run.
	writable bool
}

// Open opens the Slack archive database at path for writing, creating it and
// its parent directories when absent, and returns a Store ready for the
// write path. The database file is pre-created with mode 0600 through an
// O_EXCL create, so SQLite's umask default never applies to a file this
// package creates; a pre-existing database file — and the -wal and -shm
// sidecars once WAL journaling is active — is verified and tightened to
// 0600 whenever more permissive (store-schema FR-008). The store runs with
// journal_mode = WAL so builds write while readers query, pending
// migrations are applied before Open returns, and Close checkpoints the WAL
// so a later read-only open needs no write access and no recovery (design
// decision 13). A database whose stored schema version is newer than the
// binary's highest embedded migration — a downgraded binary — is refused
// with an error naming both versions rather than opened writable against an
// unknown schema. An empty path, or one whose filepath.Clean form still
// contains a .. element, is rejected before anything is created on disk
// (store-schema FR-009, SC-003/SC-004).
func Open(path string) (*Store, error) {
	clean, err := cleanStorePath("open store", path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, dbDirPerm); err != nil {
		return nil, fmt.Errorf("open store: create parent directory %s: %w", dir, err)
	}
	if err := prepareDatabaseFile(clean); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", fileURI(clean))
	if err != nil {
		return nil, fmt.Errorf("open store: open database %s: %w", clean, err)
	}
	// One connection serializes the transactional write path and guarantees
	// the Close-time TRUNCATE checkpoint runs against an otherwise idle
	// pool; the concurrency WAL buys is cross-process (build writing while
	// serve reads), not same-process connection fan-out.
	db.SetMaxOpenConns(1)
	// journal_mode = WAL is persistent in the database header. The pragma
	// returns the mode it set; anything but "wal" would silently void the
	// Close checkpoint contract, so it is verified rather than assumed.
	var journalMode string
	if err := db.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&journalMode); err != nil {
		db.Close()
		return nil, fmt.Errorf("open store: set journal_mode = WAL on %s: %w", clean, err)
	}
	if journalMode != "wal" {
		db.Close()
		return nil, fmt.Errorf("open store: journal_mode = WAL on %s returned %q, want %q", clean, journalMode, "wal")
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("open store: migrate %s: %w", clean, err)
	}
	// WAL is now active and the migrations wrote through it, so every
	// sidecar that exists — ones SQLite created during this open, and ones
	// an unclean shutdown left behind — is present and can be tightened.
	// Sidecars that first appear during later batch writes are the write
	// path's responsibility; Open only enforces the state it produced.
	if err := tightenSidecars("open store", clean); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: clean, writable: true}, nil
}

// OpenReadOnly opens the database at path through a read-only SQLite
// connection (mode=ro) for the query surface. It never migrates and never
// writes — not the schema, not the file mode, not a shared-memory index —
// so it works with no write permission on the file or its directory, which
// is how the serving path of get-out runs (design decision 13). A database
// whose schema version is newer than the version this binary expects — a
// binary downgraded below the database it faces — is refused with an error
// naming both versions, so a reader never serves a schema it does not
// understand. A database with an older version is valid and opens: schema
// versions grow only by adding optional features, so a pre-embeddings
// database (user_version 1) serves every v1 table while the feature the
// missing migration's tables would back degrades at query time — the
// embeddings store surfaces its absent table as ErrNoSuchTable, which the
// serving path translates into semantic_search's FR-011 unavailable
// condition — never an open failure (009 contracts/embeddings.md,
// spec-review finding 11: refusing older databases would break US3's
// optional-feature guarantee and regress the five existing tools on
// pre-change databases). A database that requires
// WAL recovery — a non-empty write-ahead log with no valid shared-memory
// index, as an unclean shutdown leaves — is refused with a clear error
// rather than served; open the database writable once to recover it
// (store-schema FR-008).
func OpenReadOnly(path string) (*Store, error) {
	clean, err := cleanStorePath("open store read-only", path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(clean)
	if err != nil {
		return nil, fmt.Errorf("open store read-only: stat database %s: %w", clean, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("open store read-only: %s is a directory, not a database file", clean)
	}
	if err := refuseUncleanWAL(clean); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", readOnlyURI(clean))
	if err != nil {
		return nil, fmt.Errorf("open store read-only: open database %s: %w", clean, err)
	}
	// Reading the schema version is the first statement, so an unusable
	// database surfaces here rather than mid-query.
	stored, err := userVersion(db)
	if err != nil {
		db.Close()
		var sqliteErr *sqlite.Error
		if errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_READONLY_RECOVERY {
			return nil, fmt.Errorf("open store read-only: %s requires WAL recovery, which a read-only connection cannot perform; open the database writable once to recover it: %w", clean, err)
		}
		return nil, fmt.Errorf("open store read-only: read schema version of %s: %w", clean, err)
	}
	expected, err := currentSchemaVersion()
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open store read-only: %w", err)
	}
	// Only a newer schema is refused. An older database is valid: schema
	// versions grow by adding optional features, and the feature a missing
	// migration would have added degrades at query time — the embeddings
	// store reports its absent table as ErrNoSuchTable, which the serving
	// path maps to semantic_search's FR-011 unavailable condition —
	// instead of failing the open. Refusing older databases would break
	// US3's optional-feature guarantee and regress the five existing tools
	// on pre-change databases (009 contracts/embeddings.md, spec-review
	// finding 11).
	if stored > expected {
		db.Close()
		return nil, fmt.Errorf("open store read-only: database schema version is %d, newer than the version %d this binary expects; upgrade get-out to read it", stored, expected)
	}
	return &Store{db: db, path: clean, writable: false}, nil
}

// Close releases the store's database handle. On a writable store it first
// checkpoints the WAL with wal_checkpoint(TRUNCATE), leaving the database
// file self-contained so a later read-only open needs no write access on
// the file or its directory and no WAL recovery (design decision 13). It
// then re-creates the empty -wal and -shm sidecars SQLite just deleted: a
// WAL-mode database opens read-only without write permission only when
// those files already exist and are readable — SQLite's documented
// condition for read-only WAL opens — so a clean close leaves the pair
// present, empty, and owner-only. Checkpoint failures — including a busy
// database the checkpoint could not truncate — are returned to the caller
// rather than swallowed, because a silently un-checkpointed WAL would
// resurface later as a read-only open failure far from its cause
// (store-schema FR-008). Close is idempotent.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	db := s.db
	s.db = nil
	if !s.writable {
		if err := db.Close(); err != nil {
			return fmt.Errorf("close store: %w", err)
		}
		return nil
	}
	var errs []error
	if err := checkpointWAL(db, s.path); err != nil {
		errs = append(errs, err)
	}
	if err := db.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close store: %w", err))
	}
	if err := persistSidecarPair(s.path); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// cleanStorePath validates a database path and returns its filepath.Clean
// form (SC-003). An empty path, or one whose cleaned form still contains a
// .. element — one that therefore still escapes its base directory — is
// rejected before the caller touches the filesystem, so a rejected open
// creates no directories or files (store-schema FR-009, SC-004). The store
// does not confine paths to one root; the guarantee is traversal safety.
func cleanStorePath(op, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%s: database path is empty", op)
	}
	clean := filepath.Clean(path)
	for _, element := range strings.Split(clean, string(filepath.Separator)) {
		if element == ".." {
			return "", fmt.Errorf("%s: database path %q escapes its base directory", op, path)
		}
	}
	return clean, nil
}

// sidecarPath derives a SQLite sidecar path (-wal, -shm) for the database at
// path. The fixed suffix is part of the base filename, not a path element,
// so it cannot introduce traversal; the path itself is constructed with
// filepath.Join from the already-validated database path (SC-003, FR-009).
func sidecarPath(path, suffix string) string {
	return filepath.Join(filepath.Dir(path), filepath.Base(path)+suffix)
}

// prepareDatabaseFile establishes the database file at path with mode 0600
// before SQLite ever opens it. Creating the file with O_EXCL means SQLite's
// open never applies the process umask to a file this package creates — the
// same constitution VI method (b) pre-create the raw JSONL tree uses; a file
// that already exists is instead verified and tightened.
func prepareDatabaseFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, dbPerm)
	if err == nil {
		// SQLite opens its own descriptor; this create exists to pin the
		// mode, so the descriptor is closed immediately.
		return file.Close()
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("open store: create database file %s: %w", path, err)
	}
	// The file already exists (restored by cp or scp, left by a prior
	// store, or the O_EXCL race winner): verify it and tighten its mode.
	return tightenFileMode("open store", path)
}

// tightenFileMode verifies that path is a regular file and tightens its mode
// to dbPerm whenever it is more permissive. Enforcement is deliberately not
// creation-only (store-schema FR-008): a database restored at 0644 is
// tightened on open. A stricter mode is the operator's choice and is left
// alone; the writable open then fails on its own if SQLite cannot write.
func tightenFileMode(op, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s: stat %s: %w", op, path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s: %s is a directory, not a database file", op, path)
	}
	if info.Mode().Perm()&^dbPerm != 0 {
		if err := os.Chmod(path, dbPerm); err != nil {
			return fmt.Errorf("%s: tighten mode of %s to %o: %w", op, path, dbPerm, err)
		}
	}
	return nil
}

// tightenSidecars tightens the -wal and -shm sidecars of the database at
// path to dbPerm whenever they exist and are more permissive: SQLite creates
// them from filesystem defaults, so without this pass they would be 0644
// under a typical umask. Sidecars that do not exist yet are skipped — the
// write path re-tightens after every successful batch commit, so sidecars
// SQLite first creates during a later write are caught there (store-schema
// FR-008).
func tightenSidecars(op, path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := sidecarPath(path, suffix)
		if _, err := os.Stat(sidecar); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%s: stat %s: %w", op, sidecar, err)
		}
		if err := tightenFileMode(op, sidecar); err != nil {
			return err
		}
	}
	return nil
}

// refuseUncleanWAL rejects a database whose write-ahead log is non-empty
// while no valid shared-memory index backs it — the state an unclean
// shutdown leaves (store-schema FR-008). Modern SQLite would let a
// read-only connection read through a private in-memory wal-index, but the
// guarantee the store owes its readers is a database that was closed
// cleanly or recovered deliberately, so the unclean state is made loud
// instead. A non-empty -shm file counts as an index and is left to
// SQLite's own validation: the concurrent build-while-read case it enables
// is exactly what WAL journaling is for. Only an absent write-ahead log is
// clean state: any other stat failure — a permission or IO error — is
// returned rather than swallowed as "no WAL".
func refuseUncleanWAL(path string) error {
	walPath := sidecarPath(path, "-wal")
	walInfo, err := os.Stat(walPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no write-ahead log: the database is self-contained
	}
	if err != nil {
		return fmt.Errorf("open store read-only: stat %s: %w", walPath, err)
	}
	if walInfo.Size() == 0 {
		return nil // a zero-byte write-ahead log is already checkpointed
	}
	shmInfo, err := os.Stat(sidecarPath(path, "-shm"))
	if err != nil || shmInfo.Size() == 0 {
		return fmt.Errorf("open store read-only: %s requires WAL recovery: its write-ahead log is non-empty and has no valid shared-memory index; open the database writable once to recover it", path)
	}
	return nil
}

// persistSidecarPair re-creates the empty -wal and -shm sidecars of the
// database at path after SQLite deleted them closing the last connection.
// A WAL-mode database opens read-only without write permission on the file
// or its directory only when both sidecars already exist and are readable
// — SQLite's documented condition for read-only WAL opens; without them
// the open fails with SQLITE_READONLY_DIRECTORY, trying to create them
// (store-schema FR-008). After a TRUNCATE checkpoint the pair is
// legitimately empty: the database file is self-contained, so the empty
// write-ahead log contributes nothing and the empty shared-memory index
// indexes nothing — SQLite serves the database file's own content. Both
// files are pre-created with O_EXCL at dbPerm so the umask never applies.
// If either sidecar still exists — another connection is using the
// database, or this close did not reach the state SQLite cleans up after —
// nothing is created or reset: that state is live and not Close's to
// touch.
func persistSidecarPair(path string) error {
	walPath := sidecarPath(path, "-wal")
	shmPath := sidecarPath(path, "-shm")
	for _, sidecar := range []string{walPath, shmPath} {
		_, err := os.Stat(sidecar)
		if err == nil {
			return nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("close store: stat %s: %w", sidecar, err)
		}
	}
	// Both sidecars are absent, so this close was the last one and SQLite
	// checkpointed the WAL away before deleting the pair. A connection
	// racing this create keeps the guarantee: O_EXCL fails with EEXIST on
	// a file that connection itself created, which is exactly the live
	// state this function must leave alone.
	for _, sidecar := range []string{walPath, shmPath} {
		file, err := os.OpenFile(sidecar, os.O_RDWR|os.O_CREATE|os.O_EXCL, dbPerm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("close store: create sidecar %s: %w", sidecar, err)
		}
		// The sidecar exists to carry a mode and a name; close it now.
		if err := file.Close(); err != nil {
			return fmt.Errorf("close store: close sidecar %s: %w", sidecar, err)
		}
	}
	return nil
}

// checkpointWAL runs wal_checkpoint(TRUNCATE) against db, truncating the
// write-ahead log to zero bytes. The pragma reports (busy, log,
// checkpointed); busy != 0 means another connection held the database and
// the log was not truncated, which the caller must hear about.
func checkpointWAL(db *sql.DB, path string) error {
	var busy, log, checkpointed int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &checkpointed); err != nil {
		return fmt.Errorf("close store: checkpoint WAL of %s: %w", path, err)
	}
	if busy != 0 {
		return fmt.Errorf("close store: checkpoint WAL of %s: the database is busy (busy=%d, log=%d, checkpointed=%d)", path, busy, log, checkpointed)
	}
	return nil
}

// currentSchemaVersion reports the schema version the embedded migrations
// reach — the version every store this binary opens expects to see. The
// migrator's target and the read-only version check both derive from the
// same embedded migration set, so the two can never disagree about what
// "current" means.
func currentSchemaVersion() (int, error) {
	migrations, err := loadMigrations(migrationsFS)
	if err != nil {
		return 0, fmt.Errorf("load embedded migrations: %w", err)
	}
	return migrations[len(migrations)-1].version, nil
}

// fileURI renders path as a SQLite file: URI. Going through net/url keeps
// paths with URI-significant characters (?, #, spaces) correctly
// percent-encoded; SQLite decodes them back. The driver passes file: DSNs
// to SQLite with SQLITE_OPEN_URI set, so SQLite's own URI parser handles
// them.
func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

// readOnlyURI renders path as a SQLite file: URI restricted to mode=ro, the
// URI keyword SQLite honors by opening read-only regardless of the driver's
// flags. The query parameter reaches SQLite's URI parser because the driver
// keeps the query portion of file:-prefixed DSNs.
func readOnlyURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
}
