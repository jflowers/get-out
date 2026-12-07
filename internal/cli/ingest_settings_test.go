package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/build"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
)

// writeRawSettings writes raw bytes as the config directory's settings.json
// — for fixtures that must NOT round-trip through json.Marshal: malformed
// JSON (parse-failure cases) and secret-bearing content (no-echo cases).
func writeRawSettings(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(raw), 0o600); err != nil {
		t.Fatalf("writing raw settings fixture: %v", err)
	}
}

// TestLoadIngestSettings_MissingFileFallsThrough pins ingest-server-paths
// FR-002's absent-file contract at the loader seam: a config directory with
// no settings.json is not an error — ingest starts on LoadSettings'
// defaults, exactly as build and serve behave today — and the archive-root
// consultation gate stays open.
func TestLoadIngestSettings_MissingFileFallsThrough(t *testing.T) {
	dir := t.TempDir()

	startup, err := loadIngestSettings(false, dir)
	if err != nil {
		t.Fatalf("loadIngestSettings() error = %v, want a missing settings.json to fall through to defaults", err)
	}
	if startup == nil {
		t.Fatal("loadIngestSettings() = nil, nil, want a result")
	}
	if startup.settings == nil {
		t.Fatal("startup.settings = nil, want LoadSettings' defaults")
	}
	if startup.settings.Server != nil {
		t.Errorf("startup.settings.Server = %+v, want nil: no file means no server section", startup.settings.Server)
	}
	if !startup.consultArchiveRoot {
		t.Error("startup.consultArchiveRoot = false, want true when --archive-root was not passed")
	}
}

// TestLoadIngestSettings_UnusableSettingsFailStartup pins the other half of
// FR-002: a settings.json that exists but cannot be used fails startup —
// never a silent fall-through to defaults — with collect's config/scope
// exit class, naming both the settings path and the underlying cause. The
// read case (directory where the file should be) is chosen over chmod 0000
// because EISDIR is portable and does not silently pass under root.
func TestLoadIngestSettings_UnusableSettingsFailStartup(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T) string
		wantCause string
	}{
		{
			name: "invalid JSON",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeRawSettings(t, dir, `{"server": {"dataDir": "/tmp/one"} `)
				return dir
			},
			wantCause: "failed to parse settings",
		},
		{
			name: "unreadable path",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "settings.json"), 0o755); err != nil {
					t.Fatalf("mkdir in place of settings.json: %v", err)
				}
				return dir
			},
			wantCause: "failed to read settings",
		},
		{
			name: "failed validation",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				// A wildcard server.ingestBind fails Validate (CC-FR-002):
				// load-bearing for ingest, whose receiver must stay
				// loopback-only — a file failing this rule must stop
				// startup, not fall through to defaults.
				writeSettingsFile(t, dir, map[string]any{
					"server": map[string]any{"ingestBind": "0.0.0.0:8765"},
				})
				return dir
			},
			wantCause: "server.ingestBind",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.setup(t)
			settingsPath := filepath.Join(dir, "settings.json")

			startup, err := loadIngestSettings(false, dir)
			if err == nil {
				t.Fatalf("loadIngestSettings() = %+v, nil, want a startup failure", startup)
			}
			if startup != nil {
				t.Errorf("loadIngestSettings() = %+v with the error, want nil", startup)
			}
			if code := ExitCode(err); code != ExitConfigScope {
				t.Errorf("ExitCode(err) = %d, want ExitConfigScope (%d), collect's class for untrustworthy config", code, ExitConfigScope)
			}
			if !strings.Contains(err.Error(), settingsPath) {
				t.Errorf("error %q does not name the settings path %q", err, settingsPath)
			}
			if !strings.Contains(err.Error(), tc.wantCause) {
				t.Errorf("error %q does not contain the cause %q", err, tc.wantCause)
			}
		})
	}
}

