package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jflowers/get-out/pkg/batch"
	"github.com/jflowers/get-out/pkg/chrome"
	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ollama"
	"github.com/jflowers/get-out/pkg/push"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/redact"
	"github.com/jflowers/get-out/pkg/tunnel"
)

// collectCmd implements `get-out collect [--config <dir>]` and the v2 wiring
// that streams, redacts, and pushes through an SSH tunnel (specs/007).
var collectCmd = &cobra.Command{
	Use:   "collect",
	Short: "Run one incremental collection pass over the export-enabled scope",
	Long: `Run one incremental collection pass over every conversation conversations.json
marks export enabled, in sorted ID order.

The command loads the scope from <configDir>/conversations.json, extracts Slack
credentials from the existing browser session via the Chrome DevTools Protocol
(--chrome-port), streams history pages, thread replies, and user profiles
through the collector, classifies through Granite Guardian and redacts per the
#22 policy, opens or reuses an SSH local forward to lap1 (collector.sshTarget
from settings.json), POSTs batches to the ingest receiver, and advances the
<configDir>/collector-state.json checkpoint atomically only after the ingest
acks (FR-009/FR-010). An empty re-run leaves it byte-equal.

Flags:
  --full                 Re-stream from oldest, ignoring stored last-seen ts (FR-012).
  --conversation <id>    Restrict to one conversation ID already in scope (FR-013).
  --full --conversation  Compose: re-stream that one ID from oldest (FR-014).
  --redact-batch-size <n>  Texts per Classify call, bounded 1..500 (FR-003).
  --ingest-batch-size <n>  Records per POST /ingest, bounded 1..500 (FR-003).

Batch flags compose with all combinations. Their defaults are interim until
the first calibration (see get-out calibrate); an out-of-range value exits 2
before any Slack or tunnel work.

Output is one summary line per conversation plus users and totals lines, each
prefixed "collect:"; a failed conversation's line goes to stderr.

Exit codes (FR-015):
  0  success or empty no-new-data
  2  bad flags or unknown --conversation ID
  3  missing scope, corrupt state, or unconfigured ingestEndpoint
  4  Slack auth / session expired
  5  lap1/transport unreachable (tunnel or ingest 5xx/413)
  6  Ollama/classifier down
  7  partial success (one failed, one succeeded)
  1  unexpected`,
	RunE: runCollect,
}

// CS-007 deviation (see plan.md's known-deviation note): the --full,
// --conversation, --redact-batch-size, and --ingest-batch-size flag state,
// the ssh binary path, and the tunnel readiness timeout are package-level
// variables rather than injected options, so tests MUST isolate them via
// resetCollectFlags. collectSSHPath exists so E2E tests can substitute a
// stub binary and the spawn path never execs a real ssh;
// collectTunnelReadyTimeout exists so the interrupted-push E2E test can
// shorten the spawn-fail wait below the production 5s. The batch-size vars
// initialize from the pkg/batch constants — the single source the
// data-model §3 defaults table names — so the var-block defaults and the
// registered flag defaults derive from one place and cannot drift while
// the values are interim pending M1 calibration (FR-005).
var (
	collectFull               bool
	collectConversation       string
	collectRedactBatchSize    = batch.DefaultRedactBatchSize
	collectIngestBatchSize    = batch.DefaultIngestBatchSize
	collectSSHPath            = "ssh"
	collectTunnelReadyTimeout = 5 * time.Second
)

func init() {
	collectCmd.Flags().BoolVar(&collectFull, "full", false, "Re-stream from oldest, ignoring stored checkpoint")
	collectCmd.Flags().StringVar(&collectConversation, "conversation", "", "Restrict to one conversation ID (must be in scope)")
	// Batch-size flags (specs/008 T005): the default argument and the
	// package var's initializer are the same pkg/batch constant, so the
	// two can never disagree. The 1..500 bound is not cobra flag
	// validation — validateBatchSize enforces it at collectRun's early
	// return so an out-of-range value exits 2 through the same
	// ExitBadArgs path as an unknown --conversation, before any Slack
	// or tunnel work (contracts/collect.md §Flags).
	collectCmd.Flags().IntVar(&collectRedactBatchSize, "redact-batch-size", batch.DefaultRedactBatchSize, "Texts per Classify call (1..500)")
	collectCmd.Flags().IntVar(&collectIngestBatchSize, "ingest-batch-size", batch.DefaultIngestBatchSize, "Records per POST /ingest (1..500, interim default until calibration)")
}

