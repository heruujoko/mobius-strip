package outer

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func TestLastSlotAlternatesFetchAndGrade(t *testing.T) {
	truePath := testCommand(t, "true")
	for _, grades := range []bool{true, false} {
		t.Run(fmt.Sprintf("grades=%v", grades), func(t *testing.T) {
			s, st, a := fixture(t)
			ctx := context.Background()
			now := s.opts.Now()
			s.opts.Now = func() time.Time { return now }
			s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
				return []ingester.Ingester{{Name: "test", Enabled: true, Schedule: time.Hour, AllowedCommands: []string{truePath}}}, nil
			}
			s.opts.LoadConfig = func() (config.Config, error) { c := config.Default(); c.Outer.MaxRunsPerHour = 1; return c, nil }
			p, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"})
			if err != nil {
				t.Fatal(err)
			}
			a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
				if spec.Restricted.JSONSchema == "" {
					s.ToolHandler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/command", strings.NewReader(fmt.Sprintf(`{"argv":[%q]}`, truePath))))
					return driver.ClaudeResult{}, nil
				}
				if grades {
					return driver.ClaudeResult{StructuredOutput: []byte(fmt.Sprintf(`{"grades":[{"id":%q,"grade":"P1","reason":"ok"}]}`, p.ID))}, nil
				}
				return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
			}
			if err := s.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer s.Stop()
			if err := s.RunNow("test"); err != nil {
				t.Fatal(err)
			}
			s.waitIdle()
			now = now.Add(time.Hour + time.Nanosecond)
			s.tick(ctx)
			s.waitIdle()
			runs, err := st.ListOuterRuns(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 2 || runs[0].Kind != "grade" || runs[1].Kind != "fetch" {
				t.Fatalf("expected fetch then grade: %+v", runs)
			}
			board, err := s.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if board.Ingesters[0].NextRun == nil || !board.Ingesters[0].NextRun.Equal(runs[1].StartedAt.Add(time.Hour)) {
				t.Fatalf("fetch schedule moved: %+v", board.Ingesters[0])
			}
			ps, err := st.ListProblems(ctx, "test")
			if err != nil {
				t.Fatal(err)
			}
			if grades && ps[0].Grade != "P1" {
				t.Fatalf("problem not graded: %+v", ps)
			}
			if !grades && ps[0].Grade != "" {
				t.Fatalf("unexpected grade: %+v", ps)
			}
			now = now.Add(time.Hour + time.Nanosecond)
			if err := s.RunNow("test"); err != nil {
				t.Fatal(err)
			}
			s.waitIdle()
			runs, err = st.ListOuterRuns(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 3 || runs[0].Kind != "fetch" {
				t.Fatalf("expected next fetch: %+v", runs)
			}
		})
	}
}

func TestSpareSlotsKeepFetchFirstAndLimitIsShared(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	s.opts.LoadConfig = func() (config.Config, error) { c := config.Default(); c.Outer.MaxRunsPerHour = 2; return c, nil }
	s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
		return []ingester.Ingester{{Name: "test", Enabled: true, Schedule: time.Hour}, {Name: "other", Enabled: true, Schedule: time.Hour}}, nil
	}
	_, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"})
	if err != nil {
		t.Fatal(err)
	}
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema != "" {
			return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
		}
		return driver.ClaudeResult{}, nil
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected fetch and grade: %+v", runs)
	}
	if err := s.RunNow("other"); !errors.Is(err, ErrHourlyLimit) {
		t.Fatalf("shared limit: %v", err)
	}
	first := <-a.calls
	second := <-a.calls
	if first.Restricted.JSONSchema != "" || second.Restricted.JSONSchema == "" {
		t.Fatal("expected fetch then grade with spare slots")
	}
}

func TestReservedGradeIsBusyAndSharesLimit(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	now := s.opts.Now()
	s.opts.Now = func() time.Time { return now }
	s.opts.LoadConfig = func() (config.Config, error) { c := config.Default(); c.Outer.MaxRunsPerHour = 1; return c, nil }
	s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
		return []ingester.Ingester{{Name: "test", Enabled: true, Schedule: time.Hour}, {Name: "other", Enabled: true, Schedule: time.Hour}}, nil
	}
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveOuterRun(ctx, domain.OuterRun{ID: "old", Ingester: "test", Kind: "fetch", Status: "succeeded", StartedAt: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	a.run = func(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		close(entered)
		select {
		case <-release:
			return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
		case <-ctx.Done():
			return driver.ClaudeResult{}, ctx.Err()
		}
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	<-entered
	board, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if board.Ingesters[0].State != "grading" {
		t.Fatalf("state = %s", board.Ingesters[0].State)
	}
	if err := s.RunNow("test"); !errors.Is(err, ErrBusy) {
		t.Errorf("expected busy: %v", err)
	}
	if err := s.RunNow("other"); !errors.Is(err, ErrHourlyLimit) {
		t.Errorf("expected shared limit: %v", err)
	}
	close(release)
	s.waitIdle()
}
