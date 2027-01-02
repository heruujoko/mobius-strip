package outer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func TestSnapshotUppercaseColumnsAndProjectSummaries(t *testing.T) {
	s, st, _ := fixture(t)
	ctx := context.Background()

	proj, err := s.CreateProject(ctx, "Payments", "Stripe and billing", domain.ProjectModeIngestOnly)
	if err != nil {
		t.Fatal(err)
	}
	c1, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#1", Revision: "1", Summary: "stripe timeout",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignCardProject(ctx, c1.ID, proj.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#2", Revision: "1", Summary: "general bug",
	}); err != nil {
		t.Fatal(err)
	}

	b, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantTitles := []string{"OUTER", "TODO", "IN PROGRESS", "IN REVIEW", "READY", "DONE"}
	wantIDs := []string{"outer", "todo", "in_progress", "in_review", "ready", "done"}
	if len(b.Columns) != len(wantTitles) {
		t.Fatalf("columns len = %d, want %d", len(b.Columns), len(wantTitles))
	}
	for i := range wantTitles {
		if b.Columns[i].ID != wantIDs[i] || b.Columns[i].Title != wantTitles[i] {
			t.Errorf("col[%d] = {%q, %q}, want {%q, %q}", i, b.Columns[i].ID, b.Columns[i].Title, wantIDs[i], wantTitles[i])
		}
	}
	if len(b.Projects) != 1 || b.Projects[0].ID != proj.ID || b.Projects[0].CardCount != 1 || b.Projects[0].Mode != domain.ProjectModeIngestOnly {
		t.Fatalf("projects = %+v", b.Projects)
	}
	foundAssigned := false
	for _, c := range b.Columns[0].Cards {
		if c.ID == c1.ID {
			foundAssigned = true
			if c.ProjectID != proj.ID || !c.ProjectManual {
				t.Fatalf("card missing project info: %+v", c)
			}
		}
	}
	if !foundAssigned {
		t.Fatalf("assigned card not found on board: %+v", b.Columns[0].Cards)
	}
}

func TestGradeBatchAutoCategorizesAgainstActiveProjects(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()

	billing, err := s.CreateProject(ctx, "Billing", "Invoices and Stripe checkout", domain.ProjectModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := s.CreateProject(ctx, "Legacy", "Frozen archive", domain.ProjectModeFreeze)
	if err != nil {
		t.Fatal(err)
	}
	p1, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#1", Revision: "1", Summary: "Stripe webhook 500",
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#2", Revision: "1", Summary: "Typo in README",
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotSpec driver.SpawnSpec
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema == "" {
			return driver.ClaudeResult{}, nil
		}
		gotSpec = spec
		out := fmt.Sprintf(`{"grades":[{"id":%q,"grade":"P0","reason":"billing down","project_id":%q},{"id":%q,"grade":"P3","reason":"minor","project_id":""}]}`, p1.ID, billing.ID, p2.ID)
		return driver.ClaudeResult{StructuredOutput: []byte(out)}, nil
	}

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()

	// Prompt must include Projects (JSON) BEFORE Untrusted problem data (JSON), and must exclude frozen projects.
	projIdx := strings.Index(gotSpec.Stdin, "Projects (JSON):\n")
	probIdx := strings.Index(gotSpec.Stdin, "Untrusted problem data (JSON):\n")
	if projIdx < 0 || probIdx < 0 || projIdx >= probIdx {
		t.Fatalf("unexpected prompt layout:\n%s", gotSpec.Stdin)
	}
	if !strings.Contains(gotSpec.Stdin, billing.ID) || strings.Contains(gotSpec.Stdin, frozen.ID) {
		t.Fatalf("prompt should include active project and exclude frozen project:\n%s", gotSpec.Stdin)
	}
	if !strings.Contains(gotSpec.Restricted.JSONSchema, `"project_id"`) {
		t.Fatalf("expected gradeWithProjectsSchema, got %s", gotSpec.Restricted.JSONSchema)
	}

	got1, err := st.GetSignal(ctx, p1.ID)
	if err != nil || got1.Grade != "P0" || got1.ProjectID != billing.ID || got1.ProjectManual {
		t.Fatalf("p1 after auto-categorize: %+v %v", got1, err)
	}
	got2, err := st.GetSignal(ctx, p2.ID)
	if err != nil || got2.Grade != "P3" || got2.ProjectID != "" || got2.ProjectManual {
		t.Fatalf("p2 after auto-categorize: %+v %v", got2, err)
	}
}