// minBatchSize and maxBatchSize bound the batch-size flags (specs/008,
// FR-003): --redact-batch-size and --ingest-batch-size accept values
// 1..500 inclusive. The 500 ceiling is a guardrail, not a tuning target —
// above it a single bare-array POST body risks the ingest receiver's
// request limit, and a rejected batch is harder to debug than a slower
// one (specs/008 research.md §2). They are the single source for the
// bound: validateBatchSize derives both its check and its error message
// from them, so the two can never drift apart.
const (
	minBatchSize = 1
	maxBatchSize = 500
)

// validateBatchSize checks one batch-size flag value against the 1..500
// bound (FR-003). name is the flag spelled exactly as the user types it
// ("--redact-batch-size" or "--ingest-batch-size") and appears verbatim
// in the error, whose format contracts/collect.md §Validation pins:
//
//	collect: --redact-batch-size must be 1..500: got 0
//
// Both ends are inclusive: 1, 100, and 500 pass; 0, -5, and 501 fail.
// The helper is pure — it reads no flag state — so collectRun calls it
// before any Slack or tunnel work, the same early return the unknown
// --conversation check uses (FR-012 pattern). The returned error already
// carries the "collect:" prefix: wrap it directly as
// &ExitError{Code: ExitBadArgs, Err: err} for exit 2, without further
// prefixing.
func validateBatchSize(name string, v int) error {
	if v < minBatchSize || v > maxBatchSize {
		return fmt.Errorf("collect: %s must be %d..%d: got %d", name, minBatchSize, maxBatchSize, v)
	}
	return nil
}

// runCollect binds streams and resolved --config to collectRun with production wiring.
func runCollect(cmd *cobra.Command, args []string) error {
	return collectRun(cmd.Context(), os.Stdout, os.Stderr, configDir, wireBrowserClient, newSettingsRedactor)
}

// collectClient is the wiring seam yield.
type collectClient struct {
	client collector.SlackClient
	teamID string
}

type collectWireFunc func(ctx context.Context) (collectClient, error)

func wireBrowserClient(ctx context.Context) (collectClient, error) {
	cfg := chrome.DefaultConfig()
	cfg.DebugPort = chromePort
	wire, err := collector.WireSlackClient(ctx, cfg)
	if err != nil {
		return collectClient{}, err
	}
	return collectClient{client: wire.Client, teamID: wire.TeamID}, nil
}

// collectRedactorFunc is the redaction wiring seam (T005): it resolves the
// redaction pipeline from the run's loaded settings — settings.json is
// read once by loadPushConfig and threaded here, so the file is never
// loaded twice per run. A nil *redact.Redactor means redaction is
// unconfigured — records pass unredacted with the collector's
// unconfigured provenance (FR-011) — and a non-nil one makes the pushing
// emitter classify and redact each record immediately before its batch-of-1
// POST (FR-004). An error means the settings exist but cannot yield a
// working redaction pipeline. A nil factory selects the production
// settings-driven wiring (newSettingsRedactor); internal/cli tests inject a
// factory that builds redact.NewRedactor over a fake Classifier, mirroring
// the collectWireFunc seam's test pattern.
type collectRedactorFunc func(settings *config.LoadResult) (*redact.Redactor, error)

