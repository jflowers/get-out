package redact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// blockingClassifier is a Classifier that sleeps for the given delay before
// returning a result, to exercise the wall-clock deadline path without
// relying on real network latency. It records calls like fakeClassifier so
// chunk counts remain observable.
type blockingClassifier struct {
	delay   time.Duration
	calls   int
	results []ClassifyResult
	err     error
	texts   [][]string
}

func (b *blockingClassifier) Classify(ctx context.Context, texts []string) ([]ClassifyResult, error) {
	b.calls++
	b.texts = append(b.texts, append([]string(nil), texts...))
	if b.delay > 0 {
		select {
		case <-time.After(b.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if b.err != nil {
		return nil, b.err
	}
	if len(b.results) > 0 {
		// Return configured results truncated to input length.
		n := min(len(b.results), len(texts))
		out := make([]ClassifyResult, len(texts))
		for i := range texts {
			if i < n {
				out[i] = b.results[i]
			} else {
				out[i] = b.results[0]
			}
		}
		return out, nil
	}
	out := make([]ClassifyResult, len(texts))
	for i := range out {
		out[i] = ClassifyResult{Sensitive: false, Categories: []string{rawrecord.CategoryNone}, Classifier: defaultModel}
	}
	return out, nil
}

// TestRedactBatch_Chunking verifies the 100-message chunking contract
// (MR-FR-001 batching): texts are sent in chunks of at most 100 per
// Classify call, and results map back by positional index.
func TestRedactBatch_Chunking(t *testing.T) {
	cases := []struct {
		name      string
		count     int
		chunkSize int
		wantCalls int
	}{
		{name: "150 messages chunked into 2 calls", count: 150, chunkSize: 100, wantCalls: 2},
		{name: "200 messages chunked into 2 calls", count: 200, chunkSize: 100, wantCalls: 2},
		{name: "200 messages with chunkSize 80 chunked into 3 calls", count: 200, chunkSize: 80, wantCalls: 3},
		{name: "100 messages exactly one call", count: 100, chunkSize: 100, wantCalls: 1},
		{name: "101 messages chunked into 2 calls", count: 101, chunkSize: 100, wantCalls: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
			r, err := NewRedactor(fake, WithClock(contractClock), WithChunkSize(tc.chunkSize))
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}
			inputs := make([]*rawrecord.MessageRecord, tc.count)
			for i := range inputs {
				inputs[i] = batchTestRecord(t, fmt.Sprintf("message %d", i))
			}
			out, err := r.RedactBatch(context.Background(), inputs)
			if err != nil {
				t.Fatalf("RedactBatch: %v", err)
			}
			if len(out) != tc.count {
				t.Fatalf("len(out) = %d, want %d", len(out), tc.count)
			}
			if fake.calls != tc.wantCalls {
				t.Errorf("classifier calls = %d, want %d", fake.calls, tc.wantCalls)
			}
			// Verify all texts were sent in order across chunks.
			var seen []string
			for _, chunk := range fake.texts {
				seen = append(seen, chunk...)
			}
			if len(seen) != tc.count {
				t.Fatalf("total texts sent = %d, want %d", len(seen), tc.count)
			}
			for i, text := range seen {
				if want := fmt.Sprintf("message %d", i); text != want {
					t.Errorf("texts[%d] = %q, want %q", i, text, want)
				}
			}
			// Chunk sizes: all but last are exactly chunkSize.
			for i, chunk := range fake.texts {
				if i < len(fake.texts)-1 && len(chunk) != tc.chunkSize {
					t.Errorf("chunk %d size = %d, want %d", i, len(chunk), tc.chunkSize)
				}
				if len(chunk) > tc.chunkSize {
					t.Errorf("chunk %d size = %d exceeds chunkSize %d", i, len(chunk), tc.chunkSize)
				}
			}
		})
	}
}

func TestRedactBatch_EmptyBatchZeroCalls(t *testing.T) {
	fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	for _, tc := range []struct {
		name  string
		batch []*rawrecord.MessageRecord
	}{
		{name: "nil batch", batch: nil},
		{name: "empty batch", batch: []*rawrecord.MessageRecord{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake.calls = 0
			fake.texts = nil
			out, err := r.RedactBatch(context.Background(), tc.batch)
			if err != nil {
				t.Fatalf("RedactBatch: %v", err)
			}
			if out == nil {
				t.Fatal("RedactBatch returned nil, want empty non-nil slice")
			}
			if len(out) != 0 {
				t.Errorf("len(out) = %d, want 0", len(out))
			}
			if fake.calls != 0 {
				t.Errorf("classifier calls = %d, want 0", fake.calls)
			}
		})
	}
}

func TestRedactBatch_NilRecordFailClosed(t *testing.T) {
	fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, "hello"),
		nil,
		batchTestRecord(t, "world"),
	}
	out, err := r.RedactBatch(context.Background(), inputs)
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on nil record")
	}
	if !strings.Contains(err.Error(), "nil message record at index 1 of 3") {
		t.Errorf("error = %q, want it to name index 1 of 3", err.Error())
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	// Nil record is a programming error, not a permanent redaction failure;
	// it must NOT wrap ErrInvalidCategory.
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error wraps ErrInvalidCategory for nil record, want no sentinel")
	}
	// Classifier must not have been invoked when input validation fails.
	if fake.calls != 0 {
		t.Errorf("classifier calls = %d, want 0 (input validation precedes classification)", fake.calls)
	}
}

