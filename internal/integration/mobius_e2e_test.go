package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/driver"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/hook"
	"github.com/heruujoko/mobius-strip/internal/ipc"
	"github.com/heruujoko/mobius-strip/internal/manager"
	"github.com/heruujoko/mobius-strip/internal/mcp"
	"github.com/heruujoko/mobius-strip/internal/mockkit"
	"github.com/heruujoko/mobius-strip/internal/store"
)

// dynamicProbe is a thread-safe mutable QuotaProbe for simulating live
// magazine drops during an active task.
type dynamicProbe struct {
	mu     sync.RWMutex
	status domain.MagazineStatus
}

func newDynamicProbe(pct int) *dynamicProbe {
	return &dynamicProbe{
		status: domain.MagazineStatus{
			RemainingPct: pct,
			Confidence:   domain.ConfidenceMeasured,
			Source:       "e2e_probe",
		},
	}
}

func (p *dynamicProbe) SetPct(pct int) {
	p.mu.Lock()
	p.status.RemainingPct = pct
	p.mu.Unlock()
}

func (p *dynamicProbe) Probe(_ context.Context) (domain.MagazineStatus, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status, nil
}

// callMCPTool invokes a tool through a real stdio mcp.Server connected to
// mobiusd over the Unix domain socket.
func callMCPTool(
	ctx context.Context,
	sockPath string,
	defaults mcp.SessionDefaults,
	toolName string,
	args map[string]any,
) (json.RawMessage, error) {
	client := ipc.NewUnixClient(sockPath, 5*time.Second)
	srv := mcp.NewServer(client, defaults)

	initReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2024-11-05"},
	})
	callReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})

	var in bytes.Buffer
	in.Write(initReq)
	in.WriteByte('\n')
	in.Write(callReq)
	in.WriteByte('\n')

	var out bytes.Buffer
	if err := srv.Serve(ctx, &in, &out); err != nil {
		return nil, fmt.Errorf("mcp serve (%s): %w", toolName, err)
	}

	scanner := bufio.NewScanner(&out)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var lines [][]byte
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) > 0 {
			cp := make([]byte, len(line))
			copy(cp, line)
			lines = append(lines, cp)
		}
	}
	if len(lines) < 2 {
		return nil, fmt.Errorf("mcp (%s): expected 2 responses, got %d", toolName, len(lines))
	}

	var resp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(lines[1], &resp); err != nil {
		return nil, fmt.Errorf("mcp (%s): decode response: %w", toolName, err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp (%s): rpc error %d: %s", toolName, resp.Error.Code, resp.Error.Message)
	}
	if resp.Result.IsError {
		msg := "unknown tool error"
		if len(resp.Result.Content) > 0 {
			msg = resp.Result.Content[0].Text
		}
		return nil, fmt.Errorf("mcp (%s): tool error: %s", toolName, msg)
	}
	if len(resp.Result.Content) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(resp.Result.Content[0].Text), nil
}

func extractSnapshotJSON(prompt, marker string) ([]byte, error) {
	idx := strings.Index(prompt, marker)
	if idx < 0 {
		return nil, fmt.Errorf("marker %q not found in prompt", marker)
	}
	return bytes.TrimSpace([]byte(prompt[idx+len(marker):])), nil
}

