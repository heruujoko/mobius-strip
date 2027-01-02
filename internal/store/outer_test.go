package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

func TestProblemLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	p := domain.SignalIn{Ingester: "one", Source: "github", SourceRef: "a/b#1", Revision: "r1", Summary: "first"}
	first, outcome, err := st.UpsertProblem(ctx, p)
	if err != nil || outcome != "new" || first.ID == "" {
		t.Fatalf("new: %+v %s %v", first, outcome, err)
	}
	ok, err := st.SetGrade(ctx, first.ID, "r1", domain.Grade("P1"), "reason")
	if err != nil || !ok {
		t.Fatalf("grade: %v %v", ok, err)
	}
	same, outcome, err := st.UpsertProblem(ctx, p)
	if err != nil || outcome != "unchanged" || same.Grade != "P1" {
		t.Fatalf("unchanged: %+v %s %v", same, outcome, err)
	}
	p.Revision = "r2"
	p.Summary = "changed"
	changed, outcome, err := st.UpsertProblem(ctx, p)
	if err != nil || outcome != "changed" || changed.ID != first.ID || changed.Grade != "" || changed.GradeReason != "" || changed.Summary != "changed" {
		t.Fatalf("changed: %+v %s %v", changed, outcome, err)
	}
	ok, err = st.SetGrade(ctx, first.ID, "r1", domain.Grade("P0"), "old")
	if err != nil || ok {
		t.Fatalf("stale grade: %v %v", ok, err)
	}
	p.Ingester = "two"
	second, outcome, err := st.UpsertProblem(ctx, p)
	if err != nil || outcome != "new" || second.ID == first.ID {
		t.Fatalf("other ingester: %+v %s %v", second, outcome, err)
	}
	n, err := st.CloseProblems(ctx, "one", []string{"a/b#1", "missing", "a/b#1"})
	if err != nil || n != 1 {
		t.Fatalf("close: %d %v", n, err)
	}
	list, err := st.ListProblems(ctx, "")
	if err != nil || len(list) != 1 || list[0].ID != second.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	p.Ingester = "one"
	reopened, outcome, err := st.UpsertProblem(ctx, p)
	if err != nil || outcome != "changed" || reopened.ID != first.ID || reopened.Status == domain.SignalClosed {
		t.Fatalf("reopen: %+v %s %v", reopened, outcome, err)
	}
	list, err = st.ListProblems(ctx, "one")
	if err != nil || len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("filtered list: %+v %v", list, err)
	}
}

