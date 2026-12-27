# mobius-strip v1 Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Build `mobius-strip` v1 — a local-first Go daemon, protocol, dual-manifest Claude Code + Antigravity (`agy`) harness bridge, arsenal/magazine-aware dual-loop managers, and mock adapter kit implementing the outer↔inner Möbius software factory.

**Architecture:** One static Go binary (`mobius`) runs an event-sourced local daemon (`mobiusd`) backed by SQLite WAL (`events(seq)` + mailboxes + advisory locks) over a Unix domain socket (<15 ms hook fast-path) and local HTTP/WebSocket API. Unmodified harnesses attach through three seams — lifecycle hooks (`mobius hook`) for passive telemetry and mid-turn `STEER`/`PREEMPT` injection, an MCP stdio server (`mobius mcp`) for active messaging/intents, and `HarnessDriver` (`claude -p`, `agy -p`) for wake-on-event and quota/magazine probing — coordinated by a zero-token deterministic control engine and debounced LLM Outer/Inner Loop Managers.

**Tech Stack:** Go 1.23+, `modernc.org/sqlite` (pure-Go SQLite WAL), `github.com/pelletier/go-toml/v2` (strict TOML config), `github.com/coder/websocket` (replayable WS streams), Go stdlib (`net/http`, `net`, `encoding/json`, `os/exec`).

**Design Reference:** `docs/plans/2026-12-27-mobius-strip-architecture-design.md`

---

## Package Layout

```text
cmd/mobius/main.go
internal/
  config/config.go
  domain/types.go
  domain/transitions.go
  store/sqlite.go
  bus/broker.go
  arsenal/probe.go
  arsenal/registry.go
  engine/policy.go
  engine/deploy_slot.go
  engine/engine.go
  engine/scheduler.go
  ipc/protocol.go
  ipc/server.go
  ipc/client.go
  hook/shim.go
  mcp/server.go
  driver/driver.go
  driver/mock.go
  driver/claude.go
  driver/agy.go
  manager/prompts.go
  manager/runner.go
  mockkit/adapter.go
plugins/harness/
  plugin.json
  hooks.json
  .claude-plugin/plugin.json
  hooks/hooks.json
scripts/spikes/
  spike_claude_hooks.sh
  spike_agy_hooks.sh
```

---

## Phase 1: Foundation, Domain Contracts & Event-Sourced Storage

### Task 1: Go Module Bootstrap & Strict TOML Configuration

**Files:**
- Create: `go.mod`
- Create: `internal/config/config.go`
- Test: `internal/config/config_test.go`

**Step 1: Initialize Go module and fetch minimal dependencies**

Run:
```bash
go mod init github.com/heruujoko/mobius-strip
go get modernc.org/sqlite github.com/pelletier/go-toml/v2 github.com/coder/websocket
```
Expected: `go.mod` and `go.sum` created cleanly with Go 1.23+.

**Step 2: Write the failing config test**

Create `internal/config/config_test.go`:
```go
package config

import (
	"strings"
	"testing"
)

func TestParseConfig_DefaultsAndValidation(t *testing.T) {
	raw := `
[daemon]
http_addr = "127.0.0.1:7744"

[plate]
max_concurrent_tasks = 3
low_mag_steer_pct = 15

[arsenal.claude_worker]
harness = "claude"
model = "sonnet"
max_slots = 2
reserve_floor_pct = 10
quota_probe = "builtin:claude"
`
	cfg, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("expected valid config, got err: %v", err)
	}
	if cfg.Plate.SizeMinMagazinePct["L"] != 45 {
		t.Fatalf("expected default L threshold 45, got %d", cfg.Plate.SizeMinMagazinePct["L"])
	}
	if cfg.Daemon.HookTimeoutMs != 50 {
		t.Fatalf("expected default hook timeout 50ms, got %d", cfg.Daemon.HookTimeoutMs)
	}
}

func TestParseConfig_RejectsUnknownField(t *testing.T) {
	raw := `
[daemon]
bogus_key = true
`
	if _, err := Parse(strings.NewReader(raw)); err == nil {
		t.Fatal("expected error for unknown TOML key, got nil")
	}
}

func TestParseConfig_RejectsInvalidArsenal(t *testing.T) {
	raw := `
[arsenal.bad]
harness = "unknown_harness"
max_slots = 0
`
	if _, err := Parse(strings.NewReader(raw)); err == nil {
		t.Fatal("expected validation error for unsupported harness / 0 slots")
	}
}
```

**Step 3: Run test to verify it fails**

Run: `go test ./internal/config/... -v`
Expected: FAIL with undefined `Parse`.

**Step 4: Implement `internal/config/config.go`**

