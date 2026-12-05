package ingest

import (
	"fmt"
	"strings"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// checkClassifierGuard enforces the unfiltered-collector guard (FR-004,
// US3): a record that claims its text was NOT redacted must prove it was
// classified — a non-empty classifier identifier, an RFC 3339
// classification timestamp, and no sensitivity categories (categories
// belong to redacted records). A record failing the proof is an
// unfiltered observation headed for the archive, and the receiver
// rejects it rather than storing it.
//
// A redacted record (redaction.redacted == true) skips the guard
// entirely: its text was already filtered, and the schema's own rules
// (via rawrecord.ValidateBytes, which ran before the guard in the
// handler's order) govern its redaction block.
//
// The returned error's message names only the failed metadata fields —
// never record content (FR-014) — and the handler surfaces it as a
// classifier_guard rejection with reason "missing classifier metadata:
// <detail>".
func checkClassifierGuard(rec *rawrecord.MessageRecord) error {
	if rec == nil || rec.Redaction.Redacted {
		return nil
	}

	var problems []string
	if strings.TrimSpace(rec.Redaction.Classifier) == "" {
		problems = append(problems, "classifier is empty")
	}
	if _, err := time.Parse(time.RFC3339, rec.Redaction.ClassifiedAt); err != nil {
		problems = append(problems, "classified_at is not RFC 3339")
	}
	if len(rec.Redaction.Categories) != 0 {
		problems = append(problems, "categories is non-empty for an unredacted record")
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("missing classifier metadata: %s", strings.Join(problems, "; "))
}
