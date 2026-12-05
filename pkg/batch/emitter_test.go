package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/push"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/redact"
)

// The emitter under test is the collector.RecordEmitter decorator specs/008
// pins (plan: "a collector.RecordEmitter decorator that buffers streamed
// records ... POSTs each buffer ... and advances the collector checkpoint
// only after a batch acks"). The compile-time assertion fails the build —
// not the first test — if the type ever drifts from the seam the streaming
// collector drives it through.
var _ collector.RecordEmitter = (*batchingEmitter)(nil)

// Fixture constants shared by the record builder: one team, one user, one
// collector host, and one collection instant. Slack ts fixtures are
// fixed-width seconds.microseconds, so lexicographic order matches time
// order — the property the in-order POST assertions below depend on.
const (
	fixtureTeamID        = "T123"
	fixtureUser          = "U123"
	fixtureCollectorHost = "collector-1"
	fixtureCollectedAt   = "2026-12-05T10:00:00Z"
)

// fixtureUnconfiguredClassifier mirrors collector's unconfiguredClassifier
// constant by value: the redaction block the collector stamps on records when
// its own Redactor is nil, which is the 008 wiring — classification moves
// into the batching emitter, so records arrive at Emit carrying the
// placeholder. The constant is unexported in pkg/collector, so its value is
// matched here without an import, the same way redact matches
// config.DefaultOllamaModel without importing pkg/config.
const fixtureUnconfiguredClassifier = "unconfigured"

// fakeClassifier is the batch tests' Classifier double: it counts calls,
// records the texts each call received, and classifies everything clean with
// the CategoryNone category the redactor accepts. errorsByCall scripts a
// failure for a zero-based call index — the fail-closed scenarios arm it the
// way ingestRecorder arms failBatch — while unscripted calls stay clean.
// RedactBatch calls it synchronously on the test's goroutine, so — like
// pkg/redact's fakeClassifier — it needs no locking. The recording is what
// makes the flush-trigger contract observable: nothing may reach the
// classifier before a flush, and each flush classifies exactly the texts it
// buffered.
type fakeClassifier struct {
	// calls counts Classify invocations.
	calls int

	// texts records a copy of the text slice each call received, in call
	// order.
	texts [][]string

	// errorsByCall maps a zero-based call index to the error that call must
	// return instead of results. An unscripted (or nil-map) call classifies
	// clean.
	errorsByCall map[int]error
}

// The fake must satisfy the seam it doubles; this compile-time proof fails
// the test build if fakeClassifier drifts from redact.Classifier.
var _ redact.Classifier = (*fakeClassifier)(nil)

// Classify implements redact.Classifier with the clean-result default: one
// non-sensitive result per text, in input order — unless the call's index is
// scripted in errorsByCall, in which case it returns that error after
// recording the call, so the fail-closed scenarios can assert both that the
// batch reached classification and that classification refused it.
func (f *fakeClassifier) Classify(_ context.Context, texts []string) ([]redact.ClassifyResult, error) {
	f.calls++
	f.texts = append(f.texts, append([]string(nil), texts...))
	if err := f.errorsByCall[f.calls-1]; err != nil {
		return nil, err
	}
	results := make([]redact.ClassifyResult, len(texts))
	for i := range results {
		results[i] = redact.ClassifyResult{
			Sensitive:  false,
			Categories: []string{rawrecord.CategoryNone},
			Classifier: "fake-guardian",
		}
	}
	return results, nil
}

// postedRecord is the slice of a posted record the flush assertions need:
// which conversation and which message, in arrival position. The emitter
// validates records before buffering (T016) and the redactor re-validates
// its outputs, so re-decoding the full record here would re-test
// rawrecord, not the emitter.
type postedRecord struct {
	ConversationID string                  `json:"conversation_id"`
	TS             string                  `json:"ts"`
	Redaction      rawrecord.RedactionInfo `json:"redaction"`
}

// ingestRecorder is a stand-in ingest receiver: an httptest server that
// decodes each bare-array POST /ingest body into postedRecords and answers
// with the ack push's FR-009 policy accepts — accepted equal to the batch
// length, no rejections, counts accounting for the whole batch. The handler
// runs on the server's goroutine while assertions run on the test's, so the
// batch log is mutex-guarded and the handler reports with t.Errorf (never
// Fatalf, which must run on the test goroutine).
type ingestRecorder struct {
	server *httptest.Server
	url    string

	mu      sync.Mutex
	batches [][]postedRecord

	// failing holds the zero-based indices of POSTed batches the recorder
	// must answer with the un-acked outcome instead of an ack; failBatch
	// arms it. Guarded by mu like batches.
	failing map[int]bool
}

// newIngestRecorder starts the recorder and registers its shutdown with the
// test.
func newIngestRecorder(t *testing.T) *ingestRecorder {
	t.Helper()
	rec := &ingestRecorder{}
	rec.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("ingest recorder: request method = %s, want POST", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/ingest" {
			t.Errorf("ingest recorder: request path = %s, want /ingest", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var batch []postedRecord
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Errorf("ingest recorder: decoding batch body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rec.mu.Lock()
		rec.batches = append(rec.batches, batch)
		fail := rec.failing[len(rec.batches)-1]
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			// The un-acked outcome FR-008 names: HTTP succeeds while the
			// ack accounting rejects the whole batch. Answering 200 with
			// rejections — rather than a 5xx, which the push client
			// retries with backoff — keeps the failure immediate and
			// probes the ack gate at its deepest point: transport said
			// yes, accounting said no.
			if err := json.NewEncoder(w).Encode(push.Result{
				Rejected: len(batch),
				Errors:   []push.RecordError{{Index: 0, Reason: "fixture rejection"}},
			}); err != nil {
				t.Errorf("ingest recorder: encoding rejection response: %v", err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(push.Result{Accepted: len(batch)}); err != nil {
			t.Errorf("ingest recorder: encoding ack response: %v", err)
		}
	}))
	t.Cleanup(rec.server.Close)
	rec.url = rec.server.URL + "/ingest"
	return rec
}

// batchCount reports how many batches have been POSTed so far.
func (rec *ingestRecorder) batchCount() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.batches)
}

// batch returns a copy of the index-th posted batch, failing the test when
// that batch does not exist — usually the follow-up to a batchCount
// assertion that already reported the real count.
func (rec *ingestRecorder) batch(t *testing.T, index int) []postedRecord {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if index < 0 || index >= len(rec.batches) {
		t.Fatalf("ingest recorder: batch %d requested, but %d batches were recorded", index, len(rec.batches))
	}
	return append([]postedRecord(nil), rec.batches[index]...)
}

// failBatch directs the recorder to answer the index-th POSTed batch with
// the un-acked outcome (see the handler). The batch is still recorded, so
// batchCount and batch keep describing everything the emitter POSTed —
// acked or not.
func (rec *ingestRecorder) failBatch(index int) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.failing == nil {
		rec.failing = make(map[int]bool)
	}
	rec.failing[index] = true
}

// emitterRecord builds a contract-valid MessageRecord for Emit: the 18-key
// version 1 shape rawrecord.Validate enforces, a redaction block stamped
// with the collector's unconfigured placeholder (the 008 wiring described
// above), and a real content_sha256 over the record's own raw object. Emit
// is specified to validate before buffering (T016), so a fixture the record
// contract would reject would fail the test for the wrong reason.
func emitterRecord(t *testing.T, conversationID, ts, text string) *rawrecord.MessageRecord {
	t.Helper()
	raw := json.RawMessage(fmt.Sprintf(`{"type":"message","ts":%q,"user":%q,"text":%q}`, ts, fixtureUser, text))
	return &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         fixtureTeamID,
		ConversationID: conversationID,
		TS:             ts,
		User:           stringPtr(fixtureUser),
		Text:           stringPtr(text),
		Redaction: rawrecord.RedactionInfo{
			Redacted:     false,
			Categories:   []string{},
			Classifier:   fixtureUnconfiguredClassifier,
			ClassifiedAt: fixtureCollectedAt,
		},
		CollectedAt:   fixtureCollectedAt,
		CollectorHost: fixtureCollectorHost,
		ContentSHA256: mustContentHash(t, raw),
		Raw:           raw,
	}
}

