package rawrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Validate checks record against the embedded version 1 schema by validating
// its marshaled form, so the Go types and the JSON Schema cannot drift: a
// record is valid exactly when its wire form satisfies the same contract every
// non-Go consumer sees. It returns nil when the record is a complete, valid
// version 1 record; otherwise it returns an error whose message names the
// failing field via the schema's JSON Pointer location (for example
// /redaction/categories) and carries the "rawrecord: validate:" context
// prefix.
//
// Validate accepts only complete records. Fields that are nullable on the
// wire while a record is under construction — most notably user — are still
// required to carry their final value here; marshaling never fails for a
// well-formed struct, so the error paths are a nil record and schema
// violations.
func Validate(record *MessageRecord) error {
	if record == nil {
		return errors.New("rawrecord: validate: record is nil")
	}
	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("rawrecord: validate: marshal record: %w", err)
	}
	return ValidateBytes(data)
}

// ValidateBytes checks raw JSON bytes against the embedded version 1 schema.
// It is the ingest-path counterpart to Validate: the ingest receiver (#24)
// validates wire bytes line by line before appending them to the raw store,
// and readers use it to skip a final line that fails validation as a torn
// write. The bytes must contain exactly one JSON value; trailing whitespace
// such as a JSONL line's newline is accepted, while any trailing data after
// that value is rejected.
//
// It returns nil when the bytes are a complete, valid version 1 record;
// otherwise it returns an error whose message names the failing field via the
// schema's JSON Pointer location and carries the "rawrecord: validate:"
// context prefix.
func ValidateBytes(data []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("rawrecord: validate: decode bytes: %w", err)
	}
	if err := Schema.Validate(doc); err != nil {
		return fmt.Errorf("rawrecord: validate: %w", err)
	}
	return nil
}
