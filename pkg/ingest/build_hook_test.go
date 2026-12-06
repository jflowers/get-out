package ingest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// postToServer POSTs body to one shared test server's /ingest endpoint and
// returns the status code and trimmed response body. Unlike postBatch it does
// not spin up a fresh server, so duplicate detection can be exercised across
// successive posts.
func postToServer(t *testing.T, ts *testServer, body string) (int, string) {
	t.Helper()
	resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /ingest: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(raw))
}

// decodeIngestResponse decodes an ingest response body, failing the test on
// malformed JSON.
func decodeIngestResponse(t *testing.T, body string) IngestResponse {
	t.Helper()
	var resp IngestResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode IngestResponse from %q: %v", body, err)
	}
	return resp
}

// The OnBatch hook fires exactly once for a batch with one accepted record.
func TestNotifyOnBatch_HookInvokedAfterAcceptedBatch(t *testing.T) {
	opts := Options{ArchiveRoot: t.TempDir()}
	fired := make(chan struct{}, 4)
	opts.OnBatch = func() { fired <- struct{}{} }

	_, wire := validRecord(t, "1712345678.000100")
	status, body := postBatch(t, opts, "["+string(wire)+"]")

	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	resp := decodeIngestResponse(t, body)
	if resp.Accepted != 1 {
		t.Errorf("Accepted = %d, want 1", resp.Accepted)
	}

	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("OnBatch did not fire within 2s of the accepted batch")
	}
	select {
	case <-fired:
		t.Error("OnBatch fired more than once for a single batch")
	default:
	}
}

// A nil OnBatch hook is a no-op: accepted batches still succeed without panicking.
func TestNotifyOnBatch_NilHookIsNoOp(t *testing.T) {
	opts := Options{ArchiveRoot: t.TempDir()}

	_, wire := validRecord(t, "1712345678.000100")
	status, body := postBatch(t, opts, "["+string(wire)+"]")

	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	resp := decodeIngestResponse(t, body)
	if resp.Accepted != 1 {
		t.Errorf("Accepted = %d, want 1", resp.Accepted)
	}
}

// A duplicate-only batch still counts as a successful batch and triggers the
// hook on every post.
func TestNotifyOnBatch_DuplicateOnlyBatchStillTriggers(t *testing.T) {
	opts := Options{ArchiveRoot: t.TempDir()}
	fired := make(chan struct{}, 4)
	opts.OnBatch = func() { fired <- struct{}{} }

	ts := startTestServer(t, opts, nil)
	_, wire := validRecord(t, "1712345678.000100")
	body := "[" + string(wire) + "]"

	status, respBody := postToServer(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("first post status = %d, want %d", status, http.StatusOK)
	}
	if first := decodeIngestResponse(t, respBody); first.Accepted != 1 {
		t.Errorf("first post Accepted = %d, want 1", first.Accepted)
	}

	status, respBody = postToServer(t, ts, body)
	if status != http.StatusOK {
		t.Fatalf("second post status = %d, want %d", status, http.StatusOK)
	}
	second := decodeIngestResponse(t, respBody)
	if second.Accepted != 0 || second.Duplicate != 1 {
		t.Errorf("second post Accepted = %d, Duplicate = %d; want 0, 1", second.Accepted, second.Duplicate)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-fired:
		case <-time.After(2 * time.Second):
			t.Fatalf("OnBatch fired %d times so far, want 2", i)
		}
	}
	select {
	case <-fired:
		t.Error("OnBatch fired more than twice")
	default:
	}
}

// A batch whose elements are all rejected never triggers the hook.
func TestNotifyOnBatch_RejectedOnlyBatchDoesNotTrigger(t *testing.T) {
	opts := Options{ArchiveRoot: t.TempDir()}
	fired := make(chan struct{}, 4)
	opts.OnBatch = func() { fired <- struct{}{} }

	status, body := postBatch(t, opts, "[42,null]")

	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	resp := decodeIngestResponse(t, body)
	if resp.Rejected != 2 || resp.Accepted != 0 || resp.Duplicate != 0 {
		t.Errorf("Rejected = %d, Accepted = %d, Duplicate = %d; want 2, 0, 0",
			resp.Rejected, resp.Accepted, resp.Duplicate)
	}

	// The hook runs inside the handler before the response is delivered, so a
	// short grace period is plenty; it must never have fired.
	time.Sleep(50 * time.Millisecond)
	select {
	case <-fired:
		t.Error("OnBatch fired for a rejected-only batch")
	default:
	}
}

// The hook fires after the 200 response is written: the full response body is
// readable before the hook signal arrives.
func TestNotifyOnBatch_HookFiresAfterResponse(t *testing.T) {
	opts := Options{ArchiveRoot: t.TempDir()}
	fired := make(chan struct{}, 1)
	opts.OnBatch = func() { fired <- struct{}{} }

	ts := startTestServer(t, opts, nil)
	_, wire := validRecord(t, "1712345678.000100")

	resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json",
		strings.NewReader("["+string(wire)+"]"))
	if err != nil {
		t.Fatalf("POST /ingest: %v", err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("response body was empty; the hook must run after the response is written")
	}

	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("OnBatch did not fire within 2s after the response became readable")
	}
}
