package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/collector"
	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/ingest"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// startSelectiveIngest starts a discriminating stand-in for the ingest
// receiver on 127.0.0.1:0 against archiveRoot and returns its listen
// address (T013, FR-015): every POST /ingest whose body carries
// failConversationID's bytes is answered 500 — the push client exhausts
// its 5xx retries and surfaces the transport class — while every other
// batch is forwarded verbatim to a real pkg/ingest server started through
// startLocalIngest, so accepted records persist into archiveRoot's raw/
// tree exactly where readDayLines reads them and the relayed ack is the
// receiver's own response JSON (validateAck's contract). Selecting on the
// conversation ID inside the POSTed records lets one run hold a
// transport-failing conversation beside succeeding ones, the coexistence
// FR-015's precedence ordering resolves. Like startLocalIngest, the
// listener is bound before this function returns, so the address is
// dialable immediately and the tunnel manager's loopback probe reuses it —
// collectRun never spawns ssh.
func startSelectiveIngest(t *testing.T, archiveRoot, failConversationID string) string {
	t.Helper()
	upstream := startLocalIngest(t, archiveRoot)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listening for the selective ingest stand-in: %v", err)
	}
	addr := ln.Addr().String()

	// The forwarding client bounds the upstream hop the way the push
	// client bounds its own; the upstream is loopback, so the window is
	// generous.
	client := &http.Client{Timeout: 10 * time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("/ingest", func(w http.ResponseWriter, r *http.Request) {
		// The receiver's own envelope limit bounds the read: a batch
		// the receiver would not accept never needed persisting.
		body, err := io.ReadAll(io.LimitReader(r.Body, ingest.DefaultMaxRequestBytes))
		if err != nil {
			http.Error(w, "reading the batch: "+err.Error(), http.StatusBadRequest)
			return
		}
		if bytes.Contains(body, []byte(failConversationID)) {
			http.Error(w, "ingest: scripted 500 for "+failConversationID, http.StatusInternalServerError)
			return
		}
		fwd, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://"+upstream+"/ingest", bytes.NewReader(body))
		if err != nil {
			http.Error(w, "building the forwarded request: "+err.Error(), http.StatusInternalServerError)
			return
		}
		fwd.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(fwd)
		if err != nil {
			http.Error(w, "forwarding the batch to the receiver: "+err.Error(), http.StatusInternalServerError)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		if _, err := io.Copy(w, resp.Body); err != nil {
			t.Errorf("relaying the receiver's response: %v", err)
		}
	})

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return addr
}

// TestCollectExitCode_MidRunAuthAbortExitsFourKeepsAckedPredecessorDurable
// covers FR-016's mid-run abort end to end (T013): when a conversation's
// history fetch auth-fails mid-stream, the run aborts globally with exit 4
// — the conversations after the failing one are never fetched — and keeps
// what the archive acknowledged (collect-resumable-walks FR-005): the
// predecessor that acked again advances, and the auth-failing first walk
// keeps the page it completed. Run one gives the predecessor a checkpoint;
// run two acks a new predecessor record and then auth-fails mid-stream on
// the second conversation.
func TestCollectExitCode_MidRunAuthAbortExitsFourKeepsAckedPredecessorDurable(t *testing.T) {
	resetCollectFlags(t)

	const (
		tsA1 = "1712150400.000100" // run one's durable C111AAAAA checkpoint
		tsA2 = "1712150500.000200" // run two's acked advancement
		tsB1 = "1712150400.000300" // C222BBBBB's acked record before the auth failure
	)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C333CCCCC", Name: "c3", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	// Run one — the durable predecessor: C111AAAAA collects its one
	// message and acks; C222BBBBB and C333CCCCC report no new data.
	fake := collector.NewFakeSlackClient()
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: tsA1}}},
	}
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{{OK: true}}
	fake.History["C333CCCCC"] = []*slackapi.HistoryResponse{{OK: true}}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	var out, errW bytes.Buffer
	if err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor()); err != nil {
		t.Fatalf("run one failed: %v\nout: %s\nerrW: %s", err, out.String(), errW.String())
	}
	if cp := loadCollectorState(t, dir).Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != tsA1 {
		t.Fatalf("C111AAAAA checkpoint after run one = %+v, want %s", cp, tsA1)
	}

	// Run two — the abort: a fresh fake restarts every page queue and
	// error index. C111AAAAA acks one new record; C222BBBBB acks its page-one record and then auth-fails
	// the next fetch; C333CCCCC is deliberately unseeded because the
	// abort must stop the run before it. C222BBBBB's page one carries
	// has_more plus a cursor because the history walk fetches again only
	// when a page reports both — without them the walk ends after page
	// one and the error sequence's second entry, the auth failure, never
	// fires.
	fake2 := collector.NewFakeSlackClient()
	fake2.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1 again", TS: tsA2}}},
		{OK: true},
	}
	fake2.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{
			OK:               true,
			HasMore:          true,
			ResponseMetadata: slackapi.ResponseMetadata{NextCursor: "cursor-page-2"},
			Messages:         []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: tsB1}},
		},
	}
	fake2.HistoryErrors["C222BBBBB"] = []error{nil, &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth}}
	fake2.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake2.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	out.Reset()
	errW.Reset()
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake2, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatal("run two exited clean despite the mid-stream auth failure, want the abort")
	}
	if code := ExitCode(err); code != ExitAuth {
		t.Fatalf("exit code = %d, want ExitAuth (%d) for a mid-run authentication failure (err: %v)", code, ExitAuth, err)
	}
	if !collector.IsAuthError(err) {
		t.Errorf("error = %v, want it to classify as an auth failure through the wrap chain", err)
	}
	if !strings.Contains(errW.String(), "C222BBBBB") {
		t.Errorf("stderr does not name the auth-failing conversation:\n%s", errW.String())
	}

	// The abort kept exactly what was acknowledged: the predecessor's
	// checkpoint, and the failing first walk's completed page.
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp == nil || cp.LastSeenTS != tsA2 {
		t.Errorf("C111AAAAA checkpoint = %+v, want the acked %s", cp, tsA2)
	}
	wantBackfill := collector.BackfillState{NewestTS: tsB1, OldestTS: tsB1}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != "" || cp.Backfill == nil || *cp.Backfill != wantBackfill {
		t.Errorf("C222BBBBB checkpoint = %+v, want no last_seen_ts and backfill %+v", cp, wantBackfill)
	}
	if cp := state.Conversations["C333CCCCC"]; cp != nil {
		t.Errorf("C333CCCCC checkpoint = %+v, want no entry (the run never reached it)", cp)
	}

	// The archive keeps every acked record — run one's and run two's
	// alike (FR-016: acked batches stay durable).
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA"); len(lines) != 2 {
		t.Errorf("C111AAAAA day file holds %d lines, want 2 (run one's record plus run two's acked record)", len(lines))
	}
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1 (the record acked before the auth failure)", len(lines))
	}

	// The abort stopped the run before C333CCCCC: its history was never
	// fetched in run two (the fresh fake's call log is run two's alone).
	fetched := 0
	for _, call := range fake2.HistoryCalls {
		if call.ChannelID == "C333CCCCC" {
			fetched++
		}
	}
	if fetched != 0 {
		t.Errorf("run two fetched C333CCCCC history %d time(s), want 0 (the abort stops the run at the failing conversation)", fetched)
	}
}

