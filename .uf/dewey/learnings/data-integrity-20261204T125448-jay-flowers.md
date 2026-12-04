---
tag: data-integrity
author: jay-flowers
category: gotcha
created_at: 2026-12-04T12:54:48Z
identity: data-integrity-20261204T125448-jay-flowers
tier: draft
as_of: "get-out@8ac55701166182da129c66fd02227ab1b198f22e"
---

In Go, a nil json.RawMessage marshals to the literal JSON `null` (its MarshalJSON returns "null" for empty input). A struct field typed json.RawMessage that a schema requires to be an object will therefore produce schema-invalid output when the field is unset. When the JSON Schema is the data-integrity gate for an append-only source of truth, mandate writer-side Validate before append — reader-side validation alone lets an invalid line enter the archive.
