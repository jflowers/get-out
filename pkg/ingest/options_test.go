package ingest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalize_FillsDefaultsOnZeroValue(t *testing.T) {
	// Pin the constants themselves, not just the wiring (TC-009): the
	// defaults are contract values quoted by contracts/cli.md.
	if DefaultAddr != "127.0.0.1:8765" {
		t.Errorf("DefaultAddr = %q, want %q", DefaultAddr, "127.0.0.1:8765")
	}
	if DefaultMaxRequestBytes != 10<<20 {
		t.Errorf("DefaultMaxRequestBytes = %d, want %d (10 MiB)", DefaultMaxRequestBytes, 10<<20)
	}

	got := Options{}.normalize()

	if got.Addr != DefaultAddr {
		t.Errorf("normalize() Addr = %q, want %q", got.Addr, DefaultAddr)
	}
	if got.MaxRequestBytes != DefaultMaxRequestBytes {
		t.Errorf("normalize() MaxRequestBytes = %d, want %d", got.MaxRequestBytes, DefaultMaxRequestBytes)
	}
	if got.Stdout != os.Stdout {
		t.Errorf("normalize() Stdout = %T, want *os.File (os.Stdout)", got.Stdout)
	}
	if got.Stderr != os.Stderr {
		t.Errorf("normalize() Stderr = %T, want *os.File (os.Stderr)", got.Stderr)
	}
}

func TestNormalize_PreservesExplicitValues(t *testing.T) {
	var out, errOut bytes.Buffer
	opts := Options{
		Addr:            "127.0.0.1:9999",
		ArchiveRoot:     "/srv/get-out-archive",
		MaxRequestBytes: 2048,
		EnableMetrics:   true,
		Timeouts:        ServerTimeouts{ReadTimeout: 5 * time.Second},
		Stdout:          &out,
		Stderr:          &errOut,
	}

	got := opts.normalize()

	if got.Addr != "127.0.0.1:9999" {
		t.Errorf("normalize() Addr = %q, want the explicit %q", got.Addr, "127.0.0.1:9999")
	}
	if got.ArchiveRoot != "/srv/get-out-archive" {
		t.Errorf("normalize() ArchiveRoot = %q, want the explicit %q (no package default)", got.ArchiveRoot, "/srv/get-out-archive")
	}
	if got.MaxRequestBytes != 2048 {
		t.Errorf("normalize() MaxRequestBytes = %d, want the explicit 2048", got.MaxRequestBytes)
	}
	if !got.EnableMetrics {
		t.Error("normalize() EnableMetrics = false, want the explicit true")
	}
	if got.Timeouts.ReadTimeout != 5*time.Second {
		t.Errorf("normalize() Timeouts.ReadTimeout = %v, want the explicit 5s", got.Timeouts.ReadTimeout)
	}
	// Timeouts are deliberately left raw by normalize: the zero-field
	// fallback belongs to ServerTimeouts.effective at server
	// construction, not here.
	if got.Timeouts.ReadHeaderTimeout != 0 || got.Timeouts.WriteTimeout != 0 || got.Timeouts.IdleTimeout != 0 {
		t.Errorf("normalize() filled timeout fields it does not own: %+v", got.Timeouts)
	}
	if got.Stdout != &out {
		t.Errorf("normalize() Stdout = %T, want the injected *bytes.Buffer", got.Stdout)
	}
	if got.Stderr != &errOut {
		t.Errorf("normalize() Stderr = %T, want the injected *bytes.Buffer", got.Stderr)
	}
	if got.Listener != nil {
		t.Errorf("normalize() Listener = %v, want nil untouched", got.Listener)
	}
}

func TestNormalize_DoesNotMutateReceiver(t *testing.T) {
	original := Options{Addr: "127.0.0.1:1", MaxRequestBytes: 42}

	_ = original.normalize()

	if original.Addr != "127.0.0.1:1" || original.MaxRequestBytes != 42 || original.Stdout != nil || original.Stderr != nil {
		t.Errorf("normalize() mutated the receiver: %+v", original)
	}
}

