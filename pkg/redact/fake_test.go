package redact

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// fakeClassifier is the behavioral Classifier test double for the RedactBatch
// contract tests (task 3.1). Where stubClassifier only satisfies NewRedactor's
// non-nil requirement and fixedClassifier only replays one fixed response set
// for a matching-length batch, fakeClassifier models the behavioral surface
// the batch contract exercises: per-text outcomes, scripted per-call errors,
// cardinality mismatches, and call recording. It contacts no network, reads
// no clock, and spawns no goroutines, so every outcome is deterministic —
// the same configuration and call sequence always produce the same results,
// errors, and recordings (MR-FR-007: the fake must simulate redact, pass,
// and error outcomes without contacting Ollama).
//
// Configuration:
//
//   - byText maps a message text to the classification result that text
//     receives; texts with no entry classify as defaultResult. Lookup is by
//     exact text, so a mixed batch's outcomes are configured directly —
//     "Jane Doe's PIP discussion" can flag hr while "standup at 10" passes
//     clean — and the per-text mapping is what keeps chunked batches (150
//     texts over 2 calls) configurable without scripting chunk boundaries.
//   - errorsByCall scripts a non-nil error for a zero-indexed Classify call:
//     entry 0 fires on the first call, entry 1 on the second. The scripted
//     error simulates a transport failure, a timeout (inject
//     context.DeadlineExceeded), or a parse error that survived the
//     classifier's own retries, and it wins over results for that call —
//     the vehicle for the chunk-atomicity tests where a later chunk fails
//     after an earlier one succeeded. Calls without an entry classify
//     normally.
//   - dropResults removes the last N results from each call's response,
//     simulating a classifier that lost trailing verdicts — the
//     cardinality-mismatch shape MR-FR-001's "2 messages, 1 result" scenario
//     describes, which RedactBatch must detect and fail closed on. The fake
//     returns the short slice as a successful response; noticing the count
//     no longer matches is the redactor's job. The zero value drops none.
//
// Recording: every non-empty call increments calls and appends the context
// it received plus a copy of the texts it was given, in call order, so tests
// assert chunk sizes, 64 KiB truncation, index mapping, and context
// propagation after the fact. The texts record is a copy — mutating the
// caller's slice after a call cannot rewrite what the fake observed.
//
// Classifier contract fidelity: an empty texts slice returns an empty,
// non-nil result slice without consulting any configured behavior — no call
// is recorded and no scripted error is consumed — mirroring
// GuardianClassifier's no-call optimization so the guarantee holds whichever
// layer sees the empty batch first (MR-FR-001 empty-batch no-op). A
// cancelled or expired context surfaces as that context's error
// (context.Canceled or context.DeadlineExceeded), never as a silent
// all-clean result, per the Classifier contract RedactBatch depends on; the
// failed call is still recorded so tests can assert what the classifier
// received.
//
// The fake deliberately does NOT validate configured categories against
// ValidCategories: category validation belongs to the redactor — the code
// under test — and the unknown-category fail-closed tests (MR-FR-004) depend
// on labels like "salary" reaching the redactor verbatim so its
// validatedCategories check is what rejects them. Configured categories,
// known and unknown alike, pass through unmodified.
//
// Each call returns freshly built results: the outer slice and every entry's
// Categories backing array are new allocations, so returned results never
// alias the configuration, the recording, or another call's results, and a
// test mutating a returned slice cannot perturb later calls.
type fakeClassifier struct {
	// byText maps a message text to the result that text receives; texts
	// with no entry get defaultResult.
	byText map[string]ClassifyResult

	// defaultResult is the outcome for every text with no byText entry.
	defaultResult ClassifyResult

	// errorsByCall scripts a non-nil error for the zero-indexed call.
	errorsByCall map[int]error

	// dropResults removes the last N results from each call's response.
	dropResults int

	// calls counts non-empty Classify invocations.
	calls int

	// contexts records the context each call received, in call order.
	contexts []context.Context

	// texts records a copy of the text slice each call received, in call
	// order.
	texts [][]string
}

// The fake must satisfy the seam it doubles; this compile-time proof fails
// the test build — not the first contract test — if fakeClassifier ever
// drifts from the Classifier interface RedactBatch depends on.
var _ Classifier = (*fakeClassifier)(nil)

