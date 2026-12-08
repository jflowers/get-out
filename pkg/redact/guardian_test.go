package redact

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/ollama"
)

// fakeGuardian is the guardianClassify seam stand-in for adapter tests: it
// records every call's context and texts, then returns the canned results
// or error. It never touches the network, so every GuardianClassifier
// behavior — translation, fail-closed paths, and the error taxonomy — is
// testable without Ollama, the same way the fakeClassifier (task 3.1)
// covers the Redactor side of the Classifier seam.
type fakeGuardian struct {
	// calls counts Classify invocations.
	calls int

	// contexts records the context each call received, in call order.
	contexts []context.Context

	// texts records a copy of the message slice each call received, in
	// call order, so later mutation of the caller's slice cannot rewrite
	// the record.
	texts [][]string

	// results is returned by every call when err is nil.
	results []ollama.SensitivityResult

	// err, when non-nil, is returned by every call instead of results.
	err error

	// onCall, when non-nil, runs at the start of each call, before the
	// canned outcome, so a test can expire the caller's context
	// mid-flight.
	onCall func()
}

// Classify implements guardianClassify.
func (f *fakeGuardian) Classify(ctx context.Context, messages []string) ([]ollama.SensitivityResult, error) {
	f.calls++
	f.contexts = append(f.contexts, ctx)
	f.texts = append(f.texts, append([]string(nil), messages...))
	if f.onCall != nil {
		f.onCall()
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.results, nil
}

func TestNewGuardianClassifier_WrapsConcreteGuardian(t *testing.T) {
	guardian := ollama.NewGuardian(
		ollama.NewClient("http://localhost:11434", "granite3-guardian:8b"),
	)
	classifier, err := NewGuardianClassifier(guardian)

	if err != nil {
		t.Fatalf("NewGuardianClassifier error = %v, want nil", err)
	}
	if classifier == nil {
		t.Fatal("NewGuardianClassifier = nil, want a non-nil adapter")
	}
	wrapped, ok := classifier.guardian.(*ollama.Guardian)
	if !ok {
		t.Fatalf("guardian field = %T, want the injected *ollama.Guardian", classifier.guardian)
	}
	if wrapped != guardian {
		t.Error("guardian field holds a different *ollama.Guardian than the one passed in")
	}
}

func TestNewGuardianClassifier_RejectsNilGuardian(t *testing.T) {
	classifier, err := NewGuardianClassifier(nil)

	if err == nil {
		t.Fatal("NewGuardianClassifier(nil) error = nil, want an error")
	}
	if got, want := err.Error(), "redact: guardian must not be nil"; got != want {
		t.Errorf("NewGuardianClassifier(nil) error = %q, want %q", got, want)
	}
	if classifier != nil {
		t.Errorf("NewGuardianClassifier(nil) = %v, want nil adapter", classifier)
	}
}

func TestGuardianClassifier_EmptyInputSkipsGuardian(t *testing.T) {
	fake := &fakeGuardian{}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), nil)
	if err != nil {
		t.Fatalf("Classify(nil texts) error = %v, want nil", err)
	}
	if results == nil {
		t.Fatal("Classify(nil texts) = nil slice, want an empty non-nil slice")
	}
	if len(results) != 0 {
		t.Errorf("Classify(nil texts) returned %d results, want 0", len(results))
	}
	if fake.calls != 0 {
		t.Errorf("guardian called %d times for nil texts, want 0 (no-call optimization)", fake.calls)
	}

	results, err = classifier.Classify(context.Background(), []string{})
	if err != nil {
		t.Fatalf("Classify(empty texts) error = %v, want nil", err)
	}
	if len(results) != 0 {
		t.Errorf("Classify(empty texts) returned %d results, want 0", len(results))
	}
	if fake.calls != 0 {
		t.Errorf("guardian called %d times for empty texts, want 0 (no-call optimization)", fake.calls)
	}
}

