package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/heruujoko/mobius-strip/internal/arsenal"
	"github.com/heruujoko/mobius-strip/internal/bus"
	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/store"
	"github.com/heruujoko/mobius-strip/internal/triage"
)

const (
	defaultBranchLockTTL       = 30 * time.Minute
	maxOpenCandidatesForTriage = 100
	maxApprovalConstraints     = 20
	maxConstraintRunes         = 280
	maxActorIDRunes            = 128
	maxApprovalTextRunes       = 2000
	maxWatchdogErrorRunes      = 512
)

var (
	ErrBranchLockConflict = errors.New("branch lock conflict")
	ErrInvalidIntent      = errors.New("invalid intent")
	ErrInvalidInput       = errors.New("invalid input")
	ErrTaskCycle          = errors.New("task dependency cycle detected")
	ErrArsenalIneligible  = errors.New("arsenal ineligible for task")
	ErrWIPCapReached      = errors.New("global WIP cap reached")
)

type ProposeCandidatePayload struct {
	CandidateID       string            `json:"candidate_id,omitempty"`
	Title             string            `json:"title"`
	Rationale         string            `json:"rationale,omitempty"`
	Priority          int               `json:"priority"`
	SignalIDs         []string          `json:"signal_ids"`
	Kind              domain.SignalKind `json:"kind,omitempty"`
	Severity          domain.Severity   `json:"severity,omitempty"`
	RecommendedAction string            `json:"recommended_action,omitempty"`
}

type ProposeCandidateResult struct {
	Candidate domain.Candidate        `json:"candidate"`
	Decision  GateDecision            `json:"decision"`
	Reason    string                  `json:"reason"`
	WorkItem  *domain.WorkItem        `json:"work_item,omitempty"`
	Approval  *domain.ApprovalRequest `json:"approval,omitempty"`
}

type AttachSignalPayload struct {
	CandidateID string `json:"candidate_id"`
	SignalID    string `json:"signal_id"`
	Rationale   string `json:"rationale,omitempty"`
}

type RequestClarificationPayload struct {
	SignalID string `json:"signal_id"`
	Question string `json:"question"`
}

type ApprovalResponseInput struct {
	Decision         string   `json:"decision"`
	ActorID          string   `json:"actor_id,omitempty"`
	Note             string   `json:"note,omitempty"`
	Question         string   `json:"question,omitempty"`
	Constraints      []string `json:"constraints,omitempty"`
	PriorityOverride *int     `json:"priority_override,omitempty"`
}

type ApprovalResponseResult struct {
	Approval  domain.ApprovalRequest `json:"approval"`
	Candidate domain.Candidate       `json:"candidate"`
	WorkItem  *domain.WorkItem       `json:"work_item,omitempty"`
}

type SweepResult struct {
	ExpiredCount  int `json:"expired_count"`
	RemindedCount int `json:"reminded_count"`
}

type DismissSignalPayload struct {
	SignalID string `json:"signal_id"`
	Reason   string `json:"reason,omitempty"`
}

type DraftDeliveryNoticePayload struct {
	DeliveryID string `json:"delivery_id,omitempty"`
	WorkItemID string `json:"work_item_id,omitempty"`
	Summary    string `json:"summary"`
}

type TaskSpec struct {
	ID          string          `json:"id,omitempty"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Size        domain.TaskSize `json:"size"`
	Priority    int             `json:"priority"`
	DependsOn   []string        `json:"depends_on,omitempty"`
	Tags        []string        `json:"tags,omitempty"`
	RepoRoot    string          `json:"repo_root,omitempty"`
	Branch      string          `json:"branch,omitempty"`
}

type DecomposeWorkItemPayload struct {
	WorkItemID string     `json:"work_item_id"`
	Tasks      []TaskSpec `json:"tasks"`
}

type ReprioritizePayload struct {
	TaskID   string `json:"task_id"`
	Priority int    `json:"priority"`
}

type DispatchPayload struct {
	TaskID    string `json:"task_id"`
	ArsenalID string `json:"arsenal_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	RepoRoot  string `json:"repo_root,omitempty"`
	Branch    string `json:"branch,omitempty"`
}

type SteerPayload struct {
	ToSession string         `json:"to_session"`
	Body      string         `json:"body"`
	Urgency   domain.Urgency `json:"urgency,omitempty"`
}

type PreemptPayload struct {
	TaskID string `json:"task_id"`
	Reason string `json:"reason,omitempty"`
}

const (
	PopModeAll         = "all"
	PopModePreemptOnly = "preempt_only"
	PopModeSteerOnly   = "steer_only"
	PopModeNone        = "none"
)

type ToolActivityInput struct {
	SessionID   string             `json:"session_id"`
	Harness     string             `json:"harness"`
	Mode        domain.SessionMode `json:"mode,omitempty"`
	Role        domain.SessionRole `json:"role,omitempty"`
	ArsenalID   string             `json:"arsenal_id,omitempty"`
	TaskID      string             `json:"task_id,omitempty"`
	RepoRoot    string             `json:"repo_root,omitempty"`
	Branch      string             `json:"branch,omitempty"`
	Event       string             `json:"event,omitempty"`
	ToolName    string             `json:"tool_name,omitempty"`
	WritePaths  []string           `json:"write_paths,omitempty"`
	ActiveFiles []string           `json:"active_files,omitempty"`
	PopMode     string             `json:"pop_mode,omitempty"`
}

type ToolActivityResult struct {
	UrgentMessage *domain.MailboxMessage `json:"urgent_message,omitempty"`
	LockConflict  *domain.AdvisoryLock   `json:"lock_conflict,omitempty"`
	LowMagazine   bool                   `json:"low_magazine,omitempty"`
}

type Engine struct {
	cfg        config.Config
	store      *store.Store
	broker     *bus.Broker
	registry   *arsenal.Registry
	policy     *PolicyEvaluator
	classifier *triage.Classifier
	deploySlot DeploySlot

	mu            sync.Mutex
	intentMu      sync.Mutex
	nowFn         func() time.Time
	lowMagSteered map[string]bool
}

func New(
	cfg config.Config,
	st *store.Store,
	broker *bus.Broker,
	reg *arsenal.Registry,
	policy *PolicyEvaluator,
	deploySlot DeploySlot,
) *Engine {
	if reg == nil {
		reg = arsenal.NewRegistry(cfg.Plate, cfg.Arsenal, st)
	}
	if policy == nil {
		policy = NewPolicyEvaluator(cfg.Policy).WithTrustedSources(cfg.Triage.TrustedSources)
	} else if !policy.HasTrustedSources() && len(cfg.Triage.TrustedSources) > 0 {
		policy.WithTrustedSources(cfg.Triage.TrustedSources)
	}
	if deploySlot == nil {
		deploySlot = NoopV1DeploySlot{}
	}
	return &Engine{
		cfg:           cfg,
		store:         st,
		broker:        broker,
		registry:      reg,
		policy:        policy,
		classifier:    triage.NewClassifier(cfg.Triage),
		deploySlot:    deploySlot,
		nowFn:         func() time.Time { return time.Now().UTC() },
		lowMagSteered: make(map[string]bool),
	}
}

func (e *Engine) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		return
	}
	e.mu.Lock()
	e.nowFn = fn
	e.mu.Unlock()
}

func (e *Engine) Store() *store.Store          { return e.store }
func (e *Engine) Broker() *bus.Broker          { return e.broker }
func (e *Engine) Registry() *arsenal.Registry  { return e.registry }
func (e *Engine) Config() config.Config        { return e.cfg }

func (e *Engine) now() time.Time {
	e.mu.Lock()
	fn := e.nowFn
	e.mu.Unlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) IngestSignal(ctx context.Context, sig domain.SignalIn) (domain.SignalIn, bool, error) {
	if strings.TrimSpace(sig.Source) == "" || strings.TrimSpace(sig.Summary) == "" {
		return domain.SignalIn{}, false, fmt.Errorf("%w: signal source and summary are required", ErrInvalidInput)
	}
	if sig.ID == "" {
		sig.ID = newID("sig")
	}
	if sig.IdempotencyKey == "" {
		sig.IdempotencyKey = autoSignalIdempotencyKey(sig)
	}
	if sig.ReceivedAt.IsZero() {
		sig.ReceivedAt = e.now()
	}

	e.intentMu.Lock()
	defer e.intentMu.Unlock()

	classifier := e.classifier
	if classifier == nil {
		classifier = triage.NewClassifier(e.cfg.Triage)
	}
	openCands, openSignals, err := e.loadOpenCandidatesAndSignals(ctx)
	if err != nil {
		return domain.SignalIn{}, false, err
	}
	assessment := classifier.Classify(sig, openCands, openSignals)
	if sig.TrustLevel == domain.TrustUntrusted && assessment.TrustLevel == domain.TrustTrusted {
		assessment.TrustLevel = domain.TrustUntrusted
		assessment.Reasons = append(assessment.Reasons, "untrusted_downgraded")
	}
	sig.TrustLevel = assessment.TrustLevel
	sig.SuspectedInjection = assessment.SuspectedInjection
	sig.Triage = &assessment

	switch assessment.Action {
	case triage.ActionSuppressedNoise:
		sig.Status = domain.SignalDismissed
	default:
		// Keep auto-attach signals as SignalIngested until attachSignalToCandidateLocked succeeds.
		sig.Status = domain.SignalIngested
	}

	stored, created, err := e.store.InsertSignal(ctx, sig)
	if err != nil {
		return domain.SignalIn{}, false, err
	}
	if !created {
		if stored.Status == domain.SignalIngested &&
			stored.Triage != nil &&
			stored.Triage.Action == triage.ActionAttachedToCandidate &&
			stored.Triage.MatchedCandidateID != "" {
			rationale := strings.Join(stored.Triage.Reasons, ", ")
			if _, _, err := e.attachSignalToCandidateLocked(ctx, stored, stored.Triage.MatchedCandidateID, rationale, stored.Source); err != nil {
				return domain.SignalIn{}, false, err
			}
			stored.Status = domain.SignalClustered
		}
		return stored, false, nil
	}

	switch assessment.Action {
	case triage.ActionSuppressedNoise:
		if err := e.publish(ctx, "outer.signal", "signal.noise_suppressed", stored.Source, stored.ID, stored); err != nil {
			return domain.SignalIn{}, false, err
		}
	case triage.ActionAttachedToCandidate:
		rationale := strings.Join(assessment.Reasons, ", ")
		if _, _, err := e.attachSignalToCandidateLocked(ctx, stored, assessment.MatchedCandidateID, rationale, stored.Source); err != nil {
			return domain.SignalIn{}, false, err
		}
		stored.Status = domain.SignalClustered
	default:
		if err := e.publish(ctx, "outer.signal", "signal.ingested", stored.Source, stored.ID, stored); err != nil {
			return domain.SignalIn{}, false, err
		}
	}
	return stored, true, nil
}