// mustContentHash computes the rawrecord digest of rawMsg, failing the test
// when it cannot: a fixture raw the record contract would reject fails the
// test for the wrong reason. It mirrors the mustContentHash helpers in
// pkg/rawrecord's and pkg/redact's own tests, so the fixture digest is
// exactly the digest the record contract expects.
func mustContentHash(t *testing.T, rawMsg json.RawMessage) string {
	t.Helper()
	digest, err := rawrecord.ContentHash(rawMsg)
	if err != nil {
		t.Fatalf("ContentHash(fixture raw): %v", err)
	}
	return digest
}

// stringPtr returns a pointer to s — the nullable-field shape the record
// schema's pointer fields (user, text) require.
func stringPtr(s string) *string {
	return &s
}

// emitterThreadRecord builds a contract-valid thread-reply MessageRecord
// for Emit: the emitterRecord shape plus the parent pointer — thread_ts on
// both the record and its raw object, mirroring rawrecord's own
// thread-reply fixture, with the content hash recomputed over the
// thread-carrying raw. Thread replies are what populate a batchStaging's
// threadLatest: the reply's ts is the thread's latest-reply candidate,
// keyed by the parent's thread_ts.
func emitterThreadRecord(t *testing.T, conversationID, ts, parentTS, text string) *rawrecord.MessageRecord {
	t.Helper()
	raw := json.RawMessage(fmt.Sprintf(`{"type":"message","ts":%q,"thread_ts":%q,"user":%q,"text":%q}`, ts, parentTS, fixtureUser, text))
	record := emitterRecord(t, conversationID, ts, text)
	record.Raw = raw
	record.ContentSHA256 = mustContentHash(t, raw)
	record.ThreadTS = stringPtr(parentTS)
	return record
}

// emitterHarness wires one batchingEmitter against plan.md's unit-test
// tier: a fakeClassifier behind a real Redactor, a real Pusher pointed at
// an httptest ingest recorder, and a StateStore supplying the run's
// collector state — a MemoryStateStore (FR-021) by default, or the
// FileStateStore and Save-failing wrapper the state tests substitute. The
// emitter is built as a struct literal over
// the data-model §8 field set because §8 pins the shape but no constructor:
// buf starts nil, staged is initialized non-nil so a lazy-init and a
// constructor-init implementation both pass, and the per-conversation
// totals fields stay zero. These tests depend only on the pinned fields.
type emitterHarness struct {
	emitter    *batchingEmitter
	classifier *fakeClassifier
	ingest     *ingestRecorder

	// store is the StateStore the emitter persists each acked batch
	// through; the state tests assert on what it holds after every ack.
	store collector.StateStore
}

// newEmitterHarness builds the harness with the given batch sizes over a
// fresh MemoryStateStore and a fresh ingest recorder. The flush-trigger and
// state tests keep redactBatchSize comfortably above the ingest batch size
// so one flush is exactly one Classify call — chunk boundaries are T013's
// subject, not these tests'.
func newEmitterHarness(t *testing.T, ingestBatchSize, redactBatchSize int) *emitterHarness {
	t.Helper()
	return newEmitterHarnessSharing(t, ingestBatchSize, redactBatchSize, newIngestRecorder(t), &collector.MemoryStateStore{})
}

// newEmitterHarnessWithStore builds the harness over a caller-chosen
// StateStore with a fresh ingest recorder — the seam the state tests need.
// A FileStateStore over a t.TempDir() makes the on-disk
// collector-state.json directly assertable after each ack, and a
// Save-failing wrapper drives the spec's Save-failure-after-ack edge case.
// The store supplies the run's starting state (Load) and receives every
// per-ack Save.
func newEmitterHarnessWithStore(t *testing.T, ingestBatchSize, redactBatchSize int, store collector.StateStore) *emitterHarness {
	t.Helper()
	return newEmitterHarnessSharing(t, ingestBatchSize, redactBatchSize, newIngestRecorder(t), store)
}

// newEmitterHarnessSharing is the general harness constructor: it wires one
// batchingEmitter over the given ingest recorder and StateStore. The re-run
// scenarios share both — a re-run is a fresh emitter and classifier (a new
// process) POSTing to the same still-running ingest and Loading the
// checkpoint the aborted run left persisted.
func newEmitterHarnessSharing(t *testing.T, ingestBatchSize, redactBatchSize int, ingest *ingestRecorder, store collector.StateStore) *emitterHarness {
	t.Helper()
	classifier := &fakeClassifier{}
	redactor, err := redact.NewRedactor(classifier, redact.WithChunkSize(redactBatchSize))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	pusher, err := push.New(push.Options{
		IngestURL: ingest.url,
		Client:    ingest.server.Client(),
	})
	if err != nil {
		t.Fatalf("push.New: %v", err)
	}
	state, err := store.Load()
	if err != nil {
		t.Fatalf("StateStore.Load: %v", err)
	}
	emitter := &batchingEmitter{
		staged:          make(map[string]batchStaging),
		redactor:        redactor,
		pusher:          pusher,
		state:           state,
		store:           store,
		out:             io.Discard,
		ingestBatchSize: ingestBatchSize,
		redactBatchSize: redactBatchSize,
	}
	return &emitterHarness{
		emitter:    emitter,
		classifier: classifier,
		ingest:     ingest,
		store:      store,
	}
}

// emit drives one Emit and fails the test on its error, so the trigger
// scenarios read as the sequence they describe.
func (h *emitterHarness) emit(t *testing.T, r *rawrecord.MessageRecord) {
	t.Helper()
	if err := h.emitter.Emit(context.Background(), r); err != nil {
		t.Fatalf("Emit(%s %s): %v", r.ConversationID, r.TS, err)
	}
}

