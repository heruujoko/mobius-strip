// Package ingester loads built-in and user-supplied ingester instructions.
package ingester

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/defaults"
	"github.com/pelletier/go-toml/v2"
)

type Ingester struct {
	Name                                string
	Enabled                             bool
	Schedule                            time.Duration
	Model                               string
	AllowedCommands                     []string
	Settings                            map[string]any
	Skill                               string
	SkillOverridden, SettingsOverridden bool
	Err                                 error
}

// SettingsFile is the decoded contents of an ingester.toml merged onto built-in
// defaults, without semantic validation.
type SettingsFile struct {
	Enabled         bool           `toml:"enabled"`
	Schedule        string         `toml:"schedule"`
	Model           string         `toml:"model"`
	AllowedCommands []string       `toml:"allowed_commands"`
	Settings        map[string]any `toml:"settings"`
}

// DecodeBytes decodes built-in defaults and optional ingester.toml bytes
// without running semantic validation. It rejects invalid names, unknown keys
// and malformed TOML.
func DecodeBytes(name string, data []byte, hasConfig bool) (SettingsFile, error) {
	if !validName.MatchString(name) {
		return SettingsFile{}, fmt.Errorf("invalid ingester name %q", name)
	}
	var cfg SettingsFile
	builtin := "ingesters/" + name + "/"
	if b, err := defaults.Files.ReadFile(builtin + "ingester.toml"); err == nil {
		if err := decode(b, &cfg); err != nil {
			return SettingsFile{}, fmt.Errorf("decode built-in settings for %s: %w", name, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return SettingsFile{}, fmt.Errorf("read built-in settings for %s: %w", name, err)
	}
	if hasConfig {
		if err := decode(data, &cfg); err != nil {
			return SettingsFile{}, err
		}
	}
	return cfg, nil
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidName reports whether name is a safe ingester name.
func ValidName(name string) bool { return validName.MatchString(name) }

// Load reads defaults and overrides from home/.mobius. Individual errors stay on the ingester.
func Load(home string) ([]Ingester, error) {
	root := filepath.Join(home, ".mobius", "ingesters")
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read ingester directory %s: %w", root, err)
	}
	names := map[string]bool{}
	builtins, err := fs.ReadDir(defaults.Files, "ingesters")
	if err != nil {
		return nil, fmt.Errorf("read built-in ingesters: %w", err)
	}
	for _, e := range builtins {
		if e.IsDir() {
			names[e.Name()] = true
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			names[e.Name()] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	result := make([]Ingester, 0, len(sorted))
	for _, name := range sorted {
		result = append(result, loadOne(root, name))
	}
	return result, nil
}

// LoadBytes parses and validates an ingester using candidate ingester.toml bytes
// instead of reading the file from disk. When hasConfig is false, only built-in
// defaults are used.
func LoadBytes(home, name string, data []byte, hasConfig bool) Ingester {
	return loadOneData(filepath.Join(home, ".mobius", "ingesters"), name, data, hasConfig)
}

func loadOne(root, name string) Ingester {
	if !validName.MatchString(name) {
		dir := filepath.Join(root, name)
		return Ingester{Name: name, Err: fmt.Errorf("invalid ingester name %q; rename %s using lowercase letters, digits and hyphens", name, dir)}
	}
	configPath := filepath.Join(root, name, "ingester.toml")
	data, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Ingester{Name: name, Err: fmt.Errorf("read %s: %w", configPath, err)}
	}
	return loadOneData(root, name, data, err == nil)
}

func loadOneData(root, name string, configData []byte, hasConfig bool) Ingester {
	out := Ingester{Name: name}
	dir := filepath.Join(root, name)
	if !validName.MatchString(name) {
		out.Err = fmt.Errorf("invalid ingester name %q; rename %s using lowercase letters, digits and hyphens", name, dir)
		return out
	}
	builtin := "ingesters/" + name + "/"
	configPath := filepath.Join(dir, "ingester.toml")
	cfg, err := DecodeBytes(name, configData, hasConfig)
	if err != nil {
		out.Err = fmt.Errorf("invalid settings in %s; correct the TOML: %w", configPath, err)
		return out
	}
	if hasConfig {
		out.SettingsOverridden = true
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err == nil {
		out.SkillOverridden = true
	} else if errors.Is(err, fs.ErrNotExist) {
		data, err = defaults.Files.ReadFile(builtin + "SKILL.md")
	}
	if err != nil {
		out.Err = fmt.Errorf("read ingester instructions; create or fix %s: %w", skillPath, err)
		return out
	}
	out.Skill = string(data)
	out.Enabled = cfg.Enabled
	out.Model = cfg.Model
	out.AllowedCommands = cfg.AllowedCommands
	out.Settings = cfg.Settings
	out.Schedule, err = time.ParseDuration(cfg.Schedule)
	if err != nil || out.Schedule < time.Minute {
		out.Err = fmt.Errorf("invalid schedule; set schedule to at least 1m in %s", configPath)
		return out
	}
	if out.Enabled {
		usable := false
		for _, command := range out.AllowedCommands {
			if strings.TrimSpace(command) != "" {
				usable = true
				break
			}
		}
		if !usable {
			out.Err = fmt.Errorf("enabled ingester needs an allowed command; edit %s", configPath)
			return out
		}
	}
	out.Err = validateGitHubIssues(name, cfg, configPath)
	return out
}

func decode(data []byte, cfg *SettingsFile) error {
	dec := toml.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(cfg)
}

// validateGitHubIssues is the only source-specific validation.
func validateGitHubIssues(name string, cfg SettingsFile, path string) error {
	if name != "github-issues" || !cfg.Enabled {
		return nil
	}
	repos, ok := cfg.Settings["repos"].([]any)
	if !ok || len(repos) == 0 {
		return fmt.Errorf("github-issues needs at least one repository; edit [settings].repos in %s", path)
	}
	for _, repo := range repos {
		s, ok := repo.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("github-issues repositories must be nonempty strings; edit [settings].repos in %s", path)
		}
	}
	return nil
}

// LoadGrading returns the built-in grading rules or the complete user override.
func LoadGrading(home string) (string, bool, error) {
	path := filepath.Join(home, ".mobius", "grading.md")
	data, err := os.ReadFile(path)
	if err == nil {
		return string(data), true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("read grading rules %s: %w", path, err)
	}
	data, err = defaults.Files.ReadFile("grading.md")
	if err != nil {
		return "", false, fmt.Errorf("read built-in grading rules: %w", err)
	}
	return string(data), false, nil
}
