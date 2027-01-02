package outer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/heruujoko/mobius-strip/internal/domain"
)

const (
	maxProjectNameRunes = 80
	maxProjectDescRunes = 1000
)

var ErrInvalidInput = errors.New("invalid input")

type projectPromptItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func validateProjectName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: project name is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(name) > maxProjectNameRunes {
		return "", fmt.Errorf("%w: project name must be at most %d characters", ErrInvalidInput, maxProjectNameRunes)
	}
	return name, nil
}

func validateProjectDescription(raw string) (string, error) {
	if utf8.RuneCountInString(raw) > maxProjectDescRunes {
		return "", fmt.Errorf("%w: project description must be at most %d characters", ErrInvalidInput, maxProjectDescRunes)
	}
	return raw, nil
}

func (s *Service) ListProjects(ctx context.Context) ([]ProjectSummary, error) {
	projects, err := s.opts.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	problems, err := s.opts.Store.ListProblems(ctx, "")
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(projects))
	for _, p := range problems {
		if p.ProjectID != "" {
			counts[p.ProjectID]++
		}
	}
	out := make([]ProjectSummary, 0, len(projects))
	for _, p := range projects {
		out = append(out, ProjectSummary{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Mode:        p.Mode,
			CardCount:   counts[p.ID],
		})
	}
	return out, nil
}

func (s *Service) CreateProject(ctx context.Context, name, description string, mode domain.ProjectMode) (domain.Project, error) {
	cleanName, err := validateProjectName(name)
	if err != nil {
		return domain.Project{}, err
	}
	cleanDesc, err := validateProjectDescription(description)
	if err != nil {
		return domain.Project{}, err
	}
	if mode == "" {
		mode = domain.ProjectModeInherit
	}
	if !mode.Valid() {
		return domain.Project{}, fmt.Errorf("%w: invalid project mode; use inherit, ingest_only, or freeze", ErrInvalidInput)
	}
	return s.opts.Store.CreateProject(ctx, domain.Project{
		Name:        cleanName,
		Description: cleanDesc,
		Mode:        mode,
	})
}

func (s *Service) UpdateProject(ctx context.Context, id string, name, description *string, mode *domain.ProjectMode) (domain.Project, error) {
	if strings.TrimSpace(id) == "" {
		return domain.Project{}, fmt.Errorf("%w: project id is required", ErrInvalidInput)
	}
	if name == nil && description == nil && mode == nil {
		return domain.Project{}, fmt.Errorf("%w: provide name, description, or mode to update", ErrInvalidInput)
	}
	var cleanName *string
	if name != nil {
		v, err := validateProjectName(*name)
		if err != nil {
			return domain.Project{}, err
		}
		cleanName = &v
	}
	var cleanDesc *string
	if description != nil {
		v, err := validateProjectDescription(*description)
		if err != nil {
			return domain.Project{}, err
		}
		cleanDesc = &v
	}
	if mode != nil && !mode.Valid() {
		return domain.Project{}, fmt.Errorf("%w: invalid project mode; use inherit, ingest_only, or freeze", ErrInvalidInput)
	}
	return s.opts.Store.UpdateProject(ctx, id, cleanName, cleanDesc, mode)
}

func (s *Service) DeleteProject(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: project id is required", ErrInvalidInput)
	}
	return s.opts.Store.DeleteProject(ctx, id)
}

func (s *Service) AssignCardProject(ctx context.Context, cardID, projectID string) (domain.SignalIn, error) {
	if strings.TrimSpace(cardID) == "" {
		return domain.SignalIn{}, fmt.Errorf("%w: card id is required", ErrInvalidInput)
	}
	return s.opts.Store.AssignCardProject(ctx, cardID, strings.TrimSpace(projectID), true)
}

func (s *Service) EffectiveAutoSignalInner(ctx context.Context, projectID string) bool {
	if projectID != "" {
		p, err := s.opts.Store.GetProject(ctx, projectID)
		if err == nil {
			switch p.Mode {
			case domain.ProjectModeFreeze, domain.ProjectModeIngestOnly:
				return false
			}
		}
	}
	cfg, err := s.opts.LoadConfig()
	if err != nil {
		s.mu.Lock()
		cfg = s.cfg
		s.mu.Unlock()
	}
	return cfg.Outer.AutoSignalInner
}
