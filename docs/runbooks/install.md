# Install mobius

The installer supports Linux and macOS, on x86-64 and ARM64. It puts the programs in `~/.local/bin` and never uses `sudo`.

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh
```

This works once `install.sh` is on `main` and the first release is published. Until then, [build from source](outer-loop.md#first-setup).

The `mobius` program includes the browser dashboard, so the desktop window is optional. The installer asks about it; without a graphical screen the default is no.

## Options

Put options after `sh -s --`:

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --no-ui --service
```

| Option | Effect |
|---|---|
| `--ui`, `--no-ui` | Install the desktop window, or leave it out. `--no-ui` also removes an installed window |
| `--service` | Keep the outer loop running in the background |
| `--version v1.2.3` | Install that release instead of the latest |
| `--uninstall` | Remove the programs and the service |

Set `MOBIUS_INSTALL_DIR` on the `sh` side of the pipe to use another folder, for example `curl … | MOBIUS_INSTALL_DIR=/opt/mobius sh`.

You also need Claude Code and, for GitHub issues, the GitHub CLI. The installer reports what is missing but does not install it. On Linux the window needs GTK 3 and WebKitGTK 4.1; the installer prints the package names.

## Set up a VPS

1. **Install** Claude Code and `gh`, then mobius without the window. Log in over SSH as the user who will run it, not through `su` or `sudo`:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --no-ui
   ```

2. **Sign in to GitHub** with `gh auth login`.

3. **Sign in to Claude.** Run `claude setup-token` and approve it in any browser. It prints a token that lasts one year and needs a paid Claude plan. Store it where only you can read it:

   ```sh
   mkdir -p ~/.mobius
   (umask 077; touch ~/.mobius/service.env)
   chmod 600 ~/.mobius/service.env
   nano ~/.mobius/service.env
   ```

   Add one line: `CLAUDE_CODE_OAUTH_TOKEN=` followed by the token.

4. **Choose repositories** as described in the [outer loop runbook](outer-loop.md#first-setup).

5. **Start the service:**

   ```sh
   mobius service install
   ```

   If it warns about lingering, run the `sudo loginctl enable-linger` command it prints. Otherwise the service stops when you log out.

6. **Open the dashboard from your laptop.** It listens only on the server itself, so open a tunnel and leave it running:

   ```sh
   ssh -L 7745:127.0.0.1:7745 your-vps
   ```

   Then open <http://127.0.0.1:7745>, or start `mobius-desktop`. If mobius already runs on the laptop, use another port: `ssh -L 7746:127.0.0.1:7745 your-vps` and `mobius-desktop --url http://127.0.0.1:7746`.

Do not make the dashboard public. It shows issue text, which may come from private repositories.

## The background service

| Command | Effect |
|---|---|
| `mobius service install` | Installs and starts it. Run it again after changing `service.env` or moving `claude` or `gh` |
| `mobius service status` | Shows whether it runs. Exit codes: 0 running, 3 stopped, 4 not installed |
| `mobius service uninstall` | Stops and removes it |

- **Linux:** a systemd user service that starts at boot. Logs: `journalctl --user -u mobius-outer`.
- **macOS:** a LaunchAgent that starts at login. Logs: `~/.mobius/logs/outer.log`. It does not read `service.env`; sign in with `claude` instead.

A service does not get your shell's `PATH`, so installing it saves the current one. Settings changes in `~/.mobius` follow the [outer loop runbook](outer-loop.md#settings-and-defaults).

Stop a `mobius outer` that you started by hand before installing the service. Only one can use the port.

## Upgrade

Run the install command again. An installed window is upgraded too, and an installed service restarts. If a download, checksum or replacement fails, the previous version stays.

## Uninstall

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --uninstall
```

`~/.mobius` stays, including `service.env`. Delete it yourself if you no longer need it. If you ran `mobius init`, the installer first asks you to run `mobius init --uninstall-hooks`, so Claude and agy do not keep calling a missing program. On Linux, lingering stays on; `loginctl disable-linger` turns it off.

## Limits

- Checksums catch damaged downloads. They come from the same place as the programs, so they do not protect against a compromised release.
- The macOS programs are not notarized. Use the install command rather than a browser download, which macOS may block.