// TestLoadIngestSettings_ErrorDoesNotEchoFileContent pins FR-002's
// no-content rule: settings.json on dual-role hosts can carry collector
// credentials, so the startup error names the path and the parse failure
// but never the file's keys or values.
func TestLoadIngestSettings_ErrorDoesNotEchoFileContent(t *testing.T) {
	dir := t.TempDir()
	writeRawSettings(t, dir, `{"slackBotToken": "xoxp-SECRET-TOKEN-DO-NOT-ECHO-9876543210" not-json}`)

	_, err := loadIngestSettings(false, dir)
	if err == nil {
		t.Fatal("loadIngestSettings() error = nil, want the malformed file to fail startup")
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "settings.json")) {
		t.Errorf("error %q does not name the settings path", err)
	}
	if strings.Contains(err.Error(), "xoxp-SECRET-TOKEN-DO-NOT-ECHO-9876543210") {
		t.Errorf("error %q echoes the file's secret value", err)
	}
	if strings.Contains(err.Error(), "slackBotToken") {
		t.Errorf("error %q echoes the file's key names", err)
	}
}

// TestLoadIngestSettings_UnknownKeyWarnsButProceeds pins FR-002's
// tolerate-with-warning branch — the contrasting case of
// UnusableSettingsFailStartup: a settings.json carrying an unknown
// top-level key alongside a valid server section loads cleanly, so ingest
// startup proceeds, the archive-root consultation gate stays open, and the
// server section still parses. The unknown key's value is a sentinel so
// the no-echo rule is assertable: the load's warning names the key and
// never its value. Note the wiring gap this test documents rather than
// plumbs: loadIngestSettings keeps only LoadResult's Settings, so no
// warning text reaches the ingest operator today (runBuild drops them the
// same way); surfacing them would be a behavior change beyond this fix
// loop, so the warning assertions read the same bytes through
// config.LoadSettings — the exact load ingest's startup delegates to —
// pinning what any future surfacing must print.
func TestLoadIngestSettings_UnknownKeyWarnsButProceeds(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	const sentinel = "SENTINEL-VALUE-DO-NOT-ECHO-2c4f"
	writeSettingsFile(t, dir, map[string]any{
		"totallyUnknownKey": sentinel,
		"server":            map[string]any{"dataDir": dataDir},
	})

	startup, err := loadIngestSettings(false, dir)
	if err != nil {
		t.Fatalf("loadIngestSettings() error = %v, want the unknown key tolerated (warnings MUST not block startup)", err)
	}
	if !startup.consultArchiveRoot {
		t.Error("consultArchiveRoot = false, want true: an unknown key must not close the settings layer")
	}
	if startup.settings == nil || startup.settings.Server == nil {
		t.Fatal("startup.settings.Server = nil, want the valid server section loaded alongside the unknown key")
	}
	if got := startup.settings.Server.DataDir; got != dataDir {
		t.Errorf("server.dataDir = %q, want the fixture value %q", got, dataDir)
	}

	// The warning for these exact bytes names the key without its value
	// (FR-002's no-echo rule: unknown-key warnings name the key, never its
	// value).
	res, err := config.LoadSettings(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("config.LoadSettings() error = %v", err)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("len(Warnings) = %d, want 1 naming the unknown key (got %v)", len(res.Warnings), res.Warnings)
	}
	if !strings.Contains(res.Warnings[0], `"totallyUnknownKey"`) {
		t.Errorf("warning %q does not name the unknown key totallyUnknownKey", res.Warnings[0])
	}
	if strings.Contains(res.Warnings[0], sentinel) {
		t.Errorf("warning %q echoes the unknown key's sentinel value", res.Warnings[0])
	}
}

