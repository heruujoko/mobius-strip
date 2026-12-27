# mobius-strip — Infinite Software Factory Design

**Date:** 2026-12-27
**Status:** Approved (v1 Architecture)
**Runtime:** Go (single static binary `mobius`)

---

## 1. Vision & Scope

`mobius-strip` is a **local-first workflow kernel, protocol, and realtime cross-harness coordination daemon** for an infinite software factory built from two coupled loops:

- **Outer Loop (Sense & Triage):** ingests external feedback (`SignalIn`) from arbitrary sources (social media, Slack, cross-team Jira, webhooks, MCP feeds), clusters/deduplicates signals, and triages them into `Candidate` work items.
- **Inner Loop (Plan, Execute & Deliver):** takes policy-promoted `WorkItem`s, estimates its **plate size** from live **Arsenal capacity and quota magazines**, decomposes work into parallel `Task` DAGs across attached coding harnesses, coordinates agents in real time, and ships a `Delivery` (code change + ticket completion + PR merge).
- **Möbius Closure:** every `Delivery` passes through an explicit **`DeploySlot`** (a no-op stub in v1, reserved for future CD/telemetry) and emits a `DeliveryOut` back to outer-loop adapters so external boards/reporters close the loop.

### Explicit Non-Goals (v1)
- **No built-in SaaS connector monolith.** Adapters and external MCPs change constantly; `mobius-strip` defines the unified `SignalIn` / `DeliveryOut` contracts and ships a **Mock Adapter Kit** (for local testing and as a reference template for adopters).
- **No deployment automation in v1.** Only the lifecycle slot (`delivered -> [deploy hook] -> observed`) is defined so deployment can be plugged in later without schema breakage.
- **No harness forks.** Attaches exclusively to unmodified harnesses — starting with **Claude Code** and **Antigravity (`agy`)** in v1, with graceful fallback to MCP-only for future harnesses.

---

## 2. Core Domain Model & Lifecycle

```text
  [External Adapters: Slack / Jira / Social / Custom / Mock Kit]
        │  SignalIn (HTTP POST / WS / CLI pipe)
        ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ OUTER LOOP (Sense & Triage)                                             │
│   Signal ──▶ Dedupe/Cluster ──▶ Outer Manager Triage ──▶ Candidate      │
└───────────────────────────────┬─────────────────────────────────────────┘
                                │
                    ╔═══════════╧═══════════╗
                    ║  POLICY GATE (Seam)   ║  feature -> human greenlight
                    ║  approve / defer /    ║  P0 bug  -> configurable rule
                    ║  request-more-info    ║
                    ╚═══════════╤═══════════╝
                                │  WorkItem (greenlit)
                                ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ INNER LOOP (Plan, Execute & Deliver)                                    │
│   Arsenal & Magazine Check ──▶ Inner Manager Decompose/Prioritize       │
│   ──▶ Parallel Tasks (Claude / agy) ──▶ Code + Ticket + PR Merge        │
└───────────────────────────────┬─────────────────────────────────────────┘
                                │  Delivery
                                ▼
                    ┌───────────────────────┐
                    │  DEPLOY SLOT (v1 stub)│  no-op pass-through in v1;
                    │  hook: on_delivered   │  future CD / canary / telemetry
                    └───────────┬───────────┘
                                │  DeliveryOut (back to Outer Loop)
                                ▼
  [External Adapters receive DeliveryOut → update tickets / notify reporters]
```

### Unified Boundary Contracts

#### `SignalIn` (External Adapter → Outer Loop)
```json
{
  "id": "sig_01...",
  "idempotency_key": "jira:PROJ-412:comment:991",
  "source": "jira-cross-team",
  "source_ref": "PROJ-412",
  "kind": "feature | bug | incident | feedback | question",
  "author": "alice@team",
  "summary": "Export CSV fails for >10k rows",
  "body": "...",
  "severity_hint": "low | medium | high | critical",
  "metadata": {},
  "received_at": "2026-12-27T14:00:00Z"
}
```

#### `DeliveryOut` (Inner Loop → Deploy Slot → External Adapters)
```json
{
  "delivery_id": "del_01...",
  "idempotency_key": "work:wi_01:del:1",
  "work_item_id": "wi_01...",
  "status": "delivered | deferred | rejected | deployed",
  "pr_urls": ["https://github.com/org/repo/pull/88"],
  "ticket_refs": ["PROJ-412"],
  "summary": "Streamed CSV export in batches; merged PR #88.",
  "reply_targets": [{"source": "jira-cross-team", "source_ref": "PROJ-412"}],
  "completed_at": "2026-12-27T15:10:00Z"
}
```

