package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/redact"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// fakeRedactClassifier is the internal/cli test double for the exported
// redact.Classifier seam (T005): where production wiring resolves
// redact.NewGuardianClassifier(ollama.NewGuardian(...)) from settings.json,
// these tests inject a fake that returns configured per-text outcomes and
// scripted per-text errors without contacting Ollama. It mirrors the
// fake-classifier pattern of pkg/redact/fake_test.go — which is test-scoped
// to that package, so this file defines its own — simplified to the surface
// the collect path exercises: every pushingEmitter.Emit classifies a
// batch of exactly one record (FR-004), so per-text mapping drives every
// outcome and no chunk scripting is needed.
//
// Configuration:
//
//   - byText maps a message text to the classification result that text
//     receives; texts with no entry classify as defaultResult, so a test's
//     default verdict (clean, or sensitive with a category) is one field.
//   - errorByText scripts a non-nil error for any call whose texts include
//     the mapped text. The scripted error simulates the classifier-down
//     shape FR-005 fails closed on — transport failure, timeout, or a parse
//     failure that survived the classifier's own retries — and wins over
//     any configured result for that text.
//
// Recording: every non-empty call increments calls and appends a copy of
// the texts it received, in call order, so tests assert what was submitted
// for classification after the fact. An empty texts slice short-circuits
// with an empty result and records nothing, mirroring the Classifier
// contract's empty-batch no-op.
type fakeRedactClassifier struct {
	// byText maps a message text to the result that text receives; texts
	// with no entry get defaultResult.
	byText map[string]redact.ClassifyResult

	// defaultResult is the outcome for every text with no byText entry.
	defaultResult redact.ClassifyResult

	// errorByText scripts a non-nil error for any call whose texts include
	// the mapped text.
	errorByText map[string]error

	// calls counts non-empty Classify invocations.
	calls int

	// texts records a copy of the text slice each call received, in call
	// order.
	texts [][]string
}

// The fake must satisfy the seam it doubles; this compile-time proof fails
// the test build if fakeRedactClassifier ever drifts from the
// redact.Classifier interface the pushing emitter's redaction path depends
// on.
var _ redact.Classifier = (*fakeRedactClassifier)(nil)

// Classify implements redact.Classifier: it records the non-empty call,
// honors the caller's context, fires a scripted per-text error when one
// exists, and otherwise returns one configured result per text in input
// order.
func (f *fakeRedactClassifier) Classify(ctx context.Context, texts []string) ([]redact.ClassifyResult, error) {
	if len(texts) == 0 {
		return []redact.ClassifyResult{}, nil
	}
	f.calls++
	f.texts = append(f.texts, append([]string(nil), texts...))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make([]redact.ClassifyResult, 0, len(texts))
	for _, text := range texts {
		if err := f.errorByText[text]; err != nil {
			return nil, err
		}
		result := f.defaultResult
		if configured, ok := f.byText[text]; ok {
			result = configured
		}
		results = append(results, result)
	}
	return results, nil
}

// fakeClassifyResult builds a redact.ClassifyResult for configuring
// fakeRedactClassifier outcomes from a sensitivity flag and a category
// list: the redact scenario configures fakeClassifyResult(true, "financial")
// and the pass scenario fakeClassifyResult(false, "none"). Classifier
// carries the fake's model identifier, mirroring the shape a real
// classifier produces; the redactor stamps its own configured model into
// output records, so the field is inert here.
func fakeClassifyResult(sensitive bool, categories ...string) redact.ClassifyResult {
	return redact.ClassifyResult{
		Sensitive:  sensitive,
		Categories: categories,
		Classifier: "fake-guardian-test",
	}
}

// fakeRedactModel is the model identifier redactorOver records in every
// output record's redaction block. Tests assert it as the classifier
// provenance so the provenance assertion names the injected pipeline, not
// the production default it happens to share a value with.
const fakeRedactModel = "fake-guardian-test"

