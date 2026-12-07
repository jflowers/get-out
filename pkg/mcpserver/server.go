package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ollama"
	"github.com/jflowers/get-out/pkg/store"
)

// databaseFileName is the fixed name of the archive database under the
// server role's data directory: the file get-out build writes and get-out
// serve opens read-only (mcp-server FR-001, design decision 6).
const databaseFileName = "slack.db"

// Options is the server's effective configuration (mcp-server FR-001
// through FR-003, design decision 6): the one struct the get-out serve
// command fills — the server section config.LoadSettings returns, the
// top-level workspace URL, the --db, --allowlist, and --profile flag
// values, and the loader's unknown-key scan — and hands to New. The CLI
// layer owns flag parsing, config resolution, and signal wiring; this
// package owns validation, the read-only open, and the serving lifecycle
// (design decision 1, AP-002).
//
// The struct deliberately carries no credential parameter of any kind —
// no token, no cookie, no secret store, no browser session (mcp-server
// FR-002). Nothing in this package reads environment variables or opens
// the Chrome profile, so the Options shape is the whole config surface a
// credential would have to enter through, and New rejects the one
// credential-bearing shape that shape can carry (see rejectCredentialSettings).
type Options struct {
	// Config is the loaded server role section (config.Settings.Server)
	// the server consumes. New reads DataDir and MCPAccessConfig from it
	// and deliberately ignores IngestBind — that field belongs to the
	// ingest receiver command, which shares this section; the serve
	// process never binds it. New does not re-apply the loader's
	// defaults: applyDefaults is LoadSettings's job, so an empty DataDir
	// with no --db flag is a configuration error, not a silent default.
	Config config.ServerConfig

	// DBPath is the --db flag value: the explicit database path that
	// overrides the derived <Config.DataDir>/slack.db path. Empty means
	// derive. An explicit path is exempt from the data-directory
	// boundary check but gets canonicalization, traversal rejection,
	// symlink resolution, and the regular-file check (FR-001).
	DBPath string

	// AllowlistFlag is the raw --allowlist flag value:
	// comma-separated conversation IDs that override the access-config
	// file. Empty means fall through to Config.MCPAccessConfig. New
	// splits and validates the entries itself — with the flag named as
	// their provenance in every error (FR-003) — because the store's
	// View validation names only the entry, not where it came from.
	AllowlistFlag string

	// Profile is the --profile flag value: the profile name selecting
	// that profile's conversations array from the access-config profile
	// map as the server's allowlist. Empty means no profile selection,
	// which falls through the FR-002 precedence to the legacy flat file
	// or the empty fail-closed allowlist. A non-empty AllowlistFlag
	// overrides Profile — emitting the ignored-profile warning — and a
	// name the profile map does not declare fails startup naming the
	// name and the available profiles: the operator's explicit selection
	// is never silently widened, narrowed, or dropped. New resolves the
	// profile once and pins the name on the Server for the process's
	// life; no tool argument can change it (mcp-profiles-FR-002, FR-003,
	// design decision 2).
	Profile string

	// WorkspaceURL is the Slack workspace URL (Settings.SlackWorkspaceURL)
	// the presentation layer builds response permalinks from
	// (mcp-presentation FR-003, design decision 5). Empty is valid and
	// selects no-permalinks mode: message presentation omits the
	// permalink field. A non-empty URL is validated when New constructs
	// the Presenter — a malformed value fails startup naming the setting
	// — re-checking what config.LoadSettings already validated so library
	// callers that bypass the loader get the same guarantee.
	WorkspaceURL string

	// UnknownSettingsKeys carries the unknown settings.json keys the
	// loader reported in config.LoadResult.UnknownKeys. The loader
	// tolerates stale keys with a warning (CC-FR-003); FR-002 makes the
	// serve command stricter for credential-bearing keys, so the serve
	// command passes the scan through and New rejects any key naming a
	// credential class. Nil or empty means a clean scan.
	UnknownSettingsKeys []string

	// Warn is the sink for the startup warnings the FR-002 resolution
	// owes the operator: the ignored-profile warning when --allowlist
	// overrides --profile, the deprecation warning when the legacy flat
	// file still supplies the allowlist, and the no-profile-selected
	// warning when a new-shape file resolves to the empty fail-closed
	// allowlist. When nil, New substitutes os.Stderr — stdout is the MCP
	// wire and never receives diagnostics, so only the warning sink is
	// injectable (the same shape pkg/build's Warn options take). Writes
	//	are best-effort: a failed write is ignored and never fails
	//	startup, because a warning is advisory and must not block serving.
	Warn io.Writer

	// AuditSink is where the per-invocation audit lines go
	// (mcp-profiles-FR-004): one JSON line per tool dispatch, carrying
	// the startup-pinned profile and never a message body. When nil,
	// serve substitutes os.Stderr — stdout is the MCP wire and never
	// carries diagnostics, the same rule Warn follows. The sink is
	// injectable so dispatch-path tests capture lines in a buffer
	// without touching the process's stderr (the FR's testability
	// rule); writes are best-effort, and a failed or blocked write is
	// contained by the audit logger, never propagated to a tool caller.
	AuditSink io.Writer

	// Embeddings is the optional semantic-search section
	// (Settings.Embeddings) the server consumes (009 FR-001). Nil, or a
	// section with Enabled false, leaves the feature inert: New
	// constructs no embedder and no embeddings store, the five query
	// tools serve normally, and semantic_search returns its structured
	// not-enabled error (FR-011). When Enabled is true, New builds the
	// query embedder from Endpoint and Model and the embeddings read
	// surface guarding Dimensions. Like DataDir, New does not re-apply
	// the loader's defaults — a present-but-unfilled section is the
	// loader's applyDefaults to complete; validation of the values the
	// loader performs (Settings.Validate) is trusted here, and a
	// malformed Dimensions from a library caller that bypassed the
	// loader fails construction naming the field.
	Embeddings *config.EmbeddingsConfig
}