// collectRun orchestrates one `get-out collect` invocation.
func collectRun(ctx context.Context, out, errW io.Writer, cfgDir string, wire collectWireFunc, redactorFor collectRedactorFunc) error {
	// A nil redaction factory selects the production settings-driven wiring
	// — the same default runCollect passes explicitly — so tests that do
	// not exercise redaction pass nil and keep today's behavior for a
	// settings.json without an enabled ollama section.
	if redactorFor == nil {
		redactorFor = newSettingsRedactor
	}
	scope, err := collector.LoadCollectionScope(cfgDir)
	if err != nil {
		return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: %w", err)}
	}
	fmt.Fprintf(out, "collect: %d conversation(s) in scope\n", len(scope.IDs))

	// --conversation filtering (FR-013): validate before any Slack/tunnel work.
	if collectConversation != "" {
		found := false
		for _, id := range scope.IDs {
			if id == collectConversation {
				found = true
				break
			}
		}
		if !found {
			return &ExitError{Code: ExitBadArgs, Err: fmt.Errorf("collect: unknown conversation %q: not in scope %s", collectConversation, collector.ConversationsFileName)}
		}
		filtered, err := collector.NewCollectionScope([]config.ConversationConfig{{ID: collectConversation, Export: true}})
		if err != nil {
			return &ExitError{Code: ExitBadArgs, Err: fmt.Errorf("collect: filtering scope: %w", err)}
		}
		// Preserve name from original scope for summary lines.
		if entry, ok := scope.ByID[collectConversation]; ok {
			filtered.ByID[collectConversation] = entry
		}
		scope = filtered
		fmt.Fprintf(out, "collect: filtered to conversation %s (--conversation)\n", collectConversation)
	}
	if collectFull {
		fmt.Fprintf(out, "collect: --full: re-streaming from oldest (ignoring stored checkpoint)\n")
	}

	// Load settings for ingestEndpoint/sshTarget validation (FR-017). The
	// single load also feeds the redaction seam below, so settings.json is
	// read exactly once per run.
	pushCfg, settingsRes, hasPush, err := loadPushConfig(cfgDir)
	if err != nil {
		return &ExitError{Code: ExitConfigScope, Err: err}
	}
	// FR-005: announce the run's batch sizes at start so duration
	// estimates and debugging reference the pacing actually in effect
	// (quickstart.md: every duration estimate assumes the batch sizes it
	// was computed at). Gated on hasPush — batching paces only the
	// classified push path; the raw-tree fallback has no batches to
	// size. The values are the flag vars, so an explicit
	// --redact-batch-size/--ingest-batch-size shows through and an
	// unflagged run shows the pkg/batch defaults. The interim label
	// marks those constants' uncalibrated status (data-model.md §3) and
	// comes off in the same operator step that replaces them with
	// calibrated values after the first M1 calibration.
	if hasPush {
		fmt.Fprintf(out, "collect: batch sizes — redact %d/call, ingest %d/POST (interim (uncalibrated))\n", collectRedactBatchSize, collectIngestBatchSize)
	}

	client, err := wire(ctx)
	if err != nil {
		if collector.IsAuthError(err) {
			return &ExitError{Code: ExitAuth, Err: fmt.Errorf("collect: %w", err)}
		}
		return &ExitError{Code: ExitUnexpected, Err: fmt.Errorf("collect: %w", err)}
	}

	var (
		tunnelCleanup func()
		emitter       collector.RecordEmitter
	)
	if hasPush {
		// Tunnel ensure (FR-007/FR-008).
		mgr, err := newTunnelManager(pushCfg)
		if err != nil {
			return &ExitError{Code: ExitTransport, Err: fmt.Errorf("collect: transport: %w", err)}
		}
		cleanup, err := mgr.Ensure(ctx)
		if err != nil {
			return &ExitError{Code: ExitTransport, Err: fmt.Errorf("collect: transport: tunnel ensure failed: %w", err)}
		}
		tunnelCleanup = cleanup
		defer func() {
			if tunnelCleanup != nil {
				tunnelCleanup()
			}
		}()

		// Pusher.
		pusher, err := push.New(push.Options{IngestURL: pushCfg.IngestEndpoint})
		if err != nil {
			return &ExitError{Code: ExitTransport, Err: fmt.Errorf("collect: transport: %w", err)}
		}
		// T005: wire redaction. FR-004 classifies and redacts each record
		// immediately before its batch-of-1 POST, so the redactor belongs to
		// the pushing emitter: pushingEmitter.Emit runs RedactBatch, then
		// POSTs, and wraps classification failures in the classifier-down
		// sentinel so FR-005's per-record fail-closed surfaces as exit 6
		// with the failed record's POST withheld. A nil redactor — the ollama
		// section absent or not enabled — leaves records unredacted per
		// FR-011's nil-Redactor semantics. The collector's own per-message
		// Redactor seam stays nil: in the 007 design redaction belongs to the
		// push boundary, not the collector.
		redactor, err := redactorFor(settingsRes)
		if err != nil {
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: redaction: %w", err)}
		}
		emitter = newPushingEmitter(pusher, redactor)
	} else {
		// T012: M1's only durable artifact when ingest is configured is state; raw/ is retired (FR-019).
		// This fallback remains only for tests / pre-v2 without collector.ingestEndpoint.
		e, err := newRawTreeEmitter(cfgDir)
		if err != nil {
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: %w", err)}
		}
		emitter = e
	}

	c, err := collector.New(collector.Options{
		ConfigDir: cfgDir,
		Client:    client.client,
		Scope:     *scope,
		Emitter:   emitter,
		TeamID:    client.teamID,
		Full:      collectFull,
	})
	if err != nil {
		return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: %w", err)}
	}

	summary, runErr := c.Run(ctx)
	if summary != nil {
		formatCollectSummary(out, errW, scope, summary)
	}
	return collectExitError(summary, runErr)
}

