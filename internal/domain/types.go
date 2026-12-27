package domain

import (
	"encoding/json"
	"time"
)

type SignalKind string

const (
	SignalKindFeature  SignalKind = "feature"
	SignalKindBug      SignalKind = "bug"
	SignalKindIncident SignalKind = "incident"
	SignalKindFeedback SignalKind = "feedback"
	SignalKindQuestion SignalKind = "question"
)

type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

type SignalStatus string

const (
	SignalIngested  SignalStatus = "ingested"
	SignalClustered SignalStatus = "clustered"
	SignalDismissed SignalStatus = "dismissed"
)

type SignalIn struct {
	ID             string         `json:"id"`
	IdempotencyKey string         `json:"idempotency_key"`
	Source         string         `json:"source"`
	SourceRef      string         `json:"source_ref"`
	Kind           SignalKind     `json:"kind"`
	Author         string         `json:"author"`
	Summary        string         `json:"summary"`
	Body           string         `json:"body"`
	SeverityHint   Severity       `json:"severity_hint"`
	Status         SignalStatus   `json:"status,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
	ReceivedAt     time.Time      `json:"received_at"`
}

type CandidateStatus string

const (
	CandidateTriaging     CandidateStatus = "triaging"
	CandidateAwaitingGate CandidateStatus = "awaiting_gate"
	CandidateAutoPromoted CandidateStatus = "auto_promoted"
	CandidateDeferred     CandidateStatus = "deferred"
	CandidateDismissed    CandidateStatus = "dismissed"
)

type Candidate struct {
	ID        string          `json:"id"`
	Status    CandidateStatus `json:"status"`
	Priority  int             `json:"priority"`
	Rationale string          `json:"rationale"`
	Title     string          `json:"title"`
	SignalIDs []string        `json:"signal_ids"`
	Kind      SignalKind      `json:"kind"`
	Severity  Severity        `json:"severity"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type ReplyTarget struct {
	Source    string `json:"source"`
	SourceRef string `json:"source_ref"`
}

type WorkItemStatus string

const (
	WorkItemPromoted  WorkItemStatus = "promoted"
	WorkItemPlanning  WorkItemStatus = "planning"
	WorkItemActive    WorkItemStatus = "active"
	WorkItemDelivered WorkItemStatus = "delivered"
	WorkItemCancelled WorkItemStatus = "cancelled"
)

type WorkItem struct {
	ID           string         `json:"id"`
	CandidateID  string         `json:"candidate_id"`
	Status       WorkItemStatus `json:"status"`
	Title        string         `json:"title"`
	Description  string         `json:"description,omitempty"`
	ReplyTargets []ReplyTarget  `json:"reply_targets,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

type TaskSize string

const (
	SizeS  TaskSize = "S"
	SizeM  TaskSize = "M"
	SizeL  TaskSize = "L"
	SizeXL TaskSize = "XL"
)

func (s TaskSize) Valid() bool {
	switch s {
	case SizeS, SizeM, SizeL, SizeXL:
		return true
	default:
		return false
	}
}

type TaskStatus string

const (
	TaskQueued     TaskStatus = "queued"
	TaskReady      TaskStatus = "ready"
	TaskAssigned   TaskStatus = "assigned"
	TaskInProgress TaskStatus = "in_progress"
	TaskBlocked    TaskStatus = "blocked"
	TaskPreempted  TaskStatus = "preempted"
	TaskInReview   TaskStatus = "in_review"
	TaskMerged     TaskStatus = "merged"
	TaskFailed     TaskStatus = "failed"
)

type Task struct {
	ID          string     `json:"id"`
	WorkItemID  string     `json:"work_item_id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Status      TaskStatus `json:"status"`
	Size        TaskSize   `json:"size"`
	Priority    int        `json:"priority"`
	DependsOn   []string   `json:"depends_on,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	ArsenalID   string     `json:"arsenal_id,omitempty"`
	SessionID   string     `json:"session_id,omitempty"`
	RepoRoot    string     `json:"repo_root,omitempty"`
	Branch      string     `json:"branch,omitempty"`
	PRURL       string     `json:"pr_url,omitempty"`
	TicketRef   string     `json:"ticket_ref,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type DeploySlotState string

const (
	DeploySlotSkippedV1  DeploySlotState = "skipped_v1"
	DeploySlotPending    DeploySlotState = "pending"
	DeploySlotDeployed   DeploySlotState = "deployed"
	DeploySlotRolledBack DeploySlotState = "rolled_back"
)

type DeliveryStatus string

const (
	DeliveryAssembled DeliveryStatus = "assembled"
	DeliveryNotified  DeliveryStatus = "notified"
)

type Delivery struct {
	ID              string          `json:"id"`
	IdempotencyKey  string          `json:"idempotency_key"`
	WorkItemID      string          `json:"work_item_id"`
	Status          DeliveryStatus  `json:"status"`
	DeploySlotState DeploySlotState `json:"deploy_slot_state"`
	PRURLs          []string        `json:"pr_urls,omitempty"`
	TicketRefs      []string        `json:"ticket_refs,omitempty"`
	Summary         string          `json:"summary"`
	ReplyTargets    []ReplyTarget   `json:"reply_targets,omitempty"`
	CompletedAt     time.Time       `json:"completed_at"`
}

type DeliveryOutStatus string

const (
	DeliveryOutDelivered DeliveryOutStatus = "delivered"
	DeliveryOutDeferred  DeliveryOutStatus = "deferred"
	DeliveryOutRejected  DeliveryOutStatus = "rejected"
	DeliveryOutDeployed  DeliveryOutStatus = "deployed"
)

type DeliveryOut struct {
	DeliveryID     string            `json:"delivery_id"`
	IdempotencyKey string            `json:"idempotency_key"`
	WorkItemID     string            `json:"work_item_id"`
	Status         DeliveryOutStatus `json:"status"`
	PRURLs         []string          `json:"pr_urls"`
	TicketRefs     []string          `json:"ticket_refs"`
	Summary        string            `json:"summary"`
	ReplyTargets   []ReplyTarget     `json:"reply_targets"`
	CompletedAt    time.Time         `json:"completed_at"`
}

type Urgency string

const (
	UrgencyInfo    Urgency = "info"
	UrgencySteer   Urgency = "steer"
	UrgencyPreempt Urgency = "preempt"
)

type MailboxMessage struct {
	ID          string     `json:"id"`
	ToSession   string     `json:"to_session"`
	FromActor   string     `json:"from_actor"`
	Urgency     Urgency    `json:"urgency"`
	Body        string     `json:"body"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
	AckedAt     *time.Time `json:"acked_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

type SessionMode string

const (
	SessionModeInteractive SessionMode = "interactive"
	SessionModeHeadless    SessionMode = "headless"
)

type SessionRole string

const (
	SessionRoleWorker   SessionRole = "worker"
	SessionRoleOuterMgr SessionRole = "outer_mgr"
	SessionRoleInnerMgr SessionRole = "inner_mgr"
)

type SessionBinding struct {
	SessionID   string      `json:"session_id"`
	Harness     string      `json:"harness"`
	Mode        SessionMode `json:"mode"`
	Role        SessionRole `json:"role"`
	ArsenalID   string      `json:"arsenal_id,omitempty"`
	TaskID      string      `json:"task_id,omitempty"`
	RepoRoot    string      `json:"repo_root,omitempty"`
	Branch      string      `json:"branch,omitempty"`
	ActiveFiles []string    `json:"active_files,omitempty"`
	LastSeenAt  time.Time   `json:"last_seen_at"`
}

type AdvisoryLock struct {
	ResourceKey  string    `json:"resource_key"`
	OwnerSession string    `json:"owner_session"`
	TaskID       string    `json:"task_id,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type MagazineConfidence string

const (
	ConfidenceMeasured  MagazineConfidence = "measured"
	ConfidenceEstimated MagazineConfidence = "estimated"
	ConfidenceUnknown   MagazineConfidence = "unknown"
)

type MagazineStatus struct {
	RemainingPct int                `json:"remaining_pct"`
	Confidence   MagazineConfidence `json:"confidence"`
	ResetAt      *time.Time         `json:"reset_at,omitempty"`
	Window       string             `json:"window,omitempty"`
	Source       string             `json:"source,omitempty"`
}

type Event struct {
	Seq           int64           `json:"seq"`
	Topic         string          `json:"topic"`
	Type          string          `json:"type"`
	ActorID       string          `json:"actor_id"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	Payload       json.RawMessage `json:"payload"`
	CreatedAt     time.Time       `json:"created_at"`
}

type LoopKind string

const (
	LoopOuter LoopKind = "outer"
	LoopInner LoopKind = "inner"
)

type Intent struct {
	ID             string          `json:"id"`
	IdempotencyKey string          `json:"idempotency_key"`
	Loop           LoopKind        `json:"loop"`
	Kind           string          `json:"kind"`
	ActorID        string          `json:"actor_id"`
	Payload        json.RawMessage `json:"payload"`
	CreatedAt      time.Time       `json:"created_at"`
}

type DeadLetter struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	LastError string          `json:"last_error"`
	Attempts  int             `json:"attempts"`
	CreatedAt time.Time       `json:"created_at"`
}