func TestMobiusE2E_FullFeatureCycleWithMagazineRouting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Start full stack: SQLite store, Broker, Arsenal Registry, Engine, IPC Server.
	st, err := store.Open(filepath.Join(t.TempDir(), "mobius-e2e.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// macOS sun_path is capped at 104 bytes; use a short /tmp directory.
	sockDir, err := os.MkdirTemp("/tmp", "mb-e2e-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "m.sock")

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	cfg.Daemon.HTTPAddr = "127.0.0.1:0"
	cfg.Daemon.HookTimeoutMs = 500
	cfg.Plate.MaxConcurrentTasks = 4
	cfg.Plate.LowMagSteerPct = 15
	cfg.Plate.SizeMinMagazinePct = map[string]int{"S": 10, "M": 25, "L": 45, "XL": 65}
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"backend"},
		},
		"agy_worker": {
			Harness:                  "agy",
			Model:                    "gemini-2.5-pro",
			MaxSlots:                 1,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"refactor", "frontend"},
		},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	// 2. Configure claude_worker at 22% (10% reserve -> 12% usable; fits S=10%, rejects L=45%)
	//    and agy_worker at 82% (10% reserve -> 72% usable; fits L=45%).
	reg.SetProbe("claude_worker", newDynamicProbe(22))
	reg.SetProbe("agy_worker", newDynamicProbe(82))

	eng := engine.New(cfg, st, broker, reg, engine.NewPolicyEvaluator(cfg.Policy), engine.NoopV1DeploySlot{})
	srv := ipc.NewServer(eng, sockPath, "127.0.0.1:0")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start ipc server: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })

	// Program Outer Manager MockDriver: reads OuterSnapshot, emits propose_candidate over MCP.
	candidateReadyCh := make(chan string, 1)
	outerDriver := driver.NewMockDriver("claude")
	outerDriver.OnSpawn = func(runCtx context.Context, spec driver.SpawnSpec) driver.RunResult {
		rawSnap, err := extractSnapshotJSON(spec.Prompt, "OuterSnapshot JSON:\n")
		if err != nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		var snap manager.OuterSnapshot
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		// Outer Manager also wakes on delivery.out; ignore when no new ingested signals exist.
		if len(snap.IngestedSignals) == 0 {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "noop"}
		}

		sigIDs := make([]string, 0, len(snap.IngestedSignals))
		for _, s := range snap.IngestedSignals {
			sigIDs = append(sigIDs, s.ID)
		}

		_, err = callMCPTool(runCtx, sockPath, mcp.SessionDefaults{
			SessionID: spec.SessionID,
			Harness:   "claude",
			Mode:      domain.SessionModeHeadless,
			Role:      domain.SessionRoleOuterMgr,
		}, "mobius_outer_intent", map[string]any{
			"idempotency_key": "e2e:outer:propose:proj412",
			"kind":            "propose_candidate",
			"actor_id":        spec.SessionID,
			"payload": map[string]any{
				"candidate_id": "cand_proj412",
				"title":        "Itemized checkout receipt with total_cents",
				"rationale":    "Clustered Slack feedback and cross-team Jira PROJ-412",
				"priority":     30,
				"signal_ids":   sigIDs,
				"kind":         string(domain.SignalKindFeature),
				"severity":     string(domain.SeverityMedium),
			},
		})
		if err != nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		select {
		case candidateReadyCh <- "cand_proj412":
		default:
		}
		return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "proposed"}
	}

	// Program Inner Manager MockDriver: inspects PlateSnapshot, decomposes into SizeL + SizeS, dispatches both via MCP.
	tasksDispatchedCh := make(chan struct{}, 1)
	innerErrCh := make(chan error, 1)
	innerDriver := driver.NewMockDriver("agy")
	innerDriver.OnSpawn = func(runCtx context.Context, spec driver.SpawnSpec) driver.RunResult {
		rawSnap, err := extractSnapshotJSON(spec.Prompt, "InnerSnapshot JSON:\n")
		if err != nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		var snap manager.InnerSnapshot
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		if len(snap.PromotedWorkItems) == 0 {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "noop"}
		}

		// Verify Inner Manager sees exact magazine readings in its PlateSnapshot.
		seenMag := make(map[string]int)
		for _, a := range snap.Plate.Arsenals {
			seenMag[a.ID] = a.Magazine.RemainingPct
		}
		if seenMag["claude_worker"] != 22 || seenMag["agy_worker"] != 82 {
			err := fmt.Errorf("unexpected magazines in InnerSnapshot: %+v", seenMag)
			select {
			case innerErrCh <- err:
			default:
			}
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}

		mgrDefaults := mcp.SessionDefaults{
			SessionID: spec.SessionID,
			Harness:   "agy",
			Mode:      domain.SessionModeHeadless,
			Role:      domain.SessionRoleInnerMgr,
		}

		// Also verify mobius_plate_snapshot MCP tool returns live plate data.
		if _, err := callMCPTool(runCtx, sockPath, mgrDefaults, "mobius_plate_snapshot", map[string]any{}); err != nil {
			select {
			case innerErrCh <- err:
			default:
			}
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}

		wi := snap.PromotedWorkItems[0]
		if _, err := callMCPTool(runCtx, sockPath, mgrDefaults, "mobius_inner_intent", map[string]any{
			"idempotency_key": "e2e:inner:decompose:" + wi.ID,
			"kind":            "decompose_work_item",
			"actor_id":        spec.SessionID,
			"payload": map[string]any{
				"work_item_id": wi.ID,
				"tasks": []map[string]any{
					{
						"id":       "task_a_large",
						"title":    "Refactor checkout pricing pipeline for total_cents",
						"size":     "L",
						"priority": 10,
					},
					{
						"id":       "task_b_small",
						"title":    "Add total_cents serialization and receipt tests",
						"size":     "S",
						"priority": 20,
						"tags":     []string{"backend"},
					},
				},
			},
		}); err != nil {
			select {
			case innerErrCh <- err:
			default:
			}
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}

		// Dispatch Task A (L) and Task B (S) WITHOUT specifying arsenal_id so the deterministic engine routes them!
		for _, disp := range []struct {
			taskID    string
			sessionID string
		}{
			{"task_a_large", "sess_agy"},
			{"task_b_small", "sess_claude"},
		} {
			if _, err := callMCPTool(runCtx, sockPath, mgrDefaults, "mobius_inner_intent", map[string]any{
				"idempotency_key": "e2e:inner:dispatch:" + disp.taskID,
				"kind":            "dispatch",
				"actor_id":        spec.SessionID,
				"payload": map[string]any{
					"task_id":    disp.taskID,
					"session_id": disp.sessionID,
				},
			}); err != nil {
				select {
				case innerErrCh <- err:
				default:
				}
				return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
			}
		}

		select {
		case tasksDispatchedCh <- struct{}{}:
		default:
		}
		return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "dispatched"}
	}

	runner := manager.NewRunner(manager.RunnerConfig{
		Engine:      eng,
		OuterDriver: outerDriver,
		InnerDriver: innerDriver,
		SocketPath:  sockPath,
		WorkDir:     t.TempDir(),
		WakeTimeout: 10 * time.Second,
	})
	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        30 * time.Millisecond,
		MaxWakesPerHour: 30,
		OuterHandler:    runner.HandleOuterWake,
		InnerHandler:    runner.HandleInnerWake,
	})
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	t.Cleanup(func() { sched.Stop() })

	// 3. mockkit.Adapter subscribes to DeliveryOut over WebSocket and pushes 2 related SignalIn events.
	baseURL := "http://" + srv.HTTPAddr()
	adapter := mockkit.NewAdapter(baseURL)
	deliveriesCh, streamErrCh := adapter.SubscribeDeliveries(ctx, 0)

	featureSignals := mockkit.FeatureFlowSignals()
	for _, sig := range featureSignals {
		resp, err := adapter.PushSignal(ctx, sig)
		if err != nil {
			t.Fatalf("PushSignal(%s) failed: %v", sig.Source, err)
		}
		if !resp.Created {
			t.Fatalf("expected signal %s to be newly created", sig.Source)
		}
	}

	// 4. Wait for debounced Outer Manager wake -> candidate placed in awaiting_gate.
	var candID string
	select {
	case candID = <-candidateReadyCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Outer Manager to propose candidate")
	}

	httpClient := ipc.NewHTTPClient(baseURL, 5*time.Second)
	gates, err := httpClient.ListGates(ctx)
	if err != nil {
		t.Fatalf("ListGates failed: %v", err)
	}
	if len(gates) != 1 || gates[0].ID != candID || gates[0].Status != domain.CandidateAwaitingGate {
		t.Fatalf("expected candidate %q awaiting gate, got %+v", candID, gates)
	}

	// 5. Operator approves candidate via HTTP POST /v1/gates/{id}/decide -> WorkItem promoted -> Inner Manager wakes.
	gateResp, err := httpClient.DecideGate(ctx, candID, ipc.GateDecideRequest{
		Decision: "approve",
		ActorID:  "operator",
		Note:     "Approved for v1 release",
	})
	if err != nil {
		t.Fatalf("DecideGate approve failed: %v", err)
	}
	if gateResp.WorkItem == nil || gateResp.WorkItem.Status != domain.WorkItemPromoted {
		t.Fatalf("expected promoted WorkItem from gate approval, got %+v", gateResp)
	}
	workItemID := gateResp.WorkItem.ID

	// 6. Wait for Inner Manager to decompose and dispatch both tasks, then assert magazine-aware routing.
	select {
	case err := <-innerErrCh:
		t.Fatalf("Inner Manager failed: %v", err)
	case <-tasksDispatchedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Inner Manager to decompose and dispatch tasks")
	}

	taskA, err := st.GetTask(ctx, "task_a_large")
	if err != nil {
		t.Fatalf("GetTask(task_a_large): %v", err)
	}
	taskB, err := st.GetTask(ctx, "task_b_small")
	if err != nil {
		t.Fatalf("GetTask(task_b_small): %v", err)
	}
	if taskA.ArsenalID != "agy_worker" {
		t.Fatalf("expected SizeL task_a_large routed to agy_worker (82%% mag), got %q", taskA.ArsenalID)
	}
	if taskB.ArsenalID != "claude_worker" {
		t.Fatalf("expected SizeS task_b_small routed to claude_worker (22%% mag), got %q", taskB.ArsenalID)
	}

	// Transition both tasks to in_progress via MCP mobius_status.
	agyWorkerDefaults := mcp.SessionDefaults{
		SessionID: "sess_agy",
		Harness:   "agy",
		Mode:      domain.SessionModeHeadless,
		Role:      domain.SessionRoleWorker,
		ArsenalID: "agy_worker",
		TaskID:    "task_a_large",
	}
	claudeWorkerDefaults := mcp.SessionDefaults{
		SessionID: "sess_claude",
		Harness:   "claude",
		Mode:      domain.SessionModeHeadless,
		Role:      domain.SessionRoleWorker,
		ArsenalID: "claude_worker",
		TaskID:    "task_b_small",
	}

	for _, tc := range []struct {
		defaults mcp.SessionDefaults
		taskID   string
	}{
		{agyWorkerDefaults, "task_a_large"},
		{claudeWorkerDefaults, "task_b_small"},
	} {
		if _, err := callMCPTool(ctx, sockPath, tc.defaults, "mobius_status", map[string]any{
			"task_id": tc.taskID,
			"status":  "in_progress",
		}); err != nil {
			t.Fatalf("mobius_status in_progress (%s): %v", tc.taskID, err)
		}
	}

	// 7. agy_worker sends STEER to claude_worker over MCP mobius_send.
	if _, err := callMCPTool(ctx, sockPath, agyWorkerDefaults, "mobius_send", map[string]any{
		"to":      "sess_claude",
		"urgency": "steer",
		"body":    "Schema column renamed to total_cents",
	}); err != nil {
		t.Fatalf("mobius_send STEER failed: %v", err)
	}

	// 8. claude_worker runs hook.Run(pre) -> must NOT drop STEER;
	//    then hook.Run(post) -> receives additionalContext ONCE;
	//    subsequent hook.Run(post) -> empty (zero loop).
	claudeStdin := `{"session_id":"sess_claude","cwd":"/tmp/repo","tool_name":"Edit","tool_input":{"file_path":"receipt.go"}}`
	var preOut bytes.Buffer
	code := hook.Run(ctx, hook.Options{
		Harness:      "claude",
		Event:        "pre",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_claude",
		EnvArsenalID: "claude_worker",
		EnvTaskID:    "task_b_small",
	}, strings.NewReader(claudeStdin), &preOut)
	if code != 0 {
		t.Fatalf("claude pre hook exited %d", code)
	}
	if strings.TrimSpace(preOut.String()) != "" {
		t.Fatalf("expected claude PreToolUse not to consume STEER, got: %s", preOut.String())
	}

	var postOut1 bytes.Buffer
	code = hook.Run(ctx, hook.Options{
		Harness:      "claude",
		Event:        "post",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_claude",
		EnvArsenalID: "claude_worker",
		EnvTaskID:    "task_b_small",
	}, strings.NewReader(claudeStdin), &postOut1)
	if code != 0 {
		t.Fatalf("claude post hook #1 exited %d", code)
	}
	var postJSON struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(postOut1.Bytes(), &postJSON); err != nil {
		t.Fatalf("decode claude PostToolUse output %q: %v", postOut1.String(), err)
	}
	if postJSON.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Fatalf("expected PostToolUse hookEventName, got %q", postJSON.HookSpecificOutput.HookEventName)
	}
	wantSteer := "[MOBIUS STEER] Schema column renamed to total_cents"
	if !strings.Contains(postJSON.HookSpecificOutput.AdditionalContext, wantSteer) {
		t.Fatalf("expected additionalContext containing %q, got %q", wantSteer, postJSON.HookSpecificOutput.AdditionalContext)
	}

	var postOut2 bytes.Buffer
	code = hook.Run(ctx, hook.Options{
		Harness:      "claude",
		Event:        "post",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_claude",
		EnvArsenalID: "claude_worker",
		EnvTaskID:    "task_b_small",
	}, strings.NewReader(claudeStdin), &postOut2)
	if code != 0 {
		t.Fatalf("claude post hook #2 exited %d", code)
	}
	if strings.TrimSpace(postOut2.String()) != "" {
		t.Fatalf("expected empty output on second PostToolUse (one-shot ack), got: %s", postOut2.String())
	}

	// 9. Both workers call MCP mobius_report_delivery -> NoopV1DeploySlot (skipped_v1) -> DeliveryOut over WS.
	prA := "https://github.com/org/repo/pull/201"
	prB := "https://github.com/org/repo/pull/202"
	if _, err := callMCPTool(ctx, sockPath, agyWorkerDefaults, "mobius_report_delivery", map[string]any{
		"task_id":    "task_a_large",
		"pr_url":     prA,
		"ticket_ref": "PROJ-412",
		"summary":    "Refactored pricing pipeline with total_cents",
	}); err != nil {
		t.Fatalf("agy_worker mobius_report_delivery failed: %v", err)
	}
	if _, err := callMCPTool(ctx, sockPath, claudeWorkerDefaults, "mobius_report_delivery", map[string]any{
		"task_id":    "task_b_small",
		"pr_url":     prB,
		"ticket_ref": "PROJ-412",
		"summary":    "Itemized checkout receipt with total_cents merged",
	}); err != nil {
		t.Fatalf("claude_worker mobius_report_delivery failed: %v", err)
	}

	deliveries, err := httpClient.ListDeliveries(ctx)
	if err != nil {
		t.Fatalf("ListDeliveries failed: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].DeploySlotState != domain.DeploySlotSkippedV1 {
		t.Fatalf("expected 1 delivery with skipped_v1 deploy slot, got %+v", deliveries)
	}

	select {
	case err := <-streamErrCh:
		if err != nil {
			t.Fatalf("WebSocket delivery stream error: %v", err)
		}
	case delOut, ok := <-deliveriesCh:
		if !ok {
			t.Fatal("deliveriesCh closed before DeliveryOut arrived")
		}
		if delOut.WorkItemID != workItemID {
			t.Fatalf("expected DeliveryOut for work item %q, got %q", workItemID, delOut.WorkItemID)
		}
		if delOut.Status != domain.DeliveryOutDelivered {
			t.Fatalf("expected status delivered, got %q", delOut.Status)
		}
		hasPRA, hasPRB := false, false
		for _, u := range delOut.PRURLs {
			if u == prA {
				hasPRA = true
			}
			if u == prB {
				hasPRB = true
			}
		}
		if !hasPRA || !hasPRB {
			t.Fatalf("expected both PR URLs (%s, %s), got %v", prA, prB, delOut.PRURLs)
		}
		if len(delOut.ReplyTargets) != 2 {
			t.Fatalf("expected 2 original ReplyTargets, got %+v", delOut.ReplyTargets)
		}
		foundSlack, foundJira := false, false
		for _, rt := range delOut.ReplyTargets {
			if rt.Source == featureSignals[0].Source && rt.SourceRef == featureSignals[0].SourceRef {
				foundSlack = true
			}
			if rt.Source == featureSignals[1].Source && rt.SourceRef == featureSignals[1].SourceRef {
				foundJira = true
			}
		}
		if !foundSlack || !foundJira {
			t.Fatalf("DeliveryOut missing original reply targets: %+v", delOut.ReplyTargets)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for DeliveryOut over WebSocket")
	}
}

func TestMobiusE2E_P0PreemptAndLowMagBatonPass(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "mobius-p0-e2e.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sockDir, err := os.MkdirTemp("/tmp", "mb-p0-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "m.sock")

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	cfg.Daemon.HTTPAddr = "127.0.0.1:0"
	cfg.Daemon.HookTimeoutMs = 500
	cfg.Plate.MaxConcurrentTasks = 4
	cfg.Plate.LowMagSteerPct = 15
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"agy_worker": {
			Harness:                  "agy",
			Model:                    "gemini-2.5-pro",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"refactor"},
		},
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"backend"},
		},
	}

	agyProbe := newDynamicProbe(80)
	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	reg.SetProbe("agy_worker", agyProbe)
	reg.SetProbe("claude_worker", newDynamicProbe(75))

	eng := engine.New(cfg, st, broker, reg, engine.NewPolicyEvaluator(cfg.Policy), engine.NoopV1DeploySlot{})
	srv := ipc.NewServer(eng, sockPath, "127.0.0.1:0")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start ipc server: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })

	// Seed two active tasks:
	//  - task_large_agy on agy_worker (sess_agy) for testing low-mag baton pass
	//  - task_low_prio on claude_worker (sess_claude_low) to be preempted by P0 incident
	now := time.Now().UTC()
	seedWI := domain.WorkItem{
		ID:          "wi_background",
		CandidateID: "cand_bg",
		Status:      domain.WorkItemActive,
		Title:       "Background work",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveWorkItem(ctx, seedWI); err != nil {
		t.Fatalf("SaveWorkItem seed: %v", err)
	}
	for _, task := range []domain.Task{
		{
			ID:         "task_large_agy",
			WorkItemID: seedWI.ID,
			Title:      "Large storage refactor",
			Status:     domain.TaskInProgress,
			Size:       domain.SizeL,
			Priority:   30,
			ArsenalID:  "agy_worker",
			SessionID:  "sess_agy",
			CreatedAt:  now,
			UpdatedAt:  now,
		},
		{
			ID:         "task_low_prio",
			WorkItemID: seedWI.ID,
			Title:      "Low-priority documentation cleanup",
			Status:     domain.TaskInProgress,
			Size:       domain.SizeS,
			Priority:   90,
			ArsenalID:  "claude_worker",
			SessionID:  "sess_claude_low",
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	} {
		if err := st.SaveTask(ctx, task); err != nil {
			t.Fatalf("SaveTask(%s): %v", task.ID, err)
		}
	}

	// 1. Active SizeL task on agy_worker drops from 80% -> 12% (below low_mag_steer_pct=15).
	agyProbe.SetPct(12)

	agyStdin := `{"toolCall":{"id":"tc_1","name":"edit_file","args":{"Path":"storage.go"}},"cwd":"/tmp/repo","hookEventName":"PreToolUse","conversationId":"sess_agy"}`

	// 2. First agy PreToolUse hook receives low-mag STEER deny ONCE.
	var agyOut1 bytes.Buffer
	code := hook.Run(ctx, hook.Options{
		Harness:      "agy",
		Event:        "pre",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_agy",
		EnvArsenalID: "agy_worker",
		EnvTaskID:    "task_large_agy",
	}, strings.NewReader(agyStdin), &agyOut1)
	if code != 0 {
		t.Fatalf("agy pre hook #1 exited %d", code)
	}
	var agyDec1 struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(agyOut1.Bytes(), &agyDec1); err != nil {
		t.Fatalf("decode agy pre #1 %q: %v", agyOut1.String(), err)
	}
	if agyDec1.Decision != "deny" || !strings.Contains(agyDec1.Reason, "[MOBIUS STEER] Magazine low (12% left)") {
		t.Fatalf("expected low-mag STEER deny on agy pre #1, got %+v", agyDec1)
	}

	// Second agy PreToolUse hook returns {"decision":"allow"} so the worker can checkpoint cleanly!
	var agyOut2 bytes.Buffer
	code = hook.Run(ctx, hook.Options{
		Harness:      "agy",
		Event:        "pre",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_agy",
		EnvArsenalID: "agy_worker",
		EnvTaskID:    "task_large_agy",
	}, strings.NewReader(agyStdin), &agyOut2)
	if code != 0 {
		t.Fatalf("agy pre hook #2 exited %d", code)
	}
	var agyDec2 struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal(agyOut2.Bytes(), &agyDec2); err != nil {
		t.Fatalf("decode agy pre #2 %q: %v", agyOut2.String(), err)
	}
	if agyDec2.Decision != "allow" {
		t.Fatalf("expected allow on agy pre #2 after one-shot low-mag steer, got %+v", agyDec2)
	}

	// 3. Configure Outer + Inner Managers + LoopScheduler (400ms debounce so critical immediate wake is verifiable).
	outerWakeAtCh := make(chan time.Time, 1)
	preemptDoneCh := make(chan struct{}, 1)
	mgrErrCh := make(chan error, 2)

	outerDriver := driver.NewMockDriver("claude")
	outerDriver.OnSpawn = func(runCtx context.Context, spec driver.SpawnSpec) driver.RunResult {
		select {
		case outerWakeAtCh <- time.Now():
		default:
		}
		rawSnap, err := extractSnapshotJSON(spec.Prompt, "OuterSnapshot JSON:\n")
		if err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		var snap manager.OuterSnapshot
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		if len(snap.IngestedSignals) == 0 {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0}
		}

		p0Sig := snap.IngestedSignals[0]
		if _, err := callMCPTool(runCtx, sockPath, mcp.SessionDefaults{
			SessionID: spec.SessionID,
			Harness:   "claude",
			Mode:      domain.SessionModeHeadless,
			Role:      domain.SessionRoleOuterMgr,
		}, "mobius_outer_intent", map[string]any{
			"idempotency_key": "e2e:p0:propose:" + p0Sig.ID,
			"kind":            "propose_candidate",
			"actor_id":        spec.SessionID,
			"payload": map[string]any{
				"candidate_id": "cand_p0_inc9001",
				"title":        p0Sig.Summary,
				"rationale":    "Critical P0 production outage",
				"priority":     1,
				"signal_ids":   []string{p0Sig.ID},
				"kind":         string(domain.SignalKindIncident),
				"severity":     string(domain.SeverityCritical),
			},
		}); err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "auto-promoted"}
	}

	innerDriver := driver.NewMockDriver("agy")
	innerDriver.OnSpawn = func(runCtx context.Context, spec driver.SpawnSpec) driver.RunResult {
		rawSnap, err := extractSnapshotJSON(spec.Prompt, "InnerSnapshot JSON:\n")
		if err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		var snap manager.InnerSnapshot
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}
		if len(snap.PromotedWorkItems) == 0 {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0}
		}

		// Pick the lowest-priority active task (highest Priority int value) and emit preempt.
		var victim *domain.Task
		for i := range snap.ActiveTasks {
			t := &snap.ActiveTasks[i]
			if t.Status != domain.TaskInProgress {
				continue
			}
			if victim == nil || t.Priority > victim.Priority {
				victim = t
			}
		}
		if victim == nil {
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0}
		}

		if _, err := callMCPTool(runCtx, sockPath, mcp.SessionDefaults{
			SessionID: spec.SessionID,
			Harness:   "agy",
			Mode:      domain.SessionModeHeadless,
			Role:      domain.SessionRoleInnerMgr,
		}, "mobius_inner_intent", map[string]any{
			"idempotency_key": "e2e:p0:preempt:" + victim.ID,
			"kind":            "preempt",
			"actor_id":        spec.SessionID,
			"payload": map[string]any{
				"task_id": victim.ID,
				"reason":  "P0 incident INC-9001 preempted low-priority task",
			},
		}); err != nil {
			mgrErrCh <- err
			return driver.RunResult{SessionID: spec.SessionID, ExitCode: 1, Err: err}
		}

		select {
		case preemptDoneCh <- struct{}{}:
		default:
		}
		return driver.RunResult{SessionID: spec.SessionID, ExitCode: 0, Output: "preempted"}
	}

	debounce := 300 * time.Millisecond
	runner := manager.NewRunner(manager.RunnerConfig{
		Engine:      eng,
		OuterDriver: outerDriver,
		InnerDriver: innerDriver,
		SocketPath:  sockPath,
		WorkDir:     t.TempDir(),
		WakeTimeout: 10 * time.Second,
	})
	sched := engine.NewLoopScheduler(engine.SchedulerConfig{
		Broker:          broker,
		Store:           st,
		Debounce:        debounce,
		MaxWakesPerHour: 30,
		OuterHandler:    runner.HandleOuterWake,
		InnerHandler:    runner.HandleInnerWake,
	})
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("start scheduler: %v", err)
	}
	t.Cleanup(func() { sched.Stop() })

	// Push critical P0 incident via mockkit.Adapter.
	adapter := mockkit.NewAdapter("http://" + srv.HTTPAddr())
	pushStart := time.Now()
	if _, err := adapter.PushSignal(ctx, mockkit.P0IncidentSignal()); err != nil {
		t.Fatalf("PushSignal(P0) failed: %v", err)
	}

	// Verify immediate Outer Manager wake (bypassed 300ms debounce).
	select {
	case err := <-mgrErrCh:
		t.Fatalf("manager error: %v", err)
	case wakeAt := <-outerWakeAtCh:
		elapsed := wakeAt.Sub(pushStart)
		if elapsed >= debounce {
			t.Fatalf("expected critical P0 signal to bypass %v debounce, woke after %v", debounce, elapsed)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for immediate Outer Manager wake on P0 signal")
	}

	// Wait for Inner Manager to preempt the low-priority task.
	select {
	case err := <-mgrErrCh:
		t.Fatalf("manager error: %v", err)
	case <-preemptDoneCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Inner Manager to emit preempt")
	}

	// Verify candidate was auto-promoted (zero human gate required).
	cand, err := st.GetCandidate(ctx, "cand_p0_inc9001")
	if err != nil {
		t.Fatalf("GetCandidate(cand_p0_inc9001): %v", err)
	}
	if cand.Status != domain.CandidateAutoPromoted {
		t.Fatalf("expected P0 candidate to be auto_promoted, got %q", cand.Status)
	}

	// Verify low-priority task is now preempted and worker's next PreToolUse hook receives [MOBIUS PREEMPT] deny!
	preemptedTask, err := st.GetTask(ctx, "task_low_prio")
	if err != nil {
		t.Fatalf("GetTask(task_low_prio): %v", err)
	}
	if preemptedTask.Status != domain.TaskPreempted {
		t.Fatalf("expected task_low_prio status preempted, got %q", preemptedTask.Status)
	}

	claudeLowStdin := `{"session_id":"sess_claude_low","cwd":"/tmp/repo","tool_name":"Edit","tool_input":{"file_path":"docs.md"}}`
	var preemptOut bytes.Buffer
	code = hook.Run(ctx, hook.Options{
		Harness:      "claude",
		Event:        "pre",
		SocketPath:   sockPath,
		TimeoutMs:    500,
		Managed:      true,
		EnvSessionID: "sess_claude_low",
		EnvArsenalID: "claude_worker",
		EnvTaskID:    "task_low_prio",
	}, strings.NewReader(claudeLowStdin), &preemptOut)
	if code != 0 {
		t.Fatalf("claude pre hook (preempt) exited %d", code)
	}
	var preemptJSON struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(preemptOut.Bytes(), &preemptJSON); err != nil {
		t.Fatalf("decode claude PreToolUse preempt output %q: %v", preemptOut.String(), err)
	}
	if preemptJSON.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("expected permissionDecision=deny on PREEMPT, got %+v", preemptJSON.HookSpecificOutput)
	}
	if !strings.Contains(preemptJSON.HookSpecificOutput.PermissionDecisionReason, "[MOBIUS PREEMPT]") {
		t.Fatalf("expected [MOBIUS PREEMPT] reason, got %q", preemptJSON.HookSpecificOutput.PermissionDecisionReason)
	}
}
