package redact

import (
	"bytes"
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

// stubClassifier is the minimal Classifier stand-in for constructor tests:
// NewRedactor requires a non-nil Classifier but never calls it, so Classify
// returns nothing. The behavioral fake with configurable redact, pass, and
// error outcomes is fakeClassifier (task 3.1); this stub only satisfies the
// interface's non-nil requirement.
type stubClassifier struct{}

// Classify implements Classifier. No constructor test invokes it.
func (stubClassifier) Classify(context.Context, []string) ([]ClassifyResult, error) {
	return nil, nil
}

func TestNewRedactor_RejectsNilClassifier(t *testing.T) {
	r, err := NewRedactor(nil)

	if err == nil {
		t.Fatal("NewRedactor(nil) error = nil, want an error")
	}
	if got, want := err.Error(), "redact: classifier must not be nil"; got != want {
		t.Errorf("NewRedactor(nil) error = %q, want %q", got, want)
	}
	if r != nil {
		t.Errorf("NewRedactor(nil) = %v, want nil Redactor", r)
	}
}

// TestNewRedactor_RejectsTypedNilClassifier pins the constructor's typed-nil
// rejection: a nil *GuardianClassifier boxed as Classifier is a non-nil
// interface value, so a plain == nil check would let construction succeed
// and the first RedactBatch would panic on r.classifier.Classify instead of
// failing closed with (nil, error) (MR-FR-005; go.md CS-005). This is the
// shape a caller that ignored NewGuardianClassifier's error produces — the
// typed nil bypasses the round-1 nil validation inside that constructor.
func TestNewRedactor_RejectsTypedNilClassifier(t *testing.T) {
	var typedNil *GuardianClassifier
	r, err := NewRedactor(typedNil)

	if err == nil {
		t.Fatal("NewRedactor(typed-nil *GuardianClassifier) error = nil, want an error")
	}
	if got, want := err.Error(), "redact: classifier must not be nil"; got != want {
		t.Errorf("NewRedactor(typed-nil *GuardianClassifier) error = %q, want %q", got, want)
	}
	if r != nil {
		t.Errorf("NewRedactor(typed-nil *GuardianClassifier) = %v, want nil Redactor", r)
	}
}

func TestNewRedactor_RejectsNilClock(t *testing.T) {
	r, err := NewRedactor(stubClassifier{}, WithClock(nil))

	if err == nil {
		t.Fatal("NewRedactor(WithClock(nil)) error = nil, want an error")
	}
	if got, want := err.Error(), "redact: clock must not be nil"; got != want {
		t.Errorf("NewRedactor(WithClock(nil)) error = %q, want %q", got, want)
	}
	if r != nil {
		t.Errorf("NewRedactor(WithClock(nil)) = %v, want nil Redactor", r)
	}
}

func TestNewRedactor_AppliesDefaults(t *testing.T) {
	r, err := NewRedactor(stubClassifier{})

	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	if _, ok := r.classifier.(stubClassifier); !ok {
		t.Errorf("classifier = %T, want the injected stubClassifier", r.classifier)
	}
	if got, want := r.model, "granite3-guardian:8b"; got != want {
		t.Errorf("model = %q, want default %q", got, want)
	}
	if r.clock == nil {
		t.Fatal("clock = nil, want the default time.Now clock")
	}

	// The default clock must produce a valid RFC 3339 UTC stamp within the
	// test's execution window — parsing proves the format and the bounds
	// prove the clock is live, without pinning wall-clock equality.
	stamp := r.classifiedAt()
	parsed, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatalf("classifiedAt() = %q, not valid RFC 3339: %v", stamp, err)
	}
	if delta := time.Since(parsed); delta < -time.Minute || delta > time.Minute {
		t.Errorf("classifiedAt() = %q, want within a minute of now (delta %v)", stamp, delta)
	}
}

func TestWithModel_OverridesDefault(t *testing.T) {
	r, err := NewRedactor(stubClassifier{}, WithModel("granite3-guardian:2b"))

	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	if got, want := r.model, "granite3-guardian:2b"; got != want {
		t.Errorf("model = %q, want %q from WithModel", got, want)
	}
}

func TestNewRedactor_LastOptionWins(t *testing.T) {
	r, err := NewRedactor(stubClassifier{},
		WithModel("granite3-guardian:2b"),
		WithModel("granite3-guardian:3b"),
	)

	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}
	if got, want := r.model, "granite3-guardian:3b"; got != want {
		t.Errorf("model = %q, want %q from the last WithModel option", got, want)
	}
}

func TestWithClock_ProducesRFC3339UTC(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		want string
	}{
		{
			name: "UTC clock stamp passes through",
			now:  time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
			want: "2026-12-04T10:00:00Z",
		},
		{
			name: "fixed-zone clock normalizes to UTC",
			now:  time.Date(2026, 12, 4, 11, 0, 0, 0, time.FixedZone("EST", -5*60*60)),
			want: "2026-12-04T16:00:00Z",
		},
		{
			name: "sub-second precision drops to whole seconds",
			now:  time.Date(2026, 12, 4, 10, 0, 0, 500000000, time.UTC),
			want: "2026-12-04T10:00:00Z",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := tc.now
			r, err := NewRedactor(stubClassifier{}, WithClock(func() time.Time {
				return now
			}))
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}
			// The option's direct effect: the redactor reads the
			// injected clock, not the default time.Now. The
			// comparison is exact — the clock hands back the very
			// value the test constructed, so wall clock and
			// location compare identical.
			if got := r.clock(); got != now {
				t.Errorf("clock() = %v, want the injected %v", got, now)
			}
			// classified_at is that clock's value normalized to RFC 3339 UTC.
			if got := r.classifiedAt(); got != tc.want {
				t.Errorf("classifiedAt() = %q, want %q", got, tc.want)
			}
		})
	}
}

// fixedClassifier is the minimal Classifier stand-in for the rewriting
// tests: Classify returns the configured error when one is set, and
// otherwise one configured result per input text, in order, with no network
// and no recording. The behavioral fake with per-call outcomes, text
// capture, and call counting is fakeClassifier (task 3.1); this stand-in
// covers only what task 2.2's validation needs.
type fixedClassifier struct {
	results []ClassifyResult
	err     error
}

// Classify implements Classifier, returning the configured error when set
// and otherwise the configured results for a matching-length batch.
func (f fixedClassifier) Classify(_ context.Context, texts []string) ([]ClassifyResult, error) {
	if f.err != nil {
		return nil, f.err
	}
	if len(texts) != len(f.results) {
		return nil, fmt.Errorf("fixedClassifier: %d texts but %d configured results", len(texts), len(f.results))
	}
	return f.results, nil
}

// stringPtr returns a pointer to s, for building pointer-bearing records.
func stringPtr(s string) *string {
	return &s
}

// rewriteTestRecord returns a fully populated record for the clone and
// rewrite tests: every reference-holding field set — the four string
// pointers, the Edited pointer, three slices (one with a nested Users
// slice), the redaction categories, and non-empty raw JSON — so the
// isolation tests can prove each one is deep-copied. Fresh values per call
// keep test cases independent.
func rewriteTestRecord() *rawrecord.MessageRecord {
	return &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		ThreadTS:       stringPtr("1234567890.000100"),
		User:           stringPtr("U123"),
		Subtype:        stringPtr("message_changed"),
		Text:           stringPtr("Sarah's salary is $180k"),
		Redaction: rawrecord.RedactionInfo{
			Redacted:     false,
			Categories:   []string{rawrecord.CategoryNone},
			Classifier:   "granite3-guardian:8b",
			ClassifiedAt: "2026-12-04T10:00:00Z",
		},
		Edited: &rawrecord.Edited{User: "U123", TS: "1234567890.000150"},
		Reactions: []rawrecord.Reaction{
			{Name: "eyes", Users: []string{"U456", "U789"}, Count: 2},
		},
		Files: []rawrecord.File{
			{ID: "F1", Name: "offer-letter.pdf", Title: "Offer Letter", Mimetype: "application/pdf"},
		},
		Attachments: []rawrecord.Attachment{
			{ID: 1, Title: "Offer", Text: "salary details", Fallback: "fallback text"},
		},
		CollectedAt:   "2026-12-04T09:59:00Z",
		CollectorHost: "collector-1",
		ContentSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Raw:           sensitiveTestRaw(),
	}
}

// sensitiveTestRaw returns a fresh raw Slack message object whose plaintext
// — "Sarah's salary is $180k" — appears in the top-level text and in every
// nested container the strip contract covers, alongside the IDs and
// timestamps that must survive stripping. A fresh byte copy per call keeps
// test cases independent even if one mutates its record's raw in place.
func sensitiveTestRaw() json.RawMessage {
	return json.RawMessage(`{"type":"message","ts":"1234567890.000200","user":"U123","text":"Sarah's salary is $180k","blocks":[{"type":"rich_text","block_id":"B1","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"Sarah's salary is $180k"}]}]}],"attachments":[{"id":1,"text":"salary details","fallback":"fallback text","pretext":"pretext","title":"Offer"}],"files":[{"id":"F1","name":"offer-letter.pdf","title":"Offer Letter"}]}`)
}

// batchTestRecord returns a minimal identified record carrying text and a
// raw object that echoes it, for tests that exercise one classification
// outcome at a time. The record is contract-valid — its content_sha256 is
// the real digest of its raw object — because RedactBatch's output gate
// validates every output record, clean ones included (MR-FR-005), so a
// fixture with an empty digest would fail the gate on pass-through for a
// reason the test never intended.
func batchTestRecord(t *testing.T, text string) *rawrecord.MessageRecord {
	t.Helper()
	raw := json.RawMessage(fmt.Sprintf(`{"type":"message","ts":"1234567890.000200","user":"U123","text":%q}`, text))
	return &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		User:           stringPtr("U123"),
		Text:           stringPtr(text),
		CollectedAt:    "2026-12-04T09:59:00Z",
		CollectorHost:  "collector-1",
		ContentSHA256:  mustContentHash(t, raw),
		Raw:            raw,
	}
}