### Internal Entity States
- **`Signal`**: `ingested` → `clustered` | `dismissed`
- **`Candidate`**: `triaging` → `awaiting_gate` | `auto_promoted` | `deferred` | `dismissed`
- **`WorkItem`**: `promoted` → `planning` → `active` → `delivered` | `cancelled`
- **`Task`** (DAG node under a `WorkItem`, tagged with `size: S | M | L | XL`): `queued` → `ready` → `assigned` → `in_progress` → `blocked` | `preempted` → `in_review` → `merged` | `failed`
- **`Delivery`**: `assembled` → `deploy_slot(skipped_v1 | pending | deployed | rolled_back)` → `notified`

---

## 3. Realtime Cross-Harness Protocol & Attachment Mechanics

### Architecture: Event-Sourced Local Daemon (`mobiusd`) + Dual-Seam Bridge

```text
  Claude Code (interactive or headless)          Antigravity / agy (interactive or headless)
   ├─ Seam A: hooks (`mobius hook`)               ├─ Seam A: hooks (`mobius hook`)
   ├─ Seam B: MCP   (`mobius mcp`)                ├─ Seam B: MCP   (`mobius mcp`)
   └─ Seam C: CLI   (`claude -p --resume`)        └─ Seam C: CLI   (`agy -p` / local API)
            │           │                                   │           │
            └─────┬─────┴───────────────────────────────────┴─────┬─────┘
                  │ Unix Socket (~5-10ms for hooks)               │ HTTP / WebSocket
                  ▼                                               ▼
        ┌───────────────────────────────────────────────────────────────────┐
        │ mobiusd (Go Daemon)                                               │
        │  • Append-only Event Log (SQLite WAL, monotonic seq + WS replay)  │
        │  • Per-Session Mailboxes (urgency: INFO | STEER | PREEMPT)        │
        │  • Advisory Lock Table (repo/branch/file-path leases)             │
        │  • Arsenal & Magazine Registry + Deterministic Policy Engine      │
        └──────────────────────────────┬────────────────────────────────────┘
                                       │ HTTP / WebSocket / CLI pipe
                                       ▼
                Outer Adapters (Custom / Mock Kit) & Loop Managers
```

### 3.1 Backbone Storage & Transport
- **SQLite WAL Event Log**: `events(seq INTEGER PRIMARY KEY AUTOINCREMENT, topic, type, actor_id, correlation_id, payload_json, created_at)`. Monotonic `seq` enables deterministic replay (`GET /events?since=<seq>` and `WS /stream?since=<seq>`), and naturally upgrades to TLS/WSS for remote runners in v2.
- **Transport**:
  - **Unix Domain Socket** (`~/.mobius/mobius.sock`): sub-10 ms RPC path dedicated to `mobius hook` and local `mobius mcp`.
  - **Local HTTP + WebSocket** (`127.0.0.1:<port>`): adapter ingestion (`POST /v1/signals`), delivery subscriptions (`WS /v1/stream`), policy gate actions (`POST /v1/gates/:id/decide`), and live CLI/TUI monitoring.
- **Session Binding**: `{ session_id, harness: claude|agy, mode: interactive|headless, role: worker|outer_mgr|inner_mgr, arsenal_id, task_id, repo_root, branch, active_files[], last_seen_at }`. Spawned sessions receive `MOBIUS_SESSION_ID` + `MOBIUS_SOCK` via env; interactive terminals auto-bind from native harness session/conversation ID + `cwd`.

### 3.2 Three Attachment Seams (Zero Harness Modification)

1. **Seam A — Lifecycle Hooks (`mobius hook`, Dual-Manifest Plugin)**
   - Packaged as a single dual-manifest plugin directory:
     - Antigravity (`agy`): root `plugin.json` + root `hooks.json`
     - Claude Code: `.claude-plugin/plugin.json` + `hooks/hooks.json`
   - Fires on `PreToolUse` and `PostToolUse`:
     - **Outbound telemetry:** streams tool activity (`edit_file`, `run_command`, file paths) to `mobiusd` with zero prompt overhead; refreshes heartbeat and checks advisory path/branch locks.
     - **Inbound mid-turn steering:** peeks at the session's unacked mailbox by urgency:
       - `INFO` — stays in MCP inbox (optionally appended on Claude `PostToolUse` `additionalContext`).
       - `STEER` — delivered immediately at the current tool boundary:
         - **Claude Code:** injected via `PostToolUse` `hookSpecificOutput.additionalContext` (or `PreToolUse` `deny` + `reason` if the tool call violates a lock).
         - **Antigravity (`agy`):** delivered via `PreToolUse` `{"decision": "deny", "reason": "[MOBIUS STEER] ..."}` (live-verified to reach the model). A short pre-implementation spike will also test `agy` `PostToolUse` context injection; `PreToolUse` one-shot intercept remains the guaranteed fallback.
       - `PREEMPT` — `PreToolUse` `deny` instructing the agent to checkpoint WIP and yield immediately (followed by a grace timeout + `SIGTERM` for daemon-managed headless runs).
     - **One-shot delivery ack:** once a `STEER` message is surfaced via a hook response, `mobiusd` marks it `delivered` so the agent's next tool call proceeds without a deny loop.

