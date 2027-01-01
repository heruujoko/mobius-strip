package driver_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/driver"
)

func TestRestrictedClaudeArgumentsAndStdin(t *testing.T) {
	t.Run("with_workdir", func(t *testing.T) {
		workDir := t.TempDir()
		var (
			args       []string
			mcpArg     string
			mcpMode    os.FileMode
			mcpContent string
		)
		d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, a ...string) *exec.Cmd {
			args = append([]string(nil), a...)
			for i := 0; i < len(a)-1; i++ {
				if a[i] == "--mcp-config" {
					mcpArg = a[i+1]
					if info, err := os.Stat(mcpArg); err == nil {
						mcpMode = info.Mode().Perm()
					}
					if data, err := os.ReadFile(mcpArg); err == nil {
						mcpContent = string(data)
					}
				}
			}
			return exec.CommandContext(ctx, "sh", "-c", "cat")
		}})
		mcpJSON := `{"mcpServers":{"clickup":{"env":{"SECRET":"shh-token"}}}}`
		spec := driver.SpawnSpec{
			Model:   "sonnet",
			WorkDir: workDir,
			Prompt:  "must not appear in args",
			Stdin:   "input prompt",
			Restricted: &driver.RestrictedClaude{
				SystemPrompt: "system",
				MCPConfig:    mcpJSON,
				AllowedTools: []string{"mcp__x__a", "mcp__x__b"},
				JSONSchema:   `{"type":"object"}`,
			},
		}
		h, err := d.Spawn(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		wantPath := filepath.Join(workDir, ".mobius-mcp.json")
		if mcpArg != wantPath {
			t.Fatalf("--mcp-config arg = %q, want file path %q", mcpArg, wantPath)
		}
		if strings.Contains(mcpArg, "shh-token") || strings.HasPrefix(strings.TrimSpace(mcpArg), "{") {
			t.Fatalf("--mcp-config leaked raw JSON onto argv: %q", mcpArg)
		}
		if mcpMode != 0o600 {
			t.Fatalf("--mcp-config file mode = %o, want 0600", mcpMode)
		}
		if mcpContent != mcpJSON {
			t.Fatalf("--mcp-config file content = %q, want %q", mcpContent, mcpJSON)
		}
		want := []string{"-p", "--output-format", "stream-json", "--verbose", "--model", "sonnet", "--tools", "", "--strict-mcp-config", "--setting-sources", "", "--no-session-persistence", "--disable-slash-commands", "--permission-mode", "dontAsk", "--system-prompt", "system", "--mcp-config", wantPath, "--allowedTools", "mcp__x__a,mcp__x__b", "--json-schema", `{"type":"object"}`}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("args = %#v, want %#v", args, want)
		}
		if res.Output != spec.Stdin {
			t.Errorf("stdin = %q", res.Output)
		}
	})

	t.Run("without_workdir_cleans_up_temp_dir", func(t *testing.T) {
		var (
			mcpArg     string
			mcpMode    os.FileMode
			mcpContent string
		)
		d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, a ...string) *exec.Cmd {
			for i := 0; i < len(a)-1; i++ {
				if a[i] == "--mcp-config" {
					mcpArg = a[i+1]
					if info, err := os.Stat(mcpArg); err == nil {
						mcpMode = info.Mode().Perm()
					}
					if data, err := os.ReadFile(mcpArg); err == nil {
						mcpContent = string(data)
					}
				}
			}
			return exec.CommandContext(ctx, "sh", "-c", "cat")
		}})
		mcpJSON := `{"mcpServers":{}}`
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			Model: "sonnet",
			Stdin: "hi",
			Restricted: &driver.RestrictedClaude{
				SystemPrompt: "system",
				MCPConfig:    mcpJSON,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		if mcpArg == "" || strings.HasPrefix(strings.TrimSpace(mcpArg), "{") {
			t.Fatalf("expected temp file path for --mcp-config, got %q", mcpArg)
		}
		if mcpMode != 0o600 {
			t.Fatalf("temp --mcp-config file mode = %o, want 0600", mcpMode)
		}
		if mcpContent != mcpJSON {
			t.Fatalf("temp --mcp-config content = %q, want %q", mcpContent, mcpJSON)
		}
		if _, err := os.Stat(filepath.Dir(mcpArg)); !os.IsNotExist(err) {
			t.Fatalf("temp dir %q was not cleaned up (stat err=%v)", filepath.Dir(mcpArg), err)
		}
	})
}