func TestServerTimeoutsEffective_ZeroValueFallsBackToDefaults(t *testing.T) {
	got := ServerTimeouts{}.effective()

	if got.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("effective() ReadHeaderTimeout = %v, want 10s (FR-020)", got.ReadHeaderTimeout)
	}
	if got.ReadTimeout != 30*time.Second {
		t.Errorf("effective() ReadTimeout = %v, want 30s (FR-020)", got.ReadTimeout)
	}
	if got.WriteTimeout != 30*time.Second {
		t.Errorf("effective() WriteTimeout = %v, want 30s (FR-020)", got.WriteTimeout)
	}
	if got.IdleTimeout != 120*time.Second {
		t.Errorf("effective() IdleTimeout = %v, want 120s (FR-020)", got.IdleTimeout)
	}
}

func TestServerTimeoutsEffective_PartialOverrideKeepsRemainingDefaults(t *testing.T) {
	got := ServerTimeouts{
		ReadHeaderTimeout: 2 * time.Second,
		IdleTimeout:       7 * time.Second,
	}.effective()

	if got.ReadHeaderTimeout != 2*time.Second {
		t.Errorf("effective() ReadHeaderTimeout = %v, want the override 2s", got.ReadHeaderTimeout)
	}
	if got.ReadTimeout != 30*time.Second {
		t.Errorf("effective() ReadTimeout = %v, want the default 30s", got.ReadTimeout)
	}
	if got.WriteTimeout != 30*time.Second {
		t.Errorf("effective() WriteTimeout = %v, want the default 30s", got.WriteTimeout)
	}
	if got.IdleTimeout != 7*time.Second {
		t.Errorf("effective() IdleTimeout = %v, want the override 7s", got.IdleTimeout)
	}
}

func TestServerTimeoutsEffective_FullyOverriddenIsUnchanged(t *testing.T) {
	original := ServerTimeouts{
		ReadHeaderTimeout: 1 * time.Second,
		ReadTimeout:       2 * time.Second,
		WriteTimeout:      3 * time.Second,
		IdleTimeout:       4 * time.Second,
	}

	got := original.effective()

	if got != original {
		t.Errorf("effective() on fully-set timeouts = %+v, want %+v unchanged", got, original)
	}
}

func TestValidateLoopbackAddr_OnlyExactIPv4LoopbackHostAccepted(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		wantErr bool
		// wantErrContains pins the rejection reason family: a host
		// mismatch names the required host; a parse failure names the
		// parsing step (TC-009).
		wantErrContains string
	}{
		{name: "DefaultLoopback", addr: "127.0.0.1:8765"},
		{name: "LoopbackEphemeralPort", addr: "127.0.0.1:0"},
		{name: "IPv4Wildcard", addr: "0.0.0.0:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "EmptyHost", addr: ":8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "LANAddress192_168", addr: "192.168.1.5:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "LANAddress10", addr: "10.0.0.1:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "IPv6WildcardBracketed", addr: "[::]:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "IPv6Loopback", addr: "[::1]:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "LocalhostName", addr: "localhost:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "AdjacentLoopbackAddress", addr: "127.0.0.2:8765", wantErr: true, wantErrContains: "must have host 127.0.0.1"},
		{name: "MissingPort", addr: "127.0.0.1", wantErr: true, wantErrContains: "parse listen address"},
		{name: "BareIPv6Address", addr: "::", wantErr: true, wantErrContains: "parse listen address"},
		{name: "EmptyAddress", addr: "", wantErr: true, wantErrContains: "parse listen address"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateLoopbackAddr(tt.addr)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("validateLoopbackAddr(%q) failed: %v", tt.addr, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateLoopbackAddr(%q) = nil error, want rejection", tt.addr)
			}
			if !strings.Contains(err.Error(), tt.wantErrContains) {
				t.Errorf("validateLoopbackAddr(%q) error = %q, want it to contain %q", tt.addr, err, tt.wantErrContains)
			}
		})
	}
}

func TestResolveArchiveRoot_RejectsEmptyRoot(t *testing.T) {
	_, err := resolveArchiveRoot("")
	if err == nil {
		t.Fatal(`resolveArchiveRoot("") = nil error, want rejection of empty archive root`)
	}
	if !strings.Contains(err.Error(), "must not be empty") {
		t.Errorf("resolveArchiveRoot(\"\") error = %q, want it to name the empty root", err)
	}
}

