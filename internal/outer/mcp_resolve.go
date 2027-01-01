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
	CodexExtraEnv   []string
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
		if name == "mobius" || name == "mobius-outer" {
			return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server name %q is reserved; remove it from mcp_servers", name)}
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
		var (
			entries   []string
			extraEnv  []string
			hdrIdx    int
			bearerIdx int
		)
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
				sanitized, srvEnv, err := sanitizeCodexMCPTable(tbl, &hdrIdx, &bearerIdx)
				if err != nil {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q in %s has an unsupported configuration value", name, displayPath)}
				}
				flat, err := flattenCodexMCP("mcp_servers."+formatTOMLKey(name), sanitized)
				if err != nil {
					return resolvedMCP{}, safeError{message: fmt.Sprintf("MCP server %q in %s has an unsupported configuration value", name, displayPath)}
				}
				entries = append(entries, flat...)
				extraEnv = append(extraEnv, srvEnv...)
			}
		}
		out.CodexConfig = entries
		out.CodexExtraEnv = extraEnv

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
		raw, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"mobius-outer": mobiusServer}})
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

func sanitizeCodexMCPTable(tbl map[string]any, hdrIdx, bearerIdx *int) (map[string]any, []string, error) {
	sanitized := make(map[string]any, len(tbl))
	for k, v := range tbl {
		sanitized[k] = v
	}

	var extraEnv []string

	// Extract env map entries into child env + env_vars list (never on argv).
	if rawEnv, ok := sanitized["env"]; ok {
		envMap, ok := rawEnv.(map[string]any)
		if !ok {
			return nil, nil, errors.New("codex mcp env must be a table")
		}
		envVarsSet := map[string]bool{}
		if rawVars, hasVars := sanitized["env_vars"]; hasVars {
			existing, err := toStringSlice(rawVars)
			if err != nil {
				return nil, nil, err
			}
			for _, ev := range existing {
				envVarsSet[ev] = true
			}
		}
		envKeys := make([]string, 0, len(envMap))
		for k := range envMap {
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
		for _, k := range envKeys {
			val, ok := envMap[k].(string)
			if !ok {
				return nil, nil, errors.New("codex mcp env values must be strings")
			}
			extraEnv = append(extraEnv, k+"="+val)
			envVarsSet[k] = true
		}
		delete(sanitized, "env")
		if len(envVarsSet) > 0 {
			mergedVars := make([]string, 0, len(envVarsSet))
			for k := range envVarsSet {
				mergedVars = append(mergedVars, k)
			}
			sort.Strings(mergedVars)
			sanitized["env_vars"] = mergedVars
		}
	}

	// Extract http_headers entries into MOBIUS_MCP_HDR_<idx> + env_http_headers.
	if rawHdrs, ok := sanitized["http_headers"]; ok {
		hdrMap, ok := rawHdrs.(map[string]any)
		if !ok {
			return nil, nil, errors.New("codex mcp http_headers must be a table")
		}
		mergedEnvHdrs := map[string]any{}
		if rawEnvHdrs, hasEnvHdrs := sanitized["env_http_headers"]; hasEnvHdrs {
			existingMap, ok := rawEnvHdrs.(map[string]any)
			if !ok {
				return nil, nil, errors.New("codex mcp env_http_headers must be a table")
			}
			for hk, hv := range existingMap {
				mergedEnvHdrs[hk] = hv
			}
		}
		hdrKeys := make([]string, 0, len(hdrMap))
		for k := range hdrMap {
			hdrKeys = append(hdrKeys, k)
		}
		sort.Strings(hdrKeys)
		for _, hk := range hdrKeys {
			val, ok := hdrMap[hk].(string)
			if !ok {
				return nil, nil, errors.New("codex mcp http_headers values must be strings")
			}
			*hdrIdx++
			envName := fmt.Sprintf("MOBIUS_MCP_HDR_%d", *hdrIdx)
			extraEnv = append(extraEnv, envName+"="+val)
			mergedEnvHdrs[hk] = envName
		}
		delete(sanitized, "http_headers")
		if len(mergedEnvHdrs) > 0 {
			sanitized["env_http_headers"] = mergedEnvHdrs
		}
	}

	// Extract literal bearer_token into MOBIUS_MCP_BEARER_<idx> + bearer_token_env_var.
	if rawTok, ok := sanitized["bearer_token"]; ok {
		tok, ok := rawTok.(string)
		if !ok {
			return nil, nil, errors.New("codex mcp bearer_token must be a string")
		}
		delete(sanitized, "bearer_token")
		if tok != "" {
			*bearerIdx++
			envName := fmt.Sprintf("MOBIUS_MCP_BEARER_%d", *bearerIdx)
			extraEnv = append(extraEnv, envName+"="+tok)
			sanitized["bearer_token_env_var"] = envName
		}
	}

	return sanitized, extraEnv, nil
}

func toStringSlice(v any) ([]string, error) {
	switch xs := v.(type) {
	case []string:
		return xs, nil
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("expected string array")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errors.New("expected string array")
	}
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
