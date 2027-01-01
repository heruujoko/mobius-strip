package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/ipc"
)

const (
	defaultTimeoutMs  = 50
	maxHookStdinBytes = 2 << 20
)

type Options struct {
	Harness      string
	Event        string
	SocketPath   string
	TimeoutMs    int
	Managed      bool
	EnvSessionID string
	EnvArsenalID string
	EnvTaskID    string
}

type agyPayload struct {
	ToolCall struct {
		ID   string         `json:"id"`
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
	CWD            string   `json:"cwd"`
	HookEventName  string   `json:"hookEventName"`
	WorkspacePaths []string `json:"workspacePaths"`
	ConversationID string   `json:"conversationId"`
	ModelName      string   `json:"modelName"`
	StepIdx        int      `json:"stepIdx"`
}

type claudePayload struct {
	SessionID     string         `json:"session_id"`
	CWD           string         `json:"cwd"`
	HookEventName string         `json:"hook_event_name"`
	ToolName      string         `json:"tool_name"`
	ToolInput     map[string]any `json:"tool_input"`
}

type agyDecisionOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

type claudePreToolOutput struct {
	HookSpecificOutput claudePreSpecific `json:"hookSpecificOutput"`
}

type claudePreSpecific struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
	AdditionalContext        string `json:"additionalContext,omitempty"`
}

type claudePostToolOutput struct {
	HookSpecificOutput claudePostSpecific `json:"hookSpecificOutput"`
}

type claudePostSpecific struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext,omitempty"`
}

type claudeBlockOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

type parsedHookInput struct {
	SessionID  string
	RepoRoot   string
	ToolName   string
	WritePaths []string
}

func Run(ctx context.Context, opts Options, stdin io.Reader, stdout io.Writer) int {
	harness := normalizeHarness(opts.Harness)
	event := normalizeEvent(opts.Event)
	timeoutMs := opts.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = defaultTimeoutMs
	}

	raw, err := io.ReadAll(io.LimitReader(stdin, maxHookStdinBytes))
	if err != nil {
		return writeFallback(stdout, harness, event, opts.Managed, "[MOBIUS MANAGED] failed to read hook stdin; pausing run")
	}

	parsed := parsePayload(harness, raw, opts)
	if parsed.SessionID == "" {
		return writeFallback(stdout, harness, event, opts.Managed, "[MOBIUS MANAGED] missing session id; pausing run")
	}

	mode := domain.SessionModeInteractive
	if opts.Managed {
		mode = domain.SessionModeHeadless
	}

	req := engine.ToolActivityInput{
		SessionID:  parsed.SessionID,
		Harness:    harness,
		Mode:       mode,
		Role:       domain.SessionRoleWorker,
		ArsenalID:  strings.TrimSpace(opts.EnvArsenalID),
		TaskID:     strings.TrimSpace(opts.EnvTaskID),
		RepoRoot:   parsed.RepoRoot,
		Event:      event,
		ToolName:   parsed.ToolName,
		WritePaths: parsed.WritePaths,
		PopMode:    popModeFor(harness, event),
	}

	timeout := time.Duration(timeoutMs) * time.Millisecond
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client := ipc.NewUnixClient(opts.SocketPath, timeout)
	res, err := client.Hook(callCtx, req)
	if err != nil {
		return writeFallback(stdout, harness, event, opts.Managed, "[MOBIUS MANAGED] daemon unreachable; pausing run")
	}

	return writeDecision(stdout, harness, event, res)
}

func parsePayload(harness string, raw []byte, opts Options) parsedHookInput {
	trimmed := bytes.TrimSpace(raw)
	out := parsedHookInput{
		SessionID: strings.TrimSpace(opts.EnvSessionID),
	}
	if len(trimmed) == 0 {
		return out
	}

	switch harness {
	case "agy":
		var p agyPayload
		if json.Unmarshal(trimmed, &p) == nil {
			if out.SessionID == "" {
				out.SessionID = strings.TrimSpace(p.ConversationID)
			}
			out.RepoRoot = strings.TrimSpace(p.CWD)
			if out.RepoRoot == "" && len(p.WorkspacePaths) > 0 {
				out.RepoRoot = strings.TrimSpace(p.WorkspacePaths[0])
			}
			out.ToolName = strings.TrimSpace(p.ToolCall.Name)
			out.WritePaths = extractAgyWritePaths(out.ToolName, p.ToolCall.Args)
		}
	default:
		var p claudePayload
		if json.Unmarshal(trimmed, &p) == nil {
			if out.SessionID == "" {
				out.SessionID = strings.TrimSpace(p.SessionID)
			}
			out.RepoRoot = strings.TrimSpace(p.CWD)
			out.ToolName = strings.TrimSpace(p.ToolName)
			out.WritePaths = extractClaudeWritePaths(out.ToolName, p.ToolInput)
		}
	}

	return out
}

