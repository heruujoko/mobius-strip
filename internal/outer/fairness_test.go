package outer

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func TestPendingGradeRunsBeforeNextFetchAfterInterruption(t *testing.T) {
	truePath := testCommand(t, "true")
	for _, grades := range []bool{true, false} {
		t.Run(fmt.Sprintf("grades=%v", grades), func(t *testing.T) {
			s, st, a := fixture(t)
			ctx := context.Background()
			now := s.opts.Now()
			s.opts.Now = func() time.Time { return now }
			s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
				return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: true, AllowedCommands: []string{truePath}}}, nil
			}
			p, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"})
			if err != nil {
				t.Fatal(err)
			}
			// Simulate an interrupted fetch that exited before grading ran.
			if err := st.SaveOuterRun(ctx, domain.OuterRun{ID: "interrupted", Ingester: "test", Kind: "fetch", Status: "failed", StartedAt: now.Add(-time.Hour - time.Second)}); err != nil {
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
			s.tick(ctx)
			s.waitIdle()
			runs, err := st.ListOuterRuns(ctx, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 2 || runs[0].Kind != "grade" || runs[1].Kind != "fetch" {
				t.Fatalf("expected interrupted fetch then grade: %+v", runs)
			}
			if len(a.calls) != 1 || (<-a.calls).Restricted.JSONSchema == "" {
				t.Fatalf("expected single grade call after interrupted fetch")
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
			if grades {
				if len(runs) != 3 || len(a.calls) != 1 || (<-a.calls).Restricted.JSONSchema != "" {
					t.Fatalf("expected next fetch: %+v", runs)
				}
			} else {
				if len(runs) != 4 || len(a.calls) != 2 {
					t.Fatalf("expected next fetch then grade: %+v", runs)
				}
				first := <-a.calls
				second := <-a.calls
				if first.Restricted.JSONSchema != "" || second.Restricted.JSONSchema == "" {
					t.Fatalf("expected next fetch then grade call order")
				}
			}
		})
	}
}

func TestFetchRunsBeforeGradeAndOtherSourceIsNotBlocked(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: true}, {Name: "other", File: "other.md", Enabled: true}}, nil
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
	if err := s.RunNow("other"); err != nil {
		t.Fatalf("other source unexpectedly blocked: %v", err)
	}
	s.waitIdle()
	first := <-a.calls
	second := <-a.calls
	if first.Restricted.JSONSchema != "" || second.Restricted.JSONSchema == "" {
		t.Fatal("expected fetch then grade")
	}
}

func TestReservedGradeIsBusyWhileOtherSourceRuns(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	now := s.opts.Now()
	s.opts.Now = func() time.Time { return now }
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: true}, {Name: "other", File: "other.md", Enabled: true}}, nil
	}
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveOuterRun(ctx, domain.OuterRun{ID: "old", Ingester: "test", Kind: "fetch", Status: "succeeded", StartedAt: now.Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	a.run = func(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema != "" {
			entered <- struct{}{}
			select {
			case <-release:
				return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
			case <-ctx.Done():
				return driver.ClaudeResult{}, ctx.Err()
			}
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
	if err := s.RunNow("other"); err != nil {
		t.Errorf("expected other source to queue while test is grading: %v", err)
	}
	board, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if board.Ingesters[1].State != "queued" {
		t.Fatalf("other state = %q, want queued", board.Ingesters[1].State)
	}
	if err := s.RunNow("other"); !errors.Is(err, ErrBusy) {
		t.Errorf("expected busy on duplicate queue of other: %v", err)
	}
	close(release)
	s.waitIdle()
}

func TestSerialExecutionMaxConcurrencyOne(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{
			{Name: "github", File: "github.md", Enabled: true, AllowedCommands: []string{"gh issue list"}},
			{Name: "clickup", File: "clickup.md", Enabled: true, AllowedCommands: []string{"cu list"}},
		}, nil
	}
	for _, name := range []string{"github", "clickup"} {
		if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: name, Source: name, SourceRef: name + "#1", Revision: "1", Summary: "issue"}); err != nil {
			t.Fatal(err)
		}
	}

	var active, maxSeen atomic.Int32
	var order []string
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		cur := active.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		if spec.Restricted.JSONSchema == "" {
			runs, _ := st.ListOuterRuns(ctx, 10)
			for _, r := range runs {
				if r.ID == spec.SessionID {
					order = append(order, r.Ingester)
					break
				}
			}
			active.Add(-1)
			return driver.ClaudeResult{}, nil
		}
		active.Add(-1)
		return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
	}

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	s.tick(ctx)
	s.waitIdle()

	if got := maxSeen.Load(); got != 1 {
		t.Fatalf("max concurrent outer runs = %d, want 1", got)
	}
	if fmt.Sprint(order) != "[github clickup]" {
		t.Fatalf("serial execution order = %v, want [github clickup]", order)
	}
}

func TestBothSourcesFetchAndGradeEveryHour(t *testing.T) {
	s, st, a := fixture(t)
	a.calls = make(chan driver.SpawnSpec, 200)
	ctx := context.Background()
	now := s.opts.Now()
	s.opts.Now = func() time.Time { return now }
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "a", File: "a.md", Enabled: true}, {Name: "b", File: "b.md", Enabled: true}}, nil
	}
	for _, name := range []string{"a", "b"} {
		if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: name, Source: "github", SourceRef: name, Revision: "1", Summary: "issue"}); err != nil {
			t.Fatal(err)
		}
	}
	var gate chan struct{}
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		<-gate
		if spec.Restricted.JSONSchema != "" {
			return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
		}
		return driver.ClaudeResult{}, nil
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	for hour := 0; hour < 24; hour++ {
		gate = make(chan struct{})
		s.tick(ctx)
		close(gate)
		s.waitIdle()
		runs, err := st.ListOuterRuns(ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		byID := make(map[string]domain.OuterRun, len(runs))
		for _, run := range runs {
			byID[run.ID] = run
		}
		kinds := map[string][]string{}
		for len(a.calls) > 0 {
			run := byID[(<-a.calls).SessionID]
			kinds[run.Ingester] = append(kinds[run.Ingester], run.Kind)
		}
		for _, name := range []string{"a", "b"} {
			if fmt.Sprint(kinds[name]) != "[fetch grade]" {
				t.Errorf("hour %d, %s: got %v, want fetch then grade", hour, name, kinds[name])
			}
		}
		now = now.Add(time.Hour + time.Second)
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, run := range runs {
		counts[run.Ingester+"/"+run.Kind]++
	}
	t.Logf("24 hours: %v", counts)
	for _, name := range []string{"a", "b"} {
		for _, kind := range []string{"fetch", "grade"} {
			if counts[name+"/"+kind] != 24 {
				t.Errorf("%s had %d %s runs, want 24", name, counts[name+"/"+kind], kind)
			}
		}
	}
}
