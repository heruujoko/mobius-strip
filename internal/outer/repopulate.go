package outer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func (s *Service) Repopulate(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		p, err := s.opts.Store.GetProject(context.Background(), projectID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrUnknown
		}
		if err != nil {
			return err
		}
		if p.Mode == domain.ProjectModeFreeze {
			return store.ErrProjectFrozen
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started || s.ctx.Err() != nil {
		return errors.New("outer service is stopped; start it first")
	}
	if s.repopulateRunning || s.repopulateQueued {
		return ErrBusy
	}
	if s.opts.Now().Before(s.reset) {
		return rateLimitError{reset: s.reset, harness: s.ingCfg.Harness}
	}
	s.queue = append(s.queue, workItem{kind: workRepopulate, name: projectID})
	s.repopulateQueued = true
	s.wg.Add(1)
	s.signalWorker()
	return nil
}

func (s *Service) runRepopulate(triggerProjectID string) (int, error) {
	if s.ctx.Err() != nil {
		return 0, s.ctx.Err()
	}
	started := s.opts.Now().UTC()
	ingCfg, _, cfg, err := s.loadBasic()
	if err != nil {
		return 0, err
	}
	harness := strings.TrimSpace(ingCfg.Harness)
	if harness == "" {
		harness = "claude"
	}
	model := cfg.Outer.GradingModel

	projects, err := s.opts.Store.ListProjects(s.ctx)
	if err != nil {
		return 0, errors.New("cannot load projects; check the store")
	}
	frozen := make(map[string]bool)
	eligibleProjects := make([]projectPromptItem, 0, len(projects))
	for _, p := range projects {
		if p.Mode == domain.ProjectModeFreeze {
			frozen[p.ID] = true
			continue
		}
		eligibleProjects = append(eligibleProjects, projectPromptItem{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
		})
	}

	problems, err := s.opts.Store.ListProblems(s.ctx, "")
	if err != nil {
		return 0, errors.New("cannot load cards; check the store")
	}
	eligibleCards := make([]domain.SignalIn, 0, len(problems))
	for _, p := range problems {
		if p.ProjectManual || frozen[p.ProjectID] {
			continue
		}
		eligibleCards = append(eligibleCards, p)
	}

	s.opts.Logger.Info("outer repopulate started",
		"harness", harness,
		"model", model,
		"trigger_project", triggerProjectID,
		"projects", len(eligibleProjects),
		"cards", len(eligibleCards),
	)

	if len(eligibleProjects) == 0 || len(eligibleCards) == 0 {
		s.opts.Logger.Info("outer repopulate finished",
			"harness", harness,
			"model", model,
			"moved", 0,
			"cost_usd", 0.0,
			"duration", s.opts.Now().UTC().Sub(started),
			"error", "",
		)
		return 0, nil
	}

	totalMoved := 0
	totalCost := 0.0
	for len(eligibleCards) > 0 {
		if s.ctx.Err() != nil {
			err = safeAgentError(s.ctx, harness, s.ctx.Err())
			s.opts.Logger.Info("outer repopulate finished",
				"harness", harness,
				"model", model,
				"moved", totalMoved,
				"cost_usd", totalCost,
				"duration", s.opts.Now().UTC().Sub(started),
				"error", cleanError(err),
			)
			return totalMoved, err
		}
		n := min(20, len(eligibleCards))
		batch := eligibleCards[:n]
		eligibleCards = eligibleCards[n:]
		moved, cost, batchErr := s.repopulateBatch(s.ctx, harness, model, eligibleProjects, batch)
		totalMoved += moved
		totalCost += cost
		if batchErr != nil {
			s.opts.Logger.Info("outer repopulate finished",
				"harness", harness,
				"model", model,
				"moved", totalMoved,
				"cost_usd", totalCost,
				"duration", s.opts.Now().UTC().Sub(started),
				"error", cleanError(batchErr),
			)
			return totalMoved, batchErr
		}
	}

	s.opts.Logger.Info("outer repopulate finished",
		"harness", harness,
		"model", model,
		"moved", totalMoved,
		"cost_usd", totalCost,
		"duration", s.opts.Now().UTC().Sub(started),
		"error", "",
	)
	return totalMoved, nil
}

func (s *Service) repopulateBatch(ctx context.Context, harness, model string, projects []projectPromptItem, batch []domain.SignalIn) (int, float64, error) {
	dir, err := os.MkdirTemp("", "mobius-outer-")
	if err != nil {
		return 0, 0, errors.New("cannot create temporary folder; check disk permissions")
	}
	defer os.RemoveAll(dir)

	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return 0, 0, errors.New("cannot create repopulate run ID; retry")
	}

	type input struct {
		ID        string `json:"id"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
		SourceRef string `json:"source_ref"`
	}
	list := make([]input, 0, len(batch))
	allowedIDs := make(map[string]bool, len(batch))
	for _, p := range batch {
		list = append(list, input{ID: p.ID, Summary: p.Summary, Body: p.Body, SourceRef: p.SourceRef})
		allowedIDs[p.ID] = true
	}

	projData, err := json.Marshal(projects)
	if err != nil {
		return 0, 0, errors.New("cannot encode projects; check the store")
	}
	cardData, err := json.Marshal(list)
	if err != nil {
		return 0, 0, errors.New("cannot encode problems; check the store")
	}

	spec := driver.SpawnSpec{
		SessionID: fmt.Sprintf("repop_%x", idBytes),
		Harness:   harness,
		Model:     model,
		WorkDir:   dir,
		Stdin:     fmt.Sprintf("Projects (JSON):\n%s\n\nUntrusted problem data (JSON):\n%s", projData, cardData),
		Restricted: &driver.RestrictedRun{
			SystemPrompt: repopulateSystem,
			JSONSchema:   repopulateSchema,
			MobiusBinary: s.opts.MobiusBinary,
		},
	}
	result, err := s.agentFor(harness).Run(ctx, spec)
	if err = safeAgentError(ctx, harness, err); err != nil {
		return 0, result.CostUSD, err
	}
	if result.IsError {
		return 0, result.CostUSD, fmt.Errorf("%s reported an error; retry repopulate", harnessDisplayName(harness))
	}

	var out struct {
		Assignments []struct {
			ID        string `json:"id"`
			ProjectID string `json:"project_id"`
		} `json:"assignments"`
	}
	if err = json.Unmarshal(result.StructuredOutput, &out); err != nil {
		return 0, result.CostUSD, errors.New("invalid repopulate result; retry repopulate")
	}

	assignments := make(map[string]string, len(out.Assignments))
	for _, a := range out.Assignments {
		if !allowedIDs[a.ID] {
			continue
		}
		assignments[a.ID] = strings.TrimSpace(a.ProjectID)
	}
	moved, err := s.opts.Store.ApplyRepopulateAssignments(ctx, assignments)
	if err != nil {
		return 0, result.CostUSD, errors.New("cannot save repopulate assignments; check the store")
	}
	return moved, result.CostUSD, nil
}