func TestParseClaudeResult(t *testing.T) {
	output := "{\"type\":\"system\"}\n{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"total_cost_usd\":0.0004,\"structured_output\":{\"grades\":[]},\"result\":\"done\"}\n"
	got, err := driver.ParseClaudeResult(output)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsError || got.Subtype != "success" || got.Text != "done" || got.CostUSD != 0.0004 || !json.Valid(got.StructuredOutput) || string(got.StructuredOutput) != `{"grades":[]}` {
		t.Fatalf("unexpected result: %+v", got)
	}
	if _, err := driver.ParseClaudeResult(`{"type":"assistant"}`); err == nil {
		t.Fatal("missing result accepted")
	}
}

func TestClaudeRateLimitEvents(t *testing.T) {
	cases := []struct {
		line    string
		limited bool
		reset   int64
	}{
		{`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`, false, 0},
		{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798661400}}`, true, 1798661400},
		{`{"type":"user","message":{"content":"429 too many requests"}}`, false, 0},
		{`{"type":"result","is_error":false,"result":"429 too many requests"}`, false, 0},
		{`{"type":"result","is_error":true,"result":"429 too many requests"}`, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.line, func(t *testing.T) {
			d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "printf", "%s\n", tc.line)
			}})
			h, err := d.Spawn(context.Background(), driver.SpawnSpec{})
			if err != nil {
				t.Fatal(err)
			}
			res := h.Wait(context.Background())
			if res.Err != nil || res.RateLimited != tc.limited {
				t.Fatalf("result: %+v", res)
			}
			if tc.reset != 0 && (res.ResetAt == nil || !res.ResetAt.Equal(time.Unix(tc.reset, 0))) {
				t.Fatalf("reset: %v", res.ResetAt)
			}
		})
	}
}

func TestClaudeResultSurvivesOversizedLinesAndOutputCap(t *testing.T) {
	// Both a non-result line and the final result exceed the old scanner limit.
	script := `printf '{"type":"assistant","data":"'; head -c 2200000 /dev/zero | tr '\000' x; printf '"}\n'; printf '{"type":"result","result":"'; head -c 1100000 /dev/zero | tr '\000' y; printf '","is_error":false}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(res.Output) > 2*1024*1024 {
		t.Fatalf("captured output too large: %d", len(res.Output))
	}
	parsed, err := driver.ParseClaudeResult(res.ResultLine)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Text) != 1100000 || !strings.HasPrefix(parsed.Text, "yyy") {
		t.Fatalf("result text length %d", len(parsed.Text))
	}
}

