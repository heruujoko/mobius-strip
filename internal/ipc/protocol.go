package ipc

import (
	"fmt"
	"time"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/domain"
)

type ErrorResponse struct {
	Error string `json:"error"`
}

type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("ipc api error (%d): %s", e.StatusCode, e.Message)
}

type HealthResponse struct {
	OK        bool  `json:"ok"`
	LatestSeq int64 `json:"latest_seq"`
}

type WhoamiRequest struct {
	SessionID string             `json:"session_id"`
	Harness   string             `json:"harness,omitempty"`
	Mode      domain.SessionMode `json:"mode,omitempty"`
	Role      domain.SessionRole `json:"role,omitempty"`
	ArsenalID string             `json:"arsenal_id,omitempty"`
	TaskID    string             `json:"task_id,omitempty"`
	RepoRoot  string             `json:"repo_root,omitempty"`
	Branch    string             `json:"branch,omitempty"`
}

type BindTaskRequest struct {
	SessionID string             `json:"session_id"`
	TaskID    string             `json:"task_id"`
	Harness   string             `json:"harness,omitempty"`
	Mode      domain.SessionMode `json:"mode,omitempty"`
	Role      domain.SessionRole `json:"role,omitempty"`
	ArsenalID string             `json:"arsenal_id,omitempty"`
	RepoRoot  string             `json:"repo_root,omitempty"`
	Branch    string             `json:"branch,omitempty"`
}

type BindTaskResponse struct {
	Session domain.SessionBinding `json:"session"`
	Task    domain.Task           `json:"task"`
}

type SendMessageRequest struct {
	ToSession string         `json:"to_session"`
	FromActor string         `json:"from_actor,omitempty"`
	Urgency   domain.Urgency `json:"urgency,omitempty"`
	Body      string         `json:"body"`
}

type InboxRequest struct {
	SessionID    string `json:"session_id"`
	IncludeAcked bool   `json:"include_acked,omitempty"`
	Ack          bool   `json:"ack,omitempty"`
}

type InboxResponse struct {
	Messages []domain.MailboxMessage `json:"messages"`
}

type TaskStatusRequest struct {
	TaskID    string            `json:"task_id"`
	Status    domain.TaskStatus `json:"status"`
	PRURL     string            `json:"pr_url,omitempty"`
	TicketRef string            `json:"ticket_ref,omitempty"`
	Summary   string            `json:"summary,omitempty"`
}

type TaskStatusResponse struct {
	Task        domain.Task         `json:"task"`
	DeliveryOut *domain.DeliveryOut `json:"delivery_out,omitempty"`
}

type LockRequest struct {
	SessionID  string   `json:"session_id"`
	TaskID     string   `json:"task_id,omitempty"`
	RepoRoot   string   `json:"repo_root,omitempty"`
	Paths      []string `json:"paths"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
}

type LockResponse struct {
	Acquired  []string  `json:"acquired"`
	ExpiresAt time.Time `json:"expires_at"`
}

type UnlockRequest struct {
	SessionID string   `json:"session_id"`
	RepoRoot  string   `json:"repo_root,omitempty"`
	Paths     []string `json:"paths,omitempty"`
}

type UnlockResponse struct {
	Released bool `json:"released"`
}

type ReportDeliveryRequest struct {
	SessionID  string `json:"session_id,omitempty"`
	WorkItemID string `json:"work_item_id,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	PRURL      string `json:"pr_url,omitempty"`
	TicketRef  string `json:"ticket_ref,omitempty"`
	Summary    string `json:"summary,omitempty"`
}

type IntentResponse struct {
	Result    any  `json:"result,omitempty"`
	Duplicate bool `json:"duplicate,omitempty"`
}

type PlateResponse struct {
	Plate       arsenal.PlateSnapshot `json:"plate"`
	ActiveTasks []domain.Task         `json:"active_tasks"`
	ReadyQueue  []domain.Task         `json:"ready_queue"`
}

type SignalIngestResponse struct {
	Signal  domain.SignalIn `json:"signal"`
	Created bool            `json:"created"`
}

type GateDecideRequest struct {
	Decision string `json:"decision"`
	ActorID  string `json:"actor_id,omitempty"`
	Note     string `json:"note,omitempty"`
}

type GateDecideResponse struct {
	CandidateID string           `json:"candidate_id"`
	Decision    string           `json:"decision"`
	WorkItem    *domain.WorkItem `json:"work_item,omitempty"`
}

type ApprovalRespondRequest struct {
	Decision         string   `json:"decision"`
	ActorID          string   `json:"actor_id,omitempty"`
	Note             string   `json:"note,omitempty"`
	Question         string   `json:"question,omitempty"`
	Constraints      []string `json:"constraints,omitempty"`
	PriorityOverride *int     `json:"priority_override,omitempty"`
}

type ApprovalRespondResponse struct {
	Approval  domain.ApprovalRequest `json:"approval"`
	Candidate domain.Candidate       `json:"candidate"`
	WorkItem  *domain.WorkItem       `json:"work_item,omitempty"`
}
