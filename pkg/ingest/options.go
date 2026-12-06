package ingest

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// DefaultAddr is the listen address used when Options.Addr is empty:
// loopback 127.0.0.1, port 8765 (FR-001, FR-015). The host is pinned to
// 127.0.0.1 — the only address the receiver may ever bind — so the default
// itself cannot violate the loopback-only rule.
const DefaultAddr = "127.0.0.1:8765"

// DefaultMaxRequestBytes is the POST /ingest body limit used when
// Options.MaxRequestBytes is zero: 10 MiB (FR-013), sized for typical
// batches of a few-KiB records.
const DefaultMaxRequestBytes int64 = 10 << 20

// The FR-020 connection bounds. Server construction (T007) always resolves
// Options.Timeouts through ServerTimeouts.effective, so these values — not
// Go's zero-value http.Server, which carries no timeouts at all — are what
// a zero-valued Options ships: an unbounded server never ships.
const (
	defaultReadHeaderTimeout = 10 * time.Second
	defaultReadTimeout       = 30 * time.Second
	defaultWriteTimeout      = 30 * time.Second
	defaultIdleTimeout       = 120 * time.Second
)

// ServerTimeouts bounds every connection the receiver accepts (FR-020,
// data-model.md §8): a slow or hanging loopback client — a buggy collector
// or a hostile local process — must not be able to pin handler goroutines
// or file descriptors indefinitely. Zero-valued fields do not mean
// "unbounded"; they fall back to the FR-020 defaults via effective.
type ServerTimeouts struct {
	// ReadHeaderTimeout bounds reading request headers. Zero means the
	// FR-020 default of 10s applies.
	ReadHeaderTimeout time.Duration

	// ReadTimeout bounds reading the entire request, headers and body.
	// Zero means the FR-020 default of 30s applies.
	ReadTimeout time.Duration

	// WriteTimeout bounds writing the response. Zero means the FR-020
	// default of 30s applies.
	WriteTimeout time.Duration

	// IdleTimeout bounds idle keep-alive connections between requests.
	// Zero means the FR-020 default of 120s applies.
	IdleTimeout time.Duration
}

