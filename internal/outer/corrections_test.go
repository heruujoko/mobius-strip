package outer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func TestCorrectionNoToolsAndSafeLogin(t *testing.T) {
	s, _, _ := fixture(t)
	_, err := s.FetchOnce(context.Background(), "test")
	if err == nil || !strings.Contains(err.Error(), "did not use the fetch tools") {
		t.Fatalf("no tools: %v", err)
	}
	_, err = (DriverAgent{Driver: stubDriver{result: driver.RunResult{ExitCode: 1, ResultLine: `{"type":"result","is_error":true,"result":"authentication needed SECRET"}`}}}).Run(context.Background(), driver.SpawnSpec{})
	if err == nil || safeAgentError(context.Background(), err).Error() != "Claude is not logged in; run claude and sign in" {
		t.Fatalf("login: %v", err)
	}
}

func TestCorrectionSettingsAndFetchValidation(t *testing.T) {
	s, _, _ := fixture(t)
	s.opts.HTTPAddr = "127.0.0.1:5"
	s.opts.DBPath = "/tmp/test.db"
	s.opts.APITokenSet = true
	s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
		return []ingester.Ingester{{Name: "github-issues", Settings: map[string]any{"repos": []any{}}, AllowedCommands: []string{"gh issue list"}}}, nil
	}
	if _, err := s.FetchOnce(context.Background(), "github-issues"); err == nil {
		t.Fatal("missing repos accepted")
	}
	view, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(view)
	if !strings.Contains(string(b), `"api_token_set":true`) || !strings.Contains(string(b), `"http_addr":"127.0.0.1:5"`) {
		t.Fatal(string(b))
	}
}

func TestCorrectionFetchCost(t *testing.T) {
	s, st, _ := fixture(t)
	ctx := context.Background()
	now := s.opts.Now()
	for _, r := range []domain.OuterRun{{ID: "f", Ingester: "test", Kind: "fetch", Status: "succeeded", StartedAt: now, CostUSD: 1}, {ID: "g", Ingester: "test", Kind: "grade", Status: "succeeded", StartedAt: now.Add(time.Second), CostUSD: 2}, {ID: "other", Ingester: "other", Kind: "grade", Status: "succeeded", StartedAt: now.Add(time.Second), CostUSD: 8}} {
		if err := st.SaveOuterRun(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.Snapshot(ctx)
	if err != nil || b.Ingesters[0].LastRun.CostUSD != 3 {
		t.Fatalf("cost: %+v %v", b.Ingesters, err)
	}
}

func TestCorrectionValidationDetails(t *testing.T) {
	s, _, _ := fixture(t)
	cfg := config.Default()
	cfg.Daemon.HookTimeoutMs = 0
	s.opts.LoadConfig = func() (config.Config, error) { return cfg, nil }
	b, err := s.Snapshot(context.Background())
	if err != nil || !strings.Contains(b.Error, "daemon.hook_timeout_ms") {
		t.Fatalf("%+v %v", b, err)
	}
	s.opts.LoadConfig = func() (config.Config, error) {
		return config.Config{}, &fs.PathError{Op: "open", Path: "mobius.toml", Err: os.ErrPermission}
	}
	b, _ = s.Snapshot(context.Background())
	if !strings.Contains(b.Error, "permission denied") || !strings.Contains(b.Error, "mobius.toml") {
		t.Fatal(b.Error)
	}
}

func TestCorrectionCommandOutcomes(t *testing.T) {
	truePath := testCommand(t, "true")
	falsePath := testCommand(t, "false")
	for _, tc := range []struct {
		name     string
		commands []string
		want     string
		failed   bool
	}{
		{"success", []string{truePath}, "", false},
		{"all failed", []string{falsePath}, "every " + falsePath + " command failed", true},
		{"mixed", []string{falsePath, truePath}, "1 of 2 commands failed", false},
		{"missing", []string{"/no-such-mobius-program"}, "every /no-such-mobius-program command failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, a := fixture(t)
			s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
				return []ingester.Ingester{{Name: "test", Enabled: true, Schedule: time.Hour, AllowedCommands: tc.commands}}, nil
			}
			a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
				for _, cmd := range tc.commands {
					raw, _ := json.Marshal(map[string]any{"argv": []string{cmd}})
					s.ToolHandler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/command", bytes.NewReader(raw)))
				}
				return driver.ClaudeResult{}, nil
			}
			if err := s.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer s.Stop()
			if err := s.RunNow("test"); err != nil {
				t.Fatal(err)
			}
			s.waitIdle()
			b, err := s.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			i := b.Ingesters[0]
			if (i.LastRun.Status == "failed") != tc.failed || !strings.Contains(i.Error, tc.want) || (!tc.failed && i.State != "waiting") {
				t.Fatalf("status %+v", i)
			}
		})
	}
}
func TestCorrectionDisabledFetchStoresWithoutGrading(t *testing.T) {
	s, _, a := fixture(t)
	truePath := testCommand(t, "true")
	s.opts.LoadGrading = func(string) (string, bool, error) { return "", false, errors.New("unavailable") }
	s.opts.LoadIngesters = func(string) ([]ingester.Ingester, error) {
		return []ingester.Ingester{{Name: "test", AllowedCommands: []string{truePath}}}, nil
	}
	a.run = func(_ context.Context, spec driver.SpawnSpec) (driver.ClaudeResult, error) {
		rec := httptest.NewRecorder()
		s.ToolHandler().ServeHTTP(rec, httptest.NewRequest("POST", "/internal/outer/runs/"+spec.SessionID+"/submit", strings.NewReader(`{"problems":[{"source":"test","source_ref":"1","revision":"1","summary":"issue"}]}`)))
		if rec.Code != 200 {
			t.Errorf("submit %d", rec.Code)
		}
		return driver.ClaudeResult{}, nil
	}
	ps, err := s.FetchOnce(context.Background(), "test")
	if err != nil || len(ps) != 1 || ps[0].Grade != "" || len(a.calls) != 1 {
		t.Fatalf("%+v %v calls %d", ps, err, len(a.calls))
	}
}
func TestCorrectionTOMLErrorsDoNotExposeValues(t *testing.T) {
	for _, tc := range []struct{ input, want string }{{"[outer]\nunknown = 'secret-token'\n", "unknown"}, {"[outer]\nhttp_addr = [\"secret-token\"\n", "line 2"}} {
		_, parseErr := config.Parse(strings.NewReader(tc.input))
		if parseErr == nil {
			t.Fatal("expected parse error")
		}
		e := configError(parseErr).Error()
		if !strings.Contains(e, tc.want) || strings.Contains(e, "secret-token") {
			t.Fatalf("%q", e)
		}
	}
}

