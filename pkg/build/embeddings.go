package build

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// The embedding pass of spec 009's optional semantic search (plan key
// decision 3): an orchestrator between the rebuild pipeline and the vector
// store. It batches messages' sanitized redacted text through an injected
// Embedder, checks every returned vector's dimensionality, and stores the
// survivors through the injected store.EmbeddingsStore — one PutBatch
// transaction per successful embed call, never inside the messages
// transaction the caller commits first (009 contracts/embeddings.md,
// Writer). The pass is optional machinery for an optional feature: an
// embedding failure — Ollama unreachable, an error after the client's own
// retries, a dimension mismatch, a store-write failure — is recorded on
// the result and warned about, never returned as an error, so no build
// exits non-zero because of it (009 FR-006). The only errors EmbedMessages
// returns are programming ones: a nil dependency, an empty model, a
// non-positive dimensionality, an empty message id.
const (
	// defaultEmbeddingBatchSize is the texts-per-embed-call batch size the
	// pass uses when EmbedMessagesOptions.BatchSize is unset: 16, the same
	// default EmbeddingsConfig applies to its batchSize field (009
	// data-model §3), so the orchestrator and the configuration agree on
	// what an unconfigured batch means. Large enough that a normal archive
	// builds with few HTTP calls, small enough that one batch's retry
	// window bounds a failed pass.
	defaultEmbeddingBatchSize = 16
)

// Embedder turns batches of sanitized text into embedding vectors (009
// FR-012). The production implementation is pkg/ollama's client once its
// /api/embed surface lands (task T006): the method set here is exactly that
// contract's EmbedBatch, so the client satisfies the interface without an
// adapter. The seam exists so the orchestrator is testable against a fake
// (deterministic vectors, injected failures) and so a future embedding
// backend could replace Ollama without touching the pass.
type Embedder interface {
	// EmbedBatch returns one vector per input, in input order, each of the
	// configured dimensionality. Inputs arrive already sanitized and
	// non-empty (the orchestrator skips contentless text before batching),
	// so an implementation MUST NOT receive an input its own contract
	// would reject. Transient failures — endpoint unreachable, 5xx, 429,
	// network errors — are the implementation's to retry under its own
	// bounded policy before returning; the orchestrator treats any
	// returned error as final for the batch. Returned errors MUST NOT
	// include input text — model name, dimensions, status, and counts only
	// — because they flow into warnings and the build-state sidecar, which
	// 009 FR-006 keeps free of Slack content.
	EmbedBatch(ctx context.Context, inputs []string) ([][]float32, error)
}

// EmbedMessage is one message an embedding pass attempts: the internal key
// the vectors store under, with the message's redacted text. The full and
// incremental wiring derives both from what it just stored — the id is
// messages.id in decimal text form (the same key shape
// store.EmbeddingsStore's Put, PutBatch, Delete, and Get take), resolved
// from the record's (conversation_id, ts), and the text is the record's
// post-redaction Text (nil text dereferences to empty, which the pass
// skips as contentless). The backfill scan (task T031) produces the same
// pairs directly from its messages LEFT JOIN message_embeddings query, so
// every caller of EmbedMessages speaks one currency.
type EmbedMessage struct {
	// ID is the message's key in the embeddings store: messages.id in
	// decimal text form. It MUST be non-empty; an empty id is a wiring bug
	// and fails the pass before any embedding runs.
	ID string

	// Text is the message's redacted text, pre-sanitization. The pass
	// applies the injected sanitize function (FR-013); a text that carries
	// no content after trimming and sanitizing produces no vector and is
	// never returned as a semantic hit (009 spec edge case).
	Text string
}

// EmbedMessagesOptions configures one embedding pass (AP-001). The two
// dependencies the spec names — the embedder and the embeddings store —
// are injected here, as is the sanitize function, so the pass owns policy
// (batching, skipping, dimension checks, degradation) and never the
// mechanics of any one backend.
type EmbedMessagesOptions struct {
	// Embedder produces vectors for sanitized text batches. Nil is a
	// programming error and fails the pass before any embedding runs.
	Embedder Embedder

	// Store persists the vectors the pass produces. Nil is a programming
	// error and fails the pass before any embedding runs. The store's own
	// guarded dimensionality must agree with Dimensions — PutBatch enforces
	// that agreement as a second line of defense — and its writes run in
	// their own transactions, never the caller's messages transaction.
	Store store.EmbeddingsStore

	// Messages are the messages to attempt, in the caller's order. Order is
	// preserved into batches but shapes nothing observable: each vector
	// depends only on its own text, and the store upserts by id. A nil or
	// empty slice is a valid pass that embeds nothing and reports complete.
	Messages []EmbedMessage

	// Model is the embedding model name, stored beside every vector as
	// provenance and named in every warning. It MUST be non-empty; the
	// caller records it as BuildState.EmbeddingsModel so a later config
	// change is detectable as a full re-embed trigger.
	Model string

	// Dimensions is the vector dimensionality every returned vector MUST
	// carry. A vector of any other length fails its batch whole — no
	// truncation, no padding (009 research §9) — and the pass records the
	// mismatch. It MUST be positive.
	Dimensions int

	// BatchSize is the maximum number of sanitized texts per Embedder
	// call. Zero or negative selects defaultEmbeddingBatchSize; the
	// configuration's own bounds (1..128 per 009 data-model §3) are
	// enforced upstream at EmbeddingsConfig validation, not here.
	BatchSize int

	// Sanitize normalizes one message's redacted text into the form the
	// embedder receives (009 FR-013). The shared pkg/sanitize package —
	// the single normalization authority for embedding input and display
	// input, extracted from pkg/mcpserver per spec-review iteration-2
	// finding 5 — plugs in here (task T014); the seam is a function, not
	// an import, because pkg/build must never depend on pkg/mcpserver's
	// presentation layer. Nil is a programming error: the pass must not
	// silently embed unsanitized text.
	Sanitize func(string) string

	// Warn receives the pass's warning lines — the one degradation warning
	// a failed batch emits. When nil, os.Stderr applies, matching every
	// other Warn seam in this package.
	Warn io.Writer

	// heartbeat, when non-nil, renews the build lock around the pass's
	// batches (009 FR-003): beaten once per completed batch, checked
	// before each batch is issued, and stopped on its first failure.
	// Only runEmbeddingPass sets it — from EmbeddingsOptions.RenewLock —
	// so EmbedMessages' public contract is unchanged for every other
	// caller; a nil heartbeat no-ops at each check. It is unexported
	// because the heartbeat is the build modes' wiring, not the
	// orchestrator's contract.
	heartbeat *embeddingHeartbeat
}

