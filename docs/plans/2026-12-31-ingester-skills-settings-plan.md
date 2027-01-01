# Outer-Loop Ingester Skills Folder & Shared Harness Settings Implementation Plan

> **For Implementer:** Follow RED/GREEN TDD task-by-task on the shared checkout (`improve-settings`). Write failing tests first, verify failure, implement minimal clean code, verify pass, and leave changes uncommitted for main-thread review.

**Goal:** Replace per-folder `~/.mobius/ingesters/<name>/` configs and per-source UI forms with a seeded `~/.mobius/ingester/` skills directory (`AGENTS.md`, `setting.toml`, `github.md`, `clickup.md`), serial multi-harness (`claude` | `codex` | `agy`) outer execution with per-skill CLI/MCP isolation, and simplified shared-harness Settings across CLI, Herdr, web, and terminal UIs.

**Architecture:** `internal/ingester` seeds and loads `~/.mobius/ingester/{AGENTS.md,setting.toml,*.md}` (backed by `defaults/ingester/`). `internal/driver` + `internal/hook` + `internal/outer` run enabled skills strictly in series through a FIFO queue on the configured `harness` and `model`, resolving declared `mcp_servers` from the user's harness config without mutating global files and setting `MOBIUS_MANAGED=0`. `internal/settings` + Herdr/web/board UIs expose `ingester.{harness,model,schedule}` and `outer.{auto_signal_inner,grading_model}`, while displaying per-source status and errors read-only.

**Tech Stack:** Go 1.24 (`go-toml/v2`, `modernc.org/sqlite`, stdlib), JavaScript (Herdr `gpui-kit`/`gpui-base` mod, Node `node:test`, vanilla browser JS), Bash (`scripts/test-install-container.sh`).

**Design Doc & Contract:** `docs/plans/2026-12-31-ingester-skills-settings-design.md` (AC1–AC6).

---

### Task 1: Embedded Defaults, Seeding, `AGENTS.md` & Frontmatter Loader (`defaults/`, `internal/ingester/`)

**Files:**
- Modify: `defaults/embed.go`
- Delete: `defaults/ingesters/github-issues/ingester.toml`, `defaults/ingesters/github-issues/SKILL.md`
- Create: `defaults/ingester/AGENTS.md`, `defaults/ingester/setting.toml`, `defaults/ingester/github.md`, `defaults/ingester/clickup.md`
- Modify: `internal/ingester/ingester.go`
- Modify: `internal/ingester/ingester_test.go`

**Step 1: Write failing tests in `internal/ingester/ingester_test.go`**
Cover:
- `EnsureSeeded(home)` creates `~/.mobius/ingester/{AGENTS.md,setting.toml,github.md,clickup.md}` (`0700` dir, `0600` files), both sources unchecked (`- [ ]`), and is a no-op once `~/.mobius/ingester/` exists (preserving user edits and NOT recreating a deleted `clickup.md`).
- `LoadConfig(home)` (or `Load(home) → (Config, []Ingester, error)`):
  - Returns default `Config{Harness: "claude", Model: "sonnet", Schedule: 15 * time.Minute}` and unchecked `github`, `clickup` when `~/.mobius/ingester/` is absent (pure read without touching disk).
  - Parses `setting.toml` (`harness` in `claude|codex|agy`, `model` non-empty & not starting with `-`, `schedule >= 1m`, rejects unknown TOML keys).
  - Parses `AGENTS.md` `## Sources` checklist in exact listed order, ignoring fenced ```` ``` ```` / `~~~` blocks and content outside `## Sources`; rejects invalid names, duplicate names, malformed `- [` lines under `## Sources`, and path traversal (`../x.md`, `sub/x.md`, `AGENTS.md`).
  - Parses `<source>.md` frontmatter (`allowed_commands`, `mcp_servers`, `allowed_tools` in both block `- item` and inline `["a", "b"]` list styles, `#` comments, quoted/unquoted values); rejects unknown frontmatter keys or unclosed `---` onto `Ingester.Err` without breaking sibling sources.
  - Validates enabled (`- [x]`) sources require non-empty `allowed_commands` OR non-empty `mcp_servers` (so CLI-only `github.md` and MCP-only `clickup.md` both pass when checked `[x]`).

**Step 2: Run tests to verify RED**
Run: `go test ./internal/ingester/... -v`
Expected: FAIL (missing `EnsureSeeded`, `Config`, new `defaults/ingester` files).

