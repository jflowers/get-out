# Quickstart: Role-Aware CLI for v2 Collector and Server

**Feature**: `007-v2-cli-roles` | **Date**: 2026-12-05 | **Branch**: `007-v2-cli-roles` | **Spec**: [spec.md](./spec.md) | **Plan**: [plan.md](./plan.md)

This is the manual verification script for `init`, `doctor`, and `status` after they become role-aware (FR-001 through FR-016, SC-005 through SC-010). It takes <10 minutes on a host with a clean config dir and a Slack-logged-in Chrome profile.

---

## Prerequisites

- Go 1.25+, `go build -o get-out ./cmd/get-out`.
- A Slack workspace logged into Chrome for the collector role (`get-out setup-browser` must succeed on the collector host — `get-out/006` verified).
- For server-role checks: a writable `dataDir` and `slack.db` (or at least space for one); `get-out ingest` need not be running — doctor's server checks report its absence usefully.

---

## 0. Build + clean config dirs

```bash
go build -o get-out ./cmd/get-out
go vet ./...

# Two isolated config roots so we can exercise both roles without clobbering ~/.get-out/.
export COLLECTOR_DIR="$(mktemp -d)/collector"   # e.g., /tmp/tmp.abc/collector
export SERVER_DIR="$(mktemp -d)/server"
mkdir -p "$COLLECTOR_DIR" "$SERVER_DIR"
# Verify the binary:
./get-out --help | grep -E 'init|doctor|status|collect|ingest'
```

---

## 1. Init — collector (interactive defaults + non-interactive)

### Interactive (TTY) — the daily path for M1

```bash
./get-out init --config "$COLLECTOR_DIR"
# Prompts:
#   ? Which role does this host fill? → collector
#   ? Slack workspace URL [https://app.slack.com] → keep default or paste your workspace homes URL
#   ? Ingest endpoint (https://…) → https://ingest.example.invalid
#   ? SSH target for archive host [lap1] → keep lap1
#   ? Collector state dir [~/.get-out/collector-state] → keep default (persisted config; does not
#   relocate the checkpoint in this slice — collect/status anchor collector-state.json at the config root, FR-013)

cat "$COLLECTOR_DIR/settings.json" | jq .
# Expect:
# {
#   "slackWorkspaceUrl": "https://…",
#   "collector": { "ingestEndpoint": "https://ingest.example.invalid", "sshTarget": "lap1", "stateDir": "…" },
# }
# and no "server" key, perms 0600:
ls -l "$COLLECTOR_DIR/settings.json"   # -rw------- expected
```

### Non-interactive — scripting / CI

```bash
./get-out init --config "$COLLECTOR_DIR" --role collector \
  --ingest-endpoint https://ingest.example.invalid \
  --ssh-target lap1 \
  --state-dir "$COLLECTOR_DIR/state" \
  --slack-workspace-url https://app.slack.com
# Must succeed (exit 0). Re-run with identical flags → still exit 0, file byte-equal on stable formatting (FR-005).
```

### Validation gate (must not write on bad input)

```bash
# HTTPS required:
! ./get-out init --config "$COLLECTOR_DIR" --role collector --ingest-endpoint http://ingest.example.invalid
# → error naming "collector.ingestEndpoint" and https, no overwrite of prior valid file.

# SSH allow-list:
! ./get-out init --config "$COLLECTOR_DIR" --role collector --ssh-target "lap1; rm -rf /"
# → error naming "collector.sshTarget" and allow-list.

# Traversal:
! ./get-out init --config "$COLLECTOR_DIR" --role collector --state-dir "../escape"
# → error naming ".." traversal, no write.

# Missing --role on non-interactive:
echo "" | ./get-out init --config "$COLLECTOR_DIR" 2>&1 | grep -q -- '--role collector|server'
# → error naming --role collector|server, no file written (edge case).

# Unwritable config dir:
UNWRITABLE="$(mktemp -d)"; chmod 000 "$UNWRITABLE"
! ./get-out init --config "$UNWRITABLE/child" --role collector --ingest-endpoint https://ingest.example.invalid
# → error naming path, no truncated settings.json.
chmod 700 "$UNWRITABLE"; rm -rf "$UNWRITABLE"
```

