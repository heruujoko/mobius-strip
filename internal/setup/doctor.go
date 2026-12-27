package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/hook"
	"github.com/heruujoko/mobius-strip/internal/ipc"
	"github.com/heruujoko/mobius-strip/internal/mcp"
	"github.com/heruujoko/mobius-strip/internal/mockkit"
	"github.com/heruujoko/mobius-strip/internal/store"
)

// CheckStatus represents the outcome of a single doctor check.
type CheckStatus string

const (
	StatusOK   CheckStatus = "ok"
	StatusWarn CheckStatus = "warn"
	StatusFail CheckStatus = "fail"
	StatusSkip CheckStatus = "skip"

	liveLLMTimeout = 20 * time.Second
	healthTimeout  = 1 * time.Second
	minMCPTools    = 11
)

// CheckResult records a single diagnostic check outcome.
type CheckResult struct {
	ID         string      `json:"id"`
	Status     CheckStatus `json:"status"`
	Summary    string      `json:"summary"`
	Detail     string      `json:"detail,omitempty"`
	Fix        string      `json:"fix,omitempty"`
	DurationMs int64       `json:"duration_ms"`
}

// DoctorReport aggregates all diagnostic checks. OK is true when no check failed.
type DoctorReport struct {
	OK     bool          `json:"ok"`
	Checks []CheckResult `json:"checks"`
}

// DoctorOptions configures RunDoctor.
type DoctorOptions struct {
	HomeDir        string
	ConfigPath     string
	MobiusExecPath string
	Smoke          bool
	LiveLLM        bool
	Runner         CmdRunner
}

// RunDoctor performs read-only diagnostics, optional ephemeral zero-token smoke checks,
// and optional opt-in live LLM auth probes. It never mutates user config or leaks secrets.
func RunDoctor(ctx context.Context, opts DoctorOptions) DoctorReport {
	runner := opts.Runner
	if runner == nil {
		runner = OSCmdRunner{}
	}
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	cfgPath := strings.TrimSpace(opts.ConfigPath)
	if cfgPath == "" {
		cfgPath = filepath.Join(homeDir, ".mobius", "mobius.toml")
	}

	rep := DoctorReport{OK: true}
	add := func(c CheckResult) {
		if c.Status == StatusFail {
			rep.OK = false
		}
		rep.Checks = append(rep.Checks, c)
	}

	// 1. binary.path
	add(checkBinaryPath(runner, opts.MobiusExecPath))

	// 2. config.valid (plus secret permission hygiene warning)
	cfg, cfgChk := checkConfigValid(cfgPath)
	add(cfgChk)
	cfgOK := cfgChk.Status != StatusFail

	// 3. paths.socket_and_db
	if cfgOK {
		add(checkPaths(cfg, homeDir))
	} else {
		add(CheckResult{
			ID:      "paths.socket_and_db",
			Status:  StatusSkip,
			Summary: "Skipped because config is missing or invalid",
		})
	}

	// 4. harness.<name> & 5. wiring.<name>
	harnesses := configuredNonMockHarnesses(cfg, cfgOK)
	for _, h := range harnesses {
		add(checkHarness(ctx, h, runner))
		add(checkWiring(ctx, h, homeDir, runner))
	}

	// 6. daemon.live
	if cfgOK {
		add(checkDaemonLive(ctx, cfg))
	} else {
		add(CheckResult{
			ID:      "daemon.live",
			Status:  StatusSkip,
			Summary: "Skipped because config is missing or invalid",
		})
	}

	// 7. Zero-token ephemeral smoke checks
	if opts.Smoke {
		smokeHarnesses := harnesses
		if len(smokeHarnesses) == 0 {
			smokeHarnesses = []string{"claude", "agy"}
		}
		for _, chk := range runSmokeChecks(ctx, smokeHarnesses) {
			add(chk)
		}
	}

	// 8. Opt-in live LLM probes
	if opts.LiveLLM {
		if len(harnesses) == 0 {
			add(CheckResult{
				ID:      "live_llm",
				Status:  StatusSkip,
				Summary: "No non-mock harnesses configured",
			})
		} else {
			for _, h := range harnesses {
				add(checkLiveLLM(ctx, h, runner))
			}
		}
	}

	return rep
}

