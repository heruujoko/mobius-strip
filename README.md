# mobius-strip

`mobius-strip` is a single-binary Go orchestration daemon, hook shim, and stdio MCP server that connects **Claude Code** and **Antigravity (`agy`)** agents in a continuous Möbius feedback loop: external signals flow into an Outer Loop, pass through a Policy Gate into an Inner Loop with quota-magazine-aware routing, execute across live coding harnesses, and close the loop back to origin channels with `DeliveryOut`.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh
```

For Linux, available once the first release is published. On macOS, build from source with the steps below. The installer asks which UI you want: a desktop window, a plugin for the [herdr app](https://herdr.dev/app), or headless for a server with no screen. Run it again to switch. See the [install guide](docs/runbooks/install.md) for options, a VPS walkthrough, upgrades and uninstalling.

## Outer loop

The outer loop polls problem sources in `~/.mobius/ingester/` **in series** using a single configured harness (`claude`, `codex`, or `agy`), grades each problem P0–P3, auto-categorizes signals into **Projects** under **Loops** (falling back to the default `Loops` board when uncategorized), and shows them across six uppercase columns (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`) alongside a dedicated **Ingesters** tab and **Settings** tab. Each run uses quota on your chosen harness.

```sh
go build -o ./bin/mobius ./cmd/mobius
./bin/mobius outer
# First run seeds ~/.mobius/ingester/{AGENTS.md,setting.toml,github.md,clickup.md}
# Open http://127.0.0.1:7745 in your browser
```

All seeded sources start unchecked (`- [ ]`) in `~/.mobius/ingester/AGENTS.md` so no quota is used before you configure scope. To enable GitHub issues or ClickUp tasks:

1. Add your repositories to `~/.mobius/ingester/github.md` (with `gh auth login`) or configure a `clickup` MCP server in your chosen harness and add your workspace/list scope to `~/.mobius/ingester/clickup.md`.
2. Check `- [x]` next to the source in `~/.mobius/ingester/AGENTS.md`.
3. Optionally switch harness, model, or schedule without editing files, or manage project boards (`INHERIT`, `INGEST ONLY`, `FREEZE`) and `Repopulate`:

```sh
./bin/mobius settings set ingester.harness=claude ingester.model=sonnet ingester.schedule=15m
./bin/mobius ingester list
./bin/mobius ingester open github       # or: AGENTS.md, or omit target to open ~/.mobius/ingester/
./bin/mobius ingester test github
./bin/mobius board --json --create-project --name "Checkout" --description "Payments and cart reliability" --mode inherit
```

See the [outer loop runbook](docs/runbooks/outer-loop.md) for Projects, `Repopulate`, the dedicated **Ingesters** tab, the terminal board, desktop window, `claude` / `codex` / `agy` harness and ClickUp MCP setup, custom markdown skills (`mobius ingester new`), HTTP routes, and access and cost details.

## Architecture

```text
External Signals (Slack / Jira / GitHub / PagerDuty / Mock Adapter)
        │  POST /v1/signals
        ▼
┌─────────────────────────────────────────────────────────────┐
│ mobiusd (Go + SQLite WAL + Bus Broker + Deterministic Core) │
│                                                             │
│  Outer Loop Manager ──▶ Policy Gate ──▶ Inner Loop Manager  │
│  (cluster/triage)       (human/auto)    (decompose/route)   │
│                                              │              │
│  Arsenal Registry (slots + quota magazines + reserve floor) │
│  Seam A: mobius hook (PreToolUse / PostToolUse, <50ms)      │
│  Seam B: mobius mcp  (stdio JSON-RPC 2.0 mailbox & locks)   │
│  Seam C: HarnessDriver (Claude Code / agy headless runners) │
└─────────────────────────────────────────────────────────────┘
        │  WS /v1/stream (bus.delivery / delivery.out)
        ▼
Outer Adapters deliver PR URLs & summaries back to origin ReplyTargets
```

