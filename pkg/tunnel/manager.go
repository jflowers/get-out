package tunnel

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"
)

// Options configures the SSH tunnel manager.
type Options struct {
	// SSHTarget is the SSH destination, e.g. "lap1" or "user@host:22".
	SSHTarget string
	// LocalAddr is the local forward address, e.g. "127.0.0.1:8765".
	LocalAddr string
	// RemoteAddr is the remote forward address, e.g. "127.0.0.1:8765".
	RemoteAddr string
	// SSHPath is the path to the ssh binary. Defaults to "ssh".
	SSHPath string
	// DialTimeout is the timeout for probing the local port. Default 200ms.
	DialTimeout time.Duration
	// ReadyTimeout is how long Ensure waits after spawning ssh for the
	// local forward to become dialable. Default 5s.
	ReadyTimeout time.Duration
	// ExecFn is an injection seam for testing. If nil, exec.CommandContext is used.
	ExecFn func(ctx context.Context, name string, args ...string) *exec.Cmd
}

// Manager manages an SSH local forward lifecycle.
type Manager struct {
	opts Options
	cmd  *exec.Cmd
}

// New creates a Manager. It validates that SSHTarget and LocalAddr are set,
// that SSHTarget does not begin with '-' (ssh option injection), and that
// LocalAddr/RemoteAddr are loopback.
func New(opts Options) (*Manager, error) {
	if opts.SSHTarget == "" {
		return nil, fmt.Errorf("tunnel: SSHTarget is required")
	}
	// The config layer's SSHTarget allow-list permits a leading '-' (e.g.
	// "-Jevil"), so construction is where option injection dies. The "--"
	// separator Ensure passes before the target is the second, independent
	// layer.
	if strings.HasPrefix(opts.SSHTarget, "-") {
		return nil, fmt.Errorf("tunnel: SSHTarget %q must not begin with '-': ssh option injection", opts.SSHTarget)
	}
	if opts.LocalAddr == "" {
		return nil, fmt.Errorf("tunnel: LocalAddr is required")
	}
	if opts.RemoteAddr == "" {
		return nil, fmt.Errorf("tunnel: RemoteAddr is required")
	}
	host, _, err := net.SplitHostPort(opts.LocalAddr)
	if err != nil {
		return nil, fmt.Errorf("tunnel: invalid LocalAddr %q: %w", opts.LocalAddr, err)
	}
	if host != "127.0.0.1" && host != "localhost" {
		return nil, fmt.Errorf("tunnel: LocalAddr must be loopback, got %q", opts.LocalAddr)
	}
	// The forward's far end must also be loopback: a non-loopback
	// RemoteAddr would turn the tunnel into a general-purpose relay
	// reachable from the local machine.
	remoteHost, _, err := net.SplitHostPort(opts.RemoteAddr)
	if err != nil {
		return nil, fmt.Errorf("tunnel: invalid RemoteAddr %q: %w", opts.RemoteAddr, err)
	}
	if remoteHost != "127.0.0.1" && remoteHost != "localhost" {
		return nil, fmt.Errorf("tunnel: RemoteAddr must be loopback, got %q", opts.RemoteAddr)
	}
	if opts.SSHPath == "" {
		opts.SSHPath = "ssh"
	}
	if opts.DialTimeout == 0 {
		opts.DialTimeout = 200 * time.Millisecond
	}
	if opts.ReadyTimeout == 0 {
		opts.ReadyTimeout = 5 * time.Second
	}
	return &Manager{opts: opts}, nil
}

// Probe reports whether the local forward port is already listening.
func (m *Manager) Probe() bool {
	conn, err := net.DialTimeout("tcp", m.opts.LocalAddr, m.opts.DialTimeout)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Ensure ensures the tunnel is available. If Probe() succeeds it reuses the
// existing forward and returns a no-op cleanup. Otherwise it spawns
// ssh -N -L <local>:<remote> -- <target> and waits until the port is
// dialable. The "--" separator ends ssh's option parsing, so the target can
// never be interpreted as an option even if the validation in New is
// bypassed.
func (m *Manager) Ensure(ctx context.Context) (func(), error) {
	if m.Probe() {
		return func() {}, nil
	}
	sshPath := m.opts.SSHPath
	args := []string{"-N", "-L", fmt.Sprintf("%s:%s", m.opts.LocalAddr, m.opts.RemoteAddr), "--", m.opts.SSHTarget}
	var cmd *exec.Cmd
	if m.opts.ExecFn != nil {
		cmd = m.opts.ExecFn(ctx, sshPath, args...)
	} else {
		cmd = exec.CommandContext(ctx, sshPath, args...)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tunnel: starting ssh: %w", err)
	}
	m.cmd = cmd
	// Wait for port to become dialable within the configured readiness
	// window (ReadyTimeout, default 5s).
	deadline := time.Now().Add(m.opts.ReadyTimeout)
	for time.Now().Before(deadline) {
		if m.Probe() {
			return func() {
				if m.cmd != nil && m.cmd.Process != nil {
					_ = m.cmd.Process.Kill()
				}
			}, nil
		}
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	_ = cmd.Process.Kill()
	return nil, fmt.Errorf("tunnel: ssh forward not ready after %v", m.opts.ReadyTimeout)
}
