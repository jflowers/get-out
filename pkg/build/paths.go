package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jflowers/get-out/pkg/config"
)

// ArchiveRootEnvVar is the environment variable that overrides the archive
// root between the config file and the built-in default (FR-006): config
// (settings server.dataDir) wins over the environment, and the environment
// wins over the default. Its value follows the same rules as a configured
// archive root — a leading "~" is expanded at the use site, and the resolved
// value goes through the canonical traversal guard before any I/O.
const ArchiveRootEnvVar = "GET_OUT_ARCHIVE_ROOT"

// FilePerm is the permission every build-owned file — the database and its
// WAL sidecars, the temp database, the build-state sidecar, and the lock
// file — MUST be created with: 0600, owner read and write only
// (build-full-rebuild FR-008). The archive holds private message content,
// so owner-only is the floor; like rawrecord.FilePerm it is an fs.FileMode,
// which os.FileMode aliases, so it passes directly to os.OpenFile and
// os.WriteFile.
const FilePerm fs.FileMode = 0o600

// DirPerm is the permission every directory the build creates MUST use:
// 0700, owner-only access — the directory-level companion to FilePerm
// (build-full-rebuild FR-008), keeping the database's parent directories as
// private as the files they hold. Like FilePerm it is an fs.FileMode, so it
// passes directly to os.MkdirAll and os.Mkdir.
const DirPerm fs.FileMode = 0o700

// PathOptions configures ResolvePaths (AP-001). The zero value resolves the
// raw root and database path from the default archive root with no flag
// overrides and no config layer, reading the real process environment.
type PathOptions struct {
	// ArchiveRoot is an explicit archive root that wins over the
	// config/env/default chain. The ingest CLI sets it only when
	// --archive-root was explicitly passed, so the debounced build
	// trigger targets exactly the root the ingest receiver writes to
	// (build-trigger FR-002, ingest-server-paths FR-001); without an
	// explicit flag, ingest leaves it empty and resolves through the
	// same chain below, matching a standalone build. Like the other
	// flag-shaped layers, a '~' prefix is not expanded — flag values
	// arrive shell-expanded.
	ArchiveRoot string

	// RawRoot is the --raw-root flag value: the path to the raw/ tree. When
	// empty, the default <archive-root>/raw derives from the archive root.
	// When set, it wins over the derived default but is still validated to
	// canonically resolve within the archive root (FR-006). A "~" prefix is
	// not expanded — flag values arrive shell-expanded.
	RawRoot string

	// DB is the --db flag value: the path to the target slack.db. When
	// empty, the default <archive-root>/slack.db derives from the archive
	// root. When set, it wins over the derived default but is still
	// validated to canonically resolve within the archive root (FR-006).
	DB string

	// Settings is the loaded settings.json. The config layer of the archive
	// root chain reads Settings.Server.DataDir; a nil Settings, a nil
	// server section, or an empty DataDir leaves the archive root
	// unconfigured by config, and the chain falls through to the
	// environment and the default. The value's leading "~" is expanded
	// here at the use site, per pkg/config's storage contract.
	Settings *config.Settings

	// Getenv resolves environment variables for the env layer of the
	// archive root chain (ArchiveRootEnvVar). When nil, os.Getenv applies.
	// Injected by tests so the layer is asserted without touching the real
	// environment.
	Getenv func(string) string

	// HomeDir returns the current user's home directory for "~" expansion
	// of config and env archive-root values. When nil, os.UserHomeDir
	// applies. Injected by tests so tilde expansion resolves inside a
	// temporary directory instead of the real home.
	HomeDir func() (string, error)

	// DefaultRoot is the final fallback archive root when the config and
	// env layers provide none. When empty, config.DefaultConfigDir()
	// (~/.get-out) applies. Injected by tests so the default layer
	// resolves inside a temporary directory instead of the real home.
	DefaultRoot string
}

// PathResult is the resolved, validated path set returned by ResolvePaths.
// Every path is canonical per FR-006 — absolute, cleaned, and with every
// symlink in its longest existing prefix resolved — so downstream I/O never
// re-interprets a link the guard already approved.
type PathResult struct {
	// ArchiveRoot is the canonically resolved archive root: the boundary
	// every other path in this result was containment-checked against.
	ArchiveRoot string

	// RawRoot is the canonically resolved raw tree root: the directory
	// whose {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree the
	// walker reads.
	RawRoot string

	// DB is the canonically resolved target database path the build writes
	// — full rebuilds swap onto it, incremental builds open it in place.
	DB string
}

