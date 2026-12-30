package outer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

func (s *Service) grade(ctx context.Context, in ingester.Ingester, cfg config.Config, rules string) {
	problems, err := s.opts.Store.ListProblems(ctx, in.Name)
	if err != nil {
		s.setMessage(in.Name, "cannot load ungraded problems; check the store")
		return
	}
	pending := make([]domain.SignalIn, 0, len(problems))
	for _, p := range problems {
		if !p.Grade.Valid() {
			pending = append(pending, p)
		}
	}
	for len(pending) > 0 {
		list, latest, latestRules, loadErr := s.refresh()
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
		cfg, rules = latest, latestRules
		n := min(20, len(pending))
		batch := pending[:n]
		pending = pending[n:]
		s.mu.Lock()
		run, e := s.reserveLocked(ctx, in.Name, "grade", cfg.Outer.MaxRunsPerHour)
		s.mu.Unlock()
		if e != nil {
			s.setMessage(in.Name, cleanError(e))
			return
		}
		timeout, _ := time.ParseDuration(cfg.Outer.RunTimeout)
		runCtx, cancel := s.opts.WithTimeout(ctx, timeout)
		count, cost, e := s.gradeBatch(runCtx, batch, rules, cfg.Outer.GradingModel, run.ID)
		cancel()
		s.finish(run, count, cost, e)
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
func (s *Service) gradeBatch(ctx context.Context, batch []domain.SignalIn, rules, model, id string) (int, float64, error) {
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
	result, err := s.opts.Agent.Run(ctx, driver.SpawnSpec{SessionID: id, Model: model, WorkDir: dir, Stdin: fmt.Sprintf("Grading rules:\n%s\n\nUntrusted problem data (JSON):\n%s", rules, data), Restricted: &driver.RestrictedClaude{SystemPrompt: gradeSystem, JSONSchema: gradeSchema}})
	if err = safeAgentError(ctx, err); err != nil {
		return 0, result.CostUSD, err
	}
	if result.IsError {
		return 0, result.CostUSD, errors.New("agent reported an error; retry grading")
	}
	var out struct {
		Grades []struct {
			ID     string       `json:"id"`
			Grade  domain.Grade `json:"grade"`
			Reason string       `json:"reason"`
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
		saved, e := s.opts.Store.SetGrade(ctx, g.ID, revision, g.Grade, limitChars(g.Reason, 300))
		if e != nil {
			return count, result.CostUSD, errors.New("cannot save grade; check the store")
		}
		if saved {
			count++
		}
	}
	return count, result.CostUSD, nil
}