// flush drives one Flush and fails the test on its error.
func (h *emitterHarness) flush(t *testing.T) {
	t.Helper()
	if err := h.emitter.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

// flushErr drives one Flush and returns its error. The failure scenarios
// that reach the redaction pipeline at end-of-run — a tail batch classified
// by Flush rather than by a buffer fill — must read the aborting error
// rather than fail the test on it, so they drive the same Flush path
// through this variant instead of flush.
func (h *emitterHarness) flushErr() error {
	return h.emitter.Flush(context.Background())
}

// buffered asserts the number of records waiting in the emitter's buffer.
func (h *emitterHarness) buffered(t *testing.T, want int) {
	t.Helper()
	if got := len(h.emitter.buf); got != want {
		t.Errorf("buffered records = %d, want %d", got, want)
	}
}

// emitErr drives one Emit and returns its error. The failure scenarios —
// the un-acked batch and the Save failure after an ack — must read the
// aborting error rather than fail the test on it, so they drive the same
// Emit path through this variant instead of emit.
func (h *emitterHarness) emitErr(r *rawrecord.MessageRecord) error {
	return h.emitter.Emit(context.Background(), r)
}

// saves reports how many Save calls the harness's MemoryStateStore
// persisted — the in-memory form of counting the state file's rewrites
// (FR-021). It fails the test on any other store type, because the count
// is only observable on the memory double.
func (h *emitterHarness) saves(t *testing.T) int {
	t.Helper()
	store, ok := h.store.(*collector.MemoryStateStore)
	if !ok {
		t.Fatalf("harness store is %T, want *collector.MemoryStateStore for save counting", h.store)
	}
	return store.Writes
}

// loadedState returns the store's persisted view of the checkpoint — what a
// re-run would Load — failing the test when the store cannot be read.
func (h *emitterHarness) loadedState(t *testing.T) *collector.CollectorState {
	t.Helper()
	state, err := h.store.Load()
	if err != nil {
		t.Fatalf("loading persisted state: %v", err)
	}
	return state
}

// lastSeen returns the conversation's persisted LastSeenTS, or "" when the
// conversation has no checkpoint yet — the first-run shape.
func lastSeen(state *collector.CollectorState, conversationID string) string {
	entry := state.Conversations[conversationID]
	if entry == nil {
		return ""
	}
	return entry.LastSeenTS
}

// persistedEntry returns the persisted checkpoint entry for conversationID,
// failing the test when the conversation was never promoted: the callers
// assert promoted values, so absence is the failure to report.
func persistedEntry(t *testing.T, state *collector.CollectorState, conversationID string) *collector.ConversationState {
	t.Helper()
	entry := state.Conversations[conversationID]
	if entry == nil {
		t.Fatalf("conversation %s has no persisted checkpoint entry, want one", conversationID)
	}
	return entry
}

// posted builds one expected postedRecord for a batch assertion.
func posted(conversationID, ts string) postedRecord {
	return postedRecord{ConversationID: conversationID, TS: ts}
}

// assertPostedBatch compares one posted batch against the expected
// (conversation, ts) sequence — emit order, which the redaction pipeline
// preserves and the bare-array POST carries. The comparison is
// field-by-field because postedRecord's redaction block carries a slice
// (Categories), which makes the struct non-comparable with ==.
func assertPostedBatch(t *testing.T, got, want []postedRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("posted batch has %d records, want %d: got %+v", len(got), len(want), got)
	}
	for i, wantRec := range want {
		if got[i].ConversationID != wantRec.ConversationID || got[i].TS != wantRec.TS {
			t.Errorf("posted record %d = %+v, want %+v", i, got[i], wantRec)
		}
	}
}

// TestBatchingEmitter_FlushesWhenBufferFills covers flush trigger (a) from
// data-model §4: the buffer reaching ingestBatchSize POSTs exactly that
// batch as one bare array, in emit order, then resumes buffering. Below the
// threshold nothing may leave — no POST and no Classify call — because
// classification happens per flush, not per record, which is the point of
// the batched backfill.
func TestBatchingEmitter_FlushesWhenBufferFills(t *testing.T) {
	h := newEmitterHarness(t, 3, 100)

	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	h.buffered(t, 2)
	if got := h.ingest.batchCount(); got != 0 {
		t.Errorf("batches POSTed = %d after filling 2 of 3 buffer slots, want 0", got)
	}
	if h.classifier.calls != 0 {
		t.Errorf("classifier calls = %d before any flush, want 0", h.classifier.calls)
	}

	h.emit(t, emitterRecord(t, "C100", "1712150400.000300", "third message"))
	h.buffered(t, 0)
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the buffer filled, want 1", got)
	}
	assertPostedBatch(t, h.ingest.batch(t, 0), []postedRecord{
		posted("C100", "1712150400.000100"),
		posted("C100", "1712150400.000200"),
		posted("C100", "1712150400.000300"),
	})
	if h.classifier.calls != 1 {
		t.Fatalf("classifier calls = %d after one flush, want 1", h.classifier.calls)
	}
	if got := len(h.classifier.texts[0]); got != 3 {
		t.Errorf("first Classify call carried %d texts, want the 3 buffered records", got)
	}

	// The buffer starts over: a fourth record waits without a second POST.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000400", "fourth message"))
	h.buffered(t, 1)
	if got := h.ingest.batchCount(); got != 1 {
		t.Errorf("batches POSTed = %d after one slot refilled, want 1", got)
	}
}

// TestBatchingEmitter_FlushesOnConversationBoundary covers flush trigger
// (b): an Emit carrying a different conversation ID flushes the previous
// conversation's buffered records first, so nothing waits behind a
// conversation switch (FR-008 — no buffered record stays un-POSTed at the
// end of a conversation). A boundary arriving on an empty buffer must not
// POST.
func TestBatchingEmitter_FlushesOnConversationBoundary(t *testing.T) {
	h := newEmitterHarness(t, 3, 100)

	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	h.buffered(t, 2)

	// Switching conversations flushes C100's two buffered records — and
	// only those; C200's record is buffered, not mixed into the flush.
	h.emit(t, emitterRecord(t, "C200", "1712150400.000300", "third message"))
	h.buffered(t, 1)
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the conversation boundary, want 1", got)
	}
	assertPostedBatch(t, h.ingest.batch(t, 0), []postedRecord{
		posted("C100", "1712150400.000100"),
		posted("C100", "1712150400.000200"),
	})
	if h.classifier.calls != 1 {
		t.Errorf("classifier calls = %d after the boundary flush, want 1", h.classifier.calls)
	}

	// C200's records fill the buffer on their own and flush at three.
	h.emit(t, emitterRecord(t, "C200", "1712150400.000400", "fourth message"))
	h.emit(t, emitterRecord(t, "C200", "1712150400.000500", "fifth message"))
	h.buffered(t, 0)
	if got := h.ingest.batchCount(); got != 2 {
		t.Fatalf("batches POSTed = %d after C200 filled the buffer, want 2", got)
	}
	assertPostedBatch(t, h.ingest.batch(t, 1), []postedRecord{
		posted("C200", "1712150400.000300"),
		posted("C200", "1712150400.000400"),
		posted("C200", "1712150400.000500"),
	})
	if h.classifier.calls != 2 {
		t.Errorf("classifier calls = %d after two flushes, want 2", h.classifier.calls)
	}

	// A boundary arriving on an empty buffer is a no-op: C300 buffers alone.
	h.emit(t, emitterRecord(t, "C300", "1712150400.000600", "sixth message"))
	h.buffered(t, 1)
	if got := h.ingest.batchCount(); got != 2 {
		t.Errorf("batches POSTed = %d after a boundary on an empty buffer, want 2 (no empty POST)", got)
	}
	if h.classifier.calls != 2 {
		t.Errorf("classifier calls = %d after a boundary on an empty buffer, want 2", h.classifier.calls)
	}
}

// TestBatchingEmitter_FlushesAtRunEnd covers flush trigger (c): the
// end-of-run Flush drains a partially filled buffer — a conversation tail
// smaller than ingestBatchSize still reaches the archive — and a second
// Flush on an empty buffer is a no-op: no POST, no Classify call, no error
// (data-model §8: "no-op when buf empty").
func TestBatchingEmitter_FlushesAtRunEnd(t *testing.T) {
	h := newEmitterHarness(t, 3, 100)

	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	h.buffered(t, 2)
	if got := h.ingest.batchCount(); got != 0 {
		t.Errorf("batches POSTed = %d before Flush, want 0", got)
	}

	h.flush(t)
	h.buffered(t, 0)
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after Flush, want 1", got)
	}
	assertPostedBatch(t, h.ingest.batch(t, 0), []postedRecord{
		posted("C100", "1712150400.000100"),
		posted("C100", "1712150400.000200"),
	})
	if h.classifier.calls != 1 {
		t.Errorf("classifier calls = %d after Flush, want 1", h.classifier.calls)
	}

	// Draining an empty buffer is a no-op, not an empty POST.
	h.flush(t)
	h.buffered(t, 0)
	if got := h.ingest.batchCount(); got != 1 {
		t.Errorf("batches POSTed = %d after a second Flush, want 1 (empty-buffer no-op)", got)
	}
	if h.classifier.calls != 1 {
		t.Errorf("classifier calls = %d after a second Flush, want 1 (empty-buffer no-op)", h.classifier.calls)
	}
}