---

## 2. Init — server + dual-role merge

```bash
# Provision lap1 as server (isolated dir stands in for lap1's ~/.get-out/data):
./get-out init --config "$SERVER_DIR" --role server \
  --data-dir "$SERVER_DIR/data" \
  --ingest-bind 127.0.0.1:8080
cat "$SERVER_DIR/settings.json" | jq .
# Expect { "server": { "dataDir": "...", "ingestBind": "127.0.0.1:8080" } } and no collector key.

# Dual-role in one config dir (single host acting as both during dev):
./get-out init --config "$COLLECTOR_DIR" --role server \
  --data-dir "$COLLECTOR_DIR/data" \
  --ingest-bind 127.0.0.1:8080
cat "$COLLECTOR_DIR/settings.json" | jq .
# Expect both "collector" (prior, byte-equal to step 1's) and "server" (new).

# Idempotent re-run: keep defaults:
./get-out init --config "$COLLECTOR_DIR" --role collector \
  --ingest-endpoint https://ingest.example.invalid \
  --ssh-target lap1 \
  --state-dir "$COLLECTOR_DIR/state"
# → server section preserved. Inspect:
jq 'has("server")' "$COLLECTOR_DIR/settings.json"  # true expected

# Loopback guard:
! ./get-out init --config "$SERVER_DIR" --role server --ingest-bind 0.0.0.0:8080 --data-dir "$SERVER_DIR/data"
# → error naming server.ingestBind and 127.0.0.1/localhost/::1.
```

---

## 3. Doctor — collector-only (6 collector checks + baseline)

```bash
# With no Chrome / no ingest (expected in this quickstart env):
./get-out doctor --config "$COLLECTOR_DIR"
# Expected (collector dir with collector section):
#   ✓  config dir … (exists/writable)
#   ✗  Chrome debug port 127.0.0.1:9222 not reachable → hint: get-out setup-browser
#   ⚠  Slack tab … skipped (Chrome down)
#   ⚠  token … skipped (no Slack tab)            — must be skipped, not failed (edge case)
#   (Ollama skipped — not configured, edge case)
#   (SSH reach + ingest health attempt — timeouts tolerated, hints printed)
#   summary: N passed, M warnings, K failures → exit 1 when K>0, exit 0 otherwise.

# With Chrome running + logged-in Slack (positive path):
#   ./get-out setup-browser   # if not already done
#   ./get-out doctor --config "$COLLECTOR_DIR"
# Should show:
#   ✓  Chrome debug port reachable
#   ✓  Slack tab open (N Slack target(s) found)
#   ✓  token appears valid / ✗ token invalid (either outcome valid, but never skipped)
#   ✓  SSH target lap1 reachable (with network)
#   (ingest health depends on whether ingest is running; either pass or fail with tunnel hint)
```

---

## 4. Doctor — server-only (4 server checks + baseline)