// redactorOver returns the collectRedactorFunc the redaction tests inject:
// it builds a real redact.NewRedactor over the fake Classifier — the same
// construction newSettingsRedactor performs around the production Guardian
// adapter — so the tests exercise the actual RedactBatch policy
// (placeholder text, raw stripping, provenance) with only the classifier
// doubled. The loaded settings are deliberately ignored: the fake is not
// settings-driven.
func redactorOver(fake *fakeRedactClassifier) collectRedactorFunc {
	return func(settings *config.LoadResult) (*redact.Redactor, error) {
		return redact.NewRedactor(fake, redact.WithModel(fakeRedactModel))
	}
}

// cleanRedactor is the redaction factory tests inject when they push
// through a real ingest receiver but do not exercise redaction: every text
// classifies clean, so records POST with real classifier provenance. collect
// has no unredacted pass-through (collect-push-required FR-005), so a push
// test that passed a nil factory with no ollama section would be refused.
func cleanRedactor() collectRedactorFunc {
	return redactorOver(&fakeRedactClassifier{defaultResult: fakeClassifyResult(false)})
}

// newCleanRedactor builds the cleanRedactor pipeline directly, for tests
// that construct a pushing emitter without collectRun.
func newCleanRedactor(t *testing.T) *redact.Redactor {
	t.Helper()
	r, err := cleanRedactor()(nil)
	if err != nil {
		t.Fatalf("building the clean redactor: %v", err)
	}
	return r
}

// startLocalIngest starts a real pkg/ingest.Server on 127.0.0.1:0 against
// archiveRoot and returns its listen address, following the
// collect_e2e_test.go pattern. The listener is bound before this function
// returns, so the address is dialable immediately; the server's Run loop
// accepting is a formality the backlog absorbs. The SSH tunnel manager's
// probe of the same loopback port succeeds against this listener, so
// collectRun reuses it and never spawns ssh. Cancelling the server is
// registered with t.Cleanup.
func startLocalIngest(t *testing.T, archiveRoot string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening for the local ingest server: %v", err)
	}
	addr := ln.Addr().String()
	srv, err := ingest.NewServer(ingest.Options{
		ArchiveRoot: archiveRoot,
		Listener:    ln,
		Stdout:      &bytes.Buffer{},
		Stderr:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("building the local ingest server: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Run(ctx) }()
	for i := 0; i < 20; i++ {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			conn.Close()
			return addr
		}
	}
	t.Fatalf("local ingest server at %s never became dialable", addr)
	return ""
}

// writeSettingsFile writes settings as the config directory's settings.json
// (0600), the on-disk source both loadPushConfig and newSettingsRedactor
// read.
func writeSettingsFile(t *testing.T, dir string, settings map[string]any) {
	t.Helper()
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshaling settings fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("writing settings fixture: %v", err)
	}
}

// writePushSettings writes a settings.json that routes collect at the local
// ingest server: collector.ingestEndpoint names the server's loopback
// address and collector.sshTarget the default lap1 target, whose tunnel
// probe reuses the ingest listener. The fixture carries no ollama section —
// the redaction tests inject their classifier through the
// collectRedactorFunc seam instead, and the unconfigured tests assert
// exactly this shape.
func writePushSettings(t *testing.T, dir, addr string) {
	t.Helper()
	writeSettingsFile(t, dir, map[string]any{
		"collector": map[string]any{
			"ingestEndpoint": "http://" + addr + "/ingest",
			"sshTarget":      "lap1",
		},
	})
}

// dayFixture is the UTC day bucket every test message's ts (1712150400.*)
// lands in — April 3, 2024 — kept as one constant so the day-file reads
// below state their path assumption once.
var dayFixture = filepath.Join("2024", "04", "03.jsonl")

