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
	Restricted *RestrictedRun
}

// RestrictedRun configures an isolated outer-loop run with no built-in tools or
// unmanaged personal settings across Claude, Codex, and Agy drivers.
type RestrictedRun struct {
	SystemPrompt    string
	MCPConfig       string   // Claude --mcp-config JSON
	AllowedTools    []string // Claude --allowedTools / Agy extra allowlist patterns
	JSONSchema      string   // Structured output schema for grading
	MobiusBinary    string   // Path to mobius binary (for Agy outer-guard hook)
	AgyMCPConfig    string   // Agy ephemeral plugin mcp_config.json (empty for grade runs)
	MCPServers      []string // Declared user MCP server names
	AllowRunCommand bool     // Allow mobius_run_command on Agy outer guard
	OuterAllow      string   // Optional explicit MOBIUS_OUTER_ALLOW override
	CodexConfig     []string // Flattened dotted -c key=tomlVal overrides for Codex
}

// RestrictedClaude is a backwards-compatible alias for RestrictedRun.
type RestrictedClaude = RestrictedRun

// RunResult captures the terminal outcome of a headless harness execution.
type RunResult struct {
	SessionID   string
	ExitCode    int
	Output      string
	ResultLine  string // Final result payload, independent of the output cap.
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