```go
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Daemon  DaemonConfig             `toml:"daemon"`
	Plate   PlateConfig              `toml:"plate"`
	Policy  PolicyConfig             `toml:"policy"`
	Arsenal map[string]ArsenalConfig `toml:"arsenal"`
}

type DaemonConfig struct {
	SocketPath      string `toml:"socket_path"`
	HTTPAddr        string `toml:"http_addr"`
	DBPath          string `toml:"db_path"`
	HookTimeoutMs   int    `toml:"hook_timeout_ms"`
	DebounceSeconds int    `toml:"debounce_seconds"`
	MaxWakesPerHour int    `toml:"max_wakes_per_hour"`
}

type PlateConfig struct {
	MaxConcurrentTasks int            `toml:"max_concurrent_tasks"`
	LowMagSteerPct     int            `toml:"low_mag_steer_pct"`
	SizeMinMagazinePct map[string]int `toml:"size_min_magazine_pct"`
}

type PolicyConfig struct {
	AutoPromoteKinds      []string `toml:"auto_promote_kinds"`
	AutoPromoteSeverities []string `toml:"auto_promote_severities"`
	AutoMergePR           bool     `toml:"auto_merge_pr"`
}

type ArsenalConfig struct {
	Harness                  string   `toml:"harness"`
	Model                    string   `toml:"model"`
	MaxSlots                 int      `toml:"max_slots"`
	ReserveFloorPct          int      `toml:"reserve_floor_pct"`
	CountInteractiveSessions bool     `toml:"count_interactive_sessions"`
	Tags                     []string `toml:"tags"`
	QuotaProbe               string   `toml:"quota_probe"`
	SoftBudgetTurns          int      `toml:"soft_budget_turns"`
}

func Default() Config {
	home, _ := os.UserHomeDir()
	base := filepath.Join(home, ".mobius")
	return Config{
		Daemon: DaemonConfig{
			SocketPath:      filepath.Join(base, "mobius.sock"),
			HTTPAddr:        "127.0.0.1:7744",
			DBPath:          filepath.Join(base, "mobius.db"),
			HookTimeoutMs:   50,
			DebounceSeconds: 15,
			MaxWakesPerHour: 30,
		},
		Plate: PlateConfig{
			MaxConcurrentTasks: 3,
			LowMagSteerPct:     15,
			SizeMinMagazinePct: map[string]int{"S": 10, "M": 25, "L": 45, "XL": 65},
		},
		Policy: PolicyConfig{
			AutoPromoteKinds:      []string{},
			AutoPromoteSeverities: []string{"critical"},
			AutoMergePR:           false,
		},
		Arsenal: map[string]ArsenalConfig{},
	}
}

func Parse(r io.Reader) (Config, error) {
	cfg := Default()
	dec := toml.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func LoadFile(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	return Parse(f)
}

func (c Config) Validate() error {
	if c.Daemon.HookTimeoutMs <= 0 || c.Daemon.HookTimeoutMs > 5000 {
		return errors.New("daemon.hook_timeout_ms must be between 1 and 5000")
	}
	if c.Plate.MaxConcurrentTasks <= 0 {
		return errors.New("plate.max_concurrent_tasks must be > 0")
	}
	for name, a := range c.Arsenal {
		switch a.Harness {
		case "claude", "agy", "mock":
		default:
			return fmt.Errorf("arsenal.%s: unsupported harness %q", name, a.Harness)
		}
		if a.MaxSlots <= 0 {
			return fmt.Errorf("arsenal.%s: max_slots must be > 0", name)
		}
		if a.ReserveFloorPct < 0 || a.ReserveFloorPct >= 100 {
			return fmt.Errorf("arsenal.%s: reserve_floor_pct must be in [0,99]", name)
		}
	}
	return nil
}
```

**Step 5: Run tests to verify pass and commit**

Run: `go test ./internal/config/... -v`
Expected: PASS (3 tests).

```bash
git add go.mod go.sum internal/config/
git commit -m "feat(config): bootstrap Go module and strict TOML config loader"
```

---

### Task 2: Core Domain Types & State Transition Guards

**Files:**
- Create: `internal/domain/types.go`
- Create: `internal/domain/transitions.go`
- Test: `internal/domain/transitions_test.go`

**Step 1: Write the failing transition test**

Create `internal/domain/transitions_test.go`:
```go
package domain

import "testing"

func TestCandidateTransitions(t *testing.T) {
	if err := ValidateCandidateTransition(CandidateTriaging, CandidateAwaitingGate); err != nil {
		t.Fatalf("expected triaging -> awaiting_gate valid, got %v", err)
	}
	if err := ValidateCandidateTransition(CandidateDismissed, CandidateAutoPromoted); err == nil {
		t.Fatal("expected dismissed -> auto_promoted rejected")
	}
}

func TestTaskTransitions(t *testing.T) {
	if err := ValidateTaskTransition(TaskInProgress, TaskPreempted); err != nil {
		t.Fatalf("expected in_progress -> preempted valid, got %v", err)
	}
	if err := ValidateTaskTransition(TaskPreempted, TaskReady); err != nil {
		t.Fatalf("expected preempted -> ready valid, got %v", err)
	}
	if err := ValidateTaskTransition(TaskMerged, TaskInProgress); err == nil {
		t.Fatal("expected merged -> in_progress rejected")
	}
}

func TestTaskSizeValidation(t *testing.T) {
	for _, s := range []TaskSize{SizeS, SizeM, SizeL, SizeXL} {
		if !s.Valid() {
			t.Fatalf("expected %q valid", s)
		}
	}
	if TaskSize("XXL").Valid() {
		t.Fatal("expected XXL invalid")
	}
}
```

**Step 2: Run test to verify it fails**

