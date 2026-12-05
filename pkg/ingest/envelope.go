package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// envelopeFailure pairs the EnvelopeError wire body of a rejected
// POST /ingest envelope with the HTTP status the server writes it with:
// 400 for a malformed envelope, 413 for an oversized body (data-model.md
// §2). EnvelopeError is the body-only wire contract shared by every
// envelope-error site — the Phase 3 durable-write path also constructs
// it, with a 500 — so the status rides beside the body here rather than
// living as a new field on the response type. Embedding keeps the
// marshaled body byte-identical to the data-model contract, and
// encoding/json ignores the unexported status field.
type envelopeFailure struct {
	EnvelopeError
	status int
}

// parseEnvelope reads and strictly validates one POST /ingest request
// body (FR-002, FR-013, data-model.md §1): the body must be at most
// maxBytes bytes, must hold exactly one JSON value, and that value must
// be an array. On success it returns the array's elements as raw JSON
// bytes in request order — a non-nil slice, empty for []. Element
// contents are deliberately not inspected here: per-record validation,
// guarding, and dedup are the Phase 3 batch handler's job (T010), so a
// non-object element is a well-formed envelope element as far as this
// helper is concerned. On failure it returns an *envelopeFailure
// carrying the contracted wire body and status:
//
//   - a body over maxBytes bytes: 413, "request body too large: limit <N> bytes"
//   - no JSON value at all: 400, "empty request body"
//   - a top-level value that is not an array: 400, "invalid envelope: expected JSON array"
//   - invalid JSON, or a second JSON value after the array: 400, "invalid JSON: ..."
//
// maxBytes MUST be positive; the server layer normalizes
// Options.MaxRequestBytes before any handler runs. The bound is the
// io.LimitReader equivalent of http.MaxBytesReader — this helper is not
// tied to an http.ResponseWriter — implemented by reading at most
// maxBytes+1 bytes: one byte over the limit proves the body is too
// large by count alone, before any JSON decoding (FR-013), and the
// allocation is itself bounded by the limit.
func parseEnvelope(body io.Reader, maxBytes int64) ([]json.RawMessage, *envelopeFailure) {
	data, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		// A body that fails mid-read — a client disconnecting or
		// sending a truncated request — is an invalid body, not a
		// server failure: 400, nothing written (spec edge case).
		return nil, invalidJSONFailure(fmt.Errorf("read request body: %w", err))
	}
	if int64(len(data)) > maxBytes {
		return nil, tooLargeFailure(maxBytes)
	}
	if len(data) == 0 {
		return nil, emptyBodyFailure()
	}

	// FR-002: exactly one JSON value of array type. UseNumber is
	// defense in depth: elements are captured as json.RawMessage — raw
	// bytes that never round-trip through float64 — and UseNumber
	// additionally keeps any decode into interface{} lossless for large
	// ts values (research.md §4).
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var envelope []json.RawMessage
	if err := dec.Decode(&envelope); err != nil {
		// io.EOF means the body held no JSON value at all; zero bytes is
		// caught above, so this is a whitespace-only body.
		if errors.Is(err, io.EOF) {
			return nil, emptyBodyFailure()
		}
		// A type error means the top-level value was valid JSON but not
		// an array; any other error is a JSON syntax error.
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, nonArrayFailure()
		}
		return nil, invalidJSONFailure(err)
	}
	// JSON null is the one value that decodes into a slice without an
	// error — it leaves the slice nil — and it is a non-array top-level
	// value (FR-002), not an empty batch.
	if envelope == nil {
		return nil, nonArrayFailure()
	}

	// FR-002: trailing data after the array is rejected. A second
	// decode must find nothing but whitespace (io.EOF); decoding
	// another value or hitting a syntax error means the body holds more
	// than one JSON value.
	var trailing any
	switch err := dec.Decode(&trailing); {
	case errors.Is(err, io.EOF):
		// Exactly one JSON value — the envelope is well formed.
	case err == nil:
		return nil, trailingDataFailure()
	default:
		return nil, invalidJSONFailure(err)
	}

	return envelope, nil
}

// tooLargeFailure returns the 413 envelope failure for a body over the
// request limit (FR-013, data-model.md §2). The message names the byte
// limit — a configuration value, never record content (FR-014).
func tooLargeFailure(maxBytes int64) *envelopeFailure {
	return &envelopeFailure{
		EnvelopeError: EnvelopeError{
			Error: fmt.Sprintf("request body too large: limit %d bytes", maxBytes),
		},
		status: http.StatusRequestEntityTooLarge,
	}
}

// emptyBodyFailure returns the 400 envelope failure for a body carrying
// no JSON value at all — zero bytes, or whitespace only (data-model.md
// §1 empty-body case). There is no envelope, so the message reports the
// emptiness alone.
func emptyBodyFailure() *envelopeFailure {
	return &envelopeFailure{
		EnvelopeError: EnvelopeError{Error: "empty request body"},
		status:        http.StatusBadRequest,
	}
}

// nonArrayFailure returns the 400 envelope failure for a top-level
// value that is not a JSON array — an object, number, string, boolean,
// or null (FR-002, research.md §4).
func nonArrayFailure() *envelopeFailure {
	return &envelopeFailure{
		EnvelopeError: EnvelopeError{Error: "invalid envelope: expected JSON array"},
		status:        http.StatusBadRequest,
	}
}

// trailingDataFailure returns the 400 envelope failure for a second
// JSON value after the array: FR-002 contracts exactly one JSON value
// per body, so a well-formed array followed by more input is rejected
// whole rather than parsed partially.
func trailingDataFailure() *envelopeFailure {
	return &envelopeFailure{
		EnvelopeError: EnvelopeError{Error: "invalid JSON: trailing data after JSON value"},
		status:        http.StatusBadRequest,
	}
}

// invalidJSONFailure returns the 400 envelope failure for a body that
// is not valid JSON (research.md §4); err supplies the "..." of the
// contracted "invalid JSON: ..." message. Decoder syntax errors carry
// positions and at most the single offending character, never record
// content (FR-014).
func invalidJSONFailure(err error) *envelopeFailure {
	return &envelopeFailure{
		EnvelopeError: EnvelopeError{Error: fmt.Sprintf("invalid JSON: %v", err)},
		status:        http.StatusBadRequest,
	}
}
