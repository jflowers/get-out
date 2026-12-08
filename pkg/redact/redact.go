package redact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
	"unicode/utf8"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// Classifier is the seam between redaction and classification: it accepts a
// batch of message texts and returns one sensitivity result per text. The
// redactor depends only on this interface — never on pkg/ollama directly —
// so production code adapts *ollama.Guardian with a thin adapter while
// tests inject a fake that returns redact, pass, and error outcomes
// without contacting the network. Keeping the seam a one-method interface
// owned by this package follows the Single Responsibility and Dependency
// Inversion principles, mirroring the ollama.Client injection style
// already used in pkg/slackapi (message-redaction design decision 1).
type Classifier interface {
	// Classify classifies texts and returns exactly one ClassifyResult per
	// input text, in input order, so callers map results back to their
	// texts by positional index. Implementations MUST propagate ctx to
	// every underlying call so timeout and cancellation are honored: a
	// cancelled or expired context MUST surface as an error (for example
	// context.Canceled or context.DeadlineExceeded), never as a silent
	// all-clean result. An empty texts slice returns an empty result slice.
	//
	// A non-nil error means classification failed — transport failure,
	// timeout, or a response parse failure that survived the
	// implementation's own retries — and the redactor fails closed,
	// returning no records. Error strings MUST NOT contain input text or
	// raw JSON — only counts, indices, and error types — because
	// RedactBatch wraps and surfaces them verbatim to its caller
	// (MR-FR-001 error sanitization). A result that flags texts as
	// sensitive because
	// of the classifier's err-on-caution fallback is a successful
	// classification, not an error: the redactor honors such results and
	// produces redacted records (message-redaction design decision 5).
	Classify(ctx context.Context, texts []string) ([]ClassifyResult, error)
}

// ClassifyResult is the classification outcome for one input text.
type ClassifyResult struct {
	// Sensitive reports whether the text was flagged as sensitive. When
	// true the redactor replaces the message's text with the
	// [REDACTED: <category>] placeholder and strips its raw object; when
	// false the record passes through unchanged.
	Sensitive bool

	// Categories lists the sensitivity categories that triggered the flag.
	// Every entry MUST be one of the ValidCategories values; the redactor
	// fails closed on any entry outside that set rather than recording an
	// invalid category (MR-FR-004). When Sensitive is true the first entry
	// names the placeholder's category and all entries are recorded in the
	// record's redaction block. The slice may be empty when a classifier
	// fail-safe flags a message without naming a category; the redactor
	// normalizes that case to rawrecord.CategoryNone. When Sensitive is
	// false, Categories carries no redaction meaning (a single-category
	// classifier commonly reports ["none"]).
	Categories []string

	// Classifier identifies the model that produced the result, for
	// example "granite3-guardian:8b". The redactor copies it into the
	// record's redaction block so every output record — redacted or not —
	// carries classification provenance.
	Classifier string
}

// defaultModel is the model identifier a Redactor records when no WithModel
// option overrides it: the Granite Guardian model this package wraps. It
// matches config.DefaultOllamaModel by value, deliberately without importing
// pkg/config — the redaction stage stays a standalone, config-free
// transformation, the same value-match-without-import pattern rawrecord
// uses for the category constants, so the two MUST be kept in sync by hand.
const defaultModel = "granite3-guardian:8b"

// Classification batch-tuning defaults (MR-FR-001). All three are internal
// constants with constructor overrides — WithChunkSize, WithClassifyTimeout,
// and WithMaxTextBytes — so tests exercise chunking, the wall clock, and
// truncation without waiting 10 minutes or building 64 KiB inputs.
const (
	// defaultChunkSize is the maximum number of texts sent to
	// Classifier.Classify per call. 100 keeps a 15-minute collection cycle
	// cheap on inexpensive hardware without exceeding Ollama timeouts or
	// context windows.
	defaultChunkSize = 100

	// defaultClassifyTimeout bounds the overall wall clock of one batch's
	// classification, measured from the first chunk's start. Collect
	// redacts one record per batch, and Granite Guardian asks one question
	// per 8 KiB piece plus five for a flagged one: about 3 s for a typical
	// message on an M1, about 10 s for a flagged one, and up to about 5
	// minutes for the largest the redactor admits (64 KiB, 8 pieces), so
	// 10 minutes leaves headroom on slower collectors
	// (guardian-classification FR-007).
	defaultClassifyTimeout = 10 * time.Minute

	// defaultMaxTextBytes is the per-message byte budget for
	// classification input: texts longer than 64 KiB are truncated before
	// they reach the classifier.
	defaultMaxTextBytes = 64 * 1024
)

