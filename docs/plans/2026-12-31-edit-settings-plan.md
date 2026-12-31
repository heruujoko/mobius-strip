# Edit settings from the herdr panel: design and plan

Status: requested 2026-12-31. Branch `feat/edit-settings`, stacked on `feat/herdr-ui`. This replaces the earlier decision that every settings page is read-only, for the herdr app panel only. The browser, desktop and terminal pages stay read-only for now.

## What can change

| Setting | Key | Control | Accepted |
|---|---|---|---|
| Auto-send to inner loop | `outer.auto_signal_inner` | switch | true, false |
| Grading model | `outer.grading_model` | text | a model name |
| Source on or off | `ingester.NAME.enabled` | switch | true, false |
| Schedule | `ingester.NAME.schedule` | text | 1m or more |
| Model | `ingester.NAME.model` | text | a model name |
| Repositories | `ingester.NAME.settings.repos` | list | `owner/repo`; only shown when the source has `repos` |

**Stay read-only:** HTTP address and database (a wrong value cuts the panel off, and both need a restart), API token (a secret), allowed commands (they limit what an agent that reads public issue text may run), other source settings, and instructions.

**Removed 2026-12-31, at the user's request:** the run time limit (`outer.run_timeout`) and the hourly run limit (`outer.max_runs_per_hour`). Both the settings and the limits are gone. What still bounds runs: each source runs on its own schedule (1 minute or more) and never twice at once, each command an agent runs has its own time limit, and mobius waits when Claude reports a usage limit. A Claude run that hangs keeps its source busy until the daemon restarts; other sources continue.

## `mobius settings set KEY=VALUE...`

- The program edits `~/.mobius/mobius.toml` or `~/.mobius/ingesters/NAME/ingester.toml` itself. The daemon gets no writing API: that would let any local process, or an agent, change what mobius runs.
- One call changes one file, with all its keys or none. Lists use commas; an empty value is an empty list.
- Only the values change. Comments, order, unknown formatting and other keys stay. A missing key is added to its table, a missing file is created with only the changed keys.
- Before replacing the file, the new text is loaded with the real loader and compared with the old values: exactly the requested keys may differ. Anything else is refused and nothing is written. A setting that the daemon would reject is refused with the reason, for example turning on GitHub issues without a repository.
- The file is replaced atomically, keeps its mode, and follows a symbolic link to the real file. New files get 0600 and folders 0700. If the file changed meanwhile, the call stops.
- `--json` prints `{"ok": true}` or `{"error": {"kind": "invalid" | "other", "message": "..."}}`. Exit codes: 0, 1 error, 2 usage.

Every changed value is checked against a fixed list of keys. Model names may not start with `-`, because they become command arguments.

## The panel

- Editable rows show a control; the others show text and stay grouped under "Read only".
- Changes are a draft. A bar with **Save** and **Cancel** appears per section (General, and each source). Polling never overwrites a draft or moves the cursor.
- Turning a source on shows "Each check uses Claude quota." before saving.
- A refused value shows the reason beside the bar and keeps the draft.
- After saving, the panel waits until the daemon reports the new values. If it does not within about 10 s, it says so: the daemon may run on another machine or with another home.
- **Closing:** beside a terminal and in a tab, the board gets an × in its header that closes only its own pane.
- Escape in a field leaves the field; it does not close anything.

## Acceptance criteria

| # | Criterion | Evidence |
|---|---|---|
| 1 | Each key in the table can be set, in a missing, empty, commented and complete file | Go tests |
| 2 | Comments, order and other keys survive; exactly the requested values differ | Go tests, including fuzz-like cases: inline tables, dotted keys, multi-line arrays, quoted keys, CRLF, no final newline |
| 3 | Invalid values, unknown keys, broken files, a changed file and a read-only folder leave the file untouched with a clear reason | Go tests |
| 4 | The panel edits, saves, cancels and shows errors; polling keeps drafts | Node tests, `herdr-app check` states at 400 and 1200 px |
| 5 | A running daemon picks up a change without a restart | Go test or real run in a temporary home |
| 6 | The × closes only the board | Node tests; the real app |
| 7 | All existing checks pass | Command output, CI |

## Tasks

1. `internal/settings` and `cmd/mobius/settings.go` (criteria 1-3, 5). Use go-toml's `unstable` parser for positions.
2. `internal/herdr/mod` (criteria 4, 6).
3. Docs, review, pull request onto `feat/herdr-ui` (in main).