func (e *Engine) ApplyIntent(ctx context.Context, intent domain.Intent) (any, error) {
	kind := strings.TrimSpace(intent.Kind)
	if kind == "" {
		return nil, fmt.Errorf("%w: intent kind is required", ErrInvalidIntent)
	}
	if intent.ActorID == "" {
		if intent.Loop == domain.LoopOuter {
			intent.ActorID = "outer_mgr"
		} else if intent.Loop == domain.LoopInner {
			intent.ActorID = "inner_mgr"
		} else {
			intent.ActorID = "engine"
		}
	}

	e.intentMu.Lock()
	defer e.intentMu.Unlock()

	if intent.IdempotencyKey != "" {
		exists, err := e.store.HasIntentIdempotency(ctx, intent.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		if exists {
			return nil, nil
		}
	}

	var (
		res any
		err error
	)
	switch kind {
	case "cluster_signals", "propose_candidate":
		res, err = e.applyProposeCandidate(ctx, intent)
	case "attach_signal_to_candidate":
		res, err = e.applyAttachSignalToCandidate(ctx, intent)
	case "request_clarification":
		res, err = e.applyRequestClarification(ctx, intent)
	case "dismiss_signal":
		res, err = e.applyDismissSignal(ctx, intent)
	case "draft_delivery_notice":
		res, err = e.applyDraftDeliveryNotice(ctx, intent)
	case "decompose_work_item":
		res, err = e.applyDecomposeWorkItem(ctx, intent)
	case "reprioritize":
		res, err = e.applyReprioritize(ctx, intent)
	case "dispatch":
		res, err = e.applyDispatch(ctx, intent)
	case "steer":
		res, err = e.applySteer(ctx, intent)
	case "preempt":
		res, err = e.applyPreempt(ctx, intent)
	default:
		return nil, fmt.Errorf("%w: unsupported intent kind %q", ErrInvalidIntent, kind)
	}
	if err != nil {
		return nil, err
	}

	if intent.IdempotencyKey != "" {
		if _, recErr := e.store.RecordIntentIdempotency(ctx, intent.IdempotencyKey); recErr != nil {
			return nil, recErr
		}
	}
	return res, nil
}

func (e *Engine) applyProposeCandidate(ctx context.Context, intent domain.Intent) (ProposeCandidateResult, error) {
	var p ProposeCandidatePayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return ProposeCandidateResult{}, fmt.Errorf("%w: decode propose_candidate payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.Title) == "" {
		return ProposeCandidateResult{}, fmt.Errorf("%w: candidate title is required", ErrInvalidInput)
	}

	now := e.now()
	candID := strings.TrimSpace(p.CandidateID)
	var (
		existing       *domain.Candidate
		existingSigSet = make(map[string]struct{})
	)
	if candID != "" {
		if ex, err := e.store.GetCandidate(ctx, candID); err == nil {
			if ex.Status != domain.CandidateTriaging {
				return ProposeCandidateResult{}, fmt.Errorf("%w: candidate %q already exists with status %q", ErrInvalidIntent, ex.ID, ex.Status)
			}
			existing = &ex
			for _, id := range ex.SignalIDs {
				existingSigSet[id] = struct{}{}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return ProposeCandidateResult{}, err
		}
	} else {
		candID = newID("cand")
	}

	var mergedIDs []string
	if existing != nil {
		mergedIDs = mergeUniqueStrings(existing.SignalIDs, p.SignalIDs)
	} else {
		mergedIDs = mergeUniqueStrings(p.SignalIDs)
	}

	signals := make([]domain.SignalIn, 0, len(mergedIDs))
	toCluster := make([]string, 0, len(mergedIDs))
	for _, sigID := range mergedIDs {
		sig, err := e.store.GetSignal(ctx, sigID)
		if err != nil {
			return ProposeCandidateResult{}, fmt.Errorf("load signal %q: %w", sigID, err)
		}
		_, alreadyLinked := existingSigSet[sigID]
		if alreadyLinked && sig.Status == domain.SignalClustered {
			signals = append(signals, sig)
			continue
		}
		if err := domain.ValidateSignalTransition(sig.Status, domain.SignalClustered); err != nil {
			return ProposeCandidateResult{}, err
		}
		signals = append(signals, sig)
		toCluster = append(toCluster, sig.ID)
	}

	kind := p.Kind
	if kind == "" && existing != nil {
		kind = existing.Kind
	}
	if kind == "" && len(signals) > 0 {
		kind = signals[0].Kind
	}
	severity := p.Severity
	if severity == "" && existing != nil {
		severity = existing.Severity
	}
	if severity == "" && len(signals) > 0 {
		severity = highestSeverity(signals)
	}

	createdAt := now
	if existing != nil && !existing.CreatedAt.IsZero() {
		createdAt = existing.CreatedAt
	}

	cand := domain.Candidate{
		ID:            candID,
		Status:        domain.CandidateTriaging,
		Priority:      p.Priority,
		Rationale:     p.Rationale,
		Title:         p.Title,
		SignalIDs:     mergedIDs,
		Kind:          kind,
		Severity:      severity,
		HumanQuestion: "",
		EvidenceCount: len(signals),
		CreatedAt:     createdAt,
		UpdatedAt:     now,
	}

	eval := e.policy.EvaluatePromotionDetailed(cand, signals)
	cand.RiskFlags = cloneStrings(eval.RiskFlags)
	recAction := strings.TrimSpace(p.RecommendedAction)
	if recAction == "" {
		recAction = eval.RecommendedAction
	}
	cand.RecommendedAction = recAction

	if err := e.store.SaveCandidate(ctx, cand); err != nil {
		return ProposeCandidateResult{}, err
	}
	for _, sigID := range toCluster {
		if err := e.store.UpdateSignalStatus(ctx, sigID, domain.SignalClustered); err != nil {
			return ProposeCandidateResult{}, err
		}
	}

	if eval.Decision == GateAutoPromote {
		if err := domain.ValidateCandidateTransition(cand.Status, domain.CandidateAutoPromoted); err != nil {
			return ProposeCandidateResult{}, err
		}
		cand.Status = domain.CandidateAutoPromoted
		cand.UpdatedAt = e.now()
		if err := e.store.SaveCandidate(ctx, cand); err != nil {
			return ProposeCandidateResult{}, err
		}

		wi := domain.WorkItem{
			ID:           newID("wi"),
			CandidateID:  cand.ID,
			Status:       domain.WorkItemPromoted,
			Title:        cand.Title,
			Description:  cand.Rationale,
			Priority:     cand.Priority,
			ReplyTargets: collectReplyTargets(signals),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := e.store.SaveWorkItem(ctx, wi); err != nil {
			return ProposeCandidateResult{}, err
		}

		if err := e.publish(ctx, "outer.candidate", "candidate.auto_promoted", intent.ActorID, cand.ID, cand); err != nil {
			return ProposeCandidateResult{}, err
		}
		if err := e.publish(ctx, "gate.decision", "gate.auto_promoted", "policy_gate", cand.ID, map[string]any{
			"candidate_id": cand.ID,
			"decision":     string(eval.Decision),
			"reason":       eval.Reason,
			"work_item_id": wi.ID,
		}); err != nil {
			return ProposeCandidateResult{}, err
		}
		if err := e.publish(ctx, "inner.work_item", "work_item.promoted", intent.ActorID, wi.ID, wi); err != nil {
			return ProposeCandidateResult{}, err
		}

		return ProposeCandidateResult{
			Candidate: cand,
			Decision:  eval.Decision,
			Reason:    eval.Reason,
			WorkItem:  &wi,
		}, nil
	}

	if err := domain.ValidateCandidateTransition(cand.Status, domain.CandidateAwaitingGate); err != nil {
		return ProposeCandidateResult{}, err
	}
	cand.Status = domain.CandidateAwaitingGate
	cand.UpdatedAt = e.now()
	if err := e.store.SaveCandidate(ctx, cand); err != nil {
		return ProposeCandidateResult{}, err
	}

	ttlHours := e.cfg.Policy.ApprovalTTLHours
	if ttlHours <= 0 {
		ttlHours = 24
	}
	app := domain.ApprovalRequest{
		ID:                newID("appr"),
		CandidateID:       cand.ID,
		Status:            domain.ApprovalPending,
		Title:             cand.Title,
		Summary:           cand.Rationale,
		WhyHumanNeeded:    eval.Reason,
		RecommendedAction: cand.RecommendedAction,
		RiskFlags:         nonNilStrings(eval.RiskFlags),
		Evidence:          buildApprovalEvidence(signals),
		ExpiresAt:         now.Add(time.Duration(ttlHours) * time.Hour),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := e.store.SaveApproval(ctx, app); err != nil {
		return ProposeCandidateResult{}, err
	}

	if err := e.publish(ctx, "outer.candidate", "candidate.awaiting_gate", intent.ActorID, cand.ID, cand); err != nil {
		return ProposeCandidateResult{}, err
	}
	if err := e.publish(ctx, "bus.gate", "gate.prompt_requested", "policy_gate", app.ID, buildGatePromptOut(app)); err != nil {
		return ProposeCandidateResult{}, err
	}

	return ProposeCandidateResult{
		Candidate: cand,
		Decision:  eval.Decision,
		Reason:    eval.Reason,
		Approval:  &app,
	}, nil
}

func (e *Engine) applyAttachSignalToCandidate(ctx context.Context, intent domain.Intent) (domain.Candidate, error) {
	var p AttachSignalPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.Candidate{}, fmt.Errorf("%w: decode attach_signal_to_candidate payload: %v", ErrInvalidIntent, err)
	}
	candID := strings.TrimSpace(p.CandidateID)
	sigID := strings.TrimSpace(p.SignalID)
	if candID == "" || sigID == "" {
		return domain.Candidate{}, fmt.Errorf("%w: candidate_id and signal_id are required", ErrInvalidInput)
	}

	sig, err := e.store.GetSignal(ctx, sigID)
	if err != nil {
		return domain.Candidate{}, err
	}
	if err := domain.ValidateSignalTransition(sig.Status, domain.SignalClustered); err != nil {
		return domain.Candidate{}, err
	}
	cand, err := e.store.GetCandidate(ctx, candID)
	if err != nil {
		return domain.Candidate{}, err
	}
	if cand.Status != domain.CandidateAwaitingGate && cand.Status != domain.CandidateTriaging {
		return domain.Candidate{}, fmt.Errorf("%w: candidate %q is not open (status=%q)", ErrInvalidIntent, cand.ID, cand.Status)
	}

	updatedCand, _, err := e.attachSignalToCandidateLocked(ctx, sig, cand.ID, p.Rationale, intent.ActorID)
	return updatedCand, err
}

func (e *Engine) applyRequestClarification(ctx context.Context, intent domain.Intent) (map[string]any, error) {
	var p RequestClarificationPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return nil, fmt.Errorf("%w: decode request_clarification payload: %v", ErrInvalidIntent, err)
	}
	sigID := strings.TrimSpace(p.SignalID)
	question := strings.TrimSpace(p.Question)
	if sigID == "" || question == "" {
		return nil, fmt.Errorf("%w: signal_id and question are required", ErrInvalidInput)
	}

	sig, err := e.store.GetSignal(ctx, sigID)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"signal_id":  sig.ID,
		"source":     sig.Source,
		"source_ref": sig.SourceRef,
		"question":   question,
	}
	if err := e.publish(ctx, "outer.clarification", "clarification.requested", intent.ActorID, sig.ID, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func (e *Engine) applyDismissSignal(ctx context.Context, intent domain.Intent) (domain.SignalIn, error) {
	var p DismissSignalPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.SignalIn{}, fmt.Errorf("%w: decode dismiss_signal payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.SignalID) == "" {
		return domain.SignalIn{}, fmt.Errorf("%w: signal_id is required", ErrInvalidInput)
	}
	sig, err := e.store.GetSignal(ctx, p.SignalID)
	if err != nil {
		return domain.SignalIn{}, err
	}
	if err := domain.ValidateSignalTransition(sig.Status, domain.SignalDismissed); err != nil {
		return domain.SignalIn{}, err
	}
	if err := e.store.UpdateSignalStatus(ctx, sig.ID, domain.SignalDismissed); err != nil {
		return domain.SignalIn{}, err
	}
	sig.Status = domain.SignalDismissed
	if err := e.publish(ctx, "outer.signal", "signal.dismissed", intent.ActorID, sig.ID, map[string]any{
		"signal_id": sig.ID,
		"reason":    p.Reason,
	}); err != nil {
		return domain.SignalIn{}, err
	}
	return sig, nil
}

func (e *Engine) applyDraftDeliveryNotice(ctx context.Context, intent domain.Intent) (domain.Delivery, error) {
	var p DraftDeliveryNoticePayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.Delivery{}, fmt.Errorf("%w: decode draft_delivery_notice payload: %v", ErrInvalidIntent, err)
	}
	deliveryID := strings.TrimSpace(p.DeliveryID)
	workItemID := strings.TrimSpace(p.WorkItemID)
	summary := strings.TrimSpace(p.Summary)
	if summary == "" {
		return domain.Delivery{}, fmt.Errorf("%w: summary is required", ErrInvalidInput)
	}
	if deliveryID == "" && workItemID == "" {
		return domain.Delivery{}, fmt.Errorf("%w: delivery_id or work_item_id is required", ErrInvalidInput)
	}

	deliveries, err := e.store.ListDeliveries(ctx)
	if err != nil {
		return domain.Delivery{}, err
	}

	var matched *domain.Delivery
	for i := range deliveries {
		d := &deliveries[i]
		if deliveryID != "" && d.ID == deliveryID {
			matched = d
			break
		}
		if deliveryID == "" && workItemID != "" && d.WorkItemID == workItemID {
			matched = d
		}
	}
	if matched == nil {
		return domain.Delivery{}, store.ErrNotFound
	}

	matched.Summary = summary
	if err := e.store.UpdateDelivery(ctx, *matched); err != nil {
		return domain.Delivery{}, err
	}
	if err := e.publish(ctx, "bus.delivery", "delivery.notice_drafted", intent.ActorID, matched.ID, map[string]any{
		"delivery_id":   matched.ID,
		"work_item_id":  matched.WorkItemID,
		"summary":       matched.Summary,
		"pr_urls":       nonNilStrings(matched.PRURLs),
		"ticket_refs":   nonNilStrings(matched.TicketRefs),
		"reply_targets": nonNilReplyTargets(matched.ReplyTargets),
	}); err != nil {
		return domain.Delivery{}, err
	}
	return *matched, nil
}

func (e *Engine) applyDecomposeWorkItem(ctx context.Context, intent domain.Intent) ([]domain.Task, error) {
	var p DecomposeWorkItemPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return nil, fmt.Errorf("%w: decode decompose_work_item payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.WorkItemID) == "" || len(p.Tasks) == 0 {
		return nil, fmt.Errorf("%w: work_item_id and non-empty tasks are required", ErrInvalidInput)
	}

	wi, err := e.store.GetWorkItem(ctx, p.WorkItemID)
	if err != nil {
		return nil, err
	}
	if wi.Status == domain.WorkItemDelivered || wi.Status == domain.WorkItemCancelled {
		return nil, fmt.Errorf("%w: cannot decompose work item in status %q", ErrInvalidIntent, wi.Status)
	}

	existingTasks, err := e.store.ListTasksByWorkItem(ctx, wi.ID)
	if err != nil {
		return nil, err
	}

	existingByID := make(map[string]domain.Task, len(existingTasks))
	depsGraph := make(map[string][]string, len(existingTasks)+len(p.Tasks))
	for _, t := range existingTasks {
		existingByID[t.ID] = t
		depsGraph[t.ID] = t.DependsOn
	}

	now := e.now()
	prepared := make([]domain.Task, 0, len(p.Tasks))
	newIDs := make(map[string]struct{}, len(p.Tasks))

	for _, spec := range p.Tasks {
		if strings.TrimSpace(spec.Title) == "" {
			return nil, fmt.Errorf("%w: task title is required", ErrInvalidInput)
		}
		if !spec.Size.Valid() {
			return nil, fmt.Errorf("%w: invalid task size %q", ErrInvalidInput, spec.Size)
		}
		id := strings.TrimSpace(spec.ID)
		if id == "" {
			id = newID("task")
		}
		if _, dup := newIDs[id]; dup {
			return nil, fmt.Errorf("%w: duplicate task id %q", ErrInvalidInput, id)
		}
		if _, exists := existingByID[id]; exists {
			return nil, fmt.Errorf("%w: task id %q already exists", ErrInvalidInput, id)
		}
		newIDs[id] = struct{}{}
		depsGraph[id] = spec.DependsOn

		prepared = append(prepared, domain.Task{
			ID:          id,
			WorkItemID:  wi.ID,
			Title:       spec.Title,
			Description: spec.Description,
			Size:        spec.Size,
			Priority:    spec.Priority,
			DependsOn:   spec.DependsOn,
			Tags:        spec.Tags,
			RepoRoot:    spec.RepoRoot,
			Branch:      spec.Branch,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}

	// Verify all dependency targets exist in this work item.
	for _, t := range prepared {
		for _, dep := range t.DependsOn {
			if _, ok := depsGraph[dep]; !ok {
				return nil, fmt.Errorf("%w: task %q depends on unknown task %q", ErrInvalidInput, t.ID, dep)
			}
		}
	}

	if hasCycle(depsGraph) {
		return nil, ErrTaskCycle
	}

	// Set initial status: ready if all dependencies are already merged (or none), else queued.
	for i := range prepared {
		ready := true
		for _, dep := range prepared[i].DependsOn {
			ex, ok := existingByID[dep]
			if !ok || ex.Status != domain.TaskMerged {
				ready = false
				break
			}
		}
		if ready {
			prepared[i].Status = domain.TaskReady
		} else {
			prepared[i].Status = domain.TaskQueued
		}
		if err := e.store.SaveTask(ctx, prepared[i]); err != nil {
			return nil, err
		}
	}

	if wi.Status == domain.WorkItemPromoted || wi.Status == domain.WorkItemPlanning {
		if err := domain.ValidateWorkItemTransition(wi.Status, domain.WorkItemActive); err != nil {
			return nil, err
		}
		wi.Status = domain.WorkItemActive
		wi.UpdatedAt = now
		if err := e.store.SaveWorkItem(ctx, wi); err != nil {
			return nil, err
		}
		if err := e.publish(ctx, "inner.work_item", "work_item.active", intent.ActorID, wi.ID, wi); err != nil {
			return nil, err
		}
	}

	for _, t := range prepared {
		if err := e.publish(ctx, "inner.task", "task.created", intent.ActorID, t.ID, t); err != nil {
			return nil, err
		}
	}

	return prepared, nil
}

func (e *Engine) applyReprioritize(ctx context.Context, intent domain.Intent) (domain.Task, error) {
	var p ReprioritizePayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.Task{}, fmt.Errorf("%w: decode reprioritize payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return domain.Task{}, fmt.Errorf("%w: task_id is required", ErrInvalidInput)
	}
	task, err := e.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	task.Priority = p.Priority
	task.UpdatedAt = e.now()
	if err := e.store.SaveTask(ctx, task); err != nil {
		return domain.Task{}, err
	}
	if err := e.publish(ctx, "inner.task", "task.reprioritized", intent.ActorID, task.ID, task); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

func (e *Engine) applyDispatch(ctx context.Context, intent domain.Intent) (domain.Task, error) {
	var p DispatchPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.Task{}, fmt.Errorf("%w: decode dispatch payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return domain.Task{}, fmt.Errorf("%w: task_id is required", ErrInvalidInput)
	}

	task, err := e.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	wi, err := e.store.GetWorkItem(ctx, task.WorkItemID)
	if err != nil {
		return domain.Task{}, err
	}
	if wi.Status != domain.WorkItemActive {
		return domain.Task{}, fmt.Errorf("%w: work item %q is %q, must be active", ErrInvalidIntent, wi.ID, wi.Status)
	}
	if task.Status != domain.TaskReady && task.Status != domain.TaskPreempted {
		return domain.Task{}, fmt.Errorf("%w: task %q is %q, must be ready or preempted", ErrInvalidIntent, task.ID, task.Status)
	}
	if err := domain.ValidateTaskTransition(task.Status, domain.TaskAssigned); err != nil {
		return domain.Task{}, err
	}

	snap, err := e.registry.PlateSnapshot(ctx)
	if err != nil {
		return domain.Task{}, err
	}
	if snap.GlobalWIPFree <= 0 {
		return domain.Task{}, ErrWIPCapReached
	}

	arsenalID := strings.TrimSpace(p.ArsenalID)
	if arsenalID != "" {
		var chosen *arsenal.ArsenalSnapshot
		for i := range snap.Arsenals {
			if snap.Arsenals[i].ID == arsenalID {
				chosen = &snap.Arsenals[i]
				break
			}
		}
		if chosen == nil {
			return domain.Task{}, fmt.Errorf("%w: %s", arsenal.ErrUnknownArsenal, arsenalID)
		}
		minMag := e.registry.MinMagazineForSize(task.Size)
		if chosen.Health != arsenal.HealthReady || chosen.SlotsAvailable <= 0 ||
			(chosen.Magazine.Confidence != domain.ConfidenceUnknown && chosen.UsableMagazinePct < minMag) {
			return domain.Task{}, fmt.Errorf("%w: %s (health=%s slots=%d usable=%d%% min=%d%%)",
				ErrArsenalIneligible, chosen.ID, chosen.Health, chosen.SlotsAvailable, chosen.UsableMagazinePct, minMag)
		}
	} else {
		selected, _, err := e.registry.SelectFromSnapshot(snap, task.Size, task.Tags)
		if err != nil {
			return domain.Task{}, err
		}
		arsenalID = selected.ID
	}

	repoRoot := strings.TrimSpace(p.RepoRoot)
	if repoRoot == "" {
		repoRoot = task.RepoRoot
	}
	branch := strings.TrimSpace(p.Branch)
	if branch == "" {
		branch = task.Branch
	}
	sessionID := strings.TrimSpace(p.SessionID)
	if sessionID == "" {
		sessionID = task.SessionID
	}

	now := e.now()
	var acquiredLockKey, acquiredLockOwner string
	if repoRoot != "" && branch != "" {
		lockKey := fmt.Sprintf("branch:%s:%s", repoRoot, branch)
		lockOwner := sessionID
		if lockOwner == "" {
			lockOwner = "task:" + task.ID
		}
		if err := e.store.AcquireLock(ctx, lockKey, lockOwner, task.ID, defaultBranchLockTTL, now); err != nil {
			if errors.Is(err, store.ErrLockConflict) {
				_ = e.publish(ctx, "bus.conflict", "conflict.branch_lock", intent.ActorID, task.ID, map[string]any{
					"resource_key": lockKey,
					"task_id":      task.ID,
					"repo_root":    repoRoot,
					"branch":       branch,
					"detail":       err.Error(),
				})
				return domain.Task{}, fmt.Errorf("%w: %v", ErrBranchLockConflict, err)
			}
			return domain.Task{}, err
		}
		acquiredLockKey = lockKey
		acquiredLockOwner = lockOwner
	}

	task.Status = domain.TaskAssigned
	task.ArsenalID = arsenalID
	task.RepoRoot = repoRoot
	task.Branch = branch
	if sessionID != "" {
		task.SessionID = sessionID
	}
	task.UpdatedAt = now

	if err := e.store.SaveTask(ctx, task); err != nil {
		if acquiredLockKey != "" {
			_ = e.store.ReleaseLocks(ctx, acquiredLockOwner, []string{acquiredLockKey})
		}
		return domain.Task{}, err
	}
	if err := e.publish(ctx, "inner.task", "task.assigned", intent.ActorID, task.ID, task); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

func (e *Engine) applySteer(ctx context.Context, intent domain.Intent) (domain.MailboxMessage, error) {
	var p SteerPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.MailboxMessage{}, fmt.Errorf("%w: decode steer payload: %v", ErrInvalidIntent, err)
	}
	urgency := p.Urgency
	if urgency == "" {
		urgency = domain.UrgencySteer
	}
	return e.SendMessage(ctx, p.ToSession, intent.ActorID, urgency, p.Body)
}

func (e *Engine) applyPreempt(ctx context.Context, intent domain.Intent) (domain.Task, error) {
	var p PreemptPayload
	if err := json.Unmarshal(intent.Payload, &p); err != nil {
		return domain.Task{}, fmt.Errorf("%w: decode preempt payload: %v", ErrInvalidIntent, err)
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return domain.Task{}, fmt.Errorf("%w: task_id is required", ErrInvalidInput)
	}
	task, err := e.store.GetTask(ctx, p.TaskID)
	if err != nil {
		return domain.Task{}, err
	}
	if err := domain.ValidateTaskTransition(task.Status, domain.TaskPreempted); err != nil {
		return domain.Task{}, err
	}

	oldSession := task.SessionID
	if oldSession != "" {
		reason := strings.TrimSpace(p.Reason)
		if reason == "" {
			reason = "Higher priority work preempted this task — checkpoint WIP and yield."
		}
		if _, err := e.SendMessage(ctx, oldSession, intent.ActorID, domain.UrgencyPreempt, reason); err != nil {
			return domain.Task{}, err
		}
	}

	if err := e.store.ReleaseLocks(ctx, "task:"+task.ID, nil); err != nil {
		return domain.Task{}, err
	}
	if oldSession != "" {
		if err := e.store.ReleaseLocks(ctx, oldSession, nil); err != nil {
			return domain.Task{}, err
		}
	}

	task.Status = domain.TaskPreempted
	task.SessionID = ""
	task.UpdatedAt = e.now()
	if err := e.store.SaveTask(ctx, task); err != nil {
		return domain.Task{}, err
	}

	if err := e.publish(ctx, "inner.task", "task.preempted", intent.ActorID, task.ID, task); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

func (e *Engine) RespondApproval(ctx context.Context, approvalID string, input ApprovalResponseInput) (ApprovalResponseResult, error) {
	e.intentMu.Lock()
	defer e.intentMu.Unlock()
	return e.respondApprovalLocked(ctx, approvalID, input)
}

func (e *Engine) respondApprovalLocked(ctx context.Context, approvalID string, input ApprovalResponseInput) (ApprovalResponseResult, error) {
	actorID, constraints, err := validateApprovalResponseInput(input)
	if err != nil {
		return ApprovalResponseResult{}, err
	}

	app, err := e.store.GetApproval(ctx, approvalID)
	if err != nil {
		return ApprovalResponseResult{}, err
	}
	c, err := e.store.GetCandidate(ctx, app.CandidateID)
	if err != nil {
		return ApprovalResponseResult{}, err
	}

	now := e.now()
	decision := strings.ToLower(strings.TrimSpace(input.Decision))

	switch decision {
	case "approve":
		if err := domain.ValidateApprovalTransition(app.Status, domain.ApprovalApproved); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateAutoPromoted); err != nil {
			return ApprovalResponseResult{}, err
		}
		app.Status = domain.ApprovalApproved
		app.DecisionNote = input.Note
		app.ActorID = actorID
		app.Constraints = cloneStrings(constraints)
		if input.PriorityOverride != nil {
			prioCopy := *input.PriorityOverride
			app.PriorityOverride = &prioCopy
		}
		app.DecidedAt = &now
		app.UpdatedAt = now

		c.Status = domain.CandidateAutoPromoted
		c.UpdatedAt = now

		signals := e.loadSignalsByIDs(ctx, c.SignalIDs)
		priority := c.Priority
		if input.PriorityOverride != nil {
			priority = *input.PriorityOverride
		}
		wi := domain.WorkItem{
			ID:           newID("wi"),
			CandidateID:  c.ID,
			Status:       domain.WorkItemPromoted,
			Title:        c.Title,
			Description:  c.Rationale,
			Priority:     priority,
			Constraints:  cloneStrings(constraints),
			ReplyTargets: collectReplyTargets(signals),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := e.store.CommitApprovalDecisionTx(ctx, app, c, &wi); err != nil {
			return ApprovalResponseResult{}, err
		}

		if err := e.publish(ctx, "gate.decision", "gate.approved", actorID, c.ID, map[string]any{
			"approval_id":  app.ID,
			"candidate_id": c.ID,
			"decision":     "approve",
			"actor_id":     actorID,
			"note":         input.Note,
			"work_item_id": wi.ID,
			"priority":     wi.Priority,
			"constraints":  nonNilStrings(wi.Constraints),
		}); err != nil {
			e.recordDeadLetter(ctx, "approval_publish", map[string]any{
				"approval_id":  app.ID,
				"candidate_id": c.ID,
				"work_item_id": wi.ID,
				"event_type":   "gate.approved",
			}, err)
			return ApprovalResponseResult{}, err
		}
		if err := e.publish(ctx, "inner.work_item", "work_item.promoted", actorID, wi.ID, wi); err != nil {
			e.recordDeadLetter(ctx, "approval_publish", map[string]any{
				"approval_id":  app.ID,
				"candidate_id": c.ID,
				"work_item_id": wi.ID,
				"event_type":   "work_item.promoted",
			}, err)
			return ApprovalResponseResult{}, err
		}
		return ApprovalResponseResult{
			Approval:  app,
			Candidate: c,
			WorkItem:  &wi,
		}, nil

	case "request_info":
		question := strings.TrimSpace(input.Question)
		if question == "" {
			return ApprovalResponseResult{}, fmt.Errorf("%w: question is required for request_info", ErrInvalidInput)
		}
		if err := domain.ValidateApprovalTransition(app.Status, domain.ApprovalInfoRequested); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateTriaging); err != nil {
			return ApprovalResponseResult{}, err
		}
		app.Status = domain.ApprovalInfoRequested
		app.DecisionNote = input.Note
		app.HumanQuestion = question
		app.ActorID = actorID
		app.DecidedAt = &now
		app.UpdatedAt = now

		c.Status = domain.CandidateTriaging
		c.HumanQuestion = question
		c.UpdatedAt = now
		if err := e.store.CommitApprovalDecisionTx(ctx, app, c, nil); err != nil {
			return ApprovalResponseResult{}, err
		}

		if err := e.publish(ctx, "bus.gate", "gate.info_requested", actorID, app.ID, map[string]any{
			"approval_id":  app.ID,
			"candidate_id": c.ID,
			"question":     question,
			"actor_id":     actorID,
			"note":         input.Note,
		}); err != nil {
			e.recordDeadLetter(ctx, "approval_publish", map[string]any{
				"approval_id":  app.ID,
				"candidate_id": c.ID,
				"event_type":   "gate.info_requested",
			}, err)
			return ApprovalResponseResult{}, err
		}
		return ApprovalResponseResult{
			Approval:  app,
			Candidate: c,
		}, nil

	case "defer":
		if err := domain.ValidateApprovalTransition(app.Status, domain.ApprovalDeferred); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateDeferred); err != nil {
			return ApprovalResponseResult{}, err
		}
		app.Status = domain.ApprovalDeferred
		app.DecisionNote = input.Note
		app.ActorID = actorID
		app.DecidedAt = &now
		app.UpdatedAt = now

		c.Status = domain.CandidateDeferred
		c.UpdatedAt = now
		if err := e.store.CommitApprovalDecisionTx(ctx, app, c, nil); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := e.publish(ctx, "gate.decision", "gate.deferred", actorID, c.ID, map[string]any{
			"approval_id":  app.ID,
			"candidate_id": c.ID,
			"decision":     "defer",
			"actor_id":     actorID,
			"note":         input.Note,
		}); err != nil {
			e.recordDeadLetter(ctx, "approval_publish", map[string]any{
				"approval_id":  app.ID,
				"candidate_id": c.ID,
				"event_type":   "gate.deferred",
			}, err)
			return ApprovalResponseResult{}, err
		}
		return ApprovalResponseResult{
			Approval:  app,
			Candidate: c,
		}, nil

	case "reject":
		if err := domain.ValidateApprovalTransition(app.Status, domain.ApprovalRejected); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateDismissed); err != nil {
			return ApprovalResponseResult{}, err
		}
		app.Status = domain.ApprovalRejected
		app.DecisionNote = input.Note
		app.ActorID = actorID
		app.DecidedAt = &now
		app.UpdatedAt = now

		c.Status = domain.CandidateDismissed
		c.UpdatedAt = now
		if err := e.store.CommitApprovalDecisionTx(ctx, app, c, nil); err != nil {
			return ApprovalResponseResult{}, err
		}
		if err := e.publish(ctx, "gate.decision", "gate.rejected", actorID, c.ID, map[string]any{
			"approval_id":  app.ID,
			"candidate_id": c.ID,
			"decision":     "reject",
			"actor_id":     actorID,
			"note":         input.Note,
		}); err != nil {
			e.recordDeadLetter(ctx, "approval_publish", map[string]any{
				"approval_id":  app.ID,
				"candidate_id": c.ID,
				"event_type":   "gate.rejected",
			}, err)
			return ApprovalResponseResult{}, err
		}
		return ApprovalResponseResult{
			Approval:  app,
			Candidate: c,
		}, nil

	default:
		return ApprovalResponseResult{}, fmt.Errorf("%w: unsupported approval decision %q", ErrInvalidInput, input.Decision)
	}
}

func validateApprovalResponseInput(input ApprovalResponseInput) (string, []string, error) {
	actorID := strings.TrimSpace(input.ActorID)
	if actorID == "" {
		actorID = "operator"
	}
	if utf8.RuneCountInString(actorID) > maxActorIDRunes {
		return "", nil, fmt.Errorf("%w: actor_id exceeds %d characters", ErrInvalidInput, maxActorIDRunes)
	}
	if containsControlChar(actorID) {
		return "", nil, fmt.Errorf("%w: actor_id must not contain control characters or newlines", ErrInvalidInput)
	}
	if utf8.RuneCountInString(input.Note) > maxApprovalTextRunes {
		return "", nil, fmt.Errorf("%w: note exceeds %d characters", ErrInvalidInput, maxApprovalTextRunes)
	}
	if utf8.RuneCountInString(input.Question) > maxApprovalTextRunes {
		return "", nil, fmt.Errorf("%w: question exceeds %d characters", ErrInvalidInput, maxApprovalTextRunes)
	}
	if len(input.Constraints) > maxApprovalConstraints {
		return "", nil, fmt.Errorf("%w: constraints exceeds max %d items", ErrInvalidInput, maxApprovalConstraints)
	}
	var cleaned []string
	if len(input.Constraints) > 0 {
		cleaned = make([]string, 0, len(input.Constraints))
		for _, raw := range input.Constraints {
			item := strings.TrimSpace(raw)
			if utf8.RuneCountInString(item) > maxConstraintRunes {
				return "", nil, fmt.Errorf("%w: constraint exceeds %d characters", ErrInvalidInput, maxConstraintRunes)
			}
			if containsControlChar(item) {
				return "", nil, fmt.Errorf("%w: constraint must not contain control characters or newlines", ErrInvalidInput)
			}
			if item != "" {
				cleaned = append(cleaned, item)
			}
		}
	}
	return actorID, cleaned, nil
}

func containsControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func (e *Engine) DecideGate(ctx context.Context, candidateID, decision, actorID, note string) (*domain.WorkItem, error) {
	e.intentMu.Lock()
	defer e.intentMu.Unlock()

	normDecision := strings.ToLower(strings.TrimSpace(decision))
	if normDecision == "approve" || normDecision == "defer" || normDecision == "reject" {
		if app, err := e.store.GetPendingApprovalByCandidate(ctx, candidateID); err == nil {
			res, err := e.respondApprovalLocked(ctx, app.ID, ApprovalResponseInput{
				Decision: normDecision,
				ActorID:  actorID,
				Note:     note,
			})
			if err != nil {
				return nil, err
			}
			return res.WorkItem, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}

	c, err := e.store.GetCandidate(ctx, candidateID)
	if err != nil {
		return nil, err
	}
	if actorID == "" {
		actorID = "operator"
	}

	now := e.now()
	switch normDecision {
	case "approve":
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateAutoPromoted); err != nil {
			return nil, err
		}
		c.Status = domain.CandidateAutoPromoted
		c.UpdatedAt = now
		if err := e.store.SaveCandidate(ctx, c); err != nil {
			return nil, err
		}

		signals := e.loadSignalsByIDs(ctx, c.SignalIDs)
		wi := domain.WorkItem{
			ID:           newID("wi"),
			CandidateID:  c.ID,
			Status:       domain.WorkItemPromoted,
			Title:        c.Title,
			Description:  c.Rationale,
			Priority:     c.Priority,
			ReplyTargets: collectReplyTargets(signals),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := e.store.SaveWorkItem(ctx, wi); err != nil {
			return nil, err
		}

		if err := e.publish(ctx, "gate.decision", "gate.approved", actorID, c.ID, map[string]any{
			"candidate_id": c.ID,
			"decision":     "approve",
			"actor_id":     actorID,
			"note":         note,
			"work_item_id": wi.ID,
		}); err != nil {
			return nil, err
		}
		if err := e.publish(ctx, "inner.work_item", "work_item.promoted", actorID, wi.ID, wi); err != nil {
			return nil, err
		}
		return &wi, nil

	case "defer":
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateDeferred); err != nil {
			return nil, err
		}
		c.Status = domain.CandidateDeferred
		c.UpdatedAt = now
		if err := e.store.SaveCandidate(ctx, c); err != nil {
			return nil, err
		}
		if err := e.publish(ctx, "gate.decision", "gate.deferred", actorID, c.ID, map[string]any{
			"candidate_id": c.ID,
			"decision":     "defer",
			"actor_id":     actorID,
			"note":         note,
		}); err != nil {
			return nil, err
		}
		return nil, nil

	case "reject":
		if err := domain.ValidateCandidateTransition(c.Status, domain.CandidateDismissed); err != nil {
			return nil, err
		}
		c.Status = domain.CandidateDismissed
		c.UpdatedAt = now
		if err := e.store.SaveCandidate(ctx, c); err != nil {
			return nil, err
		}
		if err := e.publish(ctx, "gate.decision", "gate.rejected", actorID, c.ID, map[string]any{
			"candidate_id": c.ID,
			"decision":     "reject",
			"actor_id":     actorID,
			"note":         note,
		}); err != nil {
			return nil, err
		}
		return nil, nil

	default:
		return nil, fmt.Errorf("%w: unsupported gate decision %q", ErrInvalidInput, decision)
	}
}

func (e *Engine) SweepApprovals(ctx context.Context, now time.Time) (SweepResult, error) {
	if now.IsZero() {
		now = e.now()
	} else {
		now = now.UTC()
	}

	e.intentMu.Lock()
	defer e.intentMu.Unlock()

	reminderHours := e.cfg.Policy.ApprovalReminderHours
	maxReminders := e.cfg.Policy.ApprovalMaxReminders
	reminderInterval := time.Duration(reminderHours) * time.Hour

	var reminderCutoff *time.Time
	if reminderHours > 0 && maxReminders > 0 {
		cutoff := now.Add(-reminderInterval)
		reminderCutoff = &cutoff
	}

	due, err := e.store.ListPendingApprovalsDue(ctx, now, reminderCutoff, maxReminders)
	if err != nil {
		return SweepResult{}, err
	}

	var (
		res       SweepResult
		sweepErrs []error
	)
	recordSweepErr := func(app domain.ApprovalRequest, cause error) {
		e.recordDeadLetter(ctx, "approval_sweep", map[string]any{
			"approval_id":  app.ID,
			"candidate_id": app.CandidateID,
		}, cause)
		sweepErrs = append(sweepErrs, fmt.Errorf("approval %s: %w", app.ID, cause))
	}

	for _, app := range due {
		if !now.Before(app.ExpiresAt) {
			if err := domain.ValidateApprovalTransition(app.Status, domain.ApprovalExpired); err != nil {
				recordSweepErr(app, err)
				continue
			}
			cand, err := e.store.GetCandidate(ctx, app.CandidateID)
			if err != nil {
				recordSweepErr(app, err)
				continue
			}
			app.Status = domain.ApprovalExpired
			app.DecidedAt = &now
			app.UpdatedAt = now
			if cand.Status == domain.CandidateAwaitingGate {
				if err := domain.ValidateCandidateTransition(cand.Status, domain.CandidateDeferred); err == nil {
					cand.Status = domain.CandidateDeferred
					cand.UpdatedAt = now
				}
			}
			if err := e.store.CommitApprovalDecisionTx(ctx, app, cand, nil); err != nil {
				recordSweepErr(app, err)
				continue
			}

			if err := e.publish(ctx, "bus.gate", "gate.expired", "approval_watchdog", app.ID, map[string]any{
				"approval_id":      app.ID,
				"candidate_id":     app.CandidateID,
				"status":           string(domain.ApprovalExpired),
				"candidate_status": string(cand.Status),
				"expires_at":       app.ExpiresAt,
			}); err != nil {
				recordSweepErr(app, err)
				continue
			}
			res.ExpiredCount++
			continue
		}

		if reminderHours > 0 && app.ReminderCount < maxReminders {
			lastRef := app.CreatedAt
			if app.LastRemindedAt != nil {
				lastRef = *app.LastRemindedAt
			}
			if !now.Before(lastRef.Add(reminderInterval)) {
				remAt := now
				app.ReminderCount++
				app.LastRemindedAt = &remAt
				app.UpdatedAt = now
				if err := e.store.SaveApproval(ctx, app); err != nil {
					recordSweepErr(app, err)
					continue
				}
				if err := e.publish(ctx, "bus.gate", "gate.reminder", "approval_watchdog", app.ID, buildGatePromptOut(app)); err != nil {
					recordSweepErr(app, err)
					continue
				}
				res.RemindedCount++
			}
		}
	}

	return res, errors.Join(sweepErrs...)
}

// StartApprovalWatchdog runs SweepApprovals periodically in a background goroutine until ctx is cancelled.
func (e *Engine) StartApprovalWatchdog(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := e.SweepApprovals(ctx, e.now()); err != nil {
					_ = e.publish(ctx, "bus.system", "watchdog.sweep_error", "approval_watchdog", "", map[string]any{
						"error": sanitizeWatchdogError(err),
					})
				}
			}
		}
	}()
}