// TestCollectExitCode_AuthBeatsTransportWhenClassesCoexist covers FR-015's
// top rung (T013): when one conversation's POST fails at the transport
// layer (the receiver 500s its batch until the push client's retries
// exhaust) and a later conversation's fetch auth-fails, the run aborts
// with exit 4 — the auth abort is global, so the transport failure
// recorded earlier in the summary never gets to claim the exit code.
func TestCollectExitCode_AuthBeatsTransportWhenClassesCoexist(t *testing.T) {
	resetCollectFlags(t)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startSelectiveIngest(t, archiveRoot, "C111AAAAA")
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C333CCCCC", Name: "c3", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// C111AAAAA sorts first: its record classifies clean and its POST
	// 500s — the transport class. The walk fails per-conversation
	// (FR-013) and the run continues.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	// C222BBBBB succeeds against the same receiver (its batch acks), so
	// the run holds a succeeded conversation between the two failures.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
		{OK: true},
	}
	// C333CCCCC sorts last and auth-fails its first fetch — the abort.
	fake.HistoryErrors["C333CCCCC"] = []error{&slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth}}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatal("collectRun exited clean with a transport failure and an auth failure in one run, want the abort")
	}
	if code := ExitCode(err); code != ExitAuth {
		t.Fatalf("exit code = %d, want ExitAuth (%d): auth outranks transport when both classes occur (err: %v)", code, ExitAuth, err)
	}
	// The transport failure is still surfaced per-conversation.
	if !strings.Contains(errW.String(), "C111AAAAA") {
		t.Errorf("stderr does not name the transport-failed conversation:\n%s", errW.String())
	}
	// C222BBBBB's acked record reached the archive; C111AAAAA's
	// transport-failed batch never did.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1 (its batch acked)", len(lines))
	}
	if _, statErr := os.Stat(filepath.Join(archiveRoot, "raw", "T0123ABCD", "C111AAAAA")); !os.IsNotExist(statErr) {
		t.Error("C111AAAAA has a raw directory in the archive, want the transport-failed batch never accepted")
	}
	// Only the conversation whose records were acknowledged advanced.
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != "1712150400.000200" {
		t.Errorf("C222BBBBB checkpoint = %+v, want the acked 1712150400.000200", cp)
	}
	for _, id := range []string{"C111AAAAA", "C333CCCCC"} {
		if cp := state.Conversations[id]; cp != nil {
			t.Errorf("%s checkpoint = %+v, want no entry (nothing was acknowledged for it)", id, cp)
		}
	}
}