func extractAgyWritePaths(toolName string, args map[string]any) []string {
	if len(args) == 0 {
		return nil
	}
	switch strings.ToLower(toolName) {
	case "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "multi_edit":
	default:
		return nil
	}
	return extractPathKeys(args, "Path", "TargetFile", "path", "file_path")
}

func extractClaudeWritePaths(toolName string, input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	switch toolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
	default:
		return nil
	}
	return extractPathKeys(input, "file_path", "path", "notebook_path")
}

func extractPathKeys(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					return []string{s}
				}
			}
		}
	}
	return nil
}

func popModeFor(harness, event string) string {
	switch harness {
	case "agy":
		if event == "post" {
			return engine.PopModeNone
		}
		return engine.PopModeAll
	default: // claude
		if event == "post" {
			return engine.PopModeAll
		}
		return engine.PopModePreemptOnly
	}
}

func writeFallback(w io.Writer, harness, event string, managed bool, managedReason string) int {
	if managed {
		writeDeny(w, harness, event, managedReason)
		return 0
	}
	writeAllow(w, harness, event)
	return 0
}

func writeDecision(w io.Writer, harness, event string, res engine.ToolActivityResult) int {
	if event == "pre" && res.LockConflict != nil {
		reason := fmt.Sprintf("[MOBIUS LOCK CONFLICT] %s is held by session %s",
			res.LockConflict.ResourceKey, res.LockConflict.OwnerSession)
		if res.LockConflict.TaskID != "" {
			reason += fmt.Sprintf(" (task %s)", res.LockConflict.TaskID)
		}
		reason += fmt.Sprintf(" until %s", res.LockConflict.ExpiresAt.UTC().Format(time.RFC3339))
		writeDeny(w, harness, event, reason)
		return 0
	}

	if res.UrgentMessage != nil {
		msg := res.UrgentMessage
		switch msg.Urgency {
		case domain.UrgencyPreempt:
			text := "[MOBIUS PREEMPT] " + msg.Body
			if event == "pre" {
				writeDeny(w, harness, event, text)
				return 0
			}
			writeContext(w, harness, event, text)
			return 0
		case domain.UrgencySteer:
			text := "[MOBIUS STEER] " + msg.Body
			if harness == "agy" {
				writeDeny(w, harness, event, text)
				return 0
			}
			writeContext(w, harness, event, text)
			return 0
		}
	}

	writeAllow(w, harness, event)
	return 0
}

func writeAllow(w io.Writer, harness, event string) {
	if harness == "agy" && event == "pre" {
		_ = json.NewEncoder(w).Encode(agyDecisionOutput{Decision: "allow"})
	}
}

