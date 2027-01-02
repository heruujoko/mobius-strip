# Projects Boards, Uppercase Columns & Ingesters Tab Implementation Plan

> **For Implementer:** Follow RED/GREEN TDD task-by-task on the shared checkout (`feat/projects-board`). Write failing tests first, verify failure, implement minimal clean code, verify pass, and leave changes uncommitted for main-thread review.

**Goal:** Rename all six board columns to uppercase (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`), add Projects under Loops with auto-categorization, `INHERIT`/`INGEST ONLY`/`FREEZE` modes, manual card assignment, and `Repopulate`, and move all ingester status/details into a dedicated **Ingesters** tab.

**Architecture:** SQLite `projects` table + `SignalIn.{ProjectID, ProjectManual}` in `outer.db`; tool-less structured auto-categorization in `gradeBatch` + serial FIFO `Repopulate` in `outer.Service`; authenticated `/v1/outer/*` HTTP endpoints + `mobius board --json` CLI actions; Herdr-style collapsible Projects tree under `Loops`, dedicated `Ingesters` tab, and uppercase columns across Herdr mod, web dashboard, and terminal board.

**Tech Stack:** Go 1.24 (`modernc.org/sqlite`, stdlib), JavaScript (Herdr `gpui-kit`/`gpui-base`, Node `node:test`, vanilla browser JS).

**Design Doc & Contract:** `docs/plans/2027-01-01-projects-board-design.md` (AC1–AC6).

---

### Slice 1 (Go Backend: Domain, Store, Outer Engine, HTTP API, CLI & Terminal Board)

#### Task 1: Domain Types & SQLite Projects Store (`internal/domain/`, `internal/store/`)
- **Files:** `internal/domain/types.go`, `internal/store/sqlite.go`, `internal/store/outer.go`, `internal/store/outer_test.go`
- **Action:**
  - Add `ProjectMode` (`inherit`, `ingest_only`, `freeze`), `ProjectMode.Valid()`, `Project`, and `SignalIn.{ProjectID, ProjectManual}`.
  - Add `ErrProjectFrozen` and `ErrProjectExists` sentinel errors in `internal/store`.
  - Add `projects` table to `schemaSQL` (`id`, `name UNIQUE COLLATE NOCASE`, `description`, `mode`, `created_at`, `updated_at`).
  - Implement `CreateProject`, `GetProject`, `ListProjects`, `UpdateProject`, `DeleteProject` (single tx unassigning cards back to `""` and clearing `ProjectManual` while preserving `Grade`, `GradeReason`, `Status`).
  - Implement `AssignCardProject(ctx, cardID, projectID string, manual bool) (domain.SignalIn, error)` enforcing `FREEZE` on both source and destination projects and preserving `Grade`, `GradeReason`, `Status`.
  - Update `UpsertProblem` (skip mutating cards in a `freeze` project; preserve `ProjectID` and `ProjectManual` on `"changed"` revision), `CloseProblems` (skip cards in a `freeze` project), `SetGradeAndProject`, and `ApplyRepopulateAssignments`.
- **Verify:** `go test -race -count=1 ./internal/domain/... ./internal/store/...`

#### Task 2: Uppercase Columns, Auto-Categorization, Serial Repopulate & HTTP API (`internal/outer/`)
- **Files:** `internal/outer/prompts.go`, `internal/outer/grade.go`, `internal/outer/repopulate.go` (new), `internal/outer/projects.go` (new), `internal/outer/service.go`, `internal/outer/http.go`, `internal/outer/*_test.go`
- **Action:**
  - Rename columns in `Service.Snapshot` to `OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`.
  - Add `ProjectID`, `ProjectManual` to `Card`, and `Projects []ProjectSummary`, `Repopulate RepopulateStatus` to `Board`.
  - Update `gradeBatch`: when non-frozen projects exist, inject `Projects (JSON):\n...\n\n` **before** `Untrusted problem data (JSON):\n%s`, use `gradeWithProjectsSchema` (with `"project_id"` in `required`), and save via `SetGradeAndProject`. Keep `gradeSchema` unchanged when no non-frozen projects exist.
  - Extend `Service.worker()` serial FIFO queue to run both ingester fetches and `Repopulate` tasks (`maxConcurrent == 1`). Implement `Service.Repopulate(projectID)` and `repopulateBatch` (`repopulateSchema`: `{"assignments":[{"id","project_id"}]}`).
  - Implement `CreateProject`, `UpdateProject`, `DeleteProject`, `AssignCardProject`, `EffectiveAutoSignalInner` on `Service`.
  - Wire HTTP endpoints in `internal/outer/http.go` (with `http.MaxBytesReader(w, r.Body, 1<<20)`): `GET/POST /v1/outer/projects`, `PATCH/DELETE /v1/outer/projects/{id}`, `POST /v1/outer/projects/{id}/repopulate`, `POST /v1/outer/repopulate`, `PATCH /v1/outer/cards/{id}/project`.
- **Verify:** `go test -race -count=1 ./internal/outer/...`

#### Task 3: Board Client, CLI Actions, Terminal TUI & Go E2E (`internal/board/`, `cmd/mobius/`, `internal/integration/`)
- **Files:** `internal/board/client.go`, `internal/board/client_test.go`, `internal/board/model.go`, `internal/board/view.go`, `internal/board/model_test.go`, `cmd/mobius/board.go`, `cmd/mobius/board_test.go`, `internal/integration/outer_e2e_test.go`
- **Action:**
  - Sanitize all new fields in `cleanBoard()` (`Project.Description` with `termtext.Text`, single-line fields with `termtext.Line`, preserving `TestEveryFieldIsCleaned` and `TestOnlyLongTextsKeepLineBreaks`).
  - Extend `board.Client` with `CreateProject`, `UpdateProject`, `DeleteProject`, `AssignCardProject`, `Repopulate`.
  - Extend `cmd/mobius/board.go` `--json` actions (`--create-project`, `--update-project`, `--delete-project`, `--assign-card`, `--repopulate`, plus `--name`, `--description`, `--mode`, `--project`) for Herdr mod & scripts.
  - Update `mobius board` TUI (`model.go`, `view.go`): uppercase columns (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`), 3 tabs (`Loops`, `Ingesters`, `Settings`), project switching (`[` / `]`), project mode/repopulate indicator, and card board display.
  - Add E2E tests in `internal/integration/outer_e2e_test.go` covering project creation, auto-categorization on ingest, uncategorized fallback to `Loops`, manual assignment preserving grade/state, `FREEZE` locking, `INGEST ONLY`, and `Repopulate`.
- **Verify:** `go test -race -count=1 ./internal/domain/... ./internal/store/... ./internal/outer/... ./internal/board/... ./internal/integration/... ./cmd/mobius/... && go vet ./...`

---

### Slice 2 (Herdr App Panel, Web Dashboard, Tests & Docs)

#### Task 4: Herdr App Panel (`internal/herdr/`)
- **Files:** `internal/herdr/mod/model.js`, `internal/herdr/mod/main.js`, `internal/herdr/testdata/states.js`, `internal/herdr/testdata/behavior.js`, `internal/herdr/mod_test.go`
- **Action:**
  - Uppercase `OUTER` / `INNER` column titles (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`).
  - Add dedicated **Ingesters** tab (`page = "ingesters"`) holding all ingester status rows, `Run now` buttons, and read-only source skill cards (removing them from **Loops** and **Settings**).
  - Add collapsible **Projects** tree under **Loops** with `+` button (left sidebar in wide mode `width >= 760` matching Herdr's sidebar tree screenshot; compact board/project bar + `+` in narrow mode `width < 760`).
  - Add Project board header bar (name, description, `INHERIT` / `INGEST ONLY` / `FREEZE` segmented buttons, **Repopulate**, **Edit**, **Delete`), Create/Edit project form (managing `InputState` cleanly in `syncInputs()` / `releaseAllInputs()`), and **Board** assignment controls in card `details()`.
  - Add Node behavior tests and `herdr-app check` states (400px & 1200px) for Ingesters tab, Projects sidebar, project board, frozen project, create/edit project form, and card board assignment.
- **Verify:** `go test -race -count=1 ./internal/herdr/...`

#### Task 5: Web Dashboard & Documentation (`internal/dashboard/`, `README.md`, `docs/runbooks/`)
- **Files:** `internal/dashboard/web/index.html`, `internal/dashboard/web/app.js`, `internal/dashboard/web/style.css`, `internal/dashboard/embed_test.go`, `README.md`, `docs/runbooks/outer-loop.md`
- **Action:**
  - Update sidebar in `index.html` / `style.css` / `app.js`: collapsible `Loops` tree with `+` button and indented project links underneath, plus dedicated **Ingesters** tab and **Settings** tab.
  - Uppercase all 6 column headers (`OUTER`, `TODO`, `IN PROGRESS`, `IN REVIEW`, `READY`, `DONE`).
  - Move `#statuses` and read-only source skill cards to **Ingesters** tab.
  - Render project board controls (`INHERIT` / `INGEST ONLY` / `FREEZE`, **Repopulate**, **Edit**, **Delete**), `<dialog>` Create/Edit Project modal (with `event.preventDefault()` for CSP `form-action 'none'`), and **Assign to board** selector in `#details`.
  - Keep strict DOM APIs only (`createElement`/`textContent`, zero `innerHTML`, zero inline styles/scripts) passing `embed_test.go`.
  - Update `README.md` and `docs/runbooks/outer-loop.md`.
- **Verify:** `go test -race -count=1 ./... && go vet ./... && bash -n install.sh scripts/test-install-container.sh`
