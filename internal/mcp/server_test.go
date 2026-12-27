package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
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

func setupMCPDaemon(t *testing.T) (*engine.Engine, *ipc.Client) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "mcp.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sockDir, err := os.MkdirTemp("/tmp", "mbm-")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "m.sock")

	cfg := config.Default()
	cfg.Daemon.SocketPath = sockPath
	cfg.Arsenal = map[string]config.ArsenalConfig{
		"claude_worker": {
			Harness:         "claude",
			Model:           "sonnet",
			MaxSlots:        2,
			ReserveFloorPct: 10,
			Tags:            []string{"backend"},
		},
	}

	broker := bus.NewBroker(st)
	reg := arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	reg.SetProbe("claude_worker", &arsenal.StaticProbe{
		Status: domain.MagazineStatus{RemainingPct: 80, Confidence: domain.ConfidenceMeasured, Source: "test"},
	})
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

	client := ipc.NewUnixClient(sockPath, 2*time.Second)
	return eng, client
}

type rpcSession struct {
	t      *testing.T
	writer io.WriteCloser
	reader *bufio.Scanner
	done   chan error
}

func startMCPPipe(t *testing.T, srv *Server) *rpcSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx, inR, outW)
		_ = outW.Close()
	}()

	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
		<-done
		_ = outR.Close()
	})

	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	return &rpcSession{
		t:      t,
		writer: inW,
		reader: sc,
		done:   done,
	}
}

func (s *rpcSession) call(id any, method string, params any) map[string]any {
	s.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		s.t.Fatalf("marshal rpc req: %v", err)
	}
	if _, err := s.writer.Write(append(raw, '\n')); err != nil {
		s.t.Fatalf("write rpc req: %v", err)
	}
	if !s.reader.Scan() {
		s.t.Fatalf("expected rpc response for %s, got EOF (err=%v)", method, s.reader.Err())
	}
	var resp map[string]any
	if err := json.Unmarshal(s.reader.Bytes(), &resp); err != nil {
		s.t.Fatalf("unmarshal rpc resp (%q): %v", s.reader.Text(), err)
	}
	return resp
}

func (s *rpcSession) notify(method string, params any) {
	s.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		s.t.Fatalf("marshal rpc notification: %v", err)
	}
	if _, err := s.writer.Write(append(raw, '\n')); err != nil {
		s.t.Fatalf("write rpc notification: %v", err)
	}
}

func TestMCP_InitializeAndToolsList(t *testing.T) {
	_, client := setupMCPDaemon(t)
	mcpSrv := NewServer(client, SessionDefaults{
		SessionID: "sess_init",
		Harness:   "claude",
	})
	pipe := startMCPPipe(t, mcpSrv)

	initResp := pipe.call(1, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0"},
	})
	if initResp["error"] != nil {
		t.Fatalf("initialize returned error: %+v", initResp["error"])
	}
	res := initResp["result"].(map[string]any)
	if res["protocolVersion"] != "2024-11-05" {
		t.Fatalf("unexpected protocolVersion: %v", res["protocolVersion"])
	}

	// Notification must not produce a response before the next call.
	pipe.notify("notifications/initialized", map[string]any{})

	pingResp := pipe.call(2, "ping", nil)
	if pingResp["error"] != nil {
		t.Fatalf("ping returned error: %+v", pingResp["error"])
	}

	listResp := pipe.call(3, "tools/list", nil)
	if listResp["error"] != nil {
		t.Fatalf("tools/list returned error: %+v", listResp["error"])
	}
	listResult := listResp["result"].(map[string]any)
	toolsRaw := listResult["tools"].([]any)

	expected := map[string]bool{
		"mobius_whoami":          false,
		"mobius_bind_task":       false,
		"mobius_send":            false,
		"mobius_inbox":           false,
		"mobius_status":          false,
		"mobius_lock":            false,
		"mobius_unlock":          false,
		"mobius_report_delivery": false,
		"mobius_outer_intent":    false,
		"mobius_inner_intent":    false,
		"mobius_plate_snapshot":  false,
	}

	for _, item := range toolsRaw {
		tool := item.(map[string]any)
		name, _ := tool["name"].(string)
		if _, ok := expected[name]; ok {
			expected[name] = true
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("tool %q missing valid object inputSchema: %+v", name, tool["inputSchema"])
		}
	}

	for name, seen := range expected {
		if !seen {
			t.Fatalf("expected tool %q in tools/list", name)
		}
	}
}