// Redactor applies the redaction policy to batches of collected messages: it
// classifies each message's text through the injected Classifier and, for
// the messages the classifier flags, replaces the text with the
// [REDACTED: <category>] placeholder, strips sensitive fields from the raw
// object via rawrecord.StripRaw, and records provenance in the record's
// redaction block. The type is pure transformation of in-memory
// *rawrecord.MessageRecord values — no storage, no file I/O, and no network
// beyond whatever the injected Classifier itself performs.
//
// A Redactor is immutable after construction — no method mutates its fields
// — so a single Redactor may be shared and used concurrently.
type Redactor struct {
	// classifier is the seam over the batch classifier, never nil:
	// NewRedactor rejects a nil Classifier rather than constructing a
	// Redactor that would panic on its first batch.
	classifier Classifier

	// model is the identifier recorded in every output record's redaction
	// block — provenance naming the model that classified the message, for
	// example "granite3-guardian:8b". It is metadata only: the injected
	// Classifier already knows which model it queries.
	model string

	// clock returns the current time; the redactor stamps classified_at
	// from it, normalized to an RFC 3339 UTC string. WithClock injects a
	// fixed clock for deterministic tests. Never nil after NewRedactor.
	clock func() time.Time

	// chunkSize is the maximum number of texts per Classifier.Classify
	// call; the default is 100, and WithChunkSize overrides it for tests.
	// Always positive: NewRedactor rejects non-positive values, which would
	// otherwise make RedactBatch's chunk loop spin without advancing.
	chunkSize int

	// classifyTimeout bounds the overall classification wall clock for one
	// batch, measured from the first chunk's start. The default is 30
	// seconds; WithClassifyTimeout overrides it so deadline behavior is
	// testable in milliseconds. Always positive after NewRedactor.
	classifyTimeout time.Duration

	// maxTextBytes is the per-message byte budget for classification
	// input: texts longer than this are truncated at a UTF-8 boundary
	// before Classify and never forwarded whole. The default is 64 KiB;
	// WithMaxTextBytes overrides it for tests. Always positive after
	// NewRedactor.
	maxTextBytes int
}

// Option configures a Redactor. NewRedactor applies options in order, so a
// later option overrides an earlier one that sets the same field.
type Option func(*Redactor)

// WithModel sets the model identifier the redactor records in every output
// record's redaction block, overriding the default granite3-guardian:8b. The
// identifier is provenance metadata for readers of the archive; it does not
// select or contact a model — that is the injected Classifier's job.
func WithModel(model string) Option {
	return func(r *Redactor) {
		r.model = model
	}
}

// WithClock sets the clock the redactor reads classification times from,
// overriding the default time.Now. The clock's value is normalized to UTC
// and formatted as RFC 3339 when it is recorded as classified_at, so a clock
// returning a local or fixed-zone time still produces a valid UTC timestamp.
// Tests inject a fixed clock for deterministic classified_at values. The
// clock MUST NOT be nil: NewRedactor rejects a nil clock after applying
// options rather than constructing a Redactor whose classified_at would
// panic.
func WithClock(clock func() time.Time) Option {
	return func(r *Redactor) {
		r.clock = clock
	}
}

// WithChunkSize sets the maximum number of texts per Classifier.Classify
// call, overriding the default of 100. The value MUST be positive;
// NewRedactor rejects a non-positive chunk size rather than constructing a
// Redactor whose chunk loop could never advance. Tests use small values to
// force multi-chunk batches cheaply.
func WithChunkSize(size int) Option {
	return func(r *Redactor) {
		r.chunkSize = size
	}
}

// WithClassifyTimeout sets the overall classification wall clock for one
// batch, overriding the default 10 minutes. The budget is measured from
// the first chunk's start — not from RedactBatch entry — and is enforced
// with a timeout context derived from the caller's context, so a caller
// deadline tighter than the budget still wins. The value MUST be positive;
// NewRedactor rejects non-positive durations. Tests inject short timeouts
// to exercise the fail-closed deadline in milliseconds.
func WithClassifyTimeout(timeout time.Duration) Option {
	return func(r *Redactor) {
		r.classifyTimeout = timeout
	}
}

// WithMaxTextBytes sets the per-message byte budget for classification
// input, overriding the default 64 KiB. Texts longer than the budget are
// truncated at a UTF-8 boundary before they reach the classifier — the
// records keep their full original text. The value MUST be positive;
// NewRedactor rejects non-positive budgets.
func WithMaxTextBytes(bytes int) Option {
	return func(r *Redactor) {
		r.maxTextBytes = bytes
	}
}