Run: `go test ./internal/domain/... -v`
Expected: FAIL (missing package/types).

**Step 3: Implement `internal/domain/types.go` and `internal/domain/transitions.go`**

`internal/domain/types.go` defines all unified boundary contracts and internal records (`SignalIn`, `Candidate`, `WorkItem`, `Task`, `TaskSize`, `Delivery`, `DeliveryOut`, `DeploySlotState`, `Urgency`, `MailboxMessage`, `SessionBinding`, `AdvisoryLock`, `MagazineStatus`, `Event`, `Intent`).
`internal/domain/transitions.go` implements explicit allow-listed transition maps (`ValidateCandidateTransition`, `ValidateWorkItemTransition`, `ValidateTaskTransition`, `ValidateDeliveryTransition`) so no code path can silently jump illegal states.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/domain/... -v`
Expected: PASS (3 tests).

```bash
git add internal/domain/
git commit -m "feat(domain): add unified Möbius entities and state-transition guards"
```

---

### Task 3: SQLite WAL Event Store, Mailboxes & Advisory Locks

**Files:**
- Create: `internal/store/sqlite.go`
- Test: `internal/store/sqlite_test.go`

**Step 1: Write the failing store tests**

Create `internal/store/sqlite_test.go` covering:
1. `TestStore_EventReplayAndSequence` — appends 3 events, replays `EventsSince(1)` returning seq 2 and 3 in strict ascending order.
2. `TestStore_SignalIdempotency` — inserts `SignalIn` with the same `idempotency_key` twice; returns the original record on the second insert without duplicating rows or events.
3. `TestStore_MailboxOneShotAck` — enqueues `STEER` message for `sess_1`; `PopNextUrgent("sess_1")` delivers it once and marks `delivered_at`, so the second call returns `nil` (preventing hook deny loops!).
4. `TestStore_AdvisoryLockConflict` — `sess_1` acquires lock on `repo:/a/b.go`; `sess_2` trying to lock `repo:/a/b.go` receives `ErrLockConflict` with holder info; after TTL expiry or unlock, `sess_2` succeeds.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/store/... -v`
Expected: FAIL.

**Step 3: Implement `internal/store/sqlite.go`**

Key schema tables (applied in WAL mode with `PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`):
- `events(seq INTEGER PRIMARY KEY AUTOINCREMENT, topic TEXT, type TEXT, actor_id TEXT, correlation_id TEXT, payload_json TEXT, created_at TEXT)`
- `signals(id TEXT PRIMARY KEY, idempotency_key TEXT UNIQUE, source TEXT, source_ref TEXT, kind TEXT, severity_hint TEXT, status TEXT, payload_json TEXT, created_at TEXT)`
- `candidates(id TEXT PRIMARY KEY, status TEXT, priority INTEGER, rationale TEXT, signal_ids_json TEXT, payload_json TEXT, created_at TEXT, updated_at TEXT)`
- `work_items(id TEXT PRIMARY KEY, candidate_id TEXT, status TEXT, title TEXT, payload_json TEXT, created_at TEXT, updated_at TEXT)`
- `tasks(id TEXT PRIMARY KEY, work_item_id TEXT, status TEXT, size TEXT, priority INTEGER, depends_on_json TEXT, arsenal_id TEXT, session_id TEXT, repo_root TEXT, branch TEXT, payload_json TEXT, created_at TEXT, updated_at TEXT)`
- `deliveries(id TEXT PRIMARY KEY, idempotency_key TEXT UNIQUE, work_item_id TEXT, status TEXT, deploy_slot_state TEXT, payload_json TEXT, created_at TEXT, updated_at TEXT)`
- `sessions(session_id TEXT PRIMARY KEY, harness TEXT, mode TEXT, role TEXT, arsenal_id TEXT, task_id TEXT, repo_root TEXT, branch TEXT, active_files_json TEXT, last_seen_at TEXT)`
- `mailbox_messages(id TEXT PRIMARY KEY, to_session TEXT, from_actor TEXT, urgency TEXT, body TEXT, delivered_at TEXT, acked_at TEXT, expires_at TEXT, created_at TEXT)`
- `advisory_locks(resource_key TEXT PRIMARY KEY, owner_session TEXT, task_id TEXT, expires_at TEXT)`
- `dead_letters(id TEXT PRIMARY KEY, kind TEXT, payload_json TEXT, last_error TEXT, attempts INTEGER, created_at TEXT)`

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/store/... -v`
Expected: PASS (4 tests).

```bash
git add internal/store/
git commit -m "feat(store): add SQLite WAL event log, idempotency, mailboxes, and locks"
```

---

### Task 4: Replayable Event Bus Broker

**Files:**
- Create: `internal/bus/broker.go`
- Test: `internal/bus/broker_test.go`

**Step 1: Write the failing broker test**

Create `internal/bus/broker_test.go`:
- `TestBroker_ReplayThenLive` — publishes 2 events before subscribing with `sinceSeq=0`, then publishes event 3 live; subscriber receives seq 1, 2, 3 strictly in order with no duplicates and no gaps.
- `TestBroker_SlowConsumerDoesNotBlockPublisher` — verifies bounded subscriber buffer + clean context cancellation.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/bus/... -v`
Expected: FAIL.