// EmbedMessagesResult reports one embedding pass's outcome. The counts and
// the incomplete flag are the caller's currency for the build-state
// sidecar (009 data-model §4): EmbeddingsIncomplete and EmbeddingsError
// come from Incomplete and Error verbatim, and the model and dimensions
// recorded beside them are the values the caller configured.
type EmbedMessagesResult struct {
	// Embedded is the number of messages whose vectors were stored — every
	// batch that committed, including re-embeds of previously stored ids
	// (the store upserts, last-write-wins).
	Embedded int

	// Skipped is the number of messages that carried no content after
	// trimming and sanitizing — empty Slack text, fully redacted text — and
	// so produced no vector. A skipped message is never returned as a
	// semantic hit (009 spec edge case) and is not incomplete: it needs no
	// backfill, because it will never have a vector.
	Skipped int

	// Incomplete reports that at least one batch failed — embed error,
	// dimension mismatch, or store-write failure — and its messages (and
	// every message after them in this pass) are left unembedded. The
	// caller records it as BuildState.EmbeddingsIncomplete so the next
	// incremental build's backfill scan re-attempts exactly the
	// unembedded: a transient failure never forces a full backfill (009
	// FR-012, spec-review iteration-2 finding 12).
	Incomplete bool

	// Error is the content-free cause accompanying Incomplete — the error
	// condition only, with model, dimensions, and counts, never Slack
	// content (009 FR-006). Empty when the pass completed.
	Error string
}

