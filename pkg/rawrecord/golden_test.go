package rawrecord

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// updateGoldens switches the golden tests from comparing against the
// committed files to rewriting them, for regenerating after an intentional
// contract change:
//
//	go test ./pkg/rawrecord -run TestGolden -update
//
// The comparison path (what CI runs) only ever reads the golden files; the
// rewrite path is a deliberate developer action, so test isolation is
// unaffected.
var updateGoldens = flag.Bool("update", false, "rewrite golden files instead of comparing")

// goldenScenarios pairs each golden file with the fixture that produces
// it. The golden file holds the record exactly as one JSONL line: the
// marshaled bytes plus the line's terminating newline.
var goldenScenarios = []struct {
	name   string
	record func(*testing.T) MessageRecord
}{
	{"minimal", validTopLevelRecord},
	{"full", validFullRecord},
	{"thread-reply", validThreadReplyRecord},
	{"redacted", validRedactedRecord},
	{"tombstone", validTombstoneRecord},
}

// TestGolden_MarshaledRecordsMatchGoldenFiles marshals each scenario
// fixture and compares the bytes against its committed golden file, so the
// version 1 wire form cannot drift silently: any change to key presence,
// key order, null encoding, or array encoding shows up as a byte
// difference.
func TestGolden_MarshaledRecordsMatchGoldenFiles(t *testing.T) {
	for _, scenario := range goldenScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			data, err := json.Marshal(scenario.record(t))
			if err != nil {
				t.Fatalf("Marshal %s fixture: %v", scenario.name, err)
			}
			// Golden fixtures are complete records; a fixture that stops
			// validating has drifted from the contract.
			if err := ValidateBytes(data); err != nil {
				t.Fatalf("%s fixture does not validate: %v", scenario.name, err)
			}

			want := append(bytes.Clone(data), '\n')
			path := filepath.Join("testdata", scenario.name+".golden")
			if *updateGoldens {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatalf("Create testdata directory: %v", err)
				}
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatalf("Write golden file %s: %v", path, err)
				}
				return
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("Read golden file %s: %v — run `go test ./pkg/rawrecord -run TestGolden -update` to generate it", path, err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("marshaled %s record does not match golden file %s:\ngot:  %s\nwant: %s", scenario.name, path, got, want)
			}
		})
	}
}

// TestGolden_FilesAreCompleteVersionOneRecords verifies the committed
// golden files structurally: every file is a valid record carrying all
// eighteen keys and nothing else, arrays never null, and the per-scenario
// nullable encoding. This is the durable half of task 6.3's verification —
// it re-checks the files on disk, not just the bytes the fixtures produce.
func TestGolden_FilesAreCompleteVersionOneRecords(t *testing.T) {
	for _, scenario := range goldenScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join("testdata", scenario.name+".golden")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("Read golden file %s: %v", path, err)
			}

			// The committed file is itself a valid record, trailing JSONL
			// newline included — the ingest path would accept this line.
			if err := ValidateBytes(data); err != nil {
				t.Fatalf("Golden file %s is not a valid record: %v", path, err)
			}

			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("Decode golden file %s: %v", path, err)
			}

			// All eighteen keys, and no others.
			if len(fields) != len(versionOneKeys) {
				t.Errorf("Golden %s carries %d keys, want exactly %d", path, len(fields), len(versionOneKeys))
			}
			for _, key := range versionOneKeys {
				if _, ok := fields[key]; !ok {
					t.Errorf("Golden %s is missing key %q", path, key)
				}
			}

			// Arrays are never null.
			for _, key := range []string{"reactions", "files", "attachments"} {
				assertGoldenArray(t, path, key, fields[key])
			}
			var redaction map[string]json.RawMessage
			if err := json.Unmarshal(fields["redaction"], &redaction); err != nil {
				t.Fatalf("Decode redaction block of %s: %v", path, err)
			}
			assertGoldenArray(t, path, "redaction.categories", redaction["categories"])

			// Per-scenario nullable encoding.
			switch scenario.name {
			case "minimal":
				for _, key := range []string{"thread_ts", "subtype", "text", "edited"} {
					if string(fields[key]) != "null" {
						t.Errorf("Golden %s: %s = %s, want null", path, key, fields[key])
					}
				}
				for _, key := range []string{"reactions", "files", "attachments"} {
					if string(fields[key]) != "[]" {
						t.Errorf("Golden %s: %s = %s, want []", path, key, fields[key])
					}
				}
				if string(fields["deleted"]) != "false" {
					t.Errorf("Golden %s: deleted = %s, want false", path, fields["deleted"])
				}
				if string(redaction["redacted"]) != "false" || string(redaction["categories"]) != "[]" {
					t.Errorf("Golden %s: redaction = %s, want redacted false with empty categories", path, fields["redaction"])
				}
				var user string
				if err := json.Unmarshal(fields["user"], &user); err != nil || user != fixtureUserID {
					t.Errorf("Golden %s: user = %s, want the non-empty %q", path, fields["user"], fixtureUserID)
				}
			case "thread-reply":
				var threadTS string
				if err := json.Unmarshal(fields["thread_ts"], &threadTS); err != nil || threadTS != fixtureParentTS {
					t.Errorf("Golden %s: thread_ts = %s, want the parent %q", path, fields["thread_ts"], fixtureParentTS)
				}
			case "redacted":
				if string(redaction["redacted"]) != "true" {
					t.Errorf("Golden %s: redaction.redacted = %s, want true", path, redaction["redacted"])
				}
				if string(redaction["categories"]) == "[]" || string(redaction["categories"]) == "null" {
					t.Errorf("Golden %s: redaction.categories = %s, want the triggering categories", path, redaction["categories"])
				}
			case "tombstone":
				if string(fields["deleted"]) != "true" {
					t.Errorf("Golden %s: deleted = %s, want true", path, fields["deleted"])
				}
			case "full":
				for _, key := range []string{"thread_ts", "user", "subtype", "text", "edited"} {
					if string(fields[key]) == "null" {
						t.Errorf("Golden %s: %s is null, want a populated value", path, key)
					}
				}
			}
		})
	}
}

// assertGoldenArray fails the test when value is null or not a JSON array:
// absent arrays serialize as [], never null.
func assertGoldenArray(t *testing.T, path, key string, value json.RawMessage) {
	t.Helper()
	if string(value) == "null" {
		t.Errorf("Golden %s: %s is null, want an array", path, key)
		return
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(value, &elements); err != nil {
		t.Errorf("Golden %s: %s is not a JSON array: %s", path, key, value)
	}
}
