# Installer implementation plan

**Goal:** one command installs mobius on Linux or macOS, with the desktop window optional.

**Design and acceptance criteria:** [2026-12-31-installer-design.md](2026-12-31-installer-design.md)

**Branch:** `feat/installer`, on top of `feat/outer-loop-prototype` (PR #4). It gets its own pull request, based on `main` once #4 is merged.

**Rules for every task:** failing test first; no new Go dependencies; no real network, home folder or service manager in Go tests; leave changes uncommitted for review.

Tasks 1 and 2 share `cmd/mobius/main.go`, so one implementer does both. Task 3 touches other files and can run alongside. Tasks 4 and 5 follow.

## 1. `mobius version`

**Files:** `cmd/mobius/main.go`, `cmd/mobius/main_test.go`

**Action:** add `var version = "dev"`, set by `-ldflags "-X main.version=v1.2.3"`. `mobius version` and `mobius --version` print `mobius <version>` and exit 0. Add it to the root usage.

**Verify:** `go test ./cmd/mobius/`; a build with the flag prints `mobius v1.2.3`.

## 2. `mobius service`

**Files:** create `internal/service/{service,systemd,launchd}.go` and tests, `cmd/mobius/service.go` and its test; modify `cmd/mobius/main.go`

**Action:**
- Pure functions render the unit and the plist from the executable, home and `PATH`. Escape for each format: `%` for systemd, but not `$`, which is literal in the program path; XML for launchd. Refuse program paths that systemd cannot run. Reject newlines. Keep only absolute `PATH` entries, without duplicates.
- Linux install: write `~/.config/systemd/user/mobius-outer.service` atomically (honour `XDG_CONFIG_HOME`), then `systemctl --user daemon-reload`, `enable`, `restart`, then `loginctl enable-linger`. A lingering failure is a warning.
- macOS install: write `~/Library/LaunchAgents/io.github.heruujoko.mobius.outer.plist`, `launchctl bootout` any old copy (ignore "not loaded"), then `bootstrap gui/<uid>`. Create `~/.mobius/logs` with mode 0700.
- Warn if `service.env` is readable by other users. Never read or print its contents.
- Uninstall is safe to repeat. Status exits 0 when running, 3 when installed but stopped, 4 when not installed.
- Run commands through an injected runner, like `setup.CmdRunner`.

**Verify:** `go test -race ./internal/service/ ./cmd/mobius/`. Tests cover exact command order, paths with spaces, `%`, `$HOME` and `${HOME}` (checked with real systemd where available), a missing service manager, a lingering failure, and that set `CLAUDE_CODE_OAUTH_TOKEN`, `MOBIUS_API_TOKEN` and `GH_TOKEN` values appear in neither file nor output. Run `systemd-analyze --user verify` on a rendered unit.

## 3. `install.sh`

**Files:** create `install.sh`, `internal/integration/install_test.go`

**Action:** implement the design's Installer section in POSIX `sh`, using only `curl`, `tar`, `sha256sum` or `shasum`, and standard tools. Find the latest version from the redirect of `/releases/latest`, not the rate-limited API. Accept only versions matching `vN.N.N` with an optional suffix. Extract only the expected file name from each archive.

**Verify:** the Go tests serve a fake release over a local HTTP server and run the real script with a temporary `HOME` and stub `uname`, `claude`, `gh` and `ldd`. Cases:
- window on, off, asked and with no terminal
- upgrade with and without the window; service refreshed on upgrade
- bad checksum, missing file and unsupported system, each leaving the old programs untouched
- a failure and a signal between the two replacements, each restoring the old daemon
- `--ui` with `--no-ui`, and an invalid version
- uninstall, repeated uninstall, uninstall stopped by remaining hooks, and by an MCP registration alone
- `~/.mobius` unchanged throughout; script cut off halfway does nothing

Also run `shellcheck install.sh` and run the script with `dash`.

## 4. Release workflow and real-system checks

**Files:** create `.github/workflows/release.yml`, `scripts/test-install-container.sh`; modify `.github/workflows/ci.yml`

**Action:**
- Runners: `ubuntu-22.04` for the x86-64 Linux files; `ubuntu-22.04-arm` for the ARM64 ones, so each daemon's version can be checked by running it; `macos-latest` for the macOS files, using `clang -arch x86_64` for the Intel window.
- Build every daemon with `-ldflags "-X main.version=<version>"`: the tag for a tag build, `v0.0.0-ci` for a pull request. Unpack each daemon that the runner can execute and check that `mobius version` reports it.
- Triggers: `v*` tags, and pull requests that touch these files. The publishing job runs only for a tag, needs every build and test job, and alone has `contents: write`.
- Add `shellcheck` and the container check to CI on Linux.
- Add a service check on both systems: install, wait for the dashboard, kill the process, confirm it comes back, uninstall, confirm nothing is left.
- The container script uses `debian:stable-slim` with only `curl` and `ca-certificates`, installs from a local fake release, starts `mobius outer` and requests the dashboard.

**Verify:** run the container script locally. Every new CI job passes on the pull request. Check the processor type of each file with `file`.

**Risk:** the service check may not work on a hosted runner that lacks a user session. If so, report criterion 4 as unverified on that system rather than weakening the check.

## 5. Documentation

**Files:** `README.md`, `docs/runbooks/outer-loop.md`, `desktop/README.md`, new `docs/runbooks/install.md`

**Action:** put the install command first in the README. The runbook covers options, a VPS walkthrough (install, sign in to `gh` and Claude, `service.env`, tunnel), upgrading, uninstalling and logs. Say that the command works only after the first release and once `install.sh` is on `main`; keep the build-from-source steps.

**Verify:** run each documented command that does not need a real release.

## Finish

1. Review the whole diff in main and run the full test suites for both modules.
2. Open the pull request and request one pod review, as for #4.
3. Get CI green, then stop.

Merging, and creating the first tag (suggested: `v0.1.0`), each need the maintainer's explicit go-ahead.
