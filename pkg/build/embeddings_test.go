package build

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/sanitize"
	"github.com/jflowers/get-out/pkg/store"
)

// The contentless-message edge cases of spec 009's User Story 3 (task
// T029): a message whose redacted text carries no content after trimming
// and sanitizing — empty Slack text, whitespace only, or a text of
// blocklisted codepoints only — produces no vector, is never returned as
// a semantic hit, and never reaches the embedder. The unit test drives
// EmbedMessages directly; the integration test drives the same rules
// through Full, because "never a semantic hit" is observable only through
// the store's Scan, which joins messages — a bare store with vectors and
// no message rows cannot express it.

// TestEmbedMessages_SkipsContentlessMessages pins the pass's skip rule
// (009 spec edge case, FR-013 parity): of six messages — two
// content-bearing and four contentless, one per shape the query path's
// validation rejects — only the two content-bearing texts reach the
// embedder, in one batch, and only they carry vectors afterward. The
// skipped four count on the result but produce neither vectors, an
// incomplete pass, nor a warning: a contentless message needs no
// backfill, because it will never have a vector.
func TestEmbedMessages_SkipsContentlessMessages(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "embed.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	emb, err := store.NewBLOBEmbeddingsStore(st, fakeEmbedDims)
	if err != nil {
		t.Fatalf("construct embeddings store: %v", err)
	}

	const (
		realOne = "a real message with content"
		realTwo = "another real message"
	)
	messages := []EmbedMessage{
		{ID: "1", Text: realOne},
		{ID: "2", Text: ""},
		{ID: "3", Text: " \t\n "},
		{ID: "4", Text: "\u202E\u200B\u200C\uFEFF"}, // bidi override and zero-width codepoints only
		{ID: "5", Text: "\x01\x02\x00\x1F"},         // blocked control characters only
		{ID: "6", Text: realTwo},
	}

	fake := newFakeEmbedder(fakeEmbedDims)
	var warn bytes.Buffer
	result, err := EmbedMessages(context.Background(), EmbedMessagesOptions{
		Embedder:   fake,
		Store:      emb,
		Sanitize:   sanitize.Sanitize,
		Messages:   messages,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		// BatchSize 2 sits between the content-bearing count (2) and the
		// message count (6), so a skip that wrongly consumed a batch slot
		// would surface as extra, partially-filled embed calls.
		BatchSize: 2,
		Warn:      &warn,
	})
	if err != nil {
		t.Fatalf("embed messages: %v", err)
	}

	if result.Embedded != 2 {
		t.Errorf("embedded = %d, want 2 (only the content-bearing messages)", result.Embedded)
	}
	if result.Skipped != 4 {
		t.Errorf("skipped = %d, want 4 (one per contentless shape)", result.Skipped)
	}
	if result.Incomplete {
		t.Errorf("incomplete = true with a healthy embedder (error %q)", result.Error)
	}
	if result.Error != "" {
		t.Errorf("error = %q, want empty", result.Error)
	}
	if got := warn.String(); got != "" {
		t.Errorf("skip emitted a warning (%q), want silence: skipping is not degradation", got)
	}

	calls, texts := fake.stats()
	if calls != 1 || texts != 2 {
		t.Errorf("embed budget: calls = %d, texts = %d, want 1 call over 2 texts (contentless texts never reach the embedder)", calls, texts)
	}
	if len(fake.texts) != 2 || fake.texts[0] != realOne || fake.texts[1] != realTwo {
		t.Errorf("embedder received %q, want exactly [%q %q]", fake.texts, realOne, realTwo)
	}

	ctx := context.Background()
	count, err := emb.Count(ctx)
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 2 {
		t.Errorf("stored vectors = %d, want 2", count)
	}
	for _, tc := range []struct {
		id   string
		text string
	}{
		{id: "1", text: realOne},
		{id: "6", text: realTwo},
	} {
		vec, model, dims, err := emb.Get(ctx, tc.id)
		if err != nil {
			t.Fatalf("get embedding %s: %v", tc.id, err)
		}
		if want := normalizedDeterministicVector(tc.text, fakeEmbedDims); !vectorsEqual(vec, want) {
			t.Errorf("message %s vector = %v, want the fake's normalized output %v", tc.id, vec, want)
		}
		if model != fakeEmbedModel || dims != fakeEmbedDims {
			t.Errorf("message %s provenance = (%q, %d), want (%q, %d)", tc.id, model, dims, fakeEmbedModel, fakeEmbedDims)
		}
	}
	for _, id := range []string{"2", "3", "4", "5"} {
		if _, _, _, err := emb.Get(ctx, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("contentless message %s: get embedding error = %v, want no row (no vector was stored)", id, err)
		}
	}
}

