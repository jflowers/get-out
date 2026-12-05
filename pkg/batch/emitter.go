// Package batch implements the batched push path for get-out collect
// (specs/008): a collector.RecordEmitter decorator that buffers streamed
// records, classifies and redacts them in chunks, POSTs each buffer to the
// ingest receiver as one bare JSON array, and advances the collector
// checkpoint only after a batch acks. The batchingEmitter implementation
// follows with this spec's User Story 1; the constants below land first
// because collect's flag wiring (T005) and the calibration harness both
// read them as the single source of interim batch-size values — the
// data-model.md §3 defaults table names this package as that source, and
// research.md §2, contracts/collect.md §Flags, and quickstart.md reference
// it rather than restating numbers.
package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/push"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/redact"
)

// DefaultRedactBatchSize is the interim default for --redact-batch-size:
// the number of message texts one Granite Guardian Classify call carries
// (the Redactor's chunk size). It mirrors redact's defaultChunkSize (100)
// so the full-history backfill collapses ~80K single-record
// classifications into ~800 chunked calls. The value is interim until the
// first M1 calibration recommends a final default (FR-005); this constant
// stays the single source every surface derives from, before and after.
const DefaultRedactBatchSize = 100

// DefaultIngestBatchSize is the interim default for --ingest-batch-size:
// the number of records one bare-array POST /ingest carries. Fifty keeps
// every request comfortably inside the ingest receiver's 1 MiB body
// budget while amortizing per-POST tunnel and ack overhead across the
// ~80K-record backfill. The value is interim until the first M1
// calibration recommends a final default (FR-005); the runbook records
// the calibrated value.
const DefaultIngestBatchSize = 50

// ErrClassifierDown is the batched push path's classification-failure
// class marker (FR-002 fail-closed, FR-011 exit 6): Flush wraps every
// RedactBatch failure in it — alongside the classifier's own cause, so
// errors.Is recovers both (CS-006) — and no unredacted batch is POSTed
// and no state advances on the class. pkg/batch owns the sentinel
// because internal/cli imports pkg/batch (T018 wires the emitter into
// collectRun) and never the reverse, making it the exported counterpart
// of 007's unexported errClassifierDown, which the per-record
// pushingEmitter wraps every RedactBatch failure in. The sentinel
// travels through the collector's ConversationError wrapping to the
// CLI's exit-code mapping, which checks the classifier class before its
// transport heuristic — so an Ollama-down error whose text says
// "connection refused" stays exit 6, not exit 5.
var ErrClassifierDown = errors.New("batch: classifier down")

// batchStaging is one conversation's in-memory checkpoint advancement,
// accumulated by Emit while records buffer and promoted by Flush only
// after the batch carrying those records acks (data-model §4, FR-008).
// It holds the same advancement shapes the collector's
// promote-after-success discipline stages per conversation — the
// greatest ts and, per thread, the greatest reply ts — re-derived on
// the batch path from the same laterSlackTS and latest-reply logic the
// collector's walks apply (research.md §2). A failed batch — transport
// error, rejected records, classifier failure, or a Save failure after
// an ack — discards its staging: no checkpoint advances, and the next
// run re-collects from the prior last_seen_ts (FR-009).
type batchStaging struct {
	// greatestSeen is the greatest Slack ts observed for the
	// conversation across its staged records — the last_seen_ts
	// candidate the batch's ack promotes. Slack ts strings are
	// fixed-width seconds.microseconds, so lexicographic order is
	// chronological order.
	greatestSeen string

	// threadLatest maps each thread parent's ts to the greatest reply
	// ts observed for that thread — the per-thread candidates the
	// checkpoint's threads map advances through on the batch's ack.
	threadLatest map[string]string
}

// convTotals is one conversation's running batch counters — the
// per-conversation totals data-model §8 names on batchingEmitter. They
// feed the summary's batch-field extension and the interrupt path's
// progress reporting (T021, T054, FR-013) and are observability only:
// the persisted checkpoint carries advancement (batchStaging), never
// counts.
type convTotals struct {
	// batches counts batches flushed for the conversation so far.
	batches int

	// classifyMs accumulates the classification wall clock of those
	// batches' RedactBatch calls, in milliseconds.
	classifyMs int64

	// redacted counts records the redactor marked redacted.
	redacted int

	// clean counts records that classified clean.
	clean int
}