// mustContentHash computes the rawrecord digest of rawMsg, failing the test
// when it cannot: a fixture raw that ContentHash rejects would fail the
// redactor for the wrong reason. It mirrors rawrecord's own record_test
// helper, so the fixture digest is exactly the digest the record contract
// expects.
func mustContentHash(t *testing.T, rawMsg json.RawMessage) string {
	t.Helper()
	digest, err := rawrecord.ContentHash(rawMsg)
	if err != nil {
		t.Fatalf("ContentHash(fixture raw): %v", err)
	}
	return digest
}

func TestCloneRecord_CopiesEveryFieldValue(t *testing.T) {
	rec := rewriteTestRecord()

	clone := cloneRecord(rec)

	if rec == clone {
		t.Fatal("cloneRecord returned the input pointer, not a clone")
	}
	if !reflect.DeepEqual(rec, clone) {
		t.Errorf("clone differs from input:\ninput: %+v\nclone:  %+v", *rec, *clone)
	}
	// Spot checks on the content the redaction policy rewrites: the text
	// and the raw bytes must carry the same values as the input.
	if clone.Text == nil {
		t.Fatal("clone.Text = nil, want the input text")
	}
	if got, want := *clone.Text, "Sarah's salary is $180k"; got != want {
		t.Errorf("clone.Text = %q, want %q", got, want)
	}
	if !bytes.Equal(clone.Raw, sensitiveTestRaw()) {
		t.Errorf("clone.Raw = %s, want the input raw bytes", clone.Raw)
	}
}

func TestCloneRecord_SharesNoMutableStateWithInput(t *testing.T) {
	rec := rewriteTestRecord()
	clone := cloneRecord(rec)

	// Write through every reference the clone holds. If any were shared
	// with the input, these writes would reach the input record.
	*clone.Text = "clone text"
	*clone.User = "Uclone"
	*clone.ThreadTS = "1234.0"
	*clone.Subtype = "clone_subtype"
	clone.Edited.User = "Uclone"
	clone.Edited.TS = "1234.1"
	clone.Reactions[0].Name = "clone_emoji"
	clone.Reactions[0].Count = 99
	clone.Reactions[0].Users[0] = "Uclone"
	clone.Reactions = append(clone.Reactions, rawrecord.Reaction{Name: "extra"})
	clone.Files[0].Name = "clone.pdf"
	clone.Files = append(clone.Files, rawrecord.File{ID: "Fclone"})
	clone.Attachments[0].Title = "clone title"
	clone.Attachments = append(clone.Attachments, rawrecord.Attachment{ID: 99})
	clone.Redaction.Redacted = true
	clone.Redaction.Categories[0] = "clone_category"
	clone.Redaction.Categories = append(clone.Redaction.Categories, "clone_extra")
	clone.Raw[0] = ' '
	clone.Raw = append(clone.Raw, ' ')

	// The input keeps every original value.
	if got, want := *rec.Text, "Sarah's salary is $180k"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
	if got, want := *rec.User, "U123"; got != want {
		t.Errorf("input User = %q, want %q", got, want)
	}
	if got, want := *rec.ThreadTS, "1234567890.000100"; got != want {
		t.Errorf("input ThreadTS = %q, want %q", got, want)
	}
	if got, want := *rec.Subtype, "message_changed"; got != want {
		t.Errorf("input Subtype = %q, want %q", got, want)
	}
	if got, want := rec.Edited.User, "U123"; got != want {
		t.Errorf("input Edited.User = %q, want %q", got, want)
	}
	if got, want := rec.Edited.TS, "1234567890.000150"; got != want {
		t.Errorf("input Edited.TS = %q, want %q", got, want)
	}
	if got, want := rec.Reactions[0].Name, "eyes"; got != want {
		t.Errorf("input Reactions[0].Name = %q, want %q", got, want)
	}
	if got, want := rec.Reactions[0].Count, 2; got != want {
		t.Errorf("input Reactions[0].Count = %d, want %d", got, want)
	}
	if got, want := rec.Reactions[0].Users[0], "U456"; got != want {
		t.Errorf("input Reactions[0].Users[0] = %q, want %q", got, want)
	}
	if got, want := len(rec.Reactions), 1; got != want {
		t.Errorf("len(input Reactions) = %d, want %d", got, want)
	}
	if got, want := rec.Files[0].Name, "offer-letter.pdf"; got != want {
		t.Errorf("input Files[0].Name = %q, want %q", got, want)
	}
	if got, want := len(rec.Files), 1; got != want {
		t.Errorf("len(input Files) = %d, want %d", got, want)
	}
	if got, want := rec.Attachments[0].Title, "Offer"; got != want {
		t.Errorf("input Attachments[0].Title = %q, want %q", got, want)
	}
	if got, want := len(rec.Attachments), 1; got != want {
		t.Errorf("len(input Attachments) = %d, want %d", got, want)
	}
	if rec.Redaction.Redacted {
		t.Error("input Redaction.Redacted = true, want false")
	}
	if got, want := rec.Redaction.Categories[0], rawrecord.CategoryNone; got != want {
		t.Errorf("input Redaction.Categories[0] = %q, want %q", got, want)
	}
	if got, want := len(rec.Redaction.Categories), 1; got != want {
		t.Errorf("len(input Redaction.Categories) = %d, want %d", got, want)
	}
	if !bytes.Equal(rec.Raw, sensitiveTestRaw()) {
		t.Errorf("input Raw = %s, want the original raw bytes", rec.Raw)
	}
}

func TestCloneRecord_PreservesNilFields(t *testing.T) {
	rec := &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		CollectedAt:    "2026-12-04T09:59:00Z",
		CollectorHost:  "collector-1",
	}

	clone := cloneRecord(rec)

	if clone.ThreadTS != nil {
		t.Error("clone.ThreadTS != nil, want nil preserved")
	}
	if clone.User != nil {
		t.Error("clone.User != nil, want nil preserved")
	}
	if clone.Subtype != nil {
		t.Error("clone.Subtype != nil, want nil preserved")
	}
	if clone.Text != nil {
		t.Error("clone.Text != nil, want nil preserved")
	}
	if clone.Edited != nil {
		t.Error("clone.Edited != nil, want nil preserved")
	}
	if clone.Reactions != nil {
		t.Error("clone.Reactions != nil, want nil preserved")
	}
	if clone.Files != nil {
		t.Error("clone.Files != nil, want nil preserved")
	}
	if clone.Attachments != nil {
		t.Error("clone.Attachments != nil, want nil preserved")
	}
	if clone.Redaction.Categories != nil {
		t.Error("clone.Redaction.Categories != nil, want nil preserved")
	}
	if clone.Raw != nil {
		t.Error("clone.Raw != nil, want nil preserved")
	}
}

func TestRedactBatch_RewritesSensitiveRecord(t *testing.T) {
	input := rewriteTestRecord()
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{rawrecord.CategoryFinancial}, Classifier: "granite3-guardian:8b"},
	}}, WithClock(func() time.Time {
		return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	}))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}

	got := out[0]
	if got == input {
		t.Error("RedactBatch returned the input record, not a clone")
	}
	if got.Text == nil {
		t.Fatal("output Text = nil, want the placeholder")
	}
	// MR-FR-002: sensitive financial text becomes the category placeholder.
	if gotText, want := *got.Text, "[REDACTED: financial]"; gotText != want {
		t.Errorf("output Text = %q, want %q", gotText, want)
	}

	// Thread structure and non-text metadata survive verbatim (MR-FR-002).
	if got.TS != input.TS {
		t.Errorf("output TS = %q, want %q", got.TS, input.TS)
	}
	if got.ThreadTS == nil || *got.ThreadTS != *input.ThreadTS {
		t.Errorf("output ThreadTS = %v, want %q", got.ThreadTS, *input.ThreadTS)
	}
	if got.User == nil || *got.User != *input.User {
		t.Errorf("output User = %v, want %q", got.User, *input.User)
	}
	if got.TeamID != input.TeamID {
		t.Errorf("output TeamID = %q, want %q", got.TeamID, input.TeamID)
	}
	if got.ConversationID != input.ConversationID {
		t.Errorf("output ConversationID = %q, want %q", got.ConversationID, input.ConversationID)
	}
	if !reflect.DeepEqual(got.Reactions, input.Reactions) {
		t.Errorf("output Reactions = %+v, want %+v", got.Reactions, input.Reactions)
	}

	// The stripped raw is exactly rawrecord.StripRaw's output for the input
	// raw — the redactor applies the record contract, nothing more
	// (MR-FR-003).
	wantRaw, err := rawrecord.StripRaw(sensitiveTestRaw())
	if err != nil {
		t.Fatalf("StripRaw oracle: %v", err)
	}
	if !bytes.Equal(got.Raw, wantRaw) {
		t.Errorf("output Raw = %s, want %s", got.Raw, wantRaw)
	}

	// Structural spot checks on the stripped object: the plaintext fields
	// are gone and the identifiers survive.
	var rawObj map[string]any
	if err := json.Unmarshal(got.Raw, &rawObj); err != nil {
		t.Fatalf("output Raw is not valid JSON: %v", err)
	}
	if _, ok := rawObj["text"]; ok {
		t.Error(`output Raw still has a top-level "text" key`)
	}
	if rawObj["ts"] != "1234567890.000200" {
		t.Errorf(`output Raw["ts"] = %v, want the original timestamp`, rawObj["ts"])
	}
	files, _ := rawObj["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("output Raw files = %v, want 1 file", rawObj["files"])
	}
	file, _ := files[0].(map[string]any)
	if _, ok := file["name"]; ok {
		t.Error(`output Raw files[0] still has a "name" key`)
	}
	if file["id"] != "F1" {
		t.Errorf(`output Raw files[0]["id"] = %v, want "F1"`, file["id"])
	}
	if bytes.Contains(got.Raw, []byte("Sarah's salary is $180k")) {
		t.Error("output Raw still contains the original plaintext")
	}

	// The input record is untouched, so a retry re-redacts the same batch.
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if gotText, want := *input.Text, "Sarah's salary is $180k"; gotText != want {
		t.Errorf("input Text = %q, want %q", gotText, want)
	}
	if !bytes.Equal(input.Raw, sensitiveTestRaw()) {
		t.Errorf("input Raw = %s, want the original raw bytes", input.Raw)
	}

	// MR-FR-004: the redaction block records the outcome and its
	// provenance — the triggering category, the model identifier, and the
	// injected clock's RFC 3339 UTC stamp.
	wantRedaction := rawrecord.RedactionInfo{
		Redacted:     true,
		Categories:   []string{rawrecord.CategoryFinancial},
		Classifier:   "granite3-guardian:8b",
		ClassifiedAt: "2026-12-04T10:00:00Z",
	}
	if !reflect.DeepEqual(got.Redaction, wantRedaction) {
		t.Errorf("output Redaction = %+v, want %+v", got.Redaction, wantRedaction)
	}

	// MR-FR-004 hash-before-strip: the digest describes the pre-redaction
	// message, not the stripped raw the record now carries.
	wantHash, err := rawrecord.ContentHash(sensitiveTestRaw())
	if err != nil {
		t.Fatalf("ContentHash oracle: %v", err)
	}
	if got.ContentSHA256 != wantHash {
		t.Errorf("output ContentSHA256 = %q, want the pre-redaction digest %q", got.ContentSHA256, wantHash)
	}
	strippedHash, err := rawrecord.ContentHash(got.Raw)
	if err != nil {
		t.Fatalf("ContentHash of the stripped raw: %v", err)
	}
	if got.ContentSHA256 == strippedHash {
		t.Error("output ContentSHA256 is the digest of the stripped raw, want the pre-redaction digest")
	}

	// The overwrite happened on the clone only: the input keeps the digest
	// and redaction state it arrived with.
	if got, want := input.ContentSHA256, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"; got != want {
		t.Errorf("input ContentSHA256 = %q, want the original %q", got, want)
	}
	if input.Redaction.Redacted {
		t.Error("input Redaction.Redacted = true, want the original false")
	}
}

