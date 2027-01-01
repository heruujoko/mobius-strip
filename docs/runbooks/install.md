# Install mobius

The installer supports Linux on x86-64 and ARM64. Releases have no macOS programs yet, so on a Mac [build from source](outer-loop.md#first-setup). It puts the programs in `~/.local/bin` and never uses `sudo`.

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh
```

This works once `install.sh` is on `main` and the first release is published. Until then, [build from source](outer-loop.md#first-setup).

## Choose a UI

The installer asks which UI you want. Pressing Enter takes the suggested one.

| UI | What you get |
|---|---|
| Desktop window | `mobius-desktop`, a separate window |
| Herdr app plugin | The board inside the [herdr app](https://herdr.dev/app), which must be installed first. The terminal version of herdr is a separate program and is not supported |
| Headless | Only the `mobius` program |

Every choice includes the browser dashboard and `mobius board`, which shows the board in any terminal.

**To switch, run the installer again** and pick another UI. It removes the previous one and also upgrades mobius. If setting up the new UI fails, the previous one stays. Without a terminal to ask on, the installer keeps the UI you have, or installs headless the first time.

## Options

Put options after `sh -s --`:

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --ui headless --service
```

| Option | Effect |
|---|---|
| `--ui desktop`, `--ui herdr`, `--ui headless` | Use this UI without asking, and remove the others |
| `--service` | Keep the outer loop running in the background |
| `--version v1.2.3` | Install that release instead of the latest |
| `--uninstall` | Remove the programs and the service |

Set `MOBIUS_INSTALL_DIR` on the `sh` side of the pipe to use another folder, for example `curl … | MOBIUS_INSTALL_DIR=/opt/mobius sh`.

You also need at least one supported outer-loop harness (`claude`, `codex`, or `agy`) and, for GitHub issues, the GitHub CLI (`gh`). For MCP-based sources such as ClickUp, configure the MCP server in your chosen harness. The installer reports what is missing but does not install it. On Linux the window needs GTK 3 and WebKitGTK 4.1; the installer prints the package names.

## Set up a VPS

1. **Install** your chosen harness (`claude`, `codex`, or `agy`) and `gh` (if polling GitHub), then mobius. Log in over SSH as the user who will run it, not through `su` or `sudo`:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --ui headless
   ```

2. **Sign in to your source tools** — for GitHub run `gh auth login`; for ClickUp configure the `clickup` MCP server in your chosen harness (see [ClickUp MCP setup](outer-loop.md#clickup-mcp-setup)).

3. **Sign in to your harness.** For Claude Code, run `claude setup-token` and approve it in any browser. It prints a token that lasts one year and needs a paid Claude plan. Store it where only you can read it:

   ```sh
   mkdir -p ~/.mobius
   (umask 077; touch ~/.mobius/service.env)
   chmod 600 ~/.mobius/service.env
   nano ~/.mobius/service.env
   ```

   Add one line: `CLAUDE_CODE_OAUTH_TOKEN=` followed by the token. (If using `codex` or `agy`, sign in to that CLI and select it with `mobius settings set ingester.harness=codex` or `ingester.harness=agy`.)

4. **Configure sources in `~/.mobius/ingester/`** — run `mobius ingester list` to seed `~/.mobius/ingester/{AGENTS.md,setting.toml,github.md,clickup.md}`, add your repositories or ClickUp scope to the skill file, and check `- [x]` in `AGENTS.md` as described in the [outer loop runbook](outer-loop.md#first-setup).

5. **Start the service:**

   ```sh
   mobius service install
   ```

   If it warns about lingering, run the `sudo loginctl enable-linger` command it prints. Otherwise the service stops when you log out.

6. **Open the board from your laptop.** In an SSH session, `mobius board` shows it in the terminal; no tunnel is needed.

   The browser dashboard listens only on the server itself, so open a tunnel and leave it running:

   ```sh
   ssh -L 7745:127.0.0.1:7745 your-vps
   ```

   Then open <http://127.0.0.1:7745>, start `mobius-desktop`, or open the board in the herdr app. If mobius already runs on the laptop, use another port: `ssh -L 7746:127.0.0.1:7745 your-vps` and `mobius-desktop --url http://127.0.0.1:7746`.

Do not make the dashboard public. It shows issue text, which may come from private repositories.

## The herdr app plugin

Open the command palette (`ctrl-shift-p` by default) and type "mobius". It offers two places:

- **Beside the terminal:** a narrow pane on the right with one list, grouped by grade. Drag its border to change the width; from about 640 px it shows the lanes.
- **In a tab:** the full board with all lanes.

To open it beside the terminal with a key, add this line to the `global` section of `~/.config/herdr-app/keys.json`. mobius does not change that file itself.

```json
"ctrl-shift-m": {"command": "pane.split", "args": {"direction": "right", "mod": "mobius", "props": {"beside": true}}},
```

Each use opens another board. Colours follow your herdr theme. The × in the board's header closes only the board.

| Command | Effect |
|---|---|
| `mobius herdr install` | Adds the plugin, or repairs it |
| `mobius herdr status` | Shows its state. Exit codes: 0 installed, 4 not installed, 1 needs repair |
| `mobius herdr uninstall` | Removes it |

The plugin is the folder `~/.config/herdr-app/mods/mobius`. Upgrades replace its files, so copy it under another name before you change it. If you remove the plugin, remove the key too.

## The background service

| Command | Effect |
|---|---|
| `mobius service install` | Installs and starts it. Run it again after changing `service.env` or moving `claude`, `codex`, `agy`, or `gh` |
| `mobius service status` | Shows whether it runs. Exit codes: 0 running, 3 stopped, 4 not installed |
| `mobius service uninstall` | Stops and removes it |

- **Linux:** a systemd user service that starts at boot. Logs: `journalctl --user -u mobius-outer`.
- **macOS:** a LaunchAgent that starts at login. Logs: `~/.mobius/logs/outer.log`. It does not read `service.env`; sign in with `claude` instead.

A service does not get your shell's `PATH`, so installing it saves the current one. Settings changes in `~/.mobius` follow the [outer loop runbook](outer-loop.md#settings-and-defaults).

Stop a `mobius outer` that you started by hand before installing the service. Only one can use the port.

## Upgrade

Run the install command again. Press Enter to keep your UI, which is upgraded too. An installed service restarts. If a download, checksum or replacement fails, the previous version stays.

## Uninstall

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --uninstall
```

This also removes the herdr app plugin. The rest of `~/.mobius` stays, including `service.env`. Delete it yourself if you no longer need it. If you ran `mobius init`, the installer first asks you to run `mobius init --uninstall-hooks`, so Claude and agy do not keep calling a missing program. On Linux, lingering stays on; `loginctl disable-linger` turns it off.

## Limits

- Checksums catch damaged downloads. They come from the same place as the programs, so they do not protect against a compromised release.
- Releases have no macOS programs, and CI no longer runs on macOS. The code still supports it, but nothing checks that automatically.
