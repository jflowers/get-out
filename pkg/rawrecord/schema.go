package rawrecord

import (
	"bytes"
	_ "embed"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// schemaURL is the canonical URI identifying the embedded schema resource. It
// is identical to the schema document's $id so the compiler registers and
// resolves the resource under a single URI with no re-basing. The URI is never
// fetched: the document is registered from the embedded bytes, and the schema
// contains only same-document $defs references.
const schemaURL = "https://github.com/jflowers/get-out/pkg/rawrecord/raw-record.schema.json"

// SchemaJSON is the JSON Schema (draft 2020-12) that defines the version 1
// record contract: the eighteen-key uniform record shape, identity field
// patterns, the redaction category enum, timestamp formats, and the content
// hash shape. It is the machine-enforced source of truth shared by every v2
// component, and it is exported so non-Go consumers can validate records with
// the same rules without importing this package (raw-jsonl-record-schema
// design decision 5).
//
// SchemaJSON is read-only after package initialization; callers MUST NOT
// mutate it. Validate and ValidateBytes check records against the compiled
// form of this schema, and round-trip and golden-file tests pin the schema and
// the Go types together so they cannot drift.
//
//go:embed raw-record.schema.json
var SchemaJSON []byte

// Schema is SchemaJSON compiled against draft 2020-12 at package
// initialization. Validate and ValidateBytes use it to check records, so the
// Go types and the JSON Schema are enforced through one artifact. It is
// read-only after initialization; callers MUST NOT modify it.
var Schema *jsonschema.Schema

// init compiles the embedded schema once at startup. Compilation failure is a
// build-time programming error — the schema is an embedded asset frozen at
// compile time and pinned by tests — so init panics rather than deferring the
// failure to Validate calls, mirroring the library's own MustCompile pattern
// for safely initializing global compiled schemas (and regexp.MustCompile
// before it). This is not an expected error condition.
func init() {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(SchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("rawrecord: embedded schema is not valid JSON: %v", err))
	}
	compiler := jsonschema.NewCompiler()
	// Draft 2020-12 treats format as an annotation unless assertions are
	// enabled; the contract requires collected_at and classified_at to be
	// genuine RFC 3339 timestamps, so format must be enforced.
	compiler.AssertFormat()
	if err := compiler.AddResource(schemaURL, doc); err != nil {
		panic(fmt.Sprintf("rawrecord: register embedded schema: %v", err))
	}
	Schema = compiler.MustCompile(schemaURL)
}
