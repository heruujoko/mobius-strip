package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/ipc"
)

const (
	defaultProtocolVersion = "2024-11-05"
	serverName             = "mobius-strip"
	serverVersion          = "0.1.0"
	maxScannerBytes        = 4 * 1024 * 1024
)

type SessionDefaults struct {
	SessionID string
	Harness   string
	Mode      domain.SessionMode
	Role      domain.SessionRole
	ArsenalID string
	TaskID    string
	RepoRoot  string
	Branch    string
}

func DefaultsFromEnv() SessionDefaults {
	mode := domain.SessionModeInteractive
	if strings.TrimSpace(os.Getenv("MOBIUS_MANAGED")) == "1" {
		mode = domain.SessionModeHeadless
	}
	role := domain.SessionRole(strings.TrimSpace(os.Getenv("MOBIUS_ROLE")))
	if role == "" {
		role = domain.SessionRoleWorker
	}
	return SessionDefaults{
		SessionID: strings.TrimSpace(os.Getenv("MOBIUS_SESSION_ID")),
		Harness:   strings.TrimSpace(os.Getenv("MOBIUS_HARNESS")),
		Mode:      mode,
		Role:      role,
		ArsenalID: strings.TrimSpace(os.Getenv("MOBIUS_ARSENAL_ID")),
		TaskID:    strings.TrimSpace(os.Getenv("MOBIUS_TASK_ID")),
		RepoRoot:  strings.TrimSpace(os.Getenv("MOBIUS_REPO_ROOT")),
		Branch:    strings.TrimSpace(os.Getenv("MOBIUS_BRANCH")),
	}
}

type Server struct {
	ingester *ingesterClient
	mu       sync.Mutex
	client   *ipc.Client
	defaults SessionDefaults
}

func NewServer(client *ipc.Client, defaults SessionDefaults) *Server {
	defaults.SessionID = strings.TrimSpace(defaults.SessionID)
	c := client
	if c != nil && defaults.SessionID != "" {
		c = c.WithSessionID(defaults.SessionID)
	}
	return &Server{
		client:   c,
		defaults: defaults,
	}
}

func (s *Server) resolvePinnedSession(argSessionID string) (string, *ipc.Client, error) {
	arg := strings.TrimSpace(argSessionID)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.defaults.SessionID != "" {
		if arg != "" && arg != s.defaults.SessionID {
			return "", nil, errors.New("session_id mismatch: cannot act as another session")
		}
		return s.defaults.SessionID, s.client, nil
	}
	if arg == "" {
		return "", nil, errors.New("session_id is required")
	}
	s.defaults.SessionID = arg
	if s.client != nil {
		s.client = s.client.WithSessionID(arg)
	}
	return arg, s.client, nil
}

func (s *Server) ipcClient() *ipc.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func (s *Server) Serve(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), maxScannerBytes)

	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error: &rpcError{
					Code:    -32700,
					Message: "parse error: " + err.Error(),
				},
			})
			continue
		}

		resp := s.handleRequest(ctx, req)
		if resp == nil {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return fmt.Errorf("encode mcp response: %w", err)
		}
	}

	if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func (s *Server) handleRequest(ctx context.Context, req rpcRequest) *rpcResponse {
	isNotification := len(bytes.TrimSpace(req.ID)) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null"))

	switch req.Method {
	case "notifications/initialized", "notifications/cancelled":
		return nil

	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		proto := strings.TrimSpace(params.ProtocolVersion)
		if proto == "" {
			proto = defaultProtocolVersion
		}
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    serverName,
					"version": serverVersion,
				},
			},
		}

	case "ping":
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": s.tools(),
			},
		}

	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			if isNotification {
				return nil
			}
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error: &rpcError{
					Code:    -32602,
					Message: "invalid tools/call params: " + err.Error(),
				},
			}
		}
		res := s.callTool(ctx, params.Name, params.Arguments)
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    -32601,
				Message: fmt.Sprintf("method not found: %s", req.Method),
			},
		}
	}
}