// readDayLines reads and returns the non-empty lines of one conversation's
// day file in the ingest archive — exactly what was POSTed and accepted,
// since the append-only receiver persists records verbatim.
func readDayLines(t *testing.T, archiveRoot, team, conv string) []string {
	t.Helper()
	dayFile := filepath.Join(archiveRoot, "raw", team, conv, dayFixture)
	data, err := os.ReadFile(dayFile)
	if err != nil {
		t.Fatalf("reading day file %s: %v", dayFile, err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// parseDayRecord unmarshals one day-file line into a rawrecord.MessageRecord
// so assertions read the POSTed record's fields rather than raw JSON
// substrings.
func parseDayRecord(t *testing.T, line string) rawrecord.MessageRecord {
	t.Helper()
	var rec rawrecord.MessageRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("unmarshaling day-file line: %v\nline: %s", err, line)
	}
	return rec
}

// loadCollectorState loads the config directory's collector-state.json
// through the production FileStateStore, so checkpoint assertions read the
// same validated view the next run would.
func loadCollectorState(t *testing.T, dir string) *collector.CollectorState {
	t.Helper()
	store, err := collector.NewFileStateStore(dir)
	if err != nil {
		t.Fatalf("building the state store: %v", err)
	}
	state, err := store.Load()
	if err != nil {
		t.Fatalf("loading collector state: %v", err)
	}
	return state
}

// TestCollectRedact_CleanVerdictPassesThroughToPost covers FR-004's clean
// path end to end: a message the classifier passes as clean is still
// classified immediately before its batch-of-1 POST, and the POSTed record
// keeps its text unchanged while carrying classification provenance.
func TestCollectRedact_CleanVerdictPassesThroughToPost(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
	})
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	classifier := &fakeRedactClassifier{defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone)}
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier)); err != nil {
		t.Fatalf("collectRun failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	// The record was classified immediately before its POST: exactly one
	// Classify call carrying the record's text (FR-004).
	if classifier.calls != 1 {
		t.Errorf("classifier calls = %d, want 1 (one call per batch-of-1 POST)", classifier.calls)
	}
	if len(classifier.texts) != 1 || len(classifier.texts[0]) != 1 || classifier.texts[0][0] != "hello c1" {
		t.Errorf("classifier texts = %v, want exactly one call with [hello c1]", classifier.texts)
	}

	// The POSTed record passed through: text unchanged, not redacted,
	// provenance present.
	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA")
	if len(lines) != 1 {
		t.Fatalf("day file holds %d lines, want 1", len(lines))
	}
	rec := parseDayRecord(t, lines[0])
	if rec.Text == nil || *rec.Text != "hello c1" {
		t.Errorf("POSTed record text = %v, want the unchanged %q", rec.Text, "hello c1")
	}
	if rec.Redaction.Redacted {
		t.Error("POSTed record is redacted, want a clean verdict to pass through unredacted")
	}
	if rec.Redaction.Classifier != fakeRedactModel {
		t.Errorf("POSTed record classifier provenance = %q, want %q", rec.Redaction.Classifier, fakeRedactModel)
	}
	if rec.Redaction.ClassifiedAt == "" {
		t.Error("POSTed record carries an empty classified_at, want the classification stamp")
	}
}

// TestCollectRedact_SensitiveMessageRedactedBeforePost covers FR-004's
// redaction path end to end: a message the classifier flags as sensitive is
// redacted before its POST — the POSTed record carries the redaction
// placeholder, the classifier provenance, and no plaintext — while a clean
// message in the same conversation passes through untouched, and the
// conversation's checkpoint advances past both.
func TestCollectRedact_SensitiveMessageRedactedBeforePost(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
	})
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{
			{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"},
			{Type: "message", User: "U111AAA11", Text: "Sarah's salary is $180k", TS: "1712150400.000200"},
		}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	classifier := &fakeRedactClassifier{
		byText: map[string]redact.ClassifyResult{
			"Sarah's salary is $180k": fakeClassifyResult(true, rawrecord.CategoryFinancial),
		},
		defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone),
	}
	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier)); err != nil {
		t.Fatalf("collectRun failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}

	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA")
	if len(lines) != 2 {
		t.Fatalf("day file holds %d lines, want 2 (one per collected message)", len(lines))
	}

	// The clean message passed through untouched.
	clean := parseDayRecord(t, lines[0])
	if clean.TS != "1712150400.000100" {
		t.Fatalf("first day-file line is ts %s, want the clean message 1712150400.000100 emitted first", clean.TS)
	}
	if clean.Text == nil || *clean.Text != "hello c1" {
		t.Errorf("clean record text = %v, want the unchanged %q", clean.Text, "hello c1")
	}
	if clean.Redaction.Redacted {
		t.Error("clean record is redacted, want only the sensitive message redacted")
	}

	// The sensitive message was redacted before its POST: placeholder
	// text, redaction metadata, provenance, and no plaintext anywhere in
	// the POSTed record.
	sensitive := parseDayRecord(t, lines[1])
	if sensitive.TS != "1712150400.000200" {
		t.Fatalf("second day-file line is ts %s, want the sensitive message 1712150400.000200 emitted second", sensitive.TS)
	}
	if sensitive.Text == nil || *sensitive.Text != "[REDACTED: "+rawrecord.CategoryFinancial+"]" {
		t.Errorf("redacted record text = %v, want the placeholder %q", sensitive.Text, "[REDACTED: "+rawrecord.CategoryFinancial+"]")
	}
	if !sensitive.Redaction.Redacted {
		t.Error("redacted record reports redacted=false, want true")
	}
	if got := sensitive.Redaction.Categories; len(got) != 1 || got[0] != rawrecord.CategoryFinancial {
		t.Errorf("redacted record categories = %v, want [%s]", got, rawrecord.CategoryFinancial)
	}
	if sensitive.Redaction.Classifier != fakeRedactModel {
		t.Errorf("redacted record classifier provenance = %q, want %q", sensitive.Redaction.Classifier, fakeRedactModel)
	}
	for _, plaintext := range []string{"salary", "180k"} {
		if strings.Contains(lines[1], plaintext) {
			t.Errorf("POSTed record leaks the plaintext %q:\n%s", plaintext, lines[1])
		}
	}
	// The stripped raw carries no text field: rawrecord.StripRaw deletes it,
	// and the record's identity metadata survives so thread structure stays
	// readable (the #22 strip semantics FR-004 references).
	var rawCheck map[string]any
	if err := json.Unmarshal(sensitive.Raw, &rawCheck); err != nil {
		t.Fatalf("unmarshaling the redacted record's raw object: %v", err)
	}
	if text, ok := rawCheck["text"]; ok && text != "" {
		t.Errorf("redacted record's raw object still carries text %q, want it stripped", text)
	}
	if sensitive.User == nil || *sensitive.User != "U111AAA11" {
		t.Errorf("redacted record user = %v, want the surviving author identity U111AAA11", sensitive.User)
	}

	// Both records were acked, so the conversation's checkpoint advanced
	// past them (FR-009).
	state := loadCollectorState(t, dir)
	checkpoint := state.Conversations["C111AAAAA"]
	if checkpoint == nil || checkpoint.LastSeenTS != "1712150400.000200" {
		t.Errorf("C111AAAAA checkpoint = %+v, want last_seen_ts 1712150400.000200", checkpoint)
	}
}

// TestCollectRedact_ClassifierErrorWithholdsPostAndExitsSix covers FR-005's
// per-record fail-closed end to end: when Classify errors for a record, its
// POST is withheld, the failing conversation's checkpoint does not advance
// past it, the already-acked conversation earlier in the run stays
// advanced, and the failure surfaces as exit code 6 (ExitClassifier).
func TestCollectRedact_ClassifierErrorWithholdsPostAndExitsSix(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// C111AAAAA sorts first, completes, and acks — the earlier conversation
	// whose advancement must survive the later failure.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	// C222BBBBB holds one clean record that acks, then the record whose
	// classification fails — the POST-withheld record.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{
			{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000300"},
			{Type: "message", User: "U222BBB22", Text: "Jane Doe's PIP discussion", TS: "1712150400.000400"},
		}},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	classifier := &fakeRedactClassifier{
		errorByText: map[string]error{
			"Jane Doe's PIP discussion": errors.New("fake classifier: ollama is down"),
		},
		defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone),
	}
	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier))
	if err == nil {
		t.Fatalf("collectRun returned nil error, want the classifier failure surfaced")
	}
	if code := ExitCode(err); code != ExitClassifier {
		t.Fatalf("exit code = %d, want ExitClassifier (%d) for a classification failure (err: %v)", code, ExitClassifier, err)
	}

	// The failing record was submitted for classification — the failure is
	// the classifier's, not a skipped stage.
	if classifier.calls != 3 {
		t.Errorf("classifier calls = %d, want 3 (C111AAAAA's record, C222BBBBB's clean record, then the failing record)", classifier.calls)
	}

	// The failed record's POST is withheld: C222BBBBB's day file holds only
	// the earlier acked record, and the withheld message's text appears
	// nowhere in the archive.
	lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB")
	if len(lines) != 1 {
		t.Fatalf("C222BBBBB day file holds %d lines, want 1 (the failed record's POST withheld)", len(lines))
	}
	acked := parseDayRecord(t, lines[0])
	if acked.Text == nil || *acked.Text != "hello c2" {
		t.Errorf("C222BBBBB's acked record text = %v, want %q", acked.Text, "hello c2")
	}
	if strings.Contains(lines[0], "PIP") {
		t.Errorf("the withheld record's text leaked into the archive:\n%s", lines[0])
	}
	// The already-acked conversation earlier in the run stays durable and
	// advanced (FR-009's per-conversation advance).
	c111 := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA")
	if len(c111) != 1 {
		t.Fatalf("C111AAAAA day file holds %d lines, want 1", len(c111))
	}

	// Checkpoints: C111AAAAA advanced; C222BBBBB did not advance past the
	// failed record (FR-005).
	state := loadCollectorState(t, dir)
	if checkpoint := state.Conversations["C111AAAAA"]; checkpoint == nil || checkpoint.LastSeenTS != "1712150400.000100" {
		t.Errorf("C111AAAAA checkpoint = %+v, want the acked advancement to 1712150400.000100", checkpoint)
	}
	if checkpoint := state.Conversations["C222BBBBB"]; checkpoint != nil {
		t.Errorf("C222BBBBB checkpoint = %+v, want no advancement past the failed record", checkpoint)
	}

	// The failure is surfaced on stderr naming the failing conversation.
	if !strings.Contains(errW.String(), "C222BBBBB") {
		t.Errorf("stderr does not name the failing conversation:\n%s", errW.String())
	}
}

