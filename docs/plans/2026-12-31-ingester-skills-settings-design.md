# Outer-Loop Ingester Skills Folder & Shared Harness Settings — Design

**Date:** 2026-12-31  
**Status:** Approved (user-aligned architecture + `/l3` autonomous completion)  
**Branch:** `improve-settings`

---

## Goal

Replace the per-folder `~/.mobius/ingesters/<name>/{ingester.toml, SKILL.md}` model and source-specific Settings forms with a single extensible skills folder `~/.mobius/ingester/` (`AGENTS.md`, `setting.toml`, `github.md`, `clickup.md`, and any adopter-added `<source>.md`), executed **in series** using a single adopter-configured `harness` (`claude`, `codex`, or `agy`) and `model` editable on the Settings page.

Adding a new problem source (CLI or MCP, such as ClickUp MCP) requires only adding a markdown skill file and checking it on in `AGENTS.md` — zero Go or UI schema changes.

---

## Working Task Contract

### Expected Output & Boundaries
- **In scope:**
  1. Seeded `~/.mobius/ingester/` directory (`AGENTS.md`, `setting.toml`, `github.md`, `clickup.md`) backed by embedded `defaults/ingester/`.
  2. Strict deterministic parsers for `setting.toml`, `AGENTS.md` (`## Sources` checklist), and `<source>.md` YAML frontmatter (`allowed_commands`, `mcp_servers`, `allowed_tools`) + markdown prompt body.
  3. Multi-harness outer runner supporting `claude`, `codex`, and `agy` for both problem fetching and grading, with per-run ephemeral MCP/tool isolation and `MOBIUS_MANAGED=0` so inner-loop `mobius hook` shims never block outer runs.
  4. Strict **serial FIFO execution** across enabled sources (`fetch` → `grade` one source at a time) so shared stateful MCP servers (OAuth token refresh) and harness quotas never race, with clear per-source status and actionable failure logging.
  5. Simplified Settings (`mobius settings set`, Herdr app panel, web dashboard, terminal board): editable shared `ingester.harness`, `ingester.model`, `ingester.schedule` (plus existing `outer.auto_signal_inner`, `outer.grading_model`), and read-only source cards; per-source `enabled` toggles and `settings.repos` UI forms removed.
  6. Updated `mobius ingester <list|new|test>`, SQLite `github-issues` → `github` migration in `outer.db`, container smoke script, and runbooks/README.
- **Out of scope:**
  - Inner-loop daemon changes, new third-party Go dependencies, storing MCP secrets/tokens inside `~/.mobius`, or merging/releasing.

### Acceptance Criteria & Verification

| # | Criterion | Verification Method & Expected Evidence |
|---|---|---|
| AC1 | `~/.mobius/ingester/` seeds `AGENTS.md`, `setting.toml`, `github.md`, and `clickup.md` (`0700` dir, `0600` files, both sources unchecked `- [ ]` by default) when missing, without overwriting existing files or recreating user-deleted skill files | `go test ./internal/ingester/... ./cmd/mobius/...` passes seeding, permission, and deletion-preservation tests |
| AC2 | `AGENTS.md` `## Sources` checklist controls source enablement and order (ignoring fenced code blocks and docs outside `## Sources`), and `<source>.md` frontmatter supports CLI (`allowed_commands`) and MCP (`mcp_servers`, optional `allowed_tools`) skills with zero Go schema changes per source | `go test ./internal/ingester/...` covers valid/invalid checklist lines, path-traversal rejection, CLI-only, MCP-only, combined, and malformed frontmatter cases |
| AC3 | Enabled sources execute **strictly in series** (never two fetch/grade runs at once), including when multiple sources become due on one tick or when `RunNow` is triggered mid-run (`queued` state; 409 only when the same source is already running/queued) | `go test -race ./internal/outer/...` verifies max active concurrency == 1 across multi-source ticks and concurrent `RunNow` calls, and verifies MCP-only zero-problem `mobius_submit` succeeds |
| AC4 | `setting.toml` `harness` (`claude`, `codex`, `agy`) and `model` drive outer fetch and grade runs; missing MCP servers on the chosen harness fail fast before spawning with an actionable message; outer runs set `MOBIUS_MANAGED=0` and isolate per-run MCP/tools without mutating user config files | `go test -race ./internal/driver/... ./internal/outer/... ./internal/hook/...` tests all 3 harness drivers, pre-flight MCP checks, ephemeral plugin/config generation, and `PreToolUse` outer tool guard |
| AC5 | `mobius settings set` and the Herdr Settings panel edit `ingester.harness`, `ingester.model`, and `ingester.schedule` (in `~/.mobius/ingester/setting.toml`) and `outer.auto_signal_inner`, `outer.grading_model` (in `~/.mobius/mobius.toml`), preserving comments/modes; per-source toggles and `repos` editors are gone; web and terminal boards render the new settings cleanly with all strings sanitized | `go test ./internal/settings/... ./internal/board/... ./internal/dashboard/... ./internal/herdr/...` (including Node behavior tests, `herdr-app check` states, and `TestEveryFieldIsCleaned`) |
| AC6 | Existing `outer.db` rows for `github-issues` migrate idempotently to `github`, `mobius ingester list|new|test` works with `~/.mobius/ingester/`, and full repo checks + CI pass on Linux | `go test -race ./...`, `go vet ./...`, container/installer tests, and green GitHub Actions checks on the PR |

