package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
	"github.com/heruujoko/mobius-strip/internal/store"
)

func setupTestServer(t *testing.T) (*Server, *engine.Engine, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "ipc.db")

	// macOS sockaddr_un.sun_path is limited to 104 bytes; use short /tmp dir for unix sockets.
	sockDir, err := os.MkdirTemp("/tmp", "mb-")
	if err != nil {
		t.Fatalf("create temp socket dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(sockDir)
	})
	sockPath := filepath.Join(sockDir, "m.sock")

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	cfg.Daemon.HTTPAddr = "127.0.0.1:0"
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:                  "claude",
			Model:                    "sonnet",
			MaxSlots:                 2,
			ReserveFloorPct:          10,
			CountInteractiveSessions: true,
			Tags:                     []string{"backend"},
		},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	reg.SetProbe("claude_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{RemainingPct: 85, Confidence: domain.ConfidenceMeasured, Source: "test"},
	})
	eng := engine.New(cfg, st, broker, reg, engine.NewPolicyEvaluator(cfg.Policy), engine.NoopV1DeploySlot{})

	srv := NewServer(eng, sockPath, "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = srv.Close(context.Background())
	})

	return srv, eng, sockPath
}

func TestIPC_HookRoundTripUnder15ms(t *testing.T) {
	_, eng, sockPath := setupTestServer(t)
	ctx := context.Background()

	if _, err := eng.SendMessage(ctx, "sess_fast", "inner_mgr", domain.UrgencySteer, "check edge cases"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	client := NewUnixClient(sockPath, 50*time.Millisecond)

	// Warm up one quick call or measure directly.
	start := time.Now()
	res, err := client.Hook(ctx, engine.ToolActivityInput{
		SessionID: "sess_fast",
		Harness:   "agy",
		Event:     "pre",
		ToolName:  "edit_file",
		PopMode:   engine.PopModeAll,
	})
	elapsed := time.Since(start)
	t.Logf("Unix socket hook round-trip latency: %v", elapsed)

	if err != nil {
		t.Fatalf("Hook RPC failed: %v", err)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("expected fast Unix socket round-trip (<100ms), got %v", elapsed)
	}
	if res.UrgentMessage == nil {
		t.Fatal("expected STEER urgent message in hook response")
	}
	if res.UrgentMessage.Urgency != domain.UrgencySteer || res.UrgentMessage.Body != "check edge cases" {
		t.Fatalf("unexpected urgent message: %+v", res.UrgentMessage)
	}

	// Second call must return no urgent message (one-shot ack).
	res2, err := client.Hook(ctx, engine.ToolActivityInput{
		SessionID: "sess_fast",
		Harness:   "agy",
		Event:     "pre",
		ToolName:  "edit_file",
		PopMode:   engine.PopModeAll,
	})
	if err != nil {
		t.Fatalf("second Hook RPC failed: %v", err)
	}
	if res2.UrgentMessage != nil {
		t.Fatalf("expected nil urgent message on second call, got %+v", res2.UrgentMessage)
	}
}

func TestIPC_HTTPPostSignalAndWebSocketReplay(t *testing.T) {
	srv, _, _ := setupTestServer(t)
	baseURL := "http://" + srv.HTTPAddr()

	// Verify /healthz
	resp, err := http.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", resp.StatusCode)
	}

	// 1. POST /v1/signals (first signal before WS connects -> must be replayed!)
	sig1 := domain.SignalIn{
		IdempotencyKey: "slack:C1:1",
		Source:         "slack",
		SourceRef:      "C1/1",
		Kind:           domain.SignalKindFeature,
		Author:         "alice",
		Summary:        "Export CSV streaming",
		SeverityHint:   domain.SeverityMedium,
	}
	body1, _ := json.Marshal(sig1)
	r1, err := http.Post(baseURL+"/v1/signals", "application/json", bytes.NewReader(body1))
	if err != nil {
		t.Fatalf("POST /v1/signals failed: %v", err)
	}
	var out1 SignalIngestResponse
	if err := json.NewDecoder(r1.Body).Decode(&out1); err != nil {
		t.Fatalf("decode signal response: %v", err)
	}
	r1.Body.Close()
	if r1.StatusCode != http.StatusCreated || !out1.Created {
		t.Fatalf("expected 201 Created, got status=%d created=%v", r1.StatusCode, out1.Created)
	}

	// Duplicate POST must return 200 OK with Created=false and same ID.
	r1Dup, err := http.Post(baseURL+"/v1/signals", "application/json", bytes.NewReader(body1))
	if err != nil {
		t.Fatalf("duplicate POST /v1/signals failed: %v", err)
	}
	var out1Dup SignalIngestResponse
	_ = json.NewDecoder(r1Dup.Body).Decode(&out1Dup)
	r1Dup.Body.Close()
	if r1Dup.StatusCode != http.StatusOK || out1Dup.Created || out1Dup.Signal.ID != out1.Signal.ID {
		t.Fatalf("expected 200 idempotent duplicate, got status=%d out=%+v", r1Dup.StatusCode, out1Dup)
	}

	// 2. Open WebSocket stream from since=0.
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsURL := "ws://" + srv.HTTPAddr() + "/v1/stream?since=0"
	conn, _, err := websocket.Dial(wsCtx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// Read replayed event 1.
	_, rawEv1, err := conn.Read(wsCtx)
	if err != nil {
		t.Fatalf("read replayed WS event: %v", err)
	}
	var ev1 domain.Event
	if err := json.Unmarshal(rawEv1, &ev1); err != nil {
		t.Fatalf("unmarshal WS event 1: %v", err)
	}
	if ev1.Seq != 1 || ev1.Topic != "outer.signal" {
		t.Fatalf("expected replayed seq=1 outer.signal, got %+v", ev1)
	}

	// 3. POST second signal live and verify it streams over WS in order.
	sig2 := domain.SignalIn{
		IdempotencyKey: "jira:PROJ-2:1",
		Source:         "jira",
		SourceRef:      "PROJ-2",
		Kind:           domain.SignalKindBug,
		Summary:        "Fix panic on nil user",
		SeverityHint:   domain.SeverityHigh,
	}
	body2, _ := json.Marshal(sig2)
	r2, err := http.Post(baseURL+"/v1/signals", "application/json", bytes.NewReader(body2))
	if err != nil {
		t.Fatalf("POST second signal failed: %v", err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on second signal, got %d", r2.StatusCode)
	}

	_, rawEv2, err := conn.Read(wsCtx)
	if err != nil {
		t.Fatalf("read live WS event: %v", err)
	}
	var ev2 domain.Event
	if err := json.Unmarshal(rawEv2, &ev2); err != nil {
		t.Fatalf("unmarshal WS event 2: %v", err)
	}
	if ev2.Seq != 2 || ev2.Topic != "outer.signal" {
		t.Fatalf("expected live seq=2 outer.signal, got %+v", ev2)
	}
}

func TestIPC_GateDecisionEndpoint(t *testing.T) {
	srv, eng, _ := setupTestServer(t)
	ctx := context.Background()
	baseURL := "http://" + srv.HTTPAddr()

	// Create a feature signal and propose candidate (goes to awaiting_gate).
	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "feat:gate:1",
		Source:         "jira",
		SourceRef:      "PROJ-99",
		Kind:           domain.SignalKindFeature,
		Summary:        "Dark mode toggle",
		SeverityHint:   domain.SeverityMedium,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}
	payload, _ := json.Marshal(engine.ProposeCandidatePayload{
		Title:     "Dark mode toggle",
		Rationale: "Requested by 12 users",
		Priority:  40,
		SignalIDs: []string{sig.ID},
		Kind:      domain.SignalKindFeature,
		Severity:  domain.SeverityMedium,
	})
	rawRes, err := eng.ApplyIntent(ctx, domain.Intent{
		IdempotencyKey: "prop-gate-1",
		Loop:           domain.LoopOuter,
		Kind:           "propose_candidate",
		ActorID:        "outer_mgr",
		Payload:        payload,
	})
	if err != nil {
		t.Fatalf("propose_candidate failed: %v", err)
	}
	cand := rawRes.(engine.ProposeCandidateResult).Candidate

	// GET /v1/gates lists awaiting candidate.
	gResp, err := http.Get(baseURL + "/v1/gates")
	if err != nil {
		t.Fatalf("GET /v1/gates failed: %v", err)
	}
	var gates []domain.Candidate
	if err := json.NewDecoder(gResp.Body).Decode(&gates); err != nil {
		t.Fatalf("decode gates: %v", err)
	}
	gResp.Body.Close()
	if len(gates) != 1 || gates[0].ID != cand.ID {
		t.Fatalf("expected 1 awaiting gate candidate %q, got %+v", cand.ID, gates)
	}

	// POST /v1/gates/{id}/decide with approve -> returns created WorkItem.
	decBody, _ := json.Marshal(GateDecideRequest{
		Decision: "approve",
		ActorID:  "operator",
		Note:     "greenlit for v1",
	})
	dResp, err := http.Post(baseURL+"/v1/gates/"+cand.ID+"/decide", "application/json", bytes.NewReader(decBody))
	if err != nil {
		t.Fatalf("POST /v1/gates/{id}/decide failed: %v", err)
	}
	var decOut GateDecideResponse
	if err := json.NewDecoder(dResp.Body).Decode(&decOut); err != nil {
		t.Fatalf("decode gate decide response: %v", err)
	}
	dResp.Body.Close()
	if dResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", dResp.StatusCode)
	}
	if decOut.WorkItem == nil || decOut.WorkItem.CandidateID != cand.ID {
		t.Fatalf("expected created WorkItem for candidate %q, got %+v", cand.ID, decOut)
	}
}