func TestRedactBatch_MultiCategoryUsesFirstCategory(t *testing.T) {
	input := batchTestRecord(t, "Jane Doe's PIP discussion")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{rawrecord.CategoryHR, rawrecord.CategoryLegal}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}
	if out[0].Text == nil {
		t.Fatal("output Text = nil, want the placeholder")
	}
	// MR-FR-002: several categories name the first in the placeholder.
	if got, want := *out[0].Text, "[REDACTED: hr]"; got != want {
		t.Errorf("output Text = %q, want %q", got, want)
	}
}

func TestRedactBatch_SensitiveWithoutCategoryRedactsAsNone(t *testing.T) {
	input := batchTestRecord(t, "unnamable content")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: nil},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}
	if out[0].Text == nil {
		t.Fatal("output Text = nil, want the placeholder")
	}
	// MR-FR-004: a fail-safe redaction without a category names none.
	if got, want := *out[0].Text, "[REDACTED: none]"; got != want {
		t.Errorf("output Text = %q, want %q", got, want)
	}
}

func TestRedactBatch_PopulatesRedactionBlock(t *testing.T) {
	utcClock := func() time.Time {
		return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	}
	// A fixed-zone clock proves the stamp is normalized to UTC: 05:00 EST
	// is 10:00 UTC.
	estClock := func() time.Time {
		return time.Date(2026, 12, 4, 5, 0, 0, 0, time.FixedZone("EST", -5*60*60))
	}

	cases := []struct {
		name   string
		result ClassifyResult
		model  string
		clock  func() time.Time
		want   rawrecord.RedactionInfo
	}{
		{
			name:   "redacted single category",
			result: ClassifyResult{Sensitive: true, Categories: []string{rawrecord.CategoryHR}},
			model:  "granite3-guardian:8b",
			clock:  utcClock,
			want: rawrecord.RedactionInfo{
				Redacted:     true,
				Categories:   []string{rawrecord.CategoryHR},
				Classifier:   "granite3-guardian:8b",
				ClassifiedAt: "2026-12-04T10:00:00Z",
			},
		},
		{
			name: "redacted keeps every classifier category",
			result: ClassifyResult{
				Sensitive:  true,
				Categories: []string{rawrecord.CategoryHR, rawrecord.CategoryLegal},
			},
			model: "granite3-guardian:8b",
			clock: utcClock,
			want: rawrecord.RedactionInfo{
				Redacted:     true,
				Categories:   []string{rawrecord.CategoryHR, rawrecord.CategoryLegal},
				Classifier:   "granite3-guardian:8b",
				ClassifiedAt: "2026-12-04T10:00:00Z",
			},
		},
		{
			name:   "fail-safe without a category records none",
			result: ClassifyResult{Sensitive: true},
			model:  "granite3-guardian:8b",
			clock:  utcClock,
			want: rawrecord.RedactionInfo{
				Redacted:     true,
				Categories:   []string{rawrecord.CategoryNone},
				Classifier:   "granite3-guardian:8b",
				ClassifiedAt: "2026-12-04T10:00:00Z",
			},
		},
		{
			name: "clean drops the classifier's categories",
			result: ClassifyResult{
				Sensitive:  false,
				Categories: []string{rawrecord.CategoryNone},
			},
			model: "granite3-guardian:8b",
			clock: utcClock,
			want: rawrecord.RedactionInfo{
				Redacted:     false,
				Categories:   []string{},
				Classifier:   "granite3-guardian:8b",
				ClassifiedAt: "2026-12-04T10:00:00Z",
			},
		},
		{
			name:   "model override and UTC normalization",
			result: ClassifyResult{Sensitive: true, Categories: []string{rawrecord.CategoryFinancial}},
			model:  "granite3-guardian:2b",
			clock:  estClock,
			want: rawrecord.RedactionInfo{
				Redacted:     true,
				Categories:   []string{rawrecord.CategoryFinancial},
				Classifier:   "granite3-guardian:2b",
				ClassifiedAt: "2026-12-04T10:00:00Z",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := batchTestRecord(t, "Jane Doe's PIP discussion")
			r, err := NewRedactor(
				fixedClassifier{results: []ClassifyResult{tc.result}},
				WithModel(tc.model),
				WithClock(tc.clock),
			)
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}

			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err != nil {
				t.Fatalf("RedactBatch: %v", err)
			}
			if len(out) != 1 {
				t.Fatalf("len(out) = %d, want 1", len(out))
			}
			if !reflect.DeepEqual(out[0].Redaction, tc.want) {
				t.Errorf("output Redaction = %+v, want %+v", out[0].Redaction, tc.want)
			}
		})
	}
}

// TestRedactBatch_FailSafeNoneRecordIsValid locks the MR-FR-004 scenario
// "Fail-safe category none is accepted": the fail-safe redaction yields a
// record the rawrecord contract accepts, not just a well-formed block.
func TestRedactBatch_FailSafeNoneRecordIsValid(t *testing.T) {
	input := batchTestRecord(t, "unnamable content")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true},
	}}, WithClock(func() time.Time {
		return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	}))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}
	if err := rawrecord.Validate(out[0]); err != nil {
		t.Errorf("rawrecord.Validate(fail-safe redacted record) = %v, want nil", err)
	}
}

func TestRedactBatch_CleanRecordPassesThroughUnchanged(t *testing.T) {
	text := "standup at 10"
	input := batchTestRecord(t, text)
	wantRaw := input.Raw
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
	}}, WithClock(func() time.Time {
		return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	}))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("len(out) = %d, want 1", len(out))
	}

	got := out[0]
	if got == input {
		t.Error("RedactBatch returned the input record, not a clone")
	}
	// MR-FR-002: clean text passes through verbatim.
	if got.Text == nil {
		t.Fatal("output Text = nil, want the original text")
	}
	if gotText, want := *got.Text, text; gotText != want {
		t.Errorf("output Text = %q, want %q", gotText, want)
	}
	// MR-FR-003: unredacted raw is preserved byte-for-byte.
	if !bytes.Equal(got.Raw, wantRaw) {
		t.Errorf("output Raw = %s, want the input bytes %s", got.Raw, wantRaw)
	}
	// MR-FR-004: a clean record still carries provenance — redacted false,
	// empty categories, and the same model identifier and stamp a redacted
	// record in this batch would carry.
	wantRedaction := rawrecord.RedactionInfo{
		Redacted:     false,
		Categories:   []string{},
		Classifier:   "granite3-guardian:8b",
		ClassifiedAt: "2026-12-04T10:00:00Z",
	}
	if !reflect.DeepEqual(got.Redaction, wantRedaction) {
		t.Errorf("output Redaction = %+v, want %+v", got.Redaction, wantRedaction)
	}
	// The hash is redaction metadata: nothing was redacted, so the digest
	// the record arrived with is kept untouched.
	if got.ContentSHA256 != input.ContentSHA256 {
		t.Errorf("output ContentSHA256 = %q, want the input's %q", got.ContentSHA256, input.ContentSHA256)
	}

	// The pass-through is still a deep copy: writing through the output's
	// pointer must not reach the input record.
	*got.Text = "mutated"
	if gotText, want := *input.Text, text; gotText != want {
		t.Errorf("input Text = %q after mutating the output, want %q", gotText, want)
	}
}

func TestRedactBatch_MixedBatchAppliesResultsByIndex(t *testing.T) {
	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, "Jane Doe's PIP discussion"),
		batchTestRecord(t, "standup at 10"),
		batchTestRecord(t, "Q2 budget"),
	}
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{rawrecord.CategoryHR}},
		{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
		{Sensitive: true, Categories: []string{rawrecord.CategoryLegal}},
	}}, WithClock(func() time.Time {
		return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	}))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), inputs)
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != len(inputs) {
		t.Fatalf("len(out) = %d, want %d", len(out), len(inputs))
	}

	// MR-FR-001: each result applies to the message at the same index, so
	// one batch yields both record kinds in order.
	wantTexts := []string{"[REDACTED: hr]", "standup at 10", "[REDACTED: legal]"}
	for i, want := range wantTexts {
		if out[i].Text == nil {
			t.Fatalf("out[%d].Text = nil, want %q", i, want)
		}
		if got := *out[i].Text; got != want {
			t.Errorf("out[%d].Text = %q, want %q", i, got, want)
		}
	}

	// MR-FR-004: provenance is uniform across the batch — one stamp read
	// once covers redacted and clean records alike, with the redacted flag
	// following each outcome.
	wantRedacted := []bool{true, false, true}
	for i, want := range wantRedacted {
		if got := out[i].Redaction.Redacted; got != want {
			t.Errorf("out[%d].Redaction.Redacted = %v, want %v", i, got, want)
		}
		if got, want := out[i].Redaction.Classifier, "granite3-guardian:8b"; got != want {
			t.Errorf("out[%d].Redaction.Classifier = %q, want %q", i, got, want)
		}
		if got, want := out[i].Redaction.ClassifiedAt, "2026-12-04T10:00:00Z"; got != want {
			t.Errorf("out[%d].Redaction.ClassifiedAt = %q, want %q", i, got, want)
		}
	}
}