// TestLoadIngestSettings_ArchiveRootFlagGatesConsultation pins the gate's
// two positions (FR-002, design Risk 3): without an explicit --archive-root
// the settings layer participates in the root chain; with one it does not —
// yet settings are still loaded in both positions, because the gate is
// consultative, not a file skip: the --build trigger's build section and
// the future --addr chain read the same single load.
func TestLoadIngestSettings_ArchiveRootFlagGatesConsultation(t *testing.T) {
	dir := t.TempDir()
	// server.dataDir is pinned so the load is observably real in both
	// gate positions.
	writeSettingsFile(t, dir, map[string]any{
		"server": map[string]any{"dataDir": t.TempDir()},
	})

	startup, err := loadIngestSettings(false, dir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}
	if !startup.consultArchiveRoot {
		t.Error("consultArchiveRoot = false without --archive-root, want true: settings participate in the root chain")
	}
	if startup.settings == nil || startup.settings.Server == nil {
		t.Fatal("startup.settings.Server = nil, want the loaded server section")
	}

	startup, err = loadIngestSettings(true, dir)
	if err != nil {
		t.Fatalf("loadIngestSettings(true, …) error = %v", err)
	}
	if startup.consultArchiveRoot {
		t.Error("consultArchiveRoot = true with an explicit --archive-root, want false: the gate closes")
	}
	if startup.settings == nil || startup.settings.Server == nil {
		t.Fatal("startup.settings.Server = nil behind a closed gate, want settings still loaded (the gate is consultative, not a file skip)")
	}
}

// TestIngestCmd_BuildDebounceCheckPrecedesSettingsLoad pins the RunE's
// statement order now that it loads settings: the --build-debounce usage
// check stays first, erroring before any settings read. The config
// directory holds malformed settings.json, so a regressed order surfaces as
// a settings-load error and fails this test — the usage error must win.
func TestIngestCmd_BuildDebounceCheckPrecedesSettingsLoad(t *testing.T) {
	dir := t.TempDir()
	withConfigDir(t, dir)
	writeRawSettings(t, dir, `{"server": {"ingestBind": `)

	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--build-debounce", "45s", "--archive-root", t.TempDir()})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ingest accepted --build-debounce without --build")
		}
		if !strings.Contains(err.Error(), "--build-debounce requires --build") {
			t.Errorf("error = %v, want the usage check's error, not a settings-load failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not fail fast on --build-debounce without --build")
	}
}

// canonicalize derives path's canonical form through the same
// build.CanonicalPath guard resolveIngestPaths delegates to, so expected
// values compare canonical-to-canonical: t.TempDir() lives behind macOS's
// /var → /private/var symlink, and hardcoding the raw path would fail
// there.
func canonicalize(t *testing.T, path string) string {
	t.Helper()
	resolved, err := build.CanonicalPath(path)
	if err != nil {
		t.Fatalf("CanonicalPath(%q): %v", path, err)
	}
	return resolved
}

