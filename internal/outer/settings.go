package outer

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

type SettingsView struct {
	ConfigDir string             `json:"config_dir"`
	General   GeneralSettings    `json:"general"`
	Ingesters []IngesterSettings `json:"ingesters"`
	Grading   GradingSettings    `json:"grading"`
}
type GeneralSettings struct {
	AutoSignalInner bool   `json:"auto_signal_inner"`
	RunTimeout      string `json:"run_timeout"`
	MaxRunsPerHour  int    `json:"max_runs_per_hour"`
	GradingModel    string `json:"grading_model"`
	HTTPAddr        string `json:"http_addr"`
	DBPath          string `json:"db_path"`
	APITokenSet     bool   `json:"api_token_set"`
}
type IngesterSettings struct {
	Name            string         `json:"name"`
	Enabled         bool           `json:"enabled"`
	Schedule        string         `json:"schedule"`
	Model           string         `json:"model"`
	AllowedCommands []string       `json:"allowed_commands"`
	Settings        map[string]any `json:"settings"`
	SettingsSource  string         `json:"settings_source"`
	Skill           string         `json:"skill"`
	SkillSource     string         `json:"skill_source"`
	Error           string         `json:"error"`
}
type GradingSettings struct {
	Text   string `json:"text"`
	Source string `json:"source"`
}

func source(overridden bool) string {
	if overridden {
		return "override"
	}
	return "default"
}
func (s *Service) Settings() (SettingsView, error) {
	list, cfg, err := s.loadBasic()
	if err != nil {
		return SettingsView{}, err
	}
	rules, overridden, err := s.opts.LoadGrading(s.opts.Home)
	if err != nil {
		return SettingsView{}, errors.New("cannot load grading rules; fix grading.md")
	}
	addr, db := s.opts.HTTPAddr, s.opts.DBPath
	if addr == "" {
		addr = cfg.Outer.HTTPAddr
	}
	if db == "" {
		db = cfg.Outer.DBPath
	}
	v := SettingsView{ConfigDir: filepath.Join(s.opts.Home, ".mobius"), General: GeneralSettings{cfg.Outer.AutoSignalInner, cfg.Outer.RunTimeout, cfg.Outer.MaxRunsPerHour, cfg.Outer.GradingModel, addr, db, s.opts.APITokenSet || cfg.Daemon.APIToken != ""}, Ingesters: []IngesterSettings{}, Grading: GradingSettings{rules, source(overridden)}}
	for _, in := range list {
		v.Ingesters = append(v.Ingesters, IngesterSettings{in.Name, in.Enabled, in.Schedule.String(), in.Model, in.AllowedCommands, in.Settings, source(in.SettingsOverridden), in.Skill, source(in.SkillOverridden), cleanError(in.Err)})
	}
	return v, nil
}

func validateFetchOnce(in ingester.Ingester) error {
	if in.Err != nil {
		return in.Err
	}
	usable := false
	for _, cmd := range in.AllowedCommands {
		if strings.TrimSpace(cmd) != "" {
			usable = true
			break
		}
	}
	if !usable {
		return errors.New("ingester needs an allowed command; edit ingester.toml")
	}
	if in.Name == "github-issues" {
		var repos []string
		switch v := in.Settings["repos"].(type) {
		case []string:
			repos = v
		case []any:
			for _, r := range v {
				s, ok := r.(string)
				if !ok {
					return errors.New("github-issues repositories must be nonempty strings; edit [settings].repos")
				}
				repos = append(repos, s)
			}
		}
		if len(repos) == 0 {
			return errors.New("github-issues needs at least one repository; edit [settings].repos")
		}
		for _, r := range repos {
			if strings.TrimSpace(r) == "" {
				return errors.New("github-issues repositories must be nonempty strings; edit [settings].repos")
			}
		}
	}
	return nil
}
func (s *Service) FetchOnce(ctx context.Context, name string) ([]domain.SignalIn, error) {
	if ctx == nil || s.opts.Store == nil {
		return nil, errors.New("store and context required; configure the service")
	}
	list, cfg, err := s.loadBasic()
	if err != nil {
		return nil, err
	}
	var in *ingester.Ingester
	for i := range list {
		if list[i].Name == name {
			in = &list[i]
			break
		}
	}
	if in == nil {
		return nil, ErrUnknown
	}
	if err = validateFetchOnce(*in); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDisabled, err)
	}
	s.mu.Lock()
	if s.busy[name] {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	run, err := s.reserveLocked(ctx, name, "fetch", cfg.Outer.MaxRunsPerHour)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.busy[name] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.busy, name); s.mu.Unlock() }()
	timeout, _ := time.ParseDuration(cfg.Outer.RunTimeout)
	runCtx, cancel := s.opts.WithTimeout(ctx, timeout)
	found, cost, runErr := s.fetch(runCtx, *in, run)
	if runCtx.Err() != nil {
		runErr = safeAgentError(runCtx, runErr)
	}
	cancel()
	s.finish(run, found, cost, runErr)
	if runErr != nil {
		return nil, runErr
	}
	return s.opts.Store.ListProblems(ctx, name)
}
