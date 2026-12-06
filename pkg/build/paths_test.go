package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
)

// mustEvalSymlinks resolves p's symlinks, failing the test on error.
// macOS temp directories live under /var/folders, itself a symlink to
// /private/var, so expected canonical paths must be built from the
// resolved temp directory, never the raw t.TempDir() string.
func mustEvalSymlinks(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(%q) error: %v", p, err)
	}
	return resolved
}

// emptyGetenv is an injected environment lookup that reports no variables,
// pinning the env layer as unset without touching the real environment.
func emptyGetenv(string) string { return "" }

// wantErrContains asserts err is non-nil and its message contains every
// wanted substring.
func wantErrContains(t *testing.T, err error, context string, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: got nil error, want error containing %q", context, wants)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %q does not contain %q", context, err, want)
		}
	}
}

func TestPathConstants_MatchSpecContract(t *testing.T) {
	if FilePerm != fs.FileMode(0o600) {
		t.Errorf("FilePerm = %#o, want 0600", FilePerm)
	}
	if DirPerm != fs.FileMode(0o700) {
		t.Errorf("DirPerm = %#o, want 0700", DirPerm)
	}
	if ArchiveRootEnvVar != "GET_OUT_ARCHIVE_ROOT" {
		t.Errorf("ArchiveRootEnvVar = %q, want %q", ArchiveRootEnvVar, "GET_OUT_ARCHIVE_ROOT")
	}
}

func TestCanonicalPath_RejectsTraversalAndEmpty(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		wantErrPart string
	}{
		{"empty path", "", "path is empty"},
		{"dot dot alone", "..", `".." path segment`},
		{"dot dot trailing separator", "../", `".." path segment`},
		{"FR-006 traversal flag", "../../../etc/slack.db", `".." path segment`},
		{"interior traversal", "a/../../b", `".." path segment`},
		{"windows style separators", `a\..\b`, `".." path segment`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalPath(tc.path)
			wantErrContains(t, err, "CanonicalPath", tc.wantErrPart)
			if got != "" {
				t.Errorf("CanonicalPath(%q) = %q, want empty string on error", tc.path, got)
			}
			if tc.path != "" && !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.path)) {
				t.Errorf("CanonicalPath(%q) error %q does not name the path", tc.path, err)
			}
		})
	}
}

