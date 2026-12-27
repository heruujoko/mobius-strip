package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 27, 10, 30, 0, 0, time.UTC)
}

func TestPatch_PreservesUnknownKeysBackupAndCollisionSuffix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	orig := `{"theme":"dark","nested":{"keep":true}}` + "\n"
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	res1, err := ApplyJSONPatch(path, 0o644, func(doc map[string]any) (bool, error) {
		doc["added"] = "first"
		return true, nil
	}, false, fixedNow)
	if err != nil {
		t.Fatalf("first patch: %v", err)
	}
	if !res1.Changed {
		t.Fatalf("expected Changed=true")
	}
	if res1.BackupPath == "" || !strings.HasSuffix(res1.BackupPath, ".bak.20261227-103000") {
		t.Fatalf("unexpected backup path: %q", res1.BackupPath)
	}
	bak1, err := os.ReadFile(res1.BackupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if string(bak1) != orig {
		t.Fatalf("backup mismatch: got %q want %q", string(bak1), orig)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected original mode 0600 preserved, got %o", fi.Mode().Perm())
	}

	// Second patch at the exact same timestamp should create .bak.20261227-103000-1
	res2, err := ApplyJSONPatch(path, 0o644, func(doc map[string]any) (bool, error) {
		doc["added"] = "second"
		return true, nil
	}, false, fixedNow)
	if err != nil {
		t.Fatalf("second patch: %v", err)
	}
	if !strings.HasSuffix(res2.BackupPath, ".bak.20261227-103000-1") {
		t.Fatalf("expected collision suffix -1, got %q", res2.BackupPath)
	}

	updated, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(updated, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" {
		t.Fatalf("lost unrelated key theme: %+v", doc)
	}
	if doc["added"] != "second" {
		t.Fatalf("expected added=second, got %+v", doc)
	}
}

func TestPatch_MalformedJSONFailsWithoutClobbering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.json")
	orig := `{"broken": [1, 2,`
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := ApplyJSONPatch(path, 0o644, func(doc map[string]any) (bool, error) {
		doc["x"] = 1
		return true, nil
	}, false, fixedNow)
	if err == nil {
		t.Fatalf("expected error on malformed JSON")
	}
	after, _ := os.ReadFile(path)
	if string(after) != orig {
		t.Fatalf("malformed file was modified! got %q", string(after))
	}
}

