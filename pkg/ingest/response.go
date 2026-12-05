package ingest

import (
	"encoding/json"
	"fmt"
)

// IngestResponse is the JSON body of POST /ingest for a well-formed
// envelope (data-model.md §2, FR-011): the accepted, duplicate, and
// rejected counts for the batch, whose sum always equals the request
// array length, plus one error entry per rejected or duplicate record.
// A well-formed array always produces an IngestResponse — even a fully
// rejected or fully duplicate batch returns HTTP 200 with these counts,
// because partial success is not an HTTP error.
type IngestResponse struct {
	// Accepted is the number of records appended and fsync'd.
	Accepted int `json:"accepted"`

	// Duplicate is the number of records skipped as duplicates of an
	// already-stored dedup key, on disk or within the batch (FR-010).
	Duplicate int `json:"duplicate"`

	// Rejected is the number of records rejected by validation, the
	// classifier guard, or path derivation.
	Rejected int `json:"rejected"`

	// Errors holds one entry per rejected or duplicate record, indexed by
	// array position; accepted records have no entry. It serializes as
	// [] (never null) when empty — MarshalJSON enforces that invariant.
	Errors []RecordError `json:"errors"`
}

// RecordError describes the outcome of one rejected or duplicate record
// (data-model.md §2). Reason strings carry only array indices, schema
// JSON Pointers, error codes, and dedup-key components — never record
// content (FR-014).
type RecordError struct {
	// Index is the record's position in the POST array.
	Index int `json:"index"`

	// Reason is the human-readable cause of the outcome; for guard
	// rejections it is the classifier guard reason.
	Reason string `json:"reason"`

	// Code classifies the outcome: a duplicate may omit it or carry
	// CodeDuplicate, a rejection carries its classification code. It is
	// omitted from the wire when empty.
	Code string `json:"code,omitempty"`
}

// Record outcome codes carried by RecordError.Code (data-model.md §2).
const (
	// CodeDuplicate marks a record counted as a duplicate of an
	// already-stored dedup key, on disk or within the batch (FR-010).
	CodeDuplicate = "duplicate"

	// CodeValidation marks a record rejected by rawrecord.ValidateBytes
	// (FR-003).
	CodeValidation = "validation"

	// CodeClassifierGuard marks an unredacted record rejected for missing
	// classifier proof (FR-004).
	CodeClassifierGuard = "classifier_guard"

	// CodeInvalidID marks a record whose team or conversation identifier
	// failed path derivation (FR-005).
	CodeInvalidID = "invalid_id"

	// CodePathSymlink marks a record rejected by the symlink defense
	// (data-model.md §6, SC-007): an existing component of its derived
	// write path is a symlink, and the archive is never written through
	// one.
	CodePathSymlink = "path_symlink"

	// CodePathNotDir marks a record rejected because an existing
	// component of its derived write path is the wrong kind — a
	// non-directory where the tree needs a directory, or a non-regular
	// file where the archive needs a day file.
	CodePathNotDir = "path_not_dir"
)

// EnvelopeError is the JSON body of the HTTP-level ingest failures that
// never produce an IngestResponse (data-model.md §2): 400 for a
// malformed envelope, 413 for an oversized body, and 500 for a
// durable-write failure. Unlike IngestResponse it carries no accepted,
// duplicate, or rejected counts — a 500 MUST NOT claim acceptance for
// records that were not fsync'd.
type EnvelopeError struct {
	// Error is the human-readable, HTTP-level failure description.
	Error string `json:"error"`

	// Files reports per-file durable progress on a 500 response so the
	// collector can reconcile partial persistence; each entry's Durable
	// counts this request's records fsync'd in that file, not the file's
	// total lines. It is omitted from 400 and 413 bodies, which fail
	// before any file is touched.
	Files []FileProgress `json:"files,omitempty"`
}

// FileProgress reports one day file's durable progress in a 500
// EnvelopeError (data-model.md §2).
type FileProgress struct {
	// File is the archive-relative day-file path, for example
	// raw/T123/C456/2026/12/04.jsonl.
	File string `json:"file"`

	// Durable is the number of this request's records fsync'd in File.
	Durable int `json:"durable"`
}

// MarshalJSON implements json.Marshaler for IngestResponse, guaranteeing
// the wire invariant of data-model.md §2: Errors serializes as [], never
// null, when no record was rejected or counted duplicate — encoding/json
// emits null for a nil slice, which the collector contract forbids.
// Normalization happens on a shallow copy of the response, so marshaling
// never mutates the receiver and is safe for concurrent use.
//
// UnmarshalJSON is deliberately not implemented: encoding/json decodes
// every key symmetrically ([] decodes to an empty slice), and the
// []-never-null rule is a writer-side contract.
func (r IngestResponse) MarshalJSON() ([]byte, error) {
	// The alias type has IngestResponse's fields but not its MarshalJSON
	// method, so json.Marshal uses the default struct encoding instead of
	// recursing into this method (the same pattern as
	// rawrecord.MessageRecord).
	type ingestResponse IngestResponse

	normalized := ingestResponse(r)
	if normalized.Errors == nil {
		normalized.Errors = []RecordError{}
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("ingest: marshal ingest response: %w", err)
	}
	return data, nil
}