// Classify implements Classifier: it records the non-empty call, honors the
// caller's context, applies the scripted per-call error when one exists, and
// otherwise returns one configured result per text in input order — with the
// configured number of trailing results removed when dropResults is set.
func (f *fakeClassifier) Classify(ctx context.Context, texts []string) ([]ClassifyResult, error) {
	if len(texts) == 0 {
		// Empty input short-circuits before any configured behavior is
		// consulted — no recording, no script consumption — mirroring
		// GuardianClassifier so the no-call guarantee holds whichever
		// layer sees the empty batch first.
		return []ClassifyResult{}, nil
	}

	f.calls++
	f.contexts = append(f.contexts, ctx)
	f.texts = append(f.texts, append([]string(nil), texts...))

	// The context is checked before the scripted outcome, mirroring the
	// adapter's pre-flight check: a cancelled or expired context surfaces
	// as an error even when the call carries a scripted result, never as
	// a silent all-clean batch (Classifier contract).
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.errorsByCall[f.calls-1]; err != nil {
		return nil, err
	}

	results := make([]ClassifyResult, 0, len(texts))
	for _, text := range texts {
		result := f.defaultResult
		if configured, ok := f.byText[text]; ok {
			result = configured
		}
		results = append(results, cloneClassifyResult(result))
	}
	if f.dropResults > 0 {
		// The drop is the mismatch shape, not an error: RedactBatch is
		// the party that must notice the count no longer matches.
		drop := min(f.dropResults, len(results))
		results = results[:len(results)-drop]
	}
	return results, nil
}

// fixedResult builds a ClassifyResult for configuring fakeClassifier
// outcomes from a sensitivity flag and a category list: the redact and pass
// scenarios configure fixedResult(true, "hr") and fixedResult(false, "none")
// respectively. Classifier carries the default model identifier, mirroring
// what the Guardian adapter records, so results arrive in the shape a real
// classifier produces. Categories are stored verbatim and are never
// validated against ValidCategories — an empty list stays nil, which is the
// fail-safe shape the redactor normalizes to ["none"], and an unknown label
// like "salary" passes through for the error tests (MR-FR-004).
func fixedResult(sensitive bool, categories ...string) ClassifyResult {
	return ClassifyResult{
		Sensitive:  sensitive,
		Categories: categories,
		Classifier: defaultModel,
	}
}

// cloneClassifyResult returns a deep copy of result: the Categories slice is
// re-allocated (nil preserved as nil, the fail-safe shape) so a result the
// fake returns never shares a backing array with the configuration or with
// another call's results. It reuses the production cloneStrings — one
// implementation of the same nil-preserving copy semantics.
func cloneClassifyResult(result ClassifyResult) ClassifyResult {
	return ClassifyResult{
		Sensitive:  result.Sensitive,
		Categories: cloneStrings(result.Categories),
		Classifier: result.Classifier,
	}
}