// TestBatchingEmitter_ClassifiesInChunksNotPerRecord covers the classifier
// invocation discipline of one push cycle (spec.md's US1 acceptance
// scenario 2, FR-002): with the batch path active, 200 messages collected
// in one cycle invoke the classifier at most ceil(200 / chunkSize 100) = 2
// times instead of 200 — classification runs once per redactor chunk, never
// once per message, which is the collapse that makes the ~80K-message
// backfill affordable (~80K Ollama calls to ~800 at chunkSize 100). The
// sibling flush tests keep redactBatchSize above the ingest batch size so
// one flush is exactly one Classify call; this test crosses the chunk
// boundary on purpose — the buffer (ingestBatchSize 200) holds two chunks'
// worth of records, so the flush's classification spans chunks. FR-002's
// other halves are pinned alongside the bound: every one of the 200 texts
// still reaches the classifier exactly once, and no call carries more than
// chunkSize texts. The output side is asserted only as far as proving the
// cycle completed — one bare-array POST of all 200 records; emit-order POST
// content is TestBatchingEmitter_FlushesWhenBufferFills's subject, and
// redaction provenance is pkg/redact's.
func TestBatchingEmitter_ClassifiesInChunksNotPerRecord(t *testing.T) {
	const (
		records   = 200 // one push cycle's worth (spec US1 scenario 2)
		chunkSize = 100 // texts per Classify call (the harness's redactBatchSize)
	)
	h := newEmitterHarness(t, records, chunkSize)

	// 200 distinct texts in one conversation, so the coverage assertion
	// below can tell a skipped message from a duplicated one; the ts
	// fixtures stay fixed-width so lexicographic order matches time order
	// like every other fixture in this file. The 200th Emit fills the
	// buffer, so the push cycle completes inside the loop.
	wantTexts := make([]string, records)
	for i := range wantTexts {
		wantTexts[i] = fmt.Sprintf("message %03d", i+1)
		h.emit(t, emitterRecord(t, "C100", fmt.Sprintf("1712150400.%06d", i+1), wantTexts[i]))
	}

	h.buffered(t, 0)
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the %d-record cycle, want 1 (one push cycle, one bare-array POST)", got, records)
	}
	if got := len(h.ingest.batch(t, 0)); got != records {
		t.Errorf("posted batch carries %d records, want %d (every buffered record reached the ingest)", got, records)
	}

	// The headline bound: at most ceil(records/chunkSize) Classify calls
	// for the cycle — 2 here, not the 200 a per-record path would issue.
	maxCalls := (records + chunkSize - 1) / chunkSize
	if h.classifier.calls > maxCalls {
		t.Errorf("classifier calls = %d for one %d-record cycle at chunkSize %d, want at most %d (classification is per chunk, not per record)", h.classifier.calls, records, chunkSize, maxCalls)
	}

	// FR-002's chunk cap and coverage, read off what the classifier saw:
	// no call carries more than chunkSize texts, and the calls concatenated
	// in call order classified exactly the cycle's texts, in emit order —
	// no message skipped, none classified twice. Together with the bound
	// above, the chunks are exactly the 100+100 split.
	gotTexts := make([]string, 0, records)
	for call, texts := range h.classifier.texts {
		if len(texts) > chunkSize {
			t.Errorf("Classify call %d carried %d texts, want at most the %d-text chunk size", call, len(texts), chunkSize)
		}
		gotTexts = append(gotTexts, texts...)
	}
	if len(gotTexts) != len(wantTexts) {
		t.Fatalf("classified texts = %d across %d calls, want %d (every message classified exactly once)", len(gotTexts), h.classifier.calls, len(wantTexts))
	}
	for i, want := range wantTexts {
		if gotTexts[i] != want {
			t.Errorf("classified text %d = %q, want %q (chunks are contiguous and in emit order)", i, gotTexts[i], want)
		}
	}
}

// errSaveFailure is the sentinel error the failing store's Save returns.
// The emitter's aborting error must carry the store's cause — the spec's
// Save-failure edge case requires a "checkpoint save failed" error naming
// the cause — and errors.Is against the sentinel is the assertion that
// pins the wrapping (CS-006).
var errSaveFailure = errors.New("simulated checkpoint save failure: no space left on device")

// failingSaveStore wraps a StateStore whose next Save can be armed to fail
// — the Save-failure-after-ack fixture from the spec's edge cases (ENOSPC,
// permission denied, I/O error on the collector machine). Load always
// delegates, so the run starts from real persisted state. An armed Save
// fails without touching the inner store — nothing was persisted — then
// disarms itself, so a re-run through the same wrapper saves normally,
// exactly as a re-run against a freed disk would. Flush runs
// synchronously on the test's goroutine, so — like fakeClassifier — the
// wrapper needs no locking.
type failingSaveStore struct {
	inner    collector.StateStore
	failNext bool
}

// The wrapper satisfies the seam it doubles; this compile-time proof keeps
// it from drifting from collector.StateStore.
var _ collector.StateStore = (*failingSaveStore)(nil)

// Load delegates to the inner store (StateStore).
func (s *failingSaveStore) Load() (*collector.CollectorState, error) {
	return s.inner.Load()
}

// Save persists through the inner store unless armed, in which case it
// fails with errSaveFailure and disarms (StateStore).
func (s *failingSaveStore) Save(state *collector.CollectorState) error {
	if s.failNext {
		s.failNext = false
		return errSaveFailure
	}
	return s.inner.Save(state)
}

