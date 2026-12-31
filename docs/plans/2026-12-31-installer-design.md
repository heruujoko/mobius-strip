# Installer design

**Status:** approved by the maintainer on 2026-12-31, including publishing prebuilt files on GitHub Releases. Items marked *(added)* were settled while writing this document.

> **Changed 2026-12-31, at the user's request:** CI and releases use Linux only. Pull requests run the tests and Linux builds; the release workflow runs only for a version tag such as `v1.0.0` or `v1.0.0-rc.1`. Releases have no `darwin` files, so on macOS mobius is built from source. The macOS code stays, but CI does not check it.

## Goal

One command installs mobius on Linux or macOS. The daemon is enough on its own, so a VPS with no screen needs no Go, build tools or graphics libraries. The desktop window is an optional extra.

```sh
curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh
```

## Parts

| Part | Job |
|---|---|
| `install.sh` | POSIX `sh`. Detects the machine, asks about the window, downloads, verifies, installs, upgrades, uninstalls |
| `mobius service install\|uninstall\|status` *(added)* | Writes and controls the background service. It lives in the binary so it can be tested in Go and used without the installer |
| `mobius version` *(added)* | Prints the release version, so an upgrade can show old and new |
| `.github/workflows/release.yml` | Builds every file. Publishes only for a `v*` tag |

## Installer

| Option | Effect |
|---|---|
| none | Asks about the window. Default is yes with a graphical screen, no without |
| `--ui`, `--no-ui` | Answers that question. Together they are an error |
| `--service` | Also runs `mobius service install` |
| `--version vX.Y.Z` | Installs that release instead of the latest |
| `--uninstall` | Removes the programs and the service |

`MOBIUS_INSTALL_DIR` changes the target from `~/.local/bin`. `MOBIUS_RELEASE_URL` changes the download base, for mirrors and tests.

**Detection.** Linux or macOS, on x86-64 or ARM64; anything else stops before any download. Linux has a screen when `DISPLAY` or `WAYLAND_DISPLAY` is set. macOS has one unless the session came over SSH.

**The question** is read from `/dev/tty`, because standard input is the script itself under `curl | sh`. With no terminal and no option, the window is left out.

**Order of work.** Resolve one exact version, download everything into a temporary folder, verify SHA-256 checksums, then move files into place by rename. A failed download or checksum changes nothing. Two renames are not one atomic step, so the old daemon is kept until the window is in place: if replacing the window fails or the script is interrupted, the old daemon is restored. If only the service step fails, the new programs stay, because they match each other; the script says so and exits with an error. The script runs from a `main` call on its last line, so a cut-off download does nothing.

**Upgrades.** Running it again upgrades. An installed window is upgraded with the daemon without asking, so the two never drift apart; `--no-ui` removes it. An installed service is refreshed and restarted.

**Checks.** After installing, it reports a missing `claude` or `gh`, missing window libraries (with the Debian/Ubuntu, Fedora and Arch package names), and an install folder that is not on `PATH`. It never installs packages, uses `sudo` or edits shell profiles.

**Uninstall.** Removes the service, `mobius` and `mobius-desktop`. `~/.mobius` stays. If Claude or agy settings still call `mobius hook`, or still register the `mobius` MCP server, it stops and says to run `mobius init --uninstall-hooks` first, because those entries would otherwise point at a missing program. *(added)*

## Service

| | Linux | macOS |
|---|---|---|
| Kind | systemd user unit `mobius-outer.service` | LaunchAgent `io.github.heruujoko.mobius.outer` |
| Starts | at boot, with lingering enabled | at login |
| Restarts | on failure, after 10 s | on failure |
| Logs | `journalctl --user -u mobius-outer` | `~/.mobius/logs/outer.log` |

- It runs `mobius outer` as the user, never as root on their behalf.
- **PATH:** a service does not get the shell's `PATH`, so it would not find `claude`, `gh` or an ingester's own CLI. The absolute folders on `PATH` at install time are written into the service. Running the command again refreshes them.
- **Secrets are never written into the service file or printed.** On Linux the unit reads an optional `~/.mobius/service.env`, which the user creates with mode 0600. This is where `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token` goes on a VPS.
- **Lingering** (keeping the service running after logout, and starting it at boot) may need an administrator. If enabling it fails, the service still starts and the command prints `sudo loginctl enable-linger <user>`.
- **Special characters:** `%` is doubled in the unit. `$` is not: systemd takes the program path literally, and a doubled `$` names a different file (checked with systemd 262). systemd refuses program paths with quotes, backslashes or `*?[`, so the command rejects them with an explanation.
- Uninstalling leaves lingering on, because other services may rely on it.
- Without a systemd user session the command fails with an explanation and the manual command, `mobius outer`.

## Viewing a VPS

The dashboard keeps listening on `127.0.0.1` only. The laptop opens a tunnel and uses a browser or the window:

```sh
ssh -L 7745:127.0.0.1:7745 your-vps
```

If mobius already runs on the laptop, use another local port, such as `-L 7746:127.0.0.1:7745`, and `mobius-desktop --url http://127.0.0.1:7746`.

## Release files

`mobius_<os>_<arch>.tar.gz`, `mobius-desktop_<os>_<arch>.tar.gz` and `checksums.txt`, for `linux` and `darwin` on `amd64` and `arm64`.

- Every daemon is stamped with its version. Tag builds use the tag, and the workflow checks that the packaged program reports it. Pull request builds use `v0.0.0-ci`.
- The daemon is built without cgo, so one Linux file works on any distribution.
- The Linux window is built on Ubuntu 22.04 for the oldest practical glibc, natively on each processor type.
- Pull requests that touch the installer or this workflow build all files without publishing. Only the publishing job has write access.

## Limits

- Checksums come from the same place as the files. They catch damaged downloads, not a compromised GitHub account.
- macOS files are not notarized. Files fetched with `curl` are not quarantined; ones downloaded in a browser would be.
- The Linux window needs GTK 3 and WebKitGTK 4.1.
- Not included: Homebrew, apt or other packages, a macOS `.app`, a Linux menu entry, Windows, automatic updates, and a service for the older `mobius daemon`.

## Done means

| # | Criterion | Evidence |
|---|---|---|
| 1 | Install with and without the window, upgrade, uninstall, bad checksum, unsupported system | Go tests that run the real script against a local fake release, on Linux and macOS |
| 2 | A failed or interrupted install leaves the previous version working, never a mix of versions | same tests, including a failure and a signal between the two replacements |
| 3 | A clean Linux container with no screen or Go serves the dashboard | container script, run locally and in CI |
| 4 | The service starts, survives a crash and is removed | real systemd and launchd on CI runners |
| 5 | All release files build before any tag exists | release workflow on the pull request |
| 6 | No secret reaches a service file or output | Go test |
| 7 | The first real download works | only checkable after the first release, which needs the maintainer's go-ahead |