// TestCollectRedact_UnconfiguredOllamaRefusesBeforeAnyPush pins
// collect-push-required FR-005/FR-006 through the production default
// wiring: with a valid ingest endpoint but the ollama section absent or
// disabled, collectRun resolves newSettingsRedactor, which reports
// errRedactionUnconfigured, and the run exits 3 naming ollama.enabled and
// the settings path — before Slack is wired, so nothing reaches the ingest
// receiver and no checkpoint is written. A factory returning (nil, nil)
// is refused the same way rather than read as pass-through.
func TestCollectRedact_UnconfiguredOllamaRefusesBeforeAnyPush(t *testing.T) {
	cases := []struct {
		name        string
		ollama      map[string]any
		redactorFor collectRedactorFunc
	}{
		{name: "ollama section absent"},
		{name: "ollama present but disabled", ollama: map[string]any{"enabled": false}},
		{
			name: "factory returns no redactor and no error",
			redactorFor: func(*config.LoadResult) (*redact.Redactor, error) {
				return nil, nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetCollectFlags(t)
			dir := t.TempDir()
			archiveRoot := t.TempDir()
			addr := startLocalIngest(t, archiveRoot)
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
			})
			settings := map[string]any{
				"collector": map[string]any{"ingestEndpoint": "http://" + addr + "/ingest"},
			}
			if tc.ollama != nil {
				settings["ollama"] = tc.ollama
			}
			writeSettingsFile(t, dir, settings)

			fake := collector.NewFakeSlackClient()
			fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
				{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
			}
			wireCalls := 0
			wire := func(ctx context.Context) (collectClient, error) {
				wireCalls++
				return collectClient{client: fake, teamID: "T0123ABCD"}, nil
			}

			var out, errW bytes.Buffer
			err := collectRun(context.Background(), &out, &errW, dir, wire, tc.redactorFor)
			if err == nil {
				t.Fatal("collectRun without a configured classifier exited clean, want the refusal")
			}
			if code := ExitCode(err); code != ExitConfigScope {
				t.Fatalf("exit code = %d, want ExitConfigScope (%d) (err: %v)", code, ExitConfigScope, err)
			}
			for _, sub := range []string{"ollama.enabled", filepath.Join(dir, "settings.json"), "get-out doctor"} {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error = %v, want it to mention %q", err, sub)
				}
			}
			if wireCalls != 0 {
				t.Error("the client wiring ran, want the refusal before any Slack work")
			}
			if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
				t.Error("the state file exists, want no checkpoint for a refused run")
			}
			if entries, _ := os.ReadDir(filepath.Join(archiveRoot, "raw")); len(entries) != 0 {
				t.Errorf("the ingest archive holds %d entries, want nothing pushed", len(entries))
			}
		})
	}
}