func TestCanonicalPath_ResolvesCanonicalForm(t *testing.T) {
	tmp := t.TempDir()
	resolvedTmp := mustEvalSymlinks(t, tmp)

	if err := os.MkdirAll(filepath.Join(tmp, "existing"), DirPerm); err != nil {
		t.Fatalf("create existing directory: %v", err)
	}
	cwd := filepath.Join(tmp, "cwd")
	if err := os.MkdirAll(cwd, DirPerm); err != nil {
		t.Fatalf("create cwd: %v", err)
	}

	cases := []struct {
		name string
		path string
		want string
	}{
		{
			name: "existing directory resolves its symlinks",
			path: filepath.Join(tmp, "existing"),
			want: filepath.Join(resolvedTmp, "existing"),
		},
		{
			name: "non existing tail is kept verbatim",
			path: filepath.Join(tmp, "raw", "T01", "C01", "2026", "12", "05.jsonl"),
			want: filepath.Join(resolvedTmp, "raw", "T01", "C01", "2026", "12", "05.jsonl"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CanonicalPath(tc.path)
			if err != nil {
				t.Fatalf("CanonicalPath(%q) error: %v", tc.path, err)
			}
			if got != tc.want {
				t.Errorf("CanonicalPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}

	// Relative paths resolve against the working directory; a ".." pair
	// that cleaning resolves away (a/../b cleans to b) is accepted per
	// FR-006's cleaned-form rule and resolves through the cwd.
	t.Chdir(cwd)
	got, err := CanonicalPath("slack.db")
	if err != nil {
		t.Fatalf("CanonicalPath(%q) error: %v", "slack.db", err)
	}
	want := filepath.Join(resolvedTmp, "cwd", "slack.db")
	if got != want {
		t.Errorf("CanonicalPath(%q) = %q, want %q", "slack.db", got, want)
	}
	got, err = CanonicalPath(filepath.Join("a", "..", "other.db"))
	if err != nil {
		t.Fatalf("CanonicalPath(a/../other.db) error: %v", err)
	}
	want = filepath.Join(resolvedTmp, "cwd", "other.db")
	if got != want {
		t.Errorf("CanonicalPath(a/../other.db) = %q, want %q", got, want)
	}
}

func TestResolveWithinRoot_EnforcesArchiveRootContainment(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "archive")
	if err := os.MkdirAll(root, DirPerm); err != nil {
		t.Fatalf("create archive root: %v", err)
	}
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(outside, DirPerm); err != nil {
		t.Fatalf("create outside directory: %v", err)
	}
	resolvedRoot := mustEvalSymlinks(t, root)

	// A symlink under the root whose target escapes it.
	escapeLink := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}
	// A symlink under the root whose target stays inside it, with a
	// relative target so resolution through the link's directory is
	// exercised too.
	if err := os.MkdirAll(filepath.Join(root, "real"), DirPerm); err != nil {
		t.Fatalf("create real directory: %v", err)
	}
	insideLink := filepath.Join(root, "inside-link")
	if err := os.Symlink("real", insideLink); err != nil {
		t.Fatalf("create internal symlink: %v", err)
	}

	cases := []struct {
		name         string
		path         string
		want         string
		wantErrPart  string
		wantBoundary bool
	}{
		{
			name: "root itself is within",
			path: root,
			want: resolvedRoot,
		},
		{
			name: "child directory is within",
			path: filepath.Join(root, "raw"),
			want: filepath.Join(resolvedRoot, "raw"),
		},
		{
			name: "deep child is within",
			path: filepath.Join(root, "a", "b", "slack.db"),
			want: filepath.Join(resolvedRoot, "a", "b", "slack.db"),
		},
		{
			name: "internal symlink resolves inside",
			path: insideLink,
			want: filepath.Join(resolvedRoot, "real"),
		},
		{
			name:         "sibling sharing the root prefix is rejected",
			path:         filepath.Join(tmp, "archive-evil", "slack.db"),
			wantErrPart:  "outside archive root",
			wantBoundary: true,
		},
		{
			name:         "absolute escape is rejected",
			path:         "/etc/slack.db",
			wantErrPart:  "outside archive root",
			wantBoundary: true,
		},
		{
			name:         "symlink target escape is rejected",
			path:         escapeLink,
			wantErrPart:  "outside archive root",
			wantBoundary: true,
		},
		{
			name:        "traversal path is rejected",
			path:        "../../etc/slack.db",
			wantErrPart: `".." path segment`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveWithinRoot(root, tc.path)
			if tc.wantErrPart == "" {
				if err != nil {
					t.Fatalf("ResolveWithinRoot(%q) error: %v", tc.path, err)
				}
				if got != tc.want {
					t.Errorf("ResolveWithinRoot(%q) = %q, want %q", tc.path, got, tc.want)
				}
				return
			}
			wantErrContains(t, err, "ResolveWithinRoot", tc.wantErrPart, tc.path)
			if tc.wantBoundary && !strings.Contains(err.Error(), resolvedRoot) {
				t.Errorf("ResolveWithinRoot(%q) error %q does not name the archive root boundary %q",
					tc.path, err, resolvedRoot)
			}
		})
	}
}

func TestResolvePaths_ResolvesArchiveRootLayers(t *testing.T) {
	tmp := t.TempDir()
	resolvedTmp := mustEvalSymlinks(t, tmp)

	dataDir := filepath.Join(tmp, "data")
	envRoot := filepath.Join(tmp, "from-env")
	defaultRoot := filepath.Join(tmp, "default-root")
	homeDir := filepath.Join(tmp, "home")

	envGetenv := func(key string) string {
		if key == ArchiveRootEnvVar {
			return envRoot
		}
		return ""
	}
	tildeEnvGetenv := func(key string) string {
		if key == ArchiveRootEnvVar {
			return "~"
		}
		return ""
	}
	tildeHome := func() (string, error) { return homeDir, nil }

	// The built-in default layer resolves through config.DefaultConfigDir
	// (~/.get-out); the expected value is that directory canonicalized.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error: %v", err)
	}
	wantBuiltinDefault := filepath.Join(mustEvalSymlinks(t, home), ".get-out")

	cases := []struct {
		name     string
		opts     PathOptions
		wantRoot string
	}{
		{
			name:     "default layer",
			opts:     PathOptions{DefaultRoot: defaultRoot, Getenv: emptyGetenv},
			wantRoot: filepath.Join(resolvedTmp, "default-root"),
		},
		{
			name:     "env layer overrides default",
			opts:     PathOptions{DefaultRoot: defaultRoot, Getenv: envGetenv},
			wantRoot: filepath.Join(resolvedTmp, "from-env"),
		},
		{
			name:     "empty env value is unset",
			opts:     PathOptions{DefaultRoot: defaultRoot, Getenv: emptyGetenv},
			wantRoot: filepath.Join(resolvedTmp, "default-root"),
		},
		{
			name: "config layer overrides env",
			opts: PathOptions{
				Settings:    &config.Settings{Server: &config.ServerConfig{DataDir: dataDir}},
				DefaultRoot: defaultRoot,
				Getenv:      envGetenv,
			},
			wantRoot: filepath.Join(resolvedTmp, "data"),
		},
		{
			name: "server section without dataDir falls to env",
			opts: PathOptions{
				Settings:    &config.Settings{Server: &config.ServerConfig{}},
				DefaultRoot: defaultRoot,
				Getenv:      envGetenv,
			},
			wantRoot: filepath.Join(resolvedTmp, "from-env"),
		},
		{
			name:     "nil settings falls to env",
			opts:     PathOptions{DefaultRoot: defaultRoot, Getenv: envGetenv},
			wantRoot: filepath.Join(resolvedTmp, "from-env"),
		},
		{
			name: "dataDir tilde expands through injected home",
			opts: PathOptions{
				Settings: &config.Settings{
					Server: &config.ServerConfig{DataDir: "~"},
				},
				HomeDir: tildeHome,
				Getenv:  emptyGetenv,
			},
			wantRoot: filepath.Join(resolvedTmp, "home"),
		},
		{
			name: "dataDir tilde prefix joins the home directory",
			opts: PathOptions{
				Settings: &config.Settings{
					Server: &config.ServerConfig{DataDir: "~/data"},
				},
				HomeDir: tildeHome,
				Getenv:  emptyGetenv,
			},
			wantRoot: filepath.Join(resolvedTmp, "home", "data"),
		},
		{
			name:     "env tilde expands through injected home",
			opts:     PathOptions{Getenv: tildeEnvGetenv, HomeDir: tildeHome},
			wantRoot: filepath.Join(resolvedTmp, "home"),
		},
		{
			name: "explicit archive root wins over config and env",
			opts: PathOptions{
				ArchiveRoot: filepath.Join(tmp, "explicit"),
				Settings:    &config.Settings{Server: &config.ServerConfig{DataDir: dataDir}},
				DefaultRoot: defaultRoot,
				Getenv:      envGetenv,
			},
			wantRoot: filepath.Join(resolvedTmp, "explicit"),
		},
		{
			name:     "builtin default is config.DefaultConfigDir",
			opts:     PathOptions{Getenv: emptyGetenv},
			wantRoot: wantBuiltinDefault,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ResolvePaths(tc.opts)
			if err != nil {
				t.Fatalf("%s: ResolvePaths() error: %v", tc.name, err)
			}
			wantRaw := filepath.Join(tc.wantRoot, "raw")
			wantDB := filepath.Join(tc.wantRoot, "slack.db")
			if result.ArchiveRoot != tc.wantRoot {
				t.Errorf("%s: ArchiveRoot = %q, want %q", tc.name, result.ArchiveRoot, tc.wantRoot)
			}
			if result.RawRoot != wantRaw {
				t.Errorf("%s: RawRoot = %q, want %q", tc.name, result.RawRoot, wantRaw)
			}
			if result.DB != wantDB {
				t.Errorf("%s: DB = %q, want %q", tc.name, result.DB, wantDB)
			}
		})
	}
}