---

## Architecture

### 1. Skills Directory Layout (`~/.mobius/ingester/`)

```text
~/.mobius/ingester/
├── AGENTS.md      # ## Sources checklist (- [x] / - [ ]) + guide for humans & AI agents
├── setting.toml   # Shared harness, model, and schedule for all ingesters
├── github.md      # Built-in GitHub issues skill (uses gh CLI via allowed_commands)
└── clickup.md     # Built-in ClickUp tasks skill (uses ClickUp MCP via mcp_servers)
```

- **Seeding (`ingester.EnsureSeeded(home)`):**
  - Materializes `defaults/ingester/*` to `~/.mobius/ingester/` (`0700` dir, `0600` files) **only when `~/.mobius/ingester/` does not yet exist**.
  - Called by `mobius outer`, `mobius ingester list|new|test`, and `mobius settings set` (for `ingester.*` keys).
  - `ingester.Load(home)` stays pure read-only: if `~/.mobius/ingester/` does not exist yet, it reads embedded `defaults/ingester/`; once the directory exists, it reads `~/.mobius/ingester/` (merging `setting.toml` onto built-in defaults `harness = "claude"`, `model = "sonnet"`, `schedule = "15m"`).

### 2. File Formats & Parsing

#### `setting.toml`
```toml
harness = "claude" # "claude" | "codex" | "agy"
model = "sonnet"
schedule = "15m"
```
Decoded strictly (`DisallowUnknownFields()`). `harness` must be one of `claude`, `codex`, `agy`; `model` must match `^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`; `schedule` must be a valid Go duration `>= 1m`.