// effective returns t with every zero-valued field replaced by its FR-020
// default: 10s read-header, 30s read, 30s write, 120s idle. FR-020 forbids
// shipping zero-value timeouts, so the server construction path passes the
// result of this method to http.Server rather than the raw
// Options.Timeouts. The receiver is not modified — the fallback resolves
// on a copy — so a shared Options value can be read concurrently.
func (t ServerTimeouts) effective() ServerTimeouts {
	if t.ReadHeaderTimeout == 0 {
		t.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	if t.ReadTimeout == 0 {
		t.ReadTimeout = defaultReadTimeout
	}
	if t.WriteTimeout == 0 {
		t.WriteTimeout = defaultWriteTimeout
	}
	if t.IdleTimeout == 0 {
		t.IdleTimeout = defaultIdleTimeout
	}
	return t
}

// Options is the canonical receiver configuration (data-model.md §8):
// the one struct the CLI layer (internal/cli/ingest.go) fills from flags
// and hands to Run. Any field change happens here first — contracts/cli.md
// quotes this struct.
//
// The zero value is not runnable as-is: Run normalizes it (defaults via
// normalize) and validates it (loopback host and archive root) before
// serving. The Listener, Stdout, and Stderr fields are test seams — tests
// inject a listener on 127.0.0.1:0 and capture output without subprocess
// execution (FR-019, research.md §1).
type Options struct {
	// Addr is the listen address. When empty, normalize substitutes
	// DefaultAddr. The host component MUST be exactly 127.0.0.1 —
	// validateLoopbackAddr rejects anything else at startup (FR-001,
	// FR-015).
	Addr string

	// ArchiveRoot is the directory under which the raw/ tree lives. It
	// must be an absolute path; resolveArchiveRoot resolves it once at
	// startup to an absolute, symlink-free, writable path (FR-014,
	// FR-015). Tilde expansion is the CLI flag layer's job, never this
	// package's.
	ArchiveRoot string

	// MaxRequestBytes bounds the POST /ingest body. When zero, normalize
	// substitutes DefaultMaxRequestBytes (FR-013).
	MaxRequestBytes int64

	// EnableMetrics turns on the optional GET /metrics endpoint
	// (FR-018). Metrics are not required for acceptance; false simply
	// does not register the route.
	EnableMetrics bool

	// Timeouts optionally overrides the FR-020 connection bounds per
	// field. Zero fields fall back to the FR-020 defaults via
	// ServerTimeouts.effective — an unbounded server never ships.
	Timeouts ServerTimeouts

	// Listener, when non-nil, is served instead of opening a listener
	// from Addr (test seam: tests inject a listener on 127.0.0.1:0).
	Listener net.Listener

	// Stdout receives the startup log — listening address and archive
	// root (FR-016). When nil, normalize substitutes os.Stdout.
	Stdout io.Writer

	// Stderr receives the error log. When nil, normalize substitutes
	// os.Stderr.
	Stderr io.Writer

	// OnBatch, when non-nil, is invoked after each successful batch append
	// that accepted or deduplicated at least one record — the signal that
	// raw/ changed (build-trigger FR-002). Nil by default: ingest behavior
	// is unchanged. The callback MUST be non-blocking and MUST NOT fail the
	// batch: it is wired to a debouncer whose Notify arms a timer, and a
	// build failure never propagates into the ingest process.
	OnBatch func()
}

// normalize returns a copy of o with every field it owns defaulted: empty
// Addr becomes DefaultAddr, zero MaxRequestBytes becomes
// DefaultMaxRequestBytes, and nil Stdout and Stderr become os.Stdout and
// os.Stderr. ArchiveRoot and Timeouts are deliberately not defaulted —
// the archive root has no package-level default (~/.get-out is a CLI flag
// default that the command layer expands before filling Options), and
// timeout fallback is ServerTimeouts.effective's job at server
// construction. The receiver is not modified, so the caller's Options
// keeps its zero values.
func (o Options) normalize() Options {
	if o.Addr == "" {
		o.Addr = DefaultAddr
	}
	if o.MaxRequestBytes == 0 {
		o.MaxRequestBytes = DefaultMaxRequestBytes
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	return o
}

// validateLoopbackAddr enforces the loopback-only rule (FR-001, FR-015,
// research.md §2): the receiver must bind 127.0.0.1 and nothing else — not
// 0.0.0.0, not an empty host (:port), not a LAN address, not IPv6. The
// check is a strict equality on the net.SplitHostPort host component
// rather than a loopback-range test, because FR-015 pins the host to
// exactly 127.0.0.1: "localhost" is rejected (it can resolve to ::1 or
// dual-stack depending on OS) and so is every other loopback-adjacent
// address such as 127.0.0.2. Run calls this before Listen so a
// misconfigured address fails fast, before any socket is opened.
func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("ingest: parse listen address %q: %w", addr, err)
	}
	if host != "127.0.0.1" {
		return fmt.Errorf("ingest: listen address %q must have host 127.0.0.1 (loopback-only), got host %q", addr, host)
	}
	return nil
}

// resolveArchiveRoot validates and resolves the archive root (FR-014,
// FR-015, data-model.md §6) — the directory under which raw/ lives — and
// returns the resolved path for the server to derive every write path
// from. It rejects empty and relative values, makes the path absolute,
// creates it (with any missing parents) at rawrecord.DirPerm when absent,
// resolves all symlinks so the returned path is absolute and symlink-free,
// and probes writability. Resolving the root itself through symlinks is
// the documented startup behavior: all write paths are then derived from
// the resolved target, so a later symlink swap at the original path cannot
// redirect writes. Rejection of symlinks planted under the root happens
// per record at write time (data-model.md §6), not here.
func resolveArchiveRoot(root string) (string, error) {
	if root == "" {
		return "", errors.New("ingest: archive root must not be empty")
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("ingest: archive root %q must be an absolute path", root)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("ingest: make archive root %q absolute: %w", root, err)
	}
	if err := os.MkdirAll(abs, rawrecord.DirPerm); err != nil {
		return "", fmt.Errorf("ingest: create archive root %q: %w", abs, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("ingest: resolve symlinks in archive root %q: %w", abs, err)
	}
	if err := probeWritable(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// probeWritable verifies that dir accepts new files by creating and
// removing a throwaway probe. MkdirAll succeeding is not enough: the
// directory may exist but be read-only (permissions, read-only
// filesystem), and FR-015 requires failing fast when the archive root is
// not writable. The probe is created with 0600 (os.CreateTemp) and removed
// before returning, so the archive root is left exactly as found.
func probeWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".get-out-write-probe-*")
	if err != nil {
		return fmt.Errorf("ingest: archive root %q is not writable: %w", dir, err)
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		return fmt.Errorf("ingest: close writability probe %q: %w", name, err)
	}
	if err := os.Remove(name); err != nil {
		return fmt.Errorf("ingest: remove writability probe %q: %w", name, err)
	}
	return nil
}