// TestBatchingEmitter_PromotesStagedStatePerAckedBatch covers the ack-gated
// half of data-model §4's state contract (FR-008): Emit accumulates the
// conversation's staging — greatestSeen plus the per-thread latest reply —
// but nothing reaches the persisted checkpoint until the batch's POST acks,
// and each ack promotes and Saves immediately, so the checkpoint after the
// first ack reflects exactly the first batch, never a later batch's
// records. A trailing Flush over an empty buffer must not Save again —
// nothing advanced, so nothing is written (FR-019's skip rule).
func TestBatchingEmitter_PromotesStagedStatePerAckedBatch(t *testing.T) {
	h := newEmitterHarness(t, 3, 100)

	// Below the flush threshold the run holds staging but no advancement:
	// the greatest ts and the thread's latest reply are observed, and the
	// persisted checkpoint still shows nothing for the conversation.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "parent message"))
	h.emit(t, emitterThreadRecord(t, "C100", "1712150400.000200", "1712150400.000100", "thread reply"))
	h.buffered(t, 2)
	if got := h.emitter.staged["C100"].greatestSeen; got != "1712150400.000200" {
		t.Errorf("staged greatestSeen = %q after two emissions, want 1712150400.000200 (staging accumulates per Emit, greatest ts wins)", got)
	}
	if got := h.emitter.staged["C100"].threadLatest["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf(`staged threadLatest["1712150400.000100"] = %q, want the reply ts 1712150400.000200`, got)
	}
	if got := h.saves(t); got != 0 {
		t.Errorf("saves = %d before any batch acked, want 0 (promotion is ack-gated)", got)
	}
	if got := lastSeen(h.loadedState(t), "C100"); got != "" {
		t.Errorf("persisted C100 last_seen_ts = %q before any batch acked, want the first-run empty value", got)
	}

	// The third record fills the buffer: the batch POSTs, acks, and the
	// staged advancement promotes into the persisted checkpoint.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000300", "third message"))
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the buffer filled, want 1", got)
	}
	if got := h.saves(t); got != 1 {
		t.Fatalf("saves = %d after one acked batch, want 1 (Save per acked batch)", got)
	}
	entry := persistedEntry(t, h.loadedState(t), "C100")
	if entry.LastSeenTS != "1712150400.000300" {
		t.Errorf("persisted last_seen_ts = %q after the first ack, want 1712150400.000300 (the batch's greatest ts)", entry.LastSeenTS)
	}
	if entry.LastSeenAt != fixtureCollectedAt {
		t.Errorf("persisted last_seen_at = %q, want the records' collected_at %q", entry.LastSeenAt, fixtureCollectedAt)
	}
	if got := entry.Threads["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf(`persisted threads["1712150400.000100"] = %q, want the reply ts 1712150400.000200`, got)
	}

	// The next batch advances the same conversation again; the thread map
	// is untouched by records that are not replies of that thread.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000400", "fourth message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000500", "fifth message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000600", "sixth message"))
	if got := h.ingest.batchCount(); got != 2 {
		t.Fatalf("batches POSTed = %d after the second buffer fill, want 2", got)
	}
	if got := h.saves(t); got != 2 {
		t.Fatalf("saves = %d after two acked batches, want 2", got)
	}
	entry = persistedEntry(t, h.loadedState(t), "C100")
	if entry.LastSeenTS != "1712150400.000600" {
		t.Errorf("persisted last_seen_ts = %q after the second ack, want 1712150400.000600", entry.LastSeenTS)
	}
	if got := entry.Threads["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf(`persisted threads["1712150400.000100"] = %q after the second ack, want the unchanged reply ts 1712150400.000200`, got)
	}

	// A trailing Flush over the now-empty buffer is a state no-op too:
	// nothing advanced since the last ack, so nothing is written.
	h.flush(t)
	if got := h.saves(t); got != 2 {
		t.Errorf("saves = %d after a trailing empty Flush, want 2 (no Save when nothing advanced)", got)
	}
}

// TestBatchingEmitter_StateFileReflectsEachAckedBatch covers the durable
// half of data-model §4's state contract: every acked batch Saves
// immediately, so the on-disk collector-state.json reflects each ack as it
// happens — a process death after the first ack leaves that batch's
// checkpoint on disk, and the re-run starts from it (FR-009: an
// interrupted run loses at most the un-acked in-flight batch). The test
// reads the file's bytes directly and Loads through a second FileStateStore
// — a new store instance over the same file is a new process's view.
func TestBatchingEmitter_StateFileReflectsEachAckedBatch(t *testing.T) {
	dir := t.TempDir()
	store, err := collector.NewFileStateStore(dir)
	if err != nil {
		t.Fatalf("NewFileStateStore: %v", err)
	}
	h := newEmitterHarnessWithStore(t, 2, 100, store)

	// A first run that has acked nothing must not have created the file:
	// zero batches, zero Saves (FR-008's zero-batches clause).
	if _, err := os.Stat(store.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state file %s exists before any batch acked (stat error %v), want it absent", store.Path, err)
	}

	// readStateFile returns the state file's current bytes and their
	// decoded checkpoint.
	readStateFile := func() ([]byte, *collector.CollectorState) {
		data, err := os.ReadFile(store.Path)
		if err != nil {
			t.Fatalf("reading state file %s: %v", store.Path, err)
		}
		var persisted collector.CollectorState
		if err := json.Unmarshal(data, &persisted); err != nil {
			t.Fatalf("decoding state file %s: %v", store.Path, err)
		}
		return data, &persisted
	}

	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the first buffer fill, want 1", got)
	}
	firstBytes, firstState := readStateFile()
	if got := lastSeen(firstState, "C100"); got != "1712150400.000200" {
		t.Errorf("state file last_seen_ts = %q after the first ack, want 1712150400.000200 (each ack is durable immediately)", got)
	}
	// The process-death checkpoint: a fresh store — the re-run's process —
	// Loads the acked batch's advancement from disk.
	fresh, err := collector.NewFileStateStore(dir)
	if err != nil {
		t.Fatalf("NewFileStateStore for the re-run view: %v", err)
	}
	freshState, err := fresh.Load()
	if err != nil {
		t.Fatalf("fresh store Load: %v", err)
	}
	if got := lastSeen(freshState, "C100"); got != "1712150400.000200" {
		t.Errorf("freshly loaded last_seen_ts = %q after the first ack, want 1712150400.000200", got)
	}

	h.emit(t, emitterRecord(t, "C100", "1712150400.000300", "third message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000400", "fourth message"))
	if got := h.ingest.batchCount(); got != 2 {
		t.Fatalf("batches POSTed = %d after the second buffer fill, want 2", got)
	}
	secondBytes, secondState := readStateFile()
	if got := lastSeen(secondState, "C100"); got != "1712150400.000400" {
		t.Errorf("state file last_seen_ts = %q after the second ack, want 1712150400.000400", got)
	}
	if bytes.Equal(firstBytes, secondBytes) {
		t.Error("state file bytes are unchanged after the second ack, want the advanced checkpoint rewritten")
	}
}

// TestBatchingEmitter_DiscardsStagingOnUnackedBatch covers data-model §4's
// failure half (FR-008): a batch the ingest does not ack — here a 200 whose
// accounting rejects the whole batch, the sharpest form, because the HTTP
// call itself succeeded — advances nothing: its staging is discarded, no
// Save runs, and the conversation stays absent from the persisted
// checkpoint. The discard must also hold across later batches: the
// RecordEmitter contract fails the conversation, not the run, so the run
// continues with other conversations, and a later conversation's successful
// Save must not leak the failed conversation's discarded staging into the
// checkpoint.
func TestBatchingEmitter_DiscardsStagingOnUnackedBatch(t *testing.T) {
	h := newEmitterHarness(t, 2, 100)
	h.ingest.failBatch(1) // the second POSTed batch is answered with rejections

	// C100's batch acks: promoted and saved.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	if got := h.saves(t); got != 1 {
		t.Fatalf("saves = %d after C100's acked batch, want 1", got)
	}

	// C200's batch is rejected: the Emit driving the flush surfaces the
	// error (the conversation fails; the run continues), and nothing about
	// C200 reaches the checkpoint.
	h.emit(t, emitterRecord(t, "C200", "1712150400.000300", "third message"))
	if err := h.emitErr(emitterRecord(t, "C200", "1712150400.000400", "fourth message")); err == nil {
		t.Fatal("Emit driving the rejected batch returned nil error, want the batch failure surfaced to the conversation")
	}
	if got := h.saves(t); got != 1 {
		t.Errorf("saves = %d after a batch that was not acked, want 1 (no Save for a failed batch)", got)
	}
	if entry := h.loadedState(t).Conversations["C200"]; entry != nil {
		t.Errorf("C200 has a persisted checkpoint %+v after its batch was rejected, want none (staging discarded)", entry)
	}

	// The run continues with C300 (per-conversation failure isolation):
	// its batch acks, promotes, and saves — and C200 stays absent, proving
	// the discarded staging did not leak through the later Save. The
	// failed batch's records are also not re-POSTed within the run:
	// re-collection is the next run's work (FR-009).
	h.emit(t, emitterRecord(t, "C300", "1712150400.000500", "fifth message"))
	h.emit(t, emitterRecord(t, "C300", "1712150400.000600", "sixth message"))
	if got := h.ingest.batchCount(); got != 3 {
		t.Fatalf("batches POSTed = %d after three buffer fills, want 3 (the failed batch's records are not re-POSTed in-run)", got)
	}
	if got := h.saves(t); got != 2 {
		t.Fatalf("saves = %d after two acked batches, want 2", got)
	}
	loaded := h.loadedState(t)
	if got := lastSeen(loaded, "C100"); got != "1712150400.000200" {
		t.Errorf("persisted C100 last_seen_ts = %q, want 1712150400.000200 (the acked batch's checkpoint is intact)", got)
	}
	if entry := loaded.Conversations["C200"]; entry != nil {
		t.Errorf("C200 has a persisted checkpoint %+v after a later conversation's Save, want the discarded staging to stay discarded", entry)
	}
	if got := lastSeen(loaded, "C300"); got != "1712150400.000600" {
		t.Errorf("persisted C300 last_seen_ts = %q, want 1712150400.000600", got)
	}
}