// EmbedMessages runs one embedding pass: it sanitizes each message's
// redacted text, skips the contentless, batches the rest through the
// injected Embedder, checks every returned vector's dimensionality, and
// stores the survivors through the injected store.EmbeddingsStore — one
// PutBatch per successful embed call, so vectors from earlier batches
// persist when a later one fails (009 plan key decision 3).
//
// Input formation mirrors the query path so document and query vectors
// compare in one normalized space (009 FR-013): the text is trimmed (the
// query path's validation trim, 009 data-model §5), then sanitized through
// the injected function (the shared pkg/sanitize authority), then checked
// for content. A text that is empty or whitespace-only after that sequence
// is skipped — counted, no vector — which also guarantees the embedder
// never receives an input its own trim-then-reject contract would fail,
// so one contentless message can never poison its whole batch.
//
// A batch that fails — the embedder erroring after its own retries, the
// client returning wrong-count or wrong-dimensionality vectors, or the
// store rejecting the write — stores nothing: vectors reach PutBatch only
// after the whole batch validates, and the store's own transaction is
// all-or-nothing. The failure is warned about once, naming the model,
// dimensions, and content-free cause, and recorded on the result
// (Incomplete, Error); EmbedMessages never returns it as an error, so the
// build cannot fail because Ollama is down (009 FR-006). The pass then
// stops at that first failed batch: every message it did not embed — the
// failed batch's and every later one's — stays unembedded, and the next
// incremental build's backfill scan (messages LEFT JOIN
// message_embeddings) re-attempts exactly that unembedded set, never a
// forced full re-embed of already-stored vectors (009 FR-012,
// spec-review iteration-2 finding 12). Stopping also bounds a dead or hung
// Ollama to one batch's retry window instead of one per remaining batch —
// the worst-case batch FR-003 prices at roughly four and a half minutes —
// which is what keeps the debounced 30-second trigger viable.
//
// ctx is honored through the embedder and the store at each call; a
// canceled context surfaces as an embedder error and takes the same
// graceful path — warned, incomplete, no vectors — so a watch shutdown
// mid-pass leaves the next iteration to re-attempt.
//
// A wired heartbeat (runEmbeddingPass, from EmbeddingsOptions.RenewLock —
// 009 FR-003) renews the build lock after every completed batch and checks
// it before each one is issued: the heartbeat's first renewal failure
// stops the pass exactly like a failed batch — no further vectors, the
// unembedded left for the next build's backfill — with runEmbeddingPass
// recording the cause on the result.
//
// The returned error is reserved for programming mistakes a caller must
// fix, not conditions an operator must tolerate: a nil embedder, store, or
// sanitize function, an empty model, a non-positive dimensionality, or a
// message with an empty id all fail before any embedding runs, exactly as
// Full's option validation fails before any database work. A pass over
// zero messages is valid and reports complete.
func EmbedMessages(ctx context.Context, opts EmbedMessagesOptions) (*EmbedMessagesResult, error) {
	if err := validateEmbedMessagesOptions(opts); err != nil {
		return nil, err
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = defaultEmbeddingBatchSize
	}
	warnOut := opts.Warn
	if warnOut == nil {
		warnOut = os.Stderr
	}
	warn := newBuildWarner(warnOut)

	result := &EmbedMessagesResult{}
	var batchIDs, batchTexts []string
	for _, msg := range opts.Messages {
		// Trim, then sanitize, then check for content — the query path's
		// order (FR-013 parity). The content check tests the trimmed form
		// so a sanitize output of pure whitespace (possible only when
		// blocklisted codepoints surrounded surviving spaces) is skipped
		// rather than sent to an embedder that would reject it.
		text := opts.Sanitize(strings.TrimSpace(msg.Text))
		if strings.TrimSpace(text) == "" {
			result.Skipped++
			continue
		}
		batchIDs = append(batchIDs, msg.ID)
		batchTexts = append(batchTexts, text)
		if len(batchIDs) < batchSize {
			continue
		}
		// A renewal failure the heartbeat's ticker already observed
		// cancels the batch before it is issued: no further vectors
		// (FR-003). The cause is recorded by runEmbeddingPass once the
		// pass unwinds.
		if opts.heartbeat.failed() != nil {
			return result, nil
		}
		if embedAndStoreBatch(ctx, opts, warn, batchIDs, batchTexts, result) {
			return result, nil
		}
		// The batch's vectors just committed, so the heartbeat beats now
		// — FR-003's per-completed-batch renewal. Its first failure stops
		// the pass; the caller records the cause.
		if opts.heartbeat.beat() != nil {
			return result, nil
		}
		// Fresh slices per batch: the embedder and store interfaces make
		// no no-retention promise, so the pass never reuses a backing
		// array it has handed across a seam.
		batchIDs, batchTexts = nil, nil
	}
	// The trailing partial batch flushes with the same semantics — gated
	// on the heartbeat like every issued batch, and beaten after its
	// commit as the pass's last renewal; a failure is recorded on the
	// result, and there is nothing left to stop.
	if opts.heartbeat.failed() == nil {
		_ = embedAndStoreBatch(ctx, opts, warn, batchIDs, batchTexts, result)
		_ = opts.heartbeat.beat()
	}
	return result, nil
}

// validateEmbedMessagesOptions checks the pass's programming-level
// preconditions: the three injected dependencies are present, the model is
// named, the dimensionality is positive, and every message carries the
// store key its vector needs. These fail the pass before any embedding
// runs — a wiring bug must not leave a half-embedded pass behind — and are
// the only conditions EmbedMessages errors on; everything an operator
// could hit at runtime degrades through the result instead (FR-006).
func validateEmbedMessagesOptions(opts EmbedMessagesOptions) error {
	if opts.Embedder == nil {
		return errors.New("embed messages: embedder is nil")
	}
	if opts.Store == nil {
		return errors.New("embed messages: embeddings store is nil")
	}
	if opts.Sanitize == nil {
		return errors.New("embed messages: sanitize function is nil")
	}
	if opts.Model == "" {
		return errors.New("embed messages: model is empty")
	}
	if opts.Dimensions < 1 {
		return fmt.Errorf("embed messages: dimensions %d must be positive", opts.Dimensions)
	}
	for i, msg := range opts.Messages {
		if msg.ID == "" {
			return fmt.Errorf("embed messages: message %d has an empty id", i)
		}
	}
	return nil
}

// embedAndStoreBatch embeds one full batch of sanitized texts and stores
// its vectors, reporting whether the pass must stop. The sequence is
// fail-whole: the embedder call, the returned-count check, the
// per-vector dimension check, and the PutBatch write each guard the batch
// as a unit, and any failure leaves the batch's messages unembedded — no
// partial vectors, no truncation or padding of a wrong-dimensionality
// vector (009 research §9). The dimension check is the orchestrator's
// defense in depth on top of the client's own: a model that silently
// changed dimensionality can never mix dimensionalities into one store.
// A store that rejects the batch — its guarded dimensionality disagreeing,
// or any database failure — takes the same graceful path as an embedder
// failure. stop=true means the caller must not issue further batches; the
// result and the warning already carry the failure.
func embedAndStoreBatch(
	ctx context.Context,
	opts EmbedMessagesOptions,
	warn *log.Logger,
	ids, texts []string,
	result *EmbedMessagesResult,
) (stop bool) {
	if len(ids) == 0 {
		return false
	}
	vecs, err := opts.Embedder.EmbedBatch(ctx, texts)
	if err != nil {
		failEmbeddingBatch(warn, result, opts, len(ids), fmt.Sprintf("embed batch: %v", err))
		return true
	}
	if len(vecs) != len(texts) {
		failEmbeddingBatch(warn, result, opts, len(ids),
			fmt.Sprintf("embedder returned %d vectors for %d inputs", len(vecs), len(texts)))
		return true
	}
	for i, vec := range vecs {
		if len(vec) != opts.Dimensions {
			failEmbeddingBatch(warn, result, opts, len(ids),
				fmt.Sprintf("vector %d has %d dimensions, want %d", i, len(vec), opts.Dimensions))
			return true
		}
	}
	if err := opts.Store.PutBatch(ctx, ids, vecs, opts.Model, opts.Dimensions); err != nil {
		failEmbeddingBatch(warn, result, opts, len(ids), fmt.Sprintf("store batch: %v", err))
		return true
	}
	result.Embedded += len(ids)
	return false
}

