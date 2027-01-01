package outer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/store"
)

type fakeAgent struct {
	calls chan driver.SpawnSpec
	run   func(context.Context, driver.SpawnSpec) (driver.ClaudeResult, error)
}

func testCommand(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("find %s executable: %v; install it and ensure it is on PATH", name, err)
	}
	if len(strings.Fields(path)) != 1 {
		t.Fatalf("%s executable path %q contains whitespace; use a PATH entry without spaces", name, path)
	}
	return path
}

func (a *fakeAgent) Run(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
	a.calls <- spec
	if a.run != nil {
		return a.run(ctx, spec)
	}
	return driver.ClaudeResult{}, nil
}
func fixture(t *testing.T) (*Service, *store.Store, *fakeAgent) {
	t.Helper()
	st, e := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { st.Close() })
	a := &fakeAgent{calls: make(chan driver.SpawnSpec, 50)}
	cfg := config.Default()
	s := New(Options{Tick: make(chan time.Time), Store: st, Agent: a, Home: t.TempDir(), MobiusBinary: "mobius", SocketPath: "/tmp/test.sock", Now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }, LoadConfig: func() (config.Config, error) { return cfg, nil }, LoadIngesters: func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Dir: "/tmp/.mobius/ingester", Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: true, Skill: "instructions", AllowedCommands: []string{"gh issue list"}}}, nil
	}})
	return s, st, a
}
func TestFirstRunNoGradesAndSchedule(t *testing.T) {
	s, st, a := fixture(t)
	truePath := testCommand(t, "true")
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: true, Skill: "instructions", AllowedCommands: []string{truePath}}}, nil
	}
	a.run = func(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		rec := httptest.NewRecorder()
		s.ToolHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/command", strings.NewReader(fmt.Sprintf(`{"argv":[%q]}`, truePath))))
		if rec.Code != 200 {
			t.Errorf("command: %d", rec.Code)
		}
		return driver.ClaudeResult{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	if len(a.calls) != 1 {
		t.Fatalf("calls = %d", len(a.calls))
	}
	spec := <-a.calls
	if spec.Restricted == nil || len(spec.Restricted.AllowedTools) != 2 || spec.WorkDir == "" {
		t.Fatalf("fetch spec: %+v", spec.Restricted)
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil || len(runs) != 1 || runs[0].Status != "succeeded" {
		t.Fatalf("runs = %+v, %v", runs, err)
	}
	s.tick(ctx)
	s.waitIdle()
	if len(a.calls) != 0 {
		t.Fatal("ran again before scheduled time")
	}
}
func TestBusyAndShutdown(t *testing.T) {
	s, _, a := fixture(t)
	entered := make(chan struct{})
	a.run = func(ctx context.Context, _ driver.SpawnSpec) (driver.ClaudeResult, error) {
		close(entered)
		<-ctx.Done()
		return driver.ClaudeResult{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := s.RunNow("test"); !errors.Is(err, ErrBusy) {
		t.Fatalf("busy: %v", err)
	}
	s.Stop()
}

func TestGradeRevisionsAndPartialResults(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	p1, _, e := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "first"})
	if e != nil {
		t.Fatal(e)
	}
	p2, _, e := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "two", Revision: "1", Summary: "second"})
	if e != nil {
		t.Fatal(e)
	}
	a.run = func(ctx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema == "" {
			return driver.ClaudeResult{}, nil
		}
		if len(spec.Restricted.AllowedTools) != 0 || spec.Restricted.MCPConfig != "" {
			t.Error("grade has tools")
		}
		_, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "2", Summary: "edited"})
		if err != nil {
			t.Error(err)
		}
		return driver.ClaudeResult{StructuredOutput: []byte(fmt.Sprintf(`{"grades":[{"id":%q,"grade":"P1","reason":"old"},{"id":%q,"grade":"P9","reason":"bad"},{"id":"unknown","grade":"P0"}]}`, p1.ID, p2.ID))}, nil
	}
	if e := s.Start(ctx); e != nil {
		t.Fatal(e)
	}
	defer s.Stop()
	if e := s.RunNow("test"); e != nil {
		t.Fatal(e)
	}
	s.waitIdle()
	ps, e := st.ListProblems(ctx, "test")
	if e != nil || len(ps) != 2 {
		t.Fatalf("%v %v", ps, e)
	}
	for _, p := range ps {
		if p.Grade != "" {
			t.Fatalf("invalid or stale grade saved: %+v", p)
		}
	}
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema == "" {
			return driver.ClaudeResult{}, nil
		}
		return driver.ClaudeResult{StructuredOutput: []byte(fmt.Sprintf(`{"grades":[{"id":%q,"grade":"P2","reason":"valid"}]}`, p1.ID))}, nil
	}
	if e := s.RunNow("test"); e != nil {
		t.Fatal(e)
	}
	s.waitIdle()
	ps, e = st.ListProblems(ctx, "test")
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range ps {
		if p.ID == p1.ID && p.Grade != "P2" {
			t.Fatalf("edited issue not regraded: %+v", p)
		}
		if p.ID == p2.ID && p.Grade != "" {
			t.Fatal("invalid grade was saved")
		}
	}
}
func TestFailureStillGradesAndCleansFolders(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	p, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		dirs = append(dirs, spec.WorkDir)
		if spec.Restricted.JSONSchema == "" {
			return driver.ClaudeResult{}, errors.New("secret issue contents")
		}
		return driver.ClaudeResult{StructuredOutput: []byte(fmt.Sprintf(`{"grades":[{"id":%q,"grade":"P1","reason":"ok"}]}`, p.ID))}, nil
	}
	if err = s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err = s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	ps, err := st.ListProblems(ctx, "test")
	if err != nil || len(ps) != 1 || ps[0].Grade != "P1" {
		t.Fatalf("grade after failure: %+v %v", ps, err)
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("temporary directory exists: %s", dir)
		}
	}
	runs, _ := st.ListOuterRuns(ctx, 0)
	for _, run := range runs {
		if strings.Contains(run.Error, "secret") {
			t.Fatal("sensitive agent error exposed")
		}
	}
}
func TestRateLimitPausesRuns(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	now := s.opts.Now()
	if err := st.SaveOuterRun(ctx, domain.OuterRun{ID: "old", Ingester: "test", Kind: "grade", Status: "succeeded", StartedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	a.run = func(context.Context, driver.SpawnSpec) (driver.ClaudeResult, error) {
		return driver.ClaudeResult{}, rateLimitError{reset: now.Add(time.Hour), harness: "claude"}
	}
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	s.waitIdle()
	if err := s.RunNow("test"); err == nil || !strings.Contains(err.Error(), "retry after") {
		t.Fatalf("expected rate limit: %v", err)
	}
	if len(a.calls) != 1 {
		t.Fatalf("rate limited run was retried: %d", len(a.calls))
	}
}
func TestBoardPreservesCardsWhenConfigFails(t *testing.T) {
	s, st, _ := fixture(t)
	ctx := context.Background()
	_, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "x", Revision: "1", Summary: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Outer.AutoSignalInner = true
	s.opts.LoadConfig = func() (config.Config, error) { return cfg, nil }
	b, err := s.Snapshot(ctx)
	if err != nil || !b.AutoSignalInner || len(b.Columns[0].Cards) != 1 {
		t.Fatalf("board %+v %v", b, err)
	}
	s.opts.LoadConfig = func() (config.Config, error) { return config.Config{}, errors.New("broken") }
	b, err = s.Snapshot(ctx)
	if err != nil || len(b.Columns[0].Cards) != 1 || len(b.Ingesters) != 1 || b.Ingesters[0].Error == "" {
		t.Fatalf("invalid config board %+v %v", b, err)
	}
}

func TestBoardStatusAndOrdering(t *testing.T) {
	s, st, _ := fixture(t)
	ctx := context.Background()
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "test", File: "test.md", Enabled: false}}, nil
	}
	for _, p := range []struct {
		ref, revision string
		grade         domain.Grade
	}{
		{"old", "2026-01-01T00:00:00Z", "P1"}, {"new", "2026-01-02T00:00:00Z", "P1"}, {"ungraded", "2026-01-03T00:00:00Z", ""},
	} {
		v, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: p.ref, Revision: p.revision, Summary: p.ref})
		if err != nil {
			t.Fatal(err)
		}
		if p.grade != "" {
			if _, err := st.SetGrade(ctx, v.ID, v.Revision, p.grade, "reason"); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := []string{b.Columns[0].Cards[0].Title, b.Columns[0].Cards[1].Title, b.Columns[0].Cards[2].Title}; !slices.Equal(got, []string{"new", "old", "ungraded"}) {
		t.Fatalf("order = %v", got)
	}
	data, err := json.Marshal(b.Ingesters[0])
	if err != nil {
		t.Fatal(err)
	}
	if b.Ingesters[0].State != "disabled" || !strings.Contains(string(data), `"next_run":null`) || !strings.Contains(string(data), `"last_run":null`) {
		t.Fatalf("status = %s", data)
	}
}

