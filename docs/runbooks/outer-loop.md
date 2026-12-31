# Outer loop runbook

The outer loop runs Claude to fetch issues, grade them P0–P3, and show them on a local board. Cards stay in Outer; the inner loop handoff is not built yet, even when `auto_signal_inner` is enabled.

## First setup

The [installer](install.md) is the simplest way to get mobius, and the way to run it in the background or on a server. To build it yourself, install Go 1.26 or later, Claude Code, and the GitHub CLI (`gh`). Sign in to Claude Code and run `gh auth login` with an account that can read the repositories you choose. Build the daemon:

```sh
go build -o ./bin/mobius ./cmd/mobius
```

Create `~/.mobius/ingesters/github-issues/ingester.toml` with your repositories:

```toml
enabled = true

[settings]
repos = ["owner/repo"]
```

The built-in GitHub ingester is disabled until you enable it and set at least one repository. It defaults to a 15-minute schedule, the `sonnet` model, and the allowed commands `gh issue list` and `gh issue view`.

Run `./bin/mobius outer` and open <http://127.0.0.1:7745>. The dashboard shows each ingester's state and a **Run now** button. Ctrl-C stops the daemon and its running agents. It can run alongside `mobius daemon`; it uses its own socket and database.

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

It connects to `outer.http_addr`, or to another loopback address with `--url`. If the daemon requires a token, the board uses `MOBIUS_API_TOKEN` or `daemon.api_token`. For scripts, `mobius board --json` prints the board and settings, and `mobius board --run NAME` starts an ingester. To open the board inside the herdr app, see the [install guide](install.md#the-herdr-app-plugin).

## Desktop window

The window is optional and uses a separate binary. On Ubuntu install `libgtk-3-dev` and `libwebkit2gtk-4.1-dev`, then build:

```sh
cd desktop
go build -tags desktop,production,webkit2_41 -o mobius-desktop .
./mobius-desktop
```

On macOS, build with `CGO_LDFLAGS="-framework UniformTypeIdentifiers" go build -tags desktop,production -o mobius-desktop .` instead. Start the outer daemon first. The window reconnects if the daemon is unavailable; closing it leaves the daemon running. Use `--url http://127.0.0.1:7745` to choose a different loopback address. If the daemon requires a token, set `MOBIUS_API_TOKEN` for the window.

## Settings and defaults

The daemon reads `~/.mobius/mobius.toml`. Its `[outer]` defaults are:

```toml
[outer]
auto_signal_inner = false
http_addr = "127.0.0.1:7745"
socket_path = "~/.mobius/outer.sock"
db_path = "~/.mobius/outer.db"
grading_model = "sonnet"
```

There is no time limit on a run and no limit on runs per hour. Each source runs on its own `schedule`, one run at a time, and mobius waits when Claude reports a usage limit. If a Claude run hangs, its source stays busy until you restart the daemon; other sources continue. After a fetch, a source with ungraded problems is graded before it fetches again. Settings are reloaded before the next scheduling decision. The dashboard's Settings page shows the effective values and whether instructions are defaults or overrides.

Built-in defaults ship in the binary. To change the GitHub ingester, add keys to `~/.mobius/ingesters/github-issues/ingester.toml`; omitted keys keep their defaults. Replace its instructions by creating `~/.mobius/ingesters/github-issues/SKILL.md`. Replace the grading rules for all ingesters by creating `~/.mobius/grading.md`. Each Markdown override replaces the whole built-in file. The built-in grading rules classify security and severe blocking issues as P0, high-impact features or bugs as P1, improvements as P2, and small tweaks or documentation as P3.

## Change settings without editing files

The **Settings** tab of the herdr app panel can change the general settings, and turn a source on or off, set its schedule and model, and edit its repositories. Changes apply after **Save**, without a restart. The browser, desktop and terminal pages show settings but do not change them.

In a terminal, use `mobius settings set`. One call changes one file, with all its values or none:

```sh
mobius settings set outer.grading_model=opus outer.auto_signal_inner=false
mobius settings set ingester.github-issues.settings.repos=owner/one,owner/two ingester.github-issues.enabled=true
```

Run `mobius settings --help` for all keys. A value that mobius cannot use is refused and the file stays as it was. Comments and other settings are kept, except comments inside a repository list that you change.

The HTTP address, database, API token and allowed commands can only be changed in the files. Allowed commands limit what an agent that reads public issue text may run.

## Create an ingester

Run `mobius ingester list` to see ingesters and errors. Run `mobius ingester new <name>` to create a disabled ingester from the GitHub template without overwriting existing files. Edit `~/.mobius/ingesters/<name>/ingester.toml` and `SKILL.md` for the source, its CLI, and the problems to submit. Choose the smallest read-only `allowed_commands` list that works. Names use lowercase letters, digits, and hyphens; schedules must be at least one minute.

Run `mobius ingester test <name>` to perform a real fetch into a temporary database and print the problems without saving them to the real database. It works while the ingester is disabled and uses Claude quota. Check the output, then set `enabled = true` when ready. The `create-ingester` Claude skill can guide this process. Keep tokens out of these files; the ingester uses the CLI's existing login.

## Access, accuracy, and cost

Each run uses Claude quota. A fetch that finds ungraded problems also starts a grading run, which uses more quota. In a live test on 2026-12-31 with `sonnet`, a first run that fetched and graded five issues was reported as about $0.18, and a run that found nothing new as about $0.02. At the default 15-minute schedule, idle checks alone would come to roughly $1.70 a day. The figures are Claude's own estimates; on a subscription, runs count towards your usage limits instead. Set a longer `schedule` to use less. Issue text is sent to Claude for grading. An ingester can read whatever its CLI login can access, public or private. Repository settings and instructions guide the agent but are not a hard access boundary. Use a limited login and narrow allowed commands if needed.

Card text is copied by an agent and may be incomplete or inaccurate; the linked issue is the source of truth. Failed grading leaves a card ungraded for a later retry. A closed issue leaves the board after the next successful check.
