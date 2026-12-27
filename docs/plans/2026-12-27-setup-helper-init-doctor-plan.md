# Setup Helper (`mobius init` & `mobius doctor`) Implementation Plan

> **For Claude:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal:** Build `mobius init` (guided global setup, embedded plugin extraction, safe opt-in Claude/`agy` wiring with backups & rollback) and `mobius doctor` (read-only diagnostics, <1 s zero-token real smoke check, opt-in `--live-llm` probe), plus `~/.mobius/mobius.toml` daemon auto-discovery.

**Architecture:** New `internal/setup` package (with zero-mutation `t.TempDir()` fake-`$HOME` testability via injected `Env` / `CmdRunner`), root `plugins/embed.go` embedding `plugins/harness/` as single source of truth, and thin CLI wiring in `cmd/mobius/main.go`.

**Tech Stack:** Go 1.26+, stdlib (`embed`, `bufio`, `crypto/rand`, `encoding/json`, `os/exec`), existing internal packages (`config`, `store`, `bus`, `arsenal`, `engine`, `ipc`, `hook`, `mcp`, `mockkit`).

**Design Reference:** `docs/plans/2026-12-27-setup-helper-init-doctor-design.md`

---

## Plan Grill Check
- Zero new external dependencies.
- Zero real `$HOME` mutations in tests (all tests pass `HomeDir: t.TempDir()` and mock `CmdRunner`).
- Every file edit creates a timestamped `.bak.<ts>` backup and writes via temp-file + atomic rename.
- No secret/token values ever printed to logs or JSON doctor output.

---

## Tasks

### Task 1: Embedded Plugin Bundle & Environment Detection
- **Files:** `plugins/embed.go`, `internal/setup/detect.go`, `internal/setup/bundle.go`, `internal/setup/detect_test.go`
- **Action:**
  - Create `plugins/embed.go` exporting `//go:embed harness` `HarnessFS embed.FS`.
  - Create `internal/setup/detect.go` with injectable `CmdRunner` (`Run(ctx, name, args...) (stdout, stderr, err)` + `LookPath(file) (string, error)`), `DetectEnv(ctx, homeDir, runner)` returning `EnvReport` (mobius path, `OnPath`, `Claude` & `Agy` presence + versions, default `~/.mobius/mobius.toml` exists, macOS 104-byte socket path check + `/tmp/mobius-<uid>.sock` fallback).
  - Create `internal/setup/bundle.go` with `MaterializePluginBundle(destDir, mobiusCmd string) ([]string, error)` extracting `plugins.HarnessFS` into `destDir` and substituting `"mobius hook"` with `<mobiusCmd> hook` when `mobiusCmd != "mobius"`.
- **Verify:** `go test -race ./internal/setup -run "TestDetect|TestBundle" -v`

### Task 2: Transactional JSON Patcher, Claude/`agy` Wiring & Rollback
- **Files:** `internal/setup/patch.go`, `internal/setup/patch_test.go`
- **Action:**
  - Implement atomic backup-and-write JSON patcher (`ApplyJSONPatch(path, mutator, dryRun)` returning `PatchPlan{Path, Action, DiffPreview, BackupPath}`) preserving all unrelated keys, creating `<path>.bak.<YYYYMMDD-HHMMSS>` (unique suffix if collision), re-validating JSON, and atomically renaming.
  - Implement `WireClaude(ctx, homeDir, mobiusCmd, runner, dryRun)` & `UnwireClaude(...)`:
    - MCP: `claude mcp add -s user mobius -- <mobiusCmd> mcp` (and `claude mcp remove -s user mobius` on uninstall).
    - Hooks: idempotent merge/removal of `PreToolUse` & `PostToolUse` entries matching `mobius hook --harness claude` inside `~/.claude/settings.json`.
  - Implement `WireAgy(homeDir, mobiusCmd, dryRun)` & `UnwireAgy(...)`:
    - MCP: idempotent merge/removal of `mcpServers.mobius` in `~/.gemini/config/mcp_config.json` (and `~/.gemini/antigravity/mcp_config.json` when that file exists).
    - Hooks: idempotent merge/removal of top-level `"mobius-strip"` in `~/.gemini/config/hooks.json`, preserving sibling hooks (`rtk-rewrite`).