// batchingEmitter is the batched push path's collector.RecordEmitter
// decorator (specs/008 US1, data-model §8): the collector streams
// records into it one at a time — no collector modification, its
// single-goroutine and bounded-memory contracts preserved — and it
// buffers up to ingestBatchSize records of one conversation before a
// flush classifies and redacts the buffer through the Redactor, POSTs
// the redacted records as one bare JSON array through the Pusher, and
// advances the collector checkpoint only after the batch acks
// (FR-008): staged advancement promotes per acked batch and Saves
// immediately through the StateStore — every ack durable across
// process death — while a failed batch discards its staging without
// advancing anything (FR-009). internal/cli constructs it behind the
// ingestBatchSize > 1 branch (T018) and injects it through
// collector.Options.Emitter; ingestBatchSize == 1 keeps 007's
// per-record pushingEmitter.
type batchingEmitter struct {
	// buf holds the records buffered between flushes, in emit order —
	// the order a flushed batch's POST preserves (data-model §4). It
	// starts nil and a flush drains it back to empty.
	buf []*rawrecord.MessageRecord

	// staged holds the buffered records' conversation advancement,
	// keyed by conversation ID: accumulated per Emit, promoted per
	// acked batch (FR-008).
	staged map[string]batchStaging

	// redactor classifies and redacts each flushed batch through
	// RedactBatch — fail-closed: a classification failure aborts the
	// flush before any POST (FR-002).
	redactor *redact.Redactor

	// pusher POSTs each flushed batch as one bare JSON array to the
	// ingest endpoint; its ack accounting is the batch's ack gate
	// (FR-009).
	pusher *push.Pusher

	// state is the run's collector checkpoint: each acked batch's
	// staging promotes into it through the same promoteConversation
	// semantics the collector's Run applies (research.md §2), and
	// store persists it after every promotion.
	state *collector.CollectorState

	// store persists the promoted checkpoint after each acked batch —
	// immediate, 0600 atomic temp+rename — so an interrupted run loses
	// at most the un-acked in-flight batch (FR-009, data-model §4).
	store collector.StateStore

	// out receives the batch path's progress output (FR-013, T020) —
	// never message text or raw JSON (MR-FR-001).
	out io.Writer

	// ingestBatchSize is the buffer's flush threshold: the number of
	// records one bare-array POST carries (data-model §3).
	ingestBatchSize int

	// redactBatchSize is the classification chunk size the run was
	// wired with — texts per Classify call (data-model §3). T018 wires
	// it from --redact-batch-size, the same value the redactor's
	// WithChunkSize receives.
	redactBatchSize int

	// totals holds the per-conversation counters (convTotals) the
	// progress and summary surfaces read.
	totals map[string]convTotals
}

// Options configures NewBatchingEmitter. Every field is injected, never
// defaulted: the wiring (T018, internal/cli/collect.go) owns each
// construction decision — which redactor (built with its chunk size),
// which pusher (behind the run's single tunnel), the run's loaded
// checkpoint and its store, and the validated batch-size flags — so the
// constructor validates and assembles, nothing more (data-model §8; the
// in-package tests construct the struct directly over the same shape,
// which is why the type itself stays unexported).
type Options struct {
	// Redactor classifies and redacts each flushed batch through
	// RedactBatch. Nil is the unconfigured-Ollama pass-through — the
	// same nil-Redactor semantics 007's pushingEmitter applies per
	// record: batches POST unredacted, no classification failure can
	// occur, and no redaction provenance is stamped.
	Redactor *redact.Redactor

	// Pusher POSTs each flushed batch as one bare JSON array. Required.
	Pusher *push.Pusher

	// State is the run's loaded collector checkpoint — the pre-run
	// content the emitter starts from. Each acked batch swaps in the
	// promoted successor, so after any flush failure b.state is exactly
	// the last durably-acked checkpoint. Required.
	State *collector.CollectorState

	// Store persists the checkpoint after every acked batch and is the
	// base each promotion re-loads and merges into. Required.
	Store collector.StateStore

	// Out receives the batch path's progress output (FR-013, T020).
	// Nil means io.Discard.
	Out io.Writer

	// IngestBatchSize is the buffer's flush threshold: records per
	// bare-array POST. Must be >= 1; the wiring's flag validation (1..500,
	// exit 2) runs before construction, so this is defense in depth.
	IngestBatchSize int

	// RedactBatchSize is the classification chunk size the run wired
	// into the redactor through WithChunkSize — carried for the progress
	// and summary surfaces. Must be >= 1.
	RedactBatchSize int
}