```bash
# Prepare server's dataDir + slack.db fixture (doctor's S1/S3 need it):
mkdir -p "$SERVER_DIR/data"
touch "$SERVER_DIR/data/slack.db"   # empty but exists → readable; mtime now → fresh

./get-out doctor --config "$SERVER_DIR"
# Expected (server dir with server section, ingest stopped):
#   ✓  config dir …
#   ✓  data dir writable (created above)
#   ⚠/✗ ingest not listening on 127.0.0.1:8080 → hint: get-out ingest --archive-root {dataDir}
#   ✓  slack.db present and fresh (0s ago)      — or ⚠ stale if mtime forced old
#   (MCP config skipped — empty, edge case)

# Stale DB (exercise 24h window, FR-009 + Clarifications):
touch -t 202001010000 "$SERVER_DIR/data/slack.db"
./get-out doctor --config "$SERVER_DIR" 2>&1 | grep -q "24h"  # stale hint must name window
touch "$SERVER_DIR/data/slack.db"   # restore fresh for later steps

# MCP config present + invalid:
echo '{ not json' > "$SERVER_DIR/mcp.json"
./get-out init --config "$SERVER_DIR" --role server --data-dir "$SERVER_DIR/data" --mcp-config "$SERVER_DIR/mcp.json"
./get-out doctor --config "$SERVER_DIR" 2>&1 | grep -q "MCP.*configuration"  # warn with parse error
./get-out init --config "$SERVER_DIR" --role server --data-dir "$SERVER_DIR/data"  # reset mcpAccessConfig to empty (unlink)
# (Implementation may require --mcp-config "" to clear; either way, doctor must skip MCP when empty.)

# Traversal (spec edge case — must report without probing):
#   A dataDir containing ".." is rejected at init (validation gate), so doctor's traversal branch
#   is exercised by constructing settings.json directly with a traversing dataDir and running doctor:
python3 -c 'import json,os; p=os.path.join(os.environ["SERVER_DIR"],"settings.json");
d=json.load(open(p)); d["server"]["dataDir"]="../escape"; json.dump(d,open(p,"w"),indent=2)'
./get-out doctor --config "$SERVER_DIR" 2>&1 | grep -q -i 'traversal\|contains.*\.\.'
# → must not attempt to Stat the traversing path.
# Restore: init deliberately refuses to load an invalid settings.json (FR-004 —
# it aborts naming the file and load error rather than merging from defaults),
# so restore by fixing the file directly:
python3 -c 'import json,os; p=os.path.join(os.environ["SERVER_DIR"],"settings.json");
d=json.load(open(p)); d["server"]["dataDir"]=os.environ["SERVER_DIR"]+"/data"; json.dump(d,open(p,"w"),indent=2)'
```

---

## 5. Doctor — dual-role + baseline-only

```bash
# Dual-role (collector dir from §1–2 now has both sections):
./get-out doctor --config "$COLLECTOR_DIR"
# Must print both suites labeled: "── Collector ──" and "── Server ──"
# Failures in one suite must not suppress the other (e.g., collector ingest down + server dataDir ok
# still prints both suites and exits 1 overall).

# Baseline-only (no role configured):
BASELINE="$(mktemp -d)"; mkdir -p "$BASELINE"; echo '{}' > "$BASELINE/settings.json"
./get-out doctor --config "$BASELINE" 2>&1 | grep -q -i "no role configured.*get-out init --role"
# → baseline checks still run (config dir, conversations.json, collector-state health, etc.),
#    plus the "no role" hint. Must not run 6 collector or 4 server checks.
rm -rf "$BASELINE"
```

---

## 6. Status — collector, server, dual-role, and degraded

