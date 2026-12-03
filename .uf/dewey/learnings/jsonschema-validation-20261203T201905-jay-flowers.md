---
tag: jsonschema-validation
author: jay-flowers
category: gotcha
created_at: 2026-12-03T20:19:05Z
identity: jsonschema-validation-20261203T201905-jay-flowers
tier: draft
as_of: "get-out@3fe866c"
evidence:
  - "dewey:pkg/rawrecord/schema.go"
  - "dewey:pkg/rawrecord/validate.go"
  - "dewey:pkg/rawrecord/raw-record.schema.json"
---

santhosh-tekuri/jsonschema/v6 (v6.0.3) in Go: format keywords are annotation-only under draft 2020-12 unless compiler.AssertFormat() is called — silently skips date-time enforcement otherwise. Canonical embed pattern: decode embedded schema bytes with jsonschema.UnmarshalJSON (preserves json.Number, rejects trailing data), AddResource with a URL identical to the schema's $id, then compiler.MustCompile(url) at init (library-blessed for globals). Schema.Validate wraps every failure in a kind.Schema error whose first line is the schema URL; the failing field arrives as "- at '/json/pointer': reason" cause lines, and the chain survives fmt.Errorf %w. jsonschema.UnmarshalJSON accepts trailing whitespace (a JSONL line with \n validates) but rejects a second JSON value.
