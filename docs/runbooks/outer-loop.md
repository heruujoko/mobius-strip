# Outer loop runbook

The outer loop polls problem sources defined in `~/.mobius/ingester/` **in series** using your chosen harness (`claude`, `codex`, or `agy`), grades each problem P0–P3, and shows them on a local board. Cards stay in Outer; the inner loop handoff is not built yet, even when `auto_signal_inner` is enabled.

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

Open <http://127.0.0.1:7745>. The dashboard shows each source's state (`Waiting`, `Queued`, `Fetching`, `Grading`, `Failed`, or `Disabled`) and a **Run now** button. Ctrl-C stops the daemon and its running agents. It can run alongside `mobius daemon`; it uses its own socket and database.

## Board in the terminal

`mobius board` shows the same board and settings in a terminal, also over SSH. Start the outer daemon first; the board reconnects if the daemon is unavailable.

| Key | Action |
|---|---|
| Arrows or `h` `j` `k` `l` | Move between columns and cards, or scroll |
| `Enter` | Show the card's details |
| `o` | Open the source in the browser of the machine that runs the board |
| `r` | Run an ingester now |
| `Tab` | Switch between Loops and Settings |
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

The **Settings** tab of the herdr app panel edits **General** (`outer.auto_signal_inner`, `outer.grading_model`) and **Ingester** (`ingester.harness`, `ingester.model`, `ingester.schedule`). Individual sources (`github`, `clickup`, and custom skills) are shown read-only with their `AGENTS.md` status, file name, declared commands/MCP servers, instructions, and any errors. Changes apply after **Save**, without a restart. The browser, desktop, and terminal pages show settings read-only.

In a terminal, use `mobius settings set`. One call changes one file (`mobius.toml` or `ingester/setting.toml`), with all its values or none:

```sh
mobius settings set outer.grading_model=opus outer.auto_signal_inner=false
mobius settings set ingester.harness=codex ingester.model=gpt-5.4 ingester.schedule=30m
```

Run `mobius settings --help` for all keys. Invalid values are refused and the file is left unchanged while preserving comments and permissions.

The HTTP address, database, API token, `AGENTS.md` checklist, and skill frontmatter (`allowed_commands`, `mcp_servers`, `allowed_tools`) are edited in the files under `~/.mobius/`.

## Create an ingester

Run `mobius ingester list` to inspect the configured harness, model, schedule, and every source in `AGENTS.md` order (along with any parse or validation errors).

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