// isNilClassifier reports whether classifier is nil in any form: the untyped
// nil interface (classifier == nil) or a typed nil concrete value boxed as
// Classifier — for example (*GuardianClassifier)(nil). The plain == nil
// comparison misses the typed-nil form: the interface value is non-nil while
// the concrete pointer inside it is nil, so construction would succeed and
// the first RedactBatch would panic on r.classifier.Classify instead of
// failing closed with (nil, error) as MR-FR-005 requires. Reflection on the
// boxed concrete value closes the bypass for every Classifier
// implementation whose nilable kind (pointer, func, map, slice, channel, or
// unsafe pointer) can hide behind a non-nil interface.
func isNilClassifier(classifier Classifier) bool {
	if classifier == nil {
		return true
	}
	switch rv := reflect.ValueOf(classifier); rv.Kind() {
	case reflect.Ptr, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan, reflect.UnsafePointer:
		return rv.IsNil()
	default:
		return false
	}
}

// NewRedactor creates a Redactor that classifies message texts with the
// given Classifier and carries the default model identifier
// (granite3-guardian:8b) and the system clock for output-record provenance.
// Functional options override those defaults: WithModel replaces the model
// identifier, WithClock replaces the clock for deterministic classified_at
// values in tests, and WithChunkSize, WithClassifyTimeout, and
// WithMaxTextBytes replace the batch-tuning defaults for chunking,
// deadline, and truncation tests.
//
// The classifier MUST NOT be nil — a nil Classifier would panic on the first
// batch instead of failing closed — so NewRedactor returns an error and no
// Redactor rather than constructing a broken one. That includes a typed nil
// boxed as Classifier, such as (*GuardianClassifier)(nil) from a caller that
// ignored NewGuardianClassifier's error: isNilClassifier inspects the
// concrete value behind the interface with reflection, so a nil pointer
// hiding inside a non-nil interface is rejected the same way. The clock MUST
// NOT be nil either: a nil clock injected through WithClock would panic inside
// the first classified_at stamp, so NewRedactor rejects it too. Batch-tuning
// overrides MUST be positive: NewRedactor also returns an error for a non-positive
// chunk size, classify timeout, or max text bytes, which would otherwise
// make the chunk loop spin forever, expire instantly, or truncate every
// text to nothing. The errors are static text and carry no message content
// (MR-FR-001 error sanitization).
func NewRedactor(classifier Classifier, opts ...Option) (*Redactor, error) {
	if isNilClassifier(classifier) {
		return nil, errors.New("redact: classifier must not be nil")
	}
	r := &Redactor{
		classifier:      classifier,
		model:           defaultModel,
		clock:           time.Now,
		chunkSize:       defaultChunkSize,
		classifyTimeout: defaultClassifyTimeout,
		maxTextBytes:    defaultMaxTextBytes,
	}
	for _, opt := range opts {
		opt(r)
	}
	if r.chunkSize <= 0 {
		return nil, fmt.Errorf("redact: chunk size must be positive, got %d", r.chunkSize)
	}
	if r.classifyTimeout <= 0 {
		return nil, fmt.Errorf("redact: classify timeout must be positive, got %s", r.classifyTimeout)
	}
	if r.maxTextBytes <= 0 {
		return nil, fmt.Errorf("redact: max text bytes must be positive, got %d", r.maxTextBytes)
	}
	if r.clock == nil {
		return nil, errors.New("redact: clock must not be nil")
	}
	return r, nil
}

// classifiedAt returns the classification time read from the injected clock,
// normalized to UTC and formatted as RFC 3339 — the wire form
// rawrecord.RedactionInfo.ClassifiedAt requires. Normalizing here keeps
// classified_at valid even when WithClock injects a clock that returns local
// time, so every record stamps the same UTC form regardless of the host's
// zone.
func (r *Redactor) classifiedAt() string {
	return r.clock().UTC().Format(time.RFC3339)
}

