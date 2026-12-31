# Outer Loop Prototype — Design

**Date:** 2026-12-30
**Status:** Approved
**Branch:** `feat/outer-loop-prototype`

---

## Goal

Run the outer loop on its own and watch it on a dashboard: on a schedule, Claude pulls problems from a source, grades them P0–P3, and they appear as cards in the **Outer** column.

Mobius is a framework to adapt, not a finished product. It provides the clock, the input format, the board and a skill that helps adopters write an ingester. Adopters provide the ingesters.

## Decisions

| Topic | Decision |
|---|---|
| Daemons | One per loop. This branch builds only the outer one. |
| Agents | Started fresh on each clock tick; they clean up and exit when done. |
| Input | The agent pulls it. The first source is GitHub issues, through the `gh` CLI. |
| Customization | Ingesters are skill folders in `~/.mobius/ingesters/<name>/`: a `SKILL.md` and a settings file. |
| Defaults | Mobius ships a default ingester skill and default grading rules. Adopters override them in `~/.mobius`. |
| Grading | Done by Claude as its own step, using the adopter-editable rules below. |
| Handoff to inner loop | An on/off setting in `~/.mobius`. Off: graded cards stay in Outer. On: does nothing until the inner loop is built. |
| Outer agent | Claude |
| Dashboard app | Wails window (Go) around a page served by the daemon |
| Platforms | Linux and macOS |
| Test repos | `heruujoko/mothership` and `heruujoko/ai-agent-settings` |

### Default grading rules

| Grade | Meaning |
|---|---|
| **P0** | Security; user-impacting issue with high severity that blocks a flow |
| **P1** | Feature request or bug with high impact |
| **P2** | Improvement feature, performance, logging, monitoring |
| **P3** | Non-security dependency bump, nit feedback, small tweaks to your own local AI agent skills, documentation / KB |

### Not on this branch
Inner daemon and workers, the TODO handoff, approval screens, sources other than GitHub issues, `agy` as the outer agent.

---

## 1. How the Outer Loop Runs (approved)

`mobius outer` is a Go daemon with its own database, port and dashboard. It is the clock: it wakes agents and stores results. Each enabled ingester has its own schedule.

```text
 clock tick (per ingester)
     │
     ▼
 1. WAKE    fresh Claude in an empty temporary folder
     │      given: the ingester's SKILL.md + problems already known
     ▼
 2. FETCH   pulls from the source by asking mobius to run allowed commands
     │
     ▼
 3. SUBMIT  each new or changed problem, as SignalIn
     │
     ▼
 4. CHECK   daemon validates the format and drops duplicates
    + GRADE Claude grades what is left: P0–P3 plus a one-line reason
     │      given: grading.md + the problems; no tools
     ▼
 5. CLEAN   processes exit; temporary folder and sessions are deleted
     │      kept: cards and a run record (time, count, cost, error)
     ▼
 cards appear in Outer, P0 first
```

### Why grading is separate from fetching
- Grading rules stay the same across every source.
- The grader reads untrusted text but holds no tools, so malicious issue text cannot make it run anything.
- Nothing new means no grading call.
- Regrading after a rule change does not require fetching again.

The cost is a second Claude call on ticks that find something new. New problems are graded in one batch.

### Defaults
- **Schedule:** every 15 minutes, set per ingester, plus **Run now** on the dashboard.
- **Overlap:** a tick is skipped while that ingester's previous run is still going.
- **Stuck runs:** stopped after 5 minutes and shown as failed; the next tick tries again.
- **Failed grading:** the card still appears, marked ungraded, and is retried on the next tick.
- **Isolation:** one broken ingester does not stop the others.
- **Handoff setting on:** cards still stay in Outer, and the dashboard says the inner loop is not built yet.

### Reuse
- **Reused:** storage, event log, `SignalIn`, and the Claude launcher once its launch bug is fixed (`stream-json` needs `--verbose`).
- **Added to `SignalIn`:** grade and grade reason.
- **Left in place but unused here:** candidates, approvals and the all-in-one `mobius daemon`.

---

## 2. Ingesters (approved)

### Defaults and overrides
Defaults are built into the `mobius` binary, so they improve with upgrades. A file in `~/.mobius` overrides the matching default:

| File | Built-in default | Override rule |
|---|---|---|
| `grading.md` | the P0–P3 rules above | replaces the whole file |
| `ingesters/github-issues/SKILL.md` | fetch open issues with `gh` | replaces the whole file |
| `ingesters/github-issues/ingester.toml` | schedule, model, allowed commands | merged key by key |

A folder in `~/.mobius/ingesters/` with a new name adds a source.

The one thing mobius cannot default is which repositories to read, so `github-issues` stays off until the adopter lists them. The smallest working setup is:

```toml
# ~/.mobius/ingesters/github-issues/ingester.toml
enabled = true

[settings]
repos = ["owner/repo"]
```

### Default settings for `github-issues`

```toml
enabled  = false
schedule = "15m"
model    = "sonnet"
allowed_commands = ["gh issue list", "gh issue view"]

[settings]      # free-form, passed to the agent
repos = []
```