// TestResolveIngestPaths_UnifiedChain pins ingest-server-paths FR-001 at
// the command's resolution seam: the archive root follows explicit flag
// > server.dataDir > GET_OUT_ARCHIVE_ROOT > ~/.get-out, with raw/ and
// slack.db derived beneath whichever layer won. Every case redirects HOME
// and pins GET_OUT_ARCHIVE_ROOT so no layer can touch the operator's real
// home or environment (design Risk 4), and the no-flag cases carry the
// inert cobra flag default as a decoy — it must never masquerade as the
// explicit layer and swallow settings or environment.
func TestResolveIngestPaths_UnifiedChain(t *testing.T) {
	flagDir := t.TempDir()
	settingsDir := t.TempDir()
	envDir := t.TempDir()
	homeDir := t.TempDir()
	// The value newIngestCmd binds when --archive-root is absent: inert
	// under the open gate, and a live decoy if the gate ever leaks.
	inertDefault := filepath.Join(homeDir, ".get-out")

	cases := []struct {
		name         string
		settings     map[string]any // nil: no settings.json
		flagExplicit bool
		flagValue    string
		envRoot      string // "": GET_OUT_ARCHIVE_ROOT unset for the chain
		wantRoot     string
	}{
		{
			name:         "flag wins over server.dataDir and environment",
			settings:     map[string]any{"server": map[string]any{"dataDir": settingsDir}},
			flagExplicit: true,
			flagValue:    flagDir,
			envRoot:      envDir,
			wantRoot:     canonicalize(t, flagDir),
		},
		{
			name:      "server.dataDir without the flag",
			settings:  map[string]any{"server": map[string]any{"dataDir": settingsDir}},
			flagValue: inertDefault,
			envRoot:   envDir,
			wantRoot:  canonicalize(t, settingsDir),
		},
		{
			name:      "environment between settings and default",
			flagValue: inertDefault,
			envRoot:   envDir,
			wantRoot:  canonicalize(t, envDir),
		},
		{
			name:      "server.dataDir wins over environment",
			settings:  map[string]any{"server": map[string]any{"dataDir": settingsDir}},
			flagValue: inertDefault,
			envRoot:   envDir,
			wantRoot:  canonicalize(t, settingsDir),
		},
		{
			name:      "default last",
			flagValue: inertDefault,
			wantRoot:  canonicalize(t, filepath.Join(homeDir, ".get-out")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgDir := t.TempDir()
			withConfigDir(t, cfgDir)
			if tc.settings != nil {
				writeSettingsFile(t, cfgDir, tc.settings)
			}
			t.Setenv("GET_OUT_ARCHIVE_ROOT", tc.envRoot)
			t.Setenv("HOME", homeDir)

			startup, err := loadIngestSettings(tc.flagExplicit, configDir)
			if err != nil {
				t.Fatalf("loadIngestSettings(%v, …) error = %v", tc.flagExplicit, err)
			}
			paths, err := resolveIngestPaths(&ingestFlags{archiveRoot: tc.flagValue}, startup)
			if err != nil {
				t.Fatalf("resolveIngestPaths() error = %v", err)
			}
			if paths.ArchiveRoot != tc.wantRoot {
				t.Errorf("ArchiveRoot = %q, want %q", paths.ArchiveRoot, tc.wantRoot)
			}
			if wantRaw := canonicalize(t, filepath.Join(tc.wantRoot, "raw")); paths.RawRoot != wantRaw {
				t.Errorf("RawRoot = %q, want %q", paths.RawRoot, wantRaw)
			}
			if wantDB := canonicalize(t, filepath.Join(tc.wantRoot, "slack.db")); paths.DB != wantDB {
				t.Errorf("DB = %q, want %q", paths.DB, wantDB)
			}
		})
	}
}

// TestResolveIngestPaths_EmptyFlagIsExplicit pins FR-002's empty-value
// clause at the resolution seam: `--archive-root ""` is an explicit pass
// (Cobra Changed semantics), so the absolute-path guard rejects it rather
// than treating it as absent — neither server.dataDir nor
// GET_OUT_ARCHIVE_ROOT may rescue an explicitly empty root.
func TestResolveIngestPaths_EmptyFlagIsExplicit(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"dataDir": t.TempDir()},
	})
	t.Setenv("GET_OUT_ARCHIVE_ROOT", t.TempDir())

	startup, err := loadIngestSettings(true, cfgDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(true, …) error = %v", err)
	}
	paths, err := resolveIngestPaths(&ingestFlags{}, startup)
	if err == nil {
		t.Fatalf("resolveIngestPaths() = %+v, nil, want the explicitly empty root rejected", paths)
	}
	if !strings.Contains(err.Error(), "path is empty") {
		t.Errorf("error = %v, want the absolute-path guard's empty-path rejection", err)
	}
}

// TestResolveIngestPaths_ExplicitFlagGuardParity pins FR-001's guard
// parity for explicit flag values: a traversal-laden --archive-root is
// rejected with the same guard error a standalone build produces feeding
// the same value through its environment layer — one guard, one message,
// every server-role command.
func TestResolveIngestPaths_ExplicitFlagGuardParity(t *testing.T) {
	withConfigDir(t, t.TempDir())

	startup, err := loadIngestSettings(true, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(true, …) error = %v", err)
	}
	_, err = resolveIngestPaths(&ingestFlags{archiveRoot: "../escape"}, startup)
	if err == nil {
		t.Fatal("resolveIngestPaths() accepted a \"..\"-traversal archive root, want rejection")
	}

	// The standalone build path feeding the same value through its own
	// layer must produce the identical error (FR-001: no server-role
	// command may accept a root another rejects, or word it differently).
	_, wantErr := build.ResolvePaths(build.PathOptions{
		Getenv: func(string) string { return "../escape" },
	})
	if wantErr == nil {
		t.Fatal("build.ResolvePaths() accepted a \"..\"-traversal env root, want rejection")
	}
	if err.Error() != wantErr.Error() {
		t.Errorf("ingest guard error %q differs from build guard error %q", err, wantErr)
	}
}

