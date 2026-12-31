package driver_test

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
)

type capturedCmd struct {
	name      string
	args      []string
	dir       string
	env       []string
	stdinFile string
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestClaudeDriver_BuildsHeadlessCommandWithMobiusEnv(t *testing.T) {
	var (
		mu       sync.Mutex
		captured []capturedCmd
	)

	d := driver.NewClaudeDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, "sh", "-c", "printf '{\"type\":\"result\",\"ok\":true}\\n'")
			mu.Lock()
			captured = append(captured, capturedCmd{name: name, args: slices.Clone(args)})
			mu.Unlock()
			return cmd
		},
		OnCmdPrepared: func(cmd *exec.Cmd) {
			mu.Lock()
			defer mu.Unlock()
			last := &captured[len(captured)-1]
			last.dir = cmd.Dir
			last.env = slices.Clone(cmd.Env)
			if f, ok := cmd.Stdin.(*os.File); ok {
				last.stdinFile = f.Name()
			}
		},
	})

	if d.Name() != "claude" {
		t.Fatalf("expected driver name claude, got %q", d.Name())
	}

	// 1. Spawn
	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		SessionID:  "sess_c1",
		Model:      "sonnet",
		Role:       domain.SessionRoleWorker,
		ArsenalID:  "claude_worker",
		TaskID:     "task_42",
		WorkDir:    t.TempDir(),
		Prompt:     "Fix the bug",
		SocketPath: "/tmp/mobius-test.sock",
		ExtraEnv:   []string{"CUSTOM_FLAG=yes"},
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	res := h.Wait(context.Background())
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("expected clean exit, got code=%d err=%v", res.ExitCode, res.Err)
	}

	// 2. Resume
	rh, err := d.Resume(context.Background(), "sess_c1", driver.SpawnSpec{
		Model:      "sonnet",
		Role:       domain.SessionRoleWorker,
		ArsenalID:  "claude_worker",
		TaskID:     "task_42",
		Prompt:     "Continue from checkpoint",
		SocketPath: "/tmp/mobius-test.sock",
	})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	rres := rh.Wait(context.Background())
	if rres.Err != nil || rres.ExitCode != 0 {
		t.Fatalf("expected clean resume exit, got code=%d err=%v", rres.ExitCode, rres.Err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("expected 2 captured commands, got %d", len(captured))
	}

	// Verify Spawn argv, stdin, env
	sp := captured[0]
	if sp.name != "claude" {
		t.Fatalf("expected binary claude, got %q", sp.name)
	}
	wantSpawnArgs := []string{"-p", "Fix the bug", "--output-format", "stream-json", "--verbose", "--model", "sonnet"}
	if !slices.Equal(sp.args, wantSpawnArgs) {
		t.Fatalf("spawn args mismatch:\ngot:  %v\nwant: %v", sp.args, wantSpawnArgs)
	}
	if sp.stdinFile != os.DevNull {
		t.Fatalf("expected stdin %q, got %q", os.DevNull, sp.stdinFile)
	}
	env := envMap(sp.env)
	checks := map[string]string{
		"MOBIUS_SESSION_ID": "sess_c1",
		"MOBIUS_SOCK":       "/tmp/mobius-test.sock",
		"MOBIUS_MANAGED":    "1",
		"MOBIUS_HARNESS":    "claude",
		"MOBIUS_ROLE":       "worker",
		"MOBIUS_ARSENAL_ID": "claude_worker",
		"MOBIUS_TASK_ID":    "task_42",
		"CUSTOM_FLAG":       "yes",
	}
	for k, want := range checks {
		if env[k] != want {
			t.Errorf("env %s = %q, want %q", k, env[k], want)
		}
	}

	// Verify Resume argv
	rs := captured[1]
	wantResumeArgs := []string{"-p", "Continue from checkpoint", "--resume", "sess_c1", "--output-format", "stream-json", "--verbose", "--model", "sonnet"}
	if !slices.Equal(rs.args, wantResumeArgs) {
		t.Fatalf("resume args mismatch:\ngot:  %v\nwant: %v", rs.args, wantResumeArgs)
	}
	if rs.stdinFile != os.DevNull {
		t.Fatalf("expected resume stdin %q, got %q", os.DevNull, rs.stdinFile)
	}
}

