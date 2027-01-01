package ingester

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeIngesterFile(t *testing.T, home, rel, content string) {
	t.Helper()
	p := filepath.Join(home, ".mobius", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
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
	t.Fatalf("missing ingester %q in %+v", name, list)
	return Ingester{}
}

func TestEnsureSeededPermissionsAndIdempotency(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".mobius", "ingester")

	if err := EnsureSeeded(home); err != nil {
		t.Fatalf("EnsureSeeded first call: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat seeded dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %s to be a directory", dir)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("seeded dir perm = %o, want 0700", perm)
	}

	for _, name := range []string{"AGENTS.md", "setting.toml", "github.md", "clickup.md"} {
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("missing seeded file %s: %v", name, err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Fatalf("seeded file %s perm = %o, want 0600", name, perm)
		}
	}

	cfg, list, err := Load(home)
	if err != nil {
		t.Fatalf("Load after EnsureSeeded: %v", err)
	}
	if cfg.Harness != "claude" || cfg.Model != "sonnet" || cfg.Schedule != 15*time.Minute {
		t.Fatalf("unexpected seeded config: %+v", cfg)
	}
	if !cfg.SettingsOverridden || !cfg.AgentsOverridden {
		t.Fatalf("expected seeded files on disk to mark overrides: %+v", cfg)
	}
	if len(list) != 2 || list[0].Name != "github" || list[1].Name != "clickup" {
		t.Fatalf("unexpected seeded list order: %+v", list)
	}
	for _, in := range list {
		if in.Enabled || in.Err != nil {
			t.Fatalf("seeded ingester %s should be unchecked and valid: %+v", in.Name, in)
		}
	}

	// User edits setting.toml and intentionally deletes clickup.md.
	customSetting := "harness = \"codex\"\nmodel = \"gpt-5\"\nschedule = \"5m\"\n"
	if err := os.WriteFile(filepath.Join(dir, "setting.toml"), []byte(customSetting), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "clickup.md")); err != nil {
		t.Fatal(err)
	}

	// Second EnsureSeeded must be a no-op.
	if err := EnsureSeeded(home); err != nil {
		t.Fatalf("EnsureSeeded second call: %v", err)
	}
	gotSetting, err := os.ReadFile(filepath.Join(dir, "setting.toml"))
	if err != nil || string(gotSetting) != customSetting {
		t.Fatalf("EnsureSeeded overwrote user edit: %q (%v)", gotSetting, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "clickup.md")); !os.IsNotExist(err) {
		t.Fatalf("EnsureSeeded recreated deleted clickup.md (err=%v)", err)
	}
}

func TestLoadPureReadWhenAbsent(t *testing.T) {
	home := t.TempDir()
	cfg, list, err := Load(home)
	if err != nil {
		t.Fatalf("Load on empty home: %v", err)
	}
	if cfg.Harness != "claude" || cfg.Model != "sonnet" || cfg.Schedule != 15*time.Minute {
		t.Fatalf("unexpected default config: %+v", cfg)
	}
	if cfg.SettingsOverridden || cfg.AgentsOverridden {
		t.Fatalf("expected default flags false when dir absent: %+v", cfg)
	}
	if cfg.Dir != filepath.Join(home, ".mobius", "ingester") {
		t.Fatalf("unexpected Dir: %q", cfg.Dir)
	}
	if len(list) != 2 || list[0].Name != "github" || list[1].Name != "clickup" {
		t.Fatalf("unexpected default sources: %+v", list)
	}
	gh := list[0]
	if gh.Enabled || gh.File != "github.md" || !reflect.DeepEqual(gh.AllowedCommands, []string{"gh issue list", "gh issue view"}) || len(gh.MCPServers) != 0 || gh.Skill == "" || gh.SkillOverridden || gh.Err != nil {
		t.Fatalf("unexpected github default: %+v", gh)
	}
	cu := list[1]
	if cu.Enabled || cu.File != "clickup.md" || len(cu.AllowedCommands) != 0 || !reflect.DeepEqual(cu.MCPServers, []string{"clickup"}) || cu.Skill == "" || cu.SkillOverridden || cu.Err != nil {
		t.Fatalf("unexpected clickup default: %+v", cu)
	}
	// Pure read-only: directory must not be created.
	if _, err := os.Stat(cfg.Dir); !os.IsNotExist(err) {
		t.Fatalf("Load must not create %s (stat err=%v)", cfg.Dir, err)
	}
	// Grading rules still load from embedded defaults.
	grading, override, err := LoadGrading(home)
	if err != nil || override || !strings.Contains(grading, "Security; user-impacting issue with high severity that blocks a flow") {
		t.Fatalf("grading default: %q %v %v", grading, override, err)
	}
}