**Step 3: Implement `internal/bus/broker.go`**

`Broker` wraps `*store.Store`: `Publish(ctx, ev)` atomically writes to SQLite (`AppendEvent`) and fans out the assigned `seq` to live subscribers; `Subscribe(ctx, sinceSeq)` replays `EventsSince(sinceSeq)` first, deduplicates overlap around the handoff `seq`, and streams live events until `ctx.Done()`.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/bus/... -v`
Expected: PASS.

```bash
git add internal/bus/
git commit -m "feat(bus): add replayable SQLite-backed pub/sub event broker"
```

---

## Phase 2: Arsenal, Magazine Awareness & Deterministic Control Engine

### Task 5: Arsenal Registry & Magazine (Quota) Probes

**Files:**
- Create: `internal/arsenal/probe.go`
- Create: `internal/arsenal/registry.go`
- Test: `internal/arsenal/registry_test.go`

**Step 1: Write the failing arsenal & magazine tests**

Create `internal/arsenal/registry_test.go`:
1. `TestRegistry_LowMagGunSkippedForLargeTaskUsedForSmall` — `claude_worker` has `remaining_pct=18, reserve_floor=10` (usable=8%, wait: let's test `remaining_pct=22, reserve_floor=10` → usable=12%, `S` needs 10%, `L` needs 45%); `agy_worker` has `remaining_pct=82, reserve_floor=10` (usable=72%). Assert `SelectForTask(SizeL)` picks `agy_worker`, while `SelectForTask(SizeS, preferTags=["backend"])` can still pick `claude_worker`.
2. `TestRegistry_ThreeTierMagazineFallback` — verifies Measured probe overrides Estimated ledger, Estimated ledger kicks in when probe returns `unknown`, and Reactive `MarkRateLimited(arsenalID, resetAt)` drops usable magazine to `0%` immediately until `resetAt`.
3. `TestRegistry_InteractiveSessionCountsTowardSlots` — registering an interactive `claude` session consumes 1 slot when `count_interactive_sessions = true`, reducing free slots accurately in `PlateSnapshot`.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/arsenal/... -v`
Expected: FAIL.

**Step 3: Implement `internal/arsenal/probe.go` and `internal/arsenal/registry.go`**

- `QuotaProbe` interface: `Probe(ctx context.Context) (domain.MagazineStatus, error)` with:
  - `CommandProbe` (runs custom user probe command with strict timeout, parses `MagazineStatus` JSON).
  - `LedgerProbe` (estimates remaining % from rolling local turn/token burn against `soft_budget_turns`).
  - `BuiltinClaudeProbe` & `BuiltinAgyProbe` (invokes official CLI status/usage command when available; falls back cleanly to `LedgerProbe` without failing).
- `Registry`: computes `PlateSnapshot`, `EligibleArsenals(size, tags)`, `RecordTurnBurn(arsenalID, turns)`, `MarkRateLimited(arsenalID, resetAt)`, and `CheckLowMag(arsenalID, lowMagPct)`.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/arsenal/... -v`
Expected: PASS (3 tests).

```bash
git add internal/arsenal/
git commit -m "feat(arsenal): add slot tracking, 3-tier magazine probes, and size-aware matching"
```

---

### Task 6: Policy Gate Evaluator & Extensible Deploy Slot

**Files:**
- Create: `internal/engine/policy.go`
- Create: `internal/engine/deploy_slot.go`
- Test: `internal/engine/policy_test.go`

**Step 1: Write the failing policy & deploy-slot tests**

Create `internal/engine/policy_test.go`:
1. `TestPolicyGate_FeatureRequiresHuman_CriticalBugAutoPromotes` — `kind=feature, severity=medium` evaluates to `GateDecisionAwaitHuman`; `kind=bug, severity=critical` evaluates to `GateDecisionAutoPromote` under default policy.
2. `TestDeploySlot_V1NoopPassesThroughToDeliveryOut` — `NoopV1DeploySlot.OnDelivered(ctx, delivery)` returns `DeploySlotSkippedV1` cleanly so the engine emits `DeliveryOut` immediately without blocking.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/engine/... -v`
Expected: FAIL.

**Step 3: Implement `internal/engine/policy.go` and `internal/engine/deploy_slot.go`**