**Step 3: Implement `defaults/ingester/*` and `internal/ingester/ingester.go`**
- Update `defaults/embed.go` to `//go:embed grading.md ingester`.
- Create `defaults/ingester/setting.toml` (`harness = "claude"`, `model = "sonnet"`, `schedule = "15m"`), `AGENTS.md` (`## Sources` with unchecked `github` & `clickup` + `## Adding a Source` authoring guide), `github.md` (`allowed_commands: ["gh issue list", "gh issue view"]` + GitHub prompt), and `clickup.md` (`mcp_servers: ["clickup"]` + ClickUp read-only prompt).
- Expose `ValidHarnesses = []string{"claude", "codex", "agy"}`, `ValidHarness(h string) bool`, `ValidModel(m string) bool`, `SettingsFile`, `Config` (`Dir`, `Harness`, `Model`, `Schedule`, `SettingsOverridden`, `AgentsOverridden`), `Ingester` (`Name`, `File`, `Enabled`, `AllowedCommands`, `MCPServers`, `AllowedTools`, `Skill`, `SkillOverridden`, `Err`), `EnsureSeeded(home string) error`, `DecodeSettingsBytes(data []byte, hasConfig bool) (SettingsFile, error)`, `LoadSettingsBytes(home string, data []byte, hasConfig bool) (Config, error)`, and `Load(home string) (Config, []Ingester, error)`.

**Step 4: Run tests to verify GREEN**
Run: `go test ./internal/ingester/... -v`
Expected: PASS.

---

### Task 2: SQLite `github-issues` → `github` Migration (`internal/store/`)

**Files:**
- Modify: `internal/store/sqlite.go`
- Modify: `internal/store/outer_test.go`

**Step 1: Write failing migration test in `internal/store/outer_test.go`**
- Seed an older SQLite DB containing `signals` with `idempotency_key = "ingester:github-issues:owner/repo#1"` (`payload_json` `"ingester":"github-issues"`, graded `P1`) plus `outer_runs` with `ingester = "github-issues"`, reopen via `store.Open(dbPath)`, and assert:
  - `ListProblems(ctx, "github")` returns `owner/repo#1` with `Ingester == "github"` and `Grade == "P1"`.
  - `ListProblems(ctx, "")` has no duplicate when `UpsertProblem` later upserts `Ingester: "github", SourceRef: "owner/repo#1"`.
  - `LastOuterRun(ctx, "github", "fetch")` returns the migrated run.
  - Also test collision safety: if both `ingester:github-issues:owner/repo#2` and `ingester:github:owner/repo#2` somehow exist before reopen, `Open` succeeds without `UNIQUE constraint failed` and closes/removes the legacy duplicate.

**Step 2: Run test to verify RED**
Run: `go test ./internal/store/... -run TestMigrateGitHubIssues -v`
Expected: FAIL.

**Step 3: Implement `migrateLegacyIngesterNames(db)` in `internal/store/sqlite.go`**
- Run inside a transaction during `Open()` right after `ensureApprovalColumns(db)`.

**Step 4: Run tests to verify GREEN**
Run: `go test ./internal/store/... -v`
Expected: PASS.

---

### Task 3: Multi-Harness Outer Drivers (`claude`, `codex`, `agy`) & Agy Outer Guard Hook (`internal/driver/`, `internal/hook/`, `cmd/mobius/main.go`)

**Files:**
- Modify: `internal/driver/driver.go`
- Modify: `internal/driver/claude.go`
- Modify: `internal/driver/claude_result.go`
- Modify: `internal/driver/agy.go`
- Create: `internal/driver/codex.go`
- Modify: `internal/driver/drivers_test.go`, `internal/driver/claude_result_test.go`
- Modify: `internal/hook/shim.go`, `internal/hook/shim_test.go`
- Modify: `cmd/mobius/main.go` (wire `--outer-guard` flag on `mobius hook`)