// TestCollectExitCode_TransportBeatsClassifierWhenClassesCoexist pins
// FR-015's next rung at the aggregate level (T013, SC-006): one
// conversation's POST transport-fails (the receiver 500s its batch),
// another's classification fails through the redaction seam (fail-closed,
// POST withheld), and a third succeeds — no auth failure, so the run
// completes and the exit code must be 5 (ExitTransport), not 6: when
// failure classes coexist in one run, transport outranks classifier. The
// per-conversation effects stay honest too: the transport-failed
// conversation has no checkpoint (its walk failed mid-conversation) and
// the succeeding one advanced.
func TestCollectExitCode_TransportBeatsClassifierWhenClassesCoexist(t *testing.T) {
	resetCollectFlags(t)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startSelectiveIngest(t, archiveRoot, "C111AAAAA")
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C333CCCCC", Name: "c3", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// C111AAAAA's record classifies clean, then its POST 500s.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
	}
	// C222BBBBB's only record fails classification — the classifier class.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "Jane Doe's PIP discussion", TS: "1712150400.000200"}}},
	}
	// C333CCCCC succeeds — the clean conversation whose advancement
	// proves the run completed rather than aborted.
	fake.History["C333CCCCC"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U333CCC33", Text: "hello c3", TS: "1712150400.000300"}}},
		{OK: true},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}
	fake.Users["U333CCC33"] = &slackapi.User{ID: "U333CCC33", Updated: 100}

	classifier := &fakeRedactClassifier{
		errorByText: map[string]error{
			"Jane Doe's PIP discussion": errors.New("fake classifier: ollama is down"),
		},
		defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone),
	}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier))
	if err == nil {
		t.Fatal("collectRun exited clean with a transport failure and a classifier failure in one run, want a failure exit")
	}
	if code := ExitCode(err); code != ExitTransport {
		t.Fatalf("exit code = %d, want ExitTransport (%d): transport outranks classifier when both classes coexist (err: %v)", code, ExitTransport, err)
	}
	// Both failed conversations are surfaced per-conversation.
	for _, id := range []string{"C111AAAAA", "C222BBBBB"} {
		if !strings.Contains(errW.String(), id) {
			t.Errorf("stderr does not name the failed %s:\n%s", id, errW.String())
		}
	}

	// The class boundary stayed honest per conversation: C111AAAAA's
	// transport-failed walk promoted nothing, C222BBBBB's withheld record
	// advanced nothing, and C333CCCCC — the only clean conversation —
	// advanced and saved.
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp != nil {
		t.Errorf("C111AAAAA checkpoint = %+v, want no entry (its walk failed mid-conversation)", cp)
	}
	if cp := state.Conversations["C222BBBBB"]; cp != nil {
		t.Errorf("C222BBBBB checkpoint = %+v, want no entry (its record's POST was withheld)", cp)
	}
	if cp := state.Conversations["C333CCCCC"]; cp == nil || cp.LastSeenTS != "1712150400.000300" {
		t.Errorf("C333CCCCC checkpoint = %+v, want last_seen_ts 1712150400.000300 (the succeeding conversation advanced)", cp)
	}
	// The archive holds only the clean conversation's record.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C333CCCCC"); len(lines) != 1 {
		t.Errorf("C333CCCCC day file holds %d lines, want 1", len(lines))
	}
	if _, statErr := os.Stat(filepath.Join(archiveRoot, "raw", "T0123ABCD", "C111AAAAA")); !os.IsNotExist(statErr) {
		t.Error("C111AAAAA has a raw directory in the archive, want the transport-failed batch never accepted")
	}
	if _, statErr := os.Stat(filepath.Join(archiveRoot, "raw", "T0123ABCD", "C222BBBBB")); !os.IsNotExist(statErr) {
		t.Error("C222BBBBB has a raw directory in the archive, want the withheld record never POSTed")
	}
}