func TestRedactBatch_CardinalityMismatchFailClosed(t *testing.T) {
	fake := &fakeClassifier{
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
		dropResults:   1,
	}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, "a"),
		batchTestRecord(t, "b"),
	}
	out, err := r.RedactBatch(context.Background(), inputs)
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on cardinality mismatch")
	}
	if !strings.Contains(err.Error(), "returned 1 results for 2 texts") {
		t.Errorf("error = %q, want it to name the mismatched counts", err.Error())
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	// Cardinality mismatch is retryable, not permanent.
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error wraps ErrInvalidCategory for cardinality mismatch, want retryable")
	}
	if fake.calls != 1 {
		t.Errorf("classifier calls = %d, want 1", fake.calls)
	}
}

func TestRedactBatch_PerMessageTruncation(t *testing.T) {
	// Use a small budget (10 bytes) so the test exercises truncation cheaply.
	const budget = 10
	longText := strings.Repeat("a", 100)
	// Multi-byte text: 5 two-byte é runes = 10 bytes, plus one more rune would exceed.
	multiByteText := strings.Repeat("é", 20) // 40 bytes

	cases := []struct {
		name         string
		text         string
		wantSentLen  int
		wantSentText string
	}{
		{
			name:         "ascii text truncated to budget",
			text:         longText,
			wantSentLen:  budget,
			wantSentText: strings.Repeat("a", budget),
		},
		{
			name:         "multi-byte text truncated on UTF-8 boundary",
			text:         multiByteText,
			wantSentLen:  budget,
			wantSentText: strings.Repeat("é", 5), // 5*2=10 bytes
		},
		{
			name:         "short text passes through unchanged",
			text:         "hi",
			wantSentLen:  2,
			wantSentText: "hi",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
			r, err := NewRedactor(fake, WithClock(contractClock), WithMaxTextBytes(budget))
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}
			input := batchTestRecord(t, tc.text)
			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err != nil {
				t.Fatalf("RedactBatch: %v", err)
			}
			if len(out) != 1 {
				t.Fatalf("len(out) = %d, want 1", len(out))
			}
			// The classifier received the truncated text.
			if len(fake.texts) != 1 || len(fake.texts[0]) != 1 {
				t.Fatalf("classifier texts = %v, want one chunk with one text", fake.texts)
			}
			if got := fake.texts[0][0]; got != tc.wantSentText {
				t.Errorf("classifier text = %q (len %d), want %q (len %d)", got, len(got), tc.wantSentText, tc.wantSentLen)
			}
			if len(fake.texts[0][0]) != tc.wantSentLen {
				t.Errorf("classifier text len = %d, want %d", len(fake.texts[0][0]), tc.wantSentLen)
			}
			// The output record keeps the original full text (truncation is for
			// classification input only, not storage).
			if out[0].Text == nil || *out[0].Text != tc.text {
				t.Errorf("output Text = %v, want original %q", out[0].Text, tc.text)
			}
		})
	}
}

