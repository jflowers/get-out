package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// handleBatch is the POST /ingest batch handler (FR-002 through FR-012):
// it parses the envelope, validates each element as a raw record, guards
// unredacted records for classifier proof, derives each record's day-file
// path, and appends the new ones durably under their per-file locks.
//
// The handler's per-record order is the ingest-api.md contract order:
// envelope parse → schema validation (ValidateBytes) → classifier guard
// (FR-004) → path derivation (RecordPath) → per-record symlink defense
// → dedup-checked durable append (FR-010) → counts. A well-formed
// envelope always answers 200 with an IngestResponse whose
// accepted+duplicate+rejected counts sum to the array length —
// per-record problems are rejections, not HTTP errors (data-model.md
// §2). HTTP-level failures answer an EnvelopeError: 400/413 from the
// envelope parse, 500 when a durable write fails, with the files[]
// durable progress the collector reconciles against.
//
// Record content is untrusted data (FR-014): nothing derived from a
// record's fields reaches a shell, a template, or a path join — paths
// come from rawrecord.RecordPath's validated derivation — and no error
// reason, log line, or response field embeds record content. Reasons
// carry array indices, schema JSON Pointers, codes, and dedup-key
// components only.
func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	elements, failure := parseEnvelope(r.Body, s.opts.MaxRequestBytes)
	if failure != nil {
		s.writeJSON(w, failure.status, failure.EnvelopeError)
		return
	}

	resp := IngestResponse{Errors: []RecordError{}}
	// groups holds the request's accepted-path candidates by day file
	// (FR-008: one open and one fsync per file), each carrying its array
	// index and dedup key so the append path can decide
	// accepted-versus-duplicate inside the file's lock (FR-010, T018).
	groups := make(map[string][]recordCandidate)

	for i, element := range elements {
		if !isObjectElement(element) {
			// A non-object element — number, string, boolean, null — is
			// a per-record rejection, not an envelope error: the array
			// was well-formed, this element just is not a record (spec
			// edge case, data-model.md §1).
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: expected a JSON object, got a %s", i, elementKind(element)),
				Code:   CodeValidation,
			})
			continue
		}

		if err := rawrecord.ValidateBytes(element); err != nil {
			// The validation error names the failing field by schema
			// JSON Pointer and carries no content (FR-014).
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: %v", i, err),
				Code:   CodeValidation,
			})
			continue
		}

		var rec rawrecord.MessageRecord
		if err := json.Unmarshal(element, &rec); err != nil {
			// Unreachable for bytes that just passed ValidateBytes; the
			// branch exists so the loop has no unchecked error path.
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: decode record: %v", i, err),
				Code:   CodeValidation,
			})
			continue
		}

		// Unfiltered-collector guard (FR-004, US3): an unredacted
		// record must prove classification before any path is derived
		// or write attempted — the guard runs after schema validation
		// and before RecordPath, exactly the ingest-api.md step order.
		if err := checkClassifierGuard(&rec); err != nil {
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: %v", i, err),
				Code:   CodeClassifierGuard,
			})
			continue
		}

		rel, line, err := s.appender.resolveRecord(&rec, element)
		switch {
		case errors.Is(err, rawrecord.ErrInvalidID):
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: %v", i, err),
				Code:   CodeInvalidID,
			})
			continue
		case err != nil:
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: %v", i, err),
				Code:   CodeValidation,
			})
			continue
		}

		// Symlink defense per record (data-model.md §6, ingest-api.md
		// step 3): an existing component of the derived write path that
		// is a symlink or the wrong kind rejects the record — a 200 with
		// a path code, not a 500 — before anything is batched for
		// writing. appendFile repeats the walk under the file lock as
		// the second line of defense against the check-to-open race.
		if err := s.appender.checkPath(rel); err != nil {
			code := CodeValidation
			switch {
			case errors.Is(err, errPathSymlink):
				code = CodePathSymlink
			case errors.Is(err, errPathNotDir):
				code = CodePathNotDir
			}
			resp.Rejected++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  i,
				Reason: fmt.Sprintf("element %d: %v", i, err),
				Code:   code,
			})
			continue
		}

		// Phase 3's unconditional accept is gone: the record becomes a
		// candidate whose accepted-or-duplicate outcome the append path
		// decides against the file's stored keys and this batch's
		// earlier keys (FR-010, US2), all inside the file's lock.
		resp.Accepted++ // provisional; reconciled with outcomes below
		groups[rel] = append(groups[rel], recordCandidate{
			index: i,
			line:  line,
			key:   rawrecord.DedupKey(&rec),
		})
	}

	if len(groups) > 0 {
		outcomes, durable, err := s.appender.appendBatchDedup(r.Context(), groups)
		if err != nil {
			// A durable-write failure answers 500 with per-file durable
			// progress and no accepted counts (data-model.md §2): files
			// already fsync'd keep their records — an append-only store
			// never rolls back — and the collector's safe response is a
			// blind re-POST, where dedup drops the already-durable
			// records (FR-010).
			s.errLogger.Error("durable write failure", "error", err)
			files := make([]FileProgress, 0, len(durable))
			for file, count := range durable {
				files = append(files, FileProgress{File: file, Durable: count})
			}
			s.writeJSON(w, http.StatusInternalServerError, EnvelopeError{
				Error: fmt.Sprintf("durable write failure: %v", err),
				Files: files,
			})
			return
		}
		// Reconcile the provisional accepts with the dedup decisions:
		// every duplicate loses its accepted count and gains an error
		// entry (data-model.md §2 keeps accepted+duplicate+rejected
		// equal to the array length).
		for index, outcome := range outcomes {
			if outcome != outcomeDuplicate {
				continue
			}
			resp.Accepted--
			resp.Duplicate++
			resp.Errors = append(resp.Errors, RecordError{
				Index:  index,
				Reason: fmt.Sprintf("element %d: duplicate record", index),
				Code:   CodeDuplicate,
			})
		}
		// Error entries are indexed by array position; sorting restores
		// request order after the per-file grouping collected them out
		// of sequence.
		sort.Slice(resp.Errors, func(i, j int) bool {
			return resp.Errors[i].Index < resp.Errors[j].Index
		})

		// Aggregate counters for the optional metrics exposition
		// (FR-018): counts only, never content.
		s.counters.batches.Add(1)
		s.counters.accepted.Add(int64(resp.Accepted))
		s.counters.duplicate.Add(int64(resp.Duplicate))
		s.counters.rejected.Add(int64(resp.Rejected))
	}

	s.writeJSON(w, http.StatusOK, resp)
	// The build hook fires after the response is written, so a slow
	// callback can never delay the collector's acknowledgement.
	s.notifyOnBatch(resp)
}

// isObjectElement reports whether a raw envelope element is a JSON
// object: the first non-whitespace byte of an object is '{'. Elements
// were split by the envelope parser, so each holds exactly one JSON
// value.
func isObjectElement(element json.RawMessage) bool {
	for _, b := range element {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

// elementKind names a non-object element's JSON kind for its rejection
// reason — a kind name, not element content (FR-014).
func elementKind(element json.RawMessage) string {
	for _, b := range element {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '"':
			return "string"
		case 't', 'f':
			return "boolean"
		case 'n':
			return "null"
		default:
			return "number"
		}
	}
	return "empty"
}