func (s *Server) tools() []toolDefinition {
	if s.ingester != nil {
		return ingesterToolDefinitions()
	}
	return toolDefinitions()
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) toolCallResult {
	if s.ingester != nil {
		return s.ingester.call(ctx, name, rawArgs)
	}
	if len(bytes.TrimSpace(rawArgs)) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}

	var (
		res any
		err error
	)

	switch name {
	case "mobius_whoami":
		res, err = s.toolWhoami(ctx, rawArgs)
	case "mobius_bind_task":
		res, err = s.toolBindTask(ctx, rawArgs)
	case "mobius_send":
		res, err = s.toolSend(ctx, rawArgs)
	case "mobius_inbox":
		res, err = s.toolInbox(ctx, rawArgs)
	case "mobius_status":
		res, err = s.toolStatus(ctx, rawArgs)
	case "mobius_lock":
		res, err = s.toolLock(ctx, rawArgs)
	case "mobius_unlock":
		res, err = s.toolUnlock(ctx, rawArgs)
	case "mobius_report_delivery":
		res, err = s.toolReportDelivery(ctx, rawArgs)
	case "mobius_outer_intent":
		res, err = s.toolIntent(ctx, domain.LoopOuter, rawArgs)
	case "mobius_inner_intent":
		res, err = s.toolIntent(ctx, domain.LoopInner, rawArgs)
	case "mobius_plate_snapshot":
		res, err = s.ipcClient().MCPPlate(ctx)
	default:
		return errorToolResult(fmt.Errorf("unknown tool %q", name))
	}

	if err != nil {
		return errorToolResult(err)
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		return errorToolResult(fmt.Errorf("marshal tool result: %w", err))
	}
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: string(encoded)}},
	}
}

func (s *Server) toolWhoami(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID string             `json:"session_id"`
		Harness   string             `json:"harness"`
		Mode      domain.SessionMode `json:"mode"`
		Role      domain.SessionRole `json:"role"`
		ArsenalID string             `json:"arsenal_id"`
		TaskID    string             `json:"task_id"`
		RepoRoot  string             `json:"repo_root"`
		Branch    string             `json:"branch"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	req := ipc.WhoamiRequest{
		SessionID: sessID,
		Harness:   firstNonEmpty(args.Harness, s.defaults.Harness),
		Mode:      args.Mode,
		Role:      args.Role,
		ArsenalID: firstNonEmpty(args.ArsenalID, s.defaults.ArsenalID),
		TaskID:    firstNonEmpty(args.TaskID, s.defaults.TaskID),
		RepoRoot:  firstNonEmpty(args.RepoRoot, s.defaults.RepoRoot),
		Branch:    firstNonEmpty(args.Branch, s.defaults.Branch),
	}
	if req.Mode == "" {
		req.Mode = s.defaults.Mode
	}
	if req.Role == "" {
		req.Role = s.defaults.Role
	}
	return client.Whoami(ctx, req)
}

func (s *Server) toolBindTask(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID string `json:"session_id"`
		TaskID    string `json:"task_id"`
		Harness   string `json:"harness"`
		ArsenalID string `json:"arsenal_id"`
		RepoRoot  string `json:"repo_root"`
		Branch    string `json:"branch"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	req := ipc.BindTaskRequest{
		SessionID: sessID,
		TaskID:    firstNonEmpty(args.TaskID, s.defaults.TaskID),
		Harness:   firstNonEmpty(args.Harness, s.defaults.Harness),
		Mode:      s.defaults.Mode,
		Role:      s.defaults.Role,
		ArsenalID: firstNonEmpty(args.ArsenalID, s.defaults.ArsenalID),
		RepoRoot:  firstNonEmpty(args.RepoRoot, s.defaults.RepoRoot),
		Branch:    firstNonEmpty(args.Branch, s.defaults.Branch),
	}
	return client.BindTask(ctx, req)
}

func (s *Server) toolSend(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		To        string         `json:"to"`
		ToSession string         `json:"to_session"`
		FromActor string         `json:"from_actor"`
		Urgency   domain.Urgency `json:"urgency"`
		Body      string         `json:"body"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	fromActor, client, err := s.resolvePinnedSession(args.FromActor)
	if err != nil {
		return nil, err
	}
	req := ipc.SendMessageRequest{
		ToSession: firstNonEmpty(args.To, args.ToSession),
		FromActor: fromActor,
		Urgency:   args.Urgency,
		Body:      args.Body,
	}
	return client.SendMessage(ctx, req)
}

func (s *Server) toolInbox(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID    string `json:"session_id"`
		IncludeAcked bool   `json:"include_acked"`
		Ack          bool   `json:"ack"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	req := ipc.InboxRequest{
		SessionID:    sessID,
		IncludeAcked: args.IncludeAcked,
		Ack:          args.Ack,
	}
	return client.Inbox(ctx, req)
}

