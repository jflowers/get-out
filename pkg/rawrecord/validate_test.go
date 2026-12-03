package rawrecord

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestValidate_AcceptsScenarioFixtures runs every scenario fixture from the
// round-trip tests (tasks 6.1 through 6.3) through both validation entry
// points: Validate on the Go value and ValidateBytes on its marshaled wire
// form. The two must agree, and the wire form is what every non-Go consumer
// of the contract sees, so a fixture that passes one but not the other would
// mean the Go types and the embedded schema have drifted.
func TestValidate_AcceptsScenarioFixtures(t *testing.T) {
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
				t.Fatalf("Validate rejected a valid fixture: %v", err)
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatalf("Marshal fixture: %v", err)
			}
			if err := ValidateBytes(data); err != nil {
				t.Fatalf("ValidateBytes rejected the fixture's wire form: %v", err)
			}
		})
	}
}

// TestValidate_NilRecordRejected pins the nil guard: Validate must fail
// loudly rather than marshaling a nil record into an invalid empty object.
func TestValidate_NilRecordRejected(t *testing.T) {
	err := Validate(nil)
	if err == nil {
		t.Fatal("Validate(nil) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "record is nil") {
		t.Errorf("error %q does not name the nil record", err)
	}
}

// TestValidate_RejectsInvalidRecords is the invalid-fixture table: each case
// mutates one field of a valid base record to a contract violation. Beyond
// failing, every error MUST name the failing field — via the JSON Pointer
// location the schema validator reports, such as '/ts' or
// '/redaction/categories' — because an error that does not say which field
// broke forces the ingest receiver to guess (spec requirement: validation
// failures name the failing field). Each error must also carry the
// "rawrecord: validate:" context prefix.
func TestValidate_RejectsInvalidRecords(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*MessageRecord)
		wantField string
	}{
		{"TSMissingFraction", func(r *MessageRecord) {
			r.TS = "1712345678"
		}, "'/ts'"},
		{"TSNotNumeric", func(r *MessageRecord) {
			r.TS = "not-a-timestamp"
		}, "'/ts'"},
		{"ThreadTSMissingFraction", func(r *MessageRecord) {
			r.ThreadTS = ptr("1712345700")
		}, "'/thread_ts'"},
		{"TeamIDLowercase", func(r *MessageRecord) {
			r.TeamID = "t06ddj2uh2m"
		}, "'/team_id'"},
		{"ConversationIDPathTraversal", func(r *MessageRecord) {
			r.ConversationID = "../etc/passwd"
		}, "'/conversation_id'"},
		{"ConversationIDContainsSeparator", func(r *MessageRecord) {
			r.ConversationID = "C06/DDJ2"
		}, "'/conversation_id'"},
		{"UnknownRedactionCategory", func(r *MessageRecord) {
			r.Redaction.Redacted = true
			r.Redaction.Categories = []string{"quantum-physics"}
		}, "'/redaction/categories/0'"},
		{"CategoriesOnUnredactedRecord", func(r *MessageRecord) {
			r.Redaction.Categories = []string{CategoryHR}
		}, "'/redaction/categories'"},
		{"FutureSchemaVersion", func(r *MessageRecord) {
			r.SchemaVersion = 2
		}, "'/schema_version'"},
		{"ZeroSchemaVersion", func(r *MessageRecord) {
			r.SchemaVersion = 0
		}, "'/schema_version'"},
		{"CollectedAtSpaceSeparated", func(r *MessageRecord) {
			r.CollectedAt = "2026-12-03 10:00:00"
		}, "'/collected_at'"},
		{"CollectedAtNotATimestamp", func(r *MessageRecord) {
			r.CollectedAt = "yesterday"
		}, "'/collected_at'"},
		{"ContentSHA256TooShort", func(r *MessageRecord) {
			r.ContentSHA256 = strings.Repeat("a", 63)
		}, "'/content_sha256'"},
		{"ContentSHA256TooLong", func(r *MessageRecord) {
			r.ContentSHA256 = strings.Repeat("a", 65)
		}, "'/content_sha256'"},
		{"ContentSHA256Uppercase", func(r *MessageRecord) {
			r.ContentSHA256 = strings.Repeat("A", 64)
		}, "'/content_sha256'"},
		{"TeamIDEmpty", func(r *MessageRecord) {
			r.TeamID = ""
		}, "'/team_id'"},
		{"UserEmpty", func(r *MessageRecord) {
			r.User = ptr("")
		}, "'/user'"},
		{"UserNull", func(r *MessageRecord) {
			r.User = nil
		}, "'/user'"},
		{"CollectorHostEmpty", func(r *MessageRecord) {
			r.CollectorHost = ""
		}, "'/collector_host'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := validTopLevelRecord(t)
			tt.mutate(&record)

			err := Validate(&record)
			if err == nil {
				t.Fatalf("Validate accepted an invalid record: mutate %s", tt.name)
			}
			if !strings.Contains(err.Error(), "rawrecord: validate:") {
				t.Errorf("error %q is missing the rawrecord validate context prefix", err)
			}
			if !strings.Contains(err.Error(), tt.wantField) {
				t.Errorf("error %q does not name the failing field %s", err, tt.wantField)
			}
		})
	}
}

// TestValidateBytes_RejectsUnknownProperty pins additionalProperties: false
// at the record level. The Go struct cannot produce an unknown key — its
// MarshalJSON emits exactly the eighteen version 1 keys — so the wire-bytes
// entry point is where a foreign key from a non-Go writer must be caught.
func TestValidateBytes_RejectsUnknownProperty(t *testing.T) {
	data := withFixtureFields(t, func(fields map[string]json.RawMessage) {
		fields["surprise_key"] = json.RawMessage(`true`)
	})
	err := ValidateBytes(data)
	if err == nil {
		t.Fatalf("ValidateBytes accepted a record with an unknown key: %s", data)
	}
	if !strings.Contains(err.Error(), "surprise_key") {
		t.Errorf("error %q does not name the unknown key", err)
	}
	if !strings.Contains(err.Error(), "rawrecord: validate:") {
		t.Errorf("error %q is missing the rawrecord validate context prefix", err)
	}
}

// TestValidateBytes_RejectsMissingProperty pins the required list: a line
// missing any of the eighteen keys is not a complete version 1 record, and
// the error must name the key that is absent.
func TestValidateBytes_RejectsMissingProperty(t *testing.T) {
	data := withFixtureFields(t, func(fields map[string]json.RawMessage) {
		delete(fields, "ts")
	})
	err := ValidateBytes(data)
	if err == nil {
		t.Fatalf("ValidateBytes accepted a record missing the ts key: %s", data)
	}
	if !strings.Contains(err.Error(), "'ts'") {
		t.Errorf("error %q does not name the missing key", err)
	}
}

// withFixtureFields marshals the top-level scenario fixture, hands its field
// map to edit, and returns the re-marshaled bytes. Building the edited wire
// form from a fixture — rather than a hand-written JSON literal — keeps the
// valid half of every byte-level test identical to the fixtures the
// round-trip and golden tests pin.
func withFixtureFields(t *testing.T, edit func(map[string]json.RawMessage)) []byte {
	t.Helper()
	data, err := json.Marshal(validTopLevelRecord(t))
	if err != nil {
		t.Fatalf("Marshal fixture: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("Decode fixture fields: %v", err)
	}
	edit(fields)
	edited, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("Re-marshal edited fields: %v", err)
	}
	return edited
}
