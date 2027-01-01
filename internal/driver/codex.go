package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// CodexDriver executes headless OpenAI Codex CLI (`codex exec`) invocations.
type CodexDriver struct {
	runner *execRunner
}

func NewCodexDriver(opts DriverOptions) *CodexDriver {
	if strings.TrimSpace(opts.Binary) == "" {
		opts.Binary = "codex"
	}
	return &CodexDriver{
		runner: newExecRunner("codex", opts),
	}
}

func (d *CodexDriver) Name() string { return "codex" }

func (d *CodexDriver) Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error) {
	if spec.Restricted == nil {
		args := []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--json"}
		if model := strings.TrimSpace(spec.Model); model != "" {
			args = append(args, "-m", model)
		}
		if spec.Prompt != "" {
			args = append(args, spec.Prompt)
		}
		return d.runner.launch(ctx, spec, args, nil)
	}

	tmpDir, err := os.MkdirTemp("", "mobius-codex-")
	if err != nil {
		return nil, fmt.Errorf("create codex temp dir: %w", err)
	}
	outFile := filepath.Join(tmpDir, "last-message.txt")
	args := []string{
		"exec",
		"--sandbox", "read-only",
		"--disable", "shell_tool",
		"--disable", "unified_exec",
		"--disable", "browser_use",
		"--disable", "computer_use",
		"--disable", "apps",
		"-c", `approval_policy="never"`,
		"--skip-git-repo-check",
		"--ephemeral",
		"--ignore-user-config",
		"--no-subagents",
		"--web-search", "disabled",
		"--json",
	}
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "-m", model)
	}
	args = append(args, "-o", outFile)

	if schema := strings.TrimSpace(spec.Restricted.JSONSchema); schema != "" {
		schemaFile := filepath.Join(tmpDir, "schema.json")
		if err := os.WriteFile(schemaFile, []byte(schema), 0o600); err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("write codex output schema: %w", err)
		}
		args = append(args, "--output-schema", schemaFile)
	}
	for _, entry := range spec.Restricted.CodexConfig {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		args = append(args, "-c", entry)
	}

	if spec.Restricted.SystemPrompt != "" && spec.Stdin != "" {
		spec.Stdin = spec.Restricted.SystemPrompt + "\n\n" + spec.Stdin
	} else if spec.Stdin == "" && spec.Prompt != "" {
		spec.Stdin = spec.Prompt
	}

	h, err := d.runner.launch(ctx, spec, args, nil)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	return &codexRunHandle{
		inner:   h,
		tmpDir:  tmpDir,
		outFile: outFile,
	}, nil
}

func (d *CodexDriver) Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(spec.SessionID)
	}
	if sessionID == "" {
		return nil, errors.New("codex resume requires non-empty sessionID")
	}
	spec.SessionID = sessionID
	args := []string{"exec", "resume", sessionID}
	if spec.Prompt != "" {
		args = append(args, spec.Prompt)
	}
	return d.runner.launch(ctx, spec, args, nil)
}

func (d *CodexDriver) Cancel(ctx context.Context, sessionID string) error {
	return d.runner.cancel(ctx, sessionID)
}

func (d *CodexDriver) ProbeQuota(ctx context.Context) (domain.MagazineStatus, error) {
	return d.runner.probeQuota(ctx)
}

type codexRunHandle struct {
	inner   RunHandle
	tmpDir  string
	outFile string
}

func (h *codexRunHandle) SessionID() string { return h.inner.SessionID() }

func (h *codexRunHandle) Cancel() error { return h.inner.Cancel() }

func (h *codexRunHandle) Wait(ctx context.Context) RunResult {
	res := h.inner.Wait(ctx)
	if data, err := os.ReadFile(h.outFile); err == nil {
		res.ResultLine = strings.TrimSpace(string(data))
	}
	_ = os.RemoveAll(h.tmpDir)
	return res
}
