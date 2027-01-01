package outer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolveUserMCP_Claude(t *testing.T) {
	home := t.TempDir()
	cfgJSON := `{
		"mcpServers": {
			"clickup": {
				"command": "npx",
				"args": ["-y", "@clickup/mcp"],
				"env": {"CLICKUP_TOKEN": "sk-super-secret-123"}
			},
			"disabled_srv": {
				"command": "npx",
				"disabled": true
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also test fallback/merge from ~/.claude/mcp.json.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "mcp.json"), []byte(`{"mcpServers":{"linear":{"url":"https://mcp.linear.app/sse"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := resolveUserMCP(home, "claude", []string{"clickup", "linear"}, "/usr/bin/mobius", "run_1", "/tmp/o.sock")
	if err != nil {
		t.Fatalf("resolve claude: %v", err)
	}
	var parsed struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(res.ClaudeMCPConfig), &parsed); err != nil {
		t.Fatalf("unmarshal claude mcp config: %v", err)
	}
	for _, want := range []string{"mobius", "clickup", "linear"} {
		if _, ok := parsed.Servers[want]; !ok {
			t.Fatalf("missing %q in claude mcp config: %s", want, res.ClaudeMCPConfig)
		}
	}

	// Missing server fails fast with safe error (never exposing secrets).
	_, err = resolveUserMCP(home, "claude", []string{"clickup", "missing"}, "/usr/bin/mobius", "run_1", "/tmp/o.sock")
	if err == nil || !strings.Contains(err.Error(), "missing") || strings.Contains(err.Error(), "sk-super-secret-123") {
		t.Fatalf("expected safe missing-server error, got: %v", err)
	}

	// Disabled server fails fast.
	_, err = resolveUserMCP(home, "claude", []string{"disabled_srv"}, "/usr/bin/mobius", "run_1", "/tmp/o.sock")
	if err == nil || !strings.Contains(err.Error(), "disabled_srv") {
		t.Fatalf("expected disabled-server error, got: %v", err)
	}
}

func TestResolveUserMCP_Codex(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	tomlCfg := `
[mcp_servers.clickup]
url = "https://mcp.clickup.com/mcp"
enabled = true

[mcp_servers.clickup.http_headers]
Authorization = "Bearer codex-secret-999"

[mcp_servers.off_srv]
command = "npx"
enabled = false
`
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(tomlCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := resolveUserMCP(home, "codex", []string{"clickup"}, "/usr/bin/mobius", "run_2", "/tmp/o.sock")
	if err != nil {
		t.Fatalf("resolve codex: %v", err)
	}
	wantSubstrings := []string{
		`mcp_servers.mobius.command="/usr/bin/mobius"`,
		`mcp_servers.mobius.args=["mcp", "--ingester-run", "run_2", "--socket", "/tmp/o.sock"]`,
		`mcp_servers.clickup.url="https://mcp.clickup.com/mcp"`,
		`mcp_servers.clickup.http_headers.Authorization="Bearer codex-secret-999"`,
	}
	for _, want := range wantSubstrings {
		if !slices.Contains(res.CodexConfig, want) {
			t.Fatalf("codex config missing %q in %v", want, res.CodexConfig)
		}
	}

	// Disabled server fails fast without leaking secrets.
	_, err = resolveUserMCP(home, "codex", []string{"off_srv"}, "/usr/bin/mobius", "run_2", "/tmp/o.sock")
	if err == nil || !strings.Contains(err.Error(), "off_srv") || strings.Contains(err.Error(), "codex-secret-999") {
		t.Fatalf("expected safe disabled codex server error, got: %v", err)
	}

	// Missing server fails fast.
	_, err = resolveUserMCP(home, "codex", []string{"absent"}, "/usr/bin/mobius", "run_2", "/tmp/o.sock")
	if err == nil || !strings.Contains(err.Error(), "absent") || strings.Contains(err.Error(), "codex-secret-999") {
		t.Fatalf("expected safe missing codex server error, got: %v", err)
	}
}

func TestResolveUserMCP_CodexRejectsUnsupportedArrayElement(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", codexHome)
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	tomlCfg := `
[mcp_servers.bad_arr]
url = "https://mcp.example.com/mcp"
extra = ["ok", { nested = "secret-val" }]
`
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(tomlCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := resolveUserMCP(home, "codex", []string{"bad_arr"}, "/usr/bin/mobius", "run_arr", "/tmp/o.sock")
	if err == nil {
		t.Fatal("expected error for codex MCP array containing unsupported nested table element, got nil")
	}
	if !strings.Contains(err.Error(), "bad_arr") || !strings.Contains(err.Error(), "unsupported configuration value") {
		t.Fatalf("unexpected error for unsupported array element: %v", err)
	}
	if strings.Contains(err.Error(), "secret-val") {
		t.Fatalf("error leaked secret value: %v", err)
	}
}

func TestBuildClaudeAllowedTools_Narrowing(t *testing.T) {
	// Without allowed_tools, emit mobius tools + server-wide wildcards.
	gotDefault := buildClaudeAllowedTools(true, []string{"clickup", "linear"}, nil)
	wantDefault := []string{"mcp__mobius__mobius_run_command", "mcp__mobius__mobius_submit", "mcp__clickup__*", "mcp__linear__*"}
	if !slices.Equal(gotDefault, wantDefault) {
		t.Fatalf("default allowed tools = %v, want %v", gotDefault, wantDefault)
	}

	// Whitespace-only allowed_tools still emits server-wide wildcards.
	gotBlank := buildClaudeAllowedTools(false, []string{"clickup"}, []string{"", "   "})
	wantBlank := []string{"mcp__mobius__mobius_submit", "mcp__clickup__*"}
	if !slices.Equal(gotBlank, wantBlank) {
		t.Fatalf("whitespace-only allowed tools = %v, want %v", gotBlank, wantBlank)
	}

	// Non-empty allowed_tools narrows access: omits server-wide wildcards while keeping mobius tools.
	gotNarrow := buildClaudeAllowedTools(false, []string{"clickup", "linear"}, []string{"mcp__clickup__get_tasks"})
	wantNarrow := []string{"mcp__mobius__mobius_submit", "mcp__clickup__get_tasks"}
	if !slices.Equal(gotNarrow, wantNarrow) {
		t.Fatalf("narrowed allowed tools = %v, want %v", gotNarrow, wantNarrow)
	}
	if slices.Contains(gotNarrow, "mcp__clickup__*") || slices.Contains(gotNarrow, "mcp__linear__*") {
		t.Fatalf("narrowed allowed tools must omit server-wide wildcards: %v", gotNarrow)
	}

	// Narrowed with commands keeps mobius_run_command + mobius_submit + narrowed tools only.
	gotNarrowCmd := buildClaudeAllowedTools(true, []string{"clickup"}, []string{" mcp__clickup__list_tasks ", ""})
	wantNarrowCmd := []string{"mcp__mobius__mobius_run_command", "mcp__mobius__mobius_submit", "mcp__clickup__list_tasks"}
	if !slices.Equal(gotNarrowCmd, wantNarrowCmd) {
		t.Fatalf("narrowed+cmd allowed tools = %v, want %v", gotNarrowCmd, wantNarrowCmd)
	}
}

func TestResolveUserMCP_Agy(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "mcp_config.json")

	// Empty 0-byte file must be treated cleanly as {}.
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveUserMCP(home, "agy", []string{"clickup"}, "/usr/bin/mobius", "run_3", "/tmp/o.sock"); err == nil || !strings.Contains(err.Error(), "clickup") {
		t.Fatalf("expected missing server error on 0-byte agy mcp_config.json, got: %v", err)
	}

	// Valid server passes and stages mobius MCP config.
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"clickup":{"serverUrl":"https://mcp.clickup.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := resolveUserMCP(home, "agy", []string{"clickup"}, "/usr/bin/mobius", "run_3", "/tmp/o.sock")
	if err != nil {
		t.Fatalf("resolve agy: %v", err)
	}
	if !strings.Contains(res.AgyMCPConfig, `"mobius"`) {
		t.Fatalf("expected mobius MCP config for agy, got: %s", res.AgyMCPConfig)
	}
}
