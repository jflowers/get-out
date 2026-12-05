package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite" // registers the pure-Go SQLite driver (store-schema FR-001)
)

// openTestDatabase opens a fresh SQLite database file in dir and closes it
// when the test ends. Paths are built with filepath.Join (SC-003) and every
// caller passes t.TempDir() (TC-004), so tests share no state and no
// filesystem location.
func openTestDatabase(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open SQLite database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	return db
}

// TestMigrate_FreshDatabaseReachesCurrentVersion proves the fresh-database
// half of store-schema FR-007: a fresh database migrates to the current
// version with every schema object the initial migration defines present —
// the FTS5 virtual table among them, whose creation proves the pinned
// driver ships FTS5 (FR-001).
func TestMigrate_FreshDatabaseReachesCurrentVersion(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	if err := migrate(db); err != nil {
		t.Fatalf("migrate fresh database: %v", err)
	}

	migrations, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	wantVersion := migrations[len(migrations)-1].version

	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version: %v", err)
	}
	if version != wantVersion {
		t.Errorf("user_version after fresh migration = %d, want %d", version, wantVersion)
	}

	// Every object the initial schema creates: three tables, two indexes,
	// the FTS5 virtual table, and its three synchronization triggers.
	for _, object := range []string{
		"conversations", "users", "messages",
		"idx_messages_conversation_ts", "idx_messages_thread",
		"messages_fts",
		"messages_ai", "messages_ad", "messages_au",
	} {
		var count int
		if err := db.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE name = ?`, object,
		).Scan(&count); err != nil {
			t.Fatalf("count %s in sqlite_master: %v", object, err)
		}
		if count != 1 {
			t.Errorf("schema object %s: %d rows in sqlite_master, want 1", object, count)
		}
	}

	// A MATCH query against the virtual table executes FTS5 query code, so
	// its success proves the module is present and functional — not just
	// that a row named messages_fts exists.
	var matches int
	if err := db.QueryRow(
		`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'probe'`,
	).Scan(&matches); err != nil {
		t.Fatalf("query messages_fts with MATCH, proving the driver ships FTS5 (FR-001): %v", err)
	}
	if matches != 0 {
		t.Errorf("MATCH 'probe' on an empty index = %d matches, want 0", matches)
	}
}

// TestMigrate_AlreadyCurrentDatabaseAppliesNothing proves the replay half
// of store-schema FR-007: reopening an already-current database applies
// nothing — the migration SQL deliberately carries no IF NOT EXISTS guards,
// so only the version gate stands between a second run and a "table already
// exists" error — and seeded rows, including the FTS index entry their
// insert built through the migration's triggers, survive intact.
func TestMigrate_AlreadyCurrentDatabaseAppliesNothing(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	if err := migrate(db); err != nil {
		t.Fatalf("migrate fresh database: %v", err)
	}

	seed := []string{
		`INSERT INTO conversations (id, name, type, members)
		 VALUES ('C06SEED', 'seed', 'channel', '["U06SEED"]')`,
		`INSERT INTO users (id, display_name, real_name, deleted, is_bot)
		 VALUES ('U06SEED', 'seed', 'Seed User', 0, 0)`,
		`INSERT INTO messages (
			team_id, conversation_id, ts, thread_ts, user_id, subtype, text,
			deleted, redacted, redaction_categories, edited, reactions, files,
			attachments, collected_at, collector_host, content_sha256
		) VALUES (
			'T06SEED', 'C06SEED', '1775347200.000100', NULL, 'U06SEED', NULL,
			'seeded text survives', 0, 0, '[]', NULL, '[]', '[]', '[]',
			'2026-12-05T00:00:00Z', 'seed-host', 'sha256:seed'
		)`,
	}
	for _, stmt := range seed {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed row: %v", err)
		}
	}

	if err := migrate(db); err != nil {
		t.Fatalf("re-migrate an already-current database: %v (the version gate must prevent re-application)", err)
	}

	var conversations, users, messages, matches int
	counts := []struct {
		label string
		query string
		dst   *int
	}{
		{"conversations", `SELECT count(*) FROM conversations`, &conversations},
		{"users", `SELECT count(*) FROM users`, &users},
		{"messages", `SELECT count(*) FROM messages`, &messages},
		{"FTS matches for the seeded text", `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'survives'`, &matches},
	}
	for _, row := range counts {
		if err := db.QueryRow(row.query).Scan(row.dst); err != nil {
			t.Fatalf("count %s after re-migration: %v", row.label, err)
		}
	}
	if conversations != 1 || users != 1 || messages != 1 {
		t.Errorf("after re-migration: conversations = %d, users = %d, messages = %d; want 1, 1, 1", conversations, users, messages)
	}
	if matches != 1 {
		t.Errorf("FTS matches for the seeded text after re-migration = %d, want 1 (the seeded row and its index entry must survive)", matches)
	}
}

// TestMigrate_AppliesPendingMigrationsInVersionOrder pins the ordering rule
// of store-schema FR-007 with a synthetic migration set whose scripts are
// chained — each writes through a table only its predecessor creates — so
// passing at all proves the scripts ran in version order. MapFS entry
// order is not iteration order, so the scrambled literal is not doing the
// sorting.
func TestMigrate_AppliesPendingMigrationsInVersionOrder(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	fsys := fstest.MapFS{
		"migrations/0003_third.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t3 (v TEXT);\nINSERT INTO t3 (v) SELECT v FROM t2;\n")},
		"migrations/0001_first.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t1 (v TEXT);\nINSERT INTO t1 (v) VALUES ('first');\n")},
		"migrations/0002_second.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t2 (v TEXT);\nINSERT INTO t2 (v) SELECT v FROM t1;\n")},
	}
	if err := migrateFS(db, fsys); err != nil {
		t.Fatalf("migrate synthetic migration chain: %v", err)
	}

	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version: %v", err)
	}
	if version != 3 {
		t.Errorf("user_version after the chain = %d, want 3", version)
	}
	var chained string
	if err := db.QueryRow(`SELECT v FROM t3`).Scan(&chained); err != nil {
		t.Fatalf("read the value chained through t1, t2, and t3: %v", err)
	}
	if chained != "first" {
		t.Errorf("value chained through the migrations = %q, want %q: each script must run only after its predecessor", chained, "first")
	}
}

// TestMigrate_AppliesOnlyMigrationsNewerThanTheStoredVersion pins the
// version gate of store-schema FR-007: a database whose user_version says it
// already carries versions 1 and 2 must skip both — their scripts would
// leave tables behind if they ran — and apply only the strictly newer one.
func TestMigrate_AppliesOnlyMigrationsNewerThanTheStoredVersion(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	fsys := fstest.MapFS{
		"migrations/0001_first.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t1 (v TEXT);")},
		"migrations/0002_second.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t2 (v TEXT);")},
		"migrations/0003_third.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE t3 (v TEXT);\nINSERT INTO t3 (v) VALUES ('third');")},
	}

	// A database migrated through version 2 carries user_version = 2.
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatalf("pre-stamp user_version: %v", err)
	}
	if err := migrateFS(db, fsys); err != nil {
		t.Fatalf("migrate a database already at version 2: %v", err)
	}

	for _, skipped := range []string{"t1", "t2"} {
		var count int
		if err := db.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, skipped,
		).Scan(&count); err != nil {
			t.Fatalf("count table %s in sqlite_master: %v", skipped, err)
		}
		if count != 0 {
			t.Errorf("table %s exists: a migration at or below the stored version must be skipped", skipped)
		}
	}
	var applied string
	if err := db.QueryRow(`SELECT v FROM t3`).Scan(&applied); err != nil {
		t.Fatalf("read the row migration 0003 wrote: %v", err)
	}
	if applied != "third" {
		t.Errorf("row written by migration 0003 = %q, want %q", applied, "third")
	}
	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version: %v", err)
	}
	if version != 3 {
		t.Errorf("user_version after migration = %d, want 3", version)
	}
}

// TestMigrate_FailsLoudlyWhenAVirtualTableModuleIsMissing pins the
// driver-availability half of store-schema FR-001: a driver that rejects a
// virtual-table module — a driver without FTS5 rejects messages_fts exactly
// this way — fails migration with an error naming FTS5, and the failed
// script's version is never stamped, so the migration is replay-safe.
func TestMigrate_FailsLoudlyWhenAVirtualTableModuleIsMissing(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	fsys := fstest.MapFS{
		"migrations/0001_init.sql": &fstest.MapFile{Data: []byte(
			"CREATE TABLE keep_me (v TEXT);\nCREATE VIRTUAL TABLE missing USING nosuchmodule;\n")},
	}

	err := migrateFS(db, fsys)
	if err == nil {
		t.Fatalf("migrate with a missing virtual-table module: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "FTS5") {
		t.Errorf("migration error must name FTS5 so the root cause is actionable, got: %v", err)
	}
	if !strings.Contains(err.Error(), "no such module") {
		t.Errorf("migration error must keep the driver's underlying failure, got: %v", err)
	}

	// The transaction rolled back: nothing from the failed script — not its
	// tables, not its version stamp — survived.
	var tables int
	if err := db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE name = 'keep_me'`,
	).Scan(&tables); err != nil {
		t.Fatalf("count tables after the failed migration: %v", err)
	}
	if tables != 0 {
		t.Errorf("table keep_me exists after a failed migration: the script must roll back whole")
	}
	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version: %v", err)
	}
	if version != 0 {
		t.Errorf("user_version after a failed migration = %d, want 0: the stamp must commit only with the script", version)
	}
}