func (s *Server) toolStatus(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		TaskID    string            `json:"task_id"`
		Status    domain.TaskStatus `json:"status"`
		State     domain.TaskStatus `json:"state"`
		PRURL     string            `json:"pr_url"`
		TicketRef string            `json:"ticket_ref"`
		Summary   string            `json:"summary"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	st := args.Status
	if st == "" {
		st = args.State
	}
	req := ipc.TaskStatusRequest{
		TaskID:    firstNonEmpty(args.TaskID, s.defaults.TaskID),
		Status:    st,
		PRURL:     args.PRURL,
		TicketRef: args.TicketRef,
		Summary:   args.Summary,
	}
	return s.ipcClient().UpdateTaskStatus(ctx, req)
}

func (s *Server) toolLock(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID  string   `json:"session_id"`
		TaskID     string   `json:"task_id"`
		RepoRoot   string   `json:"repo_root"`
		Paths      []string `json:"paths"`
		TTL        int      `json:"ttl"`
		TTLSeconds int      `json:"ttl_seconds"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	ttl := args.TTLSeconds
	if ttl <= 0 {
		ttl = args.TTL
	}
	req := ipc.LockRequest{
		SessionID:  sessID,
		TaskID:     firstNonEmpty(args.TaskID, s.defaults.TaskID),
		RepoRoot:   firstNonEmpty(args.RepoRoot, s.defaults.RepoRoot),
		Paths:      args.Paths,
		TTLSeconds: ttl,
	}
	return client.AcquireLocks(ctx, req)
}

func (s *Server) toolUnlock(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID string   `json:"session_id"`
		RepoRoot  string   `json:"repo_root"`
		Paths     []string `json:"paths"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	req := ipc.UnlockRequest{
		SessionID: sessID,
		RepoRoot:  firstNonEmpty(args.RepoRoot, s.defaults.RepoRoot),
		Paths:     args.Paths,
	}
	return client.ReleaseLocks(ctx, req)
}

func (s *Server) toolReportDelivery(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args struct {
		SessionID  string `json:"session_id"`
		WorkItemID string `json:"work_item_id"`
		TaskID     string `json:"task_id"`
		PRURL      string `json:"pr_url"`
		TicketRef  string `json:"ticket_ref"`
		Summary    string `json:"summary"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	sessID, client, err := s.resolvePinnedSession(args.SessionID)
	if err != nil {
		return nil, err
	}
	req := ipc.ReportDeliveryRequest{
		SessionID:  sessID,
		WorkItemID: args.WorkItemID,
		TaskID:     firstNonEmpty(args.TaskID, s.defaults.TaskID),
		PRURL:      args.PRURL,
		TicketRef:  args.TicketRef,
		Summary:    args.Summary,
	}
	return client.ReportDelivery(ctx, req)
}

func (s *Server) toolIntent(ctx context.Context, loop domain.LoopKind, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID             string          `json:"id"`
		IdempotencyKey string          `json:"idempotency_key"`
		Kind           string          `json:"kind"`
		ActorID        string          `json:"actor_id"`
		Payload        json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	kind := strings.TrimSpace(args.Kind)
	if !isAllowedIntentForLoop(loop, kind) {
		return nil, fmt.Errorf("intent kind %q is not allowed for %s loop", kind, loop)
	}

	defaultActor := "inner_mgr"
	if loop == domain.LoopOuter {
		defaultActor = "outer_mgr"
	}
	s.mu.Lock()
	pinnedSess := s.defaults.SessionID
	client := s.client
	s.mu.Unlock()
	intent := domain.Intent{
		ID:             args.ID,
		IdempotencyKey: args.IdempotencyKey,
		Loop:           loop,
		Kind:           kind,
		ActorID:        firstNonEmpty(args.ActorID, pinnedSess, defaultActor),
		Payload:        args.Payload,
	}
	return client.ApplyIntent(ctx, intent)
}

func isAllowedIntentForLoop(loop domain.LoopKind, kind string) bool {
	switch loop {
	case domain.LoopOuter:
		switch kind {
		case "cluster_signals", "propose_candidate", "attach_signal_to_candidate", "request_clarification", "dismiss_signal", "draft_delivery_notice":
			return true
		}
	case domain.LoopInner:
		switch kind {
		case "decompose_work_item", "reprioritize", "dispatch", "steer", "preempt":
			return true
		}
	}
	return false
}