// NewBatchingEmitter assembles the batched push path's RecordEmitter
// from injected collaborators (data-model §8, T018's wiring seam). It
// validates the pair invariants the pipeline depends on — pusher, state,
// and store present, both batch sizes positive — and returns the emitter
// with staged and totals initialized, ready for Emit. The caller keeps
// responsibility for end-of-run Flush: collector.RecordEmitter carries
// only Emit, so the wiring calls Flush itself after the collector's Run
// returns.
func NewBatchingEmitter(opts Options) (*batchingEmitter, error) {
	if opts.Pusher == nil {
		return nil, errors.New("batch: constructing emitter: pusher is nil")
	}
	if opts.State == nil {
		return nil, errors.New("batch: constructing emitter: state is nil")
	}
	if opts.Store == nil {
		return nil, errors.New("batch: constructing emitter: store is nil")
	}
	if opts.IngestBatchSize < 1 {
		return nil, fmt.Errorf("batch: constructing emitter: ingest batch size %d must be at least 1", opts.IngestBatchSize)
	}
	if opts.RedactBatchSize < 1 {
		return nil, fmt.Errorf("batch: constructing emitter: redact batch size %d must be at least 1", opts.RedactBatchSize)
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	return &batchingEmitter{
		staged:          make(map[string]batchStaging),
		redactor:        opts.Redactor,
		pusher:          opts.Pusher,
		state:           opts.State,
		store:           opts.Store,
		out:             out,
		ingestBatchSize: opts.IngestBatchSize,
		redactBatchSize: opts.RedactBatchSize,
		totals:          make(map[string]convTotals),
	}, nil
}

// Emit receives one record from the collector's stream and buffers it
// on the batched path (collector.RecordEmitter): it validates r
// through rawrecord.Validate before buffering — the in-memory struct
// check; ValidateBytes stays the ingest receiver's wire boundary —
// accumulates r's conversation staging — greatestSeen and, for a
// thread reply, threadLatest — and flushes when the buffer reaches
// ingestBatchSize or when r carries a different conversation ID than
// the buffered records (data-model §4's flush triggers (a) and (b)).
// Emit errors are per-conversation failures: the conversation's
// checkpoint does not advance and the error is recorded on its result
// (FR-013).
func (b *batchingEmitter) Emit(ctx context.Context, r *rawrecord.MessageRecord) error {
	if r == nil {
		return errors.New("batch: emitting record: record is nil")
	}
	if err := rawrecord.Validate(r); err != nil {
		return fmt.Errorf("batch: validating record for buffering: %w", err)
	}
	// Flush trigger (b), the conversation boundary: r starts a new
	// conversation, so the buffered one flushes before r buffers — no
	// record waits behind a conversation switch (FR-008) — which also
	// preserves the buffer's invariant that every buffered record shares
	// buf[0]'s conversation, the single-conversation shape the fill
	// check's one batch relies on. A boundary arriving on an empty
	// buffer flushes nothing.
	if len(b.buf) > 0 && b.buf[0].ConversationID != r.ConversationID {
		prev := b.buf[0].ConversationID
		if err := b.flushBuffer(ctx); err != nil {
			return fmt.Errorf("batch: flushing %s at conversation boundary: %w", prev, err)
		}
	}
	b.stage(r)
	b.buf = append(b.buf, r)
	// Flush trigger (a), the buffer fill: the buffer now carries
	// ingestBatchSize records of one conversation, so the flush POSTs
	// exactly that conversation's batch and the buffer starts over.
	if len(b.buf) >= b.ingestBatchSize {
		if err := b.flushBuffer(ctx); err != nil {
			return fmt.Errorf("batch: flushing %s at buffer fill: %w", r.ConversationID, err)
		}
	}
	return nil
}

// Flush drains the buffer at end of run (data-model §4's flush trigger
// (c)): it clones each buffered record, classifies and redacts the
// batch through redactor.RedactBatch — which chunks at the redactor's
// chunk size, so one flush's classification spans chunks with no
// per-record calls — POSTs the redacted records as one bare JSON array
// through pusher.PostBatch, and on the batch's ack promotes the staged
// advancement and Saves immediately through store so the ack is
// durable across process death (FR-008, FR-009). A RedactBatch failure
// aborts the flush before any POST — fail-closed, wrapped in
// ErrClassifierDown with the classifier's cause (FR-002, CS-006) — and
// any batch failure discards the staging without advancing state or
// Saving. Draining an empty buffer is a no-op: no classification, no
// POST, no Save (data-model §8).
//
// Flush is also the one entry point that follows the collector's own
// end-of-run Save, so a failed tail flush carries one more obligation
// the mid-run triggers never have: restoreAfterFailedFlush rolls the
// checkpoint file back to the last acked state when — and only when —
// the collector's save advanced it past records that never reached the
// archive (FR-009).
func (b *batchingEmitter) Flush(ctx context.Context) error {
	// Trigger (c) drains through the same pipeline (a) and (b) use, so a
	// conversation tail smaller than ingestBatchSize still reaches the
	// archive; flushBuffer's empty-buffer branch is the no-op, and T017's
	// promotion-and-Save landing point inside it serves all three
	// triggers.
	if err := b.flushBuffer(ctx); err != nil {
		return b.restoreAfterFailedFlush(err)
	}
	return nil
}

// stage accumulates r's conversation advancement into staged (FR-008):
// greatestSeen takes r's ts when it is the greatest seen for the
// conversation, and a thread reply — ThreadTS non-nil, the shape
// pkg/collector emits only for replies whose parent ts differs from their
// own (threadTSField) — advances threadLatest for its parent. Staging only
// accumulates here; it promotes when the batch carrying these records acks
// (flushBuffer), never before (FR-009). The staged map inits lazily so a
// struct-literal construction that omits it — the harness builds the
// data-model §8 field set directly, with no constructor — behaves exactly
// like a constructed emitter.
func (b *batchingEmitter) stage(r *rawrecord.MessageRecord) {
	if b.staged == nil {
		b.staged = make(map[string]batchStaging)
	}
	s := b.staged[r.ConversationID]
	s.greatestSeen = laterSlackTS(s.greatestSeen, r.TS)
	if r.ThreadTS != nil {
		if s.threadLatest == nil {
			s.threadLatest = make(map[string]string)
		}
		s.threadLatest[*r.ThreadTS] = laterSlackTS(s.threadLatest[*r.ThreadTS], r.TS)
	}
	b.staged[r.ConversationID] = s
}

// flushBuffer is the batch pipeline's single landing point — the one path
// every flush trigger (buffer fill, conversation boundary, end-of-run)
// drains through (data-model §4): it takes ownership of the buffer,
// classifies and redacts the batch through redactor.RedactBatch — which
// clones each buffered record and chunks the classification at the
// redactor's own chunk size, so one flush's Classify calls span chunks
// with no per-record call (FR-002) — encodes the redacted batch as one
// bare JSON array, and POSTs it through pusher.PostBatch. The batch's ack
// gate is two-layered (FR-009): PostBatch's own error return fails closed
// on transport failure, a non-200, or a response whose accounting it
// rejects, and validateAck re-derives the same policy over the returned
// push.Result before anything promotes — so a 200 with short or rejected
// accounting is an un-acked outcome: no promotion, no Save. Only then
// does the landing point run: promoteAndSave re-loads the checkpoint
// from store, merges the flushed conversation's staged advancement into
// it, persists it through store — every ack durable across process
// death (FR-008) — and swaps it in as b.state only after the Save
// succeeds, so
// a Save failure after an ack discards the promotion wholesale: the
// aborting error wraps the store's cause ("checkpoint save failed"), the
// in-memory checkpoint stays at its last durably-saved value, and the
// next run re-collects the batch from the prior last_seen_ts (spec Edge
// Cases). Every return from this function — acked or failed — consumes
// the flushed conversation's staging through the deferred delete below:
// the consume on ack keeps staging covering exactly the buffered records,
// and the discard on failure is FR-009's contract — a failed batch's
// advancement can never leak through a later conversation's Save. The
// drain precedes the pipeline, so a failed pass has already dropped the
// batch's records: they are not re-POSTed within the run, and
// re-collection is the next run's work (FR-009). Draining an empty buffer
// is a no-op — no classification, no POST, no Save (data-model §8).
func (b *batchingEmitter) flushBuffer(ctx context.Context) error {
	if len(b.buf) == 0 {
		return nil
	}
	batch := b.buf
	b.buf = nil
	// Emit's boundary flush keeps the buffer single-conversation, so
	// batch[0]'s conversation is the whole batch's, and the staging this
	// flush consumes covers exactly these records: stage and buffer append
	// together in Emit, and this deferred delete is both halves of the
	// staging lifecycle — the consume on ack (the next batch's staging
	// starts from the checkpoint it can actually advance, never merging
	// over a failed range) and the discard on failure (no failure path can
	// forget it). delete on a missing entry or nil map is a no-op, so a
	// struct-literal construction that omitted staged stays safe.
	convID := batch[0].ConversationID
	defer delete(b.staged, convID)

	return b.pushBatch(ctx, batch, convID)
}

// pushBatch is flushBuffer's pipeline half: it classifies and redacts
// the drained batch, POSTs it as one bare JSON array, and — only on the
// batch's ack — promotes the flushed conversation's staged advancement
// and Saves through store (FR-008, FR-009). Every failure path returns
// without promoting; flushBuffer owns what happens to the file after
// that.
func (b *batchingEmitter) pushBatch(ctx context.Context, batch []*rawrecord.MessageRecord, convID string) error {
	classifyStart := time.Now()
	// A nil redactor — the ollama section absent or not enabled — is the
	// unconfigured pass-through: the batch POSTs unredacted, exactly the
	// nil-Redactor semantics 007's pushingEmitter applies per record, so
	// an unconfigured Ollama keeps collect working on the batch path
	// (data-model §9 scopes redaction provenance to configured
	// redactors) and no classification failure can occur.
	redacted := batch
	var err error
	if b.redactor != nil {
		redacted, err = b.redactor.RedactBatch(ctx, batch)
	}
	classifyMs := time.Since(classifyStart).Milliseconds()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrClassifierDown, err)
	}
	rawBatch, err := marshalBatch(redacted)
	if err != nil {
		return fmt.Errorf("batch: encoding batch for push: %w", err)
	}
	result, err := b.pusher.PostBatch(ctx, rawBatch)
	if err != nil {
		return fmt.Errorf("batch: pushing batch: %w", err)
	}
	if err := validateAck(result, len(batch)); err != nil {
		return fmt.Errorf("batch: %s: %w", convID, err)
	}
	// T017's landing point: the batch acked, so promote its conversation's
	// staged advancement and Save through store — every ack durable across
	// process death (FR-008, FR-009). A Save failure returns the aborting
	// error and leaves the in-memory checkpoint at its last saved value,
	// which is the discard. Totals record only after the Save: a failed
	// batch is re-collected by the next run, so counting it here would
	// double-count on resume.
	if err := b.promoteAndSave(convID, batch); err != nil {
		return err
	}
	b.recordTotals(convID, redacted, classifyMs)
	return nil
}