// failEmbeddingBatch records one batch's graceful failure on the result and
// emits the pass's degradation warning. The warning and the recorded cause
// carry the error condition only — model, dimensions, batch size, and the
// content-free error text the embedder or store produced — never message
// text, per 009 FR-006's no-content rule; the embedder contract holds its
// errors to the same standard. The failed batch's messages stay
// unembedded by construction (the caller stores nothing for it), which is
// what lets the next build's backfill scan re-attempt exactly the
// unembedded set instead of a full backfill.
func failEmbeddingBatch(
	warn *log.Logger,
	result *EmbedMessagesResult,
	opts EmbedMessagesOptions,
	messages int,
	cause string,
) {
	result.Incomplete = true
	result.Error = cause
	warn.Warn("embeddings: batch failed; its messages are left unembedded for the next build to re-attempt",
		"model", opts.Model,
		"dimensions", opts.Dimensions,
		"messages", messages,
		"error", cause)
}

// The build wiring (009 tasks T011/T012): the options a build carries, the
// per-day-file resolution both build modes share, and the sidecar stamps
// that persist a pass's outcome. Everything above this line is the
// orchestrator; everything below is how Full and Incremental drive it.

// EmbeddingsOptions configures a build's optional embedding pass (009
// FR-002). A nil pointer — or a nil Embedder within one — means the
// feature is inert for that build: no vectors are written or pruned and
// the build-state sidecar records no embeddings state. The production
// wiring (internal/cli, task T013) derives it from settings.json's
// embeddings section; tests inject a fake embedder returning deterministic
// vectors.
type EmbeddingsOptions struct {
	// Embedder produces vectors for sanitized text batches (009 FR-012).
	// Nil disables the pass. The production implementation is
	// pkg/ollama's client, whose EmbedBatch is exactly this interface.
	Embedder Embedder

	// Model is the embedding model name, stored beside every vector and
	// recorded in the sidecar's completeness group. It MUST be non-empty
	// when the pass is enabled; the orchestrator enforces that as a
	// programming error.
	Model string

	// Dimensions is the vector dimensionality the pass enforces on every
	// returned vector and the embeddings store is constructed to guard.
	// It MUST be positive when the pass is enabled.
	Dimensions int

	// BatchSize is the maximum number of sanitized texts per embedder
	// call; zero or negative selects defaultEmbeddingBatchSize. The
	// configuration's own bounds (1..128) are enforced upstream at
	// EmbeddingsConfig validation, not here.
	BatchSize int

	// RenewLock renews the build lock while the pass runs — 009 FR-003's
	// heartbeat. The pass calls it after every completed batch and at
	// least every HeartbeatInterval while a batch is in flight, so a slow
	// embedder never outlives the lockTimeout a contending build waits.
	// Nil disables the heartbeat — the feature is off, or no held lock is
	// reachable — and the pass runs exactly as it did before T038. The
	// production value is a held Lock's Renew method, set by the three
	// lock-acquisition sites (the CLI's one-shot path, the watch
	// iteration, the debounced trigger); the first renewal failure stops
	// the pass from issuing further batches and records
	// embeddingsIncomplete with the cause.
	RenewLock func() error

	// HeartbeatInterval bounds how long a batch may be in flight before
	// the heartbeat's ticker renews the lock (009 FR-003: at least every
	// 30 seconds). Zero — the zero value — selects
	// defaultHeartbeatInterval. It is a TEST SEAM ONLY, never a
	// configuration surface: heartbeat tests inject milliseconds, while
	// operators tune build.lockTimeout, which pkg/config already floors
	// at twice the heartbeat interval when embeddings are enabled (T002).
	HeartbeatInterval time.Duration
}

// enabled reports whether a build should run an embedding pass under
// these options (009 FR-002's inert-when-disabled rule).
func (o *EmbeddingsOptions) enabled() bool {
	return o != nil && o.Embedder != nil
}

// embeddingDayFile is one day file an embedding pass covers (009 FR-005).
type embeddingDayFile struct {
	// rel is the day file's raw-root-relative path, Walk's OnFile key
	// form: {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl.
	rel string

	// current is the file's valid records — the changed-file diff basis.
	// Nil selects new-file semantics: every non-deleted row of the
	// conversation's day bucket is embedded and nothing is pruned,
	// because a file the archive did not carry before asserts nothing
	// about rows older files left behind (the additive-log rule,
	// research §6). Non-nil selects changed-file semantics: rows whose
	// ts the file still carries are re-embedded, and rows it no longer
	// carries are pruned — US4's rewritten-file scenario.
	current []rawrecord.MessageRecord

	// prior is the changed file's bucket rows as they stood before this
	// build's apply, keyed by ts — the per-message diff basis of the
	// no-re-embed rule (009 FR-005, US4 scenario 1: one new message in a
	// rewritten file embeds exactly that message). A row whose prior
	// exists, is not tombstoned, and still carries the same text skips
	// the embed call when its vector is present — the read-back Get that
	// verifies presence, not the fingerprint, is the authority, because a
	// structurally failed pass can commit a file's messages without ever
	// writing its vectors. Nil (new files, or a build that captured no
	// priors) disables the skip: every carried row embeds.
	prior map[string]store.StoredMessage
}