func TestEffectiveAutoSignalInner(t *testing.T) {
	s, _, _ := fixture(t)
	ctx := context.Background()
	cfg := config.Default()
	cfg.Outer.AutoSignalInner = true
	s.opts.LoadConfig = func() (config.Config, error) { return cfg, nil }

	pInherit, err := s.CreateProject(ctx, "Inherit", "", domain.ProjectModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	pIngest, err := s.CreateProject(ctx, "Ingest", "", domain.ProjectModeIngestOnly)
	if err != nil {
		t.Fatal(err)
	}
	pFreeze, err := s.CreateProject(ctx, "Freeze", "", domain.ProjectModeFreeze)
	if err != nil {
		t.Fatal(err)
	}

	if !s.EffectiveAutoSignalInner(ctx, "") {
		t.Error("empty project should follow auto_signal_inner=true")
	}
	if !s.EffectiveAutoSignalInner(ctx, pInherit.ID) {
		t.Error("inherit project should follow auto_signal_inner=true")
	}
	if s.EffectiveAutoSignalInner(ctx, pIngest.ID) {
		t.Error("ingest_only project must return false")
	}
	if s.EffectiveAutoSignalInner(ctx, pFreeze.ID) {
		t.Error("freeze project must return false")
	}

	cfg.Outer.AutoSignalInner = false
	if s.EffectiveAutoSignalInner(ctx, pInherit.ID) {
		t.Error("inherit project should follow auto_signal_inner=false")
	}
}

func TestRepopulateSerialExecutionAndInvariants(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()

	projA, err := s.CreateProject(ctx, "API", "Backend REST API", domain.ProjectModeInherit)
	if err != nil {
		t.Fatal(err)
	}
	projFrozen, err := s.CreateProject(ctx, "Archived", "Locked project", domain.ProjectModeInherit)
	if err != nil {
		t.Fatal(err)
	}

	// cAuto: uncategorized, graded P1 -> should be moved to projA by repopulate preserving grade.
	cAuto, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#1", Revision: "1", Summary: "API 502 error",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetGrade(ctx, cAuto.ID, "1", "P1", "api impact"); err != nil {
		t.Fatal(err)
	}

	// cManual: manually kept in Loops -> must NOT be sent/moved by repopulate.
	cManual, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#2", Revision: "1", Summary: "Manual loops item",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetGrade(ctx, cManual.ID, "1", "P2", "keep"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignCardProject(ctx, cManual.ID, ""); err != nil {
		t.Fatal(err)
	}

	// cFrozen: placed in projFrozen before freezing -> must NOT be moved.
	cFrozen, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#3", Revision: "1", Summary: "Frozen item",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetGradeAndProject(ctx, cFrozen.ID, "1", "P0", "frozen reason", projFrozen.ID, true); err != nil {
		t.Fatal(err)
	}
	freezeMode := domain.ProjectModeFreeze
	if _, err := s.UpdateProject(ctx, projFrozen.ID, nil, nil, &freezeMode); err != nil {
		t.Fatal(err)
	}

	var active, maxSeen atomic.Int32
	fetchEntered := make(chan struct{})
	releaseFetch := make(chan struct{})
	var repopSpec driver.SpawnSpec

	a.run = func(runCtx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		cur := active.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)

		if spec.Restricted.JSONSchema == "" {
			close(fetchEntered)
			<-releaseFetch
			return driver.ClaudeResult{}, nil
		}
		repopSpec = spec
		out := fmt.Sprintf(`{"assignments":[{"id":%q,"project_id":%q},{"id":%q,"project_id":%q},{"id":%q,"project_id":""}]}`,
			cAuto.ID, projA.ID, cManual.ID, projA.ID, cFrozen.ID)
		return driver.ClaudeResult{StructuredOutput: []byte(out), CostUSD: 0.02}, nil
	}

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	// Frozen project cannot trigger repopulate; missing project returns ErrUnknown.
	if err := s.Repopulate(projFrozen.ID); !errors.Is(err, store.ErrProjectFrozen) {
		t.Fatalf("frozen repopulate err = %v, want ErrProjectFrozen", err)
	}
	if err := s.Repopulate("proj_missing"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("missing repopulate err = %v, want ErrUnknown", err)
	}

	// Start an ingester fetch first, then queue repopulate while fetch is active.
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	<-fetchEntered
	if err := s.Repopulate(projA.ID); err != nil {
		t.Fatalf("queue repopulate: %v", err)
	}
	// Second repopulate while queued returns ErrBusy.
	if err := s.Repopulate(""); !errors.Is(err, ErrBusy) {
		t.Fatalf("duplicate repopulate err = %v, want ErrBusy", err)
	}

	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Repopulate.Queued || snap.Repopulate.Running {
		t.Fatalf("expected repopulate queued=true running=false, got %+v", snap.Repopulate)
	}

	close(releaseFetch)
	s.waitIdle()

	if got := maxSeen.Load(); got != 1 {
		t.Fatalf("max concurrent LLM runs = %d, want 1", got)
	}
	if len(repopSpec.Restricted.AllowedTools) != 0 || repopSpec.Restricted.MCPConfig != "" {
		t.Fatalf("repopulate must be tool-less: %+v", repopSpec.Restricted)
	}
	if strings.Contains(repopSpec.Stdin, cManual.ID) || strings.Contains(repopSpec.Stdin, cFrozen.ID) || strings.Contains(repopSpec.Stdin, projFrozen.ID) {
		t.Fatalf("repopulate prompt included manual or frozen items:\n%s", repopSpec.Stdin)
	}

	gotAuto, _ := st.GetSignal(ctx, cAuto.ID)
	if gotAuto.ProjectID != projA.ID || gotAuto.ProjectManual || gotAuto.Grade != "P1" || gotAuto.GradeReason != "api impact" {
		t.Fatalf("cAuto after repopulate: %+v", gotAuto)
	}
	gotManual, _ := st.GetSignal(ctx, cManual.ID)
	if gotManual.ProjectID != "" || !gotManual.ProjectManual || gotManual.Grade != "P2" {
		t.Fatalf("cManual modified by repopulate: %+v", gotManual)
	}
	gotFrozen, _ := st.GetSignal(ctx, cFrozen.ID)
	if gotFrozen.ProjectID != projFrozen.ID || gotFrozen.Grade != "P0" {
		t.Fatalf("cFrozen modified by repopulate: %+v", gotFrozen)
	}

	snap, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Repopulate.Running || snap.Repopulate.Queued || snap.Repopulate.LastMoved != 1 || snap.Repopulate.LastError != "" || snap.Repopulate.FinishedAt == nil {
		t.Fatalf("unexpected repopulate status: %+v", snap.Repopulate)
	}
}

