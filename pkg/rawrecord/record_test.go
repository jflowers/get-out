package rawrecord

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// minimalRecord returns the smallest complete record: a top-level message
// with no thread parent, no subtype, no text, and no Slack metadata, so
// every nullable field is nil and every array field is nil — exactly the
// shape whose wire encoding the uniform key-emission contract pins.
func minimalRecord() MessageRecord {
	return MessageRecord{
		SchemaVersion:  SchemaVersion,
		TeamID:         "T06DDJ2UH2M",
		ConversationID: "C06DDJ2UH2M",
		TS:             "1712345678.000100",
		CollectedAt:    "2026-12-03T10:00:00Z",
		CollectorHost:  "collector-1",
		ContentSHA256:  "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Raw:            json.RawMessage(`{"type":"message","user":"U06DDJ2UH2M","ts":"1712345678.000100"}`),
	}
}

// versionOneKeys is the complete version 1 key set every record carries on
// the wire, in schema declaration order. The key-emission test and the
// golden-file verification tests share it so both pin the same eighteen
// keys.
var versionOneKeys = []string{
	"schema_version", "team_id", "conversation_id", "ts", "thread_ts",
	"user", "subtype", "text", "deleted", "redaction", "edited",
	"reactions", "files", "attachments", "collected_at",
	"collector_host", "content_sha256", "raw",
}

func TestMarshalJSON_MinimalRecordEmitsEveryKey(t *testing.T) {
	data, err := json.Marshal(minimalRecord())
	if err != nil {
		t.Fatalf("Marshal minimal record: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("Unmarshal marshaled record: %v", err)
	}

	for _, key := range versionOneKeys {
		if _, ok := fields[key]; !ok {
			t.Errorf("marshaled record is missing key %q; got %s", key, data)
		}
	}
	if len(fields) != len(versionOneKeys) {
		t.Errorf("marshaled record has %d keys, want exactly %d (no extras)", len(fields), len(versionOneKeys))
	}

	// Absent nullable values serialize as null and absent arrays as [],
	// never null.
	for key, want := range map[string]string{
		"thread_ts":   "null",
		"user":        "null",
		"subtype":     "null",
		"text":        "null",
		"edited":      "null",
		"reactions":   "[]",
		"files":       "[]",
		"attachments": "[]",
	} {
		if got := string(fields[key]); got != want {
			t.Errorf("key %q serialized as %s, want %s", key, got, want)
		}
	}

	// The redaction block is always a fully-populated four-key object.
	var redaction map[string]json.RawMessage
	if err := json.Unmarshal(fields["redaction"], &redaction); err != nil {
		t.Fatalf("Unmarshal redaction block: %v", err)
	}
	for key, want := range map[string]string{
		"redacted":      "false",
		"categories":    "[]",
		"classifier":    `""`,
		"classified_at": `""`,
	} {
		if got := string(redaction[key]); got != want {
			t.Errorf("redaction.%s serialized as %s, want %s", key, got, want)
		}
	}
	if len(redaction) != 4 {
		t.Errorf("redaction block has %d keys, want 4", len(redaction))
	}
}

func TestMarshalJSON_DoesNotMutateRecord(t *testing.T) {
	record := minimalRecord()
	first, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("Marshal record (first pass): %v", err)
	}
	if record.Reactions != nil || record.Files != nil || record.Attachments != nil {
		t.Fatalf("MarshalJSON mutated the record's nil slice fields")
	}
	if record.Redaction.Categories != nil {
		t.Fatalf("MarshalJSON mutated Redaction.Categories")
	}
	second, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("Marshal record (second pass): %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("repeated marshals of the same record differ:\nfirst:  %s\nsecond: %s", first, second)
	}
}

