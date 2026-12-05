package ingest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// postFixture POSTs one valid record for the given ts and returns the
// response's counts or the error. It reports failures through the
// returned error rather than t.Fatalf: the concurrency tests call it
// from non-test goroutines, where FailNow is a testing-package contract
// violation (it Goexits only the calling goroutine).
func postFixture(client *http.Client, base, ts string) (accepted, duplicate, rejected int, err error) {
	_, wire, err := validFixtureRecord(ts)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("build fixture record (%s): %w", ts, err)
	}
	resp, err := client.Post(base+"/ingest", "application/json",
		strings.NewReader("["+string(wire)+"]"))
	if err != nil {
		return 0, 0, 0, fmt.Errorf("POST /ingest (%s): %w", ts, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("read body (%s): %w", ts, err)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, 0, 0, fmt.Errorf("POST /ingest (%s) status = %d body = %s", ts, resp.StatusCode, body)
	}
	var counts IngestResponse
	if err := json.Unmarshal(body, &counts); err != nil {
		return 0, 0, 0, fmt.Errorf("decode response (%s): %w", ts, err)
	}
	return counts.Accepted, counts.Duplicate, counts.Rejected, nil
}

// TestConcurrent_SameFileParallelAppends is US4's acceptance 1 (T028,
// SC-003): twenty goroutines each POST one distinct valid record for the
// same day file; the file ends with exactly twenty lines — each intact
// and schema-valid, no interleaved bytes — and its size is the sum of
// the line lengths.
func TestConcurrent_SameFileParallelAppends(t *testing.T) {
	ts := startTestServer(t, Options{}, nil)
	base := "http://" + ts.addr

	const n = 20
	results := make([][3]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for g := 0; g < n; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start // release every POST at once onto the same file
			accepted, duplicate, rejected, err := postFixture(ts.client, base,
				fmt.Sprintf("1712345678.%06d", g+1))
			if err != nil {
				// t.Errorf, never t.Fatalf: this runs on a non-test
				// goroutine, where FailNow would Goexit only this
				// goroutine and skip the test's own reporting.
				t.Errorf("goroutine %d postFixture: %v", g, err)
				return
			}
			results[g] = [3]int{accepted, duplicate, rejected}
		}(g)
	}
	close(start)
	wg.Wait()

	for g, r := range results {
		if r[0] != 1 || r[1] != 0 || r[2] != 0 {
			t.Errorf("goroutine %d counts = accepted %d duplicate %d rejected %d, want 1/0/0", g, r[0], r[1], r[2])
		}
	}

	root := ts.srv.archiveRoot
	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != n {
		t.Fatalf("line count = %d, want %d", len(lines), n)
	}
	size := 0
	seen := make(map[string]bool, n)
	for i, line := range lines {
		if err := rawrecord.ValidateBytes([]byte(line)); err != nil {
			t.Errorf("line %d is not a valid record (torn or interleaved write): %v", i, err)
		}
		if seen[line] {
			t.Errorf("line %d duplicates an earlier line", i)
		}
		seen[line] = true
		size += len(line) + 1
	}
	if len(data) != size {
		t.Errorf("file size = %d, want sum of line lengths %d", len(data), size)
	}
}