func TestResolveArchiveRoot_RejectsRelativeRoot(t *testing.T) {
	// FR-015: relative values fail fast instead of silently resolving
	// against the process working directory. "~/.get-out" is relative to
	// Go — tilde expansion is the CLI flag layer's job (T014), never
	// this package's.
	for _, root := range []string{"raw/archive", ".", "~/get-out"} {
		name := map[string]string{
			"raw/archive": "RelativeSubdirectory",
			".":           "CurrentDirectory",
			"~/get-out":   "TildePrefixedHome",
		}[root]
		t.Run(name, func(t *testing.T) {
			_, err := resolveArchiveRoot(root)
			if err == nil {
				t.Fatalf("resolveArchiveRoot(%q) = nil error, want rejection of relative archive root", root)
			}
			if !strings.Contains(err.Error(), "must be an absolute path") {
				t.Errorf("resolveArchiveRoot(%q) error = %q, want it to name the relative root", root, err)
			}
		})
	}
}

func TestResolveArchiveRoot_CreatesMissingDirectoriesWithDirPerm(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "nested", "archive")

	got, err := resolveArchiveRoot(root)
	if err != nil {
		t.Fatalf("resolveArchiveRoot(%q) failed: %v", root, err)
	}

	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(%q) failed: %v", root, err)
	}
	if got != want {
		t.Errorf("resolveArchiveRoot() = %q, want resolved %q", got, want)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("resolveArchiveRoot() = %q, want an absolute path", got)
	}

	// Every directory MkdirAll created carries rawrecord.DirPerm (0700),
	// so the raw tree is owner-only from the first byte (FR-006).
	for _, dir := range []string{filepath.Join(base, "nested"), root} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("os.Stat(%q) failed: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%q is not a directory", dir)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("%q mode = %#o, want 0700 (rawrecord.DirPerm)", dir, perm)
		}
	}
}

func TestResolveArchiveRoot_ResolvesSymlinkedRootToTarget(t *testing.T) {
	target := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "archive-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("os.Symlink(%q, %q) failed: %v", target, link, err)
	}

	got, err := resolveArchiveRoot(link)
	if err != nil {
		t.Fatalf("resolveArchiveRoot(%q) failed: %v", link, err)
	}

	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatalf("filepath.EvalSymlinks(%q) failed: %v", target, err)
	}
	if got != want {
		t.Errorf("resolveArchiveRoot(%q) = %q, want the symlink-free target %q", link, got, want)
	}
	if got == link {
		t.Errorf("resolveArchiveRoot(%q) returned the symlink path itself; the root must resolve symlink-free", link)
	}

	// The writability probe must clean up after itself: the target dir
	// started empty and must still hold no probe residue.
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatalf("os.ReadDir(%q) failed: %v", target, err)
	}
	if len(entries) != 0 {
		t.Errorf("archive root holds %d entries after resolution, want 0 (probe residue: %v)", len(entries), entries)
	}
}

func TestResolveArchiveRoot_RejectsRootWhoseAncestorIsARegularFile(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(%q) failed: %v", blocker, err)
	}

	root := filepath.Join(blocker, "raw")
	if _, err := resolveArchiveRoot(root); err == nil {
		t.Fatalf("resolveArchiveRoot(%q) = nil error, want rejection when a path component is a regular file", root)
	}
}

func TestResolveArchiveRoot_RejectsUnwritableRoot(t *testing.T) {
	// Permission-based rejection is meaningless as root, which bypasses
	// access checks; the ancestor-is-a-file case above covers the
	// root-environment rejection portably.
	if os.Geteuid() == 0 {
		t.Skip("writability probe cannot fail as root: permission checks are bypassed")
	}

	root := t.TempDir()
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("os.Chmod(%q, 0500) failed: %v", root, err)
	}

	_, err := resolveArchiveRoot(root)
	if err == nil {
		t.Fatalf("resolveArchiveRoot(read-only %q) = nil error, want rejection of unwritable archive root", root)
	}
	if !strings.Contains(err.Error(), "not writable") {
		t.Errorf("resolveArchiveRoot(read-only %q) error = %q, want it to name the writability failure", root, err)
	}
}