func TestFakeClassifier_MapsConfiguredResultToEachText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want ClassifyResult
	}{
		{
			name: "configured text gets its own result",
			text: "Jane Doe's PIP discussion",
			want: fixedResult(true, rawrecord.CategoryHR),
		},
		{
			name: "other configured text gets its own result",
			text: "Sarah's salary is $180k",
			want: fixedResult(true, rawrecord.CategoryFinancial),
		},
		{
			name: "unconfigured text gets the default result",
			text: "standup at 10",
			want: fixedResult(false, rawrecord.CategoryNone),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{
				byText: map[string]ClassifyResult{
					"Jane Doe's PIP discussion": fixedResult(true, rawrecord.CategoryHR),
					"Sarah's salary is $180k":   fixedResult(true, rawrecord.CategoryFinancial),
				},
				defaultResult: fixedResult(false, rawrecord.CategoryNone),
			}

			results, err := fake.Classify(context.Background(), []string{tc.text})
			if err != nil {
				t.Fatalf("Classify error = %v, want nil", err)
			}
			if len(results) != 1 {
				t.Fatalf("Classify returned %d results, want 1", len(results))
			}
			if got := results[0]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("result = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFakeClassifier_ReturnsOneResultPerTextInOrder(t *testing.T) {
	fake := &fakeClassifier{
		byText: map[string]ClassifyResult{
			"first": fixedResult(true, rawrecord.CategoryHR),
			"third": fixedResult(true, rawrecord.CategoryLegal),
		},
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
	}

	results, err := fake.Classify(context.Background(),
		[]string{"first", "second", "third", "first"})
	if err != nil {
		t.Fatalf("Classify error = %v, want nil", err)
	}

	// One result per text, mapped by position — the index mapping
	// RedactBatch's mixed-batch contract depends on (MR-FR-001), with a
	// repeated text receiving its configured result every time.
	want := []ClassifyResult{
		fixedResult(true, rawrecord.CategoryHR),
		fixedResult(false, rawrecord.CategoryNone),
		fixedResult(true, rawrecord.CategoryLegal),
		fixedResult(true, rawrecord.CategoryHR),
	}
	if len(results) != len(want) {
		t.Fatalf("Classify returned %d results, want %d (one per text)", len(results), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(results[i], want[i]) {
			t.Errorf("results[%d] = %+v, want %+v", i, results[i], want[i])
		}
	}
}

func TestFakeClassifier_RecordsCallsTextsAndContexts(t *testing.T) {
	type ctxKey struct{}
	callerCtx := context.WithValue(context.Background(), ctxKey{}, "sentinel")
	fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}

	first := []string{"a", "b"}
	second := []string{"c"}
	if _, err := fake.Classify(callerCtx, first); err != nil {
		t.Fatalf("first Classify error = %v, want nil", err)
	}
	if _, err := fake.Classify(context.Background(), second); err != nil {
		t.Fatalf("second Classify error = %v, want nil", err)
	}

	// Deterministic call counting: exactly one count per non-empty call,
	// in call order.
	if fake.calls != 2 {
		t.Errorf("calls = %d, want 2", fake.calls)
	}
	if len(fake.texts) != 2 || len(fake.contexts) != 2 {
		t.Fatalf("recorded %d text slices and %d contexts, want 2 each",
			len(fake.texts), len(fake.contexts))
	}
	if !reflect.DeepEqual(fake.texts[0], first) {
		t.Errorf("texts[0] = %v, want %v", fake.texts[0], first)
	}
	if !reflect.DeepEqual(fake.texts[1], second) {
		t.Errorf("texts[1] = %v, want %v", fake.texts[1], second)
	}

	// The text record is a copy: mutating the caller's slice after the
	// call cannot rewrite what the fake observed.
	first[0] = "mutated"
	if got := fake.texts[0][0]; got != "a" {
		t.Errorf("texts[0][0] = %q after mutating the caller's slice, want the recorded %q", got, "a")
	}

	// Context propagation: each call's context is the very context the
	// caller passed, values intact — what RedactBatch's context tests
	// assert through the recording (MR-FR-005).
	if fake.contexts[0] != callerCtx {
		t.Error("contexts[0] is not the caller's context, want it propagated verbatim")
	}
	if got := fake.contexts[0].Value(ctxKey{}); got != "sentinel" {
		t.Errorf("contexts[0] lost the caller's value: got %v, want sentinel", got)
	}
}

func TestFakeClassifier_EmptyInputSkipsConfiguredBehavior(t *testing.T) {
	scripted := errors.New("fake: transport: connection refused")
	fake := &fakeClassifier{
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
		errorsByCall:  map[int]error{0: scripted},
	}

	emptyInputs := []struct {
		name  string
		texts []string
	}{
		{name: "nil texts", texts: nil},
		{name: "empty texts", texts: []string{}},
	}
	for _, tc := range emptyInputs {
		t.Run(tc.name, func(t *testing.T) {
			results, err := fake.Classify(context.Background(), tc.texts)
			if err != nil {
				t.Fatalf("Classify error = %v, want nil: empty input short-circuits before any configured behavior", err)
			}
			if results == nil {
				t.Fatal("Classify returned a nil slice, want an empty non-nil slice")
			}
			if len(results) != 0 {
				t.Errorf("Classify returned %d results, want 0", len(results))
			}
		})
	}

	// Neither empty call reached the configured behavior: nothing was
	// recorded...
	if fake.calls != 0 {
		t.Errorf("calls = %d after empty input, want 0", fake.calls)
	}
	if len(fake.texts) != 0 || len(fake.contexts) != 0 {
		t.Errorf("recorded %d text slices and %d contexts, want 0 each",
			len(fake.texts), len(fake.contexts))
	}

	// ...and a cancelled context with empty input still succeeds, because
	// the empty short-circuit precedes the context check — the same
	// precedence GuardianClassifier uses.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results, err := fake.Classify(ctx, nil)
	if err != nil {
		t.Fatalf("Classify(cancelled ctx, nil) error = %v, want nil: the empty short-circuit precedes the context check", err)
	}
	if len(results) != 0 {
		t.Errorf("Classify(cancelled ctx, nil) returned %d results, want 0", len(results))
	}

	// The script was never consumed: the first non-empty call still fires
	// the error scripted for index 0, proving empty input did not advance
	// the call counter the script is keyed on.
	if _, err := fake.Classify(context.Background(), []string{"a"}); !errors.Is(err, scripted) {
		t.Errorf("first non-empty call error = %v, want the scripted error (index 0 was not consumed by empty input)", err)
	}
}

func TestFakeClassifier_ScriptsErrorPerCall(t *testing.T) {
	transportErr := errors.New("fake: transport: connection refused")
	fake := &fakeClassifier{
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
		errorsByCall:  map[int]error{1: transportErr},
	}

	// Call 0 has no script and classifies normally.
	first, err := fake.Classify(context.Background(), []string{"a"})
	if err != nil {
		t.Fatalf("first call error = %v, want nil (call 0 carries no scripted error)", err)
	}
	if len(first) != 1 || first[0].Sensitive {
		t.Errorf("first call results = %+v, want one clean result", first)
	}

	// Call 1 fires the scripted error — the chunk-atomicity shape where a
	// later chunk fails after an earlier one succeeded (MR-FR-001).
	second, err := fake.Classify(context.Background(), []string{"b"})
	if !errors.Is(err, transportErr) {
		t.Fatalf("second call error = %v, want the scripted transport error", err)
	}
	if second != nil {
		t.Errorf("second call returned %d results alongside the error, want nil", len(second))
	}

	// Call 2 is unscripted again: a script fires exactly once, at its
	// index, and later calls classify normally.
	third, err := fake.Classify(context.Background(), []string{"c"})
	if err != nil {
		t.Fatalf("third call error = %v, want nil (the script fired only at index 1)", err)
	}
	if len(third) != 1 {
		t.Errorf("third call returned %d results, want 1", len(third))
	}

	if fake.calls != 3 {
		t.Errorf("calls = %d, want 3 (one count per non-empty call)", fake.calls)
	}
}

func TestFakeClassifier_SurfacesExpiredContextAsError(t *testing.T) {
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	// A deadline already in the past is cancelled synchronously at
	// creation, so ctx.Err() is deterministically DeadlineExceeded with
	// no sleep.
	expiredCtx, expiredCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expiredCancel()

	cases := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{name: "cancelled context", ctx: cancelledCtx, want: context.Canceled},
		{name: "expired deadline", ctx: expiredCtx, want: context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{defaultResult: fixedResult(false, rawrecord.CategoryNone)}

			results, err := fake.Classify(tc.ctx, []string{"a"})
			if err == nil {
				t.Fatal("Classify error = nil, want the context error surfaced, never a silent all-clean result")
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
			if results != nil {
				t.Errorf("Classify returned %d results alongside the error, want nil", len(results))
			}
			// The failed call still happened and was recorded, so
			// context-propagation assertions work on this path too.
			if fake.calls != 1 {
				t.Errorf("calls = %d, want 1 (the context-failed call is recorded)", fake.calls)
			}
		})
	}
}

func TestFakeClassifier_DropsTrailingResultsForCardinalityMismatch(t *testing.T) {
	cases := []struct {
		name        string
		texts       []string
		dropResults int
		want        []string
	}{
		{
			name:        "no drop keeps one result per text",
			texts:       []string{"a", "b"},
			dropResults: 0,
			want:        []string{rawrecord.CategoryHR, rawrecord.CategoryLegal},
		},
		{
			name:        "one dropped result loses the trailing verdict",
			texts:       []string{"a", "b", "c"},
			dropResults: 1,
			want:        []string{rawrecord.CategoryHR, rawrecord.CategoryLegal},
		},
		{
			name:        "drop larger than the batch empties the response",
			texts:       []string{"a"},
			dropResults: 5,
			want:        nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{
				byText: map[string]ClassifyResult{
					"a": fixedResult(true, rawrecord.CategoryHR),
					"b": fixedResult(true, rawrecord.CategoryLegal),
					"c": fixedResult(true, rawrecord.CategoryFinancial),
				},
				defaultResult: fixedResult(false, rawrecord.CategoryNone),
				dropResults:   tc.dropResults,
			}

			results, err := fake.Classify(context.Background(), tc.texts)
			if err != nil {
				t.Fatalf("Classify error = %v, want nil: the short response is a shape RedactBatch must detect, not a fake-side error", err)
			}
			if len(results) != len(tc.want) {
				t.Fatalf("len(results) = %d, want %d", len(results), len(tc.want))
			}
			for i, wantCategory := range tc.want {
				if got := results[i].Categories; len(got) != 1 || got[0] != wantCategory {
					t.Errorf("results[%d].Categories = %v, want [%s]", i, got, wantCategory)
				}
			}
		})
	}
}