// TestEmbedMessages_BatchFailureWarningIsStructuredAndContentFree pins the
// batch-failure warning's payload contract (009 FR-006, review-council
// finding 4): a failed batch emits exactly one warning through the injected
// Warn seam, structured as the operator's diagnostic surface — the model,
// the dimensionality, the failed batch's message count, and the
// content-free cause — while carrying no Slack message text at all. Five
// messages batched three per call make the count assertion sharp: the
// warning names the failed batch's three, not the pass's five, because the
// two never-issued messages are the next build's backfill work, not this
// failure's blast radius.
func TestEmbedMessages_BatchFailureWarningIsStructuredAndContentFree(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "embed.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	emb, err := store.NewBLOBEmbeddingsStore(st, fakeEmbedDims)
	if err != nil {
		t.Fatalf("construct embeddings store: %v", err)
	}

	// Distinctive sentinel texts — the strings the no-content rule would
	// catch leaking — for five content-bearing messages.
	texts := []string{
		"alpha sentinel text carrying private details",
		"bravo sentinel text carrying private details",
		"charlie sentinel text carrying private details",
		"delta sentinel text carrying private details",
		"echo sentinel text carrying private details",
	}
	messages := make([]EmbedMessage, 0, len(texts))
	for i, text := range texts {
		messages = append(messages, EmbedMessage{ID: strconv.Itoa(i + 1), Text: text})
	}

	dead := &unreachableEmbedder{
		cause: errors.New(`ollama: Post "http://127.0.0.1:11434/api/embed": dial tcp 127.0.0.1:11434: connect: connection refused`),
	}
	var warn bytes.Buffer
	result, err := EmbedMessages(context.Background(), EmbedMessagesOptions{
		Embedder:   dead,
		Store:      emb,
		Sanitize:   sanitize.Sanitize,
		Messages:   messages,
		Model:      fakeEmbedModel,
		Dimensions: fakeEmbedDims,
		BatchSize:  3,
		Warn:       &warn,
	})
	if err != nil {
		t.Fatalf("embed messages: %v", err)
	}

	// The pass degrades, never errors: one failed batch recorded on the
	// result, nothing embedded, and the dead endpoint costs exactly one
	// call — the pass stops at the first failed batch.
	if !result.Incomplete {
		t.Error("incomplete = false, want true (the batch failed)")
	}
	if result.Embedded != 0 {
		t.Errorf("embedded = %d, want 0 (the failed batch stored nothing)", result.Embedded)
	}
	if result.Skipped != 0 {
		t.Errorf("skipped = %d, want 0 (the un-attempted messages are backfill work, not skips)", result.Skipped)
	}
	if !strings.Contains(result.Error, "connection refused") {
		t.Errorf("error = %q, want the embedder's content-free cause", result.Error)
	}
	if dead.calls != 1 {
		t.Errorf("embed calls = %d, want 1 (the pass stops at the first failed batch)", dead.calls)
	}

	// The warning is the structured payload the contract pins — one line,
	// every field content-free: the model, the dimensionality, the failed
	// batch's message count, and the cause.
	warning := warn.String()
	if n := strings.Count(warning, "embeddings: batch failed"); n != 1 {
		t.Errorf("batch-failure warnings = %d, want exactly one (the pass warns once, not once per remaining batch)", n)
	}
	for _, want := range []string{
		"model=" + fakeEmbedModel,
		"dimensions=" + strconv.Itoa(fakeEmbedDims),
		"messages=3",
		"error=",
		"connection refused",
	} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q does not carry %q", warning, want)
		}
	}
	// FR-006's no-content rule: the warning names the condition, never the
	// content — none of the sentinel texts may appear.
	for _, text := range texts {
		if strings.Contains(warning, text) {
			t.Errorf("warning carries the message text %q, want no Slack content", text)
		}
	}
}