// Server is a validated, open read-only archive server (design decision 1):
// the read-only store handle New opened, the allowlist-gated view over it,
// the presentation layer built from the configured workspace URL, the
// profile name New's resolution pinned at construction, the audit sink
// Options injected for the per-serve audit logger, and the resolved
// database path for error provenance. It owns no transport
// and no tools in this slice — task 2.2 adds stdio serving, tasks 3.3
// through 3.7 add the five tool handlers composed over View, and 009 adds
// semantic_search composed over the View plus the server-scoped embeddings
// surfaces below. The zero value is not usable; New is the only
// constructor.
type Server struct {
	// store is the read-only database handle. The store's Close is
	// idempotent, so Server.Close may be called any number of times.
	store *store.Store

	// view is the allowlist-gated read surface every query goes through;
	// the server holds no writable query path (mcp-server FR-003).
	view *store.View

	// presenter is the presentation layer New built from the configured
	// workspace URL — the permalink base every content tool's response
	// shares (mcp-presentation FR-003, the task 5.1 permalink wiring).
	// New guarantees it is non-nil: an empty workspace URL is the valid
	// no-permalinks mode. It holds no database handle, so it stays
	// usable across Close.
	presenter *Presenter

	// profile is the profile name New's FR-002 resolution pinned at
	// construction: the --profile selection, the allowlistFlagProfile
	// marker when the --allowlist flag won, or empty when neither
	// selected a profile (the legacy flat and empty fail-closed steps).
	// It is a plain string, never a mutable reference or callback, and
	// is never reassigned — the profile is immutable for the server's
	// life (mcp-profiles-FR-003) — and the audit logging this change
	// threads through tool dispatch reads this same string for every
	// invocation, so one process logs one profile from first call to
	// last.
	profile string

	// auditSink is the sink Options.AuditSink injected (nil meaning
	// os.Stderr at serve time): the per-serve audit logger writes each
	// tool dispatch's one line here (mcp-profiles-FR-004). It is stored
	// on the Server rather than threaded through the serve entry points
	// so the public Serve/ServeContext signatures stay sink-agnostic
	// while tests inject a buffer through New — the same injection
	// shape the Warn field established.
	auditSink io.Writer

	// dbPath is the symlink-resolved path the store was opened from,
	// carried so Close and lifecycle errors can name the database
	// (FR-001's path-naming discipline).
	dbPath string

	// embedder embeds semantic_search queries through the configured
	// Ollama endpoint. Nil when embeddings are not enabled (009 FR-001):
	// semantic_search then returns its structured not-enabled error and
	// the five query tools serve normally (FR-011). Non-nil embedders
	// hold no database handle and stay usable across Close.
	embedder QueryEmbedder

	// embeddings is the read surface over message_embeddings, sharing
	// the read-only store handle the view reads, so it surfaces the same
	// closed-store errors after Close. Nil when embeddings are not
	// enabled. An embeddings store over a pre-embeddings database
	// (user_version 1, no message_embeddings table) still constructs and
	// reports its absent table per query — ErrNoSuchTable — which
	// semantic_search translates into the FR-011 unavailable condition.
	embeddings store.EmbeddingsStore

	// allowlist is the conversation-ID snapshot New resolved for the
	// view, carried separately because the embeddings scan is not a View
	// method and takes the allowlist directly; by construction the two
	// are the same set, so the scan's authorization cannot drift from
	// the view's (FR-008).
	allowlist []string
}