// RedactBatch classifies one push cycle's batch of collected messages and
// returns the batch's records in input order.
//
// Classification contract (MR-FR-001): the method extracts each record's
// text — a nil Text classifies as the empty string, and a text longer than
// 64 KiB (bytes, not runes) is truncated to 64 KiB at a UTF-8 boundary for
// classification input only, never splitting a multi-byte rune; the records
// keep their full original Text. Texts go to Classifier.Classify in chunks
// of at most 100 per call, and each result maps back to its record by
// positional index. The caller's context.Context is propagated to every
// Classify call, so cancellation and a caller deadline tighter than the
// budget are honored, and the overall classification wall clock is bounded
// to 10 minutes measured from the first chunk's start — extraction never
// counts against the budget.
//
// The batch is atomic and fails closed. Any of the following returns
// (nil, error) with no records and discards partial chunk results, so the
// caller — which owns the batch — retains it whole and may retry: a nil
// *rawrecord.MessageRecord in the batch; a Classify error, including
// timeout and context cancellation (wrapped as "redact: classify: %w"); a
// result count that differs from the chunk's text count; the wall clock
// expiring before the batch completes; any classifier category outside
// ValidCategories, on a sensitive or a clean result alike (wrapped with
// the ErrInvalidCategory sentinel); a Raw whose pre-redaction digest
// rawrecord.ContentHash cannot compute; a Raw that rawrecord.StripRaw
// cannot strip; or an output record that rawrecord.Validate rejects. That
// last gate runs after every rewrite, over redacted and clean output
// records alike, so no record that violates the version 1 record contract
// leaves the batch (MR-FR-005). An empty batch (including a nil slice) is
// a no-op: it returns an empty slice and never invokes the classifier.
//
// On success the method returns one output record per input record, in
// input order, each a deep clone of its input (MR-FR-002, MR-FR-003): a
// record the classifier flagged as sensitive has its clone's Text replaced
// with the [REDACTED: <category>] placeholder naming the result's first
// category and its clone's Raw stripped of every sensitive text field via
// rawrecord.StripRaw, while ts, thread_ts, user, team_id, conversation_id,
// reactions, and all other non-text metadata pass through untouched so
// thread structure survives; a record the classifier passes as clean keeps
// its Text and Raw exactly as observed in its clone. The caller's records
// are never mutated and the outputs share no mutable state with them, so a
// failed batch leaves the caller's batch exactly as observed for retry.
//
// Metadata wiring (MR-FR-004): every output record — redacted or not —
// carries a populated Redaction block, and one batch shares one
// classification stamp. Redacted reports the outcome; Categories holds the
// classifier's categories for a redacted record — ["none"] when a
// fail-safe flag named no category — and is empty for a clean one;
// Classifier names the model identifier; and ClassifiedAt is the batch's
// stamp, an RFC 3339 UTC value read once from the injected clock so
// redacted and clean records carry identical provenance. A redacted
// record's ContentSHA256 is computed by the redactor over the clone's
// still-pre-redaction Raw — before the placeholder or the strip rewrites
// anything — so deduplication stays stable and the collector can trust
// the value without recomputing it; a clean record keeps the
// ContentSHA256 it arrived with.
//
// Error taxonomy (MR-FR-005): permanent failures — an unknown category, a
// Raw whose ContentHash cannot canonicalize, a Raw that StripRaw cannot
// strip, or an output record that Validate rejects — all wrap the
// ErrInvalidCategory sentinel, so errors.Is(err, ErrInvalidCategory) is
// the collector's single dead-letter check: retrying an unchanged batch
// cannot fix any of them. Everything else this method returns — a Classify
// error (transport, or a parse failure that survived the classifier's own
// retries), a timeout, context cancellation, the 30-second wall clock
// expiring, and a chunk cardinality mismatch — is retryable and carries no
// sentinel, though context failures remain distinguishable through
// errors.Is(err, context.Canceled) and errors.Is(err,
// context.DeadlineExceeded) because the underlying error is wrapped. A nil
// *rawrecord.MessageRecord is a caller programming error that belongs to
// neither class: the permanent set is exactly the one MR-FR-005 enumerates.
//
// Error sanitization: this method's error strings carry only batch sizes,
// indices, counts, and — for an unknown category — the offending label
// truncated to 64 bytes at a UTF-8 boundary; never message text
// (MR-FR-001). The underlying ContentHash, StripRaw, and Validate errors
// are deliberately not surfaced: their messages can quote raw JSON keys,
// pointer paths, and schema-reported instance values, which MR-FR-001
// forbids. The caller retains a failed batch and can re-run those checks
// itself for detail.
func (r *Redactor) RedactBatch(ctx context.Context, records []*rawrecord.MessageRecord) ([]*rawrecord.MessageRecord, error) {
	for i, rec := range records {
		if rec == nil {
			return nil, fmt.Errorf("redact: nil message record at index %d of %d", i, len(records))
		}
	}
	if len(records) == 0 {
		return []*rawrecord.MessageRecord{}, nil
	}
	texts := r.classificationTexts(records)
	results, err := r.classifyTexts(ctx, texts)
	if err != nil {
		return nil, err
	}
	out, err := r.applyResults(records, results)
	if err != nil {
		return nil, err
	}
	// The output gate is the last fail-closed check (MR-FR-005): it runs
	// after every rewrite so no record that violates the version 1 record
	// contract — redacted or clean — leaves the batch.
	if err := validateOutputs(out); err != nil {
		return nil, err
	}
	return out, nil
}

// classificationTexts extracts the classification input for every record,
// in batch order: a nil Text becomes the empty string, and a text longer
// than r.maxTextBytes is truncated to that budget at a UTF-8 boundary. The
// truncated form is classification input only — records keep their full
// original Text, and what the classifier sees is never written back — so
// the redaction policy still decides the fate of the whole message
// (MR-FR-001 per-message truncation).
func (r *Redactor) classificationTexts(records []*rawrecord.MessageRecord) []string {
	texts := make([]string, len(records))
	for i, rec := range records {
		if rec.Text == nil {
			texts[i] = ""
			continue
		}
		texts[i] = truncateUTF8(*rec.Text, r.maxTextBytes)
	}
	return texts
}