**Step 1: Write failing unit tests in `internal/driver/drivers_test.go`, `claude_result_test.go`, and `internal/hook/shim_test.go`**
Cover:
- `RestrictedRun` (generalized from `RestrictedClaude`; keep alias or update callers cleanly):
  - `MOBIUS_MANAGED` defaults to `"0"` when `spec.Restricted != nil` (preventing inner-loop hook lockout), while non-restricted inner-loop runs still set `MOBIUS_MANAGED=1`.
  - `ClaudeDriver`: passes `--tools ""`, `--strict-mcp-config`, `--mcp-config`, `--allowedTools`, `--json-schema`, reads `spec.Stdin`, parses `result` line.
  - `CodexDriver`: runs `codex exec --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check --ephemeral --ignore-user-config --no-subagents --web-search disabled --json -m <model> -o <lastMsgFile>` + `-c mcp_servers.<name>=...` entries, writes `--output-schema <schemaFile>` when `JSONSchema != ""`, feeds prompt on `Stdin`, extracts final text / `StructuredOutput` from `<lastMsgFile>` (and JSONL fallback), detects rate limits (`429` / `usage limit` / `rate limit`).
  - `AgyDriver`: when `spec.Restricted != nil`, stages `<WorkDir>/.agents/plugins/mobius-outer/{plugin.json,hooks.json}` (+ `mcp_config.json` when `MobiusMCP` is present), passes `MOBIUS_OUTER_ALLOW` in env, runs `agy --model <m> --dangerously-skip-permissions --disable-slash-commands --output-format json [--json-schema <schema>] -p` with prompt on `Stdin`, parses `{"status":"SUCCESS","response":"...","structured_output":...}`, and flags `denied_actions` with empty response as an error when `IsError` or unexpected tool denial occurs.
  - `hook.RunOuterGuard(stdin, stdout, allowEnv)`: parses Agy `PreToolUse` JSON (`toolCall.name`), denies everything when `allowEnv == "none"` or empty, allows matching tool names/prefixes (e.g. `mobius_submit`, `mcp_mobius_*`, declared `mcp_<srv>_*` / `<srv>:*` / exact or glob `allowed_tools`), and returns `{"decision":"deny","reason":"..."}` for built-in tools like `run_command`, `write_file`, `read_file`, `search_web`, or undeclared MCPs.

**Step 2: Run tests to verify RED**
Run: `go test ./internal/driver/... ./internal/hook/... -v`
Expected: FAIL.

**Step 3: Implement drivers & outer hook guard**
- Implement `CodexDriver`, restricted `AgyDriver`, `ParseAgyResult`, `ParseCodexResult`, `MOBIUS_MANAGED=0` for restricted runs, and `mobius hook --outer-guard`.

**Step 4: Run tests to verify GREEN**
Run: `go test -race ./internal/driver/... ./internal/hook/... -v`
Expected: PASS.

---

### Task 4: Serial Outer Queue, User-MCP Resolution, `SubmitCalls`, and `SettingsView` (`internal/outer/`)

**Files:**
- Create: `internal/outer/mcp_resolve.go`
- Create: `internal/outer/mcp_resolve_test.go`
- Modify: `internal/outer/command.go`
- Modify: `internal/outer/submit.go`
- Modify: `internal/outer/prompts.go`
- Modify: `internal/outer/fetch.go`
- Modify: `internal/outer/grade.go`
- Modify: `internal/outer/service.go`
- Modify: `internal/outer/settings.go`
- Modify: `internal/outer/service_test.go`, `internal/outer/agent_test.go`, `internal/outer/fairness_test.go`, `internal/outer/http_test.go`, `internal/outer/corrections_test.go`, `internal/outer/submit_test.go`

**Step 1: Write failing tests in `internal/outer/*_test.go`**
Cover:
- **Pre-flight user MCP resolution (`mcp_resolve_test.go`):**
  - `claude`: resolves declared `mcp_servers` from `<home>/.claude.json` (`mcpServers`); missing server returns clear actionable error before spawning agent; never leaks env/header secrets in error strings.
  - `codex`: resolves declared `mcp_servers` from `$CODEX_HOME/config.toml` (`<home>/.codex/config.toml` fallback) `[mcp_servers]` into valid TOML inline tables for `-c`; missing or `enabled = false` server fails fast with actionable error.
  - `agy`: checks `<home>/.gemini/config/mcp_config.json` (`mcpServers`, handling empty 0-byte file cleanly as `{}`); missing server fails fast with actionable error.
- **MCP-only zero-item submit (`submit_test.go` / `service_test.go`):**
  - Source with `MCPServers: ["clickup"]` and `AllowedCommands: nil` that calls `mobius_submit({"problems": [], "resolved": []})` increments `SubmitCalls` and succeeds (does NOT fail with `"did not use the fetch tools"`).