// TestCollectExitCode_ClassifierBeatsPartialWhenClassesCoexist pins the
// next rung of FR-015's ladder (T013): a run whose summary shape is
// partial success — one conversation's classification failed
// (fail-closed, POST withheld) and another succeeded — must exit 6
// (ExitClassifier), not 7: the classifier class outranks the partial
// bucket. Where TestCollectRedact_ClassifierErrorWithholdsPostAndExitsSix
// covers the fail-closed withholding semantics with the failure second,
// this test pins the precedence explicitly with the failing conversation
// first; the withholding behavior itself is that test's contract.
func TestCollectExitCode_ClassifierBeatsPartialWhenClassesCoexist(t *testing.T) {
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
	// C111AAAAA's only record fails classification.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "Jane Doe's PIP discussion", TS: "1712150400.000100"}}},
	}
	// C222BBBBB succeeds — the partial-success shape.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
		{OK: true},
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
		t.Fatal("collectRun exited clean with a classifier failure, want a failure exit")
	}
	if code := ExitCode(err); code != ExitClassifier {
		t.Fatalf("exit code = %d, want ExitClassifier (%d): the classifier class outranks the partial bucket even in a one-failed-one-succeeded run (err: %v)", code, ExitClassifier, err)
	}
	// The succeeding conversation still acked and advanced.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1", len(lines))
	}
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp != nil {
		t.Errorf("C111AAAAA checkpoint = %+v, want no entry (its record's POST was withheld)", cp)
	}
	if cp := state.Conversations["C222BBBBB"]; cp == nil || cp.LastSeenTS != "1712150400.000200" {
		t.Errorf("C222BBBBB checkpoint = %+v, want last_seen_ts 1712150400.000200", cp)
	}
}

// TestCollectExitCode_ClassifierErrorWithTransportNeedleStillExitsSix pins
// the aggregation branch's exclusive classification (FR-015, review
// iteration 3): a real Ollama outage surfaces through the redaction seam as
// the classifier sentinel wrapping a dial error whose text carries
// "connection refused" — an isTransportError needle. The per-conversation
// aggregation must classify that error by its sentinel (the classifier
// class) before the substring heuristic, so a run with one such failure and
// one succeeding conversation exits 6, not 5. Every other
// classifier-failure test scripts needle-free error text; this fixture
// reproduces the realistic production shape, so reordering the else-if in
// collectExitError's aggregation flips this test while the rest of the
// suite stays green.
func TestCollectExitCode_ClassifierErrorWithTransportNeedleStillExitsSix(t *testing.T) {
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
	// C111AAAAA's only record fails classification.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "Jane Doe's PIP discussion", TS: "1712150400.000100"}}},
	}
	// C222BBBBB succeeds — the partial-success shape.
	fake.History["C222BBBBB"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U222BBB22", Text: "hello c2", TS: "1712150400.000200"}}},
		{OK: true},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}
	fake.Users["U222BBB22"] = &slackapi.User{ID: "U222BBB22", Updated: 100}

	// The scripted error embeds a transport needle — the realistic shape
	// of Ollama being down — and the emitter still wraps it in the
	// classifier sentinel (fail-closed, FR-005).
	classifier := &fakeRedactClassifier{
		errorByText: map[string]error{
			"Jane Doe's PIP discussion": errors.New("fake classifier: POST http://localhost:11434: connection refused"),
		},
		defaultResult: fakeClassifyResult(false, rawrecord.CategoryNone),
	}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), redactorOver(classifier))
	if err == nil {
		t.Fatal("collectRun exited clean with a classifier failure, want a failure exit")
	}
	if code := ExitCode(err); code != ExitClassifier {
		t.Fatalf("exit code = %d, want ExitClassifier (%d): the sentinel class must outrank the transport needle in the error text (err: %v)", code, ExitClassifier, err)
	}
	// The class boundary stayed honest: the withheld record never reached
	// the archive, and the succeeding conversation acked and advanced.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C222BBBBB"); len(lines) != 1 {
		t.Errorf("C222BBBBB day file holds %d lines, want 1", len(lines))
	}
	state := loadCollectorState(t, dir)
	if cp := state.Conversations["C111AAAAA"]; cp != nil {
		t.Errorf("C111AAAAA checkpoint = %+v, want no entry (its record's POST was withheld)", cp)
	}
}