Key guarantees:
- **Zero-token deterministic core:** State transitions, idempotency keys, file/branch advisory locks, WIP caps, and magazine routing live in Go + SQLite — never in an LLM prompt.
- **One-shot cross-harness steering:** Workers receive `STEER` and `PREEMPT` mailbox messages over native harness hooks (`PostToolUse` `additionalContext` on Claude Code, `PreToolUse` one-shot `deny` on `agy`) and fail open for interactive terminals.
- **Quota-magazine-aware routing:** Each arsenal pool tracks live slot concurrency, measured/estimated remaining quota %, and a reserve floor so large tasks route to fuller harnesses and low-magazine workers get an automatic checkpoint `STEER`.
  - `quota_probe = "builtin:<harness>"` uses the local rolling turn-burn ledger (`estimated` tier, backed by `soft_budget_turns`).
  - To enable the `measured` tier, set `quota_probe` to a shell command returning `MagazineStatus` JSON (e.g. `{"remaining_pct": 75, "confidence": "measured", "window": "5h"}`); probe results are cached in-memory (default 10s TTL) while reactive rate-limit cooldowns always take precedence.

## Quickstart

Build the single static `mobius` binary (or install it onto your `PATH`):

```bash
go build -o ./bin/mobius ./cmd/mobius
```

Run the guided global setup wizard to create `~/.mobius/mobius.toml`, materialize the embedded harness plugin bundle, opt into Claude Code / `agy` wiring (with timestamped `.bak.<ts>` backups), and run the zero-token smoke checks:

```bash
./bin/mobius init
./bin/mobius doctor              # add --live-llm for opt-in CLI auth probes
```

Start `mobiusd` (auto-loads `~/.mobius/mobius.toml` when `--config` is omitted):

```bash
./bin/mobius daemon --enable-managers
```

To remove only Mobius-owned hooks and MCP registrations later while keeping `~/.mobius/mobius.toml`:

```bash
./bin/mobius init --uninstall-hooks
```

In a second terminal, push a synthetic multi-source scenario and inspect the plate:

```bash
./bin/mobius mock scenario --name feature-flow
./bin/mobius status
./bin/mobius arsenal
./bin/mobius watch --since 0
```

Inspect and respond to pending approvals in the human Permission Gate:

```bash
./bin/mobius gate inbox
./bin/mobius gate watch --since 0
./bin/mobius gate respond <approval_id> --decision approve --priority 5 --constraint "no breaking schema changes"
./bin/mobius gate respond <approval_id> --decision request_info --question "Is this reproducible in staging?"
./bin/mobius gate list
./bin/mobius gate approve <candidate_id> --note "Approved for sprint"
```

## Outer Signal Triage Pipeline & Human Permission Gate

Every `POST /v1/signals` payload passes through a deterministic, zero-token pre-triage classifier (`internal/triage`) before waking the Outer Loop Manager:
- **Source trust & injection defense:** Signals from sources outside `[triage].trusted_sources` are tagged `untrusted`, scanned for prompt-injection patterns (`suspected_injection`), and forced to fail closed at the Policy Gate (`await_human` with `risk_flags`) even if they claim `severity_hint: "critical"`.
- **Noise suppression:** Signals matching ignored sources/authors, shorter than `min_summary_len`, or matching trivial ack/ping text are stored as `dismissed` and emit `outer.signal` / `signal.noise_suppressed` with zero LLM wakes.
- **Auto-attachment:** Duplicates matching an open candidate's `source_ref` or normalized title similarity attach automatically (`signal` -> `clustered`), update the pending `ApprovalRequest` evidence, and emit `bus.gate` / `gate.prompt_updated` with zero LLM wakes.
- **Active approval lifecycle:** Pending approvals emit unified `GatePromptOut` events on `bus.gate` (`gate.prompt_requested`, `gate.prompt_updated`, `gate.reminder`, `gate.expired`, `gate.info_requested`), support 4-way human responses via `POST /v1/approvals/{id}/respond` (`approve` with optional `constraints`/`priority_override`, `request_info`, `defer`, `reject`), and are swept every minute by `ApprovalWatchdog` (expired approvals fail closed to `deferred`).

## CLI Subcommands

