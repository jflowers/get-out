package ingest

import (
	"encoding/json"
	"testing"
)

func TestMarshalIngestResponse_WireShape(t *testing.T) {
	tests := []struct {
		name string
		resp IngestResponse
		want string
	}{
		{
			name: "ZeroValueEmitsEmptyErrorsArray",
			resp: IngestResponse{},
			want: `{"accepted":0,"duplicate":0,"rejected":0,"errors":[]}`,
		},
		{
			name: "NilErrorsEmitsEmptyArray",
			resp: IngestResponse{Accepted: 2},
			want: `{"accepted":2,"duplicate":0,"rejected":0,"errors":[]}`,
		},
		{
			name: "EmptyNonNilErrorsSliceEmitsEmptyArray",
			resp: IngestResponse{Errors: []RecordError{}},
			want: `{"accepted":0,"duplicate":0,"rejected":0,"errors":[]}`,
		},
		{
			name: "MixedCountsCarryIndexedErrors",
			resp: IngestResponse{
				Accepted:  1,
				Duplicate: 1,
				Rejected:  1,
				Errors: []RecordError{
					{Index: 1, Reason: "duplicate record", Code: CodeDuplicate},
					{Index: 3, Reason: "rawrecord: validate: /schema_version: Must be 1", Code: CodeValidation},
				},
			},
			want: `{"accepted":1,"duplicate":1,"rejected":1,"errors":[` +
				`{"index":1,"reason":"duplicate record","code":"duplicate"},` +
				`{"index":3,"reason":"rawrecord: validate: /schema_version: Must be 1","code":"validation"}]}`,
		},
		{
			name: "EmptyCodeIsOmittedFromWire",
			resp: IngestResponse{
				Duplicate: 1,
				Errors:    []RecordError{{Index: 0, Reason: "duplicate record"}},
			},
			want: `{"accepted":0,"duplicate":1,"rejected":0,"errors":[{"index":0,"reason":"duplicate record"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.resp)
			if err != nil {
				t.Fatalf("json.Marshal(IngestResponse) failed: %v", err)
			}
			if string(data) != tt.want {
				t.Errorf("json.Marshal(IngestResponse) =\n%s\nwant:\n%s", data, tt.want)
			}
		})
	}
}

func TestMarshalIngestResponse_PointerValueAlsoNormalizesErrors(t *testing.T) {
	// Handlers frequently hold a *IngestResponse; the value receiver
	// covers the pointer's method set, so both must normalize.
	data, err := json.Marshal(&IngestResponse{Accepted: 1})
	if err != nil {
		t.Fatalf("json.Marshal(*IngestResponse) failed: %v", err)
	}
	want := `{"accepted":1,"duplicate":0,"rejected":0,"errors":[]}`
	if string(data) != want {
		t.Errorf("json.Marshal(*IngestResponse) = %s, want %s", data, want)
	}
}

func TestMarshalIngestResponse_DoesNotMutateResponse(t *testing.T) {
	resp := IngestResponse{Accepted: 3}
	if _, err := json.Marshal(resp); err != nil {
		t.Fatalf("json.Marshal(IngestResponse) failed: %v", err)
	}
	if resp.Errors != nil {
		t.Fatalf("MarshalJSON mutated the response's nil Errors slice")
	}
}

func TestMarshalIngestResponse_RoundTripsThroughJSON(t *testing.T) {
	original := IngestResponse{
		Accepted:  2,
		Duplicate: 1,
		Rejected:  1,
		Errors: []RecordError{
			{Index: 1, Reason: "duplicate record", Code: CodeDuplicate},
			{Index: 3, Reason: "missing classifier metadata: redaction.classifier must not be empty", Code: CodeClassifierGuard},
		},
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("json.Marshal(IngestResponse) failed: %v", err)
	}

	var restored IngestResponse
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("json.Unmarshal(IngestResponse) failed: %v", err)
	}

	if restored.Accepted != original.Accepted ||
		restored.Duplicate != original.Duplicate ||
		restored.Rejected != original.Rejected {
		t.Errorf("round trip lost counts: got %+v, want %+v", restored, original)
	}
	if len(restored.Errors) != len(original.Errors) {
		t.Fatalf("round trip lost errors: got %d, want %d", len(restored.Errors), len(original.Errors))
	}
	for i, want := range original.Errors {
		if restored.Errors[i] != want {
			t.Errorf("round trip lost errors[%d]: got %+v, want %+v", i, restored.Errors[i], want)
		}
	}
}

func TestMarshalEnvelopeError_WireShape(t *testing.T) {
	tests := []struct {
		name string
		resp EnvelopeError
		want string
	}{
		{
			name: "MalformedEnvelopeCarriesOnlyErrorKey",
			resp: EnvelopeError{Error: "invalid envelope: expected JSON array"},
			want: `{"error":"invalid envelope: expected JSON array"}`,
		},
		{
			name: "OversizedBodyCarriesOnlyErrorKey",
			resp: EnvelopeError{Error: "request body too large: limit 10485760 bytes"},
			want: `{"error":"request body too large: limit 10485760 bytes"}`,
		},
		{
			name: "EmptyBodyCarriesOnlyErrorKey",
			resp: EnvelopeError{Error: "empty request body"},
			want: `{"error":"empty request body"}`,
		},
		{
			name: "DurableWriteFailureReportsPerFileProgress",
			resp: EnvelopeError{
				Error: "failed to persist records: fsync: no space left on device",
				Files: []FileProgress{
					{File: "raw/T123/C456/2026/12/04.jsonl", Durable: 42},
					{File: "raw/T123/C456/2026/12/05.jsonl", Durable: 0},
				},
			},
			want: `{"error":"failed to persist records: fsync: no space left on device",` +
				`"files":[{"file":"raw/T123/C456/2026/12/04.jsonl","durable":42},` +
				`{"file":"raw/T123/C456/2026/12/05.jsonl","durable":0}]}`,
		},
		{
			name: "EmptyFilesSliceIsOmitted",
			resp: EnvelopeError{Error: "empty request body", Files: []FileProgress{}},
			want: `{"error":"empty request body"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.resp)
			if err != nil {
				t.Fatalf("json.Marshal(EnvelopeError) failed: %v", err)
			}
			if string(data) != tt.want {
				t.Errorf("json.Marshal(EnvelopeError) =\n%s\nwant:\n%s", data, tt.want)
			}
		})
	}
}