// restoreAfterFailedFlush enforces FR-009's file-level contract after a
// failed end-of-run Flush: the checkpoint on disk must sit at the last
// acked state, so the next run re-collects the failed batch from the
// prior last_seen_ts. The emitter's per-ack Saves already keep it there
// mid-run, but one writer outside this emitter can advance the file
// past un-acked records: the collector's Run — which sees only Emit
// success, not the ack gate — promotes each walked conversation and
// Saves once at end of run, before the wiring's end-of-run Flush drains
// the final conversation's tail. A tail flush that then fails would
// leave that save contaminating the file with advancement for records
// that never reached the archive. The restore is gated on actual
// divergence — statesEqual compares the file's content with b.state, so
// a failed flush over an uncontaminated file (mid-run semantics, or a
// run whose collector never Saved) writes nothing and the "no Save for
// a failed batch" contract holds — and rewrites b.state, the last
// durably-acked checkpoint, only over genuinely contaminated content:
// acked batches stay advanced, the un-acked tail rolls back, and
// anything the collector's final Save carried that this emitter does
// not own (user refresh promotions) dies with the restore and re-emits
// next run, at-least-once under the ingest's content-hash dedup. A
// restore that itself fails — the same disk that just refused a Save —
// joins its error so the run reports both the flush failure and the
// file's uncertain state; the original flush error stays first for
// exit-code classification.
func (b *batchingEmitter) restoreAfterFailedFlush(err error) error {
	current, lerr := b.store.Load()
	if lerr != nil {
		return errors.Join(err, fmt.Errorf("batch: reading the checkpoint before restoring it after a failed flush: %w", lerr))
	}
	if statesEqual(current, b.state) {
		return err
	}
	if rerr := b.store.Save(b.state); rerr != nil {
		return errors.Join(err, fmt.Errorf("batch: restoring the checkpoint to its last acked state after a failed flush: %w", rerr))
	}
	return err
}