| Command | Purpose |
|---|---|
| `mobius init` | Guided global setup (`--yes`, `--dry-run`, `--force`, `--wire-harnesses=auto\|ask\|none`, `--uninstall-hooks`) |
| `mobius doctor` | Read-only diagnostics + `<1s` zero-token smoke checks (`--smoke=true\|false`, `--live-llm`, `--json`) |
| `mobius daemon` | Start local Unix socket + HTTP/WS server (auto-loads `~/.mobius/mobius.toml`; `--enable-managers` wires Outer & Inner Loop Managers) |
| `mobius outer` | Start the outer loop daemon and dashboard |
| `mobius ingester` | Manage outer-loop skills in `~/.mobius/ingester/` (`list`, `new`, `open`, `test`) |
| `mobius board` | Show the outer loop board in the terminal, or manage projects/cards/repopulate with `--json` flags |
| `mobius herdr` | Show the board inside the herdr app (`install`, `uninstall`, `status`) |
| `mobius settings` | Change settings from the command line (`set KEY=VALUE...` for `outer.*` and `ingester.*`) |
| `mobius service` | Run the outer loop in the background (`install`, `uninstall`, `status`) |
| `mobius version` | Print the version |
| `mobius hook` | Fast `PreToolUse`/`PostToolUse` shim (`--harness claude\|agy --event pre\|post`) |
| `mobius mcp` | Stdio JSON-RPC 2.0 MCP server for worker & manager tools |
| `mobius status` | Print daemon health, awaiting gates, work items, tasks, and deliveries |
| `mobius arsenal` | Print global WIP caps and per-arsenal slots, health, and quota magazines |
| `mobius watch` | Tail live `WS /v1/stream` events as NDJSON |
| `mobius gate` | Manage Policy Gate (`inbox`, `respond`, `watch`, `list`, `approve`, `defer`, `reject`) |
| `mobius signal push` | Ingest a JSON `SignalIn` payload (`--file <path\|->`) |
| `mobius mock scenario` | Run built-in mock scenarios (`feature-flow`, `p0-preempt`, `low-mag-handoff`) |

## Outer Adapter Contract

External bridges talk to `mobiusd` over local HTTP + WebSocket (default `127.0.0.1:7744`):
- **Ingest:** `POST /v1/signals` with a unified `domain.SignalIn` JSON body (idempotent via `idempotency_key`).
- **Stream deliveries & gate prompts:** `WS /v1/stream?since=<seq>` emits `domain.Event` JSON frames; filter `topic == "bus.delivery"` (`delivery.out`) for completed deliveries and `topic == "bus.gate"` (`gate.prompt_requested`, `gate.prompt_updated`, `gate.reminder`, `gate.expired`, `gate.info_requested`) for human permission gate prompts.
- **Respond to approvals:** `GET /v1/approvals?status=pending`, `GET /v1/approvals/{id}`, and `POST /v1/approvals/{id}/respond` (`approve`, `defer`, `reject`, `request_info`).
- **Reference implementation:** See `internal/mockkit/adapter.go` for a minimal Go adapter ready to copy for Slack, Jira, GitHub, or PagerDuty.

## Harness Plugin Bundle (`plugins/harness`)

`plugins/harness` ships a dual-manifest lifecycle hook bundle compatible with both Claude Code and Antigravity (`agy`). Ensure `mobius` is installed in your `PATH`, then validate or install:

```bash
claude plugin validate ./plugins/harness
agy plugin validate ./plugins/harness
```

- **Claude Code:** Uses `plugins/harness/.claude-plugin/plugin.json` and `plugins/harness/hooks/hooks.json` (`mobius hook --harness claude --event pre|post`).
- **Antigravity (`agy`):** Uses `plugins/harness/plugin.json` and `plugins/harness/hooks.json` (`mobius hook --harness agy --event pre|post`).
- **MCP Registration:** Register `mobius mcp` as a stdio MCP server in your harness configuration to expose `mobius_send`, `mobius_inbox`, `mobius_lock`, `mobius_report_delivery`, and manager intent tools.

## Further Reading

- Architecture design: `docs/plans/2026-12-27-mobius-strip-architecture-design.md`
- Implementation plan: `docs/plans/2026-12-27-mobius-strip-v1-implementation-plan.md`
- Local E2E sandbox runbook: `docs/runbooks/local-e2e-sandbox.md`