// pushConfig holds resolved push/tunnel settings.
type pushConfig struct {
	IngestEndpoint string
	SSHTarget      string
	LocalAddr      string
	RemoteAddr     string
}

// defaultIngestPort is the port the push derivation assumes when the
// configured ingestEndpoint omits one — the ingest receiver's default
// bind. An explicitly configured port is always authoritative.
const defaultIngestPort = "8765"

// loadPushConfig loads settings.json once and derives the push/tunnel
// configuration from its collector section (FR-017). The loaded settings
// ride alongside the derived config so collectRun can thread them to the
// redaction seam (newSettingsRedactor) without loading the same file a
// second time; they are nil on every error return.
func loadPushConfig(cfgDir string) (*pushConfig, *config.LoadResult, bool, error) {
	// Resolve settings path: <cfgDir>/settings.json or default dir.
	settingsPath := filepath.Join(resolveConfigDir(cfgDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		return nil, nil, false, fmt.Errorf("collect: loading settings: %w", err)
	}
	cc := res.Settings.Collector
	if cc == nil {
		return nil, res, false, nil
	}
	if cc.IngestEndpoint == "" {
		return nil, nil, false, fmt.Errorf("collect: collector.ingestEndpoint is not configured: set it in %s", settingsPath)
	}
	// Derive local/remote addrs from IngestEndpoint URL.
	u, err := url.Parse(cc.IngestEndpoint)
	if err != nil {
		return nil, nil, false, fmt.Errorf("collect: invalid ingestEndpoint %q: %w", cc.IngestEndpoint, err)
	}
	hostPort := u.Host
	if !strings.Contains(hostPort, ":") {
		// Default port when absent.
		hostPort = hostPort + ":" + defaultIngestPort
	}
	// Fail fast on an empty port (a trailing-colon endpoint such as
	// "https://host:/ingest"): composing LocalAddr "127.0.0.1:" would
	// surface the mistake downstream as a confusing tunnel readiness
	// timeout instead of a config rejection.
	port := portFromHostPort(hostPort)
	if port == "" {
		return nil, nil, false, fmt.Errorf("collect: collector.ingestEndpoint %q has an empty port: specify one or drop the trailing colon", cc.IngestEndpoint)
	}
	// Use loopback for both ends.
	localAddr := "127.0.0.1:" + port
	remoteAddr := "127.0.0.1:" + port
	sshTarget := cc.SSHTarget
	if sshTarget == "" {
		sshTarget = config.DefaultCollectorSSHTarget
	}
	// FR-007: the pusher POSTs through the local forward, never to the
	// remote https endpoint directly. The configured endpoint contributes
	// only its path and query (and, via the port derivation above, its
	// port); the host is replaced with the tunnel's loopback bind so
	// traffic rides the SSH forward. Fragments are never sent in HTTP
	// requests — clients strip them — so u.Fragment is deliberately
	// dropped rather than carried into the push target.
	pushTarget := "http://" + localAddr + u.Path
	if u.RawQuery != "" {
		pushTarget += "?" + u.RawQuery
	}
	return &pushConfig{
		IngestEndpoint: pushTarget,
		SSHTarget:      sshTarget,
		LocalAddr:      localAddr,
		RemoteAddr:     remoteAddr,
	}, res, true, nil
}

func resolveConfigDir(cfgDir string) string {
	if cfgDir != "" {
		return cfgDir
	}
	return config.DefaultConfigDir()
}

// portFromHostPort derives the ingest port from a host:port string through
// net.SplitHostPort, defaulting to 8765 when the stdlib split rejects the
// value (portless or multi-colon IPv6-shaped input). A trailing colon
// splits cleanly to an empty port, which loadPushConfig's empty-port guard
// then rejects as a config error.
func portFromHostPort(hp string) string {
	_, port, err := net.SplitHostPort(hp)
	if err != nil {
		return defaultIngestPort
	}
	return port
}

func newTunnelManager(cfg *pushConfig) (*tunnel.Manager, error) {
	return tunnel.New(tunnel.Options{
		SSHTarget:  cfg.SSHTarget,
		LocalAddr:  cfg.LocalAddr,
		RemoteAddr: cfg.RemoteAddr,
		// Package vars (CS-007 deviation): "ssh" in production with a
		// stub binary in tests so the spawn path never execs a real ssh,
		// and the 5s readiness window in production — shortened by the
		// interrupted-push E2E test so its spawn-fail path stays fast.
		SSHPath:      collectSSHPath,
		ReadyTimeout: collectTunnelReadyTimeout,
	})
}

// effectiveOllamaConfig resolves an enabled ollama section's endpoint and
// model, substituting config.DefaultOllamaEndpoint and
// config.DefaultOllamaModel for omitted values — the same use-site
// defaulting doctor applies, because LoadSettings deliberately leaves the
// opt-in section untouched. It is a pure helper so the substitution is
// directly assertable: no constructor downstream of newSettingsRedactor
// (ollama.NewClient, redact.NewGuardianClassifier, redact.NewRedactor)
// validates either value, so a non-nil Redactor alone cannot pin the
// defaulting branches.
func effectiveOllamaConfig(oc *config.OllamaConfig) (endpoint, model string) {
	endpoint = oc.Endpoint
	if endpoint == "" {
		endpoint = config.DefaultOllamaEndpoint
	}
	model = oc.Model
	if model == "" {
		model = config.DefaultOllamaModel
	}
	return endpoint, model
}

// newSettingsRedactor is the production collectRedactorFunc (T005, FR-004):
// it reads the top-level ollama section from the run's loaded settings (the
// *config.LoadResult loadPushConfig already produced — settings MUST be
// non-nil, which collectRun guarantees by failing on the load first) and
// builds the production classification chain — ollama client →
// Guardian → redact.GuardianClassifier adapter → redact.Redactor. When the
// section is absent or not enabled it returns a nil Redactor, so records
// pass unredacted exactly as before redaction was wired (FR-011).
//
// Endpoint and model resolve through effectiveOllamaConfig, substituting
// config.DefaultOllamaEndpoint and config.DefaultOllamaModel when the
// enabled section omits them — the same use-site defaulting doctor
// applies, because LoadSettings deliberately leaves the opt-in section
// untouched. WithModel records the configured model in every output
// record's redaction block, so provenance names the model that actually
// classified rather than the Redactor's default.
func newSettingsRedactor(settings *config.LoadResult) (*redact.Redactor, error) {
	oc := settings.Settings.Ollama
	if oc == nil || !oc.Enabled {
		return nil, nil
	}
	endpoint, model := effectiveOllamaConfig(oc)
	classifier, err := redact.NewGuardianClassifier(ollama.NewGuardian(ollama.NewClient(endpoint, model)))
	if err != nil {
		return nil, fmt.Errorf("building the classifier adapter: %w", err)
	}
	redactor, err := redact.NewRedactor(classifier, redact.WithModel(model))
	if err != nil {
		return nil, fmt.Errorf("building the redactor: %w", err)
	}
	return redactor, nil
}

// pushingEmitter POSTs records via pusher with ack-gated semantics.
// For FR-009 correctness, Emit POSTs immediately so collector's checkpoint
// only advances after the ingest ack. Batching of 1 is still a batch.
type pushingEmitter struct {
	pusher   *push.Pusher
	redactor *redact.Redactor
}

func newPushingEmitter(pusher *push.Pusher, redactor *redact.Redactor) *pushingEmitter {
	return &pushingEmitter{pusher: pusher, redactor: redactor}
}

var _ collector.RecordEmitter = (*pushingEmitter)(nil)

func (p *pushingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r == nil {
		return errors.New("collect: emitting record: record is nil")
	}
	batch := []*rawrecord.MessageRecord{r}
	var toPost []*rawrecord.MessageRecord = batch
	if p.redactor != nil {
		redacted, err := p.redactor.RedactBatch(ctx, batch)
		if err != nil {
			return fmt.Errorf("%w: %v", errClassifierDown, err)
		}
		toPost = redacted
	}
	rawBatch := make([]json.RawMessage, 0, len(toPost))
	for _, rec := range toPost {
		b, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("collect: encoding record for push: %w", err)
		}
		rawBatch = append(rawBatch, b)
	}
	_, err := p.pusher.PostBatch(ctx, rawBatch)
	if err != nil {
		return fmt.Errorf("transport: push failed: %w", err)
	}
	return nil
}