// TestCollectExitCode_AllConversationsFailedExitsThree pins the all-failed
// bucket's code (T013, FR-015): a run where every conversation fails with
// an unclassifiable error — neither auth, transport, nor classifier —
// exits 3 (ExitConfigScope), distinct from partial success's 7, with the
// total failure named and no state written. The earlier
// EveryConversationFailed test pins the failure surfacing; this test pins
// the code. The test injects the raw-tree emitter (no push stack), which
// never runs because both walks fail before emitting.
func TestCollectExitCode_AllConversationsFailedExitsThree(t *testing.T) {
	resetCollectFlags(t)
	useRawTreeEmitter(t)

	dir := t.TempDir()
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)

	fake := collector.NewFakeSlackClient()
	cause := errors.New("slack said no")
	fake.HistoryErrors["C111AAAAA"] = []error{cause}
	fake.HistoryErrors["C222BBBBB"] = []error{cause}

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatal("collectRun with every conversation failed exited clean, want the all-failed exit")
	}
	if code := ExitCode(err); code != ExitConfigScope {
		t.Fatalf("exit code = %d, want ExitConfigScope (%d) when every conversation fails (err: %v)", code, ExitConfigScope, err)
	}
	if !strings.Contains(err.Error(), "every conversation failed") {
		t.Errorf("error = %v, want the total failure named", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no write for a run where nothing advanced")
	}
}

// TestCollectExitCode_EndpointMisconfigurationFailsFastExitsThree covers
// FR-017's fail-fast contract (T013): a settings.json whose collector
// section cannot yield a push target — the section present with no
// ingestEndpoint, or an endpoint with plain http to a non-loopback host —
// fails the run with exit 3 (ExitConfigScope) before any Slack or tunnel
// work: the client wiring seam is never invoked and no state file is
// written. The cases are table-driven because they exercise the same
// loadPushConfig failure boundary. The absent-section, missing-file, and
// empty-endpoint rows pin collect-push-required FR-001/FR-002: a host that
// was never configured as a collector (a v1 settings.json under a launchd
// job) is refused with the `get-out init --role collector` remedy instead
// of collecting unredacted records into a local raw/ tree, and the refusal
// leaves no raw/ directory behind.
func TestCollectExitCode_EndpointMisconfigurationFailsFastExitsThree(t *testing.T) {
	tests := []struct {
		name       string
		settings   map[string]any
		wantErrSub []string
	}{
		{
			name: "collector section without ingestEndpoint",
			settings: map[string]any{
				"collector": map[string]any{"sshTarget": "lap1"},
			},
			wantErrSub: []string{"collector.ingestEndpoint", "get-out init --role collector", "settings.json"},
		},
		{
			name: "collector section with an empty ingestEndpoint",
			settings: map[string]any{
				"collector": map[string]any{"ingestEndpoint": ""},
			},
			wantErrSub: []string{"collector.ingestEndpoint", "get-out init --role collector", "settings.json"},
		},
		{
			name:       "v1 settings with no collector section",
			settings:   map[string]any{"slackWorkspaceUrl": "https://acme.slack.com"},
			wantErrSub: []string{"collector.ingestEndpoint", "get-out init --role collector", "settings.json"},
		},
		{
			name:       "no settings file at all",
			settings:   nil,
			wantErrSub: []string{"collector.ingestEndpoint", "get-out init --role collector", "settings.json"},
		},
		{
			name: "plain-http endpoint on a non-loopback host",
			settings: map[string]any{
				"collector": map[string]any{"ingestEndpoint": "http://lap1.example.com/ingest"},
			},
			wantErrSub: []string{"ingestEndpoint", "loopback"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetCollectFlags(t)

			dir := t.TempDir()
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
			})
			if tt.settings != nil {
				writeSettingsFile(t, dir, tt.settings)
			}

			fake := collector.NewFakeSlackClient()
			fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
				{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
			}
			// The wire seam is instrumented inline rather than through
			// staticWire because the assertion is about the seam itself:
			// the endpoint validation must fail before collectRun ever
			// wires a client.
			wireCalls := 0
			wire := func(ctx context.Context) (collectClient, error) {
				wireCalls++
				return collectClient{client: fake, teamID: "T0123ABCD"}, nil
			}

			var out, errW bytes.Buffer
			err := collectRun(context.Background(), &out, &errW, dir, wire, cleanRedactor())
			if err == nil {
				t.Fatal("collectRun with a misconfigured endpoint exited clean, want the fail-fast error")
			}
			if code := ExitCode(err); code != ExitConfigScope {
				t.Fatalf("exit code = %d, want ExitConfigScope (%d) for endpoint misconfiguration (err: %v)", code, ExitConfigScope, err)
			}
			for _, sub := range tt.wantErrSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error = %v, want it to mention %q", err, sub)
				}
			}
			// The failure preceded every piece of run work.
			if wireCalls != 0 {
				t.Error("the client wiring ran, want the endpoint validation to fail before any Slack work")
			}
			if len(fake.HistoryCalls) != 0 {
				t.Errorf("history calls = %d, want 0 (the run never reached Slack)", len(fake.HistoryCalls))
			}
			if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
				t.Error("the state file exists, want no state write for a run that failed validation")
			}
			if _, statErr := os.Stat(filepath.Join(dir, "raw")); statErr == nil {
				t.Error("a raw/ tree exists, want collect to never write records locally (collect-push-required FR-003)")
			}
		})
	}
}

