package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/ipc"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func setupHookDaemon(t *testing.T) (*engine.Engine, *store.Store, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hook.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sockDir, err := os.MkdirTemp("/tmp", "mbh-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "m.sock")

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	eng := engine.New(cfg, st, broker, reg, engine.NewPolicyEvaluator(cfg.Policy), engine.NoopV1DeploySlot{})

	srv := ipc.NewServer(eng, sockPath, "")
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatalf("start ipc server: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = srv.Close(context.Background())
	})

	return eng, st, sockPath
}

func TestHookShim_AgyPreToolUseCamelCaseSteer(t *testing.T) {
	eng, _, sockPath := setupHookDaemon(t)
	ctx := context.Background()

	if _, err := eng.SendMessage(ctx, "c1", "inner_mgr", domain.UrgencySteer, "mention secret word PINEAPPLE"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	payload := `{
		"toolCall": {
			"id": "tc_1",
			"name": "edit_file",
			"args": { "Path": "/repo/app/a.go", "Target": "old", "Replacement": "new" }
		},
		"cwd": "/repo/app",
		"hookEventName": "PreToolUse",
		"workspacePaths": ["/repo/app"],
		"conversationId": "c1",
		"modelName": "gemini-pro",
		"stepIdx": 3
	}`

	opts := Options{
		Harness:    "agy",
		Event:      "pre",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}

	// Call 1: must deny with [MOBIUS STEER] reason.
	var out1 bytes.Buffer
	code1 := Run(ctx, opts, strings.NewReader(payload), &out1)
	if code1 != 0 {
		t.Fatalf("expected exit 0, got %d", code1)
	}
	var resp1 map[string]any
	if err := json.Unmarshal(out1.Bytes(), &resp1); err != nil {
		t.Fatalf("decode agy stdout 1 (%q): %v", out1.String(), err)
	}
	if resp1["decision"] != "deny" {
		t.Fatalf("expected decision=deny on call 1, got %+v", resp1)
	}
	reason1, _ := resp1["reason"].(string)
	if !strings.Contains(reason1, "[MOBIUS STEER]") || !strings.Contains(reason1, "PINEAPPLE") {
		t.Fatalf("unexpected steer reason: %q", reason1)
	}

	// Call 2: one-shot ack means next call must allow!
	var out2 bytes.Buffer
	code2 := Run(ctx, opts, strings.NewReader(payload), &out2)
	if code2 != 0 {
		t.Fatalf("expected exit 0, got %d", code2)
	}
	var resp2 map[string]any
	if err := json.Unmarshal(out2.Bytes(), &resp2); err != nil {
		t.Fatalf("decode agy stdout 2 (%q): %v", out2.String(), err)
	}
	if resp2["decision"] != "allow" {
		t.Fatalf("expected decision=allow on call 2, got %+v", resp2)
	}
}

func TestHookShim_ClaudePostToolUseAdditionalContext(t *testing.T) {
	eng, _, sockPath := setupHookDaemon(t)
	ctx := context.Background()

	if _, err := eng.SendMessage(ctx, "claude_s1", "inner_mgr", domain.UrgencySteer, "use streaming writer"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	prePayload := `{
		"session_id": "claude_s1",
		"cwd": "/repo/app",
		"hook_event_name": "PreToolUse",
		"tool_name": "Edit",
		"tool_input": { "file_path": "/repo/app/export.go" }
	}`
	postPayload := `{
		"session_id": "claude_s1",
		"cwd": "/repo/app",
		"hook_event_name": "PostToolUse",
		"tool_name": "Edit",
		"tool_input": { "file_path": "/repo/app/export.go" }
	}`

	// 1. PreToolUse must NOT consume STEER (returns empty stdout).
	var preOut bytes.Buffer
	if code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "pre",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(prePayload), &preOut); code != 0 {
		t.Fatalf("expected exit 0 on pre, got %d", code)
	}
	if strings.TrimSpace(preOut.String()) != "" {
		t.Fatalf("expected empty stdout on Claude PreToolUse with only STEER, got %q", preOut.String())
	}

	// 2. PostToolUse delivers STEER via hookSpecificOutput.additionalContext.
	var postOut1 bytes.Buffer
	if code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "post",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(postPayload), &postOut1); code != 0 {
		t.Fatalf("expected exit 0 on post 1, got %d", code)
	}
	var parsed struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(postOut1.Bytes(), &parsed); err != nil {
		t.Fatalf("decode Claude PostToolUse stdout (%q): %v", postOut1.String(), err)
	}
	if parsed.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Fatalf("expected hookEventName=PostToolUse, got %q", parsed.HookSpecificOutput.HookEventName)
	}
	if !strings.Contains(parsed.HookSpecificOutput.AdditionalContext, "[MOBIUS STEER]") ||
		!strings.Contains(parsed.HookSpecificOutput.AdditionalContext, "use streaming writer") {
		t.Fatalf("unexpected additionalContext: %q", parsed.HookSpecificOutput.AdditionalContext)
	}

	// 3. Second PostToolUse returns empty stdout (one-shot delivery).
	var postOut2 bytes.Buffer
	if code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "post",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(postPayload), &postOut2); code != 0 {
		t.Fatalf("expected exit 0 on post 2, got %d", code)
	}
	if strings.TrimSpace(postOut2.String()) != "" {
		t.Fatalf("expected empty stdout on second PostToolUse, got %q", postOut2.String())
	}
}