// rawTreeEmitter is the legacy local RecordEmitter (retired per FR-019, T012).
// When collector.ingestEndpoint is configured (M1 → lap1), the durable artifact
// on M1 is only collector-state.json (0600, ack-gated); records land on lap1's
// raw/ tree via POST /ingest. This fallback remains only for tests / pre-v2
// configurations where no ingest is configured.
type rawTreeEmitter struct {
	root string
}

var _ collector.RecordEmitter = (*rawTreeEmitter)(nil)

func newRawTreeEmitter(configDir string) (*rawTreeEmitter, error) {
	dir := configDir
	if dir == "" {
		dir = config.DefaultConfigDir()
	}
	if hasTraversalSegments(dir) {
		return nil, fmt.Errorf(`config dir %q contains ".." traversal segments`, dir)
	}
	return &rawTreeEmitter{root: filepath.Clean(dir)}, nil
}

func (e *rawTreeEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r == nil {
		return errors.New("collect: emitting record: record is nil")
	}
	rel, err := rawrecord.RecordPath(r)
	if err != nil {
		return fmt.Errorf("collect: deriving the record's day-file path: %w", err)
	}
	path := filepath.Join(e.root, rel)
	if err := rejectSymlinkComponents(e.root, path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), rawrecord.DirPerm); err != nil {
		return fmt.Errorf("collect: creating the day-file directory for %s: %w", rel, err)
	}
	line, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("collect: encoding the record for %s: %w", rel, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		return fmt.Errorf("collect: opening day file %s: %w", path, err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("collect: appending the record to %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("collect: closing day file %s: %w", path, err)
	}
	return nil
}

func hasTraversalSegments(p string) bool {
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func rejectSymlinkComponents(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("collect: resolving %s against the raw tree root: %w", path, err)
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		info, statErr := os.Lstat(cur)
		if statErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("collect: %s is a symbolic link: the raw tree must stay inside the config root", cur)
		}
	}
	return nil
}

