package ingest

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// postBatch posts body to a fresh test server's /ingest and returns the
// status and trimmed body.
func postBatch(t *testing.T, opts Options, body string) (int, string) {
	t.Helper()
	ts := startTestServer(t, opts, nil)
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

func TestHandleBatch_MixedBatchCountsAndCodes(t *testing.T) {
	root := t.TempDir()
	_, validWire := validRecord(t, "1712345678.000100")

	// A record that fails schema validation: an object with an unknown
	// key (the schema forbids additional properties).
	invalidWire := strings.Replace(string(validWire), `{"schema_version"`,
		`{"schema_version"`, 1)
	invalidWire = strings.Replace(invalidWire, `"ts":"1712345678.000100"`,
		`"ts":"1712345678.000100","extra":"x"`, 1)

	body := "[" + string(validWire) + ",42," + invalidWire + `,"str",null,true]`
	status, got := postBatch(t, Options{ArchiveRoot: root}, body)

	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}

	// Structural assertions rather than a golden string: validation
	// reason text comes from the schema library and is multi-line; the
	// contract pins counts, codes, and that reasons carry no content.
	var resp IngestResponse
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("decode response %s: %v", got, err)
	}
	if resp.Accepted != 1 || resp.Duplicate != 0 || resp.Rejected != 5 {
		t.Fatalf("counts = %+v, want accepted=1 duplicate=0 rejected=5", resp)
	}
	if len(resp.Errors) != 5 {
		t.Fatalf("errors = %+v, want 5 entries", resp.Errors)
	}
	wantCodes := []string{CodeValidation, CodeValidation, CodeValidation, CodeValidation, CodeValidation}
	for i, e := range resp.Errors {
		if e.Index != i+1 {
			t.Errorf("errors[%d].index = %d, want %d", i, e.Index, i+1)
		}
		if e.Code != wantCodes[i] {
			t.Errorf("errors[%d].code = %q, want %q", i, e.Code, wantCodes[i])
		}
	}
	if !strings.Contains(resp.Errors[1].Reason, "additional properties") {
		t.Errorf("element 2 reason = %q, want the schema's additional-properties message", resp.Errors[1].Reason)
	}
	for _, e := range resp.Errors {
		if strings.Contains(e.Reason, string(validWire)) {
			t.Errorf("reason embeds record content (FR-014): %q", e.Reason)
		}
	}

	// Only the valid record reached the archive, as one line.
	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if string(data) != string(validWire)+"\n" {
		t.Errorf("day file = %q, want the accepted record as one line", data)
	}
}

func TestHandleBatch_EmptyArrayIsZeroCounts(t *testing.T) {
	root := t.TempDir()
	status, got := postBatch(t, Options{ArchiveRoot: root}, `[]`)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if got != `{"accepted":0,"duplicate":0,"rejected":0,"errors":[]}` {
		t.Errorf("body = %s, want zero counts with empty errors array", got)
	}
}

func TestHandleBatch_SymlinkEscapeRejectedPerRecord(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "escape.jsonl")
	if err := os.WriteFile(target, []byte("outside\n"), 0o600); err != nil {
		t.Fatalf("plant target: %v", err)
	}
	// Plant the symlink on the derived path's day file.
	dayFile := filepath.Join(root, "raw", "T06DDJ2UH2M", "C06DDJ2UH2M", "2024", "04", "05.jsonl")
	if err := os.MkdirAll(filepath.Dir(dayFile), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(target, dayFile); err != nil {
		t.Fatalf("plant symlink: %v", err)
	}

	_, wire := validRecord(t, "1712345678.000100")
	status, got := postBatch(t, Options{ArchiveRoot: root}, "["+string(wire)+"]")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (per-record rejection, not 500)", status)
	}

	var resp IngestResponse
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("decode response %s: %v", got, err)
	}
	if resp.Accepted != 0 || resp.Rejected != 1 || len(resp.Errors) != 1 {
		t.Fatalf("counts = %+v, want accepted=0 rejected=1", resp)
	}
	if resp.Errors[0].Code != CodePathSymlink {
		t.Errorf("error code = %q, want %q", resp.Errors[0].Code, CodePathSymlink)
	}

	// No bytes were written through the symlink and nothing else was
	// created under the root (SC-007).
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "outside\n" {
		t.Errorf("bytes written through symlink: %q", data)
	}
	assertOnlyRawTree(t, root)
}

// assertOnlyRawTree walks root and fails unless every entry sits under a
// raw/ subtree — the archive layout invariant a rejected record must not
// disturb (T025's "no new entry outside raw/").
func assertOnlyRawTree(t *testing.T, root string) {
	t.Helper()
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." || rel == "raw" {
			return nil
		}
		if !strings.HasPrefix(filepath.ToSlash(rel), "raw/") {
			t.Errorf("archive root holds an entry outside raw/: %s", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk archive root: %v", err)
	}
}

func TestHandleBatch_ReplayIsIdempotent(t *testing.T) {
	// FR-010 / US2: replaying the same batch writes nothing the second
	// time — accepted:1 then duplicate:1, and the day file holds exactly
	// one line (issue #24 acceptance: "Replaying the same batch twice
	// writes nothing the second time").
	root := t.TempDir()
	_, wire := validRecord(t, "1712345678.000100")
	body := "[" + string(wire) + "]"

	status, got := postBatch(t, Options{ArchiveRoot: root}, body)
	if status != http.StatusOK {
		t.Fatalf("first POST status = %d, want 200", status)
	}
	if got != `{"accepted":1,"duplicate":0,"rejected":0,"errors":[]}` {
		t.Errorf("first POST body = %s, want accepted=1", got)
	}

	status, got = postBatch(t, Options{ArchiveRoot: root}, body)
	if status != http.StatusOK {
		t.Fatalf("replay POST status = %d, want 200", status)
	}
	want := `{"accepted":0,"duplicate":1,"rejected":0,"errors":[{"index":0,"reason":"element 0: duplicate record","code":"duplicate"}]}`
	if got != want {
		t.Errorf("replay POST body =\n%s\nwant\n%s", got, want)
	}

	rel := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if want := string(wire) + "\n"; string(data) != want {
		t.Errorf("day file after replay = %q, want exactly one line", data)
	}
}
