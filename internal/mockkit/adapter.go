// Package mockkit provides a reference Outer Adapter client and built-in
// synthetic traffic scenarios for local testing and adopter scaffolding.
package mockkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/ipc"
)

const (
	// DefaultBaseURL is the default local mobiusd HTTP/WebSocket address.
	DefaultBaseURL = "http://127.0.0.1:7744"
	// DefaultTimeout is the explicit HTTP request timeout for Adapter calls.
	DefaultTimeout = 10 * time.Second

	maxResponseBytes = 4 << 20
)

// Adapter is a reference Outer Adapter client that pushes unified SignalIn
// events to mobiusd over HTTP and consumes DeliveryOut events over WebSocket.
// Adopters building Slack, Jira, GitHub, or PagerDuty bridges can copy this
// pattern directly.
type Adapter struct {
	BaseURL     string
	APIToken    string
	SourceToken string
	HTTPClient  *http.Client
}

// NewAdapter creates an Adapter targeting baseURL with a 10s HTTP timeout.
func NewAdapter(baseURL string) *Adapter {
	return &Adapter{
		BaseURL:    normalizeBaseURL(baseURL),
		APIToken:   strings.TrimSpace(os.Getenv("MOBIUS_API_TOKEN")),
		HTTPClient: &http.Client{Timeout: DefaultTimeout},
	}
}

// SetAPIToken sets the optional Bearer token sent to mobiusd /v1/* endpoints.
func (a *Adapter) SetAPIToken(token string) {
	a.APIToken = strings.TrimSpace(token)
}

// SetSourceToken sets the optional per-source token sent via X-Mobius-Source-Token on PushSignal.
func (a *Adapter) SetSourceToken(token string) {
	a.SourceToken = strings.TrimSpace(token)
}

// PushSignal posts a unified SignalIn to POST /v1/signals on mobiusd.
func (a *Adapter) PushSignal(ctx context.Context, sig domain.SignalIn) (ipc.SignalIngestResponse, error) {
	body, err := json.Marshal(sig)
	if err != nil {
		return ipc.SignalIngestResponse{}, fmt.Errorf("marshal signal: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL()+"/v1/signals", bytes.NewReader(body))
	if err != nil {
		return ipc.SignalIngestResponse{}, fmt.Errorf("build signal request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token := strings.TrimSpace(a.APIToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if srcToken := strings.TrimSpace(a.SourceToken); srcToken != "" {
		req.Header.Set(ipc.HeaderMobiusSourceToken, srcToken)
	}

	resp, err := a.client().Do(req)
	if err != nil {
		return ipc.SignalIngestResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return ipc.SignalIngestResponse{}, fmt.Errorf("read signal response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp ipc.ErrorResponse
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return ipc.SignalIngestResponse{}, &ipc.APIError{StatusCode: resp.StatusCode, Message: errResp.Error}
		}
		return ipc.SignalIngestResponse{}, &ipc.APIError{
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(raw)),
		}
	}

	var out ipc.SignalIngestResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return ipc.SignalIngestResponse{}, fmt.Errorf("decode signal response: %w", err)
	}
	return out, nil
}

// SubscribeDeliveries connects to WS /v1/stream?since=<sinceSeq> and streams
// DeliveryOut payloads extracted from bus.delivery / delivery.out events until
// ctx is cancelled or the connection closes.
func (a *Adapter) SubscribeDeliveries(ctx context.Context, sinceSeq int64) (<-chan domain.DeliveryOut, <-chan error) {
	deliveriesCh := make(chan domain.DeliveryOut, 16)
	errCh := make(chan error, 1)

	wsURL, err := buildStreamURL(a.baseURL(), sinceSeq)
	if err != nil {
		errCh <- err
		close(deliveriesCh)
		close(errCh)
		return deliveriesCh, errCh
	}

	var dialOpts *websocket.DialOptions
	if token := strings.TrimSpace(a.APIToken); token != "" {
		dialOpts = &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
		}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, DefaultTimeout)
	conn, _, err := websocket.Dial(dialCtx, wsURL, dialOpts)
	cancelDial()
	if err != nil {
		errCh <- fmt.Errorf("dial delivery stream: %w", err)
		close(deliveriesCh)
		close(errCh)
		return deliveriesCh, errCh
	}

	go func() {
		defer close(deliveriesCh)
		defer close(errCh)
		defer conn.CloseNow()

		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					_ = conn.Close(websocket.StatusNormalClosure, "client closed")
					return
				}
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					return
				}
				errCh <- fmt.Errorf("read delivery stream: %w", err)
				return
			}

			var ev domain.Event
			if err := json.Unmarshal(raw, &ev); err != nil {
				continue
			}
			if ev.Topic != "bus.delivery" || ev.Type != "delivery.out" {
				continue
			}

			var del domain.DeliveryOut
			if err := json.Unmarshal(ev.Payload, &del); err != nil {
				continue
			}

			select {
			case deliveriesCh <- del:
			case <-ctx.Done():
				_ = conn.Close(websocket.StatusNormalClosure, "client closed")
				return
			}
		}
	}()

	return deliveriesCh, errCh
}

