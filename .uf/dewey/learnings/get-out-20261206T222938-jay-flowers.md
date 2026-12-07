---
tag: get-out
author: jay-flowers
category: gotcha
created_at: 2026-12-06T22:29:38Z
identity: get-out-20261206T222938-jay-flowers
tier: draft
as_of: "jflowers/get-out@ba04561"
evidence:
  - "internal/cli/ingest.go:121-122"
  - "pkg/ingest/options.go:19"
  - "pkg/config/types.go:34,39"
  - "pkg/build/paths.go:42-67"
  - "internal/cli/selfservice.go:471-472"
  - "internal/cli/collect.go:262-263"
---

get-out v2 has a three-way defaults mismatch on the server host that setup docs must reconcile: `get-out ingest`'s `--addr` defaults to 127.0.0.1:8765 and its `--archive-root` to `~/.get-out` (config.DefaultConfigDir, flag-level only), while `init --role server` seeds `server.ingestBind` = 127.0.0.1:8080 and `server.dataDir` = ~/.get-out/data. `doctor`'s server suite probes the SETTINGS values (checkIngestListening dials server.ingestBind; checkDataDirWritable stats server.dataDir and FAILS while the dir is missing), and `build`/`serve` resolve the archive root as server.dataDir > GET_OUT_ARCHIVE_ROOT env > ~/.get-out — ingest does NOT read settings. The coherent recipe (used in README's Setup section, change update-readme-agents-md-and-constitution): `init --role server --ingest-bind 127.0.0.1:8765` (align bind with ingest's default port) + `get-out ingest --archive-root ~/.get-out/data --build` (align root with dataDir); collector endpoint port (8765 when omitted, derived in loadPushConfig for the SSH tunnel 127.0.0.1:port→127.0.0.1:port) then matches with no explicit port in the URL. Also: doctor S1 fails on a missing dataDir with a `mkdir -p` hint, and ingest creates the dir on startup (resolveArchiveRoot MkdirAll).