func TestResolvePaths_RejectsInvalidArchiveRootLayers(t *testing.T) {
	cases := []struct {
		name        string
		opts        PathOptions
		wantErrPart string
	}{
		{
			name: "env traversal is rejected",
			opts: PathOptions{
				Getenv: func(key string) string {
					if key == ArchiveRootEnvVar {
						return "../../etc"
					}
					return ""
				},
			},
			wantErrPart: `".." path segment`,
		},
		{
			name: "dataDir traversal is rejected",
			opts: PathOptions{
				Settings: &config.Settings{
					Server: &config.ServerConfig{DataDir: "../.."},
				},
				Getenv: emptyGetenv,
			},
			wantErrPart: `".." path segment`,
		},
		{
			name:        "explicit archive root traversal is rejected",
			opts:        PathOptions{ArchiveRoot: "..", Getenv: emptyGetenv},
			wantErrPart: `".." path segment`,
		},
		{
			name: "home lookup failure is surfaced",
			opts: PathOptions{
				Settings: &config.Settings{
					Server: &config.ServerConfig{DataDir: "~/data"},
				},
				HomeDir: func() (string, error) {
					return "", errors.New("no home")
				},
				Getenv: emptyGetenv,
			},
			wantErrPart: "determine home directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ResolvePaths(tc.opts)
			wantErrContains(t, err, tc.name, "resolve archive root", tc.wantErrPart)
			if result != nil {
				t.Errorf("%s: ResolvePaths() = %+v, want nil result on error", tc.name, result)
			}
		})
	}
}