func TestCorrectionFetchOnceTimeout(t *testing.T) {
	s, st, a := fixture(t)
	deadline := &controlledDeadline{Context: context.Background(), done: make(chan struct{})}
	s.opts.WithTimeout = func(_ context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d != 5*time.Minute {
			t.Errorf("timeout %v", d)
		}
		return deadline, func() {}
	}
	a.run = func(ctx context.Context, _ driver.SpawnSpec) (driver.ClaudeResult, error) {
		close(deadline.done)
		return driver.ClaudeResult{}, ctx.Err()
	}
	_, err := s.FetchOnce(context.Background(), "test")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error %v", err)
	}
	runs, err := st.ListOuterRuns(context.Background(), 0)
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" {
		t.Fatalf("runs %+v %v", runs, err)
	}
}

func TestCorrectionCommandCounts(t *testing.T) {
	runs := NewRunTable()
	commands := []string{testCommand(t, "true"), testCommand(t, "false"), "/not-present-mobius"}
	if err := runs.Begin(context.Background(), ActiveRun{ID: "test", Ingester: "test", WorkDir: t.TempDir(), AllowedCommands: commands}); err != nil {
		t.Fatal(err)
	}
	h := NewToolHandler(runs, nil, nil)
	for _, exe := range commands {
		raw, _ := json.Marshal(map[string]any{"argv": []string{exe}})
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/internal/outer/runs/test/command", bytes.NewReader(raw)))
	}
	totals := runs.End("test")
	if totals.CommandsOK != 1 || totals.CommandsFailed != 2 {
		t.Fatalf("totals %+v", totals)
	}
}

func TestStoppedRunAndLifecycleLogging(t *testing.T) {
	s, st, _ := fixture(t)
	var logs bytes.Buffer
	s.opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	run, err := s.reserveLocked(context.Background(), "test", "fetch", 30)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.finish(run, 2, 0.5, safeAgentError(ctx, errors.New("private issue text")))
	saved, err := st.LastOuterRun(context.Background(), "test", "fetch")
	if err != nil || saved.Error != "stopped before it finished; it will run again on schedule" {
		t.Fatalf("saved: %+v %v", saved, err)
	}
	got := logs.String()
	for _, value := range []string{"run started", "run finished", "ingester=test", "kind=fetch", "status=failed", "found=2", "cost", "duration", saved.Error} {
		if !strings.Contains(got, value) {
			t.Errorf("log missing %q: %s", value, got)
		}
	}
	if strings.Contains(got, "private issue text") {
		t.Fatal("private text in logs")
	}
}