func TestRedactBatch_UnknownPrimaryCategoryFailsClosed(t *testing.T) {
	input := batchTestRecord(t, "quarterly numbers")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{"salary"}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on an unknown category")
	}
	if !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
	}
	// MR-FR-004: the error names the invalid category — a classifier label,
	// not message text.
	if !strings.Contains(err.Error(), `"salary"`) {
		t.Errorf("error = %v, want it to name the invalid category", err)
	}
	// MR-FR-001: the error carries no message text.
	if strings.Contains(err.Error(), "quarterly numbers") {
		t.Error("error contains the original message text")
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	// Nothing was partially redacted: the input keeps its original text.
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if got, want := *input.Text, "quarterly numbers"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
}

// TestRedactBatch_UnknownSecondaryCategoryFailsClosed extends the
// primary-category case: MR-FR-004 validates every category the classifier
// returned, so an unknown label in any position poisons the batch.
func TestRedactBatch_UnknownSecondaryCategoryFailsClosed(t *testing.T) {
	input := batchTestRecord(t, "quarterly numbers")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{rawrecord.CategoryHR, "salary"}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on an unknown secondary category")
	}
	if !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
	}
	if !strings.Contains(err.Error(), `"salary"`) {
		t.Errorf("error = %v, want it to name the invalid category", err)
	}
	if strings.Contains(err.Error(), "quarterly numbers") {
		t.Error("error contains the original message text")
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if got, want := *input.Text, "quarterly numbers"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
}

// TestRedactBatch_UnknownCategoryOnCleanResultFailsClosed locks the other
// half of MR-FR-004's "every category" rule: a clean result carrying an
// unknown label still poisons the batch, even though its categories are
// never recorded.
func TestRedactBatch_UnknownCategoryOnCleanResultFailsClosed(t *testing.T) {
	input := batchTestRecord(t, "standup at 10")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: false, Categories: []string{"salary"}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on an unknown category in a clean result")
	}
	if !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if got, want := *input.Text, "standup at 10"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
}

func TestRedactBatch_UnstrippableRawFailsClosed(t *testing.T) {
	input := batchTestRecord(t, "sensitive text")
	// A JSON array is valid JSON but not one message object, so StripRaw
	// rejects it (MR-FR-005).
	input.Raw = json.RawMessage(`[1,2,3]`)
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: true, Categories: []string{rawrecord.CategoryHR}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed when StripRaw fails")
	}
	// MR-FR-005 taxonomy: an unstrippable raw is permanent, so the error
	// wraps the sentinel for the collector's dead-letter check.
	if !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if got, want := *input.Text, "sensitive text"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
	if !bytes.Equal(input.Raw, []byte(`[1,2,3]`)) {
		t.Error("input Raw was mutated by the failed redaction")
	}
}

// TestRedactBatch_UnhashableRawFailsClosed covers the canonicalization half
// of MR-FR-004's hash invariant: a sensitive record whose raw the content
// hash cannot digest — duplicate object keys, or no raw at all — fails the
// batch before any stripping, because a redacted record without the
// pre-redaction digest would violate the record contract.
func TestRedactBatch_UnhashableRawFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		raw  json.RawMessage
	}{
		{
			name: "duplicate object keys",
			// Valid JSON that a plain decode would silently collapse —
			// the repeated key makes the digest depend on map semantics —
			// so ContentHash refuses it and StripRaw alone would never
			// notice.
			raw: json.RawMessage(`{"type":"message","ts":"1234567890.000200","user":"U123","text":"a","text":"b"}`),
		},
		{
			name: "no raw object",
			raw:  nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := batchTestRecord(t, "sensitive text")
			input.Raw = tc.raw
			r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
				{Sensitive: true, Categories: []string{rawrecord.CategoryHR}},
			}})
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}

			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err == nil {
				t.Fatal("RedactBatch error = nil, want fail-closed when the content hash fails")
			}
			// The failure is the hash, not a category or strip failure.
			if !strings.Contains(err.Error(), "content hash") {
				t.Errorf("error = %v, want it to name the content hash step", err)
			}
			// MR-FR-005 taxonomy: an unhashable raw is permanent, so the
			// error wraps the sentinel for the collector's dead-letter
			// check.
			if !errors.Is(err, ErrInvalidCategory) {
				t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
			}
			// MR-FR-001 sanitization: the underlying rawrecord error —
			// which names the duplicate key by its JSON Pointer — is
			// deliberately not surfaced, because it can quote raw JSON.
			if strings.Contains(err.Error(), "duplicate object key") {
				t.Error("error contains the underlying rawrecord error text")
			}
			if strings.Contains(err.Error(), "sensitive text") {
				t.Error("error contains the original message text")
			}
			if out != nil {
				t.Errorf("RedactBatch returned %d records, want nil", len(out))
			}
			if input.Text == nil {
				t.Fatal("input Text = nil, want the original text")
			}
			if got, want := *input.Text, "sensitive text"; got != want {
				t.Errorf("input Text = %q, want %q", got, want)
			}
			if !bytes.Equal(input.Raw, tc.raw) {
				t.Error("input Raw was mutated by the failed redaction")
			}
		})
	}
}

func TestRedactBatch_ClassifierErrorStillFailsClosed(t *testing.T) {
	input := batchTestRecord(t, "standup at 10")
	classifyErr := errors.New("ollama: connection refused")
	r, err := NewRedactor(fixedClassifier{err: classifyErr})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	// Task 2.1's fail-closed propagation is unchanged by the rewriting: a
	// classifier error still returns no records and the wrapped error.
	out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on a classifier error")
	}
	if !errors.Is(err, classifyErr) {
		t.Errorf("error = %v, want it to wrap the classifier error", err)
	}
	// MR-FR-005 taxonomy: a classifier error is retryable, so it must not
	// wrap the permanent-failure sentinel.
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, wraps ErrInvalidCategory for a retryable classifier failure", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
	if input.Text == nil {
		t.Fatal("input Text = nil, want the original text")
	}
	if got, want := *input.Text, "standup at 10"; got != want {
		t.Errorf("input Text = %q, want %q", got, want)
	}
}

// TestRedactBatch_CancelledContextIsRetryable locks the taxonomy's
// retryable half for context cancellation: the error wraps
// context.Canceled — so the collector can distinguish a shutdown from a
// poison batch — and carries no permanent-failure sentinel.
func TestRedactBatch_CancelledContextIsRetryable(t *testing.T) {
	input := batchTestRecord(t, "standup at 10")
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := r.RedactBatch(ctx, []*rawrecord.MessageRecord{input})
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed on a cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want it to wrap context.Canceled", err)
	}
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, wraps ErrInvalidCategory for a retryable context failure", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
}

// TestRedactBatch_ValidateGateFailsClosed covers the output gate
// (MR-FR-005): a record that rewrites cleanly but violates the version 1
// record contract still fails the whole batch. A lowercase team_id breaks
// the schema's ^[A-Z0-9]+$ pattern, and because a clean record passes
// through with its arrival fields, the violation survives to the gate.
func TestRedactBatch_ValidateGateFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		result ClassifyResult
	}{
		{
			name:   "clean record fails the gate",
			result: ClassifyResult{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
		},
		{
			name:   "redacted record fails the gate",
			result: ClassifyResult{Sensitive: true, Categories: []string{rawrecord.CategoryHR}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := batchTestRecord(t, "Jane Doe's PIP discussion")
			// A lowercase team_id violates the record contract's
			// ^[A-Z0-9]+$ pattern; nothing in the redaction path repairs
			// or checks it until the output gate.
			input.TeamID = "t06ddj2uh2m"
			r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{tc.result}})
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}

			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err == nil {
				t.Fatal("RedactBatch error = nil, want fail-closed when the output record fails Validate")
			}
			if !errors.Is(err, ErrInvalidCategory) {
				t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
			}
			if !strings.Contains(err.Error(), "validate output record at index 0 of 1") {
				t.Errorf("error = %v, want it to name the gate and the failing index", err)
			}
			// MR-FR-001 sanitization: the gate names only the index and
			// count, never the schema's report on the record's contents.
			if strings.Contains(err.Error(), "Jane Doe's PIP discussion") {
				t.Error("error contains the original message text")
			}
			if strings.Contains(err.Error(), "team_id") {
				t.Error("error contains the schema's field report")
			}
			if out != nil {
				t.Errorf("RedactBatch returned %d records, want nil", len(out))
			}
			// The caller's batch is untouched, so the collector retains it
			// for dead-lettering or repair.
			if input.TeamID != "t06ddj2uh2m" {
				t.Errorf("input TeamID = %q, want the original lowercase value", input.TeamID)
			}
		})
	}
}

// TestRedactBatch_ValidateGateFailsWholeBatch extends the gate coverage:
// the gate runs after every rewrite, so one invalid output fails the
// entire batch — no partial batch leaves the redactor even when the
// invalid record is not the first.
func TestRedactBatch_ValidateGateFailsWholeBatch(t *testing.T) {
	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, "standup at 10"),
		batchTestRecord(t, "Q2 budget"),
	}
	inputs[1].TeamID = "t06ddj2uh2m"
	r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
		{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
		{Sensitive: false, Categories: []string{rawrecord.CategoryNone}},
	}})
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	out, err := r.RedactBatch(context.Background(), inputs)
	if err == nil {
		t.Fatal("RedactBatch error = nil, want fail-closed when the second output record fails Validate")
	}
	if !errors.Is(err, ErrInvalidCategory) {
		t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
	}
	if !strings.Contains(err.Error(), "validate output record at index 1 of 2") {
		t.Errorf("error = %v, want it to name the second record's index", err)
	}
	if out != nil {
		t.Errorf("RedactBatch returned %d records, want nil", len(out))
	}
}

