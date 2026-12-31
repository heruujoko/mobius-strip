# Terminal board, herdr plugin and UI choice: design

Status: approved 2026-12-31. Builds on the [installer design](2026-12-31-installer-design.md).

> **Changed the same day.** The first version put the board in the terminal herdr (TUI) as a plugin. The maintainer uses the **herdr app**, a separate desktop program, so the plugin is replaced by a native mod. This revision wins over the sections below where they differ.
>
> **Facts, checked against herdr-app 0.1.21**
>
> - The app loads JavaScript mods from `~/.config/herdr-app/mods/<name>/` (or `$HERDR_APP_HOME`) and reloads them live. They draw native elements; there is no web view.
> - A mod can be a tab, pane or overlay. `mod.json` can add an entry to the command palette, so no key or layout file has to change.
> - `exec` runs a program with the user's environment. `cx.open_url` opens a link.
> - `herdr-app check <folder>` loads a mod once and reports errors.
> - The app and the terminal herdr have separate programs, settings and plugins.
>
> **Mod.** The same screen as the dashboard: a sidebar with Loops and Settings, ingester status with Run now, six columns, card details. It uses the app's theme colours. It opens as a tab from the command palette ("mobius board") or a key that the user adds.
>
> **Data.** The mod runs `mobius board --json` and `mobius board --run NAME` instead of calling the API. The program already knows the address and token and cleans untrusted text, so the mod holds no secrets and repeats none of that.
>
> **`mobius herdr install|uninstall|status`.** Install writes the mod's files, which are embedded in `mobius`, with the absolute path of `mobius` and a marker file. It never touches a `mods/mobius` folder without the marker, nor the user's keys, layouts or settings. `open` is removed.
>
> **Installer.** `--ui herdr` means the app. The plugin is installed when the marker exists, so the installer detects and removes it without running `mobius`. That also works when `mobius` is old, broken or missing.
>
> `mobius board` stays: it is useful over SSH.
>
> **Placement, after trying it.** The maintainer wants the board level with the terminals, not floating. The command palette offers two entries: beside the terminal (a split pane) and as a tab. Below about 640 px the lanes become one list grouped by grade, with the lane counts in a line at the bottom. The floating overlay is dropped as an entry. A fixed column in the window would need a personal copy of herdr's layout, so it is left to the user.

## Goal

Show the outer loop board inside [herdr](https://herdr.dev), and let the installer set up one of three UIs: the herdr plugin, the desktop window, or none (headless). Running the installer again switches between them.

## Facts checked against herdr 0.9.5

- Plugins draw only in terminal panes. A web page or the Wails window cannot be embedded.
- Popup panes exist since 0.7.4. They have no pane ID.
- `herdr plugin link DIR` works without a running server and can be repeated.
- `herdr plugin unlink ID` needs a running server. `herdr plugin uninstall ID` works with or without one, also for linked plugins, and leaves the files.
- Linked plugins are listed in `herdr plugin list --json` under `result.plugins[]` with `plugin_id` and `plugin_root`.
- A plugin action receives `HERDR_BIN_PATH` and can open the plugin's own popup.
- herdr's `PATH` may lack the install folder, so the plugin needs an absolute program path.

## Parts

### `mobius board`

A terminal client of the existing `/v1/outer/*` API, so it changes nothing in the daemon.

- **Loops page:** ingester status lines, then six columns. Narrow terminals show fewer columns, always including the selected one.
- **Settings page:** read-only, same content as the dashboard.
- **Keys:** arrows or `hjkl` move, `Enter` shows details, `o` opens the source, `r` runs an ingester now, `Tab` switches page, `Esc` goes back, `q` quits. `Esc` on the board also quits, so a popup closes easily.
- **Address:** `--url`, else `outer.http_addr` from `mobius.toml`. Loopback only, like the desktop window. The token comes from `MOBIUS_API_TOKEN`, else `daemon.api_token`.
- **Failures:** a stopped daemon shows how to start it and reconnects by itself. After a lost connection the last board stays, marked as possibly out of date.

**Issue text is untrusted.** Escape sequences, control characters and bidirectional overrides are removed before drawing; otherwise an issue could move the cursor, set the clipboard or disguise text. Only `http` and `https` links open, without a shell.

Library: Bubble Tea v2 and Lip Gloss v2.

### `mobius herdr install | uninstall | status | open`

`install` writes `~/.mobius/herdr-plugin/herdr-plugin.toml` with the absolute path of `mobius`, links it, and prints the shortcut to add to herdr's config. The plugin ID is `mobius`; its actions are `mobius.open` (popup, 90% of the screen) and `mobius.open-tab`. mobius never edits herdr's config.

`status` exits 0 installed, 4 not installed, 1 error, matching `mobius service status`.

The manifest is generated, not kept in the repository for `herdr plugin install`: such a copy could not know where `mobius` is.

### Installer

`--ui desktop|herdr|headless` replaces `--ui` and `--no-ui`. No release has shipped those, so nothing breaks.

| Situation | Choice |
|---|---|
| `--ui X` | X |
| Terminal available | Menu of the three. Enter keeps the current UI on a re-run; on a first install it picks desktop with a screen, else herdr if installed, else headless |
| No terminal | Keep what is installed; headless on a first install |

Choosing a UI, by option or menu, removes the others. Without a choice nothing is removed.

Switching must never leave the user with neither UI because of a failure:

- herdr missing or too old stops the installer before any download.
- desktop to herdr removes the window only after the plugin is linked.
- herdr to desktop or headless removes the plugin only after the new programs are in place.

A failed plugin step exits 1 and names the command to retry, like a failed service step. `--uninstall` also removes the plugin. Switching runs a normal install, so it also upgrades.

## Not included

Sidebar counts, P0 notifications, both UIs through one choice, editing herdr's config, Windows.