// statesEqual reports whether two checkpoints carry the same persisted
// content. It compares the JSON encodings — encoding/json sorts map
// keys, so the encoding is deterministic for the same logical content —
// which makes the comparison exactly as broad as what a Save can change
// and no broader. A marshal failure (an unencodable state) reads as
// unequal, failing safe toward the restore.
func statesEqual(a, b *collector.CollectorState) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

// promoteAndSave is the ack-gated landing point's state half (FR-008,
// FR-009, data-model §4): it re-loads the checkpoint from store, merges
// the flushed conversation's staged advancement into it, persists it
// through store — the immediate, 0600 atomic temp+rename write
// FileStateStore already provides — and swaps it in as b.state only
// after the Save succeeds. Re-loading (rather than cloning b.state) is
// what keeps every acked promotion additive: the file can hold content
// this emitter does not own — the collector's Run Saves its own
// walk-level promotions and user-refresh promotions once at end of run
// (007's save-if-advanced) — and merging into the loaded base never
// clobbers them, while promoteStaging's never-backward rules keep the
// merge order-free. The unswapped b.state is the discard mechanism for
// the spec's Save-failure-after-ack edge case (ENOSPC, permission
// denied, I/O error on the collector machine): the batch is treated as
// failed despite the ingest ack — the aborting error wraps the store's
// cause so errors.Is recovers it (CS-006) — and b.state still holds the
// last durably-saved checkpoint, so the promotion cannot leak into a
// later batch's Save or the failed-flush restore. records is the acked
// batch; latestCollectedAt derives from it the LastSeenAt the promotion
// stamps.
func (b *batchingEmitter) promoteAndSave(convID string, records []*rawrecord.MessageRecord) error {
	promoted, err := b.store.Load()
	if err != nil {
		return fmt.Errorf("batch: reloading the checkpoint before promoting %s: %w", convID, err)
	}
	promoteStaging(promoted, convID, b.staged[convID], latestCollectedAt(records))
	if err := b.store.Save(promoted); err != nil {
		return fmt.Errorf("batch: checkpoint save failed after acking %s: %w", convID, err)
	}
	b.state = promoted
	return nil
}