// TestRedactBatch_UnknownCategoryTruncatedInError covers the error-side
// bound of MR-FR-001: an unknown category label is classifier output, not
// message text, so it may appear in the error — but bounded, so a
// misbehaving classifier cannot bloat every diagnostic with an unbounded
// label. The cut lands at a UTF-8 boundary, never splitting a rune.
func TestRedactBatch_UnknownCategoryTruncatedInError(t *testing.T) {
	cases := []struct {
		name     string
		category string
		want     string
		notWant  string
	}{
		{
			name:     "ascii label cut at 64 bytes",
			category: strings.Repeat("a", 64) + strings.Repeat("b", 136),
			want:     strings.Repeat("a", 64),
			notWant:  "b",
		},
		{
			// 100 two-byte é runes: the 64-byte budget cuts after 32
			// whole runes, never splitting one.
			name:     "multi-byte label cuts on a rune boundary",
			category: strings.Repeat("é", 100),
			want:     strings.Repeat("é", 32),
			notWant:  strings.Repeat("é", 33),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := batchTestRecord(t, "quarterly numbers")
			r, err := NewRedactor(fixedClassifier{results: []ClassifyResult{
				{Sensitive: true, Categories: []string{tc.category}},
			}})
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}

			out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
			if err == nil {
				t.Fatal("RedactBatch error = nil, want fail-closed on an unknown category")
			}
			if !errors.Is(err, ErrInvalidCategory) {
				t.Errorf("error = %v, want it to wrap ErrInvalidCategory", err)
			}
			// The truncated label appears, %q-quoted, and the bytes past
			// the cut do not.
			if !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.want)) {
				t.Errorf("error = %v, want it to name the truncated category %q", err, tc.want)
			}
			if strings.Contains(err.Error(), tc.notWant) {
				t.Errorf("error = %v, contains %q past the truncation boundary", err, tc.notWant)
			}
			// MR-FR-001: the label is bounded, and the message text never
			// appears at all.
			if strings.Contains(err.Error(), "quarterly numbers") {
				t.Error("error contains the original message text")
			}
			if out != nil {
				t.Errorf("RedactBatch returned %d records, want nil", len(out))
			}
		})
	}
}

// contractStamp is the classified_at every fake-driven contract test expects:
// the fixed EST clock below (2026-12-04T05:00:00-05:00) normalized to RFC
// 3339 UTC. Pinning the clock outside UTC and comparing against this exact
// string proves three things at once — WithClock injection is honored, the
// stamp is valid RFC 3339, and the zone is normalized to UTC rather than
// echoed from the clock.
const contractStamp = "2026-12-04T10:00:00Z"

// contractClock returns the fixed classification time for the fake-driven
// contract tests: 05:00 EST, which is 10:00 UTC. The deliberately non-UTC
// zone makes contractStamp's Z suffix a normalization proof, not a
// pass-through.
func contractClock() time.Time {
	return time.Date(2026, 12, 4, 5, 0, 0, 0, time.FixedZone("EST", -5*60*60))
}

// threadedBatchRecord returns a thread-reply record for the mixed-batch
// contract test: thread_ts, user, subtype, edited metadata, reactions, files,
// and attachments are all populated, and the raw object echoes text into the
// top-level text, a rich-text block, an attachment, and a file — every
// container the strip contract covers. The record is contract-valid (its
// content_sha256 is the real digest of its raw), so the output gate accepts
// it after either outcome.
func threadedBatchRecord(t *testing.T, text string) *rawrecord.MessageRecord {
	t.Helper()
	raw := json.RawMessage(fmt.Sprintf(
		`{"type":"message","ts":"1234567890.000200","thread_ts":"1234567890.000100","user":"U123","text":%q,`+
			`"blocks":[{"type":"rich_text","block_id":"B1","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":%q}]}]}],`+
			`"attachments":[{"id":1,"text":%q,"fallback":"fallback text","title":"Offer"}],`+
			`"files":[{"id":"F1","name":"offer-letter.pdf","title":"Offer Letter"}]}`,
		text, text, text))
	return &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		ThreadTS:       stringPtr("1234567890.000100"),
		User:           stringPtr("U123"),
		Subtype:        stringPtr("message_changed"),
		Text:           stringPtr(text),
		Edited:         &rawrecord.Edited{User: "U123", TS: "1234567890.000150"},
		Reactions: []rawrecord.Reaction{
			{Name: "eyes", Users: []string{"U456", "U789"}, Count: 2},
		},
		Files: []rawrecord.File{
			{ID: "F1", Name: "offer-letter.pdf", Title: "Offer Letter", Mimetype: "application/pdf"},
		},
		Attachments: []rawrecord.Attachment{
			{ID: 1, Title: "Offer", Text: text, Fallback: "fallback text"},
		},
		CollectedAt:   "2026-12-04T09:59:00Z",
		CollectorHost: "collector-1",
		ContentSHA256: mustContentHash(t, raw),
		Raw:           raw,
	}
}