func writeDeny(w io.Writer, harness, event, reason string) {
	if harness == "agy" {
		_ = json.NewEncoder(w).Encode(agyDecisionOutput{
			Decision: "deny",
			Reason:   reason,
		})
		return
	}
	if event == "pre" {
		_ = json.NewEncoder(w).Encode(claudePreToolOutput{
			HookSpecificOutput: claudePreSpecific{
				HookEventName:            "PreToolUse",
				PermissionDecision:       "deny",
				PermissionDecisionReason: reason,
			},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(claudeBlockOutput{
		Decision: "block",
		Reason:   reason,
	})
}

func writeContext(w io.Writer, harness, event, text string) {
	if harness == "agy" {
		_ = json.NewEncoder(w).Encode(agyDecisionOutput{
			Decision: "deny",
			Reason:   text,
		})
		return
	}
	if event == "post" {
		_ = json.NewEncoder(w).Encode(claudePostToolOutput{
			HookSpecificOutput: claudePostSpecific{
				HookEventName:     "PostToolUse",
				AdditionalContext: text,
			},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(claudePreToolOutput{
		HookSpecificOutput: claudePreSpecific{
			HookEventName:     "PreToolUse",
			AdditionalContext: text,
		},
	})
}

func normalizeHarness(h string) string {
	switch strings.ToLower(strings.TrimSpace(h)) {
	case "agy", "antigravity":
		return "agy"
	default:
		return "claude"
	}
}

func normalizeEvent(ev string) string {
	switch strings.ToLower(strings.TrimSpace(ev)) {
	case "post", "posttooluse", "post_tool_use":
		return "post"
	default:
		return "pre"
	}
}

var agyBuiltinTools = map[string]bool{
	"run_command":                true,
	"read_file":                  true,
	"view_file":                  true,
	"write_file":                 true,
	"edit_file":                  true,
	"search_web":                 true,
	"list_dir":                   true,
	"find_by_name":               true,
	"grep_search":                true,
	"invoke_subagent":            true,
	"define_subagent":            true,
	"run_workflow":               true,
	"swarm":                      true,
	"schedule":                   true,
	"manage_task":                true,
	"write_to_file":              true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
	"multi_edit":                 true,
	"ask_question":               true,
	"update_steps":               true,
	"send_message":               true,
	"manage_subagents":           true,
	"command_status":             true,
	"send_command_input":         true,
	"read_terminal":              true,
}

func isDeniedAgyBuiltin(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if agyBuiltinTools[lower] {
		return true
	}
	return strings.HasPrefix(lower, "browser_")
}

// RunOuterGuard enforces the outer-loop tool allowlist for Agy PreToolUse hooks.
// Built-in Agy tools are always denied first, and empty/"none" allowEnv denies
// every tool.
func RunOuterGuard(stdin io.Reader, stdout io.Writer, allowEnv string) int {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxHookStdinBytes))
	if err != nil {
		writeDeny(stdout, "agy", "pre", "[MOBIUS OUTER GUARD] failed to read hook stdin")
		return 0
	}
	var payload struct {
		ToolCall struct {
			Name string `json:"name"`
		} `json:"toolCall"`
		ToolName string `json:"tool_name"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(raw), &payload)
	toolName := strings.TrimSpace(payload.ToolCall.Name)
	if toolName == "" {
		toolName = strings.TrimSpace(payload.ToolName)
	}
	if toolName == "" {
		writeDeny(stdout, "agy", "pre", "[MOBIUS OUTER GUARD] missing tool name")
		return 0
	}

	if isDeniedAgyBuiltin(toolName) {
		writeDeny(stdout, "agy", "pre", fmt.Sprintf("[MOBIUS OUTER GUARD] built-in tool %q is denied in outer runs", toolName))
		return 0
	}

	allowTrim := strings.TrimSpace(allowEnv)
	if allowTrim == "" || strings.EqualFold(allowTrim, "none") {
		writeDeny(stdout, "agy", "pre", fmt.Sprintf("[MOBIUS OUTER GUARD] tool %q is not allowed in this outer run", toolName))
		return 0
	}

	for _, rawTok := range strings.Split(allowTrim, ",") {
		tok := strings.TrimSpace(rawTok)
		if tok == "" {
			continue
		}
		if matchOuterAllowToken(tok, toolName) {
			writeAllow(stdout, "agy", "pre")
			return 0
		}
	}

	writeDeny(stdout, "agy", "pre", fmt.Sprintf("[MOBIUS OUTER GUARD] tool %q is not allowed in this outer run", toolName))
	return 0
}

func matchOuterAllowToken(tok, toolName string) bool {
	switch tok {
	case "mobius_submit":
		return matchMobiusTool("mobius_submit", toolName)
	case "mobius_run_command":
		return matchMobiusTool("mobius_run_command", toolName)
	}
	if srv, ok := strings.CutPrefix(tok, "server:"); ok {
		srv = strings.TrimSpace(srv)
		if srv == "" {
			return false
		}
		return strings.HasPrefix(toolName, "mcp_"+srv+"_") ||
			strings.HasPrefix(toolName, "mcp__"+srv+"__") ||
			strings.HasPrefix(toolName, srv+":") ||
			strings.Contains(toolName, ":"+srv+":")
	}
	pat := strings.TrimPrefix(tok, "tool:")
	pat = strings.TrimSpace(pat)
	if pat == "" {
		return false
	}
	return globMatch(pat, toolName)
}

func matchMobiusTool(want, toolName string) bool {
	if toolName == want {
		return true
	}
	for _, srv := range []string{"mobius", "mobius-outer", "mobius_outer"} {
		if toolName == "mcp_"+srv+"_"+want ||
			toolName == "mcp__"+srv+"__"+want ||
			toolName == srv+":"+want ||
			strings.HasSuffix(toolName, ":"+srv+":"+want) {
			return true
		}
	}
	return false
}

func globMatch(pattern, s string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == s
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rest := s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(rest, parts[i])
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(parts[i]):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}