func TestAgyDriver_BuildsHeadlessCommandWithMobiusEnv(t *testing.T) {
	var (
		mu       sync.Mutex
		captured []capturedCmd
	)

	d := driver.NewAgyDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, "sh", "-c", "printf 'done\\n'")
			mu.Lock()
			captured = append(captured, capturedCmd{name: name, args: slices.Clone(args)})
			mu.Unlock()
			return cmd
		},
		OnCmdPrepared: func(cmd *exec.Cmd) {
			mu.Lock()
			defer mu.Unlock()
			last := &captured[len(captured)-1]
			last.env = slices.Clone(cmd.Env)
			if f, ok := cmd.Stdin.(*os.File); ok {
				last.stdinFile = f.Name()
			}
		},
	})

	if d.Name() != "agy" {
		t.Fatalf("expected driver name agy, got %q", d.Name())
	}

	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		SessionID:  "sess_a1",
		Model:      "gemini-pro",
		Role:       domain.SessionRoleInnerMgr,
		ArsenalID:  "agy_worker",
		TaskID:     "task_9",
		Prompt:     "Plan decomposition",
		SocketPath: "/tmp/mobius-agy.sock",
	})
	if err != nil {
		t.Fatalf("spawn agy: %v", err)
	}
	res := h.Wait(context.Background())
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("expected clean exit, got code=%d err=%v", res.ExitCode, res.Err)
	}

	rh, err := d.Resume(context.Background(), "sess_a1", driver.SpawnSpec{
		Prompt:     "Resume work",
		SocketPath: "/tmp/mobius-agy.sock",
	})
	if err != nil {
		t.Fatalf("resume agy: %v", err)
	}
	_ = rh.Wait(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("expected 2 captured commands, got %d", len(captured))
	}

	sp := captured[0]
	if sp.name != "agy" {
		t.Fatalf("expected binary agy, got %q", sp.name)
	}
	wantArgs := []string{"-p", "Plan decomposition", "--model", "gemini-pro"}
	if !slices.Equal(sp.args, wantArgs) {
		t.Fatalf("agy spawn args mismatch:\ngot:  %v\nwant: %v", sp.args, wantArgs)
	}
	if sp.stdinFile != os.DevNull {
		t.Fatalf("expected stdin %q, got %q", os.DevNull, sp.stdinFile)
	}
	env := envMap(sp.env)
	if env["MOBIUS_SESSION_ID"] != "sess_a1" || env["MOBIUS_SOCK"] != "/tmp/mobius-agy.sock" ||
		env["MOBIUS_MANAGED"] != "1" || env["MOBIUS_HARNESS"] != "agy" ||
		env["MOBIUS_ROLE"] != "inner_mgr" || env["MOBIUS_ARSENAL_ID"] != "agy_worker" ||
		env["MOBIUS_TASK_ID"] != "task_9" {
		t.Fatalf("unexpected mobius env: %+v", env)
	}

	rs := captured[1]
	wantResumeArgs := []string{"-p", "Resume work"}
	if !slices.Equal(rs.args, wantResumeArgs) {
		t.Fatalf("agy resume args mismatch:\ngot:  %v\nwant: %v", rs.args, wantResumeArgs)
	}
	resEnv := envMap(rs.env)
	if resEnv["MOBIUS_RESUME_SESSION"] != "sess_a1" {
		t.Fatalf("expected MOBIUS_RESUME_SESSION=sess_a1, got %q", resEnv["MOBIUS_RESUME_SESSION"])
	}
}