func TestSettingValidation(t *testing.T) {
	if !ValidHarness("claude") || !ValidHarness("codex") || !ValidHarness("agy") || ValidHarness("other") || ValidHarness("") {
		t.Fatal("ValidHarness returned unexpected result")
	}
	if !ValidModel("sonnet") || !ValidModel("gpt-5.4") || !ValidModel("models/gemini-2.5") || ValidModel("-flag") || ValidModel("") || ValidModel("bad model") {
		t.Fatal("ValidModel returned unexpected result")
	}
	if !ValidName("github") || !ValidName("a1-b2") || ValidName("BAD") || ValidName("../x") || ValidName("") {
		t.Fatal("ValidName returned unexpected result")
	}

	home := t.TempDir()
	// Partial setting.toml merges onto defaults.
	cfg, err := LoadSettingsBytes(home, []byte("harness = \"agy\"\n"), true)
	if err != nil {
		t.Fatalf("partial setting.toml: %v", err)
	}
	if cfg.Harness != "agy" || cfg.Model != "sonnet" || cfg.Schedule != 15*time.Minute || !cfg.SettingsOverridden {
		t.Fatalf("unexpected merged config: %+v", cfg)
	}

	badCases := []struct {
		name string
		toml string
	}{
		{"bad harness", "harness = \"unknown\"\n"},
		{"dash model", "model = \"-evil\"\n"},
		{"empty model", "model = \"\"\n"},
		{"short schedule", "schedule = \"59s\"\n"},
		{"bad schedule", "schedule = \"soon\"\n"},
		{"unknown key", "extra = true\n"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadSettingsBytes(home, []byte(tc.toml), true); err == nil {
				t.Fatalf("expected error for %s (%q)", tc.name, tc.toml)
			}
		})
	}
}

