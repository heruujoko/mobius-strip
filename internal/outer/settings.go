package outer

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/ingester"
)

type SettingsView struct {
	ConfigDir string               `json:"config_dir"`
	General   GeneralSettings      `json:"general"`
	Ingester  SharedIngesterConfig `json:"ingester"`
	Ingesters []IngesterSettings   `json:"ingesters"`
	Grading   GradingSettings      `json:"grading"`
}

type GeneralSettings struct {
	AutoSignalInner bool   `json:"auto_signal_inner"`
	GradingModel    string `json:"grading_model"`
	HTTPAddr        string `json:"http_addr"`
	DBPath          string `json:"db_path"`
	APITokenSet     bool   `json:"api_token_set"`
}

type SharedIngesterConfig struct {
	Dir            string `json:"dir"`
	Harness        string `json:"harness"`
	Model          string `json:"model"`
	Schedule       string `json:"schedule"`
	SettingsSource string `json:"settings_source"`
	AgentsSource   string `json:"agents_source"`
}

type IngesterSettings struct {
	Name            string   `json:"name"`
	File            string   `json:"file"`
	Enabled         bool     `json:"enabled"`
	AllowedCommands []string `json:"allowed_commands"`
	MCPServers      []string `json:"mcp_servers"`
	AllowedTools    []string `json:"allowed_tools"`
	Skill           string   `json:"skill"`
	SkillSource     string   `json:"skill_source"`
	Error           string   `json:"error"`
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

func nonNilSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}

func (s *Service) Settings() (SettingsView, error) {
	ingCfg, list, cfg, err := s.loadBasic()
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
	dir := ingCfg.Dir
	if dir == "" {
		dir = ingester.Dir(s.opts.Home)
	}
	v := SettingsView{
		ConfigDir: filepath.Join(s.opts.Home, ".mobius"),
		General: GeneralSettings{
			AutoSignalInner: cfg.Outer.AutoSignalInner,
			GradingModel:    cfg.Outer.GradingModel,
			HTTPAddr:        addr,
			DBPath:          db,
			APITokenSet:     s.opts.APITokenSet || cfg.Daemon.APIToken != "",
		},
		Ingester: SharedIngesterConfig{
			Dir:            dir,
			Harness:        ingCfg.Harness,
			Model:          ingCfg.Model,
			Schedule:       ingCfg.Schedule.String(),
			SettingsSource: source(ingCfg.SettingsOverridden),
			AgentsSource:   source(ingCfg.AgentsOverridden),
		},
		Ingesters: make([]IngesterSettings, 0, len(list)),
		Grading:   GradingSettings{Text: rules, Source: source(overridden)},
	}
	for _, in := range list {
		v.Ingesters = append(v.Ingesters, IngesterSettings{
			Name:            in.Name,
			File:            in.File,
			Enabled:         in.Enabled,
			AllowedCommands: nonNilSlice(in.AllowedCommands),
			MCPServers:      nonNilSlice(in.MCPServers),
			AllowedTools:    nonNilSlice(in.AllowedTools),
			Skill:           in.Skill,
			SkillSource:     source(in.SkillOverridden),
			Error:           cleanError(in.Err),
		})
	}
	return v, nil
}

func validateFetchOnce(in ingester.Ingester) error {
	if in.Err != nil {
		return in.Err
	}
	if !in.HasUsableTools() {
		return fmt.Errorf("ingester %q needs at least one allowed_commands or mcp_servers entry; edit %s", in.Name, in.File)
	}
	return nil
}

func (s *Service) FetchOnce(ctx context.Context, name string) ([]domain.SignalIn, error) {
	if ctx == nil || s.opts.Store == nil {
		return nil, errors.New("store and context required; configure the service")
	}
	ingCfg, list, _, err := s.loadBasic()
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
	if s.active == name || s.queued[name] {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	run, err := s.reserveLocked(ctx, name, "fetch", ingCfg.Harness, ingCfg.Model)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.active = name
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.active = ""; s.mu.Unlock() }()

	found, cost, runErr := s.fetch(ctx, ingCfg, *in, run)
	if ctx.Err() != nil {
		runErr = safeAgentError(ctx, ingCfg.Harness, runErr)
	}
	s.finish(run, ingCfg.Harness, ingCfg.Model, found, cost, runErr)
	if runErr != nil {
		return nil, runErr
	}
	return s.opts.Store.ListProblems(ctx, name)
}