func TestMarshalJSON_PopulatedRecordRoundTrips(t *testing.T) {
	user := "U06DDJ2UH2M"
	threadTS := "1712345678.000100"
	subtype := "message_changed"
	text := "[redacted]"
	record := MessageRecord{
		SchemaVersion:  SchemaVersion,
		TeamID:         "T06DDJ2UH2M",
		ConversationID: "C06DDJ2UH2M",
		TS:             "1712345999.000200",
		ThreadTS:       &threadTS,
		User:           &user,
		Subtype:        &subtype,
		Text:           &text,
		Redaction: RedactionInfo{
			Redacted:     true,
			Categories:   []string{CategoryHR},
			Classifier:   "granite-guardian:8b",
			ClassifiedAt: "2026-12-03T10:00:00Z",
		},
		Edited: &Edited{User: "U06DDJ2UH2M", TS: "1712345999.000200"},
		Reactions: []Reaction{
			{Name: "thumbsup", Users: []string{"U06DDJ2UH2M"}, Count: 1},
		},
		Files: []File{
			{ID: "F08ABCD1234", Name: "doc.pdf", Mimetype: "application/pdf", Size: 1024},
		},
		Attachments: []Attachment{
			{ID: 1, Title: "Link", TitleLink: "https://example.com"},
		},
		CollectedAt:   "2026-12-03T10:00:01Z",
		CollectorHost: "collector-1",
		ContentSHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		Raw:           json.RawMessage(`{"type":"message","ts":"1712345999.000200"}`),
	}

	first, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("Marshal populated record: %v", err)
	}
	var restored MessageRecord
	if err := json.Unmarshal(first, &restored); err != nil {
		t.Fatalf("Unmarshal populated record: %v", err)
	}
	second, err := json.Marshal(restored)
	if err != nil {
		t.Fatalf("Re-marshal restored record: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("round-trip changed the wire form:\nfirst:  %s\nsecond: %s", first, second)
	}
	if !reflect.DeepEqual(record, restored) {
		t.Errorf("round-trip changed the record value:\ngot:  %+v\nwant: %+v", restored, record)
	}
}

func TestRedactionInfo_MarshalJSON_NilCategoriesEmitEmptyArray(t *testing.T) {
	data, err := json.Marshal(RedactionInfo{})
	if err != nil {
		t.Fatalf("Marshal zero RedactionInfo: %v", err)
	}
	want := `{"redacted":false,"categories":[],"classifier":"","classified_at":""}`
	if got := string(data); got != want {
		t.Errorf("marshaled RedactionInfo = %s, want %s", got, want)
	}
}

func TestMarshalJSON_InvalidRawReturnsWrappedError(t *testing.T) {
	record := minimalRecord()
	record.Raw = json.RawMessage(`{"broken"`)
	_, err := json.Marshal(record)
	if err == nil {
		t.Fatalf("Marshal record with invalid raw: want error, got nil")
	}
	if !strings.Contains(err.Error(), "rawrecord: marshal message record") {
		t.Errorf("error %q is missing the rawrecord marshal context prefix", err)
	}
}

// Fixture data shared by the round-trip and golden-file tests (tasks 6.1
// through 6.3): one workspace, conversation, and user keep the scenario
// fixtures internally consistent, and every timestamp is either an RFC 3339
// UTC value or a Slack-shaped seconds.microseconds value, so every fixture
// passes Validate. fixtureParentTS is the top-level message the other
// scenarios reference — the thread reply hangs off it and the tombstone
// deletes it — and fixtureTombstoneCollectedAt is deliberately newer than
// fixtureCollectedAt so the tombstone wins revision resolution.
const (
	fixtureTeamID               = "T06DDJ2UH2M"
	fixtureConversationID       = "C06DDJ2UH2M"
	fixtureUserID               = "U06DDJ2UH2M"
	fixtureParentTS             = "1712345678.000100"
	fixtureReplyTS              = "1712345700.000200"
	fixtureEditedTS             = "1712345710.000250"
	fixtureRedactedTS           = "1712345800.000300"
	fixtureDeleteEventTS        = "1712345900.000400"
	fixtureSubtype              = "message_changed"
	fixtureReplyText            = "the reply that threads the needle"
	fixtureFullText             = "shipping the raw record contract, now with reactions"
	fixturePlaceholder          = "[redacted]"
	fixtureClassifier           = "granite-guardian:8b"
	fixtureClassifiedAt         = "2026-12-03T10:00:00Z"
	fixtureCollectedAt          = "2026-12-03T10:00:01Z"
	fixtureTombstoneCollectedAt = "2026-12-03T11:00:00Z"
	fixtureCollectorHost        = "collector-1"
)

// ptr returns a pointer to v so fixture builders can set nullable fields
// to non-null values without local-variable boilerplate.
func ptr[T any](v T) *T {
	return &v
}

// mustMarshal marshals v to compact JSON, failing the test on error.
// Fixture builders use it to build raw message objects from Go values, so
// the embedded raw is always well-formed and consistent with the record's
// own fields.
func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal fixture raw object: %v", err)
	}
	return data
}

// mustContentHash returns the content hash of rawMsg, failing the test on
// error. Fixture builders use it so ContentSHA256 is the real digest of
// the fixture's pre-redaction message, exactly as the collector computes
// it, rather than an arbitrary 64-character string.
func mustContentHash(t *testing.T, rawMsg json.RawMessage) string {
	t.Helper()
	digest, err := ContentHash(rawMsg)
	if err != nil {
		t.Fatalf("ContentHash(%s): %v", rawMsg, err)
	}
	return digest
}