// TestConcurrent_DisjointFilesDoNotBlock is US4's acceptance 2 (T029a,
// FR-009): concurrent POSTs to different day files — different team,
// different conversation, different day — all succeed; the per-file
// locks give disjoint files independent progress (no global lock), which
// the shared deadline asserts without pinning wall-clock timings.
func TestConcurrent_DisjointFilesDoNotBlock(t *testing.T) {
	ts := startTestServer(t, Options{}, nil)
	base := "http://" + ts.addr

	// Three disjoint targets: T123/C456 vs T999/C999 vs a different
	// day. The shared validRecord fixture pins team/conversation, so
	// the disjointness comes from ts-driven day buckets plus record
	// edits for the team/conversation variant — re-marshaled after the
	// edit, since the wire bytes carry the identifiers.
	recA, wireA := validRecord(t, "1712345678.000100") // 2024/04/05
	recB, _ := validRecord(t, "1712345678.000200")
	recB.TeamID = "T999AAAABBBB"
	recB.ConversationID = "C999AAAABBBB"
	wireB, err := json.Marshal(recB)
	if err != nil {
		t.Fatalf("marshal record B: %v", err)
	}
	recC, wireC := validRecord(t, "1735689600.000100") // 2025/01/01

	paths := map[string]string{}
	for name, rec := range map[string]*rawrecord.MessageRecord{"A": &recA, "B": &recB, "C": &recC} {
		rel, err := rawrecord.RecordPath(rec)
		if err != nil {
			t.Fatalf("RecordPath %s: %v", name, err)
		}
		paths[name] = rel
	}
	if paths["A"] == paths["B"] || paths["A"] == paths["C"] || paths["B"] == paths["C"] {
		t.Fatalf("fixtures unexpectedly share day files: %v", paths)
	}

	bodies := map[string]string{
		"A": "[" + string(wireA) + "]",
		"B": "[" + string(wireB) + "]",
		"C": "[" + string(wireC) + "]",
	}

	// All three POSTs run concurrently against one server; the deadline
	// is generous enough for CI noise while still failing on a global
	// lock that serializes them into separate slow rounds or on any
	// deadlock.
	done := make(chan string, len(bodies))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for name, body := range bodies {
		wg.Add(1)
		go func(name, body string) {
			defer wg.Done()
			<-start
			resp, err := ts.client.Post(base+"/ingest", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("POST %s: %v", name, err)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("POST %s status = %d, want 200", name, resp.StatusCode)
			}
			done <- name
		}(name, body)
	}
	close(start)

	deadline := time.After(5 * time.Second)
	for i := 0; i < len(bodies); i++ {
		select {
		case <-done:
		case <-deadline:
			t.Fatal("concurrent disjoint-file POSTs did not all complete within 5s (serialized or deadlocked)")
		}
	}
	wg.Wait()

	// Each disjoint day file holds exactly its own record.
	root := ts.srv.archiveRoot
	for name, rec := range map[string]*rawrecord.MessageRecord{"A": &recA, "B": &recB, "C": &recC} {
		rel, _ := rawrecord.RecordPath(rec)
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s day file: %v", name, err)
		}
		if n := strings.Count(string(data), "\n"); n != 1 {
			t.Errorf("%s day file holds %d lines, want 1", name, n)
		}
	}
}

// TestConcurrent_DedupRaceWritesOneLine is US4's acceptance 3 (T029b):
// two concurrent POSTs carrying the same dedup key race through the
// scan-check-append sequence; the per-file lock makes exactly one the
// winner — accepted:1 versus duplicate:1 — and the file holds one line.
func TestConcurrent_DedupRaceWritesOneLine(t *testing.T) {
	ts := startTestServer(t, Options{}, nil)
	base := "http://" + ts.addr
	_, wire := validRecord(t, "1712345678.000100")
	body := "[" + string(wire) + "]"

	start := make(chan struct{})
	results := make([][3]int, 2)
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			resp, err := ts.client.Post(base+"/ingest", "application/json", strings.NewReader(body))
			if err != nil {
				t.Errorf("POST %d: %v", g, err)
				return
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var counts IngestResponse
			if err := json.Unmarshal(data, &counts); err != nil {
				t.Errorf("decode response %d: %v", g, err)
				return
			}
			results[g] = [3]int{counts.Accepted, counts.Duplicate, counts.Rejected}
		}(g)
	}
	close(start)
	wg.Wait()

	// Exactly one winner: one accepted:1, one duplicate:1, no
	// rejections, and no torn second line.
	if results[0][0]+results[1][0] != 1 || results[0][1]+results[1][1] != 1 {
		t.Errorf("outcomes = %v, want one accepted and one duplicate", results)
	}
	if results[0][2] != 0 || results[1][2] != 0 {
		t.Errorf("outcomes = %v, want no rejections", results)
	}

	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	data, err := os.ReadFile(filepath.Join(ts.srv.archiveRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if want := string(wire) + "\n"; string(data) != want {
		t.Errorf("day file = %q, want exactly one line after the dedup race", data)
	}
}