func checkBinaryPath(runner CmdRunner, execPath string) CheckResult {
	start := time.Now()
	if p, err := runner.LookPath("mobius"); err == nil && strings.TrimSpace(p) != "" {
		return CheckResult{
			ID:         "binary.path",
			Status:     StatusOK,
			Summary:    "mobius found on PATH",
			Detail:     strings.TrimSpace(p),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	detail := "not found on PATH"
	if strings.TrimSpace(execPath) != "" {
		detail = fmt.Sprintf("not on PATH (running %s)", strings.TrimSpace(execPath))
	}
	return CheckResult{
		ID:         "binary.path",
		Status:     StatusWarn,
		Summary:    "mobius binary is not on PATH",
		Detail:     detail,
		Fix:        "Install mobius into /usr/local/bin or add its directory to PATH",
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func checkConfigValid(cfgPath string) (config.Config, CheckResult) {
	start := time.Now()
	fi, err := os.Stat(cfgPath)
	if err != nil {
		return config.Config{}, CheckResult{
			ID:         "config.valid",
			Status:     StatusFail,
			Summary:    "Config file missing or unreadable",
			Detail:     cfgPath,
			Fix:        "Run: mobius init",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	cfg, err := config.LoadFile(cfgPath)
	if err != nil {
		return config.Config{}, CheckResult{
			ID:         "config.valid",
			Status:     StatusFail,
			Summary:    "Config validation failed",
			Detail:     err.Error(),
			Fix:        fmt.Sprintf("Fix %s or re-run: mobius init --force", cfgPath),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	hasSecrets := strings.TrimSpace(cfg.Daemon.APIToken) != "" || len(cfg.Triage.SourceTokens) > 0
	if hasSecrets && fi.Mode().Perm()&0o077 != 0 {
		return cfg, CheckResult{
			ID:         "config.valid",
			Status:     StatusWarn,
			Summary:    "Config valid, but file permissions expose configured tokens",
			Detail:     fmt.Sprintf("%s has mode %04o", cfgPath, fi.Mode().Perm()),
			Fix:        fmt.Sprintf("Run: chmod 600 %s", cfgPath),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	return cfg, CheckResult{
		ID:         "config.valid",
		Status:     StatusOK,
		Summary:    fmt.Sprintf("Config valid (%d arsenal pool(s))", len(cfg.Arsenal)),
		Detail:     cfgPath,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func checkPaths(cfg config.Config, homeDir string) CheckResult {
	start := time.Now()
	sockPath := expandHomeWith(cfg.Daemon.SocketPath, homeDir)
	dbPath := expandHomeWith(cfg.Daemon.DBPath, homeDir)

	if len(sockPath) > MaxUnixSocketPathLen {
		return CheckResult{
			ID:         "paths.socket_and_db",
			Status:     StatusFail,
			Summary:    fmt.Sprintf("Socket path exceeds %d bytes (macOS sun_path safety limit)", MaxUnixSocketPathLen),
			Detail:     fmt.Sprintf("len=%d path=%s", len(sockPath), sockPath),
			Fix:        fmt.Sprintf("Set daemon.socket_path to /tmp/mobius-%d.sock or re-run: mobius init", os.Getuid()),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	for _, labelPath := range []struct {
		label string
		path  string
	}{
		{"socket", sockPath},
		{"db", dbPath},
	} {
		if err := checkNearestAncestorWritable(filepath.Dir(labelPath.path)); err != nil {
			return CheckResult{
				ID:         "paths.socket_and_db",
				Status:     StatusFail,
				Summary:    fmt.Sprintf("%s parent directory is not writable", labelPath.label),
				Detail:     err.Error(),
				Fix:        fmt.Sprintf("Ensure %s is writable by the current user", filepath.Dir(labelPath.path)),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
	}

	return CheckResult{
		ID:         "paths.socket_and_db",
		Status:     StatusOK,
		Summary:    fmt.Sprintf("Socket (%d/%d bytes) and DB paths look writable", len(sockPath), MaxUnixSocketPathLen),
		Detail:     fmt.Sprintf("sock=%s db=%s", sockPath, dbPath),
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func checkNearestAncestorWritable(dir string) error {
	cur := filepath.Clean(dir)
	for {
		fi, err := os.Stat(cur)
		if err == nil {
			if !fi.IsDir() {
				return fmt.Errorf("%s is not a directory", cur)
			}
			if fi.Mode().Perm()&0o222 == 0 {
				return fmt.Errorf("%s has read-only mode %04o", cur, fi.Mode().Perm())
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("no existing ancestor directory for %s", dir)
		}
		cur = parent
	}
}

func configuredNonMockHarnesses(cfg config.Config, cfgOK bool) []string {
	if !cfgOK {
		return nil
	}
	seen := map[string]struct{}{}
	for _, a := range cfg.Arsenal {
		h := strings.ToLower(strings.TrimSpace(a.Harness))
		if h == "" || h == "mock" {
			continue
		}
		seen[h] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

func checkHarness(ctx context.Context, name string, runner CmdRunner) CheckResult {
	start := time.Now()
	info := probeHarness(ctx, name, runner)
	if !info.Found {
		return CheckResult{
			ID:         "harness." + name,
			Status:     StatusFail,
			Summary:    fmt.Sprintf("%s CLI not found on PATH", name),
			Fix:        fmt.Sprintf("Install %s CLI and ensure it is on PATH", name),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	if info.Found && info.ProbeErr != "" {
		return CheckResult{
			ID:         "harness." + name,
			Status:     StatusFail,
			Summary:    fmt.Sprintf("%s CLI found on PATH but --version failed", name),
			Detail:     info.ProbeErr,
			Fix:        fmt.Sprintf("Verify %s installation and permissions (%s --version)", name, name),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	detail := info.Path
	if info.Version != "" {
		detail = fmt.Sprintf("%s (%s)", info.Version, info.Path)
	}
	return CheckResult{
		ID:         "harness." + name,
		Status:     StatusOK,
		Summary:    fmt.Sprintf("%s CLI detected", name),
		Detail:     detail,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func checkWiring(ctx context.Context, harness, homeDir string, runner CmdRunner) CheckResult {
	start := time.Now()
	switch harness {
	case "claude":
		var missing []string
		mcpOK := false
		if _, err := runner.LookPath("claude"); err == nil {
			listCtx, cancel := context.WithTimeout(ctx, harnessProbeTimeout)
			stdout, stderr, err := runner.Run(listCtx, "claude", "mcp", "list")
			cancel()
			if err == nil && strings.Contains(strings.ToLower(stdout+"\n"+stderr), "mobius") {
				mcpOK = true
			}
		}
		if !mcpOK {
			missing = append(missing, "MCP server (claude mcp list)")
		}

		hooksOK := false
		settingsPath := filepath.Join(homeDir, ".claude", "settings.json")
		if raw, err := os.ReadFile(settingsPath); err == nil {
			s := string(raw)
			if strings.Contains(s, claudeHookMarker) &&
				strings.Contains(s, "--event pre") &&
				strings.Contains(s, "--event post") {
				hooksOK = true
			}
		}
		if !hooksOK {
			missing = append(missing, "hooks (~/.claude/settings.json)")
		}

		if len(missing) > 0 {
			return CheckResult{
				ID:         "wiring.claude",
				Status:     StatusWarn,
				Summary:    "Claude wiring incomplete: " + strings.Join(missing, ", "),
				Fix:        "Run: mobius init --wire-harnesses=auto",
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		return CheckResult{
			ID:         "wiring.claude",
			Status:     StatusOK,
			Summary:    "Claude MCP and Pre/PostToolUse hooks wired",
			DurationMs: time.Since(start).Milliseconds(),
		}

	case "agy":
		var missing []string
		mcpPath := filepath.Join(homeDir, ".gemini", "config", "mcp_config.json")
		mcpOK := false
		if raw, err := os.ReadFile(mcpPath); err == nil {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil {
				if servers, ok := doc["mcpServers"].(map[string]any); ok {
					if _, exists := servers[mcpServerKey]; exists {
						mcpOK = true
					}
				}
			}
		}
		if !mcpOK {
			missing = append(missing, "MCP (~/.gemini/config/mcp_config.json)")
		}

		hooksPath := filepath.Join(homeDir, ".gemini", "config", "hooks.json")
		hooksOK := false
		if raw, err := os.ReadFile(hooksPath); err == nil {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil {
				if _, exists := doc[agyHookTopKey]; exists {
					hooksOK = true
				}
			}
		}
		if !hooksOK {
			missing = append(missing, "hooks (~/.gemini/config/hooks.json)")
		}

		if len(missing) > 0 {
			return CheckResult{
				ID:         "wiring.agy",
				Status:     StatusWarn,
				Summary:    "agy wiring incomplete: " + strings.Join(missing, ", "),
				Fix:        "Run: mobius init --wire-harnesses=auto",
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		return CheckResult{
			ID:         "wiring.agy",
			Status:     StatusOK,
			Summary:    "agy MCP and Pre/PostToolUse hooks wired",
			DurationMs: time.Since(start).Milliseconds(),
		}

	default:
		return CheckResult{
			ID:         "wiring." + harness,
			Status:     StatusSkip,
			Summary:    "No wiring check defined for " + harness,
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
}

func checkDaemonLive(ctx context.Context, cfg config.Config) CheckResult {
	start := time.Now()
	addr := strings.TrimSpace(cfg.Daemon.HTTPAddr)
	if addr == "" || strings.HasSuffix(addr, ":0") {
		return CheckResult{
			ID:         "daemon.live",
			Status:     StatusWarn,
			Summary:    "Daemon HTTP address is ephemeral or unset",
			Detail:     addr,
			Fix:        "Run: mobius daemon --enable-managers",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	baseURL := addr
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		baseURL = "http://" + baseURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/healthz", nil)
	if err != nil {
		return CheckResult{
			ID:         "daemon.live",
			Status:     StatusWarn,
			Summary:    "Invalid daemon HTTP URL",
			Detail:     baseURL,
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	client := &http.Client{Timeout: healthTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return CheckResult{
			ID:         "daemon.live",
			Status:     StatusWarn,
			Summary:    "mobiusd is not currently running",
			Detail:     baseURL,
			Fix:        "Run: mobius daemon --enable-managers",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return CheckResult{
			ID:         "daemon.live",
			Status:     StatusWarn,
			Summary:    fmt.Sprintf("mobiusd /healthz returned HTTP %d", resp.StatusCode),
			Detail:     baseURL,
			Fix:        "Check mobiusd logs or restart: mobius daemon --enable-managers",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	return CheckResult{
		ID:         "daemon.live",
		Status:     StatusOK,
		Summary:    "mobiusd is live and healthy",
		Detail:     baseURL,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func runSmokeChecks(ctx context.Context, harnesses []string) []CheckResult {
	tmpDir, err := os.MkdirTemp("/tmp", "mb-doc-*")
	if err != nil {
		return []CheckResult{{
			ID:      "smoke.setup",
			Status:  StatusFail,
			Summary: "Failed to create ephemeral smoke directory",
			Detail:  err.Error(),
		}}
	}
	defer os.RemoveAll(tmpDir)

	dbPath := filepath.Join(tmpDir, "s.db")
	sockPath := filepath.Join(tmpDir, "m.sock")
	st, err := store.Open(dbPath)
	if err != nil {
		return []CheckResult{{
			ID:      "smoke.setup",
			Status:  StatusFail,
			Summary: "Failed to open ephemeral SQLite store",
			Detail:  err.Error(),
		}}
	}
	defer func() { _ = st.Close() }()

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	cfg.Daemon.HTTPAddr = "127.0.0.1:0"
	cfg.Daemon.DBPath = dbPath
	cfg.Daemon.APIToken = ""
	cfg.Triage.SourceTokens = map[string]string{}
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"smoke_claude": {Harness: "claude", Model: "sonnet", MaxSlots: 1, ReserveFloorPct: 10},
		"smoke_agy":    {Harness: "agy", Model: "gemini-2.5-pro", MaxSlots: 1, ReserveFloorPct: 10},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	eng := engine.New(cfg, st, broker, reg, engine.NewPolicyEvaluator(cfg.Policy), engine.NoopV1DeploySlot{})

	smokeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	srv := ipc.NewServer(eng, sockPath, "127.0.0.1:0")
	if err := srv.Start(smokeCtx); err != nil {
		return []CheckResult{{
			ID:      "smoke.setup",
			Status:  StatusFail,
			Summary: "Failed to start ephemeral ipc.Server",
			Detail:  err.Error(),
		}}
	}
	defer func() { _ = srv.Close(context.Background()) }()

	return []CheckResult{
		runSmokeMCPHandshake(smokeCtx, sockPath),
		runSmokeHookLatency(smokeCtx, eng, sockPath, harnesses),
		runSmokeSignalToGate(smokeCtx, eng, "http://"+srv.HTTPAddr()),
	}
}

func runSmokeMCPHandshake(ctx context.Context, sockPath string) CheckResult {
	start := time.Now()
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"doctor","version":"0.1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"

	client := ipc.NewUnixClient(sockPath, 2*time.Second)
	mcpSrv := mcp.NewServer(client, mcp.SessionDefaults{
		SessionID: "doctor-mcp-smoke",
		Harness:   "claude",
		Mode:      domain.SessionModeInteractive,
		Role:      domain.SessionRoleWorker,
	})
	var out bytes.Buffer
	if err := mcpSrv.Serve(ctx, strings.NewReader(input), &out); err != nil {
		return CheckResult{
			ID:         "smoke.mcp_handshake",
			Status:     StatusFail,
			Summary:    "MCP stdio handshake failed",
			Detail:     err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	var toolCount int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var resp struct {
			ID     int `json:"id"`
			Result struct {
				Tools []json.RawMessage `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &resp) == nil && resp.ID == 2 {
			toolCount = len(resp.Result.Tools)
		}
	}
	if toolCount < minMCPTools {
		return CheckResult{
			ID:         "smoke.mcp_handshake",
			Status:     StatusFail,
			Summary:    fmt.Sprintf("Expected >= %d MCP tools, got %d", minMCPTools, toolCount),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	return CheckResult{
		ID:         "smoke.mcp_handshake",
		Status:     StatusOK,
		Summary:    fmt.Sprintf("MCP initialize + tools/list succeeded (%d tools)", toolCount),
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func runSmokeHookLatency(ctx context.Context, eng *engine.Engine, sockPath string, harnesses []string) CheckResult {
	start := time.Now()
	var maxRTT time.Duration
	var details []string

	for _, h := range harnesses {
		sessID := "doctor-hook-" + h
		marker := "DOCTOR_STEER_" + strings.ToUpper(h)
		if _, err := eng.SendMessage(ctx, sessID, "doctor", domain.UrgencySteer, marker); err != nil {
			return CheckResult{
				ID:         "smoke.hook_latency",
				Status:     StatusFail,
				Summary:    fmt.Sprintf("Failed to enqueue smoke STEER for %s", h),
				Detail:     err.Error(),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}

		event := "pre"
		payload := fmt.Sprintf(`{"conversationId":%q,"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{}}}`, sessID)
		if h == "claude" {
			event = "post"
			payload = fmt.Sprintf(`{"session_id":%q,"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{}}`, sessID)
		}

		opts := hook.Options{
			Harness:    h,
			Event:      event,
			SocketPath: sockPath,
			TimeoutMs:  200,
		}
		var out1, out2 bytes.Buffer
		callStart := time.Now()
		code1 := hook.Run(ctx, opts, strings.NewReader(payload), &out1)
		rtt := time.Since(callStart)
		if rtt > maxRTT {
			maxRTT = rtt
		}
		if code1 != 0 || !strings.Contains(out1.String(), marker) {
			return CheckResult{
				ID:         "smoke.hook_latency",
				Status:     StatusFail,
				Summary:    fmt.Sprintf("Hook STEER delivery failed for %s", h),
				Detail:     fmt.Sprintf("exit=%d output=%s", code1, strings.TrimSpace(out1.String())),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}

		// Second call must NOT re-deliver the same one-shot STEER.
		code2 := hook.Run(ctx, opts, strings.NewReader(payload), &out2)
		if code2 != 0 || strings.Contains(out2.String(), marker) {
			return CheckResult{
				ID:         "smoke.hook_latency",
				Status:     StatusFail,
				Summary:    fmt.Sprintf("Hook STEER was not one-shot for %s", h),
				Detail:     fmt.Sprintf("second exit=%d output=%s", code2, strings.TrimSpace(out2.String())),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		details = append(details, fmt.Sprintf("%s=%dms", h, rtt.Milliseconds()))
	}

	status := StatusOK
	summary := fmt.Sprintf("Hook STEER round-trip OK (max %dms)", maxRTT.Milliseconds())
	var fix string
	if maxRTT > 200*time.Millisecond {
		status = StatusFail
		summary = fmt.Sprintf("Hook RTT too slow (max %dms > 200ms)", maxRTT.Milliseconds())
		fix = "Check local SQLite/disk latency or antivirus scanning on /tmp"
	} else if maxRTT >= 50*time.Millisecond {
		status = StatusWarn
		summary = fmt.Sprintf("Hook RTT elevated (max %dms >= 50ms)", maxRTT.Milliseconds())
	}

	return CheckResult{
		ID:         "smoke.hook_latency",
		Status:     status,
		Summary:    summary,
		Detail:     strings.Join(details, ", "),
		Fix:        fix,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func runSmokeSignalToGate(ctx context.Context, eng *engine.Engine, baseURL string) CheckResult {
	start := time.Now()
	adapter := mockkit.NewAdapter(baseURL)
	adapter.SetAPIToken("")

	subCtx, cancelSub := context.WithTimeout(ctx, 3*time.Second)
	defer cancelSub()
	gateCh, errCh := adapter.SubscribeGatePrompts(subCtx, 0)

	ingestResp, err := adapter.PushSignal(subCtx, domain.SignalIn{
		IdempotencyKey: "doctor-smoke-signal-1",
		Source:         "twitter",
		SourceRef:      "doctor://smoke/1",
		Kind:           domain.SignalKindBug,
		Author:         "doctor-smoke",
		Summary:        "Ephemeral doctor smoke test untrusted signal",
		Body:           "Verify SignalIn -> Candidate -> GatePromptOut over WS",
		SeverityHint:   domain.SeverityMedium,
	})
	if err != nil {
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusFail,
			Summary:    "Failed to push smoke signal",
			Detail:     err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	rawPayload, err := json.Marshal(engine.ProposeCandidatePayload{
		CandidateID: "doctor_smoke_cand",
		Title:       "Doctor smoke candidate",
		Rationale:   "Verify untrusted signal triggers GatePromptOut",
		Priority:    5,
		SignalIDs:   []string{ingestResp.Signal.ID},
		Kind:        domain.SignalKindBug,
		Severity:    domain.SeverityMedium,
	})
	if err != nil {
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusFail,
			Summary:    "Failed to marshal smoke candidate payload",
			Detail:     err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	if _, err := eng.ApplyIntent(subCtx, domain.Intent{
		IdempotencyKey: "doctor-smoke-propose-1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "doctor-smoke",
		Payload:        rawPayload,
	}); err != nil {
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusFail,
			Summary:    "Failed to propose smoke candidate",
			Detail:     err.Error(),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	select {
	case ev, ok := <-gateCh:
		if !ok {
			return CheckResult{
				ID:         "smoke.signal_to_gate",
				Status:     StatusFail,
				Summary:    "Gate WebSocket stream closed before GatePromptOut arrived",
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		var prompt domain.GatePromptOut
		if err := json.Unmarshal(ev.Payload, &prompt); err != nil || prompt.CandidateID == "" {
			return CheckResult{
				ID:         "smoke.signal_to_gate",
				Status:     StatusFail,
				Summary:    "Received invalid GatePromptOut payload",
				Detail:     ev.Type,
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusOK,
			Summary:    "Signal -> Candidate -> GatePromptOut WS round-trip OK",
			Detail:     ev.Type,
			DurationMs: time.Since(start).Milliseconds(),
		}
	case err := <-errCh:
		detail := "stream error"
		if err != nil {
			detail = err.Error()
		}
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusFail,
			Summary:    "Gate WebSocket stream error",
			Detail:     detail,
			DurationMs: time.Since(start).Milliseconds(),
		}
	case <-subCtx.Done():
		return CheckResult{
			ID:         "smoke.signal_to_gate",
			Status:     StatusFail,
			Summary:    "Timed out waiting for GatePromptOut over WS",
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
}

func checkLiveLLM(ctx context.Context, harness string, runner CmdRunner) CheckResult {
	start := time.Now()
	if _, err := runner.LookPath(harness); err != nil {
		return CheckResult{
			ID:         "live_llm." + harness,
			Status:     StatusFail,
			Summary:    fmt.Sprintf("%s CLI not found on PATH", harness),
			Fix:        fmt.Sprintf("Install %s CLI and authenticate", harness),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	args := []string{"-p", "Reply with MOBIUS_OK only"}
	if harness == "claude" {
		args = append(args, "--output-format", "stream-json")
	}

	probeCtx, cancel := context.WithTimeout(ctx, liveLLMTimeout)
	defer cancel()
	stdout, stderr, err := runner.Run(probeCtx, harness, args...)
	combined := strings.ToLower(stdout + " " + stderr)

	if err != nil || strings.Contains(combined, "authentication required") || strings.Contains(combined, "not logged in") || strings.Contains(combined, "unauthorized") {
		detail := "non-zero exit"
		if err != nil {
			detail = err.Error()
		}
		if strings.Contains(combined, "rate limit") || strings.Contains(combined, "quota") || strings.Contains(combined, "429") {
			return CheckResult{
				ID:         "live_llm." + harness,
				Status:     StatusFail,
				Summary:    fmt.Sprintf("%s live probe hit rate/quota limit", harness),
				Detail:     detail,
				Fix:        fmt.Sprintf("Wait for %s quota reset and retry mobius doctor --live-llm", harness),
				DurationMs: time.Since(start).Milliseconds(),
			}
		}
		loginHint := fmt.Sprintf("Run `%s` interactively to authenticate, then retry mobius doctor --live-llm", harness)
		if harness == "claude" {
			loginHint = "Run `claude auth login` (or `claude` interactively) to authenticate, then retry mobius doctor --live-llm"
		}
		return CheckResult{
			ID:         "live_llm." + harness,
			Status:     StatusFail,
			Summary:    fmt.Sprintf("%s live LLM auth probe failed", harness),
			Detail:     detail,
			Fix:        loginHint,
			DurationMs: time.Since(start).Milliseconds(),
		}
	}

	return CheckResult{
		ID:         "live_llm." + harness,
		Status:     StatusOK,
		Summary:    fmt.Sprintf("%s live LLM probe succeeded", harness),
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func expandHomeWith(p, homeDir string) string {
	p = strings.TrimSpace(p)
	if p == "" || !strings.HasPrefix(p, "~") || homeDir == "" {
		return p
	}
	if p == "~" {
		return homeDir
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir, p[2:])
	}
	return p
}

// FormatDoctorReport writes a crisp, aligned text summary of rep to w.
func FormatDoctorReport(rep DoctorReport, w io.Writer) {
	for _, c := range rep.Checks {
		tag := "[OK]  "
		switch c.Status {
		case StatusWarn:
			tag = "[WARN]"
		case StatusFail:
			tag = "[FAIL]"
		case StatusSkip:
			tag = "[SKIP]"
		}
		line := fmt.Sprintf("%s  %-22s %s", tag, c.ID, c.Summary)
		if c.Detail != "" {
			line += fmt.Sprintf(" (%s)", c.Detail)
		}
		if c.DurationMs > 0 {
			line += fmt.Sprintf(" [%dms]", c.DurationMs)
		}
		fmt.Fprintln(w, line)
		if c.Fix != "" && c.Status != StatusOK {
			fmt.Fprintf(w, "        Fix: %s\n", c.Fix)
		}
	}
	if rep.OK {
		fmt.Fprintln(w, "\nDoctor result: HEALTHY")
	} else {
		fmt.Fprintln(w, "\nDoctor result: FAILED (see [FAIL] items above)")
	}
}