func sanitizeWatchdogError(err error) string {
	if err == nil {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range err.Error() {
		if count >= maxWatchdogErrorRunes {
			break
		}
		if unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
		count++
	}
	return strings.TrimSpace(b.String())
}

func (e *Engine) UpdateTaskStatus(ctx context.Context, taskID string, newStatus domain.TaskStatus, prURL, ticketRef, summary string) (domain.Task, *domain.DeliveryOut, error) {
	task, err := e.store.GetTask(ctx, taskID)
	if err != nil {
		return domain.Task{}, nil, err
	}
	if err := domain.ValidateTaskTransition(task.Status, newStatus); err != nil {
		return domain.Task{}, nil, err
	}

	now := e.now()
	task.Status = newStatus
	if prURL != "" {
		task.PRURL = prURL
	}
	if ticketRef != "" {
		task.TicketRef = ticketRef
	}
	task.UpdatedAt = now

	if err := e.store.SaveTask(ctx, task); err != nil {
		return domain.Task{}, nil, err
	}

	actor := task.SessionID
	if actor == "" {
		actor = "engine"
	}
	if err := e.publish(ctx, "inner.task", "task."+string(newStatus), actor, task.ID, map[string]any{
		"task":    task,
		"summary": summary,
	}); err != nil {
		return domain.Task{}, nil, err
	}

	if newStatus != domain.TaskMerged {
		return task, nil, nil
	}

	if task.ArsenalID != "" && now.After(task.CreatedAt) {
		e.registry.RecordTaskDuration(task.ArsenalID, now.Sub(task.CreatedAt))
	}
	if task.SessionID != "" {
		_ = e.store.ReleaseLocks(ctx, task.SessionID, nil)
	}
	_ = e.store.ReleaseLocks(ctx, "task:"+task.ID, nil)

	allTasks, err := e.store.ListTasksByWorkItem(ctx, task.WorkItemID)
	if err != nil {
		return domain.Task{}, nil, err
	}

	statusByID := make(map[string]domain.TaskStatus, len(allTasks))
	for _, t := range allTasks {
		statusByID[t.ID] = t.Status
	}

	// Unblock any queued tasks whose dependencies are now all merged.
	for i := range allTasks {
		if allTasks[i].Status != domain.TaskQueued {
			continue
		}
		allDepsMerged := true
		for _, dep := range allTasks[i].DependsOn {
			if statusByID[dep] != domain.TaskMerged {
				allDepsMerged = false
				break
			}
		}
		if allDepsMerged {
			if err := domain.ValidateTaskTransition(allTasks[i].Status, domain.TaskReady); err != nil {
				return domain.Task{}, nil, err
			}
			allTasks[i].Status = domain.TaskReady
			allTasks[i].UpdatedAt = now
			if err := e.store.SaveTask(ctx, allTasks[i]); err != nil {
				return domain.Task{}, nil, err
			}
			statusByID[allTasks[i].ID] = domain.TaskReady
			if err := e.publish(ctx, "inner.task", "task.ready", "engine", allTasks[i].ID, allTasks[i]); err != nil {
				return domain.Task{}, nil, err
			}
		}
	}

	if len(allTasks) == 0 {
		return task, nil, nil
	}
	for _, t := range allTasks {
		if t.Status != domain.TaskMerged {
			return task, nil, nil
		}
	}

	// All tasks for WorkItem are merged -> assemble Delivery, run DeploySlot, emit DeliveryOut.
	wi, err := e.store.GetWorkItem(ctx, task.WorkItemID)
	if err != nil {
		return domain.Task{}, nil, err
	}
	if err := domain.ValidateWorkItemTransition(wi.Status, domain.WorkItemDelivered); err != nil {
		return domain.Task{}, nil, err
	}
	wi.Status = domain.WorkItemDelivered
	wi.UpdatedAt = now
	if err := e.store.SaveWorkItem(ctx, wi); err != nil {
		return domain.Task{}, nil, err
	}

	prURLs, ticketRefs := collectTaskArtifacts(allTasks)
	delSummary := strings.TrimSpace(summary)
	if delSummary == "" {
		delSummary = fmt.Sprintf("Completed %s (%d tasks merged).", wi.Title, len(allTasks))
	}

	replyTargets := wi.ReplyTargets
	if replyTargets == nil {
		replyTargets = []domain.ReplyTarget{}
	}

	del := domain.Delivery{
		ID:              newID("del"),
		IdempotencyKey:  fmt.Sprintf("work:%s:del:1", wi.ID),
		WorkItemID:      wi.ID,
		Status:          domain.DeliveryAssembled,
		DeploySlotState: domain.DeploySlotPending,
		PRURLs:          prURLs,
		TicketRefs:      ticketRefs,
		Summary:         delSummary,
		ReplyTargets:    replyTargets,
		CompletedAt:     now,
	}

	storedDel, created, err := e.store.InsertDelivery(ctx, del)
	if err != nil {
		return domain.Task{}, nil, err
	}

	if created || storedDel.Status == domain.DeliveryAssembled {
		slotState, slotErr := e.deploySlot.OnDelivered(ctx, storedDel)
		if slotErr != nil {
			e.recordDeadLetter(ctx, "deploy_slot", storedDel, slotErr)
			return domain.Task{}, nil, fmt.Errorf("deploy slot %q failed: %w", e.deploySlot.Name(), slotErr)
		}
		if err := domain.ValidateDeliveryTransition(storedDel.Status, domain.DeliveryNotified); err != nil {
			return domain.Task{}, nil, err
		}
		storedDel.DeploySlotState = slotState
		storedDel.Status = domain.DeliveryNotified
		if err := e.store.UpdateDelivery(ctx, storedDel); err != nil {
			return domain.Task{}, nil, err
		}
	}

	outStatus := domain.DeliveryOutDelivered
	if storedDel.DeploySlotState == domain.DeploySlotDeployed {
		outStatus = domain.DeliveryOutDeployed
	}
	deliveryOut := domain.DeliveryOut{
		DeliveryID:     storedDel.ID,
		IdempotencyKey: storedDel.IdempotencyKey,
		WorkItemID:     storedDel.WorkItemID,
		Status:         outStatus,
		PRURLs:         nonNilStrings(storedDel.PRURLs),
		TicketRefs:     nonNilStrings(storedDel.TicketRefs),
		Summary:        storedDel.Summary,
		ReplyTargets:   nonNilReplyTargets(storedDel.ReplyTargets),
		CompletedAt:    storedDel.CompletedAt,
	}

	if err := e.publish(ctx, "inner.work_item", "work_item.delivered", "engine", wi.ID, wi); err != nil {
		return domain.Task{}, nil, err
	}
	if err := e.publish(ctx, "bus.delivery", "delivery.out", "engine", storedDel.ID, deliveryOut); err != nil {
		return domain.Task{}, nil, err
	}

	return task, &deliveryOut, nil
}

func (e *Engine) HandleToolActivity(ctx context.Context, req ToolActivityInput) (ToolActivityResult, error) {
	if strings.TrimSpace(req.SessionID) == "" {
		return ToolActivityResult{}, fmt.Errorf("%w: session_id is required", ErrInvalidInput)
	}

	now := e.now()
	sess, err := e.store.GetSession(ctx, req.SessionID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return ToolActivityResult{}, err
		}
		sess = domain.SessionBinding{
			SessionID: req.SessionID,
		}
	}

	if req.Harness != "" {
		sess.Harness = req.Harness
	}
	if req.Mode != "" {
		sess.Mode = req.Mode
	} else if sess.Mode == "" {
		sess.Mode = domain.SessionModeInteractive
	}
	if req.Role != "" {
		sess.Role = req.Role
	} else if sess.Role == "" {
		sess.Role = domain.SessionRoleWorker
	}
	if req.ArsenalID != "" {
		sess.ArsenalID = req.ArsenalID
	}
	if req.TaskID != "" {
		sess.TaskID = req.TaskID
	}
	if req.RepoRoot != "" {
		sess.RepoRoot = req.RepoRoot
	}
	if req.Branch != "" {
		sess.Branch = req.Branch
	}
	if len(req.ActiveFiles) > 0 || len(req.WritePaths) > 0 {
		sess.ActiveFiles = mergeUniqueStrings(sess.ActiveFiles, req.ActiveFiles, req.WritePaths)
	}
	sess.LastSeenAt = now

	if err := e.store.UpsertSession(ctx, sess); err != nil {
		return ToolActivityResult{}, err
	}

	if sess.ArsenalID != "" && e.registry != nil && req.Event != "post" {
		e.registry.RecordTurnBurn(sess.ArsenalID, 1)
	}

	var res ToolActivityResult

	if req.Event != "post" {
		for _, wp := range req.WritePaths {
			wp = strings.TrimSpace(wp)
			if wp == "" {
				continue
			}
			normWP := normalizeLockPath(sess.RepoRoot, wp)
			resKey := fmt.Sprintf("file:%s:%s", sess.RepoRoot, normWP)
			conflict, err := e.store.CheckLockConflict(ctx, resKey, sess.SessionID, now)
			if err != nil {
				return ToolActivityResult{}, err
			}
			if conflict == nil && normWP != wp {
				altKey := fmt.Sprintf("file:%s:%s", sess.RepoRoot, wp)
				conflict, err = e.store.CheckLockConflict(ctx, altKey, sess.SessionID, now)
				if err != nil {
					return ToolActivityResult{}, err
				}
				if conflict != nil {
					resKey = altKey
				}
			}
			if conflict != nil {
				res.LockConflict = conflict
				_ = e.publish(ctx, "bus.conflict", "conflict.file_lock", sess.SessionID, sess.TaskID, map[string]any{
					"resource_key":   resKey,
					"session_id":     sess.SessionID,
					"holder_session": conflict.OwnerSession,
					"holder_task":    conflict.TaskID,
				})
				break
			}
		}
	}

	if sess.ArsenalID != "" && e.registry != nil {
		low, mag := e.registry.IsLowMagazine(ctx, sess.ArsenalID)
		if low {
			res.LowMagazine = true
			shouldSteer := false
			e.mu.Lock()
			if !e.lowMagSteered[sess.SessionID] {
				e.lowMagSteered[sess.SessionID] = true
				shouldSteer = true
			}
			e.mu.Unlock()

			if shouldSteer {
				body := fmt.Sprintf("Magazine low (%d%% left) — commit a clean checkpoint and yield for handoff.", mag.RemainingPct)
				if _, err := e.SendMessage(ctx, sess.SessionID, "mobiusd", domain.UrgencySteer, body); err != nil {
					return ToolActivityResult{}, err
				}
			}
		} else {
			e.mu.Lock()
			delete(e.lowMagSteered, sess.SessionID)
			e.mu.Unlock()
		}
	}

	urgencies, err := urgenciesForPopMode(req.PopMode)
	if err != nil {
		return ToolActivityResult{}, err
	}
	if len(urgencies) > 0 {
		urgent, err := e.store.PopNextUrgentByUrgencies(ctx, sess.SessionID, urgencies, now)
		if err != nil {
			return ToolActivityResult{}, err
		}
		res.UrgentMessage = urgent
	}

	_ = e.publish(ctx, "inner.agent."+sess.SessionID, "agent.tool_activity", sess.SessionID, sess.TaskID, map[string]any{
		"session_id":       sess.SessionID,
		"harness":          sess.Harness,
		"arsenal_id":       sess.ArsenalID,
		"task_id":          sess.TaskID,
		"event":            req.Event,
		"tool_name":        req.ToolName,
		"write_paths":      req.WritePaths,
		"low_magazine":     res.LowMagazine,
		"has_conflict":     res.LockConflict != nil,
		"urgent_delivered": res.UrgentMessage != nil,
	})

	return res, nil
}

