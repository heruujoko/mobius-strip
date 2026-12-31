package ingester

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, home, path, content string) {
	t.Helper()
	p := filepath.Join(home, ".mobius", path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
func byName(t *testing.T, list []Ingester, name string) Ingester {
	t.Helper()
	for _, v := range list {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("missing %s", name)
	return Ingester{}
}
func TestDefaultsAndOverrides(t *testing.T) {
	home := t.TempDir()
	list, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	g := byName(t, list, "github-issues")
	if g.Err != nil || g.Enabled || g.Schedule != 15*time.Minute || g.Model != "sonnet" || len(g.AllowedCommands) != 2 || g.Skill == "" || g.SkillOverridden || g.SettingsOverridden {
		t.Fatalf("defaults: %+v", g)
	}
	grading, override, err := LoadGrading(home)
	if err != nil || override || !strings.Contains(grading, "Security; user-impacting issue with high severity that blocks a flow") {
		t.Fatalf("grading: %q %v %v", grading, override, err)
	}
	writeFile(t, home, "ingesters/github-issues/ingester.toml", "enabled = true\n[settings]\nrepos = ['owner/repo']\n")
	writeFile(t, home, "ingesters/github-issues/SKILL.md", "custom skill")
	writeFile(t, home, "grading.md", "custom grading")
	list, err = Load(home)
	if err != nil {
		t.Fatal(err)
	}
	g = byName(t, list, "github-issues")
	if g.Err != nil || !g.Enabled || g.Schedule != 15*time.Minute || g.Model != "sonnet" || len(g.AllowedCommands) != 2 || g.Skill != "custom skill" || !g.SkillOverridden || !g.SettingsOverridden {
		t.Fatalf("override: %+v", g)
	}
	grading, override, err = LoadGrading(home)
	if err != nil || !override || grading != "custom grading" {
		t.Fatalf("grading override: %q %v %v", grading, override, err)
	}
}
func TestNewAndBrokenSources(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "ingesters/new-source/SKILL.md", "new skill")
	writeFile(t, home, "ingesters/new-source/ingester.toml", "enabled = true\nschedule = '1m'\nmodel = 'test'\nallowed_commands = ['test list']\n[settings]\nfoo = 'bar'\n")
	writeFile(t, home, "ingesters/broken/ingester.toml", "schedule = '20s'\n")
	list, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	n := byName(t, list, "new-source")
	if n.Err != nil || n.Skill != "new skill" || n.Settings["foo"] != "bar" {
		t.Fatalf("new: %+v", n)
	}
	if byName(t, list, "broken").Err == nil || byName(t, list, "github-issues").Err != nil {
		t.Fatalf("failure isolation: %+v", list)
	}
}
func TestInvalidIngesters(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		skill        bool
	}{{"BAD", "schedule='1m'", true}, {"short", "schedule='59s'", true}, {"bad-key", "schedule='1m'\nunknown=true", true}, {"no-skill", "schedule='1m'", false}, {"no-command", "enabled=true\nschedule='1m'", true}, {"github-issues", "enabled=true", false}} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, home, "ingesters/"+tc.name+"/ingester.toml", tc.config)
			if tc.skill {
				writeFile(t, home, "ingesters/"+tc.name+"/SKILL.md", "skill")
			}
			list, err := Load(home)
			if err != nil {
				t.Fatal(err)
			}
			got := byName(t, list, tc.name)
			if got.Err == nil {
				t.Fatalf("expected error: %+v", got)
			}
			if tc.name == "github-issues" && !strings.Contains(got.Err.Error(), "ingester.toml") {
				t.Fatalf("missing file hint: %v", got.Err)
			}
		})
	}
}

func TestLoadBytesAndValidName(t *testing.T) {
	if !ValidName("github-issues") || !ValidName("a1-b2") || ValidName("BAD") || ValidName("../x") || ValidName("") {
		t.Fatal("ValidName returned unexpected result")
	}
	home := t.TempDir()
	// Candidate bytes are checked without writing ingester.toml.
	cfgPath := filepath.Join(home, ".mobius", "ingesters", "github-issues", "ingester.toml")
	got := LoadBytes(home, "github-issues", nil, false)
	if got.Err != nil || got.Enabled || got.SettingsOverridden || got.Schedule != 15*time.Minute {
		t.Fatalf("defaults via LoadBytes: %+v", got)
	}
	got = LoadBytes(home, "github-issues", []byte("enabled = true\n"), true)
	if got.Err == nil || !strings.Contains(got.Err.Error(), "repository") {
		t.Fatalf("expected repo error, got %+v", got)
	}
	got = LoadBytes(home, "github-issues", []byte("enabled = true\n[settings]\nrepos = [\"owner/repo\"]\n"), true)
	if got.Err != nil || !got.Enabled || !got.SettingsOverridden {
		t.Fatalf("valid candidate via LoadBytes: %+v", got)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("LoadBytes must not write %s (stat err=%v)", cfgPath, err)
	}
	got = LoadBytes(home, "unknown-source", []byte("schedule = \"5m\"\n"), true)
	if got.Err == nil {
		t.Fatal("expected error for unknown source without SKILL.md")
	}
}