- **Strict serial FIFO execution (`fairness_test.go` & `service_test.go`):**
  - Two enabled sources due on the same tick run one after another (`maxConcurrent == 1`), both completing `fetch` → `grade` within `tick(); waitIdle()`, preserving `AGENTS.md` order on first run and oldest-run-first thereafter.
  - Calling `RunNow("clickup")` while `"github"` is running succeeds (`nil` error), sets `"clickup"` board status to `"queued"`, and runs `"clickup"` immediately after `"github"` finishes; calling `RunNow("clickup")` a second time while already queued/running returns `ErrBusy`.
- **Harness dispatch:**
  - Switching `Config.Harness` between `claude`, `codex`, and `agy` routes both `fetch` and `gradeBatch` to the matching harness driver with `Config.Model` (fetch) and `cfg.Outer.GradingModel` (grade), and formats safe errors with the active harness name.
- **`SettingsView` JSON (`http_test.go`):**
  - Returns `ingester: { dir, harness, model, schedule, settings_source, agents_source }` plus `ingesters: [{ name, file, enabled, allowed_commands, mcp_servers, allowed_tools, skill, skill_source, error }]`.

**Step 2: Run tests to verify RED**
Run: `go test ./internal/outer/... -v`
Expected: FAIL.

**Step 3: Implement `mcp_resolve.go`, serial FIFO worker in `service.go`, `SubmitCalls`, multi-harness `Agent`, and `SettingsView`**
- Keep `Options.Agent` injectable for existing unit tests (and optional `Options.Agents map[string]Agent` / `MultiAgent` defaulting to `claude`, `codex`, `agy` `DriverAgent`s).

**Step 4: Run tests to verify GREEN**
Run: `go test -race ./internal/outer/... -v`
Expected: PASS.

---

### Task 5: Settings Editor & CLI Commands (`internal/settings/`, `cmd/mobius/`)

**Files:**
- Modify: `internal/settings/settings.go`
- Modify: `internal/settings/settings_test.go`
- Modify: `cmd/mobius/settings.go`, `cmd/mobius/settings_test.go`
- Modify: `cmd/mobius/ingester.go`, `cmd/mobius/ingester_test.go`
- Modify: `cmd/mobius/outer.go`, `cmd/mobius/outer_test.go`
- Modify: `cmd/mobius/main.go`
- Modify: `plugins/harness/skills/create-ingester/SKILL.md`

**Step 1: Write failing tests in `internal/settings/settings_test.go` and `cmd/mobius/*_test.go`**
Cover:
- `settings.Set` accepts:
  - `outer.auto_signal_inner` (`true|false`) and `outer.grading_model` → `~/.mobius/mobius.toml`
  - `ingester.harness` (`claude|codex|agy`), `ingester.model`, `ingester.schedule` (`>= 1m`) → `~/.mobius/ingester/setting.toml` (auto-seeding `~/.mobius/ingester/` first if absent).
  - Preserves comments, key order, permissions, symlinks, atomic compare-and-swap, and rejects cross-file edits (`outer.*` + `ingester.*` in one call), invalid harness names, `-` prefixed models, `<1m` schedules, and old `ingester.<name>.*` keys with clear `"invalid"` errors.
- `mobius ingester list` prints configured harness/model/schedule and sources in `AGENTS.md` order.
- `mobius ingester new <name>` seeds `~/.mobius/ingester/` if needed, writes `~/.mobius/ingester/<name>.md` (`0600`), and appends `- [ ] [<name>](<name>.md)` under `## Sources` in `AGENTS.md` without disturbing the rest of `AGENTS.md`.
- `mobius ingester test <name>` dry-runs `<name>` against a temp DB using `setting.toml`.
- `mobius outer` seeds `~/.mobius/ingester/` on startup and checks `exec.LookPath` for the configured `harness` binary (`claude`, `codex`, or `agy`).

**Step 2: Run tests to verify RED**
Run: `go test ./internal/settings/... ./cmd/mobius/... -v`
Expected: FAIL.

**Step 3: Implement settings & CLI updates**
- Update `internal/settings/settings.go`, `cmd/mobius/{settings,ingester,outer,main}.go`, and `plugins/harness/skills/create-ingester/SKILL.md`.

**Step 4: Run tests to verify GREEN**
Run: `go test -race ./internal/settings/... ./cmd/mobius/... -v`
Expected: PASS.