// TestNewSettingsRedactor_OllamaSectionDrivesConfiguration pins the
// production collectRedactorFunc contract (T005, FR-004): the top-level
// ollama section decides whether redaction is configured — absent or not
// enabled yields errRedactionUnconfigured so collect refuses
// (collect-push-required FR-005), and
// an enabled section yields a working pipeline built from the production
// chain without contacting Ollama at construction time.
func TestNewSettingsRedactor_OllamaSectionDrivesConfiguration(t *testing.T) {
	cases := []struct {
		name           string
		settings       map[string]any
		writeSettings  bool
		wantConfigured bool
		// wantEndpoint/wantModel, when set, pin the values the enabled
		// section resolves to through effectiveOllamaConfig — the
		// default-substitution contract a non-nil Redactor cannot pin
		// alone, because no constructor downstream validates them.
		wantEndpoint string
		wantModel    string
	}{
		{
			name:          "absent settings file",
			writeSettings: false,
		},
		{
			name:          "absent ollama section",
			settings:      map[string]any{"slackWorkspaceUrl": "https://app.slack.com"},
			writeSettings: true,
		},
		{
			name: "present but not enabled",
			settings: map[string]any{
				"ollama": map[string]any{"enabled": false},
			},
			writeSettings: true,
		},
		{
			name: "enabled section configures redaction",
			settings: map[string]any{
				"ollama": map[string]any{
					"enabled":  true,
					"endpoint": "http://localhost:11434",
					"model":    "granite3-guardian:8b",
				},
			},
			writeSettings:  true,
			wantConfigured: true,
			wantEndpoint:   "http://localhost:11434",
			wantModel:      "granite3-guardian:8b",
		},
		{
			name: "enabled section defaults endpoint and model",
			settings: map[string]any{
				"ollama": map[string]any{"enabled": true},
			},
			writeSettings:  true,
			wantConfigured: true,
			wantEndpoint:   config.DefaultOllamaEndpoint,
			wantModel:      config.DefaultOllamaModel,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.writeSettings {
				writeSettingsFile(t, dir, tc.settings)
			}
			// Load settings the way collectRun does (once, threaded to
			// the seam) — a missing file yields defaults, so the "absent
			// settings file" row exercises the same tolerance the run
			// relies on.
			res, err := config.LoadSettings(filepath.Join(dir, "settings.json"))
			if err != nil {
				t.Fatalf("loading settings: %v", err)
			}
			redactor, err := newSettingsRedactor(res)
			if !tc.wantConfigured {
				if !errors.Is(err, errRedactionUnconfigured) {
					t.Fatalf("newSettingsRedactor error = %v, want errRedactionUnconfigured", err)
				}
				if redactor != nil {
					t.Error("newSettingsRedactor returned a redactor alongside the unconfigured error, want nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("newSettingsRedactor error = %v, want nil (construction must not contact Ollama)", err)
			}
			if got := redactor != nil; got != tc.wantConfigured {
				t.Errorf("newSettingsRedactor returned a configured redactor = %v, want %v", got, tc.wantConfigured)
			}
			if tc.wantConfigured {
				endpoint, model := effectiveOllamaConfig(res.Settings.Ollama)
				if endpoint != tc.wantEndpoint {
					t.Errorf("effectiveOllamaConfig endpoint = %q, want %q", endpoint, tc.wantEndpoint)
				}
				if model != tc.wantModel {
					t.Errorf("effectiveOllamaConfig model = %q, want %q", model, tc.wantModel)
				}
			}
		})
	}
}

// TestEffectiveOllamaConfig pins the default-substitution contract directly:
// omitted values become the config defaults, configured values pass through
// unchanged, and a mixed section substitutes only the omitted field. The
// rows exist because no constructor downstream of newSettingsRedactor
// validates endpoint or model, so deleting a defaulting branch keeps every
// construction-only assertion green while production silently dials an
// empty endpoint and stamps an empty model into redaction provenance.
func TestEffectiveOllamaConfig(t *testing.T) {
	cases := []struct {
		name         string
		section      *config.OllamaConfig
		wantEndpoint string
		wantModel    string
	}{
		{
			name:         "omitted endpoint and model default",
			section:      &config.OllamaConfig{Enabled: true},
			wantEndpoint: config.DefaultOllamaEndpoint,
			wantModel:    config.DefaultOllamaModel,
		},
		{
			name:         "configured values pass through unchanged",
			section:      &config.OllamaConfig{Enabled: true, Endpoint: "http://ollama.lan:11434", Model: "granite3-guardian:2b"},
			wantEndpoint: "http://ollama.lan:11434",
			wantModel:    "granite3-guardian:2b",
		},
		{
			name:         "mixed section substitutes only the omitted model",
			section:      &config.OllamaConfig{Enabled: true, Endpoint: "http://ollama.lan:11434"},
			wantEndpoint: "http://ollama.lan:11434",
			wantModel:    config.DefaultOllamaModel,
		},
		{
			name:         "mixed section substitutes only the omitted endpoint",
			section:      &config.OllamaConfig{Enabled: true, Model: "granite3-guardian:2b"},
			wantEndpoint: config.DefaultOllamaEndpoint,
			wantModel:    "granite3-guardian:2b",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, model := effectiveOllamaConfig(tc.section)
			if endpoint != tc.wantEndpoint {
				t.Errorf("effectiveOllamaConfig endpoint = %q, want %q", endpoint, tc.wantEndpoint)
			}
			if model != tc.wantModel {
				t.Errorf("effectiveOllamaConfig model = %q, want %q", model, tc.wantModel)
			}
		})
	}
}