// newValidRecord returns the shared skeleton of a complete, schema-valid
// record — identity, collection metadata, and an unredacted redaction
// block — for the message with the given ts and observed raw object. Every
// scenario fixture derives from it so the shared fields cannot drift.
//
// Empty arrays are expressed as empty slices rather than nil: encoding/json
// decodes [] into a non-nil empty slice, so a nil array would not survive a
// round trip as a deep-equal value even though its wire form is identical.
// The golden tests pin that wire form.
func newValidRecord(t *testing.T, ts string, raw json.RawMessage) MessageRecord {
	t.Helper()
	return MessageRecord{
		SchemaVersion:  SchemaVersion,
		TeamID:         fixtureTeamID,
		ConversationID: fixtureConversationID,
		TS:             ts,
		User:           ptr(fixtureUserID),
		Reactions:      []Reaction{},
		Files:          []File{},
		Attachments:    []Attachment{},
		Redaction: RedactionInfo{
			Categories:   []string{},
			Classifier:   fixtureClassifier,
			ClassifiedAt: fixtureClassifiedAt,
		},
		CollectedAt:   fixtureCollectedAt,
		CollectorHost: fixtureCollectorHost,
		ContentSHA256: mustContentHash(t, raw),
		Raw:           raw,
	}
}

// validTopLevelRecord returns a record for a plain top-level message: no
// thread parent, no subtype, no text, and no Slack metadata. Unlike
// minimalRecord above — a wire-form probe whose null user Validate rejects
// — this is the smallest complete record Validate accepts, so its wire
// form pins the null and [] encoding of every absent value.
func validTopLevelRecord(t *testing.T) MessageRecord {
	t.Helper()
	raw := mustMarshal(t, map[string]any{
		"type": "message",
		"user": fixtureUserID,
		"ts":   fixtureParentTS,
	})
	return newValidRecord(t, fixtureParentTS, raw)
}

// validThreadReplyRecord returns a record for a thread reply to the
// message validTopLevelRecord describes: its own ts plus thread_ts pointing
// at the parent.
func validThreadReplyRecord(t *testing.T) MessageRecord {
	t.Helper()
	raw := mustMarshal(t, map[string]any{
		"type":      "message",
		"user":      fixtureUserID,
		"text":      fixtureReplyText,
		"ts":        fixtureReplyTS,
		"thread_ts": fixtureParentTS,
	})
	record := newValidRecord(t, fixtureReplyTS, raw)
	record.ThreadTS = ptr(fixtureParentTS)
	record.Text = ptr(fixtureReplyText)
	return record
}

// validRedactedRecord returns a record for a redacted message, following
// the collector's real flow: ContentSHA256 digests the pre-redaction
// message, StripRaw produces the raw the record carries, and Text holds
// the redaction placeholder the redaction policy will own (issue #22).
func validRedactedRecord(t *testing.T) MessageRecord {
	t.Helper()
	original := mustMarshal(t, map[string]any{
		"type": "message",
		"user": fixtureUserID,
		"text": "the quarterly numbers are down and layoffs are coming",
		"ts":   fixtureRedactedTS,
	})
	stripped, err := StripRaw(original)
	if err != nil {
		t.Fatalf("StripRaw(%s): %v", original, err)
	}
	// The skeleton hashes the pre-redaction message — redaction changes
	// what a record reveals, not which message it is — and the record then
	// carries the stripped object as raw.
	record := newValidRecord(t, fixtureRedactedTS, original)
	record.Raw = stripped
	record.Text = ptr(fixturePlaceholder)
	record.Redaction = RedactionInfo{
		Redacted:     true,
		Categories:   []string{CategoryFinancial, CategoryTermination},
		Classifier:   fixtureClassifier,
		ClassifiedAt: fixtureClassifiedAt,
	}
	return record
}

// validTombstoneRecord returns a tombstone for the collected deletion of
// the message validTopLevelRecord describes. Per the revision semantics
// the tombstone carries the deleted message's ts with a newer
// collected_at, and readers resolve it from deleted alone — no Slack
// subtype is required, so the record leaves subtype null while raw keeps
// the deletion event exactly as observed.
func validTombstoneRecord(t *testing.T) MessageRecord {
	t.Helper()
	raw := mustMarshal(t, map[string]any{
		"type":       "message",
		"subtype":    "message_deleted",
		"hidden":     true,
		"deleted_ts": fixtureParentTS,
		"ts":         fixtureDeleteEventTS,
	})
	record := newValidRecord(t, fixtureParentTS, raw)
	record.Deleted = true
	record.CollectedAt = fixtureTombstoneCollectedAt
	return record
}