// SubscribeGatePrompts connects to WS /v1/stream?since=<sinceSeq> and streams
// raw domain.Event frames on topic "bus.gate" (gate.prompt_requested,
// gate.prompt_updated, gate.reminder, gate.expired, gate.info_requested) until
// ctx is cancelled or the connection closes.
func (a *Adapter) SubscribeGatePrompts(ctx context.Context, sinceSeq int64) (<-chan domain.Event, <-chan error) {
	eventsCh := make(chan domain.Event, 16)
	errCh := make(chan error, 1)

	wsURL, err := buildStreamURL(a.baseURL(), sinceSeq)
	if err != nil {
		errCh <- err
		close(eventsCh)
		close(errCh)
		return eventsCh, errCh
	}

	var dialOpts *websocket.DialOptions
	if token := strings.TrimSpace(a.APIToken); token != "" {
		dialOpts = &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
		}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, DefaultTimeout)
	conn, _, err := websocket.Dial(dialCtx, wsURL, dialOpts)
	cancelDial()
	if err != nil {
		errCh <- fmt.Errorf("dial gate prompt stream: %w", err)
		close(eventsCh)
		close(errCh)
		return eventsCh, errCh
	}

	go func() {
		defer close(eventsCh)
		defer close(errCh)
		defer conn.CloseNow()

		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					_ = conn.Close(websocket.StatusNormalClosure, "client closed")
					return
				}
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					return
				}
				errCh <- fmt.Errorf("read gate prompt stream: %w", err)
				return
			}

			var ev domain.Event
			if err := json.Unmarshal(raw, &ev); err != nil {
				continue
			}
			if ev.Topic != "bus.gate" {
				continue
			}

			select {
			case eventsCh <- ev:
			case <-ctx.Done():
				_ = conn.Close(websocket.StatusNormalClosure, "client closed")
				return
			}
		}
	}()

	return eventsCh, errCh
}

// RespondApproval posts a human gate decision to POST /v1/approvals/{id}/respond
// using the Adapter's configured BaseURL, HTTPClient, and optional Bearer token.
func (a *Adapter) RespondApproval(ctx context.Context, approvalID string, reqBody ipc.ApprovalRespondRequest) (ipc.ApprovalRespondResponse, error) {
	body, err := json.Marshal(reqBody)
	if err != nil {
		return ipc.ApprovalRespondResponse{}, fmt.Errorf("marshal approval response: %w", err)
	}

	endpoint := a.baseURL() + "/v1/approvals/" + url.PathEscape(strings.TrimSpace(approvalID)) + "/respond"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return ipc.ApprovalRespondResponse{}, fmt.Errorf("build approval respond request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token := strings.TrimSpace(a.APIToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if srcToken := strings.TrimSpace(a.SourceToken); srcToken != "" {
		req.Header.Set(ipc.HeaderMobiusSourceToken, srcToken)
	}

	resp, err := a.client().Do(req)
	if err != nil {
		return ipc.ApprovalRespondResponse{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return ipc.ApprovalRespondResponse{}, fmt.Errorf("read approval response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp ipc.ErrorResponse
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error != "" {
			return ipc.ApprovalRespondResponse{}, &ipc.APIError{StatusCode: resp.StatusCode, Message: errResp.Error}
		}
		return ipc.ApprovalRespondResponse{}, &ipc.APIError{
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(raw)),
		}
	}

	var out ipc.ApprovalRespondResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return ipc.ApprovalRespondResponse{}, fmt.Errorf("decode approval response: %w", err)
	}
	return out, nil
}