func TestBoardReportsInitialConfigError(t *testing.T) {
	s, _, _ := fixture(t)
	s.opts.LoadConfig = func() (config.Config, error) { cfg := config.Default(); cfg.Daemon.HookTimeoutMs = 0; return cfg, nil }
	b, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "daemon.hook_timeout_ms") {
		t.Fatalf("board error missing validation detail: %s", data)
	}
}

func TestScheduledRestartAndSettingsReload(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.opts.Now = func() time.Time { return now }
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	s.tick(ctx)
	s.waitIdle()
	if len(a.calls) != 1 {
		t.Fatalf("initial scheduled calls: %d", len(a.calls))
	}
	<-a.calls
	s.Stop()
	s2 := New(s.opts)
	if err := s2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	now = now.Add(59 * time.Minute)
	s2.tick(ctx)
	s2.waitIdle()
	if len(a.calls) != 0 {
		t.Fatal("restart ran early")
	}
	now = now.Add(time.Minute)
	s2.tick(ctx)
	s2.waitIdle()
	if len(a.calls) != 1 {
		t.Fatal("due run missing")
	}
	<-a.calls
	cfg := config.Default()
	cfg.Outer.AutoSignalInner = true
	cfg.Outer.GradingModel = "opus"
	s2.opts.LoadConfig = func() (config.Config, error) { return cfg, nil }
	board, err := s2.Snapshot(ctx)
	if err != nil || !board.AutoSignalInner {
		t.Fatalf("reloaded board: %+v %v", board, err)
	}
	sv, err := s2.Settings()
	if err != nil || sv.General.GradingModel != "opus" {
		t.Fatalf("reloaded settings: %+v %v", sv.General, err)
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil || len(runs) != 2 {
		t.Fatalf("runs: %v %v", runs, err)
	}
}

func TestMoreThanThirtyRunsInOneHourAllowed(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	now := s.opts.Now()
	s.opts.Now = func() time.Time { return now }
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	const total = 35
	for i := 0; i < total; i++ {
		if err := s.RunNow("test"); err != nil {
			t.Fatalf("run %d failed: %v", i+1, err)
		}
		s.waitIdle()
		<-a.calls
		now = now.Add(time.Minute)
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil || len(runs) != total {
		t.Fatalf("runs = %d, want %d (err=%v)", len(runs), total, err)
	}
}

func TestAgentContextHasNoDeadline(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	if _, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: "one", Revision: "1", Summary: "issue"}); err != nil {
		t.Fatal(err)
	}
	checked := 0
	a.run = func(runCtx context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if dl, ok := runCtx.Deadline(); ok {
			t.Errorf("agent context unexpectedly has deadline %v", dl)
		}
		checked++
		if spec.Restricted.JSONSchema != "" {
			return driver.ClaudeResult{StructuredOutput: []byte(`{"grades":[]}`)}, nil
		}
		rec := httptest.NewRecorder()
		s.ToolHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/submit", strings.NewReader(`{"problems":[{"source":"test","source_ref":"one","revision":"1","summary":"issue"}]}`)))
		if rec.Code != 200 {
			t.Errorf("submit: %d", rec.Code)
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
	if checked != 2 {
		t.Fatalf("checked %d calls (fetch + grade), want 2", checked)
	}
	if _, err := s.FetchOnce(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	if checked != 3 {
		t.Fatalf("checked %d calls (including FetchOnce), want 3", checked)
	}
}

func TestStopCancelsRunningAgentAndCleans(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	a.run = func(runCtx context.Context, _ driver.SpawnSpec) (driver.ClaudeResult, error) {
		close(entered)
		<-runCtx.Done()
		close(cancelled)
		return driver.ClaudeResult{}, runCtx.Err()
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.RunNow("test"); err != nil {
		t.Fatal(err)
	}
	<-entered
	s.Stop()
	select {
	case <-cancelled:
	default:
		t.Fatal("Stop() returned before agent context was cancelled")
	}
	spec := <-a.calls
	if _, err := os.Stat(spec.WorkDir); !os.IsNotExist(err) {
		t.Fatal("stopped folder remains")
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" || !strings.Contains(runs[0].Error, "stopped before it finished") {
		t.Fatalf("stopped runs: %+v %v", runs, err)
	}
}

func TestIngesterFailureDoesNotStopAnother(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
		return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{{Name: "bad", File: "bad.md", Enabled: true, Err: errors.New("fix broken settings")}, {Name: "test", File: "test.md", Enabled: true, AllowedCommands: []string{"gh issue list"}}}, nil
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	s.tick(ctx)
	s.waitIdle()
	if len(a.calls) != 1 {
		t.Fatalf("calls %d", len(a.calls))
	}
	runs, err := st.ListOuterRuns(ctx, 0)
	if err != nil || len(runs) != 1 || runs[0].Ingester != "test" {
		t.Fatalf("runs %+v %v", runs, err)
	}
	b, err := s.Snapshot(ctx)
	if err != nil || b.Ingesters[0].Error == "" {
		t.Fatalf("missing broken settings: %+v %v", b, err)
	}
}

func TestGradesInBatchesAndFetchConfiguration(t *testing.T) {
	s, st, a := fixture(t)
	ctx := context.Background()
	for i := 0; i < 21; i++ {
		_, _, err := st.UpsertProblem(ctx, domain.SignalIn{Ingester: "test", Source: "github", SourceRef: fmt.Sprintf("issue-%d", i), Revision: "1", Summary: "issue"})
		if err != nil {
			t.Fatal(err)
		}
	}
	var sizes []int
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		if spec.Restricted.JSONSchema == "" {
			var m struct {
				Servers map[string]struct {
					Args []string `json:"args"`
				} `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(spec.Restricted.MCPConfig), &m); err != nil {
				t.Error(err)
			}
			if _, ok := m.Servers["mobius"]; !ok {
				t.Error("missing named MCP server")
			}
			if !slices.Contains(spec.ExtraEnv, "MAX_MCP_OUTPUT_TOKENS=100000") {
				t.Error("missing MCP output limit")
			}
			return driver.ClaudeResult{}, nil
		}
		idx := strings.LastIndex(spec.Stdin, "\n")
		var input []struct {
			ID string `json:"id"`
		}
		if idx < 0 || json.Unmarshal([]byte(spec.Stdin[idx+1:]), &input) != nil {
			t.Error("invalid grade input")
			return driver.ClaudeResult{}, nil
		}
		sizes = append(sizes, len(input))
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
	if !slices.Equal(sizes, []int{20, 1}) {
		t.Fatalf("batch sizes: %v", sizes)
	}
}

func TestFetchAllowedToolsNarrowsMCPWildcards(t *testing.T) {
	t.Run("claude narrows MCP wildcards", func(t *testing.T) {
		s, _, a := fixture(t)
		if err := os.WriteFile(filepath.Join(s.opts.Home, ".claude.json"), []byte(`{"mcpServers":{"clickup":{"command":"npx"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
			return ingester.Config{Harness: "claude", Model: "sonnet", Schedule: time.Hour}, []ingester.Ingester{
				{
					Name:         "clickup",
					File:         "clickup.md",
					Enabled:      true,
					MCPServers:   []string{"clickup"},
					AllowedTools: []string{"mcp__clickup__get_tasks"},
					Skill:        "Read ClickUp",
				},
			}, nil
		}
		a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
			rec := httptest.NewRecorder()
			s.ToolHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/submit", strings.NewReader(`{"problems":[],"resolved":[]}`)))
			return driver.ClaudeResult{}, nil
		}
		if _, err := s.FetchOnce(context.Background(), "clickup"); err != nil {
			t.Fatalf("FetchOnce claude: %v", err)
		}
		spec := <-a.calls
		want := []string{"mcp__mobius__mobius_submit", "mcp__clickup__get_tasks"}
		if !slices.Equal(spec.Restricted.AllowedTools, want) {
			t.Fatalf("claude AllowedTools = %v, want %v", spec.Restricted.AllowedTools, want)
		}
	})

	t.Run("agy passes raw allowed_tools without claude wildcards", func(t *testing.T) {
		s, _, a := fixture(t)
		if err := os.MkdirAll(filepath.Join(s.opts.Home, ".gemini", "config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.opts.Home, ".gemini", "config", "mcp_config.json"), []byte(`{"mcpServers":{"clickup":{"serverUrl":"https://mcp.clickup.com/mcp"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
			rec := httptest.NewRecorder()
			s.ToolHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/submit", strings.NewReader(`{"problems":[],"resolved":[]}`)))
			return driver.ClaudeResult{}, nil
		}

		// Empty allowed_tools stays empty for Agy so stageAgyOuterPlugin emits server:clickup.
		s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
			return ingester.Config{Harness: "agy", Model: "gemini-2.5-pro", Schedule: time.Hour}, []ingester.Ingester{
				{Name: "clickup", File: "clickup.md", Enabled: true, MCPServers: []string{"clickup"}, Skill: "Read ClickUp"},
			}, nil
		}
		if _, err := s.FetchOnce(context.Background(), "clickup"); err != nil {
			t.Fatalf("FetchOnce agy default: %v", err)
		}
		specDefault := <-a.calls
		if len(specDefault.Restricted.AllowedTools) != 0 {
			t.Fatalf("agy default AllowedTools = %v, want empty", specDefault.Restricted.AllowedTools)
		}

		// Non-empty allowed_tools is passed raw for Agy narrowing.
		s.opts.LoadIngesters = func(string) (ingester.Config, []ingester.Ingester, error) {
			return ingester.Config{Harness: "agy", Model: "gemini-2.5-pro", Schedule: time.Hour}, []ingester.Ingester{
				{Name: "clickup", File: "clickup.md", Enabled: true, MCPServers: []string{"clickup"}, AllowedTools: []string{"clickup:get_tasks"}, Skill: "Read ClickUp"},
			}, nil
		}
		if _, err := s.FetchOnce(context.Background(), "clickup"); err != nil {
			t.Fatalf("FetchOnce agy narrowed: %v", err)
		}
		specNarrow := <-a.calls
		if !slices.Equal(specNarrow.Restricted.AllowedTools, []string{"clickup:get_tasks"}) {
			t.Fatalf("agy narrowed AllowedTools = %v, want [clickup:get_tasks]", specNarrow.Restricted.AllowedTools)
		}
	})
}