2. **Seam B — MCP Server (`mobius mcp`)**
   - Attached to both Claude Code and `agy` over stdio (bridging to `mobius.sock`) or local Streamable HTTP.
   - Exposes harness-agnostic active tools:
     - `mobius_whoami`, `mobius_bind_task(task_id)`
     - `mobius_send(to, urgency, body)`, `mobius_inbox(ack?)`
     - `mobius_status(task_id, state, summary, artifacts?)`
     - `mobius_lock(paths[], ttl)` / `mobius_unlock(paths[])`
     - `mobius_report_delivery(work_item_id, pr_url, ticket_ref, summary)`
   - Enables any future MCP-capable harness (Codex, Cursor, OpenCode) to participate immediately without hook shims (gracefully degrading from mid-turn push to tool-boundary inbox checks).

3. **Seam C — Harness Driver (`spawn` / `resume` / `cancel` / `probe_magazine`)**
   - `ClaudeDriver`: headless spawn/resume via `claude -p ... --resume <id> --output-format stream-json < /dev/null`.
   - `AgyDriver`: headless spawn via `agy -p ... < /dev/null` (and optional wake/dispatch via `agy`'s local conversations HTTP API when active).
   - Injects `MOBIUS_SESSION_ID`, `MOBIUS_MANAGED=1`, and `MOBIUS_SOCK` so every spawned worker binds deterministically.

---

## 4. Loop Managers & Arsenal/Magazine Capacity Model

### 4.1 Hybrid Loop Managers (Deterministic Core + On-Demand LLM Agents)
Continuous LLM polling wastes tokens and creates state races. Each loop is split into:
- **Deterministic Control Engine (`mobiusd`, 0 tokens):** owns state transitions, signal deduplication, advisory lock checks, slot/magazine math, heartbeats, cooldowns, and policy gate enforcement.
- **On-Demand LLM Manager Agents (Outer Manager & Inner Manager):** woken through `HarnessDriver` only on structured triggers, given a bounded **State Snapshot**, and restricted to emitting **typed Intents** via MCP tools validated by `mobiusd`:
  - **Outer Manager triggers:** debounced batch of new `SignalIn`s (immediate on `severity_hint=critical`), or `Delivery` ready for stakeholder closure.
    - *Intents:* `cluster_signals`, `propose_candidate`, `dismiss_signal`, `draft_delivery_notice`.
  - **Inner Manager triggers:** newly greenlit `WorkItem`, `Task` completed/blocked/failed, `bus.conflict`, arsenal/magazine change, or P0 preemption request.
    - *Intents:* `decompose_work_item` (DAG with `size: S|M|L|XL`), `reprioritize`, `dispatch(task_id, arsenal_id)`, `steer`, `preempt`.

### 4.2 Arsenal & Magazine Registry ("Gun = Harness, Magazine = Quota")

Configured in `mobius.toml` and refreshed live by `mobiusd`:

```toml
[plate]
max_concurrent_tasks = 3
low_mag_steer_pct = 15

[plate.size_min_magazine_pct]
S = 10
M = 25
L = 45
XL = 65

[arsenal.claude_worker]
harness = "claude"
model = "sonnet"
max_slots = 2
reserve_floor_pct = 10
count_interactive_sessions = true
tags = ["backend", "refactor", "tests"]
quota_probe = "builtin:claude"   # or custom command returning MagazineStatus JSON

[arsenal.agy_worker]
harness = "agy"
model = "pro"
max_slots = 2
reserve_floor_pct = 10
count_interactive_sessions = true
tags = ["architecture", "frontend", "review"]
quota_probe = "builtin:agy"
```

#### Unified `MagazineStatus` Contract (3-Tier Fallback)
```json
{
  "remaining_pct": 18,
  "reset_at": "2026-12-27T17:00:00Z",
  "window": "5h",
  "confidence": "measured | estimated | unknown",
  "source": "cli_probe | token_ledger | rate_limit_event"
}
```
1. **Measured (primary):** built-in CLI usage/status probe for Claude Code / `agy`, or adopter-configured probe command.
2. **Estimated (fallback):** rolling local token/turn burn ledger tracked by `mobiusd` against configured soft budgets.
3. **Reactive (floor):** any `429` / quota-exhausted error sets `remaining_pct = 0` until `reset_at` (or exponential backoff).

#### Magazine-Aware Dispatch & Mid-Task Baton Pass
- **Dispatch filter:** an arsenal profile is eligible for a task of `size` only if `slots_available > 0`, `health == ready`, and `(remaining_pct - reserve_floor_pct) >= size_min_magazine_pct[size]`. A low-mag primary gun (`claude_worker` at 18%) is skipped for an `L` task (routed to `agy_worker` at 82%) while remaining available for an `S` quick fix.
- **Mid-task low-mag steer:** if an active session's magazine drops below `low_mag_steer_pct`, `mobiusd` emits an automatic `STEER` (*"Magazine low — commit a clean checkpoint and yield"*), allowing Inner Manager to hand off remaining steps to a fuller harness cleanly.

### 4.3 Plate Snapshot & Preemption
On every Inner Manager wake, `mobiusd` supplies:
- **Capacity:** per-arsenal free slots, magazine %, cooldowns, rolling median task duration, and global WIP headroom.
- **Active Plate:** running tasks, branches, locked paths, elapsed time, heartbeat freshness.
- **Ready Queue:** unblocked tasks ordered by `priority + aging_boost`.
- **Branch Isolation:** two active tasks in the same repository cannot share a writable branch; each dispatch binds an explicit branch/worktree target.
- **Preemption choices:** *finish-first*, *checkpoint & preempt* (`PREEMPT` steer → clean WIP commit → yield), or *escalate to human*.

---

## 5. Runtime Stack, Safety & Verification

### 5.1 Go Binary & Package Layout
Single Go module (`github.com/heruujoko/mobius-strip`) producing one static binary `mobius` with subcommands:
- `mobius daemon` — runs `mobiusd` (SQLite WAL, Unix socket, HTTP/WS server, deterministic control engine, schedulers/probes).
- `mobius hook` — ultra-fast (<15 ms) Claude Code / `agy` hook shim over Unix socket.
- `mobius mcp` — stdio/HTTP MCP server exposing active agent tools.
- `mobius cli` (`status`, `watch`, `gate`, `arsenal`, `signal`) — operator CLI for inspecting both loops and approving Policy Gates.
- `mobius mock` — Mock Outer Adapter & Mock Harness Driver CLI for local testing and adopter scaffolding.
- `plugins/harness/` — dual-manifest plugin bundle (`plugin.json` + `hooks.json` + `.claude-plugin/plugin.json` + `hooks/hooks.json`).

### 5.2 Failure Modes & Safety Guardrails
- **Never brick interactive terminals:** for interactive sessions (`MOBIUS_MANAGED != 1`), `mobius hook` enforces a strict **50 ms IPC timeout** and **fails open** (logs locally, exits `0`) if `mobiusd` is down or slow. Managed headless runs use a configurable disconnect policy (default: pause/fail-closed after grace period).
- **Idempotency & anti-storm:**
  - All `SignalIn`, manager `Intent`, and `DeliveryOut` records enforce `idempotency_key` deduplication.
  - Manager wakes are debounced and capped by a per-hour **wakeup circuit breaker** + cooldown backoff to prevent runaway token loops.
  - External adapter deliveries and subprocess invocations use explicit timeouts, bounded retries, and a persistent **dead-letter state** (no silent data loss).
- **Secret hygiene:** `mobiusd` never persists raw environment variables, API tokens, or auth headers to SQLite or event logs. External adapters keep credentials in their own env.
- **Git safety:** per-repo/branch advisory locks reject concurrent writers; no force-pushes; PR merges respect Policy Gate rules.

### 5.3 Three-Tier Verification Plan
1. **Tier 1 — Deterministic Kernel & Simulation Suite (0 LLM tokens):** Go unit & integration tests using temp SQLite + Mock Outer Adapter + Mock Harness Driver covering: signal clustering, policy gate promotion, magazine-aware routing (low-mag gun skipped for `L`, chosen for `S`), mid-turn `STEER`/`PREEMPT` with one-shot ack (zero deny loops), lock conflict detection, deploy-slot pass-through, and `DeliveryOut` closure.
2. **Tier 2 — Live Harness Hook & Quota Spikes (`/tmp` throwaway repos):** automated spike scripts invoking `claude -p --settings ...` and `agy -p` with `.agents/hooks.json` to live-verify payload schemas, <20 ms hook latency, `STEER` delivery, and quota-probe parsing.
3. **Tier 3 — Local End-to-End Sandbox Run:** `mobius daemon` + `mobius mock signal` (multi-source Slack/Jira simulation) → operator Policy Gate approval → real Claude Code + `agy` workers on a sandbox repo → merged PR → `DeliveryOut` received by mock adapter.