- `PolicyEvaluator.EvaluatePromotion(candidate, signals)` → `AutoPromote | AwaitHuman` + reason string.
- `DeploySlot` interface:
  ```go
  type DeploySlot interface {
      Name() string
      OnDelivered(ctx context.Context, d domain.Delivery) (domain.DeploySlotState, error)
  }
  ```
  plus `NoopV1DeploySlot` (and future webhook/command deploy plugins implement the same interface).

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/engine/... -v`
Expected: PASS.

```bash
git add internal/engine/policy.go internal/engine/deploy_slot.go internal/engine/policy_test.go
git commit -m "feat(engine): add Policy Gate evaluator and v1 no-op DeploySlot contract"
```

---

### Task 7: Deterministic Control Engine (Intents, Locks & Low-Mag Auto-Steer)

**Files:**
- Create: `internal/engine/engine.go`
- Test: `internal/engine/engine_test.go`

**Step 1: Write the failing engine tests**

Create `internal/engine/engine_test.go`:
1. `TestEngine_IngestSignalAndPromoteFlow` — `IngestSignal` → Outer Intent `propose_candidate` → Policy Gate puts feature in `awaiting_gate` → `DecideGate(approve)` creates `WorkItem` and emits `inner.work_item` event.
2. `TestEngine_DispatchRejectsBranchCollision` — dispatching two writable tasks onto the same `(repo_root, branch)` rejects the second with `ErrBranchLockConflict` and emits `bus.conflict`.
3. `TestEngine_LowMagEmitsAutomaticSteer` — when an active session's arsenal drops below `low_mag_steer_pct`, `Engine.HandleToolActivity` enqueues a `STEER` mailbox message advising checkpoint + handoff.
4. `TestEngine_AllTasksMergedClosesMobiusLoop` — marking final task `merged` assembles `Delivery`, calls `DeploySlot`, and publishes `bus.delivery` with `DeliveryOut` pointing back to original `SignalIn` `reply_targets`.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/engine/... -v`
Expected: FAIL.

**Step 3: Implement `internal/engine/engine.go`**

Central deterministic orchestrator holding `*store.Store`, `*bus.Broker`, `*arsenal.Registry`, `*PolicyEvaluator`, and `DeploySlot`. Every mutation validates state transitions, enforces idempotency keys, writes atomically to SQLite, and publishes typed events to the broker.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/engine/... -v`
Expected: PASS.

```bash
git add internal/engine/engine.go internal/engine/engine_test.go
git commit -m "feat(engine): implement deterministic control engine for Möbius lifecycle"
```

---

## Phase 3: Local Daemon Transport, Dual-Seam Harness Bridge & MCP Server

### Task 8: `mobiusd` Unix Socket + HTTP/WebSocket Server & Fast Client

**Files:**
- Create: `internal/ipc/protocol.go`
- Create: `internal/ipc/server.go`
- Create: `internal/ipc/client.go`
- Test: `internal/ipc/server_test.go`

**Step 1: Write the failing IPC tests**

Create `internal/ipc/server_test.go`:
1. `TestIPC_HookRoundTripUnder15ms` — starts server on temp Unix socket, sends `HookRequest` via `Client` with 50ms timeout, verifies `<15ms` local RTT and returned `STEER` message.
2. `TestIPC_HTTPPostSignalAndWebSocketReplay` — `POST /v1/signals`, opens `WS /v1/stream?since=0`, verifies live + replayed JSON events arrive over WebSocket.
3. `TestIPC_GateDecisionEndpoint` — `POST /v1/gates/{id}/decide` approves candidate and returns created `WorkItem`.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/ipc/... -v`
Expected: FAIL.

**Step 3: Implement `internal/ipc/{protocol,server,client}.go`**

- Unix socket listener (`net.Listen("unix", sockPath)` with `0600` permissions) serving JSON-over-HTTP fast path for `/internal/hook`, `/internal/mcp/*`.
- Local TCP HTTP listener (`127.0.0.1:7744`) serving:
  - `GET /healthz`
  - `POST /v1/signals` (unified `SignalIn`)
  - `GET /v1/events?since=<seq>` & `GET /v1/stream?since=<seq>` (WebSocket via `github.com/coder/websocket`)
  - `POST /v1/gates/{candidateID}/decide`
  - `GET /v1/plate` (live `PlateSnapshot` + Arsenal magazines)
  - `GET /v1/deliveries`
- `Client` with strict configurable timeout (`50ms` default for hooks) over Unix domain socket.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/ipc/... -v`
Expected: PASS.

```bash
git add internal/ipc/
git commit -m "feat(ipc): add Unix socket fast path and local HTTP/WS streaming API"
```

---

### Task 9: `mobius hook` Shim (Seam A — Claude Code & Antigravity)

**Files:**
- Create: `internal/hook/shim.go`
- Test: `internal/hook/shim_test.go`

**Step 1: Write the failing hook shim tests**

Create `internal/hook/shim_test.go`:
1. `TestHookShim_AgyPreToolUseCamelCaseSteer` — feeds real live-verified `agy` camelCase protojson (`toolCall: { id, name: "edit_file", args: { Path: "a.go" } }, conversationId: "c1"`), verifies `STEER` returns `{"decision":"deny","reason":"[MOBIUS STEER] ..."}` once, and the very next call returns `{"decision":"allow"}`.
2. `TestHookShim_ClaudePostToolUseAdditionalContext` — feeds Claude Code `PostToolUse` JSON, verifies `STEER` returns `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"[MOBIUS STEER] ..."}}`.
3. `TestHookShim_ClaudeAndAgyPreempt` — verifies `PREEMPT` returns `deny` on `PreToolUse` for both harnesses.
4. `TestHookShim_InteractiveFailOpenWhenDaemonDown` — points client at nonexistent socket with `MOBIUS_MANAGED=""`, verifies exit code `0` and empty/allow stdout within 50ms (never bricks interactive terminals!).
5. `TestHookShim_ManagedFailClosedWhenDaemonDown` — points client at nonexistent socket with `MOBIUS_MANAGED="1"`, verifies deny/error so unattended factory runs don't continue unguarded.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/hook/... -v`
Expected: FAIL.

