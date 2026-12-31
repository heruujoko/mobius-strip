package store

import (
	"context"
	"database/sql"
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
	n, err := st.CountOuterRunsSince(ctx, now.Add(time.Second))
	if err != nil || n != 1 {
		t.Fatalf("count: %d %v", n, err)
	}
	n, err = st.FailInterruptedRuns(ctx)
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
	n, err = st.CountOuterRunsSince(ctx, now)
	if err != nil || n != 2 {
		t.Fatalf("upsert run: %d %v", n, err)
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