// TestNewSettingsRedactor_OpenAIBackend pins the openai backend wiring
// (#268): the model defaults to Guardian 3.3, the key comes from the named
// environment variable, and a missing key refuses construction with an
// error that names the variable but never a value.
func TestNewSettingsRedactor_OpenAIBackend(t *testing.T) {
	env := map[string]string{}
	orig := classifierGetenv
	classifierGetenv = func(k string) string { return env[k] }
	t.Cleanup(func() { classifierGetenv = orig })

	section := func(extra map[string]any) map[string]any {
		s := map[string]any{"enabled": true, "backend": "openai", "endpoint": "https://models.example.com/v1"}
		for k, v := range extra {
			s[k] = v
		}
		return map[string]any{"ollama": s}
	}
	load := func(t *testing.T, settings map[string]any) *config.LoadResult {
		t.Helper()
		dir := t.TempDir()
		writeSettingsFile(t, dir, settings)
		res, err := config.LoadSettings(filepath.Join(dir, "settings.json"))
		if err != nil {
			t.Fatalf("loading settings: %v", err)
		}
		return res
	}

	t.Run("missing key refuses", func(t *testing.T) {
		_, err := newSettingsRedactor(load(t, section(nil)))
		if err == nil || !strings.Contains(err.Error(), config.DefaultClassifierAPIKeyEnv) {
			t.Fatalf("err = %v, want one naming %s", err, config.DefaultClassifierAPIKeyEnv)
		}
	})
	t.Run("default key env and model", func(t *testing.T) {
		env[config.DefaultClassifierAPIKeyEnv] = "k1"
		res := load(t, section(nil))
		if r, err := newSettingsRedactor(res); err != nil || r == nil {
			t.Fatalf("newSettingsRedactor = %v, %v", r, err)
		}
		endpoint, model := effectiveOllamaConfig(res.Settings.Ollama)
		if endpoint != "https://models.example.com/v1" || model != config.DefaultOpenAIGuardianModel {
			t.Errorf("effectiveOllamaConfig = %q, %q", endpoint, model)
		}
	})
	t.Run("custom key env", func(t *testing.T) {
		delete(env, config.DefaultClassifierAPIKeyEnv)
		env["OTHER_KEY"] = "k2"
		if r, err := newSettingsRedactor(load(t, section(map[string]any{"apiKeyEnv": "OTHER_KEY"}))); err != nil || r == nil {
			t.Fatalf("newSettingsRedactor = %v, %v", r, err)
		}
	})
}
