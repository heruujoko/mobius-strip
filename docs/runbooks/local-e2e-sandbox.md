# Local E2E Sandbox Runbook (Tier-3)

This runbook walks through running `mobius-strip` end-to-end in an isolated local sandbox without modifying global Claude Code or Antigravity (`agy`) settings.

## 1. Build the Single Static Binary

```bash
go build -o ./bin/mobius ./cmd/mobius
./bin/mobius --help
```

## 2. Create an Isolated Sandbox Config

Keep the Unix socket path short (macOS `sockaddr_un.sun_path` is capped at 104 bytes):

```bash
SANDBOX_DIR="$(mktemp -d /tmp/mb-sandbox-XXXXXX)"
cp mobius.example.toml "${SANDBOX_DIR}/mobius.toml"
```

Edit `${SANDBOX_DIR}/mobius.toml` (or pass CLI overrides) so `socket_path`, `db_path`, and `http_addr` stay inside `${SANDBOX_DIR}`:

```bash
./bin/mobius daemon \
  --config "${SANDBOX_DIR}/mobius.toml" \
  --socket "${SANDBOX_DIR}/m.sock" \
  --db "${SANDBOX_DIR}/mobius.db" \
  --http 127.0.0.1:7744
```

To enable autonomous Outer & Inner Loop Manager wakeups via `LoopScheduler`, add `--enable-managers` (requires `claude` and/or `agy` CLIs authenticated in your environment).

## 3. Observe the Bus & Push Mock Traffic

Open a second terminal to tail live bus events as NDJSON:

```bash
./bin/mobius watch --http http://127.0.0.1:7744 --since 0
```

In a third terminal, push one of the built-in multi-source scenarios via the reference Mock Outer Adapter (`internal/mockkit`):

```bash
# Multi-source Slack + cross-team Jira PROJ-412 feature request
./bin/mobius mock scenario --name feature-flow --http http://127.0.0.1:7744

# Optional: push signals and stay subscribed on WS /v1/stream for DeliveryOut
./bin/mobius mock scenario --name feature-flow --http http://127.0.0.1:7744 --wait-delivery --timeout 5m

# Other scenarios:
#   --name p0-preempt       (critical P0 incident -> immediate wake + auto-promote)
#   --name low-mag-handoff  (Size L refactor -> low-magazine STEER baton pass)
```

Or ingest a custom `SignalIn` JSON payload from disk or stdin:

```bash
./bin/mobius signal push --file - --http http://127.0.0.1:7744 <<'EOF'
{
  "source": "slack",
  "source_ref": "C04DEMO:1735280999.0001",
  "kind": "feature",
  "author": "sandbox-user",
  "summary": "Add healthz build info",
  "body": "Expose daemon version on /healthz.",
  "severity_hint": "medium"
}
EOF
```

## 4. Inspect Status, Arsenal Magazines & Decide Policy Gates

Check daemon health, active work items, tasks, awaiting gates, and deliveries:

```bash
./bin/mobius status --http http://127.0.0.1:7744
./bin/mobius arsenal --http http://127.0.0.1:7744
```

List and approve/defer/reject candidates awaiting human review:

```bash
./bin/mobius gate list --http http://127.0.0.1:7744
./bin/mobius gate approve <candidate_id> --http http://127.0.0.1:7744 --note "Approved in sandbox"
```

## 5. Harness Plugin & MCP Integration (Claude Code & `agy`)

### Validate the Dual-Manifest Plugin Bundle

```bash
claude plugin validate ./plugins/harness
agy plugin validate ./plugins/harness
```

### Wire Hooks in a Throwaway Sandbox (Zero Global Pollution)

- **Claude Code:** Pass `--settings /tmp/settings.json` referencing `mobius hook --harness claude --event pre|post --socket ${SANDBOX_DIR}/m.sock` (see `scripts/spikes/spike_claude_hooks.sh`).
- **Antigravity (`agy`):** Place `.agents/hooks.json` inside a throwaway git repository referencing `mobius hook --harness agy --event pre|post --socket ${SANDBOX_DIR}/m.sock` (see `scripts/spikes/spike_agy_hooks.sh`).
- **MCP Server:** Configure `mobius mcp --socket ${SANDBOX_DIR}/m.sock` as a stdio MCP server with `MOBIUS_SOCK=${SANDBOX_DIR}/m.sock` in the harness environment so workers and managers can call `mobius_send`, `mobius_inbox`, `mobius_lock`, `mobius_report_delivery`, and `mobius_*_intent`.

### Run Automated Verification Tiers

```bash
# Tier-1: 0-token full Möbius simulation & unit test suite with race detector
go test -race -count=1 ./...

# Tier-2: Live throwaway hook spikes (requires authenticated claude / agy CLIs)
go build -o /tmp/mobius ./cmd/mobius
MOBIUS_BIN=/tmp/mobius bash scripts/spikes/spike_claude_hooks.sh
MOBIUS_BIN=/tmp/mobius bash scripts/spikes/spike_agy_hooks.sh
rm -f /tmp/mobius
```

## 6. Clean Up Sandbox

Stop `mobius daemon` with `Ctrl-C` (it gracefully shuts down the HTTP/WS server, removes the Unix socket, and closes SQLite WAL) and remove the temp directory:

```bash
rm -rf "${SANDBOX_DIR}"
```
