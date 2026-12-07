package store

import (
	"database/sql"
	"fmt"
	"io/fs"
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

// seedVersionOneRows seeds the version-1-shaped row set the replay and
// upgrade tests build on: one conversation, one user, and one message. The
// message is the first row into an empty messages table, so it takes rowid
// — and therefore messages.id — 1, which is the embeddings contract's
// decimal-text key for it in the tests that seed a vector.
func seedVersionOneRows(t *testing.T, db *sql.DB) {
	t.Helper()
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
			t.Fatalf("seed version-1 row: %v", err)
		}
	}
}

// TestMigrate_FreshDatabaseReachesCurrentVersion proves the fresh-database
// half of store-schema FR-007: a fresh database migrates to the current
// version with every schema object the embedded migrations define present —
// the FTS5 virtual table among them, whose creation proves the pinned
// driver ships FTS5 (FR-001), and the STRICT message_embeddings table,
// whose creation proves the driver enforces column types (SQLite >= 3.37,
// the capability check 0002's header documents).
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

	// Every object the embedded migrations create: 0001's three tables,
	// two indexes, FTS5 virtual table, and three synchronization triggers;
	// 0002's message_embeddings table and its model index.
	for _, object := range []string{
		"conversations", "users", "messages",
		"idx_messages_conversation_ts", "idx_messages_thread",
		"messages_fts",
		"messages_ai", "messages_ad", "messages_au",
		"message_embeddings", "idx_message_embeddings_model",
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

// TestLoadMigrations_EmbeddingsRegisteredAsVersionTwo pins the v2
// registration (009, spec-review finding 12): the embedded registry is
// exactly 0001_init.sql followed by 0002_message_embeddings.sql —
// contiguous, gap-free versions, with the embeddings migration stamped as
// user_version 2, the next sequential after 0001, the only prior
// migration. Prior drafts assumed schema versions 2-3 had already landed
// via other changes; they had not, and a script numbered past the gap
// would strand every version-1 database below the embeddings schema with
// no migration left to apply it. Registering a further migration is a
// deliberate change that must update this pin.
func TestLoadMigrations_EmbeddingsRegisteredAsVersionTwo(t *testing.T) {
	migrations, err := loadMigrations(migrationsFS)
	if err != nil {
		t.Fatalf("load embedded migrations: %v", err)
	}
	want := []struct {
		version int
		name    string
	}{
		{1, "0001_init.sql"},
		{2, "0002_message_embeddings.sql"},
	}
	if len(migrations) != len(want) {
		t.Fatalf("embedded registry holds %d migrations, want %d: adding or renumbering one is a registration change that must update this pin", len(migrations), len(want))
	}
	for i, w := range want {
		if migrations[i].version != w.version || migrations[i].name != w.name {
			t.Errorf("registry slot %d = version %04d (%s), want version %04d (%s)", i, migrations[i].version, migrations[i].name, w.version, w.name)
		}
	}
}

// TestMigrate_AlreadyCurrentDatabaseAppliesNothing proves the replay half
// of store-schema FR-007: reopening an already-current database applies
// nothing and stamps nothing. 0001's DDL carries no IF NOT EXISTS guards,
// so for it only the version gate stands between a second run and a
// "table already exists" error; 0002 adds guards (the 009 contract), so
// its half of the no-op is pinned by outcome — the version stays at the
// registry's head and every seeded row, the FTS index entry the message
// insert built through 0001's triggers and the embedding vector keyed to
// that message, survives intact.
func TestMigrate_AlreadyCurrentDatabaseAppliesNothing(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())
	if err := migrate(db); err != nil {
		t.Fatalf("migrate fresh database: %v", err)
	}

	seedVersionOneRows(t, db)
	// One embedding vector for the seeded message: the embeddings contract
	// keys a vector by its message's rowid in decimal text, and the seeded
	// message — the first row into an empty messages table — is rowid 1.
	if _, err := db.Exec(`INSERT INTO message_embeddings (message_id, embedding, model, dimensions, updated_at)
		 VALUES ('1', X'0000803F0000003F', 'granite-embedding:30m', 2, '2026-12-06T00:00:00Z')`); err != nil {
		t.Fatalf("seed embedding row: %v", err)
	}

	if err := migrate(db); err != nil {
		t.Fatalf("re-migrate an already-current database: %v (the version gate must prevent re-application)", err)
	}

	// The re-open stamped nothing: the version is still the registry's head.
	expected, err := currentSchemaVersion()
	if err != nil {
		t.Fatalf("load the expected schema version: %v", err)
	}
	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version: %v", err)
	}
	if version != expected {
		t.Errorf("user_version after re-migration = %d, want %d: an already-current database must stamp nothing", version, expected)
	}

	var conversations, users, messages, matches, vectors int
	counts := []struct {
		label string
		query string
		dst   *int
	}{
		{"conversations", `SELECT count(*) FROM conversations`, &conversations},
		{"users", `SELECT count(*) FROM users`, &users},
		{"messages", `SELECT count(*) FROM messages`, &messages},
		{"FTS matches for the seeded text", `SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'survives'`, &matches},
		{"embedding vectors", `SELECT count(*) FROM message_embeddings`, &vectors},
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
	if vectors != 1 {
		t.Errorf("embedding vectors after re-migration = %d, want 1 (the seeded vector must survive)", vectors)
	}
}