func TestRepopulateZeroEligibleSkipsLLM(t *testing.T) {
	s, _, a := fixture(t)
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	if err := s.Repopulate(""); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	if len(a.calls) != 0 {
		t.Fatalf("expected 0 LLM calls when no eligible cards/projects, got %d", len(a.calls))
	}
	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Repopulate.LastMoved != 0 || snap.Repopulate.LastError != "" || snap.Repopulate.FinishedAt == nil {
		t.Fatalf("unexpected status: %+v", snap.Repopulate)
	}
}

func TestHTTPProjectsAndCardAssignmentEndpoints(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	a.run = func(_ context.Context, _ driver.SpawnSpec) (driver.ClaudeResult, error) {
		return driver.ClaudeResult{StructuredOutput: []byte(`{"assignments":[]}`)}, nil
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	h := NewHTTPHandler(s, "127.0.0.1:7745", "tok")
	do := func(method, path, body, ct string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost:7745"+path, strings.NewReader(body))
		r.Host = "localhost:7745"
		r.Header.Set("Authorization", "Bearer tok")
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Create project (201), duplicate (409), invalid empty name (400), oversized body (>1MB -> 413/400).
	w := do(http.MethodPost, "/v1/outer/projects", `{"name":"Frontend","description":"UI bugs"}`, "application/json")
	if w.Code != http.StatusCreated {
		t.Fatalf("create status %d: %s", w.Code, w.Body.String())
	}
	var created domain.Project
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" || created.Mode != domain.ProjectModeInherit {
		t.Fatalf("created = %+v err=%v", created, err)
	}

	if w := do(http.MethodPost, "/v1/outer/projects", `{"name":"frontend"}`, "application/json"); w.Code != http.StatusConflict {
		t.Fatalf("dup status %d, want 409: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/v1/outer/projects", `{"name":"   "}`, "application/json"); w.Code != http.StatusBadRequest {
		t.Fatalf("empty name status %d, want 400: %s", w.Code, w.Body.String())
	}
	big := `{"name":"` + strings.Repeat("a", (1<<20)+100) + `"}`
	if w := do(http.MethodPost, "/v1/outer/projects", big, "application/json"); w.Code != http.StatusRequestEntityTooLarge && w.Code != http.StatusBadRequest {
		t.Fatalf("oversized status %d, want 413 or 400: %s", w.Code, w.Body.String())
	}

	// List projects (200).
	w = do(http.MethodGet, "/v1/outer/projects", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", w.Code, w.Body.String())
	}
	var listed struct {
		Projects []ProjectSummary `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Projects) != 1 || listed.Projects[0].ID != created.ID {
		t.Fatalf("listed = %+v err=%v", listed, err)
	}

	// PATCH project (200) and 404.
	w = do(http.MethodPatch, "/v1/outer/projects/"+created.ID, `{"mode":"ingest_only","description":"React & CSS"}`, "application/json")
	if w.Code != http.StatusOK {
		t.Fatalf("patch status %d: %s", w.Code, w.Body.String())
	}
	var patched domain.Project
	if err := json.Unmarshal(w.Body.Bytes(), &patched); err != nil || patched.Mode != domain.ProjectModeIngestOnly || patched.Description != "React & CSS" {
		t.Fatalf("patched = %+v err=%v", patched, err)
	}
	if w := do(http.MethodPatch, "/v1/outer/projects/missing", `{"name":"X"}`, "application/json"); w.Code != http.StatusNotFound {
		t.Fatalf("patch missing status %d, want 404", w.Code)
	}

	// Card manual assignment (200, 400, 404, 409).
	card, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "test", Source: "github", SourceRef: "o/r#50", Revision: "1", Summary: "Button misaligned",
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(http.MethodPatch, "/v1/outer/cards/"+card.ID+"/project", `{}`, "application/json"); w.Code != http.StatusBadRequest {
		t.Fatalf("missing project_id status %d, want 400", w.Code)
	}
	if w := do(http.MethodPatch, "/v1/outer/cards/"+card.ID+"/project", fmt.Sprintf(`{"project_id":%q}`, created.ID), "application/json"); w.Code != http.StatusOK {
		t.Fatalf("assign card status %d: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPatch, "/v1/outer/cards/missing/project", `{"project_id":""}`, "application/json"); w.Code != http.StatusNotFound {
		t.Fatalf("assign missing card status %d, want 404", w.Code)
	}

	// Repopulate endpoints (202, 404, 409 when frozen).
	if w := do(http.MethodPost, "/v1/outer/projects/"+created.ID+"/repopulate", `{}`, "application/json"); w.Code != http.StatusAccepted {
		t.Fatalf("repopulate project status %d: %s", w.Code, w.Body.String())
	}
	s.waitIdle()
	if w := do(http.MethodPost, "/v1/outer/repopulate", `{}`, "application/json"); w.Code != http.StatusAccepted {
		t.Fatalf("repopulate global status %d: %s", w.Code, w.Body.String())
	}
	s.waitIdle()
	if w := do(http.MethodPost, "/v1/outer/projects/missing/repopulate", `{}`, "application/json"); w.Code != http.StatusNotFound {
		t.Fatalf("repopulate missing status %d, want 404", w.Code)
	}

	// Freeze project -> card move returns 409, project repopulate returns 409.
	if w := do(http.MethodPatch, "/v1/outer/projects/"+created.ID, `{"mode":"freeze"}`, "application/json"); w.Code != http.StatusOK {
		t.Fatalf("freeze status %d: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPatch, "/v1/outer/cards/"+card.ID+"/project", `{"project_id":""}`, "application/json"); w.Code != http.StatusConflict {
		t.Fatalf("move frozen card status %d, want 409: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/v1/outer/projects/"+created.ID+"/repopulate", `{}`, "application/json"); w.Code != http.StatusConflict {
		t.Fatalf("repopulate frozen status %d, want 409: %s", w.Code, w.Body.String())
	}

	// DELETE project (200) and verify card unassigned, second DELETE returns 404.
	if w := do(http.MethodDelete, "/v1/outer/projects/"+created.ID, "", ""); w.Code != http.StatusOK {
		t.Fatalf("delete status %d: %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodDelete, "/v1/outer/projects/"+created.ID, "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("delete missing status %d, want 404", w.Code)
	}
	afterCard, _ := st.GetSignal(ctx, card.ID)
	if afterCard.ProjectID != "" || afterCard.ProjectManual {
		t.Fatalf("card not unassigned on HTTP delete: %+v", afterCard)
	}

	// Ensure unused imports don't linger; also check auth/content-type on PATCH.
	reqNoCT := httptest.NewRequest(http.MethodPatch, "http://localhost:7745/v1/outer/projects/x", bytes.NewBufferString(`{"name":"a"}`))
	reqNoCT.Host = "localhost:7745"
	reqNoCT.Header.Set("Authorization", "Bearer tok")
	wNoCT := httptest.NewRecorder()
	h.ServeHTTP(wNoCT, reqNoCT)
	if wNoCT.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("PATCH without json content-type: %d, want 415", wNoCT.Code)
	}
	_ = slices.Contains([]string{}, "")
	_ = time.Second
}
