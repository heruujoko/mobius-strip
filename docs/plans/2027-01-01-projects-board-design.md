# Projects Boards, Uppercase Columns & Ingesters Tab — Design

**Date:** 2027-01-01  
**Status:** Approved (`/codework /goal /l3` autonomous execution)  
**Branch:** `feat/projects-board`

---

## Goal

1. Rename all six board columns to ALL UPPER CASE: **`OUTER`**, **`TODO`**, **`IN PROGRESS`**, **`IN REVIEW`**, **`READY`**, **`DONE`**.
2. Introduce **Projects** under **Loops**: each project has a `name`, `description`, running mode (`INHERIT`, `INGEST ONLY`, `FREEZE`), and its own 6-column board. Incoming signals auto-categorize against active projects' names and descriptions; only uncategorized items land on the default `Loops` board. Users can manually assign any item to any available board without changing its priority or state, and click **Repopulate** on a project board to re-evaluate items and reassign matching ones.
3. Move all ingester status rows, `Run now` actions, and per-source skill info into a dedicated **Ingesters** tab alongside **Loops** and **Settings**.

---

## Working Task Contract

### Acceptance Criteria & Verification

| # | Criterion | Verification Method & Expected Evidence |
|---|---|---|
| AC1 | All six column titles render as `OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE` in `GET /v1/outer/board`, Herdr mod, web dashboard, and `mobius board` TUI | `go test -race -count=1 ./internal/outer/... ./internal/board/... ./internal/herdr/... ./internal/dashboard/...` |
| AC2 | Projects (`id`, `name`, `description`, `mode` in `inherit \| ingest_only \| freeze`) persist in SQLite `outer.db` with full CRUD via `/v1/outer/projects*` and CLI flags; deleting a project atomically unassigns its cards back to `Loops` preserving grades and states; `UpsertProblem` preserves `ProjectID` and `ProjectManual` on revised signals | `go test -race -count=1 ./internal/store/... ./internal/outer/... ./cmd/mobius/...` |
| AC3 | Incoming signal grading categorizes signals against non-frozen projects' names & descriptions in the same tool-less structured LLM call (`project_id`, or `""` for uncategorized on `Loops`); `FREEZE` locks a project board completely (nothing auto-routed in, nothing moved in/out by `Repopulate` or manual assign, and ingester `UpsertProblem`/`CloseProblems` do not mutate frozen cards); `INGEST ONLY` triages incoming signals without inner-loop handoff; `INHERIT` follows `outer.auto_signal_inner` | `go test -race -count=1 ./internal/store/... ./internal/outer/... ./internal/integration/...` |
| AC4 | Manual card board assignment (`PATCH /v1/outer/cards/{id}/project` & UI/CLI) moves any non-frozen card to any non-frozen board (`Loops` or a project), sets `ProjectManual = true`, and leaves `grade`, `grade_reason`, and `status` untouched | `go test -race -count=1 ./internal/store/... ./internal/outer/... ./internal/board/... ./internal/herdr/...` |
| AC5 | **Repopulate** (`POST /v1/outer/projects/{id}/repopulate` / `POST /v1/outer/repopulate`) runs on the serial FIFO worker (`maxConcurrent == 1`), re-reads non-manually-assigned cards outside frozen projects, reassigns matching cards without changing `grade`/`grade_reason`/`status`, skips frozen boards in/out, and reports live/last status on `Board` | `go test -race -count=1 ./internal/outer/... ./internal/integration/...` |
| AC6 | Herdr mod, web dashboard, and `mobius board` TUI expose **Loops** (with collapsible Herdr-style Projects tree + `+` create button in sidebar, project board header with `INHERIT` / `INGEST ONLY` / `FREEZE` selector, Edit/Delete, and **Repopulate**, plus card details board assignment), a dedicated **Ingesters** tab (moving all ingester status rows, `Run now`, and source skill details off Loops & Settings), and **Settings**; all strings cleaned (`TestEveryFieldIsCleaned`), CSP enforced (`embed_test.go`), `herdr-app check` passes all states, and Linux CI is green | `go test -race -count=1 ./... && go vet ./... && bash -n install.sh scripts/test-install-container.sh` + green PR CI |