// TestLoadIngestSettings_TraversalDataDirFailsStartup pins the settings
// layer of FR-001's guard parity: server.dataDir carrying a ".." segment
// fails ServerConfig.Validate inside the shared LoadSettings — the same
// load a standalone build performs — so ingest's startup rejects the
// value before any resolution, exactly as build's startup does.
func TestLoadIngestSettings_TraversalDataDirFailsStartup(t *testing.T) {
	dir := t.TempDir()
	writeRawSettings(t, dir, `{"server": {"dataDir": "/tmp/ok/../escape"}}`)

	_, err := loadIngestSettings(false, dir)
	if err == nil {
		t.Fatal("loadIngestSettings() accepted a traversal server.dataDir, want a startup failure")
	}
	if code := ExitCode(err); code != ExitConfigScope {
		t.Errorf("ExitCode(err) = %d, want ExitConfigScope (%d)", code, ExitConfigScope)
	}
	if !strings.Contains(err.Error(), "server.dataDir") {
		t.Errorf("error %q does not name the failing rule server.dataDir", err)
	}
}

// TestResolveIngestPaths_MatchesStandaloneBuild pins the convergence half
// of FR-001: from identical settings bytes with no explicit flag, ingest's
// resolution and a standalone `get-out build`'s ResolvePaths call
// (runBuild's shape: Settings, no ArchiveRoot) produce identical
// archive-root, raw/, and slack.db paths.
func TestResolveIngestPaths_MatchesStandaloneBuild(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	dataDir := t.TempDir()
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"dataDir": dataDir},
	})
	// Neither side may consult the environment behind the settings layer,
	// and the redirected HOME keeps even a leaked default layer hermetic.
	t.Setenv("GET_OUT_ARCHIVE_ROOT", t.TempDir())
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)

	startup, err := loadIngestSettings(false, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}
	// The inert flag default cobra binds when --archive-root is absent
	// (HOME is redirected, so it lands inside the temp home): it must not
	// leak into the chain as an explicit layer.
	flags := &ingestFlags{archiveRoot: config.DefaultConfigDir()}

	got, err := resolveIngestPaths(flags, startup)
	if err != nil {
		t.Fatalf("resolveIngestPaths() error = %v", err)
	}
	want, err := build.ResolvePaths(build.PathOptions{Settings: startup.settings})
	if err != nil {
		t.Fatalf("build.ResolvePaths() error = %v", err)
	}
	if got.ArchiveRoot != want.ArchiveRoot || got.RawRoot != want.RawRoot || got.DB != want.DB {
		t.Errorf("ingest paths (root %s, raw %s, db %s) differ from standalone-build paths (root %s, raw %s, db %s) built from identical settings",
			got.ArchiveRoot, got.RawRoot, got.DB, want.ArchiveRoot, want.RawRoot, want.DB)
	}
	if want := canonicalize(t, dataDir); got.ArchiveRoot != want {
		t.Errorf("ArchiveRoot = %q, want the settings layer %q", got.ArchiveRoot, want)
	}
}

