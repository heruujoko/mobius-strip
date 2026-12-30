package outer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func safeAgentError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("run timed out; increase run_timeout or retry")
		}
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
		return errors.New("agent run failed; check Claude and retry")
	}
	return nil
}
func (s *Service) fetch(ctx context.Context, in ingester.Ingester, run domain.OuterRun) (int, float64, error) {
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
	data, err := json.Marshal(map[string]any{"settings": in.Settings, "known_problems": known})
	if err != nil {
		return 0, 0, errors.New("cannot encode ingester settings; fix the settings file")
	}
	mcp, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"mobius": map[string]any{"command": s.opts.MobiusBinary, "args": []string{"mcp", "--ingester-run", run.ID, "--socket", s.opts.SocketPath}}}})
	if err != nil {
		return 0, 0, errors.New("cannot configure fetch tools; check service settings")
	}
	if err = s.runs.Begin(ctx, ActiveRun{ID: run.ID, Ingester: in.Name, AllowedCommands: in.AllowedCommands, WorkDir: dir}); err != nil {
		return 0, 0, errors.New("cannot activate fetch tools; retry the run")
	}
	result, runErr := s.opts.Agent.Run(ctx, driver.SpawnSpec{SessionID: run.ID, Model: in.Model, WorkDir: dir, Stdin: fmt.Sprintf("Ingester instructions:\n%s\n\nSettings and known problems (JSON):\n%s", in.Skill, data), ExtraEnv: []string{"MAX_MCP_OUTPUT_TOKENS=100000"}, Restricted: &driver.RestrictedClaude{SystemPrompt: fetchSystem, MCPConfig: string(mcp), AllowedTools: []string{"mcp__mobius__mobius_run_command", "mcp__mobius__mobius_submit"}}})
	totals := s.runs.End(run.ID)
	if err = safeAgentError(ctx, runErr); err != nil {
		return totals.New + totals.Changed, result.CostUSD, err
	}
	if result.IsError {
		return totals.New + totals.Changed, result.CostUSD, errors.New("agent reported an error; retry the run")
	}
	if totals.CommandsOK+totals.CommandsFailed == 0 && totals.New+totals.Changed+totals.Unchanged+totals.Closed+totals.Rejected == 0 {
		return 0, result.CostUSD, errors.New("Claude did not use the fetch tools; check that mobius can start its MCP server")
	}
	if totals.CommandsFailed > 0 && totals.CommandsOK == 0 {
		return totals.New + totals.Changed, result.CostUSD, fmt.Errorf("every %s command failed; check that %s is installed and logged in", totals.FirstCommand, totals.FirstCommand)
	}
	if totals.CommandsFailed > 0 {
		s.setMessage(in.Name, fmt.Sprintf("%d of %d commands failed; some problems may be missing", totals.CommandsFailed, totals.CommandsOK+totals.CommandsFailed))
	}
	return totals.New + totals.Changed, result.CostUSD, nil
}