// TestCollectExitCode_SSHTargetInjectionFailsFast covers the ssh option
// injection boundary from both layers (FR-015): targets the config
// allow-list rejects — shell metacharacters, embedded or trailing options —
// fail as exit 3 before any Slack or tunnel work, while a leading-dash
// target that PASSES the allow-list ('-' is an allowed byte) is stopped by
// the tunnel manager's construction validation and fails as exit 5
// (ExitTransport) after wiring but before any history fetch.
func TestCollectExitCode_SSHTargetInjectionFailsFast(t *testing.T) {
	tests := []struct {
		name          string
		sshTarget     string
		wantExitCode  int
		wantWireCalls int
	}{
		{name: "shell metacharacters", sshTarget: "lap1; rm -rf /tmp", wantExitCode: ExitConfigScope},
		{name: "embedded proxy option", sshTarget: "lap1 -oProxyCommand=evil", wantExitCode: ExitConfigScope},
		{name: "embedded forward option", sshTarget: "lap1 -L 9999:evil:80", wantExitCode: ExitConfigScope},
		{name: "trailing ssh flag", sshTarget: "user@host -N", wantExitCode: ExitConfigScope},
		// '-' is an allowed byte in the config allow-list, so this value
		// passes config validation and dies at tunnel construction — the
		// two layers are independent by design.
		{name: "leading dash passes config and dies at tunnel construction", sshTarget: "-Jevil", wantExitCode: ExitTransport, wantWireCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetCollectFlags(t)

			dir := t.TempDir()
			writeConversationsFile(t, dir, config.ConversationConfig{
				ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true,
			})
			// The endpoint itself is valid, so each failure attributes to
			// the sshTarget under test.
			writeSettingsFile(t, dir, map[string]any{
				"collector": map[string]any{
					"ingestEndpoint": "https://lap1.example.com:8765/ingest",
					"sshTarget":      tt.sshTarget,
				},
			})

			fake := collector.NewFakeSlackClient()
			wireCalls := 0
			wire := func(ctx context.Context) (collectClient, error) {
				wireCalls++
				return collectClient{client: fake, teamID: "T0123ABCD"}, nil
			}

			var out, errW bytes.Buffer
			err := collectRun(context.Background(), &out, &errW, dir, wire, cleanRedactor())
			if err == nil {
				t.Fatal("collectRun with an injectable sshTarget exited clean, want the fail-fast error")
			}
			if code := ExitCode(err); code != tt.wantExitCode {
				t.Fatalf("exit code = %d, want %d for sshTarget %q (err: %v)", code, tt.wantExitCode, tt.sshTarget, err)
			}
			if wireCalls != tt.wantWireCalls {
				t.Errorf("wire calls = %d, want %d for sshTarget %q: config-rejected targets never wire, the tunnel-rejected one wires first", wireCalls, tt.wantWireCalls, tt.sshTarget)
			}
			if len(fake.HistoryCalls) != 0 {
				t.Errorf("history calls = %d, want 0 (the run never reached Slack)", len(fake.HistoryCalls))
			}
			if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
				t.Error("the state file exists, want no state write for a run that failed validation")
			}
		})
	}
}

