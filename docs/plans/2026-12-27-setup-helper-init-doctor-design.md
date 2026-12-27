# Early-Adopter Setup Helper (`mobius init` & `mobius doctor`) Design

**Date:** 2026-12-27
**Status:** Approved (PR #3)
**Branch:** `feat/setup-helper-init-doctor`

---

## 1. Goal & Boundaries

Provide a guided, safe, zero-friction onboarding and diagnostic experience for early adopters installing `mobius-strip` on a developer workstation:
- **Global-only canonical factory home (`~/.mobius/`):** one local control plane (`~/.mobius/mobius.toml`, `~/.mobius/mobius.db`, `~/.mobius/mobius.sock`, `~/.mobius/plugins/harness/`) across all repositories. `mobius daemon` auto-loads `~/.mobius/mobius.toml` when `--config` is omitted.
- **Transactional opt-in wiring:** previews every diff/command, creates timestamped `.bak.<ts>` backups before mutating any user-level Claude Code or Antigravity (`agy`) config, preserves all unrelated user entries, and supports clean rollback (`mobius init --uninstall-hooks`).
- **Fast verifiable health (`mobius doctor`):** read-only diagnostics + `<1s` zero-token real round-trip smoke check (ephemeral `mobiusd` + `mobius mcp` + `mobius hook` latency + mock signal→`GatePromptOut`), plus an explicit opt-in `--live-llm` CLI auth probe.

---

## 2. Components (`internal/setup` + `plugins/embed.go` + `cmd/mobius`)

### 2.1 Environment Detection (`internal/setup/detect.go`)
- Resolves `mobius` executable (`LookPath("mobius")` vs `os.Executable()`), recording whether `mobius` is on `PATH`.
- Probes `claude --version` and `agy --version` (3 s timeout each, injectable runner for unit tests).
- Checks macOS 104-byte Unix `sun_path` limit on `~/.mobius/mobius.sock`; falls back to `/tmp/mobius-<uid>.sock` if home path is too long.

### 2.2 Embedded Dual-Manifest Plugin Bundle (`plugins/embed.go` + `internal/setup/bundle.go`)
- Embeds `plugins/harness/` directly via `//go:embed` (single source of truth — zero duplicated manifests).
- `MaterializePluginBundle(destDir, mobiusCmd)` writes the dual-manifest files into `~/.mobius/plugins/harness/`, substituting `mobiusCmd` when `mobius` is not on `PATH` so hooks work from any location.

### 2.3 Transactional Harness Wiring & Rollback (`internal/setup/patch.go`)
Every JSON edit follows: **read & preserve unknown keys → diff preview & confirm → timestamped backup (`.bak.<YYYYMMDD-HHMMSS>`) → JSON re-validate & atomic rename**.
- **Claude Code:**
  - MCP: official `claude mcp add -s user mobius -- <mobius-cmd> mcp` (never directly mutates volatile `~/.claude.json`); rollback uses `claude mcp remove -s user mobius`.
  - Hooks: idempotent merge of `PreToolUse` / `PostToolUse` entries (`<mobius-cmd> hook --harness claude --event pre|post`) into `~/.claude/settings.json` (deduplicated by `mobius hook --harness claude`).
- **Antigravity (`agy`):**
  - MCP: idempotent merge of `mcpServers.mobius` into `~/.gemini/config/mcp_config.json` (and syncs `~/.gemini/antigravity/mcp_config.json` if that file already exists).
  - Hooks: idempotent merge of top-level `"mobius-strip"` block into `~/.gemini/config/hooks.json`, preserving sibling hooks (e.g. `rtk-rewrite`).
- **Rollback (`mobius init --uninstall-hooks`):** removes only Mobius-owned keys/MCP registrations while keeping `~/.mobius/mobius.toml` and SQLite history intact.

### 2.4 Guided Wizard (`internal/setup/init.go`)
- `mobius init [--yes] [--dry-run] [--force] [--wire-harnesses=auto|ask|none] [--uninstall-hooks]`
- Auto-assigns Outer/Inner loop tags:
  - Both `claude` & `agy`: `claude_worker` (`["outer", "triage", "backend", "tests"]`), `agy_worker` (`["inner", "orchestrator", "architecture", "frontend"]`).
  - Single harness: tags that arsenal `["outer", "inner", "general"]`.
  - Zero harnesses: offers `claude`, `agy`, or `mock` template.
- Optional 32-byte random `api_token` stored in `~/.mobius/mobius.toml` (`0600` perms, never logged).
- Validates rendered TOML via `config.Parse` before atomic write, then runs `mobius doctor` automatically.

### 2.5 Read-Only Diagnostics & Smoke Suite (`internal/setup/doctor.go`)
- `mobius doctor [--config <path>] [--smoke=true|false] [--live-llm] [--json]`
- Static checks: `binary.path`, `config.valid` (including `0600` warning when secrets/tokens are configured), `paths.socket_and_db` (writability + `<= 100` byte `sun_path`), `harness.<name>`, `wiring.<name>`, `daemon.live`.
- Zero-token real smoke checks (`--smoke`, default ON, ephemeral `/tmp/mb-doc-*` dir, cleaned up on exit):
  1. `smoke.mcp_handshake` — stdio `mcp.Server` `initialize` + `tools/list` (11 tools).
  2. `smoke.hook_latency` — `hook.Run` per configured harness (<50 ms RTT + one-shot `STEER`).
  3. `smoke.signal_to_gate` — `mockkit.Adapter` pushes untrusted signal → Candidate → `GatePromptOut` over `WS /v1/stream` (`bus.gate`).
- Opt-in `--live-llm` probe (default OFF): 20 s bounded headless probe per configured harness (`claude -p` / `agy -p`, `< /dev/null`) checking auth & responsiveness without logging env/secrets.