// QueryEmbedder embeds one sanitized query text into the vector space
// semantic_search scores stored message vectors against. It is the slice
// of *ollama.Client's surface the serving path uses — Embed — as an
// interface so construction and tests share one seam: New injects the
// real client, built with no automatic retries because the serve path
// bounds each embed with its own 30-second deadline and leaves retrying
// to the MCP caller (FR-012), and tests inject a deterministic fake. The
// interface is defined here, at its consumer's wiring point rather than
// in pkg/ollama, so the client stays ignorant of the serving path.
type QueryEmbedder interface {
	// Embed returns the vector for text, honoring ctx. The caller
	// sanitizes text before it reaches the embedder (FR-013); the
	// returned vector's length MUST match the stored vectors'
	// dimensionality, which the scan enforces with a structured
	// DimensionMismatchError.
	Embed(ctx context.Context, text string) ([]float32, error)
}

// New validates the server's effective configuration, opens the archive
// database read-only, and constructs the allowlist-gated view over it
// (mcp-server FR-001 through FR-003, FR-007). Validation is total before anything
// opens: credential-bearing settings keys are rejected first, then the
// allowlist resolves through the five-step mcp-profiles-FR-002 precedence —
// the --allowlist flag over the --profile selection over the legacy flat
// access-config file, with neither flag nor file resolving to the empty
// fail-closed allowlist and a new-shape file without --profile resolving
// the same way with a warning — pinning the selected profile name on the
// returned Server and emitting the resolution's warnings on the Options.Warn
// writer (os.Stderr when unset; stdout is the MCP wire and never carries
// diagnostics), then the presentation layer is constructed from
// the workspace URL (a malformed URL fails startup naming the setting,
// mcp-presentation FR-003), then the database path resolves through the
// canonicalize / traversal / symlink / regular-file / boundary discipline
// FR-001 requires, and only then does store.OpenReadOnly run, on the
// symlink-resolved path. Every failure names the path or field it refused.
//
// The server never falls back: an absent database, a schema version
// mismatch in either direction, a database needing WAL recovery, a
// traversal or symlink-escaping path, a malformed allowlist entry, and an
// unresolvable --profile selection are all startup errors — never a
// writable open and never empty results (FR-001, mcp-server-FR-008, design
// decision 3). Version-mismatch and WAL-recovery detail
// comes from the store's own errors; New wraps them with the database path
// rather than re-implementing them.
func New(opts Options) (*Server, error) {
	if err := rejectCredentialSettings(opts.UnknownSettingsKeys); err != nil {
		return nil, err
	}
	resolution, err := resolveProfileAllowlist(opts)
	if err != nil {
		return nil, err
	}
	// The resolution's warnings are advisory and best-effort: they go to
	// the injected writer or the process's stderr — never stdout, the
	// MCP wire — and a failed write cannot fail startup. They are
	// emitted as soon as the precedence decision is made, because that
	// decision is final for the process regardless of what the later
	// startup steps do with it: an operator debugging a failed startup
	// still learns the flag overrode their profile or that their file is
	// the deprecated shape.
	warnOut := opts.Warn
	if warnOut == nil {
		warnOut = os.Stderr
	}
	for _, warning := range resolution.warnings {
		fmt.Fprintf(warnOut, "serve: %s\n", warning)
	}
	presenter, err := NewPresenter(opts.WorkspaceURL)
	if err != nil {
		return nil, err
	}
	resolved, canonical, err := resolveDatabasePath(opts)
	if err != nil {
		return nil, err
	}
	st, err := store.OpenReadOnly(resolved)
	if err != nil {
		// The store's error carries the reason — version mismatch in
		// either direction, required WAL recovery, an unreadable file;
		// this wrap adds the path FR-001 demands without replacing any
		// of that detail (%w keeps the chain intact).
		if resolved != canonical {
			return nil, fmt.Errorf("open database %s (requested %q): %w", resolved, canonical, err)
		}
		return nil, fmt.Errorf("open database %s: %w", resolved, err)
	}
	view, err := st.View(resolution.allowlist)
	if err != nil {
		// The allowlist was validated with provenance before the store
		// opened, so a View failure here means the two validators
		// disagree — a divergence bug — and the just-opened store must
		// not leak while it is reported.
		if closeErr := st.Close(); closeErr != nil {
			return nil, errors.Join(fmt.Errorf("construct view over %s: %w", resolved, err), closeErr)
		}
		return nil, fmt.Errorf("construct view over %s: %w", resolved, err)
	}
	// Semantic search is optional (009 FR-001): a server built without
	// an enabled embeddings section serves the five query tools while
	// semantic_search degrades per FR-011. When the section is present
	// and enabled, New constructs the query embedder — the real Ollama
	// client, built with no automatic retries because the serve path
	// bounds each embed with its own deadline (FR-012) — and the
	// embeddings read surface over the same read-only store the view
	// reads. The loader validated the section; a malformed Dimensions
	// from a library caller that bypassed the loader fails here at
	// construction, naming the operation, with the just-opened store
	// closed.
	var embedder QueryEmbedder
	var embeddings store.EmbeddingsStore
	if opts.Embeddings != nil && opts.Embeddings.Enabled {
		embedder = ollama.NewClient(opts.Embeddings.Endpoint, opts.Embeddings.Model, ollama.WithEmbedRetries(0))
		embeddings, err = store.NewBLOBEmbeddingsStore(st, opts.Embeddings.Dimensions)
		if err != nil {
			if closeErr := st.Close(); closeErr != nil {
				return nil, errors.Join(fmt.Errorf("construct embeddings store over %s: %w", resolved, err), closeErr)
			}
			return nil, fmt.Errorf("construct embeddings store over %s: %w", resolved, err)
		}
	}
	return &Server{store: st, view: view, presenter: presenter, profile: resolution.profile, auditSink: opts.AuditSink, dbPath: resolved, embedder: embedder, embeddings: embeddings, allowlist: resolution.allowlist}, nil
}