func TestMCP_SendAndReadInboxRoundTrip(t *testing.T) {
	_, client := setupMCPDaemon(t)

	srvA := NewServer(client, SessionDefaults{SessionID: "sess_a", Harness: "claude"})
	srvB := NewServer(client, SessionDefaults{SessionID: "sess_b", Harness: "agy"})

	pipeA := startMCPPipe(t, srvA)
	pipeB := startMCPPipe(t, srvB)

	// Session A sends a STEER message to sess_b.
	sendResp := pipeA.call(1, "tools/call", map[string]any{
		"name": "mobius_send",
		"arguments": map[string]any{
			"to":      "sess_b",
			"urgency": "steer",
			"body":    "check schema",
		},
	})
	if sendResp["error"] != nil {
		t.Fatalf("mobius_send rpc error: %+v", sendResp["error"])
	}
	sendRes := sendResp["result"].(map[string]any)
	if isErr, _ := sendRes["isError"].(bool); isErr {
		t.Fatalf("mobius_send tool error: %+v", sendRes)
	}

	// Session B reads inbox with ack=true.
	inboxResp := pipeB.call(1, "tools/call", map[string]any{
		"name": "mobius_inbox",
		"arguments": map[string]any{
			"ack": true,
		},
	})
	if inboxResp["error"] != nil {
		t.Fatalf("mobius_inbox rpc error: %+v", inboxResp["error"])
	}
	inboxRes := inboxResp["result"].(map[string]any)
	if isErr, _ := inboxRes["isError"].(bool); isErr {
		t.Fatalf("mobius_inbox tool error: %+v", inboxRes)
	}
	content := inboxRes["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)

	var decoded ipc.InboxResponse
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("unmarshal inbox text (%q): %v", text, err)
	}
	if len(decoded.Messages) != 1 || decoded.Messages[0].Body != "check schema" || decoded.Messages[0].Urgency != domain.UrgencySteer {
		t.Fatalf("unexpected inbox messages: %+v", decoded.Messages)
	}

	// Reading inbox again without include_acked returns empty list (messages were acked!).
	inboxResp2 := pipeB.call(2, "tools/call", map[string]any{
		"name":      "mobius_inbox",
		"arguments": map[string]any{},
	})
	content2 := inboxResp2["result"].(map[string]any)["content"].([]any)
	text2 := content2[0].(map[string]any)["text"].(string)
	var decoded2 ipc.InboxResponse
	if err := json.Unmarshal([]byte(text2), &decoded2); err != nil {
		t.Fatalf("unmarshal second inbox text: %v", err)
	}
	if len(decoded2.Messages) != 0 {
		t.Fatalf("expected 0 unacked messages after ack=true, got %+v", decoded2.Messages)
	}
}