// TestRedactBatch_FakeClassifierContract is task 3.2's table-driven triple —
// redact, pass, and error — through the task-3.1 fakeClassifier rather than
// the fixedClassifier stand-in, so every case also proves what the classifier
// received: one call carrying the batch's texts in order (MR-FR-001). The
// redact cases lock the full rewrite contract — placeholder text naming the
// first category (MR-FR-002), a raw equal to rawrecord.StripRaw's output with
// no plaintext surviving (MR-FR-003), and a ContentSHA256 over the
// pre-redaction raw (MR-FR-004 hash-before-strip); the pass case locks the
// byte-for-byte pass-through with its digest intact; and the error cases lock
// the fail-closed taxonomy (MR-FR-005) — a classifier failure is retryable
// and carries no permanent sentinel, while an unknown category is permanent
// and wraps ErrInvalidCategory. Every error case asserts the sanitized-error
// rule: no original message text in the error string (MR-FR-001).
func TestRedactBatch_FakeClassifierContract(t *testing.T) {
	classifyErr := errors.New("ollama: connection refused")

	cases := []struct {
		name           string
		texts          []string
		byText         map[string]ClassifyResult
		defaultResult  ClassifyResult
		errorsByCall   map[int]error
		wantErrIs      error
		wantPermanent  bool
		wantTexts      []string
		wantRedacted   []bool
		wantCategories [][]string
	}{
		{
			name:  "redact: sensitive financial text",
			texts: []string{"Sarah's salary is $180k"},
			byText: map[string]ClassifyResult{
				"Sarah's salary is $180k": fixedResult(true, rawrecord.CategoryFinancial),
			},
			defaultResult:  fixedResult(false, rawrecord.CategoryNone),
			wantTexts:      []string{"[REDACTED: financial]"},
			wantRedacted:   []bool{true},
			wantCategories: [][]string{{rawrecord.CategoryFinancial}},
		},
		{
			name:  "redact: placeholder names the first of several categories",
			texts: []string{"Jane Doe's PIP discussion"},
			byText: map[string]ClassifyResult{
				"Jane Doe's PIP discussion": fixedResult(true, rawrecord.CategoryHR, rawrecord.CategoryLegal),
			},
			defaultResult:  fixedResult(false, rawrecord.CategoryNone),
			wantTexts:      []string{"[REDACTED: hr]"},
			wantRedacted:   []bool{true},
			wantCategories: [][]string{{rawrecord.CategoryHR, rawrecord.CategoryLegal}},
		},
		{
			name:          "pass: not-sensitive text is unchanged",
			texts:         []string{"standup at 10"},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
			wantTexts:     []string{"standup at 10"},
			wantRedacted:  []bool{false},
			wantCategories: [][]string{
				{},
			},
		},
		{
			name:          "error: classifier failure is retryable and fails closed",
			texts:         []string{"Sarah's salary is $180k", "standup at 10"},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
			errorsByCall:  map[int]error{0: classifyErr},
			wantErrIs:     classifyErr,
		},
		{
			name:  "error: unknown category is permanent and fails closed",
			texts: []string{"quarterly numbers"},
			byText: map[string]ClassifyResult{
				"quarterly numbers": fixedResult(true, "salary"),
			},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
			wantErrIs:     ErrInvalidCategory,
			wantPermanent: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{
				byText:        tc.byText,
				defaultResult: tc.defaultResult,
				errorsByCall:  tc.errorsByCall,
			}
			r, err := NewRedactor(fake, WithClock(contractClock))
			if err != nil {
				t.Fatalf("NewRedactor: %v", err)
			}

			inputs := make([]*rawrecord.MessageRecord, len(tc.texts))
			for i, text := range tc.texts {
				inputs[i] = batchTestRecord(t, text)
			}

			out, err := r.RedactBatch(context.Background(), inputs)

			// The fake's recording proves the batch shape (MR-FR-001): one
			// Classify call carrying every text, in order — on the error
			// paths too, because the failed call is recorded.
			if fake.calls != 1 {
				t.Errorf("classifier calls = %d, want 1", fake.calls)
			}
			if len(fake.texts) != 1 || !reflect.DeepEqual(fake.texts[0], tc.texts) {
				t.Errorf("classifier texts = %v, want %v in one call", fake.texts, tc.texts)
			}

			if tc.wantErrIs != nil {
				if err == nil {
					t.Fatalf("RedactBatch error = nil, want fail-closed wrapping %v", tc.wantErrIs)
				}
				if !errors.Is(err, tc.wantErrIs) {
					t.Errorf("error = %v, want it to wrap %v", err, tc.wantErrIs)
				}
				// MR-FR-005 taxonomy: only the unknown-category failure is
				// permanent; the retryable classifier failure must carry no
				// sentinel, so the collector retries rather than
				// dead-letters.
				if got := errors.Is(err, ErrInvalidCategory); got != tc.wantPermanent {
					t.Errorf("errors.Is(err, ErrInvalidCategory) = %v, want %v", got, tc.wantPermanent)
				}
				// MR-FR-001 sanitization: the error string carries no
				// original message text.
				for _, text := range tc.texts {
					if strings.Contains(err.Error(), text) {
						t.Errorf("error contains the message text %q", text)
					}
				}
				// No partial output: nothing is returned for pushing.
				if out != nil {
					t.Errorf("RedactBatch returned %d records, want nil", len(out))
				}
				// The caller's batch survives the failure exactly as
				// observed, for retry or dead-lettering.
				for i, want := range tc.texts {
					if got := inputs[i].Text; got == nil || *got != want {
						t.Errorf("input[%d].Text = %v after the failure, want %q", i, got, want)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("RedactBatch: %v", err)
			}
			if len(out) != len(tc.texts) {
				t.Fatalf("len(out) = %d, want %d", len(out), len(tc.texts))
			}

			for i, rec := range out {
				if rec.Text == nil {
					t.Fatalf("out[%d].Text = nil, want %q", i, tc.wantTexts[i])
				}
				if got := *rec.Text; got != tc.wantTexts[i] {
					t.Errorf("out[%d].Text = %q, want %q", i, got, tc.wantTexts[i])
				}

				// MR-FR-004: provenance on every output record, redacted or
				// not — the default model identifier and the injected
				// clock's RFC 3339 UTC stamp.
				if got, want := rec.Redaction.Classifier, "granite3-guardian:8b"; got != want {
					t.Errorf("out[%d].Redaction.Classifier = %q, want %q", i, got, want)
				}
				if got := rec.Redaction.ClassifiedAt; got != contractStamp {
					t.Errorf("out[%d].Redaction.ClassifiedAt = %q, want %q", i, got, contractStamp)
				}
				if _, err := time.Parse(time.RFC3339, rec.Redaction.ClassifiedAt); err != nil {
					t.Errorf("out[%d].Redaction.ClassifiedAt = %q, not valid RFC 3339: %v",
						i, rec.Redaction.ClassifiedAt, err)
				}
				if got := rec.Redaction.Redacted; got != tc.wantRedacted[i] {
					t.Errorf("out[%d].Redaction.Redacted = %v, want %v", i, got, tc.wantRedacted[i])
				}
				if !reflect.DeepEqual(rec.Redaction.Categories, tc.wantCategories[i]) {
					t.Errorf("out[%d].Redaction.Categories = %v, want %v", i,
						rec.Redaction.Categories, tc.wantCategories[i])
				}

				if tc.wantRedacted[i] {
					// MR-FR-003: the raw is exactly StripRaw's output for
					// the pre-redaction raw, so no plaintext survives.
					wantRaw, err := rawrecord.StripRaw(inputs[i].Raw)
					if err != nil {
						t.Fatalf("StripRaw oracle: %v", err)
					}
					if !bytes.Equal(rec.Raw, wantRaw) {
						t.Errorf("out[%d].Raw = %s, want the stripped %s", i, rec.Raw, wantRaw)
					}
					if bytes.Contains(rec.Raw, []byte(tc.texts[i])) {
						t.Errorf("out[%d].Raw still contains the original plaintext", i)
					}
					// MR-FR-004 hash-before-strip: the digest describes the
					// pre-redaction raw, never the stripped form.
					wantHash, err := rawrecord.ContentHash(inputs[i].Raw)
					if err != nil {
						t.Fatalf("ContentHash oracle: %v", err)
					}
					if got := rec.ContentSHA256; got != wantHash {
						t.Errorf("out[%d].ContentSHA256 = %q, want the pre-redaction digest %q", i, got, wantHash)
					}
					strippedHash, err := rawrecord.ContentHash(rec.Raw)
					if err != nil {
						t.Fatalf("ContentHash of the stripped raw: %v", err)
					}
					if rec.ContentSHA256 == strippedHash {
						t.Errorf("out[%d].ContentSHA256 is the stripped raw's digest, want the pre-redaction digest", i)
					}
				} else {
					// MR-FR-003: a clean record's raw is preserved
					// byte-for-byte, and its digest still matches the raw it
					// carries.
					if !bytes.Equal(rec.Raw, inputs[i].Raw) {
						t.Errorf("out[%d].Raw = %s, want the input bytes %s", i, rec.Raw, inputs[i].Raw)
					}
					rawHash, err := rawrecord.ContentHash(rec.Raw)
					if err != nil {
						t.Fatalf("ContentHash of the clean raw: %v", err)
					}
					if got := rec.ContentSHA256; got != rawHash {
						t.Errorf("out[%d].ContentSHA256 = %q, want the digest of the raw it carries %q", i, got, rawHash)
					}
				}

				// The output record satisfies the version 1 record contract.
				if err := rawrecord.Validate(rec); err != nil {
					t.Errorf("rawrecord.Validate(out[%d]) = %v, want nil", i, err)
				}
			}
		})
	}
}

// TestRedactBatch_FakeClassifierMixedBatch locks the spec's mixed-batch
// scenario through the fake: "standup at 10", "Jane Doe's PIP discussion",
// and "Q2 budget" classify in one call, each result applies to the message at
// the same index, and the thread structure of the redacted reply — ts,
// thread_ts, user, team_id, conversation_id, edited, and reactions — survives
// the rewrite so the conversation stays navigable (MR-FR-001, MR-FR-002).
// One batch shares one RFC 3339 UTC classification stamp (MR-FR-004).
func TestRedactBatch_FakeClassifierMixedBatch(t *testing.T) {
	cleanText := "standup at 10"
	hrText := "Jane Doe's PIP discussion"
	financialText := "Q2 budget"

	fake := &fakeClassifier{
		byText: map[string]ClassifyResult{
			hrText:        fixedResult(true, rawrecord.CategoryHR),
			financialText: fixedResult(true, rawrecord.CategoryFinancial),
		},
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
	}
	r, err := NewRedactor(fake, WithClock(contractClock))
	if err != nil {
		t.Fatalf("NewRedactor: %v", err)
	}

	inputs := []*rawrecord.MessageRecord{
		batchTestRecord(t, cleanText),
		threadedBatchRecord(t, hrText),
		batchTestRecord(t, financialText),
	}

	out, err := r.RedactBatch(context.Background(), inputs)
	if err != nil {
		t.Fatalf("RedactBatch: %v", err)
	}
	if len(out) != len(inputs) {
		t.Fatalf("len(out) = %d, want %d", len(out), len(inputs))
	}

	// One call carried all three texts in order (MR-FR-001).
	if fake.calls != 1 {
		t.Errorf("classifier calls = %d, want 1", fake.calls)
	}
	wantSent := []string{cleanText, hrText, financialText}
	if len(fake.texts) != 1 || !reflect.DeepEqual(fake.texts[0], wantSent) {
		t.Errorf("classifier texts = %v, want %v in one call", fake.texts, wantSent)
	}

	// Index mapping: clean, hr-redacted, financial-redacted, in order.
	wantTexts := []string{cleanText, "[REDACTED: hr]", "[REDACTED: financial]"}
	wantRedacted := []bool{false, true, true}
	for i := range out {
		if out[i].Text == nil {
			t.Fatalf("out[%d].Text = nil, want %q", i, wantTexts[i])
		}
		if got := *out[i].Text; got != wantTexts[i] {
			t.Errorf("out[%d].Text = %q, want %q", i, got, wantTexts[i])
		}
		if got := out[i].Redaction.Redacted; got != wantRedacted[i] {
			t.Errorf("out[%d].Redaction.Redacted = %v, want %v", i, got, wantRedacted[i])
		}
	}

	// The clean record's raw is preserved byte-for-byte (MR-FR-003).
	if !bytes.Equal(out[0].Raw, inputs[0].Raw) {
		t.Errorf("out[0].Raw = %s, want the input bytes %s", out[0].Raw, inputs[0].Raw)
	}

	// The redacted thread reply keeps its thread structure (MR-FR-002).
	redacted := out[1]
	if redacted.TS != inputs[1].TS {
		t.Errorf("out[1].TS = %q, want %q", redacted.TS, inputs[1].TS)
	}
	if redacted.ThreadTS == nil || *redacted.ThreadTS != *inputs[1].ThreadTS {
		t.Errorf("out[1].ThreadTS = %v, want %q", redacted.ThreadTS, *inputs[1].ThreadTS)
	}
	if redacted.User == nil || *redacted.User != *inputs[1].User {
		t.Errorf("out[1].User = %v, want %q", redacted.User, *inputs[1].User)
	}
	if redacted.TeamID != inputs[1].TeamID {
		t.Errorf("out[1].TeamID = %q, want %q", redacted.TeamID, inputs[1].TeamID)
	}
	if redacted.ConversationID != inputs[1].ConversationID {
		t.Errorf("out[1].ConversationID = %q, want %q", redacted.ConversationID, inputs[1].ConversationID)
	}
	if redacted.Edited == nil ||
		redacted.Edited.User != inputs[1].Edited.User ||
		redacted.Edited.TS != inputs[1].Edited.TS {
		t.Errorf("out[1].Edited = %+v, want the input %+v", redacted.Edited, inputs[1].Edited)
	}
	if !reflect.DeepEqual(redacted.Reactions, inputs[1].Reactions) {
		t.Errorf("out[1].Reactions = %+v, want %+v", redacted.Reactions, inputs[1].Reactions)
	}

	// Both redacted records carry the stripped raw and the pre-redaction
	// digest, with no plaintext surviving (MR-FR-003, MR-FR-004).
	for _, i := range []int{1, 2} {
		wantRaw, err := rawrecord.StripRaw(inputs[i].Raw)
		if err != nil {
			t.Fatalf("StripRaw oracle for out[%d]: %v", i, err)
		}
		if !bytes.Equal(out[i].Raw, wantRaw) {
			t.Errorf("out[%d].Raw = %s, want the stripped %s", i, out[i].Raw, wantRaw)
		}
		wantHash, err := rawrecord.ContentHash(inputs[i].Raw)
		if err != nil {
			t.Fatalf("ContentHash oracle for out[%d]: %v", i, err)
		}
		if got := out[i].ContentSHA256; got != wantHash {
			t.Errorf("out[%d].ContentSHA256 = %q, want the pre-redaction digest %q", i, got, wantHash)
		}
		if bytes.Contains(out[i].Raw, []byte(wantSent[i])) {
			t.Errorf("out[%d].Raw still contains the original plaintext", i)
		}
	}

	// One batch, one stamp: every record — redacted or not — carries the
	// same model identifier and RFC 3339 UTC classified_at from the injected
	// clock (MR-FR-004), and every output satisfies the record contract.
	for i := range out {
		if got, want := out[i].Redaction.Classifier, "granite3-guardian:8b"; got != want {
			t.Errorf("out[%d].Redaction.Classifier = %q, want %q", i, got, want)
		}
		if got := out[i].Redaction.ClassifiedAt; got != contractStamp {
			t.Errorf("out[%d].Redaction.ClassifiedAt = %q, want %q", i, got, contractStamp)
		}
		if err := rawrecord.Validate(out[i]); err != nil {
			t.Errorf("rawrecord.Validate(out[%d]) = %v, want nil", i, err)
		}
	}
	if _, err := time.Parse(time.RFC3339, out[0].Redaction.ClassifiedAt); err != nil {
		t.Errorf("out[0].Redaction.ClassifiedAt = %q, not valid RFC 3339: %v",
			out[0].Redaction.ClassifiedAt, err)
	}
}

// TestRedactBatch_FakeClassifierEmptyInputs covers the two empty shapes the
// batch contract names (MR-FR-001): an empty batch is a no-op that never
// invokes the classifier, and a record with a nil text classifies as the
// empty string — its outcome still maps back by index, so a message with no
// text is redacted like any other.
func TestRedactBatch_FakeClassifierEmptyInputs(t *testing.T) {
	t.Run("empty batch is a no-op", func(t *testing.T) {
		emptyBatches := []struct {
			name  string
			batch []*rawrecord.MessageRecord
		}{
			{name: "nil batch", batch: nil},
			{name: "empty batch", batch: []*rawrecord.MessageRecord{}},
		}
		for _, tc := range emptyBatches {
			t.Run(tc.name, func(t *testing.T) {
				fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}
				r, err := NewRedactor(fake, WithClock(contractClock))
				if err != nil {
					t.Fatalf("NewRedactor: %v", err)
				}

				out, err := r.RedactBatch(context.Background(), tc.batch)
				if err != nil {
					t.Fatalf("RedactBatch error = %v, want nil", err)
				}
				if out == nil {
					t.Fatal("RedactBatch returned nil, want an empty slice")
				}
				if len(out) != 0 {
					t.Errorf("len(out) = %d, want 0", len(out))
				}
				// The classifier MUST NOT be invoked for an empty batch.
				if fake.calls != 0 {
					t.Errorf("classifier calls = %d, want 0", fake.calls)
				}
				if len(fake.texts) != 0 {
					t.Errorf("classifier texts = %v, want none", fake.texts)
				}
			})
		}
	})

	t.Run("nil text classifies as the empty string", func(t *testing.T) {
		// The raw carries no text field — the shape of a source message with
		// no text — and the record's Text is nil.
		raw := json.RawMessage(`{"type":"message","ts":"1234567890.000200","user":"U123"}`)
		input := &rawrecord.MessageRecord{
			SchemaVersion:  rawrecord.SchemaVersion,
			TeamID:         "T123",
			ConversationID: "C456",
			TS:             "1234567890.000200",
			User:           stringPtr("U123"),
			Text:           nil,
			CollectedAt:    "2026-12-04T09:59:00Z",
			CollectorHost:  "collector-1",
			ContentSHA256:  mustContentHash(t, raw),
			Raw:            raw,
		}
		fake := &fakeClassifier{
			byText:        map[string]ClassifyResult{"": fixedResult(true, rawrecord.CategoryHR)},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
		}
		r, err := NewRedactor(fake, WithClock(contractClock))
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}

		out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
		if err != nil {
			t.Fatalf("RedactBatch: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}

		// The redactor handed the classifier exactly the empty string, not
		// a skipped message.
		if fake.calls != 1 || len(fake.texts) != 1 || len(fake.texts[0]) != 1 || fake.texts[0][0] != "" {
			t.Errorf("classifier texts = %v, want [%q] in one call", fake.texts, "")
		}

		// The empty-text message redacts like any other: placeholder text,
		// stripped raw, provenance, and a contract-valid record.
		if out[0].Text == nil || *out[0].Text != "[REDACTED: hr]" {
			t.Errorf("out[0].Text = %v, want %q", out[0].Text, "[REDACTED: hr]")
		}
		wantRaw, err := rawrecord.StripRaw(raw)
		if err != nil {
			t.Fatalf("StripRaw oracle: %v", err)
		}
		if !bytes.Equal(out[0].Raw, wantRaw) {
			t.Errorf("out[0].Raw = %s, want the stripped %s", out[0].Raw, wantRaw)
		}
		if !out[0].Redaction.Redacted {
			t.Error("out[0].Redaction.Redacted = false, want true")
		}
		if got := out[0].Redaction.ClassifiedAt; got != contractStamp {
			t.Errorf("out[0].Redaction.ClassifiedAt = %q, want %q", got, contractStamp)
		}
		if err := rawrecord.Validate(out[0]); err != nil {
			t.Errorf("rawrecord.Validate(out[0]) = %v, want nil", err)
		}
	})
}

// plaintextEchoRaw returns a fresh raw Slack message object whose plaintext
// appears in every container the strip contract covers: the top-level text, a
// section block's composition text and field value, a rich-text block's
// nested element text, the attachment's text, fallback, pretext, title, and
// field value, and the file's name and title. Identifiers, timestamps,
// colors, and field titles — the structure stripping must preserve — carry
// static non-plaintext values, so a plaintext byte surviving in a stripped
// raw can only come from a field the contract requires removed.
func plaintextEchoRaw(text string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(
		`{"type":"message","ts":"1234567890.000200","thread_ts":"1234567890.000100","user":"U123","text":%q,`+
			`"blocks":[{"type":"section","block_id":"B1","text":{"type":"mrkdwn","text":%q},"fields":[{"title":"Field","value":%q}]},`+
			`{"type":"rich_text","block_id":"B2","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":%q}]}]}],`+
			`"attachments":[{"id":1,"color":"36a64f","text":%q,"fallback":%q,"pretext":%q,"title":%q,"fields":[{"title":"Priority","value":%q}]}],`+
			`"files":[{"id":"F1","created":1712345678,"name":%q,"title":%q,"mimetype":"application/pdf"}]}`,
		text, text, text, text, text, text, text, text, text, text, text))
}