// View returns the server's allowlist-gated read surface — the only query
// path tool handlers receive (mcp-server FR-003: the server holds its read
// state as a store.View and exposes no query path that bypasses it). The
// returned View stays usable across Close on purpose: every query
// re-resolves the store handle, so a query made after Close surfaces the
// store's closed-handle error naming the operation instead of panicking —
// the property the transport's drain window (FR-005, task 2.2) relies on
// to finish or cancel in-flight handlers against a closing server.
func (s *Server) View() *store.View {
	if s == nil {
		return nil
	}
	return s.view
}

// Presenter returns the server's presentation layer — the Presenter New
// constructed from the configured workspace URL, which the dispatch closure
// hands every tool handler (the task 5.1 permalink wiring). The presenter
// holds no database handle, so it stays usable across Close; content tools
// build permalinks through it exactly when the operator configured a
// workspace URL, and a server built with an empty URL presents in
// no-permalinks mode.
func (s *Server) Presenter() *Presenter {
	if s == nil {
		return nil
	}
	return s.presenter
}

// Profile returns the profile name New's resolution pinned at startup: the
// --profile selection, the allowlistFlagProfile marker when the --allowlist
// flag won the FR-002 precedence, or empty when neither selected a profile
// (the legacy flat file and the empty fail-closed steps). The value is
// immutable for the server's life (mcp-profiles-FR-003): no tool argument,
// notification, or later call changes it, and every audit line a tool
// invocation emits names this same string, so the log binds one agent
// profile to the whole process.
func (s *Server) Profile() string {
	if s == nil {
		return ""
	}
	return s.profile
}

// Close releases the server's database handle. It delegates to the store's
// idempotent Close — a read-only store never checkpoints, so a double
// Close is a nil-error no-op and shutdown ordering (FR-005) cannot leave
// the database unclean. Queries already flowing through View surface the
// store's closed-handle errors; Close adds the database path to any close
// failure so the error names the file it concerns.
func (s *Server) Close() error {
	if s == nil || s.store == nil {
		return nil
	}
	if err := s.store.Close(); err != nil {
		return fmt.Errorf("close database %s: %w", s.dbPath, err)
	}
	return nil
}

// credentialKeyClasses returns the credential-bearing settings-key classes
// mcp-server FR-002 forbids on the server's configuration surface: the
// classes the requirement itself names — tokens, cookies, and localStorage
// values — plus the standard secret vocabulary a credential field hides
// behind. The slice is constructed fresh on each call and never shared as
// mutable state (CS-007, mirroring config.knownSettingsKeys).
func credentialKeyClasses() []string {
	return []string{
		"token",
		"cookie",
		"secret",
		"credential",
		"password",
		"passphrase",
		"apikey",
		"api_key",
		"localstorage",
	}
}

// credentialKeyClass reports whether the settings key names a credential
// class, and which one. The match is case-insensitive over the classes in
// credentialKeyClasses — the loader matches JSON keys case-insensitively
// too, so "SlackBotToken" is as much a token field as "slackBotToken".
func credentialKeyClass(key string) (class string, ok bool) {
	folded := strings.ToLower(key)
	for _, candidate := range credentialKeyClasses() {
		if strings.Contains(folded, candidate) {
			return candidate, true
		}
	}
	return "", false
}