func TestMCP_ManagerIntentValidation(t *testing.T) {
	eng, client := setupMCPDaemon(t)
	ctx := context.Background()

	// Seed a critical signal and auto-promote to a WorkItem.
	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "mcp-sig-1",
		Source:         "pagerduty",
		SourceRef:      "INC-55",
		Kind:           domain.SignalKindBug,
		Summary:        "DB pool exhaustion",
		SeverityHint:   domain.SeverityCritical,
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}

	mgrSrv := NewServer(client, SessionDefaults{
		SessionID: "mgr_1",
		Harness:   "claude",
		Role:      domain.SessionRoleInnerMgr,
	})
	pipe := startMCPPipe(t, mgrSrv)

	// 1. Valid outer intent proposes candidate & auto-promotes critical bug.
	outerResp := pipe.call(1, "tools/call", map[string]any{
		"name": "mobius_outer_intent",
		"arguments": map[string]any{
			"idempotency_key": "outer-prop-1",
			"kind":            "propose_candidate",
			"payload": map[string]any{
				"title":      "Fix DB pool exhaustion",
				"signal_ids": []string{sig.ID},
				"kind":       "bug",
				"severity":   "critical",
			},
		},
	})
	outerRes := outerResp["result"].(map[string]any)
	if isErr, _ := outerRes["isError"].(bool); isErr {
		t.Fatalf("expected valid outer intent to succeed, got %+v", outerRes)
	}

	// 2. Invalid inner intent (unknown work_item / invalid transition) returns isError=true without crashing loop.
	badInnerResp := pipe.call(2, "tools/call", map[string]any{
		"name": "mobius_inner_intent",
		"arguments": map[string]any{
			"idempotency_key": "inner-bad-1",
			"kind":            "dispatch",
			"payload": map[string]any{
				"task_id": "nonexistent_task",
			},
		},
	})
	if badInnerResp["error"] != nil {
		t.Fatalf("expected tool-level isError, not transport error: %+v", badInnerResp["error"])
	}
	badRes := badInnerResp["result"].(map[string]any)
	if isErr, _ := badRes["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for invalid inner intent, got %+v", badRes)
	}
	errText := badRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(errText, "not found") {
		t.Fatalf("expected structured not found error message, got %q", errText)
	}

	// 3. Cross-loop guard: calling outer intent kind via mobius_inner_intent must be rejected cleanly.
	crossLoopResp := pipe.call(3, "tools/call", map[string]any{
		"name": "mobius_inner_intent",
		"arguments": map[string]any{
			"kind":    "dismiss_signal",
			"payload": map[string]any{"signal_id": sig.ID},
		},
	})
	crossRes := crossLoopResp["result"].(map[string]any)
	if isErr, _ := crossRes["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for cross-loop intent kind, got %+v", crossRes)
	}

	// 4. Verify server is still healthy and responds to mobius_plate_snapshot.
	plateResp := pipe.call(4, "tools/call", map[string]any{
		"name":      "mobius_plate_snapshot",
		"arguments": map[string]any{},
	})
	plateRes := plateResp["result"].(map[string]any)
	if isErr, _ := plateRes["isError"].(bool); isErr {
		t.Fatalf("expected plate snapshot to succeed after error, got %+v", plateRes)
	}
	var rawBuf bytes.Buffer
	rawBuf.WriteString(plateRes["content"].([]any)[0].(map[string]any)["text"].(string))
	var plate ipc.PlateResponse
	if err := json.Unmarshal(rawBuf.Bytes(), &plate); err != nil {
		t.Fatalf("decode plate snapshot: %v", err)
	}
	if len(plate.Plate.Arsenals) != 1 || plate.Plate.Arsenals[0].ID != "claude_worker" {
		t.Fatalf("unexpected plate snapshot: %+v", plate)
	}
}

func TestMCP_PinnedSessionCannotSpoofAnotherSession(t *testing.T) {
	eng, client := setupMCPDaemon(t)
	ctx := context.Background()

	// Seed a message in sess_b's inbox and a lock owned by sess_b.
	if _, err := eng.SendMessage(ctx, "sess_b", "inner_mgr", domain.UrgencyInfo, "private to sess_b"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if _, err := client.AcquireLocks(ctx, ipc.LockRequest{
		SessionID:  "sess_b",
		RepoRoot:   "/repo/app",
		Paths:      []string{"owned.go"},
		TTLSeconds: 300,
	}); err != nil {
		t.Fatalf("AcquireLocks(sess_b) failed: %v", err)
	}

	// Pinned MCP server for sess_a tries to act as sess_b.
	srvA := NewServer(client, SessionDefaults{SessionID: "sess_a", Harness: "claude"})
	pipeA := startMCPPipe(t, srvA)

	// 1. Spoofed mobius_inbox with session_id: "sess_b" -> isError: true.
	inboxResp := pipeA.call(1, "tools/call", map[string]any{
		"name": "mobius_inbox",
		"arguments": map[string]any{
			"session_id": "sess_b",
			"ack":        true,
		},
	})
	if isErr, _ := inboxResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for spoofed mobius_inbox, got %+v", inboxResp)
	}

	// 2. Spoofed mobius_unlock with session_id: "sess_b" -> isError: true.
	unlockResp := pipeA.call(2, "tools/call", map[string]any{
		"name": "mobius_unlock",
		"arguments": map[string]any{
			"session_id": "sess_b",
		},
	})
	if isErr, _ := unlockResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for spoofed mobius_unlock, got %+v", unlockResp)
	}

	// 3. Spoofed mobius_bind_task with session_id: "sess_b" -> isError: true.
	bindResp := pipeA.call(3, "tools/call", map[string]any{
		"name": "mobius_bind_task",
		"arguments": map[string]any{
			"session_id": "sess_b",
			"task_id":    "t_any",
		},
	})
	if isErr, _ := bindResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for spoofed mobius_bind_task, got %+v", bindResp)
	}

	// 4. Verify sess_b's inbox and lock remain completely untouched.
	msgs, err := eng.Store().ListInbox(ctx, "sess_b", false)
	if err != nil || len(msgs) != 1 || msgs[0].Body != "private to sess_b" {
		t.Fatalf("expected sess_b inbox untouched, got msgs=%+v err=%v", msgs, err)
	}
	conflict, err := eng.Store().CheckLockConflict(ctx, "file:/repo/app:owned.go", "sess_a", time.Now().UTC())
	if err != nil || conflict == nil || conflict.OwnerSession != "sess_b" {
		t.Fatalf("expected sess_b lock untouched, got conflict=%+v err=%v", conflict, err)
	}

	// 5. Unpinned MCP server establishes identity on first call and rejects switching mid-connection.
	srvUnpinned := NewServer(client, SessionDefaults{Harness: "agy"})
	pipeU := startMCPPipe(t, srvUnpinned)

	firstResp := pipeU.call(1, "tools/call", map[string]any{
		"name":      "mobius_whoami",
		"arguments": map[string]any{"session_id": "sess_u1"},
	})
	if isErr, _ := firstResp["result"].(map[string]any)["isError"].(bool); isErr {
		t.Fatalf("expected first unpinned call to succeed and pin session, got %+v", firstResp)
	}

	switchResp := pipeU.call(2, "tools/call", map[string]any{
		"name":      "mobius_inbox",
		"arguments": map[string]any{"session_id": "sess_b"},
	})
	if isErr, _ := switchResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true when switching session mid-connection, got %+v", switchResp)
	}
}