---

## Architecture

### 1. Data Model & SQLite Schema (`internal/domain/`, `internal/store/`)

- **`domain.ProjectMode`:**
  - `ProjectModeInherit = "inherit"` (UI label: `INHERIT`) — follows `outer.auto_signal_inner`
  - `ProjectModeIngestOnly = "ingest_only"` (UI label: `INGEST ONLY`) — triages/grades incoming signals only; never hands off to inner loop
  - `ProjectModeFreeze = "freeze"` (UI label: `FREEZE`) — locks the board completely: nothing coming in or out (blocks auto-categorization in, blocks `Repopulate` in/out, blocks manual moves in/out, blocks ingester `UpsertProblem`/`CloseProblems` on cards in that project, blocks inner-loop handoff)
- **`domain.Project`:** `ID`, `Name`, `Description`, `Mode`, `CreatedAt`, `UpdatedAt`.
- **SQLite `projects` table** (additive in `schemaSQL`):
  ```sql
  CREATE TABLE IF NOT EXISTS projects (
      id TEXT PRIMARY KEY,
      name TEXT NOT NULL UNIQUE COLLATE NOCASE,
      description TEXT NOT NULL DEFAULT '',
      mode TEXT NOT NULL DEFAULT 'inherit',
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL
  );
  ```
- **`domain.SignalIn` additions (stored in `signals.payload_json`):**
  - `ProjectID string` (`json:"project_id,omitempty"`): `""` = uncategorized (`Loops` board), else `proj_<hex>`.
  - `ProjectManual bool` (`json:"project_manual,omitempty"`): `true` once manually assigned by the user (including manual moves back to `Loops`), preventing auto-triage or `Repopulate` from overriding the user's explicit placement.
- **Transactional invariants (`internal/store/outer.go`):**
  - `UpsertProblem`: if an existing open card belongs to a `freeze` project, leaves it untouched and returns `"unchanged"`; otherwise preserves `ProjectID` and `ProjectManual` across `"changed"` revisions.
  - `CloseProblems`: skips cards belonging to a `freeze` project.
  - `DeleteProject`: in one transaction, clears `project_id` and `project_manual` on all cards in that project (preserving `grade`, `grade_reason`, and `status`) and deletes the project row.
  - `AssignCardProject`: verifies card exists & is not closed, checks neither current nor target project is `freeze` (`ErrProjectFrozen`), sets `ProjectID` + `ProjectManual = true` without modifying `Grade`, `GradeReason`, or `Status`.
  - `SetGradeAndProject` / `ApplyRepopulateAssignments`: re-verify project existence & non-frozen status inside the SQLite transaction so concurrent freeze/delete while an LLM call is in flight never violates `FREEZE`.

### 2. Auto-Categorization & Repopulate (`internal/outer/`)

- **Auto-categorization during `gradeBatch`:**
  - Queries `Store.ListProjects(ctx)` and filters to non-frozen projects (`mode != "freeze"`).
  - When no non-frozen projects exist: prompt and `gradeSchema` remain unchanged (preserving backward compatibility and zero overhead).
  - When non-frozen projects exist: inserts `Projects (JSON):\n<projectsJSON>\n\n` **before** `Untrusted problem data (JSON):\n<problemsJSON>` and uses `gradeWithProjectsSchema` (with `"project_id": {"type": "string"}` in `required`, using `""` when no project clearly matches).
  - Uses the existing zero-tool structured output call — no extra LLM round-trip and no prompt-injection tool surface.
