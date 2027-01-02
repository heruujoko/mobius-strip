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
	SignalClosed    SignalStatus = "closed"
)

type SourceTrust string

const (
	TrustTrusted   SourceTrust = "trusted"
	TrustUntrusted SourceTrust = "untrusted"
)

type TriageAssessment struct {
	TrustLevel         SourceTrust `json:"trust_level"`
	SuspectedInjection bool        `json:"suspected_injection"`
	Action             string      `json:"action"` // route_to_llm | attached_to_candidate | suppressed_noise
	MatchedCandidateID string      `json:"matched_candidate_id,omitempty"`
	Reasons            []string    `json:"reasons,omitempty"`
}

type Grade string

func (g Grade) Valid() bool {
	switch g {
	case "P0", "P1", "P2", "P3":
		return true
	default:
		return false
	}
}

type ProjectMode string

const (
	ProjectModeInherit    ProjectMode = "inherit"
	ProjectModeIngestOnly ProjectMode = "ingest_only"
	ProjectModeFreeze     ProjectMode = "freeze"
)

func (m ProjectMode) Valid() bool {
	switch m {
	case ProjectModeInherit, ProjectModeIngestOnly, ProjectModeFreeze:
		return true
	default:
		return false
	}
}

type Project struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Mode        ProjectMode `json:"mode"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
}

type OuterRun struct {
	ID         string     `json:"id"`
	Ingester   string     `json:"ingester"`
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Found      int        `json:"found"`
	CostUSD    float64    `json:"cost_usd"`
	Error      string     `json:"error,omitempty"`
}

type SignalIn struct {
	Ingester           string            `json:"ingester,omitempty"`
	URL                string            `json:"url,omitempty"`
	Revision           string            `json:"revision,omitempty"`
	Grade              Grade             `json:"grade,omitempty"`
	GradeReason        string            `json:"grade_reason,omitempty"`
	ProjectID          string            `json:"project_id,omitempty"`
	ProjectManual      bool              `json:"project_manual,omitempty"`
	ID                 string            `json:"id"`
	IdempotencyKey     string            `json:"idempotency_key"`
	Source             string            `json:"source"`
	SourceRef          string            `json:"source_ref"`
	Kind               SignalKind        `json:"kind"`
	Author             string            `json:"author"`
	Summary            string            `json:"summary"`
	Body               string            `json:"body"`
	SeverityHint       Severity          `json:"severity_hint"`
	Status             SignalStatus      `json:"status,omitempty"`
	TrustLevel         SourceTrust       `json:"trust_level,omitempty"`
	SuspectedInjection bool              `json:"suspected_injection,omitempty"`
	Triage             *TriageAssessment `json:"triage,omitempty"`
	Metadata           map[string]any    `json:"metadata,omitempty"`
	ReceivedAt         time.Time         `json:"received_at"`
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
	ID                string          `json:"id"`
	Status            CandidateStatus `json:"status"`
	Priority          int             `json:"priority"`
	Rationale         string          `json:"rationale"`
	Title             string          `json:"title"`
	SignalIDs         []string        `json:"signal_ids"`
	Kind              SignalKind      `json:"kind"`
	Severity          Severity        `json:"severity"`
	RecommendedAction string          `json:"recommended_action,omitempty"`
	RiskFlags         []string        `json:"risk_flags,omitempty"`
	HumanQuestion     string          `json:"human_question,omitempty"`
	EvidenceCount     int             `json:"evidence_count,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type ApprovalStatus string

const (
	ApprovalPending       ApprovalStatus = "pending"
	ApprovalApproved      ApprovalStatus = "approved"
	ApprovalDeferred      ApprovalStatus = "deferred"
	ApprovalRejected      ApprovalStatus = "rejected"
	ApprovalInfoRequested ApprovalStatus = "info_requested"
	ApprovalExpired       ApprovalStatus = "expired"
)

type ApprovalEvidence struct {
	SignalID           string      `json:"signal_id"`
	Source             string      `json:"source"`
	SourceRef          string      `json:"source_ref"`
	Author             string      `json:"author,omitempty"`
	Summary            string      `json:"summary"`
	TrustLevel         SourceTrust `json:"trust_level"`
	SuspectedInjection bool        `json:"suspected_injection,omitempty"`
}

type ApprovalRequest struct {
	ID                string             `json:"id"`
	CandidateID       string             `json:"candidate_id"`
	Status            ApprovalStatus     `json:"status"`
	Title             string             `json:"title"`
	Summary           string             `json:"summary"`
	WhyHumanNeeded    string             `json:"why_human_needed"`
	RecommendedAction string             `json:"recommended_action,omitempty"`
	RiskFlags         []string           `json:"risk_flags,omitempty"`
	Evidence          []ApprovalEvidence `json:"evidence,omitempty"`
	DecisionNote      string             `json:"decision_note,omitempty"`
	HumanQuestion     string             `json:"human_question,omitempty"`
	Constraints       []string           `json:"constraints,omitempty"`
	PriorityOverride  *int               `json:"priority_override,omitempty"`
	ActorID           string             `json:"actor_id,omitempty"`
	ReminderCount     int                `json:"reminder_count"`
	LastRemindedAt    *time.Time         `json:"last_reminded_at,omitempty"`
	ExpiresAt         time.Time          `json:"expires_at"`
	DecidedAt         *time.Time         `json:"decided_at,omitempty"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
}

type GatePromptOut struct {
	ApprovalID        string             `json:"approval_id"`
	CandidateID       string             `json:"candidate_id"`
	Title             string             `json:"title"`
	Summary           string             `json:"summary"`
	WhyHumanNeeded    string             `json:"why_human_needed"`
	RecommendedAction string             `json:"recommended_action"`
	RiskFlags         []string           `json:"risk_flags"`
	Evidence          []ApprovalEvidence `json:"evidence"`
	Options           []string           `json:"options"`
	ReminderCount     int                `json:"reminder_count"`
	ExpiresAt         time.Time          `json:"expires_at"`
	RespondEndpoint   string             `json:"respond_endpoint"`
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
	Priority     int            `json:"priority,omitempty"`
	Constraints  []string       `json:"constraints,omitempty"`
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