func TestClaudeDrainsOverlongStreamsAndKeepsResult(t *testing.T) {
	script := `head -c 2200000 /dev/zero | tr '\000' x; printf '\n'; head -c 20000000 /dev/zero | tr '\000' x; printf '\n'; head -c 20000000 /dev/zero | tr '\000' x >&2; printf '\n' >&2; printf '{"type":"result","result":"ok"}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	parsed, err := driver.ParseClaudeResult(res.ResultLine)
	if err != nil || parsed.Text != "ok" {
		t.Fatalf("result: %+v, %v", parsed, err)
	}
}

func TestClaudeOversizedResultIsDiscarded(t *testing.T) {
	script := `printf '{"type":"result","result":"'; head -c 9000000 /dev/zero | tr '\000' x; printf '"}\n'`
	d := driver.NewClaudeDriver(driver.DriverOptions{CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", script)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := d.Spawn(ctx, driver.SpawnSpec{})
	if err != nil {
		t.Fatal(err)
	}
	res := h.Wait(ctx)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if _, err := driver.ParseClaudeResult(res.ResultLine); err == nil {
		t.Fatal("oversized result was retained")
	}
}

func TestRestrictedRunSetsMobiusManagedZero(t *testing.T) {
	var capturedEnv []string
	d := driver.NewClaudeDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "printf", `{"type":"result","result":"ok"}`+"\n")
		},
		OnCmdPrepared: func(cmd *exec.Cmd) {
			capturedEnv = slices.Clone(cmd.Env)
		},
	})
	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		Model:      "sonnet",
		Stdin:      "hi",
		Restricted: &driver.RestrictedRun{SystemPrompt: "sys"},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Wait(context.Background())
	env := envMap(capturedEnv)
	if env["MOBIUS_MANAGED"] != "0" {
		t.Fatalf("restricted run MOBIUS_MANAGED = %q, want 0", env["MOBIUS_MANAGED"])
	}
}

func TestCodexDriver_RestrictedFetchAndGrade(t *testing.T) {
	var (
		capturedName string
		capturedArgs []string
		capturedEnv  []string
		schemaBody   string
	)
	workDir := t.TempDir()
	d := driver.NewCodexDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			capturedName = name
			capturedArgs = slices.Clone(args)
			var outFile string
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-o" {
					outFile = args[i+1]
				}
				if args[i] == "--output-schema" {
					if b, err := os.ReadFile(args[i+1]); err == nil {
						schemaBody = string(b)
					}
				}
			}
			script := `cat >/dev/null; printf '{"grades":[{"id":"p1","grade":"P1","reason":"ok"}]}' > "$1"; printf '{"type":"turn.completed"}\n'`
			return exec.CommandContext(ctx, "sh", "-c", script, "sh", outFile)
		},
		OnCmdPrepared: func(cmd *exec.Cmd) {
			capturedEnv = slices.Clone(cmd.Env)
		},
	})
	if d.Name() != "codex" {
		t.Fatalf("Name() = %q, want codex", d.Name())
	}

	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		SessionID: "outer_codex_1",
		Model:     "gpt-5.4",
		WorkDir:   workDir,
		Stdin:     "grade these",
		Restricted: &driver.RestrictedRun{
			SystemPrompt: "Grade strictly.",
			JSONSchema:   `{"type":"object"}`,
			CodexConfig:  []string{`mcp_servers.mobius.command="/usr/bin/mobius"`, `mcp_servers.clickup.url="https://mcp.clickup.com/mcp"`},
		},
	})
	if err != nil {
		t.Fatalf("codex spawn: %v", err)
	}
	res := h.Wait(context.Background())
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("codex wait: code=%d err=%v", res.ExitCode, res.Err)
	}
	if capturedName != "codex" {
		t.Fatalf("binary = %q, want codex", capturedName)
	}
	if slices.Contains(capturedArgs, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("restricted codex run must NOT pass --dangerously-bypass-approvals-and-sandbox: %v", capturedArgs)
	}
	hasPair := func(args []string, k, v string) bool {
		for i := 0; i < len(args)-1; i++ {
			if args[i] == k && args[i+1] == v {
				return true
			}
		}
		return false
	}
	for _, pair := range [][2]string{
		{"--sandbox", "read-only"},
		{"--disable", "shell_tool"},
		{"--disable", "unified_exec"},
		{"--disable", "browser_use"},
		{"--disable", "computer_use"},
		{"--disable", "apps"},
		{"-c", `approval_policy="never"`},
		{"--web-search", "disabled"},
		{"-m", "gpt-5.4"},
		{"-c", `mcp_servers.mobius.command="/usr/bin/mobius"`},
		{"-c", `mcp_servers.clickup.url="https://mcp.clickup.com/mcp"`},
	} {
		if !hasPair(capturedArgs, pair[0], pair[1]) {
			t.Fatalf("codex args missing pair %q %q: %v", pair[0], pair[1], capturedArgs)
		}
	}
	for _, wantFlag := range []string{
		"exec",
		"--skip-git-repo-check",
		"--ephemeral",
		"--ignore-user-config",
		"--no-subagents",
		"--json",
		"-o",
		"--output-schema",
	} {
		if !slices.Contains(capturedArgs, wantFlag) {
			t.Fatalf("codex args missing %q: %v", wantFlag, capturedArgs)
		}
	}
	// Non-restricted inner-loop Codex spawn must keep --dangerously-bypass-approvals-and-sandbox unchanged.
	var unrestrictedArgs []string
	unrestrictedDriver := driver.NewCodexDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, _ string, args ...string) *exec.Cmd {
			unrestrictedArgs = slices.Clone(args)
			return exec.CommandContext(ctx, "sh", "-c", `printf '{"type":"turn.completed"}\n'`)
		},
	})
	uh, err := unrestrictedDriver.Spawn(context.Background(), driver.SpawnSpec{
		Model:  "gpt-5.4",
		Prompt: "inner task",
	})
	if err != nil {
		t.Fatalf("unrestricted codex spawn: %v", err)
	}
	_ = uh.Wait(context.Background())
	if !slices.Contains(unrestrictedArgs, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("unrestricted codex run missing --dangerously-bypass-approvals-and-sandbox: %v", unrestrictedArgs)
	}
	if schemaBody != `{"type":"object"}` {
		t.Fatalf("schema file content = %q", schemaBody)
	}
	if envMap(capturedEnv)["MOBIUS_MANAGED"] != "0" {
		t.Fatalf("codex MOBIUS_MANAGED = %q, want 0", envMap(capturedEnv)["MOBIUS_MANAGED"])
	}
	parsed, err := driver.ParseCodexResult(res.ResultLine, res.Output)
	if err != nil {
		t.Fatalf("ParseCodexResult: %v", err)
	}
	if parsed.IsError || string(parsed.StructuredOutput) != `{"grades":[{"id":"p1","grade":"P1","reason":"ok"}]}` {
		t.Fatalf("unexpected parsed codex result: %+v", parsed)
	}

	// Rate limit detection on Codex stderr.
	rlDriver := driver.NewCodexDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", "echo '429 usage limit exceeded' >&2; exit 1")
		},
	})
	rh, err := rlDriver.Spawn(context.Background(), driver.SpawnSpec{
		WorkDir:    t.TempDir(),
		Stdin:      "hi",
		Restricted: &driver.RestrictedRun{},
	})
	if err != nil {
		t.Fatal(err)
	}
	rlRes := rh.Wait(context.Background())
	if !rlRes.RateLimited {
		t.Fatalf("expected Codex RateLimited=true, got %+v", rlRes)
	}
}

func TestAgyDriver_RestrictedStagingAndParsing(t *testing.T) {
	workDir := t.TempDir()
	var (
		capturedArgs []string
		capturedEnv  []string
	)
	d := driver.NewAgyDriver(driver.DriverOptions{
		CmdFactory: func(ctx context.Context, _ string, args ...string) *exec.Cmd {
			capturedArgs = slices.Clone(args)
			return exec.CommandContext(ctx, "sh", "-c", `cat >/dev/null; printf '{"status":"SUCCESS","response":"ok","structured_output":{"grades":[]}}\n'`)
		},
		OnCmdPrepared: func(cmd *exec.Cmd) {
			capturedEnv = slices.Clone(cmd.Env)
		},
	})

	h, err := d.Spawn(context.Background(), driver.SpawnSpec{
		SessionID: "outer_agy_1",
		Model:     "gemini-2.5-pro",
		WorkDir:   workDir,
		Stdin:     "fetch tasks",
		Restricted: &driver.RestrictedRun{
			SystemPrompt:    "Fetch carefully.",
			MobiusBinary:    "/opt/mobius",
			AgyMCPConfig:    `{"mcpServers":{"mobius":{"command":"/opt/mobius","args":["mcp"]}}}`,
			MCPServers:      []string{"clickup"},
			AllowRunCommand: true,
			AllowedTools:    []string{"clickup:get_tasks"},
			JSONSchema:      `{"type":"object"}`,
		},
	})
	if err != nil {
		t.Fatalf("agy restricted spawn: %v", err)
	}
	res := h.Wait(context.Background())
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("agy restricted wait: code=%d err=%v", res.ExitCode, res.Err)
	}

	pluginDir := filepath.Join(workDir, ".agents", "plugins", "mobius-outer")
	for _, fn := range []string{"plugin.json", "hooks.json", "mcp_config.json"} {
		data, err := os.ReadFile(filepath.Join(pluginDir, fn))
		if err != nil || len(data) == 0 {
			t.Fatalf("missing staged %s: err=%v", fn, err)
		}
		if fn == "hooks.json" {
			var doc map[string]struct {
				PreToolUse []struct {
					Matcher string `json:"matcher"`
					Hooks   []struct {
						Type    string `json:"type"`
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"PreToolUse"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("unmarshal hooks.json: %v\n%s", err, data)
			}
			if _, wrong := doc["hooks"]; wrong {
				t.Fatalf("hooks.json must not use top-level \"hooks\" key: %s", data)
			}
			guard, ok := doc["mobius-outer-guard"]
			if !ok || len(guard.PreToolUse) != 1 {
				t.Fatalf("hooks.json missing mobius-outer-guard.PreToolUse: %s", data)
			}
			if guard.PreToolUse[0].Matcher != "*" {
				t.Fatalf("hooks.json PreToolUse matcher = %q, want \"*\"", guard.PreToolUse[0].Matcher)
			}
			if len(guard.PreToolUse[0].Hooks) != 1 || !strings.Contains(guard.PreToolUse[0].Hooks[0].Command, "--outer-guard") {
				t.Fatalf("hooks.json missing --outer-guard command: %s", data)
			}
		}
	}

	for _, wantFlag := range []string{
		"--model", "gemini-2.5-pro",
		"--dangerously-skip-permissions",
		"--disable-slash-commands",
		"--output-format", "json",
		"--json-schema", `{"type":"object"}`,
		"-p",
	} {
		if !slices.Contains(capturedArgs, wantFlag) {
			t.Fatalf("agy restricted args missing %q: %v", wantFlag, capturedArgs)
		}
	}

	env := envMap(capturedEnv)
	if env["MOBIUS_MANAGED"] != "0" {
		t.Fatalf("agy restricted MOBIUS_MANAGED = %q, want 0", env["MOBIUS_MANAGED"])
	}
	// When AllowedTools is set, MOBIUS_OUTER_ALLOW must keep mobius tools + tool:<t> and OMIT server:<srv> wildcards.
	allowTokens := strings.Split(env["MOBIUS_OUTER_ALLOW"], ",")
	for _, wantToken := range []string{"mobius_submit", "mobius_run_command", "tool:clickup:get_tasks"} {
		if !slices.Contains(allowTokens, wantToken) {
			t.Fatalf("MOBIUS_OUTER_ALLOW = %q missing %q", env["MOBIUS_OUTER_ALLOW"], wantToken)
		}
	}
	if slices.Contains(allowTokens, "server:clickup") {
		t.Fatalf("MOBIUS_OUTER_ALLOW = %q must omit server:clickup when AllowedTools is set", env["MOBIUS_OUTER_ALLOW"])
	}

	// When AllowedTools has no non-empty entries, MOBIUS_OUTER_ALLOW emits mobius_submit + server:<srv> wildcards.
	wildcardDir := t.TempDir()
	wh, err := d.Spawn(context.Background(), driver.SpawnSpec{
		Model:   "gemini-2.5-pro",
		WorkDir: wildcardDir,
		Stdin:   "fetch tasks",
		Restricted: &driver.RestrictedRun{
			MobiusBinary:    "/opt/mobius",
			AgyMCPConfig:    `{"mcpServers":{"mobius":{"command":"/opt/mobius","args":["mcp"]}}}`,
			MCPServers:      []string{"clickup"},
			AllowRunCommand: false,
			AllowedTools:    []string{"", "  "},
		},
	})
	if err != nil {
		t.Fatalf("agy wildcard spawn: %v", err)
	}
	_ = wh.Wait(context.Background())
	if got := envMap(capturedEnv)["MOBIUS_OUTER_ALLOW"]; got != "mobius_submit,server:clickup" {
		t.Fatalf("agy wildcard MOBIUS_OUTER_ALLOW = %q, want %q", got, "mobius_submit,server:clickup")
	}

	parsed, err := driver.ParseAgyResult(res.Output)
	if err != nil || parsed.IsError || parsed.Text != "ok" || string(parsed.StructuredOutput) != `{"grades":[]}` {
		t.Fatalf("ParseAgyResult: %+v err=%v", parsed, err)
	}

	// Grade run (no AgyMCPConfig) must set MOBIUS_OUTER_ALLOW=none and skip mcp_config.json.
	gradeDir := t.TempDir()
	gh, err := d.Spawn(context.Background(), driver.SpawnSpec{
		Model:      "gemini-2.5-pro",
		WorkDir:    gradeDir,
		Stdin:      "grade",
		Restricted: &driver.RestrictedRun{MobiusBinary: "/opt/mobius", JSONSchema: `{"type":"object"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = gh.Wait(context.Background())
	if envMap(capturedEnv)["MOBIUS_OUTER_ALLOW"] != "none" {
		t.Fatalf("grade run MOBIUS_OUTER_ALLOW = %q, want none", envMap(capturedEnv)["MOBIUS_OUTER_ALLOW"])
	}
	if _, err := os.Stat(filepath.Join(gradeDir, ".agents", "plugins", "mobius-outer", "mcp_config.json")); !os.IsNotExist(err) {
		t.Fatalf("grade run must not stage mcp_config.json (stat err=%v)", err)
	}

	// Denied actions with empty response must be flagged as an error.
	denied, err := driver.ParseAgyResult(`{"status":"SUCCESS","response":"","denied_actions":[{"tool":"run_command"}]}`)
	if err != nil || !denied.IsError {
		t.Fatalf("expected denied_actions with empty response to set IsError=true, got %+v err=%v", denied, err)
	}
}

func TestCodexAndAgy_StdoutRateLimitStructuredOnly(t *testing.T) {
	t.Run("codex_clean_exit_agent_message_429_not_rate_limited", func(t *testing.T) {
		script := `printf '{"type":"item.completed","item":{"type":"agent_message","text":"Handle HTTP 429 Too Many Requests rate limit errors gracefully"}}\n{"type":"turn.completed"}\n'`
		d := driver.NewCodexDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if res.ExitCode != 0 || res.Err != nil {
			t.Fatalf("expected clean exit, got code=%d err=%v", res.ExitCode, res.Err)
		}
		if res.RateLimited {
			t.Fatalf("expected RateLimited=false for codex agent_message mentioning 429, got %+v", res)
		}
	})

	t.Run("codex_failed_exit_error_event_429_rate_limited", func(t *testing.T) {
		script := `printf '{"type":"error","message":"429 rate limit exceeded"}\n'; exit 1`
		d := driver.NewCodexDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if !res.RateLimited {
			t.Fatalf("expected RateLimited=true for codex error event, got %+v", res)
		}
	})

	t.Run("codex_turn_failed_nested_error_429_rate_limited", func(t *testing.T) {
		script := `printf '{"type":"turn.failed","error":{"message":"HTTP 429 Too Many Requests"}}\n'; exit 1`
		d := driver.NewCodexDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if !res.RateLimited {
			t.Fatalf("expected RateLimited=true for codex turn.failed event, got %+v", res)
		}
	})

	t.Run("agy_clean_exit_success_response_429_not_rate_limited", func(t *testing.T) {
		script := `printf '{"status":"SUCCESS","response":"Handle 429 rate limit errors"}\n'`
		d := driver.NewAgyDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{MobiusBinary: "/opt/mobius"},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if res.ExitCode != 0 || res.Err != nil {
			t.Fatalf("expected clean exit, got code=%d err=%v", res.ExitCode, res.Err)
		}
		if res.RateLimited {
			t.Fatalf("expected RateLimited=false for agy SUCCESS response mentioning 429, got %+v", res)
		}
	})

	t.Run("agy_failed_exit_error_status_429_rate_limited", func(t *testing.T) {
		script := `printf '{"status":"ERROR","error":"429 rate limit exceeded"}\n'; exit 1`
		d := driver.NewAgyDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{MobiusBinary: "/opt/mobius"},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if !res.RateLimited {
			t.Fatalf("expected RateLimited=true for agy ERROR response, got %+v", res)
		}
	})

	t.Run("stderr_rate_limit_ignored_on_clean_exit", func(t *testing.T) {
		script := `echo 'warning: transient 429 rate limit, retrying' >&2; printf '{"status":"SUCCESS","response":"ok"}\n'`
		d := driver.NewAgyDriver(driver.DriverOptions{
			CmdFactory: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
				return exec.CommandContext(ctx, "sh", "-c", script)
			},
		})
		h, err := d.Spawn(context.Background(), driver.SpawnSpec{
			WorkDir:    t.TempDir(),
			Stdin:      "hi",
			Restricted: &driver.RestrictedRun{MobiusBinary: "/opt/mobius"},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := h.Wait(context.Background())
		if res.RateLimited {
			t.Fatalf("expected RateLimited=false when process exited 0 despite stderr warning, got %+v", res)
		}
	})
}
