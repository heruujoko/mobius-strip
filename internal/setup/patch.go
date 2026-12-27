package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	claudeHookMarker = "hook --harness claude"
	agyHookTopKey    = "mobius-strip"
	mcpServerKey     = "mobius"
	hookTimeoutSec   = 5
	wireCmdTimeout   = 15 * time.Second
)

// PatchResult describes a single planned or applied config/CLI mutation.
type PatchResult struct {
	Path       string `json:"path"`
	Action     string `json:"action"`
	Changed    bool   `json:"changed"`
	BackupPath string `json:"backup_path,omitempty"`
	Preview    string `json:"preview,omitempty"`
}

// ApplyJSONPatch reads path (if present), applies mutator to the decoded JSON object,
// creates a timestamped .bak.<YYYYMMDD-HHMMSS> backup, validates the output JSON, and
// atomically replaces the file. Unrelated keys are always preserved.
func ApplyJSONPatch(
	path string,
	perm os.FileMode,
	mutator func(doc map[string]any) (changed bool, err error),
	dryRun bool,
	nowFn func() time.Time,
) (PatchResult, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	res := PatchResult{
		Path:   path,
		Action: "patch_json",
	}

	var (
		origBytes  []byte
		exists     bool
		targetPerm = perm
		doc        = map[string]any{}
	)

	fi, statErr := os.Stat(path)
	if statErr == nil {
		exists = true
		targetPerm = fi.Mode().Perm()
		var readErr error
		origBytes, readErr = os.ReadFile(path)
		if readErr != nil {
			return res, fmt.Errorf("read %s: %w", path, readErr)
		}
		if len(bytes.TrimSpace(origBytes)) > 0 {
			if err := json.Unmarshal(origBytes, &doc); err != nil {
				return res, fmt.Errorf("parse existing JSON in %s (refusing to overwrite): %w", path, err)
			}
			if doc == nil {
				return res, fmt.Errorf("existing JSON in %s must be an object (refusing to overwrite)", path)
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return res, fmt.Errorf("stat %s: %w", path, statErr)
	}

	beforeSnapshot := snapshotTopKeys(doc)

	changed, err := mutator(doc)
	if err != nil {
		return res, err
	}
	if !changed {
		res.Changed = false
		return res, nil
	}

	res.Changed = true
	res.Preview = buildJSONPreview(beforeSnapshot, doc)

	outBytes, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return res, fmt.Errorf("marshal patched JSON for %s: %w", path, err)
	}
	outBytes = append(outBytes, '\n')
	if !json.Valid(outBytes) {
		return res, fmt.Errorf("patched JSON for %s failed validity check", path)
	}

	if dryRun {
		return res, nil
	}

	if exists {
		bakPath, err := writeBackupFile(path, origBytes, targetPerm, nowFn())
		if err != nil {
			return res, err
		}
		res.BackupPath = bakPath
	}

	if err := writeFileAtomic(path, outBytes, targetPerm); err != nil {
		return res, err
	}
	return res, nil
}

func snapshotTopKeys(doc map[string]any) map[string]string {
	out := make(map[string]string, len(doc))
	for k, v := range doc {
		b, err := json.Marshal(v)
		if err == nil {
			out[k] = string(b)
		}
	}
	return out
}

func buildJSONPreview(before map[string]string, after map[string]any) string {
	keySet := map[string]struct{}{}
	for k := range before {
		keySet[k] = struct{}{}
	}
	for k := range after {
		keySet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		prev, hadPrev := before[k]
		val, hasAfter := after[k]
		if !hasAfter {
			fmt.Fprintf(&b, "- %s: %s\n", k, prev)
			continue
		}
		rawAfter, err := json.MarshalIndent(val, "  ", "  ")
		if err != nil {
			continue
		}
		compactAfter, _ := json.Marshal(val)
		if !hadPrev {
			fmt.Fprintf(&b, "+ %s: %s\n", k, string(rawAfter))
		} else if prev != string(compactAfter) {
			fmt.Fprintf(&b, "~ %s: %s\n", k, string(rawAfter))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func writeBackupFile(path string, data []byte, perm os.FileMode, now time.Time) (string, error) {
	ts := now.UTC().Format("20060102-150405")
	base := fmt.Sprintf("%s.bak.%s", path, ts)
	candidate := base
	for i := 1; i <= 1000; i++ {
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			if err := writeFileAtomic(candidate, data, perm); err != nil {
				return "", fmt.Errorf("write backup %s: %w", candidate, err)
			}
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
	return "", fmt.Errorf("could not allocate unique backup path for %s", path)
}

func backupFile(path string, nowFn func() time.Time) (string, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return writeBackupFile(path, data, fi.Mode().Perm(), nowFn())
}

// WireClaude registers the Mobius MCP server via `claude mcp add -s user` and
// idempotently merges PreToolUse/PostToolUse hooks into <homeDir>/.claude/settings.json.
func WireClaude(
	ctx context.Context,
	homeDir, mobiusCmd string,
	runner CmdRunner,
	dryRun bool,
	nowFn func() time.Time,
) ([]PatchResult, error) {
	if runner == nil {
		runner = OSCmdRunner{}
	}
	if strings.TrimSpace(mobiusCmd) == "" {
		mobiusCmd = "mobius"
	}

	var results []PatchResult
	mcpArgs := []string{"mcp", "add", "-s", "user", mcpServerKey, "--", mobiusCmd, "mcp"}
	mcpCmdLine := "claude " + strings.Join(mcpArgs, " ")
	mcpRes := PatchResult{
		Path:    "claude mcp (user scope)",
		Action:  "claude_mcp_add",
		Changed: true,
		Preview: mcpCmdLine,
	}
	if !dryRun {
		if _, err := runner.LookPath("claude"); err == nil {
			cmdCtx, cancel := context.WithTimeout(ctx, wireCmdTimeout)
			stdout, stderr, err := runner.Run(cmdCtx, "claude", mcpArgs...)
			cancel()
			if err != nil {
				// Treat "already exists" as benign/unchanged if Claude reports it.
				combined := strings.ToLower(stdout + " " + stderr)
				if strings.Contains(combined, "already exists") {
					mcpRes.Changed = false
				} else {
					return results, fmt.Errorf("run %q: %w (%s)", mcpCmdLine, err, strings.TrimSpace(stderr))
				}
			}
		} else {
			mcpRes.Changed = false
			mcpRes.Preview = "claude CLI not on PATH; skipped MCP registration"
		}
	}
	results = append(results, mcpRes)

	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")
	preCmd := hookCommand(mobiusCmd, "claude", "pre")
	postCmd := hookCommand(mobiusCmd, "claude", "post")
	hookRes, err := ApplyJSONPatch(settingsPath, 0o644, func(doc map[string]any) (bool, error) {
		hooksObj := ensureMap(doc, "hooks")
		c1 := upsertClaudeHook(hooksObj, "PreToolUse", preCmd)
		c2 := upsertClaudeHook(hooksObj, "PostToolUse", postCmd)
		return c1 || c2, nil
	}, dryRun, nowFn)
	if err != nil {
		return results, err
	}
	hookRes.Action = "claude_hooks_merge"
	if hookRes.Changed {
		hookRes.Preview = fmt.Sprintf("+ hooks.PreToolUse: %s\n+ hooks.PostToolUse: %s", preCmd, postCmd)
	}
	results = append(results, hookRes)
	return results, nil
}

// UnwireClaude removes the Mobius MCP server via `claude mcp remove -s user` and
// removes only Mobius-owned hook entries from <homeDir>/.claude/settings.json.
func UnwireClaude(
	ctx context.Context,
	homeDir string,
	runner CmdRunner,
	dryRun bool,
	nowFn func() time.Time,
) ([]PatchResult, error) {
	if runner == nil {
		runner = OSCmdRunner{}
	}

	var results []PatchResult
	if _, err := runner.LookPath("claude"); err == nil {
		mcpArgs := []string{"mcp", "remove", "-s", "user", mcpServerKey}
		mcpRes := PatchResult{
			Path:    "claude mcp (user scope)",
			Action:  "claude_mcp_remove",
			Changed: true,
			Preview: "claude " + strings.Join(mcpArgs, " "),
		}
		if !dryRun {
			cmdCtx, cancel := context.WithTimeout(ctx, wireCmdTimeout)
			stdout, stderr, err := runner.Run(cmdCtx, "claude", mcpArgs...)
			cancel()
			if err != nil {
				combined := strings.ToLower(stdout + " " + stderr)
				if strings.Contains(combined, "not found") || strings.Contains(combined, "no mcp server") {
					mcpRes.Changed = false
				} else {
					return results, fmt.Errorf("run claude mcp remove: %w (%s)", err, strings.TrimSpace(stderr))
				}
			}
		}
		results = append(results, mcpRes)
	}

	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")
	if _, err := os.Stat(settingsPath); err == nil {
		hookRes, err := ApplyJSONPatch(settingsPath, 0o644, func(doc map[string]any) (bool, error) {
			hooksRaw, ok := doc["hooks"].(map[string]any)
			if !ok {
				return false, nil
			}
			c1 := removeClaudeHook(hooksRaw, "PreToolUse")
			c2 := removeClaudeHook(hooksRaw, "PostToolUse")
			if (c1 || c2) && len(hooksRaw) == 0 {
				delete(doc, "hooks")
			}
			return c1 || c2, nil
		}, dryRun, nowFn)
		if err != nil {
			return results, err
		}
		hookRes.Action = "claude_hooks_remove"
		if hookRes.Changed {
			hookRes.Preview = "- hooks: entries matching " + claudeHookMarker
		}
		results = append(results, hookRes)
	}
	return results, nil
}

// WireAgy idempotently registers Mobius MCP in ~/.gemini/config/mcp_config.json
// (and ~/.gemini/antigravity/mcp_config.json if that file already exists) and
// merges the "mobius-strip" hook block into ~/.gemini/config/hooks.json.
func WireAgy(homeDir, mobiusCmd string, dryRun bool, nowFn func() time.Time) ([]PatchResult, error) {
	if strings.TrimSpace(mobiusCmd) == "" {
		mobiusCmd = "mobius"
	}

	var results []PatchResult
	mcpPaths := []string{filepath.Join(homeDir, ".gemini", "config", "mcp_config.json")}
	altMCPPath := filepath.Join(homeDir, ".gemini", "antigravity", "mcp_config.json")
	if _, err := os.Stat(altMCPPath); err == nil {
		mcpPaths = append(mcpPaths, altMCPPath)
	}

	for _, p := range mcpPaths {
		res, err := ApplyJSONPatch(p, 0o644, func(doc map[string]any) (bool, error) {
			servers := ensureMap(doc, "mcpServers")
			desired := map[string]any{
				"command": mobiusCmd,
				"args":    []any{"mcp"},
			}
			if existing, ok := servers[mcpServerKey]; ok && jsonEqual(existing, desired) {
				return false, nil
			}
			servers[mcpServerKey] = desired
			return true, nil
		}, dryRun, nowFn)
		if err != nil {
			return results, err
		}
		res.Action = "agy_mcp_merge"
		if res.Changed {
			res.Preview = fmt.Sprintf("+ mcpServers.%s: {\"command\": %q, \"args\": [\"mcp\"]}", mcpServerKey, mobiusCmd)
		}
		results = append(results, res)
	}

	hooksPath := filepath.Join(homeDir, ".gemini", "config", "hooks.json")
	preCmd := hookCommand(mobiusCmd, "agy", "pre")
	postCmd := hookCommand(mobiusCmd, "agy", "post")
	hooksRes, err := ApplyJSONPatch(hooksPath, 0o644, func(doc map[string]any) (bool, error) {
		desired := map[string]any{
			"PreToolUse": []any{
				map[string]any{
					"matcher": "*",
					"hooks": []any{
						map[string]any{
							"type":    "command",
							"command": preCmd,
							"timeout": hookTimeoutSec,
						},
					},
				},
			},
			"PostToolUse": []any{
				map[string]any{
					"matcher": "*",
					"hooks": []any{
						map[string]any{
							"type":    "command",
							"command": postCmd,
							"timeout": hookTimeoutSec,
						},
					},
				},
			},
		}
		if existing, ok := doc[agyHookTopKey]; ok && jsonEqual(existing, desired) {
			return false, nil
		}
		doc[agyHookTopKey] = desired
		return true, nil
	}, dryRun, nowFn)
	if err != nil {
		return results, err
	}
	hooksRes.Action = "agy_hooks_merge"
	if hooksRes.Changed {
		hooksRes.Preview = fmt.Sprintf("+ %s.PreToolUse: %s\n+ %s.PostToolUse: %s", agyHookTopKey, preCmd, agyHookTopKey, postCmd)
	}
	results = append(results, hooksRes)
	return results, nil
}

// UnwireAgy removes only mcpServers.mobius from existing agy mcp_config.json files
// and only the top-level "mobius-strip" key from ~/.gemini/config/hooks.json.
func UnwireAgy(homeDir string, dryRun bool, nowFn func() time.Time) ([]PatchResult, error) {
	var results []PatchResult
	mcpCandidates := []string{
		filepath.Join(homeDir, ".gemini", "config", "mcp_config.json"),
		filepath.Join(homeDir, ".gemini", "antigravity", "mcp_config.json"),
	}
	for _, p := range mcpCandidates {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		res, err := ApplyJSONPatch(p, 0o644, func(doc map[string]any) (bool, error) {
			servers, ok := doc["mcpServers"].(map[string]any)
			if !ok {
				return false, nil
			}
			if _, exists := servers[mcpServerKey]; !exists {
				return false, nil
			}
			delete(servers, mcpServerKey)
			return true, nil
		}, dryRun, nowFn)
		if err != nil {
			return results, err
		}
		res.Action = "agy_mcp_remove"
		if res.Changed {
			res.Preview = fmt.Sprintf("- mcpServers.%s", mcpServerKey)
		}
		results = append(results, res)
	}

	hooksPath := filepath.Join(homeDir, ".gemini", "config", "hooks.json")
	if _, err := os.Stat(hooksPath); err == nil {
		res, err := ApplyJSONPatch(hooksPath, 0o644, func(doc map[string]any) (bool, error) {
			if _, exists := doc[agyHookTopKey]; !exists {
				return false, nil
			}
			delete(doc, agyHookTopKey)
			return true, nil
		}, dryRun, nowFn)
		if err != nil {
			return results, err
		}
		res.Action = "agy_hooks_remove"
		if res.Changed {
			res.Preview = "- " + agyHookTopKey
		}
		results = append(results, res)
	}
	return results, nil
}

func ensureMap(parent map[string]any, key string) map[string]any {
	if m, ok := parent[key].(map[string]any); ok && m != nil {
		return m
	}
	m := map[string]any{}
	parent[key] = m
	return m
}

func upsertClaudeHook(hooksObj map[string]any, eventName, command string) bool {
	var rules []any
	if existing, ok := hooksObj[eventName].([]any); ok {
		rules = existing
	}

	desiredEntry := map[string]any{
		"type":    "command",
		"command": command,
		"timeout": hookTimeoutSec,
	}

	found := false
	changed := false
	var deduped []any
	for _, r := range rules {
		ruleMap, ok := r.(map[string]any)
		if !ok {
			deduped = append(deduped, r)
			continue
		}
		nested, ok := ruleMap["hooks"].([]any)
		if !ok {
			deduped = append(deduped, r)
			continue
		}

		var newNested []any
		for _, h := range nested {
			hm, ok := h.(map[string]any)
			if !ok {
				newNested = append(newNested, h)
				continue
			}
			cmdStr, _ := hm["command"].(string)
			if strings.Contains(cmdStr, claudeHookMarker) {
				if !found {
					found = true
					if !jsonEqual(hm, desiredEntry) {
						changed = true
						newNested = append(newNested, desiredEntry)
					} else {
						newNested = append(newNested, hm)
					}
				} else {
					// Deduplicate duplicate Mobius hook entries.
					changed = true
				}
				continue
			}
			newNested = append(newNested, h)
		}

		if len(newNested) == 0 && len(nested) > 0 {
			changed = true
			continue
		}
		ruleMap["hooks"] = newNested
		deduped = append(deduped, ruleMap)
	}

	if !found {
		deduped = append(deduped, map[string]any{
			"matcher": "*",
			"hooks":   []any{desiredEntry},
		})
		changed = true
	}

	if changed {
		hooksObj[eventName] = deduped
	}
	return changed
}

func removeClaudeHook(hooksObj map[string]any, eventName string) bool {
	rules, ok := hooksObj[eventName].([]any)
	if !ok {
		return false
	}

	changed := false
	var kept []any
	for _, r := range rules {
		ruleMap, ok := r.(map[string]any)
		if !ok {
			kept = append(kept, r)
			continue
		}
		nested, ok := ruleMap["hooks"].([]any)
		if !ok {
			kept = append(kept, r)
			continue
		}

		var newNested []any
		removedHere := false
		for _, h := range nested {
			hm, ok := h.(map[string]any)
			if !ok {
				newNested = append(newNested, h)
				continue
			}
			cmdStr, _ := hm["command"].(string)
			if strings.Contains(cmdStr, claudeHookMarker) {
				changed = true
				removedHere = true
				continue
			}
			newNested = append(newNested, h)
		}

		if removedHere && len(newNested) == 0 {
			continue
		}
		ruleMap["hooks"] = newNested
		kept = append(kept, ruleMap)
	}

	if !changed {
		return false
	}
	if len(kept) == 0 {
		delete(hooksObj, eventName)
	} else {
		hooksObj[eventName] = kept
	}
	return true
}

func jsonEqual(a, b any) bool {
	ba, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}