func (e *Engine) SendMessage(ctx context.Context, toSession, fromActor string, urgency domain.Urgency, body string) (domain.MailboxMessage, error) {
	if strings.TrimSpace(toSession) == "" || strings.TrimSpace(body) == "" {
		return domain.MailboxMessage{}, fmt.Errorf("%w: to_session and body are required", ErrInvalidInput)
	}
	if fromActor == "" {
		fromActor = "mobiusd"
	}
	if urgency == "" {
		urgency = domain.UrgencyInfo
	}
	switch urgency {
	case domain.UrgencyInfo, domain.UrgencySteer, domain.UrgencyPreempt:
	default:
		return domain.MailboxMessage{}, fmt.Errorf("%w: invalid urgency %q", ErrInvalidInput, urgency)
	}

	msg := domain.MailboxMessage{
		ID:        newID("msg"),
		ToSession: toSession,
		FromActor: fromActor,
		Urgency:   urgency,
		Body:      body,
		CreatedAt: e.now(),
	}
	if err := e.store.EnqueueMessage(ctx, msg); err != nil {
		return domain.MailboxMessage{}, err
	}
	if err := e.publish(ctx, "inner.agent."+toSession, "mailbox.enqueued", fromActor, msg.ID, msg); err != nil {
		return domain.MailboxMessage{}, err
	}
	return msg, nil
}