// classifyTexts sends texts to the injected Classifier in chunks of at
// most r.chunkSize per call and returns one ClassifyResult per text, in
// input order, so results[i] describes texts[i]. Chunks are contiguous and
// appended in order, which is what keeps the positional mapping intact
// across chunk boundaries.
//
// The overall wall clock starts here — at the first chunk, not at
// RedactBatch entry — so text extraction never counts against the budget:
// classifyCtx carries a timeout derived from the caller's context, and a
// caller deadline tighter than r.classifyTimeout still wins because the
// derived context expires at whichever deadline comes first.
//
// Fail-closed: a Classify error is wrapped as "redact: classify: %w" and
// discards every partial chunk result; a result count that differs from
// the chunk's text count fails the whole batch rather than guessing a
// mapping; and the context is checked after every chunk so a classifier
// that ignores its context cannot stretch the batch past the deadline or
// past caller cancellation — redundant for compliant classifiers, but it
// makes the wall-clock guarantee hold redactor-side (MR-FR-001).
//
// Every failure this method returns is retryable in the MR-FR-005 taxonomy
// — transport, timeout, context, and cardinality — so none wraps the
// ErrInvalidCategory sentinel; the permanent failures begin in
// applyResults and end at the output gate.
//
// texts MUST be non-empty: RedactBatch short-circuits empty batches before
// reaching this method, and the timeout context is only ever created for a
// batch with at least one chunk.
func (r *Redactor) classifyTexts(ctx context.Context, texts []string) ([]ClassifyResult, error) {
	results := make([]ClassifyResult, 0, len(texts))

	classifyCtx, cancel := context.WithTimeout(ctx, r.classifyTimeout)
	defer cancel()

	for start := 0; start < len(texts); start += r.chunkSize {
		end := min(start+r.chunkSize, len(texts))
		chunk := texts[start:end]

		chunkResults, err := r.classifier.Classify(classifyCtx, chunk)
		if err != nil {
			return nil, fmt.Errorf("redact: classify: %w", err)
		}
		if ctxErr := classifyCtx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("redact: classify: %w", ctxErr)
		}
		if len(chunkResults) != len(chunk) {
			return nil, fmt.Errorf(
				"redact: classify: chunk at index %d returned %d results for %d texts",
				start, len(chunkResults), len(chunk),
			)
		}
		results = append(results, chunkResults...)
	}
	return results, nil
}

// applyResults maps classification results back onto the batch's records:
// results[i] describes records[i], and the method returns one output record
// per input record in input order. Every output is a deep clone of its
// input — RedactBatch never mutates the caller's records and never shares
// mutable state with them — so the caller's batch survives a failed
// redaction exactly as observed, ready for retry (MR-FR-005).
//
// Redaction policy (MR-FR-002, MR-FR-003): a record the classifier flagged
// as sensitive has its clone rewritten — placeholder text, stripped raw —
// while ts, thread_ts, user, team_id, conversation_id, reactions, and every
// other non-text field pass through untouched so thread structure survives.
// A clean record's clone passes through with its Text and Raw exactly as
// observed.
//
// Metadata (MR-FR-004): every output record's Redaction block is populated
// here — redacted records with the classifier's categories, clean records
// with none — against one classification stamp read from the injected clock
// once per batch, so redacted and clean records in the same batch carry the
// same Classifier and ClassifiedAt and provenance stays uniform. A redacted
// record's ContentSHA256 is computed inside rewriteRedacted, over the
// clone's pre-redaction Raw.
//
// results MUST be exactly as long as records: classifyTexts enforces the
// per-chunk cardinality whose contiguous chunks sum to the batch length, so
// the positional mapping cannot go out of range here.
//
// Fail-closed: the first record whose rewrite fails — an unknown category,
// or an unhashable or unstrippable raw — fails the whole batch with (nil,
// error) and no records; earlier clones are discarded (MR-FR-005). Those
// rewrite failures are permanent: each wraps the ErrInvalidCategory
// sentinel so the collector can dead-letter the batch. RedactBatch runs
// validateOutputs over the completed out slice before returning it, so a
// record that rewrites cleanly but violates the record contract still
// fails the whole batch. Error strings carry only indices and counts,
// never message text (MR-FR-001).
func (r *Redactor) applyResults(records []*rawrecord.MessageRecord, results []ClassifyResult) ([]*rawrecord.MessageRecord, error) {
	classifiedAt := r.classifiedAt()
	out := make([]*rawrecord.MessageRecord, len(records))
	for i, rec := range records {
		clone := cloneRecord(rec)
		if err := r.applyResult(clone, results[i], classifiedAt); err != nil {
			return nil, fmt.Errorf("redact: apply result at index %d of %d: %w", i, len(records), err)
		}
		out[i] = clone
	}
	return out, nil
}

