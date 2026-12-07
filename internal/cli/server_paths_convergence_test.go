package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/config"
)

// TestServerRolePathsConvergence is ingest-server-paths FR-005 made
// executable (task 3.1): a settings.json containing only a server section
// must make the three server-role commands — ingest, build, and serve —
// converge on the same archive root, raw/ tree, and slack.db with no flags
// and no GET_OUT_ARCHIVE_ROOT. Each subtest is one of the requirement's two
// scenarios: an absolute server.dataDir, and a tilde dataDir every command
// must expand identically under the redirected HOME.
func TestServerRolePathsConvergence(t *testing.T) {
	t.Run("three commands agree on server.dataDir paths", func(t *testing.T) {
		// The settings value and every want path use the symlink-resolved
		// spelling of the temp dir: t.TempDir() lives behind macOS's
		// /var → /private/var symlink, build's ResolvePaths canonicalizes
		// through it while serve's derived path is Clean-only, so the
		// resolved spelling is the one all three agree on byte-for-byte
		// (on non-symlinked TMPDIRs — Linux CI — canonicalize is a no-op).
		dataDir := filepath.Join(canonicalize(t, t.TempDir()), "data")

		cfgDir := t.TempDir()
		withConfigDir(t, cfgDir)
		writeSettingsFile(t, cfgDir, map[string]any{
			"server": map[string]any{"dataDir": dataDir},
		})

		// No flags — the startup seams below model their absence — and
		// GET_OUT_ARCHIVE_ROOT pinned unset; HOME is redirected so even a
		// leaked default layer stays hermetic and never touches the
		// operator's real ~/.get-out.
		t.Setenv("GET_OUT_ARCHIVE_ROOT", "")
		t.Setenv("HOME", t.TempDir())

		assertServerRolePathsConverge(t, cfgDir,
			dataDir,
			filepath.Join(dataDir, "raw"),
			filepath.Join(dataDir, "slack.db"))
	})

	t.Run("tilde in server.dataDir expands consistently", func(t *testing.T) {
		// The redirected HOME is the symlink-resolved spelling of the
		// temp dir (same /var → /private/var reason as the absolute
		// case): build canonicalizes the expanded ~, serve keeps the
		// Clean-only form, and the resolved spelling makes the two agree
		// byte-for-byte.
		home := canonicalize(t, t.TempDir())
		t.Setenv("HOME", home)

		cfgDir := t.TempDir()
		withConfigDir(t, cfgDir)
		writeSettingsFile(t, cfgDir, map[string]any{
			"server": map[string]any{"dataDir": "~/data"},
		})

		t.Setenv("GET_OUT_ARCHIVE_ROOT", "")

		wantRoot := filepath.Join(home, "data")
		assertServerRolePathsConverge(t, cfgDir,
			wantRoot,
			filepath.Join(wantRoot, "raw"),
			filepath.Join(wantRoot, "slack.db"))
	})
}