#### `AGENTS.md`
Contains two sections:
1. `## Sources` — the machine-parsed checklist:
   ```markdown
   ## Sources

   - [ ] [github](github.md)
   - [ ] [clickup](clickup.md)
   ```
   - Parser rules: only lines under `## Sources` up to the next `#` / `##` heading (outside fenced ```` ``` ```` / `~~~` blocks) are inspected.
   - Blank lines and prose/HTML comments are allowed; any bullet starting with `- [` or `* [` under `## Sources` must match `- [ ] [name](file.md)` or `- [x] [name](file.md)` (case-insensitive `x`, optional trailing ` — note`), otherwise `Load` reports a line-numbered parse error on `AGENTS.md`.
   - `name` must match `^[a-z0-9][a-z0-9-]{0,62}$` and be unique. `file.md` must be a plain filename in `~/.mobius/ingester/` (no `/`, `\`, `..`, or `AGENTS.md`).
   - Checklist order is preserved and defines the serial execution order.
2. `## Adding a Source` — self-contained documentation for humans and coding harnesses opened inside `~/.mobius/ingester/` explaining frontmatter keys, `mobius_submit` fields, untrusted-input rules, and testing with `mobius ingester test <name>`.

#### `<source>.md` Skill Files
```markdown
---
allowed_commands:
  - gh issue list
  - gh issue view
mcp_servers:
  - clickup
allowed_tools: []
---
# Source instructions...
```
- Parsed by a strict bounded frontmatter parser in `internal/ingester` (supporting YAML block lists `- item` and inline lists `["a", "b"]`, `#` comments, quoted/unquoted strings, rejecting unknown keys with `<file>:<line>`).
- No `[settings]` TOML table: source scope (repositories, ClickUp workspace/space/list IDs, JQL/filters) lives directly in the skill markdown where the agent reads it.
- An enabled source (`- [x]`) must declare at least one non-empty `allowed_commands` entry **or** at least one `mcp_servers` entry; otherwise `Ingester.Err` explains which file to fix without blocking other sources.

### 3. Serial Execution Queue (`internal/outer/service.go`)

```text
  tick() / RunNow(name)
          │
          ▼
   FIFO Queue (unique source names, preserving AGENTS.md order on tick)
          │
          ▼  (single serial worker: at most 1 active source at any moment)
   [Source A: fetch in tempDir -> grade ungraded batches]
          │
          ▼
   [Source B: fetch in tempDir -> grade ungraded batches]
```

- Eliminates concurrent access to stateful local/OAuth MCP servers and prevents multi-source 429 burst spikes while preserving full session, filesystem, and prompt-injection isolation between sources (each source runs in a fresh `os.MkdirTemp("", "mobius-outer-")` with only its own declared tools/MCPs).
- `RunNow(name)` enqueues `name` if enabled and valid:
  - If idle, starts immediately (`state: "fetching"` or `"grading"`).
  - If another source is currently active, marks `name` as `state: "queued"` and runs it next.
  - If `name` itself is already running or queued, returns `ErrBusy` (HTTP 409).
- `SubmitTotals` tracks `SubmitCalls int` so an MCP-only source (`allowed_commands` empty) that finds zero open items and calls `mobius_submit({"problems": [], "resolved": []})` succeeds cleanly instead of tripping the "did not use fetch tools" guard.

### 4. Multi-Harness Driver & Per-Run MCP Isolation

All outer fetch and grade runs set `MOBIUS_MANAGED=0` in `ExtraEnv` so user-installed inner-loop `mobius hook` shims never block tool calls when `mobiusd` is offline.

Before spawning a fetch run that declares `mcp_servers`, Mobius verifies every declared server name exists in the chosen harness's user MCP configuration (failing fast with zero token cost and an actionable error if missing, without ever reading or logging secret values into errors):

| Harness | User MCP Config Checked | Per-Run Fetch Isolation | Per-Run Grade Isolation |
|---|---|---|---|
| `claude` | `~/.claude.json` (`mcpServers`, plus `~/.claude/mcp.json` if present) | `claude -p --output-format stream-json --verbose --model <m> --tools "" --strict-mcp-config --setting-sources "" --no-session-persistence --disable-slash-commands --permission-mode dontAsk --system-prompt <sys> --mcp-config <0600 file: mobius + declared> --allowedTools <allowlist>` (prompt on `stdin`) | Same restricted flags with `--mcp-config` omitted, no tools, `--json-schema <gradeSchema>` |
| `codex` | `$CODEX_HOME/config.toml` (default `~/.codex/config.toml`, `[mcp_servers]`) | `codex exec --sandbox read-only --disable shell_tool --disable unified_exec --disable browser_use --disable computer_use --disable apps -c approval_policy="never" --skip-git-repo-check --ephemeral --ignore-user-config --no-subagents --web-search disabled --json -m <m> -o <outFile> -c mcp_servers.mobius=... [-c mcp_servers.<srv>=...]` (secrets passed via child env + `env_vars`/`env_http_headers`/`bearer_token_env_var`; prompt on `stdin`) | Same flags with **no** `mcp_servers`, `--output-schema <schemaFile>`, structured JSON read from `<outFile>` |
| `agy` | `~/.gemini/config/mcp_config.json` (`mcpServers`; empty file treated as `{}`) | Stages `<tempDir>/.agents/plugins/mobius-outer/{plugin.json, mcp_config.json, hooks.json}` registering `mobius-outer` MCP (avoiding collision with global `mobius`) and a `PreToolUse` guard (`mobius hook --outer-guard`) that denies every tool outside `mobius-outer` + declared `mcp_servers`/`allowed_tools`; runs `agy --model <m> --dangerously-skip-permissions --disable-slash-commands --output-format json -p` (prompt on `stdin`) | Stages `<tempDir>/.agents/plugins/mobius-outer/{plugin.json, hooks.json}` denying **all** tools (`MOBIUS_OUTER_ALLOW=none`) + `--json-schema <gradeSchema>` |

*(Note on `codex` OAuth MCPs: `--ignore-user-config` skips `$CODEX_HOME/config.toml` while preserving `CODEX_HOME` OAuth credentials, so re-injecting only declared `mcp_servers.<name>` entries keeps ClickUp OAuth working while excluding undeclared MCP servers.)*

### 5. Settings CLI & UI Surfaces

- **Editable settings (`mobius settings set` & Herdr Settings tab):**
  - **General (`~/.mobius/mobius.toml`):**
    - `outer.auto_signal_inner` (`true` | `false`)
    - `outer.grading_model` (model name)
  - **Ingester (`~/.mobius/ingester/setting.toml`):**
    - `ingester.harness` (`claude` | `codex` | `agy` — 3-button segmented selector in Herdr)
    - `ingester.model` (model name)
    - `ingester.schedule` (duration `>= 1m`)
- **Read-only on Settings pages (Herdr, Web Dashboard, `mobius board`):**
  - Skills directory path (`~/.mobius/ingester`) and `AGENTS.md` status.
  - Per-source cards (`github`, `clickup`, ...) showing `Enabled` / `Disabled` (from `AGENTS.md`), file name, `allowed_commands`, `mcp_servers`, instructions preview, and any parse/config/run error.
- **Observability (`observability-by-design`):**
  - Structured `slog` entries include `ingester`, `harness`, `model`, `kind`, `status`, `found`, `cost_usd`, `duration`, and sanitized `error`.
  - Board and Settings surfaces show the exact failing source and actionable remediation (e.g. missing MCP server on selected harness, invalid frontmatter line, CLI binary missing/unauthenticated, or rate-limit reset timestamp).

### 6. Database Migration (`outer.db`)

On `store.Open`, an idempotent migration rewrites pre-release `github-issues` records to `github`:
- `outer_runs`: `ingester = 'github-issues'` → `'github'` (and `$.ingester` in `payload_json`).
- `signals`: updates `idempotency_key` (`ingester:github-issues:<ref>` → `ingester:github:<ref>`) and `$.ingester` in `payload_json` where no `ingester:github:<ref>` row already exists, closing any superseded duplicate so existing graded cards survive without duplication.

---

## Key Decisions & Trade-Offs (`/l3` Log)

1. **Both seeded sources start unchecked (`- [ ]`) in `AGENTS.md`:** avoids burning quota before the adopter adds their repos or ClickUp scope, and keeps bare-container startup checks green.
2. **Bounded Go frontmatter parser + user-harness MCP lookup by name:** avoids adding a YAML dependency and keeps OAuth/API tokens out of `~/.mobius/ingester/*.md`.
3. **Single FIFO serial worker with `"queued"` state on `RunNow`:** guarantees no two ingesters ever overlap while keeping single-tick execution and manual **Run now** responsive.
4. **Grading shares `ingester.harness` while keeping `outer.grading_model` in `mobius.toml`:** lets `codex`-only or `agy`-only adopters run end-to-end without needing a Claude login, without breaking existing `mobius.toml` files.
5. **Ephemeral per-run MCP & `PreToolUse` guard for `agy` + `MOBIUS_MANAGED=0`:** isolates outer runs without ever modifying `~/.gemini/config/mcp_config.json` or `$CODEX_HOME/config.toml`, and prevents inner-loop hook lockouts when `mobiusd` is stopped.