func TestHookShim_ClaudeAndAgyPreempt(t *testing.T) {
	eng, _, sockPath := setupHookDaemon(t)
	ctx := context.Background()

	// Claude PREEMPT on PreToolUse
	if _, err := eng.SendMessage(ctx, "s_cl_pre", "inner_mgr", domain.UrgencyPreempt, "P0 incident: checkpoint and yield"); err != nil {
		t.Fatalf("SendMessage claude preempt failed: %v", err)
	}
	var clOut bytes.Buffer
	code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "pre",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(`{"session_id":"s_cl_pre","cwd":"/repo","tool_name":"Bash","tool_input":{"command":"go test"}}`), &clOut)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	var clResp struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(clOut.Bytes(), &clResp); err != nil {
		t.Fatalf("decode claude preempt (%q): %v", clOut.String(), err)
	}
	if clResp.HookSpecificOutput.PermissionDecision != "deny" ||
		!strings.Contains(clResp.HookSpecificOutput.PermissionDecisionReason, "[MOBIUS PREEMPT]") {
		t.Fatalf("expected Claude PreToolUse deny with [MOBIUS PREEMPT], got %+v", clResp)
	}

	// agy PREEMPT on PreToolUse
	if _, err := eng.SendMessage(ctx, "s_agy_pre", "inner_mgr", domain.UrgencyPreempt, "P0 incident: checkpoint and yield"); err != nil {
		t.Fatalf("SendMessage agy preempt failed: %v", err)
	}
	var agyOut bytes.Buffer
	code = Run(ctx, Options{
		Harness:    "agy",
		Event:      "pre",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(`{"conversationId":"s_agy_pre","cwd":"/repo","toolCall":{"name":"run_command","args":{"CommandLine":"go test"}}}`), &agyOut)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	var agyResp map[string]any
	if err := json.Unmarshal(agyOut.Bytes(), &agyResp); err != nil {
		t.Fatalf("decode agy preempt (%q): %v", agyOut.String(), err)
	}
	if agyResp["decision"] != "deny" || !strings.Contains(agyResp["reason"].(string), "[MOBIUS PREEMPT]") {
		t.Fatalf("expected agy PreToolUse deny with [MOBIUS PREEMPT], got %+v", agyResp)
	}
}

func TestHookShim_InteractiveFailOpenWhenDaemonDown(t *testing.T) {
	ctx := context.Background()
	missingSock := filepath.Join(t.TempDir(), "does-not-exist.sock")

	// Claude interactive fail-open
	start := time.Now()
	var clOut bytes.Buffer
	code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "pre",
		SocketPath: missingSock,
		TimeoutMs:  50,
		Managed:    false,
	}, strings.NewReader(`{"session_id":"interactive_1","tool_name":"Read"}`), &clOut)
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("expected exit 0 fail-open, got %d", code)
	}
	if strings.TrimSpace(clOut.String()) != "" {
		t.Fatalf("expected empty stdout for Claude interactive fail-open, got %q", clOut.String())
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("expected fast fail-open, took %v", elapsed)
	}

	// agy interactive fail-open on PreToolUse -> {"decision":"allow"}
	var agyOut bytes.Buffer
	code = Run(ctx, Options{
		Harness:    "agy",
		Event:      "pre",
		SocketPath: missingSock,
		TimeoutMs:  50,
		Managed:    false,
	}, strings.NewReader(`{"conversationId":"interactive_2","toolCall":{"name":"read_file"}}`), &agyOut)
	if code != 0 {
		t.Fatalf("expected exit 0 fail-open for agy, got %d", code)
	}
	var resp map[string]any
	if err := json.Unmarshal(agyOut.Bytes(), &resp); err != nil || resp["decision"] != "allow" {
		t.Fatalf("expected {\"decision\":\"allow\"} for agy interactive fail-open, got %q", agyOut.String())
	}
}

