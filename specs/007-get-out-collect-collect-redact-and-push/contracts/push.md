# Contract: POST /ingest Client (Pusher)

**Feature**: `007-get-out-collect-collect-redact-and-push` | **Server**: #24 ingest

## Request

```
POST /ingest HTTP/1.1
Host: 127.0.0.1:<port>
Content-Type: application/json
Body: [<MessageRecord>, ...]  // bare JSON array, exactly one value
```

Body size bounded (default 10 MiB server side; client batches keep under limit).

## Response (200)

```json
{"accepted": 2, "duplicate": 1, "rejected": 0, "errors": [{"index":1,"reason":"duplicate"}]}
```

`accepted+duplicate+rejected == len(array)`. `errors` per-record with index+reason.

## Client Behavior

- 200: parse counts; duplicates are acks — advance state for the batch's record. Any rejected count makes the whole batch a transport failure (exit 5) with no state advance — there is no mixed accepted/rejected state within a batch (FR-009, data-model §4).
- 413: transport error (exit 5), no advance.
- 400: transport error, no advance.
- 5xx: retriable up to 3 with backoff; if still failing → transport error.
- Network error / tunnel down → transport error.

## Tunnel

Local forward `127.0.0.1:<localPort>:127.0.0.1:<remotePort>` via
`ssh -N -L ... <sshTarget>`. Probe before spawn; reuse existing; teardown only
owned tunnel on run end. IngestURL `http://127.0.0.1:<localPort>/ingest`.

On M1 `collector.ingestEndpoint` is this loopback tunnel endpoint
(`http://127.0.0.1:<port>/ingest`) — the SSH local forward terminates
as plain HTTP on loopback, and the endpoint URL's port (default 8765)
drives both ends of the forward. The landed `pkg/config` validation
permits `http` for loopback hosts and `https` otherwise; an `https`
endpoint value names the lap1-facing URL owned by the server-side #20
`ServerConfig` validation (see FR-017).