func TestFakeClassifier_ReturnsConfiguredCategoriesVerbatim(t *testing.T) {
	// Precondition: the unknown label this test injects really is outside
	// the accepted set, so a verbatim pass-through is what carries it to
	// the redactor for rejection.
	if ValidCategories["salary"] {
		t.Fatal(`"salary" is inside ValidCategories; this test needs a label outside the set`)
	}

	// The fake deliberately does not validate categories: enforcement
	// belongs to the redactor under test, and the unknown-category
	// fail-closed tests (MR-FR-004) depend on labels like "salary"
	// reaching it unmodified.
	cases := []struct {
		name       string
		categories []string
	}{
		{name: "known category", categories: []string{rawrecord.CategoryHR}},
		{name: "unknown category for error tests", categories: []string{"salary"}},
		{name: "unknown category in a secondary position", categories: []string{rawrecord.CategoryHR, "salary"}},
		{name: "empty fail-safe shape", categories: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeClassifier{defaultResult: fixedResult(true, tc.categories...)}

			results, err := fake.Classify(context.Background(), []string{"quarterly numbers"})
			if err != nil {
				t.Fatalf("Classify error = %v, want nil: the fake never rejects categories", err)
			}
			if !reflect.DeepEqual(results[0].Categories, tc.categories) {
				t.Errorf("Categories = %v, want the configured %v verbatim", results[0].Categories, tc.categories)
			}
		})
	}
}

