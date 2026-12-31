# Terminal board, herdr plugin and UI choice: plan

Design: [2026-12-31-herdr-ui-design.md](2026-12-31-herdr-ui-design.md). Branch `feat/herdr-ui`, stacked on `feat/installer`. Tests first in every task. Editing tasks run one after another.

## Acceptance criteria

| # | Criterion | Evidence |
|---|---|---|
| 1 | `mobius board` shows cards, status, details and settings from a running daemon, and "run now" sends the POST | Go tests with a fake API; a real run in a pseudo-terminal |
| 2 | Escape sequences, control and bidi characters in any API text never reach the terminal | Test that feeds hostile text through every field and every page |
| 3 | A stopped daemon gives instructions; the board reconnects by itself | Test |
| 4 | `mobius herdr install` links the plugin, and `mobius.open` opens the popup | Real herdr 0.9.5, isolated home and server |
| 5 | `mobius herdr uninstall` works with herdr running, stopped, and missing | Tests; real herdr for the first two |
| 6 | The installer offers three UIs, and all six switches between them end with only the chosen one | Tests |
| 7 | A failure while switching keeps the old UI; missing herdr stops before any download | Tests |
| 8 | No terminal and no option keeps the installed UI | Test |
| 9 | `--uninstall` removes the plugin and keeps the rest of `~/.mobius` | Tests |
| 10 | Existing tests, vet, shellcheck and the clean container install pass on Linux; CI passes on both systems | Command output, CI |

## 1. `mobius board`

**Files:** `internal/board/*` (client, text cleaning, model, view, tests), `cmd/mobius/board.go` + test, `cmd/mobius/main.go`, `go.mod`, `go.sum`.

**Action:** Build the board from the design. Reuse the API types in `internal/outer`. Move the loopback URL rule into a shared internal package only if the separate `desktop` module can import it; otherwise copy it and test the same cases. Clean text once, where API data enters the client, so no view can forget it; newlines stay only in body and instruction text. Limit response size and time. Never print the token.

**Verify:** `go test -race ./internal/board ./cmd/mobius`; `CGO_ENABLED=0 GOOS=darwin go build ./cmd/mobius`.

**If skipped:** the plugin has nothing to show.

## 2. `mobius herdr`

**Files:** `internal/herdr/*` + tests, `cmd/mobius/herdr.go` + test, `cmd/mobius/main.go`.

**Action:** As in the design. Resolve the program path with `service.ResolveExecutable`, and encode TOML with the library. Write the manifest atomically. `min_herdr_version = "0.7.4"`. Uninstall uses `herdr plugin uninstall mobius`, removes only a plugin whose root is our folder, and deletes that folder last. With herdr missing it deletes the folder and says so. Add a real-herdr test that skips when herdr is absent and always uses its own home and socket.

**Verify:** `go test -race ./internal/herdr ./cmd/mobius`.

**If wrong:** a stale entry in herdr points at a missing program.

## 3. Installer

**Files:** `install.sh`, `internal/integration/install_test.go`, `scripts/test-install-container.sh`.

**Action:** The choice table and the switching order from the design. Keep the existing signal, restore and closed-output behaviour. Extend the `mobius` stub with `herdr`.

**Verify:** `go test -race ./internal/integration`, also with `INSTALL_TEST_SHELL=dash`; `shellcheck`; `scripts/test-install-container.sh`.

**If wrong:** a switch could remove a working UI.

## 4. Documentation

**Files:** `README.md`, `docs/runbooks/install.md`, `docs/runbooks/outer-loop.md`. Written in main: choosing and switching the UI, board keys, the herdr shortcut, and herdr on a VPS without an SSH tunnel.

## 5. Review and PR

Main reviews the diff (two rounds at most), runs every check, then opens a PR onto `feat/installer` and requests a pod review. Stops there: no merge, tag or release.

## 6. Native mod for the herdr app (replaces the terminal plugin)

See the change note in the design.

| # | Criterion | Evidence |
|---|---|---|
| 11 | The mod shows status, cards, details and settings, and starts a run | `herdr-app check` in several states; the real app |
| 12 | A stopped daemon, a missing `mobius` and bad output each give a clear message and recover | Check with stub programs; the real app |
| 13 | Install, repeat, repair and uninstall touch only our folder; a folder that is not ours is refused | Go tests |
| 14 | The six UI switches and all failure cases still hold, also with a missing or older `mobius` | Installer tests |

**Files:** `internal/herdr/` (rewritten, with `mod/` embedded), `cmd/mobius/{herdr,board}.go`, `internal/board/`, `install.sh`, tests, docs.

**Also fix the review findings on #6:** use a real terminal check instead of "any character device", and do not print a fixed dashboard address when `outer.http_addr` differs. The third finding, stale plugin detection, goes away with the marker.

## 7. Compact view and placement

| # | Criterion | Evidence |
|---|---|---|
| 15 | A narrow board shows one list grouped by grade, lane counts, details and settings without sideways scrolling | `herdr-app check` states at several widths; the real app |
| 16 | The palette opens the board beside the terminal, about 400 px wide, and as a tab | The real app |
| 17 | A width that the user sets afterwards stays | The real app |

**Files:** `internal/herdr/mod/`, its tests, `internal/herdr/herdr.go` (printed shortcut), docs.
