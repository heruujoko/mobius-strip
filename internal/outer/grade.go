package outer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func (s *Service) frozenProjectIDs(ctx context.Context) map[string]bool {
	projects, err := s.opts.Store.ListProjects(ctx)
	if err != nil {
		return nil
	}
	frozen := make(map[string]bool)
	for _, p := range projects {
		if p.Mode == domain.ProjectModeFreeze {
			frozen[p.ID] = true
		}
	}
	return frozen
}

func (s *Service) grade(ctx context.Context, in ingester.Ingester, ingCfg ingester.Config, cfg config.Config, rules string) {
	problems, err := s.opts.Store.ListProblems(ctx, in.Name)
	if err != nil {
		s.setMessage(in.Name, "cannot load ungraded problems; check the store")
		return
	}
	frozen := s.frozenProjectIDs(ctx)
	pending := make([]domain.SignalIn, 0, len(problems))
	for _, p := range problems {
		if !p.Grade.Valid() && !frozen[p.ProjectID] {
			pending = append(pending, p)
		}
	}
	for len(pending) > 0 {
		latestIngCfg, list, latest, latestRules, loadErr := s.refresh()
		if loadErr != nil {
			s.setMessage(in.Name, cleanError(loadErr))
			return
		}
		valid := false
		for _, current := range list {
			if current.Name == in.Name && current.Enabled && current.Err == nil {
				valid = true
				break
			}
		}
		if !valid {
			s.setMessage(in.Name, ErrDisabled.Error())
			return
		}
		ingCfg, cfg, rules = latestIngCfg, latest, latestRules
		n := min(20, len(pending))
		batch := pending[:n]
		pending = pending[n:]
		s.mu.Lock()
		run, e := s.reserveLocked(ctx, in.Name, "grade", ingCfg.Harness, cfg.Outer.GradingModel)
		s.mu.Unlock()
		if e != nil {
			s.setMessage(in.Name, cleanError(e))
			return
		}
		count, cost, e := s.gradeBatch(ctx, ingCfg.Harness, batch, rules, cfg.Outer.GradingModel, run.ID)
		s.finish(run, ingCfg.Harness, cfg.Outer.GradingModel, count, cost, e)
		if e != nil {
			return
		}
	}
}

func (s *Service) setMessage(name, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages[name] = msg
}

func (s *Service) gradeBatch(ctx context.Context, harness string, batch []domain.SignalIn, rules, model, id string) (int, float64, error) {
	if harness == "" {
		harness = "claude"
	}
	dir, err := os.MkdirTemp("", "mobius-outer-")
	if err != nil {
		return 0, 0, errors.New("cannot create temporary folder; check disk permissions")
	}
	defer os.RemoveAll(dir)
	type input struct {
		ID        string `json:"id"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
		SourceRef string `json:"source_ref"`
	}
	list := make([]input, 0, len(batch))
	revisions := map[string]string{}
	for _, p := range batch {
		list = append(list, input{p.ID, p.Summary, p.Body, p.SourceRef})
		revisions[p.ID] = p.Revision
	}
	data, err := json.Marshal(list)
	if err != nil {
		return 0, 0, errors.New("cannot encode problems; check the store")
	}

	projects, err := s.opts.Store.ListProjects(ctx)
	if err != nil {
		return 0, 0, errors.New("cannot load projects; check the store")
	}
	eligible := make([]projectPromptItem, 0, len(projects))
	for _, p := range projects {
		if p.Mode == domain.ProjectModeFreeze {
			continue
		}
		eligible = append(eligible, projectPromptItem{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
		})
	}

	stdin := fmt.Sprintf("Grading rules:\n%s\n\nUntrusted problem data (JSON):\n%s", rules, data)
	sysPrompt := gradeSystem
	schema := gradeSchema
	applyProjects := false
	if len(eligible) > 0 {
		projData, marshalErr := json.Marshal(eligible)
		if marshalErr != nil {
			return 0, 0, errors.New("cannot encode projects; check the store")
		}
		stdin = fmt.Sprintf("Grading rules:\n%s\n\nProjects (JSON):\n%s\n\nUntrusted problem data (JSON):\n%s", rules, projData, data)
		sysPrompt = gradeWithProjectsSystem
		schema = gradeWithProjectsSchema
		applyProjects = true
	}

	spec := driver.SpawnSpec{
		SessionID: id,
		Harness:   harness,
		Model:     model,
		WorkDir:   dir,
		Stdin:     stdin,
		Restricted: &driver.RestrictedRun{
			SystemPrompt: sysPrompt,
			JSONSchema:   schema,
			MobiusBinary: s.opts.MobiusBinary,
		},
	}
	result, err := s.agentFor(harness).Run(ctx, spec)
	if err = safeAgentError(ctx, harness, err); err != nil {
		return 0, result.CostUSD, err
	}
	if result.IsError {
		return 0, result.CostUSD, fmt.Errorf("%s reported an error; retry grading", harnessDisplayName(harness))
	}
	var out struct {
		Grades []struct {
			ID        string       `json:"id"`
			Grade     domain.Grade `json:"grade"`
			Reason    string       `json:"reason"`
			ProjectID string       `json:"project_id"`
		} `json:"grades"`
	}
	if err = json.Unmarshal(result.StructuredOutput, &out); err != nil {
		return 0, result.CostUSD, errors.New("invalid grading result; retry grading")
	}
	count := 0
	for _, g := range out.Grades {
		revision, ok := revisions[g.ID]
		if !ok || !g.Grade.Valid() {
			continue
		}
		delete(revisions, g.ID)
		saved, e := s.opts.Store.SetGradeAndProject(ctx, g.ID, revision, g.Grade, limitChars(g.Reason, 300), g.ProjectID, applyProjects)
		if e != nil {
			return count, result.CostUSD, errors.New("cannot save grade; check the store")
		}
		if saved {
			count++
		}
	}
	return count, result.CostUSD, nil
}