// TestCollectExitCode_StateSaveFailureExitsThreeStagedCheckpointsNotPromoted
// covers the state bucket of exit 3 (T013, FR-015): a run whose
// conversation acks and advances but whose checkpoint save fails — here
// the config directory refuses the save's temp-file create — exits 3
// (ExitConfigScope) with a StateError in the chain naming the state path,
// and the on-disk checkpoint stays byte-equal to the seeded one: the
// staged advancement was not promoted. The acked record stays in the
// archive — a failed save is not a false success, but the receiver's
// accepted batch is durable, and the next run re-emits at-least-once
// from the unchanged boundary.
func TestCollectExitCode_StateSaveFailureExitsThreeStagedCheckpointsNotPromoted(t *testing.T) {
	resetCollectFlags(t)

	// chmod-based permission injection only restricts a non-root test
	// process: under root (common in some CI containers) file creation
	// succeeds regardless of 0o500, so the save would not fail and the
	// test would not exercise its path. Skip with the reason named — the
	// same guard pattern the Go stdlib uses for permission-dependent
	// tests — rather than fail environmentally.
	if os.Geteuid() == 0 {
		t.Skip("chmod 0o500 does not restrict file creation for root; the state-save failure path needs a non-root runner")
	}

	const (
		seededTS = "1712150300.000100" // the durable boundary the seed leaves
		newTS    = "1712150400.000100" // the message the failing run acks
	)

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})
	writePushSettings(t, dir, addr)

	// Seed the checkpoint through the production store so the failing
	// run loads the same validated view a real prior run left.
	seedStore, err := collector.NewFileStateStore(dir)
	if err != nil {
		t.Fatalf("building the seed state store: %v", err)
	}
	if err := seedStore.Save(&collector.CollectorState{
		Conversations: map[string]*collector.ConversationState{
			"C123ABC45": {LastSeenTS: seededTS},
		},
	}); err != nil {
		t.Fatalf("seeding the checkpoint: %v", err)
	}
	statePath := filepath.Join(dir, collector.StateFileName)
	seeded := readFileBytes(t, statePath)

	fake := collector.NewFakeSlackClient()
	fake.History["C123ABC45"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello ops", TS: newTS}}},
		{OK: true},
	}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	// Refuse the save: the config directory stays readable (the run must
	// load scope, settings, and state) but stops allowing file creation,
	// which is exactly the temp-file create Save performs. The cleanup
	// restores the mode before t.TempDir's RemoveAll needs it (cleanups
	// run LIFO, and TempDir registered its own first).
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making the config directory read-only: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("restoring the config directory mode: %v", err)
		}
	})

	var out, errW bytes.Buffer
	err = collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatal("collectRun with a failing state save exited clean, want the state failure surfaced")
	}
	if code := ExitCode(err); code != ExitConfigScope {
		t.Fatalf("exit code = %d, want ExitConfigScope (%d) for a state save failure (err: %v)", code, ExitConfigScope, err)
	}
	if !collector.IsStateError(err) {
		t.Errorf("error = %v, want it to classify as a state error through the wrap chain", err)
	}
	if !strings.Contains(err.Error(), statePath) {
		t.Errorf("error = %v, want it to name the state file path %s", err, statePath)
	}

	// The staged advancement was not promoted: the checkpoint file is
	// byte-equal to the seeded one...
	if after := readFileBytes(t, statePath); string(after) != string(seeded) {
		t.Errorf("the failed save changed the state file:\nseeded: %s\nafter:  %s", seeded, after)
	}
	// ...but the acked record is durable in the archive despite the
	// failed save — the next run re-emits from the unchanged boundary.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C123ABC45"); len(lines) != 1 {
		t.Errorf("C123ABC45 day file holds %d lines, want 1 (the acked record is durable despite the failed save)", len(lines))
	}
}

// TestCollectRun_AuthAbortWithFailedSaveExitsAuth pins collect-resumable-walks
// FR-005 through a real run: one conversation completes but cannot be saved,
// the next fails authentication, and the exit code still says to sign in
// again while the error names both failures.
func TestCollectRun_AuthAbortWithFailedSaveExitsAuth(t *testing.T) {
	dir := t.TempDir()
	addr := startLocalIngest(t, t.TempDir())
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C456DEF78", Name: "dev", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	fake.History["C123ABC45"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello ops", TS: "1712150400.000100"}}},
	}
	fake.HistoryErrors["C456DEF78"] = []error{&slackapi.AuthError{Code: "invalid_auth"}}

	// A read-only directory refuses the temp file Save creates. The mode
	// is restored before t.TempDir's cleanup needs it.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making the config directory read-only: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("restoring the config directory mode: %v", err)
		}
	})

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if code := ExitCode(err); code != ExitAuth {
		t.Fatalf("exit code = %d, want ExitAuth (%d) (err: %v)", code, ExitAuth, err)
	}
	if !collector.IsStateError(err) {
		t.Errorf("error = %v, want it to carry the failed save too", err)
	}
	for _, want := range []string{"invalid_auth", filepath.Join(dir, collector.StateFileName)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to mention %q", err, want)
		}
	}
}