---

### Task 6: UI Updates — Herdr App Mod, Web Dashboard, Terminal Board (`internal/herdr/`, `internal/dashboard/`, `internal/board/`)

**Files:**
- Modify: `internal/board/client.go`, `internal/board/view.go`, `internal/board/client_test.go`, `internal/board/model_test.go`
- Modify: `internal/dashboard/web/app.js`, `internal/dashboard/web/style.css` (if `"queued"` dot style needed)
- Modify: `internal/herdr/mod/model.js`, `internal/herdr/mod/main.js`
- Modify: `internal/herdr/testdata/states.js`, `internal/herdr/testdata/behavior.js`

**Step 1: Write failing tests in `internal/board/*_test.go` and `internal/herdr/testdata/{behavior.js,states.js}`**
Cover:
- `internal/board`:
  - `TestEveryFieldIsCleaned` passes with all new `SettingsView.Ingester` and `IngesterSettings` fields (`Dir`, `Harness`, `Model`, `Schedule`, `SettingsSource`, `AgentsSource`, `File`, `MCPServers`, `AllowedTools`).
  - `mobius board` renders `"Queued"` state, updated `AGENTS.md` disabled hint, shared `Ingester` settings (`Harness`, `Model`, `Schedule`, `Skills folder`), and read-only source entries (`MCP servers`, `Allowed commands`, `File`, `Error`).
- `internal/herdr`:
  - Settings page renders editable `General` (`outer.auto_signal_inner`, `outer.grading_model`) and editable `Ingester` (`ingester.harness` 3-button segmented control `claude`/`codex`/`agy`, `ingester.model`, `ingester.schedule`), plus read-only source cards (`github`, `clickup`) showing `Enabled`/`Disabled` in `AGENTS.md`, `File`, `Allowed commands` / `MCP servers`, and errors — with **no** per-source enable switch or repository add/remove inputs.
  - Clicking `codex` or `agy` on the `Harness` segmented control creates a draft, shows Save/Cancel, invokes `mobius settings set --json ingester.harness=codex ...`, preserves drafts across background polls, and reconciles pending saves.
  - `"queued"` ingester status renders cleanly on the Loops page.

**Step 2: Run tests to verify RED**
Run: `go test ./internal/board/... ./internal/dashboard/... ./internal/herdr/... -v`
Expected: FAIL.

**Step 3: Implement board, web dashboard, and Herdr mod updates**
- Clean every string/slice in `internal/board/client.go:cleanSettings`.
- Update `internal/board/view.go`, `internal/dashboard/web/app.js` (DOM APIs only — zero `innerHTML` per `embed_test.go`), and `internal/herdr/mod/{model.js,main.js}`.

**Step 4: Run tests to verify GREEN**
Run: `go test ./internal/board/... ./internal/dashboard/... ./internal/herdr/... -v`
Expected: PASS (including Node behavior suite and all `herdr-app check` states).

---

### Task 7: E2E Integration Tests, Container Smoke Script & Documentation (`internal/integration/`, `scripts/`, `docs/`, `README.md`)

**Files:**
- Modify: `internal/integration/outer_e2e_test.go`
- Modify: `scripts/test-install-container.sh`
- Modify: `README.md`
- Modify: `docs/runbooks/outer-loop.md`
- Modify: `docs/runbooks/install.md`

**Step 1: Update `internal/integration/outer_e2e_test.go` & `scripts/test-install-container.sh`**
- Update `outer_e2e_test.go` to test the seeded `~/.mobius/ingester/` workflow: enabling `github` in `AGENTS.md`, fetching + grading end-to-end, AND adding a second MCP source (`clickup.md`) verifying serial execution order and per-source board status.
- Update `scripts/test-install-container.sh:164` to assert `"github"` and `"clickup"` appear on `/v1/outer/board` on a fresh `$HOME`.
- Update `README.md`, `docs/runbooks/outer-loop.md`, and `docs/runbooks/install.md` to document `~/.mobius/ingester/{AGENTS.md,setting.toml,github.md,clickup.md}`, `claude` / `codex` / `agy` harness selection, ClickUp MCP setup, and `mobius settings set ingester.harness=... ingester.model=...`.

**Step 2: Run full verification suite**
Run:
```bash
go test -race ./... && go vet ./... && bash -n install.sh scripts/test-install-container.sh
```
Expected: All packages PASS with zero race or vet warnings.
