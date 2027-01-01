package outer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func harnessDisplayName(harness string) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "codex":
		return "Codex"
	case "agy":
		return "Agy"
	default:
		return "Claude"
	}
}

func safeAgentError(ctx context.Context, harness string, err error) error {
	if ctx.Err() != nil {
		return errors.New("stopped before it finished; it will run again on schedule")
	}
	var safe safeError
	if errors.As(err, &safe) {
		return safe
	}
	var limited rateLimitError
	if errors.As(err, &limited) {
		return limited
	}
	if err != nil {
		return fmt.Errorf("agent run failed; check %s and retry", harnessDisplayName(harness))
	}
	return nil
}

func (s *Service) fetch(ctx context.Context, ingCfg ingester.Config, in ingester.Ingester, run domain.OuterRun) (int, float64, error) {
	harness := ingCfg.Harness
	if harness == "" {
		harness = "claude"
	}
	resolved, err := resolveUserMCP(s.opts.Home, harness, in.MCPServers, s.opts.MobiusBinary, run.ID, s.opts.SocketPath)
	if err != nil {
		return 0, 0, safeAgentError(ctx, harness, err)
	}

	dir, err := os.MkdirTemp("", "mobius-outer-")
	if err != nil {
		return 0, 0, errors.New("cannot create temporary folder; check disk permissions")
	}
	defer os.RemoveAll(dir)

	problems, err := s.opts.Store.ListProblems(ctx, in.Name)
	if err != nil {
		return 0, 0, errors.New("cannot load known problems; check the store")
	}
	known := make([]map[string]string, 0, len(problems))
	for _, p := range problems {
		known = append(known, map[string]string{"source_ref": p.SourceRef, "revision": p.Revision})
	}
	data, err := json.Marshal(map[string]any{"known_problems": known})
	if err != nil {
		return 0, 0, errors.New("cannot encode known problems; check the store")
	}

	if err = s.runs.Begin(ctx, ActiveRun{ID: run.ID, Ingester: in.Name, AllowedCommands: in.AllowedCommands, WorkDir: dir}); err != nil {
		return 0, 0, errors.New("cannot activate fetch tools; retry the run")
	}

	hasCommands := false
	for _, cmd := range in.AllowedCommands {
		if strings.TrimSpace(cmd) != "" {
			hasCommands = true
			break
		}
	}
	var allowedTools []string
	if harness == "agy" {
		allowedTools = in.AllowedTools
	} else {
		allowedTools = buildClaudeAllowedTools(hasCommands, in.MCPServers, in.AllowedTools)
	}

	extraEnv := []string{"MAX_MCP_OUTPUT_TOKENS=100000"}
	if len(resolved.CodexExtraEnv) > 0 {
		extraEnv = append(extraEnv, resolved.CodexExtraEnv...)
	}

	spec := driver.SpawnSpec{
		SessionID: run.ID,
		Harness:   harness,
		Model:     ingCfg.Model,
		WorkDir:   dir,
		Stdin:     fmt.Sprintf("Ingester instructions:\n%s\n\nKnown problems (JSON):\n%s", in.Skill, data),
		ExtraEnv:  extraEnv,
		Restricted: &driver.RestrictedRun{
			SystemPrompt:    fetchSystem,
			MCPConfig:       resolved.ClaudeMCPConfig,
			AllowedTools:    allowedTools,
			MobiusBinary:    s.opts.MobiusBinary,
			AgyMCPConfig:    resolved.AgyMCPConfig,
			MCPServers:      in.MCPServers,
			AllowRunCommand: hasCommands,
			CodexConfig:     resolved.CodexConfig,
		},
	}

	result, runErr := s.agentFor(harness).Run(ctx, spec)
	totals := s.runs.End(run.ID)
	if err = safeAgentError(ctx, harness, runErr); err != nil {
		return totals.New + totals.Changed, result.CostUSD, err
	}
	if result.IsError {
		return totals.New + totals.Changed, result.CostUSD, fmt.Errorf("%s reported an error; retry the run", harnessDisplayName(harness))
	}
	if totals.CommandsOK+totals.CommandsFailed == 0 && totals.SubmitCalls == 0 && totals.New+totals.Changed+totals.Unchanged+totals.Closed+totals.Rejected == 0 {
		return 0, result.CostUSD, fmt.Errorf("%s did not use the fetch tools; check that mobius can start its MCP server", harnessDisplayName(harness))
	}
	if totals.CommandsFailed > 0 && totals.CommandsOK == 0 {
		return totals.New + totals.Changed, result.CostUSD, fmt.Errorf("every %s command failed; check that %s is installed and logged in", totals.FirstCommand, totals.FirstCommand)
	}
	if totals.CommandsFailed > 0 {
		s.setMessage(in.Name, fmt.Sprintf("%d of %d commands failed; some problems may be missing", totals.CommandsFailed, totals.CommandsOK+totals.CommandsFailed))
	}
	return totals.New + totals.Changed, result.CostUSD, nil
}

func buildClaudeAllowedTools(hasCommands bool, mcpServers, extraTools []string) []string {
	var tools []string
	if hasCommands {
		tools = append(tools, "mcp__mobius__mobius_run_command")
	}
	tools = append(tools, "mcp__mobius__mobius_submit")
	var cleanedExtra []string
	for _, tool := range extraTools {
		if t := strings.TrimSpace(tool); t != "" {
			cleanedExtra = append(cleanedExtra, t)
		}
	}
	if len(cleanedExtra) > 0 {
		return append(tools, cleanedExtra...)
	}
	for _, srv := range mcpServers {
		if s := strings.TrimSpace(srv); s != "" {
			tools = append(tools, "mcp__"+s+"__*")
		}
	}
	return tools
}
