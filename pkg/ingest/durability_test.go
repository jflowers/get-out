package ingest

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// Durability contract tests for the PR #61 review finding on
// pkg/ingest/handler.go: the 500 partial-persistence contract
// (data-model.md §2), blind re-POST recovery, and FR-008's
// one-fsync-per-day-file accounting. The single-file failure case is
// covered by TestHandleBatch_DurableWriteFailureAnswers500 in
// audit_test.go; these tests extend it to the multi-file batch.

// postBatchConfigure is postBatch with startTestServer's configure hook,
// so durability tests can install the appender's fsync seam or capture
// the Server's counters before Run starts.
func postBatchConfigure(t *testing.T, opts Options, body string, configure func(*Server)) (int, string) {
	t.Helper()
	ts := startTestServer(t, opts, configure)
	resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /ingest: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /ingest body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(data))
}

// TestHandleBatch_MultiFilePartialPersistenceAnswers500 extends the
// single-file 500 contract to a batch spanning two day files: the writer
// processes files in sorted order, so when the later file's day directory
// cannot be created the earlier file's records are already appended and
// fsync'd. The 500 body reports per-file durable progress that mixes
// durable>0 and durable=0 and carries no accepted counts (data-model.md
// §2). A blind re-POST of the same batch after the failure is fixed
// lands every record exactly once — the durable one as a duplicate, the
// rest as accepted.
func TestHandleBatch_MultiFilePartialPersistenceAnswers500(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission-based write failure does not trigger (root bypasses mode bits)")
	}

	root := t.TempDir()
	// Two records in different months: 04/05.jsonl sorts before
	// 05/06.jsonl, so the first file is written and fsync'd before the
	// second file's month directory creation fails and ends the batch.
	_, wireEarly := validRecord(t, "1712345678.000100") // 2024/04/05
	_, wireLate := validRecord(t, "1715024078.000200")  // 2024/05/06

	relEarly := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	relLate := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/05/06.jsonl"

	// Pre-create the first record's month directory so its MkdirAll is a
	// no-op once the shared year directory is read-only; the second
	// record's month directory must still be created inside that year,
	// and that is the injected failure.
	monthDirEarly := filepath.Join(root, filepath.FromSlash(filepath.Dir(relEarly)))
	if err := os.MkdirAll(monthDirEarly, rawrecord.DirPerm); err != nil {
		t.Fatalf("mkdir early month dir: %v", err)
	}
	yearDir := filepath.Dir(monthDirEarly)
	if err := os.Chmod(yearDir, 0o500); err != nil {
		t.Fatalf("chmod year dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(yearDir, 0o700) })

	body := "[" + string(wireEarly) + "," + string(wireLate) + "]"
	status, got := postBatch(t, Options{ArchiveRoot: root}, body)
	if status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", status)
	}

	var env struct {
		Error string         `json:"error"`
		Files []FileProgress `json:"files"`
	}
	if err := json.Unmarshal([]byte(got), &env); err != nil {
		t.Fatalf("decode 500 body %s: %v", got, err)
	}
	if !strings.Contains(env.Error, "durable write failure") {
		t.Errorf("error = %q, want the durable-write-failure prefix", env.Error)
	}
	if strings.Contains(got, "accepted") {
		t.Errorf("500 body carries accepted counts: %s", got)
	}
	if len(env.Files) != 2 {
		t.Fatalf("files = %+v, want one entry per day file in the batch", env.Files)
	}
	byFile := map[string]int{}
	for _, fp := range env.Files {
		byFile[fp.File] = fp.Durable
	}
	if byFile[relEarly] != 1 {
		t.Errorf("files[%s].durable = %d, want 1 (appended and fsync'd before the failure)", relEarly, byFile[relEarly])
	}
	if byFile[relLate] != 0 {
		t.Errorf("files[%s].durable = %d, want 0 (never opened)", relLate, byFile[relLate])
	}

	// Blind re-POST recovery (data-model.md §2): the collector does not
	// parse the 500's per-file progress — it re-sends the batch once the
	// failure is fixed. The durable record replays as a duplicate and the
	// previously un-landed record is accepted; both day files hold
	// exactly their one line.
	if err := os.Chmod(yearDir, 0o700); err != nil {
		t.Fatalf("restore year dir perms: %v", err)
	}
	status, got = postBatch(t, Options{ArchiveRoot: root}, body)
	if status != http.StatusOK {
		t.Fatalf("re-POST status = %d, want 200", status)
	}
	var resp IngestResponse
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("decode re-POST body %s: %v", got, err)
	}
	if resp.Accepted != 1 || resp.Duplicate != 1 || resp.Rejected != 0 {
		t.Fatalf("re-POST counts = %+v, want accepted=1 duplicate=1 rejected=0", resp)
	}
	for rel, wire := range map[string]json.RawMessage{relEarly: wireEarly, relLate: wireLate} {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read day file %s: %v", rel, err)
		}
		if want := string(wire) + "\n"; string(data) != want {
			t.Errorf("day file %s = %q, want exactly one line %q", rel, data, want)
		}
	}
}