// runEmbeddingPass runs one build's embedding pass over the given day
// files (009 FR-002, FR-005). Each file's embedding inputs are resolved
// back from the store the build just wrote — PutMessages assigns the
// rowid and settles the revision upsert, so the read-back, not the raw
// records, is the authority on both the id a vector keys under and the
// text it embeds. Prunes run per changed file before the pass; the embeds
// then flow through EmbedMessages once, batched and degraded per its
// contract. backfill is the caller-resolved repair work of the backfill
// scan (task T031) — the carried, vectorless rows of an incomplete prior
// pass — which joins the per-file work in one pass, deduplicated by id
// because a changed file's new rows appear in both. Under a wired
// RenewLock the pass heartbeats the build lock for its whole duration
// (009 FR-003): renewed after every completed batch and at least every
// HeartbeatInterval while a batch is in flight, with the first renewal
// failure stopping the batch stream and recording the cause on the
// result. The returned error is reserved for structural failures — a
// malformed day-file path, a failed read-back or prune — which fail the
// build before the sidecar advances; everything on the Ollama path
// degrades through the result (FR-006). A disabled pass returns (nil,
// nil): the caller records no embeddings state.
func runEmbeddingPass(ctx context.Context, st *store.Store, opts *EmbeddingsOptions, files []embeddingDayFile, backfill []EmbedMessage, warn io.Writer) (*EmbedMessagesResult, error) {
	if !opts.enabled() {
		return nil, nil
	}
	embedStore, err := store.NewBLOBEmbeddingsStore(st, opts.Dimensions)
	if err != nil {
		return nil, fmt.Errorf("embedding pass: %w", err)
	}
	// FR-003's heartbeat runs for the pass's whole duration — the per-file
	// prune and read-back phase included, not just the batch stream — and
	// is joined before the pass returns on every path, so no renewal
	// outlives it. A nil RenewLock starts nothing.
	heartbeat := startEmbeddingHeartbeat(opts.RenewLock, opts.HeartbeatInterval)
	defer heartbeat.stop()
	var messages []EmbedMessage
	for _, file := range files {
		embeds, err := embedDayFile(ctx, st, embedStore, file)
		if err != nil {
			return nil, err
		}
		messages = append(messages, embeds...)
	}
	if len(backfill) > 0 {
		// One batch stream, one degradation record: the backfill work
		// rides the same pass, and a duplicate id — a changed file's new
		// row the scan also sees, the scan reading the post-apply table
		// before any vector is written — embeds once.
		seen := make(map[string]struct{}, len(messages))
		for _, msg := range messages {
			seen[msg.ID] = struct{}{}
		}
		for _, msg := range backfill {
			if _, ok := seen[msg.ID]; ok {
				continue
			}
			seen[msg.ID] = struct{}{}
			messages = append(messages, msg)
		}
	}
	result, err := EmbedMessages(ctx, EmbedMessagesOptions{
		Embedder:   opts.Embedder,
		Store:      embedStore,
		Messages:   messages,
		Model:      opts.Model,
		Dimensions: opts.Dimensions,
		BatchSize:  opts.BatchSize,
		Sanitize:   sanitize.Sanitize,
		Warn:       warn,
		heartbeat:  heartbeat,
	})
	if err != nil {
		return result, err
	}
	// Join the ticker before reading the failure slot: no beat can land
	// after the join, so this is the pass's final word on the heartbeat —
	// including a failure the ticker observed after the last batch beat,
	// which still marks the pass incomplete (FR-003).
	heartbeat.stop()
	if cause := heartbeat.failed(); cause != nil {
		warnOut := warn
		if warnOut == nil {
			warnOut = os.Stderr
		}
		failEmbeddingHeartbeat(newBuildWarner(warnOut), result, cause)
	}
	return result, nil
}