// promoteStaging merges one conversation's staged advancement into state
// — the batch path's re-derivation of the promote-after-success merge
// pkg/collector's Run applies per conversation (research.md §2,
// data-model §4). It restates collector.CollectorState's unexported
// promoteConversation by value — the same restatement laterSlackTS makes
// — because the never-backward rules are an externally defined contract
// each package re-derives rather than shares a seam for:
// staged.greatestSeen advances the entry's LastSeenTS only when strictly
// greater — an empty stored value sorts below every candidate, and an
// equal candidate is not an advancement — stamping lastSeenAt (the
// collected_at of the record that moved the checkpoint) only with that
// advance; each threadLatest entry creates the Threads entry for its
// parent ts or moves it only forward, never rewinding it. A conversation
// absent from the map is created: its first successful emission. The
// thread merge is order-independent — every entry merges against the
// stored value alone — so the map iteration order Go randomizes is free
// to stand.
func promoteStaging(state *collector.CollectorState, convID string, staged batchStaging, lastSeenAt string) {
	if state.Conversations == nil {
		state.Conversations = make(map[string]*collector.ConversationState)
	}
	entry := state.Conversations[convID]
	if entry == nil {
		entry = &collector.ConversationState{}
		state.Conversations[convID] = entry
	}
	// The never-backward guard, identical to the collector's: Slack ts
	// strings are fixed-width, so lexicographic > is chronological
	// comparison.
	if staged.greatestSeen > entry.LastSeenTS {
		entry.LastSeenTS = staged.greatestSeen
		entry.LastSeenAt = lastSeenAt
	}
	for threadTS, latest := range staged.threadLatest {
		if existing, ok := entry.Threads[threadTS]; ok && existing >= latest {
			continue
		}
		if entry.Threads == nil {
			entry.Threads = make(map[string]string, len(staged.threadLatest))
		}
		entry.Threads[threadTS] = latest
	}
}

