package redact

import (
	"context"
	"errors"
	"fmt"

	"github.com/jflowers/get-out/pkg/ollama"
)

// guardianClassify is the adapter's seam over pkg/ollama: exactly the method
// set of (*ollama.Guardian).Classify. The concrete *ollama.Guardian
// satisfies it structurally, so NewGuardianClassifier accepts the production
// type directly while in-package tests substitute a fake that returns canned
// SensitivityResult values or errors without contacting Ollama — the same
// injection style the exported Classifier seam gives the redactor, applied
// to the classifier side of the adapter (message-redaction design decision
// 1). The seam stays unexported because the exported contract is Classifier:
// production callers name *ollama.Guardian, never this interface, and it
// takes no -er suffix because its natural single-method name, Classifier,
// is already the exported consumer seam this adapter exists to implement.
type guardianClassify interface {
	// Classify classifies messages and returns one SensitivityResult per
	// message, in input order. Implementations MUST propagate ctx to the
	// underlying transport so timeout and cancellation are honored.
	Classify(ctx context.Context, messages []string) ([]ollama.SensitivityResult, error)
}

// GuardianClassifier is the production Classifier (MR-FR-007): a thin
// shape-translation adapter around the pkg/ollama Granite Guardian batch
// classifier. It owns no redaction policy — chunking, the wall clock, the
// placeholder, and raw stripping all belong to Redactor — it only
// translates the Guardian's []SensitivityResult verdicts into this
// package's []ClassifyResult shape and fails closed on anything it cannot
// translate faithfully.
//
// A GuardianClassifier is immutable after construction — no method mutates
// its fields — so a single instance may be shared and used concurrently,
// like the Redactor it feeds.
type GuardianClassifier struct {
	// guardian is the wrapped classifier, never nil after
	// NewGuardianClassifier. It is held as the guardianClassify seam rather
	// than the concrete *ollama.Guardian so in-package tests inject a fake
	// without a live Ollama endpoint; production wiring always stores a
	// real Guardian.
	guardian guardianClassify
}

// The adapter exists to satisfy Classifier; this compile-time proof fails
// the build — not the first batch — if GuardianClassifier's Classify ever
// drifts from the interface the redactor depends on.
var _ Classifier = (*GuardianClassifier)(nil)

// NewGuardianClassifier creates the production Classifier adapter around
// the given Granite Guardian. Production wiring composes the ollama client
// and guardian directly:
//
//	classifier, err := redact.NewGuardianClassifier(
//		ollama.NewGuardian(ollama.NewClient(endpoint, model)),
//	)
//	redactor, err := redact.NewRedactor(classifier)
//
// so pkg/redact's dependency on pkg/ollama is confined to this constructor
// and the adapter behind it — the core redaction logic never imports ollama
// (message-redaction design decision 1). The guardian MUST NOT be nil: a
// nil Guardian would panic on the first non-empty batch rather than fail
// closed (MR-FR-005), and NewRedactor's nil-Classifier check cannot see
// through that typed nil — a nil *ollama.Guardian boxed into the
// guardianClassify interface is non-nil as an interface value. The wiring
// error is therefore caught where it is made: NewGuardianClassifier
// returns an error and no adapter for a nil guardian, converting the
// deferred crash into a constructor-time failure the caller can route
// through the collector's retry and dead-letter semantics.
func NewGuardianClassifier(guardian *ollama.Guardian) (*GuardianClassifier, error) {
	if guardian == nil {
		return nil, errors.New("redact: guardian must not be nil")
	}
	return &GuardianClassifier{guardian: guardian}, nil
}