// TestFullEmbeddings_ContentlessMessagesProduceNoVectors runs the same
// rule through the full build wiring (task T029's integration half): a
// new day file appends one content-bearing message and three contentless
// ones, and the rebuild embeds exactly the content-bearing one — the
// seeded six plus it — while the contentless rows store no vectors and
// never surface as Scan hits, the observable form of the spec's
// never-a-semantic-hit guarantee.
func TestFullEmbeddings_ContentlessMessagesProduceNoVectors(t *testing.T) {
	f := newSeededFixture(t)

	// One new day in ConvA carrying the four shapes the unit test covers,
	// filed as a fresh day file so its bucket read-back is exactly these
	// four rows (2026-12-03T09:00:00Z, the day after DayThree).
	const (
		day          = "2026-12-03"
		realTS       = "1796288400.000400"
		realText     = "a real message on the new day"
		collected    = "2026-12-03T09:00:30Z"
		emptyTS      = "1796288400.000100"
		spaceTS      = "1796288400.000200"
		strippedTS   = "1796288400.000300"
		strippedText = "\u202E\u200B\u200C\uFEFF"
	)
	records := []struct {
		ts   string
		text string
	}{
		{ts: emptyTS, text: ""},
		{ts: spaceTS, text: " \t\n "},
		{ts: strippedTS, text: strippedText},
		{ts: realTS, text: realText},
	}
	for _, r := range records {
		record := mustRecord(t, f, RecordSpec{
			TeamID:         f.TeamA,
			ConversationID: f.ConvA,
			TS:             r.ts,
			User:           f.UserAlice,
			Text:           r.text,
			CollectedAt:    collected,
		})
		if err := f.Append(record); err != nil {
			t.Fatalf("append %s: %v", r.ts, err)
		}
	}

	fake := newFakeEmbedder(fakeEmbedDims)
	result := fullBuildWithEmbeddings(t, f, fixtureEmbeddings(fake))

	if result.Embeddings == nil {
		t.Fatalf("embedding pass: no result with the pass enabled")
	}
	if result.Embeddings.Embedded != 7 {
		t.Errorf("embedded = %d, want 7 (the six seeded live messages plus the one new content-bearing message)", result.Embeddings.Embedded)
	}
	if result.Embeddings.Skipped != 3 {
		t.Errorf("skipped = %d, want 3 (the new day's contentless messages)", result.Embeddings.Skipped)
	}
	if result.Embeddings.Incomplete {
		t.Errorf("incomplete = true with a healthy embedder (error %q)", result.Embeddings.Error)
	}

	// The new day's bucket holds exactly the four appended rows; only the
	// content-bearing one carries a vector. MessagesInDay's row order is
	// ts-ascending, but the assertion keys by ts so it holds under any
	// order.
	st, emb := openBuiltEmbeddings(t, f)
	rows, err := st.MessagesInDay(f.ConvA, day)
	if err != nil {
		t.Fatalf("messages in day ConvA/%s: %v", day, err)
	}
	if len(rows) != 4 {
		t.Fatalf("new day bucket holds %d rows, want 4", len(rows))
	}
	realID := ""
	for _, row := range rows {
		id := idOfRow(row)
		_, _, _, getErr := emb.Get(context.Background(), id)
		switch row.TS {
		case realTS:
			if getErr != nil {
				t.Errorf("content-bearing message %s: get embedding: %v, want a stored vector", row.TS, getErr)
			} else {
				realID = id
			}
		case emptyTS, spaceTS, strippedTS:
			if !errors.Is(getErr, sql.ErrNoRows) {
				t.Errorf("contentless message %s: get embedding error = %v, want no row (no vector was stored)", row.TS, getErr)
			}
		}
	}
	if realID == "" {
		t.Fatalf("content-bearing message %s missing from the new day bucket", realTS)
	}

	// Never a semantic hit: every ConvA hit carries a vector, so the
	// contentless ids are absent from the scan's ranked results — the
	// guarantee the serving path's hydration and presentation inherit.
	count, err := emb.Count(context.Background())
	if err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 7 {
		t.Errorf("stored vectors = %d, want 7", count)
	}
	hits := rankEmbeddings(t, emb, deterministicVector("contentless probe", fakeEmbedDims), f.ConvA)
	hitIDs := make(map[string]bool, len(hits))
	for _, hit := range hits {
		hitIDs[hit.MessageID] = true
	}
	for _, row := range rows {
		if row.TS != realTS && hitIDs[idOfRow(row)] {
			t.Errorf("contentless message %s (id %s) returned as a semantic hit", row.TS, idOfRow(row))
		}
	}
	if !hitIDs[realID] {
		t.Errorf("content-bearing message %s (id %s) missing from the scan hits", realTS, realID)
	}
}