// rejectCredentialSettings enforces mcp-server FR-002's validation rule at
// the New boundary: the server must not start in a configuration that
// carries Slack credentials, and a credential-bearing field on the server's
// config surface is a validation error naming the field. What it rejects,
// against what pkg/config actually exposes today:
//
//   - The typed settings surface carries no token or secret field at all.
//     config.Settings and its sections expose SlackWorkspaceURL (a
//     presentation-time permalink base, not a credential), LogLevel, the
//     Ollama classifier's endpoint and model, the collector role's ingest
//     endpoint / SSH target / state directory (none are credentials), and
//     the server role's DataDir / IngestBind / MCPAccessConfig (path and
//     address settings). The legacy plaintext slackBotToken field was
//     removed by 020-config-cleanup-v2; Slack session material — the
//     browser "d" cookie, xoxc tokens — lives only in the Chrome profile
//     and the OS keychain, which this package never opens. Options mirrors
//     that surface and adds no credential parameter, so there is no typed
//     credential field to accept and none is accepted.
//
//   - The one vector through which a credential-bearing field can still
//     ride the effective configuration is an unknown settings.json key: the
//     loader tolerates stale keys with a warning (CC-FR-003) and reports
//     their names in config.LoadResult.UnknownKeys — the legacy
//     slackBotToken being the canonical case. The doctor command reports
//     that case as a hygiene warning; FR-002 makes the serve command
//     stricter, so the serve command passes the scan's keys here and any
//     key naming a credential class fails startup naming the key.
//
// The class match is a substring over the class names rather than an
// exact-name list: an exact list would silently accept the next spelling
// of the same idea — slackUserToken, sessionCookie — which is precisely
// the drift FR-002's validation-error rule exists to catch. The cost of a
// mismatch runs in the safe direction: a key that merely looks like a
// credential refuses startup until the operator removes it, and the
// loader's stale-key warning already told them to.
func rejectCredentialSettings(keys []string) error {
	for _, key := range keys {
		class, credential := credentialKeyClass(key)
		if !credential {
			continue
		}
		return fmt.Errorf("validate server configuration: settings key %q carries credential material (%q); get-out serve must not run in a configuration that carries Slack credentials — remove the key from settings.json", key, class)
	}
	return nil
}

// allowlistFlagProfile is the provenance name the server pins when the
// --allowlist flag wins the mcp-profiles-FR-002 precedence: the flag is the
// allowlist's source of truth, so the server — and the audit log this
// change threads through tool dispatch — names the flag rather than
// inventing a profile name (mcp-profiles design decision 2, FR-004).
const allowlistFlagProfile = "--allowlist"

// resolvedAllowlist is the outcome of the mcp-profiles-FR-002 precedence
// resolution: which conversation-ID allowlist the server serves, which
// profile name it pins for its lifetime, and the warnings the resolution
// owes the operator. It is data only — New owns emitting the warnings — so
// the resolution stays pure and independently testable.
type resolvedAllowlist struct {
	// allowlist is the conversation-ID list the View is constructed with:
	// the flag's parsed IDs, the selected profile's conversations array,
	// or the legacy flat file's conversations array. Nil or empty is the
	// valid fail-closed declaration (mcp-server FR-003, store-access
	// FR-002) — the store's View renders it as the always-false
	// predicate, zero rows, no error.
	allowlist []string

	// profile is the name the server pins at construction: the --profile
	// selection, allowlistFlagProfile when the flag won, or empty when
	// neither selected a profile (the legacy flat and fail-closed steps).
	profile string

	// warnings are the operator-facing advisories the chain mandates: the
	// ignored-profile warning when --allowlist overrides --profile, the
	// deprecation warning when the legacy flat file still supplies the
	// allowlist, and the no-profile-selected warning when a new-shape
	// file resolves to the empty fail-closed allowlist. Nil or empty
	// means the resolution owes none.
	warnings []string
}