// ResolvePaths resolves the --raw-root and --db flag values against the
// archive root, applying the FR-006 default derivation and the canonical
// traversal guard without creating anything: each unset flag derives its
// default from the archive root (raw root <archive-root>/raw, database
// <archive-root>/slack.db), and every path — flag or default — must
// canonically resolve within the archive root before the caller performs
// any I/O. The archive root itself resolves through the layer chain
// documented on PathOptions: explicit (opts.ArchiveRoot) over config
// (server.dataDir) over environment (ArchiveRootEnvVar) over default
// (config.DefaultConfigDir's ~/.get-out), with flag values winning over
// derived defaults. On failure the error names the rejected path and, for
// containment escapes, the archive root boundary (FR-006, FR-007).
func ResolvePaths(opts PathOptions) (*PathResult, error) {
	candidate, err := archiveRootCandidate(opts)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}
	root, err := CanonicalPath(candidate)
	if err != nil {
		return nil, fmt.Errorf("resolve archive root: %w", err)
	}

	// The derived defaults join the package's shared layout names —
	// rawDirName and dbFileName, declared once in fixture.go — onto the
	// canonical archive root (FR-006).
	rawRoot := opts.RawRoot
	if rawRoot == "" {
		rawRoot = filepath.Join(root, rawDirName)
	}
	resolvedRaw, err := ResolveWithinRoot(root, rawRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve --raw-root: %w", err)
	}

	db := opts.DB
	if db == "" {
		db = filepath.Join(root, dbFileName)
	}
	resolvedDB, err := ResolveWithinRoot(root, db)
	if err != nil {
		return nil, fmt.Errorf("resolve --db: %w", err)
	}

	return &PathResult{ArchiveRoot: root, RawRoot: resolvedRaw, DB: resolvedDB}, nil
}

// CanonicalPath resolves path to its canonical form using the FR-006
// sequence: it rejects empty paths and paths whose filepath.Clean form
// still contains a ".." segment, applies filepath.Abs, then
// filepath.EvalSymlinks to the longest existing prefix of the absolute
// path, keeping the non-existing remainder verbatim. The result is absolute
// and cleaned, with every symlink in its existing prefix resolved, so
// callers can compare and contain paths without re-interpreting links. A
// "~" prefix is not expanded — flag values arrive shell-expanded; config
// and env values are expanded by expandHome before reaching this guard.
func CanonicalPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("path is empty")
	}
	cleaned := filepath.Clean(path)
	if hasTraversalSegment(cleaned) {
		return "", fmt.Errorf("path %q contains a \"..\" path segment", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path of %q: %w", path, err)
	}
	return resolveExistingPrefix(abs)
}

// ResolveWithinRoot resolves path against the canonical traversal guard
// and returns its canonical form, requiring it to resolve within root
// (FR-006). Both root and path are canonicalized — filepath.Abs followed
// by filepath.EvalSymlinks on the longest existing prefix — and
// containment is a resolved-path prefix check on the path boundary, never
// a substring check: /archive-evil is not within /archive. A path equal to
// root is within it. Absolute paths are accepted only when they
// canonically resolve within root; a path that is empty, lexically
// traversing (a ".." segment surviving filepath.Clean), or resolves
// outside root — including via a symlink whose target escapes — is
// rejected with an error naming the rejected path and, on escape, the
// archive root boundary.
func ResolveWithinRoot(root, path string) (string, error) {
	canonicalRoot, err := CanonicalPath(root)
	if err != nil {
		return "", fmt.Errorf("resolve archive root: %w", err)
	}
	resolved, err := CanonicalPath(path)
	if err != nil {
		return "", err
	}
	if !pathWithin(canonicalRoot, resolved) {
		return "", fmt.Errorf("path %q resolves to %q, outside archive root %q",
			path, resolved, canonicalRoot)
	}
	return resolved, nil
}

// EnsureParentDir creates the parent directory of path — and every missing
// ancestor — with mode DirPerm (0700, FR-008), so the database, its
// sidecars, and the lock file always land in owner-only directories. It is
// idempotent: an existing parent directory is left untouched. The path
// itself is not validated here; callers pass a PathResult path already
// cleared by the FR-006 guard.
func EnsureParentDir(path string) error {
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, DirPerm); err != nil {
		return fmt.Errorf("create parent directory %s: %w", parent, err)
	}
	return nil
}