func TestWireAndUnwireClaude(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	initial := `{
  "theme": "monokai",
  "enabledPlugins": ["foo"],
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{"type": "command", "command": "echo keep-me", "timeout": 3}]
      }
    ]
  }
}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := newFakeRunner()
	runner.paths["claude"] = "/usr/local/bin/claude"
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok"}
	runner.results["claude mcp remove -s user mobius"] = fakeCmdResult{stdout: "ok"}

	// Dry run must NOT execute CLI or mutate files
	dryRes, err := WireClaude(context.Background(), home, "mobius", runner, true, fixedNow)
	if err != nil {
		t.Fatalf("dry-run WireClaude: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry-run should not run commands, ran: %v", runner.calls)
	}
	if len(dryRes) == 0 {
		t.Fatalf("expected dry-run patch plans")
	}
	rawAfterDry, _ := os.ReadFile(settingsPath)
	if string(rawAfterDry) != initial {
		t.Fatalf("dry-run modified settings.json")
	}

	// Real run
	res, err := WireClaude(context.Background(), home, "mobius", runner, false, fixedNow)
	if err != nil {
		t.Fatalf("WireClaude: %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "claude mcp add -s user mobius -- mobius mcp" {
		t.Fatalf("unexpected runner calls: %v", runner.calls)
	}
	var sawChanged bool
	for _, r := range res {
		if r.Path == settingsPath && r.Changed && r.BackupPath != "" {
			sawChanged = true
		}
	}
	if !sawChanged {
		t.Fatalf("expected settings.json Changed=true with backup, got %+v", res)
	}

	// Re-run is idempotent for hooks
	res2, err := WireClaude(context.Background(), home, "mobius", runner, false, fixedNow)
	if err != nil {
		t.Fatalf("second WireClaude: %v", err)
	}
	for _, r := range res2 {
		if r.Path == settingsPath && r.Changed {
			t.Fatalf("expected settings.json idempotent Changed=false on re-run, got %+v", r)
		}
	}

	// Verify unrelated keys preserved and mobius hooks added once
	afterRaw, _ := os.ReadFile(settingsPath)
	if !strings.Contains(string(afterRaw), `"echo keep-me"`) || !strings.Contains(string(afterRaw), `"monokai"`) || !strings.Contains(string(afterRaw), `"enabledPlugins"`) {
		t.Fatalf("unrelated keys lost:\n%s", string(afterRaw))
	}
	if strings.Count(string(afterRaw), "hook --harness claude --event pre") != 1 {
		t.Fatalf("expected exactly 1 claude pre hook:\n%s", string(afterRaw))
	}
	if strings.Count(string(afterRaw), "hook --harness claude --event post") != 1 {
		t.Fatalf("expected exactly 1 claude post hook:\n%s", string(afterRaw))
	}

	// Unwire removes ONLY mobius entries
	runner.calls = nil
	if _, err := UnwireClaude(context.Background(), home, runner, false, fixedNow); err != nil {
		t.Fatalf("UnwireClaude: %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "claude mcp remove -s user mobius" {
		t.Fatalf("unexpected unwire calls: %v", runner.calls)
	}
	unwiredRaw, _ := os.ReadFile(settingsPath)
	if strings.Contains(string(unwiredRaw), "hook --harness claude") {
		t.Fatalf("expected mobius hooks removed:\n%s", string(unwiredRaw))
	}
	if !strings.Contains(string(unwiredRaw), `"echo keep-me"`) || !strings.Contains(string(unwiredRaw), `"monokai"`) {
		t.Fatalf("unwire removed unrelated settings:\n%s", string(unwiredRaw))
	}
}

func TestWireAndUnwireAgy(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "config")
	agyAltDir := filepath.Join(home, ".gemini", "antigravity")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agyAltDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mcpPath := filepath.Join(cfgDir, "mcp_config.json")
	altMCPPath := filepath.Join(agyAltDir, "mcp_config.json")
	hooksPath := filepath.Join(cfgDir, "hooks.json")

	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{"other":{"command":"other-mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altMCPPath, []byte(`{"mcpServers":{"alt":{"command":"alt-mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, []byte(`{"rtk-rewrite":{"PreToolUse":[{"matcher":"Bash","hooks":[]}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Dry run creates no backups or edits and never leaks sibling mcpServers env/entries in preview
	dryAgyRes, err := WireAgy(home, "/opt/bin/mobius", true, fixedNow)
	if err != nil {
		t.Fatalf("dry-run WireAgy: %v", err)
	}
	for _, r := range dryAgyRes {
		if strings.Contains(r.Preview, "other-mcp") || strings.Contains(r.Preview, "alt-mcp") {
			t.Fatalf("preview leaked sibling mcpServer entry: %s", r.Preview)
		}
	}
	rawHooks, _ := os.ReadFile(hooksPath)
	if strings.Contains(string(rawHooks), "mobius-strip") {
		t.Fatalf("dry-run mutated hooks.json")
	}

	// Real wire
	res, err := WireAgy(home, "/opt/bin/mobius", false, fixedNow)
	if err != nil {
		t.Fatalf("WireAgy: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("expected 3 patched files (config mcp, alt mcp, hooks), got %d: %+v", len(res), res)
	}

	// Idempotent second run
	res2, err := WireAgy(home, "/opt/bin/mobius", false, fixedNow)
	if err != nil {
		t.Fatalf("second WireAgy: %v", err)
	}
	for _, r := range res2 {
		if r.Changed {
			t.Fatalf("expected Changed=false on idempotent re-run, got %+v", r)
		}
	}

	// Verify sibling keys preserved in both MCP files and hooks.json
	for _, p := range []string{mcpPath, altMCPPath} {
		data, _ := os.ReadFile(p)
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatalf("invalid JSON in %s: %v", p, err)
		}
		servers := doc["mcpServers"].(map[string]any)
		mob := servers["mobius"].(map[string]any)
		if mob["command"] != "/opt/bin/mobius" {
			t.Fatalf("expected command /opt/bin/mobius in %s, got %+v", p, mob)
		}
	}
	mcpData, _ := os.ReadFile(mcpPath)
	if !strings.Contains(string(mcpData), `"other-mcp"`) {
		t.Fatalf("lost unrelated mcpServer:\n%s", string(mcpData))
	}
	hooksData, _ := os.ReadFile(hooksPath)
	if !strings.Contains(string(hooksData), `"rtk-rewrite"`) || !strings.Contains(string(hooksData), `"mobius-strip"`) {
		t.Fatalf("unexpected hooks.json:\n%s", string(hooksData))
	}

	// Unwire removes only mobius entries
	if _, err := UnwireAgy(home, false, fixedNow); err != nil {
		t.Fatalf("UnwireAgy: %v", err)
	}
	for _, p := range []string{mcpPath, altMCPPath} {
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), `"mobius"`) {
			t.Fatalf("expected mobius removed from %s:\n%s", p, string(data))
		}
	}
	hooksAfter, _ := os.ReadFile(hooksPath)
	if strings.Contains(string(hooksAfter), `"mobius-strip"`) {
		t.Fatalf("expected mobius-strip removed:\n%s", string(hooksAfter))
	}
	if !strings.Contains(string(hooksAfter), `"rtk-rewrite"`) {
		t.Fatalf("expected rtk-rewrite preserved:\n%s", string(hooksAfter))
	}
}
