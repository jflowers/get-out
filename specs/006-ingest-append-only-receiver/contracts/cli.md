# Contract: CLI — `get-out ingest`

**Feature**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04

---

## Command

```
get-out ingest [flags]
```

Starts the ingest receiver. The command blocks until interrupted (SIGINT/SIGTERM) and handles graceful shutdown.

Follows existing cobra pattern: thin command in `internal/cli/ingest.go` delegating to `pkg/ingest.Run(ctx, opts)`.

---

## Flags

| Flag | Type | Default | Required | Description |
|------|------|---------|----------|-------------|
| `--addr` | `string` | `127.0.0.1:8765` | no | Listen address. Host component MUST be `127.0.0.1`; any other host (including `0.0.0.0`, `:8765`, `::`, `192.168.x.x`) causes a startup error. |
| `--archive-root` | `string` | `~/.get-out` | no | Archive root directory under which `raw/` lives (raw tree at `<archive-root>/raw/`). Must resolve via `filepath.Abs` + `filepath.EvalSymlinks` to an absolute, symlink-free path; empty or relative values fail at startup. Must be writable; otherwise startup fails. |
| `--max-request-bytes` | `int64` | `10485760` (10 MiB) | no | Maximum request body size for `POST /ingest`. Larger bodies receive `413`. |
| `--metrics` | `bool` | `false` | no | If set, expose `GET /metrics` in Prometheus text format. |

Global flags (`--config`, `--no-keyring`, `--verbose`, `--debug`) are inherited from the root command but have no ingest-specific effect beyond logging verbosity.

---

## Behavior

### Startup

1. Validate `--addr` host == `127.0.0.1` (via `net.SplitHostPort`); reject otherwise with non-zero exit and error to stderr.
2. Resolve `archiveRoot` via `filepath.Abs` + `filepath.EvalSymlinks` (empty or relative values fail); `MkdirAll` with `0700` if it doesn't exist; verify writability. Fail fast on error (FR-014/FR-015).
3. Log at info level: listening address and archive root (FR-016).
4. Start `http.Server` on the validated loopback address.

### Runtime

- `POST /ingest` handled per `contracts/ingest-api.md`.
- `GET /healthz` returns `200 {"status":"ok"}`.
- `GET /metrics` available if `--metrics` was set; otherwise `404`.
- Request body size limited by `--max-request-bytes`.

### Shutdown

- On `SIGINT`/`SIGTERM`: stop accepting new connections; allow in-flight `POST /ingest` handlers to complete their lock→scan→append→fsync→unlock sequence; then exit 0.
- In-flight handlers are bounded by a grace period (e.g., 5s); connections beyond that MAY be closed.
- `Ctrl+C` in foreground works identically to SIGTERM via `signal.NotifyContext`.

---

## Examples

```bash
# Start with defaults (listens 127.0.0.1:8765, archive at ~/.get-out)
get-out ingest

# Custom archive root and address
get-out ingest --archive-root /data/archive --addr 127.0.0.1:9090

# Larger batches
get-out ingest --max-request-bytes 20971520 --metrics

# Invalid (rejected at startup)
get-out ingest --addr 0.0.0.0:8765        # error: non-loopback address
get-out ingest --addr :8765              # error: non-loopback address
get-out ingest --archive-root /nope/dir  # error: not writable
```

---

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Graceful shutdown (SIGINT/SIGTERM) or normal completion |
| `1` | Startup validation failure (bad `--addr`, unwritable archive root, port in use) |
| `1` | Listener error |

---

## Business Logic Layer

```go
// internal/cli/ingest.go — thin cobra wrapper
func newIngestCmd() *cobra.Command // registers flags, calls pkg/ingest via Options

// pkg/ingest/server.go — testable core
// Canonical definition: data-model.md §8 — any field change happens there first
type Options struct {
    Addr            string
    ArchiveRoot     string          // resolved absolute + symlink-free at startup
    MaxRequestBytes int64           // default 10<<20
    EnableMetrics   bool
    Timeouts        ServerTimeouts  // per-field overrides; zero fields fall back to FR-020 defaults (10s/30s/30s/120s)
    Listener        net.Listener    // optional injection for tests (when set, Addr port is ignored)
    Stdout          io.Writer
    Stderr          io.Writer
}
func Run(ctx context.Context, opts Options) error // validates, listens, serves, drains
```

`Run` is testable by passing a `Listener` on `127.0.0.1:0` and using `httptest`/`http.Client` against it, without opening a real port or requiring signal handling. Integration tests use `context.WithCancel` to simulate SIGTERM.