// TestResolveIngestPaths_ReceiverAndTriggerAgree pins the consistency
// this task exists for: with the gate open and server.dataDir configured,
// the receiver's startup resolution and the --build trigger's wiring —
// handed the same flags (holding an inert decoy root) and the same
// startup load — resolve identical paths, and the trigger's startup line
// names the receiver's database and raw root rather than the decoy's.
func TestResolveIngestPaths_ReceiverAndTriggerAgree(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	dataDir := t.TempDir()
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"dataDir": dataDir},
	})
	homeDir := t.TempDir()
	t.Setenv("GET_OUT_ARCHIVE_ROOT", "")
	t.Setenv("HOME", homeDir)

	startup, err := loadIngestSettings(false, configDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}
	flags := &ingestFlags{archiveRoot: filepath.Join(homeDir, "decoy"), buildDebounce: "1s"}

	paths, err := resolveIngestPaths(flags, startup)
	if err != nil {
		t.Fatalf("resolveIngestPaths() error = %v", err)
	}
	if want := canonicalize(t, dataDir); paths.ArchiveRoot != want {
		t.Fatalf("receiver ArchiveRoot = %q, want the settings layer %q", paths.ArchiveRoot, want)
	}

	// The trigger wiring resolves through the same function; its startup
	// line must name the receiver's paths (AP-003 writer seams capture
	// it), proving the two consumers cannot diverge.
	stdoutBuf := &lockedBuffer{}
	stderrBuf := &lockedBuffer{}
	opts := ingest.Options{Stdout: stdoutBuf, Stderr: stderrBuf}
	debouncer, err := wireIngestBuildTrigger(flags, &opts, startup)
	if err != nil {
		t.Fatalf("wireIngestBuildTrigger() error = %v", err)
	}
	defer debouncer.Close()

	if !strings.Contains(stdoutBuf.String(), paths.DB) {
		t.Errorf("trigger startup line does not name the receiver's database %s: got %q", paths.DB, stdoutBuf.String())
	}
	if !strings.Contains(stdoutBuf.String(), paths.RawRoot) {
		t.Errorf("trigger startup line does not name the receiver's raw root %s: got %q", paths.RawRoot, stdoutBuf.String())
	}
	if strings.Contains(stdoutBuf.String(), "decoy") {
		t.Errorf("trigger startup line names the inert flag decoy, want the settings layer: got %q", stdoutBuf.String())
	}
}

// TestResolveIngestAddr_UnifiedChain pins ingest-server-paths FR-003 at the
// command's bind-resolution seam: the listen address follows explicit
// --addr flag > settings server.ingestBind > ingest.DefaultAddr. File-backed
// cases go through loadIngestSettings so the loader's applyDefaults shape
// (a present server section always carries an ingestBind) is what the chain
// actually sees; the direct case pins the empty-bind guard that the loader
// cannot produce. No-flag cases carry the inert cobra flag default as a
// decoy — under the open gate it must never masquerade as the explicit
// layer and swallow the settings value.
func TestResolveIngestAddr_UnifiedChain(t *testing.T) {
	cases := []struct {
		name         string
		settings     map[string]any   // nil: no settings.json
		direct       *config.Settings // non-nil: startup built directly, no file
		addrExplicit bool
		flagValue    string
		wantAddr     string
	}{
		{
			name:         "flag wins over server.ingestBind",
			settings:     map[string]any{"server": map[string]any{"ingestBind": "127.0.0.1:9876"}},
			addrExplicit: true,
			flagValue:    "127.0.0.1:5555",
			wantAddr:     "127.0.0.1:5555",
		},
		{
			name:      "server.ingestBind without the flag",
			settings:  map[string]any{"server": map[string]any{"ingestBind": "127.0.0.1:9876"}},
			flagValue: ingest.DefaultAddr, // inert cobra default: a decoy under the open gate
			wantAddr:  "127.0.0.1:9876",
		},
		{
			name:      "no settings file falls to the default",
			flagValue: ingest.DefaultAddr,
			wantAddr:  ingest.DefaultAddr,
		},
		{
			name:      "settings without a server section falls to the default",
			settings:  map[string]any{"logLevel": "DEBUG"},
			flagValue: ingest.DefaultAddr,
			wantAddr:  ingest.DefaultAddr,
		},
		{
			name:      "empty ingestBind on a direct Settings falls to the default",
			direct:    &config.Settings{Server: &config.ServerConfig{}}, // section present, no bind
			flagValue: ingest.DefaultAddr,
			wantAddr:  ingest.DefaultAddr,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var startup *ingestStartupSettings
			if tc.direct != nil {
				startup = &ingestStartupSettings{settings: tc.direct}
			} else {
				cfgDir := t.TempDir()
				withConfigDir(t, cfgDir)
				if tc.settings != nil {
					writeSettingsFile(t, cfgDir, tc.settings)
				}
				loaded, err := loadIngestSettings(false, cfgDir)
				if err != nil {
					t.Fatalf("loadIngestSettings(false, …) error = %v", err)
				}
				startup = loaded
			}

			got, err := resolveIngestAddr(&ingestFlags{addr: tc.flagValue}, startup, tc.addrExplicit)
			if err != nil {
				t.Fatalf("resolveIngestAddr() error = %v", err)
			}
			if got != tc.wantAddr {
				t.Errorf("resolveIngestAddr() = %q, want %q", got, tc.wantAddr)
			}
		})
	}
}