// serializationTestRecord returns a contract-valid record for the
// serialization-guarantee test: its plaintext lives exactly where the
// redaction contract removes it — the record's Text and the raw object's
// text-bearing fields — while the record-level reactions, files, and
// attachments carry non-plaintext metadata that must survive the rewrite
// untouched (MR-FR-002), so a leak in the serialized record can only be
// blamed on the two redaction paths. The content digest is the real digest
// of the raw object, because RedactBatch's output gate validates every
// output record, redacted ones included (MR-FR-005).
func serializationTestRecord(t *testing.T, text string) *rawrecord.MessageRecord {
	t.Helper()
	raw := plaintextEchoRaw(text)
	return &rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T123",
		ConversationID: "C456",
		TS:             "1234567890.000200",
		ThreadTS:       stringPtr("1234567890.000100"),
		User:           stringPtr("U123"),
		Text:           stringPtr(text),
		Reactions: []rawrecord.Reaction{
			{Name: "eyes", Users: []string{"U456"}, Count: 1},
		},
		Files: []rawrecord.File{
			{ID: "F1", Name: "offer-letter.pdf", Title: "Offer Letter", Mimetype: "application/pdf"},
		},
		Attachments: []rawrecord.Attachment{
			{ID: 1, Color: "36a64f", Title: "Offer"},
		},
		CollectedAt:   "2026-12-04T09:59:00Z",
		CollectorHost: "collector-1",
		ContentSHA256: mustContentHash(t, raw),
		Raw:           raw,
	}
}

// assertNoPlaintextInSerialization marshals a redacted output record through
// MessageRecord.MarshalJSON and asserts the leak-free guarantee over the
// resulting bytes (MR-FR-006): none of the plaintexts appears anywhere —
// first with the case-sensitive bytes.Contains check, then again in any
// casing — while the record's placeholder appears in the plaintext's place.
// The fixture texts contain no characters JSON escapes, so a raw substring
// search over the marshaled form sees every embedded occurrence.
func assertNoPlaintextInSerialization(t *testing.T, rec *rawrecord.MessageRecord, placeholder string, plaintexts ...string) {
	t.Helper()
	serialized, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("json.Marshal(redacted record): %v", err)
	}
	for _, plaintext := range plaintexts {
		if bytes.Contains(serialized, []byte(plaintext)) {
			t.Errorf("serialized record contains the plaintext %q: %s", plaintext, serialized)
		}
		if bytes.Contains(bytes.ToLower(serialized), bytes.ToLower([]byte(plaintext))) {
			t.Errorf("serialized record contains the plaintext %q in another casing: %s", plaintext, serialized)
		}
	}
	if !bytes.Contains(serialized, []byte(placeholder)) {
		t.Errorf("serialized record does not contain the placeholder %q: %s", placeholder, serialized)
	}
}

