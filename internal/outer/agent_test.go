package outer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
)

type stubDriver struct {
	name   string
	result driver.RunResult
	err    error
}

func (d stubDriver) Name() string {
	if d.name != "" {
		return d.name
	}
	return "claude"
}
func (d stubDriver) Spawn(context.Context, driver.SpawnSpec) (driver.RunHandle, error) {
	if d.err != nil {
		return nil, d.err
	}
	return stubHandle{d.result}, nil
}
func (d stubDriver) Resume(ctx context.Context, _ string, s driver.SpawnSpec) (driver.RunHandle, error) {
	return d.Spawn(ctx, s)
}
func (stubDriver) Cancel(context.Context, string) error { return nil }
func (stubDriver) ProbeQuota(context.Context) (domain.MagazineStatus, error) {
	return domain.MagazineStatus{}, nil
}

type stubHandle struct{ r driver.RunResult }

func (stubHandle) SessionID() string                       { return "test" }
func (h stubHandle) Wait(context.Context) driver.RunResult { return h.r }
func (stubHandle) Cancel() error                           { return nil }
func TestDriverAgentFailuresAndRateLimit(t *testing.T) {
	reset := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		d    stubDriver
		rate bool
	}{
		{"spawn", stubDriver{err: errors.New("private")}, false},
		{"exit", stubDriver{result: driver.RunResult{ExitCode: 1}}, false},
		{"error", stubDriver{result: driver.RunResult{Err: errors.New("private")}}, false},
		{"missing", stubDriver{}, false},
		{"is_error", stubDriver{result: driver.RunResult{ResultLine: `{"type":"result","is_error":true,"result":"private"}`}}, false},
		{"rate", stubDriver{result: driver.RunResult{RateLimited: true, ResetAt: &reset}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (DriverAgent{Driver: tc.d}).Run(context.Background(), driver.SpawnSpec{})
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("unsafe or missing error: %v", err)
			}
			var rate rateLimitError
			if errors.As(err, &rate) != tc.rate {
				t.Fatalf("rate error: %v", err)
			}
			if tc.rate && !rate.reset.Equal(reset) {
				t.Fatalf("reset %v", rate.reset)
			}
		})
	}
	result, err := (DriverAgent{Driver: stubDriver{result: driver.RunResult{ResultLine: `{"type":"result","result":"ok","total_cost_usd":0.1}`}}}).Run(context.Background(), driver.SpawnSpec{})
	if err != nil || result.Text != "ok" || result.CostUSD != 0.1 {
		t.Fatalf("result %+v %v", result, err)
	}

	// Codex DriverAgent
	codexRes, err := (DriverAgent{Driver: stubDriver{name: "codex", result: driver.RunResult{ResultLine: `{"grades":[]}`}}}).Run(context.Background(), driver.SpawnSpec{Harness: "codex"})
	if err != nil || string(codexRes.StructuredOutput) != `{"grades":[]}` {
		t.Fatalf("codex DriverAgent: %+v %v", codexRes, err)
	}
	_, err = (DriverAgent{Driver: stubDriver{name: "codex", err: errors.New("secret")}}).Run(context.Background(), driver.SpawnSpec{Harness: "codex"})
	if err == nil || !strings.Contains(err.Error(), "Codex") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("codex error: %v", err)
	}

	// Agy DriverAgent
	agyRes, err := (DriverAgent{Driver: stubDriver{name: "agy", result: driver.RunResult{Output: `{"status":"SUCCESS","response":"ok","structured_output":{"grades":[]}}`}}}).Run(context.Background(), driver.SpawnSpec{Harness: "agy"})
	if err != nil || agyRes.Text != "ok" || string(agyRes.StructuredOutput) != `{"grades":[]}` {
		t.Fatalf("agy DriverAgent: %+v %v", agyRes, err)
	}
	_, err = (DriverAgent{Driver: stubDriver{name: "agy", err: errors.New("secret")}}).Run(context.Background(), driver.SpawnSpec{Harness: "agy"})
	if err == nil || !strings.Contains(err.Error(), "Agy") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("agy error: %v", err)
	}
}