func TestOuterRuns(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	a := domain.OuterRun{ID: "a", Ingester: "one", Kind: "fetch", Status: "running", StartedAt: now}
	b := domain.OuterRun{ID: "b", Ingester: "one", Kind: "grade", Status: "succeeded", StartedAt: now.Add(time.Second), Found: 2, CostUSD: 0.25}
	for _, r := range []domain.OuterRun{a, b} {
		if err := st.SaveOuterRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := st.ListOuterRuns(ctx, 1)
	if err != nil || len(runs) != 1 || runs[0].ID != "b" {
		t.Fatalf("list: %+v %v", runs, err)
	}
	last, err := st.LastOuterRun(ctx, "one", "fetch")
	if err != nil || last == nil || last.ID != "a" {
		t.Fatalf("last: %+v %v", last, err)
	}
	missing, err := st.LastOuterRun(ctx, "missing", "fetch")
	if err != nil || missing != nil {
		t.Fatalf("missing: %+v %v", missing, err)
	}
	n, err := st.FailInterruptedRuns(ctx)
	if err != nil || n != 1 {
		t.Fatalf("fail: %d %v", n, err)
	}
	last, err = st.LastOuterRun(ctx, "one", "fetch")
	if err != nil || last.Status != "failed" || last.Error != "stopped before it finished; it will run again on schedule" || last.FinishedAt == nil {
		t.Fatalf("failed: %+v %v", last, err)
	}
	a.Status = "succeeded"
	if err = st.SaveOuterRun(ctx, a); err != nil {
		t.Fatal(err)
	}
}

func TestExistingDatabaseGetsOuterRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE legacy (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err = st.SaveOuterRun(context.Background(), domain.OuterRun{ID: "r", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestLastIngesterRunUsesStartOrderForTies(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	last, err := st.LastIngesterRun(ctx, "one")
	if err != nil || last != nil {
		t.Fatalf("empty: %+v %v", last, err)
	}
	for _, run := range []domain.OuterRun{
		{ID: "z", Ingester: "one", Kind: "fetch", StartedAt: now},
		{ID: "a", Ingester: "one", Kind: "grade", StartedAt: now},
		{ID: "other", Ingester: "two", Kind: "fetch", StartedAt: now.Add(time.Hour)},
	} {
		if err := st.SaveOuterRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	// Updating a completed earlier run must not make it the most recently started.
	if err := st.SaveOuterRun(ctx, domain.OuterRun{ID: "z", Ingester: "one", Kind: "fetch", Status: "succeeded", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	last, err = st.LastIngesterRun(ctx, "one")
	if err != nil || last == nil || last.ID != "a" {
		t.Fatalf("last: %+v %v", last, err)
	}
}

func TestMigrateGitHubIssues(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-outer.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// Seed legacy github-issues problem + grade.
	legacy, outcome, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester:  "github-issues",
		Source:    "github",
		SourceRef: "owner/repo#1",
		Revision:  "r1",
		Summary:   "Legacy issue",
	})
	if err != nil || outcome != "new" {
		t.Fatalf("seed legacy problem: %+v %s %v", legacy, outcome, err)
	}
	if ok, err := st.SetGrade(ctx, legacy.ID, "r1", domain.Grade("P1"), "important"); err != nil || !ok {
		t.Fatalf("grade legacy problem: %v %v", ok, err)
	}

	// Seed a collision pair: both github-issues and github exist for owner/repo#2.
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester:  "github-issues",
		Source:    "github",
		SourceRef: "owner/repo#2",
		Revision:  "old",
		Summary:   "Duplicate legacy",
	}); err != nil {
		t.Fatalf("seed dup legacy: %v", err)
	}
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester:  "github",
		Source:    "github",
		SourceRef: "owner/repo#2",
		Revision:  "new",
		Summary:   "Canonical github",
	}); err != nil {
		t.Fatalf("seed canonical: %v", err)
	}

	// Seed legacy outer_runs row.
	if err := st.SaveOuterRun(ctx, domain.OuterRun{
		ID:        "run_legacy_1",
		Ingester:  "github-issues",
		Kind:      "fetch",
		Status:    "succeeded",
		StartedAt: now,
		Found:     1,
	}); err != nil {
		t.Fatalf("seed legacy run: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen triggers idempotent migration.
	st, err = Open(dbPath)
	if err != nil {
		t.Fatalf("reopen with migration: %v", err)
	}
	defer st.Close()

	list, err := st.ListProblems(ctx, "github")
	if err != nil {
		t.Fatalf("ListProblems(github): %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 migrated github problems, got %d: %+v", len(list), list)
	}
	var found1, found2 bool
	for _, p := range list {
		if p.Ingester != "github" {
			t.Fatalf("expected ingester=github, got %+v", p)
		}
		if p.SourceRef == "owner/repo#1" {
			found1 = true
			if p.Grade != "P1" || p.GradeReason != "important" {
				t.Fatalf("lost grade on migration: %+v", p)
			}
		}
		if p.SourceRef == "owner/repo#2" {
			found2 = true
			if p.Revision != "new" {
				t.Fatalf("expected canonical row kept on collision, got %+v", p)
			}
		}
	}
	if !found1 || !found2 {
		t.Fatalf("missing expected problems after migration: %+v", list)
	}

	// Upserting owner/repo#1 under "github" must NOT duplicate it.
	_, outcome, err = st.UpsertProblem(ctx, domain.SignalIn{
		Ingester:  "github",
		Source:    "github",
		SourceRef: "owner/repo#1",
		Revision:  "r1",
		Summary:   "Legacy issue",
	})
	if err != nil || outcome != "unchanged" {
		t.Fatalf("upsert migrated problem: outcome=%q err=%v", outcome, err)
	}
	all, err := st.ListProblems(ctx, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 total problems without duplicates, got %d (%v): %+v", len(all), err, all)
	}

	lastRun, err := st.LastOuterRun(ctx, "github", "fetch")
	if err != nil || lastRun == nil || lastRun.ID != "run_legacy_1" || lastRun.Ingester != "github" {
		t.Fatalf("migrated outer run: %+v err=%v", lastRun, err)
	}

	// Reopening a second time must be idempotent.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(dbPath)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st.Close()
}

func TestProjectCRUDAndDeleteUnassignsCards(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	p1, err := st.CreateProject(ctx, domain.Project{Name: "Billing", Description: "Stripe and invoices"})
	if err != nil {
		t.Fatalf("create p1: %v", err)
	}
	if p1.ID == "" || p1.Mode != domain.ProjectModeInherit || p1.Name != "Billing" {
		t.Fatalf("unexpected p1: %+v", p1)
	}

	// Duplicate name (case-insensitive) must return ErrProjectExists.
	if _, err := st.CreateProject(ctx, domain.Project{Name: "billing", Description: "dup"}); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("duplicate name err = %v, want ErrProjectExists", err)
	}

	p2, err := st.CreateProject(ctx, domain.Project{Name: "Auth", Description: "Login and OAuth", Mode: domain.ProjectModeIngestOnly})
	if err != nil {
		t.Fatalf("create p2: %v", err)
	}

	got, err := st.GetProject(ctx, p1.ID)
	if err != nil || got.Name != "Billing" || got.Description != "Stripe and invoices" {
		t.Fatalf("get p1: %+v %v", got, err)
	}
	if _, err := st.GetProject(ctx, "proj_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project err = %v, want ErrNotFound", err)
	}

	list, err := st.ListProjects(ctx)
	if err != nil || len(list) != 2 || list[0].ID != p1.ID || list[1].ID != p2.ID {
		t.Fatalf("list order: %+v %v", list, err)
	}

	// Partial update
	newDesc := "Payments & invoices"
	newMode := domain.ProjectModeFreeze
	updated, err := st.UpdateProject(ctx, p1.ID, nil, &newDesc, &newMode)
	if err != nil || updated.Name != "Billing" || updated.Description != newDesc || updated.Mode != domain.ProjectModeFreeze {
		t.Fatalf("update p1: %+v %v", updated, err)
	}
	// Duplicate name on update returns ErrProjectExists
	dupName := "auth"
	if _, err := st.UpdateProject(ctx, p1.ID, &dupName, nil, nil); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("update dup name err = %v, want ErrProjectExists", err)
	}

	// Unfreeze p1 so we can assign a card to it, then delete p1 and verify card unassigns preserving grade & status.
	inherit := domain.ProjectModeInherit
	if _, err := st.UpdateProject(ctx, p1.ID, nil, nil, &inherit); err != nil {
		t.Fatal(err)
	}
	card, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#1", Revision: "r1", Summary: "Invoice crash",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetGrade(ctx, card.ID, "r1", "P0", "revenue impact"); err != nil || !ok {
		t.Fatalf("set grade: %v %v", ok, err)
	}
	assigned, err := st.AssignCardProject(ctx, card.ID, p1.ID, true)
	if err != nil || assigned.ProjectID != p1.ID || !assigned.ProjectManual || assigned.Grade != "P0" || assigned.GradeReason != "revenue impact" || assigned.Status != domain.SignalIngested {
		t.Fatalf("assign card: %+v %v", assigned, err)
	}

	if err := st.DeleteProject(ctx, p1.ID); err != nil {
		t.Fatalf("delete p1: %v", err)
	}
	if err := st.DeleteProject(ctx, p1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing err = %v, want ErrNotFound", err)
	}
	after, err := st.GetSignal(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ProjectID != "" || after.ProjectManual || after.Grade != "P0" || after.GradeReason != "revenue impact" || after.Status != domain.SignalIngested {
		t.Fatalf("card after project delete: %+v", after)
	}
}