func TestHookShim_ManagedFailClosedWhenDaemonDown(t *testing.T) {
	ctx := context.Background()
	missingSock := filepath.Join(t.TempDir(), "does-not-exist.sock")

	// agy managed fail-closed
	var agyOut bytes.Buffer
	code := Run(ctx, Options{
		Harness:      "agy",
		Event:        "pre",
		SocketPath:   missingSock,
		TimeoutMs:    50,
		Managed:      true,
		EnvSessionID: "managed_agy",
	}, strings.NewReader(`{"conversationId":"managed_agy","toolCall":{"name":"edit_file"}}`), &agyOut)
	if code != 0 {
		t.Fatalf("expected exit 0 with deny payload, got %d", code)
	}
	var agyResp map[string]any
	if err := json.Unmarshal(agyOut.Bytes(), &agyResp); err != nil {
		t.Fatalf("decode agy managed fail-closed (%q): %v", agyOut.String(), err)
	}
	if agyResp["decision"] != "deny" || !strings.Contains(agyResp["reason"].(string), "[MOBIUS MANAGED]") {
		t.Fatalf("expected agy managed deny, got %+v", agyResp)
	}

	// Claude managed fail-closed on PreToolUse
	var clOut bytes.Buffer
	code = Run(ctx, Options{
		Harness:      "claude",
		Event:        "pre",
		SocketPath:   missingSock,
		TimeoutMs:    50,
		Managed:      true,
		EnvSessionID: "managed_claude",
	}, strings.NewReader(`{"session_id":"managed_claude","tool_name":"Edit"}`), &clOut)
	if code != 0 {
		t.Fatalf("expected exit 0 with deny payload, got %d", code)
	}
	var clResp struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(clOut.Bytes(), &clResp); err != nil {
		t.Fatalf("decode claude managed fail-closed (%q): %v", clOut.String(), err)
	}
	if clResp.HookSpecificOutput.PermissionDecision != "deny" ||
		!strings.Contains(clResp.HookSpecificOutput.PermissionDecisionReason, "[MOBIUS MANAGED]") {
		t.Fatalf("expected Claude managed deny, got %+v", clResp)
	}
}

func TestHookShim_LockConflictAndNoSecretTelemetry(t *testing.T) {
	_, st, sockPath := setupHookDaemon(t)
	ctx := context.Background()

	if err := st.AcquireLock(ctx, "file:/repo/app:secret.go", "sess_holder", "t_hold", 10*time.Minute, time.Now().UTC()); err != nil {
		t.Fatalf("AcquireLock failed: %v", err)
	}

	// Send tool call with a fake secret in args/command — must never appear in persisted event log.
	payload := `{
		"session_id": "sess_intruder",
		"cwd": "/repo/app",
		"hook_event_name": "PreToolUse",
		"tool_name": "Edit",
		"tool_input": {
			"file_path": "/repo/app/secret.go",
			"new_string": "API_KEY=sk-live-SUPERSECRET999"
		}
	}`
	var out bytes.Buffer
	code := Run(ctx, Options{
		Harness:    "claude",
		Event:      "pre",
		SocketPath: sockPath,
		TimeoutMs:  200,
	}, strings.NewReader(payload), &out)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d", code)
	}
	if !strings.Contains(out.String(), "[MOBIUS LOCK CONFLICT]") {
		t.Fatalf("expected lock conflict deny, got %q", out.String())
	}

	events, err := st.EventsSince(ctx, 0, 0)
	if err != nil {
		t.Fatalf("EventsSince failed: %v", err)
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Payload), "SUPERSECRET999") {
			t.Fatalf("secret leaked into event payload: %s", string(ev.Payload))
		}
	}
}