**Step 3: Implement `internal/hook/shim.go`**

Handles `--harness claude|agy` and `--event pre|post`, extracts session ID (`MOBIUS_SESSION_ID` env → fallback `conversationId` / `session_id`), tool name, and touched file paths (normalizing `edit_file`, `write_file`, `run_command`, `Edit`, `Write`, `Bash`), posts to `mobiusd` over Unix socket with 50ms timeout, and formats exact harness-native JSON stdout.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/hook/... -v`
Expected: PASS (5 tests).

```bash
git add internal/hook/
git commit -m "feat(hook): implement dual-harness Claude/agy hook shim with one-shot steering"
```

---

### Task 10: `mobius mcp` Stdio JSON-RPC 2.0 Server (Seam B)

**Files:**
- Create: `internal/mcp/server.go`
- Test: `internal/mcp/server_test.go`

**Step 1: Write the failing MCP server tests**

Create `internal/mcp/server_test.go`:
1. `TestMCP_InitializeAndToolsList` — sends JSON-RPC `initialize` + `tools/list` over in-memory pipe; asserts all worker & manager tools are declared with valid JSON schemas.
2. `TestMCP_SendAndReadInboxRoundTrip` — Session A calls `tools/call` `mobius_send(to="sess_b", urgency="steer", body="check schema")`; Session B calls `mobius_inbox(ack=true)` and receives the message.
3. `TestMCP_ManagerIntentValidation` — calling `mobius_inner_intent` forwards typed intent to `mobiusd` and returns structured validation errors on invalid transitions.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/mcp/... -v`
Expected: FAIL.

**Step 3: Implement `internal/mcp/server.go`**

Clean newline-delimited JSON-RPC 2.0 stdio MCP server forwarding tool invocations over `ipc.Client` to `mobiusd`:
- Worker tools: `mobius_whoami`, `mobius_bind_task`, `mobius_send`, `mobius_inbox`, `mobius_status`, `mobius_lock`, `mobius_unlock`, `mobius_report_delivery`.
- Manager tools: `mobius_outer_intent`, `mobius_inner_intent`, `mobius_plate_snapshot`.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/mcp/... -v`
Expected: PASS (3 tests).

```bash
git add internal/mcp/
git commit -m "feat(mcp): implement stdio MCP server for cross-harness messaging and intents"
```

---

### Task 11: Dual-Manifest Harness Plugin Bundle & Live Hook Verification Spikes

**Files:**
- Create: `plugins/harness/plugin.json`
- Create: `plugins/harness/hooks.json`
- Create: `plugins/harness/.claude-plugin/plugin.json`
- Create: `plugins/harness/hooks/hooks.json`
- Create: `scripts/spikes/spike_claude_hooks.sh`
- Create: `scripts/spikes/spike_agy_hooks.sh`

**Step 1: Author dual-manifest plugin files**

- `plugins/harness/plugin.json` & `plugins/harness/hooks.json` (root manifests for `agy`, matching live-verified dual-manifest packaging: `PreToolUse` and `PostToolUse` invoking `mobius hook --harness agy --event pre|post`).
- `plugins/harness/.claude-plugin/plugin.json` & `plugins/harness/hooks/hooks.json` (Claude Code manifests invoking `mobius hook --harness claude --event pre|post`).

**Step 2: Write Tier-2 throwaway spike scripts**

- `scripts/spikes/spike_claude_hooks.sh`: creates throwaway `/tmp` settings JSON, runs `claude -p ... --settings /tmp/... < /dev/null`, measures `mobius hook` latency (<20ms) and verifies secret-word `PostToolUse` `additionalContext` steering.
- `scripts/spikes/spike_agy_hooks.sh`: creates throwaway `/tmp` git repo with `.agents/hooks.json`, runs `agy -p ... < /dev/null`, verifies `PreToolUse` `STEER` delivery + one-shot ack and checks whether `agy` supports `PostToolUse` context injection.

**Step 3: Validate manifests with both CLIs (non-destructive)**

Run:
```bash
claude plugin validate ./plugins/harness
agy plugin validate ./plugins/harness
```
Expected: both pass validation cleanly.

**Step 4: Commit**

```bash
chmod +x scripts/spikes/spike_claude_hooks.sh scripts/spikes/spike_agy_hooks.sh
git add plugins/harness/ scripts/spikes/
git commit -m "feat(plugins): add dual-manifest Claude/agy plugin bundle and hook spikes"
```

---

## Phase 4: Harness Drivers & Hybrid Loop Managers

### Task 12: `HarnessDriver` Interface, `MockDriver` & Debounced `LoopScheduler`

**Files:**
- Create: `internal/driver/driver.go`
- Create: `internal/driver/mock.go`
- Create: `internal/engine/scheduler.go`
- Test: `internal/engine/scheduler_test.go`

**Step 1: Write the failing scheduler tests**

Create `internal/engine/scheduler_test.go`:
1. `TestLoopScheduler_DebouncesBurstSignals` — fires 5 `outer.signal` events within 20ms with 50ms debounce; asserts Outer Manager wakes **once** with the batched trigger.
2. `TestLoopScheduler_ImmediateWakeOnCritical` — `severity_hint=critical` bypasses debounce and wakes immediately.
3. `TestLoopScheduler_CircuitBreakerCapsHourlyWakes` — exceeds `max_wakes_per_hour`, verifies further wakes are suppressed with a `bus.system` circuit-open event instead of spinning runaway tokens.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/engine -run TestLoopScheduler -v`
Expected: FAIL.

