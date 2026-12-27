package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/engine"
)

const defaultClientTimeout = 50 * time.Millisecond

type Client struct {
	baseURL    string
	httpClient *http.Client

	mu        sync.RWMutex
	apiToken  string
	sessionID string
}

func NewUnixClient(socketPath string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = defaultClientTimeout
	}
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	return &Client{
		baseURL: "http://unix",
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   timeout,
		},
	}
}

func NewHTTPClient(baseURL string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		baseURL = "http://" + baseURL
	}
	return &Client{
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout: timeout,
		},
		apiToken: strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")),
	}
}

func (c *Client) SetAPIToken(token string) {
	c.mu.Lock()
	c.apiToken = strings.TrimSpace(token)
	c.mu.Unlock()
}

func (c *Client) SetSessionID(sessionID string) {
	c.mu.Lock()
	c.sessionID = strings.TrimSpace(sessionID)
	c.mu.Unlock()
}

func (c *Client) WithSessionID(sessionID string) *Client {
	c.mu.RLock()
	token := c.apiToken
	c.mu.RUnlock()
	return &Client{
		baseURL:    c.baseURL,
		httpClient: c.httpClient,
		apiToken:   token,
		sessionID:  strings.TrimSpace(sessionID),
	}
}

func (c *Client) Hook(ctx context.Context, req engine.ToolActivityInput) (engine.ToolActivityResult, error) {
	var out engine.ToolActivityResult
	err := c.doJSON(ctx, http.MethodPost, "/internal/hook", req, &out)
	return out, err
}

func (c *Client) Whoami(ctx context.Context, req WhoamiRequest) (domain.SessionBinding, error) {
	var out domain.SessionBinding
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/whoami", req, &out)
	return out, err
}

func (c *Client) BindTask(ctx context.Context, req BindTaskRequest) (BindTaskResponse, error) {
	var out BindTaskResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/bind_task", req, &out)
	return out, err
}

func (c *Client) SendMessage(ctx context.Context, req SendMessageRequest) (domain.MailboxMessage, error) {
	var out domain.MailboxMessage
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/send", req, &out)
	return out, err
}

func (c *Client) Inbox(ctx context.Context, req InboxRequest) (InboxResponse, error) {
	var out InboxResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/inbox", req, &out)
	return out, err
}

func (c *Client) UpdateTaskStatus(ctx context.Context, req TaskStatusRequest) (TaskStatusResponse, error) {
	var out TaskStatusResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/status", req, &out)
	return out, err
}

func (c *Client) AcquireLocks(ctx context.Context, req LockRequest) (LockResponse, error) {
	var out LockResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/lock", req, &out)
	return out, err
}

func (c *Client) ReleaseLocks(ctx context.Context, req UnlockRequest) (UnlockResponse, error) {
	var out UnlockResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/unlock", req, &out)
	return out, err
}

func (c *Client) ReportDelivery(ctx context.Context, req ReportDeliveryRequest) (TaskStatusResponse, error) {
	var out TaskStatusResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/report_delivery", req, &out)
	return out, err
}

func (c *Client) ApplyIntent(ctx context.Context, intent domain.Intent) (IntentResponse, error) {
	var out IntentResponse
	err := c.doJSON(ctx, http.MethodPost, "/internal/mcp/intent", intent, &out)
	return out, err
}

func (c *Client) MCPPlate(ctx context.Context) (PlateResponse, error) {
	var out PlateResponse
	err := c.doJSON(ctx, http.MethodGet, "/internal/mcp/plate", nil, &out)
	return out, err
}

// --- Public HTTP API methods (Operator CLI / Adapters) ---

func (c *Client) Healthz(ctx context.Context) (HealthResponse, error) {
	var out HealthResponse
	err := c.doJSON(ctx, http.MethodGet, "/healthz", nil, &out)
	return out, err
}

func (c *Client) IngestSignal(ctx context.Context, sig domain.SignalIn) (SignalIngestResponse, error) {
	var out SignalIngestResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/signals", sig, &out)
	return out, err
}

func (c *Client) ListEvents(ctx context.Context, sinceSeq int64, limit int) ([]domain.Event, error) {
	q := url.Values{}
	q.Set("since", strconv.FormatInt(sinceSeq, 10))
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out []domain.Event
	err := c.doJSON(ctx, http.MethodGet, "/v1/events?"+q.Encode(), nil, &out)
	return out, err
}

func (c *Client) ListGates(ctx context.Context) ([]domain.Candidate, error) {
	var out []domain.Candidate
	err := c.doJSON(ctx, http.MethodGet, "/v1/gates", nil, &out)
	return out, err
}

func (c *Client) DecideGate(ctx context.Context, candidateID string, req GateDecideRequest) (GateDecideResponse, error) {
	var out GateDecideResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/gates/"+url.PathEscape(candidateID)+"/decide", req, &out)
	return out, err
}

func (c *Client) ListApprovals(ctx context.Context, statusFilter string) ([]domain.ApprovalRequest, error) {
	path := "/v1/approvals"
	if statusFilter != "" {
		path += "?status=" + url.QueryEscape(statusFilter)
	}
	var out []domain.ApprovalRequest
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) GetApproval(ctx context.Context, approvalID string) (domain.ApprovalRequest, error) {
	var out domain.ApprovalRequest
	err := c.doJSON(ctx, http.MethodGet, "/v1/approvals/"+url.PathEscape(approvalID), nil, &out)
	return out, err
}

func (c *Client) RespondApproval(ctx context.Context, approvalID string, req ApprovalRespondRequest) (ApprovalRespondResponse, error) {
	var out ApprovalRespondResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/approvals/"+url.PathEscape(approvalID)+"/respond", req, &out)
	return out, err
}

func (c *Client) PlateSnapshot(ctx context.Context) (arsenal.PlateSnapshot, error) {
	var out arsenal.PlateSnapshot
	err := c.doJSON(ctx, http.MethodGet, "/v1/plate", nil, &out)
	return out, err
}

func (c *Client) ListDeliveries(ctx context.Context) ([]domain.Delivery, error) {
	var out []domain.Delivery
	err := c.doJSON(ctx, http.MethodGet, "/v1/deliveries", nil, &out)
	return out, err
}

func (c *Client) ListTasks(ctx context.Context, statusFilter string) ([]domain.Task, error) {
	path := "/v1/tasks"
	if statusFilter != "" {
		path += "?status=" + url.QueryEscape(statusFilter)
	}
	var out []domain.Task
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) ListWorkItems(ctx context.Context, statusFilter string) ([]domain.WorkItem, error) {
	path := "/v1/work_items"
	if statusFilter != "" {
		path += "?status=" + url.QueryEscape(statusFilter)
	}
	var out []domain.WorkItem
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) ListSignals(ctx context.Context, statusFilter string) ([]domain.SignalIn, error) {
	path := "/v1/signals"
	if statusFilter != "" {
		path += "?status=" + url.QueryEscape(statusFilter)
	}
	var out []domain.SignalIn
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody, respDst any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.mu.RLock()
	apiToken := c.apiToken
	sessionID := c.sessionID
	c.mu.RUnlock()
	if apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+apiToken)
	}
	if sessionID != "" {
		req.Header.Set(HeaderMobiusSession, sessionID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp ErrorResponse
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return &APIError{StatusCode: resp.StatusCode, Message: errResp.Error}
		}
		return &APIError{StatusCode: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}

	if respDst != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respDst); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
