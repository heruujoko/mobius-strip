package driver

import (
	"context"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// SpawnSpec describes a headless harness process launch.
// ExtraEnv may carry sensitive configuration and must never be logged.
type SpawnSpec struct {
	SessionID  string
	Harness    string
	Model      string
	Role       domain.SessionRole
	ArsenalID  string
	TaskID     string
	WorkDir    string
	Prompt     string
	SocketPath string
	Timeout    time.Duration
	ExtraEnv   []string
	Stdin      string
	Restricted *RestrictedClaude
}

// RestrictedClaude configures a Claude run with no built-in tools or personal settings.
type RestrictedClaude struct {
	SystemPrompt string
	MCPConfig    string
	AllowedTools []string
	JSONSchema   string
}

// RunResult captures the terminal outcome of a headless harness execution.
type RunResult struct {
	SessionID   string
	ExitCode    int
	Output      string
	ResultLine  string // Final Claude result, independent of the output cap.
	RateLimited bool
	ResetAt     *time.Time
	Err         error
}

// RunHandle tracks a running harness invocation.
type RunHandle interface {
	SessionID() string
	Wait(ctx context.Context) RunResult
	Cancel() error
}

// HarnessDriver abstracts spawning, resuming, cancelling, and probing AI coding harnesses.
type HarnessDriver interface {
	Name() string
	Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error)
	Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error)
	Cancel(ctx context.Context, sessionID string) error
	ProbeQuota(ctx context.Context) (domain.MagazineStatus, error)
}