func TestRedactBatch_UnknownCategoryFailClosed(t *testing.T) {
	cases := []struct {
		name     string
		category string
	}{
		{name: "unknown single category", category: "salary"},
		{name: "empty category", category: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := batchTestRecord(t, "quarterly numbers")
			fake := &fakeClassifier{
				byText: map[string]ClassifyResult{
					"quarterly numbers": fixedResult(true, tc.category),
				},
				defaultResult: fixedResult(false, rawrecord.CategoryNone),
			}
			r, err := NewRedactor(fake, WithClock(contractClock))
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}
			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err == nil {
				t.Fatal("RedactBatch error = nil, want fail-closed on unknown category")
			}
			if !errors.Is(err, ErrInvalidCategory) {
				t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
			}
			if out != nil {
				t.Errorf("RedactBatch returned %d records, want nil", len(out))
			}
		})
	}
}

func TestRedactBatch_ChunkAtomicity(t *testing.T) {
	// Batch of 3 with chunkSize 2: first chunk (2 texts) succeeds, second chunk (1 text) fails.
	// The entire batch must fail with no records.
	classifyErr := errors.New("ollama: connection refused")
	fake := &fakeClassifier{
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
		errorsByCall:  map[int]error{1: classifyErr},
	}
	r, err := NewRedactor(fake, WithClock(contractClock), WithChunkSize(2))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, "a"),
		batchTestRecord(t, "b"),
		batchTestRecord(t, "c"),
	}
	out, err := r.RedactBatch(context.Background(), inputs)
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed when second chunk fails")
	}
	if !errors.Is(err, classifyErr) {
		t.Errorf("error = %v, want it to wrap the classifier error", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil (chunk atomicity)", len(out))
	}
	if fake.calls != 2 {
		t.Errorf("classifier calls = %d, want 2 (first chunk succeeded, second failed)", fake.calls)
	}
	// No partial results leaked: the batch is atomic.
}

func TestRedactBatch_ContextPropagation(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "sentinel")
	fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	input := batchTestRecord(t, "hello")
	_, err = r.RedactBatch(ctx, []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(fake.contexts) != 1 {
		t.Fatalf("contexts recorded = %d, want 1", len(fake.contexts))
	}
	// The classifier receives a timeout-derived child of the caller's context,
	// so the value propagates even though the context identity differs.
	if got := fake.contexts[0].Value(ctxKey{}); got != "sentinel" {
		t.Errorf("context value = %v, want sentinel", got)
	}
}

func TestRedactBatch_CancelledContextFailClosed(t *testing.T) {
	fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	input := batchTestRecord(t, "hello")
	out, err := r.RedactBatch(ctx, []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error wraps ErrInvalidCategory for context cancellation, want retryable")
	}
}

func TestRedactBatch_DeadlineExceeded(t *testing.T) {
	// Use a short wall-clock and a slow classifier. The deadline should fire
	// before classification completes.
	slow := &blockingClassifier{
		delay: 200 * time.Millisecond,
	}
	r, err := NewRedactor(slow, WithClock(contractClock), WithClassifyTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	input := batchTestRecord(t, "hello")
	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on deadline exceeded")
	}
	// The error should be a deadline exceeded (either context.DeadlineExceeded
	// from the timeout context).
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want DeadlineExceeded", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error wraps ErrInvalidCategory for deadline, want retryable")
	}
}