// TestHandleBatch_FR008FsyncOncePerDistinctDayFile pins FR-008's
// accounting — exactly one fsync per distinct day file per request — and
// its all-duplicate clause: a replayed batch that lands nothing new
// syncs nothing. Counting goes through the appender's unexported fsync
// seam (appender.syncFile), which wraps the real f.Sync.
func TestHandleBatch_FR008FsyncOncePerDistinctDayFile(t *testing.T) {
	root := t.TempDir()
	// Three records on three consecutive days: three distinct day files.
	var wires []string
	for _, ts := range []string{"1712345678.000100", "1712432078.000200", "1712518478.000300"} {
		_, wire := validRecord(t, ts)
		wires = append(wires, string(wire))
	}
	body := "[" + strings.Join(wires, ",") + "]"

	var syncs atomic.Int64
	countingSync := func(s *Server) {
		s.appender.syncFile = func(f *os.File) error {
			syncs.Add(1)
			return f.Sync()
		}
	}

	status, _ := postBatchConfigure(t, Options{ArchiveRoot: root}, body, countingSync)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if got := syncs.Load(); got != 3 {
		t.Errorf("fsyncs = %d, want 3 (one per distinct day file, FR-008)", got)
	}

	// The same batch re-sent lands nothing new: zero further fsyncs
	// (FR-008's all-duplicate clause).
	status, _ = postBatchConfigure(t, Options{ArchiveRoot: root}, body, countingSync)
	if status != http.StatusOK {
		t.Fatalf("re-POST status = %d, want 200", status)
	}
	if got := syncs.Load(); got != 3 {
		t.Errorf("fsyncs after replay = %d, want still 3 (all-duplicate batch syncs nothing)", got)
	}
}