// errOllamaDown is the sentinel error the failing classifier's Classify
// returns: Ollama unreachable mid-run (US4 scenario 3), the shape pkg/ollama
// surfaces as a POST failure. The text deliberately carries a transport
// needle ("connection refused") that internal/cli's transport heuristic
// would class as exit 5, so the assertions below can pin that the exit-6
// class travels in the ErrClassifierDown sentinel rather than in the
// message text.
var errOllamaDown = errors.New("fake classifier: POST http://127.0.0.1:11434: connection refused")

// TestBatchingEmitter_FailsClosedOnRedactionError covers data-model §4's
// fail-closed contract (FR-002): a RedactBatch failure aborts the flush
// before any POST — the unredacted batch must not reach the ingest — and
// advances no state: the staging is discarded, no Save runs, and the
// conversation stays absent from the persisted checkpoint (FR-008), so the
// next run re-collects the batch (FR-009). The aborting error must wrap both
// ErrClassifierDown and the classifier's cause (CS-006). ErrClassifierDown
// is the exit-6 class marker (FR-011): the emitter owns the sentinel because
// internal/cli cannot — T018 wires internal/cli over pkg/batch, so the
// dependency only runs one way — making it the counterpart of 007's
// unexported errClassifierDown, which pushingEmitter wrapped every
// RedactBatch failure in. The sentinel travels through the collector's
// ConversationError wrapping to the CLI's exit-code mapping, which checks
// the classifier class before its transport heuristic — so an Ollama-down
// error whose text says "connection refused" stays exit 6, not exit 5. The
// discard must hold across later batches (per-conversation failure
// isolation), and the failed batch's records are not re-POSTed within the
// run.
func TestBatchingEmitter_FailsClosedOnRedactionError(t *testing.T) {
	h := newEmitterHarness(t, 2, 100)
	h.classifier.errorsByCall = map[int]error{0: errOllamaDown}

	// The first C100 record buffers; the second fills the buffer, the flush
	// classifies the batch, and classification fails. The Emit driving the
	// flush surfaces the error, and nothing about C100 leaves the process.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	err := h.emitErr(emitterRecord(t, "C100", "1712150400.000200", "second message"))
	if err == nil {
		t.Fatal("Emit driving the redaction-failed flush returned nil error, want the failure surfaced to the conversation")
	}
	if !errors.Is(err, ErrClassifierDown) {
		t.Errorf("aborting error = %v, want it to wrap ErrClassifierDown (the exit-6 class the CLI layer detects with errors.Is)", err)
	}
	if !errors.Is(err, errOllamaDown) {
		t.Errorf("aborting error = %v, want it to wrap the classifier's cause (errors.Is errOllamaDown, CS-006)", err)
	}
	if got := h.ingest.batchCount(); got != 0 {
		t.Fatalf("batches POSTed = %d after the redaction failure, want 0 (fail-closed: no unredacted POST, FR-002)", got)
	}
	if h.classifier.calls != 1 {
		t.Errorf("classifier calls = %d, want 1 (the batch reached classification; classification refused it)", h.classifier.calls)
	}
	if got := h.saves(t); got != 0 {
		t.Errorf("saves = %d after the redaction failure, want 0 (no state advance)", got)
	}
	if entry := h.loadedState(t).Conversations["C100"]; entry != nil {
		t.Errorf("C100 has a persisted checkpoint %+v after the redaction failure, want none (staging discarded)", entry)
	}

	// The run continues with C200 (per-conversation failure isolation): its
	// batch classifies clean, POSTs, acks, and saves — and C100 stays absent,
	// proving the discarded staging did not leak through the later Save. The
	// failed batch's records are also not re-POSTed within the run (FR-009).
	h.emit(t, emitterRecord(t, "C200", "1712150400.000300", "third message"))
	h.emit(t, emitterRecord(t, "C200", "1712150400.000400", "fourth message"))
	if got := h.ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after C200's buffer filled, want 1 (the failed batch's records are not re-POSTed in-run)", got)
	}
	assertPostedBatch(t, h.ingest.batch(t, 0), []postedRecord{
		posted("C200", "1712150400.000300"),
		posted("C200", "1712150400.000400"),
	})
	if got := h.saves(t); got != 1 {
		t.Fatalf("saves = %d after C200's acked batch, want 1", got)
	}
	loaded := h.loadedState(t)
	if entry := loaded.Conversations["C100"]; entry != nil {
		t.Errorf("C100 has a persisted checkpoint %+v after a later conversation's Save, want the discarded staging to stay discarded", entry)
	}
	if got := lastSeen(loaded, "C200"); got != "1712150400.000400" {
		t.Errorf("persisted C200 last_seen_ts = %q, want 1712150400.000400", got)
	}

	// The Flush-driven form of the same failure — a tail batch classified at
	// end-of-run rather than at a buffer fill — fails closed the same way:
	// the error carries ErrClassifierDown, no POST, no Save, no promotion,
	// and the buffer drains without retaining the failed batch's records.
	h.classifier.errorsByCall = map[int]error{2: errOllamaDown}
	h.emit(t, emitterRecord(t, "C300", "1712150400.000500", "fifth message"))
	err = h.flushErr()
	if err == nil {
		t.Fatal("Flush driving the redaction-failed tail batch returned nil error, want the failure surfaced to the run")
	}
	if !errors.Is(err, ErrClassifierDown) {
		t.Errorf("aborting Flush error = %v, want it to wrap ErrClassifierDown", err)
	}
	if got := h.ingest.batchCount(); got != 1 {
		t.Errorf("batches POSTed = %d after the tail batch's redaction failure, want 1 (fail-closed: no unredacted POST, FR-002)", got)
	}
	if got := h.saves(t); got != 1 {
		t.Errorf("saves = %d after the tail batch's redaction failure, want 1 (no state advance)", got)
	}
	if entry := h.loadedState(t).Conversations["C300"]; entry != nil {
		t.Errorf("C300 has a persisted checkpoint %+v after the redaction failure, want none (staging discarded)", entry)
	}
	h.buffered(t, 0)

	// A later end-of-run Flush over the now-empty buffer is the no-op: it
	// must succeed and must neither re-classify nor re-POST the dropped
	// batch.
	h.flush(t)
	if got := h.ingest.batchCount(); got != 1 {
		t.Errorf("batches POSTed = %d after the post-failure Flush, want 1 (the failed tail batch is dropped, not re-POSTed)", got)
	}
	if h.classifier.calls != 3 {
		t.Errorf("classifier calls = %d after the post-failure Flush, want 3 (the failed tail batch is dropped, not re-classified)", h.classifier.calls)
	}
}