func TestRunOuterGuard(t *testing.T) {
	check := func(t *testing.T, allowEnv, toolName, wantDecision string) {
		t.Helper()
		payload := `{"toolCall":{"id":"tc1","name":` + strconvQuote(toolName) + `,"args":{}},"hookEventName":"PreToolUse"}`
		var out bytes.Buffer
		code := RunOuterGuard(strings.NewReader(payload), &out, allowEnv)
		if code != 0 {
			t.Fatalf("tool=%q allow=%q: exit code = %d, want 0", toolName, allowEnv, code)
		}
		var resp map[string]any
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode outer guard output (%q): %v", out.String(), err)
		}
		if resp["decision"] != wantDecision {
			t.Fatalf("tool=%q allow=%q: decision = %q, want %q (raw=%s)", toolName, allowEnv, resp["decision"], wantDecision, out.String())
		}
	}

	// Grade / empty / none denies everything including mobius_submit.
	check(t, "", "mobius_submit", "deny")
	check(t, "none", "mobius_submit", "deny")
	check(t, "none", "mcp_clickup_list_tasks", "deny")

	// Built-in Agy tools are ALWAYS denied even if a server named "run" or wildcard tool is present!
	for _, builtin := range []string{
		"run_command", "read_file", "view_file", "write_file", "edit_file",
		"search_web", "list_dir", "find_by_name", "grep_search",
		"invoke_subagent", "define_subagent", "run_workflow", "swarm",
		"schedule", "manage_task", "browser_subagent", "browser_open",
	} {
		check(t, "mobius_submit,mobius_run_command,server:run,tool:*", builtin, "deny")
	}

	// Server named "run" only matches namespaced MCP tools, never run_command.
	check(t, "mobius_submit,server:run", "run_command", "deny")
	check(t, "mobius_submit,server:run", "mcp_run_query", "allow")
	check(t, "mobius_submit,server:run", "mcp__run__query", "allow")
	check(t, "mobius_submit,server:run", "run:query", "allow")
	check(t, "mobius_submit,server:run", "ext:run:query", "allow")

	// Mobius tools (both legacy "mobius" and non-colliding "mobius-outer" / normalized "mobius_outer").
	check(t, "mobius_submit", "mobius_submit", "allow")
	check(t, "mobius_submit", "mcp_mobius_mobius_submit", "allow")
	check(t, "mobius_submit", "mcp__mobius__mobius_submit", "allow")
	check(t, "mobius_submit", "mcp_mobius-outer_mobius_submit", "allow")
	check(t, "mobius_submit", "mcp__mobius-outer__mobius_submit", "allow")
	check(t, "mobius_submit", "mcp_mobius_outer_mobius_submit", "allow")
	check(t, "mobius_submit", "mcp__mobius_outer__mobius_submit", "allow")
	check(t, "mobius_submit", "mobius-outer:mobius_submit", "allow")
	check(t, "mobius_submit", "ext:mobius-outer:mobius_submit", "allow")
	check(t, "mobius_submit", "mobius_run_command", "deny")
	check(t, "mobius_submit", "mcp_mobius-outer_mobius_run_command", "deny")
	check(t, "mobius_submit,mobius_run_command", "mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mcp_mobius_mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mcp_mobius-outer_mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mcp__mobius-outer__mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mcp_mobius_outer_mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mcp__mobius_outer__mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "mobius-outer:mobius_run_command", "allow")
	check(t, "mobius_submit,mobius_run_command", "ext:mobius-outer:mobius_run_command", "allow")
	// Inner-loop tools on global mobius remain denied.
	check(t, "mobius_submit,mobius_run_command", "mcp_mobius_claim_task", "deny")
	check(t, "mobius_submit,mobius_run_command", "mcp__mobius__send_message", "deny")
	check(t, "mobius_submit,mobius_run_command", "mobius:claim_task", "deny")

	// Declared vs undeclared MCP servers.
	check(t, "mobius_submit,server:clickup", "mcp_clickup_get_tasks", "allow")
	check(t, "mobius_submit,server:clickup", "mcp_linear_get_issues", "deny")
	check(t, "mobius_submit,tool:clickup:get_*", "clickup:get_tasks", "allow")
	check(t, "mobius_submit,tool:clickup:get_*", "clickup:delete_task", "deny")
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