// applyResult stamps one output clone with its classification outcome.
// Every category the classifier returned is validated first — for clean
// results too, because MR-FR-004 requires the whole returned set checked
// against ValidCategories, and a classifier emitting labels outside that
// set is misbehaving enough to suspect the whole batch. The outcome then
// selects the branch: a sensitive record is rewritten by rewriteRedacted,
// and a clean record keeps its Text and Raw exactly as cloned while still
// receiving the redaction block — Redacted false, empty Categories, and
// the same model identifier and classification stamp a redacted record
// would carry, so provenance is uniform across the batch.
//
// classifiedAt is the batch-wide RFC 3339 UTC stamp applyResults read from
// the injected clock; clone is the caller's record already deep-copied, so
// rewriting it cannot touch the caller's batch.
func (r *Redactor) applyResult(clone *rawrecord.MessageRecord, result ClassifyResult, classifiedAt string) error {
	categories, err := validatedCategories(result)
	if err != nil {
		return err
	}
	if !result.Sensitive {
		clone.Redaction = rawrecord.RedactionInfo{
			Redacted:     false,
			Categories:   []string{},
			Classifier:   r.model,
			ClassifiedAt: classifiedAt,
		}
		return nil
	}
	return r.rewriteRedacted(clone, categories, classifiedAt)
}

// rewriteRedacted rewrites a sensitive record's clone in place with the
// redaction policy. ContentSHA256 is computed first, over the clone's Raw
// exactly as observed — before the placeholder or the strip rewrites
// anything — because the digest must describe the pre-redaction message:
// redaction changes what a record reveals, not which message it is, so
// deduplication stays stable and the collector can trust the value without
// recomputing it (MR-FR-004 hash-before-strip invariant). A Raw the
// content hash cannot canonicalize — empty, malformed, or carrying
// duplicate keys — fails closed here: a redacted record without the digest
// would violate the record contract. A Raw that StripRaw cannot decode
// fails closed the same way. Both failure paths are permanent: each wraps
// the ErrInvalidCategory sentinel (MR-FR-005 error taxonomy), because
// retrying an unchanged batch cannot make an uncanonicalizable or
// unstrippable Raw canonicalizable. Neither path surfaces the underlying
// rawrecord error — its message can quote raw JSON keys and pointer paths,
// which MR-FR-001 forbids in error strings.
//
// Text becomes the [REDACTED: <category>] placeholder naming the first
// category (MR-FR-002). Raw is stripped of every sensitive text field — the
// top-level text, block text, attachment text/fallback/pretext/title and
// field values, and file name and title — via rawrecord.StripRaw, which
// keeps the contract-minimum field set: IDs, timestamps, types, and
// structure survive so readers keep thread context (MR-FR-003).
//
// The clone's Redaction block is populated from values already in hand:
// Redacted true; Categories as the classifier returned them — every entry,
// not just the placeholder's — normalized to ["none"] when the
// classifier's fail-safe flagged the message without naming a category
// (MR-FR-004); Classifier as the Redactor's model identifier; and
// ClassifiedAt as the batch-wide stamp. categories MUST already be
// validated: applyResult checks every entry against ValidCategories before
// calling, so no unvalidated — potentially attacker-controlled — string
// can reach the record.
func (r *Redactor) rewriteRedacted(clone *rawrecord.MessageRecord, categories []string, classifiedAt string) error {
	contentSHA256, err := rawrecord.ContentHash(clone.Raw)
	if err != nil {
		// Permanent (MR-FR-005 taxonomy): retrying an unchanged batch
		// cannot make an uncanonicalizable raw canonicalizable. The
		// underlying rawrecord error is dropped rather than wrapped —
		// its message can quote raw JSON keys and pointer paths, which
		// MR-FR-001 forbids in error strings.
		return fmt.Errorf("%w: content hash", ErrInvalidCategory)
	}

	if len(categories) == 0 {
		// Fail-safe: the classifier flagged the message without naming a
		// category, so the redaction records none (MR-FR-004).
		categories = []string{rawrecord.CategoryNone}
	}
	placeholder := "[REDACTED: " + categories[0] + "]"
	clone.Text = &placeholder

	stripped, err := rawrecord.StripRaw(clone.Raw)
	if err != nil {
		// Permanent like the content-hash failure, and sanitized for
		// the same reason: the decode error can quote raw JSON.
		return fmt.Errorf("%w: strip raw", ErrInvalidCategory)
	}
	clone.Raw = stripped
	clone.ContentSHA256 = contentSHA256
	clone.Redaction = rawrecord.RedactionInfo{
		Redacted:     true,
		Categories:   categories,
		Classifier:   r.model,
		ClassifiedAt: classifiedAt,
	}
	return nil
}

