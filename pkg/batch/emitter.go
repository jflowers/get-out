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
	"context"
	"errors"
	"io"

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
	// T015 skeleton, TDD red by mandate: the validation, buffering,
	// staging, and flush-trigger logic lands with T016; the
	// emitter_test.go matrix fails its assertions against this nil
	// return until then.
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
func (b *batchingEmitter) Flush(ctx context.Context) error {
	// T015 skeleton, TDD red by mandate: the batch pipeline — clone,
	// redact, POST, promote, Save — lands with T017; the
	// emitter_test.go matrix fails its assertions against this nil
	// return until then.
	return nil
}
