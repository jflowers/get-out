package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/store"
)

// seedBuildArchive creates the runBuild test world and returns its fixture:
// an archive root seeded with the default raw dataset, and a config
// directory whose settings.json pins server.dataDir to that root — the
// config layer of the archive-root chain, so path resolution never depends
// on the machine's GET_OUT_ARCHIVE_ROOT or ~/.get-out. buildSection is the
// JSON body of the settings "build" section ("" for none). The database
// target is the archive root itself, so the fixture's DBPath is the
// canonical <archive-root>/slack.db the default --db derives.
func seedBuildArchive(t *testing.T, buildSection string) *build.Fixture {
	t.Helper()
	archive := t.TempDir()
	withConfigDir(t, t.TempDir())

	settings := fmt.Sprintf(`{"server": {"dataDir": %q}`, archive)
	if buildSection != "" {
		settings += `, "build": ` + buildSection
	}
	settings += `}`
	path := filepath.Join(configDir, "settings.json")
	if err := os.WriteFile(path, []byte(settings), 0o644); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	fixture, err := build.NewSeededFixture(archive, archive)
	if err != nil {
		t.Fatalf("seed build fixture: %v", err)
	}
	return fixture
}

// openBuildView opens a read-only view over the fixture database restricted
// to conversation, failing the test on any error. The caller closes the
// store.
func openBuildView(t *testing.T, dbPath, conversation string) (*store.Store, *store.View) {
	t.Helper()
	st, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("store.OpenReadOnly(%q) error = %v", dbPath, err)
	}
	view, err := st.View([]string{conversation})
	if err != nil {
		st.Close()
		t.Fatalf("st.View([%q]) error = %v", conversation, err)
	}
	return st, view
}

// TestResolveBuildDebounce verifies the debounce-window resolution chain
// (build-trigger FR-002): flag over settings build.debounceInterval over
// the 30s default, with unparseable and non-positive values rejected naming
// the offending value.
func TestResolveBuildDebounce(t *testing.T) {
	cases := []struct {
		name string
		flag string
		set  *config.Settings
		want time.Duration
		errs []string
	}{
		{
			name: "flag wins over config",
			flag: "45s",
			set:  &config.Settings{Build: &config.BuildConfig{DebounceInterval: "10s"}},
			want: 45 * time.Second,
		},
		{
			name: "config section supplies window",
			set:  &config.Settings{Build: &config.BuildConfig{DebounceInterval: "10s"}},
			want: 10 * time.Second,
		},
		{
			name: "nil settings defaults to 30s",
			set:  nil,
			want: 30 * time.Second,
		},
		{
			name: "absent build section defaults to 30s",
			set:  &config.Settings{},
			want: 30 * time.Second,
		},
		{
			name: "unparseable flag errors naming value",
			flag: "abc",
			errs: []string{`"abc"`, "build:"},
		},
		{
			name: "zero duration errors",
			flag: "0s",
			errs: []string{`"0s"`, "must be positive"},
		},
		{
			name: "negative duration errors",
			flag: "-1s",
			errs: []string{`"-1s"`, "must be positive"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveBuildDebounce(tc.flag, tc.set)
			if len(tc.errs) > 0 {
				if err == nil {
					t.Fatalf("resolveBuildDebounce(%q, %+v) = %s, want error", tc.flag, tc.set, got)
				}
				for _, want := range tc.errs {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBuildDebounce(%q, %+v) error = %v", tc.flag, tc.set, err)
			}
			if got != tc.want {
				t.Errorf("resolveBuildDebounce(%q, %+v) = %s, want %s", tc.flag, tc.set, got, tc.want)
			}
		})
	}
}

// TestResolveBuildLockTimeout verifies the lock-wait resolution chain
// (build-trigger FR-005): settings build.lockTimeout over the 5s default,
// with unparseable and non-positive values rejected naming the value.
func TestResolveBuildLockTimeout(t *testing.T) {
	cases := []struct {
		name string
		set  *config.Settings
		want time.Duration
		errs []string
	}{
		{
			name: "config value supplies timeout",
			set:  &config.Settings{Build: &config.BuildConfig{LockTimeout: "250ms"}},
			want: 250 * time.Millisecond,
		},
		{
			name: "nil settings defaults to 5s",
			set:  nil,
			want: 5 * time.Second,
		},
		{
			name: "absent build section defaults to 5s",
			set:  &config.Settings{},
			want: 5 * time.Second,
		},
		{
			name: "unparseable value errors naming it",
			set:  &config.Settings{Build: &config.BuildConfig{LockTimeout: "abc"}},
			errs: []string{`"abc"`, "build:"},
		},
		{
			name: "zero duration errors",
			set:  &config.Settings{Build: &config.BuildConfig{LockTimeout: "0s"}},
			errs: []string{`"0s"`, "must be positive"},
		},
		{
			name: "negative duration errors",
			set:  &config.Settings{Build: &config.BuildConfig{LockTimeout: "-1s"}},
			errs: []string{`"-1s"`, "must be positive"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveBuildLockTimeout(tc.set)
			if len(tc.errs) > 0 {
				if err == nil {
					t.Fatalf("resolveBuildLockTimeout(%+v) = %s, want error", tc.set, got)
				}
				for _, want := range tc.errs {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBuildLockTimeout(%+v) error = %v", tc.set, err)
			}
			if got != tc.want {
				t.Errorf("resolveBuildLockTimeout(%+v) = %s, want %s", tc.set, got, tc.want)
			}
		})
	}
}

// TestRunBuild_FullRebuildCreatesDatabase verifies the one-shot default
// path end to end: runBuild resolves settings and paths, applies the seeded
// raw tree into the target database, leaves the build lock free, and the
// built database answers queries.
func TestRunBuild_FullRebuildCreatesDatabase(t *testing.T) {
	fixture := seedBuildArchive(t, `{}`)

	if err := runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath}); err != nil {
		t.Fatalf("runBuild() error = %v", err)
	}

	if _, err := os.Stat(fixture.DBPath); err != nil {
		t.Fatalf("slack.db exists after full rebuild: %v", err)
	}

	// The lock is free afterwards: a fresh acquisition succeeds and
	// releases cleanly (a leaked lock would fail or block here).
	lock, err := build.AcquireLock(build.LockOptions{DB: fixture.DBPath})
	if err != nil {
		t.Fatalf("re-acquire build lock after runBuild: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release re-acquired build lock: %v", err)
	}

	// The database holds the seeded dataset: the plain message's unique
	// token matches exactly its own message.
	st, view := openBuildView(t, fixture.DBPath, fixture.ConvA)
	defer st.Close()
	messages, err := view.Search("alpha", store.SearchOptions{})
	if err != nil {
		t.Fatalf("search \"alpha\" error = %v", err)
	}
	if len(messages) != 1 {
		t.Errorf("search \"alpha\" found %d messages, want 1", len(messages))
	}
}