// archiveRootCandidate resolves the archive root through the layer chain
// — explicit (opts.ArchiveRoot) over config (settings server.dataDir)
// over environment (ArchiveRootEnvVar) over default (opts.DefaultRoot, or
// config.DefaultConfigDir's ~/.get-out) — returning the candidate for
// canonicalization. The explicit layer is flag-shaped (build-trigger
// FR-002): its value is returned verbatim with no "~" expansion, and it
// wins even over a configured server.dataDir so the debounced build
// trigger targets exactly the root the ingest receiver writes to. For
// the remaining layers, an empty value at any layer means the layer is
// unset and the next layer applies; a non-empty value with a leading
// "~" is expanded at this use site, mirroring pkg/config's contract for
// path-shaped config values.
func archiveRootCandidate(opts PathOptions) (string, error) {
	if opts.ArchiveRoot != "" {
		return opts.ArchiveRoot, nil
	}
	homeDir := opts.HomeDir
	if homeDir == nil {
		homeDir = os.UserHomeDir
	}
	if opts.Settings != nil && opts.Settings.Server != nil &&
		opts.Settings.Server.DataDir != "" {
		return expandHome(opts.Settings.Server.DataDir, homeDir)
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if v := getenv(ArchiveRootEnvVar); v != "" {
		return expandHome(v, homeDir)
	}
	if opts.DefaultRoot != "" {
		return opts.DefaultRoot, nil
	}
	return config.DefaultConfigDir(), nil
}

// expandHome expands a leading "~" or "~/" in path to the user's home
// directory, mirroring pkg/config's contract that path-shaped config
// values carry a literal tilde expanded at the use site. "~" alone expands
// to the home directory itself; "~user" is not supported. Paths without a
// leading tilde are returned unchanged.
func expandHome(path string, homeDir func() (string, error)) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("determine home directory: %w", err)
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~/")), nil
}

// resolveExistingPrefix applies filepath.EvalSymlinks to the longest
// prefix of abs that exists on disk, returning that prefix's resolved form
// joined with the non-existing remainder verbatim — FR-006's rule for
// paths whose final components (a database not yet built, a raw tree not
// yet ingested) do not exist yet. Walking stops at the filesystem root as
// a defensive bound; an Lstat error other than not-exist is surfaced
// rather than mistaken for absence, and EvalSymlinks failing on an
// existing prefix (for example a broken symlink on the path) is an error,
// not a fallthrough, so a path that cannot be canonicalized is never
// silently trusted.
func resolveExistingPrefix(abs string) (string, error) {
	var tail []string
	p := abs
	for {
		if _, err := os.Lstat(p); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(p)
			if evalErr != nil {
				return "", fmt.Errorf("evaluate symlinks in %s: %w", p, evalErr)
			}
			return filepath.Join(append([]string{resolved}, tail...)...), nil
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("inspect path %s: %w", p, err)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return abs, nil
		}
		tail = append([]string{filepath.Base(p)}, tail...)
		p = parent
	}
}

// hasTraversalSegment reports whether the cleaned path still contains a
// ".." path segment — a lexical escape that cleaning could not resolve
// away (FR-006). A ".." substring inside a longer segment (for example
// "a..b") is not a traversal and passes.
func hasTraversalSegment(cleaned string) bool {
	for _, seg := range strings.FieldsFunc(cleaned, isPathSeparator) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// isPathSeparator reports whether r is a path separator for the traversal
// check. Both '/' and '\' count so Windows-style traversal strings cannot
// smuggle a ".." segment past the guard, matching pkg/config's load-time
// rule for path-shaped config values.
func isPathSeparator(r rune) bool {
	return r == '/' || r == '\\'
}

// pathWithin reports whether path is root itself or a descendant of root
// on a proper path boundary. The separator check makes this a boundary
// comparison, never a substring comparison: /archive-evil does not count
// as within /archive. Both arguments are canonical absolute paths.
func pathWithin(root, path string) bool {
	if path == root {
		return true
	}
	return len(path) > len(root) &&
		strings.HasPrefix(path, root) &&
		path[len(root)] == filepath.Separator
}