// validFullRecord returns a record with every field carrying a value:
// thread parent, subtype, text, edit metadata, and populated reactions,
// files, and attachments. The file fixture populates all twenty wire keys
// because the schema requires every one of them.
func validFullRecord(t *testing.T) MessageRecord {
	t.Helper()
	raw := mustMarshal(t, map[string]any{
		"type":      "message",
		"user":      fixtureUserID,
		"text":      fixtureFullText,
		"ts":        fixtureReplyTS,
		"thread_ts": fixtureParentTS,
		"edited":    map[string]string{"user": fixtureUserID, "ts": fixtureEditedTS},
	})
	record := newValidRecord(t, fixtureReplyTS, raw)
	record.ThreadTS = ptr(fixtureParentTS)
	record.Subtype = ptr(fixtureSubtype)
	record.Text = ptr(fixtureFullText)
	record.Edited = &Edited{User: fixtureUserID, TS: fixtureEditedTS}
	record.Reactions = []Reaction{
		{Name: "thumbsup", Users: []string{fixtureUserID}, Count: 1},
	}
	record.Files = []File{{
		ID:                 "F08ABCD1234",
		Created:            1712345678,
		Name:               "q3-report.pdf",
		Title:              "Q3 report",
		Mimetype:           "application/pdf",
		Filetype:           "pdf",
		PrettyType:         "PDF",
		User:               fixtureUserID,
		Size:               2048,
		Mode:               "hosted",
		IsExternal:         false,
		ExternalType:       "",
		IsPublic:           true,
		PublicURLShared:    false,
		URLPrivate:         "https://example.com/q3-report.pdf",
		URLPrivateDownload: "https://example.com/download/q3-report.pdf",
		Permalink:          "https://example.com/permalink/F08ABCD1234",
		PermalinkPublic:    "https://example.com/public/F08ABCD1234",
	}}
	record.Attachments = []Attachment{{
		ID:        1,
		Color:     "36a64f",
		Title:     "raw record contract",
		TitleLink: "https://example.com/design",
		Text:      "the collector-to-archive design document",
	}}
	return record
}

// roundTrip marshals record and unmarshals the bytes back, returning the
// restored record and the bytes it was restored from, failing the test on
// any step.
func roundTrip(t *testing.T, record MessageRecord) (MessageRecord, []byte) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("Marshal record: %v", err)
	}
	var restored MessageRecord
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("Unmarshal marshaled record: %v", err)
	}
	return restored, data
}

// TestMessageRecord_RoundTripsScenarios runs every scenario fixture
// through a marshal → unmarshal → re-marshal cycle. The restored record
// must be deep-equal to the original and must re-marshal to the same
// bytes: a reader that reshaped a record would corrupt the append-only
// store's revision semantics. Every fixture is also a complete record, so
// a fixture that stops passing Validate has drifted from the contract.
func TestMessageRecord_RoundTripsScenarios(t *testing.T) {
	scenarios := []struct {
		name   string
		record func(*testing.T) MessageRecord
	}{
		{"TopLevelMessage", validTopLevelRecord},
		{"ThreadReply", validThreadReplyRecord},
		{"RedactedMessage", validRedactedRecord},
		{"Tombstone", validTombstoneRecord},
		{"ReactionsFilesAttachmentsEdited", validFullRecord},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			record := scenario.record(t)

			if err := Validate(&record); err != nil {
				t.Fatalf("scenario fixture does not validate: %v", err)
			}

			restored, first := roundTrip(t, record)
			second, err := json.Marshal(restored)
			if err != nil {
				t.Fatalf("Re-marshal restored record: %v", err)
			}
			if !bytes.Equal(first, second) {
				t.Errorf("round-trip changed the wire form:\nfirst:  %s\nsecond: %s", first, second)
			}
			if !reflect.DeepEqual(record, restored) {
				t.Errorf("round-trip changed the record value:\ngot:  %+v\nwant: %+v", restored, record)
			}
		})
	}
}