func TestAgentsParsingOrderFencesAndErrors(t *testing.T) {
	home := t.TempDir()
	agents := `# Mobius Ingesters

## Intro
- [x] [ignored-outside](ignored.md)

## Sources

<!-- comment allowed -->
- [X] [clickup](clickup.md) — ClickUp tasks
- [ ] [github](github.md)

` + "```markdown" + `
- [x] [fenced-backtick](bad.md)
- [broken bullet inside fence
` + "```" + `

~~~
- [x] [fenced-tilde](bad.md)
~~~

- [x] [linear](linear.md)

## Adding a Source
- [x] [ignored-after](after.md)
`
	writeIngesterFile(t, home, "ingester/AGENTS.md", agents)
	writeIngesterFile(t, home, "ingester/clickup.md", "---\nmcp_servers: [\"clickup\"]\n---\nClickUp body\n")
	writeIngesterFile(t, home, "ingester/github.md", "---\nallowed_commands:\n  - gh issue list\n---\nGitHub body\n")
	writeIngesterFile(t, home, "ingester/linear.md", "---\nallowed_commands: ['linear list']\nmcp_servers:\n  - linear # inline comment\nallowed_tools: [\"linear:list_issues\"]\n---\nLinear body\n")

	cfg, list, err := Load(home)
	if err != nil {
		t.Fatalf("Load valid AGENTS.md: %v", err)
	}
	if cfg.SettingsOverridden || !cfg.AgentsOverridden {
		t.Fatalf("unexpected override flags: %+v", cfg)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 sources, got %d: %+v", len(list), list)
	}
	wantNames := []string{"clickup", "github", "linear"}
	for i, want := range wantNames {
		if list[i].Name != want || list[i].Err != nil {
			t.Fatalf("slot %d = %+v, want %s with nil Err", i, list[i], want)
		}
	}
	if !list[0].Enabled || list[1].Enabled || !list[2].Enabled {
		t.Fatalf("unexpected enabled flags: %+v", list)
	}
	if !reflect.DeepEqual(list[2].AllowedCommands, []string{"linear list"}) || !reflect.DeepEqual(list[2].MCPServers, []string{"linear"}) || !reflect.DeepEqual(list[2].AllowedTools, []string{"linear:list_issues"}) {
		t.Fatalf("unexpected linear frontmatter: %+v", list[2])
	}

	badAgents := []struct {
		name    string
		content string
	}{
		{"malformed bullet", "## Sources\n- [x] github\n"},
		{"invalid checkbox char", "## Sources\n- [?] [github](github.md)\n"},
		{"invalid name", "## Sources\n- [x] [BAD_NAME](github.md)\n"},
		{"duplicate name", "## Sources\n- [x] [github](github.md)\n- [ ] [github](github2.md)\n"},
		{"parent traversal", "## Sources\n- [x] [github](../github.md)\n"},
		{"subdir path", "## Sources\n- [x] [github](sub/github.md)\n"},
		{"backslash path", "## Sources\n- [x] [github](sub\\github.md)\n"},
		{"agents self reference", "## Sources\n- [x] [meta](AGENTS.md)\n"},
		{"missing sources heading", "# No Sources Here\n"},
	}
	for _, tc := range badAgents {
		t.Run(tc.name, func(t *testing.T) {
			h := t.TempDir()
			writeIngesterFile(t, h, "ingester/AGENTS.md", tc.content)
			if _, _, err := Load(h); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestSkillFrontmatterAndIsolation(t *testing.T) {
	home := t.TempDir()
	writeIngesterFile(t, home, "ingester/AGENTS.md", strings.Join([]string{
		"## Sources",
		"- [x] [good-cli](good-cli.md)",
		"- [x] [good-mcp](good-mcp.md)",
		"- [x] [bad-key](bad-key.md)",
		"- [x] [unclosed](unclosed.md)",
		"- [x] [no-tools](no-tools.md)",
		"- [ ] [disabled-no-tools](disabled-no-tools.md)",
	}, "\n")+"\n")

	writeIngesterFile(t, home, "ingester/good-cli.md", "---\n# comment\nallowed_commands:\n  - \"gh issue list\"\n  - 'gh issue view' # trailing comment\n---\nFetch GitHub issues.\n")
	writeIngesterFile(t, home, "ingester/good-mcp.md", "---\nmcp_servers: [\"clickup\"]\nallowed_tools: []\n---\nFetch ClickUp tasks.\n")
	writeIngesterFile(t, home, "ingester/bad-key.md", "---\nallowed_commands: [\"gh issue list\"]\nunknown_field: [\"x\"]\n---\nBody\n")
	writeIngesterFile(t, home, "ingester/unclosed.md", "---\nallowed_commands:\n  - gh issue list\nBody without closing fence\n")
	writeIngesterFile(t, home, "ingester/no-tools.md", "---\nallowed_commands: []\nmcp_servers: []\n---\nEnabled with no tools.\n")
	writeIngesterFile(t, home, "ingester/disabled-no-tools.md", "---\nallowed_commands: []\n---\nDisabled with no tools is fine.\n")

	_, list, err := Load(home)
	if err != nil {
		t.Fatalf("Load should isolate per-skill errors: %v", err)
	}

	gcli := byName(t, list, "good-cli")
	if gcli.Err != nil || !reflect.DeepEqual(gcli.AllowedCommands, []string{"gh issue list", "gh issue view"}) || gcli.Skill != "Fetch GitHub issues." {
		t.Fatalf("good-cli: %+v", gcli)
	}
	gmcp := byName(t, list, "good-mcp")
	if gmcp.Err != nil || !reflect.DeepEqual(gmcp.MCPServers, []string{"clickup"}) || len(gmcp.AllowedCommands) != 0 {
		t.Fatalf("good-mcp: %+v", gmcp)
	}
	badKey := byName(t, list, "bad-key")
	if badKey.Err == nil || !strings.Contains(badKey.Err.Error(), "bad-key.md:3") {
		t.Fatalf("bad-key expected file:line error, got %v", badKey.Err)
	}
	unclosed := byName(t, list, "unclosed")
	if unclosed.Err == nil {
		t.Fatalf("unclosed expected error, got nil")
	}
	noTools := byName(t, list, "no-tools")
	if noTools.Err == nil || !strings.Contains(noTools.Err.Error(), "no-tools.md") {
		t.Fatalf("no-tools expected error mentioning file, got %v", noTools.Err)
	}
	disabledNoTools := byName(t, list, "disabled-no-tools")
	if disabledNoTools.Err != nil {
		t.Fatalf("disabled-no-tools should be valid when disabled, got %v", disabledNoTools.Err)
	}
}

func TestAgentsMultiLineHTMLComments(t *testing.T) {
	t.Run("standalone_commented_out_source", func(t *testing.T) {
		home := t.TempDir()
		agents := `# Mobius Ingesters

## Sources

<!--
- [x] [github](github.md)
-->
- [x] [clickup](clickup.md)
`
		writeIngesterFile(t, home, "ingester/AGENTS.md", agents)
		writeIngesterFile(t, home, "ingester/clickup.md", "---\nmcp_servers: [\"clickup\"]\n---\nClickUp\n")

		_, list, err := Load(home)
		if err != nil {
			t.Fatalf("Load with standalone multiline comment: %v", err)
		}
		if len(list) != 1 || list[0].Name != "clickup" || !list[0].Enabled {
			t.Fatalf("expected only clickup, got %+v", list)
		}
	})

	t.Run("commented_duplicate_alongside_active_source_and_trailing_after_close", func(t *testing.T) {
		home := t.TempDir()
		agents := `# Mobius Ingesters

## Sources

<!--
- [x] [github](github.md)
-->
- [x] [github](github.md)
<!--
ignored line
--> - [x] [linear](linear.md)

` + "```markdown" + `
<!-- unclosed comment inside fence must be ignored
` + "```" + `

- [ ] [clickup](clickup.md)
`
		writeIngesterFile(t, home, "ingester/AGENTS.md", agents)
		writeIngesterFile(t, home, "ingester/github.md", "---\nallowed_commands: [\"gh issue list\"]\n---\nGitHub\n")
		writeIngesterFile(t, home, "ingester/linear.md", "---\nmcp_servers: [\"linear\"]\n---\nLinear\n")
		writeIngesterFile(t, home, "ingester/clickup.md", "---\nmcp_servers: [\"clickup\"]\n---\nClickUp\n")

		_, list, err := Load(home)
		if err != nil {
			t.Fatalf("Load with multiline comments + active source: %v", err)
		}
		if len(list) != 3 {
			t.Fatalf("expected 3 sources, got %d: %+v", len(list), list)
		}
		want := []struct {
			name    string
			enabled bool
		}{
			{"github", true},
			{"linear", true},
			{"clickup", false},
		}
		for i, w := range want {
			if list[i].Name != w.name || list[i].Enabled != w.enabled {
				t.Fatalf("slot %d = %+v, want %+v", i, list[i], w)
			}
		}
	})
}
