# Outer loop runbook

The outer loop polls problem sources defined in `~/.mobius/ingester/` **in series** using your chosen harness (`claude`, `codex`, or `agy`), grades each problem P0–P3, auto-categorizes signals into **Projects** under **Loops**, and displays six uppercase columns: **`OUTER`**, **`TODO`**, **`IN PROGRESS`**, **`IN REVIEW`**, **`READY`**, **`DONE`**. Cards stay in `OUTER`; the inner loop handoff is not built yet, even when `auto_signal_inner` is enabled.

## First setup

The [installer](install.md) is the simplest way to get mobius, and the way to run it in the background or on a server. To build it yourself, install Go 1.24 or later and sign in to at least one supported harness (`claude`, `codex`, or `agy`). For GitHub issues, also install and sign in to the GitHub CLI (`gh auth login`). Build the daemon:

```sh
go build -o ./bin/mobius ./cmd/mobius
```

Start `./bin/mobius outer` once (or run `./bin/mobius ingester list`) to seed `~/.mobius/ingester/`:

```text
~/.mobius/ingester/
├── AGENTS.md      # ## Sources checklist (- [x] / - [ ]) and authoring guide
├── setting.toml   # Shared harness ("claude" | "codex" | "agy"), model, schedule
├── github.md      # Built-in GitHub issues skill (gh CLI via allowed_commands)
└── clickup.md     # Built-in ClickUp tasks skill (ClickUp MCP via mcp_servers)
```

Seeding only happens when `~/.mobius/ingester/` does not yet exist; existing edits and deleted built-in files are never overwritten or recreated.

Both built-in sources start unchecked (`- [ ]`) in `AGENTS.md`:

1. Edit `~/.mobius/ingester/github.md` and list your repositories under **Scope** (or edit `~/.mobius/ingester/clickup.md` with your ClickUp workspace/list IDs after configuring the `clickup` MCP server).
2. Enable the source in `~/.mobius/ingester/AGENTS.md` by changing `- [ ]` to `- [x]`:

   ```markdown
   ## Sources

   - [x] [github](github.md)
   - [ ] [clickup](clickup.md)
   ```

3. Choose your harness, model, and schedule in `~/.mobius/ingester/setting.toml` or via `mobius settings set`:

   ```sh
   ./bin/mobius settings set ingester.harness=claude ingester.model=sonnet ingester.schedule=15m
   ```

Open <http://127.0.0.1:7745>. The UI has three top-level views:

- **Loops** (with nested **Projects** in a collapsible tree + `+` create button): shows the 6-column board (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`) for uncategorized `Loops` items or the selected project.
- **Ingesters**: shows every source's live status (`Waiting`, `Queued`, `Fetching`, `Grading`, `Failed`, or `Disabled`), **Run now** button, `Skills folder`, `AGENTS.md` entry path, and a compact source file list (`github`, `clickup`, custom skills) with full file paths and declared commands/MCP servers/tools (plus one-click **Open** buttons in the Herdr app panel and **Copy path** buttons in the web dashboard).
- **Settings**: shows general `[outer]` settings, shared ingester runner settings (`harness`, `model`, `schedule`), and grading instructions.

Ctrl-C stops the daemon and its running agents. It can run alongside `mobius daemon`; it uses its own socket and database.

## Projects under Loops & Repopulate

Projects organize outer-loop items into dedicated 6-column boards nested under **Loops** in the web dashboard, Herdr app panel, and `mobius board` TUI.

- **Auto-categorization:** When at least one non-frozen project exists, incoming signal grading evaluates each item against active projects' names and descriptions in the same tool-less structured LLM call. Items that match a project land directly on that project's board; uncategorized items stay on the default **Loops** board.
- **Project modes:**
  - **`INHERIT`** (`inherit`): follows global `outer.auto_signal_inner`.
  - **`INGEST ONLY`** (`ingest_only`): triages and grades incoming signals only without inner-loop handoff.
  - **`FREEZE`** (`freeze`): locks the board completely — nothing is auto-routed in, `Repopulate` and manual moves are blocked in and out, and ingester updates/closes do not mutate cards on a frozen board.
- **Manual board assignment:** From **Card details** (web dashboard or Herdr panel) or pressing `m` in `mobius board`, move any non-frozen card to **Loops** or any non-frozen project. Manual assignments preserve the card's `grade`, `grade_reason`, and `status`, and mark the card as manually placed so auto-triage and **Repopulate** never override your placement.
- **Deleting a project:** Atomically returns all of the project's cards to **Loops** while preserving their grades and states.
- **Repopulate:** Click **Repopulate** on an active project board (or press `P` in `mobius board`) to queue a serial FIFO re-evaluation of non-manually-assigned cards outside frozen boards. Matching cards move without changing their grade or state. **Repopulate** is disabled while a project is `FREEZE` or while another repopulate is running/queued.

### HTTP API & CLI project commands

All `/v1/outer/*` endpoints enforce loopback `Host` validation, same-origin checks, `Content-Type: application/json` on `POST`/`PATCH`, and Bearer token auth when `daemon.api_token` is set:

| Endpoint | Purpose |
|---|---|
| `GET /v1/outer/board` | Returns uppercase columns, cards (`project_id`, `project_manual`), `projects[]`, `repopulate` status, and `ingesters[]` |
| `GET /v1/outer/projects` | List projects with card counts |
| `POST /v1/outer/projects` | Create a project (`{"name", "description", "mode"}`) |
| `PATCH /v1/outer/projects/{id}` | Update `name`, `description`, and/or `mode` |
| `DELETE /v1/outer/projects/{id}` | Delete a project and return its cards to `Loops` |
| `PATCH /v1/outer/cards/{id}/project` | Manually assign a card (`{"project_id": "" \| "<id>"}`) |
| `POST /v1/outer/projects/{id}/repopulate` | Queue repopulate from a project board (`POST /v1/outer/repopulate` globally) |

Matching `mobius board --json` flags are available for scripts and the Herdr mod:

```sh
mobius board --json --create-project --name "Checkout" --description "Payments and cart" --mode inherit
mobius board --json --update-project proj_abc --mode freeze
mobius board --json --assign-card sig_123 --project proj_abc   # use "" for Loops
mobius board --json --repopulate --project proj_abc
mobius board --json --delete-project proj_abc
```

## Board in the terminal

`mobius board` shows the same board and settings in a terminal, also over SSH. Start the outer daemon first; the board reconnects if the daemon is unavailable.

| Key | Action |
|---|---|
| Arrows or `h` `j` `k` `l` | Move between columns and cards, or scroll |
| `[` / `]` | Switch between `Loops` and project boards |
| `Enter` | Show the card's details |
| `m` | Move the selected card to the next non-frozen board |
| `P` | Queue **Repopulate** for the current board |
| `o` | Open the source in the browser of the machine that runs the board |
| `r` | Run an ingester now |
| `Tab` | Cycle between **Loops**, **Ingesters**, and **Settings** |
| `Esc` | Go back; on the board, quit |
| `q` | Quit |

It connects to `outer.http_addr`, or to another loopback address with `--url`. If the daemon requires a token, the board uses `MOBIUS_API_TOKEN` or `daemon.api_token`. For scripts, `mobius board --json` prints the board and settings, and `mobius board --run NAME` starts or queues an ingester. To open the board inside the herdr app, see the [install guide](install.md#the-herdr-app-plugin).

## Desktop window

The window is optional and uses a separate binary. On Ubuntu install `libgtk-3-dev` and `libwebkit2gtk-4.1-dev`, then build:

```sh
cd desktop
go build -tags desktop,production,webkit2_41 -o mobius-desktop .
./mobius-desktop
```

On macOS, build with `CGO_LDFLAGS="-framework UniformTypeIdentifiers" go build -tags desktop,production -o mobius-desktop .` instead. Start the outer daemon first. The window reconnects if the daemon is unavailable; closing it leaves the daemon running. Use `--url http://127.0.0.1:7745` to choose a different loopback address. If the daemon requires a token, set `MOBIUS_API_TOKEN` for the window.

## Settings, harnesses, and serial execution

The daemon reads `~/.mobius/mobius.toml` for general `[outer]` defaults:

```toml
[outer]
auto_signal_inner = false
http_addr = "127.0.0.1:7745"
socket_path = "~/.mobius/outer.sock"
db_path = "~/.mobius/outer.db"
grading_model = "sonnet"
```

And `~/.mobius/ingester/setting.toml` for the shared ingester runner:

```toml
harness = "claude" # "claude" | "codex" | "agy"
model = "sonnet"
schedule = "15m"
```

- **Shared harness (`claude` | `codex` | `agy`):** Both fetch and grade runs execute on the configured `harness` (`setting.toml` `model` for fetching; `outer.grading_model` in `mobius.toml` for grading). Outer runs set `MOBIUS_MANAGED=0` so inner-loop `mobius hook` shims never block them, and isolate per-run tools/MCPs without modifying your global harness config files.
- **Strict serial execution:** Enabled sources execute strictly **one at a time** in a FIFO queue (in `AGENTS.md` checklist order when due together, or oldest-run-first thereafter). This avoids concurrent OAuth token refreshes on shared MCP servers and burst rate limits. Triggering **Run now** while another source is active marks the requested source as **Queued** and runs it next.
- **Scheduling & retries:** There is no time limit on a run and no limit on runs per hour. Mobius waits when a harness reports a usage limit. After a fetch, ungraded problems are graded before the next source runs. Settings, `AGENTS.md`, and skill files are reloaded before each scheduling decision.
- **Grading rules:** Replace the built-in grading rules for all ingesters by creating `~/.mobius/grading.md`. The built-in rules classify security and severe blocking issues as P0, high-impact features or bugs as P1, improvements as P2, and small tweaks or documentation as P3.

## ClickUp MCP setup

`~/.mobius/ingester/clickup.md` declares `mcp_servers: ["clickup"]`. Mobius never stores MCP tokens inside `~/.mobius/`; instead, configure a `clickup` MCP server once in your chosen harness's own config file:

- **Claude Code (`harness = "claude"`):** add `clickup` under `mcpServers` in `~/.claude.json` (or `~/.claude/mcp.json`).
- **Codex (`harness = "codex"`):** add `[mcp_servers.clickup]` in `~/.codex/config.toml` (or `$CODEX_HOME/config.toml`).
- **Antigravity (`harness = "agy"`):** add `clickup` under `mcpServers` in `~/.gemini/config/mcp_config.json`.

Before spawning an agent, Mobius checks that every server declared in `mcp_servers` exists on the selected harness and fails fast with an actionable error if it is missing. Then add your workspace/space/list IDs to `~/.mobius/ingester/clickup.md`, test with `mobius ingester test clickup`, and enable `- [x] [clickup](clickup.md)` in `~/.mobius/ingester/AGENTS.md`.

## Change settings without editing files

The **Settings** tab of the herdr app panel edits **General** (`outer.auto_signal_inner`, `outer.grading_model`) and **Ingester** (`ingester.harness`, `ingester.model`, `ingester.schedule`), and displays **Grading instructions**. Individual sources (`github`, `clickup`, and custom skills) with their live status, **Run now** actions, `AGENTS.md` enabled/disabled status, full file paths, declared commands/MCP servers/tools, and any errors are shown as a compact file list in the dedicated **Ingesters** tab, with **Open folder**, **Open AGENTS.md**, and per-source **Open** actions (backed by `mobius ingester open`). Changes apply after **Save**, without a restart. The browser, desktop, and terminal pages show settings read-only (the browser dashboard provides **Copy path** buttons on the **Ingesters** tab).

In a terminal, use `mobius settings set`. One call changes one file (`mobius.toml` or `ingester/setting.toml`), with all its values or none:

```sh
mobius settings set outer.grading_model=opus outer.auto_signal_inner=false
mobius settings set ingester.harness=codex ingester.model=gpt-5.4 ingester.schedule=30m
```

Run `mobius settings --help` for all keys. Invalid values are refused and the file is left unchanged while preserving comments and permissions.

The HTTP address, database, API token, `AGENTS.md` checklist, and skill frontmatter (`allowed_commands`, `mcp_servers`, `allowed_tools`) are edited in the files under `~/.mobius/`.

## Create an ingester

Run `mobius ingester list` to inspect the configured harness, model, schedule, and every source in `AGENTS.md` order (along with any parse or validation errors).

Run `mobius ingester open [name|AGENTS.md]` to safely open the skills folder (`~/.mobius/ingester/`), `AGENTS.md`, or a declared source file (`github`, `clickup`, `github.md`, etc.) in your local OS opener (`xdg-open` on Linux, `open` on macOS). Only `AGENTS.md` and skill files declared in `AGENTS.md` that stay inside `~/.mobius/ingester/` are allowed. Pass `--json` for machine-readable output.

Run `mobius ingester new <name>` to scaffold `~/.mobius/ingester/<name>.md` and append an unchecked `- [ ] [<name>](<name>.md)` entry under `## Sources` in `AGENTS.md`. Edit `<name>.md` to declare at least one `allowed_commands` entry or `mcp_servers` entry in its YAML frontmatter:

```markdown
---
allowed_commands:
  - gh issue list
  - gh issue view
mcp_servers: []
allowed_tools: []
---
# Source instructions...
```

Names use lowercase letters, digits, and hyphens. Choose the smallest read-only `allowed_commands` or `mcp_servers` list that works, and keep tokens out of `~/.mobius/ingester/*.md`.

Run `mobius ingester test <name>` to perform a real fetch into a temporary database and print the problems without saving them to `outer.db`. It works while the source is unchecked (`- [ ]`) and uses quota on the configured harness. Check the output, then check `- [x]` in `AGENTS.md` when ready. The `create-ingester` harness skill can guide this process.

## Access, accuracy, and cost

Each run uses quota on your configured harness (`claude`, `codex`, or `agy`). A fetch that finds ungraded problems also starts a grading run, which uses more quota. In a live test on 2026-12-31 with Claude `sonnet`, a first run that fetched and graded five issues was reported as about $0.18, and a run that found nothing new as about $0.02. At the default 15-minute schedule, idle checks alone would come to roughly $1.70 a day. Set a longer `ingester.schedule` to use less. Issue and task text is sent to the configured harness for fetching and grading. An ingester can read whatever its CLI login or configured MCP server can access, public or private. Skill instructions guide the agent but are not a hard access boundary; use a limited login and narrow `allowed_commands` / `mcp_servers` if needed.

Card text is copied by an agent and may be incomplete or inaccurate; the linked issue or task is the source of truth. Failed grading leaves a card ungraded for a later retry. A closed item leaves the board after the next successful check.