// TestRunBuild_DefaultPathsFromSettings verifies the flagless default —
// README's primary usage: with no --raw-root/--db, runBuild resolves both
// paths under the settings-pinned archive root, builds the canonical
// <archive-root>/slack.db, and the summary printed to flags.Out names the
// database it wrote.
func TestRunBuild_DefaultPathsFromSettings(t *testing.T) {
	fixture := seedBuildArchive(t, `{}`)

	var out bytes.Buffer
	if err := runBuild(&buildFlags{Out: &out}); err != nil {
		t.Fatalf("runBuild() error = %v", err)
	}

	if _, err := os.Stat(fixture.DBPath); err != nil {
		t.Fatalf("default slack.db exists after full rebuild: %v", err)
	}

	// The default build walked the default raw tree: the seeded dataset
	// is queryable in the database the defaults chose.
	st, view := openBuildView(t, fixture.DBPath, fixture.ConvA)
	defer st.Close()
	messages, err := view.Search("alpha", store.SearchOptions{})
	if err != nil {
		t.Fatalf("search \"alpha\" error = %v", err)
	}
	if len(messages) != 1 {
		t.Errorf("search \"alpha\" found %d messages, want 1", len(messages))
	}

	// ResolvePaths canonicalizes (symlinks resolved), so the summary
	// names the canonical database path, not the settings' spelling.
	wantDB, err := build.CanonicalPath(fixture.DBPath)
	if err != nil {
		t.Fatalf("canonicalize fixture database path: %v", err)
	}
	if !strings.Contains(out.String(), wantDB) {
		t.Errorf("summary output %q does not name the default database path %q", out.String(), wantDB)
	}
}