// TestBatchingEmitter_SaveFailureAfterAckDiscardsPromotion covers the
// spec's Save-failure-after-ack edge case: when the per-batch Save fails
// after the ingest has already acked (ENOSPC, permission denied, I/O error
// on the collector machine), the batch is treated as failed despite the
// ack — the Emit driving the flush aborts with an error carrying the save
// failure's cause (the signal the CLI layer escalates to the run-aborting
// exit 1), the promotion is discarded so the checkpoint does not advance,
// and the earlier acked batch's checkpoint stays durable. The unchanged
// checkpoint is what makes the re-run re-collect the batch (FR-009): the
// next run's oldest bound comes from the persisted last_seen_ts, so the
// failed batch's records are fetched and POSTed again, where the ingest's
// content-hash dedup absorbs the duplicate.
func TestBatchingEmitter_SaveFailureAfterAckDiscardsPromotion(t *testing.T) {
	inner := &collector.MemoryStateStore{}
	store := &failingSaveStore{inner: inner}
	h := newEmitterHarnessWithStore(t, 2, 100, store)

	// The first batch acks and saves: the checkpoint is durable at the
	// second record's ts.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "first message"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "second message"))
	if got := inner.Writes; got != 1 {
		t.Fatalf("saves = %d after the first acked batch, want 1", got)
	}
	if got := lastSeen(h.loadedState(t), "C100"); got != "1712150400.000200" {
		t.Fatalf("persisted last_seen_ts = %q after the first ack, want 1712150400.000200", got)
	}

	// The second batch acks at the ingest, but the store's Save fails:
	// the run aborts with an error naming the cause, and the checkpoint
	// stays at the first batch's value — the earlier ack's durability is
	// exactly what the interrupted run keeps.
	store.failNext = true
	h.emit(t, emitterRecord(t, "C100", "1712150400.000300", "third message"))
	err := h.emitErr(emitterRecord(t, "C100", "1712150400.000400", "fourth message"))
	if err == nil {
		t.Fatal("Emit driving the batch whose Save failed returned nil error, want the run to abort")
	}
	if !errors.Is(err, errSaveFailure) {
		t.Errorf("aborting error = %v, want it to wrap the store's save failure (errors.Is errSaveFailure)", err)
	}
	if got := h.ingest.batchCount(); got != 2 {
		t.Errorf("batches POSTed = %d, want 2 (the ingest acked the batch; the failure was the local Save)", got)
	}
	if got := inner.Writes; got != 1 {
		t.Errorf("saves = %d after the Save failure, want 1 (the failed Save persisted nothing)", got)
	}
	if got := lastSeen(h.loadedState(t), "C100"); got != "1712150400.000200" {
		t.Errorf("persisted last_seen_ts = %q after the Save failure, want 1712150400.000200 (promotion discarded, checkpoint not advanced)", got)
	}

	// The re-run: a fresh emitter over the same ingest and the same
	// persisted checkpoint re-collects the failed batch's records — they
	// POST again — and this time the Save succeeds, so the resume
	// completes past them.
	rerun := newEmitterHarnessSharing(t, 2, 100, h.ingest, h.store)
	rerun.emit(t, emitterRecord(t, "C100", "1712150400.000300", "third message"))
	rerun.emit(t, emitterRecord(t, "C100", "1712150400.000400", "fourth message"))
	if got := h.ingest.batchCount(); got != 3 {
		t.Errorf("batches POSTed = %d after the re-run, want 3 (the failed batch re-collected and re-POSTed)", got)
	}
	if got := inner.Writes; got != 2 {
		t.Errorf("saves = %d after the re-run's acked batch, want 2", got)
	}
	if got := lastSeen(h.loadedState(t), "C100"); got != "1712150400.000400" {
		t.Errorf("persisted last_seen_ts = %q after the re-run, want 1712150400.000400 (the resume completes)", got)
	}
}

// TestBatchingEmitter_EmptyRunLeavesStateFileByteEqual covers FR-008's
// byte-equal invariant at the file level (SC-002): an empty run — zero
// records emitted, so zero batches flushed — never Saves, and the state
// file's bytes come through the run unchanged. The emitter's contribution
// is the no-op Flush: draining an empty buffer at end-of-run must not
// write.
func TestBatchingEmitter_EmptyRunLeavesStateFileByteEqual(t *testing.T) {
	dir := t.TempDir()
	store, err := collector.NewFileStateStore(dir)
	if err != nil {
		t.Fatalf("NewFileStateStore: %v", err)
	}
	// Seed a checkpoint the empty run must leave untouched.
	if err := store.Save(&collector.CollectorState{
		Conversations: map[string]*collector.ConversationState{
			"C100": {LastSeenTS: "1712150400.000100", LastSeenAt: fixtureCollectedAt},
		},
	}); err != nil {
		t.Fatalf("seeding state file: %v", err)
	}
	before, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("reading seeded state file: %v", err)
	}

	h := newEmitterHarnessWithStore(t, 2, 100, store)
	h.flush(t) // end-of-run drain over an empty buffer
	if got := h.ingest.batchCount(); got != 0 {
		t.Errorf("batches POSTed = %d on an empty run, want 0", got)
	}

	after, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("reading state file after the empty run: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("state file changed on an empty run: before %d bytes, after %d bytes, want byte-equal (no Save when nothing advanced)", len(before), len(after))
	}
}

// TestNewBatchingEmitter pins the construction seam the wiring (T018)
// drives: NewBatchingEmitter validates the pipeline's pair invariants —
// pusher, state, and store present, both batch sizes positive — rejects
// each with an error naming the violation, and on the happy path returns
// an emitter satisfying collector.RecordEmitter with staged and totals
// initialized and Out defaulted to io.Discard.
func TestNewBatchingEmitter(t *testing.T) {
	ingest := newIngestRecorder(t)
	store := &collector.MemoryStateStore{}
	state, err := store.Load()
	if err != nil {
		t.Fatalf("MemoryStateStore.Load: %v", err)
	}
	pusher, err := push.New(push.Options{
		IngestURL: ingest.url,
		Client:    ingest.server.Client(),
	})
	if err != nil {
		t.Fatalf("push.New: %v", err)
	}
	valid := Options{
		Pusher:          pusher,
		State:           state,
		Store:           store,
		IngestBatchSize: 2,
		RedactBatchSize: 100,
	}

	cases := []struct {
		name    string
		mutate  func(*Options)
		wantErr string
	}{
		{"pusher nil", func(o *Options) { o.Pusher = nil }, "pusher is nil"},
		{"state nil", func(o *Options) { o.State = nil }, "state is nil"},
		{"store nil", func(o *Options) { o.Store = nil }, "store is nil"},
		{"ingest batch size zero", func(o *Options) { o.IngestBatchSize = 0 }, "ingest batch size 0 must be at least 1"},
		{"redact batch size zero", func(o *Options) { o.RedactBatchSize = 0 }, "redact batch size 0 must be at least 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := valid
			tc.mutate(&opts)
			emitter, err := NewBatchingEmitter(opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("NewBatchingEmitter error = %v, want an error containing %q", err, tc.wantErr)
			}
			if emitter != nil {
				t.Errorf("NewBatchingEmitter returned emitter %v alongside its error, want nil", emitter)
			}
		})
	}

	emitter, err := NewBatchingEmitter(valid)
	if err != nil {
		t.Fatalf("NewBatchingEmitter(valid): %v", err)
	}
	var asRecordEmitter collector.RecordEmitter = emitter
	_ = asRecordEmitter
	if emitter.staged == nil {
		t.Errorf("constructed emitter staged map is nil, want initialized")
	}
	if emitter.totals == nil {
		t.Errorf("constructed emitter totals map is nil, want initialized")
	}
	if emitter.out != io.Writer(io.Discard) {
		t.Errorf("constructed emitter out = %v, want io.Discard when Options.Out is nil", emitter.out)
	}
}