func TestGuardianClassifier_TranslatesAllCategoriesInOneCall(t *testing.T) {
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: false, Categories: []string{ollama.CategoryNone}},
		{Index: 2, Sensitive: true, Categories: []string{ollama.CategoryHR}},
		{Index: 3, Sensitive: true, Categories: []string{ollama.CategoryLegal}},
		{Index: 4, Sensitive: true, Categories: []string{ollama.CategoryFinancial}},
		{Index: 5, Sensitive: true, Categories: []string{ollama.CategoryHealth}},
		{Index: 6, Sensitive: true, Categories: []string{ollama.CategoryTermination}},
	}}
	classifier := &GuardianClassifier{guardian: fake}
	texts := []string{"m1", "m2", "m3", "m4", "m5", "m6"}

	results, err := classifier.Classify(context.Background(), texts)

	if err != nil {
		t.Fatalf("Classify error = %v, want nil", err)
	}
	if len(results) != len(texts) {
		t.Fatalf("Classify returned %d results for %d texts", len(results), len(texts))
	}
	if fake.calls != 1 {
		t.Errorf("guardian called %d times, want 1 batched call", fake.calls)
	}
	if !reflect.DeepEqual(fake.texts[0], texts) {
		t.Errorf("guardian received %v, want the texts verbatim and in order", fake.texts[0])
	}
	want := []ClassifyResult{
		{Sensitive: false, Categories: []string{"none"}},
		{Sensitive: true, Categories: []string{"hr"}},
		{Sensitive: true, Categories: []string{"legal"}},
		{Sensitive: true, Categories: []string{"financial"}},
		{Sensitive: true, Categories: []string{"health"}},
		{Sensitive: true, Categories: []string{"termination"}},
	}
	for i := range want {
		if results[i].Sensitive != want[i].Sensitive {
			t.Errorf("results[%d].Sensitive = %v, want %v", i, results[i].Sensitive, want[i].Sensitive)
		}
		if !reflect.DeepEqual(results[i].Categories, want[i].Categories) {
			t.Errorf("results[%d].Categories = %v, want %v", i, results[i].Categories, want[i].Categories)
		}
		if results[i].Classifier != defaultModel {
			t.Errorf("results[%d].Classifier = %q, want %q", i, results[i].Classifier, defaultModel)
		}
	}
}

func TestGuardianClassifier_FailSafeNoneStaysSensitive(t *testing.T) {
	// The Guardian flags a message sensitive with category none when its
	// gate answered Yes (or, err on caution, twice answered neither Yes nor
	// No) but no category question did (guardian-classification FR-003,
	// FR-005). The adapter must honor it as a successful classification
	// (MR-FR-005).
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: true, Categories: []string{ollama.CategoryNone}},
	}}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"anything"})

	if err != nil {
		t.Fatalf("Classify error = %v, want nil: the fail-safe is a successful classification (MR-FR-005)", err)
	}
	if len(results) != 1 {
		t.Fatalf("Classify returned %d results, want 1", len(results))
	}
	if !results[0].Sensitive {
		t.Error("Sensitive = false for the err-on-caution fail-safe, want true: downgrading it would leak plaintext")
	}
	if want := []string{"none"}; !reflect.DeepEqual(results[0].Categories, want) {
		t.Errorf("Categories = %v, want %v (rawrecord-canonical none)", results[0].Categories, want)
	}
}

func TestGuardianClassifier_CleanVerdictKeepsNamedCategory(t *testing.T) {
	// A model may name a real category on a clean verdict. The adapter
	// translates shape; clean-result policy (an empty Categories block) is
	// the Redactor's decision, so the named category passes through
	// validated rather than being rewritten to none.
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: false, Categories: []string{ollama.CategoryHR}},
	}}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"policy talk"})

	if err != nil {
		t.Fatalf("Classify error = %v, want nil: a valid category on a clean verdict is not a failure", err)
	}
	if results[0].Sensitive {
		t.Error("Sensitive = true, want the Guardian's verdict copied verbatim (false)")
	}
	if want := []string{"hr"}; !reflect.DeepEqual(results[0].Categories, want) {
		t.Errorf("Categories = %v, want %v", results[0].Categories, want)
	}
}

func TestGuardianClassifier_UnknownCategoryFailsClosed(t *testing.T) {
	tests := []struct {
		name     string
		category string
		others   []string // valid categories listed before the bad one
	}{
		{name: "drifted label", category: "salary"},
		{name: "empty label", category: ""},
		{name: "case drift", category: "HR"},
		{name: "overlong label", category: strings.Repeat("x", 100)},
		{name: "bad label after a valid one", category: "salary", others: []string{"hr"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeGuardian{results: []ollama.SensitivityResult{
				{Index: 1, Sensitive: true, Categories: append(append([]string(nil), tt.others...), tt.category)},
			}}
			classifier := &GuardianClassifier{guardian: fake}

			results, err := classifier.Classify(context.Background(), []string{"text"})

			if err == nil {
				t.Fatalf("Classify with category %q returned no error, want a permanent failure", tt.category)
			}
			if !errors.Is(err, ErrInvalidCategory) {
				t.Errorf("error %v does not wrap ErrInvalidCategory, want the permanent sentinel", err)
			}
			if results != nil {
				t.Errorf("Classify returned %v results, want nil on fail-closed", results)
			}
			if len(tt.category) > maxErrorCategoryBytes && strings.Contains(err.Error(), tt.category) {
				t.Errorf("error carries the untruncated %d-byte label, want it truncated to %d bytes",
					len(tt.category), maxErrorCategoryBytes)
			}
		})
	}
}

