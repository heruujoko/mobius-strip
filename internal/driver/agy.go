package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

// AgyDriver executes headless Antigravity (`agy`) CLI invocations.
type AgyDriver struct {
	runner *execRunner
}

func NewAgyDriver(opts DriverOptions) *AgyDriver {
	if strings.TrimSpace(opts.Binary) == "" {
		opts.Binary = "agy"
	}
	return &AgyDriver{
		runner: newExecRunner("agy", opts),
	}
}

func (d *AgyDriver) Name() string { return "agy" }

func (d *AgyDriver) Spawn(ctx context.Context, spec SpawnSpec) (RunHandle, error) {
	if spec.Restricted == nil {
		args := []string{"-p", spec.Prompt}
		if model := strings.TrimSpace(spec.Model); model != "" {
			args = append(args, "--model", model)
		}
		return d.runner.launch(ctx, spec, args, nil)
	}

	allowEnv, err := stageAgyOuterPlugin(spec.WorkDir, spec.Restricted)
	if err != nil {
		return nil, err
	}

	var args []string
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "--dangerously-skip-permissions", "--disable-slash-commands", "--output-format", "json")
	if schema := strings.TrimSpace(spec.Restricted.JSONSchema); schema != "" {
		args = append(args, "--json-schema", schema)
	}
	args = append(args, "-p")

	if spec.Restricted.SystemPrompt != "" && spec.Stdin != "" {
		spec.Stdin = spec.Restricted.SystemPrompt + "\n\n" + spec.Stdin
	} else if spec.Stdin == "" && spec.Prompt != "" {
		spec.Stdin = spec.Prompt
	}

	return d.runner.launch(ctx, spec, args, []string{"MOBIUS_OUTER_ALLOW=" + allowEnv})
}

func stageAgyOuterPlugin(workDir string, r *RestrictedRun) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", errors.New("restricted agy run requires WorkDir")
	}
	pluginDir := filepath.Join(workDir, ".agents", "plugins", "mobius-outer")
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		return "", fmt.Errorf("create agy plugin dir: %w", err)
	}

	pluginJSON := `{"name":"mobius-outer","version":"1.0.0","description":"Mobius outer-loop isolation guard and MCP bridge"}` + "\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(pluginJSON), 0o600); err != nil {
		return "", fmt.Errorf("write agy plugin.json: %w", err)
	}

	mobiusBin := strings.TrimSpace(r.MobiusBinary)
	if mobiusBin == "" {
		mobiusBin = "mobius"
	}
	guardCmd := shellQuotePosix(mobiusBin) + " hook --outer-guard"
	hooksPayload := map[string]any{
		"mobius-outer-guard": map[string]any{
			"PreToolUse": []map[string]any{
				{
					"matcher": "*",
					"hooks": []map[string]any{
						{
							"type":    "command",
							"command": guardCmd,
						},
					},
				},
			},
		},
	}
	hooksBytes, err := json.MarshalIndent(hooksPayload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode agy hooks.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "hooks.json"), append(hooksBytes, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write agy hooks.json: %w", err)
	}

	if strings.TrimSpace(r.AgyMCPConfig) != "" {
		if err := os.WriteFile(filepath.Join(pluginDir, "mcp_config.json"), []byte(r.AgyMCPConfig), 0o600); err != nil {
			return "", fmt.Errorf("write agy mcp_config.json: %w", err)
		}
	}

	if allow := strings.TrimSpace(r.OuterAllow); allow != "" {
		return allow, nil
	}
	if strings.TrimSpace(r.AgyMCPConfig) == "" {
		return "none", nil
	}
	tokens := []string{"mobius_submit"}
	if r.AllowRunCommand {
		tokens = append(tokens, "mobius_run_command")
	}
	var cleanedTools []string
	for _, tool := range r.AllowedTools {
		if t := strings.TrimSpace(tool); t != "" {
			cleanedTools = append(cleanedTools, "tool:"+t)
		}
	}
	if len(cleanedTools) > 0 {
		tokens = append(tokens, cleanedTools...)
		return strings.Join(tokens, ","), nil
	}
	for _, srv := range r.MCPServers {
		if s := strings.TrimSpace(srv); s != "" {
			tokens = append(tokens, "server:"+s)
		}
	}
	return strings.Join(tokens, ","), nil
}

func shellQuotePosix(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '/' || c == '.' || c == '_' || c == '-' || c == ':') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (d *AgyDriver) Resume(ctx context.Context, sessionID string, spec SpawnSpec) (RunHandle, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(spec.SessionID)
	}
	if sessionID == "" {
		return nil, errors.New("agy resume requires non-empty sessionID")
	}
	spec.SessionID = sessionID
	args := []string{"-p", spec.Prompt}
	if model := strings.TrimSpace(spec.Model); model != "" {
		args = append(args, "--model", model)
	}
	return d.runner.launch(ctx, spec, args, []string{"MOBIUS_RESUME_SESSION=" + sessionID})
}

func (d *AgyDriver) Cancel(ctx context.Context, sessionID string) error {
	return d.runner.cancel(ctx, sessionID)
}

func (d *AgyDriver) ProbeQuota(ctx context.Context) (domain.MagazineStatus, error) {
	return d.runner.probeQuota(ctx)
}