// TestHandleBatch_FR008OneFsyncForSameFileRecords pins FR-008's other
// clause: K records bound for one day file cost exactly one fsync, not K.
func TestHandleBatch_FR008OneFsyncForSameFileRecords(t *testing.T) {
	root := t.TempDir()
	// Same integer ts part, different fractions: same day file,
	// distinct content, distinct dedup keys.
	var wires []string
	for _, ts := range []string{"1712345678.000100", "1712345678.000200", "1712345678.000300"} {
		_, wire := validRecord(t, ts)
		wires = append(wires, string(wire))
	}
	body := "[" + strings.Join(wires, ",") + "]"

	var syncs atomic.Int64
	status, got := postBatchConfigure(t, Options{ArchiveRoot: root}, body, func(s *Server) {
		s.appender.syncFile = func(f *os.File) error {
			syncs.Add(1)
			return f.Sync()
		}
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	var resp IngestResponse
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("decode response %s: %v", got, err)
	}
	if resp.Accepted != 3 {
		t.Fatalf("counts = %+v, want accepted=3", resp)
	}
	if n := syncs.Load(); n != 1 {
		t.Errorf("fsyncs = %d, want 1 (one per day file regardless of record count, FR-008)", n)
	}
}

// TestHandleBatch_FR008ZeroFsyncForRejectedOnlyBatch pins FR-008's
// all-rejected clause: a batch whose every element fails validation
// never reaches the write path, so no day file is opened or synced.
func TestHandleBatch_FR008ZeroFsyncForRejectedOnlyBatch(t *testing.T) {
	root := t.TempDir()
	var syncs atomic.Int64
	status, got := postBatchConfigure(t, Options{ArchiveRoot: root}, `["not-an-object", 42, null]`, func(s *Server) {
		s.appender.syncFile = func(f *os.File) error {
			syncs.Add(1)
			return f.Sync()
		}
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	var resp IngestResponse
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("decode response %s: %v", got, err)
	}
	if resp.Rejected != 3 {
		t.Fatalf("counts = %+v, want rejected=3", resp)
	}
	if n := syncs.Load(); n != 0 {
		t.Errorf("fsyncs = %d, want 0 (rejected-only batch writes and syncs nothing, FR-008)", n)
	}
}

// TestHandleBatch_CountersSkipEmptyAndFullyRejectedBatches pins the
// counters' current behavior: the increments live inside the
// len(groups) > 0 guard in handleBatch, so an empty array or a batch
// whose every element is rejected answers 200 without touching the
// batches/accepted/rejected totals. Moving the increments to the
// request-observation boundary is tracked in a follow-up issue (PR #61
// review comment on handler.go:203); this test makes the current
// contract explicit so that change is a deliberate, visible flip.
func TestHandleBatch_CountersSkipEmptyAndFullyRejectedBatches(t *testing.T) {
	root := t.TempDir()

	var srv *Server
	capture := func(s *Server) { srv = s }

	status, _ := postBatchConfigure(t, Options{ArchiveRoot: root}, `[]`, capture)
	if status != http.StatusOK {
		t.Fatalf("empty batch status = %d, want 200", status)
	}
	if got := srv.counters.batches.Load(); got != 0 {
		t.Errorf("batches after empty = %d, want 0 (pinned current behavior)", got)
	}
	if got := srv.counters.accepted.Load(); got != 0 {
		t.Errorf("accepted after empty = %d, want 0", got)
	}
	if got := srv.counters.rejected.Load(); got != 0 {
		t.Errorf("rejected after empty = %d, want 0", got)
	}

	status, _ = postBatchConfigure(t, Options{ArchiveRoot: root}, `[42]`, capture)
	if status != http.StatusOK {
		t.Fatalf("rejected-only batch status = %d, want 200", status)
	}
	if got := srv.counters.batches.Load(); got != 0 {
		t.Errorf("batches after rejected-only = %d, want 0 (rejected-only batch never reaches the counter)", got)
	}
	if got := srv.counters.accepted.Load(); got != 0 {
		t.Errorf("accepted after rejected-only = %d, want 0", got)
	}
	if got := srv.counters.rejected.Load(); got != 0 {
		t.Errorf("rejected after rejected-only = %d, want 0", got)
	}

	// A mixed batch moves the counters, proving the zero readings above
	// are the skip contract, not a broken observation.
	_, wire := validRecord(t, "1712345678.000100")
	body := "[" + string(wire) + ",42]"
	status, _ = postBatchConfigure(t, Options{ArchiveRoot: root}, body, capture)
	if status != http.StatusOK {
		t.Fatalf("mixed batch status = %d, want 200", status)
	}
	if got := srv.counters.batches.Load(); got != 1 {
		t.Errorf("batches after mixed = %d, want 1", got)
	}
	if got := srv.counters.accepted.Load(); got != 1 {
		t.Errorf("accepted after mixed = %d, want 1", got)
	}
	if got := srv.counters.rejected.Load(); got != 1 {
		t.Errorf("rejected after mixed = %d, want 1", got)
	}
	if got := srv.counters.duplicate.Load(); got != 0 {
		t.Errorf("duplicate after mixed = %d, want 0", got)
	}
}