func TestGuardianClassifier_WrapsGuardianErrorAsRetryable(t *testing.T) {
	transportErr := errors.New("guardian: classify: ollama: generate: connection refused")
	fake := &fakeGuardian{err: transportErr}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"a", "b"})

	if err == nil {
		t.Fatal("Classify returned no error, want the wrapped guardian error")
	}
	if !errors.Is(err, transportErr) {
		t.Errorf("error %v does not wrap the guardian error", err)
	}
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("transport error %v wraps ErrInvalidCategory, want a retryable failure with no sentinel", err)
	}
	if !strings.HasPrefix(err.Error(), "classify: ") {
		t.Errorf("error %q lacks the classify: prefix", err.Error())
	}
	if results != nil {
		t.Errorf("Classify returned %v results, want nil on error", results)
	}
}

func TestGuardianClassifier_ResultCountMismatchFailsClosed(t *testing.T) {
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: false, Categories: []string{ollama.CategoryNone}},
	}}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"a", "b"})

	if err == nil {
		t.Fatal("Classify returned no error for a 2-texts/1-result mismatch, want fail-closed")
	}
	if errors.Is(err, ErrInvalidCategory) {
		t.Errorf("cardinality error %v wraps ErrInvalidCategory, want a retryable failure with no sentinel", err)
	}
	if !strings.Contains(err.Error(), "1 results") || !strings.Contains(err.Error(), "2 texts") {
		t.Errorf("error %q does not describe both counts", err.Error())
	}
	if results != nil {
		t.Errorf("Classify returned %v results, want nil on fail-closed", results)
	}
}

func TestGuardianClassifier_PreCancelledContextFailsClosed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fake := &fakeGuardian{}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(ctx, []string{"a"})

	if err == nil {
		t.Fatal("Classify with a cancelled context returned no error, want context.Canceled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
	if fake.calls != 0 {
		t.Errorf("guardian called %d times with a cancelled context, want 0", fake.calls)
	}
	if results != nil {
		t.Errorf("Classify returned %v results, want nil on fail-closed", results)
	}
}

func TestGuardianClassifier_MidFlightCancellationFailsClosed(t *testing.T) {
	// The guardian ignores the expired context and returns an all-clean
	// batch; the adapter must still surface the cancellation rather than
	// passing clean results through (the Classifier contract forbids a
	// silent all-clean result).
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeGuardian{
		results: []ollama.SensitivityResult{
			{Index: 1, Sensitive: false, Categories: []string{ollama.CategoryNone}},
		},
		onCall: cancel,
	}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(ctx, []string{"a"})

	if err == nil {
		t.Fatal("Classify returned no error after the context expired mid-flight, want context.Canceled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not wrap context.Canceled", err)
	}
	if fake.calls != 1 {
		t.Errorf("guardian called %d times, want 1 before the post-call context check", fake.calls)
	}
	if results != nil {
		t.Errorf("Classify returned %v results despite cancellation, want nil", results)
	}
}

func TestGuardianClassifier_PropagatesCallerContext(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "sentinel")
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: false, Categories: []string{ollama.CategoryNone}},
	}}
	classifier := &GuardianClassifier{guardian: fake}

	if _, err := classifier.Classify(ctx, []string{"a"}); err != nil {
		t.Fatalf("Classify error = %v, want nil", err)
	}
	if fake.calls != 1 {
		t.Fatalf("guardian called %d times, want 1", fake.calls)
	}
	if fake.contexts[0] != ctx {
		t.Error("guardian received a context other than the caller's, want the caller's ctx propagated verbatim")
	}
	if got := fake.contexts[0].Value(ctxKey{}); got != "sentinel" {
		t.Errorf("guardian's context lost the caller's value: got %v, want sentinel", got)
	}
}

func TestGuardianClassifier_NoCategoryFailsClosed(t *testing.T) {
	fake := &fakeGuardian{results: []ollama.SensitivityResult{{Index: 1, Sensitive: true}}}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"text"})

	if !errors.Is(err, ErrInvalidCategory) || results != nil {
		t.Fatalf("Classify = %v, %v; want nil and an ErrInvalidCategory error for a result with no category", results, err)
	}
}

func TestGuardianClassifier_KeepsEveryCategory(t *testing.T) {
	cats := []string{ollama.CategoryHR, ollama.CategoryTermination}
	fake := &fakeGuardian{results: []ollama.SensitivityResult{
		{Index: 1, Sensitive: true, Categories: cats},
	}}
	classifier := &GuardianClassifier{guardian: fake}

	results, err := classifier.Classify(context.Background(), []string{"layoff talk"})

	if err != nil {
		t.Fatalf("Classify error = %v, want nil", err)
	}
	if want := []string{"hr", "termination"}; !reflect.DeepEqual(results[0].Categories, want) {
		t.Errorf("Categories = %v, want %v in the Guardian's order", results[0].Categories, want)
	}
	results[0].Categories[0] = "mutated"
	if cats[0] != ollama.CategoryHR {
		t.Error("result shares its Categories slice with the Guardian's result, want a fresh copy")
	}
}