### Responsibilities
- **`SKILL.md`** says where to look, what counts as a problem, what to skip and how to fill in each `SignalIn` field.
- **Mobius** adds the output format and the list of known problems, gives the agent one tool for submitting, rejects malformed problems with a usable reason, and blocks commands not on the allowed list.
- **Logins** stay out of these files. An ingester uses the CLI's existing login, such as `gh auth`.

### Guide skill: `create-ingester`
Ships with mobius and runs in a normal Claude session. It asks about the source, writes both files using `github-issues` as the template, suggests the smallest read-only command list, and does a test run that shows what would be fetched without saving. New ingesters stay off until enabled.

---

## 3. Dashboard (approved)

The page is plain HTML, CSS and JavaScript, embedded in the binary and served by `mobius outer` at `http://127.0.0.1:7745`. No Node build. The sidebar has **Loops** and **Settings**.

### Window
A small Wails app opens that page in its own window. The daemon does the work, so the outer loop keeps running when the window is closed, and the same page also works in a normal browser. The window app is a separate binary: it needs the system WebKit libraries, and the daemon should not.

**Why Wails:** we built the same window in Tauri, Wails and Kotlin (Compose Desktop) and compared them on Linux.

| | Tauri | Wails | Kotlin |
|---|---|---|---|
| Look and feel | same page | same page | not compared; dropped |
| Opens in (median of 3) | 0.29 s | 0.27 s | not measured |
| Memory, including WebKit | about 177 MB | about 175 MB | not measured |
| App size | 15.5 MB | 9.2 MB | not measured |
| App code | Rust | Go | Kotlin |

Tauri and Wails felt the same in use, and Wails keeps the project in one language. Kotlin was dropped after its packaged launcher crashed repeatedly in testing; the cause was not investigated. The memory figures were taken with another prototype window open part of the time, so they read low. macOS was not tested.

### Visual direction
Inspired by the Deska app window: dark only, with separate rounded panels on a near-black background (`#0a0b0e`) with a faint dot grid.
- Panels `#14161b`, radius 12px, thin light border, 10px gaps. Cards `#1c1f26`, radius 8px.
- Text `#eef1f5`, 13px, never below 11px. Monospace for issue numbers, repos, times and commands.
- Coral `#f0895f` for the selected menu item, focus and **Run now**. Green `#34c77b` only while something is running.
- P0 red, P1 amber, P2 blue, P3 grey, always with the label.
- Improve on the prototype: a shorter header, so more cards fit on screen.

### Loops
- **Status bar:** one line per ingester with its state (waiting, fetching, grading, failed), next run, last result, cost and **Run now**.
- **Board:** Outer, TODO, In progress, In review, Ready, Done, in that order. Only Outer is filled on this branch; the others say the inner loop is not built yet.
- **Cards:** grade, title, repo and issue number, sorted P0 first. New cards appear without a reload.
- **Card details:** the issue text (up to 4,000 characters, as submitted by the agent), the reason for the grade and a link to the source.
- **Changed issue:** graded again on the same card.
- **Closed issue:** its card leaves Outer on the next tick.

### Settings (read-only)
- The inner loop handoff setting.
- Each ingester's schedule, repos and allowed commands.
- The grading rules in use, and whether each file is the default or an override.

Settings are changed by editing files in `~/.mobius`, and apply on the next tick without a restart.

### Not included
Dragging cards, changing a grade by hand, editing settings in the browser.

---

## 4. Safety and Testing (approved)

### Safety
Anyone can write an issue on a public repo, so issue text is untrusted.

- **Fetching agent:** has no shell and no file access. It asks mobius to run a command, and mobius runs it only if it matches `allowed_commands`. It can also submit problems, and nothing else. It gets none of the user's personal Claude setup. (Tested: giving Claude its own shell with an allowed list is not enough, because it still ran `id`, which was not listed.)
- **Grading agent:** has no tools. The worst a malicious issue can do there is get a wrong grade.
- **Dashboard:** shows issue text as plain text, and only answers on the local machine.
- **Limits:** no grading call when nothing is new. (The 5-minute run limit and the 30 runs per hour limit were removed on 2026-12-31.)

**Scope belongs to the adopter.** An ingester can read whatever its CLI login can access, public or private. Which repos it should read is set by `SKILL.md` and `[settings]`. Mobius passes these to the agent but does not enforce them. So a malicious issue could persuade the agent to read another repo the CLI login can access, and that text would reach Claude and the local board. The agent has no command for posting it elsewhere. Adopters who need a hard limit can narrow `allowed_commands` or use a login with less access.

### Testing

| Test | Uses Claude quota |
|---|---|
| Automated: schedule, duplicates, overrides, failures and restarts, with a fake Claude and fake `gh`, on Linux and macOS in CI | No |
| Sample issues for the real grader: at least one per grade, plus one that tries to trick it | A little |
| Live run on the test repos: five cards appear, and a second run adds no duplicates | A little |
| Dashboard: board, card details and Settings, checked with screenshots | No |

The two test repos are our setup, not a product rule. Live runs only read from GitHub.

### Expected grades in the live run

| Issue | Grade |
|---|---|
| mothership #16, Hermes host support | P1 |
| mothership #18, execution profiles | P1 |
| mothership #19, risk-based review | P2 |
| mothership #21, validation tests | P2 |
| ai-agent-settings #23, per-project adjudicator profiles | P2 |

A different grade is a prompt to review the rules, not an automatic failure.