// resolveProfileAllowlist composes the mcp-profiles-FR-002 precedence chain,
// evaluated once at startup in the stated order and failing startup on any
// invalid input at its step before proceeding to the next (mcp-server
// FR-007):
//
//  1. A non-empty --allowlist flag: its comma-separated IDs — validated by
//     parseAllowlistFlag with the flag as provenance — are the allowlist,
//     and the access-config file is not read at all. Precedence means the
//     file is not consulted, not that it is read and ignored. When
//     --profile is also set the flag still wins, and the resolution owes
//     the operator the ignored-profile warning.
//
//  2. A non-empty --profile: the named profile's conversations array from
//     the access-config profile map. An unknown name fails naming the name
//     and the available profile names sorted lexicographically; a profile
//     selection with no configured file, or against the legacy flat shape,
//     fails the same way — the server never falls back to a different
//     profile or to an empty allowlist when the operator's explicit
//     selection cannot be honored (mcp-server-FR-008's no-fallback rule).
//
//  3. No flags and a legacy flat file: the flat conversations array is the
//     allowlist (backward compat, no flag needed), reported by the loader
//     under its LegacyProfileKey sentinel and paired with the deprecation
//     warning advising migration to the profiles shape.
//
//  4. Neither flag nor file: the empty allowlist, valid and fail-closed.
//
//  5. No --profile and a new-shape file: the empty fail-closed allowlist
//     with a warning naming the file and that no profile was selected. The
//     server never picks a profile automatically and never merges profiles
//     — an unselected map is the operator's problem to resolve, not the
//     server's to guess.
//
// The chain is a strict override, never a merge: a union would let a flag
// or tool argument widen an allowlist, which is exactly what
// deny-by-default exists to prevent (design decision 1).
func resolveProfileAllowlist(opts Options) (resolvedAllowlist, error) {
	// Step 1 — the explicit operator override, the one way to run a
	// one-off debugging allowlist without editing the profile map.
	if opts.AllowlistFlag != "" {
		allowlist, err := parseAllowlistFlag(opts.AllowlistFlag)
		if err != nil {
			return resolvedAllowlist{}, err
		}
		var warnings []string
		if opts.Profile != "" {
			warnings = append(warnings, fmt.Sprintf("--profile %q ignored because --allowlist overrides it", opts.Profile))
		}
		return resolvedAllowlist{allowlist: allowlist, profile: allowlistFlagProfile, warnings: warnings}, nil
	}

	// Step 2 — the profile selection. The access-config file is required
	// here: an explicit selection that cannot be resolved is a startup
	// failure, not a silent empty allowlist.
	if opts.Profile != "" {
		if opts.Config.MCPAccessConfig == "" {
			return resolvedAllowlist{}, fmt.Errorf("select profile %q: no access-config file is configured — set server.mcpAccessConfig to a profiles map or drop --profile", opts.Profile)
		}
		return selectNamedProfile(opts)
	}

	if opts.Config.MCPAccessConfig != "" {
		// The config value passes through unexpanded and underived:
		// LoadAccessConfig owns the full FR-001 path discipline for it —
		// home expansion, canonicalization, ".." rejection, symlink
		// resolution, and the regular-file check (mcp-server-FR-008).
		profiles, err := LoadAccessConfig(opts.Config.MCPAccessConfig)
		if err != nil {
			return resolvedAllowlist{}, err
		}
		if legacy, ok := profiles[LegacyProfileKey]; ok {
			// Step 3 — the legacy flat file is the one-profile database
			// the loader reports under its sentinel: the flat array is
			// the allowlist with no flag change, keeping #30's
			// backward-compat commitment for an existing lap1
			// mcp-access.json, and the deprecation warning nudges the
			// operator toward the profiles shape.
			return resolvedAllowlist{
				allowlist: legacy,
				warnings: []string{fmt.Sprintf(
					"access config %q is the deprecated legacy flat shape; serving its conversations array as the allowlist — migrate the file to the profiles shape",
					opts.Config.MCPAccessConfig)},
			}, nil
		}
		// Step 5 — a new-shape file with no profile selected. The empty
		// allowlist is the valid fail-closed declaration, and the warning
		// names the file so the operator knows the empty resolution is
		// the chain's deliberate outcome rather than a lost
		// configuration.
		return resolvedAllowlist{
			allowlist: nil,
			warnings:  []string{noProfileSelectedWarning(opts.Config.MCPAccessConfig, profiles)},
		}, nil
	}

	// Step 4 — neither flag nor file: the empty allowlist is the valid
	// fail-closed declaration (mcp-server FR-003, store-access FR-002) —
	// the store's View renders it as the always-false predicate, zero
	// rows, no error.
	return resolvedAllowlist{}, nil
}

// selectNamedProfile resolves FR-002 step 2 against a configured
// access-config file: load the profile map, then return the named profile's
// conversations array as the allowlist with the name pinned as the server's
// profile. The loader has already validated every entry with the profile
// and index in its provenance chain (mcp-profiles-FR-001), so an entry that
// reaches the View cannot be malformed; the failures here are the
// selection's own — the legacy flat shape, which declares no profiles, and
// the unknown name.
func selectNamedProfile(opts Options) (resolvedAllowlist, error) {
	profiles, err := LoadAccessConfig(opts.Config.MCPAccessConfig)
	if err != nil {
		return resolvedAllowlist{}, err
	}
	if _, ok := profiles[LegacyProfileKey]; ok {
		return resolvedAllowlist{}, fmt.Errorf(
			"select profile %q: access config %q is the legacy flat shape and declares no profiles — migrate the file to the profiles shape or drop --profile",
			opts.Profile, opts.Config.MCPAccessConfig)
	}
	allowlist, ok := profiles[opts.Profile]
	if !ok {
		return resolvedAllowlist{}, unknownProfileError(opts.Profile, opts.Config.MCPAccessConfig, profiles)
	}
	// An explicitly empty conversations array is the valid fail-closed
	// declaration for this profile (mcp-profiles-FR-002), not a missing
	// one: the lookup distinguished presence from contents.
	return resolvedAllowlist{allowlist: allowlist, profile: opts.Profile}, nil
}

