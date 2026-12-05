package push

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
	"unicode/utf8"
)

// Options configures a Pusher.
type Options struct {
	// IngestURL is the full URL to POST to, e.g. "http://127.0.0.1:8765/ingest".
	IngestURL string
	// Client is the HTTP client to use. If nil, http.DefaultClient is used.
	Client *http.Client
	// MaxRetries is the number of retries on 5xx or transport errors. Default 3.
	MaxRetries int
}

// Result is the parsed ingest response.
type Result struct {
	Accepted  int           `json:"accepted"`
	Duplicate int           `json:"duplicate"`
	Rejected  int           `json:"rejected"`
	Errors    []RecordError `json:"errors"`
}

// RecordError is a per-record error from the ingest response.
type RecordError struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// Pusher POSTs batches to the ingest receiver.
type Pusher struct {
	opts   Options
	client *http.Client
}

// New creates a Pusher from opts.
func New(opts Options) (*Pusher, error) {
	if opts.IngestURL == "" {
		return nil, fmt.Errorf("push: IngestURL is required")
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	retries := opts.MaxRetries
	if retries == 0 {
		retries = 3
	}
	return &Pusher{
		opts:   Options{IngestURL: opts.IngestURL, Client: client, MaxRetries: retries},
		client: client,
	}, nil
}

// PostBatch POSTs records as a bare JSON array to the ingest endpoint.
// It retries on 5xx and transport errors with linear backoff.
//
// M1 ack policy (FR-009, data-model §4): a 200 response acknowledges the
// batch only when no record was rejected and the reported counts account
// for exactly the batch (accepted+duplicate+rejected == len(records));
// server-counted duplicates are acks. Any rejection makes the whole
// batch a transport failure — there is no mixed accepted/rejected state
// within a batch — so PostBatch returns a zero Result and an error
// carrying the rejected count and the first rejection's index and
// reason; callers MUST NOT advance checkpoint state on error. A response
// whose counts do not account for the batch fails the batch the same
// way.
func (p *Pusher) PostBatch(ctx context.Context, records []json.RawMessage) (Result, error) {
	if len(records) == 0 {
		return Result{}, nil
	}
	body, err := json.Marshal(records)
	if err != nil {
		return Result{}, fmt.Errorf("push: marshaling batch: %w", err)
	}
	var lastErr error
	for attempt := 0; attempt <= p.opts.MaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Result{}, ctx.Err()
			case <-time.After(time.Duration(attempt) * 100 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.opts.IngestURL, bytes.NewReader(body))
		if err != nil {
			return Result{}, fmt.Errorf("push: creating request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := p.client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("push: POST %s: %w", p.opts.IngestURL, err)
			continue
		}
		if resp.StatusCode >= 500 {
			io.Copy(io.Discard, &io.LimitedReader{R: resp.Body, N: 1 << 20})
			resp.Body.Close()
			lastErr = fmt.Errorf("push: server error %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode == http.StatusRequestEntityTooLarge {
			io.Copy(io.Discard, &io.LimitedReader{R: resp.Body, N: 1 << 20})
			resp.Body.Close()
			return Result{}, fmt.Errorf("push: batch too large (413)")
		}
		if resp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return Result{}, fmt.Errorf("push: ingest rejected batch with %d: %s", resp.StatusCode, string(b))
		}
		// 200: parse the ack counts; validateAck enforces the M1 ack
		// policy (FR-009) before success is reported.
		respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if err != nil {
			return Result{}, fmt.Errorf("push: reading response: %w", err)
		}
		var result Result
		if err := json.Unmarshal(respBody, &result); err != nil {
			return Result{}, fmt.Errorf("push: parsing response: %w", err)
		}
		if err := validateAck(result, len(records)); err != nil {
			return Result{}, err
		}
		return result, nil
	}
	if lastErr != nil {
		return Result{}, lastErr
	}
	return Result{}, fmt.Errorf("push: POST failed after retries")
}

// maxReasonBytes bounds server-provided rejection reason text carried in
// error messages. FR-021 requires errors to carry identifiers and
// counts, never record content; the reason originates from our own
// ingest server, but the bound stays defensive against a misbehaving
// peer.
const maxReasonBytes = 256

// boundReason truncates reason to at most maxReasonBytes bytes without
// splitting a UTF-8 sequence, appending a truncation marker when it cuts.
func boundReason(reason string) string {
	if len(reason) <= maxReasonBytes {
		return reason
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(reason[cut]) {
		cut--
	}
	return reason[:cut] + "...[truncated]"
}

// validateAck enforces the M1 ack policy on a parsed 200 response
// (FR-009, data-model §4): the batch is acknowledged only when no record
// was rejected and the reported counts account for exactly the batch
// (accepted+duplicate+rejected == batchLen; duplicates are acks). It
// returns nil for a valid ack; otherwise it returns a "push:"-prefixed
// error — internal/cli classifies that prefix as a transport failure
// (exit 5) — and the caller must treat the whole batch as failed with no
// state advance.
func validateAck(result Result, batchLen int) error {
	if result.Rejected > 0 {
		detail := "no reason reported"
		if len(result.Errors) > 0 {
			first := result.Errors[0]
			detail = fmt.Sprintf("first rejection index %d: %s", first.Index, boundReason(first.Reason))
		}
		return fmt.Errorf("push: ingest rejected %d of %d records: %s", result.Rejected, batchLen, detail)
	}
	if accounted := result.Accepted + result.Duplicate + result.Rejected; accounted != batchLen {
		return fmt.Errorf("push: ingest response accounting mismatch: accepted %d + duplicate %d + rejected %d = %d, but batch has %d records",
			result.Accepted, result.Duplicate, result.Rejected, accounted, batchLen)
	}
	return nil
}