```bash
# Seed a conversations.json visible to status's display-name resolution:
cat > "$COLLECTOR_DIR/conversations.json" <<'JSON'
{ "conversations": [
  { "id": "C012ABC34", "name": "DM Jane Doe", "type": "dm", "export": true },
  { "id": "G098WXYZ1", "name": "private ops", "type": "private_channel", "export": true }
]}
JSON

# 6a. Collector first-run (no collector-state.json yet) — FR-016 diagnostic, always exit 0:
# NOTE (spec FR-013): the checkpoint lives at the config root — the same place collect
# writes it. --state-dir (§1) is persisted config but does NOT relocate the checkpoint
# in this slice, so status seeds/reads $COLLECTOR_DIR/collector-state.json.
test -e "$COLLECTOR_DIR/collector-state.json" && rm "$COLLECTOR_DIR/collector-state.json"
./get-out status --config "$COLLECTOR_DIR"
# Expected: "no state yet" (or similar) + listing of 2 scopes with zero counts, exit 0.
# Must mtime-check read-only:

COLLECTOR_STATE="$COLLECTOR_DIR/collector-state.json"
echo '{"C012ABC34":{"last_seen_ts":"1712150400.000100","threads":{"1712140000.000100":"1712141100.000200"}},"users":{}}' > "$COLLECTOR_STATE"
cat > "$SERVER_DIR/data/slack.db" <<'SQLFIXTURE'
# (Binary not needed for this fixture path — status collector reads JSON, not DB.)
SQLFIXTURE
touch "$SERVER_DIR/data/slack.db"  # keep fresh

# 6b. Collector happy + sorted (FR-013):
./get-out status --config "$COLLECTOR_DIR"
# Expected (sorted by conversation ID):
#   C012ABC34 [DM Jane Doe] last_seen 1712150400.000100 (1 thread …)
#   (G098… not in state yet → not listed or listed with no ts, depending on implementation — both valid
#    as long as diagnostic "no state yet" is gone; orphan handling below is additive)
./get-out status --config "$COLLECTOR_DIR"; echo "exit $?"  # must be 0 always (FR-012)

# 6c. Corrupt state — still exit 0 with diagnostic (FR-016):
echo '{ not valid json' > "$COLLECTOR_STATE"
M1="$(stat -f %m "$COLLECTOR_STATE" 2>/dev/null || stat -c %Y "$COLLECTOR_STATE")"
./get-out status --config "$COLLECTOR_DIR" 2>&1 | grep -q -i "corrupt\|unreadable"
echo "exit $?"  # 0 expected
M2="$(stat -f %m "$COLLECTOR_STATE" 2>/dev/null || stat -c %Y "$COLLECTOR_STATE")"; test "$M1" = "$M2"  # read-only
# Restore for next steps:
echo '{"C012ABC34":{"last_seen_ts":"1712150400.000100","threads":{}},"users":{}}' > "$COLLECTOR_STATE"

# 6d. Orphaned conversation (in checkpoint but not in scope):
python3 -c 'import json,os; p=os.path.join(os.environ["COLLECTOR_DIR"],"collector-state.json");
s=json.load(open(p)); s["CORPHA"]={"last_seen_ts":"1711990000.000200","threads":{}};
json.dump(s,open(p,"w"),indent=2)'
./get-out status --config "$COLLECTOR_DIR" 2>&1 | grep -q "not in current scope"
# → orphan line labeled; exit 0.

# 6e. Traversal --config (spec edge case — must not escape, still exit 0):
./get-out status --config "$COLLECTOR_DIR/../traversal" 2>&1 | grep -q -i 'traversal\|contains.*\.\.'
./get-out status --config "$COLLECTOR_DIR/../traversal"; test $? -eq 0  # always exit 0

# 6f. Server happy + sorted (FR-014) — requires slack.db built by SQLite stage (#28/#29):
# When server build's slack.db is present with GROUP BY queryable rows:
#   ./get-out status --config "$SERVER_DIR"
#   Expected (sorted): C012ABC34 [DM Jane Doe] last {max ts} — N messages (server block)
# With fixture above (empty file, not a real DB), status reports file presence; real row reporting
# requires sqlite3 module build — exercised by integration suite, not this quickstart.

# 6g. Dual-role + --source filter:
./get-out init --config "$COLLECTOR_DIR" --role server --data-dir "$COLLECTOR_DIR/data" --ingest-bind 127.0.0.1:8080
mkdir -p "$COLLECTOR_DIR/data"; touch "$COLLECTOR_DIR/data/slack.db"
./get-out status --config "$COLLECTOR_DIR"              2>&1 | grep -q "collector state"  # both blocks, labeled
./get-out status --config "$COLLECTOR_DIR" 2>&1 | grep -q "server database"              # both blocks, labeled
./get-out status --config "$COLLECTOR_DIR" --source collector > /tmp/status-collector.out
grep -q "collector state" /tmp/status-collector.out && ! grep -q "server database" /tmp/status-collector.out
./get-out status --config "$COLLECTOR_DIR" --source server    > /tmp/status-server.out
grep -q "server database" /tmp/status-server.out && ! grep -q "collector state" /tmp/status-server.out
```

---

## 7. Smoke: existing commands still reachable

```bash
./get-out setup-browser --help   # existing subcommand intact
./get-out collect --help && ./get-out ingest --help  # Phase 0 stubs intact
```

---

## Cleanup

```bash
rm -rf "$COLLECTOR_DIR" "$SERVER_DIR"
```