// embeddingHeartbeat is one embedding pass's build-lock renewal (009
// FR-003): the pass beats after every completed batch, and a ticker
// goroutine beats at least every interval while a batch is in flight, so
// the held lock's liveness content never goes stale past the lockTimeout a
// contending build waits. The first renewal failure — observed by the
// ticker or by a batch beat, whoever gets there first — is recorded once
// and returned by every later observation, which is what cancels the
// pass: EmbedMessages stops issuing batches and runEmbeddingPass records
// the cause on the result as embeddingsIncomplete. All state is
// mutex-guarded because the ticker goroutine and the pass goroutine race;
// the race detector MUST stay clean (TC-005).
type embeddingHeartbeat struct {
	// renew renews the build lock. Never nil on a started heartbeat.
	renew func() error

	// interval is the resolved ticker interval: HeartbeatInterval when
	// positive, else defaultHeartbeatInterval — time.NewTicker panics on
	// a non-positive interval, and the options' zero value means
	// "default", matching every other duration seam in this package.
	interval time.Duration

	// mu guards err across the racing beat callers.
	mu sync.Mutex

	// err is the first renewal failure; nil until one occurs.
	err error

	// stopOnce makes stop idempotent; stopCh ends the ticker goroutine,
	// and doneCh closes once it has exited, so stop joins it.
	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// startEmbeddingHeartbeat starts the heartbeat a pass runs under (009
// FR-003). A nil renew — the feature is off, or no held lock is reachable
// — starts nothing and returns a nil heartbeat whose methods are no-ops,
// so a heartbeat-less pass pays nothing. A non-positive interval resolves
// to defaultHeartbeatInterval.
func startEmbeddingHeartbeat(renew func() error, interval time.Duration) *embeddingHeartbeat {
	if renew == nil {
		return nil
	}
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}
	h := &embeddingHeartbeat{
		renew:    renew,
		interval: interval,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go h.run()
	return h
}

// beat renews the lock now — FR-003's per-completed-batch renewal — and
// reports the heartbeat's failure: its own renewal error, or the first
// one the ticker goroutine already recorded. A beat after a recorded
// failure renews nothing and returns that failure, so the pass stops
// issuing batches. A nil heartbeat beats as healthy.
func (h *embeddingHeartbeat) beat() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return h.err
	}
	if err := h.renew(); err != nil {
		h.err = err
	}
	return h.err
}

// failed reports the heartbeat's first renewal failure, nil when it is
// healthy or absent. It is the pass's pre-issue check: a failure the
// ticker observed mid-batch cancels the next batch before it is issued.
func (h *embeddingHeartbeat) failed() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}

// stop halts the ticker goroutine and waits for it to exit, so no renewal
// outlives the pass (no goroutine leaks) and a post-stop failed read is
// the pass's final word. Idempotent and nil-safe.
func (h *embeddingHeartbeat) stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() { close(h.stopCh) })
	<-h.doneCh
}

// run is the ticker goroutine: renew every interval until stop, exiting at
// the first renewal failure — the heartbeat is dead from that point, which
// every later observation reports.
func (h *embeddingHeartbeat) run() {
	defer close(h.doneCh)
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stopCh:
			return
		case <-ticker.C:
			if h.beat() != nil {
				return
			}
		}
	}
}

// failEmbeddingHeartbeat records the heartbeat's first renewal failure on
// the pass's result (009 FR-003): the pass stopped issuing embedding
// batches — no further vectors were written — while the non-embedding
// tables, which commit before and outside the pass, completed untouched.
// The recorded cause is content-free (FR-006) and names both the renewal
// failure and the lock — Lock.Renew wraps its errors with the lock path —
// and it flows to the build-state sidecar through the same
// EmbeddingsIncomplete/EmbeddingsError group every other embedding
// degradation uses, so the next build's backfill scan re-attempts exactly
// the unembedded.
func failEmbeddingHeartbeat(warn *log.Logger, result *EmbedMessagesResult, cause error) {
	result.Incomplete = true
	result.Error = cause.Error()
	warn.Warn("embeddings: build lock renewal failed; remaining messages are left unembedded for the next build to re-attempt",
		"error", result.Error)
}

// embedDayFile resolves one day file's embedding work: the stored rows of
// the file's conversation-and-day bucket, pruned and selected per the
// file's plan semantics, as EmbedMessages inputs. The day-file layout
// guarantees one file per team, conversation, and day, and the store's
// (conversation_id, ts) uniqueness carries the same global-id assumption,
// so the bucket's rows are exactly this file's writes plus stale rows from
// older versions of it. Deleted rows are never embedded, and a deleted
// row's vector is pruned: the full rebuild never embeds a tombstoned row,
// so the changed file that carries the tombstone must not leave its live
// revision's vector searchable behind it (009 FR-016's parity). Under
// changed-file semantics a row whose prior revision still holds the same
// live text is embedded only when its vector is absent — the no-re-embed
// rule. A prune failure fails the build (a structural store-write
// failure, not an Ollama condition), leaving the sidecar at its pre-build
// state so the next build re-detects the changed file and re-attempts.
func embedDayFile(ctx context.Context, st *store.Store, embedStore store.EmbeddingsStore, file embeddingDayFile) ([]EmbedMessage, error) {
	conversation, day, err := dayFileScope(file.rel)
	if err != nil {
		return nil, fmt.Errorf("embedding pass: %w", err)
	}
	rows, err := st.MessagesInDay(conversation, day)
	if err != nil {
		return nil, fmt.Errorf("embedding pass: %s: %w", file.rel, err)
	}
	var keys map[string]struct{}
	if file.current != nil {
		keys = make(map[string]struct{}, len(file.current))
		for _, record := range file.current {
			keys[record.TS] = struct{}{}
		}
	}
	var embeds []EmbedMessage
	for _, row := range rows {
		id := strconv.FormatInt(row.ID, 10)
		if keys != nil {
			if _, carried := keys[row.TS]; !carried {
				// The rewritten file no longer carries this message, so
				// its vector must not remain searchable (009 FR-005,
				// US4 scenario 2).
				if err := embedStore.Delete(ctx, id); err != nil {
					return nil, fmt.Errorf("embedding pass: prune %s: %w", file.rel, err)
				}
				continue
			}
		}
		if row.Deleted {
			// A tombstoned row keeps no vector: the full rebuild embeds
			// nothing for one (FR-016 parity), so the changed file that
			// carries the tombstone deletes the vector its live
			// revision left behind.
			if err := embedStore.Delete(ctx, id); err != nil {
				return nil, fmt.Errorf("embedding pass: prune tombstone %s: %w", file.rel, err)
			}
			continue
		}
		if prior, ok := file.prior[row.TS]; ok && prior.Text == row.Text && !prior.Deleted {
			// The file still carries this message with the text it had
			// before the apply — the no-re-embed rule's fast path (US4
			// scenario 1). Presence is verified, not assumed: a pass
			// that failed structurally between its apply and the
			// sidecar write can leave a row vectored in messages but
			// not in message_embeddings.
			_, _, _, getErr := embedStore.Get(ctx, id)
			if getErr == nil {
				continue
			}
			if !errors.Is(getErr, sql.ErrNoRows) {
				return nil, fmt.Errorf("embedding pass: verify %s message %s: %w", file.rel, id, getErr)
			}
			// The vector is absent, so the row re-attempts below.
		}
		embeds = append(embeds, EmbedMessage{ID: id, Text: row.Text})
	}
	return embeds, nil
}