func TestMCP_OuterTriageIntentsAllowed(t *testing.T) {
	if !isAllowedIntentForLoop(domain.LoopOuter, "attach_signal_to_candidate") {
		t.Fatal("expected attach_signal_to_candidate allowed for outer loop")
	}
	if !isAllowedIntentForLoop(domain.LoopOuter, "request_clarification") {
		t.Fatal("expected request_clarification allowed for outer loop")
	}
	if isAllowedIntentForLoop(domain.LoopInner, "attach_signal_to_candidate") {
		t.Fatal("expected attach_signal_to_candidate disallowed for inner loop")
	}
	if isAllowedIntentForLoop(domain.LoopInner, "request_clarification") {
		t.Fatal("expected request_clarification disallowed for inner loop")
	}

	eng, client := setupMCPDaemon(t)
	ctx := context.Background()

	sig, _, err := eng.IngestSignal(ctx, domain.SignalIn{
		IdempotencyKey: "mcp-clar-1",
		Source:         "slack",
		SourceRef:      "C1/clar",
		Kind:           domain.SignalKindQuestion,
		Summary:        "Something looks broken after deploy",
	})
	if err != nil {
		t.Fatalf("IngestSignal failed: %v", err)
	}

	srv := NewServer(client, SessionDefaults{SessionID: "outer_1", Harness: "claude", Role: domain.SessionRoleOuterMgr})
	pipe := startMCPPipe(t, srv)

	resp := pipe.call(1, "tools/call", map[string]any{
		"name": "mobius_outer_intent",
		"arguments": map[string]any{
			"idempotency_key": "outer:clar:1",
			"kind":            "request_clarification",
			"payload": map[string]any{
				"signal_id": sig.ID,
				"question":  "Which endpoint returned an error?",
			},
		},
	})
	res := resp["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("expected request_clarification MCP intent to succeed, got %+v", res)
	}

	// Verify schema enum includes the new outer intents.
	listResp := pipe.call(2, "tools/list", nil)
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	foundEnum := false
	for _, raw := range tools {
		tool := raw.(map[string]any)
		if tool["name"] != "mobius_outer_intent" {
			continue
		}
		enumVals := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)["enum"].([]any)
		seenAttach, seenClar := false, false
		for _, v := range enumVals {
			if v == "attach_signal_to_candidate" {
				seenAttach = true
			}
			if v == "request_clarification" {
				seenClar = true
			}
		}
		if !seenAttach || !seenClar {
			t.Fatalf("expected outer intent enum to include attach_signal_to_candidate and request_clarification, got %v", enumVals)
		}
		foundEnum = true
	}
	if !foundEnum {
		t.Fatal("mobius_outer_intent not found in tools/list")
	}
}