func formatCollectSummary(out, errW io.Writer, scope *collector.CollectionScope, summary *collector.RunSummary) {
	for _, result := range summary.Conversations {
		switch {
		case result.Err != nil:
			fmt.Fprintf(errW, "collect: %s%s — failed: %v\n",
				result.ConversationID, conversationNameSuffix(scope, result.ConversationID), result.Err)
		case result.MessagesEmitted == 0:
			fmt.Fprintf(out, "collect: %s — %d pages, %d messages (no new data)\n",
				result.ConversationID, result.PagesStreamed, result.MessagesEmitted)
		default:
			fmt.Fprintf(out, "collect: %s%s — %d pages, %d messages, %d threads\n",
				result.ConversationID, conversationNameSuffix(scope, result.ConversationID),
				result.PagesStreamed, result.MessagesEmitted, result.ThreadsFetched)
		}
	}
	fmt.Fprintf(out, "collect: users refreshed: %d checked, %d updated\n", summary.UsersChecked, summary.UsersEmitted)
	fmt.Fprintf(out, "collect: run complete — %d records, %s\n", totalRecords(summary), stateChangePhrase(summary.StateAdvanced))
}

func conversationNameSuffix(scope *collector.CollectionScope, id string) string {
	name := scope.ByID[id].Name
	if name == "" {
		return ""
	}
	return " [" + name + "]"
}

func totalRecords(summary *collector.RunSummary) int {
	total := 0
	for _, result := range summary.Conversations {
		total += result.MessagesEmitted
	}
	return total
}

func stateChangePhrase(advanced bool) string {
	if advanced {
		return "state advanced"
	}
	return "no state change"
}