// TestCollectExitCode_AuthAbortWithFailedSaveExitsFourAndNamesBothFailures
// drives collect-resumable-walks FR-005's composed-failure scenario through
// the production path (T013): a run whose checkpoint saves all fail — the
// config directory refuses the save's temp-file create — and whose next
// conversation then fails authentication aborts with exit 4, and the error
// names both failures: the auth cause through its code and the persist wrap
// the abort-path flush retry produced. TestCollectExitError_AuthOutranksFailedSave
// pins the classifier on a hand-built joined error; this fixture makes the
// composition itself the regression witness — returning the auth wrap alone,
// or dropping saver.flush() from abortRun's join, fails here while the
// hand-built test stays green and silently swallows the save failure. The
// acked record stays durable in the archive — a failed save is not a false
// success — and no checkpoint ever persists: every save failed.
func TestCollectExitCode_AuthAbortWithFailedSaveExitsFourAndNamesBothFailures(t *testing.T) {
	resetCollectFlags(t)

	// chmod-based permission injection only restricts a non-root test
	// process: under root file creation succeeds regardless of 0o500, so
	// the saves would not fail and the test would not exercise its path.
	// Skip with the reason named — the same guard
	// TestCollectExitCode_StateSaveFailureExitsThreeStagedCheckpointsNotPromoted
	// uses — rather than fail environmentally.
	if os.Geteuid() == 0 {
		t.Skip("chmod 0o500 does not restrict file creation for root; the failing-save path needs a non-root runner")
	}

	dir := t.TempDir()
	archiveRoot := t.TempDir()
	addr := startLocalIngest(t, archiveRoot)
	writeConversationsFile(t, dir,
		config.ConversationConfig{ID: "C111AAAAA", Name: "c1", Type: models.ConversationTypeChannel, Export: true},
		config.ConversationConfig{ID: "C222BBBBB", Name: "c2", Type: models.ConversationTypeChannel, Export: true},
	)
	writePushSettings(t, dir, addr)

	fake := collector.NewFakeSlackClient()
	// C111AAAAA sorts first: its record classifies clean, its batch acks,
	// and the promote-after-success save fails — the checkpoint cannot be
	// persisted for the rest of the run.
	fake.History["C111AAAAA"] = []*slackapi.HistoryResponse{
		{OK: true, Messages: []slackapi.Message{{Type: "message", User: "U111AAA11", Text: "hello c1", TS: "1712150400.000100"}}},
		{OK: true},
	}
	// C222BBBBB auth-fails its first fetch — the global abort.
	fake.HistoryErrors["C222BBBBB"] = []error{&slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth}}
	fake.Users["U111AAA11"] = &slackapi.User{ID: "U111AAA11", Updated: 100}

	// Refuse every save: the config directory stays readable (scope,
	// settings, and state all load) but stops allowing file creation,
	// which is exactly the temp-file create Save performs. The cleanup
	// restores the mode before t.TempDir's RemoveAll needs it (cleanups
	// run LIFO, and TempDir registered its own first).
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making the config directory read-only: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("restoring the config directory mode: %v", err)
		}
	})

	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, staticWire(fake, "T0123ABCD"), cleanRedactor())
	if err == nil {
		t.Fatal("collectRun exited clean with a failed save and an auth failure, want the abort")
	}
	if code := ExitCode(err); code != ExitAuth {
		t.Fatalf("exit code = %d, want ExitAuth (%d): the auth abort keeps its code even when the checkpoint save also fails (err: %v)", code, ExitAuth, err)
	}
	// The error names both failures: the auth cause through its code...
	for _, want := range []string{"invalid_auth", "persisting checkpoint state"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to name %q", err, want)
		}
	}
	// ...and both classes survive the whole wrap chain.
	if !collector.IsAuthError(err) {
		t.Errorf("error = %v, want it to classify as an auth failure through the wrap chain", err)
	}
	if !collector.IsStateError(err) {
		t.Errorf("error = %v, want it to classify as a state failure through the wrap chain", err)
	}

	// The archive acknowledged C111AAAAA's record before the abort; the
	// next run re-emits from the unchanged (here: absent) boundary.
	if lines := readDayLines(t, archiveRoot, "T0123ABCD", "C111AAAAA"); len(lines) != 1 {
		t.Errorf("C111AAAAA day file holds %d lines, want 1 (the acked record is durable despite the failed save)", len(lines))
	}
	if _, statErr := os.Stat(filepath.Join(dir, collector.StateFileName)); statErr == nil {
		t.Error("the state file exists, want no checkpoint persisted for a run whose saves all failed")
	}
}

// TestExitCode_NilAndUnwrappedErrors pins ExitCode's two edge branches the
// wrapped-error matrix never executes: a nil error is ExitSuccess (0), and
// a non-ExitError error falls through to ExitUnexpected (1). main.go only
// reaches ExitCode with non-nil errors, but the classifier function's own
// contract is half-pinned without these vectors — ExitSuccess appears in
// no other test in the repository.
func TestExitCode_NilAndUnwrappedErrors(t *testing.T) {
	if got := ExitCode(nil); got != ExitSuccess {
		t.Errorf("ExitCode(nil) = %d, want ExitSuccess (%d)", got, ExitSuccess)
	}
	if got := ExitCode(errors.New("unwrapped failure")); got != ExitUnexpected {
		t.Errorf("ExitCode(non-ExitError) = %d, want ExitUnexpected (%d)", got, ExitUnexpected)
	}
}
