package ingest

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// failingReader simulates a request body that dies mid-read — a client
// disconnecting or truncating the body (spec edge case) — so the parse
// fails inside the body read, not in the JSON decoder.
type failingReader struct{}

// Read implements io.Reader by always failing.
func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestParseEnvelope_ValidBodies(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		maxBytes    int64
		wantRecords []string // exact raw bytes of each element, in order
	}{
		{
			name:     "multi element array with object and non-object elements",
			body:     `[{"team_id":"T123","ts":"1701388800.000100"},42,"str",null]`,
			maxBytes: 1024,
			wantRecords: []string{
				`{"team_id":"T123","ts":"1701388800.000100"}`,
				`42`,
				`"str"`,
				`null`,
			},
		},
		{
			name:        "empty array returns a non-nil empty slice",
			body:        `[]`,
			maxBytes:    1024,
			wantRecords: []string{},
		},
		{
			name:        "whitespace around the array is not trailing data",
			body:        "  [1, 2]\n",
			maxBytes:    1024,
			wantRecords: []string{`1`, `2`},
		},
		{
			// None of these values is representable in float64; any
			// conversion through float64 would change the element bytes.
			name:     "large numeric literals survive as raw bytes",
			body:     `[{"ts":123456789012345678901234567890.09876543210987654321},9007199254740993,1.0000000000000000005]`,
			maxBytes: 1024,
			wantRecords: []string{
				`{"ts":123456789012345678901234567890.09876543210987654321}`,
				`9007199254740993`,
				`1.0000000000000000005`,
			},
		},
		{
			name:        "body exactly at the byte limit is accepted",
			body:        `[1,2,3]`, // 7 bytes
			maxBytes:    7,
			wantRecords: []string{`1`, `2`, `3`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records, failure := parseEnvelope(strings.NewReader(tt.body), tt.maxBytes)
			if failure != nil {
				t.Fatalf("parseEnvelope(%q, %d) failed with %d %q, want a parsed envelope", tt.body, tt.maxBytes, failure.status, failure.Error)
			}
			if records == nil {
				t.Fatalf("parseEnvelope(%q, %d) returned a nil slice, want non-nil", tt.body, tt.maxBytes)
			}
			if len(records) != len(tt.wantRecords) {
				t.Fatalf("parseEnvelope(%q, %d) returned %d records, want %d", tt.body, tt.maxBytes, len(records), len(tt.wantRecords))
			}
			for i, want := range tt.wantRecords {
				if got := string(records[i]); got != want {
					t.Errorf("record[%d] = %s, want exact bytes %s", i, got, want)
				}
			}
		})
	}
}

func TestParseEnvelope_RejectsInvalidBodies(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		maxBytes    int64
		wantStatus  int
		wantError   string // exact wire message, or its prefix when prefixMatch
		prefixMatch bool   // true when the suffix is stdlib detail the contract leaves open
	}{
		{
			name:       "object body",
			body:       `{}`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid envelope: expected JSON array",
		},
		{
			name:       "number body",
			body:       `42`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid envelope: expected JSON array",
		},
		{
			name:       "string body",
			body:       `"str"`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid envelope: expected JSON array",
		},
		{
			name:       "boolean body",
			body:       `true`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid envelope: expected JSON array",
		},
		{
			name:       "null body",
			body:       `null`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid envelope: expected JSON array",
		},
		{
			name:       "trailing second value",
			body:       `[][]`,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid JSON: trailing data after JSON value",
		},
		{
			name:        "trailing garbage",
			body:        `[] x`,
			maxBytes:    1024,
			wantStatus:  http.StatusBadRequest,
			wantError:   "invalid JSON: ",
			prefixMatch: true,
		},
		{
			name:        "unterminated array",
			body:        `[1,`,
			maxBytes:    1024,
			wantStatus:  http.StatusBadRequest,
			wantError:   "invalid JSON: ",
			prefixMatch: true,
		},
		{
			name:       "empty body",
			body:       ``,
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "empty request body",
		},
		{
			name:       "whitespace only body",
			body:       " \t\n ",
			maxBytes:   1024,
			wantStatus: http.StatusBadRequest,
			wantError:  "empty request body",
		},
		{
			name:       "oversized body",
			body:       strings.Repeat("x", 65),
			maxBytes:   64,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantError:  "request body too large: limit 64 bytes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records, failure := parseEnvelope(strings.NewReader(tt.body), tt.maxBytes)
			if failure == nil {
				t.Fatalf("parseEnvelope(%q, %d) succeeded with %v, want rejection", tt.body, tt.maxBytes, records)
			}
			if records != nil {
				t.Errorf("parseEnvelope(%q, %d) returned records alongside a failure, want nil", tt.body, tt.maxBytes)
			}
			if failure.status != tt.wantStatus {
				t.Errorf("parseEnvelope(%q, %d) status = %d, want %d", tt.body, tt.maxBytes, failure.status, tt.wantStatus)
			}
			if tt.prefixMatch {
				if !strings.HasPrefix(failure.Error, tt.wantError) || failure.Error == tt.wantError {
					t.Errorf("parseEnvelope(%q, %d) message = %q, want prefix %q plus non-empty detail", tt.body, tt.maxBytes, failure.Error, tt.wantError)
				}
			} else if failure.Error != tt.wantError {
				t.Errorf("parseEnvelope(%q, %d) message = %q, want %q", tt.body, tt.maxBytes, failure.Error, tt.wantError)
			}
		})
	}
}

func TestParseEnvelope_BodyReadErrorIsInvalidJSON(t *testing.T) {
	records, failure := parseEnvelope(failingReader{}, 1024)
	if failure == nil {
		t.Fatal("parseEnvelope(failing body) succeeded, want an invalid-JSON rejection")
	}
	if records != nil {
		t.Error("parseEnvelope(failing body) returned records alongside a failure, want nil")
	}
	if failure.status != http.StatusBadRequest {
		t.Errorf("failure status = %d, want %d", failure.status, http.StatusBadRequest)
	}
	if !strings.HasPrefix(failure.Error, "invalid JSON: ") || failure.Error == "invalid JSON: " {
		t.Errorf("failure message = %q, want the invalid JSON prefix plus read-error detail", failure.Error)
	}
}

func TestHandleBatch_ReportsEnvelopeFailures(t *testing.T) {
	// The batch handler parses the envelope before processing, so
	// malformed and oversized bodies get their contracted 400/413
	// responses. The well-formed-envelope path (200 with counts) is
	// covered by handler_test.go.
	ts := startTestServer(t, Options{MaxRequestBytes: 64}, nil)

	t.Run("non-array body returns 400", func(t *testing.T) {
		resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("POST /ingest: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST /ingest status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /ingest body: %v", err)
		}
		if got, want := strings.TrimSpace(string(body)), `{"error":"invalid envelope: expected JSON array"}`; got != want {
			t.Errorf("POST /ingest body = %s, want %s", got, want)
		}
	})

	t.Run("oversized body returns 413", func(t *testing.T) {
		resp, err := ts.client.Post("http://"+ts.addr+"/ingest", "application/json", strings.NewReader(strings.Repeat("x", 65)))
		if err != nil {
			t.Fatalf("POST /ingest: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("POST /ingest status = %d, want %d", resp.StatusCode, http.StatusRequestEntityTooLarge)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /ingest body: %v", err)
		}
		if got, want := strings.TrimSpace(string(body)), `{"error":"request body too large: limit 64 bytes"}`; got != want {
			t.Errorf("POST /ingest body = %s, want %s", got, want)
		}
	})
}
