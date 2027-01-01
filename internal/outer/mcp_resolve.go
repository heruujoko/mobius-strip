package outer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type resolvedMCP struct {
	ClaudeMCPConfig string
	CodexConfig     []string
	AgyMCPConfig    string
}

func resolveUserMCP(home, harness string, declared []string, mobiusBin, runID, socketPath string) (resolvedMCP, error) {
	mobiusServer := map[string]any{
		"command": mobiusBin,
		"args":    []string{"mcp", "--ingester-run", runID, "--socket", socketPath},
	}

	cleaned := make([]string, 0, len(declared))
	seen := map[string]bool{}
	for _, raw := range declared {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		if name == "mobius" {
			return resolvedMCP{}, safeError{message: `MCP server name "mobius" is reserved; remove it from mcp_servers`}
		}
		seen[name] = true
		cleaned = append(cleaned, name)
	}

	var out resolvedMCP

	switch harness {
	case "claude", "":
		servers := map[string]any{"mobius": mobiusServer}
		if len(cleaned) > 0 {
			userServers, err := loadClaudeMCPServers(home)
			if err != nil {
				return resolvedMCP{}, err
			}
			for _, name := range cleaned {
				cfg, ok := userServers[name]
				if !ok {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is not configured for claude; configure it in ~/.claude.json (or ~/.claude/mcp.json) and retry", name)}
				}
				if isDisabledMCP(cfg) {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is disabled in claude config; enable it and retry", name)}
				}
				servers[name] = cfg
			}
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return resolvedMCP{}, safeError{message: "cannot configure fetch tools; check service settings"}
		}
		out.ClaudeMCPConfig = string(raw)

	case "codex":
		mobiusArgs, err := formatTOMLArray([]any{"mcp", "--ingester-run", runID, "--socket", socketPath})
		if err != nil {
			return resolvedMCP{}, safeError{message: "cannot configure codex fetch tools; check service settings"}
		}
		var entries []string
		entries = append(entries,
			"mcp_servers.mobius.command="+strconv.Quote(mobiusBin),
			"mcp_servers.mobius.args="+mobiusArgs,
		)
		if len(cleaned) > 0 {
			userServers, displayPath, err := loadCodexMCPServers(home)
			if err != nil {
				return resolvedMCP{}, err
			}
			for _, name := range cleaned {
				rawTbl, ok := userServers[name]
				if !ok {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is not configured for codex; add [mcp_servers.%s] in %s and retry", name, name, displayPath)}
				}
				tbl, ok := rawTbl.(map[string]any)
				if !ok {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q in %s must be a TOML table", name, displayPath)}
				}
				if en, ok := tbl["enabled"].(bool); ok && !en {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is disabled in codex config; set enabled = true and retry", name)}
				}
				flat, err := flattenCodexMCP("mcp_servers."+formatTOMLKey(name), tbl)
				if err != nil {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q in %s has an unsupported configuration value", name, displayPath)}
				}
				entries = append(entries, flat...)
			}
		}
		out.CodexConfig = entries

	case "agy":
		if len(cleaned) > 0 {
			userServers, err := loadAgyMCPServers(home)
			if err != nil {
				return resolvedMCP{}, err
			}
			for _, name := range cleaned {
				cfg, ok := userServers[name]
				if !ok {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is not configured for agy; add it to ~/.gemini/config/mcp_config.json and retry", name)}
				}
				if isDisabledMCP(cfg) {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q is disabled in agy config; enable it and retry", name)}
				}
			}
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"mobius": mobiusServer}})
		if err != nil {
			return resolvedMCP{}, safeError{message: "cannot configure agy fetch tools; check service settings"}
		}
		out.AgyMCPConfig = string(raw)

	default:
		return resolvedMCP{}, safeError{message: fmt.Sprintf("unsupported harness %q; set harness to claude, codex, or agy", harness)}
	}

	return out, nil
}

func loadClaudeMCPServers(home string) (map[string]any, error) {
	merged := map[string]any{}
	paths := []string{
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".claude", "mcp.json"),
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, safeError{message: "cannot read claude MCP configuration; check file permissions"}
		}
		if len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		var doc struct {
			MCPServers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, safeError{message: fmt.Sprintf("invalid JSON in %s; fix claude MCP configuration", filepath.Base(p))}
		}
		for k, v := range doc.MCPServers {
			merged[k] = v
		}
	}
	return merged, nil
}

func loadCodexMCPServers(home string) (map[string]any, string, error) {
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	displayPath := "~/.codex/config.toml"
	cfgPath := filepath.Join(home, ".codex", "config.toml")
	if codexHome != "" {
		cfgPath = filepath.Join(codexHome, "config.toml")
		displayPath = "$CODEX_HOME/config.toml"
	}
	data, err := os.ReadFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, displayPath, nil
	}
	if err != nil {
		return nil, displayPath, safeError{message: fmt.Sprintf("cannot read %s; check file permissions", displayPath)}
	}
	var doc map[string]any
	if err := toml.Unmarshal(data, &doc); err != nil {
		return nil, displayPath, safeError{message: fmt.Sprintf("invalid TOML in %s; fix codex configuration", displayPath)}
	}
	raw, ok := doc["mcp_servers"]
	if !ok {
		return map[string]any{}, displayPath, nil
	}
	servers, ok := raw.(map[string]any)
	if !ok {
		return nil, displayPath, safeError{message: fmt.Sprintf("[mcp_servers] in %s must be a table", displayPath)}
	}
	return servers, displayPath, nil
}

func loadAgyMCPServers(home string) (map[string]any, error) {
	cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	data, err := os.ReadFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, safeError{message: "cannot read ~/.gemini/config/mcp_config.json; check file permissions"}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	var doc struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, safeError{message: "invalid JSON in ~/.gemini/config/mcp_config.json; fix agy MCP configuration"}
	}
	if doc.MCPServers == nil {
		return map[string]any{}, nil
	}
	return doc.MCPServers, nil
}

func isDisabledMCP(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	if d, ok := m["disabled"].(bool); ok && d {
		return true
	}
	if e, ok := m["enabled"].(bool); ok && !e {
		return true
	}
	return false
}

func flattenCodexMCP(prefix string, tbl map[string]any) ([]string, error) {
	keys := make([]string, 0, len(tbl))
	for k := range tbl {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []string
	for _, k := range keys {
		fullKey := prefix + "." + formatTOMLKey(k)
		v := tbl[k]
		if sub, ok := v.(map[string]any); ok {
			nested, err := flattenCodexMCP(fullKey, sub)
			if err != nil {
				return nil, err
			}
			out = append(out, nested...)
			continue
		}
		formatted, err := formatTOMLValue(v)
		if err != nil {
			return nil, err
		}
		out = append(out, fullKey+"="+formatted)
	}
	return out, nil
}

func formatTOMLKey(k string) string {
	if k == "" {
		return `""`
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return strconv.Quote(k)
		}
	}
	return k
}

func formatTOMLValue(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return strconv.Quote(x), nil
	case bool:
		return strconv.FormatBool(x), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case []any:
		return formatTOMLArray(x)
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		return formatTOMLArray(items)
	default:
		return "", fmt.Errorf("unsupported TOML value type %T", v)
	}
}

func formatTOMLArray(items []any) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	parts := make([]string, 0, len(items))
	for _, it := range items {
		formatted, err := formatTOMLValue(it)
		if err != nil {
			return "", err
		}
		parts = append(parts, formatted)
	}
	return "[" + strings.Join(parts, ", ") + "]", nil
}