**Step 3: Implement `internal/driver/driver.go`, `internal/driver/mock.go`, and `internal/engine/scheduler.go`**

- `HarnessDriver` interface: `Spawn(ctx, SpawnSpec) (RunHandle, error)`, `Resume(ctx, sessionID, prompt) (RunHandle, error)`, `Cancel(ctx, sessionID) error`, `ProbeQuota(ctx) (domain.MagazineStatus, error)`.
- `MockDriver`: programmable deterministic driver for 0-token tests (simulates tool calls, lock conflicts, quota drops, `STEER` reactions, and PR deliveries).
- `LoopScheduler`: subscribes to `bus.Broker`, applies per-loop debounce + critical bypass + rolling 1-hour wakeup circuit breaker + dead-letter logging on manager failures.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/driver/... ./internal/engine/... -v`
Expected: PASS.

```bash
git add internal/driver/driver.go internal/driver/mock.go internal/engine/scheduler.go internal/engine/scheduler_test.go
git commit -m "feat(scheduler): add HarnessDriver contract, MockDriver, and circuit-broken LoopScheduler"
```

---

### Task 13: Live `ClaudeDriver` & `AgyDriver` (Seam C)

**Files:**
- Create: `internal/driver/claude.go`
- Create: `internal/driver/agy.go`
- Test: `internal/driver/drivers_test.go`

**Step 1: Write the failing driver unit tests (command-builder + stderr/rate-limit parser)**

Create `internal/driver/drivers_test.go`:
1. `TestClaudeDriver_BuildsHeadlessCommandWithMobiusEnv` — verifies `claude -p ... --output-format stream-json`, `--resume` when resuming, `stdin = /dev/null` (macOS 3s stdin hang fix), and injected `MOBIUS_SESSION_ID`, `MOBIUS_SOCK`, `MOBIUS_MANAGED=1`.
2. `TestAgyDriver_BuildsHeadlessCommandWithMobiusEnv` — verifies `agy -p ...`, `stdin = /dev/null`, and Mobius env vars.
3. `TestDrivers_DetectRateLimitStderr` — feeds 429 / quota-exhausted stderr lines and verifies driver emits `RateLimitSignal{ResetAt}` back to `arsenal.Registry`.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/driver/... -v`
Expected: FAIL.

**Step 3: Implement `internal/driver/claude.go` and `internal/driver/agy.go`**

Both drivers use injectable `exec.CommandContext` factories (for clean unit testing without real API spend), enforce explicit process timeouts, stream stdout/stderr line-by-line to detect rate-limit / quota exhaustion, never log secret env vars, and cleanly cancel process groups on `PREEMPT` grace-timeout expiry.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/driver/... -v`
Expected: PASS.

```bash
git add internal/driver/claude.go internal/driver/agy.go internal/driver/drivers_test.go
git commit -m "feat(driver): add Claude Code and Antigravity headless harness drivers"
```

---

### Task 14: Outer & Inner Loop Manager Runners & Snapshot Builders

**Files:**
- Create: `internal/manager/prompts.go`
- Create: `internal/manager/runner.go`
- Test: `internal/manager/runner_test.go`

**Step 1: Write the failing manager runner tests**

Create `internal/manager/runner_test.go`:
1. `TestOuterManager_TriagesBatchAndProposesCandidate` — wakes Outer Manager via `MockDriver` with 2 related `SignalIn`s; asserts prompt snapshot includes both signals (and zero raw secrets) and executing the returned `propose_candidate` intent creates a `Candidate` in `awaiting_gate`.
2. `TestInnerManager_SnapshotIncludesArsenalMagazinesAndPlate` — wakes Inner Manager on greenlit `WorkItem`; asserts snapshot JSON includes per-arsenal `remaining_pct`, `slots_available`, `active_tasks`, and `ready_queue`, and returned `decompose_work_item` + `dispatch` intents schedule `SizeL` task onto the fuller magazine.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/manager/... -v`
Expected: FAIL.

**Step 3: Implement `internal/manager/prompts.go` and `internal/manager/runner.go`**

- `BuildOuterSnapshot(store, triggerEvents)` — compact, bounded JSON snapshot (unclustered signals, active candidates, pending deliveries).
- `BuildInnerSnapshot(store, registry, triggerEvents)` — compact JSON snapshot (arsenal slots + magazines, active plate, ready queue, recent conflicts).
- `Runner`: invoked by `LoopScheduler`, spawns/resumes the designated manager harness with read-only + `mobius_*_intent` MCP tools, enforces turn/time budget, and records dead-letter entry on timeout/error.

**Step 4: Run test to verify pass and commit**

Run: `go test ./internal/manager/... -v`
Expected: PASS.

```bash
git add internal/manager/
git commit -m "feat(manager): add Outer and Inner Loop Manager snapshot builders and runners"
```

---

## Phase 5: Operator CLI, Mock Adapter Kit & Full Möbius Simulation Suite