// TestRunBuild_IncrementalAppliesChanges verifies the --incremental path:
// after a full rebuild establishes the database and fingerprint sidecar, a
// record appended to a new day file is applied by the incremental pass and
// becomes queryable.
func TestRunBuild_IncrementalAppliesChanges(t *testing.T) {
	fixture := seedBuildArchive(t, `{}`)

	if err := runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath}); err != nil {
		t.Fatalf("initial full runBuild() error = %v", err)
	}

	record, err := fixture.Record(build.RecordSpec{
		TeamID:         fixture.TeamA,
		ConversationID: fixture.ConvA,
		TS:             "1796288400.000100", // 2026-12-03T09:00:00Z, the day after the seeded dataset
		User:           fixture.UserAlice,
		Text:           "india: appended between rebuilds",
		CollectedAt:    "2026-12-03T09:00:30Z",
	})
	if err != nil {
		t.Fatalf("build appended record: %v", err)
	}
	if err := fixture.Append(record); err != nil {
		t.Fatalf("append record: %v", err)
	}

	if err := runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath, incremental: true}); err != nil {
		t.Fatalf("incremental runBuild() error = %v", err)
	}

	st, view := openBuildView(t, fixture.DBPath, fixture.ConvA)
	defer st.Close()
	messages, err := view.Search("india", store.SearchOptions{})
	if err != nil {
		t.Fatalf("search \"india\" error = %v", err)
	}
	if len(messages) != 1 {
		t.Errorf("search \"india\" found %d messages, want 1 (the appended record)", len(messages))
	}
}

// TestRunBuild_ContendedLockFailsNamingHolder verifies the contended-lock
// contract (FR-005 through the CLI wiring): with another build holding the
// lock, runBuild fails after the configured lockTimeout naming the lock
// file and the holding PID, and a retry after release succeeds — proving
// the lock was the only blocker.
func TestRunBuild_ContendedLockFailsNamingHolder(t *testing.T) {
	fixture := seedBuildArchive(t, `{"lockTimeout": "100ms"}`)

	holder, err := build.AcquireLock(build.LockOptions{DB: fixture.DBPath})
	if err != nil {
		t.Fatalf("pre-acquire build lock: %v", err)
	}

	start := time.Now()
	err = runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath})
	elapsed := time.Since(start)
	if err == nil {
		holder.Release()
		t.Fatal("runBuild() = nil error while another build held the lock")
	}
	for _, want := range []string{"slack.db.lock", "held by PID"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	// The seeded 100ms lockTimeout bounds the wait: failing well under
	// the 5s default proves the settings chain fed AcquireLock, not just
	// that the lock was contended.
	if elapsed > 2*time.Second {
		t.Errorf("runBuild() took %s to fail on the contended lock, want ~100ms (the seeded lockTimeout, not the 5s default)", elapsed)
	}

	if err := holder.Release(); err != nil {
		t.Fatalf("release holding lock: %v", err)
	}
	if err := runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath}); err != nil {
		t.Fatalf("runBuild() after release error = %v, want nil (the contended lock was the only blocker)", err)
	}
}

// TestRunBuild_WatchIntervalBelowFloorErrors verifies the watch floor at
// the CLI seam: a --watch-interval below pkg/build's 10s minimum fails
// naming the value and the minimum, before any build or watch loop runs
// (RunWatch validates first, so runBuild returns the error immediately).
func TestRunBuild_WatchIntervalBelowFloorErrors(t *testing.T) {
	fixture := seedBuildArchive(t, `{}`)

	start := time.Now()
	err := runBuild(&buildFlags{rawRoot: fixture.RawRoot, db: fixture.DBPath, watch: true, watchInterval: "5s"})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("runBuild() = nil error for a --watch-interval below the 10s floor")
	}
	for _, want := range []string{"5s", "10s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if elapsed > 10*time.Second {
		t.Errorf("runBuild() took %s to reject the interval, want a fast validation failure", elapsed)
	}
}

// TestNewBuildCmd_FlagsAndDefaults pins the build command's flag surface:
// the five flags exist with their documented defaults, and the command's
// Use and Short are non-empty.
func TestNewBuildCmd_FlagsAndDefaults(t *testing.T) {
	cmd := newBuildCmd()
	flags := cmd.Flags()

	if got, _ := flags.GetString("raw-root"); got != "" {
		t.Errorf("--raw-root default = %q, want empty", got)
	}
	if got, _ := flags.GetString("db"); got != "" {
		t.Errorf("--db default = %q, want empty", got)
	}
	if got, _ := flags.GetBool("incremental"); got {
		t.Error("--incremental default = true, want false")
	}
	if got, _ := flags.GetBool("watch"); got {
		t.Error("--watch default = true, want false")
	}
	if got, _ := flags.GetString("watch-interval"); got != "5m" {
		t.Errorf("--watch-interval default = %q, want 5m", got)
	}

	if cmd.Use != "build" {
		t.Errorf("Use = %q, want %q", cmd.Use, "build")
	}
	if cmd.Short == "" {
		t.Error("Short is empty, want a one-line description")
	}

	// The usage line names every flag; a missing flag means a typo in the
	// binding, which the default assertions above would not catch.
	usage := cmd.UsageString()
	for _, name := range []string{"--raw-root", "--db", "--incremental", "--watch", "--watch-interval"} {
		if !strings.Contains(usage, name) {
			t.Errorf("usage output is missing %s", name)
		}
	}
}