// unknownProfileError builds FR-002 step 2's failure: an error naming the
// requested profile and the available profile names sorted
// lexicographically, so the operator's next invocation names a profile that
// exists. The reserved legacy sentinel never appears in the list — a
// legacy file reaches this error only through selectNamedProfile's
// dedicated shape message, and a profiles-shape file cannot declare the
// sentinel at all — so the list names exactly what --profile may select.
func unknownProfileError(requested, path string, profiles map[string][]string) error {
	names := sortedProfileNames(profiles)
	if len(names) == 0 {
		return fmt.Errorf("select profile: unknown profile %q: access config %q declares no profiles", requested, path)
	}
	return fmt.Errorf("select profile: unknown profile %q in access config %q (available profiles: %s)", requested, path, strings.Join(names, ", "))
}

// noProfileSelectedWarning builds FR-002 step 5's advisory: the warning
// names the file and that no profile was selected, so the operator knows
// the empty fail-closed allowlist is the chain's deliberate outcome rather
// than a lost configuration. The available profile names are included —
// sorted, like the unknown-profile error, so the message is deterministic
// across map iteration order — because they are the operator's next
// --profile value; a file declaring no profiles says so instead.
func noProfileSelectedWarning(path string, profiles map[string][]string) string {
	names := sortedProfileNames(profiles)
	if len(names) == 0 {
		return fmt.Sprintf("no --profile selected and access config %q declares no profiles; serving an empty fail-closed allowlist", path)
	}
	return fmt.Sprintf("no --profile selected for access config %q; serving an empty fail-closed allowlist (available profiles: %s)", path, strings.Join(names, ", "))
}

// sortedProfileNames returns the profile names the map declares in
// lexicographic order, excluding the reserved LegacyProfileKey sentinel:
// the sentinel is the loader's legacy-shape marker, not a profile an
// operator can select, and the sorted order keeps warnings and errors
// deterministic across map iteration order (mirroring parseProfiles).
func sortedProfileNames(profiles map[string][]string) []string {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		if name == LegacyProfileKey {
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// parseAllowlistFlag splits the --allowlist flag's comma-separated
// conversation IDs and validates every entry against the same
// rawrecord-safe charset the access-config loader and the store's View
// enforce. Entries are validated exactly as written — no whitespace
// trimming, mirroring the file loader's rule — so a space-padded or empty
// segment (a doubled or trailing comma) fails with an error naming the
// entry, its index, and the flag it came from (FR-003) rather than
// silently guessing what the operator meant. An explicitly empty allowlist
// is declared by omitting the flag, never by an empty entry.
func parseAllowlistFlag(flag string) ([]string, error) {
	ids := strings.Split(flag, ",")
	for i, id := range ids {
		if !conversationIDPattern.MatchString(id) {
			return nil, fmt.Errorf("parse --allowlist flag: entry %d %q does not match %s", i, id, conversationIDCharset)
		}
	}
	return ids, nil
}

// resolveDatabasePath resolves the database path New will open (mcp-server
// FR-001) and returns the symlink-resolved path to open plus the
// canonicalized requested path for error provenance. The checks run in the
// spec's order:
//
//  1. Canonicalize — filepath.Clean on the --db flag path, or
//     filepath.Join onto the expanded DataDir for the derived
//     <DataDir>/slack.db path.
//  2. Reject any ".." segment that survives canonicalization, before
//     anything touches the filesystem (FR-001's traversal scenario).
//  3. Refuse an absent database with the path named.
//  4. Resolve symlinks (filepath.EvalSymlinks): an unresolvable symlink
//     fails naming the requested path.
//  5. Require the RESOLVED path to be a regular file — directories,
//     devices, and fifos are refused naming requested and resolved paths.
//  6. When the path was derived from DataDir (not set by --db), require
//     the resolved path to remain inside the resolved DataDir: a symlink
//     escape fails naming both paths. An explicit --db path is exempt from
//     this boundary and gets every other check.
//
// New opens the RESOLVED path — the exact path these checks validated — so
// no symlink swap between validation and open can redirect the store to an
// unvalidated target, and the store's own WAL-sidecar checks run against
// the sidecars that actually sit next to the database file.
func resolveDatabasePath(opts Options) (resolved, canonical string, err error) {
	dataDir, err := expandHome(opts.Config.DataDir)
	if err != nil {
		return "", "", err
	}

	canonical, derived, err := canonicalDatabasePath(opts.DBPath, dataDir)
	if err != nil {
		return "", "", err
	}

	resolved, err = resolveRegularDatabaseFile(canonical)
	if err != nil {
		return "", "", err
	}

	if derived {
		if err := requireInsideDataDir(dataDir, canonical, resolved); err != nil {
			return "", "", err
		}
	}

	return resolved, canonical, nil
}

// canonicalDatabasePath is steps 1 and 2 of resolveDatabasePath: the
// canonical database path from the --db flag (home-expanded) or, without
// one, <dataDir>/slack.db, with derived reporting the latter. A ".."
// segment that survives canonicalization is refused before anything
// touches the filesystem.
func canonicalDatabasePath(dbPath, dataDir string) (canonical string, derived bool, err error) {
	if dbPath != "" {
		dbFlag, err := expandHome(dbPath)
		if err != nil {
			return "", false, err
		}
		canonical = filepath.Clean(dbFlag)
	} else {
		if dataDir == "" {
			return "", false, errors.New("resolve database path: no --db flag and server.dataDir is empty; configure server.dataDir or pass --db")
		}
		canonical = filepath.Clean(filepath.Join(dataDir, databaseFileName))
		derived = true
	}

	if containsDotDot(canonical) {
		return "", false, fmt.Errorf("resolve database path: database path %q contains a \"..\" segment after canonicalization", canonical)
	}
	return canonical, derived, nil
}

// resolveRegularDatabaseFile is steps 3 to 5 of resolveDatabasePath: it
// refuses an absent database, resolves symlinks, and requires the
// resolved path to be a regular file, returning that resolved path.
func resolveRegularDatabaseFile(canonical string) (string, error) {
	if _, statErr := os.Stat(canonical); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return "", fmt.Errorf("database not found at %s: run get-out build to create it", canonical)
		}
		return "", fmt.Errorf("open database %s: stat: %w", canonical, statErr)
	}

	resolved, evalErr := filepath.EvalSymlinks(canonical)
	if evalErr != nil {
		return "", fmt.Errorf("open database: resolve symlinks in database path %q: %w", canonical, evalErr)
	}

	info, statErr := os.Stat(resolved)
	if statErr != nil {
		return "", fmt.Errorf("open database %s: stat resolved path: %w", resolved, statErr)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("open database: resolved database path %s (requested %q) is not a regular file", resolved, canonical)
	}
	return resolved, nil
}

