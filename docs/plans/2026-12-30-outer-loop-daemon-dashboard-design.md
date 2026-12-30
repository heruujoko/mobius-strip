# Outer Loop Prototype — Design

**Date:** 2026-12-30
**Status:** In brainstorming. Section 1 approved; sections 2–4 not yet reviewed.
**Branch:** `feat/outer-loop-prototype`

---

## Goal

Run the outer loop on its own and watch it in a browser: on a schedule, Claude pulls problems from a source, grades them P0–P3, and they appear as cards in the **Outer** column.

Mobius is a framework to adapt, not a finished product. It provides the clock, the input format, the board and a skill that helps adopters write an ingester. Adopters provide the ingesters.

## Decisions

| Topic | Decision |
|---|---|
| Daemons | One per loop. This branch builds only the outer one. |
| Agents | Started fresh on each clock tick; they clean up and exit when done. |
| Input | The agent pulls it. The first source is GitHub issues. |
| Customization | Ingesters are skill folders in `~/.mobius/ingesters/<name>/`: a `SKILL.md` and a settings file. |
| Grading | Done by Claude as its own step, using the adopter-editable rules below. |
| Handoff to inner loop | An on/off setting in `~/.mobius`. Off: graded cards stay in Outer. On: does nothing until the inner loop is built. |
| Outer agent | Claude |

### Default grading rules

| Grade | Meaning |
|---|---|
| **P0** | Security; user-impacting issue with high severity that blocks a flow |
| **P1** | Feature request or bug with high impact |
| **P2** | Improvement feature, performance, logging, monitoring |
| **P3** | Non-security dependency bump, nit feedback, AI agent local skill update, documentation / KB |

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
 2. FETCH   pulls from the source, using only that ingester's allowed commands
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

## Still to Review

2. Ingester folder and the guide skill
3. Dashboard
4. Safety and testing