// assertServerRolePathsConverge drives the three server-role commands'
// settings-aware path resolution against cfgDir's settings.json and asserts
// FR-005's convergence on wantRoot, wantRaw, and wantDB. Each command is
// exercised the way its own startup does it — independent loads of the same
// settings.json with no flags, mirroring three processes sharing one config
// file:
//
//   - ingest, through the RunE startup pair (loadIngestSettings +
//     resolveIngestPaths) with the inert cobra --archive-root default as a
//     decoy the open consultation gate must ignore;
//   - build, through its own config.LoadSettings feeding
//     build.ResolvePaths with no flag overrides — runBuild's resolution
//     shape;
//   - serve, through runServe's full resolve → validate → open chain over
//     a pre-cancelled context (the seam TestRunServe_ServerDataDir-
//     ConfiguresTheDerivedPath established): first with no database on
//     disk, so the refusal names exactly the derived path, then with a
//     database created only at wantDB, so the complete startup succeeds.
//     Serve resolves only the database path — it has no archive-root or
//     raw/ surface — so its convergence half is wantDB alone.
//
// The caller pins GET_OUT_ARCHIVE_ROOT unset and redirects HOME before
// calling. The default-layer decoy check derives the database path serve
// would look at if server.dataDir were silently defaulted, so a fallback
// masquerading as convergence fails the assert.
func assertServerRolePathsConverge(t *testing.T, cfgDir, wantRoot, wantRaw, wantDB string) {
	t.Helper()

	// ingest: the command's startup pair, no explicit --archive-root flag.
	startup, err := loadIngestSettings(false, cfgDir)
	if err != nil {
		t.Fatalf("ingest startup: loadIngestSettings(false, …) error = %v", err)
	}
	// The inert value newIngestCmd binds when --archive-root is absent:
	// under the open consultation gate it must never masquerade as the
	// explicit layer and swallow the settings value.
	flags := &ingestFlags{archiveRoot: config.DefaultConfigDir()}
	ingestPaths, err := resolveIngestPaths(flags, startup)
	if err != nil {
		t.Fatalf("ingest startup: resolveIngestPaths() error = %v", err)
	}
	if ingestPaths.ArchiveRoot != wantRoot {
		t.Errorf("ingest ArchiveRoot = %q, want %q", ingestPaths.ArchiveRoot, wantRoot)
	}
	if ingestPaths.RawRoot != wantRaw {
		t.Errorf("ingest RawRoot = %q, want %q", ingestPaths.RawRoot, wantRaw)
	}
	if ingestPaths.DB != wantDB {
		t.Errorf("ingest DB = %q, want %q", ingestPaths.DB, wantDB)
	}

	// build: runBuild's shape — its own settings load from the same file,
	// then ResolvePaths with no --raw-root, --db, or --archive-root values.
	settingsPath := filepath.Join(resolveConfigDir(cfgDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		t.Fatalf("build startup: LoadSettings(%s) error = %v", settingsPath, err)
	}
	buildPaths, err := build.ResolvePaths(build.PathOptions{Settings: res.Settings})
	if err != nil {
		t.Fatalf("build startup: ResolvePaths() error = %v", err)
	}
	if buildPaths.ArchiveRoot != wantRoot {
		t.Errorf("build ArchiveRoot = %q, want %q", buildPaths.ArchiveRoot, wantRoot)
	}
	if buildPaths.RawRoot != wantRaw {
		t.Errorf("build RawRoot = %q, want %q", buildPaths.RawRoot, wantRaw)
	}
	if buildPaths.DB != wantDB {
		t.Errorf("build DB = %q, want %q", buildPaths.DB, wantDB)
	}

	// The pairwise convergence line FR-005 names: from identical settings
	// bytes with no flags, ingest's resolution and a standalone build's
	// produce one path set.
	if ingestPaths.ArchiveRoot != buildPaths.ArchiveRoot ||
		ingestPaths.RawRoot != buildPaths.RawRoot ||
		ingestPaths.DB != buildPaths.DB {
		t.Errorf("ingest paths (root %s, raw %s, db %s) differ from build paths (root %s, raw %s, db %s) resolved from the same settings.json",
			ingestPaths.ArchiveRoot, ingestPaths.RawRoot, ingestPaths.DB,
			buildPaths.ArchiveRoot, buildPaths.RawRoot, buildPaths.DB)
	}

	// serve: runServe's chain with no --db flag, over a context cancelled
	// before serving so the orderly nil returns without any listener.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Refusal half: with no database anywhere, serve must refuse naming
	// exactly wantDB — never fall back to another layer — which makes the
	// derived path observable without opening anything.
	serveErr := runServe(ctx, serveParams{configDir: cfgDir})
	if serveErr == nil {
		t.Fatalf("serve with no database on disk succeeded, want the not-found refusal naming the derived path %s", wantDB)
	}
	if !strings.Contains(serveErr.Error(), "database not found") {
		t.Errorf("serve error = %v, want the not-found refusal", serveErr)
	}
	if !strings.Contains(serveErr.Error(), wantDB) {
		t.Errorf("serve error %q does not name the derived database %q", serveErr, wantDB)
	}
	// The default-layer decoy: DefaultServerDataDir (~/.get-out/data)
	// expanded under the redirected HOME. If serve's error names it,
	// server.dataDir was silently defaulted rather than consulted — a
	// fallback, not convergence.
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		t.Fatalf("determine the redirected home for the decoy assertion: %v", homeErr)
	}
	decoyDB := filepath.Join(home, ".get-out", "data", "slack.db")
	if strings.Contains(serveErr.Error(), decoyDB) {
		t.Errorf("serve error %q names the default-layer database %q: server.dataDir was defaulted, not consulted", serveErr, decoyDB)
	}

	// Success half: with a database at wantDB and nowhere else, serve's
	// complete startup — expand, derive, validate, open read-only — must
	// succeed against exactly that path; the pre-cancelled context
	// returns the orderly nil before Serve, so no listener ever opens.
	createServeTestDB(t, wantDB)
	if err := runServe(ctx, serveParams{configDir: cfgDir}); err != nil {
		t.Fatalf("serve with the database at %s error = %v, want nil (the derived path opened read-only; the cancelled context exits orderly)", wantDB, err)
	}
}
