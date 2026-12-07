## Summary

`ingest` now reads the `server` section of `settings.json`, so `ingest`,
`build`, and `serve` converge on the same `server.dataDir`, `raw/` tree,
and `slack.db` from one settings file — no flags required.

## What changed

- **A `server` section now moves where `ingest` writes.** The archive root
  follows the chain `build` and `serve` already use: `--archive-root` flag >
  `server.dataDir` > `GET_OUT_ARCHIVE_ROOT` > `~/.get-out`. A `settings.json`
  with a `server` section — including a fresh `init --role server` — now
  points the receiver's `raw/` writes at `server.dataDir` (default
  `~/.get-out/data`) instead of the built-in `~/.get-out`. Hosts with no
  `server` section keep the old behavior; no `raw/` files move or are lost,
  and `build` can still target either root with `--raw-root`.
- **The default ingest bind moves `127.0.0.1:8080` → `127.0.0.1:8765`.**
  `DefaultServerIngestBind` now matches `ingest.DefaultAddr` and the port
  the collector derives, so fresh collector/server pairs converge on 8765
  with no configuration. The bind chain is `--addr` flag >
  `server.ingestBind` > `127.0.0.1:8765`; only the default moves — explicit
  flags (the lap1 units) and explicit `server.ingestBind` values keep working.

## If you need the old behavior

Keep `ingest` archiving at `~/.get-out` — the flag wins over settings:

```bash
get-out ingest --archive-root ~/.get-out
```

Keep port 8080 — set `server.ingestBind` in `~/.get-out/settings.json`:

```json
{
  "server": {
    "ingestBind": "127.0.0.1:8080"
  }
}
```