- **`Repopulate` (`Service.Repopulate(projectID)`):**
  - Queued on the same serial FIFO `Service.worker()` goroutine (`maxConcurrent == 1` across all LLM runs).
  - If `projectID != ""`: verifies project exists (`ErrUnknown` → 404) and is not `freeze` (`ErrProjectFrozen` → 409).
  - Returns `ErrBusy` (409) if a repopulate is already running or queued.
  - Collects all open cards where `!p.ProjectManual` and whose current project is not `freeze`, plus all non-frozen projects (`id`, `name`, `description`).
  - Batches up to 20 cards per tool-less structured LLM call (`repopulateSchema`: `{"assignments": [{"id", "project_id"}]}`) on the configured `harness` and `cfg.Outer.GradingModel`.
  - Applies valid assignments via `Store.ApplyRepopulateAssignments` without changing any card's `grade`, `grade_reason`, or `status`.

### 3. HTTP API & CLI Surface (`internal/outer/http.go`, `internal/board/client.go`, `cmd/mobius/board.go`)

All mutation routes live under `/v1/outer/*` behind loopback Host validation, `ipc.PublicMiddleware` (same-origin, `Content-Type: application/json` on `POST`/`PATCH`, constant-time `Bearer` token), and `http.MaxBytesReader(w, r.Body, 1<<20)`:

| Method & Path | Purpose | Status Codes |
|---|---|---|
| `GET /v1/outer/board` | Returns uppercase columns, cards (`project_id`, `project_manual`), `projects[]`, `repopulate` status, `ingesters[]` | `200` |
| `GET /v1/outer/projects` | List projects with card counts | `200` |
| `POST /v1/outer/projects` | Create project (`name`, `description`, optional `mode`) | `201`, `400`, `409` (duplicate name) |
| `PATCH /v1/outer/projects/{id}` | Update `name`, `description`, and/or `mode` | `200`, `400`, `404`, `409` |
| `DELETE /v1/outer/projects/{id}` | Delete project and return its cards to `Loops` | `200`, `404` |
| `POST /v1/outer/projects/{id}/repopulate` | Queue repopulate from a project board | `202`, `404`, `409` (frozen or busy) |
| `POST /v1/outer/repopulate` | Queue repopulate globally | `202`, `409` (busy) |
| `PATCH /v1/outer/cards/{id}/project` | Manually assign card to `project_id` (`""` for `Loops`) | `200`, `400`, `404`, `409` (frozen) |

`mobius board --json` adds matching thin flags (`--create-project`, `--update-project`, `--delete-project`, `--assign-card`, `--repopulate`) so the Herdr mod never handles tokens or raw HTTP directly.

### 4. UI Layout Across Herdr, Web Dashboard & Terminal Board

- **3 top-level views:**
  1. **Loops** (and Projects nested underneath as a collapsible tree with `+` button, modeled on Herdr's sidebar):
     - Clicking **Loops** displays the uncategorized 6-column board (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`).
     - Clicking a **Project** displays that project's 6-column board plus a compact project bar showing name, description, `INHERIT` / `INGEST ONLY` / `FREEZE` segmented mode buttons, **Repopulate**, **Edit**, and **Delete**.
     - Clicking any card opens **Card details** with a **Board** assignment picker (`Loops` + non-frozen projects; disabled with explanation when the card is on a `FREEZE` board).
     - In Herdr compact mode (`width < 760`), the sidebar collapses into a compact top board/project bar + `+` button so `400px` beside-terminal panes stay clean.
  2. **Ingesters** (dedicated tab):
     - Displays all ingester status strips (`Next run`, `Last result`, error banner, **Run now** button) plus the skills folder path and read-only per-source skill cards (`github`, `clickup`, etc.).
  3. **Settings:**
     - Clean settings form: editable **General** (`outer.auto_signal_inner`, `outer.grading_model`), editable **Ingester** (`ingester.harness`, `ingester.model`, `ingester.schedule`), and read-only **Grading instructions**.
- **Terminal board (`mobius board`):** Cycles `Loops` / `Ingesters` / `Settings` with `Tab`, switches between `Loops` and projects with `[` / `]`, shows uppercase columns, and supports manual card move (`m`) and repopulate (`P`).