// Classify classifies texts through the wrapped Guardian and returns
// exactly one ClassifyResult per text, in input order, satisfying the
// Classifier contract RedactBatch depends on.
//
// Shape translation: the Guardian reports one Category string per message,
// so each result's Categories is the one-element slice wrapping that
// category (task 2.5), with every entry validated against ValidCategories —
// rawrecord's canonical table, aliased by this package and never
// re-defined (MR-FR-007) — before any result is returned. pkg/ollama's
// taxonomy shares rawrecord's six values (hr, legal, financial, health,
// termination, none) by contract, so a category that passes the table IS
// the rawrecord-canonical value and needs no translation, while a category
// outside it — model drift such as "salary" — fails closed as a permanent
// error wrapping ErrInvalidCategory, because recording it would violate the
// record contract (MR-FR-004, MR-FR-005).
//
// none handling: a clean verdict arrives as Sensitive false with category
// none and is reported as Categories ["none"] — the rawrecord-canonical
// spelling. The Sensitive verdict itself is copied verbatim in both
// directions: the Guardian marks a message sensitive with category none
// when its gate question answered Yes (or twice answered neither Yes nor
// No, its err-on-caution rule) but no category question did, and
// MR-FR-005 requires that outcome honored as a successful classification —
// the redactor records it as a fail-safe ["none"] redaction — so the
// adapter MUST NOT downgrade a none-category verdict to clean; doing so
// would turn the classifier's caution fallback into a plaintext leak.
// Empty-text messages need no adapter handling: the Guardian pre-classifies
// them as clean with category none (FR-013), which translates like any
// other clean verdict.
//
// Empty input preserves the no-call optimization adapter-side: an empty or
// nil texts slice returns an empty, non-nil result slice without invoking
// the Guardian, mirroring Guardian.Classify's own empty-batch short
// circuit so the guarantee holds whichever layer sees the empty batch
// first.
//
// Context: the caller's context is checked before the Guardian is invoked,
// propagated to it verbatim, and checked again after it returns, so a
// cancelled or expired context surfaces as an error wrapping
// context.Canceled or context.DeadlineExceeded — never as a silent
// all-clean result — even if a substituted guardian ignores its context.
// The checks are redundant for the production Guardian, whose HTTP
// transport honors the context itself, but they make the Classifier
// contract hold adapter-side, the same way RedactBatch re-checks its
// context after every chunk (MR-FR-001).
//
// Error taxonomy (MR-FR-005): a Guardian error — transport, timeout, or a
// parse failure that survived the Guardian's own retry — is wrapped as
// "classify: %w" with no sentinel, so it stays retryable and the collector
// may re-run the batch; errors.Is still distinguishes context failures
// through the wrap. A result count that differs from the input count fails
// closed the same way, describing only the two counts. An unknown category
// is the one permanent failure: it wraps the ErrInvalidCategory sentinel
// so the caller can dead-letter the batch. Error strings carry only
// counts, indices, and the truncated category label — never message text
// (MR-FR-001 sanitization).
func (gc *GuardianClassifier) Classify(ctx context.Context, texts []string) ([]ClassifyResult, error) {
	if len(texts) == 0 {
		return []ClassifyResult{}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("classify: %w", err)
	}
	results, err := gc.guardian.Classify(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("classify: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("classify: %w", err)
	}
	if len(results) != len(texts) {
		return nil, fmt.Errorf(
			"classify: guardian returned %d results for %d texts",
			len(results), len(texts),
		)
	}
	out := make([]ClassifyResult, len(results))
	for i, result := range results {
		mapped, err := classifyResultFrom(result)
		if err != nil {
			return nil, fmt.Errorf("classify: result at index %d of %d: %w", i, len(results), err)
		}
		out[i] = mapped
	}
	return out, nil
}

// classifyResultFrom translates one ollama.SensitivityResult into a
// ClassifyResult. The Guardian may flag several categories
// (guardian-classification FR-003); they are copied into a fresh slice —
// never shared with another result — and Sensitive is copied verbatim,
// preserving the err-on-caution verdict (true with none) as a sensitive
// verdict (MR-FR-005). Classifier records the package's default model
// identifier, the same value a default NewRedactor stamps into output
// records; the Redactor's own model identifier is what lands in the
// record's redaction block, so this field is provenance for direct
// consumers of the adapter.
//
// Fail-closed: an empty category list, or a category outside
// ValidCategories, returns an error wrapping the ErrInvalidCategory
// sentinel, naming the label truncated to maxErrorCategoryBytes at a UTF-8
// boundary — a classifier label, never message text (MR-FR-001) — so the
// caller dead-letters the batch rather than recording a category the
// record contract rejects (MR-FR-004).
func classifyResultFrom(result ollama.SensitivityResult) (ClassifyResult, error) {
	if len(result.Categories) == 0 {
		return ClassifyResult{}, fmt.Errorf("%w: no category", ErrInvalidCategory)
	}
	categories := make([]string, len(result.Categories))
	for i, category := range result.Categories {
		if !ValidCategories[category] {
			return ClassifyResult{}, fmt.Errorf("%w: %q", ErrInvalidCategory,
				truncateUTF8(category, maxErrorCategoryBytes))
		}
		categories[i] = category
	}
	return ClassifyResult{
		Sensitive:  result.Sensitive,
		Categories: categories,
		Classifier: defaultModel,
	}, nil
}