// FeatureFlowSignals returns 2 related multi-source feature signals (Slack +
// cross-team Jira PROJ-412) that should cluster into a single feature Candidate.
func FeatureFlowSignals() []domain.SignalIn {
	now := time.Now().UTC()
	return []domain.SignalIn{
		{
			IdempotencyKey: "mock:feature-flow:slack:C04PROD:1735280001",
			Source:         "slack",
			SourceRef:      "C04PROD:1735280001.000100",
			Kind:           domain.SignalKindFeature,
			Author:         "alice.pm",
			Summary:        "Show itemized tax and total_cents breakdown in checkout receipt",
			Body:           "Customers in #product-feedback asked for an itemized tax and total_cents line in the checkout summary.",
			SeverityHint:   domain.SeverityMedium,
			ReceivedAt:     now,
		},
		{
			IdempotencyKey: "mock:feature-flow:jira-cross-team:PROJ-412",
			Source:         "jira-cross-team",
			SourceRef:      "PROJ-412",
			Kind:           domain.SignalKindFeature,
			Author:         "bob.billing",
			Summary:        "PROJ-412: Expose total_cents field and checkout receipt breakdown",
			Body:           "Cross-team billing request matching customer feedback: expose total_cents in checkout API and display it in the receipt UI.",
			SeverityHint:   domain.SeverityMedium,
			ReceivedAt:     now.Add(2 * time.Second),
		},
	}
}

// P0IncidentSignal returns a critical P0 outage signal that triggers immediate
// Outer Manager wake and Policy Gate auto-promotion.
func P0IncidentSignal() domain.SignalIn {
	return domain.SignalIn{
		IdempotencyKey: "mock:p0-preempt:pagerduty:INC-9001",
		Source:         "pagerduty",
		SourceRef:      "INC-9001",
		Kind:           domain.SignalKindIncident,
		Author:         "oncall-bot",
		Summary:        "P0: Payment webhook signature verification returning 500",
		Body:           "Production checkout error rate jumped to 18% after header canonicalization regression. Immediate hotfix required.",
		SeverityHint:   domain.SeverityCritical,
		ReceivedAt:     time.Now().UTC(),
	}
}

// LowMagHandoffSignals returns a large refactor signal suited for exercising
// low-magazine automatic STEER and baton handoff between harnesses.
func LowMagHandoffSignals() []domain.SignalIn {
	return []domain.SignalIn{
		{
			IdempotencyKey: "mock:low-mag-handoff:github:issue-884",
			Source:         "github",
			SourceRef:      "org/repo#884",
			Kind:           domain.SignalKindFeature,
			Author:         "carol.staff",
			Summary:        "Large refactor: migrate legacy storage layer to transactional repository interface",
			Body:           "Size L multi-package refactor across storage, handlers, and tests to eliminate raw SQL coupling.",
			SeverityHint:   domain.SeverityHigh,
			ReceivedAt:     time.Now().UTC(),
		},
	}
}

// ScenarioSignals returns the built-in SignalIn batch for a named mock scenario.
func ScenarioSignals(name string) ([]domain.SignalIn, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "feature-flow":
		return FeatureFlowSignals(), nil
	case "p0-preempt":
		return []domain.SignalIn{P0IncidentSignal()}, nil
	case "low-mag-handoff":
		return LowMagHandoffSignals(), nil
	default:
		return nil, fmt.Errorf("unknown mock scenario %q (valid: feature-flow, p0-preempt, low-mag-handoff)", name)
	}
}

func (a *Adapter) baseURL() string {
	return normalizeBaseURL(a.BaseURL)
}

func (a *Adapter) client() *http.Client {
	if a.HTTPClient != nil {
		return a.HTTPClient
	}
	return &http.Client{Timeout: DefaultTimeout}
}

func normalizeBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultBaseURL
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		trimmed = "http://" + trimmed
	}
	return trimmed
}

func buildStreamURL(baseURL string, sinceSeq int64) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse base url %q: %w", baseURL, err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/stream"
	q := u.Query()
	q.Set("since", strconv.FormatInt(sinceSeq, 10))
	u.RawQuery = q.Encode()
	return u.String(), nil
}