func (e *Engine) publish(ctx context.Context, topic, evType, actorID, corrID string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event payload (%s/%s): %w", topic, evType, err)
	}
	_, err = e.broker.Publish(ctx, domain.Event{
		Topic:         topic,
		Type:          evType,
		ActorID:       actorID,
		CorrelationID: corrID,
		Payload:       raw,
		CreatedAt:     e.now(),
	})
	return err
}

func (e *Engine) recordDeadLetter(ctx context.Context, kind string, payload any, cause error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = json.RawMessage(`{}`)
	}
	_ = e.store.InsertDeadLetter(ctx, domain.DeadLetter{
		ID:        newID("dl"),
		Kind:      kind,
		Payload:   raw,
		LastError: cause.Error(),
		Attempts:  1,
		CreatedAt: e.now(),
	})
}

func autoSignalIdempotencyKey(sig domain.SignalIn) string {
	h := sha256.New()
	for _, field := range []string{
		sig.Source,
		sig.SourceRef,
		string(sig.Kind),
		sig.Author,
		sig.Summary,
		sig.Body,
	} {
		_, _ = fmt.Fprintf(h, "%d:%s\x00", len(field), field)
	}
	sum := h.Sum(nil)
	return "auto:" + hex.EncodeToString(sum[:16])
}

