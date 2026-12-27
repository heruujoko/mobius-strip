package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heruujoko/mobius-strip/internal/config"
)

func TestRenderConfigTOML_Modes(t *testing.T) {
	cases := []struct {
		name      string
		params    InitParams
		wantPools []string
		wantTag   string
	}{
		{
			name: "dual harness",
			params: InitParams{
				SocketPath:         "/tmp/m.sock",
				DBPath:             "/tmp/m.db",
				EnableClaude:       true,
				EnableAgy:          true,
				MaxConcurrentTasks: 3,
				MaxSlots:           2,
				ReserveFloorPct:    10,
				TrustedSources:     []string{"pagerduty", "monitoring", "oncall"},
			},
			wantPools: []string{"claude_worker", "agy_worker"},
			wantTag:   `"outer", "triage", "backend", "tests"`,
		},
		{
			name: "single agy harness",
			params: InitParams{
				SocketPath:         "/tmp/m.sock",
				DBPath:             "/tmp/m.db",
				EnableAgy:          true,
				MaxConcurrentTasks: 4,
				MaxSlots:           2,
				ReserveFloorPct:    15,
				TrustedSources:     []string{"pagerduty"},
			},
			wantPools: []string{"agy_worker"},
			wantTag:   `"outer", "inner", "general"`,
		},
		{
			name: "zero harness mock fallback",
			params: InitParams{
				SocketPath:         "/tmp/m.sock",
				DBPath:             "/tmp/m.db",
				EnableMock:         true,
				MaxConcurrentTasks: 2,
				MaxSlots:           1,
				ReserveFloorPct:    10,
				TrustedSources:     []string{"pagerduty"},
			},
			wantPools: []string{"mock_worker"},
			wantTag:   `"outer", "inner", "mock"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := RenderConfigTOML(tc.params)
			if err != nil {
				t.Fatalf("RenderConfigTOML: %v", err)
			}
			cfg, err := config.Parse(strings.NewReader(out))
			if err != nil {
				t.Fatalf("config.Parse failed: %v\nTOML:\n%s", err, out)
			}
			if len(cfg.Arsenal) != len(tc.wantPools) {
				t.Fatalf("expected %d pools, got %d: %+v", len(tc.wantPools), len(cfg.Arsenal), cfg.Arsenal)
			}
			for _, p := range tc.wantPools {
				if _, ok := cfg.Arsenal[p]; !ok {
					t.Fatalf("missing pool %q in %+v", p, cfg.Arsenal)
				}
			}
			if !strings.Contains(out, tc.wantTag) {
				t.Fatalf("expected tags %s in:\n%s", tc.wantTag, out)
			}
		})
	}
}

func TestInit_YesDualHarness(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.paths["agy"] = "/opt/homebrew/bin/agy"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["agy --version"] = fakeCmdResult{stdout: "1.4.2\n"}
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	var out bytes.Buffer
	err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		Yes:           true,
		WireHarnesses: "auto",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out)
	if err != nil {
		t.Fatalf("RunInit: %v\noutput:\n%s", err, out.String())
	}

	cfgPath := filepath.Join(home, ".mobius", "mobius.toml")
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("missing mobius.toml: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected mobius.toml mode 0600, got %o", fi.Mode().Perm())
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if _, ok := cfg.Arsenal["claude_worker"]; !ok {
		t.Fatalf("expected claude_worker in config")
	}
	if _, ok := cfg.Arsenal["agy_worker"]; !ok {
		t.Fatalf("expected agy_worker in config")
	}

	// Verify embedded plugin materialized
	if _, err := os.Stat(filepath.Join(home, ".mobius", "plugins", "harness", ".claude-plugin", "plugin.json")); err != nil {
		t.Fatalf("plugin bundle not materialized: %v", err)
	}
	// Verify doctor summary and next step printed
	if !strings.Contains(out.String(), "mobius daemon --enable-managers") {
		t.Fatalf("expected next step command in output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "smoke.mcp_handshake") {
		t.Fatalf("expected doctor smoke output:\n%s", out.String())
	}
}

func TestInit_YesSingleAndZeroHarness(t *testing.T) {
	// Single harness (agy only)
	home1 := t.TempDir()
	runner1 := newFakeRunner()
	runner1.paths["agy"] = "/usr/local/bin/agy"
	runner1.results["agy --version"] = fakeCmdResult{stdout: "1.9.0\n"}

	var out1 bytes.Buffer
	if err := RunInit(context.Background(), InitOptions{
		HomeDir:       home1,
		Yes:           true,
		WireHarnesses: "none",
		Runner:        runner1,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out1); err != nil {
		t.Fatalf("single-harness RunInit: %v", err)
	}
	cfg1, err := config.LoadFile(filepath.Join(home1, ".mobius", "mobius.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg1.Arsenal) != 1 || cfg1.Arsenal["agy_worker"].Harness != "agy" {
		t.Fatalf("expected single agy_worker pool, got %+v", cfg1.Arsenal)
	}

	// Zero harnesses (mock fallback)
	home2 := t.TempDir()
	runner2 := newFakeRunner()
	var out2 bytes.Buffer
	if err := RunInit(context.Background(), InitOptions{
		HomeDir:       home2,
		Yes:           true,
		WireHarnesses: "none",
		Runner:        runner2,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out2); err != nil {
		t.Fatalf("zero-harness RunInit: %v", err)
	}
	cfg2, err := config.LoadFile(filepath.Join(home2, ".mobius", "mobius.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg2.Arsenal) != 1 || cfg2.Arsenal["mock_worker"].Harness != "mock" {
		t.Fatalf("expected single mock_worker pool, got %+v", cfg2.Arsenal)
	}
}

func TestInit_DryRunZeroWrites(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}

	var out bytes.Buffer
	err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		Yes:           true,
		DryRun:        true,
		WireHarnesses: "auto",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out)
	if err != nil {
		t.Fatalf("dry-run RunInit: %v", err)
	}

	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("dry-run created files in fake home: %v", entries)
	}
	for _, call := range runner.calls {
		if strings.Contains(call, "mcp add") {
			t.Fatalf("dry-run executed mutating command: %s", call)
		}
	}
	if !strings.Contains(out.String(), "[dry-run]") {
		t.Fatalf("expected [dry-run] notice in output:\n%s", out.String())
	}
}

func TestInit_InteractiveWithAPITokenNotLeaked(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	// Answers:
	// 1. harnesses: "claude"
	// 2. WIP cap: "5"
	// 3. max slots: "3"
	// 4. reserve floor %: "20"
	// 5. trusted sources: "pagerduty,sentry"
	// 6. generate API token: "y"
	// 7. wire confirmation: "y"
	input := strings.Join([]string{"claude", "5", "3", "20", "pagerduty,sentry", "y", "y"}, "\n") + "\n"
	var out bytes.Buffer
	err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		WireHarnesses: "ask",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(input), &out)
	if err != nil {
		t.Fatalf("interactive RunInit: %v\noutput:\n%s", err, out.String())
	}

	cfgPath := filepath.Join(home, ".mobius", "mobius.toml")
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perms, got %o", fi.Mode().Perm())
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Plate.MaxConcurrentTasks != 5 {
		t.Fatalf("expected WIP cap 5, got %d", cfg.Plate.MaxConcurrentTasks)
	}
	if cfg.Arsenal["claude_worker"].MaxSlots != 3 {
		t.Fatalf("expected max slots 3, got %d", cfg.Arsenal["claude_worker"].MaxSlots)
	}
	if cfg.Arsenal["claude_worker"].ReserveFloorPct != 20 {
		t.Fatalf("expected reserve floor 20, got %d", cfg.Arsenal["claude_worker"].ReserveFloorPct)
	}
	if len(cfg.Daemon.APIToken) != 64 {
		t.Fatalf("expected 64-char hex api_token, got len=%d", len(cfg.Daemon.APIToken))
	}
	if strings.Contains(out.String(), cfg.Daemon.APIToken) {
		t.Fatalf("raw api_token was leaked to stdout!")
	}
	if !strings.Contains(out.String(), "MOBIUS_API_TOKEN") {
		t.Fatalf("expected MOBIUS_API_TOKEN export hint in output:\n%s", out.String())
	}
}

func TestInit_ExistingConfigForceBackupAndUninstallHooks(t *testing.T) {
	home := t.TempDir()
	mobDir := filepath.Join(home, ".mobius")
	if err := os.MkdirAll(mobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(mobDir, "mobius.toml")
	orig := "[daemon]\nhook_timeout_ms = 55\n[plate]\nmax_concurrent_tasks = 9\n"
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := newFakeRunner()
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{stdout: "2.1.0\n"}
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok\n"}
	runner.results["claude mcp remove -s user mobius"] = fakeCmdResult{stdout: "ok\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	// With --yes and NO --force, keep existing valid config untouched
	var out1 bytes.Buffer
	if err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		Yes:           true,
		WireHarnesses: "auto",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out1); err != nil {
		t.Fatalf("RunInit keep existing: %v", err)
	}
	got1, _ := os.ReadFile(cfgPath)
	if string(got1) != orig {
		t.Fatalf("expected existing config kept under --yes without --force, got:\n%s", string(got1))
	}

	// With --force, back up original to .bak.<ts> and overwrite
	var out2 bytes.Buffer
	if err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		Yes:           true,
		Force:         true,
		WireHarnesses: "none",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out2); err != nil {
		t.Fatalf("RunInit --force: %v", err)
	}
	bakPath := cfgPath + ".bak.20261227-103000"
	bakData, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatalf("expected backup file %s: %v", bakPath, err)
	}
	if string(bakData) != orig {
		t.Fatalf("backup contents mismatch: %q", string(bakData))
	}

	// Now --uninstall-hooks removes hooks/MCP but preserves mobius.toml
	cfgBeforeUninstall, _ := os.ReadFile(cfgPath)
	var out3 bytes.Buffer
	if err := RunInit(context.Background(), InitOptions{
		HomeDir:        home,
		Yes:            true,
		UninstallHooks: true,
		Runner:         runner,
		NowFn:          fixedNow,
	}, strings.NewReader(""), &out3); err != nil {
		t.Fatalf("RunInit --uninstall-hooks: %v", err)
	}
	cfgAfterUninstall, _ := os.ReadFile(cfgPath)
	if string(cfgAfterUninstall) != string(cfgBeforeUninstall) {
		t.Fatalf("--uninstall-hooks modified mobius.toml!")
	}
	settingsAfter, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if strings.Contains(string(settingsAfter), claudeHookMarker) {
		t.Fatalf("expected claude hooks removed after --uninstall-hooks:\n%s", string(settingsAfter))
	}
}

func TestInit_ReturnsErrorWhenPostInitDoctorFails(t *testing.T) {
	home := t.TempDir()
	runner := newFakeRunner()
	runner.paths["mobius"] = "/usr/local/bin/mobius"
	runner.paths["claude"] = "/opt/homebrew/bin/claude"
	runner.results["claude --version"] = fakeCmdResult{
		stderr: "broken binary",
		err:    os.ErrPermission,
	}
	runner.results["claude mcp add -s user mobius -- mobius mcp"] = fakeCmdResult{stdout: "ok\n"}
	runner.results["claude mcp list"] = fakeCmdResult{stdout: "mobius\n"}

	var out bytes.Buffer
	err := RunInit(context.Background(), InitOptions{
		HomeDir:       home,
		Yes:           true,
		WireHarnesses: "auto",
		Runner:        runner,
		NowFn:         fixedNow,
	}, strings.NewReader(""), &out)
	if err == nil {
		t.Fatalf("expected RunInit to return error when post-init doctor fails; output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "harness.claude") || !strings.Contains(out.String(), "[FAIL]") {
		t.Fatalf("expected formatted doctor report in output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "(version probe failed)") {
		t.Fatalf("expected (version probe failed) in harness summary:\n%s", out.String())
	}
	if strings.Contains(out.String(), "Next step: mobius daemon --enable-managers") {
		t.Fatalf("must not print success Next step when doctor failed:\n%s", out.String())
	}
}