// TestMigrate_UpgradesVersionOneDatabaseToEmbeddings pins the deployment
// path of the v2 registration: every database created before this change
// carries user_version 1, and its first writable open with the new binary
// applies exactly 0002 — 0001 is at the stored version and is skipped, and
// because its DDL carries no IF NOT EXISTS guards, migrate returning nil
// already proves it did not re-run. The upgrade leaves the v1 rows intact,
// creates the v2 objects, and yields an embeddings table that enforces the
// contract's shape: a contract-shaped vector row stores and reads back,
// and a wrong-typed write is rejected by STRICT, leaving no row.
func TestMigrate_UpgradesVersionOneDatabaseToEmbeddings(t *testing.T) {
	db := openTestDatabase(t, t.TempDir())

	// Build a genuine version-1 database by applying only the embedded
	// 0001 script through the real loader — the state a pre-change binary
	// leaves behind, not a paraphrase of it.
	initScript, err := fs.ReadFile(migrationsFS, "migrations/0001_init.sql")
	if err != nil {
		t.Fatalf("read embedded 0001_init.sql: %v", err)
	}
	v1 := fstest.MapFS{"migrations/0001_init.sql": &fstest.MapFile{Data: initScript}}
	if err := migrateFS(db, v1); err != nil {
		t.Fatalf("build a version-1 database from the embedded 0001 script: %v", err)
	}
	version, err := userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version after the 0001-only migration: %v", err)
	}
	if version != 1 {
		t.Fatalf("user_version after the 0001-only migration = %d, want 1", version)
	}

	// Seed v1 rows the upgrade must preserve.
	seedVersionOneRows(t, db)

	// The upgrade: the full embedded registry against a version-1 database.
	if err := migrate(db); err != nil {
		t.Fatalf("upgrade a version-1 database to the current schema: %v", err)
	}

	expected, err := currentSchemaVersion()
	if err != nil {
		t.Fatalf("load the expected schema version: %v", err)
	}
	version, err = userVersion(db)
	if err != nil {
		t.Fatalf("read PRAGMA user_version after the upgrade: %v", err)
	}
	if version != expected {
		t.Errorf("user_version after the upgrade = %d, want %d", version, expected)
	}

	// The v2 objects exist, exactly once each.
	for _, object := range []string{"message_embeddings", "idx_message_embeddings_model"} {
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

	// The v1 rows survived the upgrade untouched.
	var text string
	if err := db.QueryRow(
		`SELECT text FROM messages WHERE conversation_id = 'C06SEED'`,
	).Scan(&text); err != nil {
		t.Fatalf("read the seeded message after the upgrade: %v", err)
	}
	if text != "seeded text survives" {
		t.Errorf("seeded message text after the upgrade = %q, want %q", text, "seeded text survives")
	}

	// The upgraded table accepts the store contract's row shape (0002's
	// header; the embeddings store itself lands with task T005): the
	// message's rowid in decimal text, a little-endian float32 BLOB whose
	// byte length matches dimensions*4, the producing model, and a write
	// time.
	if _, err := db.Exec(`INSERT INTO message_embeddings (message_id, embedding, model, dimensions, updated_at)
		 VALUES ('1', X'0000803F0000003F', 'granite-embedding:30m', 2, '2026-12-06T00:00:00Z')`); err != nil {
		t.Fatalf("insert a contract-shaped embedding row: %v", err)
	}
	var model string
	var dimensions, blobBytes int
	if err := db.QueryRow(
		`SELECT model, dimensions, length(embedding) FROM message_embeddings WHERE message_id = '1'`,
	).Scan(&model, &dimensions, &blobBytes); err != nil {
		t.Fatalf("read back the embedding row: %v", err)
	}
	if model != "granite-embedding:30m" || dimensions != 2 || blobBytes != 8 {
		t.Errorf("embedding row = (%q, %d dims, %d bytes), want (%q, 2 dims, 8 bytes)", model, dimensions, blobBytes, "granite-embedding:30m")
	}

	// STRICT is load-bearing (0002's header): text where the BLOB belongs
	// is rejected by the engine, not coerced, and leaves no row behind.
	if _, err := db.Exec(`INSERT INTO message_embeddings (message_id, embedding, model, dimensions, updated_at)
		 VALUES ('2', 'not-a-blob', 'granite-embedding:30m', 2, '2026-12-06T00:00:00Z')`); err == nil {
		t.Errorf("STRICT must reject a TEXT value in the BLOB column, got success")
	}
	var vectors int
	if err := db.QueryRow(`SELECT count(*) FROM message_embeddings`).Scan(&vectors); err != nil {
		t.Fatalf("count embedding rows after the rejected write: %v", err)
	}
	if vectors != 1 {
		t.Errorf("embedding rows after the rejected write = %d, want 1: the rejected row must leave nothing behind", vectors)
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