// TestBatchingEmitter_NilRedactorPostsUnredacted pins the batch path's
// nil-Redactor pass-through — 007's unconfigured-Ollama semantics
// preserved on the batch path (data-model §9 scopes redaction
// provenance to configured redactors): with no redactor, a buffer-fill
// flush POSTs the records exactly as emitted — their original
// unconfigured-classifier redaction stamp, unmutated, no classification
// running — and the ack still promotes and Saves the checkpoint.
func TestBatchingEmitter_NilRedactorPostsUnredacted(t *testing.T) {
	ingest := newIngestRecorder(t)
	store := &collector.MemoryStateStore{}
	state, err := store.Load()
	if err != nil {
		t.Fatalf("MemoryStateStore.Load: %v", err)
	}
	pusher, err := push.New(push.Options{
		IngestURL: ingest.url,
		Client:    ingest.server.Client(),
	})
	if err != nil {
		t.Fatalf("push.New: %v", err)
	}
	emitter, err := NewBatchingEmitter(Options{
		State:           state,
		Store:           store,
		Pusher:          pusher,
		IngestBatchSize: 2,
		RedactBatchSize: 100,
	})
	if err != nil {
		t.Fatalf("NewBatchingEmitter: %v", err)
	}

	first := emitterRecord(t, "C100", "1712150400.000100", "first message")
	second := emitterRecord(t, "C100", "1712150400.000200", "second message")
	for _, r := range []*rawrecord.MessageRecord{first, second} {
		if err := emitter.Emit(context.Background(), r); err != nil {
			t.Fatalf("Emit(%s %s): %v", r.ConversationID, r.TS, err)
		}
	}
	if got := ingest.batchCount(); got != 1 {
		t.Fatalf("batches POSTed = %d after the buffer filled, want 1 (nil redactor still pushes)", got)
	}
	for i, want := range []*rawrecord.MessageRecord{first, second} {
		got := ingest.batches[0][i]
		if got.ConversationID != want.ConversationID || got.TS != want.TS {
			t.Errorf("posted record %d = %s %s, want %s %s (emit order preserved)", i, got.ConversationID, got.TS, want.ConversationID, want.TS)
		}
		if got.Redaction.Classifier != fixtureUnconfiguredClassifier {
			t.Errorf("posted record %d redaction classifier = %q, want the record's own %q (nil redactor passes records through unredacted, no stamp)", i, got.Redaction.Classifier, fixtureUnconfiguredClassifier)
		}
		if got.Redaction.Redacted {
			t.Errorf("posted record %d marked redacted under a nil redactor, want unredacted pass-through", i)
		}
	}
	persisted, err := store.Load()
	if err != nil {
		t.Fatalf("loading persisted state: %v", err)
	}
	if got := lastSeen(persisted, "C100"); got != "1712150400.000200" {
		t.Errorf("persisted last_seen_ts = %q after the acked unredacted batch, want 1712150400.000200 (nil redactor still ack-gates promotion)", got)
	}
}

// TestBatchingEmitter_FailedTailFlushRestoresLastAckedState pins the
// FR-009 file-level contract after a failed end-of-run Flush: the
// collector's Run sees only Emit success — Emit buffers, the ack gate
// comes later — so it promotes each walked conversation and Saves once
// at end of run, before the wiring's Flush drains the final
// conversation's tail. A tail flush that then fails must not leave that
// save advancing the checkpoint past records that never reached the
// archive: the restore rewrites the last acked state over the
// contamination, so the acked advancement survives, the un-acked tail
// rolls back, and the next run re-collects it from the prior
// last_seen_ts.
func TestBatchingEmitter_FailedTailFlushRestoresLastAckedState(t *testing.T) {
	h := newEmitterHarness(t, 3, 100)

	// Three records fill, flush, ack, and Save: the checkpoint is
	// durably at the third record's ts.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "one"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "two"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000300", "three"))
	if got := h.saves(t); got != 1 {
		t.Fatalf("saves = %d after the first acked batch, want 1", got)
	}
	// A fourth record buffers as the conversation's un-flushed tail.
	h.emit(t, emitterRecord(t, "C100", "1712150400.000400", "four"))
	h.buffered(t, 1)

	// The collector's end-of-run Save: Run saw the tail's Emit succeed,
	// so its walk-level promotion writes ts .000400 into the file before
	// the wiring's Flush drains the tail. This is the contamination the
	// restore exists to undo.
	walkLevel := h.loadedState(t)
	walkLevel.Conversations["C100"].LastSeenTS = "1712150400.000400"
	if err := h.store.Save(walkLevel); err != nil {
		t.Fatalf("simulating the collector's end-of-run Save: %v", err)
	}
	if got := lastSeen(h.loadedState(t), "C100"); got != "1712150400.000400" {
		t.Fatalf("contamination setup: persisted last_seen_ts = %q, want 1712150400.000400", got)
	}

	// The tail flush fails: the classifier is down on its second call
	// (the first classified the acked batch).
	h.classifier.errorsByCall = map[int]error{1: errOllamaDown}
	err := h.flushErr()
	if !errors.Is(err, ErrClassifierDown) {
		t.Fatalf("failed tail Flush error = %v, want it to wrap ErrClassifierDown", err)
	}

	// The restore rolled the file back to the last acked state: the
	// acked .000300 advancement survives, the un-acked .000400
	// contamination is gone, and the next run re-collects the tail.
	if got := lastSeen(h.loadedState(t), "C100"); got != "1712150400.000300" {
		t.Errorf("persisted last_seen_ts = %q after the failed tail flush, want 1712150400.000300 (the collector's walk-level promotion of un-acked records rolled back)", got)
	}
}

// TestBatchingEmitter_AckedBatchPreservesForeignCheckpointContent pins
// the Load-merge promotion base: the collector's end-of-run Save can
// persist content this emitter does not own — user refresh promotions
// (007's refreshUsers) — and a later acked batch's Save must not
// clobber it. promoteAndSave re-loads the file and merges the batch's
// staging into it, so every ack is additive over everything already
// persisted, never a rewrite of what b.state alone remembers.
func TestBatchingEmitter_AckedBatchPreservesForeignCheckpointContent(t *testing.T) {
	h := newEmitterHarness(t, 2, 100)

	h.emit(t, emitterRecord(t, "C100", "1712150400.000100", "one"))
	h.emit(t, emitterRecord(t, "C100", "1712150400.000200", "two")) // fill: ack and Save

	// The collector's user refresh lands in the file between the two
	// conversations' batches — foreign content the emitter never staged.
	// UserState values are User.Updated — Unix seconds.
	withUsers := h.loadedState(t)
	withUsers.Users = collector.UserState{"U00000001": 1764906000}
	if err := h.store.Save(withUsers); err != nil {
		t.Fatalf("simulating the collector's user refresh Save: %v", err)
	}

	h.emit(t, emitterRecord(t, "C200", "1712150400.000100", "three"))
	h.emit(t, emitterRecord(t, "C200", "1712150400.000200", "four")) // fill: ack and Save

	final := h.loadedState(t)
	if got := lastSeen(final, "C100"); got != "1712150400.000200" {
		t.Errorf("persisted C100 last_seen_ts = %q, want 1712150400.000200 (earlier ack intact)", got)
	}
	if got := lastSeen(final, "C200"); got != "1712150400.000200" {
		t.Errorf("persisted C200 last_seen_ts = %q, want 1712150400.000200 (new ack promoted)", got)
	}
	if got, ok := final.Users["U00000001"]; !ok || got != 1764906000 {
		t.Errorf("foreign user promotion = %v (present: %t), want U00000001 at 1764906000 to survive the acked batch's Save", final.Users, ok)
	}
}
