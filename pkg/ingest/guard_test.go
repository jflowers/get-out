package ingest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

func TestCheckClassifierGuard(t *testing.T) {
	base := func() rawrecord.MessageRecord {
		rec, _ := validRecord(t, "1712345678.000100")
		return rec
	}

	t.Run("unredacted with complete metadata passes", func(t *testing.T) {
		if err := checkClassifierGuard(ptrOf(base())); err != nil {
			t.Errorf("guard rejected a complete unredacted record: %v", err)
		}
	})

	t.Run("redacted skips the guard entirely", func(t *testing.T) {
		rec := base()
		rec.Redaction.Redacted = true
		rec.Redaction.Classifier = ""              // absent classifier
		rec.Redaction.ClassifiedAt = ""            // absent timestamp
		rec.Redaction.Categories = []string{"pii"} // redaction categories
		if err := checkClassifierGuard(ptrOf(rec)); err != nil {
			t.Errorf("guard applied to a redacted record: %v", err)
		}
	})

	t.Run("empty classifier is rejected", func(t *testing.T) {
		rec := base()
		rec.Redaction.Classifier = "   "
		err := checkClassifierGuard(ptrOf(rec))
		if err == nil || !strings.Contains(err.Error(), "classifier is empty") {
			t.Errorf("err = %v, want the empty-classifier problem", err)
		}
	})

	t.Run("non-RFC3339 classified_at is rejected", func(t *testing.T) {
		rec := base()
		rec.Redaction.ClassifiedAt = "yesterday"
		err := checkClassifierGuard(ptrOf(rec))
		if err == nil || !strings.Contains(err.Error(), "classified_at is not RFC 3339") {
			t.Errorf("err = %v, want the classified_at problem", err)
		}
	})

	t.Run("non-empty categories on an unredacted record is rejected", func(t *testing.T) {
		rec := base()
		rec.Redaction.Categories = []string{"pii"}
		err := checkClassifierGuard(ptrOf(rec))
		if err == nil || !strings.Contains(err.Error(), "categories is non-empty") {
			t.Errorf("err = %v, want the categories problem", err)
		}
	})

	t.Run("every missing field is named", func(t *testing.T) {
		rec := base()
		rec.Redaction.Classifier = ""
		rec.Redaction.ClassifiedAt = ""
		rec.Redaction.Categories = []string{"pii"}
		err := checkClassifierGuard(ptrOf(rec))
		if err == nil {
			t.Fatal("guard accepted incomplete metadata")
		}
		for _, want := range []string{"classifier is empty", "classified_at is not RFC 3339", "categories is non-empty"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name %q", err, want)
			}
		}
	})
}

func ptrOf[T any](v T) *T { return &v }

// marshalRecord is json.Marshal over a record, named for readability at
// the fixture-building call sites.
func marshalRecord(rec rawrecord.MessageRecord) ([]byte, error) {
	return json.Marshal(rec)
}

// assertNoDayFile fails if any file exists under the archive root's
// raw/ tree — a fully rejected batch must touch nothing (T025).
func assertNoDayFile(t *testing.T, root string) {
	t.Helper()
	rawDir := filepath.Join(root, "raw")
	if _, err := os.Stat(rawDir); !os.IsNotExist(err) {
		t.Errorf("archive root's raw/ tree was created: %v", err)
	}
}

// assertDayFileHolds fails unless the derived day file holds exactly the
// given record as one line.
func assertDayFileHolds(t *testing.T, root string, wire []byte) {
	t.Helper()
	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if string(data) != string(wire)+"\n" {
		t.Errorf("day file = %q, want the record as one line", data)
	}
}

// guardedRecord returns the valid fixture with its redaction block
// replaced by the given values, marshaled to wire bytes. The caller
// must keep the record schema-valid: redacted records carry
// categories, unredacted ones carry classifier proof.
func guardedRecord(t *testing.T, redaction rawrecord.RedactionInfo) (rawrecord.MessageRecord, []byte) {
	t.Helper()
	rec, _ := validRecord(t, "1712345678.000100")
	rec.Redaction = redaction
	wire, err := marshalRecord(rec)
	if err != nil {
		t.Fatalf("marshal guarded fixture: %v", err)
	}
	return rec, wire
}

func TestHandleBatch_GuardAndSchemaEdgeCases(t *testing.T) {
	t.Run("unredacted record without classifier proof is rejected, nothing written", func(t *testing.T) {
		root := t.TempDir()
		// A whitespace-only classifier passes the schema's minLength 1
		// but fails the guard's non-blank proof — the reachable
		// classifier_guard case (an empty classifier is schema-rejected
		// first, making the guard's empty branch defense in depth).
		rec, _ := validRecord(t, "1712345678.000100")
		rec.Redaction.Classifier = " "
		wire, err := marshalRecord(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := rawrecord.ValidateBytes(wire); err != nil {
			t.Fatalf("fixture should pass schema and reach the guard: %v", err)
		}

		status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if !strings.Contains(got, `"rejected":1`) || !strings.Contains(got, `"classifier_guard"`) ||
			!strings.Contains(got, "missing classifier metadata") {
			t.Errorf("body = %s, want a classifier_guard rejection", got)
		}
		assertOnlyRawTree(t, root)
		assertNoDayFile(t, root)
	})

	t.Run("redacted record is accepted with the guard skipped", func(t *testing.T) {
		root := t.TempDir()
		// The schema requires the redaction block to be fully populated
		// even when redacted is true, so the guard-skip fixture carries
		// a complete block with redaction categories — metadata that
		// would fail the guard on an unredacted record.
		rec, wire := guardedRecord(t, rawrecord.RedactionInfo{
			Redacted:     true,
			Categories:   []string{"legal"},
			Classifier:   "granite3-guardian:8b",
			ClassifiedAt: "2026-12-03T10:00:00Z",
		})
		if err := rawrecord.ValidateBytes(wire); err != nil {
			t.Fatalf("redacted fixture is not schema-valid: %v", err)
		}

		status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if !strings.Contains(got, `"accepted":1`) {
			t.Errorf("body = %s, want the redacted record accepted (guard skipped)", got)
		}
		_ = rec
		assertDayFileHolds(t, root, wire)
	})

	t.Run("schema_version other than 1 is rejected by validation", func(t *testing.T) {
		root := t.TempDir()
		rec, _ := validRecord(t, "1712345678.000100")
		rec.SchemaVersion = 2
		wire, err := marshalRecord(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if !strings.Contains(got, `"rejected":1`) || !strings.Contains(got, `"code":"validation"`) {
			t.Errorf("body = %s, want a schema validation rejection", got)
		}
		assertNoDayFile(t, root)
	})

	t.Run("invalid team_id is rejected and leaves the archive untouched", func(t *testing.T) {
		root := t.TempDir()
		rec, _ := validRecord(t, "1712345678.000100")
		rec.TeamID = "t06ddj2uh2m" // fails the schema's ^[A-Z0-9]+$ pattern
		wire, err := marshalRecord(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if !strings.Contains(got, `"rejected":1`) {
			t.Errorf("body = %s, want one rejection", got)
		}
		// No traversal: nothing exists outside raw/ (T025).
		assertOnlyRawTree(t, root)
		assertNoDayFile(t, root)
	})
}
