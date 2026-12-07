package store

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// migrationsFS embeds the versioned SQL schema scripts the migrator applies
// (convention pack AP-004: bundled assets travel inside the binary and are
// never read from the runtime filesystem). The directive is deliberately
// narrow — only .sql files under migrations/ — so nothing else in the
// directory can ride along (SC-006).
//
// The scripts carry no PRAGMA statements of their own: version stamping is
// owned by this Go migrator, which applies each script inside a transaction
// and stamps PRAGMA user_version afterwards. Re-application is prevented by
// the version gate; 0001 relies on that gate alone, while
// 0002_message_embeddings.sql also carries IF NOT EXISTS guards per the 009
// contract, so even a bare re-run of its script stays idempotent.
//
//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationNameRE matches the NNNN_name.sql form every migration file MUST
// use. The zero-padded four-digit version prefix makes filename order and
// version order the same order (CS-012: the naming rule is the domain
// contract, enforced at load time rather than trusted).
var migrationNameRE = regexp.MustCompile(`^([0-9]{4})_[a-z0-9_]+\.sql$`)

// migration is one versioned SQL script from the embedded migrations
// directory. version is the schema version the script produces, parsed from
// the filename prefix; name is the bare filename, used in error messages.
type migration struct {
	version int
	name    string
	script  string
}

// migrate brings db's schema up to the latest version embedded in the
// binary. It reads PRAGMA user_version and applies each pending migration —
// every embedded script whose version is newer than the stored one — in
// filename order, stamping the new version after each. Migrating an
// already-current database therefore applies nothing and preserves existing
// data: the operation is idempotent and replay-safe. A database whose
// stored version is newer than the highest embedded migration — a binary
// downgraded below the database it faces — is refused with an error naming
// both versions, mirroring OpenReadOnly's version-skew guard, rather than
// opened writable against a schema it does not understand.
//
// The initial schema's FTS5 virtual table doubles as the driver's FTS5
// availability check (store-schema FR-001): a driver compiled without FTS5
// fails migration loudly with a clear error rather than silently degrading
// to unindexed search. The v2 embeddings script's STRICT table plays the
// same role for column-type enforcement: a driver built from SQLite older
// than 3.37 rejects the script and fails migration rather than silently
// accepting a loosely typed table.
//
// Registration is structural, not enumerated: the embed directive above
// picks up every NNNN_name.sql file and the filename's version prefix
// fixes the version it stamps, so 0002_message_embeddings.sql — the
// optional semantic-search vector cache (009, spec-review finding 12) —
// registers as user_version 2 by its presence alone, the next sequential
// version after 0001_init.sql, the only prior migration.
func migrate(db *sql.DB) error {
	return migrateFS(db, migrationsFS)
}

// migrateFS is migrate over an explicit filesystem, so the ordering and
// version-gating rules are testable against synthetic migration sets. A
// stored version newer than the highest migration in fsys is refused with
// an error naming the stored and embedded versions.
func migrateFS(db *sql.DB, fsys fs.FS) error {
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	current, err := userVersion(db)
	if err != nil {
		return err
	}
	// A database stamped with a future version — one a newer binary
	// migrated — has no migrations to apply, so without this guard the
	// loop below would fall through and hand the caller a writable handle
	// to a schema this binary does not understand. Refusing mirrors
	// OpenReadOnly's newer-version contract on the write path.
	highest := migrations[len(migrations)-1].version
	if current > highest {
		return fmt.Errorf("database schema version %d is newer than the highest embedded migration %d; upgrade get-out to open this database writable", current, highest)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := applyMigration(db, m); err != nil {
			return err
		}
	}
	return nil
}

// loadMigrations reads every migration in fsys's migrations directory and
// returns them sorted by version. It fails loudly on names that do not
// match the NNNN_name.sql form, on version 0 (a fresh database already
// carries user_version 0, so a 0000 migration could never apply), and on
// two files claiming the same version — a misnamed migration must be caught
// at migrate time, not by a database left half-migrated.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("load migrations: read migrations directory: %w", err)
	}
	var migrations []migration
	seen := make(map[int]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		parts := migrationNameRE.FindStringSubmatch(entry.Name())
		if parts == nil {
			return nil, fmt.Errorf("load migrations: %s does not match the NNNN_name.sql form", entry.Name())
		}
		version, err := strconv.Atoi(parts[1])
		if err != nil {
			return nil, fmt.Errorf("load migrations: parse version of %s: %w", entry.Name(), err)
		}
		if version < 1 {
			return nil, fmt.Errorf("load migrations: %s claims version %04d; migration versions start at 1", entry.Name(), version)
		}
		if prior, dup := seen[version]; dup {
			return nil, fmt.Errorf("load migrations: %s and %s both claim version %04d", prior, entry.Name(), version)
		}
		seen[version] = entry.Name()
		script, err := fs.ReadFile(fsys, path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("load migrations: read %s: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name(), script: string(script)})
	}
	if len(migrations) == 0 {
		return nil, fmt.Errorf("load migrations: none found")
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})
	return migrations, nil
}

// userVersion reads the schema version stored in the database header. Both
// the migrator and the read-only version check (task 2.2) read it here, so
// the two can never disagree about how the value is decoded.
func userVersion(db *sql.DB) (int, error) {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read PRAGMA user_version: %w", err)
	}
	return version, nil
}

// applyMigration runs one migration's script and stamps its version inside
// a single transaction, so the script and the stamp commit together or not
// at all: a failure leaves the database at its previous version and the
// retry after the fix re-applies the same migration — replay-safe by
// construction, not by IF NOT EXISTS guards in the SQL.
func applyMigration(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("apply migration %s: begin transaction: %w", m.name, err)
	}
	defer tx.Rollback() // no-op after a successful Commit

	if _, err := tx.Exec(m.script); err != nil {
		// Creating the FTS5 virtual table doubles as the driver's FTS5
		// availability check (store-schema FR-001): a driver compiled
		// without FTS5 rejects the virtual table with "no such module",
		// and that root cause is surfaced as a loud, actionable error —
		// never a silent degradation to unindexed search.
		if strings.Contains(err.Error(), "no such module") {
			return fmt.Errorf("apply migration %s: SQLite driver lacks FTS5, which the messages_fts full-text index requires: %w", m.name, err)
		}
		return fmt.Errorf("apply migration %s: %w", m.name, err)
	}
	// PRAGMA takes no bound parameters, so the value is formatted into the
	// statement; it is an int parsed from the migration filename at load
	// time, so the statement carries no caller-controlled text.
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
		return fmt.Errorf("apply migration %s: stamp PRAGMA user_version = %d: %w", m.name, m.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("apply migration %s: commit: %w", m.name, err)
	}
	return nil
}
