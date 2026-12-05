// Package batch implements the batched push path for get-out collect
// (specs/008): a collector.RecordEmitter decorator that buffers streamed
// records, classifies and redacts them in chunks, POSTs each buffer to the
// ingest receiver as one bare JSON array, and advances the collector
// checkpoint only after a batch acks. The batchingEmitter implementation
// follows with this spec's User Story 1; the constants below land first
// because collect's flag wiring (T005) and the calibration harness both
// read them as the single source of interim batch-size values — the
// data-model.md §3 defaults table names this package as that source, and
// research.md §2, contracts/collect.md §Flags, and quickstart.md reference
// it rather than restating numbers.
package batch

// DefaultRedactBatchSize is the interim default for --redact-batch-size:
// the number of message texts one Granite Guardian Classify call carries
// (the Redactor's chunk size). It mirrors redact's defaultChunkSize (100)
// so the full-history backfill collapses ~80K single-record
// classifications into ~800 chunked calls. The value is interim until the
// first M1 calibration recommends a final default (FR-005); this constant
// stays the single source every surface derives from, before and after.
const DefaultRedactBatchSize = 100

// DefaultIngestBatchSize is the interim default for --ingest-batch-size:
// the number of records one bare-array POST /ingest carries. Fifty keeps
// every request comfortably inside the ingest receiver's 1 MiB body
// budget while amortizing per-POST tunnel and ack overhead across the
// ~80K-record backfill. The value is interim until the first M1
// calibration recommends a final default (FR-005); the runbook records
// the calibrated value.
const DefaultIngestBatchSize = 50