// TestRedactBatch_SerializedRecordContainsNoPlaintext is task 3.3's
// serialization-guarantee test (MR-FR-006): a redacted record, marshaled to
// JSON, carries the original plaintext nowhere in its bytes. The guarantee
// is the combination of the two rewrite paths — the placeholder replacing
// the record's Text (MR-FR-002) and rawrecord.StripRaw removing every
// text-bearing field from the raw (MR-FR-003), with the redaction block
// recording the outcome and its provenance (MR-FR-004) — so the test pins
// each path and then the serialized whole: the placeholder appears, and the
// plaintext does not, in its own casing and every other. The batch case
// repeats the guarantee for two distinct sensitive texts, each absent from
// its own serialized record.
func TestRedactBatch_SerializedRecordContainsNoPlaintext(t *testing.T) {
	t.Run("single financial message", func(t *testing.T) {
		const plaintext = "Sarah's salary is $180k"

		fake := &fakeClassifier{
			byText: map[string]ClassifyResult{
				plaintext: fixedResult(true, rawrecord.CategoryFinancial),
			},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
		}
		r, err := NewRedactor(fake, WithClock(contractClock))
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}
		input := serializationTestRecord(t, plaintext)

		out, err := r.RedactBatch(context.Background(), []*rawrecord.MessageRecord{input})
		if err != nil {
			t.Fatalf("RedactBatch: %v", err)
		}
		if len(out) != 1 {
			t.Fatalf("len(out) = %d, want 1", len(out))
		}
		rec := out[0]

		// The text path (MR-FR-002): the placeholder replaced the plaintext.
		if rec.Text == nil {
			t.Fatal("output Text = nil, want the placeholder")
		}
		if got, want := *rec.Text, "[REDACTED: financial]"; got != want {
			t.Errorf("output Text = %q, want %q", got, want)
		}

		// The metadata path (MR-FR-004): the record is self-describing about
		// the redaction — the outcome, the triggering category, the model,
		// and the batch's single stamp.
		wantRedaction := rawrecord.RedactionInfo{
			Redacted:     true,
			Categories:   []string{rawrecord.CategoryFinancial},
			Classifier:   "granite3-guardian:8b",
			ClassifiedAt: contractStamp,
		}
		if !reflect.DeepEqual(rec.Redaction, wantRedaction) {
			t.Errorf("output Redaction = %+v, want %+v", rec.Redaction, wantRedaction)
		}

		// The raw path (MR-FR-003): the raw is exactly rawrecord.StripRaw's
		// output for the pre-redaction raw — the oracle comparison — and a
		// byte search of the stripped raw alone finds no plaintext.
		wantRaw, err := rawrecord.StripRaw(input.Raw)
		if err != nil {
			t.Fatalf("StripRaw oracle: %v", err)
		}
		if !bytes.Equal(rec.Raw, wantRaw) {
			t.Fatalf("output Raw = %s, want the stripped %s", rec.Raw, wantRaw)
		}
		if bytes.Contains(rec.Raw, []byte(plaintext)) {
			t.Fatalf("stripped raw still contains the plaintext %q: %s", plaintext, rec.Raw)
		}

		// Structural proof the stripped raw lacks the original text fields:
		// every text-bearing key the strip contract enumerates — the
		// top-level text, the block composition text, the nested element
		// text, the block and attachment field values, the attachment's
		// text, fallback, pretext, and title, and the file's name and title
		// — is gone, while the identifiers and structure survive, so the
		// byte checks above cannot pass on an over-stripped or empty raw.
		var rawObj map[string]any
		if err := json.Unmarshal(rec.Raw, &rawObj); err != nil {
			t.Fatalf("output Raw is not valid JSON: %v", err)
		}
		if _, ok := rawObj["text"]; ok {
			t.Error(`stripped raw still has a top-level "text" key`)
		}
		for key, want := range map[string]any{
			"type": "message",
			"user": "U123",
			"ts":   "1234567890.000200",
		} {
			if got := rawObj[key]; got != want {
				t.Errorf("stripped raw %s = %v, want the surviving %v", key, got, want)
			}
		}

		blocks, _ := rawObj["blocks"].([]any)
		if len(blocks) != 2 {
			t.Fatalf("stripped raw blocks = %v, want the fixture's two blocks", rawObj["blocks"])
		}
		section, _ := blocks[0].(map[string]any)
		sectionText, _ := section["text"].(map[string]any)
		if _, ok := sectionText["text"]; ok {
			t.Error("blocks[].text.text was not stripped from the composition object")
		}
		if sectionText["type"] != "mrkdwn" {
			t.Errorf("blocks[].text.type = %v, want the surviving mrkdwn", sectionText["type"])
		}
		sectionFields, _ := section["fields"].([]any)
		if len(sectionFields) != 1 {
			t.Fatalf("stripped raw blocks[0].fields = %v, want the fixture's one field", section["fields"])
		}
		sectionField, _ := sectionFields[0].(map[string]any)
		if _, ok := sectionField["value"]; ok {
			t.Error("blocks[].fields[].value was not stripped")
		}
		if sectionField["title"] != "Field" {
			t.Errorf("blocks[].fields[].title = %v, want the surviving Field label", sectionField["title"])
		}

		rich, _ := blocks[1].(map[string]any)
		richElements, _ := rich["elements"].([]any)
		if len(richElements) != 1 {
			t.Fatalf("stripped raw blocks[1].elements = %v, want the fixture's one element", rich["elements"])
		}
		richSection, _ := richElements[0].(map[string]any)
		richParts, _ := richSection["elements"].([]any)
		if len(richParts) != 1 {
			t.Fatalf("stripped raw blocks[1].elements[0].elements = %v, want the fixture's one part", richSection["elements"])
		}
		richPart, _ := richParts[0].(map[string]any)
		if _, ok := richPart["text"]; ok {
			t.Error("blocks[].elements[].elements[].text was not stripped")
		}

		attachments, _ := rawObj["attachments"].([]any)
		if len(attachments) != 1 {
			t.Fatalf("stripped raw attachments = %v, want the fixture's one attachment", rawObj["attachments"])
		}
		attachment, _ := attachments[0].(map[string]any)
		for _, key := range []string{"text", "fallback", "pretext", "title"} {
			if _, ok := attachment[key]; ok {
				t.Errorf("stripped raw attachments[0] still has its %q key", key)
			}
		}
		if attachment["color"] != "36a64f" {
			t.Errorf("stripped raw attachments[0].color = %v, want the surviving 36a64f", attachment["color"])
		}
		attachmentFields, _ := attachment["fields"].([]any)
		if len(attachmentFields) != 1 {
			t.Fatalf("stripped raw attachments[0].fields = %v, want the fixture's one field", attachment["fields"])
		}
		attachmentField, _ := attachmentFields[0].(map[string]any)
		if _, ok := attachmentField["value"]; ok {
			t.Error("attachments[].fields[].value was not stripped")
		}
		if attachmentField["title"] != "Priority" {
			t.Errorf("attachments[].fields[].title = %v, want the surviving Priority label", attachmentField["title"])
		}

		files, _ := rawObj["files"].([]any)
		if len(files) != 1 {
			t.Fatalf("stripped raw files = %v, want the fixture's one file", rawObj["files"])
		}
		file, _ := files[0].(map[string]any)
		for _, key := range []string{"name", "title"} {
			if _, ok := file[key]; ok {
				t.Errorf("stripped raw files[0] still has its %q key", key)
			}
		}
		if file["id"] != "F1" {
			t.Errorf(`stripped raw files[0].id = %v, want the surviving "F1"`, file["id"])
		}

		// The serialized whole (MR-FR-006): marshaling the output record
		// yields bytes with the plaintext nowhere — in its own casing and
		// every other — and the placeholder present in its place.
		assertNoPlaintextInSerialization(t, rec, "[REDACTED: financial]", plaintext)
	})

	t.Run("batch with two distinct sensitive texts", func(t *testing.T) {
		// MR-FR-006's two-message scenario: each record's serialization must
		// lack its own original text — and its sibling's, since either would
		// be a leak.
		texts := []string{
			"Sarah's salary is $180k",
			"John's termination is Friday",
		}
		wantPlaceholders := []string{
			"[REDACTED: financial]",
			"[REDACTED: termination]",
		}
		wantCategories := [][]string{
			{rawrecord.CategoryFinancial},
			{rawrecord.CategoryTermination},
		}

		fake := &fakeClassifier{
			byText: map[string]ClassifyResult{
				texts[0]: fixedResult(true, rawrecord.CategoryFinancial),
				texts[1]: fixedResult(true, rawrecord.CategoryTermination),
			},
			defaultResult: fixedResult(false, rawrecord.CategoryNone),
		}
		r, err := NewRedactor(fake, WithClock(contractClock))
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}
		inputs := []*rawrecord.MessageRecord{
			serializationTestRecord(t, texts[0]),
			serializationTestRecord(t, texts[1]),
		}

		out, err := r.RedactBatch(context.Background(), inputs)
		if err != nil {
			t.Fatalf("RedactBatch: %v", err)
		}
		if len(out) != len(inputs) {
			t.Fatalf("len(out) = %d, want %d", len(out), len(inputs))
		}

		// One batch, one call, both texts in order (MR-FR-001) — the batch
		// shape the per-record guarantee rides on.
		if fake.calls != 1 {
			t.Errorf("classifier calls = %d, want 1", fake.calls)
		}
		if len(fake.texts) != 1 || !reflect.DeepEqual(fake.texts[0], texts) {
			t.Errorf("classifier texts = %v, want %v in one call", fake.texts, texts)
		}

		for i, rec := range out {
			// Both rewrite paths held for each record: the placeholder text
			// (MR-FR-002), the StripRaw-oracle raw (MR-FR-003), and the
			// redaction block recording the outcome (MR-FR-004).
			if rec.Text == nil {
				t.Fatalf("out[%d].Text = nil, want %q", i, wantPlaceholders[i])
			}
			if got := *rec.Text; got != wantPlaceholders[i] {
				t.Errorf("out[%d].Text = %q, want %q", i, got, wantPlaceholders[i])
			}
			wantRaw, err := rawrecord.StripRaw(inputs[i].Raw)
			if err != nil {
				t.Fatalf("StripRaw oracle for out[%d]: %v", i, err)
			}
			if !bytes.Equal(rec.Raw, wantRaw) {
				t.Errorf("out[%d].Raw = %s, want the stripped %s", i, rec.Raw, wantRaw)
			}
			if !rec.Redaction.Redacted {
				t.Errorf("out[%d].Redaction.Redacted = false, want true", i)
			}
			if !reflect.DeepEqual(rec.Redaction.Categories, wantCategories[i]) {
				t.Errorf("out[%d].Redaction.Categories = %v, want %v", i,
					rec.Redaction.Categories, wantCategories[i])
			}
			if bytes.Contains(rec.Raw, []byte(texts[i])) {
				t.Errorf("out[%d] stripped raw still contains the plaintext %q: %s", i, texts[i], rec.Raw)
			}

			// The serialized record (MR-FR-006): each record's JSON lacks
			// its own original text and its sibling's, in every casing,
			// while its own placeholder appears.
			assertNoPlaintextInSerialization(t, rec, wantPlaceholders[i], texts...)
		}
	})
}