// validatedCategories checks every category the classifier returned against
// ValidCategories and returns a fresh copy of the list. MR-FR-004 requires
// the whole set validated — not just the first entry, which names the
// placeholder — because every value is recorded in a redacted record's
// redaction block, and recording an unvalidated label would violate the
// record contract. A category outside the set fails with an error wrapping
// the ErrInvalidCategory sentinel and naming the offending category,
// truncated to maxErrorCategoryBytes at a UTF-8 boundary — a classifier
// label, never message text — so the caller can dead-letter the poison
// batch (MR-FR-005 error taxonomy). The copy is fresh so a recorded
// block never shares a backing array with the classifier's result; an
// empty or nil list passes through unchanged, and its normalization to
// ["none"] for a fail-safe flag is rewriteRedacted's decision, made where
// the redaction block is built.
func validatedCategories(result ClassifyResult) ([]string, error) {
	for _, category := range result.Categories {
		if !ValidCategories[category] {
			return nil, fmt.Errorf("%w: %q", ErrInvalidCategory,
				truncateUTF8(category, maxErrorCategoryBytes))
		}
	}
	return cloneStrings(result.Categories), nil
}

// validateOutputs is RedactBatch's output gate (MR-FR-005): every output
// record — redacted and clean alike — must satisfy the version 1 record
// contract before the batch may leave the package. A record that rewrites
// cleanly can still violate the contract (a clean input collected with a
// malformed content_sha256, for example), so the gate runs after
// applyResults rather than trusting the rewrites. The first violation
// fails the whole batch with an error wrapping the ErrInvalidCategory
// sentinel — permanent, because retrying an unchanged batch reproduces the
// same violation — and carrying only the index and count, never the
// underlying Validate message, which can quote JSON Pointer paths and
// schema-reported instance values that MR-FR-001 forbids in error strings.
// out contains no nil records: applyResults built one clone per input and
// RedactBatch rejected nil inputs up front.
func validateOutputs(out []*rawrecord.MessageRecord) error {
	for i, rec := range out {
		if err := rawrecord.Validate(rec); err != nil {
			return fmt.Errorf("%w: validate output record at index %d of %d",
				ErrInvalidCategory, i, len(out))
		}
	}
	return nil
}

// cloneRecord returns a deep copy of rec: no field of the clone shares
// mutable state — a pointer target, a slice backing array, or the raw JSON
// bytes — with the input, so rewriting a clone (placeholder text, stripped
// raw) can never mutate the caller's record. RedactBatch's outputs are all
// clones, which is what lets a failed batch leave the caller's records
// exactly as observed for retry (MR-FR-005).
//
// The copy is field-by-field rather than a JSON round-trip because
// MessageRecord's MarshalJSON normalizes — nil slices become [] and nil
// Redaction.Categories becomes [] — and a clone must preserve nil-ness
// exactly: the record contract distinguishes null from [] on the wire, and
// an input record under construction legitimately carries nil fields.
//
// rec MUST NOT be nil; RedactBatch validates that before cloning.
func cloneRecord(rec *rawrecord.MessageRecord) *rawrecord.MessageRecord {
	clone := new(rawrecord.MessageRecord)
	*clone = *rec

	// Pointer fields: a shared *string is shared mutable state — writing
	// through the clone's pointer would rebind what the input reads — so
	// each gets a fresh allocation.
	clone.ThreadTS = cloneStringPtr(rec.ThreadTS)
	clone.User = cloneStringPtr(rec.User)
	clone.Subtype = cloneStringPtr(rec.Subtype)
	clone.Text = cloneStringPtr(rec.Text)
	if rec.Edited != nil {
		edited := *rec.Edited
		clone.Edited = &edited
	}

	// Slice fields: fresh backing arrays, with nested slices rebuilt.
	clone.Reactions = cloneReactions(rec.Reactions)
	clone.Files = cloneFiles(rec.Files)
	clone.Attachments = cloneAttachments(rec.Attachments)
	clone.Redaction.Categories = cloneStrings(rec.Redaction.Categories)
	clone.Raw = cloneRaw(rec.Raw)

	return clone
}

// cloneStringPtr returns a deep copy of a string pointer: nil stays nil, and
// a non-nil pointer is re-allocated so writing through the copy cannot
// rebind what the original's holder reads.
func cloneStringPtr(src *string) *string {
	if src == nil {
		return nil
	}
	dst := new(string)
	*dst = *src
	return dst
}

