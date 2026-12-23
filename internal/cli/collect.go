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

The command loads the scope from <configDir>/conversations.json, attaches to
the signed-in Slack tab via the Chrome DevTools Protocol (--chrome-port) so
Slack API calls execute inside Chrome without credentials ever leaving the
browser, streams history pages, thread replies, and user profiles through the
collector, classifies through Granite Guardian and redacts per the #22 policy,
opens or reuses an SSH local forward to lap1 (collector.sshTarget from
settings.json), POSTs batches to the ingest receiver, and advances the
<configDir>/collector-state.json checkpoint atomically only after the ingest
acks (FR-009/FR-010). An empty re-run leaves it byte-equal.

Flags:
  --full                 Re-stream from oldest, or from the conversation's
                         collectSince date, ignoring stored last-seen ts (FR-012).
  --conversation <id>    Restrict to one conversation ID already in scope (FR-013).
  --full --conversation  Compose: re-stream only that ID (FR-014).

Output is one summary line per conversation plus users and totals lines, each
prefixed "collect:"; a failed conversation's line goes to stderr.

Exit codes (FR-015):
  0  success or empty no-new-data
  2  bad flags or unknown --conversation ID
  3  missing scope, invalid collectSince, corrupt state, or unconfigured ingestEndpoint
  4  Slack auth / session expired
  5  lap1/transport unreachable (tunnel or ingest 5xx/413)
  6  Ollama/classifier down
  7  partial success (one failed, one succeeded)
  1  unexpected`,
	RunE: runCollect,
}

// CS-007 deviation (see plan.md's known-deviation note): the --full and
// --conversation flag state, the ssh binary path, and the tunnel readiness
// timeout (plus the test-only emitter seam) are package-level variables
// rather than injected options, so tests MUST isolate them via
// resetCollectFlags. collectSSHPath exists so
// E2E tests can substitute a stub binary and the spawn path never execs a
// real ssh; collectTunnelReadyTimeout exists so the interrupted-push E2E
// test can shorten the spawn-fail wait below the production 5s.
var (
	collectFull               bool
	collectConversation       string
	collectSSHPath            = "ssh"
	collectTunnelReadyTimeout = 5 * time.Second
	// collectEmitterOverride is a test-only seam (collect-push-required
	// FR-004): nil in production, set only from _test.go files to run
	// collectRun against a local emitter without a push configuration.
	// When nil, collectRun requires collector.ingestEndpoint.
	collectEmitterOverride func(cfgDir string) (collector.RecordEmitter, error)
)

func init() {
	collectCmd.Flags().BoolVar(&collectFull, "full", false, "Re-stream from oldest, ignoring stored checkpoint")
	collectCmd.Flags().StringVar(&collectConversation, "conversation", "", "Restrict to one conversation ID (must be in scope)")
}

// runCollect binds streams and resolved --config to collectRun with production wiring.
func runCollect(cmd *cobra.Command, args []string) error {
	return collectRun(cmd.Context(), os.Stdout, os.Stderr, configDir, wireBrowserClient, newSettingsRedactor)
}

// collectClient is the wiring seam yield.
type collectClient struct {
	client collector.SlackClient
	teamID string
	close  func()
}

type collectWireFunc func(ctx context.Context) (collectClient, error)

func wireBrowserClient(ctx context.Context) (collectClient, error) {
	cfg := chrome.DefaultConfig()
	cfg.DebugPort = chromePort
	wire, err := collector.WireSlackClient(ctx, cfg)
	if err != nil {
		return collectClient{}, err
	}
	return collectClient{client: wire.Client, teamID: wire.TeamID, close: wire.Close}, nil
}

// collectRedactorFunc is the redaction wiring seam (T005): it resolves the
// redaction pipeline from the run's loaded settings — settings.json is
// read once by loadPushConfig and threaded here, so the file is never
// loaded twice per run. The returned redactor makes the pushing emitter
// classify and redact each record immediately before its batch-of-1 POST
// (FR-004). An error — errRedactionUnconfigured when the ollama section is
// absent or not enabled — refuses the run with exit 3, and so does a nil
// redactor with a nil error (collect-push-required FR-005/FR-006): there is
// no unredacted pass-through. A nil factory selects the production
// settings-driven wiring (newSettingsRedactor); internal/cli tests inject a
// factory that builds redact.NewRedactor over a fake Classifier, mirroring
// the collectWireFunc seam's test pattern.
type collectRedactorFunc func(settings *config.LoadResult) (*redact.Redactor, error)

// collectRun orchestrates one `get-out collect` invocation.
func collectRun(ctx context.Context, out, errW io.Writer, cfgDir string, wire collectWireFunc, redactorFor collectRedactorFunc) error {
	// A nil redaction factory selects the production settings-driven wiring
	// — the same default runCollect passes explicitly — which refuses a
	// settings.json without an enabled ollama section (FR-005).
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
		// Preserve the original entry: its name for summary lines and its
		// collectSince date for the walk.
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
	// read exactly once per run. An unconfigured collector.ingestEndpoint
	// is refused here, before any Slack, tunnel, or checkpoint work
	// (collect-push-required FR-001/FR-002): there is no local fallback,
	// because a run that cannot push cannot classify-then-push either
	// (constitution VIII), and advancing collector-state.json without a
	// delivery would make later pushes skip those messages. Only a test
	// that injects collectEmitterOverride skips the push configuration.
	var (
		pushCfg     *pushConfig
		settingsRes *config.LoadResult
	)
	var redactor *redact.Redactor
	if collectEmitterOverride == nil {
		pushCfg, settingsRes, err = loadPushConfig(cfgDir)
		if err != nil {
			return &ExitError{Code: ExitConfigScope, Err: err}
		}
		// Resolve the redaction pipeline before any Slack or tunnel work
		// (collect-push-required FR-005/FR-006): every pushed record must
		// be classified by Granite Guardian first (constitution VIII), so
		// an unconfigured classifier is a refusal, never a pass-through.
		// A factory that returns neither a redactor nor an error is
		// unconfigured too.
		redactor, err = redactorFor(settingsRes)
		if err == nil && redactor == nil {
			err = errRedactionUnconfigured
		}
		if err != nil {
			settingsPath := filepath.Join(resolveConfigDir(cfgDir), "settings.json")
			if errors.Is(err, errRedactionUnconfigured) {
				return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: redaction: %w in %s: collect classifies every message with Granite Guardian before it leaves this host; add \"ollama\": {\"enabled\": true} to settings.json, then run `get-out doctor`", err, settingsPath)}
			}
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: redaction: %w", err)}
		}
	}

	client, err := wire(ctx)
	if err != nil {
		if collector.IsAuthError(err) {
			return &ExitError{Code: ExitAuth, Err: fmt.Errorf("collect: %w", err)}
		}
		return &ExitError{Code: ExitUnexpected, Err: fmt.Errorf("collect: %w", err)}
	}
	if client.close != nil {
		defer client.close()
	}

	var (
		tunnelCleanup func()
		emitter       collector.RecordEmitter
	)
	if collectEmitterOverride != nil {
		e, err := collectEmitterOverride(cfgDir)
		if err != nil {
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: %w", err)}
		}
		emitter = e
	} else {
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
		// immediately before its batch-of-1 POST, so the redactor (resolved
		// above, never nil here) belongs to the pushing emitter:
		// pushingEmitter.Emit runs RedactBatch, then POSTs, and wraps
		// classification failures in the classifier-down sentinel so
		// FR-005's per-record fail-closed surfaces as exit 6 with the failed
		// record's POST withheld. The collector's own per-message Redactor
		// seam stays nil: in the 007 design redaction belongs to the push
		// boundary, not the collector.
		emitter = newPushingEmitter(pusher, redactor)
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
//
// A missing collector section or an empty collector.ingestEndpoint is an
// error (collect-push-required FR-001): collect has no local-write path, so
// a host that has not been configured as a collector must be told how to
// become one rather than collect into nowhere.
func loadPushConfig(cfgDir string) (*pushConfig, *config.LoadResult, error) {
	// Resolve settings path: <cfgDir>/settings.json or default dir.
	settingsPath := filepath.Join(resolveConfigDir(cfgDir), "settings.json")
	res, err := config.LoadSettings(settingsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("collect: loading settings: %w", err)
	}
	cc := res.Settings.Collector
	if cc == nil || cc.IngestEndpoint == "" {
		return nil, nil, fmt.Errorf("collect: collector.ingestEndpoint is not configured in %s: run `get-out init --role collector` to configure this host as a collector (collect never writes Slack records locally)", settingsPath)
	}
	// Derive local/remote addrs from IngestEndpoint URL.
	u, err := url.Parse(cc.IngestEndpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("collect: invalid ingestEndpoint %q: %w", cc.IngestEndpoint, err)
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
		return nil, nil, fmt.Errorf("collect: collector.ingestEndpoint %q has an empty port: specify one or drop the trailing colon", cc.IngestEndpoint)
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
	}, res, nil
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
//
// For the openai backend (#268) the model defaults to
// config.DefaultOpenAIGuardianModel and the endpoint is never defaulted:
// config validation requires it, since it receives the Slack text.
func effectiveOllamaConfig(oc *config.OllamaConfig) (endpoint, model string) {
	endpoint = oc.Endpoint
	model = oc.Model
	if oc.EffectiveBackend() == config.ClassifierBackendOpenAI {
		if model == "" {
			model = config.DefaultOpenAIGuardianModel
		}
		return endpoint, model
	}
	if endpoint == "" {
		endpoint = config.DefaultOllamaEndpoint
	}
	if model == "" {
		model = config.DefaultOllamaModel
	}
	return endpoint, model
}

// classifierAPIKey reads the openai backend's API key from the environment
// variable the ollama section names (config.DefaultClassifierAPIKeyEnv
// when unset). The error names the variable, never its value.
func classifierAPIKey(oc *config.OllamaConfig) (string, error) {
	name := oc.APIKeyEnv
	if name == "" {
		name = config.DefaultClassifierAPIKeyEnv
	}
	key := strings.TrimSpace(classifierGetenv(name))
	if key == "" {
		return "", fmt.Errorf("the classifier API key is not set: export %s (backend \"openai\")", name)
	}
	return key, nil
}

// classifierGetenv is the environment lookup for classifierAPIKey, a seam
// so tests need not set process environment.
var classifierGetenv = os.Getenv

// newGuardian builds the Guardian for the configured backend.
func newGuardian(oc *config.OllamaConfig) (*ollama.Guardian, error) {
	endpoint, model := effectiveOllamaConfig(oc)
	if oc.EffectiveBackend() == config.ClassifierBackendOpenAI {
		key, err := classifierAPIKey(oc)
		if err != nil {
			return nil, err
		}
		return ollama.NewChatGuardian(ollama.NewChatClient(endpoint, model, key)), nil
	}
	return ollama.NewGuardian(ollama.NewClient(endpoint, model)), nil
}

// newSettingsRedactor is the production collectRedactorFunc (T005, FR-004):
// it reads the top-level ollama section from the run's loaded settings (the
// *config.LoadResult loadPushConfig already produced — settings MUST be
// non-nil, which collectRun guarantees by failing on the load first) and
// builds the production classification chain — ollama client →
// Guardian → redact.GuardianClassifier adapter → redact.Redactor. When the
// section is absent or not enabled it returns errRedactionUnconfigured, so
// collect refuses to run rather than push unclassified records
// (collect-push-required FR-005, superseding specs/006 FR-011 here).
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
		return nil, errRedactionUnconfigured
	}
	_, model := effectiveOllamaConfig(oc)
	guardian, err := newGuardian(oc)
	if err != nil {
		return nil, err
	}
	classifier, err := redact.NewGuardianClassifier(guardian)
	if err != nil {
		return nil, fmt.Errorf("building the classifier adapter: %w", err)
	}
	redactor, err := redact.NewRedactor(classifier, redact.WithModel(model))
	if err != nil {
		return nil, fmt.Errorf("building the redactor: %w", err)
	}
	return redactor, nil
}

// errRedactionUnconfigured reports that settings.json has no enabled ollama
// section, so no classifier can run (collect-push-required FR-005).
var errRedactionUnconfigured = errors.New("ollama.enabled is not true")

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
	// Fail closed (collect-push-required FR-007): with no redactor there
	// is no classification, and an unclassified record never leaves the
	// collector (constitution VIII).
	if p.redactor == nil {
		return fmt.Errorf("%w: no redactor configured, refusing to push an unclassified record", errClassifierDown)
	}
	redacted, err := p.redactor.RedactBatch(ctx, []*rawrecord.MessageRecord{r})
	if err != nil {
		return fmt.Errorf("%w: %v", errClassifierDown, err)
	}
	toPost := redacted
	rawBatch := make([]json.RawMessage, 0, len(toPost))
	for _, rec := range toPost {
		b, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("collect: encoding record for push: %w", err)
		}
		rawBatch = append(rawBatch, b)
	}
	if _, err := p.pusher.PostBatch(ctx, rawBatch); err != nil {
		return fmt.Errorf("transport: push failed: %w", err)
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