// TestMessageRecord_RoundTripNullableFields pins how the nullable keys
// survive a round trip per scenario: JSON null must leave the pointer
// fields nil, and a populated pointer must come back with its exact value.
func TestMessageRecord_RoundTripNullableFields(t *testing.T) {
	t.Run("TopLevelMessageLeavesNullablesNull", func(t *testing.T) {
		restored, _ := roundTrip(t, validTopLevelRecord(t))
		if restored.ThreadTS != nil {
			t.Errorf("thread_ts = %q after round trip, want null", *restored.ThreadTS)
		}
		if restored.Subtype != nil {
			t.Errorf("subtype = %q after round trip, want null", *restored.Subtype)
		}
		if restored.Text != nil {
			t.Errorf("text = %q after round trip, want null", *restored.Text)
		}
		if restored.Edited != nil {
			t.Errorf("edited = %+v after round trip, want null", *restored.Edited)
		}
	})
	t.Run("ThreadReplyPreservesThreadTS", func(t *testing.T) {
		restored, _ := roundTrip(t, validThreadReplyRecord(t))
		if restored.ThreadTS == nil {
			t.Fatalf("thread_ts is null after round trip, want the parent %q", fixtureParentTS)
		}
		if *restored.ThreadTS != fixtureParentTS {
			t.Errorf("thread_ts = %q after round trip, want the parent %q", *restored.ThreadTS, fixtureParentTS)
		}
		if restored.Text == nil || *restored.Text != fixtureReplyText {
			t.Errorf("text = %v after round trip, want %q", restored.Text, fixtureReplyText)
		}
	})
	t.Run("RedactedMessagePreservesRedaction", func(t *testing.T) {
		restored, _ := roundTrip(t, validRedactedRecord(t))
		if !restored.Redaction.Redacted {
			t.Error("redaction.redacted = false after round trip, want true")
		}
		wantCategories := []string{CategoryFinancial, CategoryTermination}
		if !reflect.DeepEqual(restored.Redaction.Categories, wantCategories) {
			t.Errorf("redaction.categories = %v after round trip, want %v", restored.Redaction.Categories, wantCategories)
		}
		if restored.Redaction.Classifier != fixtureClassifier {
			t.Errorf("redaction.classifier = %q after round trip, want %q", restored.Redaction.Classifier, fixtureClassifier)
		}
		if restored.Redaction.ClassifiedAt != fixtureClassifiedAt {
			t.Errorf("redaction.classified_at = %q after round trip, want %q", restored.Redaction.ClassifiedAt, fixtureClassifiedAt)
		}
		if restored.Text == nil || *restored.Text != fixturePlaceholder {
			t.Errorf("text = %v after round trip, want the placeholder %q", restored.Text, fixturePlaceholder)
		}
	})
	t.Run("TombstonePreservesDeletedFlag", func(t *testing.T) {
		restored, _ := roundTrip(t, validTombstoneRecord(t))
		if !restored.Deleted {
			t.Error("deleted = false after round trip, want true")
		}
		if restored.TS != fixtureParentTS {
			t.Errorf("ts = %q after round trip, want the deleted message's ts %q", restored.TS, fixtureParentTS)
		}
		if restored.CollectedAt != fixtureTombstoneCollectedAt {
			t.Errorf("collected_at = %q after round trip, want the newer %q", restored.CollectedAt, fixtureTombstoneCollectedAt)
		}
	})
	t.Run("FullRecordPopulatesEveryNullable", func(t *testing.T) {
		restored, _ := roundTrip(t, validFullRecord(t))
		if restored.ThreadTS == nil || *restored.ThreadTS != fixtureParentTS {
			t.Errorf("thread_ts = %v after round trip, want the parent %q", restored.ThreadTS, fixtureParentTS)
		}
		if restored.Subtype == nil || *restored.Subtype != fixtureSubtype {
			t.Errorf("subtype = %v after round trip, want %q", restored.Subtype, fixtureSubtype)
		}
		if restored.Text == nil || *restored.Text != fixtureFullText {
			t.Errorf("text = %v after round trip, want %q", restored.Text, fixtureFullText)
		}
		if restored.Edited == nil || restored.Edited.TS != fixtureEditedTS {
			t.Errorf("edited = %+v after round trip, want edit ts %q", restored.Edited, fixtureEditedTS)
		}
		if len(restored.Reactions) != 1 || restored.Reactions[0].Name != "thumbsup" {
			t.Errorf("reactions = %+v after round trip, want one thumbsup", restored.Reactions)
		}
		if len(restored.Files) != 1 || restored.Files[0].ID != "F08ABCD1234" {
			t.Errorf("files = %+v after round trip, want file F08ABCD1234", restored.Files)
		}
		if len(restored.Attachments) != 1 || restored.Attachments[0].ID != 1 {
			t.Errorf("attachments = %+v after round trip, want attachment 1", restored.Attachments)
		}
	})
}