// dayFileScope splits a raw-root-relative day-file path into its
// conversation id and UTC calendar day:
// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl → conversation, yyyy-mm-dd.
// The path components are the authority on bucketing — not any record's
// ts — matching the layout the walker and rawrecord.RecordPath pin, and
// the day validates as DateOnly so a malformed component fails before any
// query runs.
func dayFileScope(rel string) (conversation, day string, err error) {
	parts := strings.Split(rel, "/")
	if len(parts) != 5 || !strings.HasSuffix(parts[4], ".jsonl") {
		return "", "", fmt.Errorf("day file path %q is not {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl", rel)
	}
	conversation = parts[1]
	day = parts[2] + "-" + parts[3] + "-" + strings.TrimSuffix(parts[4], ".jsonl")
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return "", "", fmt.Errorf("day file path %q: parse day %q as %s: %w", rel, day, time.DateOnly, err)
	}
	return conversation, day, nil
}

// applyEmbeddingsState stamps sidecar's embeddings completeness group from
// one pass's outcome (009 data-model §4): the model, dimensions, and
// normalization marker the pass ran under, and the incomplete flag and
// content-free cause the result carries. The group is all-or-nothing — a
// pass that ran records every field — so a build with embeddings enabled
// always leaves the sidecar describing its embedding state. now is the
// completion time the caller stamps; the sidecar's own Now seam governs
// last_build_at independently.
func applyEmbeddingsState(sidecar *WriteBuildStateOptions, emb *EmbeddingsOptions, result *EmbedMessagesResult, now time.Time) {
	sidecar.EmbeddingsModel = emb.Model
	sidecar.EmbeddingsDimensions = emb.Dimensions
	sidecar.EmbeddingsNormalization = sanitize.Version
	if result != nil {
		sidecar.EmbeddingsIncomplete = result.Incomplete
		sidecar.EmbeddingsError = result.Error
	}
	sidecar.EmbeddingsUpdatedAt = &now
}

// carryEmbeddingsState copies prev's embeddings completeness group verbatim
// into sidecar — the no-change incremental path's rule (009 data-model
// §4): a build that applied nothing also re-embedded nothing, so the
// recorded embedding state still describes the store. A prev with no group
// (never embedded) carries nothing, keeping the zero group's omitempty
// sidecar shape.
func carryEmbeddingsState(sidecar *WriteBuildStateOptions, prev *BuildState) {
	if prev == nil {
		return
	}
	sidecar.EmbeddingsModel = prev.EmbeddingsModel
	sidecar.EmbeddingsDimensions = prev.EmbeddingsDimensions
	sidecar.EmbeddingsNormalization = prev.EmbeddingsNormalization
	sidecar.EmbeddingsIncomplete = prev.EmbeddingsIncomplete
	sidecar.EmbeddingsError = prev.EmbeddingsError
	sidecar.EmbeddingsUpdatedAt = prev.EmbeddingsUpdatedAt
}

// embeddingsDrifted reports whether the configured embedding pass and the
// sidecar's recorded embeddings group disagree — model, dimensions, or
// normalization marker (009 FR-013: the marker rides the same detection
// path as a model change). A full rebuild, not an incremental diff, is the
// only correct response: the stored vectors live in the wrong space, and
// every one of them must be re-derived under the new configuration. An
// empty recorded group is never drift — it is the never-embedded or
// pre-009 state the backfill scan covers (data-model §4: old sidecars
// decode as incomplete), and treating it as drift would turn every
// first-enabled build into a spurious rebuild.
func embeddingsDrifted(prev *BuildState, opts *EmbeddingsOptions) bool {
	if prev.EmbeddingsModel == "" {
		return false
	}
	return prev.EmbeddingsModel != opts.Model ||
		prev.EmbeddingsDimensions != opts.Dimensions ||
		prev.EmbeddingsNormalization != sanitize.Version
}