func TestResolvePaths_FlagOverridesAndValidation(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "archive")
	if err := os.MkdirAll(root, DirPerm); err != nil {
		t.Fatalf("create archive root: %v", err)
	}
	resolvedRoot := mustEvalSymlinks(t, root)

	newOpts := func(rawRoot, db string) PathOptions {
		return PathOptions{
			RawRoot:     rawRoot,
			DB:          db,
			DefaultRoot: root,
			Getenv:      emptyGetenv,
		}
	}

	t.Run("flags win over derived defaults", func(t *testing.T) {
		result, err := ResolvePaths(newOpts(
			filepath.Join(root, "custom-raw"),
			filepath.Join(root, "nested", "custom.db"),
		))
		if err != nil {
			t.Fatalf("ResolvePaths() error: %v", err)
		}
		wantRaw := filepath.Join(resolvedRoot, "custom-raw")
		wantDB := filepath.Join(resolvedRoot, "nested", "custom.db")
		if result.RawRoot != wantRaw {
			t.Errorf("RawRoot = %q, want %q", result.RawRoot, wantRaw)
		}
		if result.DB != wantDB {
			t.Errorf("DB = %q, want %q", result.DB, wantDB)
		}
		if result.RawRoot == filepath.Join(resolvedRoot, rawDirName) {
			t.Errorf("RawRoot = %q matched the derived default; flag must win", result.RawRoot)
		}
		if result.DB == filepath.Join(resolvedRoot, dbFileName) {
			t.Errorf("DB = %q matched the derived default; flag must win", result.DB)
		}
	})

	t.Run("raw root flag alone still derives db", func(t *testing.T) {
		result, err := ResolvePaths(newOpts(filepath.Join(root, "custom-raw"), ""))
		if err != nil {
			t.Fatalf("ResolvePaths() error: %v", err)
		}
		if result.RawRoot != filepath.Join(resolvedRoot, "custom-raw") {
			t.Errorf("RawRoot = %q, want %q", result.RawRoot, filepath.Join(resolvedRoot, "custom-raw"))
		}
		if result.DB != filepath.Join(resolvedRoot, "slack.db") {
			t.Errorf("DB = %q, want derived %q", result.DB, filepath.Join(resolvedRoot, "slack.db"))
		}
	})

	t.Run("db flag alone still derives raw root", func(t *testing.T) {
		result, err := ResolvePaths(newOpts("", filepath.Join(root, "custom.db")))
		if err != nil {
			t.Fatalf("ResolvePaths() error: %v", err)
		}
		if result.RawRoot != filepath.Join(resolvedRoot, "raw") {
			t.Errorf("RawRoot = %q, want derived %q", result.RawRoot, filepath.Join(resolvedRoot, "raw"))
		}
		if result.DB != filepath.Join(resolvedRoot, "custom.db") {
			t.Errorf("DB = %q, want %q", result.DB, filepath.Join(resolvedRoot, "custom.db"))
		}
	})

	t.Run("FR-006 traversal db is rejected", func(t *testing.T) {
		result, err := ResolvePaths(newOpts("", "../../../etc/slack.db"))
		wantErrContains(t, err, "ResolvePaths", "resolve --db", `".." path segment`)
		if result != nil {
			t.Errorf("ResolvePaths() = %+v, want nil result on error", result)
		}
	})

	t.Run("absolute db escape is rejected", func(t *testing.T) {
		result, err := ResolvePaths(newOpts("", "/etc/slack.db"))
		wantErrContains(t, err, "ResolvePaths", "resolve --db", "outside archive root", resolvedRoot)
		if result != nil {
			t.Errorf("ResolvePaths() = %+v, want nil result on error", result)
		}
	})

	t.Run("raw root escape is rejected", func(t *testing.T) {
		result, err := ResolvePaths(newOpts("/etc/raw", ""))
		wantErrContains(t, err, "ResolvePaths", "resolve --raw-root", "outside archive root")
		if result != nil {
			t.Errorf("ResolvePaths() = %+v, want nil result on error", result)
		}
	})

	t.Run("relative db within root is accepted", func(t *testing.T) {
		nest := filepath.Join(root, "nest")
		if err := os.MkdirAll(nest, DirPerm); err != nil {
			t.Fatalf("create nest: %v", err)
		}
		t.Chdir(nest)
		result, err := ResolvePaths(newOpts("", "slack.db"))
		if err != nil {
			t.Fatalf("ResolvePaths() error: %v", err)
		}
		wantDB := filepath.Join(resolvedRoot, "nest", "slack.db")
		if result.DB != wantDB {
			t.Errorf("DB = %q, want %q", result.DB, wantDB)
		}
		if result.RawRoot != filepath.Join(resolvedRoot, "raw") {
			t.Errorf("RawRoot = %q, want %q", result.RawRoot, filepath.Join(resolvedRoot, "raw"))
		}
	})

	t.Run("symlinked derived raw root is rejected", func(t *testing.T) {
		outside := filepath.Join(tmp, "outside")
		if err := os.MkdirAll(outside, DirPerm); err != nil {
			t.Fatalf("create outside directory: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(root, rawDirName)); err != nil {
			t.Fatalf("create escaping raw symlink: %v", err)
		}
		result, err := ResolvePaths(newOpts("", ""))
		wantErrContains(t, err, "ResolvePaths", "resolve --raw-root", "outside archive root")
		if result != nil {
			t.Errorf("ResolvePaths() = %+v, want nil result on error", result)
		}
	})
}

func TestEnsureParentDir_CreatesOwnerOnlyParents(t *testing.T) {
	tmp := t.TempDir()
	db := filepath.Join(tmp, "a", "b", "slack.db")

	if err := EnsureParentDir(db); err != nil {
		t.Fatalf("EnsureParentDir(%q) error: %v", db, err)
	}
	for _, dir := range []string{filepath.Join(tmp, "a"), filepath.Join(tmp, "a", "b")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("os.Stat(%q) error: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != DirPerm {
			t.Errorf("directory %q mode = %o, want %o", dir, got, DirPerm)
		}
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("os.Stat(%q) error = %v, want not-exist: the file itself must not be created", db, err)
	}

	// Idempotent: a second call over the existing parents succeeds.
	if err := EnsureParentDir(db); err != nil {
		t.Fatalf("EnsureParentDir(%q) second call error: %v", db, err)
	}
}

func TestEnsureParentDir_FailsWhenParentIsAFile(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory\n"), FilePerm); err != nil {
		t.Fatalf("create blocker file: %v", err)
	}
	err := EnsureParentDir(filepath.Join(blocker, "slack.db"))
	wantErrContains(t, err, "EnsureParentDir", "create parent directory", blocker)
}