- **Verify:** `go test -race ./internal/setup -run "TestPatch|TestWire|TestUnwire" -v`

### Task 3: Guided `mobius init` Wizard & Config Generator
- **Files:** `internal/setup/init.go`, `internal/setup/init_test.go`
- **Action:**
  - Implement `RenderConfigTOML(params InitParams) (string, error)` generating clean commented TOML and validating via `config.Parse` before returning.
  - Implement `RunInit(ctx, opts InitOptions, in io.Reader, out io.Writer) error`:
    - Supports `--yes`, `--dry-run`, `--force`, `--wire-harnesses=auto|ask|none`, `--uninstall-hooks`.
    - Handles dual-harness (Claude=outer, `agy`=inner), single-harness (both roles), and zero-harness (`mock` template) detection cleanly.
    - Generates optional 32-byte hex `api_token` (`crypto/rand`, never logged to stdout/events), writes `~/.mobius/mobius.toml` with `0600` perms + `.bak.<ts>` on overwrite.
    - Materializes `~/.mobius/plugins/harness/`, previews & applies harness wiring, and runs `RunDoctor` zero-token check at the end (skipped in `--dry-run` or `--uninstall-hooks`).
- **Verify:** `go test -race ./internal/setup -run "TestInit|TestRenderConfig" -v`

### Task 4: Read-Only `mobius doctor`, Zero-Token Smoke Suite & Opt-In `--live-llm`
- **Files:** `internal/setup/doctor.go`, `internal/setup/doctor_test.go`
- **Action:**
  - Implement `CheckResult` (`ID`, `Status: ok|warn|fail|skip`, `Summary`, `Detail`, `Fix`, `DurationMs`) and `DoctorReport` (`OK bool`, `Checks []CheckResult`).
  - Static checks: `binary.path`, `config.valid` (plus `0600` secret-perm warning), `paths.socket_and_db` (writability + `<=100` byte `sun_path`), `harness.<name>`, `wiring.<name>`, `daemon.live`.
  - Zero-token real smoke checks (`--smoke`, default true): ephemeral `/tmp/mb-doc-*` socket + temp SQLite DB + `127.0.0.1:0` `ipc.Server` testing:
    1. `smoke.mcp_handshake` (stdio `mcp.Server` `initialize` + `tools/list`, asserts 11 tools)
    2. `smoke.hook_latency` (`hook.Run` per configured harness, asserts `<50ms` RTT + one-shot `STEER`)
    3. `smoke.signal_to_gate` (`mockkit.Adapter` pushes untrusted signal → Candidate → `GatePromptOut` over WS `bus.gate`)
  - Opt-in `--live-llm` probe (20 s timeout per configured harness via injectable `CmdRunner`, `< /dev/null`, never printing secrets/env).
  - Clean table renderer (`FormatDoctorReport`) and JSON output.
- **Verify:** `go test -race ./internal/setup/... -v`

### Task 5: CLI Integration (`mobius init`, `mobius doctor`, Daemon Auto-Config) & README
- **Files:** `cmd/mobius/main.go`, `README.md`
- **Action:**
  - Wire `mobius init` and `mobius doctor` subcommands in `cmd/mobius/main.go` and root `--help`.
  - Update `runDaemon`: when `--config` is omitted, check if `~/.mobius/mobius.toml` exists and auto-load it (falling back to `config.Default()` when absent).
  - Update `README.md` Quickstart to lead with `mobius init` and `mobius doctor`.
- **Verify:**
  - `go vet ./...`
  - `go test -race -count=1 ./...`
  - `go build -o /tmp/mobius ./cmd/mobius && /tmp/mobius --help && /tmp/mobius init --dry-run --yes && rm /tmp/mobius`