// markEmbeddingsIncomplete records the disabled-path wipe on the sidecar
// (009 FR-005, task T030): the changed day files' buckets lost their
// vectors, so the recorded group no longer describes the store and the
// next enabled build must re-embed them. The recorded model, dimensions,
// and normalization marker carry forward from prev — a later enabled
// build under the same configuration is therefore not drift, and its
// backfill scan re-attempts exactly the wiped rows — while the incomplete
// flag and a content-free cause mark the gap (009 FR-006). now is the
// stamping time, matching applyEmbeddingsState's seam.
func markEmbeddingsIncomplete(sidecar *WriteBuildStateOptions, prev *BuildState, now time.Time) {
	sidecar.EmbeddingsModel = prev.EmbeddingsModel
	sidecar.EmbeddingsDimensions = prev.EmbeddingsDimensions
	sidecar.EmbeddingsNormalization = prev.EmbeddingsNormalization
	sidecar.EmbeddingsIncomplete = true
	sidecar.EmbeddingsError = "embeddings disabled: changed day files' vectors pruned; an enabled build backfills them"
	sidecar.EmbeddingsUpdatedAt = &now
}

// capturePriorBuckets reads the changed day files' bucket rows before the
// build's apply rewrites them — US4 scenario 1's per-message diff basis,
// keyed by the file's relative path and then by row ts, so embedDayFile
// can skip embedding a row whose prior revision still carries the same
// live text. The capture happens only under an enabled embedding pass (a
// disabled build has no per-message diff to run) and before the apply,
// the only point where the pre-apply text is still the stored text. A
// read failure is structural and fails the build before any apply runs.
func capturePriorBuckets(st *store.Store, changed []string) (map[string]map[string]store.StoredMessage, error) {
	priors := make(map[string]map[string]store.StoredMessage, len(changed))
	for _, rel := range changed {
		conversation, day, err := dayFileScope(rel)
		if err != nil {
			return nil, err
		}
		rows, err := st.MessagesInDay(conversation, day)
		if err != nil {
			return nil, fmt.Errorf("capture prior rows for %s: %w", rel, err)
		}
		prior := make(map[string]store.StoredMessage, len(rows))
		for _, row := range rows {
			prior[row.TS] = row
		}
		priors[rel] = prior
	}
	return priors, nil
}

// backfillKey is the carried-set key of one live message: the natural key
// that identifies a message across the walk's records and the store's
// rows. The two capture sites — the walk's OnFile records and the scan's
// StoredMessage rows — MUST agree on the shape, which is why it is a
// function and not an inline expression at each site.
func backfillKey(conversationID, ts string) string {
	return conversationID + "\x00" + ts
}

// resolveBackfillWork returns the backfill scan's repair work (009 task
// T031, research §6): every live message row with no stored vector that a
// current day file still carries, as EmbedMessages inputs. The carried
// filter is what keeps the scan honest about removals: the messages table
// is additive, so a message a rewritten file dropped keeps its row — and,
// once its vector is pruned, looks exactly like failed backfill work —
// but no current file carries it, so it is not work, and re-embedding it
// would resurrect US4 scenario 2's removed vector. A backfill run is rare
// (a prior incomplete pass or a first-enabled build), so its memory — one
// carried-set entry per live message — is bounded by the embed work it
// exists to perform. The scan resolves through the same read-back
// authority the per-file pass uses, so the backfill embeds exactly the
// stored text. ctx is honored at statement execution.
func resolveBackfillWork(ctx context.Context, st *store.Store, opts *EmbeddingsOptions, carried map[string]struct{}) ([]EmbedMessage, error) {
	embedStore, err := store.NewBLOBEmbeddingsStore(st, opts.Dimensions)
	if err != nil {
		return nil, fmt.Errorf("embedding pass: %w", err)
	}
	rows, err := embedStore.UnembeddedMessages(ctx)
	if err != nil {
		return nil, fmt.Errorf("embedding pass: backfill scan: %w", err)
	}
	var work []EmbedMessage
	for _, row := range rows {
		if _, ok := carried[backfillKey(row.ConversationID, row.TS)]; !ok {
			continue
		}
		work = append(work, EmbedMessage{ID: strconv.FormatInt(row.ID, 10), Text: row.Text})
	}
	return work, nil
}

// pruneDisabledDayEmbeddings wipes every vector of the changed day files'
// conversation-and-day buckets (009 FR-005, task T030's disabled path):
// with embeddings disabled there is no configured dimensionality to diff
// through, and a rewritten file's edited or removed messages must not
// stay searchable through their stale vectors. The wipe is the whole
// bucket per changed file — new and changed alike, mirroring the enabled
// path's new-file embed-whole-bucket semantics — and it is conservative
// but exact: every row the file still carries re-embeds on the next
// enabled build through the backfill scan (the sidecar's group is marked
// incomplete for exactly that), and every row it dropped goes with it.
// Deleted day files are not wiped: the additive-log rule keeps their
// messages and vectors alike (research §6). A wipe failure is structural
// and fails the build before the sidecar advances. ctx is honored at
// statement execution.
func pruneDisabledDayEmbeddings(ctx context.Context, st *store.Store, changed []string) (int64, error) {
	var wiped int64
	for _, rel := range changed {
		conversation, day, err := dayFileScope(rel)
		if err != nil {
			return wiped, fmt.Errorf("embedding maintenance: %w", err)
		}
		n, err := st.DeleteEmbeddingsInDay(ctx, conversation, day)
		if err != nil {
			return wiped, fmt.Errorf("embedding maintenance: wipe %s: %w", rel, err)
		}
		wiped += n
	}
	return wiped, nil
}
