# Quickstart: Ingest Append-Only Receiver

**Feature**: `006-ingest-append-only-receiver` | **Date**: 2026-12-04

## Prerequisites

- Go 1.25+
- A checkout of this branch: `006-ingest-append-only-receiver`

## Build

```bash
go build -o get-out ./cmd/get-out
```

## Verify the Receiver

### 1. Start with a temp archive root

```bash
# Create a temp archive and launch on an ephemeral loopback port
TMPDIR=$(mktemp -d)
./get-out ingest --addr 127.0.0.1:8765 --archive-root "$TMPDIR" &
PID=$!
sleep 1
curl -s http://127.0.0.1:8765/healthz
# → {"status":"ok"}
```

### 2. POST a valid batch (accepted)

Build two valid `MessageRecord` JSON objects (18 keys, `schema_version: 1`, `redaction` with classifier proof for `redacted: false`). Example minimal valid record (fill in real `content_sha256`, `collected_at`):

```bash
# records.json contains a JSON array of 2 valid MessageRecord objects for 2026-12-04
curl -s -X POST http://127.0.0.1:8765/ingest \
  -H 'Content-Type: application/json' \
  --data-binary @records.json
# → {"accepted":2,"duplicate":0,"rejected":0,"errors":[]}

# Verify day file created
ls "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"
# Each line must pass rawrecord.ValidateBytes (use a small Go helper or the test suite)
```

### 3. Replay the same batch (idempotent)

```bash
curl -s -X POST http://127.0.0.1:8765/ingest \
  -H 'Content-Type: application/json' \
  --data-binary @records.json
# → {"accepted":0,"duplicate":2,"rejected":0,"errors":[...]}

# File size unchanged
wc -c "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"  # same as before
```

### 4. Guard rejection (unfiltered collector)

POST a record with `redaction.redacted: false` and `classifier: ""`:

```bash
curl -s -X POST http://127.0.0.1:8765/ingest \
  -H 'Content-Type: application/json' \
  --data-binary @unfiltered-record.json
# → {"accepted":0,"duplicate":0,"rejected":1,"errors":[{"index":0,"reason":"missing classifier metadata: ...","code":"classifier_guard"}]}
```

### 5. Size limit (413)

```bash
# Build a body larger than 10 MiB (e.g., python to emit a huge array)
python3 -c 'import json; print(json.dumps([{"schema_version":1,"team_id":"T1","conversation_id":"C1","ts":"1701388800.000000","thread_ts":None,"user":"U1","subtype":None,"text":"x","deleted":False,"redaction":{"redacted":True,"categories":[],"classifier":"c","classified_at":"2026-12-04T10:00:00Z"},"edited":None,"reactions":[],"files":[],"attachments":[],"collected_at":"2026-12-04T10:01:00Z","collector_host":"h","content_sha256":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855","raw":{"text":"x"}}]*50000))' > /tmp/big.json
curl -s -i -X POST http://127.0.0.1:8765/ingest --data-binary @/tmp/big.json | head -1
# → HTTP/1.1 413 Payload Too Large

# Or the explicit limit flag
./get-out ingest --max-request-bytes 1024 ...
# POST >1024 bytes → 413
```

### 6. Loopback enforcement

```bash
./get-out ingest --addr 0.0.0.0:8765 2>&1
# → error: listen address host must be 127.0.0.1 (got "0.0.0.0")
./get-out ingest --addr :8765 2>&1
# → error: listen address host must be 127.0.0.1
```

### 7. Shutdown & permissions

```bash
kill -TERM $PID
wait $PID  # graceful: in-flight handlers finish write+fsync

# Check permissions
stat -c '%a %n' "$TMPDIR/raw/T123/C456/2026/12/04.jsonl"  # 600
stat -c '%a %n' "$TMPDIR/raw/T123"                         # 700

rm -rf "$TMPDIR"
```

### 8. Run the tests

```bash
go test -race -count=1 ./pkg/ingest/... -cover
go test -race -count=1 ./...   # full suite
```

## Operational Note (lap1)

The collector reaches lap1 via SSH tunnel — tunnel setup is out of scope for this change:

```bash
# On collector host:
ssh -N -L 8765:127.0.0.1:8765 lap1
# Then POST to localhost:8765 as if local
```

No port is ever bound to a LAN-reachable address on lap1.

## Troubleshooting

- **curl connection refused**: Receiver not started or wrong port. Check startup log: `listening on 127.0.0.1:8765 (archive root: ...)`
- **413 on small batch**: `--max-request-bytes` set too low; check flag value.
- **Rejected valid record**: Run the record through `rawrecord.ValidateBytes` directly — the rejection reason includes the schema JSON Pointer and constraint.
- **Duplicate when expected accepted**: Dedup key is `(conversation_id, ts, content_sha256)`; check those three fields.