### Task 15: Single `mobius` CLI Binary & Reference Mock Adapter Kit

**Files:**
- Create: `internal/mockkit/adapter.go`
- Create: `cmd/mobius/main.go`
- Create: `mobius.example.toml`
- Test: `internal/mockkit/adapter_test.go`

**Step 1: Write the failing mock adapter kit test**

Create `internal/mockkit/adapter_test.go`:
- `TestMockAdapter_PushMultiSourceSignalsAndReceiveDeliveryOut` — starts `mobiusd` on temp socket/port, pushes synthetic `slack` + `jira-cross-team` + `social` `SignalIn` payloads via `mockkit.Adapter`, subscribes to `WS /v1/stream`, triggers delivery, and asserts `mockkit.Adapter` receives matching `DeliveryOut`.

**Step 2: Run test to verify it fails**

Run: `go test ./internal/mockkit/... -v`
Expected: FAIL.

**Step 3: Implement `internal/mockkit/adapter.go`, `cmd/mobius/main.go`, and `mobius.example.toml`**

Subcommands in `cmd/mobius/main.go`:
- `mobius daemon [--config mobius.toml]`
- `mobius hook --harness <claude|agy> --event <pre|post>`
- `mobius mcp`
- `mobius status` / `mobius arsenal` / `mobius watch` (live WS event tail)
- `mobius gate list | approve <candidate_id> | defer <candidate_id> | reject <candidate_id>`
- `mobius signal push --file <signal.json>`
- `mobius mock scenario --name <feature-flow|p0-preempt|low-mag-handoff>` (built-in multi-source mock traffic + delivery listener, also serving as adopter reference code).

**Step 4: Build and test**

Run:
```bash
go test ./internal/mockkit/... -v
go build -o /tmp/mobius ./cmd/mobius && /tmp/mobius --help && rm /tmp/mobius
```
Expected: tests PASS, static binary builds cleanly and prints subcommand help.

**Step 5: Commit**

```bash
git add internal/mockkit/ cmd/mobius/ mobius.example.toml
git commit -m "feat(cli): add single mobius binary and reference Mock Outer Adapter kit"
```

---

### Task 16: Tier-1 Full Möbius Simulation Integration Suite & Verification Gate

**Files:**
- Create: `internal/integration/mobius_e2e_test.go`
- Create: `docs/runbooks/local-e2e-sandbox.md`

**Step 1: Write the full 0-token Möbius simulation integration tests**

Create `internal/integration/mobius_e2e_test.go` exercising the **entire real binary stack** (`store` + `bus` + `arsenal` + `engine` + `ipc` + `hook` + `mcp` + `manager` + `mockkit` + `MockDriver`):
1. `TestMobiusE2E_FullFeatureCycleWithMagazineRouting`:
   - Mock adapters push 2 related signals (Slack + cross-team Jira).
   - Outer Manager wakes (debounced), clusters into 1 `Candidate` (`awaiting_gate`).
   - Human approves via `POST /v1/gates/{id}/decide` → `WorkItem` created.
   - Inner Manager wakes, sees `claude_worker` at `18%` mag and `agy_worker` at `82%` mag, decomposes into Task A (`SizeL`) + Task B (`SizeS`).
   - Deterministic scheduler routes Task A (`L`) → `agy_worker` and Task B (`S`) → `claude_worker`.
   - `agy_worker` calls MCP `mobius_send(to=claude_session, urgency=steer, ...)` → `claude_worker`'s next `mobius hook` receives the `STEER` once (and proceeds cleanly on the following tool call).
   - Both tasks merge → `NoopV1DeploySlot` passes through (`skipped_v1`) → `DeliveryOut` delivered over WS to Mock Outer Adapter!
2. `TestMobiusE2E_P0PreemptAndLowMagBatonPass`:
   - Active `SizeL` task drops below `low_mag_steer_pct` → automatic `STEER` delivered via hook → worker checkpoints and yields → Inner Manager hands remaining work to fuller harness.
   - P0 incident arrives (`severity_hint=critical`) → auto-promoted by Policy Gate → `PREEMPT` steer interrupts lowest-priority worker cleanly.

**Step 2: Run full test suite with race detector**

Run:
```bash
go test -race -count=1 ./...
```
Expected: ALL packages PASS with 0 race conditions.

**Step 3: Run Tier-2 live hook verification spikes (Claude Code + `agy`)**

Run:
```bash
go build -o /tmp/mobius ./cmd/mobius
PATH="/tmp:$PATH" bash scripts/spikes/spike_claude_hooks.sh
PATH="/tmp:$PATH" bash scripts/spikes/spike_agy_hooks.sh
rm /tmp/mobius
```
Expected: both spikes confirm live hook payload parsing, <20ms hook latency, and one-shot `STEER` delivery without touching global user settings.

**Step 4: Document Tier-3 sandbox E2E runbook and commit**

Write `docs/runbooks/local-e2e-sandbox.md` detailing the manual sandbox run (`mobius daemon` + `mobius mock scenario` + real Claude/`agy` workers on a throwaway repo).

```bash
git add internal/integration/ docs/runbooks/
git commit -m "test(integration): add full Möbius simulation suite and E2E sandbox runbook"
```