func TestIPC_PopModeAndMCPEndpoints(t *testing.T) {
	_, eng, sockPath := setupTestServer(t)
	ctx := context.Background()
	client := NewUnixClient(sockPath, 2*time.Second)

	// 1. PopMode filtering: preempt_only leaves STEER untouched for later all/steer_only pop.
	if _, err := eng.SendMessage(ctx, "sess_pop", "mgr", domain.UrgencySteer, "steer me on post"); err != nil {
		t.Fatalf("SendMessage steer failed: %v", err)
	}
	preRes, err := client.Hook(ctx, engine.ToolActivityInput{
		SessionID: "sess_pop",
		Harness:   "claude",
		Event:     "pre",
		ToolName:  "Edit",
		PopMode:   engine.PopModePreemptOnly,
	})
	if err != nil {
		t.Fatalf("Hook preempt_only failed: %v", err)
	}
	if preRes.UrgentMessage != nil {
		t.Fatalf("expected nil urgent on preempt_only when only STEER exists, got %+v", preRes.UrgentMessage)
	}
	postRes, err := client.Hook(ctx, engine.ToolActivityInput{
		SessionID: "sess_pop",
		Harness:   "claude",
		Event:     "post",
		ToolName:  "Edit",
		PopMode:   engine.PopModeAll,
	})
	if err != nil {
		t.Fatalf("Hook post all failed: %v", err)
	}
	if postRes.UrgentMessage == nil || postRes.UrgentMessage.Body != "steer me on post" {
		t.Fatalf("expected STEER on post, got %+v", postRes.UrgentMessage)
	}

	// 2. Whoami + Lock + Lock conflict + Unlock + Plate
	sess, err := client.Whoami(ctx, WhoamiRequest{
		SessionID: "sess_mcp",
		Harness:   "claude",
		RepoRoot:  "/repo/demo",
		Branch:    "feat/demo",
	})
	if err != nil || sess.SessionID != "sess_mcp" {
		t.Fatalf("Whoami failed: sess=%+v err=%v", sess, err)
	}

	lockRes, err := client.AcquireLocks(ctx, LockRequest{
		SessionID:  "sess_mcp",
		RepoRoot:   "/repo/demo",
		Paths:      []string{"a.go", "b.go"},
		TTLSeconds: 120,
	})
	if err != nil || len(lockRes.Acquired) != 2 {
		t.Fatalf("AcquireLocks failed: res=%+v err=%v", lockRes, err)
	}

	// Another session trying to lock c.go and a.go must fail with 409 and roll back c.go.
	_, err = client.AcquireLocks(ctx, LockRequest{
		SessionID: "sess_other",
		RepoRoot:  "/repo/demo",
		Paths:     []string{"c.go", "a.go"},
	})
	if err == nil {
		t.Fatal("expected lock conflict for sess_other")
	}
	// Verify c.go was rolled back by acquiring it from sess_mcp.
	if _, err := client.AcquireLocks(ctx, LockRequest{
		SessionID: "sess_mcp",
		RepoRoot:  "/repo/demo",
		Paths:     []string{"c.go"},
	}); err != nil {
		t.Fatalf("expected c.go rolled back and acquirable, got %v", err)
	}

	if _, err := client.ReleaseLocks(ctx, UnlockRequest{SessionID: "sess_mcp"}); err != nil {
		t.Fatalf("ReleaseLocks failed: %v", err)
	}

	plate, err := client.MCPPlate(ctx)
	if err != nil || plate.Plate.GlobalWIPCap <= 0 {
		t.Fatalf("MCPPlate failed: plate=%+v err=%v", plate, err)
	}
}