func TestRedactBatch_RawStrippingForRichMessage(t *testing.T) {
	// A message with blocks/attachments/files must have all contract-minimum
	// raw fields stripped after redaction.
	text := "sensitive content in raw"
	raw := json.RawMessage(fmt.Sprintf(
		`{"type":"message","ts":"1234567890.000200","user":"U123","text":%q,`+
			`"blocks":[{"type":"section","block_id":"B1","text":{"type":"mrkdwn","text":%q},"fields":[{"title":"Field","value":%q}]},`+
			`{"type":"rich_text","block_id":"B2","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":%q}]}]}],`+
			`"attachments":[{"id":1,"text":%q,"fallback":%q,"pretext":%q,"title":%q,"fields":[{"title":"Priority","value":%q}]}],`+
			`"files":[{"id":"F1","name":%q,"title":%q,"mimetype":"application/pdf"}]}`,
		text, text, text, text, text, text, text, text, text, text, text))

	rec := &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		User:           stringPtr("U123"),
		Text:           stringPtr(text),
		CollectedAt:    "2026-12-04T09:59:00Z",
		CollectorHost:  "collector-1",
		ContentSHA256:  mustContentHashRaw(raw),
		Raw:            raw,
	}
	fake := &fakeClassifier{
		byText: map[string]ClassifyResult{
			text: fixedResult(true, rawrecord.CategoryHR),
		},
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
	}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{rec})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}
	got := out[0]
	// Text replaced with placeholder.
	if got.Text == nil || *got.Text != "[REDACTED: hr]" {
		t.Errorf("output Text = %v, want placeholder", got.Text)
	}
	// Raw matches StripRaw oracle.
	wantRaw, err := rawrecord.StripRaw(raw)
	if err != nil {
		t.Fatalf("StripRaw oracle: %v", err)
	}
	// Compare as JSON objects to ignore key ordering.
	var gotObj, wantObj map[string]any
	if err := json.Unmarshal(got.Raw, &gotObj); err != nil {
		t.Fatalf("output Raw not valid JSON: %v", err)
	}
	if err := json.Unmarshal(wantRaw, &wantObj); err != nil {
		t.Fatalf("want Raw not valid JSON: %v", err)
	}
	if !reflect.DeepEqual(gotObj, wantObj) {
		t.Errorf("output Raw = %s, want %s", got.Raw, wantRaw)
	}
	// Spot checks: sensitive fields gone, structure survives.
	if _, ok := gotObj["text"]; ok {
		t.Error(`output Raw still has top-level "text"`)
	}
	if gotObj["ts"] != "1234567890.000200" {
		t.Errorf("output Raw ts = %v, want 1234567890.000200", gotObj["ts"])
	}
	blocks, ok := gotObj["blocks"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("output Raw blocks = %v, want 2 blocks", gotObj["blocks"])
	}
	section := blocks[0].(map[string]any)
	if _, ok := section["text"].(map[string]any)["text"]; ok {
		t.Error("blocks[0].text.text was not stripped")
	}
	rich := blocks[1].(map[string]any)
	richElements := rich["elements"].([]any)
	richSection := richElements[0].(map[string]any)
	richParts := richSection["elements"].([]any)
	richPart := richParts[0].(map[string]any)
	if _, ok := richPart["text"]; ok {
		t.Error("rich_text nested element text was not stripped")
	}
	attachments := gotObj["attachments"].([]any)
	att := attachments[0].(map[string]any)
	for _, key := range []string{"text", "fallback", "pretext", "title"} {
		if _, ok := att[key]; ok {
			t.Errorf("attachments[0] still has %q", key)
		}
	}
	files := gotObj["files"].([]any)
	file := files[0].(map[string]any)
	for _, key := range []string{"name", "title"} {
		if _, ok := file[key]; ok {
			t.Errorf("files[0] still has %q", key)
		}
	}
	if file["id"] != "F1" {
		t.Errorf("files[0].id = %v, want F1", file["id"])
	}
}

func mustContentHashRaw(raw json.RawMessage) string {
	h, err := rawrecord.ContentHash(raw)
	if err != nil {
		panic(fmt.Sprintf("ContentHash: %v", err))
	}
	return h
}