// TestMigrate_RefusesASchemaNewerThanTheEmbeddedMigrations pins the
// downgraded-binary guard of the writable path: a database hand-stamped
// with a future user_version — the state a database migrated by a newer
// binary carries — must refuse a writable Open with an error naming the
// stored and expected versions, mirroring OpenReadOnly's newer-version
// refusal, instead of opening and writing against a schema this binary
// does not understand.
func TestMigrate_RefusesASchemaNewerThanTheEmbeddedMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.db")

	// A store created and closed cleanly, carrying the current version.
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open store to build a current database: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close the current database: %v", err)
	}
	expected, err := currentSchemaVersion()
	if err != nil {
		t.Fatalf("load the expected schema version: %v", err)
	}

	// Hand-stamp a future version straight through PRAGMA — the state a
	// newer binary's migrator leaves behind. PRAGMA takes no bound
	// parameters, so the const version is formatted into the statement,
	// exactly as applyMigration stamps it.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open the database to stamp a future version: %v", err)
	}
	const futureVersion = 9999
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", futureVersion)); err != nil {
		t.Fatalf("stamp user_version = %d: %v", futureVersion, err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close the database after stamping: %v", err)
	}

	_, err = Open(path)
	if err == nil {
		t.Fatalf("open a database stamped %d writable, with highest embedded migration %d: want a refusal, got success", futureVersion, expected)
	}
	for _, version := range []string{strconv.Itoa(futureVersion), strconv.Itoa(expected)} {
		if !strings.Contains(err.Error(), version) {
			t.Errorf("writable-open error %q must name version %s so the skew is actionable", err, version)
		}
	}
}