// TestResolveIngestAddr_ExplicitEmptyIsRejected pins FR-002's empty-value
// clause on the bind chain: `--addr ""` is an explicit pass (Cobra Changed
// semantics), so it is rejected — not treated as absent, and not silently
// replaced by pkg/ingest's normalize default — and neither server.ingestBind
// nor ingest.DefaultAddr may rescue it. The contrast case proves the same
// settings still resolve when the flag is genuinely absent.
func TestResolveIngestAddr_ExplicitEmptyIsRejected(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"ingestBind": "127.0.0.1:9876"},
	})

	startup, err := loadIngestSettings(false, cfgDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}

	addr, err := resolveIngestAddr(&ingestFlags{}, startup, true)
	if err == nil {
		t.Fatalf("resolveIngestAddr(explicit empty) = %q, nil, want the empty value rejected, not silently replaced", addr)
	}
	for _, want := range []string{"--addr", "must not be empty"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if addr != "" {
		t.Errorf("resolveIngestAddr(explicit empty) = %q alongside the error, want no resolved address", addr)
	}

	// Contrast: without the flag the same settings resolve normally — the
	// rejection is the explicit pass, not the settings layer failing.
	got, err := resolveIngestAddr(&ingestFlags{addr: ingest.DefaultAddr}, startup, false)
	if err != nil {
		t.Fatalf("resolveIngestAddr(no flag) error = %v", err)
	}
	if got != "127.0.0.1:9876" {
		t.Errorf("resolveIngestAddr(no flag) = %q, want the settings value 127.0.0.1:9876", got)
	}
}

// TestResolveIngestAddr_LoaderDefaultedIngestBind documents the FR-004
// convergence from the settings side: a server section that omits
// ingestBind gets DefaultServerIngestBind from LoadSettings' applyDefaults,
// and the chain resolves that value — identical to ingest.DefaultAddr, so a
// present-but-unconfigured section and no section at all converge on the
// same 127.0.0.1:8765.
func TestResolveIngestAddr_LoaderDefaultedIngestBind(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"dataDir": t.TempDir()},
	})

	startup, err := loadIngestSettings(false, cfgDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}
	if startup.settings.Server == nil {
		t.Fatal("startup.settings.Server = nil, want the present section loaded")
	}
	if got := startup.settings.Server.IngestBind; got != config.DefaultServerIngestBind {
		t.Fatalf("Server.IngestBind = %q, want the loader default %q", got, config.DefaultServerIngestBind)
	}

	got, err := resolveIngestAddr(&ingestFlags{addr: ingest.DefaultAddr}, startup, false)
	if err != nil {
		t.Fatalf("resolveIngestAddr() error = %v", err)
	}
	if got != ingest.DefaultAddr {
		t.Errorf("resolveIngestAddr() = %q, want the loader-defaulted bind, identical to ingest.DefaultAddr %q", got, ingest.DefaultAddr)
	}
	if config.DefaultServerIngestBind != ingest.DefaultAddr {
		t.Errorf("config.DefaultServerIngestBind (%q) and ingest.DefaultAddr (%q) diverged: FR-004 pins both to 127.0.0.1:8765", config.DefaultServerIngestBind, ingest.DefaultAddr)
	}
}