func TestDrivers_DetectRateLimitStderr(t *testing.T) {
	fixedNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		stderr    string
		wantReset time.Time
	}{
		{
			name:      "http_429_fallback_15m",
			stderr:    "Error: HTTP 429 Too Many Requests - rate limit exceeded",
			wantReset: fixedNow.Add(15 * time.Minute),
		},
		{
			name:      "quota_exceeded_with_rfc3339",
			stderr:    "API error: quota exceeded, resets at 2026-12-27T12:45:00Z",
			wantReset: time.Date(2026, 12, 27, 12, 45, 0, 0, time.UTC),
		},
		{
			name:      "usage_limit_with_retry_after",
			stderr:    "usage limit reached; retry-after: 120",
			wantReset: fixedNow.Add(120 * time.Second),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := driver.NewClaudeDriver(driver.DriverOptions{
				NowFunc: func() time.Time { return fixedNow },
				CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
					return exec.CommandContext(ctx, "sh", "-c", "echo '"+tc.stderr+"' >&2; exit 1")
				},
			})

			h, err := d.Spawn(context.Background(), driver.SpawnSpec{
				SessionID: "sess_rl",
				Prompt:    "hello",
			})
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			res := h.Wait(context.Background())
			if !res.RateLimited {
				t.Fatalf("expected RateLimited=true for stderr %q", tc.stderr)
			}
			if res.ResetAt == nil {
				t.Fatalf("expected non-nil ResetAt")
			}
			if !res.ResetAt.Equal(tc.wantReset) {
				t.Fatalf("ResetAt = %v, want %v", res.ResetAt, tc.wantReset)
			}

			// Also verify default ProbeQuota returns ConfidenceUnknown cleanly.
			mag, err := d.ProbeQuota(context.Background())
			if err != nil {
				t.Fatalf("ProbeQuota error: %v", err)
			}
			if mag.Confidence != domain.ConfidenceUnknown {
				t.Fatalf("expected ConfidenceUnknown, got %q", mag.Confidence)
			}
		})
	}
}

func TestDrivers_CancelActiveSession(t *testing.T) {
	d := driver.NewAgyDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", "sleep 30")
		},
	})

	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		SessionID: "sess_long",
		Prompt:    "long task",
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}

	done := make(chan driver.RunResult, 1)
	go func() {
		done <- h.Wait(context.Background())
	}()

	time.Sleep(40 * time.Millisecond)
	if err := d.Cancel(context.Background(), "sess_long"); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	select {
	case res := <-done:
		if res.ExitCode == 0 && res.Err == nil {
			t.Fatalf("expected non-zero exit or error after cancellation, got %+v", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled process to terminate")
	}
}

func TestDrivers_RateLimitRegexAvoidsNumericFalsePositives(t *testing.T) {
	fixedNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		script      string
		wantLimited bool
	}{
		{
			name:        "json_usage_429_not_rate_limited",
			script:      `printf '{"type":"result","usage":{"output_tokens":429,"duration_ms":1429}}\n'`,
			wantLimited: false,
		},
		{
			name:        "http_1_1_429_too_many_requests",
			script:      `printf 'HTTP/1.1 429 Too Many Requests\n' >&2; exit 1`,
			wantLimited: true,
		},
		{
			name:        "json_error_status_code_429",
			script:      `printf '{"error":{"status_code":429}}\n' >&2; exit 1`,
			wantLimited: true,
		},
		{
			name:        "error_429_too_many_requests",
			script:      `printf 'Error 429: too many requests\n' >&2; exit 1`,
			wantLimited: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := driver.NewClaudeDriver(driver.DriverOptions{
				NowFunc: func() time.Time { return fixedNow },
				CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
					return exec.CommandContext(ctx, "sh", "-c", tc.script)
				},
			})
			h, err := d.Spawn(context.Background(), driver.SpawnSpec{
				SessionID: "sess_rl_regex",
				Prompt:    "check",
			})
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			res := h.Wait(context.Background())
			if res.RateLimited != tc.wantLimited {
				t.Fatalf("RateLimited = %v, want %v (script=%s)", res.RateLimited, tc.wantLimited, tc.script)
			}
		})
	}
}