// cloneStrings returns a deep copy of a string slice that preserves
// nil-ness: a nil slice stays nil rather than becoming an empty slice, so a
// clone serializes exactly like its input.
func cloneStrings(src []string) []string {
	if src == nil {
		return nil
	}
	dst := make([]string, len(src))
	copy(dst, src)
	return dst
}

// cloneReactions returns a deep copy of a reactions slice. Each Reaction is
// rebuilt so its nested Users slice gets its own backing array; Name and
// Count are values and copy with the struct.
func cloneReactions(src []rawrecord.Reaction) []rawrecord.Reaction {
	if src == nil {
		return nil
	}
	dst := make([]rawrecord.Reaction, len(src))
	for i, reaction := range src {
		dst[i] = rawrecord.Reaction{
			Name:  reaction.Name,
			Users: cloneStrings(reaction.Users),
			Count: reaction.Count,
		}
	}
	return dst
}

// cloneFiles returns a deep copy of a files slice. slackapi.File is a
// value-only struct — no pointers, slices, or maps — so copying each struct
// copies all of it and the fresh backing array completes the isolation. If
// slackapi.File ever gains a reference field, this helper must deep-copy it
// the way cloneReactions does for Users.
func cloneFiles(src []rawrecord.File) []rawrecord.File {
	if src == nil {
		return nil
	}
	dst := make([]rawrecord.File, len(src))
	copy(dst, src)
	return dst
}

// cloneAttachments returns a deep copy of an attachments slice.
// slackapi.Attachment is value-only like slackapi.File, so copying each
// struct plus a fresh backing array is a complete deep copy.
func cloneAttachments(src []rawrecord.Attachment) []rawrecord.Attachment {
	if src == nil {
		return nil
	}
	dst := make([]rawrecord.Attachment, len(src))
	copy(dst, src)
	return dst
}

// cloneRaw returns a deep copy of a raw JSON message: the copy's bytes get
// their own backing array, so even in-place byte mutation of the clone
// cannot touch the input record's raw. rawrecord.StripRaw never mutates its
// input, but the clone contract is total isolation — not isolation as far
// as today's collaborators happen to behave.
func cloneRaw(src json.RawMessage) json.RawMessage {
	if src == nil {
		return nil
	}
	dst := make(json.RawMessage, len(src))
	copy(dst, src)
	return dst
}

// truncateUTF8 shortens s to at most limit bytes without splitting a
// multi-byte rune: when the limit lands inside a rune, the cut backs off
// to that rune's start, so the result is valid UTF-8 whenever s is. A
// string already within the limit is returned unchanged. The limit is in
// bytes, not runes (MR-FR-001).
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	// The cut at limit splits a rune exactly when the first byte past the
	// cut is a continuation byte — a rune started before the cut and
	// continues past it. Back off to that rune's start. Checking the byte
	// past the cut, not the last byte inside it, matters: a complete
	// multi-byte rune also ends with a continuation byte, so cutting after
	// one must not back off.
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// ValidCategories is the set of accepted sensitivity category values: hr,
// legal, financial, health, termination, and none. It is the same map
// value as rawrecord.ValidCategories — the single source of truth owned by
// the record contract — never a re-definition, so the redaction policy
// and the record contract cannot drift apart (MR-FR-007). pkg/ollama
// exports a same-shaped table that predates the record contract; it is
// not the source and MUST NOT be aliased here. The table is read-only:
// callers MUST NOT mutate it.
var ValidCategories = rawrecord.ValidCategories

// maxErrorCategoryBytes bounds how much of an unknown category label an
// error string may carry. The label is classifier output, not message
// text, but an unbounded label would let a misbehaving classifier bloat
// every diagnostic in the pipeline, so the offending category is truncated
// to 64 bytes at a UTF-8 boundary before it reaches an error (MR-FR-001).
const maxErrorCategoryBytes = 64

// ErrInvalidCategory is the package's single sentinel for a permanent
// redaction failure: a classifier category outside ValidCategories, a Raw
// that rawrecord.ContentHash cannot canonicalize, a Raw that
// rawrecord.StripRaw cannot strip, or an output record that
// rawrecord.Validate rejects. Every such failure wraps this sentinel (with
// %w), so errors.Is(err, ErrInvalidCategory) is the caller's single
// dead-letter check: retrying an unchanged batch cannot fix any of them
// (MR-FR-005 error taxonomy). Everything else RedactBatch returns —
// transport, timeout, context, and cardinality failures — is retryable and
// carries no sentinel. The name predates the widened taxonomy and is kept
// stable for callers; the text names the whole permanent class, and it is
// static, carrying no message content (MR-FR-001 error sanitization).
var ErrInvalidCategory = errors.New("redact: permanent redaction failure")