func TestFakeClassifier_ReturnsResultsIndependentOfConfiguration(t *testing.T) {
	fake := &fakeClassifier{
		byText: map[string]ClassifyResult{
			"a": fixedResult(true, rawrecord.CategoryHR, rawrecord.CategoryLegal),
		},
		defaultResult: fixedResult(false, rawrecord.CategoryNone),
	}

	first, err := fake.Classify(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatalf("first call error = %v, want nil", err)
	}

	// Corrupt everything the first call returned.
	first[0].Sensitive = false
	first[0].Categories[0] = "mutated"
	first[0].Categories[1] = "mutated"
	first[1].Categories[0] = "mutated"

	second, err := fake.Classify(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatalf("second call error = %v, want nil", err)
	}
	if !second[0].Sensitive {
		t.Error("second results[0].Sensitive = false, want true: the first call's mutation leaked")
	}
	if want := []string{rawrecord.CategoryHR, rawrecord.CategoryLegal}; !reflect.DeepEqual(second[0].Categories, want) {
		t.Errorf("second results[0].Categories = %v, want %v", second[0].Categories, want)
	}
	if want := []string{rawrecord.CategoryNone}; !reflect.DeepEqual(second[1].Categories, want) {
		t.Errorf("second results[1].Categories = %v, want %v", second[1].Categories, want)
	}

	// The configuration itself is equally untouched.
	configured := fake.byText["a"]
	if want := []string{rawrecord.CategoryHR, rawrecord.CategoryLegal}; !reflect.DeepEqual(configured.Categories, want) {
		t.Errorf("configured Categories = %v, want %v: returned results must not alias the configuration", configured.Categories, want)
	}
}

func TestFixedResult_BuildsConfiguredResult(t *testing.T) {
	cases := []struct {
		name string
		got  ClassifyResult
		want ClassifyResult
	}{
		{
			name: "sensitive with several categories",
			got:  fixedResult(true, rawrecord.CategoryHR, rawrecord.CategoryLegal),
			want: ClassifyResult{
				Sensitive:  true,
				Categories: []string{rawrecord.CategoryHR, rawrecord.CategoryLegal},
				Classifier: defaultModel,
			},
		},
		{
			name: "clean with the none category",
			got:  fixedResult(false, rawrecord.CategoryNone),
			want: ClassifyResult{
				Sensitive:  false,
				Categories: []string{rawrecord.CategoryNone},
				Classifier: defaultModel,
			},
		},
		{
			name: "no categories keeps the fail-safe nil shape",
			got:  fixedResult(true),
			want: ClassifyResult{
				Sensitive:  true,
				Categories: nil,
				Classifier: defaultModel,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !reflect.DeepEqual(tc.got, tc.want) {
				t.Errorf("fixedResult = %+v, want %+v", tc.got, tc.want)
			}
		})
	}
}