func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UTC().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

func highestSeverity(signals []domain.SignalIn) domain.Severity {
	rank := map[domain.Severity]int{
		domain.SeverityLow:      1,
		domain.SeverityMedium:   2,
		domain.SeverityHigh:     3,
		domain.SeverityCritical: 4,
	}
	best := domain.SeverityLow
	bestRank := 0
	for _, s := range signals {
		if r := rank[s.SeverityHint]; r > bestRank {
			bestRank = r
			best = s.SeverityHint
		}
	}
	if bestRank == 0 {
		return domain.SeverityMedium
	}
	return best
}

func collectReplyTargets(signals []domain.SignalIn) []domain.ReplyTarget {
	seen := make(map[string]struct{}, len(signals))
	out := make([]domain.ReplyTarget, 0, len(signals))
	for _, s := range signals {
		if s.Source == "" && s.SourceRef == "" {
			continue
		}
		key := s.Source + "\x00" + s.SourceRef
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, domain.ReplyTarget{
			Source:    s.Source,
			SourceRef: s.SourceRef,
		})
	}
	return out
}

func collectTaskArtifacts(tasks []domain.Task) (prURLs []string, ticketRefs []string) {
	seenPR := make(map[string]struct{})
	seenTicket := make(map[string]struct{})
	for _, t := range tasks {
		if t.PRURL != "" {
			if _, dup := seenPR[t.PRURL]; !dup {
				seenPR[t.PRURL] = struct{}{}
				prURLs = append(prURLs, t.PRURL)
			}
		}
		if t.TicketRef != "" {
			if _, dup := seenTicket[t.TicketRef]; !dup {
				seenTicket[t.TicketRef] = struct{}{}
				ticketRefs = append(ticketRefs, t.TicketRef)
			}
		}
	}
	return prURLs, ticketRefs
}

