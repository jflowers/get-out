---
tag: pkg-redact
author: jay-flowers
category: gotcha
created_at: 2026-12-04T15:00:10Z
identity: pkg-redact-20261204T150010-jay-flowers
tier: draft
as_of: "jflowers/get-out@ce4f10b78309b9796588fbcf456730f0790f4ce6"
evidence:
  - "dewey:pkg/redact/redact.go"
  - "dewey:pkg/rawrecord/record.go"
---

Deep-cloning rawrecord.MessageRecord must be field-by-field, not a JSON round-trip: MessageRecord.MarshalJSON and RedactionInfo.MarshalJSON normalize nil slices (Reactions, Files, Attachments, Redaction.Categories) to [], so a marshal/unmarshal clone silently converts nil to empty slices — but the record contract distinguishes JSON null from [] on the wire, and pkg/redact's clone contract (task 2.2, change classify-and-redact-sensitive-messages-b) requires outputs to preserve the input's nil-ness exactly. The field-by-field cloneRecord in pkg/redact/redact.go also deep-copies the *string pointer fields (ThreadTS, User, Subtype, Text) because a shared *string is shared mutable state — writing through the clone's pointer would rebind what the input reads — plus Reaction.Users, Redaction.Categories, and the Raw JSON bytes. Task 2.3 (redaction metadata wiring) extends the same clone path and must keep these semantics; rewriteRedacted deliberately strips Raw last so 2.3 can slot the ContentHash computation (hash-before-strip, MR-FR-004) ahead of the StripRaw call.