func TestFreezeEnforcedAcrossStoreOperations(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	active, err := st.CreateProject(ctx, domain.Project{Name: "Active", Mode: domain.ProjectModeInherit})
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := st.CreateProject(ctx, domain.Project{Name: "Frozen", Mode: domain.ProjectModeInherit})
	if err != nil {
		t.Fatal(err)
	}

	// Create two cards: one in active, one in frozen (assigned before freezing).
	cActive, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#10", Revision: "r1", Summary: "active issue",
	})
	if err != nil {
		t.Fatal(err)
	}
	cFrozen, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#11", Revision: "r1", Summary: "frozen issue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetGradeAndProject(ctx, cActive.ID, "r1", "P2", "normal", active.ID, true); err != nil || !ok {
		t.Fatalf("grade active: %v %v", ok, err)
	}
	if ok, err := st.SetGradeAndProject(ctx, cFrozen.ID, "r1", "P1", "important", frozen.ID, true); err != nil || !ok {
		t.Fatalf("grade frozen: %v %v", ok, err)
	}

	// Now freeze the second project.
	freezeMode := domain.ProjectModeFreeze
	if _, err := st.UpdateProject(ctx, frozen.ID, nil, nil, &freezeMode); err != nil {
		t.Fatal(err)
	}

	// 1. UpsertProblem on frozen card must return unchanged without modifying it.
	same, outcome, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#11", Revision: "r2", Summary: "mutated",
	})
	if err != nil || outcome != "unchanged" || same.Summary != "frozen issue" || same.Grade != "P1" {
		t.Fatalf("upsert on frozen card: %+v outcome=%q err=%v", same, outcome, err)
	}

	// UpsertProblem on active card preserves ProjectID & ProjectManual on changed revision.
	if _, err := st.AssignCardProject(ctx, cActive.ID, active.ID, true); err != nil {
		t.Fatal(err)
	}
	changed, outcome, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#10", Revision: "r2", Summary: "active edited",
	})
	if err != nil || outcome != "changed" || changed.ProjectID != active.ID || !changed.ProjectManual || changed.Grade != "" {
		t.Fatalf("upsert changed on active card: %+v outcome=%q err=%v", changed, outcome, err)
	}

	// SetGradeAndProject must NOT overwrite ProjectID when ProjectManual is true.
	if ok, err := st.SetGradeAndProject(ctx, cActive.ID, "r2", "P0", "urgent", "", true); err != nil || !ok {
		t.Fatalf("grade manually assigned card: %v %v", ok, err)
	}
	gotActive, err := st.GetSignal(ctx, cActive.ID)
	if err != nil || gotActive.ProjectID != active.ID || !gotActive.ProjectManual || gotActive.Grade != "P0" {
		t.Fatalf("manual project overwritten: %+v %v", gotActive, err)
	}

	// 2. CloseProblems skips frozen card.
	closedN, err := st.CloseProblems(ctx, "github", []string{"o/r#11"})
	if err != nil || closedN != 0 {
		t.Fatalf("close frozen card: count=%d err=%v", closedN, err)
	}
	gotFrozen, err := st.GetSignal(ctx, cFrozen.ID)
	if err != nil || gotFrozen.Status == domain.SignalClosed {
		t.Fatalf("frozen card was closed: %+v %v", gotFrozen, err)
	}

	// 3. AssignCardProject blocks moving out of frozen or into frozen.
	if _, err := st.AssignCardProject(ctx, cFrozen.ID, "", true); !errors.Is(err, ErrProjectFrozen) {
		t.Fatalf("move out of frozen err = %v, want ErrProjectFrozen", err)
	}
	if _, err := st.AssignCardProject(ctx, cActive.ID, frozen.ID, true); !errors.Is(err, ErrProjectFrozen) {
		t.Fatalf("move into frozen err = %v, want ErrProjectFrozen", err)
	}
	if _, err := st.AssignCardProject(ctx, cActive.ID, "proj_missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("move into missing err = %v, want ErrNotFound", err)
	}

	// 4. SetGradeAndProject skips frozen card and ignores frozen target.
	if ok, err := st.SetGradeAndProject(ctx, cFrozen.ID, "r1", "P3", "downgrade", "", true); err != nil || ok {
		t.Fatalf("set grade on frozen card should skip: ok=%v err=%v", ok, err)
	}
	cFree, _, err := st.UpsertProblem(ctx, domain.SignalIn{
		Ingester: "github", Source: "github", SourceRef: "o/r#12", Revision: "r1", Summary: "free issue",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetGradeAndProject(ctx, cFree.ID, "r1", "P2", "graded", frozen.ID, true); err != nil || !ok {
		t.Fatalf("grade free card with frozen target: ok=%v err=%v", ok, err)
	}
	gotFree, err := st.GetSignal(ctx, cFree.ID)
	if err != nil || gotFree.Grade != "P2" || gotFree.ProjectID != "" {
		t.Fatalf("free card routed into frozen project: %+v %v", gotFree, err)
	}

	// 5. ApplyRepopulateAssignments respects manual, frozen source, frozen target, and preserves grade/status.
	moved, err := st.ApplyRepopulateAssignments(ctx, map[string]string{
		cFree.ID:   active.ID, // eligible -> moves to active
		cActive.ID: "",        // ProjectManual == true -> skipped
		cFrozen.ID: active.ID, // in frozen project -> skipped
	})
	if err != nil || moved != 1 {
		t.Fatalf("ApplyRepopulateAssignments moved=%d err=%v, want 1", moved, err)
	}
	gotFree, _ = st.GetSignal(ctx, cFree.ID)
	if gotFree.ProjectID != active.ID || gotFree.ProjectManual || gotFree.Grade != "P2" || gotFree.GradeReason != "graded" {
		t.Fatalf("after repopulate cFree: %+v", gotFree)
	}
	// Attempting to move cFree into frozen project is skipped.
	moved, err = st.ApplyRepopulateAssignments(ctx, map[string]string{cFree.ID: frozen.ID})
	if err != nil || moved != 0 {
		t.Fatalf("repopulate into frozen: moved=%d err=%v", moved, err)
	}
}