func hasCycle(graph map[string][]string) bool {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(graph))
	var dfs func(node string) bool
	dfs = func(node string) bool {
		state[node] = visiting
		for _, dep := range graph[node] {
			switch state[dep] {
			case visiting:
				return true
			case unvisited:
				if dfs(dep) {
					return true
				}
			}
		}
		state[node] = visited
		return false
	}
	for node := range graph {
		if state[node] == unvisited {
			if dfs(node) {
				return true
			}
		}
	}
	return false
}

func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, list := range lists {
		for _, item := range list {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, dup := seen[item]; dup {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func nonNilReplyTargets(in []domain.ReplyTarget) []domain.ReplyTarget {
	if in == nil {
		return []domain.ReplyTarget{}
	}
	return in
}

func urgenciesForPopMode(mode string) ([]domain.Urgency, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", PopModeAll:
		return []domain.Urgency{domain.UrgencyPreempt, domain.UrgencySteer}, nil
	case PopModePreemptOnly:
		return []domain.Urgency{domain.UrgencyPreempt}, nil
	case PopModeSteerOnly:
		return []domain.Urgency{domain.UrgencySteer}, nil
	case PopModeNone:
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: invalid pop_mode %q", ErrInvalidInput, mode)
	}
}

func normalizeLockPath(repoRoot, p string) string {
	cleaned := filepath.Clean(p)
	if repoRoot != "" && filepath.IsAbs(cleaned) {
		if rel, err := filepath.Rel(repoRoot, cleaned); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(cleaned)
}

func (e *Engine) loadOpenCandidatesAndSignals(ctx context.Context) ([]domain.Candidate, map[string][]domain.SignalIn, error) {
	awaiting, err := e.store.ListCandidates(ctx, string(domain.CandidateAwaitingGate))
	if err != nil {
		return nil, nil, err
	}
	triaging, err := e.store.ListCandidates(ctx, string(domain.CandidateTriaging))
	if err != nil {
		return nil, nil, err
	}
	open := make([]domain.Candidate, 0, len(awaiting)+len(triaging))
	open = append(open, awaiting...)
	open = append(open, triaging...)

	if len(open) > maxOpenCandidatesForTriage {
		sort.Slice(open, func(i, j int) bool {
			if !open[i].UpdatedAt.Equal(open[j].UpdatedAt) {
				return open[i].UpdatedAt.After(open[j].UpdatedAt)
			}
			return open[i].ID > open[j].ID
		})
		open = open[:maxOpenCandidatesForTriage]
	}

	var allIDs []string
	for _, cand := range open {
		allIDs = append(allIDs, cand.SignalIDs...)
	}
	sigByID, err := e.store.GetSignalsByIDs(ctx, allIDs)
	if err != nil {
		return nil, nil, err
	}

	openSignals := make(map[string][]domain.SignalIn, len(open))
	for _, cand := range open {
		if len(cand.SignalIDs) == 0 {
			continue
		}
		sigs := make([]domain.SignalIn, 0, len(cand.SignalIDs))
		for _, id := range cand.SignalIDs {
			if sig, ok := sigByID[id]; ok {
				sigs = append(sigs, sig)
			}
		}
		if len(sigs) > 0 {
			openSignals[cand.ID] = sigs
		}
	}
	return open, openSignals, nil
}

func (e *Engine) loadSignalsByIDs(ctx context.Context, ids []string) []domain.SignalIn {
	if len(ids) == 0 {
		return nil
	}
	sigByID, err := e.store.GetSignalsByIDs(ctx, ids)
	if err != nil {
		return nil
	}
	sigs := make([]domain.SignalIn, 0, len(ids))
	for _, sigID := range ids {
		if sig, ok := sigByID[sigID]; ok {
			sigs = append(sigs, sig)
		}
	}
	return sigs
}

func (e *Engine) attachSignalToCandidateLocked(
	ctx context.Context,
	sig domain.SignalIn,
	candidateID string,
	rationale string,
	actorID string,
) (domain.Candidate, *domain.ApprovalRequest, error) {
	cand, err := e.store.GetCandidate(ctx, candidateID)
	if err != nil {
		return domain.Candidate{}, nil, err
	}
	now := e.now()
	cand.SignalIDs = mergeUniqueStrings(cand.SignalIDs, []string{sig.ID})
	cand.EvidenceCount = len(cand.SignalIDs)

	var extraFlags []string
	if sig.SuspectedInjection {
		extraFlags = append(extraFlags, "suspected_injection")
	}
	if e.cfg.Policy.RequireTrustedSourceForAutoPromote && sig.TrustLevel == domain.TrustUntrusted {
		extraFlags = append(extraFlags, "untrusted_source")
	}
	if len(extraFlags) > 0 {
		cand.RiskFlags = mergeUniqueStrings(cand.RiskFlags, extraFlags)
	}
	cand.UpdatedAt = now
	if err := e.store.SaveCandidate(ctx, cand); err != nil {
		return domain.Candidate{}, nil, err
	}

	app, err := e.store.GetPendingApprovalByCandidate(ctx, cand.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return domain.Candidate{}, nil, err
		}
		if sig.Status != domain.SignalClustered {
			if err := e.store.UpdateSignalStatus(ctx, sig.ID, domain.SignalClustered); err != nil {
				return domain.Candidate{}, nil, err
			}
		}
		if err := e.publish(ctx, "outer.candidate", "candidate.signal_attached", actorID, cand.ID, map[string]any{
			"candidate_id":   cand.ID,
			"signal_id":      sig.ID,
			"evidence_count": cand.EvidenceCount,
			"risk_flags":     nonNilStrings(cand.RiskFlags),
			"rationale":      rationale,
		}); err != nil {
			return domain.Candidate{}, nil, err
		}
		return cand, nil, nil
	}

	newEv := signalToApprovalEvidence(sig)
	alreadyPresent := false
	for _, ev := range app.Evidence {
		if ev.SignalID == newEv.SignalID {
			alreadyPresent = true
			break
		}
	}
	if !alreadyPresent {
		app.Evidence = append(app.Evidence, newEv)
	}
	if len(extraFlags) > 0 {
		app.RiskFlags = mergeUniqueStrings(app.RiskFlags, extraFlags)
	}
	app.UpdatedAt = now
	if err := e.store.SaveApproval(ctx, app); err != nil {
		return domain.Candidate{}, nil, err
	}
	if sig.Status != domain.SignalClustered {
		if err := e.store.UpdateSignalStatus(ctx, sig.ID, domain.SignalClustered); err != nil {
			return domain.Candidate{}, nil, err
		}
	}
	if err := e.publish(ctx, "bus.gate", "gate.prompt_updated", actorID, app.ID, buildGatePromptOut(app)); err != nil {
		return domain.Candidate{}, nil, err
	}
	return cand, &app, nil
}

func signalToApprovalEvidence(sig domain.SignalIn) domain.ApprovalEvidence {
	trust := sig.TrustLevel
	if trust == "" {
		trust = domain.TrustUntrusted
	}
	return domain.ApprovalEvidence{
		SignalID:           sig.ID,
		Source:             sig.Source,
		SourceRef:          sig.SourceRef,
		Author:             sig.Author,
		Summary:            sig.Summary,
		TrustLevel:         trust,
		SuspectedInjection: sig.SuspectedInjection,
	}
}

func buildApprovalEvidence(signals []domain.SignalIn) []domain.ApprovalEvidence {
	out := make([]domain.ApprovalEvidence, 0, len(signals))
	for _, s := range signals {
		out = append(out, signalToApprovalEvidence(s))
	}
	return out
}

func buildGatePromptOut(app domain.ApprovalRequest) domain.GatePromptOut {
	ev := app.Evidence
	if ev == nil {
		ev = []domain.ApprovalEvidence{}
	}
	return domain.GatePromptOut{
		ApprovalID:        app.ID,
		CandidateID:       app.CandidateID,
		Title:             app.Title,
		Summary:           app.Summary,
		WhyHumanNeeded:    app.WhyHumanNeeded,
		RecommendedAction: app.RecommendedAction,
		RiskFlags:         nonNilStrings(app.RiskFlags),
		Evidence:          ev,
		Options:           []string{"approve", "defer", "reject", "request_info"},
		ReminderCount:     app.ReminderCount,
		ExpiresAt:         app.ExpiresAt,
		RespondEndpoint:   "/v1/approvals/" + app.ID + "/respond",
	}
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