// requireInsideDataDir is step 6 of resolveDatabasePath: a path derived
// from dataDir must still sit inside the resolved data directory after
// symlink resolution.
func requireInsideDataDir(dataDir, canonical, resolved string) error {
	resolvedDataDir, evalErr := filepath.EvalSymlinks(dataDir)
	if evalErr != nil {
		return fmt.Errorf("open database: resolve symlinks in data directory %q: %w", dataDir, evalErr)
	}
	// A lexically-inside derived path can only leave the directory
	// through symlink resolution, and filepath.Rel reports outside
	// as a leading ".."; any Rel failure is treated the same way,
	// fail closed, rather than adjudicated.
	rel, relErr := filepath.Rel(resolvedDataDir, resolved)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("open database: database path %q resolves to %s, outside the resolved data directory %s", canonical, resolved, resolvedDataDir)
	}
	return nil
}

// containsDotDot reports whether path still carries a ".." path element
// after canonicalization — one that therefore still escapes its base
// directory. It mirrors the store's cleanStorePath split so the two guards
// cannot disagree about what a traversal is (SC-004).
func containsDotDot(path string) bool {
	for _, element := range strings.Split(path, string(filepath.Separator)) {
		if element == ".." {
			return true
		}
	}
	return false
}

// expandHome expands a leading "~" — a bare tilde or a "~/" prefix — to
// the user's home directory. CC-FR-001 stores the settings defaults
// (server.dataDir "~/.get-out/data", server.mcpAccessConfig
// "~/.get-out/mcp-profiles.json" in settings.json.example) unexpanded, and
// this package is their use site: New expands DataDir before resolving it,
// and LoadAccessConfig expands MCPAccessConfig as the first step of the
// mcp-server-FR-001 path discipline mcp-server-FR-008 requires. The --db
// flag gets the same expansion because agents launch the server from MCP
// configs whose argument arrays never pass through a shell — a literal
// "~/..." in an MCP config arrives exactly as written. Only the leading
// form expands: a "~user" path or a "~" later in the path is an ordinary
// name, and other users' homes are the shell's business, not the server's.
func expandHome(path string) (string, error) {
	if path == "" || (path != "~" && !strings.HasPrefix(path, "~/")) {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory to expand %q: %w", path, err)
	}
	if path == "~" {
		return home, nil
	}
	return filepath.Join(home, path[2:]), nil
}