// latestCollectedAt returns the collected_at of the batch's greatest-ts
// record — the value ConversationState.LastSeenAt documents itself as
// holding: "the collected_at of the record that moved the checkpoint".
// The collector's Run stamps the field from its own run clock because it
// builds the records; the batch path receives records already stamped, so
// it derives the instant from the record that would move the checkpoint —
// the same greatest-ts candidate staging accumulated. Slack ts strings
// are fixed-width, so lexicographic order is chronological order and the
// running max is the checkpoint mover.
func latestCollectedAt(records []*rawrecord.MessageRecord) string {
	var greatestTS, collectedAt string
	for _, rec := range records {
		if rec.TS > greatestTS {
			greatestTS = rec.TS
			collectedAt = rec.CollectedAt
		}
	}
	return collectedAt
}

// recordTotals accumulates the conversation's convTotals for one acked
// batch (FR-013): the batch count, the classification wall clock its
// RedactBatch call burned, and the redacted/clean split of the records
// the redactor produced — the post-classification records, whose
// Redaction block is authoritative. Totals are observability only — the
// persisted checkpoint carries advancement, never counts — and count
// acked batches alone: a failed batch's records are dropped from the run
// and re-collected by the next, so counting them would double-count on
// resume. The map inits lazily for the same reason stage's does: a
// struct-literal construction that omits it behaves exactly like a
// constructed emitter. T020 and T021 read these counters for the
// per-batch progress line and the summary's batch fields.
func (b *batchingEmitter) recordTotals(convID string, records []*rawrecord.MessageRecord, classifyMs int64) {
	if b.totals == nil {
		b.totals = make(map[string]convTotals)
	}
	totals := b.totals[convID]
	totals.batches++
	totals.classifyMs += classifyMs
	for _, rec := range records {
		if rec.Redaction.Redacted {
			totals.redacted++
		} else {
			totals.clean++
		}
	}
	b.totals[convID] = totals
}

// validateAck enforces the FR-009 ack policy over the Result PostBatch
// returned for a successful call: the batch is acknowledged only when no
// record was rejected and the reported counts account for exactly the
// batch — accepted+duplicate+rejected == batchLen, with server-counted
// duplicates acks, because the ingest's content-hash dedup is what makes
// a re-run's re-POST of an acked batch safe (spec Edge Cases). The error
// strings carry identifiers and counts only, never record content
// (MR-FR-001). push.PostBatch already fails its own call on a rejected or
// short-accounted response, so this gate is defense in depth at the
// promotion boundary — the layer that owns the checkpoint — and it
// restates pkg/push's unexported validateAck policy by value rather than
// sharing a seam, the same restatement laterSlackTS and promoteStaging
// make. A 200 with short or rejected accounting is an un-acked outcome:
// the caller promotes nothing, Saves nothing, and the batch's records are
// already gone from the buffer — never re-POSTed within the run.
func validateAck(result push.Result, batchLen int) error {
	if result.Rejected > 0 {
		return fmt.Errorf("ingest response rejected %d of %d records", result.Rejected, batchLen)
	}
	if accounted := result.Accepted + result.Duplicate + result.Rejected; accounted != batchLen {
		return fmt.Errorf("ingest response accounting mismatch: accepted %d + duplicate %d + rejected %d = %d, but the batch carries %d records",
			result.Accepted, result.Duplicate, result.Rejected, accounted, batchLen)
	}
	return nil
}

// marshalBatch encodes redacted records as the bare JSON array POST
// /ingest carries: one json.RawMessage per record, in batch order — emit
// order, which the redaction pipeline preserves. MessageRecord's
// MarshalJSON produces each element's version 1 wire form; the ingest
// receiver re-validates every element at its own boundary
// (rawrecord.ValidateBytes).
func marshalBatch(records []*rawrecord.MessageRecord) ([]json.RawMessage, error) {
	rawBatch := make([]json.RawMessage, 0, len(records))
	for _, rec := range records {
		b, err := json.Marshal(rec)
		if err != nil {
			return nil, fmt.Errorf("batch: encoding record for push: %w", err)
		}
		rawBatch = append(rawBatch, b)
	}
	return rawBatch, nil
}

// laterSlackTS returns the later of two Slack ts strings. It restates
// pkg/collector's unexported laterSlackTS by value — the same way that
// package mirrors rawrecord's idPattern — because the rule is an
// externally defined contract each package re-derives rather than shares a
// seam for. Slack pads ts values to a fixed width — seconds.microseconds —
// so lexicographic order is chronological order (research.md Decision 4);
// staging's greatest-ts and latest-reply candidates advance through the
// same rule the collector's walks apply.
func laterSlackTS(a, b string) string {
	if b > a {
		return b
	}
	return a
}