func errorToolResult(err error) toolCallResult {
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: err.Error()}},
		IsError: true,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "mobius_whoami",
			Description: "Register or inspect the current Mobius session binding.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"harness":    map[string]any{"type": "string", "enum": []string{"claude", "agy", "mock"}},
					"arsenal_id": map[string]any{"type": "string"},
					"task_id":    map[string]any{"type": "string"},
					"repo_root":  map[string]any{"type": "string"},
					"branch":     map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "mobius_bind_task",
			Description: "Bind this session to a Mobius task ID.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"task_id"},
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"task_id":    map[string]any{"type": "string"},
					"repo_root":  map[string]any{"type": "string"},
					"branch":     map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "mobius_send",
			Description: "Send a cross-harness mailbox message to another session.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"to", "body"},
				"properties": map[string]any{
					"to":         map[string]any{"type": "string", "description": "Target session ID"},
					"to_session": map[string]any{"type": "string", "description": "Alias for target session ID"},
					"from_actor": map[string]any{"type": "string"},
					"urgency":    map[string]any{"type": "string", "enum": []string{"info", "steer", "preempt"}},
					"body":       map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "mobius_inbox",
			Description: "Read mailbox messages addressed to this session and optionally acknowledge them.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id":    map[string]any{"type": "string"},
					"ack":           map[string]any{"type": "boolean"},
					"include_acked": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "mobius_status",
			Description: "Transition a task's status and attach PR/ticket/summary metadata.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"task_id", "status"},
				"properties": map[string]any{
					"task_id":    map[string]any{"type": "string"},
					"status":     map[string]any{"type": "string", "enum": []string{"queued", "ready", "assigned", "in_progress", "blocked", "preempted", "in_review", "merged", "failed"}},
					"state":      map[string]any{"type": "string"},
					"pr_url":     map[string]any{"type": "string"},
					"ticket_ref": map[string]any{"type": "string"},
					"summary":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "mobius_lock",
			Description: "Acquire advisory locks on file paths or branches for a TTL.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"paths"},
				"properties": map[string]any{
					"session_id":  map[string]any{"type": "string"},
					"task_id":     map[string]any{"type": "string"},
					"repo_root":   map[string]any{"type": "string"},
					"paths":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"ttl":         map[string]any{"type": "integer", "description": "TTL in seconds"},
					"ttl_seconds": map[string]any{"type": "integer", "description": "TTL in seconds"},
				},
			},
		},
		{
			Name:        "mobius_unlock",
			Description: "Release advisory locks held by this session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{"type": "string"},
					"repo_root":  map[string]any{"type": "string"},
					"paths":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        "mobius_report_delivery",
			Description: "Mark a task merged with PR/ticket/summary and close the Möbius delivery loop when all tasks complete.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"work_item_id": map[string]any{"type": "string"},
					"task_id":      map[string]any{"type": "string"},
					"pr_url":       map[string]any{"type": "string"},
					"ticket_ref":   map[string]any{"type": "string"},
					"summary":      map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "mobius_outer_intent",
			Description: "Emit a typed Outer Loop Manager intent (cluster_signals, propose_candidate, attach_signal_to_candidate, request_clarification, dismiss_signal, draft_delivery_notice).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"kind", "payload"},
				"properties": map[string]any{
					"idempotency_key": map[string]any{"type": "string"},
					"kind":            map[string]any{"type": "string", "enum": []string{"cluster_signals", "propose_candidate", "attach_signal_to_candidate", "request_clarification", "dismiss_signal", "draft_delivery_notice"}},
					"actor_id":        map[string]any{"type": "string"},
					"payload":         map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:        "mobius_inner_intent",
			Description: "Emit a typed Inner Loop Manager intent (decompose_work_item, reprioritize, dispatch, steer, preempt).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"kind", "payload"},
				"properties": map[string]any{
					"idempotency_key": map[string]any{"type": "string"},
					"kind":            map[string]any{"type": "string", "enum": []string{"decompose_work_item", "reprioritize", "dispatch", "steer", "preempt"}},
					"actor_id":        map[string]any{"type": "string"},
					"payload":         map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:        "mobius_plate_snapshot",
			Description: "Fetch live Arsenal capacity, quota magazines, active tasks, and ready queue.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}