// TestResolveIngestAddr_ResolvedValuePassesReceiverValidation pins the
// validation half of FR-003: the address the chain resolves from the
// settings layer must satisfy the receiver's existing construction-time
// loopback rule. ingest.NewServer runs that rule (plus the archive-root
// probe against a t.TempDir) without opening a socket, so the check is the
// receiver's own — the chain adds no rule and weakens none.
func TestResolveIngestAddr_ResolvedValuePassesReceiverValidation(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"ingestBind": "127.0.0.1:9876"},
	})

	startup, err := loadIngestSettings(false, cfgDir)
	if err != nil {
		t.Fatalf("loadIngestSettings(false, …) error = %v", err)
	}

	addr, err := resolveIngestAddr(&ingestFlags{addr: ingest.DefaultAddr}, startup, false)
	if err != nil {
		t.Fatalf("resolveIngestAddr() error = %v", err)
	}
	if addr != "127.0.0.1:9876" {
		t.Fatalf("resolveIngestAddr() = %q, want the settings value 127.0.0.1:9876", addr)
	}
	if _, err := ingest.NewServer(ingest.Options{
		Addr:        addr,
		ArchiveRoot: t.TempDir(),
		Stdout:      io.Discard,
		Stderr:      io.Discard,
	}); err != nil {
		t.Fatalf("ingest.NewServer rejected the chain-resolved address %q: %v", addr, err)
	}
}

// TestIngestCmd_ExplicitEmptyAddrIsRejected pins the RunE wiring of the
// bind chain's gate at the command level: `--addr ""` — an explicit pass
// per FR-002 — fails startup with the chain's rejection error, before any
// listener opens, even though settings.json carries a server.ingestBind
// that a value-based gate would have fallen through to.
func TestIngestCmd_ExplicitEmptyAddrIsRejected(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"ingestBind": "127.0.0.1:9876"},
	})

	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--addr", "", "--archive-root", t.TempDir()})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ingest accepted an explicitly empty --addr")
		}
		if !strings.Contains(err.Error(), "--addr must not be empty") {
			t.Errorf("error = %v, want the bind chain's empty-value rejection", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not fail fast on an explicitly empty --addr")
	}
}

// TestIngestCmd_ExplicitEmptyArchiveRootIsRejected mirrors the addr twin
// (TestIngestCmd_ExplicitEmptyAddrIsRejected) for FR-002's empty-value
// clause on the archive-root chain: `--archive-root ""` — an explicit pass
// per Cobra Changed semantics — fails startup through the absolute-path
// guard, never silently falling through to the resolvable server.dataDir
// the settings carry (a value-based gate would have consulted it). This
// pins the RunE's cmd.Flags().Changed("archive-root") wiring — the hop the
// resolution-seam test (TestResolveIngestPaths_EmptyFlagIsExplicit) cannot
// see. The failure lands in RunE's resolveIngestPaths call, before the
// addr chain resolves and before any listener opens; a regressed gate that
// fell through to settings would start serving instead and trip the
// fail-fast timeout below.
func TestIngestCmd_ExplicitEmptyArchiveRootIsRejected(t *testing.T) {
	cfgDir := t.TempDir()
	withConfigDir(t, cfgDir)
	writeSettingsFile(t, cfgDir, map[string]any{
		"server": map[string]any{"dataDir": t.TempDir()},
	})

	cmd := newIngestCmd()
	cmd.SetArgs([]string{"--archive-root", ""})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("ingest accepted an explicitly empty --archive-root")
		}
		for _, want := range []string{"resolve archive root", "path is empty"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want the archive-root chain's guard rejection containing %q", err, want)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ingest did not fail fast on an explicitly empty --archive-root")
	}
}
